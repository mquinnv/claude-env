package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// snapFixture is a batched read with two sessions: $1 (s1) holds the head
// %1, its claude pane %2 and a dead pane %3; $2 (s2) holds %4.
const snapFixture = "F\ts1\t100\tidle\t1\t\n" +
	"F\ts2\t200\tthinking\t\ts1\n" +
	"L\ts1\t100\t\t\t🦊\tfox\n" +
	"L\ts2\t200\ts1\t100\t🐻\tbear\n" +
	"C\tconducting 1796140000\n" +
	"C\tconducting 1796140000\n" +
	"P\t%1\t$1\ts1\t0\t@1\tclaudemux-head\t1\twaiting on s2\ts2\t200\t1\t/Users/me/proj\n" +
	"P\t%2\t$1\ts1\t0\t@1\tclaude\t1\twaiting on s2\ts2\t200\t1\t/Users/me/with space\tand tab\n" +
	"P\t%3\t$1\ts1\t1\t@2\tzsh\t\t\t\t\t\t/tmp\n" +
	"P\t%4\t$2\ts2\t0\t@3\tclaude\t\t\t\t\t\t/Users/me/other\n" +
	"stray line from a value with a newline\n"

func TestParseSnapshotAnswersOneHead(t *testing.T) {
	hp := parseSnapshot(snapFixture).forPane("%1")
	if !hp.ok {
		t.Fatal("forPane(%1) not ok")
	}
	wantListing := "%1 @1 claudemux-head /Users/me/proj\n%2 @1 claude /Users/me/with space\tand tab\n"
	if hp.listing != wantListing {
		t.Errorf("listing = %q, want %q (own session, live panes only, path intact)", hp.listing, wantListing)
	}
	if hp.conduct != "conducting 1796140000" {
		t.Errorf("conduct = %q", hp.conduct)
	}
	want := deferMark{Raw: "1", Reason: "waiting on s2", Link: deferLink{On: "s2", Created: "200"}, Seen: true}
	if hp.mark != want {
		t.Errorf("mark = %+v, want %+v", hp.mark, want)
	}
	if hp.sessionName != "s1" {
		t.Errorf("sessionName = %q", hp.sessionName)
	}
	if len(hp.fleet) != 2 || hp.fleet[1].Name != "s2" || hp.fleet[1].State != "thinking" {
		t.Errorf("fleet = %+v", hp.fleet)
	}
	if len(hp.lineage) != 0 {
		t.Errorf("s1 is a root, lineage = %+v", hp.lineage)
	}

	child := parseSnapshot(snapFixture).forPane("%4")
	if len(child.lineage) != 1 || child.lineage[0].Session != "s1" {
		t.Errorf("s2's lineage = %+v, want [s1]", child.lineage)
	}
	if child.mark != (deferMark{}) {
		t.Errorf("s2's unset mark = %+v, want zero", child.mark)
	}
	if child.listing != "%4 @3 claude /Users/me/other\n" {
		t.Errorf("s2 listing = %q", child.listing)
	}
}

func TestParseSnapshotUnknownPaneIsAFailedRead(t *testing.T) {
	if hp := parseSnapshot(snapFixture).forPane("%99"); hp.ok {
		t.Errorf("a pane the snapshot never saw must read as a failure, got %+v", hp)
	}
	if hp := parseSnapshot("").forPane("%1"); hp.ok {
		t.Error("an empty snapshot must read as a failure")
	}
}

// pollHarness isolates the election and stubs tmux, counting execs.
func pollHarness(t *testing.T) (dir, key string, execs *int) {
	t.Helper()
	dir = t.TempDir()
	t.Setenv("TMUX", filepath.Join(dir, "sock")+",1,0")
	oldDir, oldRun := snapshotDir, runSnapshotTmux
	n := 0
	snapshotDir = func() string { return dir }
	runSnapshotTmux = func(context.Context) (string, error) { n++; return snapFixture, nil }
	resetPoller := func() {
		pollerState.mu.Lock()
		if pollerState.lockFD != nil {
			pollerState.lockFD.Close()
		}
		pollerState.leader, pollerState.lockFD = false, nil
		pollerState.mu.Unlock()
	}
	resetPoller()
	lastLocalTmuxWrite.Store(0)
	t.Cleanup(func() {
		resetPoller()
		snapshotDir, runSnapshotTmux = oldDir, oldRun
		lastLocalTmuxWrite.Store(0)
	})
	return dir, snapshotKey(), &n
}

// holdLock takes the poll lock on a separate open file, the way another head
// process would. flock locks belong to the open file, so this process's own
// tryLead then loses the election just as a second head would.
func holdLock(t *testing.T, dir, key string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, key+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
}

func TestSharedPollLeaderPublishes(t *testing.T) {
	dir, key, execs := pollHarness(t)
	for i := 0; i < 3; i++ {
		if hp := sharedPoll(context.Background(), "%1"); !hp.ok {
			t.Fatal("leader poll failed")
		}
	}
	if *execs != 3 {
		t.Errorf("leader ran %d execs over 3 polls, want 3 (one per poll)", *execs)
	}
	if _, ok := readSnapshot(dir, key); !ok {
		t.Error("leader did not publish a snapshot")
	}
}

func TestSharedPollFollowerReadsSnapshot(t *testing.T) {
	dir, key, execs := pollHarness(t)
	holdLock(t, dir, key)
	writeSnapshot(dir, key, tmuxSnapshot{At: time.Now(), Out: snapFixture})
	for _, pane := range []string{"%1", "%2", "%4"} {
		if hp := sharedPoll(context.Background(), pane); !hp.ok {
			t.Fatalf("follower poll for %s failed", pane)
		}
	}
	if *execs != 0 {
		t.Errorf("followers ran %d execs with a fresh snapshot, want 0", *execs)
	}
}

func TestSharedPollFollowerFallsBack(t *testing.T) {
	cases := []struct {
		name  string
		setup func(dir, key string)
	}{
		{"no snapshot yet", func(string, string) {}},
		{"stale snapshot", func(dir, key string) {
			writeSnapshot(dir, key, tmuxSnapshot{At: time.Now().Add(-2 * snapshotMaxAge), Out: snapFixture})
		}},
		{"snapshot predates own write", func(dir, key string) {
			writeSnapshot(dir, key, tmuxSnapshot{At: time.Now().Add(-time.Second), Out: snapFixture})
			noteTmuxWrite()
		}},
		{"pane newer than snapshot", func(dir, key string) {
			writeSnapshot(dir, key, tmuxSnapshot{At: time.Now(), Out: strings.ReplaceAll(snapFixture, "%1\t", "%9\t")})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, key, execs := pollHarness(t)
			holdLock(t, dir, key)
			tc.setup(dir, key)
			if hp := sharedPoll(context.Background(), "%1"); !hp.ok {
				t.Fatal("fallback poll failed")
			}
			if *execs != 1 {
				t.Errorf("fallback ran %d execs, want exactly 1", *execs)
			}
		})
	}
}

func TestSharedPollTakesOverWhenLeaderExits(t *testing.T) {
	dir, key, execs := pollHarness(t)
	f, err := os.OpenFile(filepath.Join(dir, key+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	writeSnapshot(dir, key, tmuxSnapshot{At: time.Now(), Out: snapFixture})
	sharedPoll(context.Background(), "%1")
	if *execs != 0 {
		t.Fatalf("follower execed %d times", *execs)
	}
	f.Close() // the old poller exits; the kernel drops its lock
	sharedPoll(context.Background(), "%1")
	if *execs != 1 || !pollerState.leader {
		t.Errorf("after the leader left: execs=%d leader=%v, want 1/true", *execs, pollerState.leader)
	}
}

// TestSnapshotArgsAgainstRealTmux runs the batched read on a private tmux
// server and checks every derived answer against the individual commands it
// replaces, so the format strings cannot drift from what tmux prints.
func TestSnapshotArgsAgainstRealTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	sock := filepath.Join(t.TempDir(), "s")
	tm := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("tmux", append([]string{"-S", sock}, args...)...)
		cmd.Env = append(os.Environ(), "TMUX=")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	tm("-f", "/dev/null", "new-session", "-d", "-s", "alpha", "-x", "80", "-y", "24", "sleep 600")
	t.Cleanup(func() { exec.Command("tmux", "-S", sock, "kill-server").Run() })
	tm("split-window", "-t", "alpha", "sleep 600")
	tm("new-session", "-d", "-s", "beta", "sleep 600")
	tm("set-option", "-g", conductOption, "conducting 42")
	tm("set-option", "-t", "beta", parentOption, "alpha")
	self := strings.TrimSpace(tm("display-message", "-p", "-t", "alpha:0.0", "#{pane_id}"))
	tm("set-option", "-p", "-t", self, deferOption, "1")
	tm("set-option", "-p", "-t", self, deferReasonOption, "a reason")

	out := tm(snapshotArgs()...)
	hp := parseSnapshot(out).forPane(self)
	if !hp.ok {
		t.Fatalf("forPane(%s) failed on:\n%s", self, out)
	}
	if want := tm("list-panes", "-s", "-t", self, "-f", "#{==:#{pane_dead},0}",
		"-F", "#{pane_id} #{window_id} #{pane_current_command} #{pane_current_path}"); hp.listing != want {
		t.Errorf("listing = %q, list-panes says %q", hp.listing, want)
	}
	if want := strings.TrimSpace(tm("show-option", "-gqv", conductOption)); hp.conduct != want {
		t.Errorf("conduct = %q, show-option says %q", hp.conduct, want)
	}
	if want := parseDeferMark(tm("display-message", "-p", "-t", self, deferMarkFormat())); hp.mark != want {
		t.Errorf("mark = %+v, display-message says %+v", hp.mark, want)
	}
	if hp.sessionName != "alpha" {
		t.Errorf("sessionName = %q", hp.sessionName)
	}
	if want := parseFleet(tm("list-sessions", "-F", fleetFormat)); len(hp.fleet) != len(want) {
		t.Errorf("fleet = %+v, list-sessions says %+v", hp.fleet, want)
	}
}
