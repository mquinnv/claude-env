package main

import (
	"reflect"
	"testing"
)

func TestScreenShowsDraftPR(t *testing.T) {
	for _, tc := range []struct {
		screen string
		want   bool
	}{
		{"Opened draft PR #42: https://github.com/o/r/pull/42", true},
		{"Created a draft pull request", true},
		{"PR #42 (draft) is open", true},
		{"$ gh pr create --draft --title x", true},
		{`{"isDraft": true}`, true},
		{"Opened draft PR #42\n...\nMarked PR #42 ready for review", false},
		{"The prompt holds a draft", false},
		{"Opened PR #42", false},
	} {
		if got := screenShowsDraftPR(tc.screen); got != tc.want {
			t.Errorf("%q: got %v, want %v", tc.screen, got, tc.want)
		}
	}
}

func TestSuggestsCodeReview(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"review the PR", true},
		{"run a code review", true},
		{"/code-review", true},
		{"re-review after the fix", true},
		{"review the plan", false},
		{"review the design doc", false},
		{"/pr-loop", false},
		{"merge it", false},
		{"preview the page", false},
	} {
		if got := suggestsCodeReview(tc.text); got != tc.want {
			t.Errorf("%q: got %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestWebApplyPRLoop(t *testing.T) {
	chip := remoteSuggestion{Label: prLoopLabel, Text: prLoopReply}
	a := remoteSuggestion{Label: "a", Text: "fix the test"}
	rev := remoteSuggestion{Label: "review", Text: "review the PR"}
	b := remoteSuggestion{Label: "b", Text: "merge it"}
	c := remoteSuggestion{Label: "c", Text: "add docs"}
	d := remoteSuggestion{Label: "d", Text: "ship it"}

	// A review becomes /pr-loop in place.
	got := webApplyPRLoop([]remoteSuggestion{a, rev, b}, false, "all done", "", nil)
	if want := []remoteSuggestion{a, chip, b}; !reflect.DeepEqual(got, want) {
		t.Errorf("review: got %v, want %v", got, want)
	}
	// A draft PR puts /pr-loop first, the review folds into it, and the
	// total stays capped.
	got = webApplyPRLoop([]remoteSuggestion{a, rev, b, c, d}, false, "Opened draft PR #7", "", nil)
	if want := []remoteSuggestion{chip, a, b, c}; !reflect.DeepEqual(got, want) {
		t.Errorf("draft: got %v, want %v", got, want)
	}
	// Even with no model replies at all.
	got = webApplyPRLoop(nil, false, "Opened draft PR #7", "", nil)
	if want := []remoteSuggestion{chip}; !reflect.DeepEqual(got, want) {
		t.Errorf("draft only: got %v, want %v", got, want)
	}
	// Not right after a /pr-loop run, not in a dialog, not when fixed has it.
	if got := webApplyPRLoop([]remoteSuggestion{a}, false, "draft PR #7", "/pr-loop", nil); !reflect.DeepEqual(got, []remoteSuggestion{a}) {
		t.Errorf("after pr-loop: got %v", got)
	}
	keys := []remoteSuggestion{{Label: "yes", Key: "1"}}
	if got := webApplyPRLoop(keys, true, "draft PR #7", "", nil); !reflect.DeepEqual(got, keys) {
		t.Errorf("dialog: got %v", got)
	}
	if got := webApplyPRLoop([]remoteSuggestion{rev}, false, "draft PR", "", []string{"/pr-loop"}); !reflect.DeepEqual(got, []remoteSuggestion{rev}) {
		t.Errorf("fixed: got %v", got)
	}
	// The model's own /pr-loop with a PR number is kept as written.
	own := remoteSuggestion{Label: "loop", Text: "/pr-loop 7"}
	if got := webApplyPRLoop([]remoteSuggestion{own, rev}, false, "ok", "", nil); !reflect.DeepEqual(got, []remoteSuggestion{own}) {
		t.Errorf("own: got %v", got)
	}
}

func TestApplyPRLoopGlasses(t *testing.T) {
	got := applyPRLoop([]string{"fix it", "review the PR", "merge"}, "Opened draft PR #3", 3)
	if want := []string{prLoopReply, "fix it", "merge"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	// cleanSuggestions lets a bare /pr-loop through but no other slash command.
	if got := cleanSuggestions("/pr-loop\n/code-review\n/pr-loop 3"); !reflect.DeepEqual(got, []string{prLoopReply}) {
		t.Errorf("clean: got %v", got)
	}
}
