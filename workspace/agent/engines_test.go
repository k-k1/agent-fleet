package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

func engineUsageHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
}

func postEngineUsage(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/engine/usage", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	handleEngineUsage(rec, r)
	return rec
}

func readLedger(t *testing.T) []usagex.Record {
	t.Helper()
	dir := filepath.Join(paths.AgentDataDir(), "usage", "raw")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("no ledger directory: %v", err)
	}
	var rows []usagex.Record
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if line == "" {
				continue
			}
			var r usagex.Record
			if err := json.Unmarshal([]byte(line), &r); err != nil {
				t.Fatalf("ledger line is not a Record: %v (%s)", err, line)
			}
			rows = append(rows, r)
		}
	}
	return rows
}

// The gateway is the only party that sees an engine's response, so it counts the tokens and
// posts them here — and the row has to land in the SAME ledger every other feature writes
// to, cut by session, or the usage graph simply has no engine column (ADR 0071 decision 9).
func TestEngineUsageLandsInTheLedger(t *testing.T) {
	engineUsageHome(t)
	rec := postEngineUsage(t, `{"feature":"engine.llm","provider":"llamacpp","session":"sess-a",
	  "model":"qwen3-coder-30b-a3b","in":23226,"out":57,"ms":12100,"ok":true,"measured":"exact"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	rows := readLedger(t)
	if len(rows) != 1 {
		t.Fatalf("ledger has %d rows, want 1", len(rows))
	}
	r := rows[0]
	if r.Feature != usagex.FeatureEngineLLM || r.Ref != "sess-a" {
		t.Errorf("feature/ref = %q/%q", r.Feature, r.Ref)
	}
	if r.In != 23226 || r.Out != 57 || r.Spend != 23283 {
		t.Errorf("in/out/spend = %d/%d/%d", r.In, r.Out, r.Spend)
	}
	if r.Measured != usagex.MeasuredExact {
		t.Errorf("measured = %q, want exact", r.Measured)
	}
	if r.Model != "qwen3-coder-30b-a3b" {
		t.Errorf("model = %q", r.Model)
	}
}

// An engine that reported nothing and an engine that reported zero spent are different
// facts. Writing 0/0 as "exact" would put free calls into the graph, which is the same
// failure mode ADR 0069 avoided for images by leaving them unmeasured rather than zeroed.
func TestEngineUsageUnreportedIsMeasuredNone(t *testing.T) {
	engineUsageHome(t)
	rec := postEngineUsage(t, `{"feature":"engine.llm","session":"s","in":0,"out":0,"ok":true,"measured":"exact"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	rows := readLedger(t)
	if len(rows) != 1 || rows[0].Measured != usagex.MeasuredNone {
		t.Fatalf("measured = %q, want none", rows[0].Measured)
	}
}

// The feature enumeration is frozen (ADR 0029 §2) and the Console translates it by exact
// key. A row whose feature is whatever the caller said would show up as an untranslated
// string in somebody's usage graph, so the route refuses it rather than storing it.
func TestEngineUsageRefusesAForeignFeature(t *testing.T) {
	engineUsageHome(t)
	for _, body := range []string{
		`{"feature":"assistant.chat","session":"s","in":1,"out":1}`,
		`{"feature":"","session":"s","in":1,"out":1}`,
	} {
		if rec := postEngineUsage(t, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", body, rec.Code)
		}
	}
	if _, err := os.Stat(filepath.Join(paths.AgentDataDir(), "usage", "raw")); err == nil {
		t.Error("a refused row still created the ledger")
	}
}

// No CP to ask means no engines, and everything on this side is a no-op — not an error, and
// not a launch that fails. This is what most deployments do.
func TestEngineSessionEnvIsEmptyWithoutAControlPlane(t *testing.T) {
	t.Setenv("AF_CP_BASE_URL", "")
	t.Setenv("AF_ENGINE_ISSUE_TOKEN", "")
	if got := engineSessionEnv("sess-a"); got != nil {
		t.Fatalf("engineSessionEnv = %v, want nil", got)
	}
}

// The token is bought per SESSION and cached, so a relaunch does not leave a trail of live
// credentials for one session — and the name in it is what the usage row is cut by.
func TestEngineSessionEnvMintsPerSessionAndCaches(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/engine/token" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req struct{ Session string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		asked = append(asked, req.Session)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token": "afe_" + req.Session, "expires_at": "2099-01-01T00:00:00Z",
		})
	}))
	defer srv.Close()
	t.Setenv("AF_CP_BASE_URL", srv.URL)
	t.Setenv("AF_ENGINE_ISSUE_TOKEN", "afei_test")
	engineTokenCache.Clear()

	got := engineSessionEnv("sess-a")
	if len(got) != 1 || got[0] != "AF_ENGINE_TOKEN=afe_sess-a" {
		t.Fatalf("env = %v", got)
	}
	if second := engineSessionEnv("sess-b"); len(second) != 1 || second[0] != "AF_ENGINE_TOKEN=afe_sess-b" {
		t.Fatalf("a second session got %v — the token is per session", second)
	}
	if again := engineSessionEnv("sess-a"); len(again) != 1 || again[0] != "AF_ENGINE_TOKEN=afe_sess-a" {
		t.Fatalf("cached read = %v", again)
	}
	if len(asked) != 2 {
		t.Fatalf("the CP was asked %d times for 3 launches (%v) — the cache is not holding", len(asked), asked)
	}
}

// --- the catalogue, and the two things it feeds (ADR 0071 P1) --------------------

// engineCatalogStub answers /internal/engine/catalog with `rows` and mints a token per ask,
// echoing back which engine was asked for. It resets both caches, which are process-global.
func engineCatalogStub(t *testing.T, rows string) *[]string {
	t.Helper()
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/engine/catalog":
			_, _ = w.Write([]byte(`{"engines":[` + rows + `]}`))
		case "/internal/engine/token":
			var req struct{ Session, Key string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			asked = append(asked, req.Key+"/"+req.Session)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token": "afe_" + req.Key, "expires_at": "2099-01-01T00:00:00Z",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AF_CP_BASE_URL", srv.URL)
	t.Setenv("AF_ENGINE_ISSUE_TOKEN", "afei_test")
	engineTokenCache.Clear()
	engineCatalogState.mu.Lock()
	engineCatalogState.rows, engineCatalogState.at, engineCatalogState.ok = nil, time.Time{}, false
	engineCatalogState.mu.Unlock()
	t.Cleanup(func() {
		engineCatalogState.mu.Lock()
		engineCatalogState.rows, engineCatalogState.at, engineCatalogState.ok = nil, time.Time{}, false
		engineCatalogState.mu.Unlock()
		engineTokenCache.Clear()
	})
	return &asked
}

const engineRowLlm = `{"key":"llm","api":"chat","provider":"llamacpp","base_url":"/engine/llm/v1","models":["qwen3-coder-30b-a3b"]}`
const engineRowImage = `{"key":"image","api":"images","provider":"sdcpp","base_url":"/engine/image/v1","models":["sdxl-base-1.0"]}`

const engineRowLlmSized = `{"key":"llm","api":"chat","provider":"llamacpp","base_url":"/engine/llm/v1","models":["qwen3-coder-30b-a3b"],"context_tokens":32768,"max_output_tokens":4096}`

// The window the stack started llama-server with reaches opencode's config as a `limit`, or
// the model is listed with a context of 0 — which is how opencode reads a model it has never
// heard of, and it turns auto-compaction off at 0.
func TestSyncEngineProvidersCarriesTheDeclaredWindow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	engineCatalogStub(t, engineRowLlmSized)

	syncEngineProviders()

	b, err := os.ReadFile(filepath.Join(home, ".config", "opencode", "opencode.jsonc"))
	if err != nil {
		t.Fatalf("no opencode config written: %v", err)
	}
	var cfg struct {
		Provider map[string]struct {
			Models map[string]struct {
				Limit struct{ Context, Output int } `json:"limit"`
			} `json:"models"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	got := cfg.Provider["llamacpp"].Models["qwen3-coder-30b-a3b"].Limit
	if got.Context != 32768 || got.Output != 4096 {
		t.Errorf("limit = %+v\n%s", got, b)
	}
}

// The image engine must not become an opencode provider. It answers /v1/images/generations
// and nothing else, so `sdcpp/sdxl-base-1.0` in the launch menu would be a model you can
// pick and then cannot talk to.
func TestSyncEngineProvidersWritesOnlyChatEngines(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	engineCatalogStub(t, engineRowLlm+","+engineRowImage)

	syncEngineProviders()

	b, err := os.ReadFile(filepath.Join(home, ".config", "opencode", "opencode.jsonc"))
	if err != nil {
		t.Fatalf("no opencode config written: %v", err)
	}
	var cfg struct {
		Provider map[string]any `json:"provider"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Provider["llamacpp"]; !ok {
		t.Errorf("the chat engine is missing from %v", cfg.Provider)
	}
	if _, ok := cfg.Provider["sdcpp"]; ok {
		t.Error("the image engine was written as a chat provider — it would appear in the launch menu")
	}
}

// The image tool's transport: the images engine, an absolute URL through the CP, and a token
// minted for THAT engine (a token carries the engine it opens, and the gateway refuses one
// presented at another).
func TestEngineImageConnFindsTheImagesEngine(t *testing.T) {
	asked := engineCatalogStub(t, engineRowLlm+","+engineRowImage)
	base := os.Getenv("AF_CP_BASE_URL")

	conn, ok := engineImageConn(context.Background(), "image")
	if !ok {
		t.Fatal("no image engine found in a catalogue that has one")
	}
	if conn.BaseURL != base+"/engine/image/v1" {
		t.Errorf("base url = %q", conn.BaseURL)
	}
	if conn.Token != "afe_image" || len(*asked) != 1 || (*asked)[0] != "image/" {
		t.Errorf("token = %q, asks = %v — want one workspace-scoped ask for the image engine",
			conn.Token, *asked)
	}
	if len(conn.Models) != 1 || conn.Models[0] != "sdxl-base-1.0" {
		t.Errorf("models = %v", conn.Models)
	}
	// A second call is served from the caches: this sits behind Ready(), which a client calls
	// on every tools/list.
	if _, _ = engineImageConn(context.Background(), "image"); len(*asked) != 1 {
		t.Errorf("asks after a second lookup = %v — the token cache is not holding", *asked)
	}
}

// A deployment with only the llm role — which is every deployment until an image checkpoint
// is staged — has no image provider, and that is a quiet no, not an error.
func TestEngineImageConnIsAbsentWithoutAnImageEngine(t *testing.T) {
	engineCatalogStub(t, engineRowLlm)
	if _, ok := engineImageConn(context.Background(), "image"); ok {
		t.Fatal("found an image engine in a catalogue that has none")
	}
}

// ADR 0082 decision 1: two images rows on one deployment are two independent provider
// instances, and engineImageConn must key off each row's OWN key — never its provider FIELD,
// which now names only the client implementation (comfy vs openai-compat) and can repeat across
// rows. Asking for a provider KIND that is nobody's key must come back exactly as if the row did
// not exist, not find some row that merely shares the kind.
func TestEngineImageConnKeysByRowKey(t *testing.T) {
	const comfyLan = `{"key":"comfy-lan","api":"images","provider":"comfy","base_url":"/engine/comfy-lan/v1","models":["sdxl-base-1.0"]}`
	engineCatalogStub(t, engineRowLlm+","+engineRowImage+","+comfyLan)

	if _, ok := engineImageConn(context.Background(), "sdcpp"); ok {
		t.Fatal("a lookup by provider KIND answered — engineImageConn must match the row's key, not sdcpp")
	}
	if _, ok := engineImageConn(context.Background(), "comfy"); ok {
		t.Fatal("a lookup by provider KIND answered — engineImageConn must match the row's key, not comfy")
	}
	image, ok := engineImageConn(context.Background(), "image")
	if !ok {
		t.Fatal("the image row did not answer its own key")
	}
	lan, ok := engineImageConn(context.Background(), "comfy-lan")
	if !ok {
		t.Fatal("the comfy-lan row did not answer its own key")
	}
	if image.BaseURL == lan.BaseURL {
		t.Errorf("both rows resolved to %q — two distinct keys must reach two distinct URLs", image.BaseURL)
	}
}

// The comfy provider (ADR 0072 P2) reads BaseModel, Files and Warm off the catalogue — none of
// which sdcpp ever asked for. This fixes the wire-to-EngineConn translation, including the
// sd.cpp flag spelling surviving unchanged (imagegen.EngineFile's own contract) and the S3 key
// being cut down to its basename (what the fetch sidecar actually names the file on disk).
func TestEngineImageConnTranslatesComfyFields(t *testing.T) {
	const row = `{"key":"image","api":"images","provider":"comfy","base_url":"/engine/image/v1",` +
		`"models":["klein-4b","sdxl-base-1.0"],"model_rows":[` +
		`{"id":"klein-4b","base_model":"flux2-klein","warm":true,"files":[` +
		`{"flag":"--diffusion-model","s3_key":"image/diffusion_models/flux-2-klein-4b.safetensors"},` +
		`{"flag":"--clip_l","s3_key":"image/text_encoders/qwen_3_4b.safetensors"},` +
		`{"flag":"--vae","s3_key":"image/vae/flux2-vae.safetensors"}]},` +
		`{"id":"sdxl-base-1.0","base_model":"sdxl","files":[` +
		`{"s3_key":"image/checkpoints/sd_xl_base_1.0.safetensors"}]}]}`
	engineCatalogStub(t, engineRowLlm+","+row)

	conn, ok := engineImageConn(context.Background(), "image")
	if !ok {
		t.Fatal("no comfy engine found")
	}
	if conn.Warm != "klein-4b" {
		t.Errorf("warm = %q, want klein-4b", conn.Warm)
	}
	if got := conn.BaseModel["klein-4b"]; got != "flux2-klein" {
		t.Errorf("base model = %q", got)
	}
	if got := conn.BaseModel["sdxl-base-1.0"]; got != "sdxl" {
		t.Errorf("base model = %q", got)
	}
	kleinFiles := conn.Files["klein-4b"]
	if len(kleinFiles) != 3 {
		t.Fatalf("klein files = %#v", kleinFiles)
	}
	if kleinFiles[0].Flag != "--diffusion-model" || kleinFiles[0].Name != "flux-2-klein-4b.safetensors" {
		t.Errorf("klein diffusion-model file = %#v", kleinFiles[0])
	}
	sdxlFiles := conn.Files["sdxl-base-1.0"]
	if len(sdxlFiles) != 1 || sdxlFiles[0].Flag != "" || sdxlFiles[0].Name != "sd_xl_base_1.0.safetensors" {
		t.Errorf("sdxl files = %#v", sdxlFiles)
	}
}

// ADR 0072 phase P3: the LoRAs ride a list of their own next to model_rows, and the two must
// stay apart at both ends — a LoRA reaches generate_image's `loras` and must never reach its
// `model` enum, because a LoRA is not something an engine can be started with.
func TestEngineImageConnTranslatesLoras(t *testing.T) {
	const row = `{"key":"image","api":"images","provider":"comfy","base_url":"/engine/image/v1",` +
		`"models":["sdxl-base-1.0"],"model_rows":[` +
		`{"id":"sdxl-base-1.0","base_model":"sdxl","files":[{"s3_key":"image/checkpoints/sd_xl_base_1.0.safetensors"}]}],` +
		`"loras":[` +
		`{"id":"watercolor-v2","base_model":"sdxl","description":"soft watercolour",` +
		`"files":[{"s3_key":"image/loras/watercolor_v2.safetensors"}]},` +
		`{"id":"no-file","base_model":"sdxl"}]}`
	engineCatalogStub(t, engineRowLlm+","+row)

	conn, ok := engineImageConn(context.Background(), "image")
	if !ok {
		t.Fatal("no comfy engine found")
	}
	if len(conn.Loras) != 1 {
		t.Fatalf("loras = %#v, want the one with a file (a row that cannot be loaded is dropped)", conn.Loras)
	}
	got := conn.Loras[0]
	if got.ID != "watercolor-v2" || got.BaseModel != "sdxl" || got.Description != "soft watercolour" {
		t.Errorf("lora = %#v", got)
	}
	// The basename, because ComfyUI's lora_name is an enumeration over its own models/loras
	// directory — which is what the box's `image/loras/` prefix is mounted as.
	if got.File != "watercolor_v2.safetensors" {
		t.Errorf("lora file = %q, want the on-disk basename", got.File)
	}
	for _, id := range conn.Models {
		if id == "watercolor-v2" {
			t.Error("a LoRA reached the checkpoint list — it would appear in generate_image's model enum")
		}
	}
}

// One token per (engine, scope). Presenting the llm token to /engine/image/v1 is refused by
// the gateway — the claim doing its job — so the cache must not hand the same value to both.
func TestEngineTokenIsCachedPerEngine(t *testing.T) {
	asked := engineCatalogStub(t, engineRowLlm+","+engineRowImage)
	if got := engineToken(context.Background(), "llm", "sess-a"); got != "afe_llm" {
		t.Fatalf("llm token = %q", got)
	}
	if got := engineToken(context.Background(), "image", "sess-a"); got != "afe_image" {
		t.Fatalf("image token = %q — the cache is keyed by scope alone", got)
	}
	if got := engineToken(context.Background(), "llm", "sess-a"); got != "afe_llm" {
		t.Fatalf("cached llm token = %q", got)
	}
	if len(*asked) != 2 {
		t.Fatalf("asks = %v, want one per engine", *asked)
	}
}

// The `model_rows` a router engine sends, all the way through to opencode's config: two models
// in one provider, each with its OWN window (ADR 0072 decision 3).
//
// This is the whole of the "two models in the launch menu" claim as the Agent can check it. The
// launch menu itself is opencode reading this file, and what makes each entry usable is its
// `limit`: a model listed without one is read as context 0, which switches auto-compaction off.
func TestSyncEngineProvidersWritesAWindowPerModel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	engineCatalogStub(t, `{"key":"llm","api":"chat","provider":"llamacpp","base_url":"/engine/llm/v1",`+
		`"models":["qwen3-coder-30b-a3b","qwen2.5-coder-1.5b"],`+
		`"context_tokens":32768,"max_output_tokens":4096,"model_rows":[`+
		`{"id":"qwen3-coder-30b-a3b","context_tokens":32768,"max_output_tokens":4096,"default":true},`+
		`{"id":"qwen2.5-coder-1.5b","context_tokens":8192,"max_output_tokens":2048}]}`)

	syncEngineProviders()

	b, err := os.ReadFile(filepath.Join(home, ".config", "opencode", "opencode.jsonc"))
	if err != nil {
		t.Fatalf("no opencode config written: %v", err)
	}
	var cfg struct {
		Provider map[string]struct {
			Models map[string]struct {
				Limit struct{ Context, Output int } `json:"limit"`
			} `json:"models"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	models := cfg.Provider["llamacpp"].Models
	if len(models) != 2 {
		t.Fatalf("the launch menu would offer %d model(s): %s", len(models), b)
	}
	if got := models["qwen3-coder-30b-a3b"].Limit; got.Context != 32768 || got.Output != 4096 {
		t.Errorf("the 30B's limit = %+v", got)
	}
	// ⚠️ The second model's own window, NOT the engine-wide 32,768. That number is the one the
	// stack seeded from ADR 0071, and letting it win here would advertise four times the context
	// this model was started with — the request is then refused by llama-server itself.
	if got := models["qwen2.5-coder-1.5b"].Limit; got.Context != 8192 || got.Output != 2048 {
		t.Errorf("the 1.5B's limit = %+v, want 8192/2048", got)
	}
}

// ADR 0084 decision 9: a tenant stripped of every engine role must lose the launch-menu
// provider block too, not keep the stale one from before the catalogue went empty. This is
// the transition the early `if len(rows) == 0 { return }` used to skip entirely — the CP's
// catalogue answering empty never reached WriteEngineProviders, so opencode kept offering a
// model the gateway would now refuse with engine_forbidden.
func TestSyncEngineProvidersClearsBlockOnEmptyCatalog(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	cfgPath := filepath.Join(home, ".config", "opencode", "opencode.jsonc")

	// Positive control: a non-empty catalogue must actually write the provider — otherwise a
	// green "block is gone" below could just as well mean the write path never ran at all.
	engineCatalogStub(t, engineRowLlm)
	syncEngineProviders()
	b, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("positive control: no opencode config written: %v", err)
	}
	var cfg struct {
		Provider map[string]any `json:"provider"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Provider["llamacpp"]; !ok {
		t.Fatalf("positive control: llamacpp missing from %v", cfg.Provider)
	}

	// Now the tenant loses every engine role: the catalogue answers empty.
	engineCatalogStub(t, "")
	syncEngineProviders()
	b, err = os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("no opencode config after the catalogue went empty: %v", err)
	}
	var after struct {
		Provider map[string]any `json:"provider"`
	}
	if err := json.Unmarshal(b, &after); err != nil {
		t.Fatal(err)
	}
	if _, ok := after.Provider["llamacpp"]; ok {
		t.Errorf("llamacpp still in the provider block after an empty catalogue: %s", b)
	}
}

// The name a member picks by (ADR 0090). 🔴 This walks the whole relay on purpose: the label
// crosses five hops (the CP's row, the catalogue JSON, engineCatalogModel, engineModelLabels,
// opencode's `name`), and a field dropped at any one of them is silent — `sessionWire` taught
// this fleet that lesson once already.
//
// The ids are the two the fix in ADR 0090 produces. Before it they were `qwen3.8-27b-ud` and
// `qwen3.8-27b-ud-2`, which is a launch menu offering a choice nobody could make.
func TestSyncEngineProvidersNamesTwoQuantisationsApart(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	engineCatalogStub(t, `{"key":"llm","api":"chat","provider":"llamacpp","base_url":"/engine/llm/v1",`+
		`"models":["qwen3.8-27b-ud-iq2_xxs","qwen3.8-27b-ud-iq2_s","seeded"],`+
		`"model_rows":[`+
		`{"id":"qwen3.8-27b-ud-iq2_xxs","label":"unsloth/Qwen3.8-27B-GGUF UD-IQ2_XXS"},`+
		`{"id":"qwen3.8-27b-ud-iq2_s","label":"unsloth/Qwen3.8-27B-GGUF UD-IQ2_S"},`+
		`{"id":"seeded"}]}`)

	syncEngineProviders()

	b, err := os.ReadFile(filepath.Join(home, ".config", "opencode", "opencode.jsonc"))
	if err != nil {
		t.Fatalf("no opencode config written: %v", err)
	}
	var cfg struct {
		Provider map[string]struct {
			Models map[string]struct {
				Name string `json:"name"`
			} `json:"models"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	models := cfg.Provider["llamacpp"].Models
	for id, want := range map[string]string{
		"qwen3.8-27b-ud-iq2_xxs": "unsloth/Qwen3.8-27B-GGUF UD-IQ2_XXS (self-hosted)",
		"qwen3.8-27b-ud-iq2_s":   "unsloth/Qwen3.8-27B-GGUF UD-IQ2_S (self-hosted)",
		// 🔴 A row the Control Plane composed no name for keeps the id, which is exactly what
		// every row did before this existed. The absence is the fallback, not a gap.
		"seeded": "seeded (self-hosted)",
	} {
		if got := models[id].Name; got != want {
			t.Errorf("%s is shown as %q, want %q", id, got, want)
		}
	}
	// And the KEY is still the id: it is what a request names and what the gateway routes on, so
	// a label that reached this side of the map would break every completion.
	if _, ok := models["unsloth/Qwen3.8-27B-GGUF UD-IQ2_S"]; ok {
		t.Error("a label was written as a model key")
	}
}

// The same name down the image road, which is a different relay with its own maps.
func TestEngineImageConnCarriesTheMemberFacingLabel(t *testing.T) {
	e := engineCatalogRow{
		Key: "image", API: "images", Provider: "comfy", BaseURL: "/engine/image/v1",
		Models: []string{"meinamix_meinav11"},
		ModelRows: []engineCatalogModel{
			{ID: "meinamix_meinav11", Label: "MeinaMix Meina V11"},
			{ID: "plain"},
		},
	}
	labels := engineImageLabels(e)
	if got := labels["meinamix_meinav11"]; got != "MeinaMix Meina V11" {
		t.Errorf("label = %q", got)
	}
	if _, ok := labels["plain"]; ok {
		t.Error("a row with no label got an empty entry — absent is what the form falls back on")
	}
	if engineImageLabels(engineCatalogRow{ModelRows: []engineCatalogModel{{ID: "a"}}}) != nil {
		t.Error("a catalogue with no labels answered a map rather than nil")
	}
}

// --- ADR 0093 phase 0: the window bounce (docs/log/99 §4.11) ---------------------

// enginePropsStubResult is what engineCatalogPropsStub observed, so a test can assert on it
// after syncEngineProviders runs.
type enginePropsStubResult struct {
	tokenAsked     []string // key+"/"+session, one per /internal/engine/token call
	propsRequested []string // key, one per /engine/{key}/props call
	propsAuth      map[string]string
}

// engineCatalogPropsStub is engineCatalogStub with one addition: a fake `/engine/{key}/props`
// route, keyed by engine key so one test can make one engine answer and another stay silent.
// status 0 means "never registered" (404, exactly like a Control Plane too old for the route)
// rather than 200 with an empty body.
func engineCatalogPropsStub(t *testing.T, rows string, propsStatus map[string]int, propsBody map[string]string) *enginePropsStubResult {
	t.Helper()
	res := &enginePropsStubResult{propsAuth: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/internal/engine/catalog":
			_, _ = w.Write([]byte(`{"engines":[` + rows + `]}`))
		case r.URL.Path == "/internal/engine/token":
			var req struct{ Session, Key string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			res.tokenAsked = append(res.tokenAsked, req.Key+"/"+req.Session)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token": "afe_" + req.Key, "expires_at": "2099-01-01T00:00:00Z",
			})
		case strings.HasPrefix(r.URL.Path, "/engine/") && strings.HasSuffix(r.URL.Path, "/props"):
			key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/engine/"), "/props")
			res.propsRequested = append(res.propsRequested, key)
			res.propsAuth[key] = r.Header.Get("Authorization")
			status, declared := propsStatus[key]
			if !declared {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(propsBody[key]))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AF_CP_BASE_URL", srv.URL)
	t.Setenv("AF_ENGINE_ISSUE_TOKEN", "afei_test")
	engineTokenCache.Clear()
	// Cleared here too, not only in TestSyncEngineProvidersRemembersTheLastMeasuredWindow (the
	// one test that deliberately wants it to persist ACROSS two syncEngineProviders calls within
	// itself): every other test in this file reuses the same "llm"/model-id keys, and a value
	// measured by an earlier test would otherwise survive into one asserting the catalogue's
	// declared number.
	engineMeasuredWindows.Clear()
	harnessEngineWindowCache.Clear() // same key space ("llm"), same cross-test leak risk
	engineCatalogState.mu.Lock()
	engineCatalogState.rows, engineCatalogState.at, engineCatalogState.ok = nil, time.Time{}, false
	engineCatalogState.mu.Unlock()
	t.Cleanup(func() {
		engineCatalogState.mu.Lock()
		engineCatalogState.rows, engineCatalogState.at, engineCatalogState.ok = nil, time.Time{}, false
		engineCatalogState.mu.Unlock()
		engineTokenCache.Clear()
		engineMeasuredWindows.Clear()
		harnessEngineWindowCache.Clear()
	})
	return res
}

func readOpencodeLimit(t *testing.T, home, provider, model string) (ctxTokens, output int) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, ".config", "opencode", "opencode.jsonc"))
	if err != nil {
		t.Fatalf("no opencode config written: %v", err)
	}
	var cfg struct {
		Provider map[string]struct {
			Models map[string]struct {
				Limit struct{ Context, Output int } `json:"limit"`
			} `json:"models"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	got := cfg.Provider[provider].Models[model].Limit
	return got.Context, got.Output
}

// The window ADR 0093 exists for: a box that is actually warm answers with the window
// llama-server started with, and THAT number — not the catalogue's declared one — is what
// reaches opencode's config as `limit.context`.
func TestSyncEngineProvidersOverridesWindowWhenWarm(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	res := engineCatalogPropsStub(t,
		`{"key":"llm","api":"chat","provider":"llamacpp","base_url":"/engine/llm/v1",`+
			`"models":["qwen3-coder-30b-a3b"],"context_tokens":32768,"max_output_tokens":4096,`+
			`"model_rows":[{"id":"qwen3-coder-30b-a3b","context_tokens":32768,"max_output_tokens":4096,"default":true}]}`,
		map[string]int{"llm": http.StatusOK},
		map[string]string{"llm": `{"default_generation_settings":{"n_ctx":65536}}`},
	)

	syncEngineProviders()

	ctxTokens, output := readOpencodeLimit(t, home, "llamacpp", "qwen3-coder-30b-a3b")
	if ctxTokens != 65536 {
		t.Errorf("context = %d, want the warm box's real 65536, not the catalogue's declared 32768", ctxTokens)
	}
	// The output cap is not what /props answers here, so the catalogue's own declaration stands.
	if output != 4096 {
		t.Errorf("output = %d, want the declared 4096 left alone", output)
	}
	if len(res.propsRequested) != 1 || res.propsRequested[0] != "llm" {
		t.Fatalf("props requested = %v, want exactly one for llm", res.propsRequested)
	}
	if res.propsAuth["llm"] != "Bearer afe_llm" {
		t.Errorf("props Authorization = %q, want the minted engine token", res.propsAuth["llm"])
	}
	// Workspace-scoped, like the image engine's token — this runs at boot and on every
	// catalogue push, never for one particular session.
	found := false
	for _, a := range res.tokenAsked {
		if a == "llm/" {
			found = true
		}
	}
	if !found {
		t.Errorf("token asked = %v, want a workspace-scoped (empty session) llm token", res.tokenAsked)
	}
}

// ADR 0093 段0 追补: a ROUTER-mode llama-server's /props describes the router, not the loaded
// model, so default_generation_settings.n_ctx there is 0 — and the Control Plane's Props()
// (control-plane/internal/enginegw/gateway.go's enginePropsAugmentRouterWindow) used to add the real window
// under router_selected_model. That field has since been replaced by router_models (see the two
// tests below), but a BORROWED row whose lending deployment's Control Plane predates the
// replacement still answers with only this older field — enginePropsWindow has to keep falling
// back to it, or such a deployment would never correct its catalogue-declared window at all.
func TestSyncEngineProvidersOverridesWindowFromRouterSelectedModel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	res := engineCatalogPropsStub(t,
		`{"key":"llm","api":"chat","provider":"llamacpp","base_url":"/engine/llm/v1",`+
			`"models":["qwen3.8-27b-uncensored-q4_k_m"],"context_tokens":32768,"max_output_tokens":4096,`+
			`"model_rows":[{"id":"qwen3.8-27b-uncensored-q4_k_m","context_tokens":32768,"max_output_tokens":4096,"default":true}]}`,
		map[string]int{"llm": http.StatusOK},
		map[string]string{"llm": `{"default_generation_settings":{"n_ctx":0},"model_path":"none","role":"router",` +
			`"router_selected_model":{"id":"qwen3.8-27b-uncensored-q4_k_m","n_ctx":262144}}`},
	)

	syncEngineProviders()

	ctxTokens, output := readOpencodeLimit(t, home, "llamacpp", "qwen3.8-27b-uncensored-q4_k_m")
	if ctxTokens != 262144 {
		t.Errorf("context = %d, want the router's real 262144 read from router_selected_model, not the catalogue's declared 32768", ctxTokens)
	}
	if output != 4096 {
		t.Errorf("output = %d, want the declared 4096 left alone", output)
	}
	if len(res.propsRequested) != 1 || res.propsRequested[0] != "llm" {
		t.Fatalf("props requested = %v, want exactly one for llm", res.propsRequested)
	}
}

// The current shape: control-plane/internal/enginegw/gateway.go's enginePropsAugmentRouterWindow reports
// router_models, an array of every id /v1/models actually listed, rather than a single guessed
// "selected" one. This is the same-id case (the loaded model happens to match the catalogue's
// declared default) — TestSyncEngineProvidersFilesWindowUnderTheLiveModelNotTheGuess below is the
// case where it does not.
func TestSyncEngineProvidersOverridesWindowFromRouterModels(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	res := engineCatalogPropsStub(t,
		`{"key":"llm","api":"chat","provider":"llamacpp","base_url":"/engine/llm/v1",`+
			`"models":["qwen3.8-27b-uncensored-q4_k_m"],"context_tokens":32768,"max_output_tokens":4096,`+
			`"model_rows":[{"id":"qwen3.8-27b-uncensored-q4_k_m","context_tokens":32768,"max_output_tokens":4096,"default":true}]}`,
		map[string]int{"llm": http.StatusOK},
		map[string]string{"llm": `{"default_generation_settings":{"n_ctx":0},"model_path":"none","role":"router",` +
			`"router_models":[{"id":"qwen3.8-27b-uncensored-q4_k_m","n_ctx":262144}]}`},
	)

	syncEngineProviders()

	ctxTokens, output := readOpencodeLimit(t, home, "llamacpp", "qwen3.8-27b-uncensored-q4_k_m")
	if ctxTokens != 262144 {
		t.Errorf("context = %d, want the router's real 262144 read from router_models, not the catalogue's declared 32768", ctxTokens)
	}
	if output != 4096 {
		t.Errorf("output = %d, want the declared 4096 left alone", output)
	}
	if len(res.propsRequested) != 1 || res.propsRequested[0] != "llm" {
		t.Fatalf("props requested = %v, want exactly one for llm", res.propsRequested)
	}
}

// The bug this test pins down (2026-09-20, a real sandbox deployment): a router's own
// max_instances: 1 means the model actually loaded does not have to be the catalogue's declared
// default. Before this was fixed on BOTH sides, the Control Plane's answer described whichever
// model /v1/models actually listed — but this side still filed that window under its OWN guessed
// id (the catalogue's default), mislabeling one model's live window as another's. This pins the
// fix: the id router_models actually names is what gets the measured window, and the catalogue's
// guessed default — which was never actually running — keeps ITS own declared window untouched.
func TestSyncEngineProvidersFilesWindowUnderTheLiveModelNotTheGuess(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	res := engineCatalogPropsStub(t,
		`{"key":"llm","api":"chat","provider":"llamacpp","base_url":"/engine/llm/v1",`+
			`"models":["qwen3.8-27b-uncensored-q4_k_m","llama-3.1-8b-instruct-q4_k_m"],`+
			`"context_tokens":9999,"max_output_tokens":1024,"model_rows":[`+
			`{"id":"qwen3.8-27b-uncensored-q4_k_m","context_tokens":32768,"max_output_tokens":4096,"default":true},`+
			`{"id":"llama-3.1-8b-instruct-q4_k_m","context_tokens":16384,"max_output_tokens":2048}]}`,
		map[string]int{"llm": http.StatusOK},
		map[string]string{"llm": `{"default_generation_settings":{"n_ctx":0},"model_path":"none","role":"router",` +
			// Deliberately NOT the catalogue's default above — the model actually loaded.
			`"router_models":[{"id":"llama-3.1-8b-instruct-q4_k_m","n_ctx":65536}]}`},
	)

	syncEngineProviders()

	liveCtx, liveOut := readOpencodeLimit(t, home, "llamacpp", "llama-3.1-8b-instruct-q4_k_m")
	if liveCtx != 65536 {
		t.Errorf("live model context = %d, want the measured 65536 filed under the model /props actually named", liveCtx)
	}
	if liveOut != 2048 {
		t.Errorf("live model output = %d, want its own declared 2048 left alone", liveOut)
	}
	guessedCtx, guessedOut := readOpencodeLimit(t, home, "llamacpp", "qwen3.8-27b-uncensored-q4_k_m")
	if guessedCtx != 32768 || guessedOut != 4096 {
		t.Errorf("guessed-default model limit = %d/%d, want its own declared 32768/4096 untouched — /props never said anything about it this time",
			guessedCtx, guessedOut)
	}
	if len(res.propsRequested) != 1 || res.propsRequested[0] != "llm" {
		t.Fatalf("props requested = %v, want exactly one for llm", res.propsRequested)
	}
}

// The other half of decision 7: an engine that is not answering /props leaves the catalogue's
// declared window exactly as it was. No retry, no wait — a 503 is read once and the sync moves
// on, which is the whole point of this route never running EnsureReady behind it.
func TestSyncEngineProvidersKeepsDeclaredWindowWhenEngineAsleep(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	res := engineCatalogPropsStub(t, engineRowLlmSized, map[string]int{"llm": http.StatusServiceUnavailable}, nil)

	syncEngineProviders()

	ctxTokens, output := readOpencodeLimit(t, home, "llamacpp", "qwen3-coder-30b-a3b")
	if ctxTokens != 32768 || output != 4096 {
		t.Errorf("limit = %d/%d, want the catalogue's declared 32768/4096 left standing", ctxTokens, output)
	}
	if len(res.propsRequested) != 1 {
		t.Fatalf("props requested %d time(s), want exactly one attempt (no retry)", len(res.propsRequested))
	}
}

// The same non-200-is-nothing-to-correct reading, pinned against the SPECIFIC status this
// process actually saw live during ADR 0093 phase 1's development (docs/log/99): a Control
// Plane whose binary predates PR #761 has no /engine/{key}/props route registered at all, so
// the request lands on Go's default NotFoundHandler — a bare "404 page not found" text body,
// not the gateway's own JSON error shape. enginePropsWindow's own rule ("anything other than
// 200 is 0") already covers this by construction (it does not branch on the body), and this
// test exists to keep it that way rather than to add a special case.
//
// The identical status was also seen through a BORROWED row (ADR 0079): far.propsTarget hits
// the LENDING deployment's own gateway, and when that far Control Plane's binary is the one
// still behind #761, its /engine/{key}/props answers the same bare 404 — a Control Plane's
// own generation, not this deployment's, decides whether the route exists. Both cases fall
// back to the catalogue's declared window identically; a local stub is enough to pin the
// shared code path either way.
func TestSyncEngineProvidersKeepsDeclaredWindowWhenPropsRouteIs404(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	// No "llm" entry in propsStatus: engineCatalogPropsStub's own default for an undeclared
	// key is a bare 404 with no body (:634-637), matching what was actually observed.
	res := engineCatalogPropsStub(t, engineRowLlmSized, map[string]int{}, nil)

	syncEngineProviders()

	ctxTokens, output := readOpencodeLimit(t, home, "llamacpp", "qwen3-coder-30b-a3b")
	if ctxTokens != 32768 || output != 4096 {
		t.Errorf("limit = %d/%d, want the catalogue's declared 32768/4096 left standing", ctxTokens, output)
	}
	if len(res.propsRequested) != 1 {
		t.Fatalf("props requested %d time(s), want exactly one attempt (no retry)", len(res.propsRequested))
	}
}

// A provider other than llamacpp has no /props to read (the Control Plane's own gate answers
// 404 for one — control-plane/internal/enginegw/gateway.go's Props()), so this side must not even ask.
func TestSyncEngineProvidersNeverAsksPropsForNonLlamacppProvider(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	res := engineCatalogPropsStub(t,
		`{"key":"llm2","api":"chat","provider":"other-chat-provider","base_url":"/engine/llm2/v1",`+
			`"models":["m"],"context_tokens":9999,"max_output_tokens":1024}`,
		map[string]int{"llm2": http.StatusOK},
		map[string]string{"llm2": `{"default_generation_settings":{"n_ctx":1}}`},
	)

	syncEngineProviders()

	if len(res.propsRequested) != 0 {
		t.Errorf("props requested = %v, want none — only llamacpp has a /props to read", res.propsRequested)
	}
	ctxTokens, _ := readOpencodeLimit(t, home, "other-chat-provider", "m")
	if ctxTokens != 9999 {
		t.Errorf("context = %d, want the catalogue's declared 9999 untouched", ctxTokens)
	}
}

// A measurement of ONE model on a router must not move the engine-wide fallback that every
// OTHER model on the same router falls back to. Before this was fixed, the warm model's real
// n_ctx replaced e.ContextTokens outright, and a second model with no model_rows entry of its
// own — which engineProviderEntry falls back to the engine-wide pair for — silently inherited
// a window /props never said anything about it.
func TestSyncEngineProvidersOnlyOverridesTheMeasuredModelsWindow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	res := engineCatalogPropsStub(t,
		`{"key":"llm","api":"chat","provider":"llamacpp","base_url":"/engine/llm/v1",`+
			`"models":["qwen3-coder-30b-a3b","unsized-model"],`+
			`"context_tokens":9999,"max_output_tokens":1024,"model_rows":[`+
			// Only "qwen3-coder-30b-a3b" has its own row; "unsized-model" is declared in
			// `models` but has none, so it falls back to the engine-wide pair above.
			`{"id":"qwen3-coder-30b-a3b","context_tokens":32768,"max_output_tokens":4096,"default":true}]}`,
		map[string]int{"llm": http.StatusOK},
		map[string]string{"llm": `{"default_generation_settings":{"n_ctx":65536}}`},
	)

	syncEngineProviders()

	if len(res.propsRequested) != 1 {
		t.Fatalf("props requested = %v, want exactly one", res.propsRequested)
	}
	measured, out := readOpencodeLimit(t, home, "llamacpp", "qwen3-coder-30b-a3b")
	if measured != 65536 || out != 4096 {
		t.Errorf("the measured model's limit = %d/%d, want 65536/4096", measured, out)
	}
	// The model /props never described keeps the catalogue's own engine-wide declaration,
	// 9999 — never the OTHER model's measured 65536.
	unsized, unsizedOut := readOpencodeLimit(t, home, "llamacpp", "unsized-model")
	if unsized != 9999 || unsizedOut != 1024 {
		t.Errorf("the unmeasured model's limit = %d/%d, want the untouched engine-wide 9999/1024", unsized, unsizedOut)
	}
}

// The other half of decision 7's fix: a value actually measured while the box was warm must
// survive the box going back to sleep. Reverting to the catalogue's declared number on every
// sleep would rewrite opencode's config — and, through WriteEngineProviders' before/after
// compare, ask for a `serve` restart — on the GPU's own idle schedule, for a model whose real
// window never changed.
func TestSyncEngineProvidersRemembersTheLastMeasuredWindow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	rows := `{"key":"llm","api":"chat","provider":"llamacpp","base_url":"/engine/llm/v1",` +
		`"models":["qwen3-coder-30b-a3b"],"context_tokens":32768,"max_output_tokens":4096,` +
		`"model_rows":[{"id":"qwen3-coder-30b-a3b","context_tokens":32768,"max_output_tokens":4096,"default":true}]}`

	var propsCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/engine/catalog":
			_, _ = w.Write([]byte(`{"engines":[` + rows + `]}`))
		case "/internal/engine/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token": "afe_llm", "expires_at": "2099-01-01T00:00:00Z",
			})
		case "/engine/llm/props":
			propsCalls++
			if propsCalls == 1 {
				_, _ = w.Write([]byte(`{"default_generation_settings":{"n_ctx":65536}}`))
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable) // asleep on every call after the first
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AF_CP_BASE_URL", srv.URL)
	t.Setenv("AF_ENGINE_ISSUE_TOKEN", "afei_test")
	engineTokenCache.Clear()
	engineMeasuredWindows.Clear()
	engineCatalogState.mu.Lock()
	engineCatalogState.rows, engineCatalogState.at, engineCatalogState.ok = nil, time.Time{}, false
	engineCatalogState.mu.Unlock()
	t.Cleanup(func() {
		engineCatalogState.mu.Lock()
		engineCatalogState.rows, engineCatalogState.at, engineCatalogState.ok = nil, time.Time{}, false
		engineCatalogState.mu.Unlock()
		engineTokenCache.Clear()
		engineMeasuredWindows.Clear()
	})

	syncEngineProviders()
	ctxTokens, _ := readOpencodeLimit(t, home, "llamacpp", "qwen3-coder-30b-a3b")
	if ctxTokens != 65536 {
		t.Fatalf("first sync (warm): context = %d, want the measured 65536", ctxTokens)
	}

	// Force the second call to actually re-fetch the catalogue and re-ask /props, rather than
	// answering off the 10-minute TTL.
	engineCatalogState.mu.Lock()
	engineCatalogState.at = time.Time{}
	engineCatalogState.mu.Unlock()

	syncEngineProviders()
	ctxTokens, _ = readOpencodeLimit(t, home, "llamacpp", "qwen3-coder-30b-a3b")
	if ctxTokens != 65536 {
		t.Errorf("second sync (now asleep): context = %d, want the last MEASURED 65536 left standing, not reverted to the declared 32768", ctxTokens)
	}
	if propsCalls != 2 {
		t.Fatalf("props called %d time(s), want exactly 2 (one per sync)", propsCalls)
	}
}

// --- ADR 0093 phase 1's harnessEngineWindow cache ---------------------------------

// harnessEngineWindow is called once per chat SEND (unlike syncEngineProviders, called once
// at boot / per catalogue push), so an uncached call would pay enginePropsWindow's own
// round trip on every single turn. A warm answer is cached across calls within the TTL.
func TestHarnessEngineWindowCachesAWarmAnswer(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // harnessEngineWindowUncached now checks a member connection (docs/log/107) first; isolate from the real secrets store
	res := engineCatalogPropsStub(t, engineRowLlmSized,
		map[string]int{"llm": http.StatusOK},
		map[string]string{"llm": `{"default_generation_settings":{"n_ctx":65536}}`})

	if got := harnessEngineWindow(context.Background(), "llm"); got != 65536 {
		t.Fatalf("first call = %d, want the measured 65536", got)
	}
	if got := harnessEngineWindow(context.Background(), "llm"); got != 65536 {
		t.Fatalf("second call = %d, want the cached 65536", got)
	}
	if len(res.propsRequested) != 1 {
		t.Fatalf("props requested %d time(s), want exactly 1 (the second call must be served from cache)", len(res.propsRequested))
	}
}

// The failing case matters more than the warm one: a borrowed row whose LENDING deployment's
// Control Plane predates PR #761 answers /props 404 on every single call (ADR 0093 phase 1's
// live report), and engineMeasuredWindows never remembers a failure — without this cache,
// every chat turn would pay that round trip again forever.
func TestHarnessEngineWindowCachesAFailure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())                                              // isolate from the real secrets store (docs/log/107 member connection check)
	res := engineCatalogPropsStub(t, engineRowLlmSized, map[string]int{}, nil) // undeclared "llm" -> bare 404

	for i := 0; i < 3; i++ {
		if got := harnessEngineWindow(context.Background(), "llm"); got != 32768 {
			t.Fatalf("call %d = %d, want the catalogue's declared 32768 left standing", i, got)
		}
	}
	if len(res.propsRequested) != 1 {
		t.Fatalf("props requested %d time(s), want exactly 1 across 3 calls", len(res.propsRequested))
	}
}

// The cache is keyed and TTL'd, not permanent: once it expires, a box (or a Control Plane)
// that changed state is picked up rather than being stuck on the first answer forever.
func TestHarnessEngineWindowCacheExpires(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // isolate from the real secrets store (docs/log/107 member connection check)
	res := engineCatalogPropsStub(t, engineRowLlmSized,
		map[string]int{"llm": http.StatusOK},
		map[string]string{"llm": `{"default_generation_settings":{"n_ctx":65536}}`})

	if got := harnessEngineWindow(context.Background(), "llm"); got != 65536 {
		t.Fatalf("first call = %d, want 65536", got)
	}
	// Force expiry rather than sleeping the real TTL.
	harnessEngineWindowCache.Store("llm", harnessEngineWindowCacheEntry{
		value: 65536, at: time.Now().Add(-2 * harnessEngineWindowCacheTTL),
	})
	if got := harnessEngineWindow(context.Background(), "llm"); got != 65536 {
		t.Fatalf("post-expiry call = %d, want 65536 re-measured", got)
	}
	if len(res.propsRequested) != 2 {
		t.Fatalf("props requested %d time(s), want exactly 2 (expiry forces a second ask)", len(res.propsRequested))
	}
}

// An engine.llm call is recorded on the engine's route and binding; another engine key, which has
// no route id yet, stays without one.
func TestEngineUsageCarriesTheEngineRoute(t *testing.T) {
	engineUsageHome(t)
	if rec := postEngineUsage(t, `{"feature":"engine.llm","session":"s","model":"m","in":1,"out":1,"ok":true,"measured":"exact"}`); rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if rec := postEngineUsage(t, `{"feature":"engine.image","session":"s","model":"m","in":1,"out":1,"ok":true,"measured":"exact"}`); rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	rows := readLedger(t)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].Route != usagex.RouteAFEngineLLM || rows[0].Connection != "af-engine-llm@llm" {
		t.Errorf("engine.llm row = route %q conn %q", rows[0].Route, rows[0].Connection)
	}
	if rows[1].Route != "" || rows[1].Connection != "" {
		t.Errorf("engine.image row = route %q conn %q, want none", rows[1].Route, rows[1].Connection)
	}
}
