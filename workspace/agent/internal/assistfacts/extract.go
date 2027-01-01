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
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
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
	// At is when an answer was written, or when its turn ended (agents.FinalAnswer).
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
		if !v.r.Current(v.metas[name]) || v.metas[name].FromMCP {
			continue // also one told what an MCP server answered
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
// ones left out, looked at or not. ok is false when ctx ended first.
func (v *view) answers(ctx context.Context, room int) (out []Extract, left int, ok bool) {
	todo := v.finished()
	if room == 0 {
		return nil, len(todo), true
	}
	if len(todo) > maxAnswerReads {
		left, todo = len(todo)-maxAnswerReads, todo[:maxAnswerReads]
	}
	var got []reading
	for _, d := range todo {
		if ctx.Err() != nil {
			return nil, 0, false
		}
		got = append(got, v.read(d))
	}
	// Judged only now: the other logs took their time, and the session may have gone on.
	type quoted struct {
		Extract
		at time.Time
	}
	var told []quoted
	for _, r := range got {
		if e, at, ok := v.quote(r); ok {
			told = append(told, quoted{e, at})
		}
	}
	slices.SortStableFunc(told, func(a, b quoted) int { return b.at.Compare(a.at) })
	for i, q := range told {
		if i == room {
			left += len(told) - i
			break
		}
		out = append(out, q.Extract)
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
		if !known || m.FromMCP || gone(s) || stateless(s) || busy(s) || waitReason(s) != "" {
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
	// A turn the Agent saw comes before a mere stop: a restart stops many old sessions at once, and
	// they would use up the reads.
	slices.SortStableFunc(out, func(a, b ended) int {
		if a.seen != b.seen {
			if a.seen {
				return -1
			}
			return 1
		}
		return b.at.Compare(a.at)
	})
	return out
}

// reading is what a session's log gave, with the Agent's records as they were before it was read.
type reading struct {
	ended
	end   status.TurnEndRead
	start string
	conv  string
	e     Extract
	said  time.Time // the answer's own time, zero without one
}

// read quotes the turn that d ended with. The text is scanned and cut here, so that no more than an
// extract of each log is held.
//
// End and text come from one read of the agent's own log (agents.FinalAnswerReader). The Agent's
// records only take an answer away: they know of a turn that the log does not show yet.
func (v *view) read(d ended) reading {
	r := reading{ended: d, end: v.ends[d.m.Name], start: v.r.TurnStart(d.m), conv: v.r.Conversation(d.m)}
	r.e = Extract{Session: d.m.Name, Kind: "answer", Missing: MissingUnproven}
	if r.end.Reason != "" {
		return r // failed or stopped, whatever an older turn said
	}
	ans, read, has := v.r.Answer(d.m)
	switch {
	case has && !read:
		r.e.Missing = MissingUnreadable
	case has && v.newest(r, ans):
		r.said, r.e.Missing, r.e.At = ans.At, "", stamp(ans.At)
		r.e = r.e.fill(ans.Text, v.r.Problem)
	}
	return r
}

// quote is the extract of a reading and the time that orders it, unless the session went away or on
// since; ok is false when there is nothing to tell. Without an answer that time is the Agent's.
func (v *view) quote(r reading) (e Extract, at time.Time, ok bool) {
	if !v.r.Current(r.m) {
		return Extract{}, at, false
	}
	if v.r.TurnEnd(r.m) != r.end || v.r.TurnStart(r.m) != r.start || v.r.Conversation(r.m) != r.conv {
		return Extract{Session: r.m.Name, Kind: "answer", Missing: MissingUnproven}, r.at, r.seen
	}
	if r.said.IsZero() {
		return r.e, r.at, r.seen
	}
	return r.e, r.said, v.now.Sub(r.said) < recentTurn // it may have stopped lately and be at rest for longer
}

// newest reports that there is an answer of this session's newest turn: not from before the
// session, nor from before the newest start, nor from the future, where a clock that was set back
// leaves it. A fork copies its source's log, and a turn of the source can end while the fork is
// made, so a fork needs a start of its own.
func (v *view) newest(r reading, ans agents.FinalAnswer) bool {
	if ans.Text == "" || r.start == "" && (r.m.ForkFrom != "" || r.m.SpendFrom != "") {
		return false
	}
	for _, from := range []string{r.m.CreatedAt, r.start} {
		if from == "" {
			continue
		}
		if at, err := time.Parse(time.RFC3339, from); err != nil || ans.At.Before(at) {
			return false
		}
	}
	return !ans.At.After(v.now.Add(time.Minute))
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
