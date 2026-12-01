package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// The head's one-second poll needs five things from tmux: its own session's
// panes (to find the claude pane), its defer mark, the conduct heartbeat, the
// lineage listing and the fleet listing. Read naively that is six tmux client
// execs per head per second, and with ~20 heads it was 99.8% of every exec on
// the machine (measured 2026-12-01: ~132 tmux execs/s). Each exec is a fork, a
// code-signing check and a round trip through the one tmux server.
//
// None of it is per-head state: every head asks the same server the same
// questions. So the heads under one tmux server elect a poller with flock. The
// holder runs ONE batched tmux exec per tick that answers every head's
// questions at once and writes the raw output to a snapshot file; every other
// head reads that file and derives its own answers from it. The kernel drops
// the lock when the poller exits for any reason, and the next head to tick
// takes over. A head that finds the snapshot too old — the poller is wedged —
// runs the same single exec itself, so there is at most one exec per head per
// tick instead of six, apart from the leader's fresh re-read on a tick whose
// exec overlaps its own defer write; the steady state is one per server.
// TestPollExecBench (tmuxsnap_bench_test.go) re-measures the old poll against
// the batched one on a private tmux server.
//
// tmux control mode (one persistent `tmux -C` per head) was the other way to
// get rid of the execs, and was rejected: a control client must attach to a
// session to stay connected, which shows it in list-clients, bumps
// #{session_attached} (tabreset relies on that being exactly 1), fires the
// client hooks the launcher installs, and makes it a candidate "current client"
// for untargeted commands.

// snapshotMaxAge is how old a shared snapshot may be before a head stops
// trusting it and polls tmux itself. The snapshot carries the lobby's conduct
// heartbeat, and the oldest heartbeat a follower can render is the sum of
// three terms: the snapshot's age (up to snapshotMaxAge); up to ~2s from the
// lobby's write cadence and the heartbeat's whole-second stamp; and up to ~1s
// more because the head keeps the value until its next poll and re-judges it
// against the clock at render time. That sum must stay under
// conductStaleAfter, today with ~0.5s of headroom
// (TestSnapshotMaxAgeLeavesConductHeadroom pins it). A snapshot old enough to
// push it past conductStaleAfter would blink the conduct chip off and drop
// space on a loaded machine. It also bounds how long a stalled poller can go unnoticed: a
// leader whose poll has stopped running altogether (its process stopped, or
// its tick loop stalled) keeps its lock without ever counting a failure, and
// followers fall back to their own exec once its last snapshot is this old.
const snapshotMaxAge = 1500 * time.Millisecond

// snapshotFormatVersion is folded into snapshotKey, together with the batched
// argv itself, so the snapshot file's name changes whenever its row layout
// does. During a rollout old and new heads run side by side under one server;
// with distinct files each format elects its own poller and nobody parses rows
// written by the other binary. Any change to snapshotArgs or the formats and
// tags it embeds (fleetFormat, lineageFormat, deferMarkFormat, snapPaneFormat)
// already changes the key on its own; bump this only for a change to how the
// output is parsed that leaves the argv untouched.
const snapshotFormatVersion = "2"

// Section tags. Every line of the batched output starts with one, so the
// continuation of a value containing a newline is normally dropped rather than
// misread as another section's row.
const (
	snapTagFleet   = "F\t"
	snapTagLineage = "L\t"
	snapTagConduct = "C\t"
	snapTagPane    = "P\t"
)

// snapPaneFormat is one row per pane on the server: enough to rebuild a
// session-scoped listPanes listing for any head, plus the session name its
// lineage needs and the defer mark its poll reads. The path is last because it
// is the one field that may contain a tab; the free text this tool writes into
// the row (the defer reason) has its tabs flattened by sanitizeDeferReason.
// SplitN keeps any tabs in the path.
func snapPaneFormat() string {
	return snapTagPane + "#{pane_id}\t#{session_id}\t#{session_name}\t#{pane_dead}\t#{window_id}\t#{pane_current_command}\t" +
		deferMarkFormat() + "\t#{pane_current_path}"
}

// snapshotArgs is the single batched tmux invocation. A bare ";" argument
// separates commands exactly as `\;` does on a shell command line.
//
// The conduct heartbeat is read through a session format rather than
// `show-option -g`: #{@option} falls back from session to global scope, the
// lobby only ever sets it globally, and a format line can carry a tag where
// show-option's bare value cannot.
func snapshotArgs() []string {
	return []string{
		"list-sessions", "-F", snapTagFleet + fleetFormat, ";",
		"list-sessions", "-F", snapTagLineage + lineageFormat, ";",
		"list-sessions", "-F", snapTagConduct + "#{" + conductOption + "}", ";",
		"list-panes", "-a", "-F", snapPaneFormat(),
	}
}

// tmuxSnapshot is one batched read. At is taken BEFORE the exec starts, so it
// never claims to be newer than the oldest value in it.
type tmuxSnapshot struct {
	At  time.Time `json:"at"`
	Out string    `json:"out"`
}

// snapPane is one parsed pane row.
type snapPane struct {
	id, sessionID, sessionName, dead, windowID, command, path string
	mark                                                      deferMark
}

// parsedSnapshot splits a snapshot's output into its sections. fleet and
// lineage are the raw fleetFormat / lineageFormat listings parseFleet and
// parseLineage read; conduct is the trimmed global value (first session's
// row); panes are parsed rows.
type parsedSnapshot struct {
	fleet, lineage string
	conduct        string
	conductSeen    bool
	panes          []snapPane
}

func parseSnapshot(out string) parsedSnapshot {
	var p parsedSnapshot
	var fleet, lineage strings.Builder
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, snapTagFleet):
			fleet.WriteString(strings.TrimPrefix(line, snapTagFleet) + "\n")
		case strings.HasPrefix(line, snapTagLineage):
			lineage.WriteString(strings.TrimPrefix(line, snapTagLineage) + "\n")
		case strings.HasPrefix(line, snapTagConduct):
			// Every session prints the same global value; the first wins.
			if !p.conductSeen {
				p.conduct = strings.TrimSpace(strings.TrimPrefix(line, snapTagConduct))
				p.conductSeen = true
			}
		case strings.HasPrefix(line, snapTagPane):
			// id, session_id, session_name, dead, window, command, 5 defer
			// fields, path: 12 fields, the path keeping any tabs of its own.
			f := strings.SplitN(strings.TrimPrefix(line, snapTagPane), "\t", 12)
			if len(f) < 12 || f[0] == "" {
				continue
			}
			p.panes = append(p.panes, snapPane{
				id: f[0], sessionID: f[1], sessionName: f[2], dead: f[3], windowID: f[4], command: f[5],
				mark: parseDeferMark(strings.Join(f[6:11], "\t")),
				path: f[11],
			})
		}
	}
	p.fleet, p.lineage = fleet.String(), lineage.String()
	return p
}

// self finds selfPane's row. list-panes -a prints a pane once per session
// holding its window, so a window linked into several sessions (grouped
// sessions, `tmux new -t`) gives the pane several rows. The row in
// preferSession (a session id such as "$3", see tmuxSessionID) wins when there
// is one; otherwise the first row does.
func (p parsedSnapshot) self(selfPane, preferSession string) (snapPane, bool) {
	var first snapPane
	found := false
	for _, r := range p.panes {
		if r.id != selfPane {
			continue
		}
		if preferSession != "" && r.sessionID == preferSession {
			return r, true
		}
		if !found {
			first, found = r, true
		}
	}
	return first, found
}

// tmuxSessionID returns the id of the session this process was started in, as
// tmux formats it ("$3"), from $TMUX ("socket,pid,N", where N is that
// session's numeric id). "" when $TMUX has no usable (numeric) session field.
// The id is fixed when the pane is spawned, so after join-pane or move-window
// it can name a session the pane is no longer in; self() then falls back to
// the first row.
func tmuxSessionID(tmuxEnv string) string {
	f := strings.SplitN(tmuxEnv, ",", 3)
	if len(f) < 3 || f[2] == "" {
		return ""
	}
	if _, err := strconv.Atoi(f[2]); err != nil {
		return ""
	}
	return "$" + f[2]
}

// paneListing rebuilds what listPanes (panemap.go) would print for selfPane:
// the live panes of me's session, in server order.
func (p parsedSnapshot) paneListing(me snapPane) string {
	var b strings.Builder
	for _, r := range p.panes {
		if r.sessionID != me.sessionID || r.dead != "0" {
			continue
		}
		b.WriteString(r.id + " " + r.windowID + " " + r.command + " " + r.path + "\n")
	}
	return b.String()
}

// headPoll is everything one head's poll reads from tmux, derived from a
// snapshot. ok is false only when the head is outside tmux, when the batched
// exec failed, or when this head's row was missing or had no session name in
// the read it answered from (see forPane); applyHeadPoll then marks every field as a failed read (see
// dataMsg.conductMissed).
type headPoll struct {
	listing     string
	conduct     string
	mark        deferMark
	sessionName string
	lineage     []crumb
	fleet       []fleetRow
	ok          bool
}

// forPane answers for selfPane, reading its row from preferSession when the
// pane appears in several sessions (see self).
func (p parsedSnapshot) forPane(selfPane, preferSession string) headPoll {
	me, ok := p.self(selfPane, preferSession)
	if !ok || me.sessionName == "" {
		return headPoll{}
	}
	return headPoll{
		listing:     p.paneListing(me),
		conduct:     p.conduct,
		mark:        me.mark,
		sessionName: me.sessionName,
		lineage:     parseLineage(p.lineage, me.sessionName),
		fleet:       parseFleet(p.fleet),
		ok:          true,
	}
}

// --- the shared poller ----------------------------------------------------

// lastLocalTmuxWrite is when this process last changed a tmux option its own
// poll reads back (the defer mark). A shared snapshot taken before that write
// would show the old value and briefly undo it on screen, so such a snapshot
// is not used for this head (the poller still publishes its own); the head
// reads tmux itself instead. Unix nanoseconds.
//
// It is per-process: writes to this session's mark by another process (the
// lobby, or the `defer` CLI) are not covered, and this head may show the old
// value for up to snapshotMaxAge plus one poll interval after them: the
// snapshot it reads may predate the write by up to snapshotMaxAge, and it
// keeps what it read until its next poll.
//
// Only the defer mark needs this guard. The head does publish its own state,
// defer, emoji and name, which the fleet and lineage rows carry, but it never
// reads its own values back from them: it takes its defer from the mark, and
// judgeBlocker reads the blocker's row, not this head's.
var lastLocalTmuxWrite atomic.Int64

// noteTmuxWrite records a local write; call it after the write returns.
func noteTmuxWrite() { lastLocalTmuxWrite.Store(time.Now().UnixNano()) }

// snapshotDir holds the lock and snapshot files, one lock/snapshot pair per
// snapshotKey (tmux server, format version and argv), plus gitstatuscache.go's
// shared git-*.json status files. A variable so tests can point it at a temp
// dir.
var snapshotDir = func() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "claudemux", "poll")
}

// snapshotKey names this process's tmux server: a hash of the socket path and
// server pid in $TMUX ("socket,pid,session"), so heads on different servers
// (-L sockets) never share answers, and a server restarted on the same socket
// (which reuses pane ids) never answers from the dead server's snapshot. The
// session id is left out: every session on the server shares one poller.
// snapshotFormatVersion and the batched argv are folded in too (see
// snapshotFormatVersion). "" outside tmux, which disables sharing.
func snapshotKey() string {
	return snapshotKeyFor(os.Getenv("TMUX"), snapshotFormatVersion, snapshotArgs())
}

// snapshotKeyFor is snapshotKey with its inputs passed in, so tests can show
// the key moves with the version and the argv.
func snapshotKeyFor(tmuxEnv, version string, args []string) string {
	if tmuxEnv == "" {
		return ""
	}
	f := strings.SplitN(tmuxEnv, ",", 3)
	server := f[0]
	if len(f) > 1 {
		server += "," + f[1]
	}
	format := version + "\x00" + strings.Join(args, "\x00")
	sum := sha256.Sum256([]byte(format + "\x00\x00" + server))
	return hex.EncodeToString(sum[:8])
}

// pollerState is this process's side of the election. The lock fd is kept
// open while this process leads: closing it releases the lock. failures
// counts consecutive ticks on which the leader published nothing.
var pollerState struct {
	mu       sync.Mutex
	leader   bool
	lockFD   *os.File
	failures int
}

// leaderMaxFailures is how many publishes in a row a leader may fail (its tmux
// exec or its snapshot write) before it resigns. Without it a leader that
// cannot publish would hold the lock forever and every follower would fall
// back to its own exec on every tick. A hung tmux exec does count: the poll's
// 2s deadline cuts it off and it reads as a failure. Only a leader whose poll
// stops running altogether (its process stopped, or its tick/Update loop
// stalled) never reaches this count; snapshotMaxAge's fallback covers that.
const leaderMaxFailures = 3

// notePublish records whether this tick's leader publish worked, resigning
// leadership after leaderMaxFailures failures in a row so another head can
// take over. The resigning head competes for the lock again on its next tick
// like any follower.
func notePublish(ok bool) {
	pollerState.mu.Lock()
	defer pollerState.mu.Unlock()
	if ok {
		pollerState.failures = 0
		return
	}
	pollerState.failures++
	if pollerState.failures < leaderMaxFailures {
		return
	}
	if pollerState.lockFD != nil {
		pollerState.lockFD.Close()
	}
	pollerState.leader, pollerState.lockFD, pollerState.failures = false, nil, 0
}

// tryLead reports whether this process is (now) the poller for key. Cheap
// enough to call every tick: while a follower, one MkdirAll (a stat once the
// directory exists), one open and one non-blocking flock; nothing at all once
// leader.
func tryLead(dir, key string) bool {
	pollerState.mu.Lock()
	defer pollerState.mu.Unlock()
	if pollerState.leader {
		return true
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false
	}
	f, err := os.OpenFile(filepath.Join(dir, key+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return false
	}
	pollerState.leader, pollerState.lockFD = true, f
	return true
}

// runSnapshotTmux runs the batched read. A variable so tests can stand in for
// tmux.
var runSnapshotTmux = func(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "tmux", snapshotArgs()...).Output()
	return string(out), err
}

// takeSnapshot reads tmux once.
func takeSnapshot(ctx context.Context) (tmuxSnapshot, bool) {
	at := time.Now()
	out, err := runSnapshotTmux(ctx)
	if err != nil {
		return tmuxSnapshot{}, false
	}
	return tmuxSnapshot{At: at, Out: out}, true
}

// writeSnapshot publishes s atomically: a reader sees the old file or the new
// one, never half of either. It reports whether the new file is in place.
func writeSnapshot(dir, key string, s tmuxSnapshot) bool {
	data, err := json.Marshal(s)
	if err != nil {
		return false
	}
	tmp, err := os.CreateTemp(dir, key+".snap.*")
	if err != nil {
		return false
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		os.Remove(tmp.Name())
		return false
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, key+".snap")); err != nil {
		os.Remove(tmp.Name())
		return false
	}
	return true
}

func readSnapshot(dir, key string) (tmuxSnapshot, bool) {
	data, err := os.ReadFile(filepath.Join(dir, key+".snap"))
	if err != nil {
		return tmuxSnapshot{}, false
	}
	var s tmuxSnapshot
	if json.Unmarshal(data, &s) != nil || s.At.IsZero() {
		return tmuxSnapshot{}, false
	}
	return s, true
}

// snapshotFutureSlack is how far past now a snapshot's stamp may be before it
// is distrusted. A stamp well in the future means the wall clock stepped back
// since it was taken, so its age can no longer be judged.
const snapshotFutureSlack = time.Second

// clampLastWrite returns lastWrite, or 0 when it is more than
// snapshotFutureSlack past now: the clock stepped back after the write, and
// honouring the stamp would distrust every snapshot until the clock caught up.
func clampLastWrite(lastWrite int64, now time.Time) int64 {
	if lastWrite > now.Add(snapshotFutureSlack).UnixNano() {
		return 0
	}
	return lastWrite
}

// effectiveLastWrite is lastLocalTmuxWrite as judged at now (see
// clampLastWrite).
func effectiveLastWrite(now time.Time) int64 {
	return clampLastWrite(lastLocalTmuxWrite.Load(), now)
}

// snapshotUsable reports whether a follower may answer from s instead of
// reading tmux: recent enough, not from the future, and not older than this
// head's own last write. A lastWrite more than snapshotFutureSlack in the
// future is ignored (see clampLastWrite).
func snapshotUsable(s tmuxSnapshot, now time.Time, lastWrite int64) bool {
	if age := now.Sub(s.At); age > snapshotMaxAge || age < -snapshotFutureSlack {
		return false
	}
	return s.At.UnixNano() >= clampLastWrite(lastWrite, now)
}

// sharedPoll answers one head's poll. The poller reads tmux and publishes;
// a follower reads the published snapshot when it is usable and tmux itself
// (one exec, not published) when it is not. Outside tmux, or when the poll
// directory is unusable, every head reads for itself — still one exec.
//
// The poller's own snapshot can predate a defer write of this head's that
// finished while the exec ran, and so miss it. That snapshot is still
// published (it is valid for every other head), but this head is answered
// from a fresh read of its own, as a follower on a stale snapshot would be,
// rather than flash the old mark or report a failed read. The fresh exec
// starts after the write, so its mark is current; it happens only on a tick
// whose exec overlaps a local write.
func sharedPoll(ctx context.Context, selfPane string) headPoll {
	dir, key := snapshotDir(), snapshotKey()
	session := tmuxSessionID(os.Getenv("TMUX"))
	shared := dir != "" && key != ""
	if shared && tryLead(dir, key) {
		s, ok := takeSnapshot(ctx)
		notePublish(ok && writeSnapshot(dir, key, s))
		if !ok {
			return headPoll{}
		}
		if s.At.UnixNano() >= effectiveLastWrite(time.Now()) {
			return parseSnapshot(s.Out).forPane(selfPane, session)
		}
		// Predates our own write: fall through to a fresh, unpublished read.
	} else if shared {
		now := time.Now()
		if s, ok := readSnapshot(dir, key); ok && snapshotUsable(s, now, effectiveLastWrite(now)) {
			if hp := parseSnapshot(s.Out).forPane(selfPane, session); hp.ok {
				return hp
			}
			// A pane the snapshot has not seen yet (this head started after
			// it was taken) reads tmux itself rather than reporting failure.
		}
	}
	s, ok := takeSnapshot(ctx)
	if !ok {
		return headPoll{}
	}
	return parseSnapshot(s.Out).forPane(selfPane, session)
}
