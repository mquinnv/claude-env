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
	first, ok := sharedMainStatus(ctx, repo, time.Now())
	if !ok || !strings.Contains(first, "junk.txt") {
		t.Fatalf("first run = %q, %v", first, ok)
	}
	// A new file the cached answer cannot know about: seeing it would mean
	// git ran again.
	if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if again, _ := sharedMainStatus(ctx, repo, time.Now()); again != first {
		t.Errorf("within the interval got %q, want the shared %q", again, first)
	}
	later, ok := sharedMainStatus(ctx, repo, time.Now().Add(mainDirtyProbeInterval))
	if !ok || !strings.Contains(later, "new.txt") {
		t.Errorf("past the interval got %q, want a fresh run showing new.txt", later)
	}
}

func TestSharedMainStatusIgnoresAnswersOlderThanTheHead(t *testing.T) {
	repo := gitRepoWithJunk(t)
	path := gitStatusCachePath(repo)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	stale := `{"at":"` + headStart.Add(-time.Second).Format(time.RFC3339Nano) + `","status":"?? gone.txt"}`
	if err := os.WriteFile(path, []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok := sharedMainStatus(context.Background(), repo, headStart)
	if !ok || strings.Contains(got, "gone.txt") {
		t.Errorf("got %q: an answer from before this head's baseline must not be used", got)
	}
}
