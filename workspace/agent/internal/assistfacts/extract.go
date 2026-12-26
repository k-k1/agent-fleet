package assistfacts

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

const (
	// extractRunes caps one extract. It is the start of the text: agents put the outcome first, and
	// the session itself is one press away.
	extractRunes = 800
	// maxExtracts caps the sessions of one collection.
	maxExtracts = 20
	// recentTurn is how long ago a turn may have ended for its answer to be worth an extract when
	// no fact names the session.
	recentTurn = 24 * time.Hour
)

// Why an extract has no text.
const (
	MissingUnobserved = "unobserved" // the turn was not seen to complete, or the transcript does not show which text is its answer
	MissingUnfinished = "unfinished" // the turn failed or was stopped, so it has no final answer
	MissingUnreadable = "unreadable"
	MissingWithheld   = "withheld" // the scan found a secret, or could not vouch for the text
)

// Extract is a short piece of one of the member's own sessions. Its text passed Clean.
//
// Before MCP results become a source (ADR 0159 step 2), a session that was given one has to be
// recognised here and left out (decision 3). No session is given one today.
type Extract struct {
	Session string `json:"session"`
	Kind    string `json:"kind"` // "answer" | "question" | "plan"
	Text    string `json:"text,omitempty"`
	Cut     bool   `json:"cut,omitempty"`
	// At is the end of the turn the answer is from.
	At      string `json:"at,omitempty"`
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

// answer is a cached extract with the turn end it is of.
type answer struct {
	of status.TurnEndRead
	e  Extract
}

// extracts answers one extract for each session a fact names, in the order of the facts, then for
// those whose turn ended recently.
func (c *Collector) extracts(ctx context.Context, v *view, facts []Fact) (out []Extract, left int) {
	rows := map[string]session.Session{}
	var order []string
	seen := map[string]bool{}
	add := func(name string) {
		if !seen[name] {
			seen[name] = true
			order = append(order, name)
		}
	}
	for _, s := range v.rows {
		if !gone(s) {
			rows[s.Name] = s
		}
	}
	for _, f := range facts {
		for _, s := range f.Sessions {
			add(s.Name)
		}
	}
	for _, s := range v.rows {
		if end, err := time.Parse(time.RFC3339, v.ends[s.Name].At); err == nil && v.now.Sub(end) < recentTurn {
			add(s.Name)
		}
	}
	keep := map[string]answer{}
	for _, name := range order {
		s, listed := rows[name]
		m, known := v.metas[name]
		if ctx.Err() != nil {
			return nil, 0 // nobody waits for it any more
		}
		if !listed || !known || !v.says(s) {
			continue
		}
		if len(out) == maxExtracts {
			left++
			continue
		}
		e, of := c.extractOf(v, s, m)
		// Asked last, whether the text was read now or before: a session that was moved away or
		// archived while the other sources were read is no longer this workspace's to quote.
		if !v.r.Current(m) {
			continue
		}
		// Nor is an answer the last one once another turn has begun.
		if e.Kind == "answer" && v.r.TurnEnd(m) != of {
			e = Extract{Session: name, Kind: e.Kind, Missing: MissingUnobserved}
		}
		if e.Kind == "answer" && (e.Text != "" || e.Missing == MissingWithheld) {
			keep[name] = answer{of: of, e: e}
		}
		out = append(out, e)
	}
	c.answers = keep
	return out, left
}

// says reports that s has something to quote. A session at work has not: what it says then is not
// final.
func (v *view) says(s session.Session) bool {
	switch waitReason(s) {
	case "question", "plan":
		return true
	}
	return !stateless(s) && (!s.Alive || s.State == "idle")
}

// extractOf reads what s asks, else what it last answered.
func (c *Collector) extractOf(v *view, s session.Session, m session.Meta) (Extract, status.TurnEndRead) {
	end := v.ends[s.Name]
	switch why := waitReason(s); why {
	case "question", "plan":
		e := Extract{Session: s.Name, Kind: why}
		if a, ok := v.asks[s.Name]; ok {
			return e.fill(askText(a), v.r.Problem), end
		}
		e.Missing = MissingUnreadable
		return e, end
	}
	e := Extract{Session: s.Name, Kind: "answer", At: end.At}
	switch {
	case end.At == "" || !end.Exact:
		// An end that a poll took on elapsed time alone can be the previous turn's.
		e.Missing = MissingUnobserved
		return e, end
	case end.Reason != "":
		e.Missing = MissingUnfinished
		return e, end
	case !end.Completed:
		// Interrupted, or inferred from an idle screen: its last text may be half of an answer.
		e.Missing = MissingUnobserved
		return e, end
	}
	if held, ok := c.answers[s.Name]; ok && held.of == end {
		return held.e, end
	}
	turns, ok := v.r.Turns(m)
	if !ok {
		e.Missing = MissingUnreadable
		return e, end
	}
	text, ok := finalAnswer(turns, v.r.TurnStart(m), end.At, v.now)
	if !ok {
		e.Missing = MissingUnobserved
		return e, end
	}
	return e.fill(text, v.r.Problem), end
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

// answerSettle is how long after its turn's end an answer is quoted: an agent can run its Stop hook
// before the last lines of its log are written, and until then the newest text is an interim one.
const answerSettle = 10 * time.Second

// finalAnswer is the last thing the agent itself said in the turn that ran from start to end. ok is
// false when the transcript does not show that it is that turn's: the log can lag behind the record
// (its newest text is then of the turn before) or run ahead of it (the next one has begun), and
// either way the text is well formed and wrong. Both are written on this host's clock, and a turn's
// text is said after its start and before its end, so the time of the text itself decides, with no
// allowance. A log without times therefore never answers.
func finalAnswer(turns []transcript.Turn, start, end string, now time.Time) (text string, ok bool) {
	from, err1 := time.Parse(time.RFC3339, start)
	to, err2 := time.Parse(time.RFC3339, end)
	if err1 != nil || err2 != nil || now.Sub(to) < answerSettle {
		return "", false
	}
	for i := len(turns) - 1; i >= 0; i-- {
		t := &turns[i]
		if t.Sidechain || t.CostOnly {
			continue
		}
		if t.Open || t.Role != "assistant" {
			return "", false
		}
		text, more := closingText(t)
		if text == "" {
			if more {
				continue
			}
			return "", false
		}
		at, err := time.Parse(time.RFC3339, t.TS)
		return text, err == nil && !at.Before(from) && !at.After(to)
	}
	return "", false
}

// closingText is the text t ends on. What stands before a tool call was said on the way, and a turn
// that ends on the call itself is not finished. more: t says nothing either way, look before it.
func closingText(t *transcript.Turn) (text string, more bool) {
	if len(t.Parts) == 0 {
		return strings.TrimSpace(t.Text), true
	}
	var said []string
	for i := len(t.Parts) - 1; i >= 0; i-- {
		switch p := t.Parts[i]; p.Kind {
		case "text":
			said = append(said, p.Text)
			continue
		case "thinking", "userfile":
			continue
		}
		return joinSaid(said), false
	}
	return joinSaid(said), true
}

// joinSaid joins parts collected from the last to the first.
func joinSaid(said []string) string {
	slices.Reverse(said)
	return strings.TrimSpace(strings.Join(said, "\n\n"))
}
