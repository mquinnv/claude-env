package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// projectTree builds root/{alpha(git), org/{beta(git), gamma}, .hidden, file}
// and a second root nested inside the first.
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

func TestListRemoteProjects(t *testing.T) {
	root, nested := projectTree(t)
	got := listRemoteProjects([]string{root, nested, filepath.Join(root, "missing")})
	var paths []string
	for _, p := range got {
		paths = append(paths, p.Path)
	}
	want := []string{
		filepath.Join(root, "alpha"),
		filepath.Join(root, "org"),
		filepath.Join(root, "org", "beta"),
		filepath.Join(root, "org", "gamma"),
	}
	// beta and gamma are reachable from both roots; they are listed once,
	// under the first, and a git checkout's own children (beta/src) are not
	// projects.
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
	if got[2].Group != tildePath(nested) {
		t.Errorf("beta group = %q, want %q", got[2].Group, tildePath(nested))
	}
}

func newSessionRemote(t *testing.T) (*webRemote, http.Handler, *[]string) {
	t.Helper()
	r, _, h := newTestRemote(t, testFleet(), nil)
	root, _ := projectTree(t)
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
	if len(v.Projects) != 4 || len(v.Roots) != 1 || v.Roots[0] != tildePath(r.projectDirs[0]) {
		t.Fatalf("view = %+v", v)
	}
}

func TestRemoteNewSession(t *testing.T) {
	r, h, launched := newSessionRemote(t)
	alpha := filepath.Join(r.projectDirs[0], "alpha")

	rec := remoteDo(t, h, http.MethodPost, "/api/remote/new", testRemoteToken, map[string]string{"dir": alpha})
	if rec.Code != http.StatusOK {
		t.Fatalf("dir: got %d %s", rec.Code, rec.Body)
	}
	var out struct{ Name string }
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.Name != "new-sess" {
		t.Errorf("name = %q", out.Name)
	}

	rec = remoteDo(t, h, http.MethodPost, "/api/remote/new", testRemoteToken, map[string]string{"query": "claudemux"})
	if rec.Code != http.StatusOK {
		t.Fatalf("query: got %d %s", rec.Code, rec.Body)
	}

	for _, tc := range []struct {
		body   map[string]string
		status int
		code   string
	}{
		{map[string]string{"dir": "/etc"}, http.StatusBadRequest, "unknown_dir"},
		{map[string]string{"dir": filepath.Join(r.projectDirs[0], ".hidden")}, http.StatusBadRequest, "unknown_dir"},
		{map[string]string{"dir": alpha, "query": "x"}, http.StatusBadRequest, "body"},
		{map[string]string{}, http.StatusBadRequest, "body"},
		{map[string]string{"query": "a\x1bb"}, http.StatusBadRequest, "query"},
		{map[string]string{"query": "boom"}, http.StatusBadGateway, "launch"},
	} {
		rec := remoteDo(t, h, http.MethodPost, "/api/remote/new", testRemoteToken, tc.body)
		if rec.Code != tc.status || remoteCode(t, rec) != tc.code {
			t.Errorf("%v: got %d %s, want %d %s", tc.body, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
	want := []string{alpha, "claudemux", "boom"}
	if !reflect.DeepEqual(*launched, want) {
		t.Errorf("launched %v, want %v", *launched, want)
	}
}

func TestRemoteNewSessionOneAtATime(t *testing.T) {
	r, h, _ := newSessionRemote(t)
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	rec := remoteDo(t, h, http.MethodPost, "/api/remote/new", testRemoteToken, map[string]string{"query": "x"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "busy" {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
}
