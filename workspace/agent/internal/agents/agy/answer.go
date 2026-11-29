package agy

// The overview card's last answer: the newest COMPLETED answer in the conversation's
// transcript, with when it was recorded and which model wrote it (agents.AnswerReader).
//
// Transcript() is not the source. It probes the conversation DB for a pending prompt, which a
// 4 s list poll must not pay per card, and it renders every PLANNER_RESPONSE the mirror shows,
// including the sentence a model writes before it calls a tool. The rules here read the
// transcript file alone, and an answer is replaced only by a newer COMPLETED one.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

var _ agents.AnswerReader = agentImpl{}

// answerCacheMax bounds the per-file cache: an entry holds one preview line, and a long-lived
// Agent sees conversations come and go.
const answerCacheMax = 256

// answerLineLimit bounds one transcript row: a tool step can carry a whole file or command
// output. A longer row makes the read fail rather than drop the rows after it. A variable so a
// test can lower it.
var answerLineLimit = 64 << 20

// LastAnswer reads the conversation's transcript, re-parsing it only when it changed. The file
// is append-only and holds whole tool outputs, so a parse per list refresh would be the
// heaviest thing the poll triggers.
//
// "Changed" is the file's identity as well as its size and mtime. The file is stat'ed before the
// parse and again after it: a write that lands during the parse makes the snapshot unreliable,
// so it is read once more and, if the file is still moving, reported as a failed read (the
// caller keeps the previous card and retries) rather than published. A file that is missing is
// a failed read too, never an empty answer: a replace in progress must not blank the card of a
// conversation that has spoken, and one that was never written shows nothing either way. Before
// the first prompt there is no conversation yet, which is readable and has nothing to show.
//
// A running session is "in flight" unless its status says idle: only then can the text planner
// row at the end of the file still turn out to be the sentence before the next tool call.
func (agentImpl) LastAnswer(m session.Meta, alive bool) (agents.Answer, bool) {
	sid := session.UUID(m.Dir, m.Name)
	conv := sids.Read(sid)
	if conv == "" {
		return agents.Answer{}, true // no prompt yet: readable, nothing to show
	}
	path := transcriptPath(conv)
	inFlight := alive && status.LiveState(sid) != "idle"
	for attempt := 0; attempt < 2; attempt++ {
		fi, err := os.Stat(path)
		if err != nil {
			return agents.Answer{}, false
		}
		answerCacheMu.Lock()
		c, hit := answerCache[path]
		answerCacheMu.Unlock()
		if hit && c.inFlight == inFlight && sameTranscriptFile(c.fi, fi) {
			return c.ans, true
		}
		steps, err := readAnswerSteps(path)
		if err != nil {
			return agents.Answer{}, false
		}
		ans := lastAnswerOf(steps, inFlight, cachedModelIDsByLabel())
		answerAfterRead()
		after, err := os.Stat(path)
		if err != nil || !sameTranscriptFile(fi, after) {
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
		answerCache[path] = answerCacheEntry{fi: fi, inFlight: inFlight, ans: ans}
		answerCacheMu.Unlock()
		return ans, true
	}
	return agents.Answer{}, false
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
)

// answerStep is the part of one transcript row the answer rules look at. Tool output and
// thinking are dropped as the row is read, so a long conversation costs its planner texts only.
type answerStep struct {
	index     int
	kind      answerStepKind
	text      string // a planner's trimmed text, after the call/status rules below
	at, model string
	calls     bool // a planner that called tools: the turn goes on after it
	done      bool // a planner whose status says it finished
	from, to  string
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
	sc := bufio.NewScanner(rd)
	sc.Buffer(make([]byte, 0, 64*1024), answerLineLimit)
	next := 0
	for sc.Scan() {
		var r answerRow
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		st := answerStep{index: next}
		if r.Index != nil {
			st.index = *r.Index
		}
		next = max(next, st.index+1)
		switch {
		case r.Type == "USER_INPUT":
			st.kind = answerStepUser
			st.from, st.to, _ = modelSwitch(r.Content)
		case r.Source == "MODEL" && r.Type == "PLANNER_RESPONSE":
			st.kind = answerStepPlanner
			st.text = strings.TrimSpace(r.Content)
			st.calls = hasToolCalls(r.ToolCalls)
			st.done = r.Status == "" || r.Status == "DONE"
			st.at = trustedTime(r.CreatedAt)
			st.model = strings.TrimSpace(r.Model)
		case r.Type == "ERROR_MESSAGE":
			st.kind = answerStepFailure
		case r.Source == "MODEL":
			st.kind = answerStepWork
		default:
			continue // System bookkeeping says nothing about the turn.
		}
		steps = append(steps, st)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return steps, nil
}

// hasToolCalls reports whether a planner row carries at least one call. Anything that is not a
// non-empty list counts as none, like parseToolCalls.
func hasToolCalls(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return false
	}
	var elems []json.RawMessage
	return json.Unmarshal(raw, &elems) == nil && len(elems) > 0
}

type answerCandidate struct {
	text, at, model string
	valid           bool // dropped when the turn goes on, fails or goes unfinished after it
}

// lastAnswerOf folds the transcript's steps into the newest completed answer.
//
// An answer is the last text planner row of a turn; a turn is the run of steps between two
// prompts. A planner row is a candidate only when it has text, called no tool and finished
// (the rows of recent builds say so with a `tool_calls` list; an older row has none, so the
// steps after it decide). It stays one only while nothing after it goes on or fails the turn:
//   - a tool step, a planner row that calls tools, or one that did not finish (the model is
//     still at work, or the step failed) ends it, and so does an error;
//   - a later text planner row replaces it.
//
// The turn's last candidate is its answer when a later prompt closed the turn, or when no turn
// is in flight: a candidate at the very end of a running conversation may still be the
// sentence before a tool call that has not been written yet.
//
// A newer turn without such an answer (in flight, failed, interrupted) leaves the previous
// answer in place. The model is the one the row records; a row without one takes the model the
// prompts' switch notes name, so a later switch never relabels an earlier answer. A
// conversation that never switched records none, and the card then says which model the
// session is set to run.
func lastAnswerOf(steps []answerStep, inFlight bool, byLabel map[string]string) agents.Answer {
	// A late line can land after later turns: order by step index, as the mirror does. A second
	// copy of one index needs no special care here, because it only ever follows the first and
	// every kind of row either replaces a text candidate or ends it.
	sort.SliceStable(steps, func(i, j int) bool { return steps[i].index < steps[j].index })
	live := steps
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
	var cands []answerCandidate
	invalidate := func() {
		for i := range cands {
			cands[i].valid = false
		}
	}
	closeTurn := func(closed bool) {
		if closed || !inFlight {
			for i := len(cands) - 1; i >= 0; i-- {
				if cands[i].valid {
					c := cands[i]
					best = agents.Answer{Say: agents.SayLine(c.text), At: c.at, Model: c.model}
					break
				}
			}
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
		case answerStepWork, answerStepFailure:
			invalidate()
		case answerStepPlanner:
			if st.calls || !st.done || st.text == "" {
				invalidate()
				continue
			}
			model := st.model
			if model == "" {
				model = history
			}
			cands = append(cands, answerCandidate{text: st.text, at: st.at, model: model, valid: true})
		}
	}
	closeTurn(false)
	return best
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
