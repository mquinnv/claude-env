# claudemux

A tmux workspace for [Claude Code](https://claude.com/claude-code) sessions. Two pieces
that ship together:

- **`claudemux`** — the launcher. Point it at a project and it builds a tmux session for
  it: `claude`, a shell, and a status pane above them.
- **`claudemux-head`** — that status pane. It tails the session's JSONL transcript and
  renders a compact bar showing session state (idle / working / waiting on you), token
  and rate-limit meters, the session's first and most recent prompt, and an
  LLM-generated one-line summary of what the session is doing right now.

You run `claudemux`; `claudemux-head` is what it draws.

## The pane model

`claudemux some-project` creates a tmux session laid out like this:

```
┌────────────────────────────────────────┐
│ claudemux-head                (5 rows) │
├─────────────────────────────┬──────────┤
│                             │          │
│ claude                      │  shell   │
│                             │  (30%)   │
└─────────────────────────────┴──────────┘
```

`claudemux-head` gets a fixed-height pane across the FULL width of the top (it re-pins
itself on every resize), `claude` runs below it, and a shell takes the right 30%
of the remaining width, spanning that remaining height — it sits beside `claude`, not
beside the head.

That 30% is the default, not a fixed quantity: `launch.shell_size` resizes the shell pane
and `launch.shell_command` gives it something to run instead of a bare prompt — both
settable per project. See **Sizing the shell pane** and **Running something in the shell
pane** below.

The head's height is not a setting of its own — it is however many rows its **context
rows** need. Four are always there (state line, meters, and the `topic`/`now` pair);
`head.show_last` adds the newest prompt below them and ships **on**, `head.show_first`
adds the session's opening prompt at the bottom and ships **off**. So a default session
gets 5 rows, and turning `show_first` on gets you 6 — the row and the line to draw it in
arrive together, with nothing to keep in step by hand. See **Configuration** below.

The head and `claude` panes **run their program directly** — they are not shells with a
command typed into them, so a new session never shows a prompt or an echoed command. Two
consequences: exiting `claude` closes its pane instead of dropping you at a prompt (the
shell pane is there for that), and a pane whose program *fails* is kept on screen with its
error rather than vanishing.

In a project with an `op_env`, the `claude` pane is held by a waiting screen while
you approve 1Password's prompt and the environment is read — about a second once
approved, on op 2.42 or later — and is then replaced
by `claude` itself, with the secrets in its environment. Pressing any key skips the wait
and starts `claude` immediately, *without* those secrets.

Alongside the variables, the session gets `CLAUDEMUX_OP_ENV` set to the injected
Environment's id. A project whose scripts wrap commands in
`op run --environment <id> -- …` can check it to skip `op` — and its per-call 1Password
authorization prompt — when that exact environment is already loaded:

```sh
[ "$CLAUDEMUX_OP_ENV" = "<id>" ] && exec "$@"
exec op run --environment "<id>" -- "$@"
```

### Layouts

The arrangement above — `shell-right` — is the default of four layouts. Pick one with
`claudemux setup`, an interactive picker that shows all four as diagrams and writes the
choice to `launch.layout` in `config.yml`:

- **`shell-right`** (default) — head across the top, `claude` below it, shell to the right.
- **`no-shell`** — head across the top, `claude` below it, no shell pane at all.
- **`shell-bottom`** — head across the top, `claude` in the middle, shell full-width at
  the bottom.
- **`head-bottom`** — `claude` and the shell side by side on top, head full-width at the
  bottom.

The first time you launch `claudemux` — bare, or pointed at a directory — with no
layout chosen yet, `setup` runs automatically before the session opens. Cancelling it
(or a save failure) isn't fatal: the launch continues on `shell-right`, and you can run
`claudemux setup` again whenever you want to change it.

### Sizing the shell pane

`launch.shell_size` in `config.yml` sets how much of the split the shell pane takes —
`"40%"` of the space being divided, or `"80"` for an absolute count of columns or rows.
Unset means the layout's own default: 30% beside `claude`, 20% below it.

One setting, because there is one thing being sized. It's a *width* in `shell-right` and
`head-bottom` and a *height* in `shell-bottom` — the layout already decides which
dimension "how big is the shell pane" means, so a second key would always leave one of
the two inert. `no-shell` ignores it.

A project overrides it with `shell_size:` in its `.claudemux.yml`. A value that isn't a
positive count with an optional `%` is rejected: in `config.yml` at startup, by name, the
way every other bad key is; in a project file — which never passes through that check —
it's ignored, and the next source down applies, so one project's typo can't throw away
your global setting.

### Running something in the shell pane

`launch.shell_command` gives the shell pane a command to run at launch instead of coming
up at a bare prompt — a dashboard, a log tail, a watcher. It's a command *line*, so flags,
quoting and substitutions are yours to write:

```yaml
launch:
  shell_size: 40%
  shell_command: gh-hud
```

Set it per project with `shell_command:` in `.claudemux.yml`, which is where a
project-scoped invocation belongs:

```yaml
shell_command: gh-hud --repo mquinnv/claudemux
```

**The pane is still your shell.** The command runs, and when it exits — you quit it, it
finishes, it was never installed — you're left at a normal prompt in the project
directory, with whatever the command printed above it. Ctrl-C quits the command, not the
pane; the pane closes when you exit that shell, exactly as a shell pane always has.
Nothing is typed into a prompt to make this happen, so there's no echoed command to watch
scroll past at launch.

The command is parsed by `sh`, not by your login shell, so write it in POSIX syntax even
if you live in fish. And in a project with an `op_env`, it starts *after* the 1Password
unlock rather than at launch — alongside `claude`, once the prompt is approved — so that it comes
up with the secrets in its environment rather than without them.

## The switchboard

Run `claudemux` with no arguments to open a **switchboard** (`claudemux switch` does the
same thing, explicitly): a full-screen lobby session that watches
every claudemux session and automatically carries your tmux client to whichever one
is waiting on input — Claude's turn ended, or it asked you a question — sessions about
to close first (ready to tear down, then a wrap-up waiting on an answer), then oldest first,
skipping any session you've deferred (see **Deferring a session** below).
Answer, and it moves you to the next waiting session; when nothing waits, you're
returned to the lobby — unless the session you're in is the only one there is, in
which case you stay put. A lobby whose entire fleet is the session you were just
carried out of has nothing to show you, so the conductor holds instead. The moment
a second session starts waiting, it collects you as usual.

It never fights you for the client: switch away manually and it pauses until you
come back to the lobby. A session you deliberately walk away from isn't re-queued
until it starts waiting again for a new reason.

Sending a prompt is what hands a session back and frees the conductor to carry you
on. Commands Claude Code answers by itself — `/clear`, `/model`, `/context`,
`/status` and the like — are not that: they leave the session waiting on you, so
you stay where you are. Clearing a session to start fresh in it doesn't eject you
from it, even though `/clear` starts a new session id and the pane reads `Starting`
for a beat while the new transcript appears — the conductor holds through that too.

**Staying for one prompt: `#stay`.** Put `#stay` anywhere in a prompt and sending it does *not* free the conductor to carry you on: you stay in the
session while Claude works that turn, and when the turn ends you're still there,
waiting on yourself as usual. It's one-shot — the next prompt you send without the
marker hands the session back normally. The marker counts only as a whole word
(any case: `#stay`, `#Stay`, `#STAY`) outside code, so a markdown heading
(`# Stay`), `#stayed`, a URL fragment (`page#stay`), a backtick-quoted
`` `#stay` `` or a `#stay` inside a fenced code block (a pasted log) never
trigger it. Claude sees the marker too (Claude Code lets nothing rewrite a prompt)
and reads it as the tag it is. (Avoid starting a prompt with it: some Claude Code
versions take a prompt that starts with `#` as a memory note rather than a
prompt.) While such a turn runs, the
lobby's status line reads `staying on <session> (#stay)` and the session's status
pane shows `⏸ #stay` in place of `⏵ conduct`. Deferring the session still carries
you out, and walking away yourself still counts as walking away. To stay put across
many prompts, switch the conductor to standby (`Space`) instead.

Answering one of Claude's questions with **Chat about this** works the same way
without the marker: Claude picks the turn back up to ask what you want to discuss,
and that turn is a `#stay` turn, so you aren't carried off just as you asked to talk.
Your next prompt hands the session back as usual.

So does running a shell command with `!`. You typed `!gh pr list` to look at
something, and Claude replies to the output, so the session does go busy for a
moment — but that turn is a `#stay` turn too, and you're still there to read what
the command printed. Again, your next prompt hands the session back.

Every escorted arrival is announced: a small popup pulls in a locomotive and
introduces the session you just landed in — what it's working on, its name, and
which model is driving at what context — closing after two seconds or on your
first keypress, so a switch is never a silent teleport.

```
      o  O
     o
    o       _____
   .][__n_n_|DD[  ====____
  >(________|__|_[_______]|
  _/oo OOOOO oo`  ooo  ooo
▌ Fix idle detection in background agents
remix-2 · escorted by claudemux
opus 4.7 · 42% context
```

The topic and the session name wear the project's color, so you recognize where
you've landed before you've read a word of it. Facts the session hasn't
published yet are left out rather than shown blank. Manual jumps (`Enter` on the
lobby) skip the banner — you chose where you were going.

The iTerm2 tab color follows you as you're carried between sessions — each
session paints its project color, and sessions without one (the lobby included)
reset the tab to the terminal default.

To **skip** a session you don't want to answer right now, jump back to the lobby —
`claudemux switch` binds `prefix + S` to do exactly that (unless you've bound
`prefix + S` yourself, in which case it's left alone). The skipped session is
snoozed and the conductor carries you to the next waiting one. A snooze only
says "someone else first": the moment every session is busy, deferred, or
snoozed, all snoozes are released and the conductor carries you back through
the skipped sessions in the usual order. To stay out of a session, defer it.

**Deferring a session** is different from a snooze: it says this session is waiting on
something — a review, a build, another person, or another session — and the conductor
should never carry you into it. Press `d` on the selected row in the
lobby, or `d` from inside the session's own status pane, to defer or un-defer it. Deferring
first asks what the session is blocked on: type the blocker and press `Enter` (an
empty one still defers), or `Esc` to back out without deferring. `Tab` in that prompt
completes the name of another session (repeated `Tab` cycles the matches, `Shift+Tab`
goes back; on an empty line it starts with this session's handoff children). A blocker
that is exactly another session's name *links* the defer to that session, and the
prompt shows `↳ links` before you press `Enter` so you can tell; anything else is a
free-text blocker, as before. Pressing `d` on a
deferred session asks why it is unblocked instead: type what changed and press `Enter`,
and claudemux sends Claude `Blocker cleared (was: <blocker>): <what you typed>` and then
clears the defer, so the session knows its wait is over. `Enter` on an empty line clears
the defer without telling the session, and `Esc` leaves it deferred. The explanation is
only ever typed into an empty prompt. While the session is on a permission prompt, on a
question, or still starting, `Enter` does nothing and the prompt says why; and if Claude's
input turns out to hold a draft, nothing is sent, the session stays deferred, and a note
says so. To change the blocker
without clearing the defer, press `D` instead — the same prompt, pre-filled with
what's recorded now, on the selected row or on your own session; `Enter` saves the
edit and `Esc` leaves it as it was. A deferred session is out of the queue
entirely — if it's the only thing waiting, you stay on the lobby rather than
being dispatched to it — but it stays a keystroke away: `Enter` on its
row goes there whenever you want, and it never stops being visible.

Deferring the session you're *in* also ends your stay there. The conductor reads
the mark the way it reads a hand-back: it carries you to the next waiting
session on the spot, or back to the lobby when nothing else waits — including
when the deferred session is the only one in the fleet, where it would normally
leave you put. The same goes for a session you walked into yourself, as long as
the defer is one you press while you're there; jumping into an already-deferred
session to unblock it never gets you carried straight back out. (In standby, or
with no lobby running, nothing moves you — there's no conductor to do it.)

A deferred row gets a ` DEFER ` badge in the lobby, with the blocker
leading the row's second line; deferred rows sort to the bottom of the fleet list under
a `─ deferred ─` rule, so the sessions you can still be carried into stay together at
the top. The session's own status pane shows a
`◆ defer: <blocker>` chip on its top line. A free-text defer never clears itself — the
blocker is yours to resolve, not claudemux's to guess at — so it stays set until you
press `d` again.

A **linked** defer clears itself once its blocker is out of the way: the blocking session
has closed, or it has been seen working since you linked it and now sits waiting on a
human without being deferred itself. (A blocker that is still deferred keeps the mark, so a
chain of handoffs unwinds from the far end.) The status pane then waits 20 seconds,
because the peer's own reply usually arrives first; if the blocker goes back to work in
that time, nothing happens, and if this session starts a turn of its own, the mark just
clears. (A session that was already mid-turn when the blocker stopped waits the full 20
seconds and is never prompted — it may well be handling the reply.) Otherwise the mark
clears at the end of the grace period and the status pane types a short prompt into the
`claude` pane, naming the blocker and the reason you recorded and telling the agent to
check for its report and continue. It only types when the session is idle at
an empty prompt (with Claude Code's vim mode on, only in insert mode) and
`defer.auto_nudge` is on; with a draft in the input, an open question, or the nudge turned
off, the mark clears and nothing is typed, so the session reads as waiting and the
conductor brings you to it. Either way the status pane shows `◆ <name> finished` or
`◆ <name> closed` until the session's next turn, so an idle session that left defer on its
own explains why.

When the claudemux-handoff skill hands work to another session and has nothing to do until
it reports, it defers its own session the same way, but marks it `wait` and links it to the
peer (`claudemux-head defer --wait-on <session> --reason <text>`; `--clear` takes it off
again): the row's badge reads ` WAIT ` and the chip `◆ wait: <blocker>`. The agent clears
the mark itself when the peer replies, and if that reply never arrives the link releases
it as above.

**Closing sessions** get a list of their own too. A session whose teardown is in flight
— you typed `/done` in it, pressed `x` or `X` in its status pane, or it is sitting at
`⏻ press x to tear down` — moves under a `─ closing ─` rule, between the working fleet
and the deferred rows, with a badge that says where the teardown stands — ` /DONE `
while the wrap-up is still working, ` CONFIRM ` (orange) while it is stopped on a question for you,
` BLOCKED ` if it ended with the gate shut, ` READY ` when one more `x` tears it down
(` KILL? ` for an armed `X`, ` EXITING ` on the way out) — and the teardown's phase leading its
second line (`⏻ wrapping up…`, `⏻ wrap-up needs an answer`, `⏻ wrap-up blocked`, `⏻ press x to tear down`, …). The
status line counts them (`· 2 closing`). The mark also moves a waiting closing row to the
front of the conductor's queue — `READY` and direct teardowns first, then a wrap-up
waiting on an answer (`CONFIRM`), then everyone else oldest first — since each is a row
off the list; snooze and defer still keep it out. Cancelling
the teardown (`esc`) puts the row back in the fleet. A session that is both closing
and deferred is listed as closing.

The lobby is a dispatch point: whenever you're parked there and something waits,
you get carried to it. To sit and watch the fleet instead, press `Space` — it
toggles **standby**, which keeps the states live but never dispatches, until you
press `Space` again.

### After a reboot

Every session head keeps a small record of its session in
`~/.claude/claudemux/sessions/`, refreshed every 30 seconds. When the machine
reboots — an OS update, a crash — or the tmux server dies, the first switchboard
you open finds the sessions that were running at the time and offers them back:

    ⏻ 7 sessions were running before the reboot (Sep 18 13:52) · r restore all · s select · x dismiss

`r` brings them all back, `s` opens a checklist (space toggles, enter restores),
`x` dismisses. Each restored session gets its old name, its project's usual
layout, and claude resumed on the same conversation (`claude --resume`), started
in the directory it was last working in — a worktree, if it had entered one. Its
project's `/color` (if any) is applied at launch exactly as on any claudemux
launch — that's a Claude Code color, local to its own UI, separate from the
tmux/iTerm tinting under **Appearance: project colors** below.

claudemux sends nothing to a restored session: it comes back exactly as claude
left it. Sessions that were mid-turn when the machine went down are only marked
`⚡ interrupted` in the checklist, for you to check on — Claude Code itself may
pick the interrupted turn back up on its own when it resumes.

The offer is made once per boot: whatever you choose, the records move to
`sessions/restored-<time>/`. Sessions you ended with the head's teardown are
never offered, and neither are sessions you closed well before the reboot —
only the ones that stopped together, within ten minutes of the last.

### Sharing the fleet on the tailnet

With `web.listen` set, the lobby also serves a **web status page**: a read-only
view of the same fleet, for teammates who want to see what you're working on
without asking. Set it once in `config.yml`:

```yaml
web:
  listen: tailscale:7474
```

and the lobby's title row shows the URL it bound — `http://100.64.0.15:7474/`,
or the node's MagicDNS name on that port. Teammates can also just type the
bare node name — `http://michaels-claudes:7474/` — since MagicDNS makes the
suffix a search domain; the guard accepts only this node's own short name as
a bare host, not any other single-label name. The page leads with a one-sentence
**headline** for the whole fleet (Haiku, same key and `summary.enabled` switch
as the per-session summaries; the header shows plain counts until the first one
lands), then the account's 5-hour and weekly gauges, colored exactly as the
lobby's meters are, then a compact table with one row per session: name in the
project color with the project's `description:` under it, the action emoji and
state, time in it, context %, model, and topic with the running summary (or last
prompt) under it. Sessions being torn down sit in a separate rose panel below,
with how far each teardown has got, and deferred sessions in a cyan panel under
that, with the blocker each is waiting on. It refreshes itself every three seconds and dims
with "lobby not reachable" when the lobby is gone.

Two more `web:` keys shape what teammates see:

```yaml
web:
  listen: tailscale:7474
  title: What Michael is Working On   # heading and tab title (default "claudemux fleet")
  hide_private_orgs: [mquinnv]         # keep these owners' PRIVATE repos off the page
```

`hide_private_orgs` leaves a session off the page — rows, counts and the
headline alike — when its directory's `origin` is a private GitHub repo owned by
one of the listed owners. That owner's public repos, and everyone else's repos,
still show. Privacy is asked of GitHub's API anonymously, where a private repo
answers exactly like a missing one, so no token is needed; answers are cached
for an hour. It fails closed: a session stays hidden until its repo has been
confirmed public, and a lookup that errors hides it and tries again.

The page is up exactly when the lobby is; closing the lobby closes it. It does
no authentication: reachability is the tailnet's job, which is why the
`tailscale` keyword exists — it binds the Tailscale interface only, so nothing
off the tailnet can reach it. `web.listen: ":7474"` would bind every interface,
including whatever Wi-Fi the laptop is on; don't. The page is plain HTTP over
the tailnet's WireGuard tunnel, and never acts on a session — nothing on it can
defer, jump, or type. The phone remote below is different: it can defer, type
and press keys, including Esc, which interrupts a turn. It cannot jump. Because
it acts on sessions, it is off by default and needs a token on top of the
tailnet.

The lobby also refuses requests from outside the tailnet's address ranges and
from Host names it doesn't recognize, whatever address it's actually bound to
— so a stray port-forward, or a hostile page that rebinds its own DNS to the
node's Tailscale address, gets a 403 rather than a look at your prompts.

### Glasses remote

With `remote.enabled`, the same web server also answers for a pair of Even G2
glasses and their R1 ring: the glasses show the next session that is waiting on
you, and a tap on the ring answers it — no keyboard, no voice. The app is in
[`glasses/`](glasses/README.md), which covers packing and installing it.

```yaml
web:
  listen: tailscale:7474
remote:
  enabled: true
```

The token goes in the env file `summary.api_key_file` points at (or the process
environment), as `CLAUDEMUX_REMOTE_TOKEN`. The `/remote/` routes exist only when
all three are set — `remote.enabled`, `web.listen` and a non-empty token — and
the lobby's status line says which is missing. Unlike the status page, these
routes act on sessions, so every request needs the token as a bearer header on
top of the tailnet guard. Like the page, they are up exactly while the lobby is
open, and the lobby reads the config at start: set it, then restart the lobby.

The glasses walk the same queue the conductor does. What each kind of wait
offers:

- **A question** (`AskUserQuestion`, one question, single choice): its options.
  Multi-select and multi-question dialogs say `answer at the desk`.
- **A permission prompt** for Bash, Edit or Write (titled `Bash command`,
  `Edit file`, `Create file`): the dialog's own rows. Anything broader than a
  plain `Yes` or `No` — "always allow", "switch to auto mode" — takes a second
  tap, and so does the plain `Yes` unless the title, the file name and the
  whole command or diff fit in the glasses' three body lines (a three-line
  command does not) and the whole prompt is short. The glasses show the
  title, the file name (Edit, Write), the command or diff, then Claude's
  description. Any other permission dialog, and one where a row
  has been Tab-amended into a text field, says `answer at the desk`.
- **A plan approval**: the rows that start with `Yes`; approving with the first
  row (auto mode, on accounts that have it) takes a second tap. Plan approvals
  count as waiting everywhere now, the conductor included.
- **An idle session**: the fixed `remote.replies` first, then up to three
  suggested replies written by `summary.model` from the session's last message
  (the end of that message is what the glasses show). Suggestions arrive a
  moment after the session does, below the fixed replies, so they never move
  the row you are on.

Once a reply or key has gone out, the session shows `sent` with nothing to
press until its state moves on, so a second tap cannot send it twice. A
session whose pane cannot be read shows `cannot read pane` with only defer
and skip.

Every wait also offers **defer** (a plain lobby defer with the text
`deferred from glasses`: no link, and no automatic nudge) and **skip**
(someone else first, as in the conductor). Double-tap switches to a list of
every session, and a tap there opens one; an opened session stays on the
glasses until you answer it, defer it or skip it, and then they go back to
the queue.

The lobby never types what the glasses send. A request names an option the lobby
itself offered, and the lobby re-reads the pane first: if the dialog on screen is
no longer the one the glasses showed — you answered at the desk, or it moved on —
nothing is sent and the glasses redraw. A dialog is answered with its one digit
key and no Enter; a reply is typed only into a provably empty prompt. Suggested
replies are filtered in code before they are offered: nothing with control
characters, nothing ending in a question mark, nothing starting with `!` or `/`,
nothing granting standing permission.

The headline is a billable call on your key, gated the way the per-session
summary is: it only fires when a session's state, topic, summary or blocker
changes, and never more often than `web.headline_interval` (default `2m`). Timers
and context percentages ticking never trigger it. The raw prompt line is shown
on the page but never sent to the model. A call that fails keeps the previous
headline on the page, marked as out of date until the next one succeeds.

If the address can't be bound — the port is taken, or `tailscale ip -4` has
nothing to say because tailscale is down — the lobby starts anyway and puts the
reason in its title row where the URL would be. Fix it and restart the lobby
(`R`).

### Answering from your phone

The same server can also serve a **phone remote** at `/remote`: the
switchboard's conductor, on your phone. It walks the sessions waiting on you
in the lobby's own order (sessions about to close first, then oldest first,
deferred ones never), shows one at a time, and moves to the next once you've
answered. It's laid out for a phone held in one hand, and it can be added to
the home screen.

For each waiting session it shows:

- **Suggested replies** (from the summary model, Haiku by default). These come
  from the bottom of the session's screen, with the same API key as the summaries. On a question or a
  permission prompt, they're the options to pick, by number. When the session
  is waiting at its prompt, they're the next things you'd likely type. Tap one to send it.
  You get about two seconds to undo it, since a mis-tap on a phone is easy.
  Tap ✎ on a typed suggestion to load it into the keyboard and edit it first. There's at most one
  successful call per screen: a multi-question dialog drafts again after each
  number key or Enter you press, and a failed call retries after a back-off,
  and the next session in the queue is drafted while you read this one.
  When the screen shows a draft PR, `/pr-loop` leads the replies (not in a
  dialog, not when a quick reply already is `/pr-loop`, and not while the
  last prompt sent was `/pr-loop`). A suggestion that asks for a review of
  code or a PR ("review the PR", not a passing mention like "skip the
  review") is offered as `/pr-loop` instead, with the same dialog and
  quick-reply exceptions; a review whose text mentions anywhere a plan,
  spec, design, doc(s), document, proposal, wording, copy, readme, log(s),
  output, error(s), trace(s), result(s) or a screenshot is left as written
  ("error handling" does not count as a mention of errors). The glasses apply the same draft and review rules, but always
  offer a bare `/pr-loop` and, having no last prompt to check, may offer it
  again right after a run. Their safety filter runs first, so a slash-form
  review (`/code-review`) or a `/pr-loop 3` from the model is dropped, not
  converted; only a bare `/pr-loop` gets through.
- **Quick replies**, the canned answers in `web.replies` (default
  `yes, go ahead`, `continue`, `commit and push`), shown when the session is
  waiting at its prompt (not on an open question or a busy session). Long-press one to edit it
  before sending.
- **Answer keys** when a question is open: `1`–`4`, Up/Down, Enter and Esc.
  The number keys get the same undo window; Up/Down, Enter and Esc go
  straight through.
- **The keyboard**, which is always there at the bottom, on every session.
  Return sends (Shift+Return on a hardware keyboard adds a newline), and
  multi-line text, pasted say, goes in as one paste. If a question is
  open, the remote offers to dismiss it and send your text as a normal
  prompt. If there's a draft in the session's input box, it asks before
  replacing it. It never types over one silently. Replacing clears the input
  line (Ctrl-U), so a multi-line draft may not be cleared completely; the
  remote checks that the clear worked before typing, and refuses if it
  didn't (by then Ctrl-U has run, so part of the draft may already be gone). When claude's prompt is in vim NORMAL mode, or the screen isn't
  one it recognises, the remote refuses the send instead of offering to
  replace.
- **Skip**, **Defer** (anything typed, up to 200 characters, becomes the blocker) and **Esc** (shown on
  an open question, or as **Interrupt** on a busy session). Skip only
  affects the phone: the session comes back on its next waiting spell, or
  when nothing else is waiting. Defer sets the lobby's `d` mark (free text only: it never links to
  another session, and clearing it doesn't message the session), so a session you
  defer leaves both queues.

Tap **＋** to start a new session. The picker lists the projects under
`launch.project_dirs`: each root's directories, and one level further down
for a directory that isn't a git checkout itself (an org folder). Filter by
typing; Enter starts the top match. Text that isn't a listed project's
name (ignoring case) can also be started as-is (its Start row comes after any
matches), and resolves the way `claudemux <query>` does on the command line (a
claudemux command such as `setup` or `version` is refused). A root the picker
can't read is named there. The session is built with `claudemux -n -d`,
exactly as the lobby's new-session prompt builds it, and the remote switches
to it as soon as the fleet lists it. If you have a reply half-typed, it waits
until the composer is empty; opening another session or tapping **Back to
queue** cancels the switch. After 30 seconds it stops waiting and tells you
to find the session under **☰**. A launch that times out is reported as
possibly started (check the list), not as failed. The status page
links to the picker (**＋ New session**) when `web.control` is on.

Every reply carries the waiting spell it was meant for. If the session has
moved on by the time the request arrives (someone answered it at the desk,
say), the send is refused rather than landing on the next question, and a
second typed reply to the same question is refused (keys can still step through
a multi-question dialog). The **Esc** / **Interrupt** button and Defer don't
carry a spell (the Answer row's Esc does): they act on whatever the session is
doing now. Tap
**☰** to open any session, including busy ones, and type to it. A busy
session's state changes often, so if it changes before your send lands, the
send is refused and your text stays in the box to resend; only one follow-up
is accepted per busy spell. **Conduct** pauses and resumes the walk.

Because it types into your sessions, the remote is off unless you turn it on,
and every API request also needs a token (the page itself loads without one),
on top of the tailnet-only guard:

```yaml
web:
  listen: tailscale:7474
  control: true
  replies: ["yes, go ahead", continue, commit and push]   # optional
```

```sh
# in the lobby's environment, or in summary.api_key_file next to the API key
CLAUDEMUX_REMOTE_TOKEN=<16+ bytes, e.g. from openssl rand -hex 16>
```

Open `http://<node>:7474/remote#token=<token>` on the phone once. The token is
taken from the fragment (which never reaches the server), kept in the phone's
browser storage, and stripped from the address bar (your browser's history may still keep
the original link). Without a token set, the
page loads and states what's wrong (token not set, or too short). Full
details go only to the file named by `CLAUDEMUX_TEARDOWN_LOG`, which is off by
default; set it in the lobby's environment before starting the lobby.
Teammates who can see the status page can't drive anything without it. The remote shows *all* your sessions, including
any that `hide_private_orgs` keeps off the status page, and drafts replies for
them too, so their screens go to the summary model.

Under the title, the lobby shows the same account budget meters as the head:
the 5-hour and weekly rate-limit gauges with their reset times (and an
"empty in X" projection when usage is climbing), so you can see the account's
headroom without jumping into a session.

Each session gets two lines: state, timer, a context-usage meter, and its
live Haiku-generated topic on the first, and a dimmer second line underneath
with the running summary and last prompt (`summary · prompt`, either half
omitted if empty, the whole line omitted if both are).

Each session's **name is tinted with its project color** — the same `color:` that
paints its tmux status bar and terminal tab — so a fleet spanning several projects
sorts itself visually without you reading a single name. Only the name is tinted:
the state, timer, context and model columns keep their own meanings in color.
Sessions whose project declares no color render plain, and the selected row's
highlight always wins over the tint. Heads started before this existed publish no
color and render plain too, so a mixed-version fleet degrades one row at a time.

Below the fleet list, a bordered box previews the selected session's `claude`
pane — the same thing `tmux choose-tree -Zs` does for the session under the
cursor, so you can see what's actually happening before you jump to it. It
follows the selection (`j`/`k` refreshes it immediately, not just on the next
poll) and is read-only — nothing about previewing a session touches it. On a
pane too short to show both the box and the fleet, the box is dropped and the
lobby renders exactly as it would with no preview at all. The box also closes
on its own whenever the fleet grows too long to fit beside it, because seeing
every session matters more than seeing one. `p` reopens it, and it stays open
until the fleet fits again. After that, the next time the fleet outgrows the
box, it closes again.

Press `n` to start a **new session** without leaving the lobby: the status
line becomes a prompt, you type a project directory, zoxide query, or project
name — the same thing you'd pass to `claudemux` on the command line — and `Enter` runs
the equivalent of `claudemux -n` on it. A leading `~` expands here even though
no shell is involved. The new session joins the list and
you're switched straight to it; `Esc` cancels. While the prompt is open (or
the launch is in flight) the conductor holds off dispatching you, so being
carried away mid-keystroke isn't a thing. Under the hood this uses
`claudemux -d`, which creates the session and prints its name instead of
attaching.

`Space` also works from any session's status pane — see *Toggling conduct mode*
below — so you can stop the conductor without coming back here first.

Keys in the lobby: `Space` toggles conducting/standby, `j`/`k` select, `Enter`
jumps to a session (and pauses conducting), `d` defers the selected
row. On a deferred row it asks why the session is unblocked instead. `D` edits that row's blocker, `p` hides or shows the preview box, `Esc`
returns to the session you came from (tmux's per-client last session), `n`
starts a new session, `/` finds a session by name or PR number, `q` quits.

`/` opens a find prompt on the status line. As you type, the selection jumps to
the session whose name matches best (a prefix first, then the start of a later
word, then any substring, then the letters in order, so `rmx` finds `remix`),
or whose PR number matches (`412` or `#412` exactly, `#41` as a prefix; a bare
`#` matches every session with a PR), and rows that don't match dim. `↑`/`↓` (or `Tab`) step through the matches,
`Enter` jumps to the selected one, and `Esc` puts the cursor back where it was.
The conductor holds off while the prompt is open.

A session that owns a pull request shows its number (`#123`) right after its
name. The head collects the PRs named by the `pr-link` records Claude Code
writes to the transcript, but Claude Code writes one for any PR a `gh` command
in the session prints the URL of (`gh pr edit` on someone else's PR included),
so a link alone is not ownership: the head asks `gh` for each linked PR's head
branch and shows the newest PR whose head branch is the branch the session is
on. A coordinator on the default branch that only labelled or queued a PR
shows nothing. The PR is published as `@claudemux_pr`; the web status page
links it to GitHub.

A fleet longer than the pane scrolls: the list follows the selection, and a
`↑ N more · ↓ N more` line says how many sessions are off screen in each
direction. Hiding the preview with `p` gives its rows to the list.

Restore uses three launcher options `claudemux` gained for this (see
**Configuration** for the rest of the flags):

- `-N name` — reuse the tmux session name instead of the directory basename;
  fails rather than attach if a session by that name already exists, since
  restore must never merge into another session.
- `-r session-id` — resume this claude conversation (`claude --resume`).
- `-a account` — launch on this Claude account (see **Multiple Claude accounts**).
- `-C dir` — start the claude pane in this directory instead of the launch
  dir. Ignored if the directory no longer exists (a worktree since
  removed) — claude starts in the launch dir instead.

## Install

**Homebrew** (recommended — it installs `tmux` and `git` for you):

```bash
brew install mquinnv/tap/claudemux
```

**Shell** (no dependencies beyond `curl` and `tar`):

```bash
curl -fsSL https://raw.githubusercontent.com/mquinnv/claudemux/main/install.sh | sh
```

Installs to `~/.local/bin` (override with `CLAUDEMUX_PREFIX`). Verifies the release
checksum before installing.

**From source** (needs Go):

```bash
go install github.com/mquinnv/claudemux/cmd/claudemux-head@latest
```

That puts `claudemux-head` on your `PATH` (assuming `$(go env GOPATH)/bin` is on it), but
**only the status-pane binary** — the Go module doesn't include the `claudemux` launcher
or its color resolver. Clone the repo and symlink those separately:

```bash
git clone https://github.com/mquinnv/claudemux
mkdir -p ~/.local/bin
ln -s "$PWD/claudemux/bin/claudemux"               ~/.local/bin/claudemux
ln -s "$PWD/claudemux/bin/project-color-resolve.sh" ~/.local/bin/project-color-resolve.sh
```

`~/.local/bin` must be on your `PATH` — it does not exist by default on macOS, and
isn't on `PATH` in a default shell. Add it if it isn't there:

```bash
export PATH="$HOME/.local/bin:$PATH"   # in ~/.zshrc, ~/.bashrc, or config.fish
```

**`claudemux` and `project-color-resolve.sh` must remain siblings.** `claudemux`
sources the resolver by a path relative to its own location (`dirname` of its own
resolved path), not via `PATH`. Symlinking only one of them, or symlinking them into
different directories, breaks project-color resolution silently (it just no-ops).

### Linux, and Windows via WSL2

claudemux is tmux plus bash, so there is no native Windows build — on Windows it runs
inside WSL2, which is just Linux, hosted in Windows Terminal. Release tarballs exist for
`linux_amd64` (what WSL usually is) and `linux_arm64`, and the shell installer picks the
right one.

1. **Windows only:** install WSL2 with Ubuntu (`wsl --install` from an admin
   PowerShell, then reboot) and open the Ubuntu profile in Windows Terminal. Every step
   below runs *inside* that Ubuntu shell.
2. Install the dependencies and claudemux:

   ```bash
   sudo apt-get update && sudo apt-get install -y tmux git curl
   curl -fsSL https://raw.githubusercontent.com/mquinnv/claudemux/main/install.sh | sh
   ```

3. Install Claude Code **inside Linux** too, and log in once with `claude`:

   ```bash
   curl -fsSL https://claude.ai/install.sh | bash
   ```

   A Windows-native `claude` won't do: the head reads transcripts from `~/.claude` on the
   Linux side, and the hooks are registered in the Linux `~/.claude/settings.json`.
4. Keep projects on the Linux filesystem (`~/src/…`), not under `/mnt/c/…`. git and file
   watching across that boundary are slow enough to make the head lag.

Then `claudemux ~/src/some-project` as usual. What differs from macOS:

- **Tab colors** are iTerm2 escape sequences; Windows Terminal ignores them, so tabs stay
  uncolored. Nothing else depends on them.
- **`op_env`** needs the 1Password CLI installed inside WSL, with the 1Password desktop
  app's WSL integration turned on so `op` can unlock through it.
- **The fleet page** (`web.listen: tailscale:…`) binds the Tailscale address, so it needs
  Tailscale running inside WSL itself; Tailscale on the Windows host isn't visible to it.

## Dependencies

Homebrew installs and pins `tmux` and `git` for you. On the other channels
they're your responsibility:

| Tool | Required by | Without it |
|---|---|---|
| `tmux` | `claudemux` | `claudemux` cannot run at all |
| `claudemux-head` on `PATH` | `claudemux` | the head pane dies at "command not found" and is left on screen saying so; an `op_env` session shows that in place of its waiting screen, then still starts `claude` once the secrets land |
| `git` | `claudemux` (1Password org inference) | `op_account` in `.claudemux.yml` or `onepassword.default_account` still work |
| `zoxide` | `claudemux` (fuzzy directory resolution) | `claudemux <query>` resolves literal directories and `launch.project_dirs` matches, but not `z`-style frecency queries |
| `op` (1Password CLI) | `claudemux` (`op_env` injection) | sessions launch without injected secrets |
| iTerm2 | `claudemux` (tab coloring) | other terminals silently ignore the OSC escape sequences |

## The pane-map hook

`claudemux-head` follows the transcript of the `claude` process in its *sibling* pane. A
small Claude Code hook records which session lives in which tmux pane so it can do that.

**You do not need to install or configure this.** Every install channel registers it, and
`claudemux` re-checks at launch, so it is repaired automatically if it goes missing. It is
written to `~/.claude/settings.json` — existing hooks and settings are preserved, and a
backup is taken before any change.

Without the hook, `claudemux-head` falls back to picking whichever transcript in the
project directory changed most recently. That is wrong as soon as you have two Claude
Code sessions open on the same project. At launch the head does not guess at all: it
shows **Starting** until the hook binds it to the `claude` pane next to it, and only
ever falls back to a transcript written *after* it started — the previous session's
transcript in a project you have used before is never the one it is looking for.

The hooks are subcommands of `claudemux-head` — `claudemux-head hook map`, `hook
worktree` and `hook ask` — run from a copy of the binary at
`~/.claude/hooks/claudemux-head`, so they need no shell, `jq`, or other tools. `hook
ensure` (run by `install.sh` and by every `claudemux` launch) refreshes that copy after an upgrade
and migrates a `settings.json` written by older releases, which registered shell scripts
(`~/.claude/hooks/claudemux-*.sh`) instead: their entries are replaced, and the script
files themselves become one-line shims into the new commands, because Claude Code sessions
that were already running keep invoking the paths they started with.

A second hook, `claudemux-head hook worktree`, is registered the same way —
see `launch.auto_worktree` below for what it does.

A third hook, `claudemux-head hook ask`, tracks pending `AskUserQuestion` calls. Claude
Code does not write the question to the transcript until it is answered, so without this
hook a session sitting on a multiple-choice question reads as **Idle** or **Thinking** —
exactly the wrong verdict for the one session that most needs your attention. With the
hook, the head shows **Asking**, and the switchboard marks the session as waiting (dot,
highlight, auto-escort) just like an idle one.

The same hook covers permission dialogs ("Do you want to proceed?"). Those fail the other
way round: the tool call is already in the transcript, so a session waiting on your
keypress reads as **Tool: …** — busy — for as long as the dialog sits there. The hook
marks the moment a dialog is requested, and the head then checks the `claude` pane for the
dialog itself, because nothing tells it when you answer: an approved command just starts
running. While the dialog is on screen the head shows **Permission: _tool_**, and the
switchboard shows **Awaiting** and treats the session as waiting. A dialog is picked up,
and cleared, within a couple of seconds.

Two caveats. An Esc'd question can keep reading as **Asking** until you send the next
prompt — nothing flushes to the transcript on Esc, so there's no signal available to clear
the marker any sooner; this is inherent to what Claude Code exposes, not a bug in the
hook. And a session that was already running when this hook was first installed won't pick it
up until its next start — hooks are snapshotted at session startup, so a live session
keeps running whatever it started with. Upgrades take effect at once: the registered
command stays the same, and only the binary behind it (and the shims at the old script
paths) changes.

**Unsure** is Idle the head no longer trusts. Background work is counted from the
transcript and expires on a timer when nothing reports it finished; when that timer,
not a completion, is what emptied the count, the head shows **Unsure N** with a ❓
and publishes `Unsure:N`. The switchboard does not treat it as waiting, so the
conductor will not escort you into a session whose pane may still say "2 shells still
running". It clears on your next prompt or Claude's next turn.

`claudemux-head hook ensure` installs and repairs all three hooks together: it refreshes
the `~/.claude/hooks/claudemux-head` copy and registers `hook map`, `hook worktree` and
`hook ask` in `settings.json`.

## The handoff skill

claudemux also ships a Claude Code skill, `claudemux-handoff`, for when a session finds
work that belongs in *another* repo. A subagent is the wrong tool there: it inherits this
session's directory, hooks, `CLAUDE.md` and worktree. The skill has Claude launch a peer
session rooted in the other directory (`claudemux -d -w -N <name> <dir>`), find it with
`ListAgents`, and hand over a self-contained brief with `SendMessage`, asking to be told
when the peer goes idle.

It is installed the same way as the hooks: `hook ensure` writes it to
`~/.claude/skills/claudemux-handoff/` on every channel, and rewrites it when an upgrade
changes it. The skill is embedded in `claudemux-head` (source:
`cmd/claudemux-head/skills/`), so it always matches the launcher flags it documents.
claudemux owns that directory, and a local edit to it is replaced on the next launch.

## The statusline command and the account meters

The `5h` and `wk` gauges in the head and the switchboard come from Claude Code itself.
Claude Code hands its **statusline command** a JSON payload on every render, and that
payload carries the account's rate-limit windows — so claudemux ships one:
`claudemux-head statusline`, run from the same `~/.claude/hooks/claudemux-head` copy
the hooks use and registered in the `statusLine` key of
`~/.claude/settings.json`. It prints nothing (whatever a statusline command prints
*becomes* your status line) and writes `~/.claude/claudemux/rate-limits.json`, which the
head panes read.

**`statusLine` is a single exclusive setting, so claiming it takes it from whoever had
it.** `claudemux-head hook ensure` therefore claims it only when it is *empty*, when it
is *already ours*, or when it is `abtop-statusline.sh` — the shim these meters used to
depend on. **Any other statusline you configured is left byte-for-byte alone**, a line
saying so is printed to stderr, and the account meters simply stay blank. Nothing here
will silently replace a status line you built.

Two consequences worth stating plainly:

- If you were using **abtop**'s statusline shim, claudemux takes the slot from it and
  `~/.claude/abtop-rate-limits.json` stops being refreshed. Running heads migrate to our
  cache on their own within a second; abtop's own TUI, if you still run it, would go
  stale. Removing that dependency is the point of the change, not a side effect — which
  is why the claim is narrowed to abtop's exact filename and announced rather than done
  quietly.
- If you keep your own statusline, everything else in claudemux works; only the account
  meters (`5h`, `wk`, and the per-model rows below) are unavailable.

`CLAUDEMUX_RATE_LIMITS_PATH` overrides the cache path for both the writer and the readers.

### Per-model weekly meters, and the `claude` process behind them

Max plans carry per-model weekly windows (a `fable` gauge, for example) that the
statusline payload does not include — Claude Code narrows it to the 5-hour and 7-day
windows before handing it over. The only place those rows exist is Claude Code's own
`get_usage` control request, so **claudemux runs a short-lived `claude` process to ask
for them**:

```
claude -p --input-format stream-json --output-format stream-json \
       --no-session-persistence --strict-mcp-config --mcp-config '{"mcpServers":{}}'
```

What that costs you, stated exactly:

- **~2.2 seconds, and it fires your `SessionStart` hooks** — the same ones any `claude`
  start fires. Suppressing them means isolating `CLAUDE_CONFIG_DIR`, which also loses the
  OAuth profile the answer depends on, so it is not an option.
- **No tokens and no inference.** No user message is ever sent; the probe that
  established this returned `total_cost_usd: 0` and an empty `model_usage`. It does not
  consume any of the limit it reports.
- **At most one spawn per 15 minutes for the whole machine**, not per pane: the answer
  goes in `~/.claude/claudemux/usage.json` behind a lock, and every other head and the
  switchboard read that file.

It also stops asking when there is nothing to be gained, and starts again by itself if
that changes:

- No account meters rendering at all (you kept your own statusline) — **no spawns**.
- `rate_limits_available: false`, i.e. that pane runs on an API key, Bedrock, or Vertex,
  or its profile lacks the scope — that pane stops asking. The verdict is about that
  pane's credentials, so it is never written to the shared cache and never affects the
  others.
- A plan with no per-model window at all — backs off to one attempt every few hours
  rather than one every 15 minutes.

`CLAUDEMUX_USAGE_CACHE_PATH` overrides the cache path, and `CLAUDEMUX_CLAUDE_BIN` points
the poller at a specific `claude` binary. If the whole thing is unavailable or broken, the
`5h` and `wk` gauges are unaffected: the per-model rows are strictly additive.

### Prepaid usage credits

When a current 5-hour, weekly, or model window reaches 100% and usage credits
are enabled, the head and terminal switchboard replace exhausted meters with
**`[⚡ USAGE CREDITS · $12.34 left · $1.80/hr]`** in bold amber, in the exhausted meter's
position. Other windows stay visible; the burn meter
and time-to-empty projection disappear while the exhausted window is covered
by credits. The balance label takes priority over the other account meters
when the pane is narrow, without moving it ahead of the other meters when
there is room. The ordinary meters return when the window resets.

This is the **prepaid credit balance**, not the remaining monthly spend
allowance. While a window is exhausted, claudemux reads Claude's usage and
prepaid-credit endpoints using the signed-in Claude profile. On macOS the
token comes from Claude Code's Keychain entry, with its credentials file as
fallback; other platforms use the credentials file. No token is logged or
written to claudemux's cache, and claudemux never refreshes or changes credentials.
The first exhausted-limit snapshot triggers a balance check immediately on
startup. Network refreshes run at most once per minute per profile and
organization. Heads and the switchboard re-read the shared cache every few
seconds so they converge on the same result. Failed reads back off for a minute;
the last successful amount stays visible as `last $12.34 (... ago; retrying)`.
With no previous balance, the label reads `balance unavailable`.

The burn figure normally estimates the net balance decrease over up to five
minutes, after at least two minutes of observations: `≈$1.80/hr`. It uses the
balance snapshots already fetched, with no additional network requests.
An observed balance increase (such as a top-up), currency change, or gap over
three minutes starts measurement again. It is an estimate: other balance
adjustments can affect it. If a usable cumulative spend-counter history is
already available, that supplies an exact counter-derived rate instead.
History is shared across heads in a separate local file, survives restarts,
and cannot be erased by older heads writing their balance cache. The rate
reads `measuring $/hr` while history builds. This covers the account balance,
rather than an individual session.

Usage metadata and prepaid balance have separate endpoints. The credit reader
asks for usage metadata at most once per 15 minutes, whether the request succeeds
or fails; the existing per-model usage reader has its own 15-minute cadence.
Missing usage metadata never blocks the balance-derived estimate or discards
a successfully fetched balance. A separate cache version also protects
these values from heads still running an older binary during an upgrade.

API-key, third-party-provider, custom-endpoint, and explicitly supplied OAuth-token
sessions do not read the local subscriber's prepaid balance. If the local Claude
profile cannot be resolved, the existing limit meters remain visible.


## Configuration

`claudemux-head` reads `config.yml` from `$XDG_CONFIG_HOME/claudemux/` (default
`~/.config/claudemux/`). Every key, with its default:

```yaml
summary:
  enabled: true
  tab_title: true
  model: claude-haiku-4-5
  min_interval: 20s
  api_key_file: ~/.config/claudemux/env

head:
  show_last: true
  show_first: false

onepassword:
  default_account: ""
  accounts: {}

# Several Claude logins; see "Multiple Claude accounts". Omit for one login.
# claude:
#   default_account: work
#   accounts:
#     work:
#       config_dir: ~/.claude-accounts/work
#       color: blue            # optional badge color
#     personal: {}             # no config_dir = ~/.claude

launch:
  auto_worktree: false
  layout: ""
  shell_size: ""
  shell_command: ""
  project_dirs: []

teardown:
  command: /done

defer:
  auto_nudge: true

web:
  listen: ""
  headline_interval: 2m
  control: false
  replies: []
```

- `summary.enabled` — turn the LLM summary off entirely (see **Billing** below).
- `summary.model` — the Anthropic model used for summaries.
- `summary.api_key_file` — where the Anthropic credential is read from. A *path*, not
  the key itself: the file is read as a stream, so it can be a FIFO your secret manager
  mounts and the key never touches disk (see **Secrets** below). Point it anywhere;
  `~` expands.
  If the key can't be read at startup (a locked 1Password FIFO, say), the head
  keeps re-trying about once a minute for two hours and enables summaries as
  soon as a read succeeds.
- `summary.min_interval` — minimum time between summary calls for an *active* session.
  This is the only thing bounding what an active session costs you, so treat it as a
  spending control. `0` is legal and means *no floor* — every turn may fire a call.
  A negative value is rejected at startup (it would remove the limit, not set one).
  A summarize call that fails outright (API error, no reply) is retried on its
  own fixed 30s floor while the pane has no summary yet, independent of this
  setting. No call goes out at all while the transcript holds no prompt or
  assistant turn — a brand-new session, or a continuation's not-yet-written
  successor — since the model would only invent a label for it; the first
  real turn's events fire the first call.
- `summary.tab_title` — rename each session's tmux window (and thus the terminal
  tab) to the short Haiku `tab` label, so a row of tabs reads like a list of what
  each session is doing. Default `true`. Set `false` to keep the status-pane
  summary but leave the window/tab untouched. Independent of `summary.enabled`.
- `head.show_last` / `head.show_first` — the raw-prompt context rows the status pane
  draws under its `topic`/`now` pair, top to bottom:

  ```
  🔔 Idle 3m  sonnet-5  ⟳ summarizing         ← state line   (always)
  ctx ███░░ 34%   5h ██░ 21%   wk █░ 12%       ← meters       (always)
  topic ❯ head shows last/first prompt rows    ← topic        (always)
  now   ❯ editing cmd/claudemux-head/tui.go    ← now          (always)
  last  ❯ go test ./...                        ← head.show_last   (default on)
  first ❯ add last/first rows to the head      ← head.show_first  (default off)
  ```

  `last` is next to the summary because it is the row that keeps moving — what you
  actually typed, beside the summarizer's account of it — and `first` is at the bottom
  because past the first few turns it has stopped changing. `show_first` ships off for
  that reason; turn it on for long sessions that drift, where *what was I actually asked
  for* stops being obvious from the topic.

  **These also size the pane.** There is no separate height key: `claudemux` asks the head
  for `head.rows` at launch (4, plus one per enabled row) and pins the pane to it on every
  resize, so a row you turn on always has a line to draw in. `head.rows` is derived, not
  writable — `head: rows:` in `config.yml` is an unknown-key startup error like any other
  typo. A session already running keeps the height it launched with; the new one takes
  effect on the next `claudemux` launch, the same as `launch.layout` and
  `launch.shell_size`.

  Both are ignored while the pane is on its keyless fallback — before the first summary
  lands, or with no API key at all, the two rows under the meters already *are*
  `first`/`last`, and a toggle would only print the same prompt twice.
- `onepassword.default_account` / `onepassword.accounts` — consumed by `claudemux`, not
  by the TUI itself, to pick a 1Password account when injecting an `op_env`. Ships empty;
  see `.claudemux.yml` below.
- `launch.layout` — consumed by `claudemux`, not the TUI. Picks the pane arrangement for
  new sessions: `shell-right` (default), `no-shell`, `shell-bottom`, or `head-bottom` —
  see **Layouts** above. Empty (never chosen) behaves as `shell-right`. Set it with
  `claudemux setup`, the interactive picker, rather than hand-editing this file.
- `launch.shell_size` — consumed by `claudemux`, not the TUI. How much of the split the
  shell pane takes: a percentage (`"40%"`) or a column/row count (`"80"`). Empty means the
  layout's default — 30% beside `claude`, 20% below it. Overridden per project with
  `shell_size:` in `.claudemux.yml`. A value that is neither is a startup error here; in a
  project file it is ignored in favor of the next source down. See **Sizing the shell
  pane** above.
- `launch.shell_command` — consumed by `claudemux`, not the TUI. A command line the shell
  pane runs at launch instead of coming up at a bare prompt. The pane drops to a normal
  shell when the command exits, so a command that isn't installed costs an error message
  rather than the pane. Overridden per project with `shell_command:` in `.claudemux.yml`.
  Empty (the default) is a plain shell. See **Running something in the shell pane** above.
- `launch.auto_worktree` — consumed by `claudemux`, not the TUI. When `true`, a launch
  in a git repo's main checkout **on its default branch** marks the session as wanting a
  worktree rather than creating one at launch: `claudemux` prefixes both the `claude`
  command and the head pane's command with `env CLAUDEMUX_WORKTREE_PENDING=1`. The
  worktree itself doesn't exist yet at that point — `claudemux-head hook worktree` (a
  `UserPromptSubmit` hook) tells the model to call `EnterWorktree` **immediately before
  its first change to the repo's git state** — an edit, a new file, a commit — and not
  before, with a name derived from the task: 2-5 words, lowercase, dash-separated.
  That's why worktrees are now named things like `rename-worktrees-on-topic` instead of
  `lovely-wandering-lovelace` — the model, not claudemux, is naming them, and it has the
  task in front of it. And it's why a session that only reads, investigates, or answers
  a question never gets one at all: investigation happens in the main checkout, and the
  worktree appears the moment the first edit is due, not at launch and not on the first
  prompt. (An earlier version asked for the worktree "before any other tool call", which
  produced a worktree for every session including the ones that changed nothing.) The
  hook states the rule on the first two prompts and then stops — it stays in the
  transcript, so a long investigation still carries it when the first edit comes — and
  **at most twice per session** also means declining it (or an `EnterWorktree` that refuses
  on a dirty tree) doesn't nag you for the rest of the session. The status pane's
  `⚠ no worktree` warning matches: it appears only when the **main checkout gets dirtier**
  than it was when the head started while the session is still outside a worktree — the
  one outcome the marker exists to prevent — not merely because a turn ended without one.
  Feature branches, detached HEADs, existing
  worktrees, and non-repos are left alone. Override per launch with `claudemux -w`
  (mark the session regardless of config or repo state) / `-W` (never mark), or per
  project with `worktree: true|false` in `.claudemux.yml`. Default `false`. `-w`/`-W`
  (and the config/`.claudemux.yml` toggles) only take effect on newly created sessions —
  `claudemux -w <existing-session>` attaches without marking it, silently ignoring
  `-w`, the same way name/color only apply at creation. Combine with `-n` to force a
  new session if you need `-w`/`-W` to take effect.
- `launch.project_dirs` — consumed by `claudemux`, not the TUI. The roots to search by
  name for a launch query that is not a real directory. A directory named *exactly* the
  query wins before zoxide is consulted (zoxide matches substrings, so `pa` would
  otherwise open a more frecent `1password-…` repo over a project called `pa`); prefix
  and substring matches come after zoxide misses — the fallback that keeps
  `claudemux <name>` (and the switchboard's `n` key) from simply failing on a repo you
  have never opened from the shell. Ships empty, which leaves resolution exactly as it
  was: directory, then zoxide, then nothing.

  ```yaml
  launch:
    project_dirs:
      - ~/Projects
      - ~/work
  ```

  A leading `~` expands. Each root is searched two levels deep — `<root>/<project>` and
  `<root>/<org>/<project>`, the layout you end up with once repos are grouped by GitHub
  org — and dotted directories are skipped, so a project's own `.claude/worktrees` never
  turns up as a launch target. A directory name matches the query exactly, by prefix, or
  by substring, in that order of preference: *every* exact hit beats *every* prefix hit,
  wherever it sits. Within one of those tiers the shallower path wins, then the earlier
  root, then alphabetical — so a query always resolves to the same project, and the order
  you list your roots in is the order they win ties. Nothing is ever ambiguous enough to
  prompt you: it either launches one project or reports that nothing matched.
- `teardown.command` — the wrap-up command the status pane types into the `claude`
  pane when you press `x`, and the one it watches for when you type it there yourself
  (see **Tearing down a session** below). Default `/done`. Set it to `""` to skip that
  step, making `x` a gated exit-and-kill — with nothing left to watch for either.
- `defer.auto_nudge` — when a linked defer's blocking session stops or closes, the head
  clears the defer and, if this is on (the default), also types a prompt into the
  session's `claude` pane; set it to `false` to clear the defer without typing anything.
- `web.listen` — where the switchboard serves its web status page (see **Sharing
  the fleet on the tailnet** above). `""` (the default) serves nothing.
  `tailscale:7474` binds this node's Tailscale IPv4 on port 7474; any other
  `host:port` is bound as written. A value with a missing or non-numeric port is
  rejected at startup, by name.
- `web.title` — the web status page's heading and browser-tab title. Default
  `claudemux fleet`.
- `web.hide_private_orgs` — GitHub owners whose private repos' sessions are left
  off the web status page (see **Sharing the fleet on the tailnet** above).
  Default empty: every session shows.
- `web.control` — serve the phone remote at `/remote` (see **Answering from your
  phone** above). Default `false`. Also needs `CLAUDEMUX_REMOTE_TOKEN` (16+
  bytes; hex from `openssl rand -hex 16` is easiest) in the lobby's environment or `summary.api_key_file`.
- `web.replies` — the remote's quick replies, in order. Empty keeps the defaults
  (`yes, go ahead`, `continue`, `commit and push`). Up to 6, each 1–200 characters.
- `remote.enabled` — serve the token-protected `/remote/` routes for the glasses
  (see **Glasses remote** above). Default `false`. Needs `web.listen` and
  `CLAUDEMUX_REMOTE_TOKEN`.
- `remote.replies` — the fixed replies offered on an idle session, each 1 to 80
  characters with no control or format characters. A list replaces the
  defaults (`Yes, go ahead`, `Continue`, `No, stop and wait for me`); `[]`
  offers none.
- `remote.suggest` — offer suggested replies on an idle session. Default `true`;
  it uses `summary.model` and the summaries' API key, and is off when
  `summary.enabled` is false or there is no key.
- `web.headline_interval` — the floor between fleet-headline calls, with
  `summary.min_interval`'s rules: it bounds what the page costs, `0` means no
  floor, negative is rejected. A call only fires when the fleet's topics,
  summaries, states or blockers actually change, so a quiet fleet costs nothing
  whatever this is set to.

**An unknown key in `config.yml` is a startup error, not a silent no-op.** A typo like
`sumary:` fails loudly at launch instead of quietly behaving as if you'd written nothing.
A missing file is fine — that's just defaults.

## Multiple Claude accounts

If you use two Claude logins (say work and personal), switching `/login` in `~/.claude`
breaks every live session, because their signed thinking blocks belong to the old login.
So claudemux pins one account to each session at launch and never changes it. Declare the
accounts in `config.yml`:

```yaml
claude:
  default_account: work
  accounts:
    work:
      config_dir: ~/.claude-accounts/work
      color: blue          # optional badge color; claudemux picks one if unset
    personal: {}           # no config_dir = the login already in ~/.claude
```

An account with no `config_dir` uses `~/.claude` and launches with `CLAUDE_CONFIG_DIR`
unset; at most one account may do that. Names match `[a-z0-9][a-z0-9_-]{0,31}`. With no
`claude:` block nothing changes: one implicit account, no badges.

The account for a launch is, highest first: `claudemux -a <account>`,
`claude_account: <name>` in the project's `.claudemux.yml` (or `.project.yml`), then
`claude.default_account`. `default_account` is required once any account is declared:
leaving it unset, or naming an account that isn't listed, is a startup error. An unknown
`-a` name is an error that names it. A project file that names an account this machine
hasn't configured is skipped (with a warning, unless there is no `claude:` block), so
a committed `claude_account` never blocks a teammate's launch. The account covers the whole tmux session (shell
pane and hooks included). Handoffs resolve the *target* project's account. With more than
one account configured, sessions show an account badge and the lobby shows a meter row
per account; an account whose meters can't be read yet shows `meters unavailable`.

Resuming (`-r <id>`, reboot restore) always uses the account recorded for that session;
a `-a` that contradicts the record is an error rather than a switch. A session with no
recorded account (one started before accounts were configured) runs on `~/.claude`: it
resumes there, reboot restore relaunches it there, and the lobby and web page badge it as
the `~/.claude` account.

Manage account folders with the head binary:

```bash
claudemux-head account setup <name>   # create the folder, symlink the shared parts of ~/.claude
claudemux-head account check [name]   # report missing or replaced symlinks
claudemux-head account login <name>   # throwaway claude on that account: run /login, then /exit
claudemux-head account list           # accounts and their folders
```

`setup` links what describes you or the machine (settings, `CLAUDE.md`, skills, plugins,
`projects/`, history) and leaves the login (`.claude.json`, keychain item) per account.
When the account has no `.claude.json` yet, `setup` seeds one from `~/.claude.json`
without its login and account keys (`oauthAccount`, `userID`, subscription, org and
API-key state), so onboarding and project trust carry over; an existing one is never
touched. **Run `claudemux-head account login <name>` once before launching detached
sessions on a new account**, or they stop at the login screen. Your user-level MCP servers from the `~/.claude` account are synced into the others at
launch. **MCP logins are per account — run `/mcp` once in each.** The lobby also warns at
startup when an account folder needs repair.

## `.claudemux.yml`

`claudemux` reads an optional `.claudemux.yml` from the root of the project directory you
launch it in. See [`.claudemux.yml.example`](.claudemux.yml.example) for the full format:

```yaml
color: blue          # tmux status-bar / iTerm2 tab color
name: my-project      # titlebar and lobby label (Claude's session name is the tmux name)
emoji: 🧵             # this project's badge (optional)
description: Terminal multiplexer for a fleet of Claude sessions  # one line, shown on the web page (optional)
worktree: true        # opt this project in/out of the auto-worktree marker (optional)
shell_size: 40%       # how big this project's shell pane is (optional)
shell_command: gh-hud --repo mquinnv/claudemux  # run it in that pane (optional)
op_env: abcdefghijklmnopqrstuvwxyz  # 1Password Environment ID (optional)
op_account: my.1password.com        # 1Password account for op_env (optional)
claude_account: work                # Claude account for this project (optional)
```

`shell_size` and `shell_command` override `launch.shell_size` / `launch.shell_command`
from `config.yml`, which is what makes a project-scoped invocation — a dashboard pointed
at *this* repo — a property of the repo rather than of your global config.

**`.claudemux.yml` is gitignored by this repo on purpose, and `op_env` should not be
committed** — it's an identifier that points at your secrets. Copy the example instead
of tracking the real file:

```bash
cp .claudemux.yml.example .claudemux.yml
```

**Formerly `.project.yml`.** That name is still read when a directory has no
`.claudemux.yml`, so existing projects keep working untouched and there is no migration
step — rename yours whenever you get to it. Both names are gitignored. When a directory
somehow has both, `.claudemux.yml` wins; when they sit at different depths, the nearer
file wins regardless of name, so a subdirectory that carries its own config is never
overruled from above.

## Appearance: project colors

The `color:` field in `.claudemux.yml` drives two things at once, so a session is
visually identifiable at a glance:

- **The tmux status bar and active-pane border** for the session are tinted to that
  color (the foreground auto-picks black or white for contrast).
- **The terminal tab**, via iTerm2's tab-color escape sequence, is tinted to match — so
  the tab in your terminal and the session inside it share a color.

`color:` accepts a named color (`red blue green yellow purple orange pink cyan`) or a
`#rrggbb` hex value. With no `color:`, claudemux leaves tmux and the tab at their
defaults.

The tab coloring is **iTerm2-specific**. Other terminals silently ignore the escape
sequence — you still get the tmux status-bar color, just not the tab tint. Nothing
breaks; the color simply doesn't appear on the tab.

### Project emoji

`emoji:` in `.claudemux.yml` gives a project a badge. It leads the tmux window name (and
so the window list and the terminal titlebar, as `crm · 🧵 crm bundling`), sits in the
status pane's state line beside the project's `name:`, and gets its own column in the
switchboard ahead of the session name (the switchboard's topic column drops it, so it
shows once).

It must be a single emoji (one grapheme, so `👨‍💻` and `🇺🇸` are fine) no more than two
cells wide, and one that is an emoji by default. Glyphs that are text characters turned
into emoji by an invisible variation selector — `🛠️ ⚙️ ⚠️ 🎛️ 🍽️ ✏️` and the like — are
rejected: tmux counts them two cells wide while iTerm2 draws them in one, so everything
after one on a line lands a column off, and the switchboard rows jitter as tmux repaints
them. Pick the emoji-by-default neighbour instead (`🔨` rather than `🛠️`, `🍴` rather
than `🍽️`). Anything rejected — two emoji, a word, an empty value, a variation-selector
glyph — is ignored and the project simply has no badge, the same leniency a mistyped
`color:` gets. Like the color, it is read once when the session starts.

### Action emoji

The state that used to be a colored dot is now an emoji, beside its word — in the status
pane's state line and in the switchboard's state column:

| | | | |
|---|---|---|---|
| 🔔 Idle | 🧠 Thinking | 🔧 Tool | 🙋 Asking |
| 🛑 Awaiting | ❌ Error | 🧹 Compacting | 🔄 Working (background) |
| ❓ Unsure | ⏳ Starting | | |

The switchboard's state word is orange for a session waiting on you and grey for one
you have snoozed. Deferred sessions wear the ` DEFER ` badge. The row's leftmost cell is
the family bar: a `▌` in the launching session's color runs down the left edge of every
session in a handoff family (a session and the sessions it launched, drawn as a tree
below it), and is blank beside a session on its own. The tree glyphs sit ahead of the
project emoji, so a child steps right at the row's left edge. The web status page draws
the same family bar as a colored left edge. These are built in — not configurable per
project.

Every emoji is padded to a fixed two-cell slot by measuring it, not by assuming its
width, so a narrow glyph cannot knock the switchboard's columns out of line. The badge
column and the emoji in the state column make each switchboard row six cells wider than
before emoji.

### Tab titles

The status pane's summarizer also produces a short 2–4 word label for the
session, and claudemux renames the tmux window to it. As the session's focus
settles, the label goes from the launch default to something like `crm
bundling`. Because it is the tmux window name, it also appears as the window
label in the tmux status bar.

The terminal's tab and titlebar show that label behind the project it belongs
to — `crm · crm bundling` — so a window announces its project from the moment it
opens, before any label has landed, and two sessions that settle on the same
topic stay tellable apart. The project is the `.claudemux.yml` `name:` when one
is declared and the session name otherwise, the same pair the `r` reset uses
below. Only the titlebar carries the prefix: the tmux status bar keeps showing
the bare label, since the session name already sits a column to its left.

This needs no tmux configuration — claudemux sets `set-titles` itself. It applies
only inside tmux, and only while summaries are on; turn it off with
`summary.tab_title: false`. Outside tmux there is nothing to rename.

**Worktree names.** When the head *observes* a session move from outside a worktree
into one — the signature of `claudemux-head hook worktree` having just created one — the
tab takes that worktree's name, dashes rendered as spaces, ahead of any Haiku label. It
holds until the summarizer's topic replaces an already-established one, at which point
Haiku's label takes over the tab for good. A session already sitting in a worktree when
the head started never counted as a transition, so it skips straight to Haiku's label.

**Pinning the tab.** Click the status pane and press `r` to put the tab back the
way it launched: the window name returns to the project's `name:` (or the
session name), and the tmux status bar, active pane border, and iTerm2 tab color
are repainted from `color:`. The tab then stays put — summaries keep running,
but they stop renaming the window — and the status pane shows `⬚ pinned`. Press
`r` again to hand control back; the current label is re-applied straight away.

Sessions cloned with `-n` share one `.claudemux.yml`, so `remix-2` restores to
`Remix 2` rather than colliding with `remix`'s `Remix`.

**Refreshing the summary.** Summaries normally land on their own, when a turn
ends, and no more often than `summary.min_interval`. Click the status pane and
press `s` to run one now — the interval is skipped, because a refresh you asked
for should not quietly do nothing just because an edge fired seconds ago. While
the call is out the pane shows `⟳ summarizing`; an armed teardown takes that
slot back, since it is the one that needs an answer. `s` does nothing when there
is no API key, and a second press while a call is in flight is ignored rather
than billed twice. A pinned tab stays pinned: the summary and topic refresh, the
window name does not.

**Toggling conduct mode.** While the conductor is live, the status pane shows a
`⏵ conduct` chip — a standing notice that you may be carried elsewhere when this
session finishes. Click the pane and press `Space` to turn conducting off (and
again to turn it back on), exactly as `Space` does in the lobby: the head hands
the request to the lobby, which flips the mode for the whole fleet. The chip
answers the keypress immediately and settles on what the lobby actually did
within a couple of seconds. With no lobby running there is nothing to conduct,
so the chip is absent and `Space` does nothing. While a `#stay`-marked prompt
(see **Staying for one prompt** above) is running, the chip reads `⏸ #stay`
instead — this turn will not carry you away — which is also how you can tell the
marker was recognized.

**Deferring from the status pane.** Press `d` to defer this session, or on a deferred
one to ask why it is unblocked — the same mark the lobby's `d` sets on the
selected row (see **Deferring a session** above). Either way the prompt takes the
chip's place on the top line, and `D` re-opens the blocker prompt pre-filled to edit the blocker without
clearing the defer; the pane then shows a `◆ defer: <blocker>` chip while it's
set, and the mark persists on the tmux session itself, so it survives a head
restart and is visible to the lobby with no head running at all. With a lobby
conducting, the mark also carries you out of here — on to the next waiting
session, or back to the lobby.

**Restarting the status pane.** Press `R` (capital) to restart it in place. The
process re-execs the `claudemux-head` binary as it stands on disk right now, so
this is how you pick up a rebuild or an edited `config.yml` without touching the
session — the pane keeps its size and position, and `claude` is never disturbed.
The lobby does the same thing on its own, with no key to press, whenever the
binary on disk changes underneath it; the conductor's escort, snoozes, and
paused-session state survive that restart via a short-lived handoff file at
`~/.claude/claudemux/conductor-handoff.json`, read once on startup and ignored
if it's older than 30s.

**Keyboard cheatsheet.** Press `?` in the head or switchboard to show its own
keyboard shortcuts. Entries pack across the full width, so a wide four-row head
shows the whole cheatsheet. If the pane is too small, use `↑`/`↓` or `j`/`k` to scroll, `Page Up`/
`Page Down` to page, and `Home`/`End` to jump. Press `?`, `Esc`, or `q` to
close the cheatsheet and return to the head. Session-action keys are inactive
while help is open; `Ctrl+C` still quits. The switchboard pauses conducting
while its cheatsheet is open.

`q`, `ctrl+c` and `esc` quit instead, and quitting **closes the pane**: the head
is the pane's program, and a clean exit is not the failure that
`remain-on-exit` keeps a pane open for. Nothing else is harmed — `claude` and
the shell pane carry on — but the only way back is a new session, which is what
`R` exists to avoid. An armed teardown does not survive a restart; it disarms,
the same as it does across any other head restart.

**Restarting `claude`.** Press `c` to restart the `claude` pane itself — for a
`claude` that has hung, crashed, or needs to pick up a new build or an edited
settings file. The first press arms: the status pane shows
`↻ restart claude? c resume · n new`. Then:

- `c` again resumes the session the pane is following — `claude --resume <id>` —
  so the conversation carries on where it left off.
- `n` starts a new session in the same pane instead.
- `esc` cancels.

Either way the pane is respawned with the exact command `claudemux` launched it
with, so the permission mode, project name, color and worktree marker all come
back as they were. This is a kill, not a polite exit: the running `claude` is
terminated on the spot, which is the only thing that works on a hung one. Nothing
that had reached the transcript is lost, and a `claude` that already exited (its
pane held on screen with the error) is restarted in place the same way.

The status pane follows along on its own — it rebinds to the resumed or new
session as soon as `claude` announces it. While a session has no transcript yet
(`c` right after launch) there is nothing to resume, so the chip offers only
`n new`. `c` does nothing while a teardown is in flight, and `x`/`X` do nothing
while a restart is armed; outside tmux `c` does nothing at all.

**Opening a shell.** Press `t` to split a shell off the right of the `claude`
pane and move the focus into it — the `shell-right` layout's pane, on demand: for
a `no-shell` session, a shell you closed, or a second one. It starts in `claude`'s
current directory (a worktree it entered mid-session included) and is as wide as
the launch shell would be — the project's `shell_size`, else `launch.shell_size`,
else 30%. It is a plain shell; `shell_command` is not run in it. Outside tmux `t`
does nothing.

**Handoff breadcrumbs.** A session another Claude session launched (see
[The handoff skill](#the-handoff-skill)) shows the whole chain in place of its
project badge — `🐝 beejax › 🚢 beejax-platform` — and `p` switches you to the
parent, one step up. Each step is the project's emoji and `name:`, falling back
to the session name; a chain deeper than two keeps the root and the parent and
elides the middle. A link holds only while the parent is still running and is
the same session that launched this one (the lobby's family rule), so once a
parent closes the breadcrumb ends there and `p` does nothing.

### Tearing down a session

When the work is finished, click the status pane and press `x`. It runs the whole
wrap-up in order:

1. The first press types `teardown.command` (`/done` by default) into the `claude`
   pane and submits it. Answer whatever it asks exactly as you would have by hand.
   The status pane shows `⏻ wrapping up…`.

   You can also just **type the wrap-up command in the `claude` pane yourself** — the
   status pane notices and arms the same watch, showing `⏻ watching your wrap-up…`.
   Nothing is re-typed, so the wrap-up runs once; the rest of the sequence is identical,
   and step 3 still needs a real key press. This is what stops a hand-typed `/done` from
   ending with the session sitting in a deleted worktree, and stops the `x` you would have
   pressed afterwards from running the whole wrap-up a second time.

   It matches the command's own name, so `/done`, `/ameriglide-core:done` and any other
   plugin-qualified spelling all count (Claude Code rewrites slash commands, so the
   transcript rarely holds the bare form). `/done-something` and `/undone` are different
   commands and are ignored. Typing it arms the watch in **every** session, worktree or
   not — what differs between the two is the evidence the ready gate demands before it
   will offer the second press (see step 2).
2. Once the wrap-up has actually reached `claude` and the turn has ended, the pane checks
   whether it's safe to offer the kill, and what "safe" means depends on the session:
   - **Working in a worktree**: the session's worktree must be gone. If the wrap-up
     bailed — uncommitted work, unpushed commits, you declined — the worktree is still
     there, so the gate never opens and the pane says `⏻ worktree still present` instead.
   - **Not in a worktree**: there's no worktree deletion to check, so the gate instead
     holds the wrap-up to its own success bar — a clean tree and nothing unpushed. A
     dirty or unpushed tree blocks with the reason named right in the chip:
     `⏻ blocked (dirty tree)`, `⏻ blocked (unpushed)`, `⏻ blocked (no upstream)`.

   Either way, once the gate opens the pane shows `⏻ press x to tear down`. `esc`
   dismisses a blocked or ready teardown the same as any other in-progress one (see
   below). A ready gate is also re-checked against anything typed afterwards: if you
   keep working past the point it opened, the next prompt that isn't the wrap-up command
   itself drops the teardown back to idle instead of trusting evidence that may no longer
   be true — the pane says `⏻ session resumed`.
3. The second press — `x` at the `⏻ press x to tear down` chip — sends `/exit`, shows
   `⏻ exiting claude…` while it waits for `claude` to actually be gone, and then kills
   the tmux session.

Whatever the status pane types — the wrap-up command in step 1, `/exit` in step 3 — it
clears the `claude` prompt first (a `ctrl+u`, which is a no-op on an empty line). A
keypress that lands a beat before focus reaches the status pane goes into the `claude`
input instead, and without the clear it would have been submitted as `x/exit` — a prompt
to the model, not a command. The same goes for a half-typed draft left in the prompt.

The worktree the gate watches is the one **the session's working directory is in** — the
cwd from its transcript. `claudemux -w` (or `launch.auto_worktree`, or `worktree: true`
in `.claudemux.yml`) only marks the session as wanting one; it's the model, prompted by
`claudemux-head hook worktree`, that actually calls `EnterWorktree` and moves the
session's cwd there, typically during its first response. The gate reads that cwd
regardless of when the move happened, so it holds just as well for a worktree entered
mid-session as it would have for one that existed at launch. That is not where the
status pane itself was started, so the check holds for the common case of a
session that ends up working in a worktree.

It follows the cwd, though, not the work. A session whose cwd stays in the main checkout
while it drives a worktree by explicit path (`git -C <worktree> …`) gets **no** worktree
verification — the gate falls back to the non-worktree bar (clean tree, nothing
unpushed) against the main checkout, even though the status line may show a worktree
chip for it. The chip tracks where the commands are going; the gate tracks where the
session is sitting.

`esc` cancels a teardown in progress, and every chip it can still cancel ends in
`· esc cancels` to say so — including the one a typed `/done` arms on its own,
which you never pressed a key to start. **It does not undo anything** — by then the
wrap-up command has already run; cancelling only stops the status pane from driving
the rest.

Nothing here is silent. Every abort names its reason on the status line —
`⏻ wrap-up didn't submit` (the command never reached `claude`),
`⏻ claude didn't exit` (it was still running after 15 seconds, so the session was
left alive), `⏻ no claude pane`, `⏻ session rotated` (the pane re-bound to a different
session mid-teardown, so what was armed no longer applies), `⏻ session resumed` (new
work landed after the ready gate opened, so it was withdrawn rather than trusted).

Outside tmux `x` does nothing at all: there is no pane to type into and no session to
kill.

**Tearing down without a wrap-up.** Press `X` (capital) twice. The first press arms —
`⏻ kill session? press X` — and the second sends `/exit`, waits for `claude` to be
gone, and kills the tmux session. Nothing is typed into the `claude` pane, no wrap-up
runs, and no gate has to open.

This is the escape hatch for when the gated ladder can't get its evidence. The `x`
ladder only offers the kill once it can *prove* the wrap-up succeeded, and that proof
is destroyed by things that have nothing to do with whether the work is finished: a
transcript rotation mid-wrap-up withdraws the watch, a `/done` that tidies up but
leaves the branch unpushed never opens the gate, and a session with no worktree and no
upstream can't open it at all. Re-running a wrap-up that has already run, to coax a
chip out of the status pane, is the wrong fix — `X` says "I've decided this session is
finished" and needs nothing but the two presses.

The two ladders never cross. `X` does nothing while an `x` teardown is in flight, and
`x` does nothing while `X` is armed, so the key that skips wrap-ups can never commit
one that's still running. `esc` cancels either, and an `X` arm is withdrawn the moment
any new prompt lands in the session — including the wrap-up command itself, which is
exactly when a one-keystroke kill should stop being armed. Outside tmux `X` does
nothing, same as `x`.

## tmux notes

**claudemux needs no `~/.tmux.conf`.** It sets everything it depends on per session at
launch — the status-bar style, the split layout, and a `window-resized` hook that
re-pins the `claudemux-head` pane to exactly `head.rows` rows on every resize (including
on attach). That hook exists specifically to cope with tmux's default `window-size latest`
behavior, which otherwise redistributes pane heights when a client attaches and would
shrink the head pane, clipping its bottom rows. So the tool works out of the
box regardless of your tmux configuration; it doesn't read, require, or recommend any
particular settings.

The one hard requirement is that `tmux` is installed and on `PATH` (Homebrew installs it
for you; see [Dependencies](#dependencies)).

## Billing

Summaries are **calls to the Anthropic API made with your own `ANTHROPIC_API_KEY`,
billed to your account.** Roughly one Haiku call per `summary.min_interval` (20s by
default) of *active* session — none while the session is idle.

- Set `summary.enabled: false` in `config.yml` to turn this off entirely.
- If no API key is configured at all, the feature is simply off: `claudemux-head` falls
  back to showing the raw first/last prompt instead of a generated summary. Nothing is
  billed.
- **If you already have `ANTHROPIC_API_KEY` exported in your shell for other tools,
  claudemux-head will pick it up and start billing you without any separate opt-in.** Set
  `summary.enabled: false` if you don't want that.

Summaries are the only thing claudemux spends. The `claude` process behind the per-model
weekly meters sends no message and runs no inference — no tokens, nothing billed, and
none of the limit it reports consumed — though it does cost ~2.2s and one firing of your
`SessionStart` hooks per poll. See **The statusline command and the account meters**.

## Secrets and secret managers

Two keys are recognized: `ANTHROPIC_API_KEY` and `ANTHROPIC_BASE_URL` (the latter for
users behind an Anthropic-compatible gateway). They are read from a plain `KEY=value`
env file, **separate from `config.yml`**, at the path `summary.api_key_file` names
(default `~/.config/claudemux/env`).

**Why a second file, rather than a key in `config.yml`?** Because the secret is read as a
byte *stream*, which lets it be a FIFO your secret manager mounts — so the key never
lands on disk. Secret managers serve dotenv, not YAML; an API key written as a YAML
scalar would have to be a real file in plaintext. `config.yml` therefore *names* the
secret's source instead of containing it.

Precedence, highest first:

1. The **process environment** — always wins. This is what makes `op run` work with no
   file at all.
2. `CLAUDEMUX_ENV`, if set — overrides the configured path *outright*; nothing else is
   consulted.
3. `summary.api_key_file` from `config.yml` (default `~/.config/claudemux/env`).

Three ways to provide the key:

**1. Plain file** — the baseline:

```bash
mkdir -p ~/.config/claudemux
cat > ~/.config/claudemux/env <<'EOF'
ANTHROPIC_API_KEY=sk-ant-...
EOF
chmod 0600 ~/.config/claudemux/env
```

One `KEY=value` per line, `#` comments allowed, no quoting.

**2. `op run`** — no file at all, since the process environment beats the file:

```bash
op run -- claudemux-head
```

**3. Mounted FIFO** (e.g. a 1Password Environment) — mount the Environment so it serves
its contents as a named pipe. `claudemux-head` reads the file as a byte stream, not as a
regular file, so the key never has to land on disk in plaintext.

If your secret manager already mounts the pipe somewhere else, point at it rather than
moving the mount:

```yaml
summary:
  api_key_file: ~/.config/some-other-place/env
```

Two behaviors are expected with a FIFO-backed env file and are not bugs:

- **Contention is expected.** A FIFO serves one reader at a time. If several
  `claudemux-head` panes start at once, they race on the open and the losers see an empty
  pipe. `claudemux-head` retries with backoff (50ms, 150ms, 400ms) and the losers succeed
  milliseconds later.
- **A locked agent degrades, it does not hang.** Opening a FIFO with no writer on the
  other end blocks forever. `claudemux-head` times out after 2 seconds and runs *without*
  summaries rather than freezing the TUI. The retries above do **not** multiply that
  wait: a read that times out means there is no writer at all, which retrying cannot
  fix, so it stops immediately. Only an empty-but-prompt read — real contention — is
  retried. Worst case is one 2-second timeout, not four.

## License

MIT — see [LICENSE](LICENSE).
