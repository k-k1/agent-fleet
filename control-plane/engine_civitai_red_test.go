package main

// The two levels of internal/engineadmin/civitai_red.go, and the one thing the Console cannot be trusted
// with: the search route admits a granted tenant_admin, so "the tab is not drawn" has to be
// backed by a refusal.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// offerCivitaiRed answers AF_ENGINE_CIVITAI_RED for one test. The variable and not the
// environment: it is read once at start, so setting the variable is what a deployment that
// offers the source looks like from here.
func offerCivitaiRed(t *testing.T, offered bool) {
	t.Helper()
	old := engineadmin.CivitaiRedOffered
	engineadmin.CivitaiRedOffered = offered
	t.Cleanup(func() { engineadmin.CivitaiRedOffered = old })
}

// 🔴 The refusal, not the hidden tab, is the gate: this route is reachable by a tenant_admin
// whose tenant was granted allow_engine_ingest, and by anything else that can POST.
func TestCivitaiRedSearchIsRefusedWhereItIsNotOffered(t *testing.T) {
	a, _, _ := engineModelAdminAPI(t)
	offerCivitaiRed(t, false)
	// Any request at all reaching the upstream is the failure this test exists to catch.
	asked := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()
	oldRed := modelsource.CivitaiRedBase
	modelsource.CivitaiRedBase = srv.URL
	defer func() { modelsource.CivitaiRedBase = oldRed }()

	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/admin/engines/search?kind=checkpoint",
		strings.NewReader(`{"q":"wai","source":"civitai-red"}`))
	a.BrowseSearch(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}})

	if rec.Code != http.StatusForbidden {
		t.Fatalf("search = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), errCodeEngineCivitaiRedOff) {
		t.Errorf("body = %s, want %s", rec.Body.String(), errCodeEngineCivitaiRedOff)
	}
	if asked {
		t.Error("the upstream was asked anyway — the refusal has to come before the search")
	}
}

// And where it IS offered the tab works exactly as before, `nsfw=true` and all.
func TestCivitaiRedSearchRunsWhereItIsOffered(t *testing.T) {
	a, _, _ := engineModelAdminAPI(t)
	offerCivitaiRed(t, true)
	asked := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.Query().Get("nsfw")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()
	oldRed := modelsource.CivitaiRedBase
	modelsource.CivitaiRedBase = srv.URL
	defer func() { modelsource.CivitaiRedBase = oldRed }()

	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/admin/engines/search?kind=checkpoint",
		strings.NewReader(`{"q":"wai","source":"civitai-red"}`))
	a.BrowseSearch(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}})

	if rec.Code != http.StatusOK {
		t.Fatalf("search = %d %s", rec.Code, rec.Body.String())
	}
	if asked != "true" {
		t.Errorf("nsfw = %q, want true", asked)
	}
}

// The Console reads the tab strip off the engine list, so that is where the gate has to show —
// on the route a granted tenant_admin may call, not only on the super_admin's switch.
func TestEngineListCarriesTheCatalogSources(t *testing.T) {
	st := testSettingsStore(t)
	reg, _ := newAdminTestRegistry(t, &engineTestECS{Desired: 0}, st)
	a := newEngineAdminAPI(&manager{store: st}, reg, st)

	for _, tc := range []struct {
		offered bool
		want    string
	}{
		{false, "hf,civitai"},
		{true, "hf,civitai,civitai-red"},
	} {
		offerCivitaiRed(t, tc.offered)
		rec := httptest.NewRecorder()
		a.Get(rec, httptest.NewRequest("GET", "/api/admin/engines", nil),
			engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}})
		var out struct {
			Sources []string `json:"catalog_sources"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got := strings.Join(out.Sources, ","); got != tc.want {
			t.Errorf("offered=%v: catalog_sources = %q, want %q", tc.offered, got, tc.want)
		}
	}
}

func TestCivitaiRedSwitchIsAuditedAndRefusedWhereUnavailable(t *testing.T) {
	st := testSettingsStore(t)
	reg, _ := newAdminTestRegistry(t, &engineTestECS{Desired: 0}, st)
	a := newEngineAdminAPI(&manager{store: st}, reg, st)
	put := func(body string) (int, engineadmin.CivitaiRedStatus) {
		t.Helper()
		rec := httptest.NewRecorder()
		a.PutCivitaiRed(rec, httptest.NewRequest("PUT", "/api/admin/engines/civitai-red",
			strings.NewReader(body)), store.Identity{ID: "u1"})
		var out engineadmin.CivitaiRedStatus
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// A deployment that was never given the feature has no switch to move, and the refusal says
	// so rather than writing a row nothing will ever read.
	offerCivitaiRed(t, false)
	if code, _ := put(`{"enabled":true}`); code != http.StatusConflict {
		t.Errorf("put where unavailable = %d, want 409", code)
	}
	if v, _ := st.GetSetting(t.Context(), engineadmin.CivitaiRedSetting); v != "" {
		t.Errorf("setting = %q, want nothing written", v)
	}

	offerCivitaiRed(t, true)
	if code, out := put(`{"enabled":false}`); code != http.StatusOK || out.Enabled || !out.Available {
		t.Fatalf("switch off = %d %+v", code, out)
	}
	rec := httptest.NewRecorder()
	a.GetCivitaiRed(rec, httptest.NewRequest("GET", "/api/admin/engines/civitai-red", nil),
		store.Identity{ID: "u1"})
	var status engineadmin.CivitaiRedStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !status.Available || status.Enabled {
		t.Errorf("status = %+v, want available and off", status)
	}
	if code, out := put(`{"enabled":true}`); code != http.StatusOK || !out.Enabled {
		t.Fatalf("switch on = %d %+v", code, out)
	}
	// false switches it off, so a body without the field must be refused rather than read as false.
	stored, _ := st.GetSetting(t.Context(), engineadmin.CivitaiRedSetting)
	for _, body := range []string{`{}`, `{"enabled":null}`} {
		if code, _ := put(body); code != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, want 400", body, code)
		}
		if v, _ := st.GetSetting(t.Context(), engineadmin.CivitaiRedSetting); v != stored {
			t.Fatalf("PUT %s changed the stored switch from %q to %q", body, stored, v)
		}
	}

	logs, err := st.ListAuditByTenant(t.Context(), "", 100)
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	var moves []string
	for _, l := range logs {
		if l.Action == "engine.civitai_red" {
			moves = append(moves, l.Target)
		}
	}
	// Both presses are on the record, and the refused one is not.
	if len(moves) != 2 {
		t.Fatalf("audited moves = %v, want the two that were allowed", moves)
	}
}
