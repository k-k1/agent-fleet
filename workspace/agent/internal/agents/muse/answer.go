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
)

var _ agents.AnswerReader = agentImpl{}

// LastAnswer reads the store, re-parsing it only when it changed. The store is append-only and
// a long conversation holds whole tool outputs, so a parse per list refresh would be the
// heaviest thing the 4 s poll triggers; (size, mtime) is read before the parse, so a write
// that lands during it is seen as a change at the next refresh and never cached over.
func (agentImpl) LastAnswer(m session.Meta, alive bool) (agents.Answer, bool) {
	st := openStore(slotSid(m))
	fi, err := os.Stat(st.Path())
	if err != nil {
		if os.IsNotExist(err) {
			return agents.Answer{}, true // not spoken yet: readable, nothing to show
		}
		return agents.Answer{}, false
	}
	key := answerCacheKey{size: fi.Size(), mod: fi.ModTime(), alive: alive}
	answerCacheMu.Lock()
	c, hit := answerCache[st.sid]
	answerCacheMu.Unlock()
	if hit && c.key == key {
		return c.ans, true
	}
	items, meta, err := st.itemsWithMeta()
	if err != nil {
		return agents.Answer{}, false
	}
	ans := lastAnswerOf(items, meta, alive)
	answerCacheMu.Lock()
	answerCache[st.sid] = answerCacheEntry{key: key, ans: ans}
	answerCacheMu.Unlock()
	return ans, true
}

type answerCacheKey struct {
	size  int64
	mod   time.Time
	alive bool
}

type answerCacheEntry struct {
	key answerCacheKey
	ans agents.Answer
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
// things a person sent. Within a turn:
//   - `finalAnswer` beats everything, and `commentary` is never an answer.
//   - A message with no phase (older stores) is an answer only on completion evidence: nothing
//     that does work (a tool call, a delegation) or fails the turn follows it, and either a
//     later person-sent item closes the turn or the session is stopped, so no turn is in flight.
//     Otherwise it may be the sentence before the next tool call.
//   - Only `completed` messages count; a cancelled or failed draft, one the stream cut off, a
//     blank one and a subagent's own never do.
//
// A newer turn without such an answer (in flight, failed, cancelled) leaves the previous
// answer in place.
func lastAnswerOf(items []msp.Item, meta map[string]itemMeta, alive bool) agents.Answer {
	var best agents.Answer
	var cands []answerCandidate
	// close ends the turn. closed is false only for the trailing turn, which a later item has
	// not yet closed.
	closeTurn := func(closed bool) {
		var pick *answerCandidate
		for i := range cands {
			c := &cands[i]
			switch {
			case c.final:
				pick = c
			case c.valid && (closed || !alive) && (pick == nil || !pick.final):
				pick = c
			}
		}
		if pick != nil {
			best = agents.Answer{Say: claude.LastSayLine(pick.text), At: pick.at, Model: pick.model}
		}
		cands = cands[:0]
	}
	for _, it := range items {
		if isSidechain(it) {
			continue
		}
		switch it.Kind {
		case msp.ItemKindUserMessage, msp.ItemKindUserShell, msp.ItemKindCompaction:
			closeTurn(true)
		case msp.ItemKindAgentMessage:
			text := strings.TrimSpace(str(it.Text))
			if it.Status != msp.ItemStatusCompleted || text == "" || (it.CutOff != nil && *it.CutOff) {
				continue
			}
			c := answerCandidate{text: text, at: trustedTime(str(it.RecordedAt)), model: meta[it.ItemID].model, valid: true}
			if it.MessagePhase != nil {
				switch *it.MessagePhase {
				case msp.MessagePhaseCommentary:
					continue
				case msp.MessagePhaseFinalAnswer:
					c.final = true
				}
			}
			cands = append(cands, c)
		case msp.ItemKindToolCall, msp.ItemKindSubagent, msp.ItemKindWorkflow, msp.ItemKindReminderChild,
			msp.ItemKindWebSearch, itemKindTurnError:
			for i := range cands {
				cands[i].valid = false
			}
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
