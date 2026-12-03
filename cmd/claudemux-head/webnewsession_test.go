package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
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
	// "B" < "a" byte-wise, so only a case-insensitive sort yields a, B, c.
	for _, d := range []string{"B", "a", "c"} {
		if err := os.MkdirAll(filepath.Join(root, d, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var names []string
	for _, p := range listRemoteProjects([]string{root}) {
		names = append(names, p.Name)
	}
	if want := []string{"a", "B", "c"}; !reflect.DeepEqual(names, want) {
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
// $FAKE_CLAUDEMUX_MODE. The sleeping modes touch $FAKE_CLAUDEMUX_MARKER once
// they have printed, so a test can wait for that before cancelling.
// sleepchild leaves a child holding stdout and stderr, as the real bash
// launcher can, so killing the script alone doesn't close the pipes.
// okchild prints a name and exits 0 but leaves such a child behind.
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
sleepnoisy) printf 'starting\n' >&2; : > "$FAKE_CLAUDEMUX_MARKER"; exec sleep 5 ;;
sleepchild) printf 'starting\n' >&2; sleep 5 & : > "$FAKE_CLAUDEMUX_MARKER"; wait ;;
okchild) printf 'noise\nsess-name\n'; sleep 5 & exit 0 ;;
*) printf 'noise\nsess-name\n' ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "claudemux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_CLAUDEMUX_ARGS", argsFile)
	t.Setenv("FAKE_CLAUDEMUX_MARKER", filepath.Join(dir, "marker"))
	return argsFile
}

// waitForMarker blocks until the fake launcher has touched its marker file.
// It may run off the test goroutine, so it reports failure as an error.
func waitForMarker() error {
	marker := os.Getenv("FAKE_CLAUDEMUX_MARKER")
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(marker); err == nil {
			return nil
		}
	}
	return errors.New("the fake launcher never touched its marker")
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

}

// A launcher that can't be run at all (not on PATH) must be told apart from
// one that ran and failed: nothing can have started.
func TestLaunchSessionLauncherNotFound(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := launchSession(context.Background(), "x")
	if !errors.Is(err, errLauncherNotRun) {
		t.Fatalf("err = %v, want it to wrap errLauncherNotRun", err)
	}
}

// A launcher whose child outlives it keeps the output pipes open after the
// kill; launchSession must still return soon after its deadline, not when
// the child exits 5s later.
func TestLaunchSessionDeadlineWithLingeringChild(t *testing.T) {
	fakeLauncher(t)
	t.Setenv("FAKE_CLAUDEMUX_MODE", "sleepchild")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := launchSession(ctx, "x")
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("took %v; the lingering child's pipes held launchSession past its deadline", d)
	}
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("err = %v, want one saying it timed out", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v does not wrap context.DeadlineExceeded", err)
	}
}

// A launcher that exits 0 but leaves a child holding its pipes has started
// the session: once WaitDelay gives up on the pipes, launchSession returns
// the name it printed rather than an error, and doesn't wait out the child.
func TestLaunchSessionSuccessWithLingeringChild(t *testing.T) {
	fakeLauncher(t)
	t.Setenv("FAKE_CLAUDEMUX_MODE", "okchild")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	name, err := launchSession(ctx, "x")
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("took %v; the lingering child's pipes held launchSession", d)
	}
	if err != nil || name != "sess-name" {
		t.Errorf("launchSession = %q, %v; want sess-name, nil", name, err)
	}
}

func TestLaunchSessionDeadlineAndCancelWording(t *testing.T) {
	fakeLauncher(t)
	t.Setenv("FAKE_CLAUDEMUX_MODE", "sleepnoisy")

	// A deadline can't wait for the marker, so this one leaves sh ample
	// time to print the stderr line the message must end with.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := launchSession(ctx, "x")
	if err == nil {
		t.Fatal("deadline: no error")
	}
	for _, want := range []string{"timed out", "a session may still have started"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("deadline: err = %q, want it to contain %q", err, want)
		}
	}
	if !strings.HasSuffix(err.Error(), " (starting)") {
		t.Errorf("deadline: err = %q, want it to end with the launcher's last stderr line", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("deadline: err = %v does not wrap context.DeadlineExceeded", err)
	}

	if err := os.Remove(os.Getenv("FAKE_CLAUDEMUX_MARKER")); err != nil {
		t.Fatal(err)
	}
	cctx, ccancel := context.WithCancel(context.Background())
	defer ccancel()
	markerErr := make(chan error, 1)
	go func() {
		markerErr <- waitForMarker()
		ccancel()
	}()
	_, err = launchSession(cctx, "x")
	if merr := <-markerErr; merr != nil {
		t.Fatal(merr)
	}
	if err == nil {
		t.Fatal("cancel: no error")
	}
	for _, want := range []string{"cancelled", "a session may still have started"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("cancel: err = %q, want it to contain %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "timed out") {
		t.Errorf("cancel: err = %q says timed out", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancel: err = %v does not wrap context.Canceled", err)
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
		// Surrounding whitespace is trimmed before either check.
		{map[string]string{"query": " version "}, http.StatusBadRequest, "query"},
		{map[string]string{"query": "  proj  "}, http.StatusOK, ""},
		{map[string]string{"query": "boom"}, http.StatusBadGateway, "launch"},
		// The failed launch released the lock.
		{map[string]string{"query": "after"}, http.StatusOK, ""},
	} {
		rec := remoteDo(t, h, http.MethodPost, "/api/remote/new", testRemoteToken, tc.body)
		if rec.Code != tc.status || remoteCode(t, rec) != tc.code {
			t.Errorf("%.40q: got %d %s, want %d %s", tc.body, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
	want := []string{alpha, "claudemux", maxQuery, "proj", "boom", "after"}
	if !reflect.DeepEqual(*launched, want) {
		t.Errorf("launched %v, want %v", *launched, want)
	}

	// A launch failure carries the launcher's reason through to the page.
	rec = remoteDo(t, h, http.MethodPost, "/api/remote/new", testRemoteToken, map[string]string{"query": "boom"})
	var e remoteErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("boom: %v in %s", err, rec.Body)
	}
	if rec.Code != http.StatusBadGateway || e.Code != "launch" ||
		!strings.Contains(e.Message, "couldn't start the session") || !strings.Contains(e.Message, "no project matches boom") ||
		!strings.Contains(e.Message, "check the list") {
		t.Errorf("boom: got %d %+v", rec.Code, e)
	}
}

func TestRemoteNewSessionLaunchTimeout(t *testing.T) {
	r, h, _ := newSessionRemote(t)
	r.launch = func(ctx context.Context, q string) (string, error) {
		return "", fmt.Errorf("claudemux -d timed out: %w", context.DeadlineExceeded)
	}
	rec := remoteDo(t, h, http.MethodPost, "/api/remote/new", testRemoteToken, map[string]string{"query": "x"})
	if rec.Code != http.StatusGatewayTimeout || remoteCode(t, rec) != "launch_timeout" {
		t.Errorf("got %d %s, want 504 launch_timeout", rec.Code, rec.Body)
	}
}

func TestRemoteNewSessionLauncherMissing(t *testing.T) {
	r, h, _ := newSessionRemote(t)
	r.launch = func(ctx context.Context, q string) (string, error) {
		return "", fmt.Errorf("%w: boom", errLauncherNotRun)
	}
	rec := remoteDo(t, h, http.MethodPost, "/api/remote/new", testRemoteToken, map[string]string{"query": "x"})
	if rec.Code != http.StatusBadGateway || remoteCode(t, rec) != "launcher_missing" {
		t.Fatalf("got %d %s, want 502 launcher_missing", rec.Code, rec.Body)
	}
	// Nothing started, so the page must not send the user off to the list.
	if strings.Contains(rec.Body.String(), "check the list") {
		t.Errorf("body = %s, should not say to check the list", rec.Body)
	}
}

// The launch must not be cancelled when the phone drops the request: it
// runs on a context detached from the request's, with its own deadline.
func TestRemoteNewSessionOutlivesRequest(t *testing.T) {
	r, h, _ := newSessionRemote(t)
	reqCtx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()

	started := make(chan struct{})
	type seen struct {
		err      error
		deadline time.Time
		ok       bool
	}
	got := make(chan seen, 1)
	r.launch = func(ctx context.Context, q string) (string, error) {
		close(started)
		<-reqCtx.Done()
		dl, ok := ctx.Deadline()
		got <- seen{ctx.Err(), dl, ok}
		return "new-sess", nil
	}

	body := `{"dir":"` + filepath.Join(r.projectDirs[0], "alpha") + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/remote/new", strings.NewReader(body)).WithContext(reqCtx)
	req.RemoteAddr = "127.0.0.1:5555"
	req.Host = "localhost:7474"
	req.Header.Set("Authorization", "Bearer "+testRemoteToken)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(rec, req)
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("launch never started")
	}
	cancelReq()
	var s seen
	select {
	case s = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("launch never returned")
	}
	<-done
	if s.err != nil {
		t.Errorf("launch ctx err = %v after the request was cancelled, want nil", s.err)
	}
	if !s.ok {
		t.Error("launch ctx has no deadline")
	} else if limit := time.Now().Add(swLaunchTimeout); s.deadline.After(limit) {
		t.Errorf("launch deadline %v is later than now+swLaunchTimeout %v", s.deadline, limit)
	}
}

// The server's WriteTimeout is shorter than a launch; handleNew extends the
// write deadline for its own response, so a slow launch still gets its
// answer back. Without the extension the 400ms launch outlasts the 100ms
// WriteTimeout and the server's write fails, so the client gets no response.
func TestRemoteNewSessionExtendsWriteDeadline(t *testing.T) {
	r, h, _ := newSessionRemote(t)
	r.launch = func(ctx context.Context, q string) (string, error) {
		time.Sleep(400 * time.Millisecond)
		return "new-sess", nil
	}
	srv := httptest.NewUnstartedServer(h)
	srv.Config.WriteTimeout = 100 * time.Millisecond
	srv.Start()
	defer srv.Close()

	// The server listens on 127.0.0.1, so the guard sees a loopback
	// RemoteAddr and an IP-literal Host, both allowed.
	body := `{"dir":"` + filepath.Join(r.projectDirs[0], "alpha") + `"}`
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/remote/new", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testRemoteToken)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST: %v (was the write deadline extended?)", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("got %d %s", resp.StatusCode, raw)
	}
	var out struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Name != "new-sess" {
		t.Errorf("body = %s (%v), want name new-sess", raw, err)
	}
}

func TestRemoteProjectsRootErrors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permissions")
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads any directory")
	}
	r, h, _ := newSessionRemote(t)
	locked := t.TempDir()
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	r.projectDirs = append(r.projectDirs, locked)

	rec := remoteDo(t, h, http.MethodGet, "/api/remote/projects", testRemoteToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	var v struct {
		RootErrors []string        `json:"root_errors"`
		Projects   []remoteProject `json:"projects"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if want := []string{tildePath(locked) + ": permission denied"}; !reflect.DeepEqual(v.RootErrors, want) {
		t.Errorf("root_errors = %q, want %q", v.RootErrors, want)
	}
	if len(v.Projects) == 0 {
		t.Error("the readable root's projects are missing")
	}

	// With every root readable, root_errors is left out, and a root that
	// doesn't exist counts as readable: it is normal and stays silent.
	root := r.projectDirs[0]
	r.projectDirs = []string{root, filepath.Join(root, "missing")}
	rec = remoteDo(t, h, http.MethodGet, "/api/remote/projects", testRemoteToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("missing root: got %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "root_errors") {
		t.Errorf("no failing roots: body %s mentions root_errors", rec.Body)
	}
	v.Projects = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(root, "alpha"),
		filepath.Join(root, "org"),
		filepath.Join(root, "org", "beta"),
		filepath.Join(root, "org", "gamma"),
	}
	if got := projectPaths(v.Projects); !reflect.DeepEqual(got, want) {
		t.Errorf("missing root: projects = %v, want the readable root's %v", got, want)
	}
}

// A root that is a regular file can't be listed but is neither missing nor
// forbidden; it is reported as unreadable.
func TestRemoteProjectsRootNotADirectory(t *testing.T) {
	r, h, _ := newSessionRemote(t)
	file := filepath.Join(r.projectDirs[0], "file")
	r.projectDirs = append(r.projectDirs, file)
	rec := remoteDo(t, h, http.MethodGet, "/api/remote/projects", testRemoteToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	var v remoteProjectsView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if want := []string{tildePath(file) + ": unreadable"}; !reflect.DeepEqual(v.RootErrors, want) {
		t.Errorf("root_errors = %q, want %q", v.RootErrors, want)
	}
}

// newWebRemote takes its project roots from the config, as a copy, and
// launches with launchSession; the other tests overwrite both.
func TestNewWebRemoteLaunchWiring(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "alpha", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig()
	cfg.Launch.ProjectDirs = []string{root}
	fleet := testFleet()
	r := newWebRemote(fleet, cfg, testRemoteToken, nil)
	h := webHandlerWith(fleet, webAllow{}, nil, func(mux *http.ServeMux) { r.register(mux, nil) })
	cfg.Launch.ProjectDirs[0] = t.TempDir()

	if r.launch == nil {
		t.Fatal("launch is nil")
	}
	if reflect.ValueOf(r.launch).Pointer() != reflect.ValueOf(launchSession).Pointer() {
		t.Error("launch is not launchSession")
	}
	rec := remoteDo(t, h, http.MethodGet, "/api/remote/projects", testRemoteToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	var v remoteProjectsView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Projects) != 1 || v.Projects[0].Name != "alpha" {
		t.Errorf("projects = %+v, want just alpha (is the config's slice aliased?)", v.Projects)
	}
}

func TestRemoteProjectsNoRoots(t *testing.T) {
	r, h, _ := newSessionRemote(t)
	r.projectDirs = nil
	rec := remoteDo(t, h, http.MethodGet, "/api/remote/projects", testRemoteToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"projects":[]`) {
		t.Errorf(`body = %s, want "projects":[]`, rec.Body)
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

// A second launch while the first is still running is refused with 409
// busy, not queued; the first still completes.
func TestRemoteNewSessionOneAtATime(t *testing.T) {
	r, h, _ := newSessionRemote(t)
	started := make(chan string, 2)
	release := make(chan struct{})
	r.launch = func(ctx context.Context, q string) (string, error) {
		started <- q
		<-release
		return "new-sess", nil
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		first <- remoteDoRaw(t, h, http.MethodPost, "/api/remote/new", "Bearer "+testRemoteToken, `{"query":"a"}`)
	}()
	select {
	case q := <-started:
		if q != "a" {
			close(release)
			t.Fatalf("first launch got query %q", q)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("the first launch never started")
	}

	rec := remoteDo(t, h, http.MethodPost, "/api/remote/new", testRemoteToken, map[string]string{"query": "b"})
	close(release)
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "busy" {
		t.Errorf("second launch: got %d %s, want 409 busy", rec.Code, rec.Body)
	}

	select {
	case rec := <-first:
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "new-sess") {
			t.Errorf("first launch: got %d %s", rec.Code, rec.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the first launch never finished")
	}
	select {
	case q := <-started:
		t.Errorf("the busy request launched %q", q)
	default:
	}
}

// The page branches on the new-session error codes, so each must be both
// emitted by webnewsession.go and compared against by the page. ("busy" is
// emitted too, but the page shows it through the generic error toast; the
// bare word also appears in unrelated page code, so it isn't checked here.)
func TestRemoteNewSessionPageAndServerAgreeOnCodes(t *testing.T) {
	page := string(webRemoteHTML)
	src, err := os.ReadFile("webnewsession.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"launch_timeout", "unknown_dir", "launcher_missing"} {
		if !regexp.MustCompile(`\bcode\s*===\s*'` + code + `'`).MatchString(page) {
			t.Errorf("the page never checks for code %q", code)
		}
		if !strings.Contains(string(src), `"`+code+`"`) {
			t.Errorf("webnewsession.go never emits code %q", code)
		}
	}
	if !strings.Contains(string(src), `"busy"`) {
		t.Error(`webnewsession.go never emits code "busy"`)
	}
}

// The page's fetch timeout must outlast the longest the server can take to
// answer /api/remote/new: its write deadline (swLaunchTimeout plus the
// margin in webnewsession.go), plus the WaitDelay launchSession may run past
// its context deadline. Otherwise the page gives up on a launch that is
// still going to answer.
func TestRemoteNewSessionPageTimeoutExceedsServerBudget(t *testing.T) {
	m := regexp.MustCompile(`NEW_TIMEOUT_MS\s*=\s*(\d+)`).FindStringSubmatch(string(webRemoteHTML))
	if m == nil {
		t.Fatal("the page has no NEW_TIMEOUT_MS")
	}
	pageMS, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile("webnewsession.go")
	if err != nil {
		t.Fatal(err)
	}
	mm := regexp.MustCompile(`swLaunchTimeout\s*\+\s*(\d+)\s*\*\s*time\.Second`).FindStringSubmatch(string(src))
	if mm == nil {
		t.Fatal("webnewsession.go has no `swLaunchTimeout + N*time.Second` write deadline")
	}
	margin, err := strconv.Atoi(mm[1])
	if err != nil {
		t.Fatal(err)
	}
	budget := swLaunchTimeout + time.Duration(margin)*time.Second + swLaunchWaitDelay
	if page := time.Duration(pageMS) * time.Millisecond; page <= budget {
		t.Errorf("NEW_TIMEOUT_MS = %v, want more than the server's budget %v", page, budget)
	}
}
