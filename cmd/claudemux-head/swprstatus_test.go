package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

// withPRCacheDir points the shared PR cache at a temp dir for one test.
func withPRCacheDir(t *testing.T) string {
	t.Helper()
	old := snapshotDir
	dir := t.TempDir()
	snapshotDir = func() string { return dir }
	t.Cleanup(func() { snapshotDir = old })
	return dir
}

func writePRCacheEntry(t *testing.T, repo string, num int, s PRStatus) {
	t.Helper()
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prStatusCachePath(prKey(PRLink{Repo: repo, Number: num})), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The lobby reads what a head published through sharedPRStatus: same key,
// same file, no gh of its own.
func TestReadSharedPRStatusSeesHeadEntry(t *testing.T) {
	withPRCacheDir(t)
	oldFetch := fetchPRStatus
	t.Cleanup(func() { fetchPRStatus = oldFetch })
	now := time.Now()
	fetchPRStatus = func(_ context.Context, _ string, _ int, at time.Time) PRStatus {
		return PRStatus{At: at, State: "MERGED"}
	}
	sharedPRStatus(context.Background(), PRLink{Repo: "o/r", Number: 7}, now)
	fetchPRStatus = func(context.Context, string, int, time.Time) PRStatus {
		t.Fatal("a reader must never fetch")
		return PRStatus{}
	}
	got, ok := readSharedPRStatus("o/r", 7, now.Add(time.Second))
	if !ok || got.State != "MERGED" {
		t.Fatalf("read = %+v %v, want the head's MERGED entry", got, ok)
	}
}

func TestReadSharedPRStatusRejects(t *testing.T) {
	withPRCacheDir(t)
	now := time.Now()
	writePRCacheEntry(t, "o/r", 1, PRStatus{At: now, Err: true})
	writePRCacheEntry(t, "o/r", 2, PRStatus{At: now.Add(-prStatusStaleTTLs * prStatusOpenTTL), State: "OPEN"})
	writePRCacheEntry(t, "o/r", 3, PRStatus{At: now.Add(-2 * prStatusOpenTTL), State: "OPEN"})
	writePRCacheEntry(t, "o/r", 4, PRStatus{At: now.Add(-30 * time.Minute), State: "CLOSED"})
	cases := []struct {
		name string
		repo string
		num  int
		ok   bool
	}{
		{"failed fetch", "o/r", 1, false},
		{"open past three TTLs", "o/r", 2, false},
		{"open within three TTLs", "o/r", 3, true},
		{"closed within three 15m TTLs", "o/r", 4, true},
		{"no entry", "o/r", 5, false},
		{"no repo", "", 3, false},
	}
	for _, c := range cases {
		if _, ok := readSharedPRStatus(c.repo, c.num, now); ok != c.ok {
			t.Errorf("%s: ok = %v, want %v", c.name, ok, c.ok)
		}
	}
}

func TestAttachPRStatuses(t *testing.T) {
	withPRCacheDir(t)
	now := time.Now()
	writePRCacheEntry(t, "o/r", 9, PRStatus{At: now, State: "OPEN", Checks: prChecksFail})
	sess := []swSession{
		{Name: "a", PRRepo: "o/r", PRNumber: 9},
		{Name: "b", PRRepo: "o/r", PRNumber: 9},
		{Name: "c", PRRepo: "o/r", PRNumber: 10},
		{Name: "d"},
	}
	attachPRStatuses(sess, now)
	for _, i := range []int{0, 1} {
		if !sess[i].PRStatusKnown || sess[i].PRStatus.Checks != prChecksFail {
			t.Errorf("%s: status = %+v known=%v", sess[i].Name, sess[i].PRStatus, sess[i].PRStatusKnown)
		}
	}
	if sess[2].PRStatusKnown || sess[3].PRStatusKnown {
		t.Errorf("a PR with no entry, or no PR, must stay unknown: %+v", sess[2:])
	}
}

func TestSwPRCellText(t *testing.T) {
	cases := []struct {
		name  string
		s     PRStatus
		known bool
		want  string
		state string
	}{
		{"unknown", PRStatus{State: "OPEN", Checks: prChecksPass}, false, "#42", ""},
		{"open passing", PRStatus{State: "OPEN", Checks: prChecksPass}, true, "#42 ✓", "open"},
		{"open no checks", PRStatus{State: "OPEN"}, true, "#42", "open"},
		{"draft pending", PRStatus{State: "OPEN", Draft: true, Checks: prChecksPending}, true, "#42 ●", "draft"},
		{"open failing", PRStatus{State: "OPEN", Checks: prChecksFail}, true, "#42 ✗", "open"},
		{"merged hides checks", PRStatus{State: "MERGED", Checks: prChecksFail}, true, "#42", "merged"},
		{"closed", PRStatus{State: "CLOSED", Checks: prChecksPass}, true, "#42", "closed"},
	}
	for _, c := range cases {
		sess := swSession{PRRepo: "o/r", PRNumber: 42, PRStatus: c.s, PRStatusKnown: c.known}
		if got := swPRCellText(sess); got != c.want {
			t.Errorf("%s: text = %q, want %q", c.name, got, c.want)
		}
		if got := prStateWord(c.s, c.known); got != c.state {
			t.Errorf("%s: state = %q, want %q", c.name, got, c.state)
		}
		if got := ansi.Strip(swPRCell(sess, 8)); got != c.want+strings.Repeat(" ", 8-lipgloss.Width(c.want)) {
			t.Errorf("%s: cell = %q", c.name, got)
		}
	}
}

// The cell tints the number by state the way the head's chip does.
func TestSwPRCellColorsByState(t *testing.T) {
	orig := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.ANSI256)
	defer lipgloss.SetColorProfile(orig)

	merged := swSession{PRRepo: "o/r", PRNumber: 5, PRStatus: PRStatus{State: "MERGED"}, PRStatusKnown: true}
	if got := swPRCell(merged, 3); !strings.HasPrefix(got, prMergedStyle.Render("#5")) {
		t.Errorf("merged cell not purple: %q", got)
	}
	failing := swSession{PRRepo: "o/r", PRNumber: 5, PRStatus: PRStatus{State: "OPEN", Checks: prChecksFail}, PRStatusKnown: true}
	want := prOpenStyle.Render("#5") + " " + prFailStyle.Render("✗")
	if got := swPRCell(failing, 4); got != want {
		t.Errorf("failing cell = %q, want %q", got, want)
	}
}

// The glyph widens the column fleet-wide, so a row with a glyph and one
// without still line their topics up.
func TestSwViewPRColumnHoldsWithGlyph(t *testing.T) {
	m := swTestModel()
	m.snap.Sessions[0].PRRepo, m.snap.Sessions[0].PRNumber = "a/b", 12
	m.snap.Sessions[1].PRRepo, m.snap.Sessions[1].PRNumber = "a/b", 34
	m.snap.Sessions[1].PRStatus = PRStatus{State: "OPEN", Checks: prChecksPass}
	m.snap.Sessions[1].PRStatusKnown = true
	if got, want := m.rowPRW(), 1+lipgloss.Width("#34 ✓"); got != want {
		t.Fatalf("rowPRW = %d, want %d", got, want)
	}
	view := ansi.Strip(m.View())
	var colA, colB int = -1, -1
	for _, line := range strings.Split(view, "\n") {
		if w := lipgloss.Width(line); w > m.width {
			t.Errorf("line is %d cells, wider than the %d-cell pane: %q", w, m.width, line)
		}
		if i := strings.Index(line, "#12"); i >= 0 {
			colA = lipgloss.Width(line[:i])
		}
		if i := strings.Index(line, "#34 ✓"); i >= 0 {
			colB = lipgloss.Width(line[:i])
		}
	}
	if colA < 0 || colB < 0 || colA != colB {
		t.Fatalf("PR cells misaligned (%d vs %d):\n%s", colA, colB, view)
	}

	v := buildWebFleetView(m.snap, RateLimits{}, false, nil, time.Now(), webHeadline{})
	for _, s := range v.Sessions {
		switch s.Name {
		case "web":
			if s.PR != "#34" || s.PRState != "open" || s.PRChecks != "pass" {
				t.Errorf("web row = %q %q %q", s.PR, s.PRState, s.PRChecks)
			}
		case "api":
			if s.PR != "#12" || s.PRState != "" || s.PRChecks != "" {
				t.Errorf("api row (unknown status) = %q %q %q", s.PR, s.PRState, s.PRChecks)
			}
		}
	}
}
