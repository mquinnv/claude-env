package main

import (
	"net/url"
	"path/filepath"
	"strings"
)

// The remote's context excerpt: what happened since the user's last message,
// built from transcript events as plain display text. Only built item text is
// produced here — never raw JSON and never tool results, which can hold file
// contents and secrets.
const (
	remoteContextMaxItems    = 40
	remoteContextMaxRunes    = 6000
	remoteContextTextRunes   = 2000
	remoteContextPromptRunes = 1500
	remoteToolLabelRunes     = 120
	remoteQueuedRunes        = 500
	remoteQueuedMax          = 10
)

type remoteContextItem struct {
	Kind string `json:"kind"` // prompt | text | tool | queued
	Text string `json:"text"`
	Tool string `json:"tool,omitempty"`
}

type remoteContextView struct {
	Items     []remoteContextItem `json:"items"`
	Truncated bool                `json:"truncated"`
}

// isRealPrompt is a typed user turn. genuinePrompt also accepts the
// last-prompt bookkeeping events Claude Code writes mid-turn and at turn end;
// anchoring on those would collapse the excerpt to just the prompt. The
// "[Request interrupted by user" marker Claude Code writes as a user turn is
// not something the user typed, so it is neither an anchor nor an item.
func isRealPrompt(e Event) bool {
	return e.Type == "user" && genuinePrompt(e) &&
		!strings.HasPrefix(strings.TrimSpace(e.UserText), "[Request interrupted by user")
}

// remoteContext builds the excerpt from the newest genuine prompt onward.
// The newest-first caps (items, total runes) cover the prompt, text and tool
// items; queued messages are appended afterwards, outside them. Any drop
// sets Truncated.
func remoteContext(events []Event) remoteContextView {
	start, truncated := 0, true
	for i := len(events) - 1; i >= 0; i-- {
		if isRealPrompt(events[i]) {
			start, truncated = i, false
			break
		}
	}

	var items []remoteContextItem
	for _, e := range events[start:] {
		switch {
		case isRealPrompt(e):
			text := e.UserText
			if r := []rune(text); len(r) > remoteContextPromptRunes {
				text = string(r[:remoteContextPromptRunes]) // keep the head: a huge paste must not drop the anchor
				// not a drop: nothing earlier is missing, so truncated stays as is
			}
			items = append(items, remoteContextItem{Kind: "prompt", Text: text})
		case mainChainText(e):
			text := e.UserText
			if r := []rune(text); len(r) > remoteContextTextRunes {
				text = string(r[len(r)-remoteContextTextRunes:])
				truncated = true
			}
			items = append(items, remoteContextItem{Kind: "text", Text: text})
		}
		if e.Type == "assistant" && !e.IsSidechain {
			for _, u := range e.ToolUses {
				items = append(items, remoteContextItem{Kind: "tool", Text: remoteToolLabel(u), Tool: u.Name})
			}
		}
	}

	// Newest-first caps.
	keep, runes := 0, 0
	for i := len(items) - 1; i >= 0; i-- {
		n := len([]rune(items[i].Text))
		if keep >= remoteContextMaxItems || runes+n > remoteContextMaxRunes {
			truncated = true
			break
		}
		keep++
		runes += n
	}
	items = append([]remoteContextItem(nil), items[len(items)-keep:]...)

	for _, q := range remoteQueued(events) {
		items = append(items, remoteContextItem{Kind: "queued", Text: q})
	}
	return remoteContextView{Items: items, Truncated: truncated}
}

// remoteToolLabel is the one-line detail a tool chip shows beside the tool
// name; empty when the tool has no useful one or its input is not shaped as
// expected.
func remoteToolLabel(u ToolUse) string {
	str := func(key string) string {
		s, _ := u.Input[key].(string)
		return s
	}
	var label string
	switch u.Name {
	case "Bash":
		label = strings.TrimSpace(str("command"))
		if i := strings.IndexAny(label, "\r\n"); i >= 0 {
			label = label[:i]
		}
	case "Edit", "Write", "Read", "NotebookEdit":
		if p := str("file_path"); p != "" {
			label = filepath.Base(p)
		}
	case "Grep", "Glob":
		label = str("pattern")
	case "Agent", "Task":
		label = str("description")
	case "WebFetch":
		if pu, err := url.Parse(str("url")); err == nil {
			label = pu.Hostname()
		}
	case "WebSearch":
		label = str("query")
	}
	label = strings.Join(strings.Fields(label), " ")
	if r := []rune(label); len(r) > remoteToolLabelRunes {
		label = string(r[:remoteToolLabelRunes])
	}
	return label
}

// remoteQueued replays queue-operation events into the messages still waiting
// in Claude Code's queue, oldest first, at most remoteQueuedMax of them. A
// dequeue on an empty list is a no-op. Harness traffic (content empty or
// starting with "<": task notifications, agent and cross-session messages) is
// not the user's message: it is replayed, so dequeues stay aligned, and only
// filtered out of the result.
func remoteQueued(events []Event) []string {
	var q []string
	for _, e := range events {
		if e.Type != "queue-operation" {
			continue
		}
		switch e.QueueOp {
		case "enqueue":
			// Harness entries are enqueued too, so later dequeues (which
			// pop the front) stay aligned; they are filtered at output.
			q = append(q, strings.TrimSpace(e.QueueText))
		case "dequeue":
			if len(q) > 0 {
				q = q[1:]
			}
		case "remove":
			q = remoteQueueRemove(q, strings.TrimSpace(e.QueueText))
		case "popAll":
			q = nil
		}
	}
	var human []string
	for _, s := range q {
		if s != "" && !strings.HasPrefix(s, "<") {
			human = append(human, s)
		}
	}
	if len(human) > remoteQueuedMax {
		human = human[:remoteQueuedMax]
	}
	for i, s := range human {
		if r := []rune(s); len(r) > remoteQueuedRunes {
			human[i] = string(r[:remoteQueuedRunes])
		}
	}
	return human
}

// remoteQueueRemove drops text from q: the exact entry if there is one.
// Otherwise, for harness text (starting with "<"), whose remove record can
// differ from its enqueue record (an extra attribute on enqueue), it drops
// the first pending harness entry, preferring one with the same leading tag
// name. Leaving it in place would let the next dequeue pop a human message
// instead, keeping a delivered message listed as queued.
func remoteQueueRemove(q []string, text string) []string {
	drop := func(i int) []string { return append(q[:i:i], q[i+1:]...) }
	for i, s := range q {
		if s == text {
			return drop(i)
		}
	}
	if !strings.HasPrefix(text, "<") {
		return q
	}
	tag, first := remoteLeadingTag(text), -1
	for i, s := range q {
		if !strings.HasPrefix(s, "<") {
			continue
		}
		if remoteLeadingTag(s) == tag {
			return drop(i)
		}
		if first < 0 {
			first = i
		}
	}
	if first >= 0 {
		return drop(first)
	}
	return q
}

// remoteLeadingTag is the element name s opens with ("task-notification" for
// "<task-notification>..."); s must start with "<".
func remoteLeadingTag(s string) string {
	s = s[1:]
	if i := strings.IndexAny(s, " \t\r\n>/"); i >= 0 {
		s = s[:i]
	}
	return s
}
