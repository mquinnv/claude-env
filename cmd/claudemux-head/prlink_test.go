package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
)

const prLinkLine = `{"type":"pr-link","sessionId":"x","prNumber":32,"prUrl":"https://github.com/ameriglide/it-admin/pull/32","prRepository":"ameriglide/it-admin","timestamp":"2026-11-03T18:03:07.850Z"}`

func TestParseEventReadsPRLink(t *testing.T) {
	e, ok := parseEvent(prLinkLine)
	if !ok {
		t.Fatal("pr-link line did not parse")
	}
	want := PRLink{Number: 32, Repo: "ameriglide/it-admin", URL: "https://github.com/ameriglide/it-admin/pull/32"}
	if e.PR != want {
		t.Errorf("PR = %+v, want %+v", e.PR, want)
	}
	// An ordinary record carries no PR.
	if e, _ := parseEvent(`{"type":"user","message":{"role":"user","content":"hi"}}`); e.PR.Number != 0 {
		t.Errorf("user record has PR %+v", e.PR)
	}
}

func prNums(links []PRLink) []int {
	var out []int
	for _, l := range links {
		out = append(out, l.Number)
	}
	return out
}

func TestAddPRLinksDistinctNewestLastAndKeepsPrev(t *testing.T) {
	prev := []PRLink{{Number: 1, Repo: "a/b"}}
	if got := addPRLinks([]Event{{Type: "user"}}, prev); !slices.Equal(prNums(got), []int{1}) {
		t.Errorf("batch with no pr-link: got %v, want prev", prNums(got))
	}
	// Claude Code re-appends a sticky pr-link with each turn's metadata; a
	// repeat moves the PR to the newest end instead of duplicating it.
	evs := []Event{
		{PR: PRLink{Number: 5, Repo: "a/b"}}, {Type: "user"},
		{PR: PRLink{Number: 1, Repo: "a/b"}}, {PR: PRLink{Number: 5, Repo: "a/b"}},
		{PR: PRLink{Number: 5, Repo: "c/d"}},
	}
	got := addPRLinks(evs, prev)
	if !slices.Equal(prNums(got), []int{1, 5, 5}) || got[1].Repo != "a/b" || got[2].Repo != "c/d" {
		t.Errorf("got %+v, want a/b#1, a/b#5, c/d#5", got)
	}
	if !slices.Equal(prNums(prev), []int{1}) {
		t.Errorf("prev was modified: %v", prNums(prev))
	}
}

func TestAddPRLinksCapsOldestOut(t *testing.T) {
	var evs []Event
	for n := 1; n <= maxLinkedPRs+3; n++ {
		evs = append(evs, Event{PR: PRLink{Number: n, Repo: "a/b"}})
	}
	got := addPRLinks(evs, nil)
	if len(got) != maxLinkedPRs || got[0].Number != 4 || got[len(got)-1].Number != maxLinkedPRs+3 {
		t.Errorf("got %v, want the newest %d", prNums(got), maxLinkedPRs)
	}
}

// The 2026-12-04 case: a coordinator on develop in the main checkout ran
// `gh pr edit 1090 --add-label ...`, which printed the PR URL, so Claude Code
// linked #1090 to it, and the PR showed on both it and the worktree session
// whose branch is #1090's head. Only the latter owns it.
func TestOwnedPRNeedsHeadBranchMatch(t *testing.T) {
	pr1090 := PRLink{Number: 1090, Repo: "phenixcrm/clean"}
	heads := map[string]string{prKey(pr1090): "feature/crm-901-softphone-hold-call-waiting"}
	links := []PRLink{pr1090}

	if got := ownedPR(links, heads, "develop"); got.Number != 0 {
		t.Errorf("coordinator on develop owns %+v, want none", got)
	}
	if got := ownedPR(links, heads, "feature/crm-901-softphone-hold-call-waiting"); got != pr1090 {
		t.Errorf("head-branch session owns %+v, want #1090", got)
	}
	// Head not looked up yet: not owned yet.
	if got := ownedPR(links, map[string]string{}, "feature/crm-901-softphone-hold-call-waiting"); got.Number != 0 {
		t.Errorf("unresolved head: owns %+v, want none", got)
	}
	// No branch known, or detached: nothing.
	for _, b := range []string{"", "detached"} {
		if got := ownedPR(links, map[string]string{prKey(pr1090): b}, b); got.Number != 0 {
			t.Errorf("branch %q owns %+v, want none", b, got)
		}
	}
}

// A session that opened its own PR and then touched someone else's keeps its
// own: the newest OWNED link wins, not the newest link.
func TestOwnedPRSkipsNewerTouchedPRs(t *testing.T) {
	own := PRLink{Number: 7, Repo: "a/b"}
	touched := PRLink{Number: 8, Repo: "a/b"}
	heads := map[string]string{prKey(own): "feat-x", prKey(touched): "feat-y"}
	if got := ownedPR([]PRLink{own, touched}, heads, "feat-x"); got != own {
		t.Errorf("got %+v, want own #7", got)
	}
	// Moving to the other branch moves the chip with no new lookup.
	if got := ownedPR([]PRLink{own, touched}, heads, "feat-y"); got != touched {
		t.Errorf("on feat-y got %+v, want #8", got)
	}
}

// A stacked PR (base = another feature branch) whose head is the session's
// branch is the session's, and so is a second PR opened from the same branch
// later; the newer one wins.
func TestOwnedPRStackedAndReopened(t *testing.T) {
	older := PRLink{Number: 3, Repo: "a/b"}
	newer := PRLink{Number: 4, Repo: "a/b"}
	heads := map[string]string{prKey(older): "part-2", prKey(newer): "part-2"}
	if got := ownedPR([]PRLink{older, newer}, heads, "part-2"); got != newer {
		t.Errorf("got %+v, want the newer #4", got)
	}
}

func TestUnresolvedPRs(t *testing.T) {
	a, b := PRLink{Number: 1, Repo: "a/b"}, PRLink{Number: 2, Repo: "a/b"}
	got := unresolvedPRs([]PRLink{a, b}, map[string]string{prKey(a): "x"})
	if !slices.Equal(prNums(got), []int{2}) {
		t.Errorf("got %v, want [2]", prNums(got))
	}
}

func TestParseGHPRReadsHeadRef(t *testing.T) {
	s, ok := parseGHPR([]byte(`{"state":"OPEN","headRefName":"feature/x","statusCheckRollup":[]}`), time.Now())
	if !ok || s.HeadRef != "feature/x" {
		t.Errorf("parse = %+v %v, want HeadRef feature/x", s, ok)
	}
}

// The model end to end: links come from the transcript, heads from status
// messages, and both the chip and @claudemux_pr follow ownership.
func TestModelPublishesOnlyOwnedPR(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	line := strings.NewReplacer(`"prNumber":32`, `"prNumber":1090`, "ameriglide/it-admin", "phenixcrm/clean").Replace(prLinkLine)
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newEventReader(path)
	r.SeedFromEnd(5)
	m := model{reader: r, selfPane: "%1", sessionBranch: "develop"}
	key := "phenixcrm/clean#1090"

	if m.prStatusCmds() == nil {
		t.Fatal("an unresolved link must be looked up")
	}
	if got := m.currentPR(); got.Number != 0 {
		t.Fatalf("before lookup currentPR = %+v, want none", got)
	}
	m.prStatuses = m.withPRStatus(key, PRStatus{At: time.Now(), State: "OPEN", HeadRef: "feature/crm-901"})
	m.maybePublishInfo()
	if m.publishedPR != "" || m.prChipText() != "" {
		t.Errorf("coordinator on develop: published %q chip %q, want neither", m.publishedPR, m.prChipText())
	}

	m.sessionBranch = "feature/crm-901"
	m.maybePublishInfo()
	if m.publishedPR != key {
		t.Errorf("head-branch session published %q, want %q", m.publishedPR, key)
	}
	if m.prChipText() == "" {
		t.Error("head-branch session shows no chip")
	}

	// A status for a PR the session does not link is dropped.
	m.prStatuses = m.withPRStatus("x/y#1", PRStatus{HeadRef: "feature/crm-901"})
	if _, ok := m.prStatuses["x/y#1"]; ok || len(m.prStatuses) != 1 {
		t.Errorf("prStatuses = %v, want only %s", m.prStatuses, key)
	}
}

// A PR linked early in a long session must survive the seed's ring
// truncation, and a later Tail must move to a newer PR.
func TestEventReaderPRSurvivesRingAndTails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	var lines []string
	lines = append(lines, prLinkLine)
	for range 50 {
		lines = append(lines, `{"type":"user","message":{"role":"user","content":"hi"}}`)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newEventReader(path)
	r.SeedFromEnd(5)
	if got := prNums(r.PRs()); !slices.Equal(got, []int{32}) {
		t.Fatalf("after seed PRs = %v, want [32]", got)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(strings.Replace(prLinkLine, `"prNumber":32`, `"prNumber":40`, 1) + "\n")
	f.Close()
	if _, err := r.Tail(); err != nil {
		t.Fatal(err)
	}
	if got := prNums(r.PRs()); !slices.Equal(got, []int{32, 40}) {
		t.Errorf("after tail PRs = %v, want [32 40]", got)
	}
}

func TestPROptionRoundTrip(t *testing.T) {
	v := prOptionValue(PRLink{Number: 32, Repo: "ameriglide/it-admin"})
	if v != "ameriglide/it-admin#32" {
		t.Fatalf("option value = %q", v)
	}
	repo, num, ok := parsePROption(v)
	if !ok || repo != "ameriglide/it-admin" || num != 32 {
		t.Errorf("parse = %q %d %v", repo, num, ok)
	}
	if prOptionValue(PRLink{}) != "" {
		t.Error("no PR must publish empty")
	}
	for _, bad := range []string{"", "nohash", "a/b#", "a/b#x", "a/b#0"} {
		if _, _, ok := parsePROption(bad); ok {
			t.Errorf("parsePROption(%q) ok, want malformed", bad)
		}
	}
	if got := prURL("a/b", 7); got != "https://github.com/a/b/pull/7" {
		t.Errorf("prURL = %q", got)
	}
	if prURL("", 7) != "" {
		t.Error("prURL with no repo must be empty")
	}
}

func TestBuildSwSnapshotParsesPR(t *testing.T) {
	base := []string{"s", "Idle", "100", "10", "sum", "prm", "m", "", "", "", "", "", "d", "", "777", "", ""}
	withPR := strings.Join(append(slices.Clone(base), "ameriglide/it-admin#32"), "\t")
	without := slices.Clone(base)
	without[0] = "t"
	paneOut := "s\t%1\tclaudemux-head\ttopic\nt\t%2\tclaudemux-head\ttopic"
	snap := buildSwSnapshot(withPR+"\n"+strings.Join(without, "\t"), paneOut, "", "")
	if len(snap.Sessions) != 2 {
		t.Fatalf("sessions = %d, want 2", len(snap.Sessions))
	}
	for _, s := range snap.Sessions {
		switch s.Name {
		case "s":
			if s.PRRepo != "ameriglide/it-admin" || s.PRNumber != 32 || s.Created != 777 {
				t.Errorf("18-field line: %+v", s)
			}
		case "t":
			if s.PRNumber != 0 || s.Created != 777 {
				t.Errorf("17-field line: %+v", s)
			}
		}
	}
}

func TestSwViewShowsPRColumnOnlyWhenAnySessionHasOne(t *testing.T) {
	m := swTestModel()
	plain := m.View()
	if strings.Contains(plain, "#") {
		t.Fatalf("no PRs, yet the view shows one:\n%s", plain)
	}
	m.snap.Sessions[1].PRRepo, m.snap.Sessions[1].PRNumber = "a/b", 1234
	view := m.View()
	if !strings.Contains(view, "#1234") {
		t.Fatalf("view missing the PR:\n%s", view)
	}
	for _, line := range strings.Split(view, "\n") {
		if w := lipgloss.Width(line); w > m.width {
			t.Errorf("line is %d cells, wider than the %d-cell pane: %q", w, m.width, line)
		}
	}
	v := buildWebFleetView(m.snap, RateLimits{}, false, nil, time.Now(), webHeadline{})
	for _, s := range v.Sessions {
		if s.Name == "web" && (s.PR != "#1234" || s.PRURL != "https://github.com/a/b/pull/1234") {
			t.Errorf("web session PR = %q %q", s.PR, s.PRURL)
		}
	}
}
