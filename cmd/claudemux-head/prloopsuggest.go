package main

import (
	"regexp"
	"strings"
)

// /pr-loop is the team's review command: it reviews the PR, fixes what the
// review finds, repeats until clean and then marks a draft ready. So the
// suggesters (the phone's webremotesuggest.go and the glasses'
// remotesuggest.go) offer it in two cases, whatever the model says:
//
//   - the screen shows a draft PR: the next step for a draft is /pr-loop, so
//     it leads the replies;
//   - the model suggested a review of code or a PR: that reply becomes
//     /pr-loop, since a bare review leaves the fixing and the draft status
//     to another round trip. A review of a plan, spec or design doc is left
//     alone: there is no PR for /pr-loop to loop on.
const prLoopReply = "/pr-loop"

// prLoopLabel is the chip label for prLoopReply on the phone.
const prLoopLabel = "pr-loop"

var (
	// draftPRRE matches a draft PR on screen: "draft PR", "draft pull
	// request", "PR #12 (draft)", "gh pr create --draft", GitHub's "isDraft":
	// true. "Draft" alone is not enough: the remote's own word for a
	// half-typed prompt is draft too.
	draftPRRE = regexp.MustCompile(`(?i)\bdraft\s+(pr|pull\s+request)s?\b|\b(pr|pull\s+request)\b[^\n]{0,40}\(draft\)|gh\s+pr\s+(create|new)\b[^\n]*--draft\b|"isdraft"\s*:\s*true`)
	// prReadyRE spots a screen that says the PR has already left draft:
	// /pr-loop's own ending, or `gh pr ready`.
	prReadyRE = regexp.MustCompile(`(?i)\bmarked\b[^\n]{0,40}\bready\b|\bready for review\b|gh\s+pr\s+ready\b`)
	// reviewRE matches a reply that asks for a review.
	reviewRE = regexp.MustCompile(`(?i)\b(re-?)?review\b|^/(code-review|review|ultrareview|review-pr|pr-review-toolkit:review-pr)\b`)
	// docReviewRE marks a review that is not of code: those keep their text.
	docReviewRE = regexp.MustCompile(`(?i)\b(plan|spec|design|doc|docs|document|proposal|wording|copy|readme)\b`)
)

// screenShowsDraftPR reports whether text shows a draft PR that has not
// since been marked ready. Only the last draft mention counts: a ready mark
// after it means the draft is gone.
func screenShowsDraftPR(text string) bool {
	locs := draftPRRE.FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		return false
	}
	last := locs[len(locs)-1][1]
	return !prReadyRE.MatchString(text[last:])
}

// isPRLoop reports whether text already is /pr-loop (with or without
// arguments).
func isPRLoop(text string) bool {
	t := strings.TrimSpace(text)
	return t == prLoopReply || strings.HasPrefix(t, prLoopReply+" ")
}

// suggestsCodeReview reports whether a typed reply asks for a review that
// /pr-loop should run instead.
func suggestsCodeReview(text string) bool {
	if isPRLoop(text) || !reviewRE.MatchString(text) {
		return false
	}
	return !docReviewRE.MatchString(text)
}

// prLoopWanted reports whether /pr-loop should lead the replies: a draft PR
// is on screen, and the developer did not just run /pr-loop (its own run
// ends on the same screen, and repeating it at once is a wasted round).
func prLoopWanted(screen, lastPrompt string) bool {
	return !isPRLoop(lastPrompt) && screenShowsDraftPR(screen)
}

// webApplyPRLoop applies the /pr-loop rule to the phone's typed replies:
// reviews become /pr-loop, and a draft PR on screen puts /pr-loop first.
// Dialog replies are keys and are returned untouched. fixed are the replies
// already on screen; /pr-loop is never added when it is one of them.
func webApplyPRLoop(items []remoteSuggestion, dialog bool, screen, lastPrompt string, fixed []string) []remoteSuggestion {
	if dialog {
		return items
	}
	for _, f := range fixed {
		if isPRLoop(f) {
			return items
		}
	}
	chip := remoteSuggestion{Label: prLoopLabel, Text: prLoopReply}
	var out []remoteSuggestion
	have := false
	if prLoopWanted(screen, lastPrompt) {
		out = append(out, chip)
		have = true
	}
	for _, it := range items {
		if it.Text == "" {
			out = append(out, it)
			continue
		}
		if isPRLoop(it.Text) || suggestsCodeReview(it.Text) {
			if have {
				continue
			}
			have = true
			// A model's own /pr-loop with arguments (a PR number) is kept.
			if isPRLoop(it.Text) {
				out = append(out, it)
			} else {
				out = append(out, chip)
			}
			continue
		}
		out = append(out, it)
	}
	if len(out) > suggestMax {
		out = out[:suggestMax]
	}
	return out
}

// applyPRLoop is webApplyPRLoop for the glasses' plain-string replies,
// capped at max.
func applyPRLoop(items []string, screen string, max int) []string {
	var out []string
	have := false
	if screenShowsDraftPR(screen) {
		out = append(out, prLoopReply)
		have = true
	}
	for _, it := range items {
		if isPRLoop(it) || suggestsCodeReview(it) {
			if !have {
				out = append(out, prLoopReply)
				have = true
			}
			continue
		}
		out = append(out, it)
	}
	if len(out) > max {
		out = out[:max]
	}
	return out
}
