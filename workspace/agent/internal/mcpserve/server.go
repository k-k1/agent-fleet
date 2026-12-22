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
	"sync"
	"time"
)

// Server is one MCP server. Call runs a tool whose name is in Tools; an error is shown to the model
// as the tool's own failure, so its text must carry no secret.
type Server struct {
	Name         string
	Instructions string
	Tools        []map[string]any // what can be called
	// Offered is what tools/list answers when that is less than Tools; nil is all of them.
	Offered func(context.Context) []map[string]any
	Timeout time.Duration // bounds one tool call
	// Concurrent runs each tool call beside the reading of the next message. A call then ends when
	// the client cancels it, and a client that asked for progress is told the call is alive: both are
	// needed by a call that waits for a person.
	Concurrent bool
	Call       func(ctx context.Context, name string, args json.RawMessage) (string, error)
}

func (s Server) has(tool string) bool {
	for _, t := range s.Tools {
		if t["name"] == tool {
			return true
		}
	}
	return false
}

// progressEvery is how often a running call reports itself; some clients end a silent one after 60 s.
// A var so a test can shorten it.
var progressEvery = 15 * time.Second

// Serve answers MCP requests on in until it closes, a write to out fails or ctx ends, one line per
// message. Every tool call runs under ctx, and none outlives Serve.
func (s Server) Serve(ctx context.Context, in io.Reader, out io.Writer) {
	ctx, cancel := context.WithCancel(ctx)
	var calls sync.WaitGroup
	defer calls.Wait()
	defer cancel()
	var mu sync.Mutex
	// A client that went away is the end of the conversation, like EOF.
	write := func(msg []byte) bool {
		if msg == nil {
			return true
		}
		mu.Lock()
		defer mu.Unlock()
		if _, err := out.Write(append(msg, '\n')); err != nil {
			cancel()
			return false
		}
		return true
	}
	running := map[string]context.CancelFunc{}
	var runMu sync.Mutex
	lines := readLines(ctx, in)
	for {
		var line []byte
		select {
		case <-ctx.Done():
			return
		case l, ok := <-lines:
			if !ok {
				return
			}
			line = l
		}
		if len(bytes.TrimSpace(line)) > 0 && ctx.Err() == nil {
			var h head
			if s.Concurrent {
				_ = json.Unmarshal(line, &h)
			}
			id := string(bytes.TrimSpace(h.ID))
			switch {
			case h.Method == "notifications/cancelled":
				runMu.Lock()
				if stop := running[string(bytes.TrimSpace(h.Params.RequestID))]; stop != nil {
					stop()
				}
				runMu.Unlock()
			case h.Method == "tools/call" && id != "" && id != "null":
				cctx, stop := context.WithCancel(ctx)
				runMu.Lock()
				running[id] = stop
				runMu.Unlock()
				calls.Add(1)
				go func() {
					defer calls.Done()
					ended := make(chan struct{})
					calls.Add(1)
					go func() {
						defer calls.Done()
						keepAlive(cctx, ended, h.Params.Meta.ProgressToken, write)
					}()
					resp := s.Dispatch(cctx, line)
					close(ended)
					runMu.Lock()
					cancelled := cctx.Err() != nil
					delete(running, id)
					runMu.Unlock()
					stop()
					if !cancelled { // MCP: a cancelled request gets no answer
						write(resp)
					}
				}()
			default:
				if !write(s.Dispatch(ctx, line)) {
					return
				}
			}
		}
	}
}

// readLines reads beside Serve, which has to end when a write fails though the client keeps in open:
// nothing can interrupt the read itself.
func readLines(ctx context.Context, in io.Reader) <-chan []byte {
	lines := make(chan []byte)
	go func() {
		defer close(lines)
		r := bufio.NewReaderSize(in, 1<<20)
		for {
			line, err := r.ReadBytes('\n')
			select {
			case lines <- line:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return lines
}

// head is what Serve itself reads of a message.
type head struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		RequestID json.RawMessage `json:"requestId"`
		Meta      struct {
			ProgressToken json.RawMessage `json:"progressToken"`
		} `json:"_meta"`
	} `json:"params"`
}

func keepAlive(ctx context.Context, ended <-chan struct{}, token json.RawMessage, write func([]byte) bool) {
	if t := string(bytes.TrimSpace(token)); t == "" || t == "null" {
		return
	}
	tick := time.NewTicker(progressEvery)
	defer tick.Stop()
	for n := 1; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-ended:
			return
		case <-tick.C:
			b, err := json.Marshal(progressMsg{"2.0", "notifications/progress", progressParams{token, n}})
			if err != nil || !write(b) {
				return
			}
		}
	}
}

type progressMsg struct {
	JSONRPC string         `json:"jsonrpc"`
	Method  string         `json:"method"`
	Params  progressParams `json:"params"`
}

type progressParams struct {
	ProgressToken json.RawMessage `json:"progressToken"`
	Progress      int             `json:"progress"`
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
	tools := func() []map[string]any {
		if s.Offered != nil {
			return s.Offered(ctx)
		}
		return s.Tools
	}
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
			"tools":      tools(),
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
