package main

// What only the real route table can show for the MCP catalog routes (ADR 0150 decision 5):
// routes.go wraps both in memberorigin.Require, so AGENT_TOKEN, which every session's shell
// holds, is not enough to store a catalog reference or to move a definition's issuer.

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin/memberorigintest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

var mcpCatalogRoutes = map[string]string{
	"/mcp-servers/catalog":        `{"def":{"name":"x","transport":"http","url":"https://mcp.example.com/mcp"}}`,
	"/mcp-servers/catalog-issuer": `{"id":"mcp-0123456789abcdef","issuer":"https://as.example.com"}`,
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

// The Control Plane reads the catalog add's answer up to the bound the Agent keeps it within: a
// smaller read would cut a stored definition's answer short.
func TestCatalogAnswerBoundMatchesTheCP(t *testing.T) {
	src, err := os.ReadFile("../../control-plane/internal/mcpcatalogsrv/agent_calls.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^const AddAnswerMax = (\d+) << (\d+)$`).FindSubmatch(src)
	if m == nil {
		t.Fatal("AddAnswerMax not found in control-plane/internal/mcpcatalogsrv/agent_calls.go")
	}
	n, _ := strconv.Atoi(string(m[1]))
	shift, _ := strconv.Atoi(string(m[2]))
	if n<<shift != mcpx.CatalogAddMaxAnswer {
		t.Errorf("the CP reads %d bytes, the Agent answers up to %d", n<<shift, mcpx.CatalogAddMaxAnswer)
	}
}

// The catalog's refusal codes reach the Console verbatim through the Control Plane, so each has a
// catalogue entry: without one a Japanese Console shows the English fallback. Read from the
// constants, so a new code is covered the day it lands.
func TestCatalogErrCodesHaveConsoleCatalogEntry(t *testing.T) {
	src, err := os.ReadFile("internal/mcpreg/catalog.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\s+(?:CatalogErr\w+|OAuthErr(?:Catalog|NotCatalog)\w*)\s*=\s*"([a-z_]+)"`).FindAllSubmatch(src, -1)
	if len(m) < 8 {
		t.Fatalf("read %d catalog codes from internal/mcpreg/catalog.go: the scan is broken", len(m))
	}
	catalog := consoleCatalog(t, "ja")
	for _, c := range m {
		if code := string(c[1]); !consoleCatalogHasKey(catalog, "err."+code) {
			t.Errorf("the catalog emits %q but the Console catalogue has no \"err.%s\"", code, code)
		}
	}
}
