package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSharedMainStatusReusesARecentRun(t *testing.T) {
	repo := gitRepoWithJunk(t)
	ctx := context.Background()
	start := time.Now()
	first, ok := sharedMainStatus(ctx, repo, start, start)
	if !ok || !strings.Contains(first, "junk.txt") {
		t.Fatalf("first run = %q, %v", first, ok)
	}
	// A new file the cached answer cannot know about: seeing it would mean
	// git ran again. "now" is pinned to the first run so a slow machine
	// cannot push the second call past the interval.
	if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if again, _ := sharedMainStatus(ctx, repo, start, start); again != first {
		t.Errorf("within the interval got %q, want the shared %q", again, first)
	}
	later, ok := sharedMainStatus(ctx, repo, start, time.Now().Add(mainDirtyProbeInterval))
	if !ok || !strings.Contains(later, "new.txt") {
		t.Errorf("past the interval got %q, want a fresh run showing new.txt", later)
	}
}

func writeGitStatusEntry(t *testing.T, repo string, at time.Time, status string) {
	t.Helper()
	path := gitStatusCachePath(repo)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	entry := `{"at":"` + at.Format(time.RFC3339Nano) + `","status":"` + status + `"}`
	if err := os.WriteFile(path, []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The lower bound is the baseline, not the process: an answer written after
// the head started but before its baseline was taken may list a file that
// was cleaned up in between, which the comparison would call new dirt.
func TestSharedMainStatusIgnoresAnswersOlderThanTheBaseline(t *testing.T) {
	repo := gitRepoWithJunk(t)
	processStart := time.Now()
	baselineAt := processStart.Add(2 * time.Second)
	writeGitStatusEntry(t, repo, processStart.Add(time.Second), "?? gone.txt")
	got, ok := sharedMainStatus(context.Background(), repo, baselineAt, baselineAt)
	if !ok || strings.Contains(got, "gone.txt") {
		t.Errorf("got %q: an answer from before this head's baseline must not be used", got)
	}
}

// A wall clock stepped back leaves an entry stamped in the future; trusting
// it would freeze every head on that one status until the clock caught up.
func TestSharedMainStatusIgnoresFutureDatedAnswers(t *testing.T) {
	repo := gitRepoWithJunk(t)
	now := time.Now()
	writeGitStatusEntry(t, repo, now.Add(time.Minute), "?? future.txt")
	got, ok := sharedMainStatus(context.Background(), repo, time.Time{}, now)
	if !ok || strings.Contains(got, "future.txt") {
		t.Errorf("got %q: an answer stamped in the future must not be used", got)
	}
}

func TestSharedMainStatusNeverPublishesAFailedRun(t *testing.T) {
	dir := t.TempDir()
	if got, ok := sharedMainStatus(context.Background(), dir, time.Time{}, time.Now()); ok {
		t.Fatalf("status of a non-repo = %q, ok; want a failure", got)
	}
	path := gitStatusCachePath(dir)
	if path == "" {
		t.Fatal("no cache path: the test needs sharing on")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("a failed run left %s behind (stat err %v)", path, err)
	}
}
