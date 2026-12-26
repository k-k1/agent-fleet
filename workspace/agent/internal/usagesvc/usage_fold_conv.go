package usagesvc

// A slot can leave a conversation while the fold holds rows of it back (transcript.Turn.Open):
// opencode's /new while a subagent runs. The slot's watermark counts rows, so it can neither
// leave that gap nor follow two conversations. A conversation that has had rows held therefore
// gets a watermark of its own, and is read by its id once the slot is elsewhere.
//
// An entry is never deleted while the slot exists: it is what keeps a conversation the slot
// returns to from being recorded again.

import (
	"maps"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// usageConvMark is the watermark of one conversation of a slot.
type usageConvMark struct {
	Mark usageFoldMark `json:"mark"`
	// Left: the slot has been on another conversation since. Rows are keyed from then on: the
	// other conversation's rows move the ledger's (ref, idx) high-water, which would drop these
	// as replays.
	Left bool `json:"left,omitempty"`
	// Quiet: nothing more is read of it while the slot is elsewhere.
	Quiet bool `json:"quiet,omitempty"`
	// Seen is the newest turn time of the last reading taken while no other session had it.
	Seen string `json:"seen,omitempty"`
	// Pending is a batch saved ahead of its append. A row appended while Left is false is
	// positional: were the save to fail after it, a later keyed reading would record it twice.
	Pending []usagex.Record `json:"pending,omitempty"`
}

// foldSessionReading folds the slot's reading, and then every conversation the slot has left
// with rows held. ok is whether the reading was whole. changed reports a watermark to save even
// when no row was appended.
func foldSessionReading(m session.Meta, st *usageFoldState, turns []transcript.Turn, ok, includeTrailing bool) (n int, changed bool, err error) {
	if changed, err = replayPendingConvs(st.Sessions[m.Name].Convs); err != nil {
		return 0, changed, err
	}
	reader, has := usageConversationsOf(m.Kind)
	current := ""
	if has && len(turns) > 0 {
		current = turns[0].Conv
	}
	if c, tracked := st.Sessions[m.Name].Convs[current]; tracked {
		changed = changed || c.Quiet
		c.Quiet = false
		if ok {
			changed = c.see(turns) || changed
		}
		st.Sessions[m.Name].Convs[current] = c
		var ch bool
		if n, ch, err = foldConvMark(m, st, current, turns, includeTrailing); err != nil {
			return n, changed, err
		}
		changed = changed || ch
		// The slot's watermark covers whatever was recorded while the slot was on it, so that a
		// copy of this conversation (a fork in the same slot) is not recorded again.
		mark := st.Sessions[m.Name]
		if advanceUsageMark(&mark, mark.Convs[current].Mark) {
			st.Sessions[m.Name] = mark
			changed = true
		}
	} else {
		before := st.Sessions[m.Name]
		if n, err = foldSessionUsageWithTurns(m, st, turns, includeTrailing); err != nil {
			return n, changed, err
		}
		mark := st.Sessions[m.Name]
		// A renumbering with nothing to append still has to be saved.
		changed = changed || mark.KeyedReconciled != before.KeyedReconciled || mark.PiLegacy != before.PiLegacy
		if current != "" && !includeTrailing && current == reader.RecordedConversation(m) &&
			slices.ContainsFunc(turns, func(t transcript.Turn) bool { return t.Open }) {
			c := usageConvMark{Mark: mark}
			c.Mark.Convs, c.Mark.Stamp = nil, ""
			c.Mark.OrphanKeys = slices.Clone(mark.OrphanKeys)
			c.see(turns)
			if mark.Convs == nil {
				mark.Convs = map[string]usageConvMark{}
			}
			mark.Convs[current] = c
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
		if id == current || convs[id].Quiet {
			continue
		}
		k, ch, err := foldLeftConversation(m, st, reader, id, includeTrailing)
		n, changed = n+k, changed || ch
		if err != nil {
			return n, changed, err
		}
	}
	return n, changed, nil
}

// foldLeftConversation reads and folds conversation id, which the slot is no longer on.
func foldLeftConversation(m session.Meta, st *usageFoldState, reader agents.UsageConversations, id string, includeTrailing bool) (int, bool, error) {
	convs := st.Sessions[m.Name].Convs
	c := convs[id]
	changed := !c.Left
	c.Left = true
	// Another session that records it folds it under its own name from now on, and what it adds is
	// its own. What this slot had already seen is still taken here: that session can leave again
	// before it folds anything.
	taken := recordedByAnother(reader, m, id)
	r := reader.ConversationUsage(m, id)
	// A settle takes a whole reading even when nothing says what still runs: there is no later pass.
	if !r.OK || r.Unsure && !includeTrailing && !taken {
		convs[id] = c
		return 0, changed, nil
	}
	turns := r.Turns
	// A conversation the slot has left gets no next prompt to close its last turn. A quiet spell
	// closes it instead, and not the mere end of everything running: a subagent's answer can
	// still wake the conversation and add to that turn.
	quiet := !r.Live && !r.Unsure && !r.LastActive.IsZero() && time.Since(r.LastActive) > usageAgentQuiet
	if taken {
		turns = slices.DeleteFunc(slices.Clone(turns), func(t transcript.Turn) bool { return usageTSAfter(t.TS, c.Seen) })
		quiet = true
	} else {
		changed = c.see(turns) || changed
	}
	convs[id] = c
	n, ch, err := foldConvMark(m, st, id, turns, includeTrailing || quiet)
	if err != nil {
		return n, changed || ch, err
	}
	c = convs[id]
	c.Quiet = quiet
	convs[id] = c
	return n, changed || ch || quiet, nil
}

// see records the newest turn time of a reading, and reports a change.
func (c *usageConvMark) see(turns []transcript.Turn) bool {
	seen := c.Seen
	for _, t := range turns {
		if t.TS != "" {
			c.Seen = laterUsageTS(c.Seen, t.TS)
		}
	}
	return c.Seen != seen
}

// advanceUsageMark raises mark to cover what other covers, and reports a change.
func advanceUsageMark(mark *usageFoldMark, other usageFoldMark) (changed bool) {
	if other.Groups > mark.Groups {
		mark.Groups, changed = other.Groups, true
	}
	if ts := laterUsageTS(mark.LastTS, other.LastTS); ts != mark.LastTS {
		mark.LastTS, mark.LastIdx, changed = ts, other.LastIdx, true
	}
	for _, key := range other.OrphanKeys {
		if !slices.Contains(mark.OrphanKeys, key) {
			mark.OrphanKeys, changed = append(mark.OrphanKeys, key), true
		}
	}
	return changed
}

// foldConvMark folds one conversation's reading against its own watermark. The batch is saved
// with the advanced watermark before it is appended (usageConvMark.Pending).
func foldConvMark(m session.Meta, st *usageFoldState, id string, turns []transcript.Turn, includeTrailing bool) (int, bool, error) {
	convs := st.Sessions[m.Name].Convs
	c := convs[id]
	before := c
	conv := ""
	if c.Left {
		conv = id
	}
	one := &usageFoldState{Sessions: map[string]usageFoldMark{m.Name: c.Mark}}
	var out []usagex.Record
	n, err := foldTurnsIntoMark(m, one, turns, includeTrailing, conv, func(recs []usagex.Record) error {
		out = recs
		return nil
	})
	if err != nil {
		return 0, false, err
	}
	c.Mark = one.Sessions[m.Name]
	if len(out) == 0 {
		convs[id] = c
		return n, c.Mark.KeyedReconciled != before.Mark.KeyedReconciled, nil
	}
	c.Pending = out
	convs[id] = c
	if err := writeUsageFoldState(*st); err != nil {
		convs[id] = before
		return 0, false, err
	}
	if err := usagex.AppendRows(out); err != nil {
		return 0, true, err // Pending stays: the next pass replays it
	}
	c.Pending = nil
	convs[id] = c
	return n, true, nil
}

// replayPendingConvs appends what an earlier pass saved and did not finish.
func replayPendingConvs(convs map[string]usageConvMark) (changed bool, err error) {
	for _, id := range slices.Sorted(maps.Keys(convs)) {
		c := convs[id]
		if len(c.Pending) == 0 {
			continue
		}
		if err := usagex.AppendRows(c.Pending); err != nil {
			return changed, err
		}
		c.Pending = nil
		convs[id] = c
		changed = true
	}
	return changed, nil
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
