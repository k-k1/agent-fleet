package usagesvc

import (
	"slices"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// A kind whose conversation carries its subagents' turns among its own, ordered by time
// (agents.InterleavedSubagentRecorder), cannot be recorded by one position: a subagent turn read
// late moves every later one past the watermark. So the conversation is recorded by position
// without them, and each subagent call by its id, as a subagent transcript's turns are
// (foldAgentRows).

// subagentCallsID names the one agent mark that holds a session's subagent calls.
const subagentCallsID = "calls"

// foldsApart reports whether the session is recorded that way: by kind, and only when nothing was
// recorded by one position over the whole reading, which cannot be split afterwards.
func foldsApart(kind string, mark usageFoldMark) bool {
	a, ok := sessionx.RegisteredAgent(kind)
	if !ok {
		return false
	}
	if _, ok := a.(agents.InterleavedSubagentRecorder); !ok {
		return false
	}
	return mark.Apart != nil || (mark.Groups == 0 && len(mark.OrphanKeys) == 0)
}

func foldApart(m session.Meta, st *usageFoldState, mark usageFoldMark, turns []transcript.Turn, includeTrailing bool) (int, error) {
	var own []transcript.Turn
	for _, t := range turns {
		if !t.Sidechain {
			own = append(own, t)
		}
	}
	inner := &usageFoldState{Sessions: map[string]usageFoldMark{}}
	if mark.Apart != nil {
		inner.Sessions[m.Name] = *mark.Apart
	}
	n, err := foldByPosition(m, inner, own, includeTrailing)
	if err != nil {
		return 0, err
	}
	pos := inner.Sessions[m.Name]
	mark.Apart = &pos
	// The outer fields hold the position over the whole reading, which is what an Agent without
	// Apart reads: rolled back to, it records none of this a second time.
	for _, r := range foldTurnRows(turns, includeTrailing) {
		switch {
		case !r.Orphan:
			mark.Groups = max(mark.Groups, r.Idx)
			mark.LastTS, mark.LastIdx = laterUsageTS(mark.LastTS, r.TS), r.LastIdx
		case !slices.Contains(mark.OrphanKeys, r.OrphanKey):
			mark.OrphanKeys = append(mark.OrphanKeys, r.OrphanKey)
		}
	}
	mark.Uncapped, mark.KeyedReconciled = true, true
	st.Sessions[m.Name] = mark
	sub, err := foldSubagentCalls(m, st, turns)
	return n + sub, err
}

// foldSubagentCalls records what each subagent call has grown by since it was last written. A call
// still running is recorded as it stands. The count includes a replayed batch, so that the mark
// without it is saved.
func foldSubagentCalls(m session.Meta, st *usageFoldState, turns []transcript.Turn) (int, error) {
	key := subagentMarkKey(m, subagentCallsID)
	mark := st.Subagents[key]
	replayed := len(mark.Pending)
	if replayed > 0 {
		if err := usagex.AppendRows(mark.Pending); err != nil {
			return 0, err
		}
		mark.Pending = nil
		st.Subagents[key] = mark
	}
	next, out := foldAgentRows(m, mark, sessionx.SubagentSource{ID: subagentCallsID}, subagentCallRows(turns))
	out = dropGatewayCounted(m, out)
	if len(out) == 0 {
		if len(next.Turns) > 0 { // no entry for a session that has no subagent
			st.Subagents[key] = next
		}
		return replayed, nil
	}
	saved := next
	saved.Pending = out
	st.Subagents[key] = saved
	if err := writeUsageFoldState(*st); err != nil {
		st.Subagents[key] = mark
		return replayed, err
	}
	if err := usagex.AppendRows(out); err != nil {
		return replayed, err // Pending stays: the next pass replays it
	}
	st.Subagents[key] = next
	return replayed + len(out), nil
}

// subagentCallRows gives each subagent call a row of its own, named by its id: grouping them as
// the conversation's turns are grouped would change a row when a call turns up between two.
func subagentCallRows(turns []transcript.Turn) []usageTurnRow {
	trigger := usagex.TriggerUser
	var ids []string
	calls := map[string][]transcript.Turn{}
	triggers := map[string]string{}
	for _, t := range turns {
		if t.Role != "assistant" && !t.CostOnly {
			if t.Role == "user" && !t.Compact {
				trigger = usageTriggerFromTurnSource(t.Source)
			}
			continue
		}
		if !t.Sidechain {
			continue
		}
		if _, ok := calls[t.AnchorID]; !ok {
			ids = append(ids, t.AnchorID)
			triggers[t.AnchorID] = trigger
		}
		calls[t.AnchorID] = append(calls[t.AnchorID], t)
	}
	var rows []usageTurnRow
	for _, id := range ids {
		for _, r := range foldTurnRows(calls[id], true) { // one call: one row
			// A cost-only call is a row like any other here: a keyed one could not grow.
			r.Trigger, r.IDs, r.Orphan, r.OrphanKey, r.perCall = triggers[id], []string{id}, false, "", true
			rows = append(rows, r)
		}
	}
	return rows
}
