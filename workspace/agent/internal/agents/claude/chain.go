package claude

import (
	"encoding/json"
	"log"
	"os"
	"regexp"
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

// conversationChain is the one record of a change of conversation: it is written in one piece and
// read before anything else (recordedID), so a stop between two writes cannot split a switch.
type conversationChain struct {
	// Current is the id the last change moved to. It is what makes a conversation that has no log
	// yet the current one: without it a resume would fall back to the conversation just left.
	Current string             `json:"current,omitempty"`
	Left    []leftConversation `json:"left,omitempty"`
	// Retired is every id moved off, the ones with nothing to show included: a hook of one of them
	// is late.
	Retired []string `json:"retired,omitempty"`
	// MovedAt is when the hook process of the last change started (Unix nanoseconds). A hook
	// process started before it saw an earlier conversation.
	MovedAt int64 `json:"movedAt,omitempty"`
}

var chains = fstore.JSON[conversationChain](paths.AgentStateDir, "claude-conversations", ".json")

// resetLineType marks the synthetic line the mirror puts where a conversation ended.
const resetLineType = "af-conversation-reset"

const (
	maxRetired = 500
	// maxLeftLines bounds what a ledger can make the reader allocate.
	maxLeftLines = 1 << 21
)

// ResetBlockMarker is what a project block given again starts each part with (projectx.Again), as
// claude's log keeps it.
const ResetBlockMarker = "(project context, given again"

// An id goes into a path and a glob: no separator and no metacharacter.
var conversationID = regexp.MustCompile(`^[0-9A-Za-z-]{1,64}$`)

// hookStartedAt stands for when claude sent the event a hook process handles. Hooks of later events
// are later processes.
var hookStartedAt = time.Now()

// readChain is the ledger with what cannot be an id or a length left out.
func readChain(slot string) (conversationChain, bool) {
	c, ok := chains.Read(slot)
	if !ok {
		return conversationChain{}, false
	}
	if !conversationID.MatchString(c.Current) {
		c.Current = ""
	}
	c.Left = slices.DeleteFunc(c.Left, func(l leftConversation) bool { return !conversationID.MatchString(l.ID) })
	for i := range c.Left {
		c.Left[i].Lines = min(max(c.Left[i].Lines, 0), maxLeftLines)
	}
	return c, true
}

// recordedID is the id claude last wrote slot's conversation under, taken at face value. The sid
// ledger answers only for a slot the conversation ledger says nothing about.
func recordedID(slot string) string {
	if c, ok := readChain(slot); ok && c.Current != "" {
		return c.Current
	}
	if live := sids.Read(slot); conversationID.MatchString(live) {
		return live
	}
	return slot
}

// moveConversation records that claude now writes slot's conversation under live. false: the hook
// that says so is late, and nothing it announces may be acted on. source is a SessionStart hook's,
// "" for every other hook; only a resume goes back to a conversation already left.
//
// Hooks run as processes of their own, several at once, hence the file lock.
func moveConversation(slot, live, source string) bool {
	return moveConversationAt(slot, live, source, hookStartedAt)
}

func moveConversationAt(slot, live, source string, at time.Time) bool {
	if !conversationID.MatchString(live) {
		return false
	}
	unlock, err := fstore.Lock(chains.Path(slot) + ".lock")
	if err != nil {
		// Nothing is known and nothing is changed: the next hook records it.
		log.Printf("claude: conversation ledger of %s: %v", slot, err)
		return true
	}
	defer unlock()
	cur := recordedID(slot)
	if cur == live {
		return true
	}
	chain, _ := readChain(slot)
	left := func(id string) int {
		return slices.IndexFunc(chain.Left, func(c leftConversation) bool { return c.ID == id })
	}
	if at.UnixNano() < chain.MovedAt || (source != "resume" && slices.Contains(chain.Retired, live)) {
		return false
	}
	// A conversation nothing was said in leaves no divider: there is nothing above it.
	lines, _, _ := readConversation(byMtime(leftPaths(slot, cur)), false)
	if HasConversation(lines) {
		if i := left(cur); i >= 0 {
			chain.Left = slices.Delete(chain.Left, i, i+1)
		}
		chain.Left = append(chain.Left, leftConversation{ID: cur, At: time.Now().UTC().Format(time.RFC3339), Lines: len(lines)})
	}
	if i := left(live); i >= 0 {
		chain.Left = slices.Delete(chain.Left, i, i+1)
	}
	chain.Retired = retire(chain.Retired, cur, live)
	chain.Current = live
	chain.MovedAt = at.UnixNano()
	if err := chains.Write(slot, chain); err != nil {
		// The sid ledger stays as it was too, so that the two do not disagree.
		log.Printf("claude: conversation ledger of %s: %v", slot, err)
		return true
	}
	// Kept for an Agent from before the conversation ledger.
	if live == slot {
		sids.Remove(slot)
	} else {
		sids.Write(slot, live)
	}
	return true
}

// retire adds left to the retired ids and takes back, which is current again, out of them.
func retire(ids []string, left, back string) []string {
	ids = slices.DeleteFunc(ids, func(id string) bool { return id == left || id == back })
	ids = append(ids, left)
	return ids[max(0, len(ids)-maxRetired):]
}

// leftPaths are the logs under id that may be read and removed as a conversation of slot: plain
// files, so that a link cannot point either at something else.
func leftPaths(slot, id string) []string {
	var out []string
	for _, p := range rawJSONLPathsIn(id, session.CWDForUUID(slot)) {
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() {
			out = append(out, p)
		}
	}
	return out
}

// claimedByOther reports whether another claude session owns id: its own, or the one it writes now.
func claimedByOther(slot, id string) bool {
	for _, m := range session.ListMetas() {
		if m.Kind != session.KindClaude {
			continue
		}
		if other := session.UUID(m.Dir, m.Name); other != slot && (other == id || recordedID(other) == id) {
			return true
		}
	}
	return false
}

// NeedsBlock reports whether slot's current conversation id was started by leaving another, has no
// finished turn and does not yet hold the block: a launch of it has to give it.
func NeedsBlock(slot, id string) bool {
	chain, ok := readChain(slot)
	if !ok || chain.Current != id || len(chain.Retired) == 0 || talked.Read(slot) == id {
		return false
	}
	lines, _, _ := readConversation(byMtime(leftPaths(slot, id)), false)
	return !slices.ContainsFunc(lines, func(ln []byte) bool {
		return bytesContains(ln, `"hook_additional_context"`) && bytesContains(ln, ResetBlockMarker)
	})
}

// freshConversation moves a slot whose earlier conversations are kept to a new id, for a fresh
// start: the slot's own id is one of them, or may become one.
func freshConversation(slot, cur, next string) error {
	chain, _ := readChain(slot)
	chain.Retired = retire(chain.Retired, cur, next)
	chain.Current = next
	chain.MovedAt = time.Now().UnixNano()
	return chains.Write(slot, chain)
}

// forgetCurrent drops the ledger of a slot with nothing to keep that is started over.
func forgetCurrent(slot string) {
	if err := os.Remove(chains.Path(slot)); err != nil && !os.IsNotExist(err) {
		log.Printf("claude: conversation ledger of %s: %v", slot, err)
	}
}

// segment is a left conversation as the mirror lays it out: n lines, then the divider. The lines
// are those of the log at path; with no path (the log is gone, or is another session's) they stay
// empty, so that no line after them changes its number.
type segment struct {
	left leftConversation
	path string
	n    int
}

func segmentsOf(slot string, chain conversationChain, live string) []segment {
	var out []segment
	for _, c := range chain.Left {
		if c.ID == live {
			continue
		}
		s := segment{left: c, n: c.Lines}
		if !claimedByOther(slot, c.ID) {
			switch paths := byMtime(leftPaths(slot, c.ID)); len(paths) {
			case 0:
			case 1:
				s.path = paths[0]
			default:
				// The same choice as when it was left: the newest may be a stub beside the conversation.
				_, s.path, _ = readConversation(paths, false)
			}
		}
		out = append(out, s)
	}
	return out
}

func segments(slot string) []segment {
	chain, ok := readChain(slot)
	if !ok {
		return nil
	}
	return segmentsOf(slot, chain, LiveSID(slot))
}

func (s segment) lines() [][]byte {
	out := make([][]byte, s.n)
	if s.n > 0 && s.path != "" {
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
func HistoryOf(slot string, current [][]byte) History { return historyOf(segments(slot), current) }

// ReadHistory reads the current conversation and lays it after the left ones, both from one reading
// of the ledger: a reset between two readings would put a conversation in both places. read is
// TranscriptRead's or TranscriptPoll's line reader.
func ReadHistory(slot string, poll bool) (current [][]byte, path string, matched []string, h History) {
	chain, ok := readChain(slot)
	live := chain.Current
	if live == "" {
		live = LiveSID(slot)
	}
	matched = byMtime(rawJSONLPathsIn(live, session.CWDForUUID(slot)))
	read := func(p string) ([][]byte, error) { return readJSONLLinesErr(p, false) }
	if poll {
		read = readPolled
	}
	current, path, _ = readConversationWith(matched, read)
	var segs []segment
	if ok {
		segs = segmentsOf(slot, chain, live)
	}
	return current, path, matched, historyOf(segs, current)
}

// HasReset reports whether slot's conversation was ever left for another.
func HasReset(slot string) bool {
	chain, ok := readChain(slot)
	return ok && (chain.Current != "" || len(chain.Left) > 0)
}

func historyOf(segs []segment, current [][]byte) History {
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

// Widen moves a window's start out of a conversation that is gone, to where it began: its lines
// hold nothing, and a client paging back through them would fetch empty pages.
func (h History) Widen(lo int) int {
	for i, s := range h.segs {
		if s.path == "" && lo > h.starts[i] && lo < h.starts[i]+s.n {
			return h.starts[i]
		}
	}
	return lo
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
		if s.path == "" || s.n == 0 || start >= hi || start+s.n <= lo {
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
func wholeHistory(h History) History {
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
