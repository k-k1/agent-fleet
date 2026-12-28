package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginedial"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The HTTP route: a borrowed (remote) row's catalogue is somebody else's read-only mirror, and
// there is nothing on THIS deployment's network to discover behind it (ADR 0079 decision 7,
// ADR 0082 decision 7).
func TestDiscoverModelsRouteRefusesABorrowedRow(t *testing.T) {
	e := &engineRuntimeState{Def: engineDef{
		Key: "image", API: engineAPIImages, Provider: "comfy",
		Lifecycle: engineLifecycleRemote, URL: "https://far.invalid",
	}}
	st := testSettingsStore(t)
	e.Catalog = newEngineCatalog(st, "image")
	reg := &engineRegistry{ByKey: map[string]*engineRuntimeState{"image": e}}
	a := newEngineAdminAPI(&manager{store: st}, reg, st)

	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/admin/engines/image/discover", nil)
	r.SetPathValue("key", "image")
	a.DiscoverModelsGrant(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}, Super: true})

	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), errCodeEngineNotOurs) {
		t.Fatalf("discover on a borrowed row = %d (%s), want 400 %s", rec.Code, rec.Body.String(), errCodeEngineNotOurs)
	}
}

// A row this button was never for — here, a managed (in-stack) comfy engine rather than an
// external one — is refused rather than dialled: probing it must never be the thing that wakes
// a GPU role (ADR 0082 decision 7).
func TestDiscoverModelsRouteRefusesAManagedRow(t *testing.T) {
	e := newTestComfyEngine(t, "http://127.0.0.1:1", &engineTestECS{})
	st := testSettingsStore(t)
	e.Settings, e.Catalog = st, newEngineCatalog(st, "image")
	reg := &engineRegistry{ByKey: map[string]*engineRuntimeState{"image": e}}
	a := newEngineAdminAPI(&manager{store: st}, reg, st)

	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/admin/engines/image/discover", nil)
	r.SetPathValue("key", "image")
	a.DiscoverModelsGrant(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}, Super: true})

	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), errCodeEngineDiscoverUnsupported) {
		t.Fatalf("discover on a managed row = %d (%s), want 400 %s", rec.Code, rec.Body.String(), errCodeEngineDiscoverUnsupported)
	}
}

// The route end to end, on an external row that answers: what the button gets back is exactly
// what the probe answers, on the wire.
func TestDiscoverModelsRouteSucceedsOnAnExternalComfyRow(t *testing.T) {
	up := fakeComfyObjectInfo(t, map[string][]string{
		"CheckpointLoaderSimple": {"flux1-dev.safetensors"},
		"LoraLoader":             {},
		"VAELoader":              {},
	})
	defer up.Close()

	e := newTestExternalComfyEngine(up.URL)
	st := testSettingsStore(t)
	e.Catalog = newEngineCatalog(st, "comfy-lan")
	reg := &engineRegistry{ByKey: map[string]*engineRuntimeState{"comfy-lan": e}}
	a := newEngineAdminAPI(&manager{store: st}, reg, st)

	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/admin/engines/comfy-lan/discover", nil)
	r.SetPathValue("key", "comfy-lan")
	a.DiscoverModelsGrant(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}, Super: true})

	if rec.Code != http.StatusOK {
		t.Fatalf("discover on an external row = %d (%s)", rec.Code, rec.Body.String())
	}
	var out enginedial.Candidates
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	if len(out.Checkpoints) != 1 || out.Checkpoints[0].Name != "flux1-dev.safetensors" {
		t.Fatalf("checkpoints = %#v", out.Checkpoints)
	}
	if out.Checkpoints[0].BaseModelSuggest != "flux1" {
		t.Errorf("BaseModelSuggest = %q, want flux1", out.Checkpoints[0].BaseModelSuggest)
	}
}
