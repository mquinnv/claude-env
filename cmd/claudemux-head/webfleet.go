package main

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"time"
)

// The web status page's data. The lobby's Update publishes every snapshot
// here; the HTTP handlers (webserver.go) and the headline worker
// (webheadline.go) read it. Nothing in this file touches tmux or bubbletea:
// the holder is the one seam between the TUI's goroutine and the server's.
// Design: docs/superpowers/specs/2026-09-25-switchboard-web-status-page-design.md.

// webHeadline is the fleet's LLM-written one-liner. Fingerprint is
// webFingerprint of the sessions it was written from, so a view can tell a
// current headline from one the fleet has moved past.
type webHeadline struct {
	Text        string
	At          time.Time
	Fingerprint string
}

type webFleet struct {
	mu       sync.RWMutex
	snap     swSnapshot
	raw      []swSession // the snapshot's sessions before the privacy filter; the token-gated remotes only (glasses and phone)
	rl       RateLimits
	rlOK     bool
	windows  []ModelWindow
	accounts []webAccountFacts
	taken    time.Time
	headline webHeadline

	// title is the page's heading (web.title); privacy drops sessions the
	// page must not show (web.hide_private_orgs). Both are set once at
	// construction and never change.
	title   string
	privacy *webPrivacy
}

func newWebFleet() *webFleet { return &webFleet{title: defaultWebTitle} }

// webAccountFacts is one account for the page (multi mode only): the
// account, its badge colour as "#rrggbb", and its own budget facts. A
// BadgeOnly account only colours session badges and draws no meter row.
type webAccountFacts struct {
	Name      string
	Color     string
	RL        RateLimits
	RLOK      bool
	Windows   []ModelWindow
	BadgeOnly bool
}

// publish replaces the fleet facts. Only the lobby's Update calls it. rl,
// rlOK and windows are the default account's, the page's legacy budget;
// accounts is the per-account rows, none in single mode.
func (w *webFleet) publish(snap swSnapshot, rl RateLimits, rlOK bool, windows []ModelWindow, taken time.Time, accounts ...webAccountFacts) {
	// Filtered here, before anything reads it, so hidden sessions reach
	// neither the page, its counts, nor the headline model's prompt. snap is
	// a copy; reassigning its slice leaves the lobby's own untouched.
	raw := append([]swSession(nil), snap.Sessions...)
	snap.Sessions = w.privacy.visible(snap.Sessions)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.raw = raw
	w.snap = snap
	w.rl = rl
	w.rlOK = rlOK
	w.windows = append([]ModelWindow(nil), windows...)
	w.accounts = nil
	for _, a := range accounts {
		a.Windows = append([]ModelWindow(nil), a.Windows...)
		w.accounts = append(w.accounts, a)
	}
	w.taken = taken
}

// setHeadline replaces the headline. Only the headline worker calls it.
func (w *webFleet) setHeadline(h webHeadline) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.headline = h
}

// sessions is a copy of the current fleet, for the headline worker.
func (w *webFleet) sessions() []swSession {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return append([]swSession(nil), w.snap.Sessions...)
}

// rawSessions is a copy of the current fleet before the privacy filter. The
// token-protected remote is the owner's own view and needs every session;
// nothing on the public page may call this.
func (w *webFleet) rawSessions() []swSession {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return append([]swSession(nil), w.raw...)
}

// view is the JSON shape of the current facts, built under the read lock so
// a request never sees a half-published snapshot.
func (w *webFleet) view() webFleetView {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return buildWebFleetView(w.snap, w.rl, w.rlOK, w.windows, w.taken, w.headline, w.accounts...)
}

// The wire shape of GET /api/fleet. Times are RFC 3339 strings, "" (and
// omitted) when unknown, so the page never has to special-case a zero time.
type webFleetView struct {
	TakenAt  string           `json:"taken_at"`
	Headline *webHeadlineView `json:"headline,omitempty"`
	Counts   webCounts        `json:"counts"`
	Budget   *webBudget       `json:"budget,omitempty"`
	// Accounts is one meter row per shown account, present only when more
	// than one account is configured. Budget stays alongside it (the default
	// account's), so a page that predates accounts keeps working.
	Accounts []webAccountView `json:"accounts,omitempty"`
	Sessions []webSession     `json:"sessions"`
}

// webAccountView is one account's row: its badge and, when its rate-limit
// cache is readable, the same budget fields as the legacy top-level budget.
type webAccountView struct {
	Name  string `json:"name"`
	Color string `json:"color"`
	*webBudget
}

type webHeadlineView struct {
	Text  string `json:"text"`
	At    string `json:"at"`
	Stale bool   `json:"stale"`
}

type webCounts struct {
	Sessions int `json:"sessions"`
	Waiting  int `json:"waiting"`
	Deferred int `json:"deferred"`
	Closing  int `json:"closing"`
}

// Color is the terminal's gauge color for the window (paceColor), so the
// page's bars band green/yellow/red exactly as the lobby's meters do.
type webWindow struct {
	UsedPct  int    `json:"used_pct"`
	ResetsAt string `json:"resets_at,omitempty"`
	Color    string `json:"color"`
}

type webModelWindow struct {
	Name     string `json:"name"`
	UsedPct  int    `json:"used_pct"`
	ResetsAt string `json:"resets_at,omitempty"`
	Color    string `json:"color"`
}

type webBudget struct {
	FiveHour webWindow        `json:"five_hour"`
	Weekly   webWindow        `json:"weekly"`
	Models   []webModelWindow `json:"models,omitempty"`
}

type webSession struct {
	Name        string `json:"name"`
	Color       string `json:"color,omitempty"`
	Emoji       string `json:"emoji,omitempty"`
	Description string `json:"description,omitempty"`
	State       string `json:"state"`
	StateEmoji  string `json:"state_emoji,omitempty"`
	StateRaw    string `json:"state_raw"`
	Waiting     bool   `json:"waiting"`
	Since       string `json:"since,omitempty"`
	ContextPct  *int   `json:"context_pct,omitempty"`
	CtxColor    string `json:"context_color,omitempty"`
	Model       string `json:"model,omitempty"`
	// Account / AccountColor are the session's account badge, omitted in
	// single mode and for a session that publishes no known account.
	Account      string `json:"account,omitempty"`
	AccountColor string `json:"account_color,omitempty"`
	// PR is the session's active pull request as "#N" and PRURL its GitHub
	// page, both omitted when the session has linked none.
	PR          string `json:"pr,omitempty"`
	PRURL       string `json:"pr_url,omitempty"`
	// PRState is the PR's state from the heads' shared cache ("open",
	// "draft", "merged", "closed"), omitted while unknown; PRChecks its
	// checks rollup ("pass", "pending", "fail"), only for an open or draft
	// PR, as the lobby row shows it.
	PRState  string `json:"pr_state,omitempty"`
	PRChecks string `json:"pr_checks,omitempty"`
	Topic       string `json:"topic,omitempty"`
	Summary     string `json:"summary,omitempty"`
	Prompt      string `json:"prompt,omitempty"`
	Deferred    bool   `json:"deferred"`
	DeferWait   bool   `json:"defer_wait,omitempty"`
	DeferReason string `json:"defer_reason,omitempty"`
	// Closing is the head's teardown phase (closingPublishValue), omitted when
	// the session is not closing; ClosingLabel is that phase as the page
	// prints it.
	Closing      string `json:"closing,omitempty"`
	ClosingLabel string `json:"closing_label,omitempty"`
	// Depth, Group and From carry the handoff family (swArrangeFamilies):
	// nesting level, the list the row is drawn in ("active", "closing" or
	// "deferred" - a deferred child of an active family stays "active"), and
	// the orphan tag naming a parent that is no longer running.
	Depth int    `json:"depth"`
	Group string `json:"group"`
	From  string `json:"from,omitempty"`
}

// defaultWebTitle is the page heading when web.title is unset.
const defaultWebTitle = "claudemux fleet"

// webModelName is the model as the lobby's rows print it ("opus 5.5"), ""
// when unknown rather than shortModel's em-dash placeholder.
func webModelName(m string) string {
	if m == "" {
		return ""
	}
	return shortModel(m)
}

// webGroupName is the list a row is drawn in, as the page's JS names it.
func webGroupName(g swGroup) string {
	switch g {
	case swGroupClosing:
		return "closing"
	case swGroupDeferred:
		return "deferred"
	}
	return "active"
}

func webTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

// webStateWord is the state as the page prints it: the published value, or
// "unknown" for a head that has not published yet — the same word the lobby
// row uses (swStateText), minus its emoji cell.
func webStateWord(raw string) string {
	if raw == "" {
		return "unknown"
	}
	return raw
}

func buildWebFleetView(snap swSnapshot, rl RateLimits, rlOK bool, windows []ModelWindow, taken time.Time, h webHeadline, accounts ...webAccountFacts) webFleetView {
	v := webFleetView{TakenAt: webTime(taken), Sessions: []webSession{}}
	now := taken
	if now.IsZero() {
		now = time.Now()
	}
	acctColor := map[string]string{}
	for _, a := range accounts {
		acctColor[a.Name] = a.Color
		if a.BadgeOnly {
			continue
		}
		av := webAccountView{Name: a.Name, Color: a.Color}
		if a.RLOK {
			av.webBudget = webBudgetFor(a.RL, a.Windows, now)
		}
		v.Accounts = append(v.Accounts, av)
	}
	for _, s := range snap.Sessions {
		ws := webSession{
			Name:        s.Name,
			Emoji:       s.Emoji,
			Description: s.Description,
			State:       webStateWord(s.State),
			StateRaw:    s.State,
			Waiting:     isWaiting(s.State),
			Since:       webTime(s.Since),
			Model:       webModelName(s.Model),
			PR:          swPRText(s),
			PRURL:       prURL(s.PRRepo, s.PRNumber),
			PRState:     prStateWord(s.PRStatus, s.PRStatusKnown && s.PRNumber > 0),
			Topic:       s.Topic,
			Summary:     s.Summary,
			Prompt:      s.Prompt,
			Deferred:    s.Deferred,
			DeferWait:   s.DeferWait,
			Closing:     s.Closing,
			Depth:       s.Depth,
			Group:       webGroupName(s.FamilyGroup),
			From:        s.From,
			// The lobby's wording without its ⏻ glyph: the page's closing
			// section already carries one in its heading.
			ClosingLabel: strings.TrimPrefix(swClosingText(s.Closing, s.State), "⏻ "),
		}
		if swPRChecks(s) != "" {
			ws.PRChecks = s.PRStatus.Checks
		}
		if isHex6(s.Color) {
			ws.Color = "#" + s.Color
		}
		if c, ok := acctColor[s.Account]; ok && s.Account != "" {
			ws.Account, ws.AccountColor = s.Account, c
		}
		// The lobby row's action symbol (bell, brain, wrench...), unpadded.
		if k, ok := publishedStateKind(s.State); ok {
			ws.StateEmoji = strings.TrimSpace(stateEmoji(k))
		}
		if s.Context >= 0 {
			pct := s.Context
			ws.ContextPct = &pct
			ws.CtxColor = thresholdColor(float64(pct))
		}
		if s.Deferred {
			ws.DeferReason = sanitizeDeferReason(s.DeferReason)
		}
		v.Sessions = append(v.Sessions, ws)
		v.Counts.Sessions++
		if ws.Waiting {
			v.Counts.Waiting++
		}
		// One list each, as the lobby groups them (swGroupOf): a session that
		// is both closing and deferred is counted where it is shown.
		switch swGroupOf(s) {
		case swGroupClosing:
			v.Counts.Closing++
		case swGroupDeferred:
			v.Counts.Deferred++
		}
	}
	if rlOK {
		v.Budget = webBudgetFor(rl, windows, now)
	}
	if h.Text != "" {
		v.Headline = &webHeadlineView{
			Text:  h.Text,
			At:    webTime(h.At),
			Stale: h.Fingerprint != webFingerprint(snap.Sessions),
		}
	}
	return v
}

// webBudgetFor is one account's budget facts as the page draws them.
func webBudgetFor(rl RateLimits, windows []ModelWindow, now time.Time) *webBudget {
	b := &webBudget{
		FiveHour: webWindow{UsedPct: rl.FiveHour.UsedPercent, ResetsAt: webTime(rl.FiveHour.ResetsAt),
			Color: paceColor(rl.FiveHour.UsedPercent, rl.FiveHour.ResetsAt, fiveHourWindow, now)},
		Weekly: webWindow{UsedPct: rl.SevenDay.UsedPercent, ResetsAt: webTime(rl.SevenDay.ResetsAt),
			Color: paceColor(rl.SevenDay.UsedPercent, rl.SevenDay.ResetsAt, weekWindow, now)},
	}
	for _, mw := range windows {
		b.Models = append(b.Models, webModelWindow{Name: mw.Name, UsedPct: mw.UsedPercent, ResetsAt: webTime(mw.ResetsAt),
			Color: paceColor(mw.UsedPercent, mw.ResetsAt, weekWindow, now)})
	}
	return b
}

// webFingerprint hashes what the headline is written from — the facts that
// describe what the fleet is DOING. Timers, context percentages and the raw
// prompt are left out on purpose: they move constantly, and each move must
// not look like a reason for another billable call. For the same reason a
// closing session contributes the fact that it is closing and not its phase,
// which steps through several values on the way out.
func webFingerprint(sessions []swSession) string {
	var b strings.Builder
	for _, s := range sessions {
		reason := ""
		if s.Deferred {
			reason = "deferred:" + sanitizeDeferReason(s.DeferReason)
		}
		closing := ""
		if s.Closing != "" {
			closing = "closing"
		}
		b.WriteString(strings.Join([]string{s.Name, webStateWord(s.State), s.Topic, s.Summary, reason, closing}, "\x1f"))
		b.WriteString("\x1e")
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}
