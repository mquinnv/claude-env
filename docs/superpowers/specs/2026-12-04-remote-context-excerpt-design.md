# Remote: conversation excerpt above the decision (short design)

Date: 2026-12-04. Size: small change. Follows the desktop layout
(`2026-12-04-remote-desktop-layout-design.md`, "B").

## Intent

When a session asks for a decision (a permission, a question, plan approval),
Michael needs to know why before he answers. Today the remote shows the dialog
text and a terminal capture, but not Claude's explanation. The transcript reader
that already exists (`webRemoteLastText` / `lastAssistantText`) only feeds the
"Claude said" box, and only when no dialog is open. The goal: show everything
since his last message (his prompt, Claude's text, and each tool call as a
one-line chip) above the decision, so he can approve or answer without reading
the terminal.

## Goals

- An excerpt of the main chain since the last genuine prompt, newest at the bottom, just above the focus card.
- Desktop (wide mode): shown expanded. Phone: a collapsed "Context" section that expands on tap.
- Costs nothing extra per poll when the transcript hasn't changed.

## Non-goals

- Tool results or output. The screen pane already shows output.
- A history or transcript viewer beyond the last prompt.
- Subagent (sidechain) activity.
- Full markdown rendering.

## Anti-goals

- Shipping raw transcript JSON or tool results to the browser. They can hold file contents and secrets.
- Any change to the phone layout beyond the collapsed section.
- Extra transcript reads per poll.

## Approaches

- **1. Add the excerpt to the existing `/api/remote/session` payload (picked).** Server-built, cached on the transcript's size and mtime like `remoteTextCache`, in step with the screen and the focus card.
- 2. A separate endpoint fetched when a session opens or its episode changes. Rejected: a second request and its own failure states, and it can go stale while Claude works.
- 3. Send the raw transcript to the browser and parse it there. Rejected: leaks tool results, and it duplicates the Go parser.

## Design

### Server (`cmd/claudemux-head`)

- New payload field `context` on `remoteSessionView`:

  ```
  "context": {
    "items": [ {"kind": "prompt"|"text"|"tool"|"queued", "text": "...", "tool": "Bash"} ],
    "truncated": bool
  }
  ```

  The field is omitted when there is no transcript or nothing to show. `tool` is set only for `kind: "tool"`.
- **Builder.** `remoteContext(events []Event) remoteContextView`, a pure function so it can be unit tested.
  - Find the newest real user turn: `Type == "user"` and `genuinePrompt` true. `last-prompt` bookkeeping events are not anchors and are skipped in the walk, so they never show as a second "You" line.
  - The prompt item is capped at 1500 runes, keeping its head, so a huge paste neither drops the anchor nor the 6000 total.
  - Emit that prompt as `prompt`, then walk the events after it in order:
    - a main-chain assistant event with text (`mainChainText`) becomes `text`;
    - each `ToolUse` on a non-sidechain assistant event becomes `tool`, with a one-line label;
    - everything else is skipped (tool results, meta events, sidechain events, harness notices).
  - If no genuine prompt is found within the seeded events, start from the oldest seeded event and set `truncated: true`.
- **Queued messages.** Messages sent while Claude is mid-turn wait in Claude Code's queue, and today the remote never shows them. Michael asked for them in this excerpt.
  - The transcript records the queue as `type: "queue-operation"` events, each with an `operation`, and with `content` where noted:

    | Operation | Content | Meaning |
    | --- | --- | --- |
    | `enqueue` | yes | message added to the queue |
    | `dequeue` | no | front message delivered |
    | `remove` | yes | that message left the queue (delivered mid-turn, or pulled back) |
    | `popAll` | yes | everything pulled back into the input |

    Counts in the local transcripts: about 13.7k `enqueue`, 9.9k `dequeue`, 3.8k `remove` and 3 `popAll`.
  - `parseEvent` keeps `content` (`QueueText`) but not `operation`. Add `QueueOp string` to `Event`.
  - The builder replays the operations across the seeded events, in order, into a pending list:
    - `enqueue` appends the content;
    - `dequeue` drops the first entry;
    - `remove` drops the first entry whose text matches;
    - `popAll` clears the list.
  - Whatever is left is emitted as `kind: "queued"` items after everything else. They don't count toward the newest-first caps (each is capped at about 500 runes; at most 10 are shown).
  - Harness traffic is not the human's message, but it IS enqueued during replay so later `dequeue`s stay aligned; it is filtered out only when producing the output (after replay, before the 10 / 500-rune caps): empty content or content starting with `<` covers task notifications and `<cross-session-message …>`, the same rule `genuinePrompt` uses.
  - Accepted risk: an `enqueue` older than the seeded window whose `dequeue` falls inside it would drop the wrong entry. A `dequeue` with an empty list is a no-op.
  - Page: a `queued` item renders like `prompt`, labelled "You · queued", at the bottom of the excerpt. On the phone the collapsed row adds "· N queued" so it's visible without expanding.
- **Tool label** (`remoteToolLabel(ToolUse) string`). Collapse to one line, then cap at about 120 runes.

  | Tool | Label |
  | --- | --- |
  | Bash | the `command`'s first line |
  | Edit, Write, Read, NotebookEdit | the base name of `file_path` |
  | Grep | the `pattern` |
  | Glob | the `pattern` |
  | Agent, Task | the `description` |
  | WebFetch | the URL's host |
  | WebSearch | the `query` |
  | anything else | empty (the chip shows only the tool name) |

- **Caps.** Keep the newest items within 40 items and 6000 runes in total, applied newest-first. A single `text` item longer than about 2000 runes is cut from its head, keeping the end, because that's where the question usually is. Any drop sets `truncated: true`.
- **Reading.** Use the same `remoteTranscriptPath` lookup and a size/mtime cache like `remoteTextCache`, so an unchanged transcript costs one stat. The cache can hold the built view, or the cached events can serve both `lastText` and `context` from one read (builder's call; there must be no second full read per poll). It uses the same `remoteTranscriptEvents` seed depth (200), which the builder may raise if prompts commonly fall outside it.
- **The existing "Claude said" focus is unchanged.** When there's no dialog, the last `text` item duplicates the focus card. The page hides the excerpt's final `text` item when the focus kind is `message`.

### Page (`webremote.html`)

- `renderDetail` renders a `.context` block before the focus card, using `el()`/`textContent` only.
  - A `prompt` item is dimmed and italic, with a "You" label.
  - A `text` item is pre-wrap. Fenced ``` blocks are split out and rendered monospace.
  - A `tool` item is a compact chip: tool name in bold, then the label, in monospace and ellipsized.
  - When `truncated` is set, a leading faint line reads "Earlier activity not shown".
- **Wide mode.** The block sits above the screen in the right column, so the right column holds the "why" and the center column holds the decision exactly as before. The block is expanded, with a "Since your last message" bar, and it takes up to 45% of the column with its own scroll. It is pinned to the bottom when new items arrive, unless the user has scrolled up (the same follow-the-bottom rule as the screen). The screen takes the rest of the column, or all of it when there's no excerpt. Both cards are kept across re-renders, so their scroll survives polls. (Placing it above the focus card in the center column was tried first. It pushed the Answer options below the fold at 1440x900 at any useful height.)
- **Phone.** The block is a collapsed `<details>`-style row, "Context · N steps". It is collapsed by default, and its open state is kept per session while the session stays on screen.
- **Re-renders.** The block is rebuilt only when the payload changes (compare a signature), so a scroll in it survives polls.

## Left to the builder

- Exact styles, and whether the chips group consecutive tools of the same kind.
- Whether to cache events or the built view.
- The seed depth, within reason.

## Verification

- Go unit tests for `remoteContext` and `remoteToolLabel`, using small hand-built event slices:
  - a prompt, text, tools, then a question;
  - sidechain and meta events skipped;
  - no prompt in the window gives `truncated`;
  - the caps;
  - each tool label, including a multi-line Bash command and missing inputs;
  - the queue replay: enqueue, dequeue, remove, popAll, harness content skipped, and a dequeue with an empty list.
- A `handleSession` test showing `context` present, and showing it absent when there is no transcript.
- Visual checks on the preview server (`TestRemotePreviewServer`, extended with a fixture transcript for one session) at 1440×900 and 390×844. The phone layout is otherwise unchanged.
