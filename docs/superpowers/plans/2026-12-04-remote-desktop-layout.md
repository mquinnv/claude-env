# Remote Desktop Layout Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** At wide widths, `/remote` becomes a three-column conductor (session list | decision | live screen) driven from the keyboard, and the phone layout stays exactly as it is.

**Architecture:** Everything lives in `cmd/claudemux-head/webremote.html` (CSS plus vanilla JS, embedded via `webRemoteHTML`). Wide mode is a `@media (min-width: 1100px)` block plus a single `WIDE = matchMedia(...)` used in JS. `#main` stays the single render target. In wide mode it becomes a two-column CSS grid, with `.screen-card` pinned to the right column. That way `renderDetail`'s swap/keep logic for the screen card doesn't change. A new fixed `<aside id="sidebar">` holds the list. The composer stays `position: fixed`, inset to the center column. A Go test gated by an environment variable runs the real handler with fake sessions, so the page can be previewed in a browser.

**Tech Stack:** Go 1.x (`net/http`, `httptest`), plain HTML/CSS/JS, Playwright MCP for visual verification.

**Spec:** `docs/superpowers/specs/2026-12-04-remote-desktop-layout-design.md`

## Global Constraints

- Below the breakpoint, the page renders and behaves exactly as before (anti-goal: phone regression).
- Do not change the API or the Go handlers. `webremote.go` is untouched.
- Do not add `innerHTML`, `outerHTML`, `insertAdjacentHTML` or `document.write` (`TestRemotePageNeverParsesHTML`). Build the DOM with `el()`/`textContent`.
- Shortcuts act only when `WIDE.matches`, never while focus is in an `input`/`textarea`, never with Meta/Ctrl/Alt held, and never while `#sheet`, `#newSheet` or `#confirmHost` content is open.
- A shortcut does its work by calling `.click()` on the existing button (or `openSession`, `openNewSheet`, or focusing `#input`). It never calls `doKey`/`doSend` directly, so the episode and undo behavior stays identical to a click.
- Breakpoint: 1100px. Columns: sidebar `--side-w: 280px`, screen `--screen-w: clamp(420px, 38vw, 720px)`, center content max 760px.

## Review Focus

1. **Typing in the composer while a dialog is open.** Digits or `s` typed in `#input` must not press keys in the session. Pinned in the Task 3 check "type `1s/` in the composer".
2. **Window resized across 1100px while a session is open.** The layout switches cleanly: no stale sidebar on the phone, no missing ☰, and the composer is positioned correctly. Pinned in the Task 2 check "resize 1440 → 390 → 1440".
3. **Long screen output with polling.** The screen column keeps its scroll position across re-renders, and it follows the bottom only when it was already at the bottom (existing `SCR` behavior). Pinned in the Task 2 check "scroll the screen up, wait two polls".
4. **No session open (all clear), and setup (no token).** In wide mode the sidebar still lists sessions in the all-clear state, and it is hidden in setup. Pinned in Task 2's checks.
5. **`j`/`k` at the ends of the list, and when the current session is not in the list.** At the ends nothing happens, with no wraparound. If the current session isn't listed, `j` opens the first row. Pinned in the Task 3 check.

---

### Task 1: Local preview server

**Files:**
- Create: `cmd/claudemux-head/webremote_preview_test.go`

**Interfaces:**
- Produces: `CLAUDEMUX_REMOTE_PREVIEW=127.0.0.1:7499 go test ./cmd/claudemux-head -run TestRemotePreviewServer -timeout 0` serves the real remote at `http://127.0.0.1:7499/remote#token=0123456789abcdef-test` until killed. Later tasks use it for every visual check.

- [ ] **Step 1: Write `TestRemotePreviewServer`**

When `os.Getenv("CLAUDEMUX_REMOTE_PREVIEW")` is empty, call `t.Skip`. Otherwise, build a fleet with `testFleet(...)` holding five sessions:
- `api-refactor`: waiting, dialog, with the permit screen from `remoteScreenText(readFixture(t, "dialog_permit_bash_ansi.txt"), remoteScreenLines)`
- `schema-pick`: waiting, dialog, with `dialog_ask_single_ansi.txt`
- `docs-pass`: waiting at an idle prompt, with `idleScreen("")`. Add ~120 lines of scrollback above it, so the screen pane can be scrolled.
- `phenix-build`: busy
- `old-spike`: deferred, with a reason

Each session needs its own `ClaudePane` and a matching `ft.screens` entry. Copy how `remoteroutes_test.go` and `webremote_test.go` build waiting, dialog and deferred `swSession` values. The fields the queue reads are in `webremote.go` (`remoteSession` near line 423). Use `newTestRemote(t, fleet, &fakeSuggester{out: []remoteSuggestion{...two text suggestions...}})`. Serve `h` with `http.ListenAndServe` on the environment address. `remoteDoRaw` sets `RemoteAddr`/`Host` for the tailnet guard. If the real listener is refused by `webAllow{}`, wrap `h` in a handler that rewrites `r.RemoteAddr = "127.0.0.1:5555"` and `r.Host = "localhost:7474"` before delegating.

- [ ] **Step 2: Check that it skips and still compiles in the normal run**

Run: `go test ./cmd/claudemux-head -run TestRemotePreviewServer -v`
Expected: `--- SKIP`.

- [ ] **Step 3: Serve it and load it**

Run the step's command in the background. Then, with Playwright MCP, open `http://127.0.0.1:7499/remote#token=0123456789abcdef-test` at 390×844.
Expected: the page shows `api-refactor` with a Permission focus and numbered options, and the header reads `3 waiting`.

- [ ] **Step 4: Save the phone baselines**

Take Playwright screenshots at 390×844 of:
- the first waiting session
- the ☰ sheet open
- the ＋ sheet open

Save them as `/private/tmp/claude-501/s/849201037274/scratchpad/baseline-phone-{detail,list,new}.png`. Task 2 compares against them.

- [ ] **Step 5: Commit**

```bash
git add cmd/claudemux-head/webremote_preview_test.go
git commit -m "test(remote): env-gated preview server with fake sessions"
```

---

### Task 2: Wide three-column layout

**Files:**
- Modify: `cmd/claudemux-head/webremote.html`: CSS (new `@media (min-width: 1100px)` block at the end of `<style>`), markup (`<aside id="sidebar">` after `<header>`), `render()`, `renderSheet()`, `sessionRow()`, `renderDetail()` (screen card only), and a `WIDE` listener near the viewport code at the end of the script.

**Interfaces:**
- Consumes: the Task 1 preview server.
- Produces:
  - `const WIDE = window.matchMedia('(min-width: 1100px)')`
  - `function sessionGroups(): Array<[label: string, rows: session[]]>`, the grouping currently inline in `renderSheet`, which now uses it
  - `function renderSidebar()`, which fills `#sidebar`
  - rows built by `sessionRow(s)` carry `data-name="<s.name>"`, and get the class `current` when `s.name === S.current`

Task 3 relies on these names.

- [ ] **Step 1: Extract `sessionGroups()` and add `renderSidebar()`**

- `renderSheet()` iterates `sessionGroups()` and its output is unchanged.
- `renderSidebar()` clears `#sidebar` and renders the same groups with `sessionRow`. When there are no sessions, it shows the "No sessions." note.
- `sessionRow` sets `r.dataset.name` and toggles `current`.
- `render()` calls `renderSidebar()` when `WIDE.matches && token`. The sidebar is hidden (`.hidden`) when there's no token.

- [ ] **Step 2: Add the wide CSS**

Inside `@media (min-width: 1100px)`:
- `:root` sets `--side-w`/`--screen-w`.
- `#sidebar` is `position: fixed`. Its top is the header's bottom (measure the header once into `--head-h` in JS on `WIDE` change and on resize). Its left is 0 and its width is `--side-w`. It scrolls independently, with a border on the right. On phones it is `display: none`.
- `.row.current` gets an accent border and a `--panel2` background.
- `main`:
  - `max-width: none`
  - `margin-left: var(--side-w)`
  - `display: grid`
  - `grid-template-columns: minmax(0, 760px) var(--screen-w)`
  - `column-gap: 24px`
  - `align-items: start`
  - `justify-content: center`
  - Children default to `grid-column: 1`.
- `.screen-card`:
  - `grid-column: 2`
  - `grid-row: 1 / span 50`
  - `margin-top: 0`
  - `position: sticky`
  - `top: calc(var(--head-h) + 12px)`
- `.screen`:
  - `max-height: calc(100vh - var(--head-h) - 80px)`
  - `font-size: 12.5px`
  - `.screen.tall` behaves the same.
  - `.screen-toggle` is hidden.
- `.composer`:
  - `left: var(--side-w)`
  - `right: calc(var(--screen-w) + 24px)`
  - `.composer-inner` has `max-width: 760px`.
- `#listBtn` is hidden.
- `#newSheet`:
  - `inset: 8vh auto auto 50%`
  - `transform: translateX(-50%)`
  - `width: min(640px, 92vw)`
  - `max-height: 80vh`
  - `border-radius: var(--radius)`
  - `border: 1px solid var(--line)`
  - `box-shadow`
  - `#sheet` stays hidden.
- `.toast` is centered over the center column:
  - `left: var(--side-w)`
  - `right: calc(var(--screen-w) + 24px)`
  - `margin: 0 auto`
- `.confirm-back` uses `align-items: center`, and `.confirm` has `max-width: 480px` with a full `border-radius`.

- [ ] **Step 3: Handle the change event**

When `WIDE` changes, re-measure `--head-h`, call `closeSheet()`, then call `render()` and `setComposerHeight()`.

- [ ] **Step 4: Check the phone (preview server)**

At 390×844, take the same three screenshots as the Task 1 baselines and compare them side by side.
Expected: no visible difference.

- [ ] **Step 5: Check the desktop (preview server)**

At 1440×900 and 1920×1080:
- The three columns show.
- The sidebar lists Waiting · 3, Working · 1, Deferred · 1, and `api-refactor` is highlighted.
- The screen fills the right column's height.
- The composer sits under the center column and doesn't overlap the screen.
- Clicking `docs-pass` in the sidebar opens it and moves the highlight.

Then:
- **Scroll check:** scroll the screen up, wait two polls (~6s). The scroll position holds.
- **Resize check:** resize 1440 → 390 → 1440. The phone layout returns with the ☰ button, then the desktop layout returns with the sidebar.
- **Setup check:** clear `localStorage` and reload. The setup page shows with no sidebar.

- [ ] **Step 6: Run the Go tests**

Run: `go test ./cmd/claudemux-head/...`
Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add cmd/claudemux-head/webremote.html
git commit -m "feat(remote): three-column desktop layout with a persistent session list"
```

---

### Task 3: Decision emphasis and keyboard shortcuts

**Files:**
- Modify: `cmd/claudemux-head/webremote.html`: the wide CSS block, `renderDetail()` (dialog option buttons, the bare `.key` digit buttons, a hint line), `suggestionChip()` (key suggestions), the composer `keydown` handler, and a new document `keydown` handler.

**Interfaces:**
- Consumes: `WIDE`, the `.row[data-name]` rows in `#sidebar`, `openSession(name)`, `openNewSheet()`, the buttons `#skipBtn`/`#deferBtn`/`#escBtn`.
- Produces: digit buttons carry `data-key="<digit>"`.

- [ ] **Step 1: Mark the digit buttons**

Set `b.dataset.key = k` on:
- each `.opt` button in the dialog block
- each bare `1`–`4` `.key` button
- each key suggestion's `.sugg-send`

- [ ] **Step 2: Emphasize the decision (wide CSS only)**

- `.focus`: padding 16px, and `.focus-label` at 13px in `--accent`.
- `.focus-text`: 17px. Permit/plan text stays monospaced, at 14px.
- `.opts`: `display: grid` with `grid-template-columns: repeat(auto-fill, minmax(220px, 1fr))`.
- When `WIDE.matches && (ds.waiting || ds.dialog)`, `renderDetail` appends `el('div', 'kbd-hint', '1–9 choose · j/k next/prev · s skip · d defer · / reply · n new')` right after the Answer/Suggested block. `.kbd-hint` is `display: none` outside the media block, and faint 12px inside it.

- [ ] **Step 3: Add the shortcut handler**

The handler is `document.addEventListener('keydown', onShortcut)`. It returns early when any of these is true:
- `!WIDE.matches`
- `!token`
- `e.metaKey || e.ctrlKey || e.altKey || e.isComposing`
- `e.target.closest('input, textarea, [contenteditable]')`
- `#sheet` or `#newSheet` is not hidden
- `$('confirmHost').childNodes.length`

Then it maps keys:

| Key | Action |
| --- | --- |
| `1`–`9` | first `#main [data-key="<d>"]`, then `.click()` |
| `j` / `ArrowDown` | open the next row |
| `k` / `ArrowUp` | open the previous row |
| `s` | `#skipBtn` if not hidden |
| `d` | `#deferBtn` |
| `Escape` | `#escBtn` if not hidden |
| `/` or `r` | `#input.focus()` |
| `n` | `openNewSheet()` |

For `j`/`k`, the rows are `Array.from($('sidebar').querySelectorAll('.row[data-name]'))`. Find the row whose name is `S.current`. If there isn't one, `j` opens the first row and `k` does nothing. At either end, do nothing. Opening means `openSession(name)`.

Call `e.preventDefault()` only when a key was handled.

In the existing composer `keydown` handler, add: when `Escape` is pressed and `WIDE.matches`, `input.blur()` and `e.preventDefault()`. The handler sends nothing.

- [ ] **Step 4: Check on the preview server at 1440×900**

- On `api-refactor`, press `1`. An Undo toast appears saying "Pressing 1 (…) in api-refactor". Press Undo, and nothing is sent: check the preview server's fake records no `keys … 1` call by watching for no further toast. The undo path is unchanged.
- Press `j`. `schema-pick` opens and the highlight moves. Press `k`. Back to `api-refactor`. Press `k` at the top. Nothing happens.
- Press `/`, type `1s/` in the composer. Only text appears in the box: no toast, no skip. Press `Esc`. The composer blurs, and no Esc reaches the session (no "Dismissed" toast).
- Press `s`. The page moves to the next waiting session. Press `d`. "Deferred …" toast.
- Press `n`. The new-session modal opens. While it's open, `j` does nothing.
- At 390×844, press `1`. Nothing happens.

- [ ] **Step 5: Run the Go tests**

Run: `go test ./cmd/claudemux-head/...`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add cmd/claudemux-head/webremote.html
git commit -m "feat(remote): desktop decision emphasis and keyboard shortcuts"
```

---

### Task 4: Live check (originating session)

This is kept for the originating session, because installing restarts the heads.

- [ ] **Step 1:** `go install ./cmd/claudemux-head` from the worktree, then `claudemux-head hook ensure` (see the memories "Local install is dev-linked" and "Skills ship in the head binary").
- [ ] **Step 2:** Open the tailnet remote at 1440 wide in Chrome. Real sessions appear in the sidebar, and a real waiting permission can be answered with a digit key.
- [ ] **Step 3:** Michael checks it on his phone and confirms nothing changed there.
