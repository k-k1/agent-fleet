package grok

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

func (h *threadHandle) onNotify(method string, params json.RawMessage) {
	h.Touch()
	if method != "session/update" {
		return
	}
	var p struct {
		Update struct {
			SessionUpdate string `json:"sessionUpdate"`
			Content       struct{ Text string }
			ToolCallID    string `json:"toolCallId"`
			Title         string
			Status        string
			RawInput      json.RawMessage `json:"rawInput"`
			RawOutput     json.RawMessage `json:"rawOutput"`
			CurrentModeID string          `json:"currentModeId"`
		}
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	u := p.Update
	switch u.SessionUpdate {
	case "user_message_chunk":
		h.Buf().UserChunk(u.Content.Text)
	case "agent_message_chunk":
		h.Buf().AgentChunk(u.Content.Text)
	case "agent_thought_chunk":
		h.Buf().ThoughtChunk(u.Content.Text)
	case "tool_call":
		h.NoteToolCall(u.SessionUpdate, u.ToolCallID, u.Status)
		h.Buf().ToolCall(u.ToolCallID, u.Title, toolInfo(u.RawInput), "", "", nil)
	case "tool_call_update":
		h.NoteToolCall(u.SessionUpdate, u.ToolCallID, u.Status)
		if output := toolOutput(u.RawOutput); output != "" {
			h.Buf().ToolOutput(u.ToolCallID, output)
		}
	case "current_mode_update":
		if u.CurrentModeID != "" {
			h.SetRuntimeMode(fromACPMode(u.CurrentModeID))
		}
	}
}

func toolInfo(raw json.RawMessage) string {
	var in struct {
		Command     string
		Description string
		Path        string
		FilePath    string `json:"file_path"`
		FilePathACP string `json:"filePath"`
		TargetFile  string `json:"target_file"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return ""
	}
	return cmp.Or(in.Command, in.Path, in.FilePath, in.FilePathACP, in.TargetFile, in.Description)
}

func toolOutput(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var shell struct {
		ExitCode *int    `json:"exitCode"`
		Stdout   *string `json:"stdout"`
		Stderr   *string `json:"stderr"`
	}
	if json.Unmarshal(raw, &shell) == nil && (shell.ExitCode != nil || shell.Stdout != nil || shell.Stderr != nil) {
		var lines []string
		for _, stream := range []*string{shell.Stdout, shell.Stderr} {
			if stream != nil && *stream != "" {
				lines = append(lines, *stream)
			}
		}
		if len(lines) == 0 && shell.ExitCode != nil && *shell.ExitCode != 0 {
			return fmt.Sprintf("(exit %d)", *shell.ExitCode)
		}
		return strings.Join(lines, "\n")
	}
	var compact bytes.Buffer
	if json.Compact(&compact, raw) != nil {
		return ""
	}
	return compact.String()
}

func recordManagedUsage(m session.Meta, raw json.RawMessage) {
	var u struct {
		ModelID   string `json:"modelId"`
		Input     *int   `json:"inputTokens"`
		Output    *int   `json:"outputTokens"`
		CacheRead int    `json:"cachedReadTokens"`
	}
	if json.Unmarshal(raw, &u) != nil || u.Input == nil || u.Output == nil ||
		*u.Input < 0 || *u.Output < 0 || u.CacheRead < 0 || u.CacheRead > *u.Input {
		return
	}
	fresh := *u.Input - u.CacheRead
	id := "grok-prompt:" + rand.Text()
	row := usagex.Record{
		TS: time.Now().UTC().Format(time.RFC3339), Call: id, Key: id,
		Feature: usagex.FeatureSession, Kind: Kind, Ref: m.Name,
		Origin: session.OriginOf(m), OriginConv: m.OriginConv,
		ModelRaw: u.ModelID, Model: u.ModelID, ModelReq: modelID(m.Model), ModelSrc: usagex.ModelReported,
		In: fresh, Out: *u.Output, CacheRead: u.CacheRead,
		Spend: usagex.Spend(fresh, 0, *u.Output), Measured: usagex.MeasuredPartial, OK: true,
		// The transcript fold counts the turn. ACP metadata contributes the tokens.
		TokensOnly: true,
	}
	if u.ModelID == "" {
		row.Model, row.ModelSrc = usagex.ModelFallback(row.ModelReq)
	}
	if m.LaunchRoute != nil {
		row.Route, row.Connection = m.LaunchRoute.Route, m.LaunchRoute.Binding
	}
	if err := usagex.AppendRows([]usagex.Record{row}); err != nil {
		log.Printf("grok: could not record Managed turn usage: %v", err)
	}
}
