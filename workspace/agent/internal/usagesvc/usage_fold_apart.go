package usagesvc

import (
	"maps"
	"slices"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// A kind whose conversation carries its subagents' turns among its own, ordered by time
// (agents.InterleavedSubagentRecorder), cannot be recorded by one position: a subagent turn read
// late moves every later one past the watermark. So the conversation is recorded by position
// without them, and each subagent call by its id.

// subagentCallsID names the one agent mark that holds a session's subagent calls.
const subagentCallsID = "calls"

// recordsApart reports agents.InterleavedSubagentRecorder, by exact registry key.
func recordsApart(kind string) bool {
	a, ok := sessionx.RegisteredAgent(kind)
	if !ok {
		return false
	}
	_, ok = a.(agents.InterleavedSubagentRecorder)
	return ok
}

// foldsApart reports whether the session is recorded that way: by kind, and only when nothing was
// recorded by one position over the whole reading, which cannot be split afterwards.
func foldsApart(kind string, mark usageFoldMark) bool {
	return recordsApart(kind) && (mark.Apart != nil || (mark.Groups == 0 && len(mark.OrphanKeys) == 0))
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
	// Apart reads: rolled back to, it records none of this a second time. The open turn is
	// covered too, since a subagent call in it is already recorded.
	for _, r := range foldTurnRows(turns, true) {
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

// foldSubagentCalls brings the ledger up to what each subagent call reads now. A call still
// running is recorded as it stands; one whose figures changed has its row taken back as it was
// written and a new one appended, so a change of model, route or input size cancels out exactly.
// The count includes a replayed batch, so that the mark without it is saved.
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
	next := usageAgentMark{Seq: mark.Seq, Wrote: maps.Clone(mark.Wrote)}
	if next.Wrote == nil {
		next.Wrote = map[string]usagex.Record{}
	}
	agent := usageAgentID(subagentCallsID)
	var out []usagex.Record
	for _, r := range subagentCallRows(turns) {
		id := usageEventHash(r.IDs[0])
		was, known := next.Wrote[id]
		rec := usageRecordOf(m, r, agent)
		rec.Ctx = rec.In + rec.CacheRead + rec.CacheCreate // the call's input size picks its price tier
		switch {
		case !known && sameFigures(rec, usagex.Record{}):
			continue // counted by the first row it has
		case known && sameFigures(rec, was):
			continue
		case known:
			next.Seq++
			out = append(out, takenBack(was, next.Seq))
			rec.TokensOnly = true // the call is counted by its first row
		}
		next.Seq++
		rec.Idx = next.Seq
		next.Wrote[id] = rec
		out = append(out, rec)
	}
	out = dropGatewayCounted(m, out)
	if len(out) == 0 {
		if len(next.Wrote) > 0 { // no entry for a session that has no subagent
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

// sameFigures compares what a row adds up to, not how it is filed: that is stamped partly from
// the session's current launch, which must not move calls already recorded.
func sameFigures(a, b usagex.Record) bool {
	return a.In == b.In && a.Out == b.Out && a.CacheRead == b.CacheRead && a.CacheCreate == b.CacheCreate && a.CostUSD == b.CostUSD
}

// takenBack is the row that cancels r, filed exactly as r was.
func takenBack(r usagex.Record, idx int) usagex.Record {
	r.Call, r.Idx, r.TokensOnly = chatx.RandUUID(), idx, true
	r.In, r.Out, r.CacheRead, r.CacheCreate = -r.In, -r.Out, -r.CacheRead, -r.CacheCreate
	r.Spend, r.CostUSD = -r.Spend, -r.CostUSD
	return r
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
			r.Trigger, r.IDs, r.Orphan, r.OrphanKey = triggers[id], []string{id}, false, ""
			rows = append(rows, r)
		}
	}
	return rows
}
