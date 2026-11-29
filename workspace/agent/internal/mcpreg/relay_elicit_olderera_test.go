package mcpreg

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// An older-era client (no 2026-07-28 protocolVersion in _meta) cannot be held: the relay passes its
// tool call as bytes, and a server that sees a client declaring elicitation answers with an
// `elicitation/create` request on the call's stream. A client that never answers one waits for its
// own timeout with nothing shown to the member. For a flagged definition the relay ends such a tool
// call at once, with the reason, and never writes the request to the CLI.

// olderEraCallBody is a tools/call from a 2025-era client: no protocolVersion in _meta.
const olderEraCallBody = `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"search_threads","arguments":{"query":"x"}}}`

const (
	serverElicitEvent = "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":0,\"method\":\"elicitation/create\",\"params\":{\"mode\":\"form\",\"message\":\"Allow?\",\"requestedSchema\":{\"type\":\"object\",\"properties\":{}}}}\n\n"
	serverResultEvent = "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"content\":[],\"upstream\":true}}\n\n"
	progressEvent     = "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progress\":1}}\n\n"
)

// chunkBody hands out its pieces one Read at a time, so a test fixes where the reads split.
type chunkBody struct {
	chunks []string
	closed bool
}

func (c *chunkBody) Read(p []byte) (int, error) {
	if len(c.chunks) == 0 {
		return 0, io.EOF
	}
	n := copy(p, c.chunks[0])
	c.chunks[0] = c.chunks[0][n:]
	if c.chunks[0] == "" {
		c.chunks = c.chunks[1:]
	}
	return n, nil
}
func (c *chunkBody) Close() error { c.closed = true; return nil }

// copyGuarded runs the relay's copy of a 200 event stream for a guarded tools/call (id 7).
func copyGuarded(t *testing.T, guard bool, chunks ...string) (string, *chunkBody) {
	t.Helper()
	body := &chunkBody{chunks: chunks}
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: body}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	watch := newRespWatch([]byte("7"))
	watch.guardElicit = guard
	relayCopyResponse(w, r, resp, watch)
	return w.Body.String(), body
}

// onlyRefusal fails unless the CLI got exactly one message for id 7, a standard error result, and
// never the server's request.
func onlyRefusal(t *testing.T, got string) {
	t.Helper()
	if strings.Contains(got, "elicitation/create") || strings.Contains(got, "upstream") {
		t.Fatalf("the server's request or result reached the CLI: %q", got)
	}
	var n int
	for _, m := range sseMessages(t, got) {
		if fmt.Sprint(m["id"]) != "7" {
			continue
		}
		n++
		res, _ := m["result"].(map[string]any)
		content, _ := res["content"].([]any)
		if res == nil || res["isError"] != true || len(content) != 1 || len(res) != 2 || !strings.Contains(got, "confirm") {
			t.Fatalf("not the standard error result: %v", m)
		}
	}
	if n != 1 {
		t.Fatalf("the CLI got %d responses for its call, want 1: %q", n, got)
	}
}

func TestGuardedCopyRefusesAtEventBoundaries(t *testing.T) {
	split := len(serverElicitEvent) / 2
	for name, chunks := range map[string][]string{
		"one read":                         {serverElicitEvent},
		"request split mid-event":          {serverElicitEvent[:split], serverElicitEvent[split:]},
		"request then a partial event":     {serverElicitEvent + "event: message\ndata: {\"jsonr"},
		"request then the upstream result": {serverElicitEvent + serverResultEvent},
		"notification first, one read":     {progressEvent + serverElicitEvent + serverResultEvent},
	} {
		t.Run(name, func(t *testing.T) {
			got, _ := copyGuarded(t, true, chunks...)
			onlyRefusal(t, got)
			if strings.Contains(name, "notification") && !strings.Contains(got, "notifications/progress") {
				t.Fatalf("the notification before the request was not delivered: %q", got)
			}
		})
	}
}

func TestGuardedCopyPassesWhatIsNotAnElicitationRequest(t *testing.T) {
	sampling := "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"sampling/createMessage\"}\n\n"
	noVersion := "event: message\ndata: {\"id\":3,\"method\":\"elicitation/create\"}\n\n"
	noID := "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"elicitation/create\"}\n\n"
	for name, in := range map[string]string{
		"a response only":                  serverResultEvent,
		"another server request":           sampling + serverResultEvent,
		"an elicitation notification":      noID + serverResultEvent,
		"a non-JSON-RPC event":             noVersion + serverResultEvent,
		"CRLF framing":                     strings.ReplaceAll(progressEvent+serverResultEvent, "\n", "\r\n"),
		"the elicitation after the result": serverResultEvent + serverElicitEvent,
	} {
		t.Run(name, func(t *testing.T) {
			got, _ := copyGuarded(t, true, in[:len(in)/3], in[len(in)/3:])
			if got != in {
				t.Fatalf("stream changed:\n got %q\nwant %q", got, in)
			}
		})
	}
	// Unguarded (an unflagged definition, or not a tools/call): byte for byte, request included.
	if got, _ := copyGuarded(t, false, serverElicitEvent+serverResultEvent); got != serverElicitEvent+serverResultEvent {
		t.Fatalf("unguarded stream changed: %q", got)
	}
}

// A stream cut inside an event is ended by abort, as for an unguarded stream, after the held bytes
// were written.
func TestGuardedCopyKeepsAPartialEventOnAnEarlyEnd(t *testing.T) {
	in := progressEvent + "event: message\ndata: {\"json"
	body := &chunkBody{chunks: []string{in}}
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: body}
	w := httptest.NewRecorder()
	watch := newRespWatch([]byte("7"))
	watch.guardElicit = true
	func() {
		defer func() {
			if recover() != http.ErrAbortHandler {
				t.Error("a stream cut inside an event must end by abort")
			}
		}()
		relayCopyResponse(w, httptest.NewRequest(http.MethodPost, "/", nil), resp, watch)
	}()
	if w.Body.String() != in {
		t.Fatalf("got %q", w.Body.String())
	}
}

// stallAfterElicitation streams the server's elicitation request and then waits, as Google's
// server does for a client that never answers, until the relay drops the connection.
func stallAfterElicitation(gone chan<- struct{}) func(http.ResponseWriter, *http.Request, int) {
	return func(w http.ResponseWriter, r *http.Request, n int) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, serverElicitEvent)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			gone <- struct{}{}
		case <-time.After(10 * time.Second):
		}
	}
}

func TestRelayEndsAnOlderEraToolCallThatTheServerWantsConfirmedAtOnce(t *testing.T) {
	resetElicitations(t)
	gone := make(chan struct{}, 1)
	up := newUpstream(t, stallAfterElicitation(gone))
	e := newRelayEnv(t, up)
	flagElicitation(t, ElicitationRelay)

	type out struct {
		body, ctype string
		err         error
	}
	ch := make(chan out, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, e.base+relayPath(), strings.NewReader(olderEraCallBody))
		req.Header.Set(RelayKeyHeader, e.key)
		for k, v := range sseHeaders {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			ch <- out{err: err}
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		ch <- out{string(b), resp.Header.Get("Content-Type"), err}
	}()
	var o out
	select {
	case o = <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal("the call waited on the server's confirmation request for ever: the CLI sees no card and no error")
	}
	if o.err != nil {
		t.Fatalf("read: %v", o.err)
	}
	if !strings.HasPrefix(o.ctype, "text/event-stream") {
		t.Fatalf("content type %q", o.ctype)
	}
	onlyRefusal(t, o.body)
	select {
	case <-gone:
	case <-time.After(3 * time.Second):
		t.Fatal("the upstream connection was not dropped")
	}
	if len(PendingElicitations()) != 0 {
		t.Fatalf("a call that was not held is listed")
	}
}

// An initialize (or any request that is not a tools/call) is never turned into a tool result, and
// an unflagged definition's stream is never read for elicitation.
func TestRelayLeavesOtherRequestsAndUnflaggedStreamsAlone(t *testing.T) {
	initBody := `{"jsonrpc":"2.0","id":7,"method":"initialize","params":{}}`
	for name, tc := range map[string]struct {
		flagged bool
		body    string
	}{
		"flagged, initialize":   {true, initBody},
		"unflagged, tools/call": {false, olderEraCallBody},
		"unflagged, initialize": {false, initBody},
	} {
		t.Run(name, func(t *testing.T) {
			resetElicitations(t)
			up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
				_, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, serverElicitEvent+serverResultEvent)
			})
			e := newRelayEnv(t, up)
			if tc.flagged {
				flagElicitation(t, ElicitationRelay)
			}
			resp := e.do(http.MethodPost, relayPath(), strings.NewReader(tc.body), sseHeaders)
			if got := readAll(t, resp); got != serverElicitEvent+serverResultEvent {
				t.Fatalf("stream changed: %q", got)
			}
		})
	}
}

func TestGuardedCopyBoundsWhatItHolds(t *testing.T) {
	// A run of comment lines never ends an event and carries no data: only the raw bound stops it.
	comments := strings.Repeat(": keepalive\n", maxWatchedEvent/len(": keepalive\n")+10)
	for name, in := range map[string]string{
		"comment lines, then a confirmation":    comments + serverElicitEvent,
		"a long data line, then a confirmation": "data: " + strings.Repeat("x", maxWatchedEvent+10) + "\n\n" + serverElicitEvent,
	} {
		t.Run(name, func(t *testing.T) {
			got, _ := copyGuarded(t, true, in[:len(in)/2], in[len(in)/2:])
			if strings.Contains(got, "elicitation/create") || strings.Contains(got, "xxxx") {
				t.Fatalf("the unchecked stream reached the CLI (%d bytes)", len(got))
			}
			ms := sseMessages(t, got)
			if len(ms) != 1 || fmt.Sprint(ms[0]["id"]) != "7" || !strings.Contains(got, "too large") {
				t.Fatalf("want one error for id 7 saying the answer was too large, got %q", got)
			}
		})
	}
}

func TestRelayAsksAGuardedCallForPlainBytesAndRefusesACompressedStream(t *testing.T) {
	resetElicitations(t)
	var enc string
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		_, _ = io.ReadAll(r.Body)
		enc = r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(gzipBytes(t, serverElicitEvent))
	})
	e := newRelayEnv(t, up)
	flagElicitation(t, ElicitationRelay)
	h := map[string]string{"Accept": "application/json, text/event-stream", "Content-Type": "application/json", "Accept-Encoding": "gzip"}
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(olderEraCallBody), h)
	body := readAll(t, resp)
	if enc != "identity" {
		t.Fatalf("upstream was sent Accept-Encoding %q", enc)
	}
	if resp.StatusCode != http.StatusBadGateway || strings.Contains(body, "elicitation/create") {
		t.Fatalf("HTTP %d %q: a compressed stream must end with an error before any header", resp.StatusCode, body)
	}
}
