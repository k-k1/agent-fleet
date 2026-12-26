package assistfacts

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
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
	MissingUnobserved = "unobserved" // no end of the turn was seen, so nothing is known to be final
	MissingUnreadable = "unreadable"
	MissingWithheld   = "withheld" // the scan found a secret, or could not vouch for the text
)

// Extract is a short piece of one of the member's own sessions. Its text passed Clean.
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

// extracts answers one extract for each session a fact names, in the order of the facts, then for
// those whose turn ended recently.
func (c *Collector) extracts(v *view, facts []Fact) (out []Extract, left int) {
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
	keep := map[string]Extract{}
	for _, name := range order {
		s, listed := rows[name]
		m, known := v.metas[name]
		if !listed || !known {
			continue
		}
		if len(out) == maxExtracts {
			left++
			continue
		}
		e, ok := c.extractOf(v, s, m)
		if !ok {
			continue
		}
		if e.Kind == "answer" && e.At != "" && e.Missing != MissingUnreadable {
			keep[name] = e
		}
		out = append(out, e)
	}
	c.answers = keep
	return out, left
}

// extractOf reads what s asks, else what it last answered. ok is false for a session that is at
// work: what it says then is not final.
func (c *Collector) extractOf(v *view, s session.Session, m session.Meta) (Extract, bool) {
	switch waitReason(s) {
	case "question", "plan":
		e := Extract{Session: s.Name, Kind: waitReason(s)}
		a, ok := v.r.Ask(m)
		if !ok || a.Kind != e.Kind {
			e.Missing = MissingUnreadable
			return e, true
		}
		return e.fill(askText(a), v.r.Problem), true
	}
	if s.Alive && s.State != "" && s.State != "idle" {
		return Extract{}, false
	}
	end := v.ends[s.Name]
	e := Extract{Session: s.Name, Kind: "answer", At: end.At}
	if end.At == "" {
		e.Missing = MissingUnobserved
		return e, true
	}
	if held, ok := c.answers[s.Name]; ok && held.At == end.At {
		return held, true
	}
	text, ok := v.r.Answer(m)
	// A turn that began meanwhile makes the newest text one that is still being written.
	if v.r.TurnEnd(m).At != end.At {
		return Extract{Session: s.Name, Kind: "answer", Missing: MissingUnobserved}, true
	}
	if !ok {
		e.Missing = MissingUnreadable
		return e, true
	}
	return e.fill(text, v.r.Problem), true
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

// finalAnswer is the last thing the agent itself said in the newest turn, "" when that turn has no
// text. It never reaches back past the newest user turn: an older answer is not this turn's.
func finalAnswer(turns []transcript.Turn) string {
	for i := len(turns) - 1; i >= 0; i-- {
		t := turns[i]
		if t.Sidechain {
			continue
		}
		if t.Role == "user" {
			return ""
		}
		if t.Role == "assistant" && strings.TrimSpace(t.Text) != "" {
			return t.Text
		}
	}
	return ""
}
