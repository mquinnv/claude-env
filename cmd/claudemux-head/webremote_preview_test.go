package main

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestRemotePreviewServer serves the real remote page over fake sessions, for
// visual checks. It is skipped unless CLAUDEMUX_REMOTE_PREVIEW names a listen
// address:
//
//	CLAUDEMUX_REMOTE_PREVIEW=127.0.0.1:7499 go test ./cmd/claudemux-head -run TestRemotePreviewServer -timeout 0
//
// then open http://127.0.0.1:7499/remote#token=0123456789abcdef-test
func TestRemotePreviewServer(t *testing.T) {
	addr := os.Getenv("CLAUDEMUX_REMOTE_PREVIEW")
	if addr == "" {
		t.Skip("set CLAUDEMUX_REMOTE_PREVIEW=127.0.0.1:7499 to serve the preview")
	}
	var scroll []string
	for i := 1; i <= 120; i++ {
		scroll = append(scroll, fmt.Sprintf("  scrollback line %03d: building the docs index", i))
	}
	docs := strings.Join(scroll, "\n") + "\n" + idleScreen("")

	since := time.Now().Add(-3 * time.Minute)
	mk := func(name, state, pane string) swSession {
		return swSession{Name: name, State: state, Since: since, Context: 42, ClaudePane: pane,
			Model: "opus", Topic: name, Summary: "Working on " + name}
	}
	api := mk("api-refactor", "Awaiting", "%1")
	schema := mk("schema-pick", "Asking", "%2")
	docsS := mk("docs-pass", "Idle", "%3")
	build := mk("phenix-build", "Thinking", "%4")
	old := mk("old-spike", "Idle", "%5")
	old.Deferred = true
	old.DeferReason = "waiting on the schema review"
	withPR := func(s *swSession, n int, st PRStatus) {
		s.PRRepo, s.PRNumber, s.PRStatus, s.PRStatusKnown = "acme/app", n, st, true
	}
	withPR(&api, 101, PRStatus{State: "OPEN", Checks: prChecksPass})
	withPR(&schema, 102, PRStatus{State: "OPEN", Draft: true, Checks: prChecksPending})
	withPR(&build, 103, PRStatus{State: "OPEN", Checks: prChecksFail})
	withPR(&old, 99, PRStatus{State: "MERGED"})
	long := mk("crm-901-softphone-hold-call-waiting", "Idle", "%6")
	withPR(&long, 1085, PRStatus{State: "CLOSED"})

	fleet := testFleet(api, schema, docsS, build, old, long)
	_, ft, h := newTestRemote(t, fleet, &fakeSuggester{out: []remoteSuggestion{
		{Label: "Continue", Text: "Continue with the plan"},
		{Label: "Hold", Text: "No, stop and wait for me"},
	}})
	ft.screens["%1"] = remoteScreenText(readFixture(t, "dialog_permit_bash_ansi.txt"), remoteScreenLines)
	ft.screens["%2"] = remoteScreenText(readFixture(t, "dialog_ask_single_ansi.txt"), remoteScreenLines)
	ft.screens["%3"] = docs
	ft.screens["%4"] = "● Running the build...\n"
	ft.screens["%5"] = idleScreen("")
	ft.screens["%6"] = idleScreen("")

	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = "127.0.0.1:5555"
		r.Host = "localhost:7474"
		h.ServeHTTP(w, r)
	})
	t.Logf("serving http://%s/remote#token=%s", addr, testRemoteToken)
	if err := http.ListenAndServe(addr, wrapped); err != nil {
		t.Fatal(err)
	}
}
