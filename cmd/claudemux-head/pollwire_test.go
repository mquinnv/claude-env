package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// A successful shared read fills every tmux-sourced field of the dataMsg and
// marks each one valid.
func TestApplyHeadPollSuccess(t *testing.T) {
	pollHarness(t)
	hp := sharedPoll(context.Background(), "%1")
	if !hp.ok {
		t.Fatal("shared poll failed against the fixture")
	}
	var msg dataMsg
	applyHeadPoll(hp, &msg)
	if msg.conductMissed {
		t.Error("conductMissed set on a successful read")
	}
	if !msg.deferMarkOK || !msg.fleetOK || !msg.lineageOK {
		t.Errorf("OK flags = mark %v fleet %v lineage %v, want all true",
			msg.deferMarkOK, msg.fleetOK, msg.lineageOK)
	}
	if msg.deferMark.Raw != "1" {
		t.Errorf("deferMark.Raw = %q, want %q", msg.deferMark.Raw, "1")
	}
	if msg.sessionName != "s1" {
		t.Errorf("sessionName = %q, want s1", msg.sessionName)
	}
	if len(msg.fleet) == 0 {
		t.Error("fleet empty on a successful read")
	}
}

// A failed batched exec is a failed tmux read: nothing is marked valid, so
// Update keeps the last conduct heartbeat, defer mark, session name and
// lineage, and marks the fleet unknown (which judgeBlocker never takes as
// evidence).
func TestApplyHeadPollFailure(t *testing.T) {
	pollHarness(t)
	runSnapshotTmux = func(context.Context) (string, error) { return "", errors.New("tmux wedged") }
	hp := sharedPoll(context.Background(), "%1")
	if hp.ok {
		t.Fatal("shared poll reported ok after a failed exec")
	}
	var msg dataMsg
	applyHeadPoll(hp, &msg)
	if !msg.conductMissed {
		t.Error("conductMissed not set on a failed read")
	}
	if msg.deferMarkOK || msg.fleetOK || msg.lineageOK {
		t.Errorf("OK flags = mark %v fleet %v lineage %v, want all false",
			msg.deferMarkOK, msg.fleetOK, msg.lineageOK)
	}
}

// A missed conduct read keeps the last heartbeat instead of blanking the chip
// and disarming the space-key gate for a tick.
func TestConductKeptAcrossFailedPoll(t *testing.T) {
	now := time.Now()
	raw := fmt.Sprintf("conducting %d", now.Unix())
	var m model
	next, _ := m.Update(dataMsg{time: now, conductRaw: raw})
	m = next.(model)
	if m.conductRaw != raw {
		t.Fatalf("conductRaw = %q after a good poll, want %q", m.conductRaw, raw)
	}
	var failed dataMsg
	failed.time = now.Add(time.Second)
	applyHeadPoll(headPoll{}, &failed)
	next, _ = m.Update(failed)
	if got := next.(model).conductRaw; got != raw {
		t.Errorf("conductRaw = %q after a failed poll, want the last value %q", got, raw)
	}
}
