package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// PRLink is a pull request a session linked. Claude Code records one as a
// `pr-link` transcript record when a gh command in the session prints a PR's
// URL as its result: `gh pr create`, but also `gh pr edit` and the like, run
// against any PR. The record carries prNumber, prRepository ("owner/repo") and
// prUrl. Once written, Claude Code re-appends it with the session's other
// metadata (title, mode, ...) on later turns, so a link is sticky.
//
// A link therefore means "this session touched that PR", not "this session
// owns it": a coordinator that relabels a teammate's PR gets one too
// (2026-12-04, phenixcrm/clean#1090 shown on two sessions). Which linked PR a
// session owns is ownedPR's call, made against the PR's head branch.
type PRLink struct {
	Number int
	Repo   string
	URL    string
}

// maxLinkedPRs caps how many distinct linked PRs a reader remembers. Each
// costs a one-time head-branch lookup (see ownedPR), so the cap bounds what a
// coordinator that touches dozens of PRs can cost.
const maxLinkedPRs = 8

// addPRLinks folds a batch of events into the distinct PRs linked so far,
// oldest first. A PR linked again moves to the newest end; past maxLinkedPRs
// the oldest drop. prev is not modified.
func addPRLinks(events []Event, prev []PRLink) []PRLink {
	out := prev
	copied := false
	for _, e := range events {
		if e.PR.Number <= 0 {
			continue
		}
		if !copied {
			out = slices.Clone(prev)
			copied = true
		}
		key := prKey(e.PR)
		out = slices.DeleteFunc(out, func(p PRLink) bool { return prKey(p) == key })
		out = append(out, e.PR)
	}
	if len(out) > maxLinkedPRs {
		out = out[len(out)-maxLinkedPRs:]
	}
	return out
}

// ownedPR is the newest linked PR whose head branch is the session's current
// branch, zero when none is. heads maps a PR's key to its head branch as gh
// reported it; a PR whose head is not known yet is not owned yet. A session
// with no known branch, or on a detached HEAD, owns nothing.
//
// This keeps a coordinator on the default branch from showing a PR it only
// edited, while a session that opened a PR from its own branch keeps it, as
// does one whose branch is the head of a stacked PR (the stacked PR's base is
// another branch; its head is still the session's). A PR's head branch never
// changes, so one lookup serves for the PR's life, and switching branches
// re-decides with no new lookup.
func ownedPR(links []PRLink, heads map[string]string, branch string) PRLink {
	if branch == "" || branch == "detached" {
		return PRLink{}
	}
	for i := len(links) - 1; i >= 0; i-- {
		if h, ok := heads[prKey(links[i])]; ok && h == branch {
			return links[i]
		}
	}
	return PRLink{}
}

// unresolvedPRs are the linked PRs whose head branch is not known yet: the
// ones ownedPR cannot judge until a status fetch answers.
func unresolvedPRs(links []PRLink, heads map[string]string) []PRLink {
	var out []PRLink
	for _, l := range links {
		if _, ok := heads[prKey(l)]; !ok {
			out = append(out, l)
		}
	}
	return out
}

// infoPROption carries the session's active PR to the lobby as
// "owner/repo#N", "" when the session has linked none. The URL is not
// published: prURL derives it from the repo and number, and the lobby's
// snapshot parser is tab-delimited, so the shorter the value the better.
const infoPROption = "@claudemux_pr"

// prOptionValue renders a PRLink as the @claudemux_pr value.
func prOptionValue(pr PRLink) string {
	if pr.Number <= 0 {
		return ""
	}
	return sanitizeOptionValue(fmt.Sprintf("%s#%d", pr.Repo, pr.Number))
}

// parsePROption splits an @claudemux_pr value into repo and number. ok is
// false for an empty or malformed value, which renders as no PR.
func parsePROption(v string) (repo string, num int, ok bool) {
	i := strings.LastIndexByte(v, '#')
	if i < 0 {
		return "", 0, false
	}
	n, err := strconv.Atoi(v[i+1:])
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return v[:i], n, true
}

// prURL is the GitHub URL of the PR named by repo and number, "" when the repo
// is unknown.
func prURL(repo string, num int) string {
	if repo == "" || num <= 0 {
		return ""
	}
	return fmt.Sprintf("https://github.com/%s/pull/%d", repo, num)
}
