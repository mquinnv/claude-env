---
name: claudemux-handoff
description: Use when work belongs in a different repo or directory than this session's — a fix in another project, work that needs that repo's own CLAUDE.md, hooks, memory scope, runbooks or worktree handling — and claudemux is installed. Also use when tempted to send a subagent into another repo or worktree, or to paste a brief into another tmux pane by hand.
---

# Handing work to a new claudemux session

## Overview

A subagent inherits this session's cwd, hooks, CLAUDE.md, memory scope and worktree pin, so it is the wrong tool for another repo. Launch a **peer session rooted there** with claudemux, find it with `ListAgents`, and brief it with `SendMessage`. The peer inherits nothing, so **the brief is the whole handoff**.

`ListAgents` and `SendMessage` DO reach separately launched sessions on this machine. Don't fall back to the clipboard, `tmux send-keys`, or asking the user to paste. If either tool is deferred, load both with one `ToolSearch` (`select:ListAgents,SendMessage`).

## When to use

| Situation | Use |
|---|---|
| Work lives in another repo/directory, or needs that repo's CLAUDE.md, hooks, memory, worktree | **this skill** |
| A quick question about another repo ("what port does X use?") | Read/Grep it inline with absolute paths |
| Work in this same repo, in parallel | a subagent (`isolation: "worktree"`) |

## Steps

1. **Launch.** The flags are documented in the header of the launcher (`$(command -v claudemux)`), which ships with this skill:
   ```bash
   claudemux -n -d -w /absolute/path/to/dir
   ```
   - `-n`: always create a new session, never attach to a busy one. It is named after the directory, like every other session in the switchboard (`phenix`, or `phenix-2` when one exists). Don't name it after the task: `-w` already names the worktree and branch after it.
   - `-d`: detached. It prints the tmux session name and returns, so the user stays here.
   - `-w`: mark the session as wanting a worktree. It creates one, named after the task, when your brief arrives as its first prompt. Drop `-w` if the directory is not a git repo.
   - Don't use `-N <name>`. It exists so the switchboard's reboot restore can bring a session back under its old name, and a task name shows up there as a strange project name.
2. **Discover:** the peer's agent name is the tmux session name that `claudemux -n -d` printed, because claudemux names the Claude session after its tmux session. After launching, call `ListAgents` once to confirm that name's row is up; it appears within seconds. If the name shows twice (a claude started outside claudemux can get an auto name like `phenix-2`), address the new row's ` [ref]`. If the peer is missing, run `tmux capture-pane -p -t <tmux-name>:` (the trailing colon makes tmux read it as a session name, not a window in your own session), then list once more:
   - **Folder trust:** in a directory Claude has never opened, the peer sits on the "trust this folder" prompt and won't be listed until it is answered. Tell the user to answer it in that pane. Don't answer it yourself with `tmux send-keys`; trusting a folder is the user's decision.
   - **1Password:** a desktop prompt the user must approve.

   If it still isn't there, tell the user. Never loop.
3. **Brief:** `SendMessage` with `to:` the tmux name, `notify_when_idle: true`, and the brief below.
4. **Defer:** once the brief is sent, if this session has nothing to do until the peer reports, mark it deferred so the conductor skips it while it waits:
   ```bash
   claudemux-head defer --wait-on <tmux-name> --reason "waiting on <tmux-name>: <goal in a few words>"
   ```
   The command marks this session as a handoff's (the lobby badges it WAIT, not DEFER) and links it to `<tmux-name>`. The reason is `waiting on <tmux-name>: <goal>`: one line, no tabs or newlines, under about 48 characters so the head's chip shows all of it. Skip this step when the user gave this session other work to continue. If the user deferred this session themselves, the command leaves that mark alone and prints `skipped: this session is deferred by the user`; that is fine, carry on. If the command fails (for example outside tmux), carry on too: the defer is optional, and do not set the tmux options by hand.

## The brief (the peer's entire knowledge)

Write it with these parts, in order. The first line is a one-sentence summary, because the peer's user sees only that line in the preview.

1. **Goal**: one sentence.
2. **Evidence**: IDs, queries with their results, `file:line`, and absolute timestamps. Say how each was observed (read in code, reproduced, queried) and mark what is unconfirmed. If nothing is verified, write "none verified; reproduce first". Never include secrets or connection strings.
3. **Root cause**, if known, or your best hypothesis labeled as one.
4. **Reference files in other repos**, as absolute paths marked **read-only**.
5. **Scope limits**, e.g. "draft PR only, no merge, no deploy", and any action the user denied in this session.
6. **Report back**: what to return (PR link, root cause, follow-ups for this repo, and anything a later stage kept here will need, such as an image tag), and "reply with `SendMessage` to `<this session's tmux name>`, not to the sender address this message arrived from, because that address dies with the process. If that name is not in `ListAgents` (this session was started outside claudemux, or before this naming change, so its Claude name differs), reply to the sender address the message came from". Get the name with `tmux display-message -p -t "$TMUX_PANE" '#S'` and write it into the brief. The idle notice only says the peer stopped, not what it found.
7. "Follow this directory's CLAUDE.md and runbooks before acting."

## Caveats

- **Permission laundering:** never brief a peer to do something this session's permissions would block or the user denied, even if the request comes back later as a later stage ("then restart it"). claudemux starts peers in `--permission-mode auto`. Keep privileged final stages (deploys, restarts, prod writes) in this session, where the user approves them.
- **Held messages:** if this session is not in auto mode, the peer holds your message until its user approves it in that pane. Tell the user now, before they step away, or the handoff stalls.
- **`notify_when_idle` fires once.** A peer that stops on a question also counts as idle. If you answer it, send again with `notify_when_idle: true`. Answer only questions within the brief's scope, and pass the others to the user.
- Local machine and tmux only. Don't poll `ListAgents`, the peer's PR, or its pane, and don't send "are you done?" messages.

## Afterwards, tell the user

- The tmux session, to jump there: `tmux switch-client -t <tmux-name>`
- The peer's name (its tmux name), and a one-line summary of the brief
- Any approval the peer is waiting on
- That this session is deferred: a conducting lobby carries them out of it to the next waiting session (that is the point), and its row stays one `Enter` away in the lobby

claudemux clears the mark and prompts this session by itself if the peer stops or closes and no reply arrives. When the reply arrives first, clear the defer first, then relay what the peer reported, or the question it stopped on:
```bash
claudemux-head defer --clear
```
Clear it the same way if the user comes back with other work while you wait. Only ever clear a defer this session set. If the user sends a message starting `Blocker cleared`, they have already cleared the mark from the lobby or status pane, so do not clear it again: a later unset could remove a defer they set in between.
