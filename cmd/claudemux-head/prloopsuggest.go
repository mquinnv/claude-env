package main

import (
	"regexp"
	"strings"
)

// /pr-loop is the team's review command: it reviews the PR, fixes what the
// review finds, repeats until clean and then marks a draft ready. So the
// suggesters (the phone's webremotesuggest.go and the glasses'
// remotesuggest.go) offer it in two cases, whatever the model says. On the
// phone neither applies in a dialog or when a quick reply already is
// /pr-loop, and the draft lead (not the review conversion) is also skipped
// right after a /pr-loop run. The glasses have none of these guards (see
// applyPRLoop).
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
	// request", "PR #12 (draft)", "PR #5 as a draft", "gh pr create
	// --draft", "gh pr ready N --undo" (which turns a PR back into a draft),
	// GitHub's "isDraft": true. "Draft" alone is not enough: the remote's own
	// word for a half-typed prompt is draft too.
	draftPRRE = regexp.MustCompile(`(?i)\bdraft\s+(pr|pull\s+request)s?\b|\b(pr|pull\s+request)\b[^\n]{0,40}\(draft\)|\b(pr|pull\s+request)\b[^\n]{0,40}\bas\s+a\s+draft\b|gh\s+pr\s+(create|new)\b[^\n]*--draft\b|gh\s+pr\s+ready\b[^\n]*--undo\b|"isdraft"\s*:\s*true`)
	// draftOfferRE marks a draft mention that is not a draft PR yet: an
	// offer, plan or negation earlier on the same line ("Want me to open a
	// draft PR?", "I haven't opened a draft PR yet").
	draftOfferRE = regexp.MustCompile(`(?i)\b(want\s+me\s+to|shall\s+i|should\s+i|i\s+can|i['’]ll|i\s+will|let\s+me|haven['’]t|have\s+not|not\s+yet|going\s+to)\b`)
	// prReadyRE spots a screen that says the PR has already left draft:
	// /pr-loop's own ending ("Marked PR #42 ready for review"), gh's
	// `is marked as "ready for review"`, or `gh pr ready` (a line that also
	// has --undo is discarded by screenShowsDraftPR). Mostly completed
	// transitions: "mark it ready" (future, active) does not match; a
	// passive "once it's marked ready" would.
	prReadyRE = regexp.MustCompile(`(?i)\b(marked|is\s+now)\b[^\n]{0,40}\bready for review\b|\bnow\s+ready for review\b|gh\s+pr\s+ready\b`)
	// reviewRE matches a reply that asks for a review: an imperative at the
	// start ("review the PR", "please re-review", "run a code review",
	// "request a review") or a review slash command. A reply that merely
	// mentions a review ("skip the review and merge", "address the review
	// comments") does not match.
	reviewRE = regexp.MustCompile(`(?i)^\s*(?:(?:please|now|then)[,\s]+)?(?:(?:re-?)?review\b|(?:run|do|request|get|start)\s+(?:a\s+|another\s+)?(?:full\s+|code\s+|pr\s+)?review\b)|^\s*/(code-review|review|ultrareview|review-pr|pr-review-toolkit:review-pr)\b`)
	// prLoopArgRE is the one /pr-loop argument the phone keeps: a PR number.
	prLoopArgRE = regexp.MustCompile(`^#?([0-9]+)$`)
	// docReviewRE marks a review that is not a code or PR review (a plan or
	// doc, or logs, output or errors): those keep their text.
	docReviewRE = regexp.MustCompile(`(?i)\b(plan|spec|design|doc|docs|document|proposal|wording|copy|readme|log|logs|output|error|errors|trace|traces|result|results|screenshot)\b`)
)

// screenShowsDraftPR reports whether text shows a draft PR that has not
// since been marked ready. A draft mention on a line that ends in "?" or has
// an offer or negation before it (draftOfferRE) does not count. Only the last
// counted mention matters: a ready mark after it means the draft is gone,
// unless that mark's line has --undo.
func screenShowsDraftPR(text string) bool {
	last := -1
	for _, loc := range draftPRRE.FindAllStringIndex(text, -1) {
		start, end := lineBounds(text, loc[0])
		if strings.HasSuffix(strings.TrimSpace(text[start:end]), "?") || draftOfferRE.MatchString(text[start:loc[0]]) {
			continue
		}
		last = loc[1]
	}
	if last < 0 {
		return false
	}
	for _, loc := range prReadyRE.FindAllStringIndex(text[last:], -1) {
		start, end := lineBounds(text, last+loc[0])
		if !strings.Contains(text[start:end], "--undo") {
			return false
		}
	}
	return true
}

// lineBounds returns the start and end offsets of the line of text that
// holds offset i.
func lineBounds(text string, i int) (int, int) {
	start := strings.LastIndexByte(text[:i], '\n') + 1
	end := strings.IndexByte(text[i:], '\n')
	if end < 0 {
		return start, len(text)
	}
	return start, i + end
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

// keptPRLoop reports whether a model's "/pr-loop <args>" reply is kept as
// written: args must be a single PR number (N or #N) that the screen shows
// as "#N" or "/pull/N". Anything else, a hallucinated number included, is
// replaced by the bare chip.
func keptPRLoop(text, screen string) bool {
	args := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), prLoopReply))
	m := prLoopArgRE.FindStringSubmatch(args)
	if m == nil {
		return false
	}
	return regexp.MustCompile(`(#|/pull/)` + m[1] + `\b`).MatchString(screen)
}

// webApplyPRLoop applies the /pr-loop rule to the phone's typed replies:
// reviews become /pr-loop, and a draft PR on screen puts /pr-loop first.
// Dialog replies are keys and are returned untouched. fixed are the replies
// already on screen; when /pr-loop is one of them, items are returned
// untouched: /pr-loop is not added and reviews are not converted either.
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
			// A model's own "/pr-loop N" is kept only when N is a PR
			// number shown on screen (see keptPRLoop); otherwise it
			// becomes the bare chip. Either way it is dropped when the
			// draft chip already leads.
			if isPRLoop(it.Text) && keptPRLoop(it.Text, screen) {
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

// applyPRLoop applies the draft-PR and review rules to the glasses'
// plain-string replies (screen is the session's last message), capped at
// max. Unlike webApplyPRLoop it has no last prompt, so it does not skip
// right after a /pr-loop run, and no dialog or quick-reply guard (the
// glasses have neither). The glasses' safety filter (unsafeSuggestion) runs
// first, so a model's "/code-review" or "/pr-loop N" is dropped there, not
// converted here.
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
