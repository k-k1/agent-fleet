package mcpreg

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A client that sent a JSON-RPC request waits for its response. Whatever the upstream does (refuse
// it, stream and stop, die mid-stream), the relay must end the exchange in one of three ways the
// client acts on at once: a non-2xx status, an aborted connection, or a 2xx body that carries a
// message for the call's id. A clean end of a 200 stream with no such message is the fourth, and it
// is the one a Streamable HTTP client reads as "still waiting" (#5446).

type refusedOutcome struct {
	status   int
	err      error // reading the answer failed: the connection was aborted
	answered bool  // a 2xx body carried a JSON-RPC message with the call's id
	body     string
	ctype    string
}

// callAndJudge sends the call and waits a bounded time for the exchange to end.
func (e *relayEnv) callAndJudge(t *testing.T, hdr map[string]string) refusedOutcome {
	t.Helper()
	type res struct {
		o refusedOutcome
	}
	ch := make(chan res, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, e.base+relayPath(), strings.NewReader(elicitCallBody))
		req.Header.Set(RelayKeyHeader, e.key)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			ch <- res{refusedOutcome{err: err}}
			return
		}
		defer resp.Body.Close()
		b, rerr := io.ReadAll(resp.Body)
		o := refusedOutcome{status: resp.StatusCode, err: rerr, body: string(b), ctype: resp.Header.Get("Content-Type")}
		if resp.StatusCode/100 == 2 && rerr == nil {
			for _, m := range sseOrJSONMessages(string(b)) {
				if fmt.Sprint(m["id"]) == "7" {
					o.answered = true
				}
			}
		}
		ch <- res{o}
	}()
	select {
	case r := <-ch:
		return r.o
	case <-time.After(5 * time.Second):
		t.Fatal("the exchange never ended: the client would wait for ever")
		return refusedOutcome{}
	}
}

// sseOrJSONMessages reads a body that is either one JSON message or an event stream.
func sseOrJSONMessages(body string) []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "data:"); ok {
			line = strings.TrimSpace(v)
		} else if !strings.HasPrefix(line, "{") {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

func TestRelayAnswersARefusedOrTruncatedUpstream(t *testing.T) {
	for _, tc := range []struct {
		name string
		h    func(w http.ResponseWriter, r *http.Request, n int)
	}{
		{"403 with no body", func(w http.ResponseWriter, r *http.Request, n int) {
			w.WriteHeader(http.StatusForbidden)
		}},
		{"403 with a JSON body", func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":{"code":403,"message":"API has not been used in project","status":"PERMISSION_DENIED"}}`)
		}},
		{"403 with a JSON-RPC error", func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+reqID(r)+`,"error":{"code":-32001,"message":"disabled"}}`)
		}},
		{"403 with an event stream", func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\"}\n\n")
		}},
		{"200 event stream that closes at once", func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
		}},
		{"200 event stream that closes after a notification", func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progressToken\":1,\"progress\":1}}\n\n")
		}},
		{"200 event stream cut in the middle of an event", func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":"+reqID(r)+",\"res")
		}},
		{"200 JSON that is empty", func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Content-Type", "application/json")
		}},
		{"202 with no body", func(w http.ResponseWriter, r *http.Request, n int) {
			w.WriteHeader(http.StatusAccepted)
		}},
	} {
		for _, flagged := range []bool{false, true} {
			name := tc.name + map[bool]string{false: " (unflagged)", true: " (flagged)"}[flagged]
			t.Run(name, func(t *testing.T) {
				resetElicitations(t)
				up := newUpstream(t, tc.h)
				e := newRelayEnv(t, up)
				if flagged {
					flagElicitation(t, ElicitationRelay)
				}
				o := e.callAndJudge(t, sseHeaders)
				// What a client waits on: a 202 to a request, or a 200 stream with no message for
				// it. A body that is not JSON, or a 4xx/5xx, fails its parse or its status at once.
				if o.err != nil || o.answered || (o.status/100 != 2 || (o.status != http.StatusAccepted && o.status != http.StatusNoContent && !strings.HasPrefix(o.ctype, "text/event-stream"))) {
					return
				}
				t.Fatalf("the CLI got HTTP %d and %q: a finished answer with no message for its call", o.status, o.body)
			})
		}
	}
}

func TestRelayWatchLeavesAnsweredAndUnwatchedExchangesAlone(t *testing.T) {
	notif := `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	for _, tc := range []struct {
		name, body string
		h          func(w http.ResponseWriter, r *http.Request, n int)
		wantStatus int
		wantBody   string // exact; "" skips the check
	}{
		{"a stream with the response in several chunks and CRLF", elicitCallBody, func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Content-Length", "62")
			_, _ = io.WriteString(w, "event: message\r\ndata: {\"jsonrpc\":\"2.0\",")
			w.(http.Flusher).Flush()
			_, _ = io.WriteString(w, "\"id\":7,\"result\":{}}\r\n\r\n")
		}, 200, "event: message\r\ndata: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{}}\r\n\r\n"},
		{"a stream with an error for the id", elicitCallBody, func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":7,\"error\":{\"code\":-1,\"message\":\"x\"}}\n\n")
		}, 200, "data: {\"jsonrpc\":\"2.0\",\"id\":7,\"error\":{\"code\":-1,\"message\":\"x\"}}\n\n"},
		{"a notification is answered 202 as the server chose", notif, func(w http.ResponseWriter, r *http.Request, n int) {
			w.WriteHeader(http.StatusAccepted)
		}, 202, ""},
		{"a notification's empty stream is not given an error", notif, func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Content-Type", "text/event-stream")
		}, 200, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRelayEnv(t, newUpstream(t, tc.h))
			resp := e.do(http.MethodPost, relayPath(), strings.NewReader(tc.body), sseHeaders)
			b := readAll(t, resp)
			if resp.StatusCode != tc.wantStatus || (tc.wantBody != "" && b != tc.wantBody) || (tc.wantBody == "" && strings.Contains(b, "Agent Fleet")) {
				t.Fatalf("CLI got HTTP %d %q", resp.StatusCode, b)
			}
		})
	}
}

func TestRelayWatchEndsAStreamCutInsideAnEventByAbort(t *testing.T) {
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":7,\"res")
	})
	e := newRelayEnv(t, up)
	o := e.callAndJudge(t, sseHeaders)
	if o.err == nil {
		t.Fatalf("a stream cut inside an event ended cleanly: %q", o.body)
	}
}

func TestRelayWatchGivesAnEndedStreamAJSONRPCError(t *testing.T) {
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, ": keepalive\n\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n")
	})
	e := newRelayEnv(t, up)
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), sseHeaders)
	msgs := sseMessages(t, readAll(t, resp))
	last := msgs[len(msgs)-1]
	errObj, _ := last["error"].(map[string]any)
	if fmt.Sprint(last["id"]) != "7" || errObj == nil || fmt.Sprint(errObj["code"]) != "-32603" || last["jsonrpc"] != "2.0" {
		t.Fatalf("CLI got %v", msgs)
	}
}

func gzipBytes(t *testing.T, s string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	_, _ = zw.Write([]byte(s))
	_ = zw.Close()
	return b.Bytes()
}

// TestRelayWatchPassesRegularStreamsUnchanged pins the exchanges that must come through byte for
// byte, with no error appended (a regression here doubles a response).
func TestRelayWatchPassesRegularStreamsUnchanged(t *testing.T) {
	resp7 := `{"jsonrpc":"2.0","id":7,"result":{"ok":true}}`
	gz := gzipBytes(t, "data: "+resp7+"\n\n")
	for _, tc := range []struct {
		name string
		hdr  map[string]string
		raw  string                                              // what the upstream sends, and what the CLI must get
		h    func(w http.ResponseWriter, r *http.Request, n int) // overrides raw
	}{
		{"progress then the final response", nil, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progressToken\":3,\"progress\":1}}\n\ndata: " + resp7 + "\n\n", nil},
		{"a server request with the same id, then the response", nil, "data: {\"jsonrpc\":\"2.0\",\"id\":7,\"method\":\"sampling/createMessage\"}\n\ndata: " + resp7 + "\n\n", nil},
		{"a response split over several data lines", nil, "data: {\"jsonrpc\":\"2.0\",\ndata: \"id\":7,\ndata: \"result\":{}}\n\n", nil},
		{"a byte-order mark before the first field", nil, "\uFEFFdata: " + resp7 + "\n\n", nil},
		{"id 7.0 is the call's 7", nil, "data: {\"jsonrpc\":\"2.0\",\"id\":7.0,\"result\":{}}\n\n", nil},
		{"a priming event: id and empty data", nil, "id: 41\ndata:\n\n", nil},
		{"a compressed stream", map[string]string{"Accept-Encoding": "gzip"}, string(gz), func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(gz)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.h
			if h == nil {
				h = sseBody(tc.raw)
			}
			e := newRelayEnv(t, newUpstream(t, h))
			hdr := map[string]string{}
			for k, v := range sseHeaders {
				hdr[k] = v
			}
			for k, v := range tc.hdr {
				hdr[k] = v
			}
			resp := e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), hdr)
			got := readAll(t, resp)
			if resp.StatusCode != http.StatusOK || got != tc.raw {
				t.Fatalf("CLI got HTTP %d %q, want the upstream's bytes %q", resp.StatusCode, got, tc.raw)
			}
		})
	}
}

func sseBody(s string) func(http.ResponseWriter, *http.Request, int) {
	return func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, s)
	}
}

func TestRelayWatchDoesNotWatchAListenStream(t *testing.T) {
	up := newUpstream(t, sseBody("data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n\n"))
	e := newRelayEnv(t, up)
	body := `{"jsonrpc":"2.0","id":7,"method":"subscriptions/listen","params":{}}`
	got := readAll(t, e.do(http.MethodPost, relayPath(), strings.NewReader(body), sseHeaders))
	if strings.Contains(got, "Agent Fleet:") {
		t.Fatalf("a notifications-only listen stream was given an error: %q", got)
	}
}

func TestRelayWatchDistinguishesAStringIDFromANumber(t *testing.T) {
	up := newUpstream(t, sseBody("data: {\"jsonrpc\":\"2.0\",\"id\":\"7\",\"result\":{}}\n\n"))
	e := newRelayEnv(t, up)
	got := readAll(t, e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), sseHeaders))
	if !strings.Contains(got, "Agent Fleet:") {
		t.Fatalf("a response for the string \"7\" answered the number 7: %q", got)
	}
}

func TestRespWatchBoundsEmptyDataLines(t *testing.T) {
	w := newRespWatch(json.RawMessage("7"))
	chunk := []byte(strings.Repeat("data:\n", 1<<16))
	for i := 0; i < 64 && !w.answered; i++ {
		w.feed(chunk)
	}
	if !w.answered || w.data.Len() > maxWatchedEvent+1<<16 {
		t.Fatalf("answered=%v, held %d bytes", w.answered, w.data.Len())
	}
}

// TestRelayWatchReadsTheResumptionCursorAsAnSSEParserDoes: a cursor counts only once its event is
// ended, a value with NUL is ignored, and an empty id clears it.
func TestRelayWatchReadsTheResumptionCursorAsAnSSEParserDoes(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		wantErr   bool // an error event is appended
		wantAbort bool
	}{
		{"a cursor ended by a blank line", "id: 41\ndata:\n\n", false, false},
		{"a cursor kept across a later event", "id: 41\ndata:\n\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/x\"}\n\n", false, false},
		{"a cursor with no ending blank line", "id: 41\n", false, true},
		{"a cursor with NUL is ignored", "id: a\x00b\ndata:\n\n", true, false},
		{"an empty id clears the cursor", "id: 41\ndata:\n\nid:\n\n", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRelayEnv(t, newUpstream(t, sseBody(tc.raw)))
			o := e.callAndJudge(t, sseHeaders)
			if aborted := o.err != nil; aborted != tc.wantAbort {
				t.Fatalf("aborted=%v want %v (%q)", aborted, tc.wantAbort, o.body)
			}
			if !tc.wantAbort && strings.Contains(o.body, "Agent Fleet:") != tc.wantErr {
				t.Fatalf("error appended=%v want %v: %q", !tc.wantErr, tc.wantErr, o.body)
			}
		})
	}
}
