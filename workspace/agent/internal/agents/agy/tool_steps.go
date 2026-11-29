package agy

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// The CLI uses a local ID or prefixes it with the task's conversation UUID.
const taskIDPattern = `(?:` + conversationIDPattern + `/)?([A-Za-z0-9_-]+)`

var (
	commandExitRe       = regexp.MustCompile(`^(?:The command|Command) exited with code (-?[0-9]+)\.$`)
	backgroundCommandRe = regexp.MustCompile(`^Background command ID: ([A-Za-z0-9_-]+)$`)
	backgroundTaskRe    = regexp.MustCompile(`^Tool is running as a background task with task id: ` + taskIDPattern + `$`)
	taskStatusRe        = regexp.MustCompile(`^Task: ` + taskIDPattern + `\nStatus: ((?i:pending|queued|running|waiting|done|completed|error|failed|canceled|interrupted|halted))(?:\n|$)`)
	readFileRe          = regexp.MustCompile("^File Path: `((?:file:///|/)[^`\n]+)`\nTotal Lines: [0-9]+\nTotal Bytes: [0-9]+(?:\n|$)")
)

// readSliceRe is the result template of agy's read_file tool, which carries no path of
// its own: "Showing lines 1-1 of 1" then numbered lines.
var readSliceRe = regexp.MustCompile(`^Showing lines [0-9]+-[0-9]+ of [0-9]+(?:\n|$)`)

// mcpNameRe bounds what becomes part of a tool name: server and tool names as MCP
// servers register them.
var mcpNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// toolCall is one entry of a PLANNER_RESPONSE's tool_calls.
type toolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// callMeta is what a call contributes to the step that answers it, reduced at scan time so
// no raw arguments outlive the row. A zero value (kind "") names nothing but keeps its slot.
type callMeta struct {
	kind string // "read" | "mcp"
	tool string // mcp: the Mirror tool name
	info string // read: the path; mcp: the clipped arguments
}

// metaOf reduces a call to the two kinds withToolCall can name: read_file (the path comes
// from the call) and call_mcp_tool (server, tool and arguments come from the call).
func metaOf(c toolCall) callMeta {
	switch c.Name {
	case "read_file":
		var a struct{ Path string }
		if json.Unmarshal(c.Args, &a) == nil && a.Path != "" {
			return callMeta{kind: "read", info: transcript.Clip(agyPath(a.Path))}
		}
	case "call_mcp_tool":
		var a struct {
			ServerName, ToolName string
			Arguments            json.RawMessage
		}
		if json.Unmarshal(c.Args, &a) != nil || !mcpNameRe.MatchString(a.ServerName) || !mcpNameRe.MatchString(a.ToolName) {
			return callMeta{}
		}
		m := callMeta{kind: "mcp", tool: "mcp__" + a.ServerName + "__" + a.ToolName}
		var buf bytes.Buffer
		if json.Compact(&buf, a.Arguments) == nil && buf.String() != "{}" && buf.String() != "null" {
			m.info = transcript.Clip(buf.String())
		}
		return m
	}
	return callMeta{}
}

// withToolCall names a result step the transcript left as an unclassified GENERIC from
// the call that produced it. A read needs the read template in the result; anything else
// stays as it was. The caller (nameToolSteps) decides whether the call provably belongs
// to the step.
func withToolCall(p transcript.Part, c callMeta) transcript.Part {
	if p.Tool != "GENERIC" || p.Info != "" || p.File != "" {
		return p
	}
	switch c.kind {
	case "read":
		if readSliceRe.MatchString(p.Output) {
			p.Tool, p.Info = "VIEW_FILE", c.info
		}
	case "mcp":
		p.Tool, p.Info = c.tool, c.info
	}
	return p
}

func toolStep(typ, content string) transcript.Part {
	body := strings.TrimSpace(content[len(stepMetaLineRe.FindString(content)):])
	out := body
	if typ == "RUN_COMMAND" {
		out = stripCommandIndent(out)
	}
	if len(out) > toolOutputMax {
		out = out[:toolOutputMax] + "…"
	}
	p := transcript.Part{Kind: "tool", Tool: typ, Output: out}
	// The edit diff can sit past the display limit. Reads only carry Info because
	// File feeds the changed-files list.
	p.File, p.Verb, p.Edits = stepEdit(body)
	if p.File != "" {
		p.Info = transcript.Clip(p.File)
		if typ == "GENERIC" {
			p.Tool = "EDIT_FILE"
			if p.Verb == "add" {
				p.Tool = "WRITE_FILE"
			}
		}
		return p
	}
	p.Tool, p.Info = describeToolResult(typ, body)
	return p
}

func describeToolResult(typ, body string) (tool, info string) {
	first, _, _ := strings.Cut(body, "\n")
	if typ == "GENERIC" || typ == "RUN_COMMAND" {
		if first == "The command completed successfully." {
			return "RUN_COMMAND", "completed successfully"
		}
		if m := commandExitRe.FindStringSubmatch(first); m != nil {
			return "RUN_COMMAND", transcript.Clip("exit code " + m[1])
		}
		if m := backgroundCommandRe.FindStringSubmatch(first); m != nil {
			return "RUN_COMMAND", transcript.Clip(m[1] + " · started in background")
		}
	}
	if typ == "GENERIC" {
		if m := backgroundTaskRe.FindStringSubmatch(first); m != nil {
			return "Background task", transcript.Clip(m[1] + " · started in background")
		}
		// The whole status header distinguishes a task check from arbitrary output.
		if m := taskStatusRe.FindStringSubmatch(body); m != nil {
			return "Check task status", transcript.Clip(m[1] + " · " + strings.ToLower(m[2]) + " when checked")
		}
	}
	if typ == "GENERIC" || typ == "VIEW_FILE" {
		if m := readFileRe.FindStringSubmatch(body); m != nil {
			return "VIEW_FILE", transcript.Clip(agyPath(m[1]))
		}
		// Legacy rows already name the tool and may only carry a bare path header.
		if path, ok := strings.CutPrefix(first, "File Path: "); typ == "VIEW_FILE" && ok {
			return typ, transcript.Clip(agyPath(path))
		}
	}
	return typ, ""
}
