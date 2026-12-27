package main

// The operator's Civitai token registered from the Console, the same shape as the Hugging Face
// token (engine_hf_token_test.go) and pinned for the same reasons: a panel that says
// "registered" while every ingest goes out anonymous, a "remove" that leaves a working token in
// the path the task reads, and the two tokens' secrets never crossing.

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/enginetoken"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginetoken/enginetokentest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// civitaiTokenFixture is a deployment whose stack declares the secret, with a master key so the
// value is really sealed rather than degrading to plaintext.
func civitaiTokenFixture(t *testing.T) (*engineCivitaiTokens, store.Store, *enginetokentest.Secrets) {
	t.Helper()
	st := testSettingsStore(t)
	master := sha256.Sum256([]byte("test-master"))
	m := &manager{store: st}
	m.master32 = master[:]
	m.custodian = newLocalCustodian(m.master32)
	sm := &enginetokentest.Secrets{}
	def := engineIngestDef{TaskDef: "af-ingest", Subnets: []string{"subnet-1"},
		CivitaiTokenSecret: "arn:aws:secretsmanager:ap-northeast-1:1:secret:af-x-civitai"}
	return newEngineCivitaiTokens(def, st, m, sm), st, sm
}

// errCodeOf is declared in engine_hf_token_test.go and shared by this file.

// The routes: a token goes in, the panel can see THAT it is there and never what it is, and the
// delete takes it away — through the handlers, the same coverage engine_hf_token_test.go gives
// the Hugging Face routes.
func TestCivitaiTokenRoutesRegisterAndRemove(t *testing.T) {
	a, _, st := engineModelAdminAPI(t)
	master := sha256.Sum256([]byte("test-master"))
	mgr := &manager{store: st}
	mgr.master32 = master[:]
	mgr.custodian = newLocalCustodian(mgr.master32)
	a.Store, a.Host = mgr.store, engineAdminCPOf(mgr)
	sm := &enginetokentest.Secrets{}
	def := engineIngestDef{TaskDef: "af-ingest", Subnets: []string{"subnet-1"},
		CivitaiTokenSecret: "arn:aws:secretsmanager:ap-northeast-1:1:secret:af-x-civitai"}
	a.Reg.Ing = newEngineIngester(engineIngesterConfig{Def: def, Cluster: "c", ECS: &fakeIngestECS{}, Store: st, Models: st,
		Civitai: newEngineCivitaiTokens(def, st, mgr, sm)})

	call := func(method, body string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/api/admin/engines/civitai-token", strings.NewReader(body))
		switch method {
		case "GET":
			a.GetCivitaiToken(rec, r, store.Identity{ID: "u1"})
		case "PUT":
			a.PutCivitaiToken(rec, r, store.Identity{ID: "u1"})
		case "DELETE":
			a.DeleteCivitaiToken(rec, r, store.Identity{ID: "u1"})
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	if code, out := call("GET", ""); code != http.StatusOK || out["configured"] != false || out["available"] != true {
		t.Fatalf("GET before = %d %v", code, out)
	}
	if code, out := call("PUT", `{"token":"  civitai_secret_value\n"}`); code != http.StatusOK || out["configured"] != true {
		t.Fatalf("PUT = %d %v", code, out)
	}
	if got := sm.Last(); got != "civitai_secret_value" {
		t.Errorf("the secret holds %q — untrimmed", got)
	}
	// Sealed by the manager's own envelope, under this token's own key reference.
	if v, _ := st.GetSetting(t.Context(), engineCivitaiTokenSetting); v == "" || strings.Contains(v, "civitai_secret_value") {
		t.Errorf("the settings row is %q, want the token sealed", v)
	}
	if ref, _ := st.GetSetting(t.Context(), engineCivitaiTokenRefSetting); ref != engineCivitaiTokenKeyRef {
		t.Errorf("key ref = %q, want %q", ref, engineCivitaiTokenKeyRef)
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
	if sm.Last() != enginetoken.CivitaiSentinel {
		t.Errorf("after DELETE the secret holds %q", sm.Last())
	}
	code, out := call("PUT", `{"token":"   "}`)
	if code != http.StatusBadRequest || !strings.Contains(errCodeOf(out), errCodeCivitaiTokenEmpty) {
		t.Errorf("PUT with an empty token = %d %v", code, out)
	}
}
