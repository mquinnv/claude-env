package main

import (
	"strings"
	"testing"
)

// Claude draws a named session's input box with the name in its top edge
// ("──── Digital Lead Screener ─"); that edge is still a rule. Before this,
// every named session read as "no input box", so the phone remote refused to
// type ("the remote doesn't recognize this screen") and defer nudges never
// fired.
func TestIsRuleLine(t *testing.T) {
	dashes := strings.Repeat("─", 40)
	for _, c := range []struct {
		line string
		want bool
	}{
		{dashes, true},
		{"  " + dashes + "  ", true},
		{dashes + " Digital Lead Screener ─", true},
		{dashes + " Homelife Salesforce ───", true},
		{dashes + " x ─", true},
		{strings.Repeat("─", 9), false},
		{strings.Repeat("─", 9) + " name ─", false},
		{dashes + " see above", false},
		{dashes + "name ─", false},
		{dashes + " name─", false},
		{dashes + "  ─", false},
		{dashes + " a ─ b ─", false},
		{"prose ─────────────── more", false},
		{"", false},
	} {
		if got := isRuleLine(c.line); got != c.want {
			t.Errorf("isRuleLine(%q) = %v, want %v", c.line, got, c.want)
		}
	}
}

// The shapes captured from real named sessions: an empty box and a draft.
func TestPromptStateNamedSession(t *testing.T) {
	top := strings.Repeat("─", 100) + " Digital Lead Screener ─"
	bottom := strings.Repeat("─", 124)
	footer := "  -- INSERT -- ⏵⏵ auto mode on (shift+tab to cycle) · PR #34"
	empty := "⏺ done\n\n" + top + "\n❯ \n" + bottom + "\n\n" + footer + "\n"
	draft := "⏺ done\n\n" + top + "\n❯ how many rounds is this going to take?\n" + bottom + "\n\n" + footer + "\n"

	if !promptEmpty(empty, true) {
		t.Error("promptEmpty(named, empty box) = false, want true")
	}
	if e, code := remotePromptState(empty, true); !e || code != "" {
		t.Errorf("remotePromptState(named, empty box) = %v, %q; want true, \"\"", e, code)
	}
	if promptEmpty(draft, true) {
		t.Error("promptEmpty(named, draft) = true, want false")
	}
	if e, code := remotePromptState(draft, true); e || code != "draft" {
		t.Errorf("remotePromptState(named, draft) = %v, %q; want false, \"draft\"", e, code)
	}
	if got := remoteTrimPromptBox(empty); got != "⏺ done" {
		t.Errorf("remoteTrimPromptBox(named) = %q, want the box cut off", got)
	}
}
