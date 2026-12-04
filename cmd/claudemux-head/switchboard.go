package main

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// The switchboard: a lobby session that ferries the attached tmux client to
// claudemux sessions waiting on input. This file is the poll side — snapshot
// types and parsers for the three tmux listing calls. The conductor that
// consumes snapshots lives in swconductor.go; the TUI in switchboardtui.go.
// Design: docs/superpowers/specs/2026-08-09-switchboard-design.md.

// swHeadCommand identifies a claudemux session: some pane runs this binary.
// pane_current_command reports the executable basename.
const swHeadCommand = "claudemux-head"

type swSession struct {
	Name    string
	State   string    // raw @claudemux_state; "" when unset (pre-publish head)
	Since   time.Time // zero when unset or unparseable
	Context int       // context %, -1 when unset or unparseable
	Topic   string    // the head's Haiku tab label (the tmux window name)
	Summary string    // the head's one-line summary (@claudemux_summary)
	Prompt  string    // the last typed prompt (@claudemux_prompt)
	Model   string    // raw model id (@claudemux_model); "" when unset
	// Color is the session's project color as a bare 6-digit hex
	// (@claudemux_color), "" when the project declares none or the head
	// predates the option. The head resolves it from the project config once at
	// start — the lobby never touches the filesystem, so this is the only route
	// by which a project's color reaches a row.
	Color string
	// Emoji is the project badge (@claudemux_emoji), "" when the project declares
	// none, the head predates the option, or the value fails validProjectEmoji —
	// a tmux user option can hold anything, so it is guarded here the way
	// swNameStyle guards Color. Published once at start, like Color.
	Emoji string
	// Description is the project's one-liner (@claudemux_description), ""
	// when none is declared or the head predates the option.
	Description string
	// ClaudePane is the tmux pane id running claude, "" when the session has
	// none. The lobby previews this pane rather than the session's active one:
	// a session left focused on its shell would preview a shell prompt, and
	// one left on its head pane would preview the rows the lobby row already
	// summarizes.
	ClaudePane string
	// HeadPane is the session's claudemux-head pane. The fleet-restart key
	// types `R` into it — and must never type into the claude pane, where
	// a stray R would land in the user's prompt.
	HeadPane string
	// Deferred mirrors @claudemux_defer: the session is blocked on something
	// outside claudemux, so the conductor must never drive the client here.
	// See swconductor.go's waitingQueue for what this excludes.
	Deferred bool
	// DeferWait marks a Deferred session whose mark a handoff set
	// (deferWaitValue): it is waiting on a peer session, so its badge reads
	// WAIT. Never true without Deferred.
	DeferWait bool
	// DeferReason mirrors @claudemux_defer_reason: the blocker typed when the
	// session was deferred, "" when none was given. Shown on the row's detail
	// line only while Deferred is set.
	DeferReason string
	// Stay mirrors @claudemux_stay: the session's current turn was started by
	// a #stay-marked prompt, a "Chat about this" answer to an
	// AskUserQuestion or a `!` command (see turnStays in staymark.go), so it
	// is not a
	// hand-back — the conductor keeps the human here while it runs. It only
	// means anything while the session is busy; the head clears it with the
	// next unmarked prompt.
	Stay bool
	// Closing mirrors @claudemux_closing: the head's teardown phase (see
	// closingpub.go), "" when the session is not on its way out. It moves the
	// row to the closing group and nothing else — the conductor still drives
	// the client here, since a closing session that waits is waiting on the
	// human.
	Closing string
	// Created is #{session_created} (unix seconds), 0 when unparseable or the
	// listing predates the field. It identifies a session across name reuse
	// (see parentCreatedOption) and orders a family's children.
	Created int64
	// Parent / ParentCreated are the raw handoff-link options
	// (@claudemux_parent, @claudemux_parent_created). Whether the link holds
	// is swArrangeFamilies' call, not the parser's.
	Parent        string
	ParentCreated int64
	// PRRepo / PRNumber are the session's own pull request (@claudemux_pr:
	// a linked PR whose head branch is the session's branch), PRNumber 0 when
	// it owns none or the head predates the option.
	PRRepo   string
	PRNumber int
	// PRStatus / PRStatusKnown are that PR's status as the heads' shared
	// cache holds it (readSharedPRStatus), filled by the poll after the
	// listing is parsed: the lobby never runs gh itself. Known is false with
	// no PR, no fresh entry, or a failed fetch.
	PRStatus      PRStatus
	PRStatusKnown bool
	// Account is the Claude account the session runs on (@claudemux_account,
	// set by the launcher), "" when the head predates the option or the value
	// is not a valid account name.
	Account string
	// The fields below are derived by swArrangeFamilies, never parsed.
	// Depth is 0 for a top-level row; TreePrefix is the tree-glyph string drawn
	// before the name ("" at depth 0, 2 cells per level); DetailPrefix is the
	// glyph string drawn before the row's detail line, continuing the tree's
	// vertical bars past it; FamilyGroup is the
	// group of the block the row is drawn in (the lowest group of any family
	// member, which can differ from swGroupOf for a lone deferred parent);
	// From names the launching session when the link did not hold (parent gone
	// or its name reused), "" otherwise. FamilyColor is the family root's
	// Color on every member of a family of two or more, "" on a lone row; the
	// lobby draws it as the gutter bar that ties a family's rows together.
	Depth        int
	TreePrefix   string
	DetailPrefix string
	FamilyGroup  swGroup
	FamilyColor  string
	From         string
}

type swSnapshot struct {
	// Sessions holds live claudemux sessions — those with a claudemux-head
	// pane — excluding the lobby itself (whose own pane also runs this
	// binary), in list-sessions order with the closing and then the deferred
	// ones parked at the end (see swArrangeFamilies).
	Sessions []swSession
	Lobby    string            // session owning selfPane; "" if not found
	Clients  map[string]string // client name -> session it is attached to
	// ClientLast: client name -> the session it was on before its current
	// one (#{client_last_session}), so a client that just landed on the
	// lobby says where it came from. Absent when tmux reports none.
	ClientLast map[string]string
}

// isWaiting reports whether a published state means "paused waiting on
// input": Claude's turn ended, an AskUserQuestion is pending, or a permission
// dialog is up ("Awaiting"). Exact-match on statePublishValue strings —
// anything unknown is not waiting.
// "Tool:AskUserQuestion" stays for heads older than the Asking state, which
// could publish it in the brief window after a question flushed. "Unsure:N"
// is deliberately absent: it is Idle the head no longer trusts.
func isWaiting(state string) bool {
	return state == "Idle" || state == "Asking" || state == "Awaiting" || state == "Tool:AskUserQuestion"
}

// isBooting reports the one published state that is neither waiting nor
// working: the head is bound to the waiting placeholder because the pane map
// names a session whose transcript is not on disk yet (StateWaiting). A
// fresh launch reads this way until the first prompt, and so does every
// `/clear`, for the beat between SessionStart and the new transcript. The
// conductor never dispatches into it (waitingQueue asks isWaiting) and never
// reads it as a hand-back either — see step.
func isBooting(state string) bool {
	return state == "Starting"
}

func (s swSnapshot) session(name string) (swSession, bool) {
	for _, sess := range s.Sessions {
		if sess.Name == name {
			return sess, true
		}
	}
	return swSession{}, false
}

// swClaudeCommand / swClaudeShimCommand are the pane_current_command values
// that identify a claude pane. The shim is only a fallback: some runtimes
// report "node" for claude, but plenty of unrelated processes report it too
// (a dev server in a shell pane), so a real claude pane always wins. Same
// preference order claudePaneCandidates uses — see panemap.go.
const (
	swClaudeCommand     = "claude"
	swClaudeShimCommand = "node"
)

// buildSwSnapshot assembles a snapshot from the raw output of the three tmux
// calls (see swPollCmd). Malformed lines are skipped, not fatal: a snapshot
// built from whatever parsed keeps the lobby rendering through transient
// oddities. Formats (tab-separated):
//
//	sessOut:   #{session_name} #{@claudemux_state} #{@claudemux_state_since} #{@claudemux_context} #{@claudemux_summary} #{@claudemux_prompt} #{@claudemux_model} #{@claudemux_color} #{@claudemux_defer} #{@claudemux_defer_reason} #{@claudemux_emoji} #{@claudemux_stay} #{@claudemux_description} #{@claudemux_closing} #{session_created} #{@claudemux_parent} #{@claudemux_parent_created} #{@claudemux_pr}
//	paneOut:   #{session_name} #{pane_id} #{pane_current_command} #{window_name}
//	clientOut: #{client_name} #{client_session} #{client_last_session}
func buildSwSnapshot(sessOut, paneOut, clientOut, selfPane string) swSnapshot {
	snap := swSnapshot{Clients: map[string]string{}, ClientLast: map[string]string{}}

	heads := map[string]bool{}
	topics := map[string]string{}
	claudePanes := map[string]string{}
	shimPanes := map[string]string{}
	headPanes := map[string]string{}
	for _, line := range strings.Split(paneOut, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 4 {
			continue
		}
		if f[2] == swHeadCommand {
			heads[f[0]] = true
			topics[f[0]] = f[3]
			if _, ok := headPanes[f[0]]; !ok {
				headPanes[f[0]] = f[1]
			}
		}
		// First pane of each kind wins, so the previewed pane is stable
		// across polls even when a session has several candidates.
		switch f[2] {
		case swClaudeCommand:
			if _, ok := claudePanes[f[0]]; !ok {
				claudePanes[f[0]] = f[1]
			}
		case swClaudeShimCommand:
			if _, ok := shimPanes[f[0]]; !ok {
				shimPanes[f[0]] = f[1]
			}
		}
		if f[1] == selfPane && selfPane != "" {
			snap.Lobby = f[0]
		}
	}

	for _, line := range strings.Split(sessOut, "\n") {
		f := strings.Split(line, "\t")
		// 19 fields in production: the stay mark is field 12, the project
		// description 13, the closing mark 14, then session_created and the
		// handoff-link pair, the active PR, then the account. The 13th/14th are optional
		// so 12- and 13-field listings (older fixtures) still parse; the
		// family triple is all-or-nothing, so 15 and 16 fields are malformed;
		// the PR is optional after it, and the account after that.
		if len(f) < 12 || len(f) > 19 || len(f) == 15 || len(f) == 16 || f[0] == "" {
			continue
		}
		if !heads[f[0]] || f[0] == snap.Lobby {
			continue
		}
		sess := swSession{Name: f[0], State: f[1], Summary: f[4], Prompt: f[5], Model: f[6], Color: f[7], Deferred: isDeferValue(f[8]), DeferWait: f[8] == deferWaitValue, DeferReason: f[9], Stay: f[11] == "1"}
		if validProjectEmoji(f[10]) {
			sess.Emoji = f[10]
		}
		if len(f) >= 13 {
			sess.Description = f[12]
		}
		if len(f) >= 14 {
			sess.Closing = f[13]
		}
		if len(f) >= 18 {
			if repo, num, ok := parsePROption(f[17]); ok {
				sess.PRRepo, sess.PRNumber = repo, num
			}
		}
		if len(f) == 19 && accountNameRE.MatchString(f[18]) {
			sess.Account = f[18]
		}
		if len(f) >= 17 {
			if c, err := strconv.ParseInt(f[14], 10, 64); err == nil {
				sess.Created = c
			}
			sess.Parent = f[15]
			if pc, err := strconv.ParseInt(f[16], 10, 64); err == nil {
				sess.ParentCreated = pc
			}
		}
		sess.Context = -1
		if ctx, err := strconv.Atoi(f[3]); err == nil {
			sess.Context = ctx
		}
		if secs, err := strconv.ParseInt(f[2], 10, 64); err == nil {
			sess.Since = time.Unix(secs, 0)
		}
		// The topic is the window name, which the head leads with this
		// session's badge (badgedTab). The row gives the badge a column of its
		// own, so it comes off the topic rather than showing twice. Only the
		// session's own badge: any other leading emoji is the topic's.
		sess.Topic = topics[sess.Name]
		if sess.Emoji != "" {
			sess.Topic = strings.TrimPrefix(sess.Topic, sess.Emoji+" ")
		}
		sess.ClaudePane = claudePanes[sess.Name]
		if sess.ClaudePane == "" {
			sess.ClaudePane = shimPanes[sess.Name]
		}
		sess.HeadPane = headPanes[sess.Name]
		snap.Sessions = append(snap.Sessions, sess)
	}

	// Group the fleet and nest handoff families under their parents; closing
	// and deferred families sink below the rest — see swArrangeFamilies.
	snap.Sessions = swArrangeFamilies(snap.Sessions)

	for _, line := range strings.Split(clientOut, "\n") {
		f := strings.Split(line, "\t")
		// The last-session field is optional so two-field listings (older
		// fixtures) still parse.
		if len(f) < 2 || len(f) > 3 || f[0] == "" {
			continue
		}
		snap.Clients[f[0]] = f[1]
		if len(f) == 3 && f[2] != "" {
			snap.ClientLast[f[0]] = f[2]
		}
	}
	return snap
}

// swArrivedFrom names the fleet session a client just left to come to the
// lobby, so the cursor can land on it: returning to the switchboard (prefix+S,
// or the conductor handing back) should show the session you were just in,
// not wherever the cursor happened to sit. A client counts as arriving when
// next has it on the lobby and prev did not (prev is the zero snapshot on the
// lobby's first poll). Its origin is tmux's last session for it, falling back
// to the session prev saw it on. preferred (the conductor's client) wins when
// several arrive in one poll; otherwise the lowest client name, for
// determinism. "" when nobody arrived or the origin is not in the fleet.
func swArrivedFrom(prev, next swSnapshot, preferred string) string {
	if next.Lobby == "" {
		return ""
	}
	origin := func(client string) string {
		if next.Clients[client] != next.Lobby {
			return ""
		}
		before, seen := prev.Clients[client]
		if seen && before == next.Lobby {
			return ""
		}
		from := next.ClientLast[client]
		if _, ok := next.session(from); !ok {
			from = before
		}
		if _, ok := next.session(from); !ok {
			return ""
		}
		return from
	}
	if preferred != "" {
		if from := origin(preferred); from != "" {
			return from
		}
	}
	names := make([]string, 0, len(next.Clients))
	for name := range next.Clients {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if from := origin(name); from != "" {
			return from
		}
	}
	return ""
}

// swGroup is which of the lobby's lists a session is shown in.
type swGroup int

const (
	// swGroupActive: sessions doing, or waiting to do, work.
	swGroupActive swGroup = iota
	// swGroupClosing: a teardown is in flight (see closingpub.go).
	swGroupClosing
	// swGroupDeferred: blocked on something outside claudemux.
	swGroupDeferred
)

// swGroupOf places a session. Closing wins over deferred: a session can be
// both (a deferred one whose wrap-up was started), and the teardown is the
// newer act and the one that says where the session is headed.
func swGroupOf(sess swSession) swGroup {
	switch {
	case sess.Closing != "":
		return swGroupClosing
	case sess.Deferred:
		return swGroupDeferred
	}
	return swGroupActive
}
