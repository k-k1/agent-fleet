package agy

// The overview card's last answer: the newest COMPLETED answer in the conversation's
// transcript, with when it was recorded and which model wrote it (agents.AnswerReader).
//
// Transcript() is not the source. It probes the conversation DB for a pending prompt, which a
// 4 s list poll must not pay per card, and it renders every PLANNER_RESPONSE the mirror shows,
// including the sentence a model writes before it calls a tool. The rules here read the
// transcript file alone, and an answer is replaced only by a newer COMPLETED one.

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

var _ agents.AnswerReader = agentImpl{}

// answerCacheMax bounds the per-file cache: an entry holds one preview line, and a long-lived
// Agent sees conversations come and go.
const answerCacheMax = 256

// answerLineLimit bounds one transcript row read whole: a tool step can carry a whole file or
// command output. A longer row is read from its envelope alone (transcript.LineScanner), which
// places it in its turn; only a planner row like that leaves the newest answer unknown (see
// lastAnswerOf). A variable so a test can lower it.
var answerLineLimit = 64 << 20

// LastAnswer reads the conversation's full transcript, re-parsing it only when it changed. The
// file is append-only and holds whole tool outputs, so a parse per list refresh would be the
// heaviest thing the poll triggers.
//
// "Changed" is the file's identity as well as its size and mtime. The file is stat'ed before the
// parse and again after it: a write that lands during the parse makes the snapshot unreliable,
// so it is read once more and, if the file is still moving, reported as a failed read (the
// caller keeps the previous card and retries) rather than published. Every snapshot that may be
// incomplete is a failed read, never an empty or older answer: a file that is missing, a last
// line that is only half written, a conversation id that cannot be read, or a newest answer that
// sits in a row too long to read. Only the full log is
// read (transcript_full.jsonl): the short one (transcript.jsonl) drops the steps before a
// checkpoint, and would publish a result without the earlier answer or model switch while the
// full log is being replaced. Before the first prompt there is no conversation yet, which is
// readable and has nothing to show.
//
// A conversation whose rows record their tool calls proves an answer by the row alone (see
// lastAnswerOf). For an older one the answer at the very end of a running conversation may
// still be the sentence before a tool call, so it is trusted only once the hook state says
// idle; that state is read on every attempt and must not change under the parse. An answer
// already shown is kept while the same log is read with the state gone to "working": the next
// turn has not reached the log yet, and nothing in the log says the shown answer was wrong.
func (agentImpl) LastAnswer(m session.Meta, alive bool) (agents.Answer, bool) {
	sid := session.UUID(m.Dir, m.Name)
	conv, ok := conversationOf(sid)
	if !ok {
		return agents.Answer{}, false
	}
	if conv == "" {
		return agents.Answer{}, true // no prompt yet: readable, nothing to show
	}
	path := fullTranscriptPath(conv)
	inFlightNow := func() bool { return alive && status.LiveState(sid) != "idle" }
	for attempt := 0; attempt < 2; attempt++ {
		inFlight := inFlightNow()
		fi, err := os.Stat(path)
		if err != nil || fi.Size() == 0 {
			// Missing, or empty while the conversation exists: not written yet or being
			// recreated. Retried like any failed read, not published as "no answer".
			return agents.Answer{}, false
		}
		answerCacheMu.Lock()
		c, hit := answerCache[path]
		answerCacheMu.Unlock()
		if hit && sameTranscriptFile(c.fi, fi) && (c.inFlight == inFlight || inFlight) {
			return c.ans, c.known
		}
		steps, err := readAnswerSteps(path)
		if err != nil {
			return agents.Answer{}, false
		}
		ans, known := lastAnswerOf(steps, inFlight, cachedModelIDsByLabel())
		answerAfterRead()
		after, err := os.Stat(path)
		if err != nil || !sameTranscriptFile(fi, after) || inFlightNow() != inFlight {
			continue // moved under the read: do not publish this snapshot
		}
		answerCacheMu.Lock()
		if len(answerCache) >= answerCacheMax {
			for k := range answerCache {
				if k != path {
					delete(answerCache, k)
					break
				}
			}
		}
		answerCache[path] = answerCacheEntry{fi: fi, inFlight: inFlight, ans: ans, known: known}
		answerCacheMu.Unlock()
		return ans, known
	}
	return agents.Answer{}, false
}

// conversationOf is the conversation id the slot adopted. A slot that has none yet is ok with
// "", while an unreadable record is not: SidStore.Read folds both into "", which would blank
// the card of a conversation that has already answered.
func conversationOf(sid string) (conv string, ok bool) {
	b, err := os.ReadFile(sids.Path(sid))
	if os.IsNotExist(err) {
		return "", true
	}
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(b)), true
}

// fullTranscriptPath is transcriptPath without its fallback to the model-facing log.
func fullTranscriptPath(conv string) string {
	return filepath.Join(brainDir(), conv, ".system_generated", "logs", "transcript_full.jsonl")
}

// answerAfterRead runs between a parse and the re-stat that validates it; tests use it to land
// a write in that window.
var answerAfterRead = func() {}

func sameTranscriptFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

type answerCacheEntry struct {
	fi       os.FileInfo
	inFlight bool
	ans      agents.Answer
	known    bool // false caches a failed read that only a change to the file can lift
}

var (
	answerCacheMu sync.Mutex
	answerCache   = map[string]answerCacheEntry{}
)

type answerStepKind int

const (
	answerStepUser    answerStepKind = iota + 1 // a prompt: closes the turn before it
	answerStepPlanner                           // a PLANNER_RESPONSE
	answerStepWork                              // a tool step the model ran
	answerStepFailure                           // an ERROR_MESSAGE
	answerStepWake                              // a SYSTEM_MESSAGE: a background task woke the model, a new turn
	answerStepOther                             // system bookkeeping: says nothing about the turn
)

// answerStep is the part of one transcript row the answer rules look at. Tool output and
// thinking are dropped as the row is read, so a long conversation costs its planner texts only.
type answerStep struct {
	index     int
	real      bool // the index came from the row's step_index, not from the running counter
	kind      answerStepKind
	text      string // a planner's trimmed text, after the call/status rules below
	at, model string
	calls     bool // a planner that called tools: the turn goes on after it
	recorded  bool // a planner row of a build that records its calls: a text row without any is final
	done      bool // a planner whose status says it finished
	from, to  string
	lost      bool // the row's text was too long to keep
	unread    bool // a planner that may be an answer, in a row too long to say
}

// answerRow is one transcript_full.jsonl row (the fields the answer rules read). created_at
// and model are on the rows of recent agy builds only; an older conversation records neither,
// and its model comes from the switch notes on the prompts.
type answerRow struct {
	Index     *int            `json:"step_index"`
	Source    string          `json:"source"`
	Type      string          `json:"type"`
	Status    string          `json:"status"`
	CreatedAt string          `json:"created_at"`
	Model     string          `json:"model"`
	Content   string          `json:"content"`
	ToolCalls json.RawMessage `json:"tool_calls"`
}

func readAnswerSteps(path string) ([]answerStep, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return answerStepsFrom(f)
}

func answerStepsFrom(rd io.Reader) ([]answerStep, error) {
	var steps []answerStep
	sc := transcript.NewLineScannerLimit(rd, answerLineLimit)
	next := 0
	// Whether the last non-blank line failed to decode: a row the CLI is still writing (with or
	// without its newline yet) or a corrupt one. A bad row in the middle is skipped, as the
	// mirror does, but the LAST row decides what the newest answer is, so a snapshot ending in
	// one is not a result.
	lastBad := false
	for sc.Scan() {
		// A damaged over-long row has no envelope; it is a bad row, not a blank line.
		if !sc.Long() && len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var r answerRow
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			lastBad = true
			continue
		}
		lastBad = false
		st := answerStep{index: next, real: r.Index != nil}
		if r.Index != nil {
			st.index = *r.Index
		}
		next = max(next, st.index+1)
		switch {
		case r.Type == "USER_INPUT":
			st.kind = answerStepUser
			st.from, st.to, _ = modelSwitch(r.Content)
			st.lost = sc.Lost("content")
		case r.Source == "MODEL" && r.Type == "PLANNER_RESPONSE":
			st.kind = answerStepPlanner
			st.text = strings.TrimSpace(r.Content)
			var isList bool
			st.calls, isList = toolCallsOf(r.ToolCalls)
			st.done = r.Status == "" || r.Status == "DONE"
			st.at = trustedTime(r.CreatedAt)
			st.model = strings.TrimSpace(r.Model)
			// created_at, model and a tool_calls list all come with the builds that record a
			// planner's calls: a row carrying any of them proves itself, one carrying none is
			// judged by the steps after it. Only a list counts (an empty one is the explicit "no
			// calls"); null or any other value is not evidence.
			st.recorded = r.CreatedAt != "" || st.model != "" || isList
			// The envelope has neither the calls nor the status, so only an empty text still says
			// what a long row is.
			st.unread = sc.Long() && (st.text != "" || sc.Lost("content"))
		case r.Type == "SYSTEM_MESSAGE":
			st.kind = answerStepWake
		case r.Type == "ERROR_MESSAGE":
			st.kind = answerStepFailure
		case r.Source == "MODEL":
			st.kind = answerStepWork
		default:
			st.kind = answerStepOther // kept: it still overwrites an earlier copy of its index
		}
		steps = append(steps, st)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if lastBad {
		return nil, errPartialRow
	}
	return steps, nil
}

var errPartialRow = errors.New("agy: transcript ends in a row that is still being written")

// toolCallsOf reads a planner row's tool_calls once. isList is true for a JSON list, empty
// included, and calls for a list with at least one element. A missing field and null say
// nothing; any other value is a malformed row, which cannot be told from a call the reader
// failed to see, so it counts as calls (the row is no answer) rather than as none.
func toolCallsOf(raw json.RawMessage) (calls, isList bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return false, false
	}
	var elems []json.RawMessage
	if json.Unmarshal(raw, &elems) != nil || elems == nil {
		return true, false
	}
	return len(elems) > 0, true
}

type answerCandidate struct {
	text, at, model string
	unread          bool // the row was too long to read: if it wins, the answer is unknown
	valid           bool // dropped when the turn goes on, fails or goes unfinished after it
	proven          bool // the row says by itself that it is final (see lastAnswerOf)
}

// lastAnswerOf folds the transcript's steps into the newest completed answer. ok is false when
// that cannot be told, because the newest one may sit in a row that was too long to read.
//
// An answer is the last text planner row (text, no tool call, finished) of a turn; a turn is
// the run of steps between two things that start one: a prompt, or a SYSTEM_MESSAGE (a
// background task finished and woke the model). The row stays a candidate while nothing after
// it in its turn goes on or fails the turn: a tool step, an unfinished planner row, a planner
// row with calls or an error ends it, and a later text row replaces it. A turn that is in
// flight, failed or interrupted therefore leaves the previous turn's answer in place.
//
// What proves a candidate is the build that wrote it. A row of a build that records planner
// calls (it carries created_at, a model or a tool_calls list) is final by itself: measured over
// 146 real conversations of that kind, such a row is never followed by a tool step before the
// next prompt. A row of an older build cannot be told from the sentence before a tool call, so
// it counts when a later prompt or wake-up closed its turn, or when no turn is in flight. That
// gate stays as it is: no log of a current install is of the older kind, so a persisted
// completion record (or the list's turn-end observation, which only covers Terminal sessions)
// would add state for a format nobody runs, and the card keeps the previous answer (or shows
// none) rather than a wrong one. A wake-up arriving mid-turn after a text row can confirm that row early, and
// a later failure of the same turn does not take it back. Rows that record their calls never
// put a tool step after a text row before the next prompt (measured over 146 real
// conversations), so there it takes a text row, a mid-turn notification and a later failure
// together; for the older kind no such measurement exists, but no current install writes it.
// So a wake-up keeps ending a turn (pending_test.go and background_wake.go hold what would
// tell a notification-only wake apart if that changes).
//
// Rows are ordered by step index, and the last copy of an index replaces the earlier ones, as
// in the mirror: a prompt later overwritten by a tool row must not still close a turn. A later
// copy of a prompt that was too long to read says nothing new about the one already read.
//
// A planner row too long to read stands where an answer would: a tool step or an error after it
// still shows that it was none, and a later readable answer still replaces it. While it is the
// newest one, the answer before it is no longer current, so there is none to give.
//
// The model is the one the row records; a row without one takes the model the prompts' switch
// notes name, so a later switch never relabels an earlier answer. A conversation that never
// switched records none, and the card then says which model the session is set to run.
func lastAnswerOf(steps []answerStep, inFlight bool, byLabel map[string]string) (ans agents.Answer, ok bool) {
	sort.SliceStable(steps, func(i, j int) bool { return steps[i].index < steps[j].index })
	live := make([]answerStep, 0, len(steps))
	for _, st := range steps {
		n := len(live)
		if n == 0 || !st.real || !live[n-1].real || live[n-1].index != st.index {
			live = append(live, st)
			continue
		}
		if st.kind == answerStepUser && st.lost && live[n-1].kind == answerStepUser && !live[n-1].lost {
			continue
		}
		live[n-1] = st
	}
	// The first switch note names the model every earlier turn ran with ("None" = the default
	// before any choice, which is no name).
	history := ""
	for _, st := range live {
		if st.kind == answerStepUser && st.to != "" {
			if st.from != "None" {
				history = modelID(st.from, byLabel)
			}
			break
		}
	}
	var best agents.Answer
	unknown := false
	var cands []answerCandidate
	invalidate := func() {
		for i := range cands {
			cands[i].valid = false
		}
	}
	closeTurn := func(closed bool) {
		// Only the turn's LAST candidate can be its answer: a later text row replaces an earlier
		// one, so when that one is not yet confirmed the previous turn's answer stays.
		for i := len(cands) - 1; i >= 0; i-- {
			if !cands[i].valid {
				continue
			}
			if c := cands[i]; c.proven || closed || !inFlight {
				unknown = c.unread
				best = agents.Answer{}
				if !c.unread {
					best = agents.Answer{Say: agents.SayLine(c.text), At: c.at, Model: c.model}
				}
			}
			break
		}
		cands = cands[:0]
	}
	for _, st := range live {
		switch st.kind {
		case answerStepUser:
			closeTurn(true)
			if st.to != "" {
				history = modelID(st.to, byLabel)
			}
		case answerStepWake:
			closeTurn(true)
		case answerStepWork, answerStepFailure:
			invalidate()
		case answerStepPlanner:
			if st.unread {
				cands = append(cands, answerCandidate{unread: true, valid: true})
				continue
			}
			if st.calls || !st.done || st.text == "" {
				invalidate()
				continue
			}
			model := st.model
			if model == "" {
				model = history
			}
			cands = append(cands, answerCandidate{text: st.text, at: st.at, model: model, valid: true, proven: st.recorded})
		}
	}
	closeTurn(false)
	return best, !unknown
}

// trustedTime is s when it is an RFC 3339 instant, "" otherwise: the card prints an age from
// it, and an unparseable value would print nonsense instead of nothing. A row's created_at is
// when agy created the step, so for a long answer it is the moment the model began writing it.
func trustedTime(s string) string {
	if s == "" {
		return ""
	}
	if _, err := time.Parse(time.RFC3339Nano, s); err != nil {
		return ""
	}
	return s
}
