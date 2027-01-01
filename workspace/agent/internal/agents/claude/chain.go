package claude

import (
	"encoding/json"
	"log"
	"os"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// A slot's conversations: /clear (and a restart of claude's own that loses --session-id) leaves one
// jsonl behind and writes the next one under a new id. The ledger keeps the ones left, so the mirror,
// the export, the search and the usage figures still have them, with a divider where each ended
// (ADR 0158, reset of a coordinator's conversation).

// leftConversation is a conversation the slot moved off.
type leftConversation struct {
	ID string `json:"id"`
	At string `json:"at"` // RFC3339, when it was left
	// Lines is its length when it was left. The mirror numbers its lines with it, so what claude
	// appends to a left log afterwards must not move the numbers of what follows.
	Lines int `json:"lines"`
}

type conversationChain struct {
	// Current is the id the last change moved to. It is what makes a conversation that has no log
	// yet the current one: without it a resume would fall back to the conversation just left.
	Current string             `json:"current,omitempty"`
	Left    []leftConversation `json:"left,omitempty"`
}

var chains = fstore.JSON[conversationChain](paths.AgentStateDir, "claude-conversations", ".json")

// resetLineType marks the synthetic line the mirror puts where a conversation ended.
const resetLineType = "af-conversation-reset"

// moveConversation records that claude now writes slot's conversation under live, and reports whether
// it did. source is a SessionStart hook's, "" for every other hook: a hook of a conversation already
// left is late, and only a resume by the member goes back to one.
//
// Hooks run as processes of their own, several at once, hence the file lock.
func moveConversation(slot, live, source string) bool {
	unlock, err := fstore.Lock(chains.Path(slot) + ".lock")
	if err != nil {
		log.Printf("claude: conversation ledger of %s: %v", slot, err)
	} else {
		defer unlock()
	}
	cur := sids.Read(slot)
	if cur == "" {
		cur = slot
	}
	if cur == live {
		return true
	}
	chain, _ := chains.Read(slot)
	left := func(id string) int {
		return slices.IndexFunc(chain.Left, func(c leftConversation) bool { return c.ID == id })
	}
	if left(live) >= 0 && source != "resume" {
		return false
	}
	// A conversation nothing was said in leaves no divider: there is nothing above it.
	lines, _, _ := readConversation(byMtime(rawJSONLPathsIn(cur, session.CWDForUUID(slot))), false)
	if HasConversation(lines) {
		if i := left(cur); i >= 0 {
			chain.Left = slices.Delete(chain.Left, i, i+1)
		}
		chain.Left = append(chain.Left, leftConversation{ID: cur, At: time.Now().UTC().Format(time.RFC3339), Lines: len(lines)})
	}
	if i := left(live); i >= 0 {
		chain.Left = slices.Delete(chain.Left, i, i+1)
	}
	chain.Current = live
	if err := chains.Write(slot, chain); err != nil {
		log.Printf("claude: conversation ledger of %s: %v", slot, err)
	}
	if live == slot {
		sids.Remove(slot)
	} else {
		sids.Write(slot, live)
	}
	return true
}

// currentByLedger reports whether the ledger, rather than a log on disk, says id is current.
func currentByLedger(slot, id string) bool {
	chain, ok := chains.Read(slot)
	return ok && chain.Current == id
}

// ClearedFresh reports whether slot's current conversation sid was started by leaving another and no
// turn of it has finished: a launch of it starts from nothing.
func ClearedFresh(slot, sid string) bool {
	chain, ok := chains.Read(slot)
	return ok && chain.Current == sid && len(chain.Left) > 0 && talked.Read(slot) != sid
}

// forgetCurrent keeps the conversations left but stops naming a current one, for a slot that is
// started over.
func forgetCurrent(slot string) {
	if chain, ok := chains.Read(slot); ok && chain.Current != "" {
		chain.Current = ""
		_ = chains.Write(slot, chain)
	}
}

// segment is a left conversation as the mirror lays it out: n lines of the log at path (none when the
// log is gone), then the divider.
type segment struct {
	left leftConversation
	path string
	n    int
}

func segments(slot string) []segment {
	chain, ok := chains.Read(slot)
	if !ok {
		return nil
	}
	cwd := session.CWDForUUID(slot)
	live := LiveSID(slot)
	var out []segment
	for _, c := range chain.Left {
		if c.ID == live {
			continue
		}
		s := segment{left: c}
		for _, p := range byMtime(rawJSONLPathsIn(c.ID, cwd)) {
			if _, err := os.Stat(p); err == nil {
				s.path, s.n = p, c.Lines
				break
			}
		}
		out = append(out, s)
	}
	return out
}

func (s segment) lines() [][]byte {
	out := make([][]byte, s.n)
	if s.n > 0 {
		copy(out, readJSONLLines(s.path))
	}
	return out
}

func (s segment) divider() []byte {
	b, _ := json.Marshal(map[string]any{"type": resetLineType, "timestamp": s.left.At, "gone": s.path == ""})
	return b
}

// History is the slot's whole conversation as one run of lines: every conversation left, each closed
// by a divider, then the current one. A line's number is stable across a reset, so a mirror that
// holds a cursor into the conversation just left goes on from it into the next.
//
// The lines of a left conversation are nil until Load reads them: a poll at the live end never does.
type History struct {
	Lines [][]byte
	// Base is the number of the current conversation's first line.
	Base   int
	segs   []segment
	starts []int
}

// HistoryOf lays current, the live conversation's lines, after the slot's left ones.
func HistoryOf(slot string, current [][]byte) History {
	segs := segments(slot)
	if len(segs) == 0 {
		return History{Lines: current}
	}
	h := History{segs: segs, starts: make([]int, len(segs))}
	for i, s := range segs {
		h.starts[i] = h.Base
		h.Base += s.n + 1
	}
	h.Lines = make([][]byte, h.Base+len(current))
	for i, s := range segs {
		h.Lines[h.starts[i]+s.n] = s.divider()
	}
	copy(h.Lines[h.Base:], current)
	return h
}

// HistorySeg is a left conversation that Load read, at Start in History.Lines.
type HistorySeg struct {
	Start int
	Path  string
	Lines [][]byte
}

// Load reads the left conversations that [lo,hi) reaches and returns them.
func (h History) Load(lo, hi int) []HistorySeg {
	var out []HistorySeg
	for i, s := range h.segs {
		start := h.starts[i]
		if s.n == 0 || start >= hi || start+s.n <= lo {
			continue
		}
		lines := s.lines()
		copy(h.Lines[start:], lines)
		out = append(out, HistorySeg{Start: start, Path: s.path, Lines: lines})
	}
	return out
}

// Rewound is the current conversation's rewound prompts and those of the loaded ones, numbered as
// History.Lines.
func (h History) Rewound(current map[int]int, loaded []HistorySeg) map[int]int {
	if len(h.segs) == 0 {
		return current
	}
	out := map[int]int{}
	for k, v := range current {
		out[k+h.Base] = v + h.Base
	}
	for _, s := range loaded {
		for k, v := range RewoundPrompts(s.Lines) {
			out[k+s.Start] = v + s.Start
		}
	}
	return out
}

// StripForkAnchors takes the fork anchor off the turns of left conversations: a fork is cut out of
// the current one.
func (h History) StripForkAnchors(turns []transcript.Turn) {
	for i := range turns {
		if turns[i].Idx < h.Base {
			turns[i].AnchorID = ""
		}
	}
}

// wholeHistory is History with everything read.
func wholeHistory(slot string, current [][]byte) History {
	h := HistoryOf(slot, current)
	h.Load(0, len(h.Lines))
	return h
}

// ConversationLogs are the logs of the conversations the slot left that are still on disk, oldest
// first. The current one is not among them.
func ConversationLogs(slot string) []string {
	var out []string
	for _, s := range segments(slot) {
		if s.path != "" {
			out = append(out, s.path)
		}
	}
	return out
}
