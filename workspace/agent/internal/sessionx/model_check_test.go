package sessionx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/opencode"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// plantWholeCatalogs makes codex's and opencode's catalogs the ones of plantCatalogs, vouched for
// while *ok is true. The create's caches hold nothing.
func plantWholeCatalogs(p *createProbe) (ok *bool) {
	plantCatalogs(p)
	ok = new(bool)
	*ok = true
	prevCodex, prevOpencode := codexFreshCatalogFn, opencodeWholeModelsFn
	prevHeldCodex, prevHeldOpencode := codexHeldModelsFn, opencodeHeldModelsFn
	codexHeldModelsFn = func() ([]agents.ModelChoice, bool, bool) { return nil, false, true }
	opencodeHeldModelsFn = func() ([]string, bool, bool) { return nil, false, true }
	codexFreshCatalogFn = func(context.Context) (codex.CatalogSnapshot, bool) {
		return codex.CatalogSnapshot{List: codexModelsFn()}, *ok
	}
	opencodeWholeModelsFn = func(context.Context) (opencode.WholeCatalog, bool) {
		return opencode.WholeCatalog{IDs: opencodeModelsFn(), Retired: map[string]bool{"opencode/old-free": true}}, *ok
	}
	p.t.Cleanup(func() {
		codexFreshCatalogFn, opencodeWholeModelsFn = prevCodex, prevOpencode
		codexHeldModelsFn, opencodeHeldModelsFn = prevHeldCodex, prevHeldOpencode
	})
	return ok
}

func TestCheckModelFits(t *testing.T) {
	p := newCreateProbe(t)
	ok := plantWholeCatalogs(p)
	writeHiddenModelsPref(t, `{"codex":["gpt-5.5"],"claude":["haiku"],"grok":["private-model"]}`)
	for _, tc := range []struct {
		name, kind, model, route string
		code                     string // "" = not refused
	}{
		{"another kind's model", session.KindCodex, "opus", "", "bad_model"},
		{"a listed id", session.KindCodex, "gpt-5.6-sol", "", ""},
		{"a short name of a listed id", session.KindCodex, "sol", "", ""},
		{"no model", session.KindCodex, " ", "", ""},
		{"a model the member turned off", session.KindCodex, "gpt-5.5", "", "model_hidden"},
		{"opencode, another kind's model", session.KindOpencode, "opus", "", "bad_model"},
		{"opencode, a listed id", session.KindOpencode, "opencode/grok-code", "", ""},
		{"opencode, a retired id", session.KindOpencode, "opencode/old-free", "", "bad_model"},
		{"a route that owns its models", session.KindOpencode, "amazon-bedrock/x", opencode.RouteBedrock, ""},
		{"a kind whose create takes any model", session.KindClaude, "gpt-5.6-sol", "", ""},
		{"a model turned off on such a kind", session.KindClaude, "haiku", "", "model_hidden"},
		{"a Grok ID outside the current catalogue", session.KindGrok, "custom-model", "", ""},
		{"a hidden Grok ID", session.KindGrok, "private-model", "", "model_hidden"},
		{"copilot's scraped list is no verdict", session.KindCopilot, "opus-9", "", ""},
		{"an unknown kind", "nope", "opus", "", ""},
	} {
		got := checkModelFits(context.Background(), tc.kind, tc.model, tc.route)
		if got.Refused != (tc.code != "") || got.Code != tc.code || (got.Message != "") != got.Refused {
			t.Errorf("%s: got %+v, want code %q", tc.name, got, tc.code)
		}
	}
	if got := checkModelFits(context.Background(), session.KindOpencode, "opencode/old-free", ""); !strings.Contains(got.Message, "提供終了") {
		t.Errorf("a retired id got the typo wording: %q", got.Message)
	}
	// A catalog that cannot be vouched for (signed out, offline, a serve still booting) is no verdict.
	*ok = false
	for _, kind := range []string{session.KindCodex, session.KindOpencode} {
		if got := checkModelFits(context.Background(), kind, "opus", ""); got.Refused {
			t.Errorf("%s: refused from a catalog that is not known to be whole: %+v", kind, got)
		}
	}
}

// The create reads a list cached for a minute, so for that long it takes a model a newer list
// refuses. The check does not refuse what a create made now would accept.
func TestCheckModelFitsWhatACreateStillAccepts(t *testing.T) {
	p := newCreateProbe(t)
	plantWholeCatalogs(p)
	writeHiddenModelsPref(t, `{"codex":["gpt-hidden"],"opencode":["gpt-hidden"]}`)
	sol := agents.ModelChoice{ID: "gpt-5.6-sol", Label: "GPT-5.6 Sol"}
	codexFreshCatalogFn = func(context.Context) (codex.CatalogSnapshot, bool) {
		return codex.CatalogSnapshot{List: []agents.ModelChoice{sol, {ID: "gpt-6-sol", Label: "GPT-6 Sol"}}}, true
	}
	opencodeWholeModelsFn = func(context.Context) (opencode.WholeCatalog, bool) {
		return opencode.WholeCatalog{IDs: []string{"opencode/grok-code"}}, true
	}
	for _, tc := range []struct {
		name    string
		cached  []string
		held    bool
		known   bool
		refused bool
	}{
		{"nothing cached", nil, false, true, true},
		{"the cached list takes it", []string{"gpt-5.6-sol"}, true, true, false},
		{"the cached list refuses it too", []string{"gpt-9"}, true, true, true},
		// An empty list lets the create pass any model.
		{"an empty cached list", nil, true, true, false},
		{"a cached list of hidden models", []string{"gpt-hidden"}, true, true, false},
		{"the cache is being read", nil, false, false, false},
	} {
		codexHeldModelsFn = func() ([]agents.ModelChoice, bool, bool) { return modelIDChoices(tc.cached), tc.held, tc.known }
		opencodeHeldModelsFn = func() ([]string, bool, bool) { return tc.cached, tc.held, tc.known }
		if got := checkModelFits(context.Background(), session.KindCodex, "sol", ""); got.Refused != tc.refused {
			t.Errorf("codex, %s: %+v, want refused %v", tc.name, got, tc.refused)
		}
		if got := checkModelFits(context.Background(), session.KindOpencode, "gpt-5.6-sol", ""); got.Refused != tc.refused {
			t.Errorf("opencode, %s: %+v, want refused %v", tc.name, got, tc.refused)
		}
	}
}

// A member whose default route owns its models is not judged by the kind's catalog.
func TestCheckModelFitsDefaultRoute(t *testing.T) {
	p := newCreateProbe(t)
	plantWholeCatalogs(p)
	writeUIPrefs(t, `{"agentLaunchDefaults":{"opencode":{"route":{"route":"bedrock","connection":"p@us-east-1"}}}}`)
	if got := checkModelFits(context.Background(), session.KindOpencode, "amazon-bedrock/x", ""); got.Refused {
		t.Errorf("refused a model of the default route: %+v", got)
	}
}

// Every refusal of the check is one the create gives too, with the same code and message.
func TestModelCheckAgreesWithCreate(t *testing.T) {
	p := newCreateProbe(t)
	plantWholeCatalogs(p)
	writeHiddenModelsPref(t, `{"codex":["gpt-5.5"]}`)
	refused := 0
	for kind := range wholeCatalogs {
		if _, ok := liveCatalogs[kind]; !ok {
			t.Errorf("%s has a whole catalog and no live one: its create checks nothing", kind)
		}
		for _, model := range []string{"opus", "sol", "gpt-5.5", "gpt-5.6-sol", "opencode/big-pickle", "opencode/old-free"} {
			rec := httptest.NewRecorder()
			passed := (&createRun{w: rec, r: httptest.NewRequest(http.MethodPost, "/sessions", nil),
				req: &CreateReq{Kind: kind, Model: model}}).checkModel()
			got := checkModelFits(context.Background(), kind, model, "")
			if got.Refused == passed {
				t.Errorf("%s %s: check %+v, create passed=%v %s", kind, model, got, passed, rec.Body.String())
			}
			if got.Refused {
				refused++
				var e struct {
					Error struct{ Code, Message string }
				}
				if json.Unmarshal(rec.Body.Bytes(), &e) != nil || e.Error.Code != got.Code || e.Error.Message != got.Message {
					t.Errorf("%s %s: check %+v, create %s", kind, model, got, rec.Body.String())
				}
			}
		}
	}
	if refused == 0 {
		t.Fatal("nothing was refused; the comparison proves nothing")
	}
}

func TestHandleModelCheck(t *testing.T) {
	p := newCreateProbe(t)
	plantWholeCatalogs(p)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /agents/{kind}/models/check", HandleModelCheck)
	for path, want := range map[string]string{
		"/agents/codex/models/check?model=sol":                   `{"refused":false}`,
		"/agents/codex/models/check?model=opus":                  `{"refused":true,"code":"bad_model","message":`,
		"/agents/opencode/models/check?model=opus&route=bedrock": `{"refused":false}`,
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || !strings.HasPrefix(strings.TrimSpace(rec.Body.String()), want) {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
}
