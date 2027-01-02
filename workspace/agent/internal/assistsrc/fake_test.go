package assistsrc

// A fake Streamable HTTP MCP server, and a Service over it with a clock, a switch and a registry
// the test moves.

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
)

type fake struct {
	mu    sync.Mutex
	tools []string // raw tools/list entries
	// result is the tools/call result object; elicit asks for input on an open stream instead.
	result string
	elicit bool
	hang   bool
	stream bool // opens an event stream and says nothing
	// onCall runs while a call is held, before it is answered; onList before tools/list is.
	onCall func()
	onList func()
	// redirect is where tools/call is sent on to.
	redirect string
	// announce sends tools/list_changed before the answer of a call.
	announce bool
	// announceList, when it says so, sends tools/list_changed before the answer of a list, which
	// holds the tools as they were.
	announceList func() bool
	calls        []string // the arguments of each tools/call
	hits         int      // requests of any kind

	url string
}

const (
	readTool   = `{"name":"events","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}}`
	plainTool  = `{"name":"search","inputSchema":{"type":"object"}}`
	writeTool  = `{"name":"send","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":false}}`
	eventsText = `{"events":[{"id":"e1","title":"standup"},{"id":"e2","title":"review"}]}`
)

func textResult(text string) string {
	b, _ := json.Marshal(map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}})
	return string(b)
}

func newFake(t *testing.T) *fake {
	f := &fake{tools: []string{readTool, plainTool, writeTool}, result: textResult(eventsText)}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

func (f *fake) set(fn func()) { f.mu.Lock(); defer f.mu.Unlock(); fn() }

func (f *fake) called() []string { f.mu.Lock(); defer f.mu.Unlock(); return slices.Clone(f.calls) }

func (f *fake) requests() int { f.mu.Lock(); defer f.mu.Unlock(); return f.hits }

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"params"`
	}
	_ = json.Unmarshal(body, &req)
	f.mu.Lock()
	f.hits++
	onList, redirect, announce := f.onList, f.redirect, f.announce
	tools, result, elicit, hang, stream, onCall := strings.Join(f.tools, ","), f.result, f.elicit, f.hang, f.stream, f.onCall
	if req.Method == "tools/call" {
		f.calls = append(f.calls, string(req.Params.Arguments))
	}
	f.mu.Unlock()
	answer := func(res string) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, res)
	}
	switch req.Method {
	case "server/discover":
		answer(`{}`)
	case "tools/list":
		if onList != nil {
			onList()
		}
		f.mu.Lock()
		changed := f.announceList != nil && f.announceList()
		f.mu.Unlock()
		if changed {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n\n"+
				"data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"tools\":[%s]}}\n\n", req.ID, tools)
			return
		}
		answer(`{"tools":[` + tools + `]}`)
	case "tools/call":
		// As a real 2026-07-28 server: no call without Mcp-Name repeating params.name.
		if r.Header.Get("Mcp-Name") != req.Params.Name {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32020,"message":"Header mismatch"}}`, req.ID)
			return
		}
		if onCall != nil {
			onCall()
		}
		switch {
		case redirect != "":
			w.Header().Set("Location", redirect)
			w.WriteHeader(http.StatusTemporaryRedirect)
		case elicit:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"id\":99,\"method\":\"elicitation/create\",\"params\":{}}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case stream:
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case hang:
			<-r.Context().Done()
		case announce:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n\n"+
				"data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":%s}\n\n", req.ID, result)
		default:
			answer(result)
		}
	default:
		w.WriteHeader(http.StatusAccepted)
	}
}

type env struct {
	vendor Vendor
	*Service
	fake *fake

	mu      sync.Mutex
	on      bool
	at      time.Time
	signIn  string
	headers map[string]string
	gone    bool
	urlPath string
}

func (e *env) change(fn func()) { e.mu.Lock(); defer e.mu.Unlock(); fn() }

// later moves the clock past the minimum interval between two reads.
func (e *env) later() { e.change(func() { e.at = e.at.Add(2 * minInterval) }) }

func newEnv(t *testing.T) *env {
	e := &env{fake: newFake(t), on: true, vendor: testVendor, at: time.Date(2027, 3, 10, 23, 30, 0, 0, time.UTC)}
	zone := time.FixedZone("JST", 9*3600)
	e.Service = &Service{
		Dir: t.TempDir(),
		Now: func() time.Time { e.mu.Lock(); defer e.mu.Unlock(); return e.at },
		Allowed: func() bool {
			e.mu.Lock()
			defer e.mu.Unlock()
			return e.on
		},
		Servers: func() (map[string]mcpreg.SourceServer, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			if e.gone {
				return map[string]mcpreg.SourceServer{}, nil
			}
			d := mcpreg.ServerDef{ID: "cal", Name: "calendar", Origin: mcpreg.OriginUser, Transport: mcpreg.TransportHTTP,
				URL: e.fake.url + e.urlPath, Headers: e.headers}
			return map[string]mcpreg.SourceServer{"cal": {Def: d, Dial: d, SignIn: e.signIn}}, nil
		},
		Problem: func(s string) string {
			if strings.Contains(s, "SECRET-MARK") {
				return "secret"
			}
			return ""
		},
		Zone:   func() *time.Location { return zone },
		Vendor: func() (Vendor, bool) { e.mu.Lock(); defer e.mu.Unlock(); return e.vendor, true },
	}
	return e
}

// Call is a saved source's call, as the earlier form stored it.
type Call struct {
	ServerID string
	Tool     string
	Args     json.RawMessage
	ReadOnly bool
}

func call(tool, args string) Call {
	return Call{ServerID: "cal", Tool: tool, Args: json.RawMessage(args)}
}

// keep stores c as the earlier form's Save left it: bound to the server, the sign-in and the tool
// definition as they are, with a result when one is given. Nothing is called.
func (e *env) keep(t *testing.T, c Call) Source {
	t.Helper()
	srv, err := e.server(c.ServerID)
	if err != nil {
		t.Fatal(err)
	}
	args, err := fixedArgs(c.Args)
	if err != nil {
		t.Fatal(err)
	}
	_, conn, done, err := e.session(context.Background(), srv)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	def, ok := conn.Tool(c.Tool)
	if !ok {
		t.Fatalf("no tool %s", c.Tool)
	}
	b, err := canonical(def)
	if err != nil {
		t.Fatal(err)
	}
	src := Source{ID: newID(), ServerID: c.ServerID, Server: srv.Def.Name, Tool: c.Tool, Args: args,
		ReadOnly: c.ReadOnly, SavedAt: e.now().UnixNano(), ServerHash: serverHash(srv.Def), SignIn: srv.SignIn, ToolHash: digest(b)}
	return src
}

// saved is a source as it stands after it was saved: its call was made once and its result kept.
func (e *env) saved(t *testing.T, c Call) View {
	t.Helper()
	src := e.keep(t, c)
	srv, err := e.server(c.ServerID)
	if err != nil {
		t.Fatal(err)
	}
	args, err := dated(src.Args, e.now(), e.Zone())
	if err != nil {
		t.Fatal(err)
	}
	a, err := e.read(context.Background(), srv, c.Tool, args,
		func(json.RawMessage) error { return nil }, func(context.Context) error { return nil })
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	keyedBy, recs, truncated := records(identity(c.ServerID, c.Tool, src.Args), a)
	e.store(t, src, &Result{SourceID: src.ID, SavedAt: src.SavedAt, Text: a.Text, Structured: a.Structured,
		KeyedBy: keyedBy, Records: recs, Truncated: truncated, ReadAt: e.now().Unix(), Gen: rand.Text()})
	e.later()
	return view(src, srv.Def)
}

func (e *env) store(t *testing.T, src Source, res *Result) {
	t.Helper()
	e.Service.mu.Lock()
	defer e.Service.mu.Unlock()
	f, err := e.loadLocked()
	if err != nil {
		t.Fatal(err)
	}
	f.Sources = append(f.Sources, src)
	if res != nil {
		if err := writeJSONFile(e.resultPath(src.ID, src.SavedAt), res); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.saveLocked(f); err != nil {
		t.Fatal(err)
	}
}

func (e *env) refresh(t *testing.T) []Outcome {
	t.Helper()
	out, err := e.Refresh(context.Background())
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	return out
}

func (e *env) one(t *testing.T) Outcome {
	t.Helper()
	out := e.refresh(t)
	if len(out) != 1 {
		t.Fatalf("outcomes: %+v", out)
	}
	return out[0]
}

func (e *env) results(t *testing.T) []Result {
	t.Helper()
	r, err := e.Results()
	if err != nil {
		t.Fatalf("results: %v", err)
	}
	return r
}

func storedText(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	entries, _ := os.ReadDir(dir + "/results")
	for _, f := range entries {
		raw, err := os.ReadFile(dir + "/results/" + f.Name())
		if err != nil {
			t.Fatal(err)
		}
		b.Write(raw)
	}
	return b.String()
}

var testVendor = Vendor{Kind: "claude", Route: "anthropic"}

// Switch is Service.Switch as a screen that named the current vendor makes it.
func (e *env) Switch(serverID string, on bool, listed string) error {
	e.mu.Lock()
	v := e.vendor
	e.mu.Unlock()
	return e.Service.Switch(serverID, on, listed, v)
}
