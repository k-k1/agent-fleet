package main

import (
	"context"
	"encoding/json"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagesvc"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

const modelInfoCatalogFixture = `{
 "openai": {"models": {
   "gpt-6-luna": {"release_date": "2026-09-22", "limit": {"context": 1050000, "output": 128000},
                  "cost": {"input": 0.1, "output": 0.5, "cache_read": 0.01}},
   "gpt-5.5":    {"release_date": "2026-04-23", "cost": {"input": 5, "output": 30}},
   "gpt-4o-mini": {"status": "deprecated", "cost": {"input": 0.15, "output": 0.6}},
   "gpt-5":      {"cost": {"input": 1.25, "output": 10}}
 }},
 "opencode": {"models": {
   "glm-5":     {"limit": {"context": 204800}, "cost": {"input": 1, "output": 3.2}},
   "hy3-free":  {"cost": {"input": 0, "output": 0, "cache_read": 0}},
   "ling-flash": {"release_date": "2026-08-27", "limit": {"context": 262144}, "status": "deprecated"}
 }},
 "zhipuai": {"models": {
   "glm-5":     {"cost": {"input": 0.6, "output": 2.2}}
 }},
 "anthropic": {"models": {
   "claude-opus-4-8": {"release_date": "2026-05-28", "limit": {"context": 1000000}, "cost": {"input": 5, "output": 25}},
   "opus":            {"cost": {"input": 99, "output": 99}}
 }},
 "google": {"models": {
   "gemini-3.8-flash": {"limit": {"context": 1048576}, "cost": {"input": 0.75, "output": 3.75}}
 }}
}`

func TestResolveModelInfo(t *testing.T) {
	usagesvc.UseIsolatedUsageDir(t)
	usagesvc.UseUsageCatalog(t, modelInfoCatalogFixture)
	codex.SetRetiringForTest(t, map[string]agents.ModelRetiring{
		"gpt-5.5": {At: "2026-10-14T19:00:00Z", Successor: "gpt-5.6-sol"},
	})

	cases := []struct {
		kind, id string
		want     *agents.ModelInfo
	}{
		{session.KindCodex, "gpt-6-luna", &agents.ModelInfo{
			Price: &agents.ModelPrice{In: 0.1, Out: 0.5, CacheRead: ptr(0.01)}, PriceFrom: "openai",
			Context: 1050000, Released: "2026-09-22",
		}},
		{session.KindCodex, "gpt-5.5", &agents.ModelInfo{
			Price: &agents.ModelPrice{In: 5, Out: 30}, PriceFrom: "openai", Released: "2026-04-23",
			Retiring: &agents.ModelRetiring{At: "2026-10-14T19:00:00Z", Successor: "gpt-5.6-sol"},
		}},
		{session.KindCodex, "gpt-4o-mini", &agents.ModelInfo{
			Price: &agents.ModelPrice{In: 0.15, Out: 0.6}, PriceFrom: "openai", Deprecated: true,
		}},
		{session.KindCodex, "gpt-unknown", nil},
		// opencode is priced at the gateway it is billed through, not the maker's own price.
		{session.KindOpencode, "opencode-go/glm-5", &agents.ModelInfo{
			Price: &agents.ModelPrice{In: 1, Out: 3.2}, PriceFrom: "opencode", Context: 204800,
		}},
		// A free model is a real $0, not "unknown" — its stated free cache read included.
		{session.KindOpencode, "opencode/hy3-free", &agents.ModelInfo{
			Price: &agents.ModelPrice{CacheRead: ptr(0)}, PriceFrom: "opencode",
		}},
		// Upstream has not priced it, but still states its window, date and status.
		{session.KindOpencode, "opencode/ling-flash", &agents.ModelInfo{
			Context: 262144, Released: "2026-08-27", Deprecated: true,
		}},
		// Not on the gateway: another provider's price is not what opencode bills.
		{session.KindOpencode, "opencode/claude-opus-4-8", nil},
		// agy's effort variants and display names land on the base model.
		{session.KindAgy, "Gemini 3.8 Flash (Low)", &agents.ModelInfo{
			Price: &agents.ModelPrice{In: 0.75, Out: 3.75}, PriceFrom: "google", Context: 1048576,
		}},
		// A registered full claude id is looked up; a tier alias never is, even when some
		// catalog row happens to carry that name.
		{session.KindClaude, "claude-opus-4-8", &agents.ModelInfo{
			Price: &agents.ModelPrice{In: 5, Out: 25}, PriceFrom: "anthropic", Context: 1000000, Released: "2026-05-28",
		}},
		{session.KindClaude, "opus", nil},
		// No price source: the fallback providers would otherwise answer for these.
		{session.KindCursor, "gpt-5", nil},
		{session.KindMuse, "gpt-5", nil},
		{session.KindLcpp, "gpt-5", nil},
		{session.KindCodex, "", nil},
	}
	for _, c := range cases {
		if got := resolveModelInfo(c.kind, c.id); !reflect.DeepEqual(got, c.want) {
			gj, _ := json.Marshal(got)
			wj, _ := json.Marshal(c.want)
			t.Errorf("resolveModelInfo(%s, %q) = %s, want %s", c.kind, c.id, gj, wj)
		}
	}
}

func ptr(v float64) *float64 { return &v }

// The lists come from each kind's cache; an ?info=1 answer must not write into them, or every
// later answer (MCP list_models included) carries Info too.
func TestWithModelDetailLeavesTheCachedListAlone(t *testing.T) {
	usagesvc.UseIsolatedUsageDir(t)
	usagesvc.UseUsageCatalog(t, modelInfoCatalogFixture)
	cached := []agents.ModelChoice{{ID: "gpt-6-luna", Label: "GPT-6 Luna"}}
	if got := withModelDetail(session.KindCodex, cached, true); got[0].Info == nil {
		t.Fatal("?info=1 answer carries no info")
	}
	if cached[0].Info != nil || cached[0].Provider != "" {
		t.Fatalf("the cached list was written into: %+v", cached[0])
	}
	if got := withModelDetail(session.KindCodex, cached, false); got[0].Info != nil {
		t.Fatalf("an answer without ?info=1 carries info: %+v", got[0].Info)
	}
}

// Info is served only on ?info=1: MCP list_models reads the same route and must not grow.
func TestAgentModelsInfoOnRequest(t *testing.T) {
	usagesvc.UseIsolatedUsageDir(t)
	usagesvc.UseUsageCatalog(t, modelInfoCatalogFixture)
	writeUIPrefs(t, `{"hiddenModels":{},"claudeCustomModels":["claude-opus-4-8"]}`)
	read := func(query string) map[string]json.RawMessage {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/agents/claude/models"+query, nil)
		req.SetPathValue("kind", "claude")
		rec := httptest.NewRecorder()
		handleAgentModels(rec, req)
		var got struct {
			Models []struct {
				ID   string          `json:"id"`
				Info json.RawMessage `json:"info"`
			} `json:"models"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s: %v", rec.Body.String(), err)
		}
		out := map[string]json.RawMessage{}
		for _, m := range got.Models {
			out[m.ID] = m.Info
		}
		return out
	}
	for id, info := range read("") {
		if info != nil {
			t.Errorf("without ?info=1, %s carries info %s", id, info)
		}
	}
	got := read("?info=1&custom=" + url.QueryEscape(`["claude-opus-4-8"]`))
	if got["claude-opus-4-8"] == nil {
		t.Errorf("?info=1: the registered model has no info (%v)", got)
	}
	if got["opus"] != nil {
		t.Errorf("?info=1: the alias opus carries info %s", got["opus"])
	}
}

// The launch hint's "retiring" must be the picker's: a model the CLI lists without an upgrade
// notice but models.dev marks deprecated is retiring in both, through the production wiring.
func TestLaunchHintRetiringMatchesThePicker(t *testing.T) {
	writeUIPrefs(t, `{"hiddenModels":{}}`)
	usagesvc.UseUsageCatalog(t, modelInfoCatalogFixture)
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	const models = `[{"slug":"gpt-4o-mini","visibility":"list","priority":1},{"slug":"gpt-6-luna","visibility":"list","priority":2}]`
	codex.SetCatalogCommandForTest(t, func(context.Context) ([]byte, error) {
		return []byte(`{"models":` + models + `}`), nil
	})
	// Codex's cache of a fetch made now, after the config below is saved.
	fetch := func() {
		cache := `{"fetched_at":"` + time.Now().UTC().Format(time.RFC3339Nano) + `","client_version":"0.177.4","identity":"id","models":` + models + `}`
		if err := os.WriteFile(filepath.Join(codexHome, "models_cache.json"), []byte(cache), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fetch()

	req := httptest.NewRequest(http.MethodGet, "/agents/codex/models?info=1", nil)
	req.SetPathValue("kind", "codex")
	rec := httptest.NewRecorder()
	handleAgentModels(rec, req)
	var picker struct {
		Models []agents.ModelChoice `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &picker); err != nil {
		t.Fatal(err)
	}
	pickerRetiring := map[string]bool{}
	for _, m := range picker.Models {
		pickerRetiring[m.ID] = m.Info != nil && (m.Info.Deprecated || m.Info.Retiring != nil)
	}

	for _, id := range []string{"gpt-4o-mini", "gpt-6-luna"} {
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("model = '"+id+"'\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		fetch()
		rec := httptest.NewRecorder()
		codex.HandleLaunchDefaultsGet(rec, httptest.NewRequest(http.MethodGet, "/codex/launch-defaults?check=1", nil))
		var hint struct {
			ModelCatalog *struct{ Listed, Retiring bool } `json:"modelCatalog"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &hint); err != nil || hint.ModelCatalog == nil {
			t.Fatalf("%s: launch-defaults = %d %s", id, rec.Code, rec.Body)
		}
		if !hint.ModelCatalog.Listed || hint.ModelCatalog.Retiring != pickerRetiring[id] {
			t.Errorf("%s: hint = %+v, picker retiring = %v", id, *hint.ModelCatalog, pickerRetiring[id])
		}
	}
	if !pickerRetiring["gpt-4o-mini"] || pickerRetiring["gpt-6-luna"] {
		t.Fatalf("picker retiring = %v; the fixture must mark only gpt-4o-mini", pickerRetiring)
	}
}
