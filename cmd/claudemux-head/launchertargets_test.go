package main

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// The launcher is a sibling script, not Go, but this is the only test runner
// the repo has — and the bug this guards is worth a CI gate rather than a
// user noticing a pane is the wrong height.
//
// tmux resolves a bare `-t NAME` by trying a window-name PREFIX match in the
// CALLER's session before it tries session names. bin/claudemux runs as a
// child of the lobby pane whenever the lobby's `n` key creates a session, and
// the lobby's window is called "claudemux-head" — so a project directory named
// "claudemux" matched the lobby's window and every bare-target command in the
// launcher's tail configured the LOBBY instead of the new session. A target
// written "NAME:" can only be a session. See
// docs/superpowers/specs/2026-09-17-tmux-target-resolution-and-lobby-restart.md.
const launcherPath = "../../bin/claudemux"

// bareSessionTarget matches `-t "$session_name"`/`-t "${session_name}"` and
// `-t "$session"`/`-t "${session}"` without the disambiguating colon — every
// variable name this script uses to hold a SESSION name (session_name is the
// name create_session and its callees use; inject_op_env, called with a
// session name as $1, assigns it to the local `session`). The list is by
// variable name, not a blanket ban on `-t "$var"`: pane-id variables
// (claude_pane, shell_pane, head_pane, and the bare $1 in pane-only
// functions) hold tmux pane ids, which are globally unique and unambiguous
// with no colon needed, and must stay allowed.
var bareSessionTarget = regexp.MustCompile(`-t "\$\{?(session_name|session)\}?"`)

func TestLauncherSessionNameTargetsAreUnambiguous(t *testing.T) {
	src, err := os.ReadFile(launcherPath)
	if err != nil {
		t.Fatalf("read launcher: %v", err)
	}
	for i, line := range strings.Split(string(src), "\n") {
		if bareSessionTarget.MatchString(line) {
			t.Errorf("%s:%d: bare session target, append the disambiguating \":\": %s",
				launcherPath, i+1, strings.TrimSpace(line))
		}
	}
}

// attach() and apply_status_color() take a SESSION name as $1, so inside those
// two functions a `-t "$1"` is a session target and needs the colon too. Every
// other `-t "$1"` in the script is a pane id (run_in_pane, pane_cmd,
// run_shell_in_pane) and is unambiguous as written.
func TestLauncherDollarOneSessionTargets(t *testing.T) {
	src, err := os.ReadFile(launcherPath)
	if err != nil {
		t.Fatalf("read launcher: %v", err)
	}
	for _, fn := range []string{"attach", "apply_status_color"} {
		body, ok := shellFuncBody(string(src), fn)
		if !ok {
			t.Fatalf("function %s() not found in %s", fn, launcherPath)
		}
		for _, line := range strings.Split(body, "\n") {
			if !strings.Contains(line, "tmux ") {
				continue
			}
			if strings.Contains(line, `-t "$1"`) {
				t.Errorf("%s(): session target written bare, use \"$1:\": %s",
					fn, strings.TrimSpace(line))
			}
		}
	}
}

// shellFuncBody returns the text between `name() {` and the first line that is
// exactly "}" — the script writes every function that way.
func shellFuncBody(src, name string) (string, bool) {
	lines := strings.Split(src, "\n")
	start := -1
	for i, line := range lines {
		if strings.HasPrefix(line, name+"() {") {
			start = i + 1
			break
		}
	}
	if start < 0 {
		return "", false
	}
	for i := start; i < len(lines); i++ {
		if lines[i] == "}" {
			return strings.Join(lines[start:i], "\n"), true
		}
	}
	return "", false
}

// The resume id is spliced into claude's command line unquoted, so the
// launcher must reject anything outside the UUID alphabet before it does any
// work — checked before tmux or the hook are touched, which is also what
// makes it testable here.
func TestLauncherRejectsBadResumeID(t *testing.T) {
	cmd := exec.Command("bash", launcherPath, "-d", "-r", "bad id;rm", "/tmp")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("launcher accepted a bad resume id; output: %s", out)
	}
	if !strings.Contains(string(out), "invalid resume id") {
		t.Errorf("output %q does not mention the invalid resume id", out)
	}
}

func TestLauncherDeclaresRestoreOptions(t *testing.T) {
	src, err := os.ReadFile(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	if !strings.Contains(s, `getopts "ndwWr:a:N:C:"`) {
		t.Error(`getopts does not declare r:, a:, N:, C:`)
	}
	body, ok := shellFuncBody(s, "create_session")
	if !ok {
		t.Fatal("create_session not found")
	}
	for _, want := range []string{`claude_base_cmd`, `"$RESUME_ID"`, `EXACT_NAME`, `CLAUDE_DIR`} {
		if !strings.Contains(body, want) {
			t.Errorf("create_session does not use %s", want)
		}
	}
	if !strings.Contains(body, `"$RESUME_ID" "$session_name"`) {
		t.Error("create_session does not pass the tmux session name to claude_base_cmd")
	}
	if cb, ok := shellFuncBody(s, "claude_base_cmd"); !ok || !strings.Contains(cb, `--resume $2`) {
		t.Error("claude_base_cmd does not pass --resume")
	}
	rip, ok := shellFuncBody(s, "run_in_pane")
	if !ok || !strings.Contains(rip, `-c "$3"`) {
		t.Error("run_in_pane does not accept a directory as $3")
	}
}

func TestLauncherRecordsParentOnlyFromClaudePane(t *testing.T) {
	src, err := os.ReadFile(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	rp, ok := shellFuncBody(s, "record_parent")
	if !ok {
		t.Fatal("record_parent not found")
	}
	for _, want := range []string{"pane_current_command", "claude", "node", "@claudemux_parent_created"} {
		if !strings.Contains(rp, want) {
			t.Errorf("record_parent does not mention %s", want)
		}
	}
	cs, ok := shellFuncBody(s, "create_session")
	if !ok {
		t.Fatal("create_session not found")
	}
	lines := strings.Split(cs, "\n")
	found := false
	for i, l := range lines {
		if !strings.Contains(l, "record_parent") {
			continue
		}
		found = true
		if !strings.Contains(l, `[ -z "$EXACT_NAME" ]`) && (i == 0 || !strings.Contains(lines[i-1], `[ -z "$EXACT_NAME" ]`)) {
			t.Errorf("record_parent call not guarded by EXACT_NAME: %s", strings.TrimSpace(l))
		}
	}
	if !found {
		t.Error("create_session does not call record_parent")
	}
}

// A handed-off session in a subagent's leftover worktree was once named
// "agent-aa1d2408f0f27fdfd" in the lobby; its branch said what it was for.
func TestLauncherSessionBaseNameUsesBranchForAgentWorktrees(t *testing.T) {
	src, err := os.ReadFile(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	body, ok := shellFuncBody(string(src), "session_base_name")
	if !ok {
		t.Fatal("session_base_name not found")
	}
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "-b", "main")
	git("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init")
	wt := repo + "/.claude/worktrees/"
	git("worktree", "add", "-q", "-b", "feature/crm-1.2-x", wt+"agent-aa1d2408f0f27fdfd")
	git("worktree", "add", "-q", "-b", "worktree-agent-a9acdef44c950392b", wt+"agent-a9acdef44c950392b")
	git("worktree", "add", "-q", "-b", "feature/other", wt+"lead-visibility")

	for dir, want := range map[string]string{
		wt + "agent-aa1d2408f0f27fdfd": "crm-1-2-x",
		wt + "agent-a9acdef44c950392b": "agent-a9acdef44c950392b",
		wt + "lead-visibility":         "lead-visibility",
		repo + "/not-a-repo-agent":     "not-a-repo-agent",
	} {
		script := "session_base_name() {\n" + body + "\n}\nsession_base_name \"$1\""
		out, err := exec.Command("bash", "-c", script, "bash", dir).CombinedOutput()
		if err != nil {
			t.Fatalf("session_base_name %s: %v\n%s", dir, err, out)
		}
		if got := strings.TrimSpace(string(out)); got != want {
			t.Errorf("session_base_name %s = %q, want %q", dir, got, want)
		}
	}
}

func TestLauncherSyntax(t *testing.T) {
	if out, err := exec.Command("bash", "-n", launcherPath).CombinedOutput(); err != nil {
		t.Fatalf("bash -n: %v\n%s", err, out)
	}
}

// `claudemux hook ensure` once fell through to resolve_dir, where `project
// find hook` matched a directory named "hooks" and launched a stray session
// there. Every claudemux-head subcommand must be claimed by the launcher's
// reserved-word case — passed through or refused — before any resolution.
func TestLauncherReservesHeadSubcommands(t *testing.T) {
	src, err := os.ReadFile(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	arm := regexp.MustCompile(`(?m)^  ([a-z]+(?: \| [a-z]+)*)\)$`)
	claimed := map[string]bool{}
	for _, m := range arm.FindAllStringSubmatch(string(src), -1) {
		for _, w := range strings.Split(m[1], " | ") {
			claimed[w] = true
		}
	}
	for _, sub := range knownSubcommands {
		if !claimed[sub] {
			t.Errorf("claudemux-head subcommand %q is not reserved in %s", sub, launcherPath)
		}
	}

	stubDir := t.TempDir()
	stub := "#!/bin/sh\necho \"stub-head $*\"\n"
	if err := os.WriteFile(stubDir+"/claudemux-head", []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "PATH="+stubDir+":"+os.Getenv("PATH"), "TMUX=", "TMUX_PANE=")

	cmd := exec.Command("bash", launcherPath, "hook", "ensure")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "stub-head hook ensure" {
		t.Errorf("`claudemux hook ensure` = %q (err %v), want it passed to claudemux-head", out, err)
	}

	cmd = exec.Command("bash", launcherPath, "statusline")
	cmd.Env = env
	out, err = cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "internal claudemux-head subcommand") {
		t.Errorf("`claudemux statusline` = %q (err %v), want it refused", out, err)
	}
}
