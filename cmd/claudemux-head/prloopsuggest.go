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
//     to another round trip. A review that mentions a plan, spec, doc,
//     logs, output or the like (docReviewRE) is left alone.
//
// On the phone neither applies in a dialog or when a quick reply already is
// /pr-loop, and the draft lead (not the review conversion) is also skipped
// right after a /pr-loop run. The glasses have none of these guards (see
// applyPRLoop).
const prLoopReply = "/pr-loop"

// prLoopLabel is the chip label for prLoopReply on the phone.
const prLoopLabel = "pr-loop"

var (
	// draftPRRE matches a draft PR on screen: "draft PR", "draft pull
	// request", "PR #12 (draft)", "PR #5 as a draft", "the PR is still a
	// draft", "converted to draft", "converted it to a draft", "gh pr create
	// --draft", "gh pr ready N --undo" (which turns a PR back into a draft),
	// GitHub's "isDraft": true. "Draft" alone is not enough: the remote's own
	// word for a half-typed prompt is draft too.
	draftPRRE = regexp.MustCompile(`(?i)\bdraft\s+(pr|pull\s+request)s?\b|\b(pr|pull\s+request)\b[^\n]{0,40}\(draft\)|\b(pr|pull\s+request)\b[^\n]{0,40}\b(as|is|still)\s+a\s+draft\b|\bconverted\b[^\n]{0,40}\bto\s+(a\s+)?draft\b|gh\s+pr\s+(create|new)\b[^\n]*--draft\b|gh\s+pr\s+ready\b[^\n]*--undo\b|"isdraft"\s*:\s*true`)
	// draftOfferRE marks a draft mention that is not a draft PR yet: an
	// offer, plan or negation earlier in the same clause ("Want me to open a
	// draft PR?", "I haven't opened a draft PR yet", "There are no draft PRs
	// open"). "no" and "not" are whole words, so "note" and "now" do not
	// count.
	draftOfferRE = regexp.MustCompile(`(?i)\b(want\s+me\s+to|shall\s+i|should\s+i|i\s+can|i['’]ll|i\s+will|let\s+me|haven['’]t|have\s+not|not|no|going\s+to)\b`)
	// clauseBreakRE splits a line into clauses for the offer and "?" checks:
	// a comma, semicolon, em dash, spaced hyphen, or a full stop that ends a
	// sentence (not the dots inside a URL or a file name).
	clauseBreakRE = regexp.MustCompile(`[,;—]|\.(\s|$)|\s-\s`)
	// prReadyRE spots a screen that says the PR has already left draft:
	// /pr-loop's own ending ("Marked PR #42 ready for review"), gh's
	// `is marked as "ready for review"`, or `gh pr ready` (a line that also
	// has --undo is discarded by screenShowsDraftPR). Mostly completed
	// transitions: "mark it ready for review" (future, active) does not
	// match; a passive "once it's marked ready for review" would.
	prReadyRE = regexp.MustCompile(`(?i)\b(marked|is\s+now)\b[^\n]{0,40}\bready for review\b|\bnow\s+ready for review\b|gh\s+pr\s+ready\b`)
	// readyNegatedRE, matched against a ready mark's clause up to its word
	// "ready", spots a negation at most three words before it ("It is not
	// marked ready", "not yet marked ready", "isn't marked as ready"): such
	// a mark does not end the draft. A negation further back ("with no tests
	// and marked it ready") does not count.
	readyNegatedRE = regexp.MustCompile(`(?i)\b(not|isn['’]t|no|never|yet)\b(\s+\S+){0,3}\s*$`)
	// readyWordRE finds the word "ready" inside a prReadyRE hit.
	readyWordRE = regexp.MustCompile(`(?i)ready`)
	// draftArtifactRE, matched right after a draft mention, spots a draft
	// PR's text being written rather than a PR: "draft PR description",
	// "draft PR body", "Draft PR title: ...".
	draftArtifactRE = regexp.MustCompile(`(?i)^\s*:?\s*(description|body|title|text|summary|message|template)s?\b`)
	// reviewRE matches a reply that asks for a review: an imperative at the
	// start ("review the PR", "please re-review", "run a code review",
	// "request a review") or a review slash command. A reply that merely
	// mentions a review ("skip the review and merge", "address the review
	// comments") does not match.
	reviewRE = regexp.MustCompile(`(?i)^\s*(?:(?:please|now|then)[,\s]+)?(?:(?:re-?)?review\b|(?:run|do|request|get|start)\s+(?:a\s+|another\s+)?(?:full\s+|code\s+|pr\s+)?review\b)|^\s*/(code-review|review|ultrareview|review-pr|pr-review-toolkit:review-pr)\b`)
	// prLoopArgRE is the one /pr-loop argument the phone keeps: a PR number.
	prLoopArgRE = regexp.MustCompile(`^#?([0-9]+)$`)
	// docReviewRE marks a review that may not be a code or PR review: it
	// matches any of these words, singular or plural (a plan or doc, logs,
	// output, errors, screenshots) anywhere in the reply, not only as the
	// thing reviewed, and such a review keeps its text. "error handling" is code, so suggestsCodeReview
	// strips it (errorHandlingRE) before this check.
	docReviewRE = regexp.MustCompile(`(?i)\b(plans?|specs?|designs?|docs?|documents?|proposals?|wording|copy|readme|logs?|outputs?|errors?|traces?|results?|screenshots?)\b`)
	// errorHandlingRE is "error handling" in a review request: a review of
	// code, not of an error message.
	errorHandlingRE = regexp.MustCompile(`(?i)\berrors?[\s-]+handling\b`)
)

// screenShowsDraftPR reports whether text shows a draft PR that has not
// since been marked ready. A draft mention does not count when its own
// clause asks about it or has an offer or negation before it: a "?" after the
// mention with no clause break (clauseBreakRE) in between, or draftOfferRE
// between the clause's start and the mention. Text in other clauses of the
// line ("Opened draft PR #42, want me to run /pr-loop?") does not matter.
// Nor does a draft PR's text being written ("Here's a draft PR description:",
// draftArtifactRE). Only the last counted mention matters: a ready mark in
// its clause (before or after it, as in "Marked draft PR #42 ready for
// review"), later on its line or on a later line means the draft is gone,
// unless that mark's line has --undo or the mark is negated
// (readyNegatedRE: "It is not marked ready for review"). A ready mark in an
// earlier clause ("Marked PR #41 ready for review; opened draft PR #42") is
// about another PR and does not count.
func screenShowsDraftPR(text string) bool {
	last := -1
	for _, loc := range draftPRRE.FindAllStringIndex(text, -1) {
		if draftMentionIsOffer(text, loc[0], loc[1]) || draftArtifactRE.MatchString(text[loc[1]:]) {
			continue
		}
		last = loc[0]
	}
	if last < 0 {
		return false
	}
	from := clauseStart(text, last)
	for _, loc := range prReadyRE.FindAllStringIndex(text[from:], -1) {
		hit := from + loc[0]
		start, end := lineBounds(text, hit)
		if strings.Contains(text[start:end], "--undo") {
			continue
		}
		ready := hit + readyWordRE.FindStringIndex(text[hit : from+loc[1]])[0]
		if readyNegatedRE.MatchString(text[clauseStart(text, ready):ready]) {
			continue
		}
		return false
	}
	return true
}

// draftMentionIsOffer reports whether the draft mention text[from:to] is a
// question, offer or negation rather than a draft PR on screen (see
// screenShowsDraftPR).
func draftMentionIsOffer(text string, from, to int) bool {
	if draftOfferRE.MatchString(text[clauseStart(text, from):from]) {
		return true
	}
	_, end := lineBounds(text, from)
	after := text[to:end]
	q := strings.IndexByte(after, '?')
	return q >= 0 && !clauseBreakRE.MatchString(after[:q])
}

// clauseStart returns the offset where the clause holding offset i begins:
// just after the last clause break (clauseBreakRE) before i on its line, or
// the line's start.
func clauseStart(text string, i int) int {
	start, _ := lineBounds(text, i)
	if breaks := clauseBreakRE.FindAllStringIndex(text[start:i], -1); len(breaks) > 0 {
		return start + breaks[len(breaks)-1][1]
	}
	return start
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
	return !docReviewRE.MatchString(errorHandlingRE.ReplaceAllString(text, ""))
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
			// becomes the bare chip. Either way it is dropped if a
			// /pr-loop is already in the list (the draft chip, or an
			// earlier converted review).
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
