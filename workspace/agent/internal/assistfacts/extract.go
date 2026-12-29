package assistfacts

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

const (
	// extractRunes caps one extract. It is the start of the text: agents put the outcome first, and
	// the session itself is one press away.
	extractRunes = 800
	// maxExtracts caps the sessions of one collection.
	maxExtracts = 20
	// recentTurn is how long ago a turn may have ended for its answer to be worth an extract.
	recentTurn = 24 * time.Hour
	// maxAnswerReads bounds the logs read for answers in one collection. More than maxExtracts,
	// because a log may have nothing to quote.
	maxAnswerReads = 2 * maxExtracts
)

// Why an extract has no text.
const (
	MissingUnreadable = "unreadable"
	MissingWithheld   = "withheld" // the scan found a secret, or could not vouch for the text
	// MissingUnproven: a turn ended, and the agent's log does not prove that it completed with a
	// final text, or the kind has no such log.
	MissingUnproven = "unproven"
)

// Extract is a short piece of one of the member's own sessions. Its text passed Clean.
//
// Before MCP results become a source (ADR 0159 step 2), a session that was given one has to be
// recognised here and left out (decision 3). No session is given one today.
type Extract struct {
	Session string `json:"session"`
	Kind    string `json:"kind"` // "question" | "plan" | "answer"
	// At is when the turn of an answer completed.
	At      string `json:"at,omitempty"`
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

// extracts answers what each waiting session asks, in the order of the facts, then the final answer
// of each session whose turn ended lately, newest first.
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
	answers, unread, ok := v.answers(ctx, maxExtracts-len(out))
	if !ok {
		return nil, 0
	}
	return append(out, answers...), left + unread
}

// answers quotes the sessions at rest, newest answer first, at most room of them; left counts the
// ones left out. ok is false when ctx ended first.
func (v *view) answers(ctx context.Context, room int) (out []Extract, left int, ok bool) {
	type dated struct {
		Extract
		at time.Time
	}
	var got []dated
	todo := v.finished()
	if room == 0 {
		return nil, len(todo), true
	}
	for i, d := range todo {
		if ctx.Err() != nil {
			return nil, 0, false
		}
		if i == maxAnswerReads {
			left = len(todo) - i
			break
		}
		if e, at, ok := v.answer(d); ok {
			got = append(got, dated{e, at})
		}
	}
	slices.SortStableFunc(got, func(a, b dated) int { return b.at.Compare(a.at) })
	for i, e := range got {
		if i == room {
			left += len(got) - i
			break
		}
		out = append(out, e.Extract)
	}
	return out, left, true
}

// ended is a session at rest whose newest turn may have ended lately.
type ended struct {
	m session.Meta
	// at orders the reads: the turn's end on the status record, or else the stop or the turn's
	// start. A stop deletes that record, and a resume writes one without an end.
	at time.Time
	// seen: the Agent's records show a turn of the last day, so a missing answer is told.
	seen bool
}

// finished lists the sessions at rest that may have an answer to quote. One that waits is quoted by
// what it asks, and what one at work says is not final.
func (v *view) finished() []ended {
	recent := func(s string) (time.Time, bool) {
		at, err := time.Parse(time.RFC3339, s)
		return at, err == nil && v.now.Sub(at) < recentTurn
	}
	var out []ended
	for _, s := range v.rows {
		m, known := v.metas[s.Name]
		if !known || gone(s) || stateless(s) || busy(s) || waitReason(s) != "" {
			continue
		}
		if end := v.ends[s.Name].At; end != "" {
			if at, ok := recent(end); ok {
				out = append(out, ended{m: m, at: at, seen: true})
			}
			continue
		}
		at, started := recent(v.r.TurnStart(m))
		stop, stopped := recent(s.StoppedAt)
		if stopped = stopped && !s.Alive; stopped {
			at = stop
		}
		if started || stopped {
			out = append(out, ended{m: m, at: at, seen: started})
		}
	}
	slices.SortStableFunc(out, func(a, b ended) int { return b.at.Compare(a.at) })
	return out
}

// answer quotes the turn that d ended with; ok is false when nothing is known to have ended.
//
// End and text come from one read of the agent's own log (agents.FinalAnswerReader). The Agent's
// records only take an answer away: they know of a turn that the log does not show yet.
func (v *view) answer(d ended) (e Extract, at time.Time, ok bool) {
	e = Extract{Session: d.m.Name, Kind: "answer"}
	end := v.ends[d.m.Name]
	var ans agents.FinalAnswer
	switch {
	case end.Reason != "":
		e.Missing = MissingUnproven // failed or stopped, whatever an older turn said
	default:
		var read, has bool
		ans, read, has = v.r.Answer(d.m)
		switch {
		case !has:
			e.Missing = MissingUnproven
		case !read:
			e.Missing = MissingUnreadable
		case !v.newest(d.m, ans):
			e.Missing = MissingUnproven
		}
	}
	// Asked after the read: a session that went away meanwhile is no longer this workspace's to
	// quote, and one that took up another turn has no last answer.
	if !v.r.Current(d.m) {
		return Extract{}, at, false
	}
	if e.Missing == "" && v.r.TurnEnd(d.m) != end {
		e.Missing = MissingUnproven
	}
	if e.Missing != "" {
		return e, d.at, d.seen
	}
	if v.now.Sub(ans.At) >= recentTurn {
		return Extract{}, at, false // stopped lately, at rest for longer
	}
	e.At = stamp(ans.At)
	return e.fill(ans.Text, v.r.Problem), ans.At, true
}

// newest reports that ans is there and is of this session's newest turn: not from before the
// session, nor from before the newest start. A fork copies its source's log, and a turn of the
// source can end while the fork is made, so a fork needs a start of its own.
func (v *view) newest(m session.Meta, ans agents.FinalAnswer) bool {
	start := v.r.TurnStart(m)
	if ans.Text == "" || start == "" && (m.ForkFrom != "" || m.SpendFrom != "") {
		return false
	}
	for _, from := range []string{m.CreatedAt, start} {
		if from == "" {
			continue
		}
		if at, err := time.Parse(time.RFC3339, from); err != nil || ans.At.Before(at) {
			return false
		}
	}
	return true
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
