package usagesvc

// Telling what is recorded by call id, for a conversation that carries its subagents' turns among
// its own, ordered by time (agents.InterleavedSubagentRecorder). A position cannot tell it there: a
// subagent's answer can appear late, ahead of turns already folded, and moves each of them up.
//
// The grouping into rows is the one every kind has. Only which calls a row may still count differs:
// a recorded call takes part in the grouping and adds nothing.

import (
	"fmt"
	"slices"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// recordsByID reports agents.InterleavedSubagentRecorder, by exact registry key.
func recordsByID(kind string) bool {
	a, ok := sessionx.RegisteredAgent(kind)
	if !ok {
		return false
	}
	_, byID := a.(agents.InterleavedSubagentRecorder)
	return byID
}

// isUsageCall reports an event that is a call, as opposed to one that ends a logical turn.
func isUsageCall(t transcript.Turn) bool { return t.CostOnly || t.Role == "assistant" }

// withCallIDs gives a call that has no id a stand-in, so that it can be recorded at all.
func withCallIDs(turns []transcript.Turn) []transcript.Turn {
	out := slices.Clone(turns)
	for i := range out {
		if isUsageCall(out[i]) && out[i].AnchorID == "" {
			out[i].AnchorID = fmt.Sprintf("ts:%s#%d", out[i].TS, i)
		}
	}
	return out
}

// foldByIDUsage is the rest of foldSessionUsageWithTurns for such a conversation. turns have been
// through withCallIDs, mark through the renumberings, covered is the calls a keyed row recorded,
// and rows is turns folded as they stand.
func foldByIDUsage(m session.Meta, st *usageFoldState, mark usageFoldMark, turns []transcript.Turn, covered map[int]bool, rows []usageTurnRow, includeTrailing bool) (int, error) {
	recorded := map[string]bool{}
	for _, k := range mark.Calls {
		recorded[k] = true
	}
	calls := slices.Clip(mark.Calls)
	add := func(k string) {
		if !recorded[k] {
			recorded[k] = true
			calls = append(calls, k)
		}
	}
	// None of the recorded calls is in the reading: another conversation, or a watermark written by
	// position, which holds no ids. A call no newer than the newest recorded turn counts as
	// recorded then. A position is not asked: a late subagent call would move it.
	floor := mark.LastTS
	if slices.ContainsFunc(turns, func(t transcript.Turn) bool { return isUsageCall(t) && recorded[usageRefKey(t.AnchorID)] }) {
		floor = ""
	}
	skip := map[int]bool{}
	for i := range covered {
		skip[i] = true
	}
	// A running call can still grow, and its id finds it whenever it is done. By id, not position:
	// one message can give two turns (a failed compaction's error and its cost).
	running := map[string]bool{}
	for _, t := range turns {
		if t.Open && !includeTrailing && isUsageCall(t) {
			running[t.AnchorID] = true
		}
	}
	for i, t := range turns {
		if !isUsageCall(t) {
			continue
		}
		switch k := usageRefKey(t.AnchorID); {
		case recorded[k]:
			skip[i] = true
		case floor != "" && !usageTSAfter(t.TS, floor):
			add(k) // held: with a newer call recorded there is no floor on the next pass
			skip[i] = true
		case running[t.AnchorID]:
			skip[i] = true
		}
	}

	var out []usagex.Record
	groups := mark.Groups
	mark.OrphanKeys = slices.Clip(mark.OrphanKeys)
	for _, r := range foldCoveredTurnRows(turns, includeTrailing, skip) {
		// A skipped running call is in no row's totals, so its id is not noted.
		for _, id := range r.IDs {
			if !running[id] {
				add(usageRefKey(id))
			}
		}
		switch {
		case r.Orphan:
			// New: a keyed call recorded before is covered (dropKeyedCosts) and adds no cost.
			mark.OrphanKeys = append(mark.OrphanKeys, r.OrphanKey)
		case r.covered && !r.uncovered:
			continue
		default:
			groups++
			r.Idx = groups
			mark.LastTS, mark.LastIdx = laterUsageTS(mark.LastTS, r.TS), r.LastIdx
		}
		out = append(out, usageRecordsOf(m, r)...)
	}

	// An Agent from before Calls reads Groups as the number of turns of the sequence. Keeping it no
	// lower than that stops a rollback from appending them all again.
	positional := 0
	for _, r := range rows {
		if !r.Orphan {
			positional++
		}
	}
	mark.Groups, mark.Uncapped, mark.Calls = max(groups, positional), true, calls

	out = dropGatewayCounted(m, out)
	// As in foldSessionUsageWithTurns, the watermark does not move unless the rows were written.
	if len(out) > 0 {
		if err := usagex.AppendRows(out); err != nil {
			return 0, err
		}
	}
	st.Sessions[m.Name] = mark
	return len(out), nil
}
