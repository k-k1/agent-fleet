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

// unnotedKeys is the keys of keyed rows whose calls are not recorded by id yet: an Agent that
// recorded by position left them, and no reading has shown their calls since.
func unnotedKeys(mark usageFoldMark) []string {
	held := map[string]bool{}
	for _, k := range mark.Calls {
		held[k] = true
	}
	var keys []string
	for _, k := range mark.OrphanKeys {
		if !held[usageRefKey(k)] {
			keys = append(keys, k)
		}
	}
	return keys
}

// foldByIDUsage is the rest of foldSessionUsageWithTurns for such a conversation. turns have been
// through withCallIDs, mark through the renumberings, rows is turns folded as they stand, and
// covered is the calls a keyed row of unnotedKeys recorded.
func foldByIDUsage(m session.Meta, st *usageFoldState, mark usageFoldMark, turns []transcript.Turn, covered map[int]bool, rows []usageTurnRow, includeTrailing bool) (int, error) {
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
	// A watermark written by position holds no ids. It is asked the positional way, once, and the
	// ids of what it holds are noted. Floors, not Calls, tells: a first pass can record nothing.
	positional := was.Floors == nil
	held := map[string]bool{}
	for _, k := range was.Calls {
		held[k] = true
	}
	mark.Calls, mark.OrphanKeys = slices.Clip(was.Calls), slices.Clip(was.OrphanKeys)
	note := func(t transcript.Turn) {
		k := usageRefKey(t.AnchorID)
		if !held[k] && !slices.Contains(mark.Calls[len(was.Calls):], k) {
			mark.Calls = append(mark.Calls, k)
		}
	}
	for i := range covered {
		note(turns[i])
		held[usageRefKey(turns[i].AnchorID)] = true
	}
	// Another conversation in the same session (a new or resumed one): what is no newer than the
	// newest recorded turn when it is first met is its history, not this session's spend. The first
	// one has no floor, and keeps none however the session switches.
	conv := conversationID(turns)
	floor, known := was.Floors[conv]
	if !known {
		for k := range was.Floors {
			if k != "" && conv != "" {
				floor = was.LastTS
			}
		}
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
		if positional && len(unfoldedTurnRows([]usageTurnRow{r}, was)) == 0 {
			for _, i := range r.at {
				note(turns[i])
			}
			continue
		}
		if slices.ContainsFunc(r.at, func(i int) bool { return running[turns[i].AnchorID] }) {
			continue
		}
		var fresh []transcript.Turn
		joined, inputRecorded := false, false
		for _, i := range r.at {
			switch t := turns[i]; {
			case held[usageRefKey(t.AnchorID)]:
				joined = true
				inputRecorded = inputRecorded || t.InTok+t.CacheRead+t.CacheCreate > 0
			case floor != "" && !usageTSAfter(t.TS, floor):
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
