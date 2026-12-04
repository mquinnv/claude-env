package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// The head shows the session's active PR (the newest `pr-link` record, see
// prlink.go) as a chip on its state line: the number tinted by the PR's state,
// then a glyph for its checks. The transcript only says WHICH PR; its status
// comes from `gh pr view`, which is a GitHub API call, so it is shared the way
// gitstatuscache.go shares `git status`: the first head to need an answer runs
// gh and writes snapshotDir()/pr-<hash>.json, and every other head showing the
// same PR within the TTL reads that. There is no lock: heads that miss at the
// same moment may each run gh.

// prStatusTick is how often a head re-examines its PR's status. Most ticks are
// a file read; only a cache entry past its TTL becomes a gh call.
const prStatusTick = 20 * time.Second

// TTLs by what the last answer said. An open PR changes as CI runs and
// reviewers act; a merged or closed one almost never does, but can be reopened.
// A failed fetch (no gh, not logged in, no access) is cached too, so a head
// that cannot ask is not retrying every tick.
const (
	prStatusOpenTTL     = time.Minute
	prStatusTerminalTTL = 15 * time.Minute
	prStatusErrorTTL    = 5 * time.Minute
)

// prStatusFormatVersion is folded into the cache key; bump it when the gh
// fields or PRStatus's shape change, so old and new heads in a rollout never
// read each other's entries.
const prStatusFormatVersion = "1"

// Check rollups, worst first.
const (
	prChecksNone    = ""
	prChecksPass    = "pass"
	prChecksPending = "pending"
	prChecksFail    = "fail"
)

// PRStatus is what the chip renders. State is gh's OPEN, MERGED or CLOSED;
// Draft only means anything while OPEN.
type PRStatus struct {
	At        time.Time `json:"at"`
	Err       bool      `json:"err,omitempty"`
	State     string    `json:"state,omitempty"`
	Draft     bool      `json:"draft,omitempty"`
	Review    string    `json:"review,omitempty"`    // APPROVED, CHANGES_REQUESTED, REVIEW_REQUIRED, ""
	Mergeable string    `json:"mergeable,omitempty"` // MERGEABLE, CONFLICTING, UNKNOWN
	Checks    string    `json:"checks,omitempty"`    // prChecks*
}

func (s PRStatus) ttl() time.Duration {
	switch {
	case s.Err:
		return prStatusErrorTTL
	case s.State == "MERGED" || s.State == "CLOSED":
		return prStatusTerminalTTL
	}
	return prStatusOpenTTL
}

// prKey names a PR in the model and the cache: "owner/repo#N".
func prKey(pr PRLink) string { return prOptionValue(pr) }

func prStatusCachePath(key string) string {
	base := snapshotDir()
	if base == "" || key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(prStatusFormatVersion + "\x00" + key))
	return filepath.Join(base, "pr-"+hex.EncodeToString(sum[:8])+".json")
}

// ghPRJSON is the subset of `gh pr view --json` the chip reads.
type ghPRJSON struct {
	State             string `json:"state"`
	IsDraft           bool   `json:"isDraft"`
	ReviewDecision    string `json:"reviewDecision"`
	Mergeable         string `json:"mergeable"`
	StatusCheckRollup []struct {
		// CheckRun
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		// StatusContext (e.g. pr-loop's claude-review)
		State string `json:"state"`
	} `json:"statusCheckRollup"`
}

const ghPRFields = "state,isDraft,reviewDecision,mergeable,statusCheckRollup"

// parseGHPR turns gh's JSON into a PRStatus, rolling the checks up to the
// worst one: any failure fails, else anything unfinished is pending.
func parseGHPR(data []byte, at time.Time) (PRStatus, bool) {
	var raw ghPRJSON
	if err := json.Unmarshal(data, &raw); err != nil || raw.State == "" {
		return PRStatus{}, false
	}
	s := PRStatus{At: at, State: raw.State, Draft: raw.IsDraft, Review: raw.ReviewDecision, Mergeable: raw.Mergeable}
	for _, c := range raw.StatusCheckRollup {
		v := checkVerdict(c.Status, c.Conclusion, c.State)
		if prChecksRank(v) > prChecksRank(s.Checks) {
			s.Checks = v
		}
	}
	return s, true
}

func checkVerdict(status, conclusion, state string) string {
	if state != "" { // StatusContext
		switch state {
		case "SUCCESS":
			return prChecksPass
		case "PENDING", "EXPECTED":
			return prChecksPending
		}
		return prChecksFail // FAILURE, ERROR
	}
	if status != "" && status != "COMPLETED" {
		return prChecksPending
	}
	switch conclusion {
	case "SUCCESS", "NEUTRAL", "SKIPPED":
		return prChecksPass
	case "":
		return prChecksPending
	}
	return prChecksFail // FAILURE, CANCELLED, TIMED_OUT, ACTION_REQUIRED, STARTUP_FAILURE, STALE
}

func prChecksRank(v string) int {
	switch v {
	case prChecksPass:
		return 1
	case prChecksPending:
		return 2
	case prChecksFail:
		return 3
	}
	return 0
}

// ghBin finds gh: PATH first, then the usual Homebrew spots, since a head
// started from tmux may not have the user's interactive PATH.
func ghBin() string {
	if p, err := exec.LookPath("gh"); err == nil {
		return p
	}
	for _, p := range []string{"/opt/homebrew/bin/gh", "/usr/local/bin/gh"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// fetchPRStatus is a variable so tests can stand in for gh.
var fetchPRStatus = func(ctx context.Context, repo string, num int, at time.Time) PRStatus {
	bin := ghBin()
	if bin == "" {
		return PRStatus{At: at, Err: true}
	}
	cmd := exec.CommandContext(ctx, bin, "pr", "view", strconv.Itoa(num), "--repo", repo, "--json", ghPRFields)
	out, err := cmd.Output()
	if err != nil {
		return PRStatus{At: at, Err: true}
	}
	s, ok := parseGHPR(out, at)
	if !ok {
		return PRStatus{At: at, Err: true}
	}
	return s
}

// sharedPRStatus answers from a fresh shared entry, else asks gh and publishes
// the answer (errors included, so a broken gh backs off fleet-wide).
func sharedPRStatus(ctx context.Context, pr PRLink, now time.Time) PRStatus {
	key := prKey(pr)
	path := prStatusCachePath(key)
	if path != "" {
		if data, err := os.ReadFile(path); err == nil {
			var e PRStatus
			if json.Unmarshal(data, &e) == nil && !e.At.IsZero() &&
				now.Sub(e.At) < e.ttl() && e.At.Sub(now) <= gitStatusClockSkew {
				return e
			}
		}
	}
	s := fetchPRStatus(ctx, pr.Repo, pr.Number, now)
	if path != "" {
		if data, err := json.Marshal(s); err == nil && os.MkdirAll(filepath.Dir(path), 0o700) == nil {
			if tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*"); err == nil {
				_, werr := tmp.Write(data)
				if cerr := tmp.Close(); werr != nil || cerr != nil || os.Rename(tmp.Name(), path) != nil {
					os.Remove(tmp.Name())
				}
			}
		}
	}
	return s
}

type prTickMsg struct{}

type prStatusMsg struct {
	key    string
	status PRStatus
}

func prStatusTickCmd() tea.Cmd {
	return tea.Tick(prStatusTick, func(time.Time) tea.Msg { return prTickMsg{} })
}

// currentPR is the PR the session most recently linked, zero for none.
func (m model) currentPR() PRLink {
	if m.reader == nil {
		return PRLink{}
	}
	return m.reader.PR()
}

// prChipText is the head's PR chip for the session's current PR.
func (m model) prChipText() string {
	pr := m.currentPR()
	key := prKey(pr)
	return prChip(pr, m.prStatus, key != "" && key == m.prStatusKey)
}

// prStatusCmd fetches (or reads) the status of pr; nil when there is no PR.
func prStatusCmd(pr PRLink) tea.Cmd {
	if pr.Number <= 0 || pr.Repo == "" {
		return nil
	}
	key := prKey(pr)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return prStatusMsg{key: key, status: sharedPRStatus(ctx, pr, time.Now())}
	}
}

var (
	prOpenStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("71"))  // GitHub open green, as the lobby's PR column
	prDraftStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("245")) // GitHub draft grey
	prMergedStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("141")) // GitHub merged purple
	prClosedStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("167")) // GitHub closed red
	prPassStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("71"))
	prPendingStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("178"))
	prFailStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("167"))
)

// prChip renders the head's PR chip: "#N" tinted by state, then a word for any
// state other than open (so it reads without colour too), then for an open PR
// its checks glyph, a conflict warning and the review verdict. "" with no PR.
// Until a status has arrived (or when gh cannot answer) the bare number shows
// in open green, which is what the lobby has always shown.
func prChip(pr PRLink, s PRStatus, known bool) string {
	if pr.Number <= 0 {
		return ""
	}
	num := "#" + strconv.Itoa(pr.Number)
	if !known || s.Err {
		return prOpenStyle.Render(num)
	}
	var parts []string
	switch {
	case s.State == "MERGED":
		return prMergedStyle.Render(num + " merged")
	case s.State == "CLOSED":
		return prClosedStyle.Render(num + " closed")
	case s.Draft:
		parts = append(parts, prDraftStyle.Render(num+" draft"))
	default:
		parts = append(parts, prOpenStyle.Render(num))
	}
	switch s.Checks {
	case prChecksPass:
		parts = append(parts, prPassStyle.Render("✓"))
	case prChecksPending:
		parts = append(parts, prPendingStyle.Render("●"))
	case prChecksFail:
		parts = append(parts, prFailStyle.Render("✗"))
	}
	if s.Mergeable == "CONFLICTING" {
		parts = append(parts, prFailStyle.Render("conflict"))
	}
	switch s.Review {
	case "APPROVED":
		parts = append(parts, prPassStyle.Render("approved"))
	case "CHANGES_REQUESTED":
		parts = append(parts, prFailStyle.Render("changes"))
	}
	return strings.Join(parts, " ")
}
