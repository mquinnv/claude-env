package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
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
// runs the same single exec itself, so the worst case is one exec per head per
// tick instead of six, and the steady state is one per server.
//
// tmux control mode (one persistent `tmux -C` per head) was the other way to
// get rid of the execs, and was rejected: a control client must attach to a
// session to stay connected, which shows it in list-clients, bumps
// #{session_attached} (tabreset relies on that being exactly 1), fires the
// client hooks the launcher installs, and makes it a candidate "current client"
// for untargeted commands.

// snapshotMaxAge is how old a shared snapshot may be before a head stops
// trusting it and polls tmux itself. Generous on purpose: the snapshot only
// goes stale when the poller is slow, which happens when the machine is
// loaded, and that is exactly when twenty heads falling back to their own
// execs at once would hurt most.
const snapshotMaxAge = 5 * time.Second

// Section tags. Every line of the batched output starts with one, so a line
// that does not (a value containing a newline) is dropped rather than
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
// is the only field that may contain tabs or spaces.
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

// parsedSnapshot splits a snapshot's output into its sections, each in the
// exact shape the per-head readers used to get from their own tmux calls.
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

// self finds selfPane's row.
func (p parsedSnapshot) self(selfPane string) (snapPane, bool) {
	for _, r := range p.panes {
		if r.id == selfPane {
			return r, true
		}
	}
	return snapPane{}, false
}

// paneListing rebuilds what `list-panes -s -t selfPane -f pane_dead==0 -F
// "#{pane_id} #{window_id} #{pane_current_command} #{pane_current_path}"`
// would print: the live panes of selfPane's session, in server order. "" when
// selfPane is not on the server, as the real call's failure would be.
func (p parsedSnapshot) paneListing(selfPane string) string {
	me, ok := p.self(selfPane)
	if !ok {
		return ""
	}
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
// snapshot. ok is false when the snapshot could not answer for this pane, and
// every reader then behaves as it did on a failed tmux call.
type headPoll struct {
	listing     string
	conduct     string
	mark        deferMark
	sessionName string
	lineage     []crumb
	fleet       []fleetRow
	ok          bool
}

func (p parsedSnapshot) forPane(selfPane string) headPoll {
	me, ok := p.self(selfPane)
	if !ok || me.sessionName == "" {
		return headPoll{}
	}
	return headPoll{
		listing:     p.paneListing(selfPane),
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
// is not used; the head reads tmux itself instead. Unix nanoseconds.
var lastLocalTmuxWrite atomic.Int64

// noteTmuxWrite records a local write; call it after the write returns.
func noteTmuxWrite() { lastLocalTmuxWrite.Store(time.Now().UnixNano()) }

// snapshotDir holds the lock and snapshot files, one pair per tmux server.
// A variable so tests can point it at a temp dir.
var snapshotDir = func() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "claudemux", "poll")
}

// snapshotKey names this process's tmux server: a hash of the socket path in
// $TMUX, so heads on different servers (-L sockets) never share answers. ""
// outside tmux, which disables sharing.
func snapshotKey() string {
	tm := os.Getenv("TMUX")
	if tm == "" {
		return ""
	}
	sock, _, _ := strings.Cut(tm, ",")
	sum := sha256.Sum256([]byte(sock))
	return hex.EncodeToString(sum[:8])
}

// pollerState is this process's side of the election. The lock fd is kept
// open for the life of the process once won: closing it would release it.
var pollerState struct {
	mu     sync.Mutex
	leader bool
	lockFD *os.File
}

// tryLead reports whether this process is (now) the poller for key. Cheap
// enough to call every tick: one open and one non-blocking flock while a
// follower, nothing at all once leader.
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
// one, never half of either.
func writeSnapshot(dir, key string, s tmuxSnapshot) {
	data, err := json.Marshal(s)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, key+".snap.*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		os.Remove(tmp.Name())
		return
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, key+".snap")); err != nil {
		os.Remove(tmp.Name())
	}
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

// snapshotUsable reports whether a follower may answer from s instead of
// reading tmux: recent enough, and not older than this head's own last write.
func snapshotUsable(s tmuxSnapshot, now time.Time, lastWrite int64) bool {
	if now.Sub(s.At) > snapshotMaxAge {
		return false
	}
	return s.At.UnixNano() >= lastWrite
}

// sharedPoll answers one head's poll. The poller reads tmux and publishes;
// a follower reads the published snapshot when it is usable and tmux itself
// (one exec, not published) when it is not. Outside tmux, or when the poll
// directory is unusable, every head reads for itself — still one exec.
func sharedPoll(ctx context.Context, selfPane string) headPoll {
	dir, key := snapshotDir(), snapshotKey()
	shared := dir != "" && key != ""
	if shared && tryLead(dir, key) {
		s, ok := takeSnapshot(ctx)
		if !ok {
			return headPoll{}
		}
		writeSnapshot(dir, key, s)
		return parseSnapshot(s.Out).forPane(selfPane)
	}
	if shared {
		if s, ok := readSnapshot(dir, key); ok && snapshotUsable(s, time.Now(), lastLocalTmuxWrite.Load()) {
			if hp := parseSnapshot(s.Out).forPane(selfPane); hp.ok {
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
	return parseSnapshot(s.Out).forPane(selfPane)
}
