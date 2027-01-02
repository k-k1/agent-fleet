package assistmain

// What counts as waiting, and what a summary spends its few suggestions on. The Console counts by the
// same rule (console/src/features/assistant/facts.ts); testdata/todo_count.json holds both to it.

import (
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
)

// kindWorkItem is a fact of the Control Plane's.
const kindWorkItem = "work_item"

// backlog is a work item that waits for nobody: merely open, with no session of the member's.
func backlog(f Fact) bool {
	return f.Kind == kindWorkItem && len(f.Started) == 0 && slices.Equal(f.Reasons, []string{"open"})
}

// counted is how many things of facts wait: none of the backlog, and the working copies as one.
func counted(facts []Fact) (n int) {
	copies := false
	for _, f := range facts {
		switch {
		case backlog(f):
		case f.Kind == assistfacts.KindWorkingCopy:
			copies = true
		default:
			n++
		}
	}
	if copies {
		n++
	}
	return n
}

// beyond is how many things of all a message that names shown leaves to "To do".
func beyond(all, shown []Fact) int { return max(0, counted(all)-counted(shown)) }

// candidates are the facts of all a summary may name, in their order: the first working copy for all
// of them, so that a long list of copies leaves a model room for the rest. The backlog is among them
// only when nothing else waits, or for its newest item first seen after since, the last summary.
func candidates(all []Fact, since time.Time) []Fact {
	copied := false
	rest := slices.DeleteFunc(slices.Clone(all), func(f Fact) bool {
		if f.Kind != assistfacts.KindWorkingCopy {
			return backlog(f)
		}
		again := copied
		copied = true
		return again
	})
	if len(rest) == 0 {
		return all
	}
	var fresh *Fact
	newest := since
	for i, f := range all {
		if at, err := time.Parse(time.RFC3339, f.Since); backlog(f) && !since.IsZero() && err == nil && at.After(newest) {
			fresh, newest = &all[i], at
		}
	}
	if fresh != nil {
		rest = append(rest, *fresh)
	}
	return rest
}

// named are the facts a summary in fixed wording names: the first candidates.
func named(all []Fact, since time.Time) []Fact {
	c := candidates(all, since)
	return append([]Fact{}, c[:min(len(c), maxProposals)]...)
}

// lastSummary is the instant of the newest summary, zero without one.
func (r record) lastSummary() (at time.Time) {
	for _, m := range r.Messages {
		if t, err := time.Parse(time.RFC3339, m.At); m.Kind == KindSummary && err == nil && t.After(at) {
			at = t
		}
	}
	return at
}
