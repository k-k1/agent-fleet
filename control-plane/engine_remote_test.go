package main

// engine_remote_test.go — borrowing another deployment's engines: the four registry
// gates and the refusals (ADR 0079 decisions 2, 7, 10).
//
// What these pin is not "borrowing works" — the far half is another deployment — but the places
// this fleet used to assume that "not an ECS service" and "nobody can start it" are the same
// sentence. ADR 0079's review counted nine such places; a miss in any of them fails a borrowed row
// immediately, and eight of the nine are silent.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// --- decision 1: two predicates, not one --------------------------------------

// --- decision 2: the operator declares where and with what --------------------

// 🔴 The gates. A CP that declares nothing but the two borrowing variables used to fall out of
// newEngineRegistry with no registry object at all — and registerEngineRoutes then skips
// exemptPrefix and all three gateway handlers, so `/engine/…` would not even be routed. Rows
// arrive on the first catalogue fetch (decision 2), so there is nothing in the table at boot and
// the old `len(table.Engines) == 0 && !haveAWS` return caught exactly this deployment.
func TestEngineRegistryFromBorrowingAloneWiresNoAWS(t *testing.T) {
	t.Setenv("AF_ENGINES_SSM_PARAM", "")
	t.Setenv("AF_ENGINES_JSON", "")
	t.Setenv("AF_COMFY_URL", "")
	t.Setenv("AF_REMOTE_ENGINE_URL", "https://af.example.invalid")
	t.Setenv("AF_REMOTE_ENGINE_TOKEN", "afei_x.y")

	reg := newEngineRegistry(t.Context(), nil)
	if reg == nil {
		t.Fatal("borrowing alone produced no registry — the gate still demands a table or AWS")
	}
	// No rows yet, and that is the truth rather than a failure: the far fleet has not answered.
	if len(reg.List()) != 0 {
		t.Errorf("rows at boot = %d, want 0 (they arrive with the first catalogue fetch)", len(reg.List()))
	}
	// 🔴 And the builder is attached, which is what makes Adopt possible at all. Without this the
	// poll finds a role, calls Adopt, and gets false for ever.
	if reg.Build == nil {
		t.Fatal("reg.build is nil on the no-AWS lane — adopt can never take a borrowed row on")
	}
	// Proof that the two together actually produce a served row, which is the property the gates
	// exist for. (What the far catalogue is converted into is engine_remote_catalog_test.go's.)
	if !reg.Adopt(engineDef{Key: "llm", API: engineAPIChat, Provider: "llamacpp",
		URL: "https://af.example.invalid", Lifecycle: engineLifecycleRemote}) {
		t.Fatal("adopt refused a borrowed row on a registry built from borrowing alone")
	}
	e := reg.Get("llm")
	if e == nil {
		t.Fatal("the adopted row is not served")
	}
	if e.Remote == nil {
		t.Fatal("the adopted row has no remote handle — its credential and mirror have nowhere to live")
	}
	awaitRemotePollExit(t, reg)
	// Everything a row this deployment does not own must NOT get (decision 1). The list is the
	// same one ADR 0076 wrote for an external row.
	for _, c := range []struct {
		what string
		set  bool
	}{
		{"ecs", e.ECS != nil},
		{"controller", e.Ctrl != nil},
		{"demand", e.Demand != nil},
		{"pending", e.Pending != nil},
		{"fleet", e.Fleet != nil},
		{"activeParam", e.ActiveParam != ""},
	} {
		if c.set {
			t.Errorf("a borrowed row was given a %s", c.what)
		}
	}
	// The catalogue is there, and it reads through the mirror rather than the database.
	if e.Catalog == nil || e.Catalog.Source == nil {
		t.Error("a borrowed row's catalogue does not read through the mirror")
	}
}

// --- decision 10: warm is read, never probed ---------------------------------

// The admin row says whose engine this is, and it says it from the ROW rather than from the
// constant this branch used to write. A remote row that announced itself as `external` would
// leave the Console's "another fleet" label nothing to branch on.
func TestBorrowedAdminRowStatesItsOwnLifecycle(t *testing.T) {
	st := testSettingsStore(t)
	reg := &engineRegistry{ByKey: map[string]*engineRuntimeState{}}
	e := &engineRuntimeState{
		Def:      engineDef{Key: "image", API: engineAPIImages, Provider: "comfy", URL: "https://af.example.invalid", Lifecycle: engineLifecycleRemote},
		Settings: st,
		Catalog:  newEngineCatalog(nil, "image"),
		Remote:   testRemote("image"),
	}
	e.Catalog.Source = e.Remote.CatalogSource()
	reg.ByKey["image"] = e
	a := newEngineAdminAPI(&manager{store: st}, reg, st)

	row := a.Row(t.Context(), e)
	if row["lifecycle"] != engineLifecycleRemote {
		t.Errorf("lifecycle = %v, want %q", row["lifecycle"], engineLifecycleRemote)
	}
	if row["managed"] != false {
		t.Errorf("managed = %v, want false", row["managed"])
	}
	if row["url"] != e.Def.URL {
		t.Errorf("url = %v, want the far fleet's base", row["url"])
	}
	// Omitted rather than zeroed: none of these is this deployment's to claim about somebody
	// else's box (ADR 0076 decision 5, kept by ADR 0079 decision 10).
	for _, k := range []string{"state", "desired", "box", "stop_eta", "idle_secs", "window_secs"} {
		if _, ok := row[k]; ok {
			t.Errorf("the borrowed row carries %q = %v", k, row[k])
		}
	}
}

// 🔴 The refusal decision 7 actually needs. The draft put it on a store implementation handed to
// the row's catalogue, and the review found that such an implementation refuses NOTHING: no write
// travels through a catalogue at all — every one addresses mgr.store directly, keyed by the role
// in the request path. So it lives on the routes.
func TestBorrowedCatalogueWritesAreRefused(t *testing.T) {
	st := testSettingsStore(t)
	reg := &engineRegistry{ByKey: map[string]*engineRuntimeState{}}
	rem := testRemote("image")
	e := &engineRuntimeState{
		Def:      engineDef{Key: "image", API: engineAPIImages, Provider: "comfy", URL: "https://af.example.invalid", Lifecycle: engineLifecycleRemote},
		Settings: st,
		Catalog:  newEngineCatalog(nil, "image"),
		Remote:   rem,
	}
	e.Catalog.Source = rem.CatalogSource()
	reg.ByKey["image"] = e
	a := newEngineAdminAPI(&manager{store: st}, reg, st)
	ident := store.Identity{ID: "u1"}

	for _, c := range []struct {
		what string
		call func(w http.ResponseWriter, r *http.Request)
		req  *http.Request
	}{
		{"putModel", func(w http.ResponseWriter, r *http.Request) { a.PutModel(w, r, ident) },
			httptest.NewRequest(http.MethodPut, "/api/admin/engines/image/models/m1", strings.NewReader(`{"enabled":true}`))},
		{"postModel", func(w http.ResponseWriter, r *http.Request) { a.PostModel(w, r, ident) },
			httptest.NewRequest(http.MethodPost, "/api/admin/engines/image/models", strings.NewReader(`{"id":"m1"}`))},
		{"deleteModel", func(w http.ResponseWriter, r *http.Request) { a.DeleteModel(w, r, ident) },
			httptest.NewRequest(http.MethodDelete, "/api/admin/engines/image/models/m1", nil)},
		{"putNegative", func(w http.ResponseWriter, r *http.Request) { a.PutNegative(w, r, ident) },
			httptest.NewRequest(http.MethodPut, "/api/admin/engines/image/negative", strings.NewReader(`{"negative":"x"}`))},
		{"postIngest", func(w http.ResponseWriter, r *http.Request) {
			a.PostIngest(w, r, engineadmin.IngestGrant{})
		},
			httptest.NewRequest(http.MethodPost, "/api/admin/engines/image/ingest", strings.NewReader(`{}`))},
	} {
		rec := httptest.NewRecorder()
		c.req.SetPathValue("key", "image")
		c.req.SetPathValue("id", "m1")
		c.call(rec, c.req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s on a borrowed engine = %d, want 400", c.what, rec.Code)
			continue
		}
		var out struct {
			Error struct {
				Code, Message string
			} `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if out.Error.Code != errCodeEngineNotOurs {
			t.Errorf("%s code = %q, want %q", c.what, out.Error.Code, errCodeEngineNotOurs)
		}
		// The refusal has to say WHERE to go instead: the operator's next act is over there, and a
		// message that does not name the deployment is a dead end.
		if !strings.Contains(out.Error.Message, e.Def.URL) {
			t.Errorf("%s message does not name the far deployment: %q", c.what, out.Error.Message)
		}
	}
	// `ondemand` is refused for the same reason it is on an external row: `off` here closes the
	// route, it does not stop somebody else's box.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/admin/engines/image", strings.NewReader(`{"mode":"ondemand"}`))
	req.SetPathValue("key", "image")
	a.Put(rec, req, ident)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("ondemand on a borrowed engine = %d, want 400", rec.Code)
	}
}

// 🔴 A `lifecycle:"remote"` row with no borrowing declaration is the quiet version of the failure
// decision 7 exists to prevent, and it was found by the session that wrote the mirror: with no
// handle there is no catalogue source, and a catalogue that cannot be read at all answers HasModels
// TRUE — so the row passes serve's no-models gate and then 404s `model_unknown` on every request
// that names a model. Refusing the row is louder and correct.
func TestARemoteRowWithNothingToBorrowFromIsNotServed(t *testing.T) {
	t.Setenv("AF_ENGINES_SSM_PARAM", "")
	t.Setenv("AF_COMFY_URL", "")
	t.Setenv("AF_REMOTE_ENGINE_URL", "")
	t.Setenv("AF_REMOTE_ENGINE_TOKEN", "")
	t.Setenv("AF_ENGINES_JSON", `{"engines":[
	 {"key":"llm","api":"chat","provider":"llamacpp","lifecycle":"remote","url":"https://af.example.invalid"},
	 {"key":"image","api":"images","provider":"comfy","lifecycle":"external","url":"http://192.0.2.20:8188"}]}`)

	reg := newEngineRegistry(context.Background(), nil)
	if reg == nil {
		t.Fatal("the table produced no registry at all")
	}
	if e := reg.Get("llm"); e != nil {
		t.Errorf("the borrowed row is served with no far deployment to borrow from: %+v", e.Def)
	}
	// The external row beside it is untouched: one unusable row must not take the other with it.
	if reg.Get("image") == nil {
		t.Error("the external row went away with the unusable remote one")
	}
}

// testRemote is a borrowed-role handle with a parent deployment but no network: its mirror can be
// read and written, and nothing is ever fetched.
func testRemote(key string) *engineRemote {
	return engine.NewRemotesFor("https://af.example.invalid", "afei_x.y", nil, nil).ForKey(key)
}
