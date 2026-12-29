package codex

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// How the rollout records an async question (measured, codex-cli 0.180.0, both routes): a
// request_user_input_async function_call, an output that says {"accepted":true} at once, and the
// answer as an ordinary user message, either the reply envelope or free text. codex's TUI answers
// a call's questions one envelope at a time.

// parseAsyncQuestions reads the arguments of a request_user_input_async call. Its questions are
// {title, options: [text]}, unlike request_user_input's.
func parseAsyncQuestions(arguments string) []transcript.Question {
	var args struct {
		Questions []struct {
			Title   string   `json:"title"`
			Options []string `json:"options"`
		} `json:"questions"`
	}
	if json.Unmarshal([]byte(arguments), &args) != nil {
		return nil
	}
	var qs []transcript.Question
	for _, q := range args.Questions {
		tq := transcript.Question{Question: q.Title}
		for _, o := range q.Options {
			tq.Options = append(tq.Options, transcript.Option{Label: o})
		}
		qs = append(qs, tq)
	}
	return qs
}

// askAccepted reports that the output of a request_user_input_async call says the question was put.
func askAccepted(output string) bool {
	var r struct {
		Accepted bool `json:"accepted"`
	}
	return json.Unmarshal([]byte(output), &r) == nil && r.Accepted
}

// askScan is the questions a rollout leaves open.
type askScan struct {
	dialogs map[string]string // request_user_input: call id -> timestamp of its function_call
	async   []openAsync       // request_user_input_async, oldest first
	turn    string            // the turn the lines are in
}

type openAsync struct {
	id, at, turn string
	left         []int // indexes of its questions that have no reply yet
}

func (s askScan) clone() askScan {
	return askScan{dialogs: maps.Clone(s.dialogs), async: slices.Clone(s.async), turn: s.turn}
}

// feed folds one rollout line in. A dialog closes with its output or its turn. An async question
// outlasts a turn that completed and closes as openAsks closes a thread's: by its reply, by any
// other message from the user, and when the turn that asked it was cut off or failed.
func (s *askScan) feed(ln []byte) {
	var ev struct {
		Type      string `json:"type"`
		Timestamp string `json:"timestamp"`
		Payload   struct {
			Type      string          `json:"type"`
			Name      string          `json:"name"`
			CallID    string          `json:"call_id"`
			Role      string          `json:"role"`
			Arguments json.RawMessage `json:"arguments"`
			Error     json.RawMessage `json:"error"`
			TurnID    string          `json:"turn_id"`
		} `json:"payload"`
	}
	if json.Unmarshal(ln, &ev) != nil {
		return
	}
	p := ev.Payload
	switch ev.Type + "/" + p.Type {
	case "response_item/function_call":
		switch {
		case p.CallID == "":
		case p.Name == "request_user_input":
			s.dialogs[p.CallID] = ev.Timestamp
		case p.Name == askTool:
			var arguments string
			_ = json.Unmarshal(p.Arguments, &arguments)
			a := openAsync{id: p.CallID, at: ev.Timestamp, turn: s.turn}
			for i := range parseAsyncQuestions(arguments) {
				a.left = append(a.left, i)
			}
			if len(a.left) > 0 {
				s.async = append(s.async, a)
			}
		}
	case "response_item/function_call_output", "response_item/custom_tool_call_output":
		delete(s.dialogs, p.CallID)
		if i := slices.IndexFunc(s.async, func(a openAsync) bool { return a.id == p.CallID }); i >= 0 {
			if _, out, _, _ := parseCallOutput(payloadOf(ln)); !askAccepted(out) {
				s.async = slices.Delete(s.async, i, i+1)
			}
		}
	case "response_item/message":
		if p.Role == "user" && len(s.async) > 0 {
			s.userSays(payloadOf(ln))
		}
	case "event_msg/task_started":
		clear(s.dialogs)
		s.turn = p.TurnID
	case "event_msg/task_complete":
		clear(s.dialogs)
		if _, failed := decodeRolloutError(p.Error); failed {
			s.dropAsked(p.TurnID)
		}
	case "event_msg/turn_aborted":
		clear(s.dialogs)
		s.dropAsked(p.TurnID)
	}
}

// dropAsked closes the async questions of a turn, and those of a turn that is not known.
func (s *askScan) dropAsked(turn string) {
	s.async = slices.DeleteFunc(s.async, func(a openAsync) bool { return turn == "" || a.turn == "" || a.turn == turn })
}

// userMessage is what the user wrote in a user message, and whether anything but text came with
// it. codex writes the instructions and the environment as user messages too, alone or in front of
// the text.
func userMessage(payload json.RawMessage) (text string, attached bool) {
	var msg struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(payload, &msg) != nil {
		return "", false
	}
	var sb strings.Builder
	for _, c := range msg.Content {
		sb.WriteString(c.Text)
		attached = attached || (c.Text == "" && c.Type != "" && c.Type != "input_text" && c.Type != "text")
	}
	return cleanUserText(sb.String()), attached
}

func (s *askScan) userSays(payload json.RawMessage) {
	text, attached := userMessage(payload)
	answers := askAnswers(text)
	if len(answers) == 0 {
		if attached || text != "" {
			s.async = nil
		}
		return
	}
	var open []openAsync
	for _, a := range s.async {
		var left []int
		for _, i := range a.left {
			if !slices.ContainsFunc(answers, func(r askAnswer) bool { return r.askRef == askRef{a.id, i} }) {
				left = append(left, i)
			}
		}
		if len(left) > 0 {
			a.left = left
			open = append(open, a)
		}
	}
	s.async = open
}

// noteReply keeps the answers a user message gives. The question can be in the history a fork
// inherited, so they reach its part only in fillAskAnswers.
func (p *rolloutParser) noteReply(payload json.RawMessage) {
	if !bytes.Contains(payload, []byte(askTool)) {
		return
	}
	text, _ := userMessage(payload)
	for _, a := range askAnswers(text) {
		if p.askReplies == nil {
			p.askReplies = map[askRef]string{}
		}
		p.askReplies[a.askRef] = a.text
	}
}

// fillAskAnswers sets the answers on the async questions in turns. A part counts as answered as a
// whole, so it gets its answer once every one of its questions has one.
func (p *rolloutParser) fillAskAnswers(turns []transcript.Turn) {
	if len(p.askReplies) == 0 {
		return
	}
	for ti := range turns {
		for pi := range turns[ti].Parts {
			part := &turns[ti].Parts[pi]
			if part.Kind != "question" || part.Tool != askTool || part.Answer != "" {
				continue
			}
			var given []string
			for i, q := range part.Questions {
				reply, ok := p.askReplies[askRef{part.QID, i}]
				if !ok && p.prefix != nil {
					reply, ok = p.prefix.askReplies[askRef{part.QID, i}]
				}
				if !ok {
					break
				}
				if len(part.Questions) > 1 {
					reply = `"` + q.Question + `"="` + reply + `"` // the form answerText uses
				}
				given = append(given, reply)
			}
			if len(given) == len(part.Questions) {
				part.Answer = strings.Join(given, ", ")
			}
		}
	}
}

func payloadOf(ln []byte) json.RawMessage {
	var ev struct {
		Payload json.RawMessage `json:"payload"`
	}
	_ = json.Unmarshal(ln, &ev)
	return ev.Payload
}
