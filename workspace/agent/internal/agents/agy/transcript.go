package agy

// The transcript reader for the chat mirror (generic /messages). agy appends to
// brain/<conversation-uuid>/.system_generated/logs/transcript_full.jsonl per conversation,
// LIVE while a turn is still running (verified on real hardware: the brain directory and
// the jsonl appear right after the first prompt, and the PLANNER_RESPONSE line is readable
// by the time the answer completes). The conversation DB supplies missing turn
// boundaries and executor failure details. One JSONL line records one step:
//
//	{"step_index":N,"source":"USER_EXPLICIT|MODEL|SYSTEM","type":"USER_INPUT|
//	 PLANNER_RESPONSE|<TOOL_NAME>|…","status":"DONE","created_at":…,"content":…}
//
// The mapping: USER_INPUT → a user turn (only the inside of <USER_REQUEST> is extracted);
// MODEL/PLANNER_RESPONSE yields assistant text. Other MODEL rows become tool
// parts, named by their type or a recognizable GENERIC result. An ERROR_MESSAGE
// becomes an error part when matched to the DB. Other errors remain tool parts.
// A SYSTEM_MESSAGE (a background task finished and woke the model) shows nothing but ends
// the open assistant turn, as in lastAnswerOf: joined to it, the text written before the
// wait would be read as the answer (/answer-turns keeps the head of a trailing text run).
// Other system bookkeeping such as checkpoints is model-facing.

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// brainDir is agy's per-conversation artifact root (plans, logs, uploads).
func brainDir() string { return filepath.Join(stateDir(), "brain") }

// transcriptPath prefers transcript_full.jsonl (never truncated) over
// transcript.jsonl (the model-facing view, which drops steps once agy
// checkpoints a long conversation).
func transcriptPath(conv string) string {
	logs := filepath.Join(brainDir(), conv, ".system_generated", "logs")
	full := filepath.Join(logs, "transcript_full.jsonl")
	if _, err := os.Stat(full); err == nil {
		return full
	}
	return filepath.Join(logs, "transcript.jsonl")
}

func (agentImpl) Transcript(m session.Meta) (agents.TranscriptData, bool) {
	// The conversation UUID is adopted by captureConversation (brain-dir diff
	// while alive, cwd-map on graceful exit). Before the first prompt lands
	// there is no conversation yet — an empty transcript is the truth.
	conv := sids.Read(session.UUID(m.Dir, m.Name))
	td := agents.TranscriptData{StepIndexed: true}
	if conv == "" {
		return td, true
	}
	path := transcriptPath(conv)
	td.Path = path
	// A pending ASK_QUESTION / permission prompt never reaches the jsonl (measured:
	// nothing is recorded while it is pending), so the interactive card's payload
	// comes from the conversation-DB probe: real options for questions, a synthesized menu for
	// permissions (pending.go). The generic /messages handler only surfaces
	// Pending while the session is alive, which gates out a killed session's
	// stale status=9 row.
	if _, qs := Probe(m); len(qs) > 0 {
		td.Pending = qs
	}
	var log io.Reader = strings.NewReader("")
	if f, err := os.Open(path); err == nil {
		defer f.Close()
		log = f
	}
	users, failures := transcriptDatabaseSteps(conv)
	if failure, ok := hookExecutorFailure(m, conv); ok &&
		(len(failures) == 0 || failures[len(failures)-1].index < failure.index) {
		failures = append(failures, failure)
	}
	td.Turns = parseTranscript(log, users, failures, readCommandStep(conv))
	// A conversation that never switched models records none, so its turns carry the model
	// the session was launched (or last resumed) with.
	stampModel(td.Turns, modelLabel(m.Model))
	return td, true
}

// stampModel labels every still-unlabelled assistant turn with model, for the mirror's
// per-response badge.
func stampModel(turns []transcript.Turn, model string) {
	if model == "" {
		return
	}
	for i := range turns {
		if turns[i].Role == "assistant" && turns[i].Model == "" {
			turns[i].Model = model
		}
	}
}

// modelLabel is the inverse of modelID: the display name `agy models` lists for id, or id
// itself when the catalog has not been fetched. The transcript's switch notes carry display
// names, so both sources then read the same. The catalog is walked in its listed order so an
// id listed under two names always answers with the same one.
func modelLabel(id string) string {
	modelsMu.Lock()
	defer modelsMu.Unlock()
	for _, c := range modelsList {
		if c.ID == id {
			return c.Label
		}
	}
	return id
}

// stepLine is one transcript_full.jsonl row (fields we read).
type stepLine struct {
	Index   *int   `json:"step_index"`
	Source  string `json:"source"`
	Type    string `json:"type"`
	Content string `json:"content"`
	// ToolCalls is on a PLANNER_RESPONSE: the calls the model made. Decoded apart from the
	// row (parseToolCalls) so a malformed value never drops the row's text.
	ToolCalls json.RawMessage `json:"tool_calls"`
}

// userRequestRe extracts the actual prompt from agy's USER_INPUT wrapper — the
// content also carries <ADDITIONAL_METADATA> (local time) and
// <USER_SETTINGS_CHANGE> blocks meant for the model, not the user.
var userRequestRe = regexp.MustCompile(`(?s)<USER_REQUEST>\n?(.*?)\n?</USER_REQUEST>`)

// Both the tool result and its serializer can add timestamps. Strip the whole
// prefix while keeping matching lines inside the result body.
var stepMetaLineRe = regexp.MustCompile(`^(?:(?:Created At|Completed At): [^\n]*\n?)+`)

// toolOutputMax bounds a tool part's output shown in the mirror (the terminal
// remains the raw view; the mirror wants the gist).
const toolOutputMax = 4000

// commandIndentRe is the 4-tab indent agy's RUN_COMMAND result template puts on
// every line after the status sentence ("The command completed successfully.\n
// \t\t\t\tOutput:\n\t\t\t\t<line>…"), which renders as a ragged block in the mirror's
// tool part. Exactly the template's prefix is stripped per line — output that is
// itself tab-indented keeps its own tabs (they sit after the template's four).
var commandIndentRe = regexp.MustCompile(`(?m)^\t{4}`)

func stripCommandIndent(s string) string { return commandIndentRe.ReplaceAllString(s, "") }

type mirrorStep struct {
	index    int
	user     bool
	wake     bool // a SYSTEM_MESSAGE: the model's next part starts a new turn
	from, to string
	part     transcript.Part
	real     bool // the index came from the row's step_index, not from the running counter
	gone     bool // the row's text was too long to keep: it shows nothing, nor do earlier copies
	seq      int  // line number of this copy, to tell whether a later row overwrote it
}

func readMirrorSteps(log io.Reader, users []int, failures []executorErrorStep, commandAt func(int) string) []mirrorStep {
	knownErrors := make(map[int]bool, len(failures))
	for _, failure := range failures {
		knownErrors[failure.index] = true
	}
	var steps []mirrorStep
	sc := transcript.NewLineScanner(log)
	nextIndex := 0
	// The last row seen at each real step index, whatever it was: its line number and, for a
	// planner, its calls. Rows the mirror hides (an empty planner, a system step) count, so
	// an overwrite in either direction ends the older copy's say in the naming.
	final := map[int]observed{}
	seq := 0
	prompted := map[int]bool{} // step indexes whose surviving row is a prompt with its text read
	boundaries := make(map[int]bool, len(users))
	for _, u := range users {
		boundaries[u] = true
	}
	for sc.Scan() {
		var s stepLine
		if json.Unmarshal(sc.Bytes(), &s) != nil {
			continue
		}
		step := mirrorStep{index: nextIndex, real: s.Index != nil}
		if s.Index != nil {
			step.index = *s.Index
		}
		nextIndex = max(nextIndex, step.index+1)
		seq++
		step.seq = seq
		if s.Index != nil {
			o := observed{seq: seq}
			switch {
			case s.Type == "USER_INPUT":
				boundaries[step.index] = true
			case s.Source == "MODEL" && s.Type == "PLANNER_RESPONSE":
				o.calls = parseToolCalls(s.ToolCalls)
			}
			final[step.index] = o
		}
		switch {
		case s.Type == "USER_INPUT":
			// A later copy too long to read says nothing new about a prompt already read.
			if sc.Lost("content") && prompted[step.index] {
				continue
			}
			step.user = true
			step.from, step.to, _ = modelSwitch(s.Content)
			text := s.Content
			if m := userRequestRe.FindStringSubmatch(text); m != nil {
				text = m[1]
			}
			step.part = transcript.Part{Kind: "text", Text: strings.TrimSpace(text)}
		case s.Source == "MODEL" && s.Type == "PLANNER_RESPONSE":
			text := strings.TrimSpace(s.Content)
			step.gone = sc.Lost("content")
			if text == "" && !step.gone {
				continue
			}
			step.part = transcript.Part{Kind: "text", Text: text}
		case s.Type == "SYSTEM_MESSAGE":
			step.wake = true
		case s.Type == "ERROR_MESSAGE" && s.Index != nil && knownErrors[step.index]:
			continue // The DB supplies the sanitized error at this step, even if this line arrived late.
		case s.Source == "MODEL", s.Type == "ERROR_MESSAGE":
			step.part = withCommand(toolStep(s.Type, s.Content), s, commandAt)
		default:
			continue // System bookkeeping is model-facing context management.
		}
		prompted[step.index] = step.user && !sc.Lost("content")
		steps = append(steps, step)
	}
	// A late line can be written after later turns. Keep only normalized parts in
	// memory so sorting never retains the full, potentially large tool payloads.
	sort.SliceStable(steps, func(i, j int) bool { return steps[i].index < steps[j].index })
	nameToolSteps(steps, final, boundaries)
	return steps
}

// nameToolSteps applies each planner's calls to the result steps that provably belong to
// it. agy gives a planner's results the indexes right after it, one per call, in call
// order (measured on 1.5.x), but a call that is rejected may leave no result, and a late
// rewrite or a prompt recorded only in the DB can put a step of another turn where a
// result would be. So a planner's calls are applied only when exactly len(calls) tool
// steps, all with real step indexes, follow it without a gap and without a user boundary
// (JSONL or DB) in between. Any other shape leaves every one of those steps as it was.
func nameToolSteps(steps []mirrorStep, final map[int]observed, boundaries map[int]bool) {
	last := make(map[int]int, len(steps)) // index → position of the surviving copy
	for i, st := range steps {
		last[st.index] = i
	}
	for at, o := range final {
		calls := o.calls
		if len(calls) == 0 {
			continue
		}
		run := make([]int, 0, len(calls))
		for idx := at + 1; !boundaries[idx]; idx++ {
			pos, ok := last[idx]
			if !ok || !steps[pos].real || steps[pos].user || steps[pos].part.Kind != "tool" || steps[pos].seq != final[idx].seq {
				break
			}
			run = append(run, pos)
		}
		if len(run) != len(calls) {
			continue
		}
		for k, pos := range run {
			steps[pos].part = withToolCall(steps[pos].part, calls[k])
		}
	}
}

// parseToolCalls reads a planner row's tool_calls leniently: anything that is not a list
// yields none, and an element that does not decode keeps its slot (empty) so the
// remaining calls stay aligned with their results.
func parseToolCalls(raw json.RawMessage) []callMeta {
	var elems []json.RawMessage
	if json.Unmarshal(raw, &elems) != nil {
		return nil
	}
	calls := make([]callMeta, len(elems))
	for i, e := range elems {
		var c toolCall
		if json.Unmarshal(e, &c) == nil {
			calls[i] = metaOf(c)
		}
	}
	return calls
}

// observed is the final row at one real step index (see readMirrorSteps).
type observed struct {
	seq   int
	calls []callMeta
}

func parseTranscript(log io.Reader, users []int, failures []executorErrorStep, commandAt func(int) string) []transcript.Turn {
	var turns []transcript.Turn
	var cur *transcript.Turn // open assistant turn
	flush := func() {
		if cur != nil {
			var texts []string
			for _, p := range cur.Parts {
				if p.Kind == "text" && p.Text != "" {
					texts = append(texts, p.Text)
				}
			}
			cur.Text = strings.Join(texts, "\n\n")
			turns = append(turns, *cur)
			cur = nil
		}
	}
	userIndex := -1
	// wokeIndex is the step of the wake-up that closed an assistant turn since the last prompt.
	// The turn after it takes its Idx from there: the prompt's would repeat the closed turn's.
	wokeIndex := -1
	model := "" // the model named by the latest switch note
	startTurn := func(index int) {
		if userIndex != index {
			flush()
			userIndex, wokeIndex = index, -1
		}
	}
	addPart := func(index int, part transcript.Part) {
		if cur == nil {
			// Reserve the odd index after the prompt for its response, including
			// when the first available part comes from the DB or a checkpoint.
			anchor := index
			if userIndex >= 0 {
				anchor = userIndex
			}
			if wokeIndex >= 0 {
				anchor = wokeIndex
			}
			cur = &transcript.Turn{Role: "assistant", Idx: 2*anchor + 1, Model: model}
		}
		cur.Parts = append(cur.Parts, part)
	}
	addFailure := func() {
		failure := failures[0]
		// The Console may see this failure after the user sends a newer prompt.
		addPart(failure.index, transcript.Part{Kind: "error", Text: failure.text, Cause: "agy_executor_failure"})
		failures = failures[1:]
	}
	advance := func(before int) {
		for len(users) > 0 && users[0] <= before {
			for len(failures) > 0 && failures[0].index < users[0] {
				addFailure()
			}
			startTurn(users[0])
			users = users[1:]
		}
		for len(failures) > 0 && failures[0].index < before {
			addFailure()
		}
	}
	steps := readMirrorSteps(log, users, failures, commandAt)
	for i, step := range steps {
		if i+1 < len(steps) && steps[i+1].index == step.index {
			continue // The last write for this step supersedes earlier copies.
		}
		advance(step.index)
		if step.user {
			startTurn(step.index)
			// agy writes no model on its own steps; the only record is the switch note it
			// prefixes to the next prompt. The note's "from" is what answered every turn
			// before it, so the first note also labels the turns already parsed.
			if step.to != "" {
				if model == "" && step.from != "None" {
					stampModel(turns, step.from)
				}
				model = step.to
			}
			if step.part.Text != "" {
				turns = append(turns, transcript.Turn{
					Role: "user", Text: step.part.Text, Idx: 2 * step.index,
					Parts: []transcript.Part{step.part},
				})
			}
		} else if step.wake {
			// With no turn open (the wake-up came before the model wrote anything) there is
			// nothing to close, and the Idx the next turn would get stays as it was.
			if cur != nil {
				flush()
				wokeIndex = step.index
			}
		} else if !step.gone {
			addPart(step.index, step.part)
		}
	}
	for len(users) > 0 {
		advance(users[0])
	}
	for len(failures) > 0 {
		addFailure()
	}
	flush()
	return turns
}
