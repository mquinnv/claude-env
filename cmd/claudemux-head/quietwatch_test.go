package main

import (
	"testing"
	"time"
)

// A background subagent's permission dialog, captured from a session the
// switchboard showed as Thinking for fifteen hours. The footer carries extra
// hints after "Esc to cancel" and a tmux border below it.
func TestPermissionDialogUpSubagentDialog(t *testing.T) {
	if !permissionDialogUp(readFixture(t, "dialog_permit_subagent.txt")) {
		t.Error("subagent permission dialog not recognised")
	}
}

func TestQuietWatchWaitsForQuiet(t *testing.T) {
	last := time.Date(2026, 12, 2, 19, 59, 8, 0, time.UTC)
	var w quietWatch
	if w.probeDue(true, last, "%1", last.Add(quietAfter-time.Second)) {
		t.Error("probed before the transcript had been quiet for quietAfter")
	}
	if !w.probeDue(true, last, "%1", last.Add(quietAfter)) {
		t.Error("not probed once the transcript was quiet for quietAfter")
	}
}

func TestQuietWatchNotWhenIdleOrNoPane(t *testing.T) {
	last := time.Date(2026, 12, 2, 19, 59, 8, 0, time.UTC)
	late := last.Add(time.Hour)
	var w quietWatch
	if w.probeDue(false, last, "%1", late) {
		t.Error("probed a session that is not busy")
	}
	if w.probeDue(true, last, "", late) {
		t.Error("probed without a pane")
	}
	if w.probeDue(true, time.Time{}, "%1", late) {
		t.Error("probed without a transcript timestamp")
	}
}

func TestQuietWatchBacksOffAndFindsDialog(t *testing.T) {
	last := time.Date(2026, 12, 2, 19, 59, 8, 0, time.UTC)
	now := last.Add(quietAfter)
	var w quietWatch
	if !w.probeDue(true, last, "%1", now) {
		t.Fatal("first probe not due")
	}
	w.probing = true
	if w.probeDue(true, last, "%1", now) {
		t.Error("second probe while one is in flight")
	}

	// Misses double the interval up to the cap.
	want := []time.Duration{quietProbeFirst, 2 * quietProbeFirst, 4 * quietProbeFirst, quietProbeMax, quietProbeMax}
	for i, d := range want {
		w.observe(last, false, true, now)
		if w.interval != d {
			t.Fatalf("miss %d: interval %v, want %v", i, w.interval, d)
		}
		if w.probeDue(true, last, "%1", now.Add(d-time.Second)) {
			t.Fatalf("miss %d: probed before the interval passed", i)
		}
		now = now.Add(d)
		if !w.probeDue(true, last, "%1", now) {
			t.Fatalf("miss %d: not probed after the interval", i)
		}
		w.probing = true
	}

	// A hit shows Awaiting and keeps probing quickly to notice the answer.
	w.observe(last, true, true, now)
	got := quietOverride(State{Kind: StateThinking, Since: last}, w)
	if got.Kind != StateAwaiting || !got.Since.Equal(now) {
		t.Errorf("override = %+v, want Awaiting since %v", got, now)
	}
	if w.interval != quietProbeWhileUp {
		t.Errorf("interval while up = %v, want %v", w.interval, quietProbeWhileUp)
	}

	// A second hit keeps the first sighting as Since.
	w.probing = true
	w.observe(last, true, true, now.Add(quietProbeWhileUp))
	if !w.upSince.Equal(now) {
		t.Errorf("upSince moved to %v on a repeat sighting", w.upSince)
	}

	// The answer: the dialog is gone and the state reads as before.
	w.probing = true
	w.observe(last, false, true, now.Add(2*quietProbeWhileUp))
	if got := quietOverride(State{Kind: StateThinking}, w); got.Kind != StateThinking {
		t.Errorf("override after the dialog left = %v, want Thinking", got.Kind)
	}
}

// A transcript that moves restarts the watch: the dialog may be gone, and a
// stale verdict for the old anchor must not apply.
func TestQuietWatchTranscriptMovesResets(t *testing.T) {
	last := time.Date(2026, 12, 2, 19, 59, 8, 0, time.UTC)
	now := last.Add(quietAfter)
	var w quietWatch
	w.probeDue(true, last, "%1", now)
	w.probing = true
	w.observe(last, true, true, now)

	moved := now.Add(time.Second)
	if w.probeDue(true, moved, "%1", moved) {
		t.Error("probed straight after the transcript moved")
	}
	if w.up {
		t.Error("dialog verdict survived the transcript moving")
	}
	w.probing = true
	w.observe(last, true, true, moved) // late answer for the old anchor
	if w.up {
		t.Error("late capture for the old anchor applied")
	}
}

func TestQuietOverrideKinds(t *testing.T) {
	w := quietWatch{up: true, upSince: time.Unix(100, 0)}
	for _, k := range []StateKind{StateTool, StateThinking, StateBackground, StateUnsure} {
		if got := quietOverride(State{Kind: k, ToolName: "Bash"}, w); got.Kind != StateAwaiting {
			t.Errorf("%v not upgraded to Awaiting", k)
		}
	}
	for _, k := range []StateKind{StateIdle, StateAsking, StateAwaiting} {
		if got := quietOverride(State{Kind: k}, w); got.Kind != k {
			t.Errorf("%v changed to %v", k, got.Kind)
		}
	}
	if got := quietOverride(State{Kind: StateTool, ToolName: "Bash"}, w); got.ToolName != "Bash" {
		t.Errorf("tool name dropped: %+v", got)
	}
}

func TestLastEventTime(t *testing.T) {
	events := []Event{
		{Timestamp: "2026-12-02T19:58:51Z"},
		{Timestamp: "2026-12-02T19:59:08Z"},
		{Timestamp: ""},
	}
	want := time.Date(2026, 12, 2, 19, 59, 8, 0, time.UTC)
	if got := lastEventTime(events); !got.Equal(want) {
		t.Errorf("lastEventTime = %v, want %v", got, want)
	}
	if got := lastEventTime(nil); !got.IsZero() {
		t.Errorf("lastEventTime(nil) = %v, want zero", got)
	}
}
