# Background work state design

2026-08-11

## Purpose

A session with outstanding background work — an async agent, a `run_in_background` shell —
is currently reported as `Idle`. `isWaiting()` treats `Idle` as "paused waiting on input",
so the switchboard's conductor ferries the user into a session that is busy and is not
waiting on them. That is a correctness bug in the switchboard's core promise, not a
cosmetic one.

This adds a state for "the main thread finished its turn, but work it launched is still
running", and keeps those sessions out of the waiting queue.

## Why the existing signal cannot work

`Event.IsSidechain` is parsed (`events.go:229`) and used to keep the worktree chip and
command sampling on the main thread. It cannot detect subagents, because current Claude
Code writes subagent turns to **separate files**:

```
~/.claude/projects/<slug>/<session-id>.jsonl                     ← the head tails this
~/.claude/projects/<slug>/<session-id>/subagents/agent-*.jsonl   ← isSidechain:true lives here
```

Every `isSidechain:true` entry on this machine is in a `subagents/` file. The head never
opens those. `IsSidechain` stays for its existing uses; it is not the signal here.

## What is and is not already correct

| Case | Main transcript | State today |
|---|---|---|
| Foreground agent | parent's `tool_use` stays unresolved | `Tool:Agent` — correct, unchanged |
| Async agent | `tool_use` resolves at launch, turn ends with assistant text | `Idle` — **the bug** |
| `run_in_background` Bash | same | `Idle` — **the bug** |

Only the sessions whose main thread has genuinely ended its turn are affected. Everything
`classifyState` gets right today it must keep getting right.

## Event shapes

All four verified against real transcripts, the last of them produced live in the current
Claude Code version while writing this spec.

### Launch — background Bash

`tool_result.content` is a bare string:

```
Command running in background with ID: boigiwsir. Output is being written to: …
```

### Launch — async agent

`tool_result.content` is an **array of text blocks**, not a string:

```json
[{"type":"text","text":"Async agent launched successfully. (…)\nagentId: afbbf7a8f9ee52e81 (internal ID …)\nThe agent is working i…"}]
```

The two content shapes are why the parser must concatenate text blocks rather than
assume a string. Note the async agent carries **no** `run_in_background` input flag —
keying on the tool input alone would miss every agent.

### Completion — at the moment the task finishes

A `queue-operation` event whose **top-level** `content` (not `message.content`) holds the
notification:

```json
{"type":"queue-operation","operation":"enqueue",
 "content":"<task-notification>\n<task-id>boigiwsir</task-id>\n<tool-use-id>toolu_01VSdCK…</tool-use-id>\n<output-file>…</output-file>\n<status>completed</status>…"}
```

### Completion — when the session next runs

The same payload again, delivered as an ordinary `user` turn whose text starts with
`<task-notification>`.

Both forms are handled. Removal from a set is idempotent, so seeing an id twice costs
nothing, and handling both means the feature survives either form going away.

The launch id and the notification's `<task-id>` are the same string, which is what makes
the pairing exact.

## Detection rules

**Launch** — read from the harness's own record, never from the result's text and never
from the tool that produced it. The transcript entry carrying a `tool_result` also carries
a top-level **`toolUseResult`** — a sibling of `message`, read exactly like the
`queue-operation` `content` field:

| Launch kind | Signal | The id |
|---|---|---|
| background shell | `toolUseResult.backgroundTaskId` is a non-empty string | that string |
| async agent | `toolUseResult.isAsync == true` | `toolUseResult.agentId` |
| forked background skill | `toolUseResult.background == true` | `toolUseResult.agentId` |
| resumed agent | `toolUseResult.resumedAgentId` is a non-empty string | that string |
| queued message | `toolUseResult.success` with a `pin.id`, and none of the keys above | `toolUseResult.pin.id` |

Verified across all 1915 transcripts under `~/.claude/projects` on this machine:

- `backgroundTaskId` — string, present and non-empty on **821** entries, **all** of them
  genuine shell backgroundings, **all** produced by a `Bash` tool_use, zero false
  positives (including the foreground greps whose output quotes the launch sentence).
- `isAsync` — bool, present on **1596** entries and true on every one of them; each pairs
  with a non-empty string `agentId`. All 1596 came from an `Agent` tool_use, zero false
  positives. A **foreground** agent writes no `isAsync` at all — its `toolUseResult` is a
  plain string — so `isAsync` is what separates the two dispatches the same tool makes.
- Every notified `<task-id>` matches either a `backgroundTaskId` or an `agentId`, so the
  launch id and the completion id are the same string.

Added 2026-08-16 (Claude Code 2.1.232): a **Skill that runs as a forked background
agent** (e.g. `/code-review high`) writes a third shape — `background: true` and
`status: "forked"` beside the same non-empty `agentId`, with **no `isAsync` key at
all**. The fork writes the same `subagents/agent-<id>.jsonl` liveness file as an
async agent, so it follows the agent expiry regime. One captured instance so far —
`testdata/launch-skill-fork.jsonl`; before detection learned this shape, a session
running a multi-hour forked review read as Idle the whole time. A skill that runs
inline writes `commandName`/`success` with no `agentId`, so `background` is what
separates the two dispatches the same tool makes.

Added 2026-08-17: a **`SendMessage` that resumes a stopped agent** writes a fourth
shape — `resumedAgentId`, a non-empty string, with **neither `isAsync` nor
`background`**. This is how a session picks work back up after an agent was killed,
or after the harness reports *"No completion record was found for background agent …
from the previous session"*. The resumed agent runs in the background, writes the same
`subagents/agent-<id>.jsonl` liveness file, and notifies under that same id, so it
follows the agent expiry regime. **270** of these exist across the 2008 transcripts on
this machine, all with `success: true` and a string id — captured as
`testdata/launch-agent-resume.jsonl`. `SendMessage`'s other two outcomes carry no such
key: a message *queued* for the recipient's next tool round (below), and an unreachable
recipient, which writes `success: false` with no `pin` at all. Before detection learned
this shape, a session whose only running work was a resumed agent published `Idle` to
the switchboard for the agent's whole life.

Added 2026-08-26: the **queued `SendMessage`** — `success: true`, a `pin` echoing the
recipient's id, the message *"Message queued for delivery to … at its next tool round"*,
and no `resumedAgentId` (**53** observed; captured as
`testdata/launch-agent-queued.jsonl`). This was read as "nothing started, and whatever is
running is already tracked", on the reasoning that an agent able to take delivery must
already be running. That reasoning fails once the tracker has *retired* the agent, which
a completion notification does:

```
launch (isAsync)            -> tracked
task-notification completed -> RETIRED
SendMessage, queued         -> the agent runs again, under no launch record
```

Observed live in `boats-work` on 2026-08-26: the session nudged an agent that had just
notified, the agent worked on for twenty minutes, and nothing in the transcript recorded
that run except the queued record. Nothing distinguishes this from the harmless case at
parse time, so the queued id is tracked — for an id already tracked that is a no-op, and
it deliberately does **not** restart the launch clock the switchboard shows.

Its weakness is that a `pin` also comes back for a recipient that is not one of this
session's agents (another session, a teammate), where nothing at all starts. The liveness
file settles it: an agent taking delivery has written `subagents/agent-<id>.jsonl` long
since, so a queued launch counts only while that file exists and is fresh — no spawn
grace, since there is no spawn. A non-agent recipient has no such file and is dropped on
the next poll rather than hiding the session from the conductor for two minutes.

This is structural in a way no text rule can be: a command's stdout lands *inside*
`toolUseResult.stdout` and cannot add a key beside it, so no output — no matter what it
quotes — can forge a launch.

**`toolUseResult` is frequently not an object.** 4035 entries write a bare string there
and 2728 an array. Decode it as `json.RawMessage` and attempt the object decode, ignoring
failure: a non-object leaves the event unchanged and must never fail `parseEvent` or drop
the entry, which still carries the timestamp and `tool_result` the rest of the head reads.

No correlation state is needed. There is no pending-tool_use map, no launch-capable tool
list and no id regexes: the entry that announces the launch is the entry that carries the
id, so `bgLaunches` is a plain function of one event.

### Why not text detection

It was tried twice and cannot work. No pattern distinguishes *a launch happened* from
*text about a launch*: a session that reads or greps a document quoting a launch payload
produces a tool_result containing exactly those bytes. An unanchored search fell to a Grep
hit on `agentId: agentRecord.id` and to a Read of this repo's own docs. Anchoring to the
absolute start of the text then fell to `grep` on a single file, which emits no path
prefix, so the spec's own quoted example landed at byte 0. Each round narrowed the
patterns and each was defeated by a different quoting shape — the shapes are unbounded,
so the class cannot be closed from the text side. Do not reintroduce it.

Gating on the identity of the tool that produced the result closed that class for shells,
but not for agents: the same `Agent` tool dispatches foreground and async agents, so it
still needed an `Async agent launched` substring — and a foreground agent that merely read
this repo's own spec reported a phantom launch. Tool identity also **missed** roughly 100
real launches, because it keyed on `input.run_in_background`: of the 821 observed shell
launches, **102** carry no such flag. Claude Code backgrounds a Bash on its own, in three
wordings, and the harness field is written for all of them:

| Wording | Count |
|---|---|
| `Command running in background with ID: …` | 755 |
| `Command did not complete within its Ns timeout and was moved to the background (ID: …)` | 64 |
| `Command was manually backgrounded by user with ID: …` | 2 |

An earlier version of this spec claimed the auto-backgrounded Bash was structurally
indistinguishable from a foreground `grep` quoting the same sentence. **That was false**,
and it is the sentence that would send the next reader back down the text path: the two
differ by `toolUseResult.backgroundTaskId`, which the harness writes for one and not the
other regardless of how the backgrounding was triggered.

**The remaining limitation** is that this depends on Claude Code continuing to write these
fields. If it stops, no launch is ever detected and every session reports `Idle` at the
end of its turn — the pre-branch bug, and the safe direction to fail. A false negative
costs the feature; a false positive would publish `Background` for a genuinely idle
session and hide it from the conductor, undetectably, for up to the applicable expiry
window — `bgShellMaxAge` for a shell, `bgAgentStallAge` past the agent's last transcript
write (or `bgAgentMaxAge` in the worst case, a wedged agent whose transcript keeps
advancing) for an agent — which is strictly worse than not having the feature at all.

**Completion** — a `<task-id>` extracted from a notification, recognized **structurally**:
a `queue-operation` whose top-level content, or a `user` turn whose text, *starts with*
`<task-notification>`.

Matching the literal substring `task-notification` anywhere is wrong: it appears in
ordinary prose — skill documentation quotes it — and several transcripts on this machine
contain it with no background task involved. The prefix check is the whole guard.

The id itself is read as *anything that is not markup or whitespace*, not `[A-Za-z0-9]+`:
a **named fork** is notified under an id the harness builds from its prompt, e.g.
`awhat-is-apiwebhookscallr-53690e0dfb7cf9f8`. An id the pattern cannot express is worse
here than a missed launch — the completion goes unrecognized, so the task is retired only
by an expiry timer and the session reads `Background` for minutes after its agent
finished.

## Tracking

Outstanding tasks live in model state as `id → {launch time, kind}`, updated incrementally
from each poll's **new** events. The kind is what lets expiry apply a different regime to
shells and agents (below).

Not recomputed from the event ring: `allEvents` is capped at 1000 (`tui.go:170`), and a
busy session scrolls a long-running task's launch out of the ring while it is still
running. Recomputing would silently drop it and revert to `Idle`.

### Expiry

Retirement is by completion notification; staleness is handled by liveness/caps, not by
watching for a typed prompt. A typed prompt has no effect on the tracker: an earlier
version of `observe` cleared the whole set on any `genuinePrompt` event, on the theory
that the human looking at the session made whatever it was tracking moot. That wipe was
removed 2026-08-13 — it made a session with several agents still running read `Idle` the
instant the human typed one keystroke, which sent the conductor right back into a busy
session. Completions retire tasks reliably (harness ids plus notifications), so the wipe's
safety role was already redundant with liveness/caps below.

Expiry is **per kind**, because a flat cap cannot fit both kinds at once.
Fleet measurement 2026-08-13, across real launches: 19 of 109 outstanding tasks ran past
30 minutes, and the longest-running agent ran 11 hours. A cap short enough to self-heal a
dead background shell in one sitting is far too short for a live agent, and a cap long
enough for a live agent hides a dead shell's session from the conductor for most of a
day.

1. **Background shells keep the flat 30-minute cap.** They leave no per-task file to
   check, so age since launch is the only signal there is. 30 minutes stays deliberately
   short: a backgrounded dev server runs — and stays silent — indefinitely, and a longer
   cap would hide its session from the conductor for the whole overrun.
2. **Async agents expire by transcript liveness, not age.** The harness writes each
   agent's own transcript at `<transcript dir>/<session id>/subagents/agent-<id>.jsonl`,
   and its mtime advances while the agent runs (the longest observed gap between writes is
   a single long tool call, bounded by Bash's 10-minute cap). An agent counts as alive
   while all of the following hold:
   - its transcript file's mtime is within `bgAgentStallAge` (15 minutes) of now — past
     that, the agent is gone however it died, notification or not;
   - if the file does not exist yet, the launch is within `bgAgentSpawnGrace` (2 minutes)
     of now — the ordinary gap between the launch record and the harness creating the
     file; anything older with still no file is a launch that predates a head restart, its
     agent long gone. A launch inferred from a **queued `SendMessage`** gets no such
     grace: there was no spawn, so a missing file means the recipient was never an agent
     of this session;
   - the launch is within `bgAgentMaxAge` (24 hours) of now regardless of liveness — a
     backstop against a wedged agent that keeps writing forever.

   With no `subagentsDir` configured at all — tests only; both construction paths below set
   one from the transcript path in production — an agent falls back to the shell's flat cap
   rather than counting forever. A layout the head doesn't recognize is a different failure:
   `subagentsDir` stays non-empty but points to a directory whose agent files never appear,
   so that case never reaches the flat-cap fallback — it expires via `bgAgentSpawnGrace`
   instead, the same stat-error branch that covers the ordinary gap before the file exists.

Without expiry, a task that never notifies (crashed, killed, head restarted mid-task)
would mark the session busy forever and the conductor would never visit it again —
turning a cosmetic bug into an unreachable session. Worst case now is `bgAgentStallAge`
(agents) or `bgShellMaxAge` (shells) of a wrong state that then self-heals.

### Session rotation

Both construction paths — `newModel` at startup and `switchSession` at rotation — seed a
fresh `EventReader` with `SeedFromEnd(500)` and replay that same end-anchored window through
`m.bg.observe(seeded, now)` before anything else runs. A head that starts, restarts, or
rotates while a task is already outstanding does see its launch, as long as the launch is
still inside that window.

The replay cannot resurrect finished work: completions always postdate their launches, so a
launch inside the seed window either carries its completion inside the same window —
netting to nothing, exactly as if the tracker had been running continuously — or the task
really is still outstanding. A launch older than the seed window is still missed; that
narrower gap is what expiry and liveness exist to tolerate, the same as any other launch the
tracker never saw. Re-reading the whole transcript to close it is still not worth it.

## State

A new `StateBackground` kind, which overrides **only** `StateIdle`:

- An unresolved foreground `tool_use` still wins. The main thread actively running a tool
  is the more specific truth, and that path is already correct.
- `Thinking` needs no change; it is already not-waiting.

`State.Since` is the **oldest** outstanding launch, so the duration reads as how long work
has been out rather than restarting with each new task.

### Display

```
head statusbar    ● Working 2        1:04
lobby row         ● remix     Working 2   1:04  ████░  74%  merge queue speedup
published option  Background:2
```

`isWaiting()` exact-matches `Idle` and `Tool:AskUserQuestion` and treats everything else
as not-waiting, so the conductor stops ferrying users into these sessions with **no change
to `switchboard.go` or `swconductor.go` at all**. The published value carries the count so
the lobby needs no second option.

## Parser changes

`events.go` needs three fields it does not currently expose:

1. `ToolResult.Content` is declared but tagged `json:"-"` and never populated
   (`events.go:58`). Populate it, concatenating text blocks when the content is an array
   and taking the string as-is when it is not.
2. The top-level `content` string carried by `queue-operation` events is not read at all.
   Expose it; it is where the completion signal arrives first.
3. The top-level `toolUseResult` sibling of `message` is not read at all — this is the whole
   point of the current design. `extractLaunch` decodes it into `Event.BgTaskID` /
   `Event.BgAgentID`, ignoring the (common) case where it is not a JSON object.

All three are additive. Nothing else reads these fields, so nothing else changes behavior.

## Testing

- **Launch extraction** — background Bash (string content), async agent (array content),
  a tool_result with neither marker, and a result whose text merely mentions background
  work in prose.
- **Completion extraction** — `queue-operation` form, `user` turn form, the same id from
  both (idempotent), and **skill prose containing `task-notification` mid-text, which must
  not register**.
- **Tracker** — launch then completion nets to empty; two launches and one completion
  leaves one; shell expiry at the flat 30-minute cap; agent expiry by liveness (spawn grace
  before the transcript file exists, stall age once it does, the 24-hour hard cap regardless
  of either); a genuine user prompt does not retire anything; a delivered
  `<task-notification>` user turn does not count as a genuine prompt.
- **classifyState** — idle with outstanding work → `Background`; idle with none → `Idle`
  (unchanged); unresolved tool_use with outstanding work → `Tool` (unchanged); `Since` is
  the oldest launch.
- **Publishing** — `statePublishValue` renders `Background:2`; `isWaiting` returns false
  for it.

All pure functions over event slices, tested with fixtures copied from the transcripts
quoted above.

## Known limits

- **Field drift.** If the harness stops writing `toolUseResult.backgroundTaskId` or
  `toolUseResult.isAsync`/`agentId`, detection sees no launch and every session reports
  `Idle` at the end of its turn — the pre-branch bug, and a graceful degradation rather
  than a silent wrong answer.
- **Seeding.** Work launched before the head started or rotated is recovered when the
  launch falls inside the 500-event seed window (see Session rotation, above); a launch
  older than that window is still invisible.
- **Foreground agents are unaffected**, and deliberately so — they already classify
  correctly through the unresolved `tool_use` path.

## Addendum 2026-09-04: doubt after expiry, and following `continued-in`

Two failures from one afternoon, both "the head said Idle while the pane was working".

**Expiry is a guess.** A hung `ssh` backgrounded by the Bash tool ran past
`bgShellMaxAge` (30m). The tracker dropped it, `classifyState` published `Idle`
anchored at the last Stop, and the conductor escorted the human into a pane that
still read "2 shells still running". The cap stays (a backgrounded dev server must
not hide a session forever), but a drop by cap or stall is now remembered in
`bgTracker.expired` until the next `user`/`assistant` event newer than the drop.
`classifyState` turns a non-zero count into `StateUnsure`, published as `Unsure:N`,
labelled `Unsure N`, amber dot. `isWaiting` does not match it, so the conductor
skips the session exactly as it skips `Background:N`. Live work still wins: while
anything counts, the state is `Background`.

**Parked sessions move their transcript.** A "fleet" attach parks the interactive
claude and continues the conversation in a daemon-hosted fork. The old transcript
ends with `{"type":"continued-in","continuedInSessionId":"<new>"}` and every later
turn lands in `<new>.jsonl` in the same project dir. The pane map is not rewritten
(the fork runs outside the pane, so the map hook never fires), so `mappedTranscript`
kept naming the dead file and the head read it forever. `parseEvent` now carries
`Event.ContinuedIn`; the model records `old id -> new id` in `superseded`; and
`pollData` resolves both the mapped path and its own binding through
`followContinuation` (successor must exist on disk) before deciding to rotate. Once
on the fork, the stale map resolves to the same file, so there is no bounce.

Not covered: a `!`-typed command that the harness backgrounds is recorded as a
`user` message beginning `<bash-stdout>Command did not complete within its ...` with
no `toolUseResult`, so it is never tracked at all. Process liveness (snapshot-zsh
children of the pane's claude pid) would catch it; deliberately left for a later
change.

Also not covered: doubt has no lifetime of its own. `Unsure` persists until the
next conversation turn, so a deliberately backgrounded dev server that outlives
its cap hides its session from the conductor until the human types there (the
amber lobby row stays visible indefinitely). A decay on the doubt itself, or a
process-liveness check that can positively confirm the work is still running
(or gone), is a possible follow-up.

## Addendum 2026-12-01: notifications that are not completions

**Symptom.** In `cd-receiver` on 2026-12-01, the conductor sent the human into the
session twice while its async agents were still running. Replaying that transcript
through `bgTracker` showed agent `a090f17958c1c9d47` tracked at launch and retired
four minutes later by a `queue-operation` carrying this payload, while the agent's
own `subagents/agent-<id>.jsonl` was still being written:

```
<task-notification>
<task-id>a090f17958c1c9d47</task-id>
<tool-use-id>…</tool-use-id>
<output-file>…</output-file>
<status>completed</status>
<summary>Agent "Fold suggestions into PR 15" is waiting on its own background work</summary>
<note>This agent stopped with background work of its own still running. It may resume on its own when that work completes or reports, and the same task-id notifies again if it does; the result below may be interim.</note>
<result>This agent has not reported yet: it is waiting on its own background work and will deliver its report through SubagentHandback when that finishes.
</result>
<usage>…</usage>
</task-notification>
```

`bgCompletions` retired any notification with a `<status>`, and this one says
`completed`. With nothing else outstanding, `classifyState` published `Idle`.

**No structural signal.** The `queue-operation` and its `queued_command` attachment
record the same `commandMode: "task-notification"`, `origin` (`producer:
"session-task"`), status and usage as a final notification. Only the text says the
agent is still running.

**Wordings.** Every distinct `<note>` across this machine's transcripts on
2026-12-01 was surveyed. Three say the agent is still running:

| Case | Status | Summary | Note says | Seen |
|---|---|---|---|---|
| interim | `completed` | `… is waiting on its own background work` | `… the result below may be interim.` | 974 |
| late messages | `completed` | `… finished` | `… The agent is being resumed with them and will notify again.` | 16 |
| user resume | none | `… was resumed by the user` | `… it is running again. …` | 4 |

Each of the 956 interim notifications seen in a structured payload was followed by a
`finished` notification under the same id (sometimes after several interim ones).

**Rule.** `bgStillRunningRe` matches those phrases inside the `<note>` element, or
the interim `<summary>`. It applies only to a payload that already passed the
`<task-notification>` prefix check, so prose quoting it (such as this spec) matches
nothing. A matching notification:

- is **not** a completion, whatever its status;
- **is** a liveness record, treated like a queued `SendMessage` (`Agent`, `Queued`):
  a no-op for an id already tracked (the launch time the switchboard shows does not
  move), and for an untracked id it counts only while the agent's transcript exists
  and is fresh, with no spawn grace. That revives an agent the user resumed after its
  final notification, and keeps one the head never saw launch.

The final notification (`… finished`, the ordinary note) retires the id as before.

**Limit.** While an interim agent waits, its liveness is still its transcript's
mtime. In `cd-receiver` the file kept advancing. An agent that waits silently on a
background shell for longer than `bgAgentStallAge` (15m) expires into `Unsure`.
`Unsure` is not `Idle`, so the conductor still skips the session.

**ListAgents.** At the same moment, Claude Code's own `ListAgents` listed
`a090f17958c1c9d47 · general-purpose · completed` while the agent ran. It reads the
same task status, so it has the same blind spot. That is in Claude Code, outside
claudemux.
