package assistfacts

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

const (
	// extractRunes caps one extract. It is the start of the text: agents put the outcome first, and
	// the session itself is one press away.
	extractRunes = 800
	// maxExtracts caps the sessions of one collection.
	maxExtracts = 20
)

// Why an extract has no text.
const (
	MissingUnreadable = "unreadable"
	MissingWithheld   = "withheld" // the scan found a secret, or could not vouch for the text
)

// Extract is a short piece of one of the member's own sessions. Its text passed Clean.
//
// Before MCP results become a source (ADR 0159 step 2), a session that was given one has to be
// recognised here and left out (decision 3). No session is given one today.
type Extract struct {
	Session string `json:"session"`
	Kind    string `json:"kind"` // "question" | "plan"
	Text    string `json:"text,omitempty"`
	Cut     bool   `json:"cut,omitempty"`
	Missing string `json:"missing,omitempty"`
}

// Clean is the only way text of a session, a title or another person leaves for a model or a
// notification. The text is scanned whole and used whole or not at all; the cut comes after, because
// a cut through a key leaves two halves that no rule matches (ADR 0117 decision 2).
func Clean(s string, problem func(string) string, max int) (text string, cut, ok bool) {
	if !utf8.ValidString(s) || problem(s) != "" {
		return "", false, false
	}
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > max {
		return strings.TrimSpace(string(r[:max])), true, true
	}
	return s, false, true
}

// extracts answers what each waiting session asks, in the order of the facts.
func (c *Collector) extracts(ctx context.Context, v *view, facts []Fact) (out []Extract, left int) {
	for _, f := range facts {
		if f.Kind != KindSession || (f.Reasons[0] != "question" && f.Reasons[0] != "plan") {
			continue
		}
		if ctx.Err() != nil {
			return nil, 0 // nobody waits for it any more
		}
		name := f.Sessions[0].Name
		// A session that was moved away or archived while the other sources were read is no longer
		// this workspace's to quote.
		if !v.r.Current(v.metas[name]) {
			continue
		}
		if len(out) == maxExtracts {
			left++
			continue
		}
		e := Extract{Session: name, Kind: f.Reasons[0]}
		if a, ok := v.asks[name]; ok {
			e = e.fill(askText(a), v.r.Problem)
		} else {
			e.Missing = MissingUnreadable
		}
		out = append(out, e)
	}
	return out, left
}

func (e Extract) fill(text string, problem func(string) string) Extract {
	var ok bool
	if e.Text, e.Cut, ok = Clean(text, problem, extractRunes); !ok {
		e.Missing = MissingWithheld
	} else if e.Text == "" {
		e.Missing = MissingUnreadable
	}
	return e
}

func askText(a sessionx.Ask) string {
	if a.Kind == "plan" {
		return a.Plan
	}
	var b strings.Builder
	for _, q := range a.Questions {
		b.WriteString(q.Question + "\n")
		for _, o := range q.Options {
			b.WriteString("- " + o.Label + "\n")
		}
	}
	return b.String()
}
