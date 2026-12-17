package usagesvc

// The fold of a conversation that carries its subagents' turns among its own, ordered by time
// (agents.InterleavedSubagentRecorder). A position cannot tell what is recorded there: a subagent's
// answer can appear late, ahead of turns already folded, and moves each of them up.
//
// So the two are kept apart. The conversation's own calls only get appended, and the newest one
// recorded says where the new ones start. A subagent's call is a row of its own, recognised by its
// id and keyed in the ledger, with the totals written for it so later growth is added.

import (
	"fmt"
	"math"
	"slices"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// usageApartMark is the part of a session's watermark that names what is recorded by id.
type usageApartMark struct {
	// MainID and MainTS are the conversation's own newest recorded call. MainTS decides when
	// MainID is not in the reading (another conversation, a reverted one).
	MainID string `json:"mainID,omitempty"`
	MainTS string `json:"mainTS,omitempty"`
	// Subagent is every subagent call seen: the hash of its id and the totals written for it,
	// zero while it has not been recorded.
	Subagent []usageAgentTurn `json:"subagent,omitempty"`
}

// interleavesSubagents reports agents.InterleavedSubagentRecorder, by exact registry key.
func interleavesSubagents(kind string) bool {
	a, ok := sessionx.RegisteredAgent(kind)
	if !ok {
		return false
	}
	_, interleaved := a.(agents.InterleavedSubagentRecorder)
	return interleaved
}

// isUsageCall reports an event that is a call, as opposed to one that ends a logical turn.
func isUsageCall(t transcript.Turn) bool { return t.CostOnly || t.Role == "assistant" }

// foldApartUsage is foldSessionUsageWithTurns for such a conversation. mark has been through the
// renumberings and rows is the transcript folded as one sequence: both only matter for a watermark
// left by position.
func foldApartUsage(m session.Meta, st *usageFoldState, mark usageFoldMark, turns []transcript.Turn, covered map[int]bool, rows []usageTurnRow, includeTrailing bool) (int, error) {
	if len(turns) == 0 {
		return 0, nil // nothing to tell the recorded calls from
	}
	var apart usageApartMark
	if mark.Apart != nil {
		apart = *mark.Apart
		apart.Subagent = slices.Clone(apart.Subagent)
	} else {
		apart = seedApartMark(mark, turns, rows)
		mark.KeyedReconciled = true // MainID carries what the renumbering was for
	}
	main, mainCovered, found := unrecordedMainTurns(apart, turns, covered)
	floor := ""
	if !found && apart.MainID != "" {
		floor = apart.MainTS // another conversation's older subagent calls are not taken either
	}
	var out []usagex.Record
	groups := mark.Groups
	mark.OrphanKeys = slices.Clip(mark.OrphanKeys)
	for _, r := range foldCoveredTurnRows(main, includeTrailing, mainCovered) {
		switch {
		case r.Orphan:
			if slices.Contains(mark.OrphanKeys, r.OrphanKey) {
				continue
			}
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
	if t, ok := settledCall(main, includeTrailing); ok {
		apart.MainID, apart.MainTS = t.AnchorID, laterUsageTS(apart.MainTS, t.TS)
	}

	at := map[string]int{}
	for i, t := range apart.Subagent {
		at[t.IDs[0]] = i
	}
	for _, u := range subagentCalls(turns) {
		h := usageEventHash(u.id)
		i, known := at[h]
		if !known {
			i = len(apart.Subagent)
			apart.Subagent = append(apart.Subagent, usageAgentTurn{IDs: []string{h}})
			at[h] = i
			if floor != "" && !usageTSAfter(u.ts, floor) {
				// Held as recorded: once MainID is in the reading again there is no floor.
				apart.Subagent[i] = u.held(h)
				continue
			}
		}
		if u.open && !includeTrailing {
			continue // still growing: noted above, so a later pass takes it whatever its time
		}
		r, ok := u.row()
		if !ok {
			continue
		}
		rec, now, ok := subagentRecord(m, u.id, r, apart.Subagent[i])
		if !ok {
			continue
		}
		apart.Subagent[i] = now
		mark.LastTS = laterUsageTS(mark.LastTS, r.TS)
		out = append(out, rec)
	}

	// An Agent from before this change reads Groups as the number of turns of the one sequence.
	// Keeping it no lower than that stops a rollback from appending them all again.
	positional := 0
	for _, r := range rows {
		if !r.Orphan {
			positional++
		}
	}
	mark.Groups, mark.Uncapped, mark.Apart = max(groups, positional), true, &apart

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

// seedApartMark names by id what a watermark kept by position holds. It answers as the positional
// rule does (unfoldedTurnRows), this once.
func seedApartMark(mark usageFoldMark, turns []transcript.Turn, rows []usageTurnRow) usageApartMark {
	recorded := map[string]bool{}
	for _, r := range rows {
		if len(unfoldedTurnRows([]usageTurnRow{r}, mark)) > 0 {
			continue
		}
		for _, id := range r.IDs {
			recorded[id] = true
		}
	}
	apart := usageApartMark{MainTS: mark.LastTS}
	for _, t := range turns {
		if !t.Sidechain && isUsageCall(t) && recorded[t.AnchorID] {
			apart.MainID = t.AnchorID
		}
	}
	for _, u := range subagentCalls(turns) {
		h := usageEventHash(u.id)
		e := usageAgentTurn{IDs: []string{h}}
		if recorded[u.id] {
			e = u.held(h)
		}
		apart.Subagent = append(apart.Subagent, e)
	}
	return apart
}

// unrecordedMainTurns is the conversation's own turns without the calls the watermark holds, with
// the covered positions moved along. found is false when the newest recorded call is not in the
// reading; the calls newer than it are kept then.
func unrecordedMainTurns(apart usageApartMark, turns []transcript.Turn, covered map[int]bool) (out []transcript.Turn, outCovered map[int]bool, found bool) {
	last := -1
	if apart.MainID != "" {
		for i, t := range turns {
			if !t.Sidechain && isUsageCall(t) && t.AnchorID == apart.MainID {
				last = i
			}
		}
	}
	outCovered = map[int]bool{}
	for i, t := range turns {
		if t.Sidechain {
			continue
		}
		if isUsageCall(t) && (i <= last || last < 0 && apart.MainTS != "" && !usageTSAfter(t.TS, apart.MainTS)) {
			continue
		}
		if covered[i] {
			outCovered[len(out)] = true
		}
		out = append(out, t)
	}
	return out, outCovered, last >= 0
}

// settledCall is the newest call foldTurnRows is done with: the last one before the last boundary,
// or the last one at all when the trailing turn is folded too.
func settledCall(turns []transcript.Turn, includeTrailing bool) (settled transcript.Turn, ok bool) {
	var last transcript.Turn
	called := false
	for _, t := range turns {
		if isUsageCall(t) {
			last, called = t, true
		} else if called {
			settled, ok = last, true
		}
	}
	if includeTrailing {
		return last, called
	}
	return settled, ok
}

// usageSubCall is everything the transcript holds of one subagent call (one message id).
type usageSubCall struct {
	id, ts, trigger string
	turns           []transcript.Turn
	// open: it can still grow, or it is the transcript's trailing event.
	open bool
}

func subagentCalls(turns []transcript.Turn) []usageSubCall {
	var out []usageSubCall
	at := map[string]int{}
	trigger := usagex.TriggerUser
	for i, t := range turns {
		if !isUsageCall(t) {
			if t.Role == "user" && !t.Compact {
				trigger = usageTriggerFromTurnSource(t.Source)
			}
			continue
		}
		if !t.Sidechain {
			continue
		}
		id := t.AnchorID
		if id == "" {
			id = "ts:" + t.TS
		}
		j, ok := at[id]
		if !ok {
			j = len(out)
			at[id] = j
			out = append(out, usageSubCall{id: id, trigger: trigger})
		}
		u := &out[j]
		u.turns = append(u.turns, t)
		u.ts = laterUsageTS(u.ts, t.TS)
		u.open = u.open || t.Open || i == len(turns)-1
	}
	return out
}

// row is the call as one folded row, false when it has nothing to record (a cost-only call whose
// cost is zero).
func (u usageSubCall) row() (usageTurnRow, bool) {
	rows := foldTurnRows(u.turns, true)
	if len(rows) == 0 {
		return usageTurnRow{}, false
	}
	r := rows[0]
	r.Orphan, r.Idx, r.Sidechain, r.Trigger, r.segs = false, 0, true, u.trigger, nil
	return r, true
}

// held is the entry of a call whose totals as they stand count as written.
func (u usageSubCall) held(hash string) usageAgentTurn {
	r, _ := u.row()
	return usageAgentTurn{IDs: []string{hash}, In: r.Tokens.In, Out: r.Tokens.Out,
		CacheRead: r.Tokens.CacheRead, CacheCreate: r.Tokens.CacheCreate, CostUSD: r.CostUSD}
}

// subagentRecord is the ledger row of what r adds to was, and the totals written after it; false
// when it adds nothing. The rows of one call share a Call, so it is counted once.
func subagentRecord(m session.Meta, id string, r usageTurnRow, was usageAgentTurn) (usagex.Record, usageAgentTurn, bool) {
	delta := r
	// A call's input and output are its last step's, so a later reading can be smaller.
	delta.Tokens = usagex.Tokens{In: max(0, r.Tokens.In-was.In), Out: max(0, r.Tokens.Out-was.Out),
		CacheRead: max(0, r.Tokens.CacheRead-was.CacheRead), CacheCreate: max(0, r.Tokens.CacheCreate-was.CacheCreate)}
	delta.CostUSD = math.Max(0, r.CostUSD-was.CostUSD)
	if delta.CostUSD < 1e-9 {
		delta.CostUSD = 0
	}
	if delta.Tokens == (usagex.Tokens{}) && delta.CostUSD == 0 {
		return usagex.Record{}, was, false
	}
	now := usageAgentTurn{IDs: was.IDs, In: was.In + delta.Tokens.In, Out: was.Out + delta.Tokens.Out,
		CacheRead: was.CacheRead + delta.Tokens.CacheRead, CacheCreate: was.CacheCreate + delta.Tokens.CacheCreate,
		CostUSD: was.CostUSD + delta.CostUSD}
	rec := usageRecordOf(m, delta, "")
	rec.Key = m.Kind + ":" + m.Name + ":sub:" + id
	rec.Call = "sub:" + usageEventHash(m.Name+"\x00"+id)
	if was.In != 0 || was.Out != 0 || was.CacheRead != 0 || was.CacheCreate != 0 || was.CostUSD != 0 {
		// A growth row: its own key, and no input size since it holds a difference.
		rec.Key += fmt.Sprintf("#%d.%d.%d.%d.%g", now.In, now.Out, now.CacheRead, now.CacheCreate, now.CostUSD)
		rec.Ctx = 0
	}
	return rec, now, true
}
