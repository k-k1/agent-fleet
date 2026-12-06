package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The member's MCP call view (ADR 0149 decision 3) reaches the caller's own Agent only, comes back
// as the Agent wrote it, headers included, and writes no audit row: the CP keeps nothing of it.
func TestMCPCallViewIsRelayedToTheCallersOwnAgentOnly(t *testing.T) {
	f := newMCPClientFixture(t)
	type hit struct{ who, path, query string }
	hits := make(chan hit, 8)
	agentOf := func(who string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits <- hit{who, r.URL.Path, r.URL.RawQuery}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"who":"`+who+`","path":"`+r.URL.Path+`"}`)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	for who, m := range map[string]*mcpClientMember{"alice": f.alice, "bob": f.bob} {
		c := f.cfg.mgr.rts[m.mem.ID]
		c.rt = stubRuntime{endpoint: agentOf(who).URL, token: "tok"}
		f.cfg.mgr.rts[m.mem.ID] = c
	}
	mux := http.NewServeMux()
	registerAgentRelays(mux, f.cfg)
	audits := func() int {
		var n int
		if err := f.st.DB().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM audit_log`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := audits()
	for _, c := range []struct {
		m    *mcpClientMember
		who  string
		path string
	}{
		{f.alice, "alice", "/api/usage/mcp-calls"},
		{f.bob, "bob", "/api/usage/mcp-calls"},
		{f.alice, "alice", "/api/usage/mcp-calls/2027-01-10?limit=5&before=9"},
		{f.bob, "bob", "/api/usage/mcp-calls/2027-01-10"},
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, f.asMember(httptest.NewRequest(http.MethodGet, c.path, nil), c.m))
		agentPath, query, _ := strings.Cut(strings.TrimPrefix(c.path, "/api"), "?")
		want := `{"who":"` + c.who + `","path":"` + agentPath + `"}`
		if w.Code != http.StatusOK || w.Body.String() != want {
			t.Fatalf("%s as %s: %d %s, want %s", c.path, c.who, w.Code, w.Body, want)
		}
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: the Agent's Cache-Control is not passed on: %q", c.path, got)
		}
		if h := <-hits; h != (hit{c.who, agentPath, query}) {
			t.Fatalf("%s as %s reached %+v", c.path, c.who, h)
		}
		select {
		case h := <-hits:
			t.Fatalf("%s reached a second Agent: %+v", c.path, h)
		default:
		}
	}
	if n := audits(); n != before {
		t.Fatalf("the view wrote %d audit rows", n-before)
	}
}
