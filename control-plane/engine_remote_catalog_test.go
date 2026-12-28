package main

// engine_remote_catalog_test.go — the far deployment's catalogue, mirrored (ADR 0079 decisions 2
// and 7).
//
// No test here can reach another Agent Fleet, and none needs to: what breaks a borrowed engine is
// not the bytes but the four facts the wire does not carry. `kind` is absent (a LoRA is a LoRA
// because of WHICH ARRAY it arrived in), `enabled` is absent (only enabled rows are published),
// the file key is spelled `s3_key` there and `s3Key` in the store, and a role the far side
// switched off is absent from the answer rather than reported empty. Each of them is silent when
// it is wrong: a LoRA read as a model makes `HasModels` answer true, which starts a GPU to run
// nothing.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginegw"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// --- a far Agent Fleet -----------------------------------------------------------

// farFleet is another deployment's /internal/engine/catalog and nothing else. What it answers is
// swapped between fetches, because every behaviour in this file is about the SECOND fetch:
// a role that went away, a far side that came back, a far side that broke.
type farFleet struct {
	mu     sync.Mutex
	status int
	body   string
	hits   int
	bearer string
	paths  []string
}

func (f *farFleet) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.hits++
	f.bearer = r.Header.Get("Authorization")
	f.paths = append(f.paths, r.URL.Path)
	status, body := f.status, f.body
	f.mu.Unlock()
	if status != http.StatusOK {
		http.Error(w, `{"error":{"code":"unauthorized","message":"no such membership"}}`, status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, body)
}

// answers replaces what the next fetch reads.
func (f *farFleet) answers(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.body = status, body
}

func (f *farFleet) seen() (int, string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits, f.bearer, append([]string(nil), f.paths...)
}

// newFarFleet stands one up, already answering the given catalogue.
func newFarFleet(t *testing.T, body string) (*farFleet, *httptest.Server) {
	t.Helper()
	f := &farFleet{status: http.StatusOK, body: body}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

// farCatalogBody is what the far Control Plane would publish for these engines.
//
// Built through enginegw.CatalogRowFor — the REAL publisher — rather than hand-written, so that a
// field this deployment renames on the answering side cannot pass here while the mirror on the
// borrowing side goes on reading the old spelling. Both halves are in this repository, and the
// far deployment is this code running somewhere else.
func farCatalogBody(t *testing.T, rows ...map[string]any) string {
	t.Helper()
	for i, row := range rows {
		if row == nil {
			t.Fatalf("engine %d has nothing enabled, so the far side would not publish it at all", i)
		}
	}
	b, err := json.Marshal(map[string]any{"engines": rows})
	if err != nil {
		t.Fatalf("marshalling the far catalogue: %v", err)
	}
	return string(b)
}

// farImageEngine is an image role on the far fleet: one checkpoint with two files, a declared
// recipe and a negative prompt, plus a LoRA — which rides in its own array and is the whole
// reason `kind` has to be put back by the mirror.
func farImageEngine(t *testing.T) map[string]any {
	t.Helper()
	def := engineDef{Key: "image", API: engineAPIImages, Provider: "comfy",
		Service: "af-image", URL: "http://image.far.invalid:8188"}
	models := []store.EngineModel{{
		Role: "image", ID: "sdxl-base-1.0", Kind: "checkpoint", Enabled: true, Selected: true,
		BaseModel: "sdxl", Description: "the far administrator's checkpoint",
		Sizes: []string{"1024x1024", "832x1216"}, NegativePrompt: "blurry, watermark",
		Params: &store.EngineParams{Steps: 30, CFG: 6.5, Sampler: "dpmpp_2m", Scheduler: "karras"},
		Files: []store.EngineModelFile{
			// The far bucket's own layout, which is exactly what travels: only the basename is
			// ever used, because the box mirrors bucket keys onto disk verbatim.
			{Flag: "", S3Key: "image/checkpoints/sd_xl_base_1.0.safetensors", Bytes: 6_900_000_000},
			{Flag: "--vae", S3Key: "image/vae/sdxl_vae.safetensors"},
		},
	}, {
		Role: "image", ID: "detail-slider", Kind: engineModelKindLora, Enabled: true,
		Params: &store.EngineParams{Weight: 0.6},
		Files:  []store.EngineModelFile{{S3Key: "image/loras/detail_slider.safetensors"}},
	}}
	return enginegw.CatalogRowFor(def, models, "sdxl-base-1.0", "text, signature")
}

// farLLMEngine is a chat role on the far fleet, for the per-model window — the one number that
// must not arrive as a zero, because opencode reads a limit of 0 as "no auto-compaction".
func farLLMEngine(t *testing.T) map[string]any {
	t.Helper()
	def := engineDef{Key: "llm", Provider: "llamacpp", Service: "af-llm", URL: "http://llm.far.invalid:8080"}
	models := []store.EngineModel{{
		Role: "llm", ID: "qwen3-30b", Enabled: true, Default: true,
		ContextTokens: 32768, MaxOutputTokens: 4096,
	}}
	return enginegw.CatalogRowFor(def, models, "", "")
}

// --- the borrowing side ----------------------------------------------------------

// newTestRemotes is the operator's declaration, read the way a real process reads it.
func newTestRemotes(t *testing.T, base, keys string) *engineRemotes {
	t.Helper()
	t.Setenv("AF_REMOTE_ENGINE_URL", base)
	t.Setenv("AF_REMOTE_ENGINE_TOKEN", "afei_borrower-membership")
	t.Setenv("AF_REMOTE_ENGINE_KEYS", keys)
	r := newEngineRemotes()
	if r == nil {
		t.Fatal("newEngineRemotes read a complete declaration as nothing borrowed")
	}
	return r
}

// newTestRemoteRegistry is the registry of a borrowing Control Plane before its first catalogue
// fetch: no rows at all, and the builder that lets a row arrive later.
//
// The closure is the `notManagedHere` branch of newEngineRegistry's own build, reduced to what a
// remote row gets. That it is still what the real one does is not assumed here —
// TestBorrowingOnlyCPAdoptsThroughTheRealBuilder drives newEngineRegistry itself.
func newTestRemoteRegistry(rem *engineRemotes) *engineRegistry {
	reg := &engineRegistry{ByKey: map[string]*engineRuntimeState{}}
	reg.Build = func(d engineDef) *engineRuntimeState {
		st := &engineRuntimeState{Def: d, Catalog: newEngineCatalog(nil, d.Key)}
		if d.Remote() {
			st.Remote = rem.ForKey(d.Key)
			st.Catalog.Source = st.Remote.CatalogSource()
		}
		return st
	}
	return reg
}

// mirrorOf reads one borrowed role's rows straight off the mirror, past engineCatalog's
// ten-second cache — for the assertions that are about what was STORED rather than about what a
// request would see.
func mirrorOf(t *testing.T, e *engineRuntimeState) []store.EngineModel {
	t.Helper()
	src := e.Remote.CatalogSource()
	if src == nil {
		t.Fatal("a borrowed row has no catalogue source: HasModels then answers true for a " +
			"catalogue nothing can read, and serve 404s every named model")
	}
	rows, err := src(context.Background())
	if err != nil {
		t.Fatalf("reading the mirror: %v", err)
	}
	if rows == nil {
		t.Fatal("the mirror is nil rather than an empty list")
	}
	return rows
}

func modelByID(rows []store.EngineModel, id string) (store.EngineModel, bool) {
	for _, m := range rows {
		if m.ID == id {
			return m, true
		}
	}
	return store.EngineModel{}, false
}

// --- decision 7: what the mirror has to put back ---------------------------------

// The round trip, field by field. Two roles arrive in one fetch, the rows land in this
// deployment's own catalogue shape, and the three facts the wire does not carry — `kind`,
// `enabled` and the file key's other spelling — come out right.
func TestRemoteMirrorReadsTheFarCatalogue(t *testing.T) {
	ctx := context.Background()
	_, srv := newFarFleet(t, farCatalogBody(t, farImageEngine(t), farLLMEngine(t)))
	rem := newTestRemotes(t, srv.URL, "")
	reg := newTestRemoteRegistry(rem)

	rem.RefreshAll(ctx, newEngineRemoteHost(reg, nil))

	// Both roles are borrowed, with the api and provider the FAR administrator declared: a
	// guess here posts a ComfyUI graph at an OpenAI-compatible endpoint.
	img, llm := reg.Get("image"), reg.Get("llm")
	if img == nil || llm == nil {
		t.Fatalf("borrowed rows = %v", reg.ByKey)
	}
	for _, c := range []struct {
		e                  *engineRuntimeState
		api, provider, url string
	}{
		{img, engineAPIImages, "comfy", srv.URL},
		{llm, engineAPIChat, "llamacpp", srv.URL},
	} {
		if c.e.Def.APIFamily() != c.api || c.e.Def.Provider != c.provider {
			t.Errorf("%s = %s/%s, want %s/%s", c.e.Def.Key, c.e.Def.APIFamily(), c.e.Def.Provider, c.api, c.provider)
		}
		if !c.e.Def.Remote() || c.e.Def.External() {
			t.Errorf("%s lifecycle = %q, want remote (external fails a cold start the far side would have waited out)",
				c.e.Def.Key, c.e.Def.LifecycleKind())
		}
		// The far FLEET's URL, not the far engine's: the request goes through its gateway.
		if c.e.Def.URL != c.url {
			t.Errorf("%s url = %q, want %q", c.e.Def.Key, c.e.Def.URL, c.url)
		}
	}

	// The rows themselves, read through the row's own catalogue — the reader every request uses.
	rows := img.Catalog.List(ctx)
	if len(rows) != 2 {
		t.Fatalf("image rows = %+v, want the checkpoint and the LoRA", rows)
	}
	ckpt, ok := modelByID(rows, "sdxl-base-1.0")
	if !ok {
		t.Fatalf("no checkpoint in %+v", rows)
	}
	if ckpt.Role != "image" {
		t.Errorf("role = %q, want the LOCAL key the row is served under", ckpt.Role)
	}
	if !ckpt.Enabled {
		t.Error("enabled = false: the far side publishes only enabled rows, so a mirrored row is " +
			"enabled by construction and this one would never be offered")
	}
	if engineModelIsLora(ckpt) {
		t.Errorf("kind = %q, want a model's empty kind", ckpt.Kind)
	}
	if !ckpt.Selected || ckpt.Default {
		t.Errorf("selected/default = %v/%v, want true/false", ckpt.Selected, ckpt.Default)
	}
	if ckpt.BaseModel != "sdxl" || ckpt.NegativePrompt != "blurry, watermark" ||
		ckpt.Description != "the far administrator's checkpoint" {
		t.Errorf("declarations lost: %+v", ckpt)
	}
	if !reflect.DeepEqual(ckpt.Sizes, []string{"1024x1024", "832x1216"}) {
		t.Errorf("sizes = %v", ckpt.Sizes)
	}
	if want := (&store.EngineParams{Steps: 30, CFG: 6.5, Sampler: "dpmpp_2m", Scheduler: "karras"}); !reflect.DeepEqual(ckpt.Params, want) {
		t.Errorf("params = %+v, want %+v (the provider reads this field by field over its family's recipe)", ckpt.Params, want)
	}
	// 🔴 `s3_key` on the wire, `s3Key` in the store: the two spellings are why the wire has its
	// own type. The far key travels verbatim, because only its basename is ever used.
	want := []store.EngineModelFile{
		{S3Key: "image/checkpoints/sd_xl_base_1.0.safetensors"},
		{Flag: "--vae", S3Key: "image/vae/sdxl_vae.safetensors"},
	}
	if !reflect.DeepEqual(ckpt.Files, want) {
		t.Errorf("files = %+v, want %+v", ckpt.Files, want)
	}

	// The LoRA, which is one only because of the array it arrived in.
	lora, ok := modelByID(rows, "detail-slider")
	if !ok {
		t.Fatalf("no LoRA in %+v", rows)
	}
	if !engineModelIsLora(lora) {
		t.Errorf("kind = %q, want %q — a borrowed LoRA read as a model enters the launch menu",
			lora.Kind, engineModelKindLora)
	}
	if !lora.Enabled || lora.Params == nil || lora.Params.Weight != 0.6 {
		t.Errorf("lora = %+v, want it enabled and carrying its recommended weight", lora)
	}
	if ids := img.ModelIDs(ctx); !reflect.DeepEqual(ids, []string{"comfy/sdxl-base-1.0"}) {
		t.Errorf("model ids = %v, want the checkpoint alone", ids)
	}

	// The window rides per model on the llm role, and it is absent rather than zero when the far
	// side never declared one.
	llmRows := llm.Catalog.List(ctx)
	if len(llmRows) != 1 || llmRows[0].ContextTokens != 32768 || llmRows[0].MaxOutputTokens != 4096 {
		t.Errorf("llm rows = %+v, want one row with the declared window", llmRows)
	}
	if !llmRows[0].Default {
		t.Error("default = false: a request that names no model would then be refused")
	}
	if ckpt.ContextTokens != 0 || ckpt.MaxOutputTokens != 0 {
		t.Errorf("the image row invented a window: %d/%d", ckpt.ContextTokens, ckpt.MaxOutputTokens)
	}

	// Warmth is the far deployment's own observation, read rather than probed (decision 10):
	// asking would be the health call decision 5 refuses, from the admin panel, on every load.
	if !img.Warm(ctx) {
		t.Error("the image row is cold although the far catalogue flagged its checkpoint warm")
	}
	if llm.Warm(ctx) {
		t.Error("the llm row is warm although the far catalogue flagged nothing")
	}

	// And the credential: the issuing token, at the far side's own catalogue route.
	hits, bearer, paths := srv.Config.Handler.(*farFleet).seen()
	if hits != 1 || len(paths) != 1 || paths[0] != "/internal/engine/catalog" {
		t.Errorf("far fleet saw %d request(s) at %v", hits, paths)
	}
	if bearer != "Bearer afei_borrower-membership" {
		t.Errorf("authorization = %q", bearer)
	}
}

// A catalogue with nothing but LoRAs starts nothing. This is the trap in its pure form: read the
// `loras` array as models and HasModels answers true, which is a $1.26/hour box woken up to serve
// an accessory no request can name.
func TestRemoteMirrorLorasAreNotModels(t *testing.T) {
	ctx := context.Background()
	_, srv := newFarFleet(t, `{"engines":[{"key":"image","api":"images","provider":"comfy",
	 "base_url":"/engine/image/v1","models":["detail-slider"],"model_rows":[],
	 "loras":[{"id":"detail-slider","files":[{"flag":"","s3_key":"image/loras/detail_slider.safetensors"}]}]}]}`)
	rem := newTestRemotes(t, srv.URL, "")
	reg := newTestRemoteRegistry(rem)

	rem.RefreshAll(ctx, newEngineRemoteHost(reg, nil))

	e := reg.Get("image")
	if e == nil {
		t.Fatalf("rows = %v", reg.ByKey)
	}
	rows := mirrorOf(t, e)
	if len(rows) != 1 || !engineModelIsLora(rows[0]) {
		t.Fatalf("rows = %+v, want one LoRA", rows)
	}
	if rows[0].Files[0].S3Key != "image/loras/detail_slider.safetensors" {
		t.Errorf("file = %+v, want the wire's own `s3_key` spelling read", rows[0].Files[0])
	}
	if e.Catalog.HasModels(ctx) {
		t.Error("HasModels = true for a catalogue of LoRAs alone — the far engine would be woken to run nothing")
	}
	if ids := e.ModelIDs(ctx); len(ids) != 0 {
		t.Errorf("model ids = %v, want none: a LoRA is not something a launch menu can offer", ids)
	}
}

// --- decision 2: the row appears when the far fleet answers -----------------------

// The far fleet is down when this process starts, which is the ordinary case for a laptop that
// boots before its VPN. Nothing is borrowed and nothing panics; the row arrives on the first
// fetch that succeeds, through the same Adopt() the table reloader uses.
func TestRemoteRowIsAdoptedOnceTheFarFleetAnswers(t *testing.T) {
	ctx := context.Background()
	far, srv := newFarFleet(t, "")
	far.answers(http.StatusBadGateway, "")
	rem := newTestRemotes(t, srv.URL, "")
	reg := newTestRemoteRegistry(rem)

	var buf bytes.Buffer
	done := captureLog(&buf)
	rem.RefreshAll(ctx, newEngineRemoteHost(reg, nil))
	done()
	if len(reg.ByKey) != 0 {
		t.Fatalf("a failed fetch produced rows: %v", reg.ByKey)
	}
	if !strings.Contains(buf.String(), srv.URL) {
		t.Errorf("the failure was logged as %q, want the far URL an operator can go and look at", buf.String())
	}

	far.answers(http.StatusOK, farCatalogBody(t, farImageEngine(t)))
	rem.RefreshAll(ctx, newEngineRemoteHost(reg, nil))

	e := reg.Get("image")
	if e == nil {
		t.Fatalf("the row did not arrive on the fetch that succeeded: %v", reg.ByKey)
	}
	if e.Catalog.Source == nil {
		t.Fatal("the adopted row reads the database rather than the mirror")
	}
	if len(e.Catalog.List(ctx)) != 2 {
		t.Errorf("rows = %+v", e.Catalog.List(ctx))
	}
	// Adopted rows are built by the registry's own builder — an engine assembled anywhere else
	// would be missing whatever the rest of this process assumes a row has.
	if reg.Build == nil {
		t.Error("reg.build is nil, so adopt() answers false and a borrowing CP never gets a row")
	}
}

// The same thing on the real lane: a Control Plane whose entire engine declaration is the two
// remote variables. Four gates used to stop it — the registry gate, the empty-table gate, the
// builder that was attached only with AWS, and a poller that needed SSM — and falling through
// any of them leaves `/engine/…` unrouted.
func TestBorrowingOnlyCPAdoptsThroughTheRealBuilder(t *testing.T) {
	ctx := t.Context()
	_, srv := newFarFleet(t, farCatalogBody(t, farImageEngine(t)))
	t.Setenv("AF_ENGINES_SSM_PARAM", "")
	t.Setenv("AF_ENGINES_JSON", "")
	t.Setenv("AF_COMFY_URL", "")
	t.Setenv("AF_REMOTE_ENGINE_URL", srv.URL)
	t.Setenv("AF_REMOTE_ENGINE_TOKEN", "afei_borrower-membership")
	t.Setenv("AF_REMOTE_ENGINE_KEYS", "image")

	reg := newEngineRegistry(ctx, nil)
	if reg == nil {
		t.Fatal("a CP that declares nothing but AF_REMOTE_ENGINE_URL got no registry at all, " +
			"so registerEngineRoutes would not even route /engine/…")
	}
	// The poll's first tick is immediate rather than an interval away, so that a launch menu is
	// not empty for ten minutes after a restart. It runs on its own goroutine; this waits for it.
	e := waitForBorrowedRow(t, reg, "image")
	if !e.Def.Remote() || e.Def.Provider != "comfy" {
		t.Errorf("def = %+v, want the far declaration", e.Def)
	}
	if e.Remote == nil || e.Catalog.Source == nil {
		t.Fatal("the real builder gave the remote row no mirror to read")
	}
	awaitRemotePollExit(t, reg)
	if got := e.ModelIDs(ctx); !reflect.DeepEqual(got, []string{"comfy/sdxl-base-1.0"}) {
		t.Errorf("model ids = %v, want the borrowed checkpoint", got)
	}
	if !e.Def.NotManagedHere() {
		t.Error("the borrowed row would be given an ECS service to move a desired count on")
	}
}

// waitForBorrowedRow waits for the catalogue poll's first tick to adopt a role.
func waitForBorrowedRow(t *testing.T, reg *engineRegistry, key string) *engineRuntimeState {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if e := reg.Get(key); e != nil {
			return e
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s row five seconds after the registry was built", key)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Run's contract is that it blocks until ctx ends, so the caller owns the goroutine and can wait
// for it. newEngineRegistry relies on that to close PollDone; a Run that spawned its own goroutine
// and returned would close it at once and the cleanup wait in awaitRemotePollExit would pass.
func TestRemotesRunBlocksUntilItsContextEnds(t *testing.T) {
	// A bubble with an in-memory far fleet: Run's only waits are the poll ticker and ctx, so
	// synctest.Wait returns exactly when the first fetch is done and Run is parked in its loop.
	// No wall-clock grace period is involved, which is what a stalled log write would defeat.
	synctest.Test(t, func(t *testing.T) {
		doer := remoteDoerFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"engines":[]}`)),
			}, nil
		})
		rem := engine.NewRemotesFor("http://far.invalid", "afei_borrower", nil, doer)
		reg := newTestRemoteRegistry(rem)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		returned := make(chan struct{})
		go func() {
			defer close(returned)
			rem.Run(ctx, newEngineRemoteHost(reg, nil))
		}()

		synctest.Wait()
		select {
		case <-returned:
			t.Fatal("Run returned after the first fetch while its context was still live")
		default:
		}

		cancel()
		synctest.Wait()
		select {
		case <-returned:
		default:
			t.Fatal("Run did not return after its context was cancelled")
		}
	})
}

// remoteDoerFunc answers the far fleet's calls from memory.
type remoteDoerFunc func(*http.Request) (*http.Response, error)

func (f remoteDoerFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

// awaitRemotePollExit makes cleanup wait for the poll a newEngineRegistry(t.Context()) started;
// t.Context is cancelled before cleanups run. Left running, its next fetch fails once the test
// server is gone and logs into a later test's captureLog (the package runs past the 2-minute
// interval).
func awaitRemotePollExit(t *testing.T, reg *engineRegistry) {
	t.Helper()
	if reg.PollDone == nil {
		t.Fatal("the registry started no borrowed-catalogue poll to wait for")
	}
	t.Cleanup(func() { <-reg.PollDone })
}

// --- decision 7: what a second fetch may and may not change -----------------------

// A role the far administrator switches off DISAPPEARS from its catalogue rather than being
// reported empty. The mirror has to follow it down to an empty list — and to an empty list
// rather than to nothing, because a catalogue that cannot be read at all answers "there are
// models" and then 404s every one of them.
func TestRemoteMirrorEmptiesWhenTheFarRoleIsSwitchedOff(t *testing.T) {
	ctx := context.Background()
	far, srv := newFarFleet(t, farCatalogBody(t, farImageEngine(t)))
	rem := newTestRemotes(t, srv.URL, "")
	reg := newTestRemoteRegistry(rem)

	rem.RefreshAll(ctx, newEngineRemoteHost(reg, nil))
	e := reg.Get("image")
	if e == nil || len(mirrorOf(t, e)) != 2 {
		t.Fatalf("the first fetch did not mirror the role: %v", reg.ByKey)
	}
	// A request arrives while the role is still offered, which leaves the row's ten-second cache
	// warm — the state the switch-off has to get past rather than wait out.
	if len(e.Catalog.List(ctx)) != 2 {
		t.Fatalf("the row's catalogue answers %+v", e.Catalog.List(ctx))
	}

	far.answers(http.StatusOK, `{"engines":[]}`)
	rem.RefreshAll(ctx, newEngineRemoteHost(reg, nil))

	// The row stays. Removing a live row is not something the registry supports, and it does not
	// need to: an empty catalogue is already refused with `engine_unavailable`.
	if reg.Get("image") != e {
		t.Fatalf("the row was taken out of the registry: %v", reg.ByKey)
	}
	if rows := mirrorOf(t, e); len(rows) != 0 {
		t.Errorf("mirror = %+v, want no models", rows)
	}
	// Through the reader a request uses, which means the ten-second cache was dropped as well.
	if rows := e.Catalog.List(ctx); rows == nil || len(rows) != 0 {
		t.Errorf("the row's catalogue answers %+v, want an empty list within the same second", rows)
	}
	if e.Catalog.HasModels(ctx) {
		t.Error("HasModels = true for a role the far fleet switched off")
	}
	if e.Warm(ctx) {
		t.Error("the row is still warm although the far fleet no longer offers it")
	}
}

// A fetch that fails is not an answer of "no models". It has to keep the previous one: the false
// direction takes a borrowed engine out of the launch menu and answers 503 to whoever was using
// it, over a blip.
func TestRemoteMirrorSurvivesAFailedFetch(t *testing.T) {
	ctx := context.Background()
	far, srv := newFarFleet(t, farCatalogBody(t, farImageEngine(t)))
	rem := newTestRemotes(t, srv.URL, "")
	reg := newTestRemoteRegistry(rem)
	rem.RefreshAll(ctx, newEngineRemoteHost(reg, nil))
	e := reg.Get("image")
	if e == nil {
		t.Fatalf("rows = %v", reg.ByKey)
	}

	for _, broken := range []struct {
		status int
		body   string
	}{
		{http.StatusUnauthorized, ""},                   // the borrowing membership was removed
		{http.StatusOK, "<html>a proxy said no</html>"}, // something that is not a catalogue
	} {
		far.answers(broken.status, broken.body)
		rem.RefreshAll(ctx, newEngineRemoteHost(reg, nil))
		if rows := mirrorOf(t, e); len(rows) != 2 {
			t.Fatalf("after %d the mirror is %+v, want the previous answer kept", broken.status, rows)
		}
		if !e.Warm(ctx) {
			t.Errorf("after %d the row went cold", broken.status)
		}
	}
}

// 🔴 A key a local row already holds is not borrowed. The registry is one map keyed by role, so
// replacing a managed row would leave its ECS service running with nobody to stop it — the
// direction engineTableWithEnvRow already takes for AF_COMFY_URL.
func TestRemoteCatalogueDoesNotReplaceALocalRow(t *testing.T) {
	ctx := context.Background()
	_, srv := newFarFleet(t, farCatalogBody(t, farImageEngine(t), farLLMEngine(t)))
	rem := newTestRemotes(t, srv.URL, "")
	reg := newTestRemoteRegistry(rem)
	local := &engineRuntimeState{
		Def: engineDef{Key: "image", API: engineAPIImages, Provider: "sdcpp",
			Service: "af-image", URL: "http://image.af.internal:8080"},
		Catalog: newEngineCatalog(nil, "image"),
	}
	reg.ByKey["image"] = local

	var buf bytes.Buffer
	done := captureLog(&buf)
	rem.RefreshAll(ctx, newEngineRemoteHost(reg, nil))
	done()

	if reg.Get("image") != local {
		t.Fatal("the borrowed row replaced the managed one, which leaves its ECS service with nobody to stop it")
	}
	if local.Def.Remote() || local.Def.Service != "af-image" || local.Def.Provider != "sdcpp" {
		t.Errorf("the local row was rewritten: %+v", local.Def)
	}
	if local.Catalog.Source != nil {
		t.Error("the local row's catalogue was pointed at the far fleet's mirror")
	}
	// Not even mirrored: nothing reads it, and a mirror kept for a role somebody else serves is
	// a second answer to "what does this engine offer".
	if rows, _ := rem.ForKey("image").CatalogSource()(ctx); len(rows) != 0 {
		t.Errorf("a mirror was kept for the local role: %+v", rows)
	}
	if !strings.Contains(buf.String(), "already served by a managed row") {
		t.Errorf("log = %q, want a line naming why the far declaration was refused", buf.String())
	}
	// The other role is unaffected — one conflict does not cost the rest of the catalogue.
	if reg.Get("llm") == nil {
		t.Error("the llm role was not borrowed")
	}
}

// `api` and `provider` are the far administrator's to state and are never guessed here: an image
// role is `comfy` on one deployment and `sdcpp` on another, and the Workspace composes a
// completely different request for each. A row without an `api` is a wrong URL answering with
// JSON, or a role this process already borrows that has gone away — never a new engine.
func TestRemoteCatalogueRefusesARowWithNoAPI(t *testing.T) {
	ctx := context.Background()
	_, srv := newFarFleet(t, `{"engines":[{"key":"image","models":["x"],"model_rows":[{"id":"x"}]},{"models":["y"]}]}`)
	rem := newTestRemotes(t, srv.URL, "")
	reg := newTestRemoteRegistry(rem)

	rem.RefreshAll(ctx, newEngineRemoteHost(reg, nil))

	if len(reg.ByKey) != 0 {
		t.Errorf("rows = %v, want nothing taken on from a declaration that names no api", reg.ByKey)
	}
}

// AF_REMOTE_ENGINE_KEYS is the operator's filter, and a role left out of it is neither borrowed
// nor mirrored.
func TestRemoteCatalogueBorrowsOnlyTheDeclaredKeys(t *testing.T) {
	ctx := context.Background()
	_, srv := newFarFleet(t, farCatalogBody(t, farImageEngine(t), farLLMEngine(t)))
	rem := newTestRemotes(t, srv.URL, " image ")
	reg := newTestRemoteRegistry(rem)

	rem.RefreshAll(ctx, newEngineRemoteHost(reg, nil))

	if reg.Get("image") == nil {
		t.Error("the declared role was not borrowed")
	}
	if e := reg.Get("llm"); e != nil {
		t.Errorf("llm = %+v, want a role the operator did not ask for left alone", e.Def)
	}
}

// --- decision 7: telling the workspaces ------------------------------------------

// farImageEngineWith is farImageEngine with the model list and the warm id under the test's
// control, so a change to the CATALOGUE and a change to WHAT IS LOADED can be told apart.
func farImageEngineWith(t *testing.T, warm string, ids ...string) map[string]any {
	t.Helper()
	def := engineDef{Key: "image", API: engineAPIImages, Provider: "comfy",
		Service: "af-image", URL: "http://image.far.invalid:8188"}
	models := make([]store.EngineModel, 0, len(ids))
	for _, id := range ids {
		models = append(models, store.EngineModel{
			Role: "image", ID: id, Kind: "checkpoint", Enabled: true, BaseModel: "sdxl",
			Files: []store.EngineModelFile{{S3Key: "image/checkpoints/" + id + ".safetensors"}},
		})
	}
	return enginegw.CatalogRowFor(def, models, warm, "")
}

// 🔥 A borrowed catalogue used to move in silence: decision 7's push was wired to this
// deployment's own admin routes only, so a checkpoint enabled on the far fleet reached a running
// session on the Agent's own ten-minute TTL and not before. Measured 2026-09-15 as "the model is
// in the panel but generate_image cannot see it".
//
// The three negative controls are the point of the test: a poll that answers the same thing, and
// a poll that only says a different checkpoint is loaded, must NOT wake every workspace — a push
// per tick is a fan-out every two minutes forever.
func TestBorrowedCatalogueChangeTellsTheWorkspaces(t *testing.T) {
	pushed := make(chan string, 8)
	orig := notifyEngineCatalogChanged
	notifyEngineCatalogChanged = func(_ context.Context, _ *manager, key string) { pushed <- key }
	t.Cleanup(func() { notifyEngineCatalogChanged = orig })
	// The fan-out is detached (`go notify…`), so a test that read the channel straight away would
	// pass on a race. Waiting is what makes "no push" mean it.
	settle := func(t *testing.T, want int, what string) {
		t.Helper()
		deadline := time.After(2 * time.Second)
		got := 0
		for got < want {
			select {
			case <-pushed:
				got++
			case <-deadline:
				t.Fatalf("%s: %d push(es), want %d", what, got, want)
			}
		}
		select {
		case k := <-pushed:
			t.Fatalf("%s: an extra push for %q", what, k)
		case <-time.After(150 * time.Millisecond):
		}
	}

	ctx := context.Background()
	far, srv := newFarFleet(t, farCatalogBody(t, farImageEngineWith(t, "sdxl-base", "sdxl-base", "anima")))
	rem := newTestRemotes(t, srv.URL, "")
	reg := newTestRemoteRegistry(rem)

	rem.RefreshAll(ctx, newEngineRemoteHost(reg, nil))
	settle(t, 1, "adopting a role nobody had")

	rem.RefreshAll(ctx, newEngineRemoteHost(reg, nil))
	settle(t, 0, "the same catalogue twice")

	far.answers(http.StatusOK, farCatalogBody(t, farImageEngineWith(t, "sdxl-base", "sdxl-base", "anima", "krea2")))
	rem.RefreshAll(ctx, newEngineRemoteHost(reg, nil))
	settle(t, 1, "a checkpoint enabled on the far fleet")

	// Only the loaded model moved. It changes a hint in a tool description and nothing a session
	// may ASK for, and it moves every time anyone over there generates with another checkpoint.
	far.answers(http.StatusOK, farCatalogBody(t, farImageEngineWith(t, "anima", "sdxl-base", "anima", "krea2")))
	rem.RefreshAll(ctx, newEngineRemoteHost(reg, nil))
	settle(t, 0, "a far engine that loaded a different checkpoint")

	// And the withdrawal direction: a session holding the old list must be told too.
	far.answers(http.StatusOK, farCatalogBody(t, farImageEngineWith(t, "anima", "sdxl-base", "anima")))
	rem.RefreshAll(ctx, newEngineRemoteHost(reg, nil))
	settle(t, 1, "a checkpoint withdrawn on the far fleet")
}
