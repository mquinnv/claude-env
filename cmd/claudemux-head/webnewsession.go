package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// The phone remote's New button: GET /api/remote/projects lists what the
// picker offers, POST /api/remote/new launches one. Both sit behind the
// remote's bearer token like every other write (webremote.go register), and
// the launch goes through the same `claudemux -n -d` the lobby's new-session
// prompt uses (launchSession), so a session started from the phone is built
// exactly like one started at the desk.

// remoteProject is one picker entry.
type remoteProject struct {
	Name string `json:"name"`
	Path string `json:"path"`
	// Group is what the picker files it under: the root, or root/org for a
	// project one level further down.
	Group string `json:"group"`
}

type remoteProjectsView struct {
	Roots    []string        `json:"roots"`
	Projects []remoteProject `json:"projects"`
}

// newSessionQueryRunes bounds a free-text launch query: a project name or a
// path, never a paragraph.
const newSessionQueryRunes = 256

// listRemoteProjects lists the picker's projects under roots (the config's
// launch.project_dirs, already absolute). A child of a root that is a git
// checkout is a project; one that is not is a grouping directory (an org),
// so its own children are listed too, and it is still offered itself, since
// a grouping directory may be where someone wants a session. Hidden
// directories are skipped, as findProject skips them. A path reachable from
// two roots (~/Projects and ~/Projects/beejax/sites) is listed once, under
// the first root that reaches it, matching the order findProject breaks
// ties in.
func listRemoteProjects(roots []string) []remoteProject {
	seen := map[string]bool{}
	var out []remoteProject
	add := func(path, group string) {
		if seen[path] {
			return
		}
		seen[path] = true
		out = append(out, remoteProject{Name: filepath.Base(path), Path: path, Group: group})
	}
	for _, root := range roots {
		rootLabel := tildePath(root)
		var orgs []string
		for _, child := range projectChildDirs(root) {
			add(child, rootLabel)
			if !isGitCheckout(child) {
				orgs = append(orgs, child)
			}
		}
		for _, org := range orgs {
			for _, p := range projectChildDirs(org) {
				add(p, tildePath(org))
			}
		}
	}
	return out
}

// projectChildDirs lists dir's non-hidden subdirectories (symlinks to
// directories included), sorted by name, case-insensitively. An unreadable
// dir has none.
func projectChildDirs(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		path := filepath.Join(dir, name)
		if !e.IsDir() {
			if info, serr := os.Stat(path); serr != nil || !info.IsDir() {
				continue
			}
		}
		out = append(out, path)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return strings.ToLower(filepath.Base(out[i])) < strings.ToLower(filepath.Base(out[j]))
	})
	return out
}

// isGitCheckout reports whether dir holds a .git (a directory for a clone, a
// file for a linked worktree).
func isGitCheckout(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

// tildePath shortens a path under the home directory to ~/..., for labels.
func tildePath(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	if p == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(p, home+string(filepath.Separator)); ok {
		return "~/" + rest
	}
	return p
}

func (r *webRemote) handleProjects(w http.ResponseWriter, req *http.Request) {
	projects := listRemoteProjects(r.projectDirs)
	if projects == nil {
		projects = []remoteProject{}
	}
	roots := make([]string, 0, len(r.projectDirs))
	for _, d := range r.projectDirs {
		roots = append(roots, tildePath(d))
	}
	remoteJSON(w, remoteProjectsView{Roots: roots, Projects: projects})
}

// handleNew launches a session. The body names either dir, a path the
// picker listed, or query, free text the launcher resolves as it does on
// the command line (a directory, a project name, a zoxide match). dir is
// checked against the listing, so a picker tap can only ever start what the
// picker offered; query goes through the launcher's own resolution, behind
// `--`, so it can never be read as a flag.
func (r *webRemote) handleNew(w http.ResponseWriter, req *http.Request) {
	var body struct {
		Dir   string `json:"dir"`
		Query string `json:"query"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 4096)).Decode(&body); err != nil {
		remoteError(w, http.StatusBadRequest, "body", "bad request body")
		return
	}
	dir := strings.TrimSpace(body.Dir)
	query := strings.TrimSpace(body.Query)
	var target string
	switch {
	case dir != "" && query != "":
		remoteError(w, http.StatusBadRequest, "body", "send dir or query, not both")
		return
	case dir != "":
		if !r.listedProject(dir) {
			remoteError(w, http.StatusBadRequest, "unknown_dir", "that directory isn't under launch.project_dirs")
			return
		}
		target = dir
	case query != "":
		if hasControlRunes(query) || strings.ContainsAny(query, "\n\t") || utf8.RuneCountInString(query) > newSessionQueryRunes {
			remoteError(w, http.StatusBadRequest, "query", "that isn't a project name or path")
			return
		}
		target = query
	default:
		remoteError(w, http.StatusBadRequest, "body", "pick a project")
		return
	}
	// One launch at a time: a double tap must not build two sessions.
	if !r.launchMu.TryLock() {
		remoteError(w, http.StatusConflict, "busy", "a session is already starting")
		return
	}
	defer r.launchMu.Unlock()
	// The server's write timeout (webWriteTimeout) is shorter than a
	// launch may take; this one response gets the launch's budget.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(swLaunchTimeout + 5*time.Second))
	ctx, cancel := context.WithTimeout(req.Context(), swLaunchTimeout)
	defer cancel()
	name, err := r.launch(ctx, target)
	if err != nil {
		teardownLogf("remote: new session for %q failed: %v", target, err)
		remoteError(w, http.StatusBadGateway, "launch", "couldn't start the session: "+truncateRunes(err.Error(), 200))
		return
	}
	teardownLogf("remote: started session %s for %q", name, target)
	remoteJSON(w, struct {
		Name string `json:"name"`
	}{name})
}

// listedProject reports whether dir is one the picker lists.
func (r *webRemote) listedProject(dir string) bool {
	for _, p := range listRemoteProjects(r.projectDirs) {
		if p.Path == dir {
			return true
		}
	}
	return false
}
