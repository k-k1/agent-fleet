package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource/modelsourcetest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// engine_ingest_routes_test.go — the admin routes that find a model to take in (ADR 0072
// decision 11). What the two sources answer is tested in internal/modelsource.

func hfSearchStub(t *testing.T, body string) (*httptest.Server, *[]url.Values) {
	return modelsourcetest.HFSearch(t, &modelsource.HFBase, body)
}

// The route: an engine's search reaches the right upstream and starts nothing.
func TestSearchRouteAnswersHitsAndRefusesAnEmptyQuery(t *testing.T) {
	a, _, _ := engineModelAdminAPI(t)
	hfSearchStub(t, modelsourcetest.SearchBody)

	call := func(body string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/admin/engines/image/ingest/search", strings.NewReader(body))
		r.SetPathValue("key", "image")
		a.SearchIngest(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}})
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	code, out := call(`{"q":"flux"}`)
	if code != http.StatusOK {
		t.Fatalf("search = %d %v", code, out)
	}
	hits, _ := out["hits"].([]any)
	if len(hits) != 2 {
		t.Fatalf("hits = %v", out["hits"])
	}
	// A blank query is the RANKING, not a mistake: it is the only way in for somebody who does
	// not know what to type, and it was a 400 until decision 11 grew its second half.
	if code, out := call(`{"q":"   ","sort":"trending"}`); code != http.StatusOK {
		t.Errorf("ranking with no words = %d %v, want 200", code, out)
	}
	if code, out := call(`{"q":"flux","source":"elsewhere"}`); code != http.StatusBadRequest {
		t.Errorf("unknown source = %d %v, want 400", code, out)
	}
	// An unknown ranking is refused rather than passed on: Civitai answers 400 to one it does
	// not know (measured) and Hugging Face silently ignores it, which is worse — an unranked
	// list that looks ranked.
	if code, out := call(`{"q":"flux","sort":"newest"}`); code != http.StatusBadRequest {
		t.Errorf("unknown sort = %d %v, want 400", code, out)
	}
}

// 🔴 Looking at what exists must not depend on having an engine, or on its being switched on.
//
// The WIRING half of this is pinned by TestRouteTableConditionalRoutesAreKnown, whose all-off
// table has no engine: these routes appear in it only because they are registered outside
// registerEngineRoutes' `if reg == nil` guard. Re-nesting them drops them from that table,
// which is what made the panel answer 404 on a deployment without 60-engines.
//
// Two different deployments hit this: one that has not adopted 60-engines at all (the panel is
// empty, and "there is nothing here" is the worst answer to "what could I run?"), and one that
// switched its GPU off to stop paying for it — a decision about this month's bill, not about
// whether an administrator may look at the catalogue.
func TestBrowsingNeedsNoEngineAndSurvivesOneBeingOff(t *testing.T) {
	a, e, _ := engineModelAdminAPI(t)
	hfSearchStub(t, modelsourcetest.SearchBody)

	post := func(path string, h func(http.ResponseWriter, *http.Request, engineadmin.IngestGrant),
		key, body string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		if key != "" {
			r.SetPathValue("key", key)
		}
		h(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}})
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// (1) An engine that is OFF still answers. The mode is not consulted anywhere on this path,
	// and this is what pins that: switching the engine off must not take the picker with it.
	if err := a.Settings.SetSetting(t.Context(), engineSettingsFor(e.Def.Key).Mode, engineModeOff); err != nil {
		t.Fatalf("off: %v", err)
	}
	if got := e.Mode(t.Context()); got != engineModeOff {
		t.Fatalf("the fixture engine is %q, not off — the case below would prove nothing", got)
	}
	code, out := post("/api/admin/engines/image/ingest/search", a.SearchIngest, "image", `{"q":"flux"}`)
	if code != http.StatusOK || len(out["hits"].([]any)) != 2 {
		t.Errorf("search on a switched-off engine = %d %v", code, out)
	}

	// (2) No engine in the path at all, which is the deployment with no engine table.
	code, out = post("/api/admin/engines/search?kind=gguf", a.BrowseSearch, "", `{"q":"qwen"}`)
	if code != http.StatusOK || len(out["hits"].([]any)) != 2 {
		t.Fatalf("browse = %d %v", code, out)
	}
	// The kind is asked for rather than guessed: quietly answering GGUFs to somebody who asked
	// for checkpoints is a list that looks like an answer.
	if code, out := post("/api/admin/engines/search?kind=lora", a.BrowseSearch, "", `{"q":"x"}`); code != http.StatusBadRequest {
		t.Errorf("unknown kind = %d %v, want 400", code, out)
	}
}

// The kind reaches the upstream filter on the keyless route too — otherwise "image" would
// browse GGUF repositories and look like it worked.
func TestBrowseKindPicksTheUpstreamFilter(t *testing.T) {
	a, _, _ := engineModelAdminAPI(t)
	_, q := hfSearchStub(t, `[]`)
	// The image kind asks twice and the llm kind once, so what a browse has to get right is
	// WHICH filters were sent between them — not what the last request happened to carry.
	for _, tc := range []struct {
		kind  string
		lanes int
		want  map[string]string // key -> value that some lane must have sent
	}{
		{"gguf", 1, map[string]string{"filter": "gguf"}},
		{"checkpoint", 2, map[string]string{
			"pipeline_tag": "text-to-image", "filter": "diffusion-single-file"}},
	} {
		*q = nil
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/admin/engines/search?kind="+tc.kind, strings.NewReader(`{}`))
		a.BrowseSearch(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}})
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.kind, rec.Code, rec.Body.String())
		}
		if len(*q) != tc.lanes {
			t.Errorf("kind %q asked %d times, want %d: %v", tc.kind, len(*q), tc.lanes, *q)
		}
		for key, value := range tc.want {
			if !modelsourcetest.AskedFor(q, key, value) {
				t.Errorf("kind %q never asked %s=%s: %v", tc.kind, key, value, *q)
			}
		}
		// The llm browse must not reach for image repositories, and the reverse: a GGUF row in
		// an image picker is a dead end that resolve refuses minutes later.
		if (tc.kind == "gguf") != modelsourcetest.AskedFor(q, "filter", "gguf") {
			t.Errorf("kind %q asked the wrong role's filter: %v", tc.kind, *q)
		}
	}
}

// The wire refuses a family this deployment has no template for, rather than narrowing a browse
// to models it could never load.
func TestSearchRefusesAFamilyTheProviderDoesNotHave(t *testing.T) {
	a, _, _ := engineModelAdminAPI(t)
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/admin/engines/image/ingest/search",
		strings.NewReader(`{"source":"hf","family":"pixart"}`))
	r.SetPathValue("key", "image")
	a.SearchIngest(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unknown family = %d %s, want 400", rec.Code, rec.Body.String())
	}
}

func TestVersionsRouteUsesTheEngineRoleAndWireShape(t *testing.T) {
	a, e, _ := engineModelAdminAPI(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":133005,"modelVersions":[{"id":1759168,"name":"Ragnarok"}]}`))
	}))
	t.Cleanup(srv.Close)
	old := modelsource.CivitaiBase
	modelsource.CivitaiBase = srv.URL
	t.Cleanup(func() { modelsource.CivitaiBase = old })

	call := func(body string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/admin/engines/image/ingest/versions", strings.NewReader(body))
		r.SetPathValue("key", "image")
		a.VersionsIngest(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}})
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	code, out := call(`{"source":"civitai","ref":"1759168","model_ref":"133005"}`)
	if code != http.StatusOK {
		t.Fatalf("versions = %d %v", code, out)
	}
	rows, _ := out["versions"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["ref"] != "1759168" {
		t.Errorf("wire answer = %v", out)
	}

	e.Def.API = engineAPIChat
	if code, _ := call(`{"source":"civitai","ref":"1759168","model_ref":"133005"}`); code != http.StatusBadRequest {
		t.Errorf("Civitai versions on LLM engine = %d, want 400", code)
	}
}

func TestLLMRejectsCivitaiAcrossMetadataReads(t *testing.T) {
	a, e, _ := engineModelAdminAPI(t)
	e.Def.API = engineAPIChat
	body := `{"source":{"civitai":{"versionId":1759168,"file":"model.safetensors"}}}`
	for _, tc := range []struct {
		path string
		call func(http.ResponseWriter, *http.Request, engineadmin.IngestGrant)
	}{
		{"/api/admin/engines/image/ingest/files", a.ListIngestFiles},
		{"/api/admin/engines/image/ingest/resolve", a.ResolveIngest},
	} {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("POST", tc.path, strings.NewReader(body))
		r.SetPathValue("key", "image")
		tc.call(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}})
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "bad_source") {
			t.Errorf("%s = %d %s, want bad_source 400", tc.path, rec.Code, rec.Body.String())
		}
	}
}

// The page's cursor goes out on the wire and the next one comes back.
func TestSearchRouteCarriesTheCursors(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("cursor"); got != "current==" {
			t.Errorf("a lane was asked with cursor %q, want its own token", got)
		}
		w.Header().Set("Link", "<"+srv.URL+"/api/models?cursor=next%3D%3D>; rel=\"next\"")
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(srv.Close)
	old := modelsource.HFBase
	modelsource.HFBase = srv.URL
	t.Cleanup(func() { modelsource.HFBase = old })

	a, _, _ := engineModelAdminAPI(t)
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/admin/engines/image/ingest/search",
		strings.NewReader(`{"source":"hf","sort":"updated","cursor":"current==~current=="}`))
	r.SetPathValue("key", "image")
	a.SearchIngest(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}})
	var answer map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &answer)
	if rec.Code != http.StatusOK || answer["next_cursor"] != "next==~next==" {
		t.Errorf("wire pagination = %d %v", rec.Code, answer)
	}
}

// The file picker asks for what this engine can load, and a refusal of the source reaches the
// panel with its own status, code and words.
func TestFilesRouteListsForTheEngineAndPassesARefusalOn(t *testing.T) {
	a, _, _ := engineModelAdminAPI(t)
	old := modelsource.HFBase
	modelsource.HFBase = hfStub(t).URL
	t.Cleanup(func() { modelsource.HFBase = old })

	call := func(repo string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/admin/engines/image/ingest/files",
			strings.NewReader(`{"source":{"hf":{"repo":"`+repo+`"}}}`))
		r.SetPathValue("key", "image")
		a.ListIngestFiles(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}})
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	code, out := call("black-forest-labs/FLUX.1-dev")
	files, _ := out["files"].([]any)
	if code != http.StatusOK || len(files) != 1 {
		t.Errorf("files of an image repository = %d %v, want its one checkpoint", code, out)
	}
	code, out = call("nobody/absent")
	refusal, _ := out["error"].(map[string]any)
	if msg, _ := refusal["message"].(string); code != http.StatusBadGateway ||
		refusal["code"] != errCodeIngestSourceError || !strings.Contains(msg, "404") {
		t.Errorf("a repository the source does not have = %d %v, want source_error naming the 404", code, out)
	}
}
