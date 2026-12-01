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
// mainDirtyProbeInterval while a worktree-marked session works outside a
// worktree, until the warning latches. Most sessions share a handful of main
// checkouts, so twenty heads meant twenty `git status` runs on the same few
// repos every five seconds: ~4 `git status` runs per second, each one
// rescanning the whole tree (~8 git execs/s in all, measured 2026-12-01; the
// rest were `git worktree list` and teardown-gate probes).
// The answer is the same for every head looking at a checkout, so a head that
// finds no recent answer runs git and writes the result to
// snapshotDir()/git-<hash>.json, and heads probing within the interval reuse
// it. There is no lock: heads that miss at the same moment may each run git.

// gitStatusClockSkew is how far in the future a shared answer may be stamped
// and still count. Beyond that the wall clock has stepped back, and trusting
// the entry would freeze every head on it until the clock caught up. Same
// idea as snapshotFutureSlack in tmuxsnap.go.
const gitStatusClockSkew = time.Second

// gitStatusFormatVersion is folded into the cache key. Bump it whenever
// mainStatusSnapshot's git arguments or output shape change: during a rollout
// old and new heads run side by side, and a head comparing its baseline with
// an answer of the other shape would see every line as new and latch a false
// warning.
const gitStatusFormatVersion = "1"

type gitStatusEntry struct {
	At     time.Time `json:"at"`
	Status string    `json:"status"`
}

func gitStatusCachePath(dir string) string {
	base := snapshotDir()
	if base == "" {
		return ""
	}
	// Clean the dir so trailing-slash spellings share an entry. An already-clean
	// path hashes as before, so this needs no gitStatusFormatVersion bump.
	sum := sha256.Sum256([]byte(gitStatusFormatVersion + "\x00" + filepath.Clean(dir)))
	return filepath.Join(base, "git-"+hex.EncodeToString(sum[:8])+".json")
}

// sharedMainStatus is mainStatusSnapshot, answered from a recent shared run
// (this head's or another's) younger than mainDirtyProbeInterval and not older
// than since. since is when the caller's baseline was taken: each head
// compares against its own baseline, and an answer from BEFORE that baseline
// could show a file someone cleaned up in between, which the comparison would
// then call new dirt. Both stamps are start times, so a run that overlaps the
// baseline counts as concurrent with it, which is nearly harmless: only a
// cleanup landing during the baseline's own scan can slip through. A fresh run
// is published for the others; a failed one never is.
func sharedMainStatus(ctx context.Context, dir string, since, now time.Time) (string, bool) {
	path := gitStatusCachePath(dir)
	if path != "" && dir != "" {
		if data, err := os.ReadFile(path); err == nil {
			var e gitStatusEntry
			if json.Unmarshal(data, &e) == nil && !e.At.Before(since) &&
				now.Sub(e.At) < mainDirtyProbeInterval && e.At.Sub(now) <= gitStatusClockSkew {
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
