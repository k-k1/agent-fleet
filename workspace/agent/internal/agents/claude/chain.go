package claude

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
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

// writeChain is the ledger's commit, a variable so that a test can make it fail.
var writeChain = func(slot string, c conversationChain) error { return chains.Write(slot, c) }

// hookStartedAt stands for when claude sent the event a hook process handles. Hooks of later events
// are later processes.
var hookStartedAt = time.Now()

// readChain is the ledger with what cannot be an id or a length left out: the one on disk, or the
// one the Agent holds while it is newer.
func readChain(slot string) (conversationChain, bool) {
	c, ok := chains.Read(slot)
	if h, holds := heldChain(slot); holds {
		c, ok = withHeld(slot, c, ok, h), true
	}
	if !ok {
		return conversationChain{}, false
	}
	if !conversationID.MatchString(c.Current) {
		c.Current = ""
	}
	c.Left = slices.DeleteFunc(slices.Clone(c.Left), func(l leftConversation) bool { return !conversationID.MatchString(l.ID) })
	for i := range c.Left {
		c.Left[i].Lines = min(max(c.Left[i].Lines, 0), maxLeftLines)
	}
	return c, true
}

// withHeld merges the changes the Agent holds with the ledger on disk, which a hook process may have
// written without knowing of them. Every id either one has is in the result once, by id, with what
// was left in order of time; the live one is that of whichever changed last, so a change a hook
// committed since stays. Merging the same changes again changes nothing.
func withHeld(slot string, disk conversationChain, found bool, h conversationChain) conversationChain {
	if !found {
		return h
	}
	older, out := h, disk
	if h.MovedAt > disk.MovedAt {
		older, out = disk, h
	}
	left := slices.Clone(older.Left)
	// The live one of the older ledger was left by the change that made the newer one.
	if id := older.Current; id != "" && !out.names(id) {
		if lines, _, _ := readConversation(byMtime(leftPaths(slot, id)), false); HasConversation(lines) {
			at := time.Unix(0, out.MovedAt).UTC().Format(time.RFC3339)
			left = append(left, leftConversation{ID: id, At: at, Lines: len(lines)})
		}
	}
	for _, l := range out.Left {
		i := slices.IndexFunc(left, func(k leftConversation) bool { return k.ID == l.ID })
		switch {
		case i < 0:
			left = append(left, l)
		// Longer: it was said more in and left again. As long: one leaving, seen twice.
		case l.Lines > left[i].Lines || l.Lines == left[i].Lines && l.At < left[i].At:
			left[i] = l
		}
	}
	left = slices.DeleteFunc(left, func(l leftConversation) bool { return l.ID == out.Current })
	slices.SortStableFunc(left, func(a, b leftConversation) int { return strings.Compare(a.At, b.At) })
	var retired []string
	for _, id := range append(append(slices.Clone(older.Retired), older.Current), out.Retired...) {
		if id != "" && id != out.Current {
			retired = retire(retired, id, out.Current)
		}
	}
	out.Left, out.Retired = left, retired
	return out
}

// recordedID is the id claude last wrote slot's conversation under, log or no log. The sid
// ledger answers only for a slot the conversation ledger says nothing about.
func recordedID(slot string) string {
	if c, ok := readChain(slot); ok && c.Current != "" && ownsConversation(slot, c.Current) {
		return c.Current
	}
	if live := sids.Read(slot); ownsConversation(slot, live) {
		return live
	}
	return slot
}

// moveResult is what a hook's announcement of an id came to.
type moveResult int

const (
	moveTaken   moveResult = iota // the slot is under the id now, recorded
	moveStale                     // the hook is late: nothing it says may be acted on
	moveFailed                    // the change could not be recorded: likewise, and the next hook tries again
	moveForeign                   // the id is another session's: the hook is this pane's, the id is not recorded
	moveHeld                      // the Agent holds the change in memory until it can be written
)

// moveConversation records that claude now writes slot's conversation under live. source is a
// SessionStart hook's, "" for every other hook; only a resume goes back to a conversation already left.
//
// Hooks run as processes of their own, several at once, hence the file lock.
func moveConversation(slot, live, source string) moveResult {
	return moveConversationAt(slot, live, source, hookStartedAt, false)
}

// moveConversationAt with keep holds in memory what cannot be written: the Agent's own call.
func moveConversationAt(slot, live, source string, at time.Time, keep bool) moveResult {
	if !conversationID.MatchString(live) {
		return moveStale
	}
	unlock, err := fstore.Lock(chains.Path(slot) + ".lock")
	if err != nil {
		log.Printf("claude: conversation ledger of %s: %v", slot, err)
		if !keep {
			unsaved.Write(slot, live)
			return moveFailed
		}
	} else {
		defer unlock()
	}
	forgetClaims()
	cur := recordedID(slot)
	if cur == live {
		saveHeld(slot)
		if _, still := heldChain(slot); still {
			return moveHeld
		}
		return moveTaken
	}
	if !ownsConversation(slot, live) {
		return moveForeign
	}
	chain, _ := readChain(slot)
	left := func(id string) int {
		return slices.IndexFunc(chain.Left, func(c leftConversation) bool { return c.ID == id })
	}
	if at.UnixNano() < chain.MovedAt || (source != "resume" && slices.Contains(chain.Retired, live)) {
		return moveStale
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
	if err := writeChain(slot, chain); err != nil {
		// The sid ledger stays as it was too, so that the two do not disagree.
		log.Printf("claude: conversation ledger of %s: %v", slot, err)
		unsaved.Write(slot, live)
		if !keep {
			return moveFailed
		}
		hold(slot, chain)
		forgetClaims()
		return moveHeld
	}
	saveSID(slot, live)
	saved(slot, chain)
	forgetClaims()
	return moveTaken
}

// saveSID keeps the sid ledger in step, for an Agent from before the conversation ledger.
func saveSID(slot, live string) {
	if live == slot {
		sids.Remove(slot)
	} else {
		sids.Write(slot, live)
	}
}

// retire adds left to the retired ids and takes back, which is current again, out of them.
func retire(ids []string, left, back string) []string {
	ids = slices.DeleteFunc(ids, func(id string) bool { return id == left || id == back })
	ids = append(ids, left)
	return ids[max(0, len(ids)-maxRetired):]
}

// leftPaths are the logs under id that may be read and removed as a conversation of slot.
func leftPaths(slot, id string) []string {
	return plainLogs(rawJSONLPathsIn(id, session.CWDForUUID(slot)))
}

// plainLogs keeps the plain files that really are under claude's projects directory: a link, theirs
// or a directory's above them, must not point a read or a removal at something else.
func plainLogs(paths []string) []string {
	root, err := filepath.EvalSymlinks(filepath.Join(ConfigDir(), "projects"))
	if err != nil {
		return nil
	}
	var out []string
	for _, p := range paths {
		fi, err := os.Lstat(p)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if real, err := filepath.EvalSymlinks(p); err == nil && strings.HasPrefix(real, root+string(filepath.Separator)) {
			out = append(out, p)
		}
	}
	return out
}

// RemovableLogs are the logs among paths that a delete of slot's session may take.
func RemovableLogs(slot string, paths []string) []string {
	return slices.DeleteFunc(plainLogs(paths), func(p string) bool {
		return !ownsConversation(slot, strings.TrimSuffix(filepath.Base(p), ".jsonl"))
	})
}

// afterSidRead lets a test put a reset between snapshot's two reads.
var afterSidRead = func() {}

// snapshot is which conversation slot is in and what it left, from one reading. The sid ledger is
// read first: it is written after the conversation ledger, so a value of it that is new comes with a
// ledger that is new too.
func snapshot(slot string) (live string, chain conversationChain, ok bool) {
	sid := sids.Read(slot)
	afterSidRead()
	chain, ok = readChain(slot)
	if ok && chain.Current != "" && ownsConversation(slot, chain.Current) {
		return chain.Current, chain, ok
	}
	if sid != slot && ownsConversation(slot, sid) && len(rawJSONLPathsIn(sid, session.CWDForUUID(slot))) > 0 {
		return sid, chain, ok
	}
	return slot, chain, ok
}

// NeedsBlock reports whether slot's current conversation id was started by leaving another, has no
// finished turn and does not yet hold the block: a launch of it has to give it.
func NeedsBlock(slot, id string) bool {
	chain, ok := readChain(slot)
	if !ok || chain.Current != id || len(chain.Retired) == 0 {
		return false
	}
	lines, _, _ := readConversation(byMtime(leftPaths(slot, id)), false)
	// A handover note still owed is given at a later launch too, whatever was said since.
	if NoteOwed != nil && NoteOwed(slot, lastLeft(slot), id) &&
		!slices.ContainsFunc(lines, func(ln []byte) bool { return bytesContains(ln, "handover-note-text") }) {
		return true
	}
	return talked.Read(slot) != id && !holdsBlock(lines)
}

// NoteOwed says whether a handover note of the reset from from is still due to live. The sessions
// layer installs it: the notes are its own.
var NoteOwed func(slot, from, live string) bool

var blockPart = regexp.MustCompile(regexp.QuoteMeta(ResetBlockMarker) + `, part (\d+) of (\d+)\)`)

// holdsBlock reports whether every part of a block given again is in the log. A hook that failed
// left a part out, and then the whole block is given again.
func holdsBlock(lines [][]byte) bool {
	seen := map[string]map[string]bool{} // number of parts → the parts found
	for _, ln := range lines {
		if !bytesContains(ln, `"hook_additional_context"`) {
			continue
		}
		for _, m := range blockPart.FindAllSubmatch(ln, -1) {
			total := string(m[2])
			if seen[total] == nil {
				seen[total] = map[string]bool{}
			}
			seen[total][string(m[1])] = true
			if strconv.Itoa(len(seen[total])) == total {
				return true
			}
		}
	}
	return false
}

// freshConversation moves a slot to a new id, for a fresh start. The caller holds the ledger's lock.
func freshConversation(slot, cur, next string) error {
	chain, _ := readChain(slot)
	chain.Retired = retire(chain.Retired, cur, next)
	chain.Current = next
	chain.MovedAt = time.Now().UnixNano()
	return writeChain(slot, chain)
}

// settleDisputed starts slot fresh when the conversation its ledgers name is not its own: resuming
// it could read another session's conversation into the model, and falling back to an older one of
// the slot would say nothing. The divider says that what was above is not available; the log stays.
func settleDisputed(slot string) error {
	defer lockBackup(slot)()
	unlock, err := fstore.Lock(chains.Path(slot) + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	chain, _ := readChain(slot)
	id := chain.Current
	if id == "" {
		if sid := sids.Read(slot); sid != "" && len(rawJSONLPathsIn(sid, session.CWDForUUID(slot))) > 0 {
			id = sid
		}
	}
	forgetClaims()
	if id == "" || ownsConversation(slot, id) {
		return nil
	}
	now, next := time.Now(), newConversationID()
	chain.Left = append(slices.DeleteFunc(chain.Left, func(l leftConversation) bool { return l.ID == id }),
		leftConversation{ID: id, At: now.UTC().Format(time.RFC3339)})
	chain.Retired = retire(chain.Retired, id, next)
	chain.Current = next
	chain.MovedAt = now.UnixNano()
	if err := writeChain(slot, chain); err != nil {
		return err
	}
	saveSID(slot, next)
	saved(slot, chain)
	forgetClaims()
	talked.Remove(slot)
	status.Remove(slot)
	status.RemoveCompletionKey(slot)
	return nil
}

// segment is a left conversation as the mirror lays it out: n lines, then the divider. The lines
// are those of its log; with none (it is gone, or is another session's) they stay empty, so that no
// line after them changes its number. A log is opened only for a window that reaches it.
type segment struct {
	left  leftConversation
	paths []string
	n     int
}

// readLeft reads a left log, a variable so that a test can see which are opened.
var readLeft = readJSONLLines

func (s segment) gone() bool { return len(s.paths) == 0 }

// path is the log that holds the conversation: the choice made when it was left, since the newest
// may be a stub beside it.
func (s segment) path() string {
	switch len(s.paths) {
	case 0:
		return ""
	case 1:
		return s.paths[0]
	}
	_, p, _ := readConversationWith(byMtime(s.paths), func(p string) ([][]byte, error) { return readLeft(p), nil })
	return p
}

func segmentsOf(slot string, chain conversationChain, live string) []segment {
	var out []segment
	total := 0
	for _, c := range chain.Left {
		if c.ID == live {
			continue
		}
		s := segment{left: c, n: min(c.Lines, maxLeftLines-total)}
		total += s.n
		if ownsConversation(slot, c.ID) {
			s.paths = leftPaths(slot, c.ID)
		}
		out = append(out, s)
	}
	return out
}

// conversations is snapshot with the left conversations laid out.
func conversations(slot string) (live string, segs []segment) {
	live, chain, ok := snapshot(slot)
	if !ok {
		return live, nil
	}
	return live, segmentsOf(slot, chain, live)
}

func segments(slot string) []segment {
	_, segs := conversations(slot)
	return segs
}

func (s segment) lines(path string) [][]byte {
	out := make([][]byte, s.n)
	if s.n > 0 && path != "" {
		copy(out, readLeft(path))
	}
	return out
}

func (s segment) divider() []byte {
	b, _ := json.Marshal(map[string]any{"type": resetLineType, "timestamp": s.left.At, "gone": s.gone(), "left": s.left.ID})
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

// ReadHistory reads the current conversation and lays it after the left ones, both from one
// snapshot: a reset between two readings would put a conversation in both places, or drop one. poll
// says to read as TranscriptPoll does.
func ReadHistory(slot string, poll bool) (current [][]byte, path string, matched []string, h History) {
	live, segs := conversations(slot)
	matched = byMtime(rawJSONLPathsIn(live, session.CWDForUUID(slot)))
	read := func(p string) ([][]byte, error) { return readJSONLLinesErr(p, false) }
	if poll {
		read = readPolled
	}
	current, path, _ = readConversationWith(matched, read)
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
		if s.gone() && lo > h.starts[i] && lo < h.starts[i]+s.n {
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
		if s.gone() || s.n == 0 || start >= hi || start+s.n <= lo {
			continue
		}
		path := s.path()
		lines := s.lines(path)
		copy(h.Lines[start:], lines)
		out = append(out, HistorySeg{Start: start, Path: path, Lines: lines})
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
		if p := s.path(); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// LastLeft implements agents.ConversationLeaver.
func (agentImpl) LastLeft(m session.Meta) string { return lastLeft(session.UUID(m.Dir, m.Name)) }

func lastLeft(slot string) string {
	if c, ok := readChain(slot); ok && len(c.Left) > 0 {
		if id := c.Left[len(c.Left)-1].ID; ownsConversation(slot, id) {
			return id
		}
	}
	return ""
}

// ComingFrom is the conversation live follows in slot. The hook that records a switch runs beside the
// one that asks: until it has written, the recorded conversation is still the one being left.
func ComingFrom(slot, live string) string {
	if cur := recordedID(slot); cur != live {
		return cur
	}
	return lastLeft(slot)
}
