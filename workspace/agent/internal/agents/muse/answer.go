package muse

// The overview card's last answer: the newest COMPLETED answer in AF's item store, with when
// it was recorded and which model wrote it (agents.AnswerReader).
//
// Transcript() is not the source. It renders what the mirror shows — commentary before a tool
// call, the streaming fragments of an item still in flight, a cancelled draft — and a card
// line built from it jumps to a half-sentence while a turn runs, or to the failure of a newer
// turn. The rules here are the opposite: an answer is replaced only by a newer COMPLETED one.

import (
	"os"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

var (
	_ agents.AnswerReader = agentImpl{}
	_ agents.SlotPurger   = agentImpl{}
)

// answerCacheMax bounds the per-store cache: one entry holds a preview line, and a long-lived
// Agent sees sessions come and go.
const answerCacheMax = 256

// LastAnswer reads the store, re-parsing it only when it changed. The store is append-only and
// a long conversation holds whole tool outputs, so a parse per list refresh would be the
// heaviest thing the 4 s poll triggers.
//
// "Changed" is the file's identity as well as its size and mtime: a store replaced by another
// file of the same length and timestamp must not be served from the cache. The file is stat'ed
// before the parse and again after it. A write or replacement that lands during the parse
// makes the snapshot unreliable, so it is read again once and, if the file is still moving,
// reported as a failed read (the caller keeps the previous card and retries) rather than
// published. A store that is missing is a failed read too, unless it was deleted on purpose
// (Remove) or has not been written yet and never was: a replace in progress must not blank the
// card of a session that has spoken, and "known" is kept apart from the bounded cache so an
// eviction cannot turn it back into "never spoke".
//
// A running session is "in flight" unless its status says idle: only then can a phase-less
// message at the end of the store still turn out to be the sentence before a tool call. That
// is the fallback; a turn whose terminal AF recorded (turnend.go) is judged by it instead. A
// status file that exists but cannot be read says nothing, and is not idle: when the answer
// would hinge on it the read fails (the caller keeps the previous card and retries).
//
// A purge that lands while a read of the same slot is in progress must not be undone by that
// read: the Muse log survives the purge, so the validating stat still passes and the read would
// register the purged sid again. The read is registered before anything else it does
// (answerReads), a forget marks it, and a marked read answers its caller but publishes nothing.
func (agentImpl) LastAnswer(m session.Meta, alive bool) (agents.Answer, bool) {
	sid := slotSid(m)
	rd := beginAnswerRead(sid)
	defer endAnswerRead(sid, rd)
	st := openStore(sid)
	fl := flightOf(st.sid, alive)
	for attempt := 0; attempt < 2; attempt++ {
		fi, err := os.Stat(st.Path())
		if err != nil {
			if os.IsNotExist(err) {
				answerCacheMu.Lock()
				_, spoke := answerSpoke[st.sid]
				answerCacheMu.Unlock()
				return agents.Answer{}, !spoke // never written: readable, nothing to show
			}
			return agents.Answer{}, false
		}
		answerCacheMu.Lock()
		c, hit := answerCache[st.sid]
		answerCacheMu.Unlock()
		if hit && c.flight == fl && sameStoreFile(c.fi, fi) {
			return c.ans, true
		}
		items, meta, err := st.readItems()
		if err != nil {
			return agents.Answer{}, false
		}
		ans, undecided := lastAnswerWith(items, meta, fl)
		if undecided {
			return agents.Answer{}, false
		}
		ans.Ctx, ans.Spends = usageOf(items, meta)
		answerAfterRead()
		after, err := os.Stat(st.Path())
		if err != nil || !sameStoreFile(fi, after) {
			continue // moved under the read: do not publish this snapshot
		}
		answerCacheMu.Lock()
		if rd.forgotten {
			answerCacheMu.Unlock()
			return ans, true // forgotten meanwhile: answer this call, remember nothing
		}
		if len(answerCache) >= answerCacheMax {
			for k := range answerCache {
				if k != st.sid {
					delete(answerCache, k)
					break
				}
			}
		}
		answerCache[st.sid] = answerCacheEntry{fi: fi, flight: fl, ans: ans}
		if len(items) > 0 {
			answerSpoke[st.sid] = struct{}{}
		}
		answerCacheMu.Unlock()
		return ans, true
	}
	return agents.Answer{}, false
}

// readItems is itemsWithMeta for a reader that must tell a missing store from an empty one: the
// shared fold reports a store that vanished before the open as a conversation with no items,
// which would publish an empty card.
func (s *store) readItems() ([]msp.Item, map[string]itemMeta, error) {
	answerBeforeOpen()
	return s.readItemsFile(true)
}

// answerBeforeOpen runs between the reader's stat and its open; tests use it to take the file
// away in that window.
var answerBeforeOpen = func() {}

// usageOf is the context fill and spend trend the store's usage records give, through the
// fold every other kind's card uses. Most stores carry none (the host sends usage on its own
// notification, which AF does not store), so the turn rendering is skipped when no item has any.
func usageOf(items []msp.Item, meta map[string]itemMeta) (*session.ContextUsage, []int) {
	any := false
	for _, it := range items {
		if it.Usage != nil {
			any = true
			break
		}
	}
	if !any {
		return nil, nil
	}
	turns := turnsFromItems(items)
	for i := range turns {
		if turns[i].Role == "assistant" && turns[i].Model == "" {
			turns[i].Model = meta[turns[i].AnchorID].model
		}
	}
	ctx, spends := transcript.UsageFacts(turns, claude.TokenSpendMax)
	if ctx != nil {
		ctx.Model = "" // see agents.Answer.Ctx: the answer's model is Answer.Model
	}
	return ctx, spends
}

// answerAfterRead runs between a parse and the re-stat that validates it; tests use it to land
// a write in that window.
var answerAfterRead = func() {}

func sameStoreFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// forgetAnswer drops a store's cached answer and its "has spoken" mark: the store was deleted
// on purpose, so its absence is no longer a transient failure to paper over.
func forgetAnswer(sid string) {
	answerCacheMu.Lock()
	delete(answerCache, sid)
	delete(answerSpoke, sid)
	if rd := answerReads[sid]; rd != nil {
		rd.forgotten = true
		delete(answerReads, sid) // a read that starts after this one is not affected by it
	}
	answerCacheMu.Unlock()
}

// PurgeSlot forgets the slot's cached answer when its session is purged from the trash for good
// (agents.SlotPurger), so neither the entry nor the "has spoken" mark outlives the session.
func (agentImpl) PurgeSlot(m session.Meta, _ []session.Meta) { forgetAnswer(slotSid(m)) }

type answerCacheEntry struct {
	fi     os.FileInfo
	flight flight
	ans    agents.Answer
}

// flight is what the session's status says about a turn being in flight.
type flight int

const (
	flightIdle    flight = iota // no turn can be running
	flightRunning               // a turn may be running
	flightUnknown               // the status could not be read: neither of the above
)

// flightOf is the session's flight from its status file. A session that is not alive has no
// turn in flight whatever the file says.
func flightOf(sid string, alive bool) flight {
	if !alive {
		return flightIdle
	}
	state, known := status.LiveStateKnown(sid)
	switch {
	case !known:
		return flightUnknown
	case state == "idle":
		return flightIdle
	}
	return flightRunning
}

var (
	answerCacheMu sync.Mutex
	answerCache   = map[string]answerCacheEntry{}
	// answerSpoke marks the stores that were read with items in them. It outlives the cache's
	// evictions (an entry is a few bytes) and goes with Remove.
	answerSpoke = map[string]struct{}{}
	// answerReads holds the reads in progress per sid, and only those: an entry goes with its
	// last reader, so purged sessions leave nothing behind.
	answerReads = map[string]*answerRead{}
)

// answerRead is the reads of one slot that are in progress together. forgotten is set by a
// forget that landed meanwhile, which also unregisters the group: a read starting afterwards
// begins a new one and may publish.
type answerRead struct {
	refs      int
	forgotten bool
}

func beginAnswerRead(sid string) *answerRead {
	answerCacheMu.Lock()
	defer answerCacheMu.Unlock()
	rd := answerReads[sid]
	if rd == nil {
		rd = &answerRead{}
		answerReads[sid] = rd
	}
	rd.refs++
	return rd
}

func endAnswerRead(sid string, rd *answerRead) {
	answerCacheMu.Lock()
	defer answerCacheMu.Unlock()
	if rd.refs--; rd.refs == 0 && answerReads[sid] == rd {
		delete(answerReads, sid)
	}
}

// answerCandidate is one completed agentMessage that may be the turn's answer.
type answerCandidate struct {
	text, at, model string
	final           bool   // the host declared it the final answer
	valid           bool   // a phase-less message is dropped when the turn goes on or fails after it
	turn            string // the host turn the message belongs to, "" when the item names none
}

// lastAnswerOf folds the ordered items into the newest completed answer.
//
// An answer is the last qualifying message of a turn; a turn is the run of items between two
// things a person typed (a steered message is injected INTO a running turn and compaction sits
// beside turns, so neither closes one). Within a turn:
//   - `finalAnswer` beats everything, and `commentary` is never an answer.
//   - A message with no phase (older stores) is an answer only on completion evidence: nothing
//     that does work (a tool call, a delegation, even a child's, which sits behind the
//     sidechain filter) and no further message, steer, draft or error follows it, and the
//     evidence the turn ended with it. That evidence is the turn's own recorded terminal
//     (turnEnd) when there is one: `completed` proves it, and `cancelled` or `failed` rules the
//     message out, whatever the session's status says now. A turn with no terminal on record
//     (a store from before they were written, a turn AF did not watch end) falls back to a later
//     typed item closing the turn or no turn being in flight. Otherwise it may be the sentence
//     before the next tool call.
//   - Only `completed` messages count; a cancelled or failed draft, one the stream cut off, a
//     blank one and a subagent's own never do — and such a draft after a phase-less message
//     says the turn did not end with it.
//
// A newer turn without such an answer (in flight, failed, cancelled) leaves the previous
// answer in place.
func lastAnswerOf(items []msp.Item, meta map[string]itemMeta, inFlight bool) agents.Answer {
	var best agents.Answer
	var cands []answerCandidate
	ended := map[string]msp.ItemStatus{} // turn id -> how its recorded terminal ended it
	started := map[string]int{}          // turn id -> position of its first item
	for i, it := range items {
		if it.TurnID == nil || *it.TurnID == "" {
			continue
		}
		if it.Kind == itemKindTurnEnd {
			ended[*it.TurnID] = it.Status
		} else if _, ok := started[*it.TurnID]; !ok {
			started[*it.TurnID] = i
		}
	}
	// proven says the candidate's own turn has a recorded `completed` terminal.
	proven := func(c *answerCandidate) bool { return c.turn != "" && ended[c.turn] == msp.ItemStatusCompleted }
	// newer says c's turn began after pick's: an answer that reaches the store late (behind the
	// next turn's items) does not make its turn the newer one.
	newer := func(c, pick *answerCandidate) bool {
		return c.turn != "" && pick.turn != "" && c.turn != pick.turn && started[c.turn] > started[pick.turn]
	}
	// bestTurn is the turn of the answer already settled by an earlier run of items. The same
	// reasoning holds across runs for a late answer of an older turn, but only one with a
	// recorded `completed` terminal (the closeTurn case that uses older): without that proof a
	// message may be an answer the turn never gave, and it is judged by the fallback rules.
	bestTurn := ""
	older := func(c, pick *answerCandidate) bool {
		ref := bestTurn
		if pick != nil && pick.turn != "" {
			ref = pick.turn
		}
		return c.turn != "" && ref != "" && c.turn != ref && started[c.turn] < started[ref]
	}
	// invalidate drops the candidates the item says did not end their turn. An item of another
	// known turn says nothing about a candidate whose own turn is proven completed: the next
	// turn's first tool call can reach the store before its user message does, and must not take
	// back the answer the last turn gave. Without that proof the item ends the candidate as it
	// always did, since nothing else says the turn was over.
	invalidate := func(it msp.Item) {
		turn := str(it.TurnID)
		for i := range cands {
			c := &cands[i]
			if turn != "" && c.turn != "" && c.turn != turn && ended[c.turn] == msp.ItemStatusCompleted {
				continue
			}
			c.valid = false
		}
	}
	closeTurn := func(closed bool) {
		var pick *answerCandidate
		for i := range cands {
			c := &cands[i]
			switch {
			case c.final:
				pick = c
			case !c.valid:
			case proven(c) && older(c, pick):
				// Reached the store behind a newer turn's answer: not the newer answer.
			case pick != nil && pick.final && !(newer(c, pick) && proven(c)):
				// A declared final answer stands against the rest of its own turn; a later
				// turn proven completed is newer and replaces it.
			case proven(c):
				pick = c
			case c.turn != "" && ended[c.turn] != "":
				// The turn ended some other way: this was progress, not its answer.
			case closed || !inFlight:
				pick = c
			}
		}
		if pick != nil {
			best = agents.Answer{Say: agents.SayLine(pick.text), At: pick.at, Model: pick.model}
			bestTurn = pick.turn
		}
		cands = cands[:0]
	}
	for _, it := range items {
		// A parent's delegation record carries its child's id, so the sidechain filter would
		// drop it; it is still work the parent's turn went on to do.
		switch it.Kind {
		case msp.ItemKindSubagent, msp.ItemKindWorkflow, msp.ItemKindReminderChild:
			// Only the parent's own delegation: a child's delegation to a grandchild is
			// interleaved into the same stream and says nothing about the parent's turn.
			if it.ParentSubagentID == nil || *it.ParentSubagentID == "" {
				invalidate(it)
			}
			continue
		}
		if isSidechain(it) {
			continue
		}
		switch it.Kind {
		case msp.ItemKindUserMessage:
			if it.Steered != nil && *it.Steered {
				invalidate(it)
				continue
			}
			closeTurn(true)
		case msp.ItemKindUserShell:
			closeTurn(true)
		case msp.ItemKindAgentMessage:
			text := strings.TrimSpace(str(it.Text))
			phase := msp.MessagePhase("")
			if it.MessagePhase != nil {
				phase = *it.MessagePhase
			}
			ok := it.Status == msp.ItemStatusCompleted && text != "" && !(it.CutOff != nil && *it.CutOff) && phase != msp.MessagePhaseCommentary
			if !ok {
				invalidate(it)
				continue
			}
			cands = append(cands, answerCandidate{
				text: text, at: trustedTime(str(it.RecordedAt)), model: meta[it.ItemID].first,
				final: phase == msp.MessagePhaseFinalAnswer, valid: true, turn: str(it.TurnID),
			})
		case msp.ItemKindToolCall, msp.ItemKindWebSearch, itemKindTurnError:
			invalidate(it)
		}
	}
	closeTurn(false)
	return best
}

// lastAnswerWith is lastAnswerOf for a flight state that may be unknown. When the state is
// unknown the fold runs for both idle and running, and the answer is undecided only when the
// two differ: a candidate that only an idle session would take over the answer before it is
// the one thing the state decides, and where it makes no difference there is nothing to
// retry.
func lastAnswerWith(items []msp.Item, meta map[string]itemMeta, fl flight) (best agents.Answer, undecided bool) {
	if fl != flightUnknown {
		return lastAnswerOf(items, meta, fl == flightRunning), false
	}
	idle, running := lastAnswerOf(items, meta, false), lastAnswerOf(items, meta, true)
	if idle.Say != running.Say || idle.At != running.At || idle.Model != running.Model {
		return agents.Answer{}, true
	}
	return idle, false
}

// trustedTime is s when it is an RFC 3339 instant, "" otherwise: the card prints an age from
// it, and an unparseable value would print nonsense instead of nothing.
func trustedTime(s string) string {
	if s == "" {
		return ""
	}
	if _, err := time.Parse(time.RFC3339Nano, s); err != nil {
		return ""
	}
	return s
}
