package mcpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgentDoReturnsHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"code":"unauthorized","message":"bad token"}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_ADDR", u.Host)

	_, err = agentGET("/sessions")
	var httpErr *agentHTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("agentGET error = %#v, want agentHTTPError(401)", err)
	}
}

func TestMCPSendToSessionResumesStoppedSessionAndConfirmsSend(t *testing.T) {
	var paths []string
	startQuery := "unset"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		if strings.HasSuffix(r.URL.Path, "/start") {
			startQuery = r.URL.RawQuery
		}
		if strings.HasSuffix(r.URL.Path, "/status") {
			alive := len(paths) > 1
			_, _ = fmt.Fprintf(w, `{"alive":%t,"ready":%t}`, alive, alive)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/input") {
			_, _ = w.Write([]byte(`{"sent":"slot01"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_ADDR", u.Host)

	withWriteEnabled(t, true)
	args, _ := json.Marshal(map[string]any{"name": "slot01", "prompt": "続けて"})
	params, _ := json.Marshal(map[string]any{"name": "send_to_session", "arguments": json.RawMessage(args)})
	resp := mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params})
	if got, want := strings.Join(paths, ","), "GET /sessions/slot01/status,POST /sessions/slot01/start,GET /sessions/slot01/status,POST /sessions/slot01/input"; got != want {
		t.Fatalf("Agent calls = %q, want %q", got, want)
	}
	// A message to a stopped session is deliberate (#4249): its start says nothing about its origin.
	// It does say a tool asks, so the member's session limit applies.
	if startQuery != "by_tool=1" {
		t.Fatalf("start carried %q, want by_tool=1 only", startQuery)
	}
	if !strings.Contains(string(resp), `\"sent\":true`) || !strings.Contains(string(resp), `\"resumed\":true`) {
		t.Fatalf("MCP response = %s, want sent/resumed confirmation", resp)
	}
}

// The session is alive when the status is read and auto-run retires it before the input lands:
// the input answers session_retired, and the sender's own message resumes it like not_running.
func TestMCPSendToSessionResumesAfterRetiredAnswer(t *testing.T) {
	var paths []string
	var startQuery string
	inputs := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		if strings.HasSuffix(r.URL.Path, "/start") {
			startQuery = r.URL.RawQuery
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/status"):
			_, _ = w.Write([]byte(`{"alive":true,"ready":true}`))
		case strings.HasSuffix(r.URL.Path, "/input"):
			if inputs++; inputs == 1 {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":{"code":"session_retired","message":"retired"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"sent":"slot01"}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	out, resumed, err := AgentSendToSession("slot01", []byte(`{"prompt":"x"}`))
	if err != nil || !resumed || !strings.Contains(out, "sent") {
		t.Fatalf("out=%q resumed=%v err=%v, want a resumed send", out, resumed, err)
	}
	if got := strings.Join(paths, ","); !strings.Contains(got, "POST /sessions/slot01/start") {
		t.Fatalf("calls = %s, want a start between the two inputs", got)
	}
	// A message to a stopped session starts it for a tool, so the member's session limit applies.
	if startQuery != "by_tool=1" {
		t.Fatalf("start query = %q, want by_tool=1", startQuery)
	}
}

func TestMCPSendToSessionDoesNotMaskConflictAsSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"question_pending"}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	withWriteEnabled(t, true)
	args, _ := json.Marshal(map[string]any{"name": "slot01", "prompt": "続けて"})
	params, _ := json.Marshal(map[string]any{"name": "send_to_session", "arguments": json.RawMessage(args)})
	resp := mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params})
	var parsed struct {
		Result struct {
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp, &parsed); err != nil || !parsed.Result.IsError {
		t.Fatalf("MCP response = %s, err=%v, want isError", resp, err)
	}
}

// The shared GET relay (list_repos, list_my_sessions, get_session_status, ...) answers with a
// complete result.
func TestMCPReadRelayResultIsComplete(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	params, _ := json.Marshal(map[string]any{"name": "list_repos", "arguments": json.RawMessage(`{}`)})
	requireResultComplete(t, mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}))
	if got != "/repos" {
		t.Fatalf("agent path = %q, want /repos", got)
	}
}

func TestMCPGetSessionOutputRequestsTailClip(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.String()
		_, _ = w.Write([]byte(`{"output":"ok","cursor":3,"clipped":true}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	// tail is always attached to defend the operator's context, with no way to override
	// it. since coexists with it.
	args, _ := json.Marshal(map[string]any{"name": "slot01", "since": 7})
	params, _ := json.Marshal(map[string]any{"name": "get_session_output", "arguments": json.RawMessage(args)})
	resp := mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params})
	if want := "/sessions/slot01/output?tail=32768&since=7"; got != want {
		t.Fatalf("agent path = %q, want %q", got, want)
	}
	if !strings.Contains(string(resp), "clipped") {
		t.Fatalf("MCP response should pass the body through: %s", resp)
	}
	requireResultComplete(t, resp)

	// tail is attached even without since (no conversation id means no cursor memory).
	args, _ = json.Marshal(map[string]any{"name": "slot01"})
	params, _ = json.Marshal(map[string]any{"name": "get_session_output", "arguments": json.RawMessage(args)})
	_ = mcpStdioCall(mcpReq{ID: json.RawMessage(`2`), Params: params})
	if want := "/sessions/slot01/output?tail=32768"; got != want {
		t.Fatalf("agent path = %q, want %q", got, want)
	}
}

// TestMCPGetSessionOutputCursorMemory pins how since defaults: the previous cursor is
// remembered per conversation and, when since is omitted, reading continues from there.
// An explicit since (including 0) wins over the memory. When a continued read finds no
// new output, the body says what that means.
func TestMCPGetSessionOutputCursorMemory(t *testing.T) {
	withTempHome(t)
	var got string
	next := `{"output":"最初の出力","cursor":5,"clipped":false}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.String()
		_, _ = w.Write([]byte(next))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)
	oldConv := convID()
	setConvID("conv-cursor-test")
	t.Cleanup(func() { setConvID(oldConv) })

	call := func(id string, args map[string]any) string {
		t.Helper()
		raw, _ := json.Marshal(args)
		params, _ := json.Marshal(map[string]any{"name": "get_session_output", "arguments": json.RawMessage(raw)})
		return string(mcpStdioCall(mcpReq{ID: json.RawMessage(id), Params: params}))
	}

	// First call: nothing remembered, so no since. The returned cursor=5 is remembered.
	call(`1`, map[string]any{"name": "slot01"})
	if want := "/sessions/slot01/output?tail=32768"; got != want {
		t.Fatalf("first call path = %q, want %q", got, want)
	}

	// Second call: since omitted, so it continues from the remembered 5. No new output is
	// replaced by an explanation.
	next = `{"output":"","cursor":5,"clipped":false}`
	resp := call(`2`, map[string]any{"name": "slot01"})
	if want := "/sessions/slot01/output?tail=32768&since=5"; got != want {
		t.Fatalf("second call path = %q, want %q", got, want)
	}
	if !strings.Contains(resp, "新しい出力はありません") || !strings.Contains(resp, "since=0") {
		t.Fatalf("empty-diff response should explain itself: %s", resp)
	}

	// Third call: an explicit since=0 wins over the memory and re-reads from the start.
	next = `{"output":"全文","cursor":6,"clipped":false}`
	resp = call(`3`, map[string]any{"name": "slot01", "since": 0})
	if want := "/sessions/slot01/output?tail=32768&since=0"; got != want {
		t.Fatalf("explicit since path = %q, want %q", got, want)
	}
	if strings.Contains(resp, "新しい出力はありません") {
		t.Fatalf("explicit since must not be rewritten: %s", resp)
	}

	// Fourth call: the third call's cursor=6 is the new default. A different session name
	// is tracked independently.
	next = `{"output":"x","cursor":9,"clipped":false}`
	call(`4`, map[string]any{"name": "slot01"})
	if want := "/sessions/slot01/output?tail=32768&since=6"; got != want {
		t.Fatalf("fourth call path = %q, want %q", got, want)
	}
	call(`5`, map[string]any{"name": "slot02"})
	if want := "/sessions/slot02/output?tail=32768"; got != want {
		t.Fatalf("other session path = %q, want %q", got, want)
	}
}

func TestMCPCreateSessionForwardsWorktreeOptions(t *testing.T) {
	got := make(chan map[string]any, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/sessions" {
			t.Errorf("request = %s %s, want POST /sessions", r.Method, r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		got <- body
		_, _ = w.Write([]byte(`{"name":"created"}`))
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_ADDR", u.Host)

	withWriteEnabled(t, true)
	args, _ := json.Marshal(map[string]any{
		"dir": "/repos/app", "kind": "codex", "initial_prompt": "start",
		"worktree": true, "branch": "main", "new_branch": "feat/mcp-wt",
	})
	params, _ := json.Marshal(map[string]any{"name": "create_session", "arguments": json.RawMessage(args)})
	resp := mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params})
	if string(resp) == "" {
		t.Fatal("empty MCP response")
	}

	body := awaitHit(t, got, "create_session")
	if body["worktree"] != true || body["branch"] != "main" || body["new_branch"] != "feat/mcp-wt" {
		t.Fatalf("forwarded body = %#v", body)
	}
	if body["driver"] != "managed" {
		t.Fatalf("driver = %#v, want managed", body["driver"])
	}
}

// TestMCPGetAgentUsageMergesEndpoints: get_agent_usage is a READ tool (no --write)
// that merges the two WsBar usage endpoints into {claude:{...}, codex:{...}} so an
// assistant answers quota/reset questions in one call. opencode is absent by design
// (no usage source).
func TestMCPGetAgentUsageMergesEndpoints(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/claude/usage":
			_, _ = w.Write([]byte(`{"ok":true,"authed":true,"fiveHour":{"pct":42,"resetsAt":"2026-07-20T12:00:00Z"}}`))
		case "/codex/usage":
			_, _ = w.Write([]byte(`{"ok":false,"authed":false}`))
		case "/connections/agy/usage":
			_, _ = w.Write([]byte(`{"ok":true,"authed":true,"account":"a@b.com","groups":[{"label":"GEMINI MODELS","remainingPct":98.8}]}`))
		case "/muse/usage":
			// Signed in with nothing observed yet — the state a workspace is in until a muse
			// turn completes. It is a distinct answer from "not signed in", and the assistant
			// must be able to tell them apart (ADR 0095 decision 10).
			_, _ = w.Write([]byte(`{"ok":false,"authed":true}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_ADDR", u.Host)

	withWriteEnabled(t, false) // read-only server must serve it

	params, _ := json.Marshal(map[string]any{"name": "get_agent_usage", "arguments": map[string]any{}})
	resp := mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params})
	var parsed struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp, &parsed); err != nil || parsed.Result.IsError || len(parsed.Result.Content) == 0 {
		t.Fatalf("resp = %s err = %v", resp, err)
	}
	var merged struct {
		Claude struct {
			FiveHour *struct {
				Pct      float64 `json:"pct"`
				ResetsAt string  `json:"resetsAt"`
			} `json:"fiveHour"`
		} `json:"claude"`
		Codex struct {
			Authed bool `json:"authed"`
			OK     bool `json:"ok"`
		} `json:"codex"`
		Agy struct {
			Authed  bool   `json:"authed"`
			Account string `json:"account"`
			Groups  []struct {
				Label        string  `json:"label"`
				RemainingPct float64 `json:"remainingPct"`
			} `json:"groups"`
		} `json:"agy"`
		Muse struct {
			Authed bool `json:"authed"`
			OK     bool `json:"ok"`
		} `json:"muse"`
	}
	if err := json.Unmarshal([]byte(parsed.Result.Content[0].Text), &merged); err != nil {
		t.Fatalf("merged payload not JSON: %v: %s", err, parsed.Result.Content[0].Text)
	}
	if merged.Claude.FiveHour == nil || merged.Claude.FiveHour.Pct != 42 || merged.Claude.FiveHour.ResetsAt != "2026-07-20T12:00:00Z" {
		t.Fatalf("claude window = %+v", merged.Claude.FiveHour)
	}
	if merged.Codex.Authed || merged.Codex.OK {
		t.Fatalf("codex = %+v, want authed=false ok=false", merged.Codex)
	}
	// agy rides under its own key with its distinct {account, groups} shape.
	if !merged.Agy.Authed || merged.Agy.Account != "a@b.com" || len(merged.Agy.Groups) != 1 ||
		merged.Agy.Groups[0].Label != "GEMINI MODELS" {
		t.Fatalf("agy = %+v, want authed=true account=a@b.com one GEMINI MODELS group", merged.Agy)
	}
	// muse: signed in, no reading. Both flags matter — ok=false alone reads as "not signed
	// in" and would send the assistant to tell the member to log in.
	if !merged.Muse.Authed || merged.Muse.OK {
		t.Fatalf("muse = %+v, want authed=true ok=false", merged.Muse)
	}
}

// usageCall runs get_agent_usage against a fake Agent and returns the tool's verdict and text.
func usageCall(t *testing.T, h http.HandlerFunc) (bool, string) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_ADDR", u.Host)
	withWriteEnabled(t, false)

	params, _ := json.Marshal(map[string]any{"name": "get_agent_usage", "arguments": map[string]any{}})
	resp := mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params})
	var parsed struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp, &parsed); err != nil || len(parsed.Result.Content) == 0 {
		t.Fatalf("resp = %s err = %v", resp, err)
	}
	return parsed.Result.IsError, parsed.Result.Content[0].Text
}

// One CLI's usage read failing costs that entry only: the others still answer, and the failed
// one says it is unreadable without claiming to be signed out.
func TestMCPGetAgentUsageKeepsTheReadableOnes(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"error status": func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "scrape timed out", http.StatusInternalServerError)
		},
		// A connection dropped mid-body reaches agentGET as a success with half an answer.
		"cut answer": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"ok":true,"groups":[`))
		},
		"dropped connection": func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		},
	}
	for name, broken := range cases {
		t.Run(name, func(t *testing.T) {
			isError, text := usageCall(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/connections/agy/usage" {
					broken(w, r)
					return
				}
				_, _ = w.Write([]byte(`{"ok":true,"authed":true}`))
			})
			if isError {
				t.Fatalf("tool error: %s", text)
			}
			var got map[string]map[string]any
			if err := json.Unmarshal([]byte(text), &got); err != nil {
				t.Fatalf("%v: %s", err, text)
			}
			for _, kind := range []string{"claude", "codex", "muse"} {
				if got[kind]["ok"] != true {
					t.Errorf("%s = %v, want its own reading", kind, got[kind])
				}
			}
			agy := got["agy"]
			if msg, _ := agy["error"].(string); agy["ok"] != false || msg == "" {
				t.Errorf("agy = %v, want ok=false with an error", agy)
			}
			if _, ok := agy["authed"]; ok {
				t.Errorf("agy = %v, a failed read must not speak about sign-in", agy)
			}
		})
	}
}

// With nothing readable there is no usage to report: the Agent is unreachable.
func TestMCPGetAgentUsageFailsWhenNothingReads(t *testing.T) {
	isError, text := usageCall(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	})
	if !isError {
		t.Fatalf("want a tool error, got %s", text)
	}
}

// The reads run side by side, so hung ones cost one client timeout and not one each. Every
// request here is held until all of them have arrived.
func TestMCPGetAgentUsageReadsSideBySide(t *testing.T) {
	var arrived atomic.Int32
	all := make(chan struct{})
	isError, text := usageCall(t, func(w http.ResponseWriter, _ *http.Request) {
		if int(arrived.Add(1)) == len(agentUsageSources) {
			close(all)
		}
		select {
		case <-all:
			_, _ = w.Write([]byte(`{"ok":true}`))
		case <-time.After(2 * time.Second):
			http.Error(w, "the other reads never started", http.StatusInternalServerError)
		}
	})
	if isError || strings.Contains(text, `"error"`) {
		t.Fatalf("reads were not concurrent: %s", text)
	}
}

func TestMCPCleanupDescriptionNamesWorktreeTool(t *testing.T) {
	for _, tool := range operatorTools(false) {
		if tool["name"] != "list_cleanup_candidates" {
			continue
		}
		description, _ := tool["description"].(string)
		if !strings.Contains(description, "archive_session / delete_worktree") {
			t.Error("cleanup instructions must refer to the registered delete_worktree tool")
		}
		return
	}
	t.Fatal("list_cleanup_candidates is missing")
}

// TestMCPCleanupToolsRelay covers the cleanup tools: list_cleanup_candidates is a
// READ tool → GET /sessions/cleanup; archive_session (write) → POST .../archive;
// delete_worktree (write) → DELETE /repos/{name} with no flags, and NEVER force.
func TestMCPCleanupToolsRelay(t *testing.T) {
	type hit struct{ method, path, query string }
	got := make(chan hit, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- hit{r.Method, r.URL.Path, r.URL.RawQuery}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_ADDR", u.Host)

	call := func(tool, name string) []byte {
		args := map[string]any{}
		if name != "" {
			args["name"] = name
		}
		ab, _ := json.Marshal(args)
		params, _ := json.Marshal(map[string]any{"name": tool, "arguments": json.RawMessage(ab)})
		return mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params})
	}

	// list_cleanup_candidates works WITHOUT --write (read tool).
	withWriteEnabled(t, false)
	call("list_cleanup_candidates", "")
	if h := awaitHit(t, got, "list_cleanup_candidates"); h.method != "GET" || h.path != "/sessions/cleanup" {
		t.Fatalf("list_cleanup_candidates hit %s %s", h.method, h.path)
	}
	// The write tools are refused read-only and never reach the Agent.
	for _, tool := range []string{"archive_session", "delete_worktree"} {
		resp := call(tool, "x")
		var p struct {
			Result struct {
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		if json.Unmarshal(resp, &p) != nil || !p.Result.IsError {
			t.Fatalf("%s read-only: want isError, got %s", tool, resp)
		}
	}
	select {
	case h := <-got:
		t.Fatalf("write tool reached Agent read-only: %s %s", h.method, h.path)
	default:
	}

	withWriteEnabled(t, true)

	call("archive_session", "slot01")
	if h := awaitHit(t, got, "archive_session"); h.method != "POST" || h.path != "/sessions/slot01/archive" || h.query != "unless_coordinator=1" {
		t.Fatalf("archive_session hit %s %s", h.method, h.path)
	}
	call("delete_worktree", "app@wip-x")
	h := awaitHit(t, got, "delete_worktree")
	if h.method != "DELETE" || h.path != "/repos/app@wip-x" {
		t.Fatalf("delete_worktree hit %s %s", h.method, h.path)
	}
	if h.query != "" {
		t.Fatalf("delete_worktree query = %q, want none (the Agent shelves the sessions itself, ADR 0101; and NO force)", h.query)
	}
	if strings.Contains(h.query, "force") {
		t.Fatalf("delete_worktree must never send force: %q", h.query)
	}

	// delete_session → DELETE /sessions/{name}: the trash (ADR 0101). Never stop=1 — the
	// operator deletes stopped sessions only; stopping is its own confirmed step.
	call("delete_session", "slot9")
	if h = awaitHit(t, got, "delete_session"); h.method != "DELETE" || h.path != "/sessions/slot9" || h.query != "" {
		t.Fatalf("delete_session hit %s %s?%s", h.method, h.path, h.query)
	}
	// delete_branch → DELETE /repos/{repo}/branch?branch=<name> (slash-safe query).
	dbArgs, _ := json.Marshal(map[string]any{"repo": "app", "branch": "temp/wip-x"})
	dbParams, _ := json.Marshal(map[string]any{"name": "delete_branch", "arguments": json.RawMessage(dbArgs)})
	mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: dbParams})
	if h = awaitHit(t, got, "delete_branch"); h.method != "DELETE" || h.path != "/repos/app/branch" || h.query != "branch=temp%2Fwip-x" {
		t.Fatalf("delete_branch hit %s %s?%s", h.method, h.path, h.query)
	}
	// restore / purge cleanup archives.
	idArgs, _ := json.Marshal(map[string]any{"id": "20260720-090000-slot9"})
	restoreParams, _ := json.Marshal(map[string]any{"name": "restore_cleanup_archive", "arguments": json.RawMessage(idArgs)})
	mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: restoreParams})
	if h = awaitHit(t, got, "restore_cleanup_archive"); h.method != "POST" || h.path != "/cleanup/archives/20260720-090000-slot9/restore" {
		t.Fatalf("restore hit %s %s", h.method, h.path)
	}
	purgeParams, _ := json.Marshal(map[string]any{"name": "purge_cleanup_archive", "arguments": json.RawMessage(idArgs)})
	mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: purgeParams})
	if h = awaitHit(t, got, "purge_cleanup_archive"); h.method != "DELETE" || h.path != "/cleanup/archives/20260720-090000-slot9" {
		t.Fatalf("purge hit %s %s", h.method, h.path)
	}
}

// TestMCPStopResumeSessionRelay covers the operator's session-lifecycle tools:
// stop_session must relay to /halt (resumable — NOT the destructive /stop) carrying
// disarm_report (the stop cancels the outstanding instruction, docs/log/30), and
// resume_session must relay to /start.
func TestMCPStopResumeSessionRelay(t *testing.T) {
	type hit struct {
		path, query string
		body        map[string]any
	}
	got := make(chan hit, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got <- hit{path: r.Method + " " + r.URL.Path, query: r.URL.RawQuery, body: body}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_ADDR", u.Host)

	withWriteEnabled(t, true)

	call := func(tool, name string) []byte {
		args, _ := json.Marshal(map[string]any{"name": name})
		params, _ := json.Marshal(map[string]any{"name": tool, "arguments": json.RawMessage(args)})
		return mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params})
	}

	if resp := call("stop_session", "slot01"); string(resp) == "" {
		t.Fatal("empty stop_session response")
	}
	h := awaitHit(t, got, "stop_session")
	if h.path != "POST /sessions/slot01/halt" {
		t.Fatalf("stop_session hit %q, want POST /sessions/slot01/halt", h.path)
	}
	if h.body["disarm_report"] != true {
		t.Fatalf("stop_session body = %#v, want disarm_report=true", h.body)
	}

	if resp := call("resume_session", "slot01"); string(resp) == "" {
		t.Fatal("empty resume_session response")
	}
	if h = awaitHit(t, got, "resume_session"); h.path != "POST /sessions/slot01/start" {
		t.Fatalf("resume_session hit %q, want POST /sessions/slot01/start", h.path)
	} else if h.query != "by_tool=1" {
		// A session's own resume is deliberate (#4249): it must not say the start is automatic.
		// It does say a tool asks, so the member's session limit applies.
		t.Fatalf("resume_session start carried %q, want by_tool=1 only", h.query)
	}

	// Without --write the tools are refused in-band and the Agent is never called.
	withWriteEnabled(t, false)
	for _, tool := range []string{"stop_session", "resume_session"} {
		resp := call(tool, "slot01")
		var parsed struct {
			Result struct {
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		if err := json.Unmarshal(resp, &parsed); err != nil || !parsed.Result.IsError {
			t.Fatalf("%s without --write: resp=%s err=%v, want isError", tool, resp, err)
		}
	}
	select {
	case h = <-got:
		t.Fatalf("read-only call reached the Agent: %q", h.path)
	default:
	}
}

// mcpMemoryStub replaces the Agent REST endpoint and records the paths that were called.
func mcpMemoryStub(t *testing.T, body func(path string) string) *[]string {
	t.Helper()
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		_, _ = w.Write([]byte(body(r.URL.Path)))
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_ADDR", u.Host)
	return &paths
}

func mcpCall(t *testing.T, name string, args map[string]any) string {
	t.Helper()
	ab, _ := json.Marshal(args)
	params, _ := json.Marshal(map[string]any{"name": name, "arguments": json.RawMessage(ab)})
	return string(mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}))
}

func mcpIsError(t *testing.T, resp string) bool {
	t.Helper()
	var parsed struct {
		Result struct {
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(resp), &parsed); err != nil {
		t.Fatalf("decode %s: %v", resp, err)
	}
	return parsed.Result.IsError
}

// docs/log/39 P4: memory export and import are not exposed over MCP. P3 put a secret
// scan plus the user's explicit ack in front of export, and a path where the model can
// give that ack would be a second exit that walks around the defence. The advertised tool
// set is the gate, so it is pinned here.
func TestMCPMemoryToolsExposeNoExportOrImport(t *testing.T) {
	withWriteEnabled(t, true)
	names := map[string]bool{}
	for _, tool := range mcpStdioToolList() {
		names[tool["name"].(string)] = true
	}
	for _, want := range []string{"list_memory_snapshots", "get_memory_snapshot", "restore_memory_snapshot"} {
		if !names[want] {
			t.Errorf("tool %q is not advertised", want)
		}
	}
	for name := range names {
		if strings.Contains(name, "memory") && (strings.Contains(name, "export") || strings.Contains(name, "import")) {
			t.Errorf("tool %q exposes the memory transfer path to the model", name)
		}
	}
	// A read-only conversation is never offered restore at all.
	withWriteEnabled(t, false)
	for _, tool := range mcpStdioToolList() {
		if tool["name"] == "restore_memory_snapshot" {
			t.Fatal("restore_memory_snapshot is advertised to an af_read conversation")
		}
	}
}

// An omitted scope is a rejection, not "everything". If the model merely dropping a field
// rolled the whole memory back, the operation would go beyond what the user approved.
func TestMCPRestoreMemoryRequiresExplicitScope(t *testing.T) {
	paths := mcpMemoryStub(t, func(string) string { return `{"committed":true}` })
	withWriteEnabled(t, true)

	if resp := mcpCall(t, "restore_memory_snapshot", map[string]any{"rev": "abc"}); !mcpIsError(t, resp) {
		t.Fatalf("a scope-less restore was accepted: %s", resp)
	}
	if resp := mcpCall(t, "restore_memory_snapshot", map[string]any{"all": true}); !mcpIsError(t, resp) {
		t.Fatalf("a restore without rev/at was accepted: %s", resp)
	}
	if len(*paths) != 0 {
		t.Fatalf("a rejected restore still called the Agent: %v", *paths)
	}

	resp := mcpCall(t, "restore_memory_snapshot", map[string]any{"rev": "abc", "projects": []string{"-home-dev-repos-demo"}})
	if mcpIsError(t, resp) {
		t.Fatalf("a scoped restore was rejected: %s", resp)
	}
	if got := strings.Join(*paths, ","); got != "POST /agents/memory/restore" {
		t.Fatalf("Agent calls = %q", got)
	}
}

func TestMCPRestoreMemoryDeniedWithoutWrite(t *testing.T) {
	paths := mcpMemoryStub(t, func(string) string { return `{}` })
	withWriteEnabled(t, false)
	if resp := mcpCall(t, "restore_memory_snapshot", map[string]any{"rev": "abc", "all": true}); !mcpIsError(t, resp) {
		t.Fatalf("an af_read conversation restored memory: %s", resp)
	}
	if len(*paths) != 0 {
		t.Fatalf("a denied restore still called the Agent: %v", *paths)
	}
}

// get_memory_snapshot returns both the tree (the contents at that point) and the diff
// (what that snapshot changed) in one call. A restore scope can only be built from the
// tree (docs/log/39 item 3).
func TestMCPGetMemorySnapshotJoinsTreeAndDiff(t *testing.T) {
	paths := mcpMemoryStub(t, func(p string) string {
		if strings.HasSuffix(p, "/tree") {
			return `{"rev":"abc","projects":[{"slug":"s"}]}`
		}
		return `{"diff":"--- a\n+++ b\n"}`
	})
	withWriteEnabled(t, false) // a read tool, so af_read may use it too

	if resp := mcpCall(t, "get_memory_snapshot", map[string]any{}); !mcpIsError(t, resp) {
		t.Fatalf("a snapshot lookup without rev/at was accepted: %s", resp)
	}
	resp := mcpCall(t, "get_memory_snapshot", map[string]any{"rev": "abc"})
	if mcpIsError(t, resp) {
		t.Fatalf("get_memory_snapshot failed: %s", resp)
	}
	if got := strings.Join(*paths, ","); got != "GET /agents/memory/tree,GET /agents/memory/diff" {
		t.Fatalf("Agent calls = %q", got)
	}
	for _, want := range []string{`tree`, `diff`, `abc`} {
		if !strings.Contains(resp, want) {
			t.Fatalf("response is missing %q: %s", want, resp)
		}
	}
}

// --- Work plan (docs/log/33 stage 5, option D) ------------------------------------

// set_chat_plan takes no conversation id and always writes to its own conversation
// (mcpConvID). It must set notice:true — this is the only path by which the plan moves
// while the user is not looking, and without a card left in the conversation nobody would
// notice a mistaken overwrite.
func TestMCPSetChatPlanWritesOwnConversationWithNotice(t *testing.T) {
	var gotPath, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotPath, gotBody = r.Method+" "+r.URL.Path, string(b)
		_, _ = w.Write([]byte(`{"id":"conv-1","messages":[{"role":"user","content":"…"}]}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)
	withMCPWriteConv(t, "conv-1")

	resp := mcpCall(t, "set_chat_plan", map[string]any{"plan": "## これからやること\n- Lane A"})
	if want := "PUT /chat/conversations/conv-1/plan"; gotPath != want {
		t.Fatalf("path = %q, want %q", gotPath, want)
	}
	if !strings.Contains(gotBody, `"notice":true`) || !strings.Contains(gotBody, "Lane A") {
		t.Fatalf("body = %s", gotBody)
	}
	// The whole conversation must not come back, or every plan write would hand the model
	// the full conversation again.
	if strings.Contains(resp, "role") {
		t.Fatalf("conversation leaked into the tool result: %s", resp)
	}
}

// An empty full replacement must not erase the plan; discarding it is the user's call.
// The Agent is not called either.
func TestMCPSetChatPlanRefusesEmpty(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)
	withMCPWriteConv(t, "conv-1")

	for _, plan := range []string{"", "   \n "} {
		resp := mcpCall(t, "set_chat_plan", map[string]any{"plan": plan})
		if !mcpIsError(t, resp) {
			t.Fatalf("plan=%q: want isError, got %s", plan, resp)
		}
	}
	if called {
		t.Fatal("empty plan must not reach the Agent")
	}
}

// The advertised set is the scope boundary (the same practice as docs/log/19 Q2): both
// the read and the write tool exist only under --write.
func TestMCPChatPlanToolsDeniedWithoutWrite(t *testing.T) {
	withMCPWriteConv(t, "conv-1")
	withWriteEnabled(t, false)
	for _, name := range []string{"get_chat_plan", "set_chat_plan"} {
		if !mcpIsError(t, mcpCall(t, name, map[string]any{"plan": "x"})) {
			t.Fatalf("%s: want denial without --write", name)
		}
	}
}

// A path not bound to a conversation (no --conv) cannot handle the plan.
func TestMCPChatPlanToolsRequireConv(t *testing.T) {
	withMCPWriteConv(t, "")
	if !mcpIsError(t, mcpCall(t, "get_chat_plan", map[string]any{})) {
		t.Fatal("want error without a conversation")
	}
}

func TestMCPGetChatPlanReturnsPlanOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/chat/conversations/conv-1/plan" {
			t.Errorf("unexpected call: %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"plan":"## これからやること\n- Lane A","plan_updated_at":1}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)
	withMCPWriteConv(t, "conv-1")
	if !strings.Contains(mcpCall(t, "get_chat_plan", map[string]any{}), "Lane A") {
		t.Fatal("plan not returned")
	}
}

// The plan tools are advertised only in the write set, so a read-only assistant's tool
// table does not grow.
func TestMCPChatPlanToolsAdvertisedOnlyUnderWrite(t *testing.T) {
	has := func(tools []map[string]any, name string) bool {
		for _, tl := range tools {
			if tl["name"] == name {
				return true
			}
		}
		return false
	}
	for _, name := range []string{"get_chat_plan", "set_chat_plan"} {
		if !has(operatorWriteTools(), name) {
			t.Fatalf("%s missing from the write tool set", name)
		}
		if has(operatorTools(false), name) {
			t.Fatalf("%s must not be advertised to read-only assistants", name)
		}
	}
}

func withMCPWriteConv(t *testing.T, conv string) {
	t.Helper()
	oldWrite, oldConv := writeEnabled(), convID()
	withWriteEnabled(t, true)
	setConvID(conv)
	t.Cleanup(func() { setWriteEnabled(oldWrite); setConvID(oldConv) })
}

// The handoff description only teaches the report-back convention when the successor will
// actually have the tool to answer with: peer messaging is off by default, and a prompt that
// asks for a reply through a missing tool costs the successor a turn to discover that.
func TestHandoffDescriptionMentionsReportBackOnlyWithPeerMessaging(t *testing.T) {
	old := mcpPeerMessagingEnabled
	t.Cleanup(func() { mcpPeerMessagingEnabled = old })

	desc := func() string {
		for _, tool := range mcpStdioSelfReportTools() {
			if tool["name"] == "propose_session_handoff" {
				s, _ := tool["description"].(string)
				return s
			}
		}
		t.Fatal("propose_session_handoff is not advertised")
		return ""
	}

	mcpPeerMessagingEnabled = false
	off := desc()
	if strings.Contains(off, "send_to_peer_session") {
		t.Fatalf("peer messaging is off, so the description must not send the successor to a tool it lacks: %s", off)
	}

	mcpPeerMessagingEnabled = true
	on := desc()
	for _, want := range []string{"send_to_peer_session", "get_session_status with no name"} {
		if !strings.Contains(on, want) {
			t.Fatalf("description does not mention %q: %s", want, on)
		}
	}
	if !strings.HasPrefix(on, off) {
		t.Fatal("the report-back note must be appended to the base description, not replace it")
	}
}

// --- fleet observation (docs/log/86 stage 1; unconditional since 2026-09-09) ---

func asSession(t *testing.T) {
	t.Helper()
	old := selfReportOnly()
	t.Cleanup(func() { setSelfReportOnly(old) })
	setSelfReportOnly(true)
}

var fleetObserveToolNames = []string{
	"get_session_status", "get_session_usage", "list_memos", "add_memo", "update_memo",
}

// Fleet observation is part of the session surface, with no switch and nothing to opt into —
// including for workspaces that had explicitly turned it OFF while it was a setting. The
// advertised set is the authorization boundary, so this test IS the grant.
func TestFleetObserveToolsAreAlwaysOnForSessions(t *testing.T) {
	asSession(t)
	names := advertisedNames(t)
	for _, name := range fleetObserveToolNames {
		if !names[name] {
			t.Errorf("%s is missing from the session surface", name)
		}
	}
	// No flag can take them away: an argv with no additive flags at all still has them.
	oldWrite, oldSelf, oldChromium := writeEnabled(), selfReportOnly(), sessionChromiumEnabled()
	t.Cleanup(func() { setFlags(oldWrite, oldSelf, oldChromium) })
	parseStdioFlags([]string{"--self-report"})
	names = advertisedNames(t)
	for _, name := range fleetObserveToolNames {
		if !names[name] {
			t.Errorf("%s disappeared from a bare --self-report server", name)
		}
	}
	// And a stale MCP config still passing the retired flag is harmless.
	parseStdioFlags([]string{"--self-report", "--fleet-observe"})
	if got := advertisedNames(t); !got["add_memo"] {
		t.Error("the retired --fleet-observe flag changed the advertised set")
	}
}

// Advertised and callable are different things — a tool can ship in the list with its handler
// still gated at writeEnabled(), and tools/list cannot see it. That shipped once already
// (list_models, ADR 0073), so every set gets this test.
//
// What is under test is the GATE, so any other failure is fine as long as it is not "you are
// not allowed".
//
// Nothing here may reach a real Control Plane or the live Agent. The memo tools go through the
// Agent's relay (memorelay), and the live Agent relays to the real CP with the workspace's
// AF_MEMO_TOKEN; measured before the relay existed, a run with the CP variables left alone filed
// a real memo reading "note" into the developer's own queue. So the Agent is a fake that records
// what reached it, and the CP variables point at a tripwire that fails the test when anything
// calls it directly.
func TestFleetObserveToolsAreCallableNotJustAdvertised(t *testing.T) {
	asSession(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	cp := memoTripwireCP(t)
	t.Setenv("AF_CP_BASE_URL", cp)
	t.Setenv("AF_MEMO_TOKEN", "tripwire-token")
	agent := memoFakeAgent(t)
	mcpSourceSession = "slot01"
	t.Cleanup(func() { mcpSourceSession = "" })

	args := map[string]map[string]any{
		"get_session_status": {"name": "slot01"},
		"get_session_usage":  {},
		"list_memos":         {},
		"add_memo":           {"kind": "text", "body": "note"},
		"update_memo":        {"id": "m1", "body": "corrected"},
	}
	for _, name := range fleetObserveToolNames {
		a, _ := json.Marshal(args[name])
		params, _ := json.Marshal(map[string]any{"name": name, "arguments": json.RawMessage(a)})
		resp := string(mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}))
		if strings.Contains(resp, "許可されていません") {
			t.Errorf("%s is advertised to a session but refuses the call: %s", name, resp)
		}
	}
	got := agent.memoCalls()
	want := []string{"GET /memos", `POST /memos {"from":"slot01","memo":{"body":"note","kind":"text"}}`,
		`PATCH /memos/m1 {"body":"corrected","id":"m1"}`}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("memo tools reached the Agent as\n%q\nwant\n%q", got, want)
	}
}

// memoTripwireCP is a Control Plane that fails the test when it is called.
func memoTripwireCP(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a test called the Control Plane directly: %s %s", r.Method, r.URL.Path)
		http.Error(w, "tripwire", http.StatusTeapot)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// memoFake is a fake Agent: it records every /memos call and answers {} to everything.
type memoFake struct {
	mu    sync.Mutex
	calls []string
	// queries is each call's raw query, in the order of calls.
	queries []string
	// answer is what /memos* answers; "" is {}.
	answer string
}

func (f *memoFake) memoCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *memoFake) memoQueries() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.queries...)
}

// memoFakeAgent starts a memoFake and points AGENT_ADDR at it.
func memoFakeAgent(t *testing.T) *memoFake {
	t.Helper()
	f := &memoFake{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/memos") {
			b, _ := io.ReadAll(r.Body)
			line := r.Method + " " + r.URL.Path
			if len(b) > 0 {
				line += " " + canonicalJSON(b)
			}
			f.mu.Lock()
			f.calls = append(f.calls, line)
			f.queries = append(f.queries, r.URL.RawQuery)
			f.mu.Unlock()
		}
		f.mu.Lock()
		ans := f.answer
		f.mu.Unlock()
		if ans == "" {
			ans = `{}`
		}
		_, _ = w.Write([]byte(ans))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AGENT_ADDR", strings.TrimPrefix(srv.URL, "http://"))
	return f
}

// canonicalJSON re-encodes b with sorted keys, so a recorded body compares stably.
func canonicalJSON(b []byte) string {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return string(b)
	}
	out, _ := json.Marshal(v)
	return string(out)
}

// What observation opens, and what it still does not: nothing that drives, answers for or
// deletes another session. Naming them explicitly is the point — this list is what a future
// change has to argue with, and it is what keeps --fleet-spawn's eight (ADR 0073) out of a
// session that was not given them.
func TestSessionSurfaceDoesNotOpenOperatorTools(t *testing.T) {
	asSession(t)

	names := advertisedNames(t)
	for _, withheld := range []string{
		"send_to_session", "answer_session_question", "respond_session_plan",
		"create_session", "stop_session", "resume_session", "get_session_output",
		"archive_session", "delete_session", "delete_worktree", "delete_branch",
		"flush_memos", "delete_memo",
		"create_schedule", "restore_memory_snapshot", "get_chat_plan", "set_chat_plan",
	} {
		if names[withheld] {
			t.Errorf("%s reached the session surface", withheld)
		}
	}
}

// add_memo and update_memo are write tools. They have to accept the session surface they were
// opened to, and keep refusing a read-only assistant. delete_memo and flush_memos do not go
// through this gate — emptying the queue or sending it stays with the user.
func TestAddMemoGateAcceptsSessionAndRefusesReadOnlyAssistant(t *testing.T) {
	oldWrite, oldSelfReport := writeEnabled(), selfReportOnly()
	t.Cleanup(func() {
		setWriteEnabled(oldWrite)
		setSelfReportOnly(oldSelfReport)
	})

	for _, tc := range []struct {
		name              string
		write, selfReport bool
		want              bool
	}{
		// A read-only assistant is the one caller that must still be refused: it is an
		// operator surface without --write, and nothing about it was widened here.
		{name: "read-only assistant", want: false},
		{name: "operator", write: true, want: true},
		{name: "session", selfReport: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setWriteEnabled(tc.write)
			setSelfReportOnly(tc.selfReport)
			if got := memoWriteAllowed(); got != tc.want {
				t.Errorf("memoWriteAllowed() = %v, want %v", got, tc.want)
			}
		})
	}
}

// A session may see THAT a peer is waiting, never the question or the plan body it is waiting
// on: stage 1 withholds the tools that answer those, and handing over the text anyway leaves
// the model holding the input for an approval it must not stand in for.
func TestSessionStatusDropsPendingQuestionAndPlan(t *testing.T) {
	const full = `{"name":"s7","state":"plan","alive":true,` +
		`"questions":[{"question":"delete prod?"}],"plan":"## step 1\ndrop the table"}`

	trimmed := withoutPendingInteraction(full)
	// The BODIES must be gone. "plan" as a bare word must not be searched for: it is also the
	// value of state, which the caller is meant to see.
	for _, leaked := range []string{"delete prod?", "drop the table"} {
		if strings.Contains(trimmed, leaked) {
			t.Errorf("%q survived the trim: %s", leaked, trimmed)
		}
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(trimmed), &got); err != nil {
		t.Fatalf("the trim produced invalid JSON: %v (%s)", err, trimmed)
	}
	for _, key := range []string{"questions", "plan"} {
		if _, present := got[key]; present {
			t.Errorf("the %q key survived the trim: %s", key, trimmed)
		}
	}
	for key, want := range map[string]any{"name": "s7", "state": "plan", "alive": true} {
		if got[key] != want {
			t.Errorf("%s = %v, want %v — the trim must keep the state fields", key, got[key], want)
		}
	}

	// A status the caller cannot read at all is worse than one carrying a field it must not
	// act on, so anything unparseable is passed through untouched.
	if got := withoutPendingInteraction("not json"); got != "not json" {
		t.Errorf("unparseable input was rewritten to %q", got)
	}
}

// The session-side descriptions are a fixed cost on every session's first turn and are
// deliberately English (b367ae51). They must also not send a session to a tool stage 1
// withholds.
func TestFleetObserveDescriptionsAreEnglishAndSelfConsistent(t *testing.T) {
	for _, tool := range mcpStdioFleetObserveTools() {
		name := tool["name"].(string)
		desc := tool["description"].(string)
		for _, r := range desc {
			if r > 0x2000 {
				t.Errorf("%s: session-advertised descriptions are English, found %q: %s", name, r, desc)
				break
			}
		}
		for _, withheld := range []string{"answer_session_question", "respond_session_plan", "flush_memos"} {
			if strings.Contains(desc, withheld) && !strings.Contains(desc, "cannot") {
				t.Errorf("%s points a session at %s, which stage 1 does not advertise", name, withheld)
			}
		}
	}
}

// withoutPendingInteraction is only worth anything if the get_session_status path actually
// calls it, and only for a session. This drives the real tools/call dispatch against a stubbed
// Agent so a trim that is written but never wired shows up as a failure.
func TestGetSessionStatusTrimsOnlyForSessions(t *testing.T) {
	const status = `{"name":"s7","state":"plan","questions":[{"question":"delete prod?"}],"plan":"drop the table"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sessions/s7/status" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, status)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_ADDR", u.Host)

	call := func() string {
		raw := mcpStdioCall(mcpReq{
			ID:     json.RawMessage(`1`),
			Params: json.RawMessage(`{"name":"get_session_status","arguments":{"name":"s7"}}`),
		})
		var resp struct {
			Result struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("unmarshal tools/call response: %v (%s)", err, raw)
		}
		if len(resp.Result.Content) == 0 {
			t.Fatalf("no content in tools/call response: %s", raw)
		}
		return resp.Result.Content[0].Text
	}

	asSession(t)
	if got := call(); strings.Contains(got, "drop the table") {
		t.Errorf("a session was handed the pending plan body: %s", got)
	}

	// The operator keeps both fields — it has the tools to act on them.
	oldWrite := writeEnabled()
	t.Cleanup(func() { setWriteEnabled(oldWrite) })
	setSelfReportOnly(false)
	setWriteEnabled(true)
	if got := call(); !strings.Contains(got, "drop the table") {
		t.Errorf("the operator lost the pending plan body it needs: %s", got)
	}
}

// A Managed peer in the middle of a turn only queues the message. Called delivered, it sends the
// sender on as if the peer had read it; the result says queued instead, and not to resend.
func TestSendToPeerSessionReportsQueuedAsNotDelivered(t *testing.T) {
	withFleetSpawn(t, false)
	mcpPeerMessagingEnabled = true
	answer := `{"sent":"child1","held":true}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sessions/child1/status":
			_, _ = w.Write([]byte(`{"alive":true,"ready":true,"status":"working"}`))
		case "/sessions/child1/input":
			_, _ = w.Write([]byte(answer))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	send := func() map[string]any {
		t.Helper()
		args, _ := json.Marshal(map[string]any{"name": "child1", "intent": "notice", "message": "PR #1 is up"})
		params, _ := json.Marshal(map[string]any{"name": "send_to_peer_session", "arguments": json.RawMessage(args)})
		resp := mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params})
		var parsed struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal(resp, &parsed); err != nil || parsed.Result.IsError || len(parsed.Result.Content) == 0 {
			t.Fatalf("resp = %s err = %v", resp, err)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(parsed.Result.Content[0].Text), &out); err != nil {
			t.Fatalf("result not JSON: %v: %s", err, parsed.Result.Content[0].Text)
		}
		return out
	}

	got := send()
	if got["delivered"] != false || got["queued"] != true {
		t.Errorf("queued send = %v, want delivered=false queued=true", got)
	}
	if note, _ := got["note"].(string); note == "" {
		t.Errorf("queued send carries no note: %v", got)
	}

	// A peer waiting on its user's answer (#1031): queued with the state it waits on, and told
	// not to resend.
	answer = `{"queued":"child1","blocked_on":"plan","pending":1}`
	got = send()
	if got["delivered"] != false || got["queued"] != true || got["blocked_on"] != "plan" {
		t.Errorf("send to a peer waiting on its user = %v, want delivered=false queued=true blocked_on=plan", got)
	}
	if note, _ := got["note"].(string); note != peerBlockedNote {
		t.Errorf("note = %q, want peerBlockedNote", note)
	}

	// A peer still booting (#2741): held until its CLI settles, and the note says so rather
	// than claiming the peer waits on its user.
	answer = `{"queued":"child1","blocked_on":"starting","pending":1}`
	got = send()
	if got["delivered"] != false || got["queued"] != true || got["blocked_on"] != "starting" {
		t.Errorf("send to a booting peer = %v, want delivered=false queued=true blocked_on=starting", got)
	}
	if note, _ := got["note"].(string); note != peerStartingNote {
		t.Errorf("note = %q, want peerStartingNote", note)
	}

	// A cursor terminal that handed the prompt back at submit: not delivered, the TUI's error
	// as the reason, and the note says the message sits unread in the input box.
	answer = `{"sent":"child1","held":true,"held_reason":"Error: Named models unavailable"}`
	got = send()
	if got["delivered"] != false || got["queued"] != true || got["reason"] != "Error: Named models unavailable" {
		t.Errorf("send the peer's terminal refused = %v, want delivered=false queued=true with the reason", got)
	}
	if note, _ := got["note"].(string); note != peerRejectedNote {
		t.Errorf("note = %q, want peerRejectedNote", note)
	}

	answer = `{"sent":"child1"}`
	got = send()
	if got["delivered"] != true {
		t.Errorf("send that started a turn = %v, want delivered=true", got)
	}
	if _, ok := got["queued"]; ok {
		t.Errorf("send that started a turn = %v, want no queued", got)
	}
}

// The server instructions must name exactly the tool groups mcpStdioToolList advertises: a model
// reads them before the tool list, and a group described but not advertised (or the reverse)
// sends it looking for a tool it lacks. Every flag combination is checked against the real list,
// so a condition wired to the wrong flag on either side fails.
func TestMCPStdioInstructionsFollowSessionSurface(t *testing.T) {
	withMCPFlags(t, false, true, false)
	oldPeer, oldSpawn, oldMemory := mcpPeerMessagingEnabled, mcpFleetSpawnEnabled, mcpAgentMemoryEnabled
	t.Cleanup(func() {
		mcpPeerMessagingEnabled, mcpFleetSpawnEnabled, mcpAgentMemoryEnabled = oldPeer, oldSpawn, oldMemory
	})

	groups := []struct{ tool, phrase string }{
		{"af_report", "completion report"},
		{"propose_session_handoff", "handoff proposal"},
		{"af_stop_after_turn", "stop after this turn"},
		{"get_session_status", "session status"},
		{"get_session_usage", "usage"},
		{"add_memo", "memos"},
		{"branch_name", "branch names"},
		{"watch", "pull request changes"},
		{"memory_index", "agent memory"},
		{"list_chromium_targets", "Chromium"},
		{"send_to_peer_session", "peer sessions"},
		{"create_session", "child sessions"},
	}
	for mask := 0; mask < 16; mask++ {
		chromium, peer, spawn := mask&1 != 0, mask&2 != 0, mask&4 != 0
		setSessionChromiumEnabled(chromium)
		mcpPeerMessagingEnabled, mcpFleetSpawnEnabled = peer, spawn
		mcpAgentMemoryEnabled = mask&8 != 0

		advertised := map[string]bool{}
		for _, tool := range mcpStdioToolList() {
			advertised[tool["name"].(string)] = true
		}
		got := mcpStdioInstructions()
		for _, g := range groups {
			if advertised[g.tool] != strings.Contains(got, g.phrase) {
				t.Errorf("chromium=%v peer=%v spawn=%v: %s advertised=%v but instructions mention %q=%v: %s",
					chromium, peer, spawn, g.tool, advertised[g.tool], g.phrase, !advertised[g.tool], got)
			}
		}
		if !strings.Contains(got, "image generation") {
			t.Errorf("session instructions must name image generation as conditional: %s", got)
		}
		for _, r := range got {
			if r > 0x7f {
				t.Fatalf("instructions must be English ASCII: %s", got)
			}
		}
	}

	withMCPFlags(t, false, false, false)
	if got := mcpStdioInstructions(); !strings.Contains(got, "assistant") || strings.Contains(got, "steer") {
		t.Errorf("read-only assistant instructions = %s", got)
	}
	withMCPFlags(t, true, false, false)
	if got := mcpStdioInstructions(); !strings.Contains(got, "steer") {
		t.Errorf("--write assistant instructions = %s", got)
	}
}

// A peer message to a stopped Terminal session starts it first, and that start is deliberate
// (#4249): it carries no origin parameter, so a retired session is started by it and the mark is
// taken off. Only a caller that fires by itself says ?origin=automatic.
func TestSendToPeerSessionStartsAStoppedSessionAsDeliberate(t *testing.T) {
	withFleetSpawn(t, false)
	mcpPeerMessagingEnabled = true
	var starts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sessions/child1/status":
			alive := len(starts) > 0
			_, _ = fmt.Fprintf(w, `{"alive":%t,"ready":%t,"status":"idle"}`, alive, alive)
		case "/sessions/child1/start":
			starts = append(starts, r.URL.RawQuery)
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/sessions/child1/input":
			_, _ = w.Write([]byte(`{"sent":"child1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	args, _ := json.Marshal(map[string]any{"name": "child1", "intent": "notice", "message": "PR #1 is up"})
	params, _ := json.Marshal(map[string]any{"name": "send_to_peer_session", "arguments": json.RawMessage(args)})
	if resp := mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}); strings.Contains(string(resp), `"isError":true`) {
		t.Fatalf("resp = %s", resp)
	}
	if len(starts) != 1 || strings.Contains(starts[0], "origin") {
		t.Fatalf("starts = %q, want one start with no origin parameter", starts)
	}
	// The start says who sends the message, so the Agent can refuse an automatic sender's.
	if q, err := url.ParseQuery(starts[0]); err != nil || q.Get("peer_from") == "" || q.Get(StartByToolQuery) != "1" {
		t.Fatalf("start query = %q, want peer_from=<sender>", starts[0])
	}
}

// An assistant's tool says that the input or the answer is not the member's own. A session's message
// has its sender for that.
func TestMCPNamesTheAssistant(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			got = append(got, r.URL.RequestURI())
		}
		_, _ = w.Write([]byte(`{"alive":true,"ready":true}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)
	withWriteEnabled(t, true)
	for _, c := range []struct{ tool, args string }{
		{"send_to_session", `{"name":"slot01","prompt":"x"}`},
		{"answer_session_question", `{"name":"slot01","choices":[1]}`},
		{"respond_session_plan", `{"name":"slot01","decision":"approve"}`},
	} {
		params, _ := json.Marshal(map[string]any{"name": c.tool, "arguments": json.RawMessage(c.args)})
		mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params})
	}
	if _, _, err := AgentSendToSession("slot01", []byte(`{"prompt":"x","peer_from":"slot02"}`)); err != nil {
		t.Fatal(err)
	}
	want := "/sessions/slot01/input?by=assistant,/sessions/slot01/answer-question?by=assistant," +
		"/sessions/slot01/plan-respond?by=assistant,/sessions/slot01/input"
	if strings.Join(got, ",") != want {
		t.Errorf("asked %q", got)
	}
}

// A message that the Agent wants queued behind older ones does not start the peer.
func TestMCPQueuesBehindHeldMessages(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch {
		case strings.HasSuffix(r.URL.Path, "/status"):
			_, _ = w.Write([]byte(`{"alive":false}`))
		case strings.HasSuffix(r.URL.Path, "/start"):
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":{"code":"held_back","message":"x"}}`))
		default:
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"queued":"slot01","blocked_on":"paused"}`))
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)
	out, resumed, err := AgentSendToSession("slot01", []byte(`{"prompt":"x","peer_from":"slot02"}`))
	if err != nil || resumed || !strings.Contains(out, "paused") || len(paths) != 3 {
		t.Errorf("%q %v %v after %q", out, resumed, err, paths)
	}
}
