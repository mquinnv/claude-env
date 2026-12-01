package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// paneMap mirrors the JSON written by the pane-map hook (runHookMap).
type paneMap struct {
	SessionID      string `json:"session_id"`
	TranscriptPath string `json:"transcript_path"`
	Cwd            string `json:"cwd"`
}

// paneMapDir returns the directory where the Claude Code hook records
// pane → transcript mappings. Empty when the home dir can't be resolved.
func paneMapDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "claudemux", "panes")
}

// claudePaneCandidates scans `tmux list-panes` output ("%pane @window command"
// per line) and returns every pane, excluding self, running claude (matched
// exactly as "claude", or "node" for runtimes that report the shim, so
// "claudemux-head" panes never match). Candidates are ordered by preference:
// same-window claude, same-window node, other-window claude, other-window
// node; ordering within a group is stable (listing order). self's window is
// found by locating self's own line in the listing; if self isn't present,
// every candidate is treated as other-window.
func claudePaneCandidates(listing, self string) []string {
	selfWindow := ""
	haveSelfWindow := false
	for _, line := range strings.Split(listing, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		if fields[0] == self {
			selfWindow = fields[1]
			haveSelfWindow = true
			break
		}
	}

	var groups [4][]string // 0: same-window claude, 1: same-window node, 2: other-window claude, 3: other-window node
	for _, line := range strings.Split(listing, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] == self {
			continue
		}
		pane, window, command := fields[0], fields[1], fields[2]
		if command != "claude" && command != "node" {
			continue
		}
		sameWindow := haveSelfWindow && window == selfWindow
		switch {
		case sameWindow && command == "claude":
			groups[0] = append(groups[0], pane)
		case sameWindow && command == "node":
			groups[1] = append(groups[1], pane)
		case command == "claude":
			groups[2] = append(groups[2], pane)
		default:
			groups[3] = append(groups[3], pane)
		}
	}

	var candidates []string
	for _, g := range groups {
		candidates = append(candidates, g...)
	}
	return candidates
}

// listPanes returns the raw `tmux list-panes` output for self's session, one
// pane per line as "#{pane_id} #{window_id} #{pane_current_command}
// #{pane_current_path}". pane_current_path is last because it is the only field
// that can contain spaces. Empty string outside tmux or on error.
//
// Dead panes are filtered out by tmux itself. bin/claudemux sets
// remain-on-exit=failed on the claude pane, so a claude that exited non-zero
// leaves its pane on screen with the error — and tmux keeps reporting "claude"
// as that pane's pane_current_command. Without the filter the head would bind
// to a corpse, and a teardown's wait for claude to be gone would never finish.
// Excluding dead panes restores exactly the pre-command-pane semantics: a pane
// that is no longer running claude is not a candidate.
func listPanes(self string) string {
	if self == "" {
		return ""
	}
	// Callers run on the Update loop's commands (teardown, shell split,
	// reboot, defer nudge), so a wedged tmux server must never hang them. The
	// 1 Hz poll no longer calls this; it rebuilds the same listing from the
	// shared snapshot (tmuxsnap.go). Bound the subprocess with a hard deadline
	// and treat a timeout like any other failure to shell out.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", "list-panes", "-s", "-t", self,
		"-f", "#{==:#{pane_dead},0}",
		"-F", "#{pane_id} #{window_id} #{pane_current_command} #{pane_current_path}").Output()
	if err != nil {
		return ""
	}
	return string(out)
}

// panePaths maps each pane id to its live cwd (pane_current_path) from a
// listPanes listing. The path is everything after the first three space-
// separated fields — every earlier field is space-free — so a cwd containing
// spaces survives intact. Lines without a path (fewer than four fields) are
// skipped.
func panePaths(listing string) map[string]string {
	paths := map[string]string{}
	for _, line := range strings.Split(listing, "\n") {
		fields := strings.SplitN(line, " ", 4)
		if len(fields) < 4 || fields[0] == "" {
			continue
		}
		paths[fields[0]] = fields[3]
	}
	return paths
}

// askMarkerDir returns the directory where the ask hook (runHookAsk) records
// pending AskUserQuestion markers, keyed by session id. Empty when the home
// dir can't be resolved.
func askMarkerDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "claudemux", "asking")
}

// askMarkerTime returns the mtime of the ask marker for sessionID, zero when
// there is none. mtime rather than content: the marker's only message is
// "an AskUserQuestion was pending as of this instant", and askOverride judges
// staleness against the transcript from exactly that instant.
func askMarkerTime(dir, sessionID string) time.Time {
	if dir == "" || sessionID == "" {
		return time.Time{}
	}
	fi, err := os.Stat(filepath.Join(dir, sessionID+".json"))
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

// askOption is one choice of an AskUserQuestion question. The JSON keys mirror
// the hook payload's tool_input, so one type decodes the payload and encodes
// the marker.
type askOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// askQuestion is one question of an AskUserQuestion call.
type askQuestion struct {
	Question    string      `json:"question"`
	Header      string      `json:"header,omitempty"`
	Options     []askOption `json:"options,omitempty"`
	MultiSelect bool        `json:"multiSelect,omitempty"`
}

// askMarker is the content of an ask marker: which session is asking and,
// when the PreToolUse payload carried them, what it asks.
type askMarker struct {
	SessionID string        `json:"session_id"`
	Questions []askQuestion `json:"questions,omitempty"`
}

// readAskMarker reads the ask marker for sessionID. ok is false when there is
// no marker or it does not parse; a marker written without questions reads as
// ok with no Questions.
func readAskMarker(dir, sessionID string) (askMarker, bool) {
	if dir == "" || sessionID == "" {
		return askMarker{}, false
	}
	blob, err := os.ReadFile(filepath.Join(dir, sessionID+".json"))
	if err != nil {
		return askMarker{}, false
	}
	var m askMarker
	if err := json.Unmarshal(blob, &m); err != nil {
		return askMarker{}, false
	}
	return m, true
}

// claudeProjectsPath is the dir under which Claude Code writes per-project
// transcript folders. Empty when the home dir can't be resolved.
func claudeProjectsPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "projects")
}

// readPaneMap returns the transcript path and live cwd recorded for paneID.
// ok requires the map file to parse and the transcript to exist on disk —
// this check rejects maps whose transcript was deleted (transcripts
// otherwise persist indefinitely, so the check isn't about tmux server
// restarts). Staleness from a recycled pane id is instead bounded by the
// hook's SessionStart/UserPromptSubmit rewrites and its 7-day prune of
// unwritten map files. cwd is "" for map files written by an older hook
// version that didn't record it — that alone does not affect ok.
func readPaneMap(dir, paneID string) (string, string, bool) {
	if dir == "" || paneID == "" {
		return "", "", false
	}
	name := strings.TrimPrefix(paneID, "%") + ".json"
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return "", "", false
	}
	var m paneMap
	if err := json.Unmarshal(data, &m); err != nil || m.TranscriptPath == "" {
		return "", "", false
	}
	if _, err := os.Stat(m.TranscriptPath); err != nil {
		return "", "", false
	}
	return m.TranscriptPath, m.Cwd, true
}

// readPaneSession returns the session id the hook recorded for paneID. Unlike
// readPaneMap it does NOT require the recorded transcript to still exist: only
// the map's cwd and transcript_path go stale when an autonomous session cd's
// into a worktree (the hook rewrites the map only on SessionStart /
// UserPromptSubmit), while the session id is stable across that move. It stays a
// valid key for locating the session's current transcript. ok is false when the
// map file is absent, unparseable, or carries no session id.
func readPaneSession(dir, paneID string) (string, bool) {
	m, ok := readPaneRecord(dir, paneID)
	return m.SessionID, ok
}

// readPaneRecord is readPaneSession's whole record: the session id plus the
// transcript path the hook recorded for it. The path is not required to
// exist — it may dangle after a worktree move, or not exist YET for a session
// that has not written its first line — but its directory still says which
// project the session was started in, which is where a head waits for it.
func readPaneRecord(dir, paneID string) (paneMap, bool) {
	if dir == "" || paneID == "" {
		return paneMap{}, false
	}
	name := strings.TrimPrefix(paneID, "%") + ".json"
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return paneMap{}, false
	}
	var m paneMap
	if err := json.Unmarshal(data, &m); err != nil || m.SessionID == "" {
		return paneMap{}, false
	}
	return m, true
}

// mappedTranscript resolves the sibling claude pane's live cwd and current
// transcript. It prefers tmux's pane_current_path — always current — over the
// hook-recorded cwd, which lags until the next SessionStart/UserPromptSubmit and
// so goes stale the moment an autonomous session cd's into a worktree. The
// transcript is found by the pane's stable session id (via transcriptForSession)
// rather than the map's recorded transcript_path, which dangles across the same
// move. It walks candidates in preference order and binds to the first with a
// recorded session id, so cwd and transcript always describe the same session.
//
//   - ok is false only when no claude/node candidate pane exists at all.
//   - cwd is the pane's live path and drives the worktree chip; it is
//     authoritative even when no session id or transcript is known.
//   - transcript is "" when no candidate has a recorded session id yet — the
//     caller keeps its current binding in that case. When the recorded
//     session has no transcript on disk yet it is the waiting placeholder for
//     that session's project dir (see bindCandidates).
//   - pane is the tmux pane id of the claude pane selected, or "" when ok is
//     false. Teardown types into this pane, so it must be the same one whose
//     transcript is followed.
func mappedTranscript(selfPane, dir string) (string, string, string, bool) {
	return mappedTranscriptFrom(listPanes(selfPane), selfPane, dir)
}

// mappedTranscriptFrom is mappedTranscript over a listing already in hand: the
// poll's comes from the shared snapshot (tmuxsnap.go), not an exec of its own.
func mappedTranscriptFrom(listing, selfPane, dir string) (string, string, string, bool) {
	if listing == "" {
		return "", "", "", false
	}
	candidates := claudePaneCandidates(listing, selfPane)
	if len(candidates) == 0 {
		return "", "", "", false
	}
	transcript, cwd, pane := bindCandidates(candidates, panePaths(listing), dir, claudeProjectsPath(), tmuxServerStart())
	return transcript, cwd, pane, true
}

var (
	serverStartMu sync.Mutex
	serverStart   time.Time
)

// tmuxServerStart is when the tmux server this head runs under started, zero
// when it can't be read. A head never outlives its server, so the first good
// answer is kept; a failed read is retried on the next call.
func tmuxServerStart() time.Time {
	serverStartMu.Lock()
	defer serverStartMu.Unlock()
	if !serverStart.IsZero() {
		return serverStart
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", "display-message", "-p", "#{start_time}").Output()
	if err != nil {
		return time.Time{}
	}
	secs, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil || secs <= 0 {
		return time.Time{}
	}
	serverStart = time.Unix(secs, 0)
	return serverStart
}

// paneRecordSince is readPaneRecord for the live server only: a map file last
// written before serverStart is not this pane's. Pane ids count up from zero
// in every tmux server, so after a restart a new pane inherits the map file
// of whatever session held its id before — and nothing overwrites it until
// the new claude's SessionStart, which never comes while the folder trust
// dialog is up (see trust.go). Zero serverStart accepts everything.
func paneRecordSince(dir, paneID string, serverStart time.Time) (paneMap, bool) {
	if !serverStart.IsZero() && dir != "" && paneID != "" {
		name := strings.TrimPrefix(paneID, "%") + ".json"
		if fi, err := os.Stat(filepath.Join(dir, name)); err == nil && fi.ModTime().Before(serverStart) {
			return paneMap{}, false
		}
	}
	return readPaneRecord(dir, paneID)
}

// bindCandidates walks candidate panes in preference order and binds to the
// first with a recorded session id. It is mappedTranscript without the tmux
// listing, so the binding rules can be exercised on a pane-map dir alone.
//
// A recorded session whose transcript is nowhere under projectsDir is a
// claude that has started but not yet written its first line: SessionStart
// writes the map at boot, Claude Code creates the .jsonl at the first prompt.
// That is a session to WAIT for, so the result is the waiting placeholder in
// the recorded transcript's project dir. Returning "" here instead — "keep
// the current binding" — left the head describing whatever it followed
// before, which after `c`/`n`, or a recycled pane id at launch, is the
// previous session.
//
// serverStart is when the tmux server started: maps older than it are another
// server's and are skipped — see paneRecordSince.
func bindCandidates(candidates []string, paths map[string]string, dir, projectsDir string, serverStart time.Time) (string, string, string) {
	for _, pane := range candidates {
		rec, ok := paneRecordSince(dir, pane, serverStart)
		if !ok {
			continue
		}
		transcript, found := transcriptForSession(projectsDir, rec.SessionID)
		if !found {
			transcript = waitingTranscript(filepath.Dir(rec.TranscriptPath))
		}
		return transcript, paths[pane], pane
	}
	// No candidate has a recorded session id yet. Still report the preferred
	// pane's live cwd so the worktree chip tracks reality; there's no
	// transcript to follow until the hook writes a map for it. The pane id is
	// reported regardless — a teardown can type into a pane whose transcript
	// is not yet known.
	return "", paths[candidates[0]], candidates[0]
}
