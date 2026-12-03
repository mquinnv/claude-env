package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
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
// remote's bearer token like every other /api/remote route (webremote.go
// register), and the launch goes through the same `claudemux -n -d` the
// lobby's new-session prompt uses (launchSession), so a session started from
// the phone is built exactly like one started at the desk.

// remoteProject is one picker entry.
type remoteProject struct {
	Name string `json:"name"`
	Path string `json:"path"`
	// Group is what the picker files it under: the root, or root/org for a
	// project one level further down.
	Group string `json:"group"`
}

// remoteProjectsView is the projects response. Roots and each project's
// Group are tildePath display labels; a project's Path is the identifier
// the page sends back as dir. Projects is never nil, and is ordered so each
// Group is one contiguous run (the page relies on that to draw one heading
// per group). RootErrors names each root that exists but couldn't be read,
// so the page can say why a root shows nothing.
type remoteProjectsView struct {
	Roots      []string        `json:"roots"`
	Projects   []remoteProject `json:"projects"`
	RootErrors []string        `json:"root_errors,omitempty"`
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
// two roots (~/Projects and ~/Projects/beejax) is listed once, by the first
// root in config order that reaches it. (With the outer root first, a nested
// root that is a direct child has its projects filed under the outer root's
// org group, which has the same label. A deeper nested root keeps its own
// group.)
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
// file for a linked worktree). Any Stat error other than not-exist counts as
// a checkout: a .git we can't stat (EACCES, say) is still a checkout, and
// treating it as an org would list its subdirectories as projects.
func isGitCheckout(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil || !errors.Is(err, fs.ErrNotExist)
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
	// listRemoteProjects lists nothing for a root it can't read. A root that
	// doesn't exist is normal and stays silent; any other read error is
	// logged and returned in root_errors, so one broken root doesn't leave
	// only "No projects found" on the phone. (Unreadable org folders under a
	// root are not reported.)
	var rootErrors []string
	for _, d := range r.projectDirs {
		_, err := os.ReadDir(d)
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			continue
		}
		teardownLogf("remote: can't list project root %s: %v", d, err)
		reason := "unreadable"
		if errors.Is(err, fs.ErrPermission) {
			reason = "permission denied"
		}
		rootErrors = append(rootErrors, tildePath(d)+": "+reason)
	}
	projects := listRemoteProjects(r.projectDirs)
	if projects == nil {
		projects = []remoteProject{}
	}
	roots := make([]string, 0, len(r.projectDirs))
	for _, d := range r.projectDirs {
		roots = append(roots, tildePath(d))
	}
	remoteJSON(w, remoteProjectsView{Roots: roots, Projects: projects, RootErrors: rootErrors})
}

// newSessionRequest is handleNew's body: exactly one of Dir, a path the
// picker listed, or Query, free text the launcher resolves. Dir is checked
// against the listing so a picker tap starts only what was offered; Query is
// unrestricted, as on the command line (a path or name the launcher
// resolves), behind the same token.
type newSessionRequest struct {
	Dir   string `json:"dir"`
	Query string `json:"query"`
}

// launcherOnlySubcommands are first arguments the launcher (bin/claudemux)
// dispatches itself before resolving a directory, on top of claudemux-head's
// knownSubcommands, which it either passes to the head (version, config,
// project, hook) or refuses as internal. Either way the query is never
// resolved as a project.
var launcherOnlySubcommands = []string{"switch", "setup"}

// isLauncherSubcommand reports whether q, as the launcher's first argument,
// would be taken as a command rather than resolved as a project. It matches
// case-insensitively while the launcher matches exactly: a deliberate
// over-refusal ("Setup" would be a project lookup at the desk but is refused
// here, erring safe).
func isLauncherSubcommand(q string) bool {
	for _, list := range [][]string{launcherOnlySubcommands, knownSubcommands} {
		for _, sub := range list {
			if strings.EqualFold(q, sub) {
				return true
			}
		}
	}
	return false
}

// target validates the request and returns what to launch, or the HTTP
// status, error code and message to refuse it with (status 0 on success).
func (b newSessionRequest) target(r *webRemote) (target string, status int, code, msg string) {
	// Dir is a server-produced identifier, matched exactly against the
	// listing, so it is not trimmed (a listed directory whose name ends in a
	// space must still match); trimming only decides whether it was sent.
	hasDir := strings.TrimSpace(b.Dir) != ""
	query := strings.TrimSpace(b.Query)
	switch {
	case hasDir && query != "":
		return "", http.StatusBadRequest, "body", "send dir or query, not both"
	case hasDir:
		if !r.listedProject(b.Dir) {
			return "", http.StatusBadRequest, "unknown_dir", "that project is no longer listed; refresh and pick again"
		}
		return b.Dir, 0, "", ""
	case query != "":
		if hasControlRunes(query) || strings.ContainsAny(query, "\n\t") || utf8.RuneCountInString(query) > newSessionQueryRunes {
			return "", http.StatusBadRequest, "query", "that isn't a project name or path"
		}
		if isLauncherSubcommand(query) {
			return "", http.StatusBadRequest, "query", "that's a claudemux command, not a project"
		}
		return query, 0, "", ""
	default:
		return "", http.StatusBadRequest, "body", "pick a project"
	}
}

// handleNew launches a session. The body names either dir, a path the
// picker listed, or query, free text the launcher resolves as it does on
// the command line (a directory, a project name, a zoxide match). dir is
// checked against the listing, so a picker tap can only ever start what the
// picker offered. query goes through the launcher's own resolution, behind
// `--`, so it can never be read as a flag; a query that is exactly a
// launcher subcommand (switch, setup, or one of knownSubcommands) is
// refused, because the launcher would take it as a command (running it, or
// refusing it as internal) rather than resolve a project.
func (r *webRemote) handleNew(w http.ResponseWriter, req *http.Request) {
	var body newSessionRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			remoteError(w, http.StatusBadRequest, "body", "request too large")
		} else {
			teardownLogf("remote: new: bad body: %v", err)
			remoteError(w, http.StatusBadRequest, "body", "bad request body")
		}
		return
	}
	target, status, code, msg := body.target(r)
	if status != 0 {
		remoteError(w, status, code, msg)
		return
	}
	// This serializes the remote's own launches: a concurrent request gets
	// 409 busy rather than queueing behind the first. It does not coordinate
	// with the lobby's new-session prompt. The page's newBusy flag stops one
	// page sending a second launch while the first is in flight; this lock
	// covers launches from other pages or devices.
	if !r.launchMu.TryLock() {
		remoteError(w, http.StatusConflict, "busy", "a session is already starting")
		return
	}
	defer r.launchMu.Unlock()
	// The server's write timeout (webWriteTimeout) is shorter than a
	// launch may take; this one response gets the launch's budget.
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(swLaunchTimeout + 5*time.Second)); err != nil {
		teardownLogf("remote: can't extend the write deadline for a launch, so the response may be cut at the server's timeout: %v", err)
	}
	// The launch outlives the request: a phone that drops off mid-launch
	// must not SIGKILL the launcher and leave a half-built session, so the
	// context keeps the request's values but not its cancellation.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), swLaunchTimeout)
	defer cancel()
	name, err := r.launch(ctx, target)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			// Not a refusal: the launcher may have got far enough to
			// start a session, so the page must not invite a retry
			// that would start a second one.
			teardownLogf("remote: new session for %q timed out after %s: %v", target, swLaunchTimeout, err)
			remoteError(w, http.StatusGatewayTimeout, "launch_timeout", "the launch timed out; a session may still have started, check the list")
			return
		}
		if errors.Is(err, errLauncherNotRun) {
			// The launcher never started, so no session can exist and
			// there is nothing in the list to check.
			teardownLogf("remote: new session for %q failed, the launcher didn't run: %v", target, err)
			remoteError(w, http.StatusBadGateway, "launcher_missing", "the lobby "+truncateRunes(err.Error(), 200))
			return
		}
		// The launcher creates the tmux session early and can still fail
		// after it, so a session may exist despite the error.
		teardownLogf("remote: new session for %q failed: %v", target, err)
		remoteError(w, http.StatusBadGateway, "launch", "couldn't start the session: "+truncateRunes(err.Error(), 200)+"; check the list before retrying")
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
