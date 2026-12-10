package mcpx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
)

// publicMCP answers server/discover and tools/list to anyone and publishes no OAuth metadata.
func publicMCP(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var m struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		w.Header().Set("Content-Type", "application/json")
		result := map[string]any{"resultType": "complete", "tools": []map[string]any{{"name": "t"}}}
		if m.Method == "server/discover" {
			result = map[string]any{"resultType": "complete", "supportedVersions": []string{mcpreg.ProtocolVersion}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func catalogPost(body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	HandleServerCatalogCreate(w, httptest.NewRequest(http.MethodPost, "/mcp-servers/catalog", strings.NewReader(body)))
	return w
}

func catalogBody(url string) string {
	b, _ := json.Marshal(map[string]any{
		"def": map[string]any{"name": "from-catalog", "transport": "http", "url": url, "enabled": true,
			"headers": map[string]string{"X-Key": "secret-value"}},
		"ref": map[string]any{"registry": "https://registry.modelcontextprotocol.io", "name": "com.example/mcp",
			"version": "1.0.0", "remoteIndex": 0, "url": url},
	})
	return string(b)
}

// The add answers with the stored definition masked, the test and the hosts to allow; a refusal
// carries its code and the test the Control Plane shows the member.
func TestCatalogCreateRoute(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := publicMCP(t)

	w := catalogPost(catalogBody(srv.URL + "/mcp"))
	var ok struct {
		Server struct {
			ID         string            `json:"id"`
			Headers    map[string]string `json:"headers"`
			CatalogRef *struct {
				Name    string `json:"name"`
				NoOAuth bool   `json:"noOAuth"`
				AddedAt int64  `json:"addedAt"`
			} `json:"catalogRef"`
		} `json:"server"`
		Probe       mcpreg.ProbeResult `json:"probe"`
		EgressHosts []string           `json:"egressHosts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &ok); err != nil || w.Code != http.StatusOK {
		t.Fatalf("add = %d %s", w.Code, w.Body.String())
	}
	if ref := ok.Server.CatalogRef; ref == nil || ref.Name != "com.example/mcp" || !ref.NoOAuth || ref.AddedAt == 0 {
		t.Errorf("ref = %+v", ref)
	}
	if strings.Contains(w.Body.String(), "secret-value") || ok.Server.Headers["X-Key"] == "" {
		t.Errorf("the answer must carry the header masked: %v", ok.Server.Headers)
	}
	if !ok.Probe.OK || ok.Probe.OAuthCheck != mcpreg.OAuthCheckNone || len(ok.EgressHosts) != 1 || ok.EgressHosts[0] != "127.0.0.1" {
		t.Errorf("probe %+v egress %v", ok.Probe, ok.EgressHosts)
	}

	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusUnauthorized)
	}))
	t.Cleanup(down.Close)
	w = catalogPost(catalogBody(down.URL + "/mcp"))
	var refused struct {
		Error struct {
			Code  string              `json:"code"`
			Probe *mcpreg.ProbeResult `json:"probe"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &refused)
	if w.Code != http.StatusConflict || refused.Error.Code != mcpreg.CatalogErrProbe || refused.Error.Probe == nil ||
		refused.Error.Probe.OAuthCheck != mcpreg.OAuthCheckInconclusive {
		t.Errorf("inconclusive add = %d %s", w.Code, w.Body.String())
	}

	if w := catalogPost(`{"def":{"name":"x","transport":"http","url":"https://x.example/mcp"}}`); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), mcpreg.CatalogErrInvalid) {
		t.Errorf("no reference = %d %s", w.Code, w.Body.String())
	}

	r := httptest.NewRequest(http.MethodPost, "/mcp-servers/mcp-nope/catalog-issuer", strings.NewReader(`{"issuer":"https://as.example.com"}`))
	r.SetPathValue("id", "mcp-nope")
	w = httptest.NewRecorder()
	HandleCatalogIssuer(w, r)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "mcp_not_found") {
		t.Errorf("confirm on an unknown server = %d %s", w.Code, w.Body.String())
	}
}
