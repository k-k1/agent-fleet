package mcpc

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
)

// fakeHTTPServer is a Streamable HTTP fake, minimal enough to drive both eras and an
// SSE notification stream, mirroring what mcpreg/probe.go's probeHTTP already expects
// from a real one.
type fakeHTTPServer struct {
	mode string // "modern" | "legacy"

	mu      sync.Mutex
	version int
	sseCh   chan string // method names to push down the GET stream
}

func newFakeHTTPServer(t *testing.T, mode string) *httptest.Server {
	t.Helper()
	f := &fakeHTTPServer{mode: mode, version: 1, sseCh: make(chan string, 4)}
	srv := httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(srv.Close)
	return srv
}

func (f *fakeHTTPServer) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		f.serveStream(w, r)
		return
	}
	var req map[string]any
	_ = json.NewDecoder(r.Body).Decode(&req)
	method, _ := req["method"].(string)
	id := req["id"]

	switch method {
	case "server/discover":
		if f.mode == "legacy" {
			f.writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32601, "message": "Method not found"}})
			return
		}
		f.writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
			"supportedVersions": []string{ProtocolVersion},
			"capabilities":      map[string]any{"tools": map[string]any{"listChanged": true}},
			"serverInfo":        map[string]any{"name": "fake-http-" + f.mode, "version": "1"},
		}})
	case "initialize":
		w.Header().Set("Mcp-Session-Id", "sess-1")
		f.writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
			"protocolVersion": ProtocolVersionLegacy,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": true}},
			"serverInfo":      map[string]any{"name": "fake-http-" + f.mode, "version": "1"},
		}})
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	case "tools/list":
		f.mu.Lock()
		v := f.version
		f.mu.Unlock()
		f.writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"tools": fakeTools(v)}})
	case "tools/call":
		if f.mode == "modern" && !mirrorsName(w, r, id, req) {
			return
		}
		f.handleCall(w, id, req)
	default:
		w.WriteHeader(http.StatusAccepted)
	}
}

// mirrorsName refuses a stateless tools/call as a real server does when Mcp-Name is missing or
// does not repeat params.name.
func mirrorsName(w http.ResponseWriter, r *http.Request, id any, req map[string]any) bool {
	params, _ := req["params"].(map[string]any)
	name, _ := params["name"].(string)
	got := r.Header.Get("Mcp-Name")
	valid := got != ""
	if strings.HasPrefix(got, "=?base64?") && strings.HasSuffix(got, "?=") {
		b, err := base64.StdEncoding.DecodeString(got[len("=?base64?") : len(got)-len("?=")])
		got, valid = string(b), err == nil
	}
	if valid && got == name {
		return true
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": -32020, "message": "Header mismatch: secret server text"}})
	return false
}

func (f *fakeHTTPServer) handleCall(w http.ResponseWriter, id any, req map[string]any) {
	params, _ := req["params"].(map[string]any)
	name, _ := params["name"].(string)
	args, _ := params["arguments"].(map[string]any)
	switch name {
	case "echo":
		f.writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
			"content": []map[string]any{{"type": "text", "text": fmt.Sprint(args["msg"])}}, "isError": false,
		}})
	case "boom":
		f.writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
			"content": []map[string]any{{"type": "text", "text": "boom happened"}}, "isError": true,
		}})
	case "bump":
		f.mu.Lock()
		f.version = 2
		f.mu.Unlock()
		f.writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
			"content": []map[string]any{{"type": "text", "text": "bumped"}}, "isError": false,
		}})
		select {
		case f.sseCh <- "notifications/tools/list_changed":
		default:
		}
	default:
		f.writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32602, "message": "unknown tool"}})
	}
}

func (f *fakeHTTPServer) serveStream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		w.WriteHeader(http.StatusNotImplemented)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	fl.Flush()
	for {
		select {
		case method := <-f.sseCh:
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method})
			fmt.Fprintf(w, "data: %s\n\n", b)
			fl.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func (f *fakeHTTPServer) writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func connectFakeHTTP(t *testing.T, mode string) *Server {
	t.Helper()
	srv := newFakeHTTPServer(t, mode)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := Connect(ctx, mcpreg.ServerDef{Name: "fakehttp", Transport: mcpreg.TransportHTTP, URL: srv.URL})
	if err != nil {
		t.Fatalf("Connect(%s): %v", mode, err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestHTTPStatelessEra_ListAndCall(t *testing.T) {
	s := connectFakeHTTP(t, "modern")
	if len(s.ToolDefs()) != 3 {
		t.Fatalf("ToolDefs = %+v, want 3 entries", s.ToolDefs())
	}
	args, _ := json.Marshal(map[string]any{"msg": "http-hi"})
	text, isErr, err := s.CallTool(context.Background(), "echo", args)
	if err != nil || isErr || text != "http-hi" {
		t.Fatalf("CallTool(echo) = (%q, %v, %v)", text, isErr, err)
	}
}

func TestHTTPLegacyEra_ListAndCall(t *testing.T) {
	s := connectFakeHTTP(t, "legacy")
	if len(s.ToolDefs()) != 3 {
		t.Fatalf("ToolDefs = %+v, want 3 entries", s.ToolDefs())
	}
	text, isErr, err := s.CallTool(context.Background(), "boom", nil)
	if err != nil {
		t.Fatalf("CallTool(boom): %v", err)
	}
	if !isErr || text != "boom happened" {
		t.Fatalf("CallTool(boom) = (%q, %v)", text, isErr)
	}
}

func TestHTTPListChanged_ViaSSEStream_RefreshesToolCache(t *testing.T) {
	s := connectFakeHTTP(t, "modern")
	if _, _, err := s.CallTool(context.Background(), "bump", nil); err != nil {
		t.Fatalf("CallTool(bump): %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		for _, d := range s.ToolDefs() {
			if d.Name == PrefixToolName("fakehttp", "extra") {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("SSE notifications/tools/list_changed never refreshed the cache")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestHTTPConnect_NoURL(t *testing.T) {
	_, err := Connect(context.Background(), mcpreg.ServerDef{Name: "x", Transport: mcpreg.TransportHTTP})
	if err == nil {
		t.Fatal("Connect with an empty URL should fail")
	}
}

// A name a header cannot carry goes as the base64 sentinel, and so does one that looks like it.
func TestHeaderValue(t *testing.T) {
	for in, want := range map[string]string{
		"list_labels":  "list_labels",
		"a b":          "a b",
		" padded ":     "=?base64?IHBhZGRlZCA=?=",
		"é":            "=?base64?w6k=?=",
		"a\r\nX: y":    "=?base64?YQ0KWDogeQ==?=",
		"=?base64?x?=": "=?base64?PT9iYXNlNjQ/eD89?=",
	} {
		if got := headerValue(in); got != want {
			t.Errorf("headerValue(%q) = %q, want %q", in, got, want)
		}
	}
}

// Both kinds of connection carry Mcp-Name, whatever the name.
func TestStatelessCallNamesTheTool(t *testing.T) {
	for _, name := range []string{"echo", "検索", "=?base64?x?="} {
		var seen atomic.Value
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			res := map[string]any{}
			switch req["method"] {
			case "tools/list":
				res["tools"] = []any{map[string]any{"name": name}}
			case "tools/call":
				seen.Store(r.Header.Get("Mcp-Name"))
				if !mirrorsName(w, r, req["id"], req) {
					return
				}
				res["content"] = []any{map[string]any{"type": "text", "text": "ok"}}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req["id"], "result": res})
		}))
		defer srv.Close()
		// A configured header of the same name, however it is spelled, does not replace the tool's.
		def := mcpreg.ServerDef{Name: "h", Transport: mcpreg.TransportHTTP, URL: srv.URL,
			Headers: map[string]string{"mcp-NAME": "other"}}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		loose, err := Connect(ctx, def)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		defer loose.Close()
		if text, _, err := loose.CallTool(ctx, name, nil); err != nil || text != "ok" {
			t.Fatalf("CallTool(%q) = %q, %v", name, text, err)
		}
		bounded, err := ConnectBounded(ctx, def, 64<<10)
		if err != nil {
			t.Fatalf("connect bounded: %v", err)
		}
		defer bounded.Close()
		if a, err := bounded.ReadTool(ctx, name, json.RawMessage(`{}`)); err != nil || a.Text != "ok" {
			t.Fatalf("ReadTool(%q) = %+v, %v", name, a, err)
		}
		if seen.Load() != headerValue(name) {
			t.Errorf("Mcp-Name = %q", seen.Load())
		}
	}
}

// A refusal leaves the status and the JSON-RPC code in the log, and none of the server's text.
func TestRefusalIsLoggedByCodeOnly(t *testing.T) {
	url, _ := onCall(t, func(w http.ResponseWriter, id string) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+id+`,"error":{"code":-32020,"message":"secret server text"}}`)
	})
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	if _, err := boundedHTTP(t, url); err == nil {
		t.Fatal("ReadTool: no error")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := Connect(ctx, mcpreg.ServerDef{Name: "h", Transport: mcpreg.TransportHTTP, URL: url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer s.Close()
	_, _, _ = s.CallTool(ctx, "echo", nil)
	want := "mcpc: tools/call refused: HTTP 400, JSON-RPC code -32020"
	if got := logged.String(); strings.Count(got, want) != 2 || strings.Contains(got, "secret") {
		t.Errorf("log = %q", got)
	}
}

// What Manager hands lcpp to log about a refused list has none of the server's text.
func TestRefusedListCarriesNoServerText(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusOK} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			out := map[string]any{"jsonrpc": "2.0", "id": req["id"], "result": map[string]any{}}
			w.Header().Set("Content-Type", "application/json")
			if req["method"] == "tools/list" {
				delete(out, "result")
				out["error"] = map[string]any{"code": -32603, "message": "secret server text"}
				w.WriteHeader(status)
			}
			_ = json.NewEncoder(w).Encode(out)
		}))
		defer srv.Close()
		m := NewManager(context.Background())
		defer m.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		errs := m.Sync(ctx, []mcpreg.ServerDef{{Name: "h", Transport: mcpreg.TransportHTTP, URL: srv.URL}})
		if err := errs["h"]; err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("status %d: Sync = %v", status, err)
		}
	}
}
