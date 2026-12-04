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
	remoteContextMaxItems  = 40
	remoteContextMaxRunes  = 6000
	remoteContextTextRunes = 2000
	remoteToolLabelRunes   = 120
	remoteQueuedRunes      = 500
	remoteQueuedMax        = 10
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

// remoteContext builds the excerpt from the newest genuine prompt onward.
// The newest-first caps (items, total runes) cover the prompt, text and tool
// items; queued messages are appended afterwards, outside them. Any drop
// sets Truncated.
func remoteContext(events []Event) remoteContextView {
	start, truncated := 0, true
	for i := len(events) - 1; i >= 0; i-- {
		if genuinePrompt(events[i]) {
			start, truncated = i, false
			break
		}
	}

	var items []remoteContextItem
	for _, e := range events[start:] {
		switch {
		case genuinePrompt(e):
			items = append(items, remoteContextItem{Kind: "prompt", Text: e.UserText})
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
// dequeue on an empty list is a no-op. Harness traffic (content starting with
// "<": task notifications, cross-session messages) is not the user's message
// and is skipped, as in genuinePrompt.
func remoteQueued(events []Event) []string {
	var q []string
	for _, e := range events {
		if e.Type != "queue-operation" {
			continue
		}
		switch e.QueueOp {
		case "enqueue":
			text := strings.TrimSpace(e.QueueText)
			if text == "" || strings.HasPrefix(text, "<") {
				continue
			}
			q = append(q, text)
		case "dequeue":
			if len(q) > 0 {
				q = q[1:]
			}
		case "remove":
			text := strings.TrimSpace(e.QueueText)
			for i, s := range q {
				if s == text {
					q = append(q[:i:i], q[i+1:]...)
					break
				}
			}
		case "popAll":
			q = nil
		}
	}
	if len(q) > remoteQueuedMax {
		q = q[:remoteQueuedMax]
	}
	out := make([]string, len(q))
	for i, s := range q {
		if r := []rune(s); len(r) > remoteQueuedRunes {
			s = string(r[:remoteQueuedRunes])
		}
		out[i] = s
	}
	return out
}
