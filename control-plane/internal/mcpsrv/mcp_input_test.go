package mcpsrv

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// send_to_session goes to the Agent's /mcp-input — never /input, which the Console shares — with
// the origin taken from the authenticated principal and the client's own clientInfo, and the
// #2533 record of the call names the tool without any of the prompt.
func TestSendToSessionCarriesTheAuthenticatedOrigin(t *testing.T) {
	cp := newMemCP(t, memStore(t), "running")
	a := New(cp)
	const secret = "the-prompt-text-xyz"
	params, _ := json.Marshal(map[string]any{
		"name":      "send_to_session",
		"arguments": map[string]any{"name": "s1", "prompt": secret},
		"_meta":     map[string]any{metaClientInfo: map[string]string{"name": "claude.ai", "version": "1"}},
	})
	prin := cp.prin
	prin.scope = scopeWrite
	prin.oauth, prin.name = true, "Claude"
	prin.patID = "grant_abc"
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("{}"))
	resp, _, item := a.dispatchTraced(r, &prin, rpcRequest{ID: json.RawMessage(`1`), Method: "tools/call", Params: params})
	if resp.Error != nil {
		t.Fatalf("rpc error: %+v", resp.Error)
	}
	if cp.gotMethod != "POST" || cp.gotPath != "/sessions/s1/mcp-input" {
		t.Fatalf("Agent call = %s %s, want POST /sessions/s1/mcp-input", cp.gotMethod, cp.gotPath)
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(cp.gotBody), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"prompt": secret, "connection": "grant_abc", "via": "Claude", "impl": "claude.ai"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("body[%s] = %q, want %q", k, got[k], v)
		}
	}
	rec, _ := json.Marshal(item)
	if strings.Contains(string(rec), secret) || item.Name != "send_to_session" || item.ToolError {
		t.Errorf("call record = %s, want the tool name and no prompt text", rec)
	}
}

// A caller-supplied origin in the arguments is refused as an unknown argument, and a call that
// reaches the tool with no principal on its context cannot send.
func TestSendToSessionOriginCannotBeSuppliedOrOmitted(t *testing.T) {
	cp := newMemCP(t, memStore(t), "running")
	text, isErr := memCall(t, cp, scopeWrite, "send_to_session",
		map[string]any{"name": "s1", "prompt": "hi", "connection": "someone-else"})
	if !isErr || !strings.Contains(text, "connection") || cp.calls != 0 {
		t.Errorf("extra argument: %q isErr=%v calls=%d, want refused before the Agent", text, isErr, cp.calls)
	}
	tool := memberTool(t, "send_to_session")
	if _, err := tool.run(context.Background(), API{cp: cp}, &Resolved{}, map[string]any{"name": "s1", "prompt": "hi"}); err == nil || cp.calls != 0 {
		t.Errorf("no principal on ctx: err=%v calls=%d, want an error and no Agent call", err, cp.calls)
	}
}

// create_session goes to the Agent's /sessions-mcp — never /sessions, which the Console shares —
// with the origin taken from the authenticated principal, as send_to_session's is (#3027).
func TestCreateSessionCarriesTheAuthenticatedOrigin(t *testing.T) {
	cp := newMemCP(t, memStore(t), "running")
	a := New(cp)
	params, _ := json.Marshal(map[string]any{
		"name":      "create_session",
		"arguments": map[string]any{"initial_prompt": "hand-off note"},
		"_meta":     map[string]any{metaClientInfo: map[string]string{"name": "claude.ai", "version": "1"}},
	})
	prin := cp.prin
	prin.scope = scopeWrite
	prin.oauth, prin.name = true, "Claude"
	prin.patID = "grant_abc"
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("{}"))
	resp, _, _ := a.dispatchTraced(r, &prin, rpcRequest{ID: json.RawMessage(`1`), Method: "tools/call", Params: params})
	if resp.Error != nil {
		t.Fatalf("rpc error: %+v", resp.Error)
	}
	if cp.gotMethod != "POST" || cp.gotPath != "/sessions-mcp" {
		t.Fatalf("Agent call = %s %s, want POST /sessions-mcp", cp.gotMethod, cp.gotPath)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(cp.gotBody), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"initial_prompt": "hand-off note", "connection": "grant_abc", "via": "Claude", "impl": "claude.ai"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("body[%s] = %v, want %q", k, got[k], v)
		}
	}
}

// create_session cannot be given an origin through its arguments, and a call that reaches the
// tool with no principal on its context cannot create.
func TestCreateSessionOriginCannotBeSuppliedOrOmitted(t *testing.T) {
	cp := newMemCP(t, memStore(t), "running")
	text, isErr := memCall(t, cp, scopeWrite, "create_session",
		map[string]any{"initial_prompt": "hi", "connection": "someone-else"})
	if !isErr || !strings.Contains(text, "connection") || cp.calls != 0 {
		t.Errorf("extra argument: %q isErr=%v calls=%d, want refused before the Agent", text, isErr, cp.calls)
	}
	tool := memberTool(t, "create_session")
	if _, err := tool.run(context.Background(), API{cp: cp}, &Resolved{}, map[string]any{"initial_prompt": "hi"}); err == nil || cp.calls != 0 {
		t.Errorf("no principal on ctx: err=%v calls=%d, want an error and no Agent call", err, cp.calls)
	}
}

// create_session's `space` names an existing space by folder: it goes to the Agent as
// {"space":{"folder":…}}, which the Agent's own create checks for existence, deletion and a
// running session (#5220). A space beside dir or worktree=true is refused before the Agent is called.
func TestCreateSessionSpaceArgument(t *testing.T) {
	cp := newMemCP(t, memStore(t), "running")
	if text, isErr := memCall(t, cp, scopeWrite, "create_session", map[string]any{"space": " notes-2 ", "initial_prompt": "go"}); isErr {
		t.Fatalf("space only: %s", text)
	}
	if cp.gotPath != "/sessions-mcp" {
		t.Fatalf("Agent path = %q, want /sessions-mcp", cp.gotPath)
	}
	var got struct {
		Space map[string]any `json:"space"`
		Dir   string         `json:"dir"`
	}
	if err := json.Unmarshal([]byte(cp.gotBody), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Space) != 1 || got.Space["folder"] != "notes-2" || got.Dir != "" {
		t.Errorf("body space=%v dir=%q, want {folder:notes-2} and no dir", got.Space, got.Dir)
	}

	calls := cp.calls
	for _, args := range []map[string]any{
		{"space": "notes-2", "dir": "/home/dev/repos/x"},
		{"space": "notes-2", "worktree": true},
	} {
		text, isErr := memCall(t, cp, scopeWrite, "create_session", args)
		if !isErr || !strings.Contains(text, "space cannot be combined") || cp.calls != calls {
			t.Errorf("%v: %q isErr=%v calls=%d, want the refusal before the Agent", args, text, isErr, cp.calls-calls)
		}
	}

	// A space that is present but not a usable folder name is refused, not read as "no space"
	// (which would start the child in home): tools/call checks argument names only.
	for _, bad := range []any{"   ", 42, true, map[string]any{"folder": "x"}, []any{"x"}} {
		text, isErr := memCall(t, cp, scopeWrite, "create_session", map[string]any{"space": bad, "initial_prompt": "go"})
		if !isErr || !strings.Contains(text, "space must be") || cp.calls != calls {
			t.Errorf("space=%#v: %q isErr=%v calls=%d, want the refusal before the Agent", bad, text, isErr, cp.calls-calls)
		}
	}

	// Absent, null and "" mean no space: the body carries none, so the Agent's defaults apply.
	for _, args := range []map[string]any{
		{"initial_prompt": "go"},
		{"initial_prompt": "go", "space": nil},
		{"initial_prompt": "go", "space": ""},
	} {
		if text, isErr := memCall(t, cp, scopeWrite, "create_session", args); isErr {
			t.Fatalf("%v: %s", args, text)
		}
		if strings.Contains(cp.gotBody, `"space"`) {
			t.Errorf("%v: body %s carries a space", args, cp.gotBody)
		}
	}
}

// A bad `space` is refused before the credential policy is asked, because that check can call
// the Workspace (an unresponsive Agent would hide the refusal), and nothing reaches the Agent. A
// valid call asks the policy exactly once.
func TestCreateSessionSpaceIsCheckedBeforeThePolicy(t *testing.T) {
	var raw []byte
	var asked []string
	a := API{cp: policyRefusingCP{bodyCP: bodyCP{body: &raw}, asked: &asked}}
	res := &Resolved{}
	res.MV.MembershipID, res.MV.TenantID = "m1", "t1"
	ctx := withMCPCall(context.Background(), mcpCallInfo{patID: "grant_k"})
	tool := memberTool(t, "create_session")
	for _, args := range []map[string]any{
		{"space": "notes-2", "dir": "/x"},
		{"space": "notes-2", "worktree": true},
		{"space": "   "},
		{"space": 42},
	} {
		_, err := tool.run(ctx, a, res, args)
		if err == nil || !strings.Contains(err.Error(), "space ") || len(asked) != 0 || raw != nil {
			t.Errorf("%v: err=%v policy asked %v, Agent body %q, want a space refusal and neither", args, err, asked, raw)
		}
	}
	if _, err := tool.run(ctx, a, res, map[string]any{"space": "notes-2"}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || raw == nil {
		t.Errorf("valid space: policy asked %v, Agent body %q, want one policy call and a POST", asked, raw)
	}
}

// resume_session over /mcp is a connection of the member's, so its start is deliberate (#4249): it
// goes to the Agent's /start with no body and no origin parameter. A caller that fires by itself
// says ?origin=automatic; this one must never, or a retired session could not be resumed. It does
// say that a tool asks (by_tool), so the member's session limit applies.
func TestResumeSessionOverMCPIsADeliberateStart(t *testing.T) {
	cp := newMemCP(t, memStore(t), "running")
	text, isErr := memCall(t, cp, scopeWrite, "resume_session", map[string]any{"name": "s1"})
	if isErr {
		t.Fatalf("resume_session failed: %s", text)
	}
	if cp.gotMethod != "POST" || cp.gotPath != "/sessions/s1/start?by_tool=1" || cp.gotBody != "" {
		t.Fatalf("Agent call = %s %s body %q, want POST /sessions/s1/start?by_tool=1 with no body", cp.gotMethod, cp.gotPath, cp.gotBody)
	}
}

func TestArchivedSessionsOverMCP(t *testing.T) {
	cp := newMemCP(t, memStore(t), "running")
	cp.answer = `{"sessions":[{"name":"s1","display":"Build","archived":true}]}`
	text, isErr := memCall(t, cp, scopeRead, "list_archived_sessions", nil)
	if isErr || text != cp.answer || cp.calls != 1 || cp.gotMethod != "GET" || cp.gotPath != "/sessions/archived?limit=20" {
		t.Fatalf("list: got %s %s, reply %s", cp.gotMethod, cp.gotPath, text)
	}

	args := map[string]any{"name": "s1"}
	if _, isErr := memCall(t, cp, scopeRead, "restore_session", args); !isErr || cp.calls != 1 {
		t.Fatal("read-only restore must fail before contacting the Agent")
	}
	if _, isErr := memCall(t, cp, scopeWrite, "restore_session", nil); !isErr || cp.calls != 1 {
		t.Fatal("restore without a name must fail before contacting the Agent")
	}

	cp.answer = `{"name":"s1","alive":false}`
	text, isErr = memCall(t, cp, scopeWrite, "restore_session", args)
	if isErr || text != cp.answer || cp.calls != 2 || cp.gotMethod != "POST" || cp.gotPath != "/sessions/s1/restore" || cp.gotBody != "" {
		t.Fatalf("want only a restore after listing, got %d calls, last %s %s body %q, reply %s", cp.calls, cp.gotMethod, cp.gotPath, cp.gotBody, text)
	}
}

func TestArchivedSessionsPagesOverMCP(t *testing.T) {
	cp := newMemCP(t, memStore(t), "running")
	cp.answer = `{"sessions":[{"name":"s1"}],"limit":1,"nextCursor":"opaque"}`
	text, failed := memCall(t, cp, scopeRead, "list_archived_sessions", map[string]any{"limit": 1, "query": "a & b"})
	if failed || !strings.Contains(text, `"nextCursor":"opaque"`) || !strings.Contains(text, "nextCursor as cursor") || cp.gotPath != "/sessions/archived?limit=1&query=a+%26+b" {
		t.Fatalf("first page: %s %s", cp.gotPath, text)
	}
	cp.answer = `{"sessions":[{"name":"s2"}],"limit":20}`
	text, failed = memCall(t, cp, scopeRead, "list_archived_sessions", map[string]any{"cursor": "opaque"})
	if failed || text != cp.answer || cp.gotPath != "/sessions/archived?cursor=opaque&limit=20" {
		t.Fatalf("next page: %s %s", cp.gotPath, text)
	}
	for _, args := range []map[string]any{{"limit": 0}, {"limit": 51}, {"limit": 1.5}, {"limit": "1"}, {"cursor": false}, {"cursor": ""}, {"query": 5}, {"query": strings.Repeat("a", 257)}} {
		if _, failed := memCall(t, cp, scopeRead, "list_archived_sessions", args); !failed || cp.calls != 2 {
			t.Fatalf("invalid arguments reached agent: %v", args)
		}
	}
}

func TestArchivedSessionsLegacyAgent(t *testing.T) {
	cp := newMemCP(t, memStore(t), "running")
	cp.answer = `{"sessions":[{"name":"unrelated"},{"name":"another"}]}`
	for _, args := range []map[string]any{{"query": "billing"}, {"cursor": "previous"}, {"limit": 1}} {
		text, failed := memCall(t, cp, scopeRead, "list_archived_sessions", args)
		if !failed || !strings.Contains(text, "update the Workspace Agent") || strings.Contains(text, "unrelated") {
			t.Fatalf("%v: %s", args, text)
		}
	}
	// A response cut off at the relay cap can still be valid JSON.
	cp.incomplete = true
	if text, failed := memCall(t, cp, scopeRead, "list_archived_sessions", nil); !failed || !strings.Contains(text, "incomplete") {
		t.Fatalf("clipped response: %s", text)
	}
}

func TestArchivedSessionsCachedSchema(t *testing.T) {
	cp := newMemCP(t, memStore(t), "running")
	cp.answer = `{"sessions":[{"name":"s1"}],"limit":20,"nextCursor":"more"}`
	text, failed := memCall(t, cp, scopeRead, "list_archived_sessions", nil)
	if failed || !strings.Contains(text, "nextCursor as cursor") || !strings.Contains(text, "Refresh the tool list") {
		t.Fatalf("no continuation instructions: %s", text)
	}
}
