// Package mcpserve is the stdio MCP server shared by the servers Agent Fleet runs inside
// `workspace-agent mcp-run`: the framing and the dispatch, with the tools supplied by the caller.
package mcpserve

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strconv"
	"time"
)

// Server is one MCP server. Call runs a tool whose name is in Tools; an error is shown to the model
// as the tool's own failure, so its text must carry no secret.
type Server struct {
	Name         string
	Instructions string
	Tools        []map[string]any
	Timeout      time.Duration // bounds one tool call
	Call         func(ctx context.Context, name string, args json.RawMessage) (string, error)
}

func (s Server) has(tool string) bool {
	for _, t := range s.Tools {
		if t["name"] == tool {
			return true
		}
	}
	return false
}

// Serve answers MCP requests on in until it closes, a write to out fails or ctx ends, one line per
// message. Every tool call runs under ctx.
func (s Server) Serve(ctx context.Context, in io.Reader, out io.Writer) {
	r := bufio.NewReaderSize(in, 1<<20)
	w := bufio.NewWriter(out)
	for ctx.Err() == nil {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 && ctx.Err() == nil {
			if resp := s.Dispatch(ctx, line); resp != nil {
				_, _ = w.Write(resp)
				_ = w.WriteByte('\n')
				// A client that went away is the end of the conversation, like EOF.
				if w.Flush() != nil {
					return
				}
			}
		}
		if err != nil {
			return
		}
	}
}

// Dispatch answers one message, nil for one that takes no answer. It speaks both protocol eras, as the af server does (mcp_stdio.go): the stateless
// one (server/discover, `_meta` on every request) and the initialize one.
func (s Server) Dispatch(ctx context.Context, line []byte) []byte {
	var req rpcReq
	if err := json.Unmarshal(line, &req); err != nil {
		return nil
	}
	isNotif := req.isNotification()
	if resp, stop := validateMeta(req); stop {
		return resp
	}
	info := map[string]any{"name": s.Name, "version": "1"}
	caps := map[string]any{"tools": map[string]any{}}
	switch req.Method {
	case "server/discover":
		return rpcResult(req.ID, map[string]any{
			"resultType":        "complete",
			"ttlMs":             60000,
			"cacheScope":        "private",
			"supportedVersions": supportedVersions,
			"capabilities":      caps,
			"serverInfo":        info,
			"_meta":             map[string]any{metaServerInfo: info},
			"instructions":      s.Instructions,
		})
	case "initialize":
		// Version negotiation: echo a version this era speaks, otherwise answer the newest it
		// speaks, and the client decides whether to go on.
		ver := initializeVersions[0]
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		for _, v := range initializeVersions {
			if p.ProtocolVersion == v {
				ver = v
			}
		}
		return rpcResult(req.ID, map[string]any{
			"protocolVersion": ver,
			"capabilities":    caps,
			"serverInfo":      info,
			"instructions":    s.Instructions,
		})
	case "notifications/initialized", "notifications/cancelled":
		return nil
	case "ping":
		if isNotif {
			return nil
		}
		return rpcResult(req.ID, map[string]any{"resultType": "complete"})
	case "tools/list":
		if isNotif {
			return nil
		}
		return rpcResult(req.ID, map[string]any{
			"resultType": "complete",
			"ttlMs":      60000,
			"cacheScope": "private",
			"tools":      s.Tools,
		})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if isNotif {
			return nil
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return rpcError(req.ID, errInvalidParams, "invalid params", nil)
		}
		if !s.has(p.Name) {
			return rpcError(req.ID, errInvalidParams, "unknown tool: "+strconv.Quote(p.Name), nil)
		}
		ctx, cancel := context.WithTimeout(ctx, s.Timeout)
		defer cancel()
		text, err := s.Call(ctx, p.Name, p.Arguments)
		if err != nil {
			return rpcResult(req.ID, map[string]any{
				"resultType": "complete",
				"isError":    true,
				"content":    []map[string]any{{"type": "text", "text": err.Error()}},
			})
		}
		return rpcResult(req.ID, map[string]any{
			"resultType": "complete",
			"content":    []map[string]any{{"type": "text", "text": text}},
		})
	default:
		if isNotif {
			return nil
		}
		return rpcError(req.ID, errMethodNotFound, "method not found: "+req.Method, nil)
	}
}
