package main

// The operator's Hugging Face token registered from the Console (ADR 0072 decision 6 as
// revised, phase P5). What is pinned here is the part that has no second chance to be noticed:
// a panel that says "registered" while every ingest goes out anonymous, a "remove" that leaves
// a working token in the path the task reads, and a stack that was rebuilt under a registered
// token and now holds the sentinel.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginetoken"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginetoken/enginetokentest"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// hfTokenFixture is a deployment whose stack declares the secret (i.e. P5 or later), with a
// master key so the value is really sealed rather than degrading to plaintext.
func hfTokenFixture(t *testing.T) (*engineHfTokens, store.Store, *enginetokentest.Secrets) {
	t.Helper()
	st := testSettingsStore(t)
	master := sha256.Sum256([]byte("test-master"))
	m := &manager{store: st}
	m.master32 = master[:]
	m.custodian = newLocalCustodian(m.master32)
	sm := &enginetokentest.Secrets{}
	def := engineIngestDef{TaskDef: "af-ingest", Subnets: []string{"subnet-1"},
		TokenSecret: "arn:aws:secretsmanager:ap-northeast-1:1:secret:af-x-hf"}
	return newEngineHfTokens(def, st, m, sm), st, sm
}

// The gated verdict follows the DB, not the stack. Same deployment, same stack, same
// repository: registering a token turns the refusal into a start.
func TestGatedIngestFollowsTheRegisteredToken(t *testing.T) {
	a, _, st := engineModelAdminAPI(t)
	master := sha256.Sum256([]byte("test-master"))
	mgr := &manager{store: st}
	mgr.master32 = master[:]
	mgr.custodian = newLocalCustodian(mgr.master32)
	a.Store, a.Host = mgr.store, engineAdminCPOf(mgr)
	sm := &enginetokentest.Secrets{}
	def := engineIngestDef{TaskDef: "af-ingest", Subnets: []string{"subnet-1"}, SecurityGroups: []string{"sg-1"},
		TokenSecret: "arn:aws:secretsmanager:ap-northeast-1:1:secret:af-x-hf"}
	a.Reg.Ing = newEngineIngester(engineIngesterConfig{Def: def, Cluster: "c", ECS: &fakeIngestECS{Refuse: "not reached"},
		Store: st, Models: st, HF: newEngineHfTokens(def, st, mgr, sm)})

	gated := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"gated":"auto","cardData":{"license":"other"},"siblings":[
		  {"rfilename":"flux1-dev.safetensors","lfs":{"sha256":"` + strings.Repeat("b", 64) + `","size":100}}]}`))
	}))
	defer gated.Close()
	restore := modelsource.HFBase
	modelsource.HFBase = gated.URL
	defer func() { modelsource.HFBase = restore }()

	post := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		body := enginePressBody(t, a, "image", `{"id":"flux1-dev","kind":"checkpoint",
		  "license_accepted":true,"source":{"hf":{"repo":"black-forest-labs/FLUX.1-dev","file":"flux1-dev.safetensors"}}}`)
		r := httptest.NewRequest("POST", "/api/admin/engines/image/ingest", strings.NewReader(body))
		r.SetPathValue("key", "image")
		a.PostIngest(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}})
		return rec
	}

	rec := post()
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), errCodeIngestGatedNoToken) {
		t.Fatalf("without a token: %d %s, want a %s refusal before any task",
			rec.Code, rec.Body.String(), errCodeIngestGatedNoToken)
	}
	if sm.Count() != 0 {
		t.Error("a refused ingest still wrote to the secret")
	}

	if aerr := a.Reg.Ing.HFTokens().Set(context.Background(), "hf_secret_value", "admin1"); aerr != nil {
		t.Fatalf("set: %v", aerr.Message)
	}
	staged := sm.Count()
	rec = post()
	if strings.Contains(rec.Body.String(), errCodeIngestGatedNoToken) {
		t.Fatalf("still refused as gated after the token was registered: %s", rec.Body.String())
	}
	// It gets past the gate and fails for its own reason (this fixture's ECS refuses), which is
	// what proves the gate was the only thing in the way. On the way through it carried the
	// token into the secret AGAIN — the write is per ingest, not per registration.
	if sm.Count() != staged+1 || sm.Last() != "hf_secret_value" {
		t.Errorf("the ingest staged %d write(s) (last %q), want one write of the token",
			sm.Count()-staged, sm.Last())
	}
}

// errCodeOf digs the machine code out of the {"error":{"code":…}} envelope the API writes.
func errCodeOf(out map[string]any) string {
	if e, ok := out["error"].(map[string]any); ok {
		if c, ok := e["code"].(string); ok {
			return c
		}
	}
	return ""
}

// The routes: a token goes in, the panel can see THAT it is there and never what it is, and
// the delete takes it away. Through the handlers, because a set/clear that works and a route
// nobody wired look identical from the store.
func TestHfTokenRoutesRegisterAndRemove(t *testing.T) {
	a, _, st := engineModelAdminAPI(t)
	master := sha256.Sum256([]byte("test-master"))
	mgr := &manager{store: st}
	mgr.master32 = master[:]
	mgr.custodian = newLocalCustodian(mgr.master32)
	a.Store, a.Host = mgr.store, engineAdminCPOf(mgr)
	sm := &enginetokentest.Secrets{}
	def := engineIngestDef{TaskDef: "af-ingest", Subnets: []string{"subnet-1"},
		TokenSecret: "arn:aws:secretsmanager:ap-northeast-1:1:secret:af-x-hf"}
	a.Reg.Ing = newEngineIngester(engineIngesterConfig{Def: def, Cluster: "c", ECS: &fakeIngestECS{}, Store: st, Models: st,
		HF: newEngineHfTokens(def, st, mgr, sm)})

	call := func(method, body string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/api/admin/engines/hf-token", strings.NewReader(body))
		switch method {
		case "GET":
			a.GetHfToken(rec, r, store.Identity{ID: "u1"})
		case "PUT":
			a.PutHfToken(rec, r, store.Identity{ID: "u1"})
		case "DELETE":
			a.DeleteHfToken(rec, r, store.Identity{ID: "u1"})
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	if code, out := call("GET", ""); code != http.StatusOK || out["configured"] != false || out["available"] != true {
		t.Fatalf("GET before = %d %v", code, out)
	}
	if code, out := call("PUT", `{"token":"  hf_secret_value\n"}`); code != http.StatusOK || out["configured"] != true {
		t.Fatalf("PUT = %d %v", code, out)
	}
	// Trimmed on the way in: a trailing newline travels into the Authorization header and
	// earns a 401 that reads exactly like an unaccepted licence.
	if got := sm.Last(); got != "hf_secret_value" {
		t.Errorf("the secret holds %q — untrimmed", got)
	}
	// Sealed by the manager's own envelope, under this token's own key reference.
	if v, _ := st.GetSetting(t.Context(), engineHfTokenSetting); v == "" || strings.Contains(v, "hf_secret_value") {
		t.Errorf("the settings row is %q, want the token sealed", v)
	}
	if ref, _ := st.GetSetting(t.Context(), engineHfTokenRefSetting); ref != engineHfTokenKeyRef {
		t.Errorf("key ref = %q, want %q", ref, engineHfTokenKeyRef)
	}
	if code, out := call("GET", ""); code != http.StatusOK || out["updated_by"] != "u1" {
		t.Errorf("GET after = %d %v, want the actor recorded", code, out)
	}
	if _, out := call("GET", ""); out["token"] != nil {
		t.Error("a route answered with the token itself")
	}
	if code, out := call("DELETE", ""); code != http.StatusOK || out["configured"] != false {
		t.Fatalf("DELETE = %d %v", code, out)
	}
	if sm.Last() != enginetoken.HFSentinel {
		t.Errorf("after DELETE the secret holds %q", sm.Last())
	}
	// An empty token is a mistake, not a removal: the delete route is how a token goes away.
	code, out := call("PUT", `{"token":"   "}`)
	if code != http.StatusBadRequest || !strings.Contains(errCodeOf(out), errCodeHfTokenEmpty) {
		t.Errorf("PUT with an empty token = %d %v", code, out)
	}
}

// A deployment without the manager's envelope hands internal/enginetoken no sealer at all, not
// a wrapper around nothing.
func TestEngineTokensWithoutASealerAreUnavailable(t *testing.T) {
	st := testSettingsStore(t)
	def := engineIngestDef{TokenSecret: "arn-hf", CivitaiTokenSecret: "arn-civitai"}
	if newEngineHfTokens(def, st, nil, &enginetokentest.Secrets{}).Available() ||
		newEngineCivitaiTokens(def, st, nil, &enginetokentest.Secrets{}).Available() {
		t.Error("a deployment that cannot seal says it can keep a token")
	}
}
