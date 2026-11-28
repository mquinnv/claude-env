# Stable peer names: Claude's session name is the tmux session name

## Why

After a system crash and a switchboard restore, sessions lose track of each
other. A handoff parent remembers its peer as, say, `beejax-d2`; after the
restore the peer answers to `beejax-8a`, so the parent's `SendMessage` goes
nowhere ("I was talking to blahblah-5, which doesn't exist; blahblah-9 may be
the right one").

The tmux names are not the problem: restore relaunches every session with
`-N <old name>`, and the 2026-11-27 restore brought all 24 back unchanged.
The problem is the name `ListAgents`/`SendMessage` use, which is Claude Code's
own session name, and claudemux leaves that to chance:

- a project with `name:` in `.claudemux.yml` gets `claude -n <that name>`,
  which is shared by every clone (four sessions all called `Scala3D`,
  told apart only by a per-process `[ref]`);
- every other session gets an auto name that Claude Code derives from the
  worktree or directory plus a random suffix (`pr29-web-remote-23`,
  `claudemux-15` for tmux `claudemux-4`), which changes on a fresh process;
- replies often go to `uds:/tmp/cc-socks/<pid>.sock`, which dies with the
  process.

## Goal

A session's peer address is its tmux session name, the same before and after
a crash and restore. One name for the lobby row, the tmux session and
`SendMessage`.

Non-goals: identifying sessions across tmux-name reuse weeks apart (if the old
session is gone there is no peer to reach); repairing links that existing
conversations already hold under old auto names (they heal as sessions are
relaunched); restore sending anything into a restored session (unchanged).

## Approaches

1. **Name every claude after its tmux session** (chosen). The launcher always
   passes `claude -n <tmux session name>`; restore already preserves the tmux
   name with `-N`, so the address survives. Cost: a project's display name
   (`Phénix`, `Scala3D`) no longer shows in Claude's prompt box; the user
   accepted this.
2. A claudemux-minted permanent id in the session record, plus a lookup
   command that maps id to the current address. Survives name reuse, but every
   conversation must remember to look it up first; more machinery, easy for
   the model to skip.
3. Restore sends each restored session a "your peers are now ..." note.
   Breaks the "restore types nothing" rule and fixes only existing links.

## Verified (Claude Code 2.1.332, 2026-11-27)

- `claude -n X` shows in `ListAgents` as exactly `X`.
- The name is stored in the transcript (`custom-title` record), so
  `--resume <id>` with no `-n` keeps it.
- `--resume <id> -n Y` replaces it with `Y`.
- The name survives `/clear`.
- An explicit name is not replaced when the session enters a worktree
  (`Phénix` kept its name inside a worktree).
- Nothing in claudemux runs `tmux rename-session`, so the two names cannot
  drift apart after launch.

## Design

- **Launcher (`bin/claudemux`)**: build `claude_cmd` with
  `-n "$session_name"` unconditionally, instead of
  `-n "$proj_name"` only when a project name is set. This also applies to
  restore (`-N name -r id`), so a resumed session's stored name is overwritten
  with its tmux name, which retroactively fixes sessions launched before this
  change the next time they are restored. `proj_name` keeps its other uses
  (the titlebar via `session_title_name`); update the header comments that
  say the name is passed to claude.
- **Handoff skill (`cmd/claudemux-head/skills/claudemux-handoff/SKILL.md`)**:
  the peer's agent name is now its tmux name, printed by `claudemux -n -d`.
  Discover becomes "call `ListAgents` once to confirm the row with that name
  is up" (the capture-pane fallback stays for a peer that never appears).
  Brief: `SendMessage` to the tmux name, and the brief tells the peer to
  reply to the parent's tmux name (`tmux display-message -p '#S'`), not to
  whatever sender address the message carried.
- **README**: where it describes project `name:`, say it now only labels the
  titlebar and lobby, and that Claude's session name is the tmux name.
- Tests: the launcher has shell-level tests where claude_cmd assembly is
  covered; extend them so `-n` is always the session name, with and without a
  project name and with `-r`.

## Left to the builder

- Exact wording of the skill and README edits.
- Whether any other launcher path (a respawn of the claude pane) builds the
  claude command separately and needs the same `-n`.
