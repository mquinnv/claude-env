package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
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
	hp := parseSnapshot(snapFixture).forPane("%1", "")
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

	child := parseSnapshot(snapFixture).forPane("%4", "")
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
	if hp := parseSnapshot(snapFixture).forPane("%99", ""); hp.ok {
		t.Errorf("a pane the snapshot never saw must read as a failure, got %+v", hp)
	}
	if hp := parseSnapshot("").forPane("%1", ""); hp.ok {
		t.Error("an empty snapshot must read as a failure")
	}
}

// snapFixtureGrouped has session $5 (g1) and its grouped twin $6 (g2, made by
// `tmux new -t g1`) sharing window @7, so list-panes -a prints %5 once per
// session. $8 (g3) holds an unrelated pane. Only g2 sets a defer mark.
const snapFixtureGrouped = "F\tg1\t500\tidle\t1\t\n" +
	"F\tg2\t600\tidle\t1\t\n" +
	"F\tg3\t700\tidle\t1\t\n" +
	"L\tg1\t500\t\t\t\t\n" +
	"L\tg2\t600\t\t\t\t\n" +
	"L\tg3\t700\t\t\t\t\n" +
	"P\t%5\t$5\tg1\t0\t@7\tclaude\t\t\t\t\t\t/a\n" +
	"P\t%5\t$6\tg2\t0\t@7\tclaude\t1\tgrouped\tg3\t700\t\t/a\n" +
	"P\t%6\t$8\tg3\t0\t@9\tzsh\t\t\t\t\t\t/b\n"

// A pane in a window linked into two sessions answers from the session this
// head was started in ($TMUX's third field), not whichever row came first.
func TestForPanePrefersOwnSessionForLinkedPane(t *testing.T) {
	snap := parseSnapshot(snapFixtureGrouped)
	hp := snap.forPane("%5", "$6")
	if !hp.ok || hp.sessionName != "g2" || hp.mark.Raw != "1" {
		t.Errorf("forPane(%%5, $6) = session %q mark %+v, want g2's row", hp.sessionName, hp.mark)
	}
	if hp.listing != "%5 @7 claude /a\n" {
		t.Errorf("listing = %q", hp.listing)
	}
	if hp := snap.forPane("%5", "$5"); hp.sessionName != "g1" || hp.mark.Raw != "" {
		t.Errorf("forPane(%%5, $5) = session %q mark %+v, want g1's row", hp.sessionName, hp.mark)
	}
	// No preference, or one the pane is not in: the first row, as before.
	for _, pref := range []string{"", "$8", "$99"} {
		if hp := snap.forPane("%5", pref); !hp.ok || hp.sessionName != "g1" {
			t.Errorf("forPane(%%5, %q) = session %q, want the first row (g1)", pref, hp.sessionName)
		}
	}
}

func TestTmuxSessionID(t *testing.T) {
	cases := map[string]string{
		"/tmp/tmux-501/default,123,6": "$6",
		"/tmp/tmux-501/default,123,0": "$0",
		"/tmp/tmux-501/default,123":   "",
		"/tmp/tmux-501/default,123,":  "",
		"/tmp/tmux-501/default,123,x": "",
		"":                            "",
	}
	for env, want := range cases {
		if got := tmuxSessionID(env); got != want {
			t.Errorf("tmuxSessionID(%q) = %q, want %q", env, got, want)
		}
	}
}

// sharedPoll threads $TMUX's session through to forPane on every path: the
// leader's own snapshot, a follower's fresh published snapshot, and a
// follower's fallback exec.
func TestSharedPollUsesTmuxSession(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(t *testing.T, dir, key string)
		wantExecs int
	}{
		{"leader", func(*testing.T, string, string) {}, 1},
		// No commas in these names: t.TempDir() embeds the test name, and a
		// comma in the socket path would break $TMUX's field split.
		{"follower with fresh snapshot", func(t *testing.T, dir, key string) {
			holdLock(t, dir, key)
			writeSnapshot(dir, key, tmuxSnapshot{At: time.Now(), Out: snapFixtureGrouped})
		}, 0},
		{"follower fallback exec", func(t *testing.T, dir, key string) {
			holdLock(t, dir, key)
		}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, _, _ := pollHarness(t)
			t.Setenv("TMUX", filepath.Join(dir, "sock")+",1,6")
			key := snapshotKey()
			execs := 0
			runSnapshotTmux = func(context.Context) (string, error) { execs++; return snapFixtureGrouped, nil }
			tc.setup(t, dir, key)
			hp := sharedPoll(context.Background(), "%5")
			if !hp.ok || hp.sessionName != "g2" || hp.mark.Raw != "1" {
				t.Errorf("sharedPoll(%%5) in session $6 = %q mark %+v (ok=%v), want g2's row", hp.sessionName, hp.mark, hp.ok)
			}
			if execs != tc.wantExecs {
				t.Errorf("ran %d execs, want %d", execs, tc.wantExecs)
			}
		})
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
		pollerState.leader, pollerState.lockFD, pollerState.failures = false, nil, 0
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

// isLeader reads pollerState.leader under its lock.
func isLeader() bool {
	pollerState.mu.Lock()
	defer pollerState.mu.Unlock()
	return pollerState.leader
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

// A defer write of this head's that finishes while the leader's exec is
// running may be missing from that exec's output. The leader still publishes
// that snapshot (it is good for every other head) but answers itself from a
// second, fresh exec that starts after the write, and stays leader.
func TestSharedPollLeaderSkipsSnapshotPredatingOwnWrite(t *testing.T) {
	dir, key, _ := pollHarness(t)
	execs := 0
	runSnapshotTmux = func(context.Context) (string, error) {
		execs++
		if execs == 1 {
			time.Sleep(2 * time.Millisecond)
			noteTmuxWrite() // lands after takeSnapshot stamped At
			return snapFixture, nil
		}
		return snapFixtureUndeferred, nil
	}
	hp := sharedPoll(context.Background(), "%1")
	if !hp.ok {
		t.Fatal("leader reported a failed read instead of answering from a fresh exec")
	}
	if execs != 2 {
		t.Errorf("leader ran %d execs, want 2 (the published one and a fresh one for itself)", execs)
	}
	if hp.mark.Raw != "" {
		t.Errorf("leader mark = %+v, want the fresh exec's (undeferred), not the stale snapshot's", hp.mark)
	}
	got, ok := readSnapshot(dir, key)
	if !ok || got.Out != snapFixture {
		t.Errorf("published snapshot = %q (ok=%v), want the first exec's; the fresh read must not be published", got.Out, ok)
	}
	if !isLeader() {
		t.Error("a published snapshot counted as a failed publish")
	}
	// The next tick's exec starts after the write and answers on its own.
	execs = 10 // past the stub's writing branch
	if hp := sharedPoll(context.Background(), "%1"); !hp.ok || execs != 11 {
		t.Errorf("leader poll after the write: ok=%v execs=%d, want ok with 1 exec", hp.ok, execs-10)
	}
}

// A clock stepped back after this head's write leaves lastLocalTmuxWrite far
// in the future. The leader must not take that as "every snapshot predates my
// write": it answers from its own snapshot with a single exec.
func TestSharedPollLeaderIgnoresFutureOwnWrite(t *testing.T) {
	_, _, execs := pollHarness(t)
	lastLocalTmuxWrite.Store(time.Now().Add(time.Hour).UnixNano())
	hp := sharedPoll(context.Background(), "%1")
	if !hp.ok {
		t.Fatal("leader poll failed")
	}
	if *execs != 1 {
		t.Errorf("leader ran %d execs, want 1", *execs)
	}
	if hp.mark.Raw != "1" {
		t.Errorf("leader mark = %+v, want its own snapshot's", hp.mark)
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

// snapFixtureUndeferred is snapFixture with %1's defer mark cleared: what a
// fallback exec returns in the tests that must tell fresh data from the
// published snapshot's.
var snapFixtureUndeferred = strings.Replace(snapFixture,
	"P\t%1\t$1\ts1\t0\t@1\tclaudemux-head\t1\twaiting on s2\ts2\t200\t1\t",
	"P\t%1\t$1\ts1\t0\t@1\tclaudemux-head\t\t\t\t\t\t", 1)

func TestSharedPollFollowerFallsBack(t *testing.T) {
	if snapFixtureUndeferred == snapFixture {
		t.Fatal("snapFixtureUndeferred did not change %1's mark")
	}
	cases := []struct {
		name  string
		setup func(dir, key string)
	}{
		{"no snapshot yet", func(string, string) {}},
		{"stale snapshot", func(dir, key string) {
			writeSnapshot(dir, key, tmuxSnapshot{At: time.Now().Add(-2 * snapshotMaxAge), Out: snapFixture})
		}},
		{"snapshot predates own write", func(dir, key string) {
			// Fresh enough that only the own-write check can reject it.
			writeSnapshot(dir, key, tmuxSnapshot{At: time.Now().Add(-50 * time.Millisecond), Out: snapFixture})
			time.Sleep(2 * time.Millisecond)
			noteTmuxWrite()
		}},
		{"pane newer than snapshot", func(dir, key string) {
			writeSnapshot(dir, key, tmuxSnapshot{At: time.Now(), Out: strings.ReplaceAll(snapFixture, "%1\t", "%9\t")})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, key, _ := pollHarness(t)
			holdLock(t, dir, key)
			tc.setup(dir, key)
			snapPath := filepath.Join(dir, key+".snap")
			before, beforeErr := os.ReadFile(snapPath)
			// The published snapshot has %1 deferred; tmux itself, now,
			// says it is not. The fallback must answer with tmux's view.
			execs := 0
			runSnapshotTmux = func(context.Context) (string, error) { execs++; return snapFixtureUndeferred, nil }
			hp := sharedPoll(context.Background(), "%1")
			if !hp.ok {
				t.Fatal("fallback poll failed")
			}
			if execs != 1 {
				t.Errorf("fallback ran %d execs, want exactly 1", execs)
			}
			if hp.mark.Raw != "" {
				t.Errorf("fallback mark = %+v, want the fresh exec's (undeferred), not the snapshot's", hp.mark)
			}
			// A follower's own read is never published.
			after, afterErr := os.ReadFile(snapPath)
			if (beforeErr == nil) != (afterErr == nil) || string(before) != string(after) {
				t.Errorf("follower fallback changed the published snapshot: before %q (%v), after %q (%v)",
					before, beforeErr, after, afterErr)
			}
		})
	}
}

func TestSharedPollLeaderResignsAfterFailedPublishes(t *testing.T) {
	dir, key, _ := pollHarness(t)
	published := tmuxSnapshot{At: time.Now().Add(-time.Second).Round(0), Out: snapFixture}
	if !writeSnapshot(dir, key, published) {
		t.Fatal("seeding the snapshot failed")
	}
	runSnapshotTmux = func(context.Context) (string, error) { return "", errors.New("tmux wedged") }
	for i := 1; i <= leaderMaxFailures; i++ {
		if hp := sharedPoll(context.Background(), "%1"); hp.ok {
			t.Fatalf("poll %d: a failed exec must read as a failure", i)
		}
		leader := isLeader()
		if want := i < leaderMaxFailures; leader != want {
			t.Fatalf("after %d failed publishes leader = %v, want %v", i, leader, want)
		}
	}
	// The lock is free: another head (a separate open file) can take it.
	holdLock(t, dir, key)
	got, ok := readSnapshot(dir, key)
	if !ok || got.Out != published.Out || !got.At.Equal(published.At) {
		t.Errorf("a failed leader exec overwrote the published snapshot: %+v", got)
	}
}

func TestSnapshotKey(t *testing.T) {
	key := func(tm string) string {
		t.Setenv("TMUX", tm)
		return snapshotKey()
	}
	base := key("/tmp/tmux-501/default,123,0")
	if base == "" {
		t.Fatal("key inside tmux is empty")
	}
	if got := key("/tmp/tmux-501/default,123,7"); got != base {
		t.Errorf("another session on the same server got key %q, want %q", got, base)
	}
	if got := key("/tmp/tmux-501/default,456,0"); got == base {
		t.Error("a restarted server (new pid, same socket) shares the old server's key")
	}
	if got := key("/tmp/tmux-501/other,123,0"); got == base {
		t.Error("a different socket shares the key")
	}
	if got := key(""); got != "" {
		t.Errorf("outside tmux key = %q, want empty", got)
	}
}

func TestSnapshotUsable(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name      string
		at        time.Time
		lastWrite int64
		want      bool
	}{
		{"fresh", now.Add(-time.Second), 0, true},
		{"stale", now.Add(-snapshotMaxAge - time.Millisecond), 0, false},
		{"slightly ahead (clock jitter)", now.Add(snapshotFutureSlack / 2), 0, true},
		{"future-dated (clock stepped back)", now.Add(snapshotFutureSlack + time.Second), 0, false},
		{"predates own write", now.Add(-time.Second), now.Add(-time.Second / 2).UnixNano(), false},
		{"own write after the snapshot, within slack", now.Add(-time.Second), now.Add(snapshotFutureSlack / 2).UnixNano(), false},
		{"own write far in the future (clock stepped back)", now.Add(-time.Second), now.Add(snapshotFutureSlack + time.Minute).UnixNano(), true},
	}
	for _, tc := range cases {
		if got := snapshotUsable(tmuxSnapshot{At: tc.at}, now, tc.lastWrite); got != tc.want {
			t.Errorf("%s: usable = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The conduct heartbeat reaches a follower inside the snapshot, so the oldest
// heartbeat a follower renders is the snapshot's age (up to snapshotMaxAge),
// plus ~2s of lobby cadence and whole-second stamping, plus ~1s for the head
// holding the value until its next poll and re-judging it at render time. A
// usable snapshot must never make a live heartbeat look expired.
func TestSnapshotMaxAgeLeavesConductHeadroom(t *testing.T) {
	if snapshotMaxAge+3*time.Second >= conductStaleAfter {
		t.Errorf("snapshotMaxAge %v + 3s >= conductStaleAfter %v: followers would drop a live conduct heartbeat",
			snapshotMaxAge, conductStaleAfter)
	}
}

// parseSnapshot splits a pane row into 12 fields assuming deferMarkFormat
// prints exactly five.
func TestDeferMarkFormatHasFiveFields(t *testing.T) {
	if n := strings.Count(deferMarkFormat(), "\t"); n != 4 {
		t.Errorf("deferMarkFormat has %d tabs, want 4 (5 fields); update parseSnapshot's split", n)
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
	if leader := isLeader(); *execs != 1 || !leader {
		t.Errorf("after the leader left: execs=%d leader=%v, want 1/true", *execs, leader)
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
	tm("set-option", "-t", "beta", parentCreatedOption,
		strings.TrimSpace(tm("display-message", "-p", "-t", "alpha", "#{session_created}")))
	self := strings.TrimSpace(tm("display-message", "-p", "-t", "alpha:0.0", "#{pane_id}"))
	// Every defer field distinct, so a field-order slip shows up.
	tm("set-option", "-p", "-t", self, deferOption, "1")
	tm("set-option", "-p", "-t", self, deferReasonOption, "a reason")
	tm("set-option", "-p", "-t", self, deferOnOption, "beta")
	tm("set-option", "-p", "-t", self, deferOnCreatedOption, "12345")
	tm("set-option", "-p", "-t", self, deferOnSeenOption, "1")

	// A dead pane in self's session, kept on screen by remain-on-exit, which
	// the listing must filter out just as list-panes -f does.
	tm("set-option", "-wg", "remain-on-exit", "on")
	dead := strings.TrimSpace(tm("new-window", "-d", "-P", "-F", "#{pane_id}", "-t", "alpha:", "true"))
	for deadline := time.Now().Add(5 * time.Second); ; {
		if strings.TrimSpace(tm("display-message", "-p", "-t", dead, "#{pane_dead}")) == "1" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pane %s never died", dead)
		}
		time.Sleep(20 * time.Millisecond)
	}

	out := tm(snapshotArgs()...)
	snap := parseSnapshot(out)
	hp := snap.forPane(self, "")
	if !hp.ok {
		t.Fatalf("forPane(%s) failed on:\n%s", self, out)
	}
	if want := tm("list-panes", "-s", "-t", self, "-f", "#{==:#{pane_dead},0}",
		"-F", "#{pane_id} #{window_id} #{pane_current_command} #{pane_current_path}"); hp.listing != want {
		t.Errorf("listing = %q, list-panes says %q", hp.listing, want)
	}
	if strings.Contains(hp.listing, dead+" ") {
		t.Errorf("listing %q includes dead pane %s", hp.listing, dead)
	}
	if hp.mark.Link.On != "beta" || hp.mark.Link.Created != "12345" || !hp.mark.Seen || hp.mark.Reason != "a reason" {
		t.Errorf("mark = %+v, want every defer field in its place", hp.mark)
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
	if want := parseFleet(tm("list-sessions", "-F", fleetFormat)); !reflect.DeepEqual(hp.fleet, want) {
		t.Errorf("fleet = %+v, list-sessions says %+v", hp.fleet, want)
	}

	betaPane := strings.TrimSpace(tm("display-message", "-p", "-t", "beta:0.0", "#{pane_id}"))
	beta := snap.forPane(betaPane, "")
	if !beta.ok || beta.sessionName != "beta" {
		t.Fatalf("forPane(%s) = %+v, want session beta", betaPane, beta)
	}
	want := parseLineage(tm("list-sessions", "-F", lineageFormat), "beta")
	if len(want) == 0 {
		t.Fatal("beta has no lineage; the parent link setup is wrong")
	}
	if !reflect.DeepEqual(beta.lineage, want) {
		t.Errorf("beta lineage = %+v, list-sessions says %+v", beta.lineage, want)
	}
}

// The key folds in the batched argv and the parser version, so any change to
// the formats snapshotArgs embeds moves heads onto a new snapshot file without
// a manual version bump.
func TestSnapshotKeyFollowsFormat(t *testing.T) {
	const tm = "/tmp/tmux-501/default,123,0"
	args := snapshotArgs()
	base := snapshotKeyFor(tm, snapshotFormatVersion, args)
	t.Setenv("TMUX", tm)
	if got := snapshotKey(); got != base {
		t.Errorf("snapshotKey() = %q, want snapshotKeyFor with the live args %q", got, base)
	}
	changed := append([]string(nil), args...)
	changed[len(changed)-1] += "\t#{pane_pid}"
	if snapshotKeyFor(tm, snapshotFormatVersion, changed) == base {
		t.Error("a changed format in the argv kept the same key")
	}
	if snapshotKeyFor(tm, snapshotFormatVersion+"x", args) == base {
		t.Error("a bumped parser version kept the same key")
	}
}

// One good publish clears the failure count: a leader that fails, fails,
// succeeds, fails, fails has never failed leaderMaxFailures times in a row.
func TestSharedPollLeaderFailureCountResets(t *testing.T) {
	if leaderMaxFailures <= 2 {
		t.Fatalf("test assumes leaderMaxFailures > 2, got %d", leaderMaxFailures)
	}
	pollHarness(t)
	results := []bool{false, false, true, false, false}
	i := 0
	runSnapshotTmux = func(context.Context) (string, error) {
		ok := results[i]
		i++
		if !ok {
			return "", errors.New("tmux hiccup")
		}
		return snapFixture, nil
	}
	for n, want := range results {
		if hp := sharedPoll(context.Background(), "%1"); hp.ok != want {
			t.Fatalf("poll %d ok = %v, want %v", n+1, hp.ok, want)
		}
	}
	if !isLeader() {
		t.Error("leader resigned although it never failed leaderMaxFailures times in a row")
	}
}

// A snapshot file a follower cannot trust (unparseable, or with no stamp) is
// treated as missing: the follower reads tmux itself, once.
func TestSharedPollFollowerFallsBackOnBadSnapshotFile(t *testing.T) {
	cases := map[string]string{
		"corrupt": "{",
		"zero At": `{"at":"0001-01-01T00:00:00Z","out":` + strconv.Quote(snapFixture) + `}`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			dir, key, execs := pollHarness(t)
			holdLock(t, dir, key)
			if err := os.WriteFile(filepath.Join(dir, key+".snap"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if hp := sharedPoll(context.Background(), "%1"); !hp.ok {
				t.Fatal("fallback poll failed")
			}
			if *execs != 1 {
				t.Errorf("fallback ran %d execs, want exactly 1", *execs)
			}
		})
	}
}

// A leader whose tmux read works but whose snapshot write does not still
// answers for its own pane, and resigns after leaderMaxFailures such ticks so
// a head that can publish takes over.
func TestSharedPollLeaderResignsWhenPublishFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the directory permissions this test relies on")
	}
	dir, _, _ := pollHarness(t)
	if hp := sharedPoll(context.Background(), "%1"); !hp.ok || !isLeader() {
		t.Fatalf("first poll: ok=%v leader=%v, want a publishing leader", hp.ok, isLeader())
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	for i := 1; i <= leaderMaxFailures; i++ {
		if hp := sharedPoll(context.Background(), "%1"); !hp.ok {
			t.Fatalf("poll %d: the exec worked, so the leader's own answer must be ok", i)
		}
		if want := i < leaderMaxFailures; isLeader() != want {
			t.Fatalf("after %d failed publishes leader = %v, want %v", i, isLeader(), want)
		}
	}
}
