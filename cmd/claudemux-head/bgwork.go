package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Tracking work a session launched and then stopped waiting on: async agents,
// background shells and monitors. All resolve their tool_use at LAUNCH, so the main
// thread's turn ends and classifyState would otherwise call the session Idle —
// which isWaiting reads as "waiting on the human", sending the switchboard's
// conductor into a session that is busy.
//
// Whether a launch happened is decided by the harness's own record on the
// tool_result entry — Event.BgTaskID, Event.BgAgentID, Event.BgQueuedAgentID
// and Event.BgMonitorID, read from the top-level `toolUseResult` — never by
// the result's text. That covers all six ways background work starts: a
// backgrounded shell, an async agent, a forked background skill, a SendMessage
// that RESUMES a stopped agent, a SendMessage the harness only QUEUED, which
// sets an agent running again after its previous run has already notified,
// and a Monitor (see extractLaunch for each record's shape). Completions are
// recognized by the notification that carries the same id back, except a
// Monitor's streamed events, which share its id (see bgStatusRe), and by a
// TaskStop's own result, since a stopped task is never notified. A
// notification saying an agent is still running (interim, resumed, or
// resuming with late messages) is not a completion: it keeps or re-registers
// the agent on the same transcript-proved terms as a queued SendMessage (see
// bgStillRunningRe). See
// docs/superpowers/specs/2026-08-11-background-work-state-design.md for the
// verified event shapes.
//
// Text detection was tried twice and cannot work: no pattern distinguishes "a
// launch happened" from "text about a launch", because a session that reads or
// greps a document quoting a launch payload produces a tool_result containing
// exactly those bytes — this repo's own spec is such a document. It also missed
// ~100 real launches, since Claude Code backgrounds a Bash on its own when it
// overruns its timeout and announces that in wordings no pattern knew. The
// harness field is immune to both: a command's stdout lands in
// `toolUseResult.stdout` and cannot fabricate a sibling key, and the field is
// written for every backgrounding however it was triggered.

// bgTaskIDRe pulls the id out of a completion notification. That id is the same
// string the launch recorded — verified across this machine's transcripts,
// where every notified id matches either a backgroundTaskId or an agentId.
//
// The id charset is deliberately "anything that isn't markup or whitespace",
// not [A-Za-z0-9]: a NAMED fork is notified under an id the harness builds from
// its prompt, e.g. `awhat-is-apiwebhookscallr-53690e0dfb7cf9f8`. An id the
// pattern cannot express is worse than a missed launch — the completion goes
// unrecognized, so the task is only ever retired by an expiry timer and the
// session reads Background for minutes after its agent finished.
var bgTaskIDRe = regexp.MustCompile(`<task-id>([^<>\s]+)</task-id>`)

// bgNotificationPrefix opens a task-notification payload. Recognition is a
// PREFIX check, never a substring search: the literal tag appears in ordinary
// prose — skill documentation quotes it — and a substring match would retire
// tasks that are still running.
const bgNotificationPrefix = "<task-notification>"

// bgLaunch is one background launch as the harness recorded it: the id the
// completion notification will carry back, and which kind of work it is —
// the kinds expire differently (see the constants below).
type bgLaunch struct {
	ID    string
	Agent bool
	// Queued marks the weak record: a SendMessage the harness only queued,
	// which starts an agent running again when its previous run had already
	// notified, but which is also what a message to a non-agent recipient
	// looks like. Such a launch counts only while the agent's own transcript
	// proves it — no spawn grace, since the file is already there.
	Queued bool
	// Monitor marks a Monitor launch, which ends at Timeout (zero for a
	// persistent monitor) rather than at either cap below.
	Monitor bool
	Timeout time.Duration
}

// bgLaunches returns the background work this event started. An entry
// carries at most one.
func bgLaunches(e Event) []bgLaunch {
	var ids []bgLaunch
	if e.BgTaskID != "" {
		ids = append(ids, bgLaunch{ID: e.BgTaskID})
	}
	if e.BgAgentID != "" {
		ids = append(ids, bgLaunch{ID: e.BgAgentID, Agent: true})
	}
	if e.BgQueuedAgentID != "" {
		ids = append(ids, bgLaunch{ID: e.BgQueuedAgentID, Agent: true, Queued: true})
	}
	if e.BgMonitorID != "" {
		ids = append(ids, bgLaunch{ID: e.BgMonitorID, Monitor: true, Timeout: e.BgMonitorTimeout})
	}
	// A notification saying the agent is still running is the harness's own
	// word that this id is live, so it counts as the weak, transcript-proved
	// record: it keeps an agent tracked if a launch was missed, and revives
	// one the user resumed after its final notification retired it.
	for _, id := range bgStillRunning(e) {
		ids = append(ids, bgLaunch{ID: id, Agent: true, Queued: true})
	}
	return ids
}

// bgStillRunningRe recognizes the notifications the harness sends about an
// agent that has NOT finished. They share the completion's id and most of its
// shape, and two of the three carry <status>completed</status>, so without
// this check the head retired a running agent and published Idle (2026-12-01,
// cd-receiver: the conductor sent the user into that session twice while its
// agents ran). Wordings, from this machine's transcripts on 2026-12-01:
//
//   - interim (974 seen): the agent stopped with background work of its own
//     still running. Summary "… is waiting on its own background work", note
//     ending "the result below may be interim", status completed. Every one
//     observed was followed by a "finished" notification under the same id.
//   - late messages (16): "… The agent is being resumed with them and will
//     notify again." Summary "… finished", status completed.
//   - user resume (4 real ones): "The user resumed this agent from its
//     transcript view; it is running again." No status.
//
// The notification carries no structural field that tells these apart: the
// queue-operation and its queued_command attachment record the same
// origin/producer, status and usage as a final one. The note text is the
// only signal, so the match is held to the <note> and <summary> elements of a
// payload that already passed the prefix check.
var bgStillRunningRe = regexp.MustCompile(
	`<note>[^<>]*(?:the result below may be interim|it is running again|will notify again)[^<>]*</note>` +
		`|<summary>[^<>]*is waiting on its own background work</summary>`)

// bgNotifications returns the task-notification payloads this event carries,
// in both delivery forms (see bgCompletions).
func bgNotifications(e Event) []string {
	var out []string
	for _, text := range []string{e.QueueText, e.UserText} {
		if strings.HasPrefix(strings.TrimSpace(text), bgNotificationPrefix) {
			out = append(out, text)
		}
	}
	return out
}

// bgStillRunning returns the ids this event reports as still running: a
// notification about an agent that has stopped for now but will notify again.
func bgStillRunning(e Event) []string {
	var ids []string
	for _, text := range bgNotifications(e) {
		if !bgStillRunningRe.MatchString(text) {
			continue
		}
		if m := bgTaskIDRe.FindStringSubmatch(text); m != nil {
			ids = append(ids, m[1])
		}
	}
	return ids
}

// bgStatusRe and bgMonitorExpiredRe tell a task's last notification from a
// Monitor's streamed events, which arrive under the same id while it runs.
// Across this machine's transcripts on 2026-10-02, every notification that
// ends a task carries a <status> (3886 of them), including the "stream ended"
// that closes a Monitor. The 366 streamed events carry an <event> and no
// <status>. The one event that ends a monitor is its expiry notice (10
// observed), which says so in the event text.
var (
	bgStatusRe         = regexp.MustCompile(`<status>[^<>]*</status>`)
	bgMonitorExpiredRe = regexp.MustCompile(`<event>\[Monitor expired`)
)

// bgCompletions returns the ids this event reports as finished. Both delivery
// forms count: the queue-operation that lands the moment the task ends, and the
// user turn carrying the same payload once the session wakes to consume it.
// Retiring an id twice is harmless, and handling both means the feature
// survives either form going away. A notification that says the agent is
// still running (bgStillRunningRe) is not a completion, whatever its status.
//
// A TaskStop is the one ending that sends no notification at all: the harness
// kills the task and records only the stop's own result (Event.BgStoppedID).
// Counting on the notification alone kept a killed shell "running" for the
// rest of bgShellMaxAge, holding the session busy — and a teardown's ready
// gate shut — for up to half an hour after the work was gone.
func bgCompletions(e Event) []string {
	var ids []string
	if e.BgStoppedID != "" {
		ids = append(ids, e.BgStoppedID)
	}
	for _, text := range bgNotifications(e) {
		if !bgStatusRe.MatchString(text) && !bgMonitorExpiredRe.MatchString(text) {
			continue // a Monitor event: the monitor is still running
		}
		if bgStillRunningRe.MatchString(text) {
			continue // an interim notice: the agent will notify again
		}
		if m := bgTaskIDRe.FindStringSubmatch(text); m != nil {
			ids = append(ids, m[1])
		}
	}
	return ids
}

// Expiry, per kind. A task that never notifies — killed, crashed, launched
// before a head restart — must not mark the session busy forever: the
// conductor would never visit it again, a worse bug than a stale count.
//
// Async agents have ground truth on disk: the harness writes each agent's own
// transcript at <transcript dir>/<session id>/subagents/agent-<id>.jsonl and
// its mtime advances while the agent runs (longest observed gap between
// writes is a single long tool call, bounded by Bash's 10-minute cap).
// bgAgentStallAge past the last write means the agent is gone however it
// died; bgAgentMaxAge backstops a wedged agent that keeps writing forever;
// bgAgentSpawnGrace covers the moment between the launch record and the
// file's creation. Fleet measurement 2026-08-13: real agents run hours (max
// observed 11h), which is why a flat 30-minute cap cannot work for them.
//
// Background shells leave no per-task file, so they keep the flat cap. It
// stays at 30 minutes deliberately: a backgrounded dev server runs (and
// stays silent) indefinitely, and a longer cap would hide its session from
// the conductor for the whole overrun.
const (
	bgShellMaxAge     = 30 * time.Minute
	bgAgentMaxAge     = 24 * time.Hour
	bgAgentStallAge   = 15 * time.Minute
	bgAgentSpawnGrace = 2 * time.Minute
)

// A Monitor states its own lifetime on the launch record and the harness ends
// it there, so that is its expiry. The shell cap is the wrong one, because a
// monitor routinely outlives it (timeouts up to an hour are common).
// bgMonitorGrace covers the gap between the harness ending it and the notice
// landing. A persistent monitor has no timeout and runs until the session
// ends, so it falls back to bgAgentMaxAge.
const bgMonitorGrace = 2 * time.Minute

// bgTask is one tracked launch: when it started and which expiry regime
// applies to it.
type bgTask struct {
	at    time.Time
	agent bool
	// queued is bgLaunch.Queued carried forward: this entry rests on a
	// queued SendMessage rather than a launch record, so it never gets the
	// spawn grace.
	queued bool
	// monitor and timeout are bgLaunch.Monitor and bgLaunch.Timeout carried
	// forward.
	monitor bool
	timeout time.Duration
}

// bgTracker holds the background tasks a session has launched and not yet
// seen finish, keyed by task id.
//
// Accumulated from observed events rather than recomputed from the event
// ring: allEvents is capped, so a busy session scrolls a long-running task's
// launch out while it is still running, and a recompute would silently call
// the session Idle again.
type bgTracker struct {
	tasks map[string]bgTask
	// subagentsDir is where this session's async agents write their own
	// transcripts (see subagentsDirFor). Empty means no liveness source at
	// all (tests only — production always sets one from the transcript
	// path): agents then fall back to the shell cap rather than counting
	// forever.
	//
	// An unexpected production layout is a DIFFERENT failure and does not
	// land here: subagentsDirFor always returns a non-empty path, so if
	// Claude Code ever moves where it writes agent transcripts,
	// subagentsDir stays non-empty but points at a directory whose agent
	// files never appear. That never reaches the empty-dir fallback above —
	// alive's os.Stat keeps erroring, so every agent expires via
	// bgAgentSpawnGrace (~2 minutes after launch) instead. If agent
	// detection ever seems to be quietly capping out fast, this is where to
	// look first.
	subagentsDir string

	// expired counts launches that outstanding dropped because their
	// liveness regime gave up on them — a cap or a stalled transcript —
	// never because a completion arrived. expiredAt is when the latest such
	// drop happened.
	//
	// An expiry is a guess about work the head can no longer see. Publishing
	// a confident Idle on it is what sent the conductor into a session
	// whose pane still read "2 shells still running" (2026-09-04, a hung
	// ssh past bgShellMaxAge). classifyState turns a non-zero count into
	// StateUnsure, which isWaiting does not match. The doubt clears on the
	// next conversation event newer than expiredAt (see observe): a human
	// prompt or an assistant turn means someone engaged, and the Stop that
	// follows is a real one.
	expired   int
	expiredAt time.Time
}

// subagentsDirFor maps a session transcript path to the directory holding
// that session's per-agent transcripts, as Claude Code lays them out:
// <dir>/<session id>/subagents/.
func subagentsDirFor(jsonlPath string) string {
	base := strings.TrimSuffix(filepath.Base(jsonlPath), ".jsonl")
	return filepath.Join(filepath.Dir(jsonlPath), base, "subagents")
}

func newBgTracker() bgTracker {
	return bgTracker{tasks: map[string]bgTask{}}
}

// observe folds one batch of new events into the tracker.
func (b *bgTracker) observe(events []Event, now time.Time) {
	if b.tasks == nil {
		b.tasks = map[string]bgTask{}
	}
	for _, e := range events {
		at := parseTimestampOr(e.Timestamp, now)

		// A newer conversation event resolves any doubt an expiry left —
		// bookkeeping types (attachment, system, snapshots) are written with
		// nobody present and do not count.
		if b.expired > 0 && (e.Type == "user" || e.Type == "assistant") && at.After(b.expiredAt) {
			b.expired = 0
			b.expiredAt = time.Time{}
		}

		for _, id := range bgCompletions(e) {
			delete(b.tasks, id)
		}
		for _, l := range bgLaunches(e) {
			// A queued message to work already being counted changes
			// nothing — least of all when that work started, which is what
			// the switchboard shows as the session's Background age.
			if _, tracked := b.tasks[l.ID]; tracked && l.Queued {
				continue
			}
			task := bgTask{at: at, agent: l.Agent, queued: l.Queued, monitor: l.Monitor, timeout: l.Timeout}
			// A launch the head never once saw alive is history, not news: a
			// seed replaying an 8-hour-old shell that never notified must not
			// be counted, because it would expire on the very next poll and
			// manufacture doubt that no replayed event can clear (expiredAt
			// is newer than all of them). Only OLD records qualify — a
			// record younger than the shortest liveness window cannot be
			// dead unless it is a queued revival of an agent whose
			// transcript is stale, and that is live news: it is tracked, and
			// if the agent stays silent it expires into doubt as before.
			if _, tracked := b.tasks[l.ID]; !tracked && now.Sub(at) > bgAgentSpawnGrace && !b.alive(l.ID, task, now) {
				continue
			}
			b.tasks[l.ID] = task
		}
	}
}

// outstanding reports how many launches are still counting and when the
// oldest of them started. Dead entries are dropped as they are found, so a
// stale tracker heals itself without a separate sweep — but each drop is
// remembered in expired until the next conversation turn (see unsure).
func (b *bgTracker) outstanding(now time.Time) (int, time.Time) {
	var oldest time.Time
	for id, task := range b.tasks {
		if !b.alive(id, task, now) {
			delete(b.tasks, id)
			b.expired++
			b.expiredAt = now
			continue
		}
		if oldest.IsZero() || task.at.Before(oldest) {
			oldest = task.at
		}
	}
	return len(b.tasks), oldest
}

// unsure reports how many launches the tracker gave up on since the last
// conversation turn — dropped by expiry, not retired by a completion. Zero
// means every retirement so far was a fact.
func (b *bgTracker) unsure() int {
	return b.expired
}

// alive decides whether an unfinished launch still counts — see the expiry
// constants for the regime rationale. The os.Stat here runs per outstanding
// agent per poll (~1/s), a handful of stats at most.
func (b *bgTracker) alive(id string, task bgTask, now time.Time) bool {
	if task.monitor {
		if task.timeout == 0 {
			return now.Sub(task.at) <= bgAgentMaxAge
		}
		return now.Sub(task.at) <= task.timeout+bgMonitorGrace
	}
	if !task.agent {
		return now.Sub(task.at) <= bgShellMaxAge
	}
	if now.Sub(task.at) > bgAgentMaxAge {
		return false
	}
	if b.subagentsDir == "" {
		return now.Sub(task.at) <= bgShellMaxAge
	}
	fi, err := os.Stat(filepath.Join(b.subagentsDir, "agent-"+id+".jsonl"))
	if err != nil {
		// No file yet. A real launch is allowed the moment it takes the
		// harness to create one; a queued SendMessage is not, because an
		// agent already running has written its transcript long since, so a
		// missing file means the recipient was never an agent of this
		// session and nothing here is running.
		return !task.queued && now.Sub(task.at) <= bgAgentSpawnGrace
	}
	return now.Sub(fi.ModTime()) <= bgAgentStallAge
}
