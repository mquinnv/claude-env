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
		// An offer or a negation is not a draft PR on screen.
		{"Want me to open a draft PR?", false},
		{"Shall I open a draft PR for this", false},
		{"I haven't opened a draft PR yet", false},
		// gh pr ready --undo turns a PR back into a draft.
		{"Opened draft PR #7\n$ gh pr ready 7 --undo", true},
		{"Opened PR #7\n$ gh pr ready 7 --undo", true},
		// A later draft after an earlier PR was marked ready still shows.
		{"Marked PR #7 ready for review\n...\nOpened draft PR #8", true},
		// A negation right before the draft mention suppresses it.
		{"There are no draft PRs open", false},
		// A question later on the line, in another clause, does not hide
		// the draft.
		{"Opened draft PR #42 (https://github.com/o/r/pull/42), want me to run /pr-loop?", true},
		{"The PR is still a draft", true},
		{"Converted PR #9 to draft", true},
		// An offer on an earlier line does not suppress a later draft.
		{"Want me to open a draft PR?\nyes\nOpened draft PR #8", true},
		// Offer words after the mention do not suppress it.
		{"Opened draft PR #8; let me know if you want changes", true},
		{"Opened draft PR #7\nPR #7 is now ready for review", false},
		// A ready mark earlier in the mention's own clause hides the draft;
		// one in an earlier clause is about another PR.
		{"Marked draft PR #42 ready for review.", false},
		{"Marked draft PR #42 as ready for review", false},
		{"Marked PR #41 ready for review; opened draft PR #42", true},
		// A "?" after the mention in the same clause hides it, even with no
		// offer words.
		{"Open this as a draft PR for review?", false},
		{"Draft PR or ready PR?", false},
		// A negation in an earlier clause does not suppress the mention.
		{"Not merged yet, opened draft PR #42", true},
		// "Note" is not "not".
		{"Note: opened draft PR #42", true},
		// A curly apostrophe offer counts like a straight one.
		{"I’ll open a draft PR", false},
		// The --undo guard decides this one: the draft mention is the
		// "gh pr ready 7 --undo" match itself, so the ready phrase after it
		// on the same line would hide the draft without the guard.
		{"Opened draft PR #7\n$ gh pr ready 7 --undo  # is now ready for review", true},
		// A negated ready mark does not hide the draft.
		{"Created PR #42 as a draft. It is not marked ready for review.", true},
		{"Opened draft PR #42 and it is not yet marked ready for review", true},
		// A draft PR description, body or title being written is not a
		// draft PR on screen.
		{"Here's a draft PR description:", false},
		{"I wrote the draft PR body below.", false},
		{"Draft PR title: fix the thing", false},
		// An em dash or a spaced hyphen ends the clause before the question.
		{"Opened draft PR #42 — want me to run /pr-loop?", true},
		{"Opened draft PR #42 - want me to run /pr-loop?", true},
		// More offer words.
		{"Should I open a draft PR", false},
		{"I can open a draft PR", false},
		{"I'm going to open a draft PR", false},
		{"$ gh pr new --draft", true},
		{"Converted it to a draft", true},
		{"Opened draft PR #7\nPR #7 now ready for review", false},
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
		// Reviewing something that is not code or a PR.
		{"review the logs", false},
		{"review the test output", false},
		{"review the error", false},
		// Review commands and a bare re-review are.
		{"/review", true},
		{"/pr-review-toolkit:review-pr", true},
		{"then re-review", true},
		// "error handling" is code, not an error message.
		{"review the error handling", true},
		// Plurals of non-code things are not code reviews either.
		{"review the plans", false},
		{"review the specs", false},
		{"review the screenshots", false},
		// Other review request forms.
		{"now review the PR", true},
		{"get another review", true},
		{"start a full review", true},
		{"do a pr review", true},
		{"/ultrareview", true},
		{"/review-pr", true},
		// More non-code things to review.
		{"review the README", false},
		{"review the screenshot", false},
		{"review the results", false},
		{"review the stack trace", false},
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
	// The number must match a whole PR number on screen, not a prefix or a
	// suffix of one, and a leading zero is not the same argument.
	if got := webApplyPRLoop([]remoteSuggestion{own}, false, "Opened PR #70", "", nil); !reflect.DeepEqual(got, []remoteSuggestion{chip}) {
		t.Errorf("own 7, screen #70: got %v", got)
	}
	if got := webApplyPRLoop([]remoteSuggestion{own}, false, "Opened PR #17", "", nil); !reflect.DeepEqual(got, []remoteSuggestion{chip}) {
		t.Errorf("own 7, screen #17: got %v", got)
	}
	zeroOwn := remoteSuggestion{Label: "loop", Text: "/pr-loop 07"}
	if got := webApplyPRLoop([]remoteSuggestion{zeroOwn}, false, "Opened PR #7", "", nil); !reflect.DeepEqual(got, []remoteSuggestion{chip}) {
		t.Errorf("own 07, screen #7: got %v", got)
	}
	// On a draft the chip leads and the model's own /pr-loop is dropped,
	// not shown twice.
	if got := webApplyPRLoop([]remoteSuggestion{own}, false, "Opened draft PR #7", "", nil); !reflect.DeepEqual(got, []remoteSuggestion{chip}) {
		t.Errorf("own on draft: got %v", got)
	}
	// Two review replies collapse to a single chip.
	rev2 := remoteSuggestion{Label: "cr", Text: "run a code review"}
	if got := webApplyPRLoop([]remoteSuggestion{rev, a, rev2}, false, "all done", "", nil); !reflect.DeepEqual(got, []remoteSuggestion{chip, a}) {
		t.Errorf("two reviews: got %v", got)
	}
	// A key-only item outside a dialog passes through untouched.
	keyOnly := []remoteSuggestion{{Label: "yes", Key: "1"}}
	if got := webApplyPRLoop(keyOnly, false, "all done", "", nil); !reflect.DeepEqual(got, keyOnly) {
		t.Errorf("key-only item: got %v", got)
	}
}

func TestApplyPRLoopGlasses(t *testing.T) {
	got := applyPRLoop([]string{"fix it", "review the PR", "merge"}, "Opened draft PR #3", 3)
	if want := []string{prLoopReply, "fix it", "merge"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	// The draft lead counts toward the cap.
	if got := applyPRLoop([]string{"a", "b", "c"}, "Opened draft PR #3", 3); !reflect.DeepEqual(got, []string{prLoopReply, "a", "b"}) {
		t.Errorf("cap: got %v", got)
	}
	// Two review replies with no draft collapse to a single /pr-loop.
	if got := applyPRLoop([]string{"review the PR", "merge", "run a code review"}, "all done", 3); !reflect.DeepEqual(got, []string{prLoopReply, "merge"}) {
		t.Errorf("two reviews: got %v", got)
	}
	// cleanSuggestions lets a bare /pr-loop through but no other slash command.
	if got := cleanSuggestions("/pr-loop\n/code-review\n/pr-loop 3"); !reflect.DeepEqual(got, []string{prLoopReply}) {
		t.Errorf("clean: got %v", got)
	}
}
