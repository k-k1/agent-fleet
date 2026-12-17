package usagesvc

// Telling what is recorded by call id, for a conversation that carries its subagents' turns among
// its own, ordered by time (agents.InterleavedSubagentRecorder). A position cannot tell it there: a
// subagent's answer can appear late, ahead of turns already folded, and moves each of them up.
//
// The grouping into rows is the one every kind has. A row is then cut down to the calls that are not
// recorded yet.

import (
	"fmt"
	"maps"
	"slices"
	"strings"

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

// conversationID names the conversation a reading is of: its own first prompt, which a read that
// lost its later pages still has. "" when it has none.
func conversationID(turns []transcript.Turn) string {
	for _, t := range turns {
		if t.Role == "user" && !t.Sidechain && !t.Compact && t.AnchorID != "" {
			return usageRefKey(t.AnchorID)
		}
	}
	return ""
}

// bareCall ends an entry of usageFoldMark.Calls whose call was recorded without input figures.
const bareCall = "~"

// recordedCalls is mark's calls by id hash; true when input figures were recorded with the call.
func recordedCalls(mark usageFoldMark) map[string]bool {
	held := make(map[string]bool, len(mark.Calls))
	for _, k := range mark.Calls {
		h, bare := strings.CutSuffix(k, bareCall)
		held[h] = !bare
	}
	return held
}

func hasInput(t transcript.Turn) bool { return t.InTok+t.CacheRead+t.CacheCreate > 0 }

// foldsByID reports that a watermark can be kept by call id: it already is, or nothing has been
// recorded under it. One written by position stays by position: it does not name its conversation
// or its calls, and guessing which ones it counted records some twice.
func foldsByID(mark usageFoldMark) bool {
	return mark.Floors != nil || (mark.Groups == 0 && len(mark.OrphanKeys) == 0)
}

// foldByIDUsage is the rest of foldSessionUsageWithTurns for such a watermark. turns have been
// through withCallIDs and rows is turns folded as they stand.
func foldByIDUsage(m session.Meta, st *usageFoldState, mark usageFoldMark, turns []transcript.Turn, rows []usageTurnRow, includeTrailing bool) (int, error) {
	replayed := len(mark.Pending)
	if replayed > 0 {
		// An earlier pass saved this batch and did not finish it. The aggregation drops the rows
		// that had landed.
		if err := usagex.AppendRows(mark.Pending); err != nil {
			return 0, err
		}
		mark.Pending = nil
		st.Sessions[m.Name] = mark
	}
	was := mark
	held := recordedCalls(was)
	mark.Calls, mark.OrphanKeys = slices.Clip(was.Calls), slices.Clip(was.OrphanKeys)
	noted := map[string]bool{}
	note := func(t transcript.Turn) {
		h := usageRefKey(t.AnchorID)
		if _, ok := held[h]; ok || noted[h] {
			return
		}
		noted[h] = true
		if !hasInput(t) {
			h += bareCall
		}
		mark.Calls = append(mark.Calls, h)
	}
	// Another conversation in the same session (a new or resumed one): what is older than the
	// newest recorded turn when it is first met is its history, not this session's spend. The first
	// one met has nothing recorded before it, so it gets no floor and keeps none.
	conv := conversationID(turns)
	floor, known := was.Floors[conv]
	if !known {
		floor = was.LastTS
		mark.Floors = maps.Clone(was.Floors)
		if mark.Floors == nil {
			mark.Floors = map[string]string{}
		}
		mark.Floors[conv] = floor
	}
	// A running call can still grow. Its whole row waits, so that the row is written with its
	// final figures. By id, not position: one message can give two turns (a failed compaction's
	// error and its cost).
	running := map[string]bool{}
	for _, t := range turns {
		if t.Open && !includeTrailing && isUsageCall(t) {
			running[t.AnchorID] = true
		}
	}

	var out []usagex.Record
	sequence := 0
	for _, r := range rows {
		if !r.Orphan {
			sequence++
		}
		if slices.ContainsFunc(r.at, func(i int) bool { return running[turns[i].AnchorID] }) {
			continue
		}
		var fresh []transcript.Turn
		joined, inputRecorded := false, false
		for _, i := range r.at {
			t := turns[i]
			switch carried, ok := held[usageRefKey(t.AnchorID)]; {
			case ok:
				joined = true
				inputRecorded = inputRecorded || carried
			// Strictly older: a timestamp has whole seconds, and the newest turn's second can
			// hold a call of the new conversation.
			case floor != "" && usageTSAfter(floor, t.TS):
			default:
				fresh = append(fresh, t)
				note(t)
			}
		}
		if len(fresh) == 0 {
			continue
		}
		if len(fresh) < len(r.at) {
			part := foldTurnRows(fresh, true) // one side's calls only: a single row
			if len(part) == 0 {
				continue
			}
			part[0].Trigger = r.Trigger
			if joined {
				part[0].lateJoin(inputRecorded)
			}
			r = part[0]
		}
		if r.Orphan {
			mark.OrphanKeys = append(mark.OrphanKeys, r.OrphanKey)
		} else {
			mark.Groups++
			r.Idx = mark.Groups
			mark.LastTS, mark.LastIdx = laterUsageTS(mark.LastTS, r.TS), r.LastIdx
		}
		out = append(out, usageRecordsOf(m, r)...)
	}
	// An Agent from before Calls reads Groups as the number of turns of the sequence. Keeping it no
	// lower than that stops a rollback from appending them all again.
	mark.Groups, mark.Uncapped = max(mark.Groups, sequence), true

	out = dropGatewayCounted(m, out)
	if len(out) > 0 {
		// Saved before it is appended: a pass after a crash in between would otherwise number the
		// rows anew, and a late call ahead of them would take a written row's number.
		mark.Pending = out
		st.Sessions[m.Name] = mark
		if err := writeUsageFoldState(*st); err != nil {
			st.Sessions[m.Name] = was
			return replayed, err
		}
		if err := usagex.AppendRows(out); err != nil {
			return replayed, err // Pending stays: the next pass replays it
		}
		mark.Pending = nil
	}
	st.Sessions[m.Name] = mark
	return replayed + len(out), nil
}

// lateJoin marks a row that adds to a turn already recorded, so that the turn is not counted
// again. The turn's input and cache figures replace rather than add, so they are left out when a
// recorded call already carried them.
func (r *usageTurnRow) lateJoin(inputRecorded bool) {
	r.tokensOnly, r.ctx = true, r.Tokens.In+r.Tokens.CacheRead+r.Tokens.CacheCreate
	if !inputRecorded {
		return
	}
	r.Tokens.In, r.Tokens.CacheRead, r.Tokens.CacheCreate = 0, 0, 0
	for i := range r.segs {
		r.segs[i].Tokens.In, r.segs[i].Tokens.CacheRead, r.segs[i].Tokens.CacheCreate = 0, 0, 0
	}
}
