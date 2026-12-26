//go:build contract

// The v2 session-state readers (v2state.go) and the turn path (serveapi.go sendTurn) against the
// REAL opencode 2 binary on PATH, with a loopback stub OpenAI-compatible provider standing in
// for the model (no credentials, no billing). Skipped on a v1 binary.
//
//	PATH=<dir with opencode 2>:$PATH go test -tags contract -run V2State ./internal/agents/opencode/
//
// opencode-contract.yml runs it in its opencode 2 job.
package opencode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

const stubSummary = "## Objective\n- o\n\n## Requirements\n- (none)\n\n## Decisions\n- (none)\n\n## Work State\n### Completed\n- (none)\n\n### Active\n- (none)\n\n### Blocked\n- (none)\n\n## Next Move\n1. (none)\n\n## Relevant Files\n- (none)\n\n## Important Context\n- (none)"

// stubProvider answers by the last user text: FAIL → 401, RETRY → 500 (retried by opencode),
// SLOW → a stream that takes ~8 s, SPAWNBG → a subagent whose own answer is HOLD (the parent's is not),
// HOLD → a stream that stops half way until the test closes hold,
// TOOL → one shell call first, THINK → reasoning before the answer, SPAWN → one subagent call, a
// compaction request → the template filled in, anything else → "ok". It records every request, so the test can say the stub saw them.
type stubProvider struct {
	hold chan struct{}
	mu   sync.Mutex
	seen int
	// log is one line per request: the last user text (clipped) and whether a tool result followed,
	// so a red run can say which branch of the handler answered each request.
	log []string
}

func (s *stubProvider) handler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.mu.Lock()
	s.seen++
	s.mu.Unlock()
	text, afterTool := "", false
	for _, m := range body.Messages {
		if m.Role == "user" {
			text = fmt.Sprint(m.Content)
		}
		afterTool = m.Role == "tool"
	}
	s.mu.Lock()
	s.log = append(s.log, fmt.Sprintf("user=%.60q afterTool=%v", text, afterTool))
	s.mu.Unlock()
	if strings.Contains(text, "RETRY") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"message":"stub: upstream exploded","type":"server_error"}}`)
		return
	}
	if strings.Contains(text, "FAIL") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"message":"stub: invalid api key","type":"invalid_request_error"}}`)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(delta map[string]any, fin any) {
		b, _ := json.Marshal(map[string]any{"id": "c", "object": "chat.completion.chunk", "created": 0, "model": "m",
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": fin}}})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	usage := func() {
		b, _ := json.Marshal(map[string]any{"id": "c", "object": "chat.completion.chunk", "created": 0, "model": "m",
			"choices": []any{}, "usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120}})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
	}
	switch {
	case strings.Contains(text, "You MUST summarize"):
		send(map[string]any{"role": "assistant", "content": stubSummary}, nil)
		send(map[string]any{}, "stop")
	case strings.Contains(text, "ASK") && !afterTool:
		// The question tool: ASKMULTI makes two questions, the second one multiple-choice.
		qs := []any{map[string]any{"question": "Pick one", "header": "Pick", "options": []any{
			map[string]any{"label": "A", "description": "a"}, map[string]any{"label": "B", "description": "b"}}}}
		if strings.Contains(text, "ASKMULTI") {
			qs = append(qs, map[string]any{"question": "Which toppings?", "header": "Toppings", "multiple": true, "options": []any{
				map[string]any{"label": "Cheese", "description": "c"}, map[string]any{"label": "Ham", "description": "h"}}})
		}
		args, _ := json.Marshal(map[string]any{"questions": qs})
		send(map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0, "id": "call_q", "type": "function",
			"function": map[string]any{"name": "question", "arguments": string(args)}}}}, nil)
		send(map[string]any{}, "tool_calls")
	case strings.Contains(text, "TODO") && !afterTool:
		args, _ := json.Marshal(map[string]any{"todos": []any{
			map[string]any{"content": "write the probe", "status": "completed", "priority": "high"},
			map[string]any{"content": "read the result", "status": "in_progress", "priority": "medium"},
			map[string]any{"content": "report", "status": "pending", "priority": "low"}}})
		send(map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0, "id": "call_t", "type": "function",
			"function": map[string]any{"name": "todowrite", "arguments": string(args)}}}}, nil)
		send(map[string]any{}, "tool_calls")
	case strings.Contains(text, "THINK"):
		send(map[string]any{"role": "assistant", "reasoning_content": "weighing it"}, nil)
		send(map[string]any{"content": "thought done"}, nil)
		send(map[string]any{}, "stop")
	case strings.Contains(text, "SPAWN") && !afterTool:
		child := "child says hi"
		if strings.Contains(text, "SPAWNBG") {
			child = "child says hi HOLD"
		}
		send(map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0, "id": "call_s", "type": "function",
			"function": map[string]any{"name": "subagent", "arguments": `{"agent":"general","description":"do sub","prompt":"` + child + `"}`}}}}, nil)
		send(map[string]any{}, "tool_calls")
	case strings.Contains(text, "TOOL") && !afterTool:
		send(map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0, "id": "call_1", "type": "function",
			"function": map[string]any{"name": "shell", "arguments": `{"command":"echo hi","description":"say hi"}`}}}}, nil)
		send(map[string]any{}, "tool_calls")
	default:
		send(map[string]any{"role": "assistant", "content": "ok "}, nil)
		if strings.Contains(text, "SLOW") {
			for i := 0; i < 8; i++ {
				time.Sleep(time.Second)
				send(map[string]any{"content": "."}, nil)
			}
		}
		if strings.Contains(text, "HOLD") {
			select {
			case <-s.hold:
			case <-r.Context().Done():
			}
		}
		send(map[string]any{"content": "done"}, nil)
		send(map[string]any{}, "stop")
	}
	usage()
}

// startStubbedV2 runs a real opencode 2 serve on a free loopback port in an isolated HOME whose only
// provider is the stub, and returns its address and a warmed-up project directory. It skips the test
// on a v1 binary.
func startStubbedV2(t *testing.T) (stub *stubProvider, addr, dir string) {
	t.Helper()
	return startStubbedV2With(t, nil)
}

// startStubbedV2With is startStubbedV2 with extra top-level keys in the opencode config.
//
// The stub model's context window must stay well above the system prompt plus the tool schemas:
// opencode 2.3.2 compacts before the first request of a turn when that estimate does not fit. The
// stub answers that request with the summary, and the turn's own request then carries only the
// checkpoint, without its TOOL / ASK / TODO marker, so it falls through to "ok done" (measured: at
// 8000 tokens the tool, question and todo contracts all went red).
func startStubbedV2With(t *testing.T, extra map[string]any) (stub *stubProvider, addr, dir string) {
	t.Helper()
	stub = &stubProvider{hold: make(chan struct{})}
	addr, dir = startV2Serve(t, http.HandlerFunc(stub.handler), map[string]any{"m": map[string]any{"name": "m", "tool_call": true,
		"cost": map[string]any{"input": 1, "output": 2}, "limit": map[string]any{"context": 32000, "output": 1000}}}, extra)
	return stub, addr, dir
}

// startV2Serve runs a real opencode 2 serve whose only provider, "stub", is llm with these models.
// It skips the test without an opencode 2 on PATH, unless AF_REQUIRE_OPENCODE2 makes that a failure.
func startV2Serve(t *testing.T, llmHandler http.Handler, models, extra map[string]any) (addr, dir string) {
	t.Helper()
	requireOpencode(t)
	if !strings.HasPrefix(strings.TrimPrefix(opencodeVersion(t), "opencode v"), "2.") {
		skipUnlessV2Required(t, "needs opencode 2")
	}
	llm := httptest.NewServer(llmHandler)
	t.Cleanup(func() { llm.CloseClientConnections(); llm.Close() })

	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgMap := map[string]any{"provider": map[string]any{"stub": map[string]any{
		"npm": "@ai-sdk/openai-compatible", "name": "stub",
		"options": map[string]any{"baseURL": llm.URL + "/v1", "apiKey": "x"},
		"models":  models,
	}}, "permission": map[string]any{"*": "allow"}}
	for k, v := range extra {
		cfgMap[k] = v
	}
	cfg, _ := json.Marshal(cfgMap)
	if err := os.WriteFile(filepath.Join(cfgDir, "opencode.json"), cfg, 0o600); err != nil {
		t.Fatal(err)
	}

	port := freePort(t)
	addr = "http://127.0.0.1:" + port
	t.Setenv(serveAddrEnv, addr)
	t.Setenv("HOME", home)
	password, err := newServePassword()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resetServeAuth("") })
	cmd := exec.Command("opencode", "serve", "--hostname", "127.0.0.1", "--port", port)
	cmd.Env = append(envWithHome(home), "OPENCODE_SERVER_USERNAME="+serveUser, "OPENCODE_SERVER_PASSWORD="+password)
	cmd.Dir = home
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	for deadline := time.Now().Add(60 * time.Second); !healthy(addr); time.Sleep(300 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("serve never became healthy")
		}
	}
	// Warm the instance up: the first request for a directory boots plugins, which outlasts serveClient.
	dir = t.TempDir()
	if res, err := (&http.Client{Timeout: 60 * time.Second, Transport: authTransport{}}).Get(addr + "/api/session?directory=" + dir); err == nil {
		res.Body.Close()
	}
	return addr, dir
}

func TestContractV2StateReadsTurnsThroughTheAPI(t *testing.T) {
	stub, addr, dir := startStubbedV2(t)

	ses, err := serveCreateSession(addr, dir, "contract")
	if err != nil {
		t.Fatal(err)
	}
	m := session.Meta{Name: "v2contract", Dir: dir, Kind: session.KindOpencode, Driver: session.DriverManaged}
	sids.Write(session.UUID(m.Dir, m.Name), ses)
	t.Cleanup(func() { sids.Remove(session.UUID(m.Dir, m.Name)) })
	st := agents.ThreadSettings{Model: "stub/m"}

	turn := func(prompt string) (messageError, bool) {
		t.Helper()
		req, err := newTurnRequest(addr, ses, agents.TurnInput{Prompt: prompt})
		if err != nil {
			t.Fatal(err)
		}
		res, err := sendTurn(addr, ses, req, st)
		if err != nil {
			t.Fatalf("turn %q: %v", prompt, err)
		}
		defer res.Body.Close()
		return decodeTurnError(res.Body)
	}

	if LiveState(m) != "idle" {
		t.Fatalf("fresh session reads %q", LiveState(m))
	}
	// Success with a tool call: two steps, one turn in the mirror, cost on the turn.
	if e, has := turn("hello TOOL"); has {
		t.Fatalf("successful turn reported %+v", e)
	}
	td, _ := readTranscript(m)
	if len(td.Turns) != 2 || td.Turns[1].CostUSD <= 0 || !strings.Contains(td.Turns[1].Text, "done") {
		t.Fatalf("transcript after a tool turn: %+v", td.Turns)
	}
	var tool bool
	for _, p := range td.Turns[1].Parts {
		tool = tool || p.Kind == "tool" && p.Tool == "shell" && p.Output == "hi"
	}
	if !tool {
		t.Fatalf("the tool call is not in the mirror: %+v", td.Turns[1].Parts)
	}
	if LiveState(m) != "idle" {
		t.Fatalf("finished session reads %q", LiveState(m))
	}

	// Provider error: explicit, with the status, and visible in the mirror.
	if e, has := turn("please FAIL"); !has || !e.ok() || e.Data.StatusCode != 401 || e.retryable() {
		t.Fatalf("failed turn reported %+v (%v)", e, has)
	}
	td, _ = readTranscript(m)
	if n, ep := errorParts(td.Turns); n != 1 || ep.Info != "provider.auth (HTTP 401)" {
		t.Fatalf("failed turn in the mirror: %d error parts, %+v", n, ep)
	}

	// Interrupt while running, with input queued behind it.
	done := make(chan messageError, 1)
	go func() { e, _ := turn("go SLOW"); done <- e }()
	var working bool
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline) && !working; time.Sleep(200 * time.Millisecond) {
		working = LiveState(m) == "working"
	}
	if !working {
		t.Fatal("a running turn never read as working")
	}
	res, err := serveClient.Post(addr+"/api/session/"+ses+"/prompt", "application/json", strings.NewReader(`{"text":"queued behind"}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	td, _ = readTranscript(m)
	if len(td.Queued) != 1 || td.Queued[0] != "queued behind" {
		t.Fatalf("queued = %q", td.Queued)
	}
	if err := serveAbort(addr, ses); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-done:
		if !e.isAbort() {
			t.Fatalf("interrupted turn reported %+v", e)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("interrupt did not end the turn")
	}
	td, _ = readTranscript(m)
	if n, _ := errorParts(td.Turns); n != 1 { // still only the earlier provider error
		t.Fatalf("an interrupt rendered as a failure (%d error parts)", n)
	}

	// Compaction: its cost is billed once, the session total is assistant steps + compactions.
	res, err = serveClient.Post(addr+"/api/session/"+ses+"/compact", "application/json", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
		if a, _ := (apiTarget{Addr: addr, Client: serveClient}).active(); !a[ses] {
			// the interrupted turn's queued input may run next; wait until nothing is running
			time.Sleep(time.Second)
			if a, _ := (apiTarget{Addr: addr, Client: serveClient}).active(); !a[ses] {
				break
			}
		}
	}
	var info struct {
		Data struct {
			Cost float64 `json:"cost"`
		} `json:"data"`
	}
	if err := (apiTarget{Addr: addr, Client: serveClient}).get("/api/session/"+ses, &info); err != nil {
		t.Fatal(err)
	}
	var sum float64
	for _, tn := range usageTurns(m) {
		sum += tn.CostUSD
	}
	if sum <= 0 || sum < info.Data.Cost-1e-9 || sum > info.Data.Cost+1e-9 {
		t.Fatalf("usage fold sums to %v, the daemon reports %v for the session", sum, info.Data.Cost)
	}
	stub.mu.Lock()
	seen := stub.seen
	stub.mu.Unlock()
	if seen < 4 {
		t.Fatalf("the stub provider saw %d requests; the turns did not reach it", seen)
	}
	t.Logf("opencode %s: tool turn, provider 401, interrupt with queued input and compaction read through the API; usage %.6f == session %.6f; stub saw %d requests",
		opencodeVersion(t), sum, info.Data.Cost, seen)
}

// What the ledger's reading waits for (v2TurnsBound). An answer is dated when the model was asked
// and is not among the messages until it says something, so it can sort ahead of what a subagent
// said meanwhile. A manual compaction being written is a message with status "running" behind the
// idle one. The conversation is listed as running during both.
func TestContractV2StateShowsWhatIsStillToCome(t *testing.T) {
	stub := &stubProvider{hold: make(chan struct{})}
	step, compaction := make(chan struct{}), make(chan struct{})
	addr, dir := startV2Serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		var hold chan struct{}
		switch {
		case bytes.Contains(body, []byte("You MUST summarize")):
			hold = compaction
		case bytes.Contains(body, []byte("WAIT")):
			hold = step
		}
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		stub.handler(w, r)
	}), map[string]any{"m": map[string]any{"name": "m", "tool_call": true,
		"cost": map[string]any{"input": 1, "output": 2}, "limit": map[string]any{"context": 32000, "output": 1000}}}, nil)
	ses, err := serveCreateSession(addr, dir, "contract")
	if err != nil {
		t.Fatal(err)
	}
	api := apiTarget{Addr: addr, Client: serveClient}
	// until polls for the newest message that is not framing to be one ok accepts, and says
	// whether the conversation is listed as running right after.
	until := func(what string, ok func(v2Msg) bool) (listed bool) {
		t.Helper()
		var last v2Msg
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			msgs, err := api.messages(ses)
			if err != nil || len(msgs) == 0 {
				continue
			}
			if last = msgs[len(msgs)-1]; ok(last) {
				act, err := api.activeNow()
				if err != nil {
					t.Fatal(err)
				}
				return act[ses]
			}
		}
		t.Fatalf("%s: never seen; the newest message is %+v", what, last)
		return false
	}
	idle := func(m v2Msg) bool { return m.Type == "idle" }

	req, err := newTurnRequest(addr, ses, agents.TurnInput{Prompt: "please WAIT"})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		res, err := sendTurn(addr, ses, req, agents.ThreadSettings{Model: "stub/m"})
		if err == nil {
			res.Body.Close()
		}
		done <- err
	}()
	if !until("the prompt", func(m v2Msg) bool { return m.Type == "user" }) {
		t.Error("a conversation whose answer does not show yet is not listed as running")
	}
	const wait = 2 * time.Second // how long the answer keeps the reader waiting
	time.Sleep(wait)
	msgs, err := api.messages(ses)
	if err != nil {
		t.Fatal(err)
	}
	if last := msgs[len(msgs)-1]; last.Type != "user" {
		t.Logf("the step shows before it says anything: %+v", last)
	}
	released := time.Now()
	close(step)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	until("the turn's end", idle)
	if msgs, err = api.messages(ses); err != nil {
		t.Fatal(err)
	}
	answered := false
	for _, m := range msgs {
		if m.Type == "assistant" {
			answered = true
			if at := time.UnixMilli(m.Time.Created); at.After(released.Add(-wait / 2)) {
				t.Errorf("the answer is dated %v, when it began to show (%v), not when the model was asked", at, released)
			}
		}
	}
	if !answered {
		t.Error("no answer after the turn's end")
	}

	res, err := serveClient.Post(addr+"/api/session/"+ses+"/compact", "application/json", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if !until("a running compaction", func(m v2Msg) bool { return m.Type == "compaction" && m.Status == "running" && m.Cost == 0 }) {
		t.Error("a conversation being compacted is not listed as running")
	}
	close(compaction)
	until("the compaction's end", idle)
}

// TestContractV2Todo measures the ToDo list on the opencode 2 on PATH: the stub model calls
// `todowrite`, once on a default config and once with experimental.todo on, and the messages the
// daemon keeps are dumped (OPENCODE_V2_DUMP=<dir>) so the recorded fixtures can be refreshed.
func TestContractV2Todo(t *testing.T) {
	for _, on := range []bool{false, true} {
		name := "default"
		var extra map[string]any
		if on {
			name, extra = "experimental.todo", map[string]any{"experimental": map[string]any{"todo": true}}
		}
		t.Run(name, func(t *testing.T) {
			stub, addr, dir := startStubbedV2With(t, extra)
			ses, err := serveCreateSession(addr, dir, "todo")
			if err != nil {
				t.Fatal(err)
			}
			m := session.Meta{Name: "v2todo", Dir: dir, Kind: session.KindOpencode, Driver: session.DriverManaged}
			sids.Write(session.UUID(m.Dir, m.Name), ses)
			t.Cleanup(func() { sids.Remove(session.UUID(m.Dir, m.Name)) })
			st := agents.ThreadSettings{Model: "stub/m"}
			req, err := newTurnRequest(addr, ses, agents.TurnInput{Prompt: "make a TODO list"})
			if err != nil {
				t.Fatal(err)
			}
			res, err := sendTurn(addr, ses, req, st)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if e, has := decodeTurnError(res.Body); has {
				t.Fatalf("the turn failed: %+v", e)
			}
			stub.mu.Lock()
			seen, reqLog := stub.seen, strings.Join(stub.log, "\n  ")
			stub.mu.Unlock()
			if seen < 2 {
				t.Fatalf("the stub provider saw %d requests; the turn did not reach it", seen)
			}
			var raw json.RawMessage
			if err := (apiTarget{Addr: addr, Client: serveClient}).get("/api/session/"+ses+"/message?limit=50", &raw); err != nil {
				t.Fatal(err)
			}
			if dump := os.Getenv("OPENCODE_V2_DUMP"); dump != "" {
				_ = os.WriteFile(filepath.Join(dump, "todo-"+name+".messages.json"), raw, 0o644)
			}
			td, ok := readTranscript(m)
			if !ok {
				t.Fatal("the transcript could not be read")
			}
			// The tool part itself, as the daemon recorded it.
			var w struct {
				Data []v2Msg `json:"data"`
			}
			if err := json.Unmarshal(raw, &w); err != nil {
				t.Fatal(err)
			}
			var status, errText string
			for _, mm := range w.Data {
				for _, c := range mm.Content {
					if c.Type == "tool" && c.Name == "todowrite" {
						status = c.State.Status
						if c.State.Error != nil {
							errText = c.State.Error.Message
						}
					}
				}
			}
			if !on {
				if status != "error" || !strings.Contains(errText, "todowrite") {
					t.Fatalf("default config: todowrite part status %q error %q; want the tool to be unavailable", status, errText)
				}
				if len(td.Tasks) != 0 {
					t.Fatalf("default config: tasks = %+v", td.Tasks)
				}
				return
			}
			if status != "completed" {
				t.Fatalf("experimental.todo: todowrite part status %q (%s); the flag did not enable the tool\nstub saw %d requests:\n  %s\nmessages: %s", status, errText, seen, reqLog, raw)
			}
			want := [][2]string{{"write the probe", "completed"}, {"read the result", "in_progress"}, {"report", "pending"}}
			if len(td.Tasks) != len(want) {
				t.Fatalf("experimental.todo: tasks = %+v", td.Tasks)
			}
			for i, wt := range want {
				if td.Tasks[i].Subject != wt[0] || td.Tasks[i].Status != wt[1] {
					t.Fatalf("task %d = %+v, want %v", i, td.Tasks[i], wt)
				}
			}
		})
	}
}

// /output keeps its cursor behind a turn marked Open, and the mark rests on two things only the
// real opencode can say: a subagent runs beside its parent, and the active list names it.
func TestContractV2StateMarksARunningSubagentsTurnOpen(t *testing.T) {
	stub, addr, dir := startStubbedV2(t)
	ses, err := serveCreateSession(addr, dir, "subagent")
	if err != nil {
		t.Fatal(err)
	}
	m := session.Meta{Name: "v2opencontract", Dir: dir, Kind: session.KindOpencode, Driver: session.DriverManaged}
	sids.Write(session.UUID(m.Dir, m.Name), ses)
	t.Cleanup(func() { sids.Remove(session.UUID(m.Dir, m.Name)) })
	req, err := newTurnRequest(addr, ses, agents.TurnInput{Prompt: "please SPAWNBG"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := sendTurn(addr, ses, req, agents.ThreadSettings{Model: "stub/m"})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()

	// until reads the transcript until ok accepts the subagent's newest turn.
	until := func(what string, ok func(last transcript.Turn) bool) {
		t.Helper()
		var seen []transcript.Turn
		for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			td, _ := readTranscript(m)
			seen = td.Turns
			for i := len(seen) - 1; i >= 0; i-- {
				if !seen[i].Sidechain {
					continue
				}
				if ok(seen[i]) {
					return
				}
				break
			}
		}
		for _, tn := range seen {
			t.Logf("turn %s sidechain=%v open=%v %q", tn.Role, tn.Sidechain, tn.Open, tn.Text)
		}
		t.Fatalf("%s never seen (live state %q)", what, LiveState(m))
	}
	until("an open turn of a running subagent, with its parent idle", func(last transcript.Turn) bool {
		return last.Open && LiveState(m) == "idle"
	})
	// The same from the store, where nothing lists what runs: the mark rests on the subagent's
	// conversation having no idle message yet, and on the serve being the writer.
	stored := func() transcript.Turn {
		t.Helper()
		prev := v2TargetFor
		v2TargetFor = func(session.Meta) apiTarget { return apiTarget{offline: true} }
		defer func() { v2TargetFor = prev }()
		td, _ := readTranscript(m)
		for i := len(td.Turns) - 1; i >= 0; i-- {
			if td.Turns[i].Sidechain {
				return td.Turns[i]
			}
		}
		t.Fatalf("no subagent turn in the store: %+v", td.Turns)
		return transcript.Turn{}
	}
	if last := stored(); !last.Open {
		t.Fatalf("store reading of a running subagent is not open: %+v", last)
	}
	close(stub.hold)
	until("the finished subagent's answer, no longer open", func(last transcript.Turn) bool {
		// The store's idle message can land a moment after the daemon stops listing the run.
		return !last.Open && last.Role == "assistant" && strings.HasSuffix(last.Text, "done") && !stored().Open
	})
}
