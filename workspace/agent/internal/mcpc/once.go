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
	// ErrToolList: tools/list cannot be relied on: two tools share a name, or it changed and the
	// new list was not taken.
	ErrToolList = errors.New("mcpc: the server's tool list cannot be relied on")
	// ErrTooLarge: one message was longer than the connection's bound.
	ErrTooLarge = errors.New("mcpc: the server's answer is too large")
)

const toolsChanged = "notifications/tools/list_changed"

// maxRefusalBody is what is read of a refusal to find its JSON-RPC code.
const maxRefusalBody = 4 << 10

// strictConn is what a strict connection adds to conn.
type strictConn interface {
	setLimit(n int)
	toolsDirty() bool
	toolsListed()
}

// ListChanged reports a tools/list_changed seen since the list was last fetched. A change the
// server does not announce cannot be seen.
func (s *Server) ListChanged() bool {
	c, ok := s.c.(strictConn)
	return ok && s.strict && c.toolsDirty()
}

// Reload fetches tools/list again.
func (s *Server) Reload(ctx context.Context) error { return s.fetchTools(ctx) }

// LimitCall bounds the messages read from here on, for a tools/call after a handshake that may be
// longer.
func (s *Server) LimitCall(n int) {
	if c, ok := s.c.(strictConn); ok && s.strict {
		c.setLimit(max(n, 1))
	}
}

// asksForPerson are the server requests a call with nobody watching cannot answer.
func asksForPerson(method string) bool {
	return method == "elicitation/create" || method == "sampling/createMessage"
}

// validAnswer reports whether a response is one: JSON-RPC 2.0, with a result or an error and not
// both, the result an object. "result":null would otherwise read as an empty success.
func validAnswer(m rpcMsg) bool {
	if m.JSONRPC != "2.0" || (m.Result != nil) == (m.Error != nil) {
		return false
	}
	return m.Result == nil || bytes.HasPrefix(bytes.TrimSpace(m.Result), []byte("{"))
}

var errBadAnswer = errors.New("mcpc: the response is not a JSON-RPC answer")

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
	if s.ListChanged() {
		return Answer{}, ErrToolList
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
// input and holds the stream open is seen at once. id is nil for a notification.
func (h *httpConn) readStrict(resp *http.Response, id json.RawMessage, diagnose bool) (rpcMsg, error) {
	limit := int(h.limit.Load())
	body := &countingReader{r: io.LimitReader(resp.Body, int64(limit)+1)}
	over := func(err error) error {
		if body.n > limit {
			return ErrTooLarge
		}
		return err
	}
	// Redirects are not followed (strictClient), so one lands here as its status.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// The body is read only for a refusal that is logged, and only its code is used: the
		// call fails on the status, at once for the era probe.
		var refusal rpcMsg
		if diagnose {
			b, _ := io.ReadAll(io.LimitReader(body, maxRefusalBody))
			refusal = errorBody(resp.Header.Get("Content-Type"), b)
		}
		return refusal, fmt.Errorf("mcpc: HTTP %d", resp.StatusCode)
	}
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if ct == "text/event-stream" {
		sc := bufio.NewScanner(body)
		sc.Buffer(make([]byte, 0, 64<<10), limit+1)
		var data []string
		// An event's data lines are one message, ended by a blank line or the stream's end.
		event := func() (rpcMsg, bool, error) {
			joined := strings.Join(data, "\n")
			data = data[:0]
			var m rpcMsg
			if joined == "" || json.Unmarshal([]byte(joined), &m) != nil {
				return m, false, nil
			}
			done, err := h.take(m, id)
			return m, done, err
		}
		for sc.Scan() {
			line := strings.TrimRight(sc.Text(), "\r")
			if v, ok := strings.CutPrefix(line, "data:"); ok {
				data = append(data, strings.TrimPrefix(v, " "))
				continue
			}
			if line != "" {
				continue
			}
			if m, done, err := event(); err != nil {
				return rpcMsg{}, err
			} else if done {
				return m, over(nil)
			}
		}
		if err := sc.Err(); err != nil && id != nil {
			return rpcMsg{}, over(err) // a deadline while the stream was held open is a timeout
		}
		if m, done, err := event(); err != nil {
			return rpcMsg{}, err
		} else if done {
			return m, over(nil)
		}
		if id == nil {
			return rpcMsg{}, nil // a notification's acknowledgement
		}
		return rpcMsg{}, over(fmt.Errorf("mcpc: SSE response carried no answer"))
	}
	b, err := io.ReadAll(body)
	if err != nil {
		return rpcMsg{}, err
	}
	if body.n > limit {
		return rpcMsg{}, ErrTooLarge
	}
	if id == nil {
		return rpcMsg{}, nil
	}
	var m rpcMsg
	if err := json.Unmarshal(bytes.TrimSpace(b), &m); err != nil {
		return rpcMsg{}, fmt.Errorf("mcpc: cannot decode response: %w", err)
	}
	done, err := h.take(m, id)
	if err == nil && !done {
		err = fmt.Errorf("mcpc: the response is not an answer to the request")
	}
	return m, err
}

// take sorts one message of a strict connection: whether it is the answer to id.
func (h *httpConn) take(m rpcMsg, id json.RawMessage) (bool, error) {
	switch {
	case m.Method == toolsChanged:
		h.changed.Store(true)
	case m.Method != "":
		if isRequest(m) && asksForPerson(m.Method) {
			return false, ErrConfirmation
		}
	case id != nil && bytes.Equal(m.ID, id):
		// One with neither is passed over; anything else that answers the id ends the wait.
		switch {
		case m.Result == nil && m.Error == nil:
			return false, nil
		case !validAnswer(m):
			return false, errBadAnswer
		}
		return true, nil
	}
	return false, nil
}

func (h *httpConn) setLimit(n int)   { h.limit.Store(int64(n)) }
func (h *httpConn) toolsDirty() bool { return h.changed.Load() }
func (h *httpConn) toolsListed()     { h.changed.Store(false) }

// strictClient follows no redirect: the arguments and a key in a header go to the registered URL
// or nowhere.
func strictClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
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
