package sessionx

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// watchRowWire is one live watch as the mirror shows it. It is a slim projection of
// watch.Listed on purpose: the Subscription behind it carries delivery bookkeeping (Told,
// Pending, the Control Plane wake booking) that the Console has no use for and must not see.
// Ref and Error are member-, session- or ext-source-written text; the Console renders them as
// text only.
type watchRowWire struct {
	ID     string   `json:"id"`
	Source string   `json:"source"`
	Ref    string   `json:"ref"`
	Types  []string `json:"types"`
	URL    string   `json:"url,omitempty"`
	// Name is what the provider calls the subject when Ref is made of ids (a Teams channel).
	// Third-party text, rendered as text only.
	Name string `json:"name,omitempty"`
	// Due is when a time watch fires; Expires is when any watch ends on its own (both RFC 3339).
	Due     string `json:"due,omitempty"`
	Expires string `json:"expires,omitempty"`
	// RepliesUntil is until when the member lets the session answer a Teams watch's mentions without a
	// confirmation each (RFC 3339).
	RepliesUntil string `json:"repliesUntil,omitempty"`
	// By is the child session that asked for the watch with notify parent; empty otherwise.
	By string `json:"by,omitempty"`
	// Error is the subject's last read error: the provider is not answering.
	Error string `json:"error,omitempty"`
	// Title, State, Checks and Merge are what the latest successful read of a pull request saw
	// (nothing for other watches, and nothing before the first read). Title is the PR author's
	// text; the Console renders it as text only. PolledAt is when the provider's answer behind
	// them was read (RFC 3339), so a stale view is recognisable.
	Title    string           `json:"title,omitempty"`
	State    string           `json:"state,omitempty"`
	Checks   *watchChecksWire `json:"checks,omitempty"`
	Merge    string           `json:"merge,omitempty"`
	PolledAt string           `json:"polledAt,omitempty"`
	// Stale says the chips are in part what an earlier read saw: the latest read could not
	// refresh them.
	Stale bool `json:"stale,omitempty"`
}

// watchChecksWire is the CI of a pull request's head commit. State is "running", "passed" or
// "failed" or "partial"; the counts are 0 when the provider's read does not count them.
type watchChecksWire struct {
	State   string `json:"state"`
	Total   int    `json:"total,omitempty"`
	Pending int    `json:"pending,omitempty"`
	Failed  int    `json:"failed,omitempty"`
	// Partial says some checks were not read: Pending and Failed are then what was seen, at least.
	Partial bool `json:"partial,omitempty"`
}

// watchRowsWire lists name's live watches for the transcript poll. It reads the engine's
// memory only (no provider call) and returns nil when there are none, so a session without
// watches adds nothing to the answer. A notify-parent watch is owned by the parent, so it
// lists here under the parent.
func watchRowsWire(name string) []watchRowWire {
	var out []watchRowWire
	for _, l := range watchEngine().List(name) {
		out = append(out, watchRowOf(l))
	}
	return out
}

// watchErrorRunes bounds the error text on the wire. The engine stores a provider or MCP
// transport error verbatim, and the poll repeats every row's copy on each answer.
const watchErrorRunes = 200

// watchTitleRunes bounds a PR title on the wire, for the same reason.
const watchTitleRunes = 200

// watchWireText cuts s to at most max runes (never mid-rune), marking a cut with an ellipsis.
func watchWireText(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max-1]) + "…"
}

func watchRowOf(l watch.Listed) watchRowWire {
	row := watchRowWire{ID: l.ID, Source: l.Source, Ref: watchWireText(l.Ref, 300), Types: l.Types, URL: watchWireText(l.URL, 500), By: l.Requester,
		Name:  watchWireText(strings.Join(strings.Fields(l.Name), " "), watchTitleRunes),
		Error: watchWireText(strings.Join(strings.Fields(l.LastErr), " "), watchErrorRunes)}
	if row.Types == nil {
		row.Types = []string{}
	}
	if !l.Due.IsZero() {
		row.Due = l.Due.UTC().Format(time.RFC3339)
	}
	if !l.Expires.IsZero() {
		row.Expires = l.Expires.UTC().Format(time.RFC3339)
	}
	if time.Now().Before(l.RepliesUntil) {
		row.RepliesUntil = l.RepliesUntil.UTC().Format(time.RFC3339)
	}
	if v := l.View; v != nil {
		row.Title = watchWireText(strings.Join(strings.Fields(v.Title), " "), watchTitleRunes)
		row.State = v.State
		row.Merge = v.Merge
		if v.Checks.State != "" {
			row.Checks = &watchChecksWire{State: v.Checks.State, Total: v.Checks.Total, Pending: v.Checks.Pending, Failed: v.Checks.Failed, Partial: v.Checks.Partial}
		}
		// When the answer behind the view was read: not the last poll, which a failed read or a
		// cached answer moves without refreshing anything.
		if !v.ReadAt.IsZero() {
			row.PolledAt = v.ReadAt.UTC().Format(time.RFC3339)
		}
		row.Stale = v.Stale
	}
	return row
}
