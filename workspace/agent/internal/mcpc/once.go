package mcpc

// A connection for one read with nobody watching (the Assistant's sources, ADR 0159 decision 7):
// every message is bounded, and a server that asks for a person's input ends the call. A stdio
// server gets the narrowed environment and a process group of its own.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
)

var (
	// ErrConfirmation: the server asked for a person's confirmation or input.
	ErrConfirmation = errors.New("mcpc: the server asked for a confirmation")
	// ErrTooLarge: one message was longer than the connection's bound.
	ErrTooLarge = errors.New("mcpc: the server's answer is too large")
)

// asksForPerson are the server requests a call with nobody watching cannot answer.
func asksForPerson(method string) bool {
	return method == "elicitation/create" || method == "sampling/createMessage"
}

// ConnectBounded dials def for one read. ctx bounds the handshake and tools/list; no message may
// be longer than maxMessage bytes.
func ConnectBounded(ctx context.Context, def mcpreg.ServerDef, maxMessage int) (*Server, error) {
	return connectWith(ctx, def, true, max(maxMessage, 1))
}

// Tools are the names of tools/list, and Tool one entry as the server sent it.
func (s *Server) Tools() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.tools))
	for _, t := range s.tools {
		out = append(out, t.Name)
	}
	return out
}

// Tool is the raw tools/list entry of name.
func (s *Server) Tool(name string) (json.RawMessage, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, t := range s.tools {
		if t.Name == name {
			return t.raw, true
		}
	}
	return nil, false
}

// Answer is a tools/call result: the text content joined, and structuredContent when the server
// gave one.
type Answer struct {
	Text       string
	Structured json.RawMessage
	IsError    bool
}

// ReadTool is CallTool on a bounded connection. A result that asks for more (the 2026-07-28
// input_required form) is ErrConfirmation, not an answer.
func (s *Server) ReadTool(ctx context.Context, name string, args json.RawMessage) (Answer, error) {
	if !s.hasTool(name) {
		return Answer{}, fmt.Errorf("mcpc: %q is not in %s's tools/list", name, s.def.Name)
	}
	m, err := s.c.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, s.stateless)
	if err != nil {
		return Answer{}, err
	}
	if m.Error != nil {
		return Answer{}, fmt.Errorf("mcpc: tools/call refused: %s", m.Error.Message)
	}
	var r struct {
		ResultType string          `json:"resultType"`
		Structured json.RawMessage `json:"structuredContent"`
	}
	if err := json.Unmarshal(m.Result, &r); err != nil {
		return Answer{}, fmt.Errorf("mcpc: cannot decode tools/call result: %w", err)
	}
	if r.ResultType != "" && r.ResultType != "complete" {
		return Answer{}, ErrConfirmation
	}
	text, isErr, err := decodeToolResult(m.Result)
	if err != nil {
		return Answer{}, err
	}
	if string(r.Structured) == "null" {
		r.Structured = nil
	}
	return Answer{Text: text, Structured: r.Structured, IsError: isErr}, nil
}

// readStrict reads the answer to the request id as it arrives, so that a server which asks for
// input and holds the stream open is seen at once.
func (h *httpConn) readStrict(resp *http.Response, id json.RawMessage) (rpcMsg, error) {
	body := &countingReader{r: io.LimitReader(resp.Body, int64(h.max)+1)}
	over := func(err error) error {
		if body.n > h.max {
			return ErrTooLarge
		}
		return err
	}
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	ok := resp.StatusCode >= 200 && resp.StatusCode < 300
	if ok && ct == "text/event-stream" {
		sc := bufio.NewScanner(body)
		sc.Buffer(make([]byte, 0, 64<<10), h.max+1)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			var m rpcMsg
			if json.Unmarshal([]byte(strings.TrimSpace(line[len("data:"):])), &m) != nil {
				continue
			}
			switch {
			case m.Method != "" && isRequest(m) && asksForPerson(m.Method):
				return rpcMsg{}, ErrConfirmation
			case m.Method == "" && id != nil && bytes.Equal(m.ID, id):
				return m, over(nil)
			}
		}
		if id == nil {
			return rpcMsg{}, nil // a notification's acknowledgement
		}
		if err := sc.Err(); err != nil {
			return rpcMsg{}, over(err) // a deadline while the stream was held open is a timeout
		}
		return rpcMsg{}, over(fmt.Errorf("mcpc: SSE response carried no answer"))
	}
	b, err := io.ReadAll(body)
	if err != nil {
		return rpcMsg{}, err
	}
	if body.n > h.max {
		return rpcMsg{}, ErrTooLarge
	}
	if !ok {
		return rpcMsg{}, fmt.Errorf("mcpc: HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusAccepted || len(bytes.TrimSpace(b)) == 0 {
		return rpcMsg{}, nil
	}
	return decodeHTTPPayload(ct, b)
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}
