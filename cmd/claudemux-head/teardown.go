package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
)

// worktreeListed reports whether `git worktree list --porcelain` output names
// path as a worktree of the repo. Each stanza opens with a "worktree <abs
// path>" line; every other line is ignored.
//
// Paths are compared after filepath.Clean so a trailing slash cannot cause a
// false negative. Callers pass a symlink-resolved path: git prints resolved
// paths, and on macOS a /var/... work dir is really /private/var/..., which
// would otherwise never match.
func worktreeListed(porcelain, path string) bool {
	if path == "" {
		return false
	}
	want := filepath.Clean(path)
	for _, line := range strings.Split(porcelain, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "worktree ")
		if !ok {
			continue
		}
		if filepath.Clean(strings.TrimSpace(rest)) == want {
			return true
		}
	}
	return false
}

// mainCheckoutFromCommonDir turns `git rev-parse --git-common-dir` output into
// the main checkout's path: the common dir is <main>/.git, so its parent is the
// checkout. Empty output yields empty, never ".".
func mainCheckoutFromCommonDir(out string) string {
	common := strings.TrimSpace(out)
	if common == "" {
		return ""
	}
	return filepath.Dir(common)
}

// mainCheckoutFor resolves the main checkout of the repo containing dir, or ""
// when dir is not in a repo, git is missing, or git is too old for
// --path-format (added in 2.31; without it the output could be relative and
// unusable once dir is deleted).
//
// Called once at startup, on the head's launch directory, while it still
// exists: by the time a teardown needs it, the wrap-up command may have deleted
// the working directory out from under the process, leaving nowhere to run git
// from. (Arm time asks the same question of the session's cwd through
// repoOwnerOf, which needs to know WHY there was no answer.) That startup call
// is also why
// this needs a deadline like every other subprocess in this feature, not
// fewer: a hung git here (a network filesystem, a stalled credential helper)
// would block newModel and the head would never render at all. "" is already
// the safe answer on any failure, so bounding the wait only fixes the hang.
func mainCheckoutFor(dir string) string {
	if dir == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	out, err := gitCmd(ctx, dir, "rev-parse",
		"--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return ""
	}
	return mainCheckoutFromCommonDir(string(out))
}

// repoPlacement is what could be learned about which repository a directory
// belongs to. The three ways of having no owner are kept apart because the
// teardown target treats them differently — see cwdLeftLaunchRepo.
type repoPlacement int

const (
	// repoUnknown: git could not answer (missing, timed out, any other
	// failure). Nothing may be concluded from it.
	repoUnknown repoPlacement = iota
	// repoOwned: the directory is in a repository; owner is its main checkout.
	repoOwned
	// repoNone: the directory exists and git's discovery found no repository
	// above it (gitNoRepoMessage, and only that).
	repoNone
	// repoGone: the directory does not exist.
	repoGone
)

// gitNoRepoMessage is what git prints when discovery walked up from a
// directory and found no repository. It is matched whole. Git's other "not a
// git repository" failures mean something else — a linked worktree whose
// pointer dangles ("not a git repository: <path>"), discovery cut short at a
// filesystem boundary ("... up to mount point"), a bad inherited GIT_DIR — and
// in each of those the directory may well hold a checkout with work in it.
const gitNoRepoMessage = "not a git repository (or any of the parent directories)"

// repoOwnerOf reports the main checkout of the repository containing dir, and
// how sure that answer is. It is mainCheckoutFor for a caller that must not
// mistake "git failed" for "not a repository": anything short of one absolute
// path, or of git's own discovery failure, is repoUnknown. That includes a git
// too old for --path-format, which echoes the option back and exits 0.
//
// It runs on the Update loop, once per armed teardown, so it carries the same
// deadline as every other subprocess here. It is deliberately not cached: the
// key would be a path, and a path can be removed and recreated under another
// repository — a stale answer here moves the gate onto the wrong checkout,
// which costs more than one bounded fork per arm.
func repoOwnerOf(dir string) (owner string, placement repoPlacement) {
	if dir == "" {
		return "", repoUnknown
	}
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return "", repoGone
	}
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	cmd := gitCmd(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	// The "not a repository" verdict is read off stderr, so pin the language.
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && bytes.Contains(exit.Stderr, []byte(gitNoRepoMessage)) {
			return "", repoNone
		}
		return "", repoUnknown
	}
	common := strings.TrimSpace(string(out))
	if strings.ContainsAny(common, "\r\n") || !filepath.IsAbs(common) {
		return "", repoUnknown
	}
	return filepath.Dir(common), repoOwned
}

// worktreeIsGone reports whether the session's worktree has been torn down.
//
// Two ways to be gone, because a wrap-up may do either: the directory is
// deleted (the common case — `git worktree remove`), or the directory survives
// but git no longer registers it. Anything unclear — no main checkout captured,
// git unavailable, a stat error that isn't "not exist" — reports NOT gone. The
// gate this feeds guards a kill-session, so uncertainty must hold it shut.
func worktreeIsGone(ctx context.Context, workDir, mainCheckout string) bool {
	if workDir == "" {
		return false
	}
	if _, err := os.Stat(workDir); os.IsNotExist(err) {
		return true
	}
	if mainCheckout == "" {
		return false
	}
	out, err := gitCmd(ctx, mainCheckout,
		"worktree", "list", "--porcelain").Output()
	if err != nil {
		return false
	}
	return !worktreeListed(string(out), workDir)
}

// gitCleanReason reports why dir's checkout is not provably wrapped up: a
// dirty tree, commits the upstream has not seen, or no upstream at all. ""
// means clean-and-pushed — the same bar `/done` itself holds work to. Every
// failure mode (git missing, timeout, not a repo) returns a blocking reason
// rather than "": this feeds a gate that kills a session, and a probe that
// cannot tell must never open it.
func gitCleanReason(ctx context.Context, dir string) string {
	if dir == "" {
		// `git -C ""` is a no-op, not an error: git silently runs against the
		// head process's OWN cwd instead of the session's, so an empty dir
		// must be refused here rather than falling through to a probe of the
		// wrong repository.
		return "probe failed"
	}
	status, err := gitCmd(ctx, dir, "status", "--porcelain").Output()
	if err != nil {
		return "probe failed"
	}
	if len(bytes.TrimSpace(status)) > 0 {
		return "dirty tree"
	}
	ahead, err := gitCmd(ctx, dir, "rev-list", "--count", "@{upstream}..HEAD").Output()
	if err != nil {
		// rev-list fails when no upstream is configured — indistinguishable
		// here from other failures, and both must block, so one reason
		// suffices for the common case and stays honest for the rest.
		return "no upstream"
	}
	if n := strings.TrimSpace(string(ahead)); n != "0" {
		return "unpushed"
	}
	return ""
}

// teardownPhase is where a session teardown has got to. It advances on the `x`
// and `X` keys and on poll ticks; every phase but teardownIdle is visible in
// the status line, because a key that arms a kill-session must never be armed
// silently.
type teardownPhase int

const (
	teardownIdle teardownPhase = iota
	// teardownSent: the wrap-up command has been typed into the claude pane
	// (or skipped, when teardown.command is empty) and the ready gate is
	// being polled.
	teardownSent
	// teardownReady: the gate is open. The next `x` exits claude and kills
	// the session.
	teardownReady
	// teardownExiting: /exit has been sent; waiting for claude to actually be
	// gone before killing the session.
	teardownExiting
	// teardownDirect: `X` armed a teardown that skips the wrap-up entirely —
	// nothing typed into the claude pane, no ready gate to earn. The next `X`
	// exits claude and kills the session.
	//
	// It exists because the gated ladder's evidence is not always obtainable.
	// That ladder only offers the kill once it can prove the wrap-up
	// succeeded (the worktree is gone, or the tree is clean and pushed), and
	// several things legitimately destroy the proof: a transcript rotation
	// mid-wrap-up aborts the watch, a `/done` that finishes its work but
	// leaves the branch unpushed never opens the gate, and a session with no
	// worktree and no upstream cannot open it at all. The user is then left
	// re-running a wrap-up that has already run to coax a chip out of the
	// head. This ladder answers the different question — "I have decided this
	// session is finished, end it" — and so needs no evidence beyond two
	// deliberate presses of a key nothing else uses.
	teardownDirect
)

// teardownNoteTTL is how long an abort reason stays on the status line. Long
// enough to read after glancing away, short enough that it doesn't look like
// persistent state.
const teardownNoteTTL = 5 * time.Second

// teardownSubmitTimeout bounds the wait for evidence that the wrap-up command
// actually reached claude. Injecting keystrokes into someone else's TUI is
// best-effort, so it is checked rather than assumed: a command left typed but
// unsubmitted aborts loudly instead of hanging in "wrapping up…" forever.
const teardownSubmitTimeout = 10 * time.Second

// teardownExitTimeout bounds the wait for claude to exit. On expiry the
// session is left ALIVE — letting claude finish on its own terms is the entire
// reason the kill comes last.
const teardownExitTimeout = 15 * time.Second

// teardownBlockedProbeInterval is how often the ready gate is re-sampled once
// a BLOCKED reading has been seen (turn over, worktree still standing).
//
// Before that, the gate is probed on every one-second tick, because the whole
// point is to offer the second press promptly. But a blocked teardown is a
// resting state that a user may leave on screen indefinitely — a `/done` that
// bailed on unpushed work sits there until they cancel or fix it. At 1 Hz that
// is a `git worktree list` fork every second, ~30k processes overnight, to
// re-answer a question whose answer only changes when the human does something.
// Five seconds is still well inside human reaction time for the moment the
// worktree finally disappears.
//
// A rate limit rather than the 10s cache in worktree.go: that cache memoizes a
// repo's linked-worktree SET keyed by an arbitrary cwd and drops the main
// worktree from its results, so it answers a different question than
// worktreeIsGone's "is this exact path still registered" — and its TTL would
// also blunt the responsive pre-blocked path, which is the one that matters.
const teardownBlockedProbeInterval = 5 * time.Second

// teardownTurnEnded reports whether claude has stopped working.
//
// StateAwaiting counts as ended on purpose: the wrap-up command asking for its
// confirmation is a legitimate resting point, and the gate's second condition
// (the worktree being gone) cannot hold until that question is answered
// anyway. StateCompacting does NOT count — the session is mid-turn and about
// to keep going.
//
// Note that classifyState no longer emits StateAwaiting at all: the 15s
// unresolved-tool_use heuristic that produced it was removed as too
// false-positive-prone (see state.go, "Just report Tool"). The mapping is kept
// because it is the right answer if the classification ever returns, but today
// that branch is unreachable in production — only the table test drives it.
// StateAsking (the hook-driven pending-AskUserQuestion state) counts as ended
// for the same reason Awaiting does: the wrap-up's own confirmation question
// is a resting point, and the worktree-gone condition still gates the second
// press until it is answered. Without a worktree there is no such condition,
// so the gates below also refuse while teardownAwaitingAnswer holds.
func teardownTurnEnded(kind StateKind) bool {
	switch kind {
	case StateThinking, StateTool, StateCompacting:
		return false
	}
	return true
}

// teardownAwaitingAnswer reports whether claude is stopped on a question or a
// permission prompt: the turn has paused, but the wrap-up has not finished.
func teardownAwaitingAnswer(kind StateKind) bool {
	return kind == StateAsking || kind == StateAwaiting
}

// teardownGateOpen reports whether the second `x` press should be offered.
//
// For a worktree session the worktree must be gone, which is the whole signal
// that the wrap-up actually succeeded: a /done that bailed on uncommitted or
// unpushed work leaves it standing, and the gate stays shut. A session that
// was never in a worktree has no such evidence available, so it gates on the
// turn really ending: not merely resting on a question the wrap-up is still
// asking, which would otherwise publish `ready` and offer the kill over it.
func teardownGateOpen(kind StateKind, inWorktree, worktreeGone bool) bool {
	if !teardownTurnEnded(kind) {
		return false
	}
	if !inWorktree {
		return !teardownAwaitingAnswer(kind)
	}
	return worktreeGone
}

// teardownAutoGateOpen is teardownGateOpen for auto-armed teardowns. The
// difference is the non-worktree arm: a manual `x` press has the user right
// there watching, so turn-end suffices; an auto-armed teardown acts with
// nobody at the wheel and needs the wrap-up's own success bar — clean tree,
// nothing unpushed — before it may kill the session. A pending question holds
// it shut too: a clean tree says nothing about what the wrap-up is asking.
func teardownAutoGateOpen(kind StateKind, inWorktree, worktreeGone bool, cleanReason string) bool {
	if !teardownTurnEnded(kind) {
		return false
	}
	if inWorktree {
		return worktreeGone
	}
	return !teardownAwaitingAnswer(kind) && cleanReason == ""
}

// teardownCommandSegment reduces a slash command to the part that identifies
// it: everything after the last "/" or ":".
//
// Claude Code canonicalizes slash commands to their plugin-qualified form, so
// the `/done` a user types is recorded in the transcript as
// `/ameriglide-core:done`. Comparing whole strings would miss that, and
// comparing prefixes would match `/done-something`. The final segment is the
// command's own name in both spellings.
func teardownCommandSegment(s string) string {
	if i := strings.LastIndexAny(s, "/:"); i >= 0 {
		return s[i+1:]
	}
	return s
}

// teardownCommandTyped reports whether prompt reads as an invocation of
// command — the signal that a wrap-up is under way that the head did not start.
//
// It judges the text alone and cannot tell who sent it: a peer session's
// message that opens with the command's name ("/done completed for PR #126")
// matches too. Model code must go through model.typedTeardownCommand, which
// also rules those out (AG-1482).
//
// Both sides are reduced to their last segment (see teardownCommandSegment),
// so `/done`, `/ameriglide-core:done` and `/anyplugin:done` all match a
// configured `/done`, while `/done-something` and `/undone` do not: their
// segments are different command names, not different spellings of the same
// one.
//
// Only the prompt's first whitespace-delimited token is considered, because a
// slash command may carry arguments and `/done --force` is still the wrap-up.
// Both sides must begin with "/" so that prose not opening with a slash can
// never match: a
// sentence mentioning a path like `scripts/done` reduces to the same segment,
// but it is not a command and must not arm a kill-session.
func teardownCommandTyped(prompt, command string) bool {
	command = strings.TrimSpace(command)
	if !strings.HasPrefix(command, "/") {
		return false // unset, or not a slash command: nothing to recognize
	}
	want := teardownCommandSegment(command)
	if want == "" {
		return false
	}
	prompt = strings.TrimSpace(prompt)
	if !strings.HasPrefix(prompt, "/") {
		return false
	}
	if i := strings.IndexFunc(prompt, unicode.IsSpace); i >= 0 {
		prompt = prompt[:i]
	}
	return teardownCommandSegment(prompt) == want
}

// lastWrapUpSkill returns the tool_use id of the newest main-chain Skill call
// whose skill is command (compared by last segment, so "team-core:done"
// matches "/done"), or "" when there is none. A subagent's Skill call
// (sidechain) is not this session wrapping up and never counts.
//
// The id rather than a bool so the caller can see the edge: a second wrap-up
// later in the same session is a new id, while the one already seen stays the
// same value across polls.
func lastWrapUpSkill(events []Event, command string) string {
	command = strings.TrimSpace(command)
	if !strings.HasPrefix(command, "/") {
		return ""
	}
	want := teardownCommandSegment(command)
	if want == "" {
		return ""
	}
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if e.Type != "assistant" || e.IsSidechain {
			continue
		}
		for j := len(e.ToolUses) - 1; j >= 0; j-- {
			tu := e.ToolUses[j]
			if tu.Name != "Skill" || tu.ID == "" {
				continue
			}
			name, _ := tu.Input["skill"].(string)
			if name = strings.TrimSpace(name); name != "" && teardownCommandSegment(name) == want {
				return tu.ID
			}
		}
	}
	return ""
}

// teardownChip renders the status-line chip for a teardown, or "" when there
// is nothing to show.
//
// An abort note is shown only from teardownIdle: it explains why a teardown
// stopped, so a note left over from an earlier attempt must never shadow a
// live phase.
//
// auto marks a teardown the head armed itself, off a wrap-up command the user
// typed into the claude pane. It gets its own wording for the waiting phase so
// the arming is never invisible: the user did not press `x`, so without it the
// first thing they would learn about the head watching is `press x to tear
// down` appearing unbidden. The later phases read the same either way —
// `press x to tear down` and `exiting claude…` describe the action, not who
// started it, and a blocked reading means the same thing in both paths.
//
// reason is the auto/non-worktree block's cleanliness gripe ("dirty tree",
// "unpushed", ...) — empty for a worktree block, whose reason is always the
// same fixed sentence below. When set it is appended in parens so the chip
// says what's actually holding the gate shut, not just that it is shut. The
// caller (model.teardownChipText) suffixes it with the name of the directory
// the reading came from, when one is known: "dirty tree in remix".
//
// Every phase esc can still cancel says so (teardownEscHint): an auto-armed
// watch in particular appears without the user pressing anything, and one
// held shut — blocked, or waiting on a turn that never reads as ended — is a
// dead end to anyone who doesn't know the key. Exiting is past cancelling, so
// it carries no hint.
func teardownChip(p teardownPhase, blocked, auto bool, reason, note string, noteAt, now time.Time) string {
	switch p {
	case teardownSent:
		if blocked {
			if reason != "" {
				return "⏻ blocked (" + reason + ")" + teardownEscHint
			}
			return "⏻ worktree still present" + teardownEscHint
		}
		if auto {
			return "⏻ watching your wrap-up…" + teardownEscHint
		}
		return "⏻ wrapping up…" + teardownEscHint
	case teardownReady:
		return "⏻ press x to tear down" + teardownEscHint
	case teardownExiting:
		return "⏻ exiting claude…"
	case teardownDirect:
		// Names its own key: `x` here is a deliberate no-op (see
		// teardownDirectKey), so the chip has to say which press commits.
		// blocked/auto are ignored — nothing was probed, so neither can be
		// anything but stale.
		return "⏻ kill session? press X" + teardownEscHint
	}
	if note != "" && now.Sub(noteAt) < teardownNoteTTL {
		return "⏻ " + note
	}
	return ""
}

// teardownEscHint follows every teardown chip esc can still cancel.
const teardownEscHint = " · esc cancels"

// sendLiteralArgs builds the tmux call that types text into pane verbatim.
//
// -l sends the string literally: without it tmux parses the argument as key
// names, so a configured command containing "Enter" or "C-c" would be
// interpreted rather than typed.
//
// "--" ends tmux's own option parsing. text is user config (teardown.command)
// or typed by the user (the undefer note), so a value like "-p something"
// would otherwise be read as flags to send-keys rather than as characters to
// type.
//
// A trailing ";" is rewritten to "\;": tmux reads an argument ending in ";" as
// a command separator even after -l and "--", and would drop it. "\;" is its
// escape for a literal one (deferValueArgs does the same).
//
// The Enter that submits is a SEPARATE call (sendEnterArgs) with a delay
// between them — see sendPromptKeys and teardownKeyDelay for why.
func sendLiteralArgs(pane, text string) ([]string, bool) {
	if pane == "" || text == "" {
		return nil, false
	}
	if strings.HasSuffix(text, ";") {
		text = strings.TrimSuffix(text, ";") + `\;`
	}
	return []string{"send-keys", "-t", pane, "-l", "--", text}, true
}

// sendClearArgs builds the tmux call that empties pane's input line before
// anything is typed into it.
//
// The head assumes the prompt is empty when it types, and that assumption is
// not always true: the teardown flow is "click the status pane and press x",
// and a press that lands a beat before focus moves goes into the claude pane
// instead. Typing "/exit" after it produces "x/exit", which claude sends to the
// model as a prompt rather than running as a command. The same goes for any
// draft the user left half-typed before reaching for the key.
//
// C-u is what claude's input binds to "delete from cursor to line start", and
// it is a no-op on an empty prompt — so this costs nothing in the common case
// and repairs the stray-keystroke one. It is chosen over the alternatives on
// purpose: ctrl+c interrupts a running turn (a teardown may be armed mid-turn,
// see teardownArmedBusy), and a double esc opens the rewind menu when the
// input is already empty. It is sent as a key NAME, not with -l: -l would type
// the three characters "C-u".
func sendClearArgs(pane string) ([]string, bool) {
	if pane == "" {
		return nil, false
	}
	return []string{"send-keys", "-t", pane, "C-u"}, true
}

// sendEnterArgs builds the tmux call that submits whatever is in pane's input.
func sendEnterArgs(pane string) ([]string, bool) {
	if pane == "" {
		return nil, false
	}
	return []string{"send-keys", "-t", pane, "Enter"}, true
}

// killSessionArgs builds the tmux call that ends the session.
//
// session is a session ID ("$3"), not a name: tmux's -t resolves a name by
// exact match, then by prefix, then by fnmatch pattern, so a name could select
// a *different* session than the one looked up. An ID is unambiguous by
// construction, which is what the one irreversible call in this feature wants.
//
// An empty session is refused rather than defaulted: `kill-session` with no -t
// kills the *current* session, so a failed lookup would still destroy
// something, just not necessarily the right thing.
func killSessionArgs(session string) ([]string, bool) {
	if session == "" {
		return nil, false
	}
	return []string{"kill-session", "-t", session}, true
}

// teardownKeyDelay separates the literal text from the Enter that submits it.
// Claude Code opens a completion popup as a slash command is typed; an Enter
// arriving in the same burst can be consumed selecting the completion instead
// of submitting the line. A quarter second is imperceptible to the user and
// ample for the TUI to settle.
const teardownKeyDelay = 250 * time.Millisecond

// teardownTmuxTimeout bounds each tmux subprocess, matching the ceiling used
// everywhere else in this package. A wedged tmux server must never block the
// TUI.
const teardownTmuxTimeout = 2 * time.Second

// teardownSentMsg reports the outcome of typing the wrap-up command. note is
// empty on success and an abort reason otherwise — it is rendered verbatim in
// the status chip. pane is the pane the text was typed into, set on success:
// for the /exit send it is the pane the exit wait watches (see paneExited).
type teardownSentMsg struct{ note, pane string }

// teardownProbeMsg carries one ready-gate observation. checkedClean records
// which question this probe actually answered — worktree-goneness or git
// cleanliness — so the handler can tell a probe of one mode from the zero
// value of the other rather than inferring the mode from the model's current
// fields. Those fields can change between a probe being issued and its
// result arriving (an esc followed by a re-arm, for instance), so a stale
// probe answering the wrong question must be recognizable as such: cleanReason
// is only meaningful when checkedClean is true, and worktreeGone only when it
// is false. cleanReason itself is "" for clean, anything else the
// human-readable reason the gate must stay shut.
type teardownProbeMsg struct {
	worktreeGone bool
	cleanReason  string
	checkedClean bool
}

// claudeGoneMsg reports whether the pane /exit was typed into has exited.
type claudeGoneMsg struct{ gone bool }

// promptKeysArgs builds the tmux calls that type text into pane and submit it:
// pre runs first (the clear, then the literal text) and enter runs after
// teardownKeyDelay. ok is false when pane or text is empty, so a failed lookup
// types nothing.
//
// The input line is always cleared first (see sendClearArgs): the line must
// hold exactly the wrap-up text. An undefer's note does NOT come this way — it
// is typed only into an empty prompt, never over a draft (see undeferCmd).
func promptKeysArgs(pane, text string) (pre [][]string, enter []string, ok bool) {
	literal, ok := sendLiteralArgs(pane, text)
	if !ok {
		return nil, nil, false
	}
	enter, ok = sendEnterArgs(pane)
	if !ok {
		return nil, nil, false
	}
	c, _ := sendClearArgs(pane) // pane is non-empty, checked above
	return [][]string{c, literal}, enter, true
}

// sendPromptKeys types text into pane's claude input and submits it, blocking
// for teardownKeyDelay — call it off the Update loop. The line is cleared
// first; see promptKeysArgs.
//
// Each tmux call gets its OWN deadline, per teardownTmuxTimeout's contract. A
// single shared context would have to cover every subprocess plus the
// teardownKeyDelay sleep, leaving the Enter with whatever fraction of the 2s
// the earlier sends did not consume — so a slow-but-successful first call
// could cancel a later one and report a failure to submit that never happened.
//
// The clear goes first so the line holds exactly text and nothing that was
// already sitting in it — see sendClearArgs. No delay between it and the
// literal: both are plain keystrokes claude consumes in order, and there is no
// completion popup to outrun. The delay sits before the Enter only — see
// teardownKeyDelay.
func sendPromptKeys(pane, text string) error {
	pre, enter, ok := promptKeysArgs(pane, text)
	if !ok {
		return errors.New("no pane or text to send")
	}
	run := func(args []string) error {
		ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
		defer cancel()
		return exec.CommandContext(ctx, "tmux", args...).Run()
	}
	for _, args := range pre {
		if err := run(args); err != nil {
			return err
		}
	}
	time.Sleep(teardownKeyDelay) // see teardownKeyDelay
	return run(enter)
}

// teardownSendCmd types text into the session's claude pane and submits it.
//
// The pane is resolved here rather than cached on the model so it is always
// the pane whose transcript the head currently follows, even if the session
// rotated a moment ago.
func teardownSendCmd(selfPane, paneDir, text string) tea.Cmd {
	return func() tea.Msg {
		_, _, pane, ok := mappedTranscript(selfPane, paneDir)
		if !ok || pane == "" {
			return teardownSentMsg{note: "no claude pane"}
		}
		if err := sendPromptKeys(pane, text); err != nil {
			return teardownSentMsg{note: "wrap-up didn't submit"}
		}
		// Success here means the keystrokes were delivered, NOT that claude
		// accepted them. The model separately watches the transcript for
		// evidence of a submitted prompt and aborts on teardownSubmitTimeout.
		return teardownSentMsg{pane: pane}
	}
}

// teardownProbeCmd takes one ready-gate reading.
//
// workDir is the gate target captured when the teardown was armed
// (model.teardownWorkDir). That is normally the SESSION's working directory
// rather than the head process's own cwd — the head is normally launched in
// the main checkout even for sessions that work in a worktree — and the launch
// directory when the session's cwd is unknown or has left the launch repo (see
// captureTeardownTarget).
// checkClean selects the auto/non-worktree evidence (git cleanliness) instead
// of worktree-goneness; both run under the same deadline.
func teardownProbeCmd(workDir, mainCheckout string, checkClean bool) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
		defer cancel()
		if checkClean {
			return teardownProbeMsg{cleanReason: gitCleanReason(ctx, workDir), checkedClean: true}
		}
		return teardownProbeMsg{worktreeGone: worktreeIsGone(ctx, workDir, mainCheckout)}
	}
}

// paneExited reports whether pane has left a listPanes listing — the one
// signal that the claude /exit was typed into is gone. claude runs as the
// pane's process (the launcher execs it), so with remain-on-exit off its exit
// closes the pane.
//
// It watches that one pane rather than asking whether any claude-looking pane
// is left, because the session holds other panes that look like one: the
// launcher's ops-hud pane runs as `node`, which claudePaneCandidates counts as
// a claude, so the any-candidate question never went false and every teardown
// in a launcher session timed out with the session still standing.
//
// An empty listing is a failed observation, not an exit — a live session
// always lists at least the head's own pane — and an empty pane means there
// is nothing to watch. Both report not-exited, so the exit wait times out
// rather than falling through to an irreversible kill-session.
func paneExited(listing, pane string) bool {
	if listing == "" || pane == "" {
		return false
	}
	for _, line := range strings.Split(listing, "\n") {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == pane {
			return false
		}
	}
	return true
}

// claudeGoneCmd reports whether the claude in pane has exited. See paneExited;
// outside tmux nothing is observable, so it reports not-gone.
func claudeGoneCmd(selfPane, pane string) tea.Cmd {
	return func() tea.Msg {
		if selfPane == "" {
			return claudeGoneMsg{}
		}
		return claudeGoneMsg{gone: paneExited(listPanes(selfPane), pane)}
	}
}

// clientsOnSession parses `list-clients -F "#{client_name}\t#{session_id}"`
// output and returns the clients attached to session. Matched by session ID,
// not name, for the same reason killSessionArgs takes one: the clients being
// rescued here are exactly the ones the kill below is about to strand, so
// both calls must resolve the session identically.
func clientsOnSession(listing, session string) []string {
	var clients []string
	for _, line := range strings.Split(listing, "\n") {
		name, sess, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok || name == "" || sess != session {
			continue
		}
		clients = append(clients, name)
	}
	return clients
}

// rescueSwitches is the ordered list of switch-client attempts that move
// client off a session about to be killed; the first that succeeds wins.
//
// The lobby comes first. tmux's `-l` (the client's last session) used to,
// on the theory that the client got here from the lobby — but the conductor
// ferries a client straight from one session to the next, so `-l` is the
// session before this one. When that is the session the user just deferred
// to get here, finishing this one dropped them back into it: the conductor's
// queue never chose it, tmux did. Landing on the lobby hands the choice back
// to the conductor, which dispatches from its queue (oldest waiting, never
// deferred) or parks there.
//
// `-l` stays as the fallback for a client with no lobby running. The "="
// match on the lobby is exact-name, same as bin/claudemux uses, so a project
// session merely prefixed "switchboard…" can't be selected by accident.
func rescueSwitches(client string) [][]string {
	return [][]string{
		{"switch-client", "-c", client, "-t", "=switchboard"},
		{"switch-client", "-c", client, "-l"},
	}
}

// killSessionCmd ends the tmux session this pane lives in. It is the last
// thing the process does: the kill takes the head down with everything else,
// so there is no message to return and no state to render afterwards.
//
// Before the kill, every client attached to the dying session is switched
// away — to the switchboard lobby first, then to tmux's per-client last
// session when no lobby is running (see rescueSwitches). Without this,
// tmux's default detach-on-destroy detaches the client, which closes the
// whole terminal window when that terminal exists only to run tmux. A
// client with nowhere to go (attached directly, no lobby running) still
// detaches exactly as before — every switch failing is not an error, it is
// the old behavior.
//
// nil when there is no pane to resolve a session from, so callers can append
// it unconditionally — the same contract as renameTabCmd.
func killSessionCmd(selfPane string) tea.Cmd {
	if selfPane == "" {
		return nil
	}
	return func() tea.Msg {
		// Each tmux call gets its own deadline, per teardownTmuxTimeout's
		// contract (see teardownSendCmd): one shared 2s window across the
		// lookup, a switch per client, and the kill could starve the kill —
		// the one call this command exists to make.
		run := func(args ...string) error {
			ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
			defer cancel()
			return exec.CommandContext(ctx, "tmux", args...).Run()
		}
		outCtx, cancelOut := context.WithTimeout(context.Background(), teardownTmuxTimeout)
		out, err := exec.CommandContext(outCtx, "tmux", "display-message",
			"-p", "-t", selfPane, "#{session_id}").Output()
		cancelOut()
		if err != nil {
			return nil
		}
		session := strings.TrimSpace(string(out))
		args, ok := killSessionArgs(session)
		if !ok {
			return nil
		}

		// Rescue attached clients before the session under them disappears.
		// Best-effort throughout: a failed listing or switch must never hold
		// up the kill the user already confirmed.
		listCtx, cancelList := context.WithTimeout(context.Background(), teardownTmuxTimeout)
		listing, listErr := exec.CommandContext(listCtx, "tmux", "list-clients",
			"-F", "#{client_name}\t#{session_id}").Output()
		cancelList()
		if listErr == nil {
			for _, client := range clientsOnSession(string(listing), session) {
				for _, sw := range rescueSwitches(client) {
					if run(sw...) == nil {
						break
					}
				}
			}
		}

		_ = run(args...)
		return nil
	}
}
