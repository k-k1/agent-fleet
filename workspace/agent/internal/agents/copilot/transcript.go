package copilot

// Normalizes events.jsonl into transcript.Turn; this is the authoritative read path
// (docs/log/36). The event shapes are measured on v1.0.73 (docs/log/36 measurement record):
// user.message, assistant.turn_start, assistant.message,
// tool.execution_start|complete and assistant.turn_end are what gets rendered, and
// ephemeral events such as deltas and reasoning are never written to the file.
// Turn.Idx increases monotonically because it comes from the line number: the Console's
// pendingEcho/MirrorView require a monotonic idx (the lesson of agy 7354916).

import (
	"encoding/json"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/bridge"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

func (agentImpl) Transcript(m session.Meta) (agents.TranscriptData, bool) {
	sid := SessionID(m)
	if sid == "" {
		return agents.TranscriptData{}, true // no conversation yet (pre-launch): an empty mirror
	}
	td := agents.TranscriptData{Path: EventsPath(sid)}
	td.Turns = parseEvents(td.Path)
	managedEnrich(m, &td)
	return td, true
}

// event is the shared envelope of an events.jsonl line.
type event struct {
	Type string `json:"type"`
	TS   string `json:"timestamp"`
	// ID/ParentID: every events.jsonl line carries them (measured) — a uuid chain like
	// claude's. The user.message id is the fork anchor (docs/log/55 §55.5).
	ID       string          `json:"id"`
	ParentID string          `json:"parentId"`
	Data     json.RawMessage `json:"data"`
	// AgentID is set on the events of a subagent and absent on those of the session's own
	// agent (top level, not under data). Every reader of the log has to check it: a subagent
	// writes its own user.message and turn events into the same file, and a background one
	// interleaves them with the parent's open turn (testdata/subagent_events.jsonl).
	AgentID string `json:"agentId"`
}

// isSubagentLine reports whether an events.jsonl line is a subagent's (see event.AgentID).
func isSubagentLine(line []byte) bool {
	var ev struct {
		AgentID string `json:"agentId"`
	}
	return json.Unmarshal(line, &ev) == nil && ev.AgentID != ""
}

// outClip bounds tool output carried to the Console (same spirit as the other
// parsers — the mirror shows a preview, not the full stream).
const outClip = 4000

func clip(s string) string {
	if len(s) <= outClip {
		return s
	}
	cut := outClip
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut-- // never split a multi-byte rune: invalid UTF-8 is corrupted by JSON encoding
	}
	return s[:cut] + "\n…（省略）"
}

// parseEvents renders the whole events.jsonl into turns. Line numbers double as
// the monotonic Idx: user turns use their own line, assistant turns the line of
// their first contributing event.
func parseEvents(path string) []transcript.Turn {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	var turns []transcript.Turn
	var cur *transcript.Turn
	toolIdx := map[string]int{} // toolCallId -> cur.Parts index
	// Picture cards for this turn, spliced at flush (see the collection site below).
	var gen []transcript.PendingImage
	// Of a subagent's work the parent's turn takes only what it produced for the member: file
	// edits (the changed-files list reads them off Parts) and generated pictures. hidden holds
	// its other tool calls by id until the result says whether one made a picture.
	hidden := map[string]transcript.Part{}

	flush := func() {
		if cur == nil {
			return
		}
		cur.Parts = transcript.SplicePendingImages(cur.Parts, gen)
		gen = nil
		// Text flattens the turn for readers that never see Parts (get_session_output, the
		// idle report): prose and failures in recorded order, so a failure after an answer
		// still reaches them.
		text := ""
		for _, p := range cur.Parts {
			var piece string
			switch p.Kind {
			case "text":
				piece = p.Text
			case "error":
				piece = "[error] " + p.Text
			default:
				continue
			}
			if text != "" {
				text += "\n\n"
			}
			text += piece
		}
		cur.Text = text
		if len(cur.Parts) > 0 {
			turns = append(turns, *cur)
		}
		cur = nil
		toolIdx = map[string]int{}
	}
	// ensureCur opens the assistant turn when needed and advances its end time. copilot
	// records a turn as a SPAN (assistant.turn_start … assistant.turn_end) that is folded
	// into one Turn here, so TS can only ever be the turn's start — on a long tool-running
	// turn that is minutes (and possibly a day) before the answer the user is reading.
	// Every later event of the same turn pushes EndTS forward, so the footer is right even
	// when turn_end never arrives (turn still running, or the CLI died mid-turn).
	ensureCur := func(idx int, ts, model string) {
		if cur == nil {
			cur = &transcript.Turn{Role: "assistant", TS: ts, Idx: idx, Model: model}
		}
		if ts != "" {
			cur.EndTS = ts
		}
	}

	sc := transcript.NewLineScanner(f)
	idx := 0
	// inSpan is true between assistant.turn_start and assistant.turn_end. A session.error outside a
	// span is a whole failed turn (measured: the CLI writes no user.message and no turn events
	// for it), so it must not fold into the neighbouring error turn.
	inSpan := false
	for sc.Scan() {
		idx++
		var ev event
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		sub := ev.AgentID != ""
		// A subagent's prompt, replies, errors and turn boundaries are not the member's
		// messages nor the parent's answer; the launching tool call carries its result.
		if sub && ev.Type != "tool.execution_start" && ev.Type != "tool.execution_complete" {
			// Its output tokens still count: on the parent's open turn, or, with none open (a
			// background one reporting late), on a sidechain row of their own, which the chat
			// hides and the usage figures sum.
			if ev.Type == "assistant.message" {
				var d struct {
					Model        string `json:"model"`
					OutputTokens int    `json:"outputTokens"`
				}
				if json.Unmarshal(ev.Data, &d) != nil || d.OutputTokens == 0 {
					continue
				}
				if cur != nil {
					cur.OutTok += d.OutputTokens
					continue
				}
				turns = append(turns, transcript.Turn{
					Role: "assistant", Sidechain: true, Model: d.Model, OutTok: d.OutputTokens,
					TS: ev.TS, Idx: idx, Parts: []transcript.Part{},
				})
			}
			continue
		}
		switch ev.Type {
		case "user.message":
			var d struct {
				Content string `json:"content"`
			}
			if json.Unmarshal(ev.Data, &d) != nil || d.Content == "" {
				continue
			}
			flush()
			inSpan = false
			turns = append(turns, transcript.Turn{
				Role: "user", Text: d.Content, TS: ev.TS, Idx: idx,
				Parts:    []transcript.Part{{Kind: "text", Text: d.Content}},
				AnchorID: ev.ID,
			})
		case "assistant.turn_start":
			var d struct {
				Model string `json:"model"`
			}
			_ = json.Unmarshal(ev.Data, &d)
			flush()
			inSpan = true
			cur = &transcript.Turn{Role: "assistant", TS: ev.TS, Idx: idx, Model: d.Model}
		case "assistant.message":
			var d struct {
				Model        string `json:"model"`
				Content      string `json:"content"`
				OutputTokens int    `json:"outputTokens"`
			}
			if json.Unmarshal(ev.Data, &d) != nil {
				continue
			}
			ensureCur(idx, ev.TS, d.Model)
			if d.Model != "" {
				cur.Model = d.Model
			}
			cur.OutTok += d.OutputTokens
			if d.Content != "" {
				cur.Parts = append(cur.Parts, transcript.Part{Kind: "text", Text: d.Content})
			}
		case "tool.execution_start":
			var d struct {
				ToolCallID string          `json:"toolCallId"`
				ToolName   string          `json:"toolName"`
				Model      string          `json:"model"`
				Arguments  json.RawMessage `json:"arguments"`
			}
			if json.Unmarshal(ev.Data, &d) != nil {
				continue
			}
			part := transcript.Part{Kind: "tool", Tool: d.ToolName, Info: clip(toolLabel(d.Arguments))}
			if f, verb, es := toolEdits(d.ToolName, d.Arguments); f != "" {
				part.File, part.Verb, part.Edits = f, verb, es
			}
			if sub {
				if part.File == "" {
					hidden[d.ToolCallID] = part
					continue
				}
				d.Model = "" // the turn is the parent's, and so is its model
			}
			ensureCur(idx, ev.TS, d.Model)
			cur.Parts = append(cur.Parts, part)
			if d.ToolCallID != "" {
				toolIdx[d.ToolCallID] = len(cur.Parts) - 1
			}
		case "tool.execution_complete":
			var d struct {
				ToolCallID string `json:"toolCallId"`
				Success    bool   `json:"success"`
				Result     struct {
					Content string `json:"content"`
				} `json:"result"`
			}
			if json.Unmarshal(ev.Data, &d) != nil {
				continue
			}
			if part, ok := hidden[d.ToolCallID]; ok && sub {
				delete(hidden, d.ToolCallID)
				img, ok := transcript.GeneratedImagePart(part.Tool, d.Result.Content)
				if !ok {
					continue
				}
				ensureCur(idx, ev.TS, "")
				part.Output = clip(d.Result.Content)
				cur.Parts = append(cur.Parts, part)
				gen = append(gen, transcript.PendingImage{At: len(cur.Parts) - 1, Part: img})
				continue
			}
			if cur == nil {
				continue
			}
			if ev.TS != "" {
				cur.EndTS = ev.TS
			}
			i, ok := toolIdx[d.ToolCallID]
			if !ok || i >= len(cur.Parts) {
				continue
			}
			out := d.Result.Content
			if !d.Success && out == "" {
				out = "(failed)"
			}
			cur.Parts[i].Output = clip(out)
			// af's generate_image (ADR 0069) becomes a picture card after its own trace. The
			// card is only COLLECTED here and spliced at flush: toolIdx holds positions in
			// this same slice, so inserting now would move the row a later tool's output is
			// about to be written to.
			if img, ok := transcript.GeneratedImagePart(cur.Parts[i].Tool, d.Result.Content); ok {
				gen = append(gen, transcript.PendingImage{At: i, Part: img})
			}
		case "session.error":
			var d struct {
				Message   string `json:"message"`
				ErrorType string `json:"errorType"`
			}
			if json.Unmarshal(ev.Data, &d) != nil || !isTurnError(d.Message) {
				continue
			}
			if !inSpan {
				flush()
			}
			ensureCur(idx, ev.TS, "")
			label := "error"
			if d.ErrorType != "" {
				label = d.ErrorType
			}
			// The provider's own text, quoted as recorded; only secret-shaped substrings
			// are scrubbed, because the message can echo a request header or URL.
			cur.Parts = append(cur.Parts, transcript.Part{Kind: "error", Info: label, Text: clip(bridge.ScrubSecrets(d.Message))})
			if !inSpan {
				flush()
			}
		case "assistant.turn_end":
			inSpan = false
			if cur != nil && ev.TS != "" {
				cur.EndTS = ev.TS // the authoritative end of the span
			}
			flush()
		}
	}
	flush()
	return turns
}

// toolLabel picks the short human-facing label for a tool trace (unchanged order —
// description, then the command, then the path; it just reads the raw arguments now).
func toolLabel(args json.RawMessage) string {
	if len(args) == 0 {
		return ""
	}
	var a struct {
		Command     string `json:"command"`
		Description string `json:"description"`
		Path        string `json:"path"`
	}
	if json.Unmarshal(args, &a) != nil {
		return ""
	}
	for _, s := range []string{a.Description, a.Command, a.Path} {
		if s != "" {
			return s
		}
	}
	return ""
}

// toolEdits extracts the edit-family payload of a copilot tool call, so a session's
// changed-files list (docs/log/68) has a coordinate to list and a before/after to count.
//
// Measured (~/.copilot/session-state/*/events.jsonl, 2026-08): the tools observed were
// `view`, `bash`, `edit` and `grep`, and editing is `edit`, with
// {"path","old_str","new_str"}. `create` and `write` are accepted as siblings that share
// the same argument vocabulary; if they do not exist they simply never match. A file
// deletion goes through `bash` and rm, so it cannot be expressed here (git's own D picks
// it up).
//
// The names are an allowlist, never a denylist. Inverted, a version that renamed a tool
// would list files that were merely `view`ed as changed files. Missing one only costs a
// row that does not appear.
func toolEdits(name string, args json.RawMessage) (file, verb string, edits []transcript.Edit) {
	switch name {
	case "edit", "create", "write", "str_replace":
	default:
		return "", "", nil
	}
	if len(args) == 0 {
		return "", "", nil
	}
	var a struct {
		Path     string `json:"path"`
		FilePath string `json:"file_path"`
		OldStr   string `json:"old_str"`
		NewStr   string `json:"new_str"`
		Content  string `json:"content"`
		Contents string `json:"contents"`
	}
	if json.Unmarshal(args, &a) != nil {
		return "", "", nil
	}
	file = a.Path
	if file == "" {
		file = a.FilePath
	}
	if file == "" {
		return "", "", nil
	}
	if body := a.Content + a.Contents; a.OldStr == "" && a.NewStr == "" && body != "" {
		return file, "", []transcript.Edit{{Old: "", New: transcript.CapEdit(body)}}
	}
	if a.OldStr == "" && a.NewStr == "" {
		return "", "", nil // an edit-family name with no payload we understand
	}
	return file, "", []transcript.Edit{{Old: transcript.CapEdit(a.OldStr), New: transcript.CapEdit(a.NewStr)}}
}

// isModelFallbackNotice reports the session.error copilot writes when it ignores --model and
// carries on with auto ("Model \"X\" from --model flag is not available. Using \"auto\"
// instead."): the turn still runs, so showing it as a failure would mark a normal turn failed
// (recall.go reads the same line as evidence of a refusal).
func isModelFallbackNotice(msg string) bool {
	return strings.Contains(msg, "from --model flag is not available.") && strings.Contains(msg, "instead.")
}
