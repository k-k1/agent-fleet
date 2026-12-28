package main

// The GPU ladder on the admin routes (ADR 0074). The start gate behind it is pinned in
// internal/enginerun/class_test.go.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// --- the admin routes ----------------------------------------------------------------

func classAdminAPI(t *testing.T, e *engineRuntimeState, st store.Store) engineadmin.Panel {
	t.Helper()
	reg := &engineRegistry{ByKey: map[string]*engineRuntimeState{"image": e}}
	return newEngineAdminAPI(&manager{store: st}, reg, st)
}

func putClass(t *testing.T, a engineadmin.Panel, body string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("PUT", "/api/admin/engines/image/class", strings.NewReader(body))
	r.SetPathValue("key", "image")
	a.PutClass(rec, r, store.Identity{ID: "u1"})
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestPutClassStoresTheChoice(t *testing.T) {
	st := testSettingsStore(t)
	f := &fakeFleet{}
	api := &engineTestECS{Instance: "engine-image", InstanceType: "g6.xlarge"}
	e := newClassTestEngine(t, api, f, "l4|L4|21000|g6.xlarge|4-8|15000-65536;l40s|L40S 48GB|44000|g6e.xlarge|4-8|30000-65536", st)
	a := classAdminAPI(t, e, st)

	code, out := putClass(t, a, `{"class":"l40s"}`)
	if code != http.StatusOK {
		t.Fatalf("put = %d (%v)", code, out)
	}
	if v, _ := st.GetSetting(t.Context(), engineClassSettingKey("image")); v != "l40s" {
		t.Fatalf("stored class = %q — the stored setting is what wins over the stack", v)
	}
	// 🔴 Nothing was bought and nothing was declared to AWS (ADR 0077 decision 8): the stored id
	// IS the declaration, and it reaches hardware at the next purchase. Under ADR 0074 this line
	// was a `UpdateCapacityProvider`, and a failure of it left the picker showing a card nothing
	// held.
	if f.Writes() != 0 {
		t.Errorf("%d EC2 write(s) for a stored choice, want none", f.Writes())
	}
	// A box of the old rung is up, so the change has not reached anything yet and the panel has
	// to say so rather than reporting success.
	if out["class_replace_pending"] != true {
		t.Errorf("class_replace_pending = %v while a %s box is running", out["class_replace_pending"], api.InstanceType)
	}
	if cls, _ := out["class"].(map[string]any); cls == nil || cls["id"] != "l40s" {
		t.Errorf("class in the answer = %v", out["class"])
	}
	if out["class_is_default"] != false {
		t.Errorf("class_is_default = %v — running on a non-default rung must be visible", out["class_is_default"])
	}
	// A rung nobody declared does not exist. This is also what keeps arbitrary instance types
	// from reaching a CreateFleet override.
	if code, _ = putClass(t, a, `{"class":"h100"}`); code != http.StatusBadRequest {
		t.Errorf("undeclared class = %d, want 400", code)
	}
	if v, _ := st.GetSetting(t.Context(), engineClassSettingKey("image")); v != "l40s" {
		t.Errorf("a refused class changed the stored one to %q", v)
	}
	// "" unpins, so a body without the field must be refused rather than read as "".
	for _, body := range []string{`{}`, `{"class":null}`} {
		if code, out := putClass(t, a, body); code != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, want 400 (%v)", body, code, out)
		}
		if v, _ := st.GetSetting(t.Context(), engineClassSettingKey("image")); v != "l40s" {
			t.Fatalf("PUT %s changed the stored class to %q", body, v)
		}
	}
}

func putSpot(t *testing.T, a engineadmin.Panel, body string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("PUT", "/api/admin/engines/image/spot", strings.NewReader(body))
	r.SetPathValue("key", "image")
	a.PutSpot(rec, r, store.Identity{ID: "u1"})
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// The administrator accepting interruption, and taking it back. It is stored, audited and
// reflected in the row — and it buys nothing by itself: like a pinned rung it reaches the NEXT
// purchase, so the Spot box that is answering right now keeps answering.
func TestPutSpotStoresTheConsentAndBuysNothing(t *testing.T) {
	st := testSettingsStore(t)
	f := &fakeFleet{}
	e := newClassTestEngine(t, &engineTestECS{Instance: "engine-image", InstanceType: "g6.xlarge"}, f,
		"g6-spot|L4 Spot|22000|g6.xlarge|4-8|15000-65536|0.57|spot;"+
			"g6-od|L4|22000|g6.xlarge|4-8|15000-65536|1.17|od", st)
	a := classAdminAPI(t, e, st)

	if code, out := putSpot(t, a, `{"spot":true}`); code != http.StatusOK || out["spot_allowed"] != true {
		t.Fatalf("accept = %d %v", code, out["spot_allowed"])
	}
	if v, _ := st.GetSetting(t.Context(), engineSpotSettingKey("image")); v != "true" {
		t.Fatalf("stored consent = %q", v)
	}
	if f.Writes() != 0 {
		t.Errorf("%d EC2 write(s) for a stored consent, want none: it reaches the next purchase", f.Writes())
	}
	// false withdraws, so a body without the field must be refused rather than read as false.
	for _, body := range []string{`{}`, `{"spot":null}`} {
		if code, out := putSpot(t, a, body); code != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, want 400 (%v)", body, code, out)
		}
		if v, _ := st.GetSetting(t.Context(), engineSpotSettingKey("image")); v != "true" {
			t.Fatalf("PUT %s changed the stored consent to %q", body, v)
		}
	}
	if code, out := putSpot(t, a, `{"spot":false}`); code != http.StatusOK || out["spot_allowed"] != false {
		t.Fatalf("withdraw = %d %v", code, out["spot_allowed"])
	}
	if v, _ := st.GetSetting(t.Context(), engineSpotSettingKey("image")); v != "" {
		t.Fatalf("stored consent = %q after withdrawing, want nothing", v)
	}
	// Both acts are in the audit trail. A deployment that starts buying interruptible boxes has
	// to be able to answer "who said it could" — the same reason the rung and the mode are there.
	logs, err := st.ListAuditByTenant(t.Context(), "", 100)
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	var states []string
	for _, l := range logs {
		if l.Action == "engine.image.spot" {
			states = append(states, l.Target)
		}
	}
	if len(states) != 2 {
		t.Fatalf("audited %v, want one line for each act", states)
	}
}

// Consent is given to a list somebody is looking at. A yes stored before any `spot` row exists
// would buy an interruptible box the moment an operator declared one, on an authority given for
// something else — so accepting is refused where the role declares none, and withdrawing is not.
func TestPutSpotIsRefusedWhereNoSpotOfferIsDeclared(t *testing.T) {
	st := testSettingsStore(t)
	e := newClassTestEngine(t, &engineTestECS{}, &fakeFleet{},
		"g6-od|L4|22000|g6.xlarge|4-8|15000-65536|1.17|od", st)
	a := classAdminAPI(t, e, st)

	if code, _ := putSpot(t, a, `{"spot":true}`); code != http.StatusConflict {
		t.Fatalf("accept with no spot offer declared = %d, want 409", code)
	}
	if v, _ := st.GetSetting(t.Context(), engineSpotSettingKey("image")); v != "" {
		t.Fatalf("a refused consent stored %q", v)
	}
	if code, _ := putSpot(t, a, `{"spot":false}`); code != http.StatusOK {
		t.Errorf("withdrawing = %d, want the way back never to depend on a declaration", code)
	}
}

func TestPutClassIsNotFoundWithoutALadder(t *testing.T) {
	st := testSettingsStore(t)
	e := newClassTestEngine(t, &engineTestECS{}, &fakeFleet{}, "", st)
	code, _ := putClass(t, classAdminAPI(t, e, st), `{"class":"l4"}`)
	if code != http.StatusNotFound {
		t.Fatalf("put on a deployment with no ladder = %d, want 404", code)
	}
}

// Decision 6, at the one moment a human is choosing: enabling a model that does not fit the
// chosen card asks a question, and the same call with confirm_vram goes through.
func TestPutModelAsksBeforeEnablingAModelThatDoesNotFit(t *testing.T) {
	st := testSettingsStore(t)
	e := newClassTestEngine(t, &engineTestECS{}, &fakeFleet{}, "l4|L4|21000|g6.xlarge|4-8|15000-65536", st)
	e.Catalog = newEngineCatalog(st, "image")
	ctx := t.Context()
	var models store.EngineModelStore = st
	if err := models.PutEngineModel(ctx, store.EngineModel{
		Role: "image", ID: "flux-dev", Kind: "checkpoint", VramMiB: 40000,
	}); err != nil {
		t.Fatal(err)
	}
	if err := models.PutEngineModel(ctx, store.EngineModel{
		Role: "image", ID: "sdxl", Kind: "checkpoint", VramMiB: 7379,
	}); err != nil {
		t.Fatal(err)
	}
	a := classAdminAPI(t, e, st)

	code, out := putModelReq(t, a, "flux-dev", `{"enabled":true}`)
	if code != http.StatusConflict {
		t.Fatalf("enable = %d (%v), want a question", code, out)
	}
	// The row must be untouched: a refusal that had already written would leave the catalogue
	// saying yes while the answer said no.
	rows, _ := models.ListEngineModels(ctx, "image")
	for _, m := range rows {
		if m.ID == "flux-dev" && m.Enabled {
			t.Fatal("the model was enabled by the call that refused it")
		}
	}
	if code, out = putModelReq(t, a, "flux-dev", `{"enabled":true,"confirm_vram":true}`); code != http.StatusOK {
		t.Fatalf("confirmed enable = %d (%v) — this warns, it does not forbid", code, out)
	}
	// A model that fits is never asked about.
	if code, out = putModelReq(t, a, "sdxl", `{"enabled":true}`); code != http.StatusOK {
		t.Fatalf("enabling a model that fits = %d (%v)", code, out)
	}
	// And neither is a model nobody has measured: `unknown` is not "too big".
	if err := models.PutEngineModel(ctx, store.EngineModel{Role: "image", ID: "mystery", Kind: "checkpoint"}); err != nil {
		t.Fatal(err)
	}
	e.Catalog.Invalidate()
	if code, out = putModelReq(t, a, "mystery", `{"enabled":true}`); code != http.StatusOK {
		t.Fatalf("enabling an unmeasured model = %d (%v)", code, out)
	}
}

func putModelReq(t *testing.T, a engineadmin.Panel, id, body string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("PUT", "/api/admin/engines/image/models/"+id, strings.NewReader(body))
	r.SetPathValue("key", "image")
	r.SetPathValue("id", id)
	a.PutModel(rec, r, store.Identity{ID: "u1"})
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}
