package main

import (
	"context"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func TestParseGHPRRollsChecksUpToWorst(t *testing.T) {
	at := time.Unix(1000, 0)
	cases := []struct {
		name, json, want string
	}{
		{"none", `{"state":"OPEN","statusCheckRollup":[]}`, prChecksNone},
		{"status context pass", `{"state":"OPEN","statusCheckRollup":[{"__typename":"StatusContext","state":"SUCCESS"}]}`, prChecksPass},
		{"skipped counts as pass", `{"state":"OPEN","statusCheckRollup":[{"status":"COMPLETED","conclusion":"SKIPPED"},{"status":"COMPLETED","conclusion":"SUCCESS"}]}`, prChecksPass},
		{"in progress is pending", `{"state":"OPEN","statusCheckRollup":[{"status":"COMPLETED","conclusion":"SUCCESS"},{"status":"IN_PROGRESS","conclusion":""}]}`, prChecksPending},
		{"failure beats pending", `{"state":"OPEN","statusCheckRollup":[{"status":"IN_PROGRESS"},{"status":"COMPLETED","conclusion":"FAILURE"}]}`, prChecksFail},
		{"status context error fails", `{"state":"OPEN","statusCheckRollup":[{"state":"ERROR"}]}`, prChecksFail},
	}
	for _, c := range cases {
		s, ok := parseGHPR([]byte(c.json), at)
		if !ok {
			t.Fatalf("%s: parse failed", c.name)
		}
		if s.Checks != c.want {
			t.Errorf("%s: checks = %q, want %q", c.name, s.Checks, c.want)
		}
	}
	if _, ok := parseGHPR([]byte(`{}`), at); ok {
		t.Error("a reply without a state must not parse as a status")
	}
}

func TestPRChipText(t *testing.T) {
	pr := PRLink{Number: 42, Repo: "o/r"}
	cases := []struct {
		name  string
		s     PRStatus
		known bool
		want  string
	}{
		{"unknown", PRStatus{}, false, "#42"},
		{"error", PRStatus{Err: true}, true, "#42"},
		{"open passing approved", PRStatus{State: "OPEN", Checks: prChecksPass, Review: "APPROVED"}, true, "#42 ✓ approved"},
		{"draft pending", PRStatus{State: "OPEN", Draft: true, Checks: prChecksPending}, true, "#42 draft ●"},
		{"failing conflict changes", PRStatus{State: "OPEN", Checks: prChecksFail, Mergeable: "CONFLICTING", Review: "CHANGES_REQUESTED"}, true, "#42 ✗ conflict changes"},
		{"merged hides checks", PRStatus{State: "MERGED", Checks: prChecksFail}, true, "#42 merged"},
		{"closed", PRStatus{State: "CLOSED"}, true, "#42 closed"},
	}
	for _, c := range cases {
		if got := ansi.Strip(prChip(pr, c.s, c.known)); got != c.want {
			t.Errorf("%s: chip = %q, want %q", c.name, got, c.want)
		}
	}
	if got := prChip(PRLink{}, PRStatus{State: "OPEN"}, true); got != "" {
		t.Errorf("no PR must render no chip, got %q", got)
	}
}

func TestSharedPRStatusReusesFreshEntry(t *testing.T) {
	oldDir, oldFetch := snapshotDir, fetchPRStatus
	dir := t.TempDir()
	snapshotDir = func() string { return dir }
	calls := 0
	reply := PRStatus{State: "OPEN", Checks: prChecksPass}
	fetchPRStatus = func(_ context.Context, _ string, _ int, at time.Time) PRStatus {
		calls++
		r := reply
		r.At = at
		return r
	}
	t.Cleanup(func() { snapshotDir, fetchPRStatus = oldDir, oldFetch })

	pr := PRLink{Number: 7, Repo: "o/r"}
	now := time.Now()
	if s := sharedPRStatus(context.Background(), pr, now); s.Checks != prChecksPass || calls != 1 {
		t.Fatalf("first call: %+v calls=%d", s, calls)
	}
	// Another head, inside the open TTL: answered from the file.
	if sharedPRStatus(context.Background(), pr, now.Add(prStatusOpenTTL/2)); calls != 1 {
		t.Fatalf("fresh entry was not reused: calls=%d", calls)
	}
	// Past the TTL: asks again.
	reply = PRStatus{State: "MERGED"}
	if s := sharedPRStatus(context.Background(), pr, now.Add(prStatusOpenTTL+time.Second)); s.State != "MERGED" || calls != 2 {
		t.Fatalf("stale entry: %+v calls=%d", s, calls)
	}
	// A merged answer is kept far longer than an open one.
	if sharedPRStatus(context.Background(), pr, now.Add(prStatusOpenTTL+5*time.Minute)); calls != 2 {
		t.Fatalf("merged entry was refetched inside its TTL: calls=%d", calls)
	}
	// A different PR never reads this one's entry.
	if sharedPRStatus(context.Background(), PRLink{Number: 8, Repo: "o/r"}, now); calls != 3 {
		t.Fatalf("PR #8 answered from #7's entry: calls=%d", calls)
	}
}

func TestPRStatusErrorBacksOff(t *testing.T) {
	if got := (PRStatus{Err: true, State: "OPEN"}).ttl(); got != prStatusErrorTTL {
		t.Errorf("error ttl = %v, want %v", got, prStatusErrorTTL)
	}
}
