package main

import (
	"reflect"
	"strings"
	"testing"
)

func rcUser(text string) Event { return Event{Type: "user", UserText: text} }
func rcText(text string) Event { return Event{Type: "assistant", UserText: text} }
func rcTool(name string, in map[string]interface{}) Event {
	return Event{Type: "assistant", ToolUses: []ToolUse{{Name: name, Input: in}}}
}
func rcQ(op, text string) Event {
	return Event{Type: "queue-operation", QueueOp: op, QueueText: text}
}

func TestParseEventQueueOp(t *testing.T) {
	ev, ok := parseEvent(`{"type":"queue-operation","operation":"enqueue","content":"hi"}`)
	if !ok {
		t.Fatal("parse failed")
	}
	if ev.QueueOp != "enqueue" || ev.QueueText != "hi" {
		t.Errorf("QueueOp = %q, QueueText = %q, want enqueue / hi", ev.QueueOp, ev.QueueText)
	}
}

func TestRemoteContextBasic(t *testing.T) {
	got := remoteContext([]Event{
		rcUser("fix it"),
		rcText("Looking"),
		rcTool("Bash", map[string]interface{}{"command": "go test ./..."}),
		rcUser(""),
		rcText("Done. Merge?"),
	})
	want := remoteContextView{Items: []remoteContextItem{
		{Kind: "prompt", Text: "fix it"},
		{Kind: "text", Text: "Looking"},
		{Kind: "tool", Text: "go test ./...", Tool: "Bash"},
		{Kind: "text", Text: "Done. Merge?"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestRemoteContextStartsAtLastPrompt(t *testing.T) {
	got := remoteContext([]Event{rcUser("one"), rcText("a"), rcUser("two"), rcText("b")})
	want := []remoteContextItem{{Kind: "prompt", Text: "two"}, {Kind: "text", Text: "b"}}
	if !reflect.DeepEqual(got.Items, want) || got.Truncated {
		t.Errorf("got %+v, want items %+v", got, want)
	}
}

func TestRemoteContextSkipsHarness(t *testing.T) {
	got := remoteContext([]Event{
		rcUser("go"),
		{Type: "user", IsMeta: true, UserText: "meta notice"},
		rcUser("<task-notification>done</task-notification>"),
		{Type: "assistant", IsSidechain: true, UserText: "sub"},
		{Type: "assistant", IsSidechain: true, ToolUses: []ToolUse{{Name: "Bash"}}},
		rcText("ok"),
	})
	want := []remoteContextItem{{Kind: "prompt", Text: "go"}, {Kind: "text", Text: "ok"}}
	if !reflect.DeepEqual(got.Items, want) {
		t.Errorf("got %+v, want %+v", got.Items, want)
	}
	got = remoteContext([]Event{
		rcUser("old"),
		{Type: "user", IsMeta: true, PeerBrief: true, UserText: "peer brief"},
		rcText("hi"),
	})
	if len(got.Items) == 0 || got.Items[0] != (remoteContextItem{Kind: "prompt", Text: "peer brief"}) {
		t.Errorf("peer brief should be the prompt, got %+v", got.Items)
	}
}

func TestRemoteContextNoPromptInWindow(t *testing.T) {
	got := remoteContext([]Event{rcText("a"), rcText("b")})
	if len(got.Items) != 2 || got.Items[0].Text != "a" || !got.Truncated {
		t.Errorf("got %+v, want both texts and truncated", got)
	}
}

func TestRemoteContextCaps(t *testing.T) {
	t.Run("item count", func(t *testing.T) {
		evs := []Event{rcUser("p")}
		for i := 0; i < 50; i++ {
			evs = append(evs, rcText(strings.Repeat("x", i+1)))
		}
		got := remoteContext(evs)
		if len(got.Items) != 40 || !got.Truncated {
			t.Fatalf("len = %d truncated = %v, want 40 / true", len(got.Items), got.Truncated)
		}
		if got.Items[39].Text != evs[50].UserText {
			t.Errorf("newest not kept")
		}
		if got.Items[0].Kind != "text" {
			t.Errorf("oldest kept should be text, got %q", got.Items[0].Kind)
		}
	})
	t.Run("single long text", func(t *testing.T) {
		long := strings.Repeat("a", 1000) + strings.Repeat("b", 2000)
		got := remoteContext([]Event{rcUser("p"), rcText(long)})
		if len(got.Items) != 2 {
			t.Fatalf("items = %d", len(got.Items))
		}
		txt := got.Items[1].Text
		if len([]rune(txt)) != 2000 || strings.Contains(txt, "a") || !got.Truncated {
			t.Errorf("want last 2000 runes and truncated, got %d runes truncated=%v", len([]rune(txt)), got.Truncated)
		}
	})
	t.Run("total runes", func(t *testing.T) {
		chunk := strings.Repeat("é", 1500)
		evs := []Event{rcUser("p")}
		for i := 0; i < 5; i++ {
			evs = append(evs, rcText(chunk))
		}
		got := remoteContext(evs)
		total := 0
		for _, it := range got.Items {
			total += len([]rune(it.Text))
		}
		if total > 6000 || len(got.Items) != 4 || !got.Truncated {
			t.Errorf("total = %d items = %d truncated = %v, want <=6000 / 4 / true", total, len(got.Items), got.Truncated)
		}
	})
}

func TestRemoteToolLabel(t *testing.T) {
	in := func(k string, v interface{}) map[string]interface{} { return map[string]interface{}{k: v} }
	long := strings.Repeat("x", 300)
	tests := []struct {
		name string
		u    ToolUse
		want string
	}{
		{"bash first line", ToolUse{Name: "Bash", Input: in("command", "echo a\necho SECRET")}, "echo a"},
		{"bash long", ToolUse{Name: "Bash", Input: in("command", long)}, strings.Repeat("x", 120)},
		{"edit", ToolUse{Name: "Edit", Input: in("file_path", "/a/b/main.tf")}, "main.tf"},
		{"read", ToolUse{Name: "Read", Input: in("file_path", "/a/b/r.go")}, "r.go"},
		{"write", ToolUse{Name: "Write", Input: in("file_path", "/a/b/w.go")}, "w.go"},
		{"notebook", ToolUse{Name: "NotebookEdit", Input: in("file_path", "/a/n.ipynb")}, "n.ipynb"},
		{"grep", ToolUse{Name: "Grep", Input: in("pattern", "foo.*")}, "foo.*"},
		{"glob", ToolUse{Name: "Glob", Input: in("pattern", "**/*.go")}, "**/*.go"},
		{"agent", ToolUse{Name: "Agent", Input: in("description", "Review X")}, "Review X"},
		{"task", ToolUse{Name: "Task", Input: in("description", "Review X")}, "Review X"},
		{"webfetch", ToolUse{Name: "WebFetch", Input: in("url", "https://example.com/x?y")}, "example.com"},
		{"websearch", ToolUse{Name: "WebSearch", Input: in("query", "q")}, "q"},
		{"unknown", ToolUse{Name: "Unknown", Input: map[string]interface{}{}}, ""},
		{"bash no command", ToolUse{Name: "Bash", Input: map[string]interface{}{}}, ""},
		{"nil input", ToolUse{Name: "Bash"}, ""},
		{"non-string", ToolUse{Name: "Bash", Input: in("command", 42)}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := remoteToolLabel(tc.u); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRemoteQueued(t *testing.T) {
	eq := func(t *testing.T, got, want []string) {
		t.Helper()
		if len(got) == 0 && len(want) == 0 {
			return
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	}
	t.Run("enqueue dequeue remove", func(t *testing.T) {
		evs := []Event{rcQ("enqueue", "a"), rcQ("enqueue", "b")}
		eq(t, remoteQueued(evs), []string{"a", "b"})
		evs = append(evs, rcQ("dequeue", ""))
		eq(t, remoteQueued(evs), []string{"b"})
		evs = append(evs, rcQ("remove", "b"))
		eq(t, remoteQueued(evs), nil)
	})
	t.Run("popAll", func(t *testing.T) {
		eq(t, remoteQueued([]Event{rcQ("enqueue", "a"), rcQ("enqueue", "b"), rcQ("popAll", "a\nb")}), nil)
	})
	t.Run("dequeue on empty", func(t *testing.T) {
		eq(t, remoteQueued([]Event{rcQ("dequeue", "")}), nil)
	})
	t.Run("harness skipped", func(t *testing.T) {
		eq(t, remoteQueued([]Event{rcQ("enqueue", "<cross-session-message from=x>hi</cross-session-message>")}), nil)
	})
	t.Run("oldest ten", func(t *testing.T) {
		var evs []Event
		var want []string
		for i := 0; i < 12; i++ {
			m := string(rune('a' + i))
			evs = append(evs, rcQ("enqueue", m))
			if i < 10 {
				want = append(want, m)
			}
		}
		eq(t, remoteQueued(evs), want)
	})
	t.Run("cap 500", func(t *testing.T) {
		got := remoteQueued([]Event{rcQ("enqueue", strings.Repeat("z", 900))})
		if len(got) != 1 || len([]rune(got[0])) != 500 {
			t.Errorf("got %v items", len(got))
		}
	})
}

func TestRemoteContextQueuedAppended(t *testing.T) {
	got := remoteContext([]Event{rcUser("p"), rcText("t"), rcQ("enqueue", "also x")})
	last := got.Items[len(got.Items)-1]
	if last != (remoteContextItem{Kind: "queued", Text: "also x"}) {
		t.Errorf("last = %+v", last)
	}
	evs := []Event{}
	for i := 0; i < 40; i++ {
		evs = append(evs, rcText("t"))
	}
	evs = append(evs, rcQ("enqueue", "q"))
	got = remoteContext(evs)
	if len(got.Items) != 41 || got.Items[40].Kind != "queued" {
		t.Errorf("items = %d, want 40 capped + 1 queued", len(got.Items))
	}
}

func TestRemoteContextIgnoresLastPromptEvents(t *testing.T) {
	got := remoteContext([]Event{
		rcUser("do it"),
		rcText("on it"),
		rcTool("Bash", map[string]interface{}{"command": "ls"}),
		{Type: "last-prompt", UserText: "do it"},
	})
	want := []remoteContextItem{
		{Kind: "prompt", Text: "do it"},
		{Kind: "text", Text: "on it"},
		{Kind: "tool", Text: "ls", Tool: "Bash"},
	}
	if !reflect.DeepEqual(got.Items, want) || got.Truncated {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestRemoteQueuedHarnessKeepsAlignment(t *testing.T) {
	got := remoteQueued([]Event{
		rcQ("enqueue", "<task-notification>x</task-notification>"),
		rcQ("enqueue", "also x"),
		rcQ("dequeue", ""),
	})
	if !reflect.DeepEqual(got, []string{"also x"}) {
		t.Errorf("got %v, want [also x]", got)
	}
}

func TestRemoteContextHugePromptKeepsHead(t *testing.T) {
	got := remoteContext([]Event{
		rcUser(strings.Repeat("p", 5000)),
		rcText(strings.Repeat("t", 2000)),
	})
	if len(got.Items) != 2 || got.Items[0].Kind != "prompt" || len([]rune(got.Items[0].Text)) != 1500 {
		t.Fatalf("got %d items, want prompt capped at 1500 plus text", len(got.Items))
	}
	if got.Truncated {
		t.Error("a capped prompt must not set Truncated")
	}
}

// Real harness entries are removed with text that differs from what was
// enqueued (here an extra hop-chain attribute on enqueue). The remove must
// still take the harness entry out, so the next dequeue pops the human one.
func TestRemoteQueuedHarnessRemoveMismatch(t *testing.T) {
	base := []Event{
		rcQ("enqueue", `<cross-session-message from="x" hop-chain="a">hi</cross-session-message>`),
		rcQ("enqueue", "also x"),
		rcQ("remove", `<cross-session-message from="x">hi</cross-session-message>`),
	}
	if got := remoteQueued(base); !reflect.DeepEqual(got, []string{"also x"}) {
		t.Errorf("human still pending: got %v, want [also x]", got)
	}
	if got := remoteQueued(append(base, rcQ("dequeue", ""))); len(got) != 0 {
		t.Errorf("human delivered: got %v, want []", got)
	}
}

func TestRemoteQueueRemovePrefersSameTag(t *testing.T) {
	q := []string{"<task-notification>a</task-notification>", "<agent-message to=b>m</agent-message>", "h"}
	got := remoteQueueRemove(q, "<agent-message>m</agent-message>")
	want := []string{"<task-notification>a</task-notification>", "h"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("same tag: got %v, want %v", got, want)
	}
	got = remoteQueueRemove([]string{"<task-notification>a</task-notification>", "h"}, "<agent-message>m</agent-message>")
	if !reflect.DeepEqual(got, []string{"h"}) {
		t.Errorf("fallback to any harness entry: got %v, want [h]", got)
	}
	if got := remoteQueueRemove([]string{"h"}, "<x>y</x>"); !reflect.DeepEqual(got, []string{"h"}) {
		t.Errorf("no harness entry: got %v, want [h]", got)
	}
	if got := remoteQueueRemove([]string{"a", "b"}, "c"); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("unmatched human remove: got %v, want [a b]", got)
	}
}

func TestRemoteContextIgnoresInterruptMarker(t *testing.T) {
	got := remoteContext([]Event{
		rcUser("do it"),
		rcText("on it"),
		rcUser("[Request interrupted by user]"),
		rcUser("[Request interrupted by user for tool use]"),
	})
	want := []remoteContextItem{
		{Kind: "prompt", Text: "do it"},
		{Kind: "text", Text: "on it"},
	}
	if !reflect.DeepEqual(got.Items, want) || got.Truncated {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
