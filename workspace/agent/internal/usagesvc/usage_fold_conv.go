package usagesvc

// A slot can leave a conversation while the fold holds rows of it back (transcript.Turn.Open):
// opencode's /new while a subagent runs. The slot's watermark counts rows, so it can neither
// leave that gap nor follow two conversations. A conversation that has had rows held therefore
// gets a watermark of its own, and is read by its id once the slot is elsewhere.

import (
	"maps"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// usageConvMark is the watermark of one conversation of a slot.
type usageConvMark struct {
	Mark usageFoldMark `json:"mark"`
	// Left: the slot has been on another conversation since. Rows are keyed from then on: the
	// other conversation's rows move the ledger's (ref, idx) high-water, which would drop these
	// as replays.
	Left bool `json:"left,omitempty"`
	// Quiet: it has finished and its newest turn is older than usageAgentQuiet. Its last turn is
	// recorded by then, and it is no longer read while the slot is elsewhere.
	Quiet bool `json:"quiet,omitempty"`
}

// foldSessionReading folds the slot's reading, and then every conversation the slot has left
// with rows held. ok is whether the reading was whole. changed reports a watermark to save even
// when no row was appended.
func foldSessionReading(m session.Meta, st *usageFoldState, turns []transcript.Turn, ok, includeTrailing bool) (n int, changed bool, err error) {
	reader, has := usageConversationsOf(m.Kind)
	current := ""
	if has && len(turns) > 0 {
		current = turns[0].Conv
	}
	if c, tracked := st.Sessions[m.Name].Convs[current]; tracked {
		woke := c.Quiet
		c.Quiet = false
		if n, changed, err = foldConvMark(m, current, &c, turns, includeTrailing); err != nil {
			return n, false, err
		}
		changed = changed || woke
		st.Sessions[m.Name].Convs[current] = c
		// The slot's watermark covers whatever was recorded while the slot was on it, so that a
		// copy of this conversation (a fork in the same slot) is not recorded again.
		mark := st.Sessions[m.Name]
		if advanceUsageMark(&mark, c.Mark) {
			st.Sessions[m.Name] = mark
			changed = true
		}
	} else {
		before := st.Sessions[m.Name]
		if n, err = foldSessionUsageWithTurns(m, st, turns, includeTrailing); err != nil {
			return n, false, err
		}
		mark := st.Sessions[m.Name]
		// A renumbering with nothing to append still has to be saved.
		changed = mark.KeyedReconciled != before.KeyedReconciled || mark.PiLegacy != before.PiLegacy
		if current != "" && !includeTrailing && current == reader.RecordedConversation(m) &&
			slices.ContainsFunc(turns, func(t transcript.Turn) bool { return t.Open }) {
			held := mark
			held.Convs, held.Stamp = nil, ""
			held.OrphanKeys = slices.Clone(mark.OrphanKeys)
			if mark.Convs == nil {
				mark.Convs = map[string]usageConvMark{}
			}
			mark.Convs[current] = usageConvMark{Mark: held}
			st.Sessions[m.Name] = mark
			changed = true
		}
	}
	// A failed reading does not say which conversation the slot is on. A settle has no later pass,
	// so it takes them all anyway.
	if !has || !ok && !includeTrailing {
		return n, changed, nil
	}
	convs := st.Sessions[m.Name].Convs
	for _, id := range slices.Sorted(maps.Keys(convs)) {
		c := convs[id]
		if id == current || c.Quiet {
			continue
		}
		changed = changed || !c.Left
		c.Left = true
		// Another slot that records it now folds the whole conversation under its own name, so
		// following it here too would record the same calls twice.
		if recordedByAnother(reader, m, id) {
			delete(convs, id)
			changed = true
			continue
		}
		r := reader.ConversationUsage(m, id)
		if r.Gone {
			delete(convs, id)
			changed = true
			continue
		}
		if r.OK {
			// A conversation the slot has left gets no next prompt to close its last turn. A quiet
			// spell closes it instead, and not the mere end of everything running: a subagent's
			// answer can still wake the conversation and add to that turn.
			quiet := !r.Live && usageTurnsQuiet(r.Turns)
			k, ch, err := foldConvMark(m, id, &c, r.Turns, includeTrailing || quiet)
			if err != nil {
				return n, changed, err
			}
			c.Quiet = quiet
			n, changed = n+k, changed || ch || quiet
		}
		convs[id] = c
	}
	return n, changed, nil
}

// advanceUsageMark raises mark to cover what other covers, and reports a change.
func advanceUsageMark(mark *usageFoldMark, other usageFoldMark) (changed bool) {
	if other.Groups > mark.Groups {
		mark.Groups, changed = other.Groups, true
	}
	if usageTSAfter(other.LastTS, mark.LastTS) {
		mark.LastTS, mark.LastIdx, changed = other.LastTS, other.LastIdx, true
	}
	for _, key := range other.OrphanKeys {
		if !slices.Contains(mark.OrphanKeys, key) {
			mark.OrphanKeys, changed = append(mark.OrphanKeys, key), true
		}
	}
	return changed
}

// foldConvMark folds one conversation's reading against its own watermark.
func foldConvMark(m session.Meta, id string, c *usageConvMark, turns []transcript.Turn, includeTrailing bool) (int, bool, error) {
	conv := ""
	if c.Left {
		conv = id
	}
	st := &usageFoldState{Sessions: map[string]usageFoldMark{m.Name: c.Mark}}
	n, err := foldTurnsIntoMark(m, st, turns, includeTrailing, conv)
	if err != nil {
		return n, false, err
	}
	before := c.Mark
	c.Mark = st.Sessions[m.Name]
	return n, n > 0 || c.Mark.KeyedReconciled != before.KeyedReconciled, nil
}

// usageTurnsQuiet reports that the newest turn is older than usageAgentQuiet.
func usageTurnsQuiet(turns []transcript.Turn) bool {
	last := ""
	for _, t := range turns {
		if t.TS != "" {
			last = laterUsageTS(last, t.TS)
		}
	}
	at, err := time.Parse(time.RFC3339, last)
	return err == nil && time.Since(at) > usageAgentQuiet
}

// recordedByAnother reports that a session other than m records conversation id as its own.
func recordedByAnother(reader agents.UsageConversations, m session.Meta, id string) bool {
	return slices.ContainsFunc(session.ListMetas(), func(o session.Meta) bool {
		return o.Name != m.Name && o.Kind == m.Kind && reader.RecordedConversation(o) == id
	})
}

// usageConversationsOf reports agents.UsageConversations, by exact registry key.
func usageConversationsOf(kind string) (agents.UsageConversations, bool) {
	a, ok := sessionx.RegisteredAgent(kind)
	if !ok {
		return nil, false
	}
	c, ok := a.(agents.UsageConversations)
	return c, ok
}
