package main

// What only the real route table can show for the MCP catalog routes (ADR 0150 decision 5):
// routes.go wraps both in memberorigin.Require, so AGENT_TOKEN, which every session's shell
// holds, is not enough to store a catalog reference or to move a definition's issuer.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin/memberorigintest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

var mcpCatalogRoutes = map[string]string{
	"/mcp-servers/catalog":                             `{"def":{"name":"x","transport":"http","url":"https://mcp.example.com/mcp"}}`,
	"/mcp-servers/mcp-0123456789abcdef/catalog-issuer": `{"issuer":"https://as.example.com"}`,
}

func catalogRouteReq(p, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, p, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer agent-token")
	r.Header.Set("Content-Type", "application/json")
	return r
}

func TestMCPCatalogRoutesRequireTheMark(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGENT_TOKEN", "agent-token")
	s := memberorigintest.Install(t)
	h := httpx.RequireToken(buildMux())
	for p, body := range mcpCatalogRoutes {
		r := catalogRouteReq(p, body)
		r.Header.Set("X-AF-Relay", "cp")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), memberorigin.CodeRequired) {
			t.Errorf("%s with AGENT_TOKEN alone: %d %s", p, w.Code, w.Body)
		}

		// Past the wrapper, the handler answers: an add without a reference is not a catalog add,
		// and the confirmation names a server that does not exist.
		r = catalogRouteReq(p, body)
		s.Sign(r, []byte(body))
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest && w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "member_origin") {
			t.Errorf("%s with a mark: %d %s", p, w.Code, w.Body)
		}
	}
	if st, _ := secrets.Load(); len(st.MCP) != 0 {
		t.Errorf("stored %+v", st.MCP)
	}
}
