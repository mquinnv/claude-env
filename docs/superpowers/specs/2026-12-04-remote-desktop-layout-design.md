# Remote: desktop layout (short design)

Date: 2026-12-04. Size: small change (front end only). Follow-up "B" (transcript
excerpt) gets its own design once this ships.

## Intent

The remote (`/remote`, `cmd/claudemux-head/webremote.html`) is the conductor:
it puts the next thing that needs Michael (a decision, a permission, a plan
approval, a question) in front of him and moves to the next waiting session
once it's answered. On the phone it works well. On a Mac or other large screen
it is a 640px phone column in the middle of the window. The goal is for the
remote to be a pleasant primary place to work from the Mac: the same
queue-walking flow, using the extra room for context and an always-visible
session list.

## Goals

- At wide widths, a three-column layout: session list | the current decision | live screen.
- Make it obvious what to do: the focus card (ask / permit / plan / dialog) is the visual center,
  with large numbered options.
- The list is always visible (no sheet), grouped as today: Waiting, Working, Deferred, Closing.
  The current session is highlighted, and clicking a row pins it, as rows in the sheet do today.
- The screen pane is full height with a readable font, so you get context without expanding it.
- Keyboard driven on desktop.

## Non-goals

- Several sessions side by side, or a tiled view of the fleet. Michael ruled this out: the page
  should do the triage.
- Any server or API change. This uses only the data `/api/remote/*` already returns.
- The transcript excerpt (B). That is a separate, later design.

## Anti-goals

- The phone layout regresses in any way. Below the breakpoint, the page must behave exactly as it does today.
- A forked desktop page that duplicates the conductor logic (episodes, undo, unconfirmed sends).
- Keyboard shortcuts that fire while typing in the composer or a filter, or that send keys to a
  session without the same episode guards the click path uses.

## Approaches

- **A. Responsive desktop layout of the same page (picked).** Add a CSS breakpoint and a
  little render glue, and use the same state and the same handlers. It's cheap and safe for the phone.
- B. A plus a transcript-excerpt endpoint. This is more context but needs server work. Michael chose
  to do it second, after using A.
- C. A separate desktop page. Rejected, because the conductor logic would drift between two copies.

## Design

- **Breakpoint:** `@media (min-width: 1100px)` (exact value is the builder's call; the
  test is that the three columns don't feel cramped on a 13" MacBook at default scaling).
  Wide mode is CSS-driven where possible. Where JS needs to know, use one `matchMedia`
  listener, and when it changes, call `render()` again.
- **Layout (wide):** a CSS grid under the header.
  - Left (~260–300px): the session list. It reuses `renderSheet`'s grouping and `sessionRow`
    and is rendered into a persistent sidebar.
  - Center (flexible, max ~760px of readable width): the session head, the meta, the focus card,
    suggestions and fixed keys, then the composer.
  - Right (~40% of the remaining width): the screen card. It is sticky, fills the viewport height,
    scrolls internally, and uses a 12–13px font. The `screenTall` toggle is hidden in wide mode.
  - Each column scrolls independently. In wide mode the composer sits at the bottom of the center
    column instead of being a full-width bar fixed to the window, so `--composer-h` padding does not
    apply there.
  - The ☰ button and the sessions sheet are hidden in wide mode. The ＋ new-session sheet stays a
    sheet but becomes a centered modal no wider than about 640px.
  - The toast and confirm dialogs are centered over the center column, not stretched to the bottom of the window.
- **Focus card emphasis (wide):** larger text, option buttons laid out in a row or grid with the
  number key visible, and the label "what's needed" (permission / question / plan) made prominent.
- **Keyboard (wide mode only; ignored while focus is in an input, textarea, or the setup field):**
  - `1`–`9`: choose that focus option. This goes through the same function the option button's
    click handler calls, so the episode and undo behavior is identical.
  - `j`/`k` or `↓`/`↑`: move the selection through the list and open that session, as a click would.
  - `s`: Skip. `d`: Defer. `Esc`: the Esc action.
  - `/` or `r`: focus the composer. `Esc` in the composer blurs it (and does not send Esc to the session).
  - `n`: open the new-session sheet.
  - A small hint line ("1–9 choose · s skip · d defer · / reply") sits under the focus card.
- **Unchanged:** polling, conduct, pinning, episodes, suggestions, and every API call.

## Left to the builder

- Exact column widths, font sizes, and the breakpoint value, within the ranges above.
- Whether the sidebar shows extra per-row detail (waiting time, state emoji) that the room allows.
- How the list highlights the current session versus a pinned one.

## Verification

- Load the page at phone width (390px) and desktop width (1440px and 1920px) against the live
  lobby on the tailnet. At phone width nothing changes. At desktop width the three columns
  appear, and the keyboard shortcuts work, including skipping and answering a real waiting session.
- Existing Go tests (`go test ./cmd/claudemux-head/...`) still pass.
