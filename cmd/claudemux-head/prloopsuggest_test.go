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
		// A future-tense promise to mark it ready does not hide the draft.
		{"Opened draft PR #7. I'll mark it ready for review once CI passes", true},
		{"Created PR #5 as a draft", true},
		// gh's own confirmation and the bare command both count as marked ready.
		{"Opened draft PR #7\n✓ Pull request o/r#7 is marked as \"ready for review\"", false},
		{"Opened draft PR #7\n$ gh pr ready 7", false},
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
		{"please review the changes", true},
		{"request a review", true},
		{"review the plan", false},
		{"review the design doc", false},
		{"/pr-loop", false},
		{"merge it", false},
		{"preview the page", false},
		// Mentions of a review that are not a request to run one.
		{"skip the review and merge", false},
		{"don't review, just merge", false},
		{"no need to review, ship it", false},
		{"merge after review", false},
		{"address the review comments", false},
		{"reply to review feedback", false},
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
	// A fixed reply that is /pr-loop with args still counts as having it.
	if got := webApplyPRLoop([]remoteSuggestion{a, rev}, false, "Opened draft PR #7", "", []string{"/pr-loop 7"}); !reflect.DeepEqual(got, []remoteSuggestion{a, rev}) {
		t.Errorf("fixed with args: got %v", got)
	}
	// The model's own /pr-loop is kept as written only when its argument is a
	// single PR number shown on screen; otherwise it becomes the bare chip.
	own := remoteSuggestion{Label: "loop", Text: "/pr-loop 7"}
	if got := webApplyPRLoop([]remoteSuggestion{own, rev}, false, "ok", "", nil); !reflect.DeepEqual(got, []remoteSuggestion{chip}) {
		t.Errorf("own, number not on screen: got %v", got)
	}
	if got := webApplyPRLoop([]remoteSuggestion{own, rev}, false, "Opened PR #7", "", nil); !reflect.DeepEqual(got, []remoteSuggestion{own}) {
		t.Errorf("own, number on screen: got %v", got)
	}
	hashOwn := remoteSuggestion{Label: "loop", Text: "/pr-loop #7"}
	if got := webApplyPRLoop([]remoteSuggestion{hashOwn}, false, "https://github.com/o/r/pull/7", "", nil); !reflect.DeepEqual(got, []remoteSuggestion{hashOwn}) {
		t.Errorf("own #N via /pull/N: got %v", got)
	}
	forced := remoteSuggestion{Label: "loop", Text: "/pr-loop 7 --force"}
	if got := webApplyPRLoop([]remoteSuggestion{forced}, false, "Opened PR #7", "", nil); !reflect.DeepEqual(got, []remoteSuggestion{chip}) {
		t.Errorf("own with extra args: got %v", got)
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
