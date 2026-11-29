package mcpreg

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// An older-era client (no 2026-07-28 protocolVersion in _meta) cannot be held: the relay passes its
// tool call as bytes, and a server that sees a client declaring elicitation answers with an
// `elicitation/create` request on the call's stream. A client that never answers one (agy, kiro,
// muse: measured in #5282, #5486) then waits for its own timeout with nothing shown to the member.
// For a flagged definition the relay ends such a call at once, with the reason.

// olderEraCallBody is a tools/call from a 2025-era client: no protocolVersion in _meta.
const olderEraCallBody = `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"search_threads","arguments":{"query":"x"}}}`

const serverElicitEvent = "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":0,\"method\":\"elicitation/create\",\"params\":{\"mode\":\"form\",\"message\":\"Allow?\",\"requestedSchema\":{\"type\":\"object\",\"properties\":{}}}}\n\n"

// stallAfterElicitation streams the server's elicitation request and then waits, as Google's
// server does for a client that never answers, until the relay drops the connection.
func stallAfterElicitation(w http.ResponseWriter, r *http.Request, n int) {
	_, _ = io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, serverElicitEvent)
	w.(http.Flusher).Flush()
	select {
	case <-r.Context().Done():
	case <-time.After(10 * time.Second):
	}
}

func TestRelayEndsAnOlderEraCallThatTheServerWantsConfirmedAtOnce(t *testing.T) {
	resetElicitations(t)
	up := newUpstream(t, stallAfterElicitation)
	e := newRelayEnv(t, up)
	flagElicitation(t, ElicitationRelay)

	type out struct {
		body string
		err  error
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
		ch <- out{string(b), err}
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
	msgs := sseMessages(t, o.body)
	last := msgs[len(msgs)-1]
	res, _ := last["result"].(map[string]any)
	if fmt.Sprint(last["id"]) != "7" || res == nil || res["isError"] != true || !strings.Contains(o.body, "confirmation") {
		t.Fatalf("the CLI got %v, want an error result for its call that names the confirmation", msgs)
	}
	if len(PendingElicitations()) != 0 {
		t.Fatalf("a call that was not held is listed")
	}
}

func TestRelayLeavesAnUnflaggedOlderEraStreamAlone(t *testing.T) {
	resetElicitations(t)
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, serverElicitEvent)
		_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"ok\":true}}\n\n")
	})
	e := newRelayEnv(t, up)
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(olderEraCallBody), sseHeaders)
	body := readAll(t, resp)
	if !strings.Contains(body, "elicitation/create") || strings.Contains(body, "isError") || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("an unflagged server's stream must pass unchanged, got %q", body)
	}
}
