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
)

var _ agents.AnswerReader = agentImpl{}

// answerCacheMax bounds the per-store cache: one entry holds a preview line, and a long-lived
// Agent sees sessions come and go.
const answerCacheMax = 256

// LastAnswer reads the store, re-parsing it only when it changed. The store is append-only and
// a long conversation holds whole tool outputs, so a parse per list refresh would be the
// heaviest thing the 4 s poll triggers.
//
// "Changed" is the file's identity as well as its size and mtime: a store replaced by another
// file of the same length and timestamp must not be served from the cache. The file is stat'ed
// before the parse and again after it; a write that lands during the parse is seen as a change
// at the next refresh and never cached over, and a store that vanished during the read is a
// failed read, not an empty conversation. A store that was known and is now missing is a failed
// read too (the caller keeps the previous card); an explicit reset forgets it first (Remove).
//
// A running session is "in flight" unless its status says idle: only then can a phase-less
// message at the end of the store still turn out to be the sentence before a tool call.
func (agentImpl) LastAnswer(m session.Meta, alive bool) (agents.Answer, bool) {
	st := openStore(slotSid(m))
	inFlight := alive && status.LiveState(st.sid) != "idle"
	fi, err := os.Stat(st.Path())
	if err != nil {
		if os.IsNotExist(err) {
			answerCacheMu.Lock()
			_, known := answerCache[st.sid]
			answerCacheMu.Unlock()
			return agents.Answer{}, !known // never spoken: readable, nothing to show
		}
		return agents.Answer{}, false
	}
	answerCacheMu.Lock()
	c, hit := answerCache[st.sid]
	answerCacheMu.Unlock()
	if hit && c.inFlight == inFlight && sameStoreFile(c.fi, fi) {
		return c.ans, true
	}
	items, meta, err := st.itemsWithMeta()
	if err != nil {
		return agents.Answer{}, false
	}
	ans := lastAnswerOf(items, meta, inFlight)
	after, err := os.Stat(st.Path())
	if err != nil {
		return agents.Answer{}, false
	}
	if sameStoreFile(fi, after) {
		answerCacheMu.Lock()
		if len(answerCache) >= answerCacheMax {
			for k := range answerCache {
				if k != st.sid {
					delete(answerCache, k)
					break
				}
			}
		}
		answerCache[st.sid] = answerCacheEntry{fi: fi, inFlight: inFlight, ans: ans}
		answerCacheMu.Unlock()
	}
	return ans, true
}

func sameStoreFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// forgetAnswer drops a store's cached answer: the store was deleted on purpose, so its absence
// is no longer a transient failure to paper over.
func forgetAnswer(sid string) {
	answerCacheMu.Lock()
	delete(answerCache, sid)
	answerCacheMu.Unlock()
}

type answerCacheEntry struct {
	fi       os.FileInfo
	inFlight bool
	ans      agents.Answer
}

var (
	answerCacheMu sync.Mutex
	answerCache   = map[string]answerCacheEntry{}
)

// answerCandidate is one completed agentMessage that may be the turn's answer.
type answerCandidate struct {
	text, at, model string
	final           bool // the host declared it the final answer
	valid           bool // a phase-less message is dropped when the turn goes on or fails after it
}

// lastAnswerOf folds the ordered items into the newest completed answer.
//
// An answer is the last qualifying message of a turn; a turn is the run of items between two
// things a person typed (a steered message is injected INTO a running turn and compaction sits
// beside turns, so neither closes one). Within a turn:
//   - `finalAnswer` beats everything, and `commentary` is never an answer.
//   - A message with no phase (older stores) is an answer only on completion evidence: nothing
//     that does work (a tool call, a delegation, even a child's, which sits behind the
//     sidechain filter) and no further message, steer, draft or error follows it, and either a
//     later typed item closes the turn or no turn is in flight. Otherwise it may be the
//     sentence before the next tool call.
//   - Only `completed` messages count; a cancelled or failed draft, one the stream cut off, a
//     blank one and a subagent's own never do — and such a draft after a phase-less message
//     says the turn did not end with it.
//
// A newer turn without such an answer (in flight, failed, cancelled) leaves the previous
// answer in place.
func lastAnswerOf(items []msp.Item, meta map[string]itemMeta, inFlight bool) agents.Answer {
	var best agents.Answer
	var cands []answerCandidate
	invalidate := func() {
		for i := range cands {
			cands[i].valid = false
		}
	}
	closeTurn := func(closed bool) {
		var pick *answerCandidate
		for i := range cands {
			c := &cands[i]
			switch {
			case c.final:
				pick = c
			case c.valid && (closed || !inFlight) && (pick == nil || !pick.final):
				pick = c
			}
		}
		if pick != nil {
			best = agents.Answer{Say: claude.LastSayLine(pick.text), At: pick.at, Model: pick.model}
		}
		cands = cands[:0]
	}
	for _, it := range items {
		// A parent's delegation record carries its child's id, so the sidechain filter would
		// drop it; it is still work the parent's turn went on to do.
		switch it.Kind {
		case msp.ItemKindSubagent, msp.ItemKindWorkflow, msp.ItemKindReminderChild:
			invalidate()
			continue
		}
		if isSidechain(it) {
			continue
		}
		switch it.Kind {
		case msp.ItemKindUserMessage:
			if it.Steered != nil && *it.Steered {
				invalidate()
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
				invalidate()
				continue
			}
			cands = append(cands, answerCandidate{
				text: text, at: trustedTime(str(it.RecordedAt)), model: meta[it.ItemID].first,
				final: phase == msp.MessagePhaseFinalAnswer, valid: true,
			})
		case msp.ItemKindToolCall, msp.ItemKindWebSearch, itemKindTurnError:
			invalidate()
		}
	}
	closeTurn(false)
	return best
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
