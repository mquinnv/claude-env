package main

import (
	"os/exec"
	"testing"
)

// claude_base_cmd is a pure helper in the bash launcher; source just that
// function out of the script and run it.
func claudeBaseCmd(t *testing.T, bin, resume, name, color string) string {
	t.Helper()
	script := `source <(sed -n '/^claude_base_cmd()/,/^}/p' ` + launcherPath + `); claude_base_cmd "$1" "$2" "$3" "$4"`
	out, err := exec.Command("bash", "-c", script, "bash", bin, resume, name, color).Output()
	if err != nil {
		t.Fatalf("claude_base_cmd(%q,%q,%q,%q): %v", bin, resume, name, color, err)
	}
	return string(out)
}

func TestClaudeBaseCmd(t *testing.T) {
	cases := []struct{ bin, resume, name, color, want string }{
		{"/b/claude", "", "phenix", "", `/b/claude --permission-mode auto -n phenix`},
		{"/b/claude", "", "phenix-2", "blue", `/b/claude --permission-mode auto -n phenix-2 /color\ blue`},
		{"/b/claude", "abc-123", "sonar-4", "purple", `/b/claude --permission-mode auto --resume abc-123 -n sonar-4 /color\ purple`},
		{"/b/claude", "", "my proj", "", `/b/claude --permission-mode auto -n my\ proj`},
	}
	for _, c := range cases {
		if got := claudeBaseCmd(t, c.bin, c.resume, c.name, c.color); got != c.want {
			t.Errorf("claude_base_cmd(%q,%q,%q,%q) = %q, want %q", c.bin, c.resume, c.name, c.color, got, c.want)
		}
	}
}

func TestClaudeBaseCmdNameRoundTrips(t *testing.T) {
	for _, name := range []string{"my proj", "o'brien"} {
		cmd := claudeBaseCmd(t, "/b/claude", "", name, "")
		out, err := exec.Command("bash", "-c",
			`eval "set -- $1"; while [ $# -gt 0 ]; do if [ "$1" = -n ]; then printf %s "$2"; fi; shift; done`,
			"bash", cmd).Output()
		if err != nil {
			t.Fatalf("eval %q: %v", cmd, err)
		}
		if string(out) != name {
			t.Errorf("name after -n = %q, want %q", out, name)
		}
	}
}
