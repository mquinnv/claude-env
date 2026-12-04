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
	r, ft, h := newTestRemote(t, fleet, &fakeSuggester{out: []remoteSuggestion{
		{Label: "Continue", Text: "Continue with the plan"},
		{Label: "Hold", Text: "No, stop and wait for me"},
	}})
	ft.screens["%1"] = remoteScreenText(readFixture(t, "dialog_permit_bash_ansi.txt"), remoteScreenLines)
	ft.screens["%2"] = remoteScreenText(readFixture(t, "dialog_ask_single_ansi.txt"), remoteScreenLines)
	ft.screens["%3"] = docs
	ft.screens["%4"] = "● Running the build...\n"
	ft.screens["%5"] = idleScreen("")
	ft.screens["%6"] = idleScreen("")
	r.transcript = previewTranscripts()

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

// previewTranscripts is the context excerpt for the preview's sessions, by
// pane: a realistic run up to a permission (api-refactor), a truncated long
// one (schema-pick), and an idle one whose last text is the focus message
// (docs-pass), which the page must not show twice.
func previewTranscripts() func(pane string) remoteTranscriptView {
	item := func(kind, text string) remoteContextItem { return remoteContextItem{Kind: kind, Text: text} }
	tool := func(name, label string) remoteContextItem {
		return remoteContextItem{Kind: "tool", Tool: name, Text: label}
	}

	api := remoteTranscriptView{Context: remoteContextView{Items: []remoteContextItem{
		item("prompt", "The handler tests are flaky on CI. Find out why, fix it, and leave a marker file so I know the spike ran."),
		item("text", "I'll start by reading the handler and its test to see where timing could leak in."),
		tool("Read", "webremote.go"),
		tool("Grep", `time\.Sleep|ticker`),
		item("text", "The test waits on a real ticker. Swapping it for the injected sleep makes it deterministic:\n\n```go\nr.sleep = ft.sleep\nr.transcript = nil\n```\n\nThat matches how `newTestRemote` builds the other fakes."),
		tool("Edit", "webremote_test.go"),
		item("text", "The tests pass locally now. Next I'll create the marker file you asked for."),
		tool("Bash", "touch spike-marker.txt"),
		item("queued", "also run the whole package with -race before you stop"),
		item("queued", "and don't push yet"),
	}}}

	var long []remoteContextItem
	for i := 1; i <= 45; i++ {
		switch i % 3 {
		case 0:
			long = append(long, item("text", fmt.Sprintf("Step %d: compared the two schemas; the second keeps the foreign keys but drops the audit columns.", i)))
		case 1:
			long = append(long, tool("Read", fmt.Sprintf("%04d_schema.sql", i)))
		default:
			long = append(long, tool("Bash", fmt.Sprintf(`psql -c '\d+ orders_v%d' --no-psqlrc --pset=pager=off --set ON_ERROR_STOP=1 | head -40`, i)))
		}
	}
	schema := remoteTranscriptView{Context: remoteContextView{Items: long, Truncated: true}}

	docsLast := "The docs index is rebuilt: 120 pages, no broken links. Want me to publish it?"
	docs := remoteTranscriptView{LastText: docsLast, Context: remoteContextView{Items: []remoteContextItem{
		item("prompt", "Rebuild the docs index and check the links."),
		tool("Bash", "make docs-index"),
		item("text", "Rebuilding now; this takes about a minute."),
		tool("Bash", "make linkcheck"),
		item("text", docsLast),
	}}}

	byPane := map[string]remoteTranscriptView{"%1": api, "%2": schema, "%3": docs}
	return func(pane string) remoteTranscriptView { return byPane[pane] }
}
