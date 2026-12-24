package grok

import (
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

var uuidPattern = regexp.MustCompile(`^[[:xdigit:]]{8}(-[[:xdigit:]]{4}){3}-[[:xdigit:]]{12}$`)

func validID(id string) bool { return uuidPattern.MatchString(id) }

func (agentImpl) Transcript(m session.Meta) (agents.TranscriptData, bool) {
	if m.DriverKind() == session.DriverManaged {
		if h, ok := lifecycle.Get(m.Name); ok {
			return agents.TranscriptData{Turns: h.Buf().Snapshot()}, true
		}
		return agents.TranscriptData{}, true
	}
	sid := sids.Read(session.UUID(m.Dir, m.Name))
	if !validID(sid) {
		return agents.TranscriptData{}, true
	}
	root, err := os.OpenRoot(Home())
	if err != nil {
		return agents.TranscriptData{}, true
	}
	defer root.Close()
	matches, _ := fs.Glob(root.FS(), path.Join("agent-host/projects/*/agent-transcripts", sid, sid+".jsonl"))
	// The ID is globally unique. More than one match provides no reliable owner.
	if len(matches) != 1 {
		return agents.TranscriptData{}, true
	}
	file, err := root.Open(matches[0])
	if err != nil {
		return agents.TranscriptData{}, true
	}
	defer file.Close()
	return agents.TranscriptData{Turns: parseTranscript(file)}, true
}

type contentBlock struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	Name  string `json:"name"`
	Input struct {
		Command     string `json:"command"`
		Description string `json:"description"`
		Path        string `json:"path"`
	} `json:"input"`
}

type transcriptLine struct {
	Role    string `json:"role"`
	Message struct {
		Content []contentBlock `json:"content"`
	} `json:"message"`
}

func parseTranscript(r io.Reader) []transcript.Turn {
	var turns []transcript.Turn
	var answer transcript.Turn
	flush := func() {
		if len(answer.Parts) != 0 {
			turns = append(turns, answer)
		}
		answer = transcript.Turn{}
	}
	scanner := transcript.NewLineScanner(r)
	for line := 1; scanner.Scan(); line++ {
		var row transcriptLine
		if head := scanner.Skipped(); head != nil {
			// A skipped prompt still ends the answer before it.
			if transcript.HeadField(head, "role") == "user" {
				flush()
			}
			continue
		}
		if json.Unmarshal(scanner.Bytes(), &row) != nil {
			continue
		}
		switch row.Role {
		case "user":
			flush()
			var text strings.Builder
			for _, block := range row.Message.Content {
				if block.Type == "text" {
					text.WriteString(block.Text)
				}
			}
			prompt := unwrapPrompt(text.String())
			if prompt != "" {
				turns = append(turns, transcript.Turn{Role: "user", Idx: line, Text: prompt,
					Parts: []transcript.Part{{Kind: "text", Text: prompt}},
				})
			}
		case "assistant":
			if answer.Role == "" {
				answer = transcript.Turn{Role: "assistant", Idx: line}
			}
			for _, block := range row.Message.Content {
				appendAssistant(&answer, block)
			}
		}
	}
	flush()
	return turns
}

func unwrapPrompt(s string) string {
	if inner, ok := strings.CutPrefix(s, "<user_query>\n"); ok {
		if inner, ok = strings.CutSuffix(inner, "\n</user_query>"); ok {
			return inner
		}
	}
	return s
}

func appendAssistant(turn *transcript.Turn, block contentBlock) {
	switch block.Type {
	case "text":
		if block.Text != "" {
			if turn.Text != "" {
				turn.Text += "\n\n"
			}
			turn.Text += block.Text
			turn.Parts = append(turn.Parts, transcript.Part{Kind: "text", Text: block.Text})
		}
	case "tool_use":
		info := block.Input.Description
		if info == "" {
			info = block.Input.Command
		}
		if info == "" {
			info = block.Input.Path
		}
		turn.Parts = append(turn.Parts, transcript.Part{
			Kind: "tool", Tool: block.Name, Info: transcript.Clip(info),
			Command: transcript.Clip(block.Input.Command),
		})
	}
}
