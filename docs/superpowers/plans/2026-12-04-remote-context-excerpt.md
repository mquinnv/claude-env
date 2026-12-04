# Remote Context Excerpt Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `/api/remote/session` returns a `context` excerpt (last genuine prompt → Claude's text and tool-call chips → still-queued messages), and the remote page renders it above the decision: expanded on desktop, a collapsed row on the phone.

**Architecture:**
- A pure builder in a new `cmd/claudemux-head/remotecontext.go` turns `[]Event` into a `remoteContextView`.
- `webRemote.lastText func(pane) string` is replaced by `webRemote.transcript func(pane) remoteTranscriptView`. That view carries both the last assistant text, which still feeds `buildRemoteFocus`, and the context. It comes from one cached read per transcript change, keyed on size and mtime.
- The page renders `context` with `el()`/`textContent` only.

**Tech Stack:** Go 1.x, standard `testing`, vanilla JS/CSS in `webremote.html`, Playwright MCP for visual checks.

**Spec:** `docs/superpowers/specs/2026-12-04-remote-context-excerpt-design.md`

## Global Constraints

- Never send tool results, raw JSON, or any transcript line to the browser. Only built item text goes out.
- No second full transcript read per poll. An unchanged transcript costs one `os.Stat`.
- No innerHTML/outerHTML/insertAdjacentHTML/document.write (`TestRemotePageNeverParsesHTML`).
- The phone layout is unchanged except for the new collapsed Context row. The desktop layout from the previous work (≥1200px, `WIDE`) is unchanged except for the new block.
- The glasses remote (`remoteroutes.go`: `remoteTextCache`, `lastAssistantText`) is not modified.
- Payload shape, verbatim:

  ```
  "context": {"items": [{"kind": "prompt"|"text"|"tool"|"queued", "text": "...", "tool": "Bash"}], "truncated": bool}
  ```

  - `context` is omitted when there are no items.
  - `tool` is set only for `kind: "tool"`.
- Caps:
  - newest-first, within 40 items and 6000 runes in total;
  - a single `text` item over 2000 runes keeps its last 2000 runes;
  - a tool label is collapsed to one line and capped at 120 runes;
  - `queued` items sit outside the caps: each is capped at 500 runes, and at most 10 are kept, oldest first;
  - any drop sets `truncated: true`.

## Review Focus

1. **A prompt older than the seeded window.** The excerpt starts at the oldest seeded event and sets `truncated`; it never shows an empty excerpt. Pinned by `TestRemoteContextNoPromptInWindow` (Task 1).
2. **Harness traffic posing as the human:**
   - an `isMeta` caveat, a `<task-notification>` user turn, or an enqueued `<cross-session-message …>` is never a `prompt` or a `queued` item;
   - a peer brief (`PeerBrief`) is a prompt.

   Pinned by `TestRemoteContextSkipsHarness` (Task 1).
3. **A Bash command with secrets on later lines, or a huge heredoc.** Only the first line, capped at 120 runes, becomes the chip. Pinned by `TestRemoteToolLabel` (Task 1).
4. **The transcript is rewritten or deleted between polls.** The cache re-reads on any size or mtime change. A missing file gives an empty view and no error in the payload. Pinned by `TestRemoteTranscriptCache` (Task 2).
5. **The no-dialog case.** The focus card already shows "Claude said", so the excerpt must not show that same text twice. Pinned by the Task 3 check.

---

### Task 1: Excerpt builder (pure)

**Files:**
- Modify: `cmd/claudemux-head/events.go`: parse `operation` on `queue-operation` lines into a new `Event.QueueOp string`, next to `QueueText`. Copy the comment style.
- Create: `cmd/claudemux-head/remotecontext.go`
- Create: `cmd/claudemux-head/remotecontext_test.go`

**Interfaces:**
- Consumes:
  - `Event` (`events.go`), `genuinePrompt(Event) bool` and `mainChainText(Event) bool` (`tui.go`);
  - `ToolUse{Name, Input}`;
  - `headRunes`/`tailRunes` (used in `webremote.go`).
- Produces:
  - `type remoteContextItem struct { Kind string \`json:"kind"\`; Text string \`json:"text"\`; Tool string \`json:"tool,omitempty"\` }`
  - `type remoteContextView struct { Items []remoteContextItem \`json:"items"\`; Truncated bool \`json:"truncated"\` }`
  - `func remoteContext(events []Event) remoteContextView`
  - `func remoteToolLabel(u ToolUse) string`
  - `func remoteQueued(events []Event) []string`, which replays the queue

- [ ] **Step 1: Write the failing tests** in `remotecontext_test.go`. Use a small helper that builds `Event` values by hand: the prompt with `Type: "user"`, assistant text with `Type: "assistant", UserText`, tool calls as `ToolUses`, and queue operations with `Type: "queue-operation", QueueOp, QueueText`.
  - `TestRemoteContextBasic`: `[user "fix it", assistant "Looking", assistant(ToolUses Bash{command:"go test ./..."}), user(tool_result: UserText "") , assistant "Done. Merge?"]` → Items `[{prompt "fix it"} {text "Looking"} {tool "go test ./..." Bash} {text "Done. Merge?"}]`, Truncated false.
  - `TestRemoteContextStartsAtLastPrompt`: two prompts; only the second prompt and what follows it appear.
  - `TestRemoteContextSkipsHarness`:
    - a meta user event, a user event `"<task-notification>…"`, and a sidechain assistant text are absent;
    - a `PeerBrief: true, IsMeta: true` user event is the prompt.
  - `TestRemoteContextNoPromptInWindow`: no genuine prompt → items start from the first event, Truncated true.
  - `TestRemoteContextCaps`:
    - 50 short text events after a prompt → 40 items, the newest kept, Truncated true;
    - one 3000-rune text → its last 2000 runes;
    - total over 6000 runes → the oldest are dropped, Truncated true.
  - `TestRemoteToolLabel`: table:

    | Input | Label |
    | --- | --- |
    | Bash `"echo a\necho SECRET"` | `"echo a"` |
    | Bash 300-rune command | 120 runes |
    | Edit `file_path:"/a/b/main.tf"` | `"main.tf"` |
    | Read, Write, NotebookEdit | basename |
    | Grep `pattern:"foo.*"` | `"foo.*"` |
    | Glob `pattern:"**/*.go"` | `"**/*.go"` |
    | Agent `description:"Review X"` | `"Review X"` |
    | Task | same as Agent |
    | WebFetch `url:"https://example.com/x?y"` | `"example.com"` |
    | WebSearch `query:"q"` | `"q"` |
    | `Unknown{}` | `""` |
    | Bash with no `command` | `""` |
    | non-string input value | `""`, no panic |

  - `TestRemoteQueued`:
    - enqueue a, enqueue b → `[a b]`;
    - then dequeue → `[b]`;
    - then remove "b" → `[]`;
    - enqueue a, enqueue b, popAll → `[]`;
    - dequeue on an empty list → `[]`, no panic;
    - enqueue `"<cross-session-message …>"` → ignored;
    - 12 enqueues → the oldest 10 kept;
    - a 900-rune message is capped at 500.
  - `TestRemoteContextQueuedAppended`: a prompt, a text, and enqueue "also x" → the last item is `{queued "also x"}`. The queued items are outside the 40/6000 caps: 40 texts plus 1 queued gives 41 items.
  - `TestParseEventQueueOp`: a raw line `{"type":"queue-operation","operation":"enqueue","content":"hi"}` parses to `QueueOp "enqueue"`, `QueueText "hi"`. Use whatever line-parse function `events.go` exposes; it's the function containing `if raw.Type == "queue-operation"`.

- [ ] **Step 2: Run them and confirm they fail.** `go test ./cmd/claudemux-head -run 'RemoteContext|RemoteToolLabel|RemoteQueued|ParseEventQueueOp' -v` → compile failure: undefined `remoteContext`.

- [ ] **Step 3: Implement.**
  - Add `Event.QueueOp` and parse it.
  - In `remotecontext.go`, write `remoteContext`, `remoteToolLabel` and `remoteQueued` to the spec's rules.
    - The newest-first caps apply to the prompt, text and tool items only.
    - If the cap drops the prompt itself, that is a drop and sets `truncated`.
    - Then append the `queued` items.
    - Tool items come from `ToolUses` on non-sidechain `assistant` events, in order. If one event has text and tool uses, the text goes first.

- [ ] **Step 4: Run them and confirm they pass,** then run `go test ./cmd/claudemux-head/...` → PASS, and `gofmt -l` on the changed files prints nothing.

- [ ] **Step 5: Commit.** `feat(remote): build a context excerpt from the transcript`

---

### Task 2: Serve it from `/api/remote/session`

**Files:**
- Modify: `cmd/claudemux-head/webremote.go`:
  - the `webRemote.lastText` field becomes `transcript`;
  - `webRemoteLastText()` becomes `webRemoteTranscript()`;
  - `handleSession`;
  - `remoteSessionView` gains `Context *remoteContextView \`json:"context,omitempty"\``.
- Modify: `cmd/claudemux-head/webremote_test.go` (`newTestRemoteWith` sets `r.transcript = nil`) and any test that references `lastText`.
- Test: `cmd/claudemux-head/webremote_test.go`

**Interfaces:**
- Consumes: Task 1's `remoteContext`; `remoteTranscriptPath(paneMapDir(), claudeProjectsPath(), pane)`; `newEventReader(path).SeedFromEnd(n)` and `.Seeded()`; `mainChainText`; `remoteTranscriptEvents`.
- Produces:
  - `type remoteTranscriptView struct { LastText string; Context remoteContextView }`
  - `func readRemoteTranscript(path string) remoteTranscriptView`: one seeded read. `LastText` is the newest `mainChainText` event's text, exactly as `lastAssistantText` computes it. `Context` is `remoteContext(events)`.
  - `type remoteTranscriptCache struct { mu; read func(string) remoteTranscriptView; m map[string]...{size, mod, view} }` with `get(path) remoteTranscriptView`. Mirror `remoteTextCache` (`remoteroutes.go`), including its max-entries reset (`remoteTextCacheMax`), but in its own type. Do not edit `remoteTextCache`.
  - `webRemote.transcript func(pane string) remoteTranscriptView`. It is nil in tests unless set.

- [ ] **Step 1: Write the failing tests.**
  - `TestRemoteTranscriptCache`, using a temp file and a counting `read`:
    - three `get` calls on an unchanged file → 1 read;
    - append to the file → re-read;
    - delete the file → the empty view, and `read` is not called.
  - `TestRemoteSessionContext`, using `newTestRemote` with `r.transcript` set to a func returning a fixed view with two items, for pane `%1`: GET `/api/remote/session?name=a` → decode → `v.Context` has the two items.
  - `TestRemoteSessionNoContext`: `r.transcript` returns an empty view → the JSON has no `"context"` key (check the raw body).
  - Update the existing tests that set `r.lastText` so they set `r.transcript` with `LastText`. The focus behavior must be unchanged.

- [ ] **Step 2: Run them and confirm they fail.** `go test ./cmd/claudemux-head -run 'RemoteTranscriptCache|RemoteSession' -v` → compile failure.

- [ ] **Step 3: Implement.**
  - In `handleSession`, when `s.ClaudePane != ""` and `r.transcript != nil`, fetch the view once.
    - Pass `view.LastText` to `buildRemoteFocus`, keeping the current behavior: only on a successful capture.
    - Set `v.Context = &view.Context` when it has items, even if the capture failed.
  - Construct it in `newWebRemote` as `transcript: webRemoteTranscript()`.

- [ ] **Step 4: Run the tests and confirm they pass.** `go test ./cmd/claudemux-head/...` → PASS. `gofmt -l` is clean on the changed files.

- [ ] **Step 5: Commit.** `feat(remote): serve the context excerpt with the session`

---

### Task 3: Render it on the page, and preview data

**Files:**
- Modify: `cmd/claudemux-head/webremote.html`: CSS, plus a new `renderContext(ds, d)` called from `renderDetail` before the focus card.
- Modify: `cmd/claudemux-head/webremote_preview_test.go`: set `r.transcript` on the preview remote so that:
  - `api-refactor` returns a realistic excerpt: a prompt, 3 text items including a fenced code block, 4 tool chips, and 2 queued messages;
  - `docs-pass` returns an excerpt whose last text equals its `LastText`, for the no-dialog duplicate check;
  - `schema-pick` returns a 45-item truncated excerpt.

**Interfaces:**
- Consumes: the `context` payload from Task 2; `WIDE`, `el()`, `renderDetail`, and `FOCUS_LABEL` from the page.
- Produces: `.context` block markup. Nothing later depends on it.

- [ ] **Step 1: Render.** `renderContext` returns a node, or null when there are no items.
  - If `truncated`, start with a faint line, "Earlier activity not shown".
  - `prompt`: dim and italic, with a "You" label.
  - `text`: pre-wrap. Split on ``` fences, and render fenced parts in `.mono` blocks.
  - `tool`: a chip with a bold tool name, then the label in monospace, on one line and ellipsized.
  - `queued`: like `prompt`, labelled "You · queued", with an accent border.
  - When `d.focus && d.focus.kind === 'message'`, drop the last `text` item if its text equals `d.focus.text` after trimming. The server sends `focus.text` tail-capped at 700 runes, so also drop it when the item ends with the focus text.
  - **Wide mode:** an expanded block, `max-height: 45vh`, `overflow-y: auto`. It follows the bottom on new items, unless the user scrolled up, with the same rule as the screen pane: at the bottom within 8px means follow.
  - **Phone:** a collapsed row, "Context · N steps" plus " · N queued" when there are any. Tapping it toggles the body open. Keep the open state in `S.contextOpen = {name, open}`, and reset it when `S.current` changes.
  - **Rebuild only when the payload changes.** Keep a signature (the JSON of `context` plus the duplicate-drop decision plus `WIDE.matches`), and reuse the existing node when it's unchanged. `renderDetail` builds into a fragment, so move the kept node the way the screen card is kept, or re-append the same node. Its scroll position must survive polls.

- [ ] **Step 2: Preview data.** Extend `webremote_preview_test.go` as listed under Files.

- [ ] **Step 3: Visual checks.** Run the preview server in the background:

  ```
  CLAUDEMUX_REMOTE_PREVIEW=127.0.0.1:7499 go test ./cmd/claudemux-head -run TestRemotePreviewServer -timeout 0
  ```

  Open `http://127.0.0.1:7499/remote#token=0123456789abcdef-test` with Playwright MCP. Reload after every restart.
  - **1440×900, `api-refactor`:**
    - the excerpt sits above the Permission card;
    - the chips are one line each;
    - the code block is monospace;
    - two "You · queued" items are at the bottom;
    - scroll the excerpt up and wait about 6s: the position holds.
  - **`schema-pick`:** "Earlier activity not shown" is first.
  - **`docs-pass` (no dialog):** the last text is not shown twice.
  - **390×844:** a collapsed row reads "Context · N steps · 2 queued". Tap it and it expands; after one poll it is still expanded. Everything else matches the earlier phone look: compare the list and new-session sheets byte-for-byte against fresh screenshots taken at the branch base. The detail view differs only by the new row.
  - The console shows no errors.
  - Run `rm -rf .playwright-mcp` before committing.

- [ ] **Step 4: Run the Go tests.** `go test ./cmd/claudemux-head/...` → PASS.

- [ ] **Step 5: Commit.** `feat(remote): show the conversation excerpt above the decision`

---

### Task 4: Live check (originating session)

- [ ] `go install ./cmd/claudemux-head` from the worktree, then `claudemux hook ensure`.
- [ ] The live `/remote` serves the new page: `curl` it and grep for `renderContext`.
- [ ] Michael checks a real waiting permission on the Mac and the phone.
