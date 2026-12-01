package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// The main-dirty probe runs `git status` on the session's main checkout every
// mainDirtyProbeInterval, for as long as the session works outside a
// worktree. Most sessions share a handful of main checkouts, so twenty heads
// meant twenty `git status` runs on the same few repos every five seconds
// (~8 git execs/s measured 2026-12-01), each one rescanning the whole tree.
// The answer is the same for every head looking at a checkout, so the first
// head to need it runs git and leaves the result here for the others.

// headStart bounds which shared answers a head may use. Each head compares
// against the baseline it took at startup, and an answer from BEFORE that
// baseline could show a file someone cleaned up in between, which the
// comparison would then call new dirt.
var headStart = time.Now()

type gitStatusEntry struct {
	At     time.Time `json:"at"`
	Status string    `json:"status"`
}

func gitStatusCachePath(dir string) string {
	base := snapshotDir()
	if base == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(dir))
	return filepath.Join(base, "git-"+hex.EncodeToString(sum[:8])+".json")
}

// sharedMainStatus is mainStatusSnapshot, answered from another head's run when
// that run is newer than mainDirtyProbeInterval and than this head's start. A
// fresh run is published for the others; a failed one never is.
func sharedMainStatus(ctx context.Context, dir string, now time.Time) (string, bool) {
	path := gitStatusCachePath(dir)
	if path != "" && dir != "" {
		if data, err := os.ReadFile(path); err == nil {
			var e gitStatusEntry
			if json.Unmarshal(data, &e) == nil && !e.At.Before(headStart) &&
				now.Sub(e.At) < mainDirtyProbeInterval {
				return e.Status, true
			}
		}
	}
	at := time.Now()
	status, ok := mainStatusSnapshot(ctx, dir)
	if !ok || path == "" {
		return status, ok
	}
	if data, err := json.Marshal(gitStatusEntry{At: at, Status: status}); err == nil {
		if os.MkdirAll(filepath.Dir(path), 0o700) == nil {
			if tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*"); err == nil {
				_, werr := tmp.Write(data)
				if cerr := tmp.Close(); werr != nil || cerr != nil || os.Rename(tmp.Name(), path) != nil {
					os.Remove(tmp.Name())
				}
			}
		}
	}
	return status, ok
}
