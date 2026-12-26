package usagesvc

// A slot can leave a conversation while the fold holds rows of it back (transcript.Turn.Open):
// opencode's /new while a subagent runs. The slot's watermark counts rows, so it can neither
// leave that gap nor follow two conversations. A conversation that has had rows held therefore
// gets a watermark of its own, and is read by its id once the slot is elsewhere.
//
// An entry is never deleted while the slot exists: it is what keeps a conversation the slot
// returns to from being recorded again.

import (
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// usageRegistered remembers, for as long as this process lives, the conversations registered to
// follow and the newest Seen of each, by usageRegisteredKey: a state.json that could not be
// written must lose neither where the slot was nor what it had read. Guarded by usageFoldMu.
var usageRegistered = map[string]usageConvMark{}

func usageRegisteredKey(m session.Meta) string { return usageStatePath() + "\x00" + m.Name + "\x00" }

// rememberSeen keeps c.Seen for a pass that follows a failed save. Call it only when a reading
// raised Seen: a sweep of a settled session must not put back what FinalizeSessionUsage cleared.
// A conversation registered by an earlier process is not in usageRegistered yet, so c is
// remembered whole.
func rememberSeen(m session.Meta, id string, c usageConvMark) {
	key := usageRegisteredKey(m) + id
	r, ok := usageRegistered[key]
	if !ok {
		r = c
	}
	r.Seen = c.Seen
	usageRegistered[key] = r
}

// restoreRegisteredConvs puts back what a failed save kept out of the state: a registration, or
// only the newer Seen of one the state holds. Nothing else of a held entry is touched, because
// the rest of the remembered one is as old as its registration.
func restoreRegisteredConvs(m session.Meta, st *usageFoldState) (changed bool) {
	prefix := usageRegisteredKey(m)
	for key, c := range usageRegistered {
		id, ok := strings.CutPrefix(key, prefix)
		if !ok {
			continue
		}
		mark := st.Sessions[m.Name]
		if held, known := mark.Convs[id]; known {
			if seen := laterUsageTS(held.Seen, c.Seen); seen != held.Seen {
				held.Seen = seen
				mark.Convs[id] = held
				changed = true
			}
			continue
		}
		if mark.Convs == nil {
			mark.Convs = map[string]usageConvMark{}
		}
		mark.Convs[id] = c
		st.Sessions[m.Name] = mark
		changed = true
	}
	return changed
}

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
	restored := restoreRegisteredConvs(m, st)
	replayed, err := replayPendingConvs(st.Sessions[m.Name].Convs)
	changed = restored || replayed
	if err != nil {
		return 0, changed, err
	}
	reader, has := usageConversationsOf(m.Kind)
	current, recorded := "", false
	if has && len(turns) > 0 {
		current, recorded = turns[0].Conv, turns[0].ConvRecorded
	}
	c, tracked := st.Sessions[m.Name].Convs[current]
	if !tracked && recorded && !includeTrailing && slices.ContainsFunc(turns, func(t transcript.Turn) bool { return t.Open }) {
		// foldConvMark saves it ahead of the first append.
		mark := st.Sessions[m.Name]
		c = usageConvMark{Mark: mark}
		c.Mark.Convs, c.Mark.Stamp, c.Mark.Keyed = nil, "", nil
		c.Mark.OrphanKeys = slices.Clone(mark.OrphanKeys)
		if mark.Convs == nil {
			mark.Convs = map[string]usageConvMark{}
		}
		mark.Convs[current] = c
		st.Sessions[m.Name] = mark
		usageRegistered[usageRegisteredKey(m)+current] = c
		tracked, changed = true, true
	}
	if tracked {
		changed = changed || c.Quiet
		c.Quiet = false
		if ok && c.see(turns) {
			changed = true
			rememberSeen(m, current, c)
		}
		st.Sessions[m.Name].Convs[current] = c
		var ch bool
		if n, ch, err = foldConvMark(m, st, current, turns, includeTrailing, true); err != nil {
			return n, changed || ch, err
		}
		changed = changed || ch
	} else {
		before := st.Sessions[m.Name]
		if n, err = foldSessionUsageWithTurns(m, st, turns, includeTrailing); err != nil {
			return n, changed, err
		}
		// A renumbering with nothing to append still has to be saved.
		mark := st.Sessions[m.Name]
		changed = changed || mark.KeyedReconciled != before.KeyedReconciled || mark.PiLegacy != before.PiLegacy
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
		turns = slices.DeleteFunc(slices.Clone(turns), func(t transcript.Turn) bool { return usageTSAfter(usageTurnTime(t), c.Seen) })
		quiet = true
	} else if c.see(turns) {
		changed = true
		rememberSeen(m, id, c)
	}
	convs[id] = c
	n, ch, err := foldConvMark(m, st, id, turns, includeTrailing || quiet, false)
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
		if ts := usageTurnTime(t); ts != "" {
			c.Seen = laterUsageTS(c.Seen, ts)
		}
	}
	return c.Seen != seen
}

// usageTurnTime is the turn's time with the fraction where the agent recorded one: two sessions
// can write within the same second.
func usageTurnTime(t transcript.Turn) string {
	if t.ExactTS != "" {
		return t.ExactTS
	}
	return t.TS
}

// usageRowSig identifies the call a row recorded, in whatever conversation it is read from.
func usageRowSig(r usagex.Record) string {
	return fmt.Sprintf("%s|%d|%d|%d|%d", r.TS, r.In, r.Out, r.CacheRead, r.CacheCreate)
}

// advanceUsageMark raises mark to cover what other covers, and reports a change.
func advanceUsageMark(mark *usageFoldMark, other usageFoldMark) (changed bool) {
	if other.Groups > mark.Groups {
		mark.Groups, changed = other.Groups, true
	}
	if other.KeyedReconciled && !mark.KeyedReconciled {
		mark.KeyedReconciled, changed = true, true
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
// with the advanced watermarks before it is appended (usageConvMark.Pending).
//
// current: the slot is on it. The slot's watermark then covers what is recorded too, so that a
// copy of this conversation (a fork in the same slot) is not recorded again.
func foldConvMark(m session.Meta, st *usageFoldState, id string, turns []transcript.Turn, includeTrailing, current bool) (int, bool, error) {
	convs := st.Sessions[m.Name].Convs
	c := convs[id]
	beforeConv, beforeSlot := c, st.Sessions[m.Name]
	conv := ""
	if c.Left {
		conv = id
	}
	c.Mark.Keyed = beforeSlot.Keyed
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
	c.Mark.Keyed = nil
	c.Pending = out
	convs[id] = c
	slot := beforeSlot
	changed := c.Mark.KeyedReconciled != beforeConv.Mark.KeyedReconciled
	if current {
		slot.OrphanKeys = slices.Clone(slot.OrphanKeys)
		changed = advanceUsageMark(&slot, c.Mark) || changed
	}
	if !current {
		for _, r := range out {
			if strings.HasPrefix(r.Key, usageConvKeyPrefix(m, id)) {
				slot.Keyed = append(slot.Keyed, usageRowSig(r))
			}
		}
	}
	st.Sessions[m.Name] = slot
	if len(out) == 0 {
		return n, changed, nil
	}
	if err := writeUsageFoldState(*st); err != nil {
		convs[id], st.Sessions[m.Name] = beforeConv, beforeSlot
		return 0, false, err
	}
	if err := usagex.AppendRows(out); err != nil {
		return 0, true, err // Pending stays: a later pass replays it
	}
	c.Pending = nil
	convs[id] = c
	return n, true, nil
}

// dropRecordedCopies removes from a row of copied calls what keyed says was recorded already. A
// copy carries no cost (the reading zeroes it), so a cost on such a row is what this conversation
// added to it, a compaction for one: that stays, without the tokens.
func dropRecordedCopies(recs []usagex.Record, keyed []string) []usagex.Record {
	out := recs[:0]
	for _, r := range recs {
		if slices.Contains(keyed, usageRowSig(r)) {
			if r.CostUSD == 0 {
				continue
			}
			r.In, r.Out, r.CacheRead, r.CacheCreate, r.Spend, r.Ctx = 0, 0, 0, 0, 0, 0
		}
		out = append(out, r)
	}
	return out
}

// usageConvKeyPrefix starts the ledger key of every row of conversation id recorded once left.
func usageConvKeyPrefix(m session.Meta, id string) string {
	return m.Kind + ":" + m.Name + ":conv:" + id + ":"
}

// replayPendingUsage appends what was saved and not appended, for every slot: a deleted session
// has no fold of its own left to do it.
func replayPendingUsage() {
	usageFoldMu.Lock()
	defer usageFoldMu.Unlock()
	st, lease := loadUsageFoldStateLocked()
	changed := false
	for name, mark := range st.Sessions {
		ch, err := replayPendingConvs(mark.Convs)
		changed = changed || ch
		if err != nil {
			log.Printf("usage: replay %s: %v", name, err)
		}
	}
	if !changed {
		releaseUsageFoldStateLocked(st, lease)
		return
	}
	if err := persistUsageFoldStateLocked(st); err != nil {
		log.Printf("usage: replay: watermark: %v", err)
	}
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
