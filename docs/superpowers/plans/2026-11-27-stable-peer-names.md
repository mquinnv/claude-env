# Stable Peer Names Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every claude the launcher starts is named (`claude -n`) after its tmux session, so a session's `SendMessage` address survives a crash and switchboard restore.

**Architecture:** Pull the claude command assembly in `bin/claudemux` into a pure bash function that always passes `-n "$session_name"`, test it from Go the way `launcher_account_test.go` tests `account_env_prefix`, then update the handoff skill and docs to treat the tmux name as the peer address. The head's claude-restart path (`claudereboot.go`) replays the stored `@claudemux_claude_cmd`, so it inherits the new `-n` with no change.

**Tech Stack:** bash (launcher), Go tests (`go test ./cmd/claudemux-head/`).

**Spec:** `docs/superpowers/specs/2026-11-27-stable-peer-names-design.md`

## Global Constraints

- Claude's `-n` value is the tmux session name, always, with or without a project `name:` and with or without `-r`.
- `--resume <id>` stays before `-n`, and the `/color X` prompt argument stays the last positional (existing ordering comment at `bin/claudemux:1050`).
- Project `name:` keeps its titlebar/lobby uses (`session_title_name`); it is no longer passed to claude.
- Restore still sends nothing into a restored session.

## Review Focus

- A session name with characters that need shell quoting (spaces, `'`, `é`): `-n` must be `printf '%q'`-quoted so the respawned pane command parses. Test in Task 1.
- A project with both `name:` and `color:`: `-n` carries the session name, not the project name, and `/color` is still last. Test in Task 1.
- Restore (`-N name -r id`): `--resume id` precedes `-n name`. Test in Task 1.
- A `-n` clone (`phenix-2`): the name includes the suffix, since `session_name` already has it by line 985. Test in Task 1 by passing `phenix-2`.
- The head's restart (`respawnArgs`) appends `--resume` after the stored command, which now ends with `-n ... [/color X]`; that path's ordering is unchanged and out of scope, noted only so the reviewer doesn't flag it.

---

### Task 1: Launcher always names claude after the tmux session

**Files:**
- Modify: `bin/claudemux:1026-1055` (comment and claude_cmd assembly), plus a new function defined near `account_env_prefix`
- Modify: `bin/claudemux` header comment if it says the project name is passed to claude (`grep -n "passed to claude" bin/claudemux`)
- Test: `cmd/claudemux-head/launcher_claudecmd_test.go` (create)

**Interfaces:**
- Produces: bash function `claude_base_cmd <claude_bin> <resume_id> <session_name> <proj_color>` printing the command on stdout with no trailing newline: `<%q bin> --permission-mode auto[ --resume <id>] -n <%q name>[ <%q "/color X">]`. Empty `resume_id` / `proj_color` omit their parts.

- [ ] **Step 1: Write the failing test**

`TestClaudeBaseCmd`, sourcing the function out of the launcher the way `accountEnvPrefix` does (`sed -n '/^claude_base_cmd()/,/^}/p'`) and running `claude_base_cmd "$1" "$2" "$3" "$4"`. Table:

| bin | resume | name | color | want |
|---|---|---|---|---|
| `/b/claude` | `` | `phenix` | `` | `/b/claude --permission-mode auto -n phenix` |
| `/b/claude` | `` | `phenix-2` | `blue` | `/b/claude --permission-mode auto -n phenix-2 /color\ blue` |
| `/b/claude` | `abc-123` | `sonar-4` | `purple` | `/b/claude --permission-mode auto --resume abc-123 -n sonar-4 /color\ purple` |
| `/b/claude` | `` | `my proj` | `` | `/b/claude --permission-mode auto -n my\ proj` |

Also assert the quoted name round-trips: run `eval "set -- $out"` in bash and check the arg after `-n` equals the input, for `my proj` and `o'brien`.

- [ ] **Step 2: Run it to verify it fails**

Run: `go test ./cmd/claudemux-head/ -run TestClaudeBaseCmd -v`
Expected: FAIL (function not found / empty output).

- [ ] **Step 3: Implement `claude_base_cmd` and use it**

Define the function in `bin/claudemux`. At the call site replace lines 1048-1055 with `claude_cmd="$(claude_base_cmd "${claude_bin:-claude}" "$RESUME_ID" "$session_name" "$proj_color")"`. Keep `proj_name` (still used at line 1256). Rewrite the comment at 1026 to say: color goes to claude as a `/color X` prompt argument; claude's name is the tmux session name, so `SendMessage` reaches it under the same name before and after a restore; the project `name:` labels the titlebar only.

- [ ] **Step 4: Run tests**

Run: `go test ./cmd/claudemux-head/ -run 'TestClaudeBaseCmd|TestAccountEnvPrefix|Launcher' -v` then `go test ./cmd/claudemux-head/`
Expected: PASS. Also `bash -n bin/claudemux` exits 0.

- [ ] **Step 5: Commit**

```bash
git add bin/claudemux cmd/claudemux-head/launcher_claudecmd_test.go
git commit -m "launcher: name claude after its tmux session"
```

### Task 2: Handoff skill and docs use the tmux name as the peer address

**Files:**
- Modify: `cmd/claudemux-head/skills/claudemux-handoff/SKILL.md` (steps 2, 3 and the brief's report-back line, ~lines 32-53)
- Modify: `README.md:1118` and any README text saying the project name names the Claude session
- Modify: `.claudemux.yml.example:13`

**Interfaces:**
- Consumes: Task 1's behavior (agent name == tmux name).

- [ ] **Step 1: Edit the skill**

Step 2 (Discover): the peer's agent name is the tmux name `claudemux -n -d` printed; call `ListAgents` once to confirm that row is up (drop the "take the row whose `[ref]` is new" and the pre-launch listing); keep the capture-pane fallback, folder-trust and 1Password notes. Step 3 (Brief): `to:` the tmux name. Report-back item: tell the peer to reply with `SendMessage` to this session's tmux name (get it with `tmux display-message -p '#S'` and write it into the brief), not to the sender address the message arrived from, because that address dies with the process.

- [ ] **Step 2: Edit README and example**

`name:` comment becomes "titlebar and lobby label; Claude's session name is the tmux session name". Grep README for `claude -n` / "names the session" and align each hit.

- [ ] **Step 3: Verify**

Run: `grep -n "passed to \`claude -n\`\|Passed to \`claude -n\`\|whose \`\[ref\]\` is new" README.md .claudemux.yml.example cmd/claudemux-head/skills/claudemux-handoff/SKILL.md`
Expected: no output. Then `go test ./cmd/claudemux-head/` PASS (skills are embedded; a skill test may check content).

- [ ] **Step 4: Commit**

```bash
git add README.md .claudemux.yml.example cmd/claudemux-head/skills/claudemux-handoff/SKILL.md
git commit -m "handoff, docs: the tmux name is the peer address"
```
