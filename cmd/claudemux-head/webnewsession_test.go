package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// projectTree builds root/{alpha(git), org/{beta(git)/src, gamma}, .hidden,
// file} and returns root and root/org, which tests use as a second root
// nested inside the first.
func projectTree(t *testing.T) (root, nested string) {
	t.Helper()
	root = t.TempDir()
	for _, d := range []string{"alpha/.git", "org/beta/.git", "org/gamma", ".hidden", "org/beta/src"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(root, "org")
}

// symlinkTree adds to a projectTree: root/linked -> a git checkout outside
// the root (with a sub directory), root/flink -> a file, root/dangling -> a
// missing target.
func symlinkTree(t *testing.T) (root, linked string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	root, _ = projectTree(t)
	target := t.TempDir()
	for _, d := range []string{".git", "sub"} {
		if err := os.MkdirAll(filepath.Join(target, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linked = filepath.Join(root, "linked")
	for link, to := range map[string]string{
		linked:                          target,
		filepath.Join(root, "flink"):    filepath.Join(root, "file"),
		filepath.Join(root, "dangling"): filepath.Join(root, "missing"),
	} {
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
	}
	return root, linked
}

func projectPaths(ps []remoteProject) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Path)
	}
	return out
}

func TestListRemoteProjects(t *testing.T) {
	root, nested := projectTree(t)
	got := listRemoteProjects([]string{root, nested, filepath.Join(root, "missing")})
	want := []remoteProject{
		{Name: "alpha", Path: filepath.Join(root, "alpha"), Group: tildePath(root)},
		{Name: "org", Path: filepath.Join(root, "org"), Group: tildePath(root)},
		{Name: "beta", Path: filepath.Join(root, "org", "beta"), Group: tildePath(nested)},
		{Name: "gamma", Path: filepath.Join(root, "org", "gamma"), Group: tildePath(nested)},
	}
	// beta and gamma are reachable from both roots; they are listed once,
	// under the first, and a git checkout's own children (beta/src) are not
	// projects.
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("projects = %+v, want %+v", got, want)
	}
}

func TestListRemoteProjectsSymlinks(t *testing.T) {
	root, linked := symlinkTree(t)
	got := projectPaths(listRemoteProjects([]string{root}))
	want := []string{
		filepath.Join(root, "alpha"),
		linked, // a git checkout behind a link: listed, not expanded as an org
		filepath.Join(root, "org"),
		filepath.Join(root, "org", "beta"),
		filepath.Join(root, "org", "gamma"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
}

func TestListRemoteProjectsCaseInsensitiveSort(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"b", "A", "c"} {
		if err := os.MkdirAll(filepath.Join(root, d, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var names []string
	for _, p := range listRemoteProjects([]string{root}) {
		names = append(names, p.Name)
	}
	if want := []string{"A", "b", "c"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("names = %v, want %v", names, want)
	}
}

func TestTildePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for in, want := range map[string]string{
		home:                         "~",
		filepath.Join(home, "x"):     "~/x",
		filepath.Join(home, "x/y"):   "~/x/y",
		"/somewhere/else":            "/somewhere/else",
		home + "X":                   home + "X",
		filepath.Join(home+"X", "y"): filepath.Join(home+"X", "y"),
	} {
		if got := tildePath(in); got != want {
			t.Errorf("tildePath(%q) = %q, want %q", in, got, want)
		}
	}
}

// fakeLauncher puts a `claudemux` shell script first on PATH. It records its
// arguments, one per line, to the returned file and behaves per
// $FAKE_CLAUDEMUX_MODE.
func fakeLauncher(t *testing.T) (argsFile string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script launcher")
	}
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args")
	script := `#!/bin/sh
printf '%s\n' "$@" > "$FAKE_CLAUDEMUX_ARGS"
case "$FAKE_CLAUDEMUX_MODE" in
fail) printf 'a\nwhy it failed\n' >&2; exit 1 ;;
failquiet) exit 1 ;;
empty) exit 0 ;;
sleep) exec sleep 5 ;;
*) printf 'noise\nsess-name\n' ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "claudemux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_CLAUDEMUX_ARGS", argsFile)
	return argsFile
}

func TestLaunchSessionArgv(t *testing.T) {
	argsFile := fakeLauncher(t)
	t.Setenv("FAKE_CLAUDEMUX_MODE", "ok")
	name, err := launchSession(context.Background(), "--evil")
	if err != nil || name != "sess-name" {
		t.Fatalf("launchSession = %q, %v; want sess-name", name, err)
	}
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if want := []string{"-n", "-d", "--", "--evil"}; !reflect.DeepEqual(args, want) {
		t.Fatalf("args = %q, want %q", args, want)
	}
}

func TestLaunchSessionErrors(t *testing.T) {
	fakeLauncher(t)

	t.Setenv("FAKE_CLAUDEMUX_MODE", "fail")
	if _, err := launchSession(context.Background(), "x"); err == nil || err.Error() != "why it failed" {
		t.Errorf("stderr failure: err = %v, want %q", err, "why it failed")
	}

	t.Setenv("FAKE_CLAUDEMUX_MODE", "failquiet")
	if _, err := launchSession(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "exit status 1") {
		t.Errorf("quiet failure: err = %v, want the run error", err)
	}

	t.Setenv("FAKE_CLAUDEMUX_MODE", "empty")
	if _, err := launchSession(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "printed no session name") {
		t.Errorf("empty stdout: err = %v", err)
	}

	t.Setenv("FAKE_CLAUDEMUX_MODE", "sleep")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := launchSession(ctx, "x"); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("deadline: err = %v, want one saying it timed out", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("deadline: took %v", d)
	}
}

func newSessionRemote(t *testing.T) (*webRemote, http.Handler, *[]string) {
	t.Helper()
	root, _ := projectTree(t)
	return newSessionRemoteAt(t, root)
}

func newSessionRemoteAt(t *testing.T, root string) (*webRemote, http.Handler, *[]string) {
	t.Helper()
	r, _, h := newTestRemote(t, testFleet(), nil)
	r.projectDirs = []string{root}
	var launched []string
	r.launch = func(ctx context.Context, q string) (string, error) {
		launched = append(launched, q)
		if q == "boom" {
			return "", errors.New("no project matches boom")
		}
		return "new-sess", nil
	}
	return r, h, &launched
}

func TestRemoteProjectsRoute(t *testing.T) {
	r, h, _ := newSessionRemote(t)
	if rec := remoteDo(t, h, http.MethodGet, "/api/remote/projects", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: got %d", rec.Code)
	}
	rec := remoteDo(t, h, http.MethodGet, "/api/remote/projects", testRemoteToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	var v remoteProjectsView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	root := r.projectDirs[0]
	if want := []string{tildePath(root)}; !reflect.DeepEqual(v.Roots, want) {
		t.Errorf("roots = %v, want %v", v.Roots, want)
	}
	org := filepath.Join(root, "org")
	want := []remoteProject{
		{Name: "alpha", Path: filepath.Join(root, "alpha"), Group: tildePath(root)},
		{Name: "org", Path: org, Group: tildePath(root)},
		{Name: "beta", Path: filepath.Join(org, "beta"), Group: tildePath(org)},
		{Name: "gamma", Path: filepath.Join(org, "gamma"), Group: tildePath(org)},
	}
	if !reflect.DeepEqual(v.Projects, want) {
		t.Errorf("projects = %+v, want %+v", v.Projects, want)
	}
}

func TestRemoteNewSession(t *testing.T) {
	r, h, launched := newSessionRemote(t)
	root := r.projectDirs[0]
	alpha := filepath.Join(root, "alpha")

	rec := remoteDo(t, h, http.MethodPost, "/api/remote/new", testRemoteToken, map[string]string{"dir": alpha})
	if rec.Code != http.StatusOK {
		t.Fatalf("dir: got %d %s", rec.Code, rec.Body)
	}
	var out struct{ Name string }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Name != "new-sess" {
		t.Errorf("name = %q", out.Name)
	}

	maxQuery := strings.Repeat("é", newSessionQueryRunes)
	for _, q := range []string{"claudemux", maxQuery} {
		rec = remoteDo(t, h, http.MethodPost, "/api/remote/new", testRemoteToken, map[string]string{"query": q})
		if rec.Code != http.StatusOK {
			t.Fatalf("query %.20q: got %d %s", q, rec.Code, rec.Body)
		}
	}

	for _, tc := range []struct {
		body   map[string]string
		status int
		code   string
	}{
		{map[string]string{"dir": "/etc"}, http.StatusBadRequest, "unknown_dir"},
		{map[string]string{"dir": filepath.Join(root, ".hidden")}, http.StatusBadRequest, "unknown_dir"},
		// Only the listing's own spelling of a path is accepted.
		{map[string]string{"dir": root + "/org/../alpha"}, http.StatusBadRequest, "unknown_dir"},
		{map[string]string{"dir": alpha + "/"}, http.StatusBadRequest, "unknown_dir"},
		{map[string]string{"dir": filepath.Join(root, "org", "beta", "src")}, http.StatusBadRequest, "unknown_dir"},
		{map[string]string{"dir": alpha, "query": "x"}, http.StatusBadRequest, "body"},
		{map[string]string{}, http.StatusBadRequest, "body"},
		{map[string]string{"query": "a\x1bb"}, http.StatusBadRequest, "query"},
		{map[string]string{"query": "a\nb"}, http.StatusBadRequest, "query"},
		{map[string]string{"query": "a\tb"}, http.StatusBadRequest, "query"},
		{map[string]string{"query": strings.Repeat("é", newSessionQueryRunes+1)}, http.StatusBadRequest, "query"},
		// Launcher subcommands would be dispatched, not resolved as projects.
		{map[string]string{"query": "version"}, http.StatusBadRequest, "query"},
		{map[string]string{"query": "HOOK"}, http.StatusBadRequest, "query"},
		{map[string]string{"query": "switch"}, http.StatusBadRequest, "query"},
		{map[string]string{"query": "setup"}, http.StatusBadRequest, "query"},
		{map[string]string{"query": "boom"}, http.StatusBadGateway, "launch"},
		// The failed launch released the lock.
		{map[string]string{"query": "after"}, http.StatusOK, ""},
	} {
		rec := remoteDo(t, h, http.MethodPost, "/api/remote/new", testRemoteToken, tc.body)
		if rec.Code != tc.status || remoteCode(t, rec) != tc.code {
			t.Errorf("%.40q: got %d %s, want %d %s", tc.body, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
	want := []string{alpha, "claudemux", maxQuery, "boom", "after"}
	if !reflect.DeepEqual(*launched, want) {
		t.Errorf("launched %v, want %v", *launched, want)
	}
}

func TestRemoteNewSessionEveryKnownSubcommandRejected(t *testing.T) {
	_, h, launched := newSessionRemote(t)
	for _, q := range append([]string{"switch", "setup"}, knownSubcommands...) {
		for _, spelled := range []string{q, strings.ToUpper(q)} {
			rec := remoteDo(t, h, http.MethodPost, "/api/remote/new", testRemoteToken, map[string]string{"query": spelled})
			if rec.Code != http.StatusBadRequest || remoteCode(t, rec) != "query" {
				t.Errorf("%q: got %d %s", spelled, rec.Code, rec.Body)
			}
		}
	}
	if len(*launched) != 0 {
		t.Errorf("launched %v", *launched)
	}
}

func TestRemoteNewSessionSymlinkedProject(t *testing.T) {
	root, linked := symlinkTree(t)
	_, h, launched := newSessionRemoteAt(t, root)
	for _, tc := range []struct {
		dir    string
		status int
	}{
		{linked, http.StatusOK},
		{filepath.Join(linked, "sub"), http.StatusBadRequest},
		{filepath.Join(root, "flink"), http.StatusBadRequest},
		{filepath.Join(root, "dangling"), http.StatusBadRequest},
	} {
		rec := remoteDo(t, h, http.MethodPost, "/api/remote/new", testRemoteToken, map[string]string{"dir": tc.dir})
		if rec.Code != tc.status {
			t.Errorf("%s: got %d %s, want %d", tc.dir, rec.Code, rec.Body, tc.status)
		}
	}
	if want := []string{linked}; !reflect.DeepEqual(*launched, want) {
		t.Errorf("launched %v, want %v", *launched, want)
	}
}

func TestRemoteNewSessionBadBodies(t *testing.T) {
	_, h, launched := newSessionRemote(t)
	auth := "Bearer " + testRemoteToken

	rec := remoteDoRaw(t, h, http.MethodPost, "/api/remote/new", auth, "{")
	if rec.Code != http.StatusBadRequest || remoteCode(t, rec) != "body" {
		t.Errorf("malformed: got %d %s", rec.Code, rec.Body)
	}

	big := `{"query":"` + strings.Repeat("x", 5000-len(`{"query":""}`)) + `"}`
	if len(big) != 5000 || !json.Valid([]byte(big)) {
		t.Fatalf("bad fixture: %d bytes", len(big))
	}
	rec = remoteDoRaw(t, h, http.MethodPost, "/api/remote/new", auth, big)
	var e remoteErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("oversized: %v in %s", err, rec.Body)
	}
	if rec.Code != http.StatusBadRequest || e.Code != "body" || e.Message != "request too large" {
		t.Errorf("oversized: got %d %+v", rec.Code, e)
	}

	if len(*launched) != 0 {
		t.Errorf("launched %v", *launched)
	}
}

func TestRemoteNewSessionAuthAndType(t *testing.T) {
	r, h, launched := newSessionRemote(t)
	body := `{"dir":"` + filepath.Join(r.projectDirs[0], "alpha") + `"}`

	rec := remoteDoRaw(t, h, http.MethodPost, "/api/remote/new", "", body)
	if rec.Code != http.StatusUnauthorized || remoteCode(t, rec) != "token" {
		t.Errorf("no token: got %d %s", rec.Code, rec.Body)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/remote/new", strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:5555"
	req.Host = "localhost:7474"
	req.Header.Set("Authorization", "Bearer "+testRemoteToken)
	req.Header.Set("Content-Type", "text/plain")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain: got %d %s", rec.Code, rec.Body)
	}

	if len(*launched) != 0 {
		t.Errorf("launched %v", *launched)
	}
}

func TestRemoteNewSessionOneAtATime(t *testing.T) {
	r, h, launched := newSessionRemote(t)
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	rec := remoteDo(t, h, http.MethodPost, "/api/remote/new", testRemoteToken, map[string]string{"query": "x"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "busy" {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if len(*launched) != 0 {
		t.Errorf("launched %v", *launched)
	}
}
