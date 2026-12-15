package sessionx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/opencode"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// plantWholeCatalogs makes codex's and opencode's catalogs the ones of plantCatalogs, vouched for
// while *ok is true.
func plantWholeCatalogs(p *createProbe) (ok *bool) {
	plantCatalogs(p)
	ok = new(bool)
	*ok = true
	prevCodex, prevOpencode := codexFreshCatalogFn, opencodeWholeModelsFn
	codexFreshCatalogFn = func(context.Context) (codex.CatalogSnapshot, bool) {
		return codex.CatalogSnapshot{List: codexModelsFn()}, *ok
	}
	opencodeWholeModelsFn = func() ([]string, bool) { return opencodeModelsFn(), *ok }
	p.t.Cleanup(func() { codexFreshCatalogFn, opencodeWholeModelsFn = prevCodex, prevOpencode })
	return ok
}

func TestCheckModelFits(t *testing.T) {
	p := newCreateProbe(t)
	ok := plantWholeCatalogs(p)
	writeHiddenModelsPref(t, `{"codex":["gpt-5.5"],"claude":["haiku"]}`)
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
