package enginecatalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
)

func catalogStore(t *testing.T) *store.SQL {
	t.Helper()
	st, err := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// The active set is what the BOX reads, and SSM's Standard tier refuses a value over 4,096
// CHARACTERS — measured against the real API on 2026-09-08, where 4,200 came back
// `ValidationException`. ADR 0072 decision 2 pins the shape against a catalogue of 20 models
// and 20 LoRAs, which is what "a deployment that actually uses this" looks like.
//
// This is the test that keeps the document small. Every field added to activeSet is
// multiplied by forty here, and the failure it prevents is silent: an over-long PutParameter
// is refused, the parameter keeps yesterday's value, and the engine goes on loading the old
// model with nothing in the panel to say why.
func TestEngineActiveSetFitsInSSMStandardTier(t *testing.T) {
	var rows []store.EngineModel
	for i := 0; i < 20; i++ {
		rows = append(rows, store.EngineModel{
			Role: "image", ID: fmt.Sprintf("sdxl-community-fine-tune-%02d", i), Kind: "checkpoint",
			Enabled: true, Selected: i == 0,
			Files: []store.EngineModelFile{
				{S3Key: fmt.Sprintf("image/checkpoints/sdxl_community_fine_tune_%02d.safetensors", i)},
			},
			// The parts that must NOT reach the box: they are the reason the document fits.
			Description: strings.Repeat("a long description an agent reads when it chooses. ", 4),
			License:     "creativeml-openrail-m", LicenseName: "openrail", VramMiB: 7379,
			Sizes: []string{"1024x1024", "1152x896", "896x1152", "1216x832", "832x1216"},
		})
		rows = append(rows, store.EngineModel{
			Role: "image", ID: fmt.Sprintf("watercolour-style-lora-v%02d", i), Kind: "lora",
			Enabled: true, BaseModel: "sdxl",
			Files: []store.EngineModelFile{
				{S3Key: fmt.Sprintf("image/loras/watercolour_style_lora_v%02d.safetensors", i)},
			},
			Description: strings.Repeat("what this LoRA does to a picture. ", 4),
		})
	}
	value, err := activeSetJSON(buildActiveSet("image", rows))
	if err != nil {
		t.Fatalf("20 models and 20 LoRAs must fit: %v", err)
	}
	t.Logf("20 models + 20 LoRAs = %d characters of %d", len(value), activeSetMaxChars)

	// And the limit is really enforced, rather than being a constant nobody compares against.
	var many []store.EngineModel
	for i := 0; i < 200; i++ {
		many = append(many, store.EngineModel{
			Role: "image", ID: fmt.Sprintf("model-%03d", i), Enabled: true,
			Files: []store.EngineModelFile{{S3Key: fmt.Sprintf("image/checkpoints/m%03d.safetensors", i)}},
		})
	}
	if _, err := activeSetJSON(buildActiveSet("image", many)); err == nil {
		t.Fatal("an oversized active set was accepted — SSM would refuse it and nothing would notice")
	}
}

// What the box is told, and what it is deliberately not told.
func TestBuildEngineActiveSet(t *testing.T) {
	rows := []store.EngineModel{
		{Role: "image", ID: "sdxl-base-1.0", Kind: "checkpoint", Enabled: true,
			Files:       []store.EngineModelFile{{S3Key: "image/checkpoints/sd_xl_base_1.0.safetensors"}},
			Description: "the one everybody has", License: "openrail++", VramMiB: 7379},
		{Role: "image", ID: "klein-4b", Kind: "checkpoint", Enabled: true, Selected: true,
			Files: []store.EngineModelFile{
				{S3Key: "image/diffusion_models/klein.safetensors"},
				{Flag: "--t5xxl", S3Key: "image/text_encoders/qwen_3_4b_fp8.safetensors"},
			},
			Args: []string{"--type", "q8_0"}},
		{Role: "image", ID: "off-one", Kind: "checkpoint", Enabled: false,
			Files: []store.EngineModelFile{{S3Key: "image/checkpoints/nope.safetensors"}}},
		{Role: "image", ID: "watercolour", Kind: "lora", Enabled: true,
			Files: []store.EngineModelFile{{S3Key: "image/loras/watercolour.safetensors"}}},
	}
	set := buildActiveSet("image", rows)
	if set.Start != "klein-4b" {
		t.Errorf("start = %q, want the SELECTED checkpoint", set.Start)
	}
	if len(set.Models) != 2 {
		t.Fatalf("a disabled model reached the box: %+v", set.Models)
	}
	if len(set.Loras) != 1 || set.Loras[0] != "image/loras/watercolour.safetensors" {
		t.Errorf("loras = %+v", set.Loras)
	}
	// A LoRA must never be something the engine is started with, however the list is ordered.
	for _, m := range set.Models {
		if m.ID == "watercolour" {
			t.Error("a LoRA was listed as a model")
		}
	}
	// The split model keeps its flags, which is the whole reason the flag is stored rather
	// than a role name that would need a mapping table on the box.
	var klein activeModel
	for _, m := range set.Models {
		if m.ID == "klein-4b" {
			klein = m
		}
	}
	if len(klein.Files) != 2 {
		t.Fatalf("split model files = %+v", klein.Files)
	}
	// The flagless part is a bare string (it goes to the engine's own -m) and the other keeps
	// its literal flag — the shorthand that pays for itself once per model in the deployment.
	if k, ok := klein.Files[0].(string); !ok || k != "image/diffusion_models/klein.safetensors" {
		t.Errorf("first file = %#v, want a bare key", klein.Files[0])
	}
	if f, ok := klein.Files[1].(activeFile); !ok || f.Flag != "--t5xxl" {
		t.Errorf("second file = %#v, want the flagged form", klein.Files[1])
	}

	// Nothing a person reads goes to the box. The 4,096-character budget is the reason, and a
	// field that slipped in here would only be noticed once a real catalogue stopped fitting.
	raw, _ := json.Marshal(set)
	for _, leaked := range []string{"the one everybody has", "openrail++", "7379"} {
		if strings.Contains(string(raw), leaked) {
			t.Errorf("the active set carries %q, which belongs in the panel: %s", leaked, raw)
		}
	}

	// Nothing selected: the first enabled model is started with, rather than nothing — an
	// engine with models and no start flag comes up as the placeholder, which reads exactly
	// like a broken deploy.
	plain := buildActiveSet("llm", []store.EngineModel{
		{Role: "llm", ID: "a", Enabled: true, Files: []store.EngineModelFile{{S3Key: "llm/a.gguf"}}},
	})
	if plain.Start != "a" {
		t.Errorf("start = %q with nothing selected", plain.Start)
	}
}

// A database error must never read as "there are no models": that answer stops a running GPU
// and answers 503 to everybody using it (see the Catalog type comment).
func TestEngineCatalogHasModels(t *testing.T) {
	ctx := context.Background()
	st := catalogStore(t)

	if !New(nil, "llm").HasModels(ctx) {
		t.Error("a CP with no store must not report an empty catalogue")
	}
	c := New(st, "llm")
	if c.HasModels(ctx) {
		t.Error("an empty catalogue reported models")
	}
	// A LoRA on its own is not something an engine can be started with.
	if err := st.PutEngineModel(ctx, store.EngineModel{
		Role: "llm", ID: "l", Kind: "lora", Enabled: true,
	}); err != nil {
		t.Fatalf("put: %v", err)
	}
	c.Invalidate()
	if c.HasModels(ctx) {
		t.Error("a LoRA alone counted as something to serve")
	}
	if err := st.PutEngineModel(ctx, store.EngineModel{
		Role: "llm", ID: "m", Kind: "gguf", Enabled: true,
	}); err != nil {
		t.Fatalf("put: %v", err)
	}
	c.Invalidate()
	if !c.HasModels(ctx) {
		t.Error("an enabled model was not seen")
	}
}

func TestEngineActiveParamName(t *testing.T) {
	if got := ActiveParamName("/af-ws/engines", "llm"); got != "/af-ws/engines/llm/active" {
		t.Errorf("got %q", got)
	}
	// A trailing slash in the stack's parameter must not produce a doubled one: SSM treats
	// //llm as a different name, so the box would read a parameter nobody writes.
	if got := ActiveParamName("/af-ws/engines/", "image"); got != "/af-ws/engines/image/active" {
		t.Errorf("got %q", got)
	}
	// No base = an inline dev table. Nothing reads the parameter, so nothing is published.
	if got := ActiveParamName("", "llm"); got != "" {
		t.Errorf("got %q", got)
	}
}

// The two documents the dev deployment's image role is driven with in ADR 0072's P0
// measurements, byte for byte.
//
// They are here because the live check could not go through the admin API: driving it needs a
// super_admin browser session, and the P0 measurement was made from AWS credentials alone. So
// the active set was published by hand — and this is what makes that a faithful stand-in for
// what the Control Plane's own PublishActiveSet would have written, rather than a plausible
// hand-typed JSON that happens to work.
//
// The link this does NOT cover is the admin route writing the row, which is
// TestEngineAdminModelLifecycle's job.
func TestEngineActiveSetForTheDevDeployment(t *testing.T) {
	sdxl := store.EngineModel{
		Role: "image", ID: "sdxl-base-1.0", Kind: "checkpoint", Enabled: true, Selected: true,
		Files: []store.EngineModelFile{{S3Key: "image/checkpoints/sd_xl_base_1.0.safetensors"}},
	}
	jugg := store.EngineModel{
		Role: "image", ID: "juggernaut-xl-v9", Kind: "checkpoint", Enabled: true,
		Files: []store.EngineModelFile{{S3Key: "image/checkpoints/juggernaut_xl_v9.safetensors"}},
	}
	got, err := activeSetJSON(buildActiveSet("image", []store.EngineModel{sdxl, jugg}))
	if err != nil {
		t.Fatalf("before: %v", err)
	}
	want := `{"v":1,"key":"image","start":"sdxl-base-1.0","models":[` +
		`{"id":"sdxl-base-1.0","f":["image/checkpoints/sd_xl_base_1.0.safetensors"]},` +
		`{"id":"juggernaut-xl-v9","f":["image/checkpoints/juggernaut_xl_v9.safetensors"]}]}`
	if got != want {
		t.Errorf("before the switch:\n got %s\nwant %s", got, want)
	}

	// After the administrator presses "start with this" on the second checkpoint. The store
	// keeps `selected` exclusive within a role, so exactly one row carries it.
	sdxl.Selected, jugg.Selected = false, true
	got, err = activeSetJSON(buildActiveSet("image", []store.EngineModel{sdxl, jugg}))
	if err != nil {
		t.Fatalf("after: %v", err)
	}
	want = `{"v":1,"key":"image","start":"juggernaut-xl-v9","models":[` +
		`{"id":"sdxl-base-1.0","f":["image/checkpoints/sd_xl_base_1.0.safetensors"]},` +
		`{"id":"juggernaut-xl-v9","f":["image/checkpoints/juggernaut_xl_v9.safetensors"]}]}`
	if got != want {
		t.Errorf("after the switch:\n got %s\nwant %s", got, want)
	}
}

// The llm role's active set once the second GGUF is in the bucket, pinned byte for byte.
//
// It is pinned for the same reason the image pair above is: a live verification run publishes
// this document to SSM by hand (driving the admin API needs a super_admin browser session,
// which AWS credentials are not), and a hand-written document that differs from what
// PublishActiveSet writes would verify the wrong thing.
func TestEngineActiveSetForTheDevDeploymentLlm(t *testing.T) {
	qwen30b := store.EngineModel{
		Role: "llm", ID: "qwen3-coder-30b-a3b", Kind: "gguf", Enabled: true, Default: true,
		Files: []store.EngineModelFile{
			{S3Key: "llm/Qwen3-Coder-30B-A3B-Instruct-Q4_K_M.gguf", Bytes: 18553648864},
		},
		ContextTokens: 32768, MaxOutputTokens: 4096,
	}
	coder15b := store.EngineModel{
		Role: "llm", ID: "qwen2.5-coder-1.5b", Kind: "gguf", Enabled: true,
		Files: []store.EngineModelFile{
			{S3Key: "llm/qwen2.5-coder-1.5b-instruct-q4_k_m.gguf", Bytes: 1117320768},
		},
		ContextTokens: 32768, MaxOutputTokens: 4096,
	}
	got, err := activeSetJSON(buildActiveSet("llm", []store.EngineModel{qwen30b, coder15b}))
	if err != nil {
		t.Fatalf("active set: %v", err)
	}
	want := `{"v":1,"key":"llm","start":"qwen3-coder-30b-a3b","models":[` +
		`{"id":"qwen3-coder-30b-a3b","f":["llm/Qwen3-Coder-30B-A3B-Instruct-Q4_K_M.gguf"],"c":32768},` +
		`{"id":"qwen2.5-coder-1.5b","f":["llm/qwen2.5-coder-1.5b-instruct-q4_k_m.gguf"],"c":32768}]}`
	if got != want {
		t.Errorf("the llm active set is\n got %s\nwant %s", got, want)
	}
	// The declared size is the panel's "sync +N s", and it stays OUT of the active set: the box
	// gets S3 keys and flags and nothing else, because the document has 4,096 characters to live
	// in (ADR 0072 decision 2).
	if strings.Contains(got, "1117320768") {
		t.Error("a file size reached the active set")
	}
	if s := syncSecs(coder15b); s != 11 {
		t.Errorf("sync estimate for the 1.1 GB model = %d s, want 11", s)
	}
	if s := syncSecs(qwen30b); s != 179 {
		t.Errorf("sync estimate for the 18.5 GB model = %d s, want 179", s)
	}
	// Undeclared sizes print nothing rather than "+0 s".
	if s := syncSecs(store.EngineModel{Files: []store.EngineModelFile{{S3Key: "llm/x.gguf"}}}); s != 0 {
		t.Errorf("an undeclared size estimated %d s", s)
	}
}

// ADR 0072 decision 5, the llm half: a LoRA is PINNED to the model it names, and the box is
// told so per model rather than as a directory to scan. The image role is the opposite (adapters
// are chosen per request from a directory), which is why this is asserted on the shape and not
// just on the file list.
func TestBuildEngineActiveSetPinsLorasToTheirBase(t *testing.T) {
	base := store.EngineModel{
		Role: "llm", ID: "qwen3", Kind: "gguf", Enabled: true, Default: true,
		Files: []store.EngineModelFile{{S3Key: "llm/q.gguf"}}, ContextTokens: 4096,
	}
	other := store.EngineModel{
		Role: "llm", ID: "small", Kind: "gguf", Enabled: true,
		Files: []store.EngineModelFile{{S3Key: "llm/s.gguf"}},
	}
	plain := store.EngineModel{
		Role: "llm", ID: "house-style", Kind: "lora", Enabled: true, BaseModel: "qwen3",
		Files: []store.EngineModelFile{{S3Key: "llm/loras/house.gguf"}},
	}
	weighted := store.EngineModel{
		Role: "llm", ID: "terse", Kind: "lora", Enabled: true, BaseModel: "qwen3",
		Files: []store.EngineModelFile{{S3Key: "llm/loras/terse.gguf"}},
		Args:  []string{"--scale", "0.8"},
	}
	orphan := store.EngineModel{
		Role: "llm", ID: "for-a-model-nobody-has", Kind: "lora", Enabled: true, BaseModel: "gone",
		Files: []store.EngineModelFile{{S3Key: "llm/loras/orphan.gguf"}},
	}
	off := store.EngineModel{
		Role: "llm", ID: "parked", Kind: "lora", Enabled: false, BaseModel: "qwen3",
		Files: []store.EngineModelFile{{S3Key: "llm/loras/parked.gguf"}},
	}
	rows := []store.EngineModel{base, other, plain, weighted, orphan, off}
	set := buildActiveSet("llm", rows)

	var got activeModel
	for _, m := range set.Models {
		if m.ID == "qwen3" {
			got = m
		}
		if m.ID == "small" && len(m.Lo) > 0 {
			t.Errorf("an adapter was pinned to a model that did not name it: %+v", m.Lo)
		}
	}
	want := []string{"llm/loras/house.gguf:1", "llm/loras/terse.gguf:0.8"}
	if len(got.Lo) != len(want) {
		t.Fatalf("pinned = %+v, want %+v", got.Lo, want)
	}
	for i := range want {
		if got.Lo[i] != want[i] {
			t.Errorf("pinned[%d] = %q, want %q", i, got.Lo[i], want[i])
		}
	}
	// A disabled adapter is not pinned AND not staged: switching one off has to take it out of
	// both, or the panel says "off" while the engine is still started with it.
	for _, k := range set.Loras {
		if strings.Contains(k, "parked") {
			t.Error("a disabled LoRA was staged on the box")
		}
	}
	// The orphan still travels as a file — it is enabled, and an administrator enabling the base
	// afterwards should not wait for a download — but it is pinned to nothing.
	for _, m := range set.Models {
		for _, p := range m.Lo {
			if strings.Contains(p, "orphan") {
				t.Errorf("an adapter whose base is not in the catalogue was pinned to %q", m.ID)
			}
		}
	}

	// Positive control on the scale: nonsense and out-of-range are the default, never echoed
	// into the command line. `,` and `:` are llama.cpp's separators, so a value carrying one
	// would move the boundary between two adapters.
	for _, bad := range [][]string{
		{"--scale", "9"}, {"--scale", "-1"}, {"--scale", "x"}, {"--scale", "0.5,/etc/passwd:1"},
		{"--scale"}, {"--jinja", "true"},
	} {
		l := store.EngineModel{
			Role: "llm", ID: "l", Kind: "lora", Enabled: true, BaseModel: "qwen3", Args: bad,
			Files: []store.EngineModelFile{{S3Key: "llm/loras/l.gguf"}},
		}
		if got := lorasPinnedTo("qwen3", []store.EngineModel{base, l}); len(got) != 1 || got[0] != "llm/loras/l.gguf:1" {
			t.Errorf("args %v gave %v, want the default scale", bad, got)
		}
	}

	// And the key itself cannot carry a separator either, whatever wrote the row.
	if err := activeKeyOK("llm/loras/a,b.gguf"); err == nil {
		t.Error("a key holding a comma was accepted; it would split into two adapter paths")
	}
	if err := activeKeyOK("llm/loras/a:1.gguf"); err == nil {
		t.Error("a key holding a colon was accepted; it would read as FNAME:SCALE")
	}
	if err := activeKeyOK("llm/loras/ok.gguf"); err != nil {
		t.Errorf("an ordinary key was refused: %v", err)
	}
}

// The panel has to say when an adapter is pinned to nothing. Enabled, staged on the box, and
// doing absolutely nothing looks identical to one that works.
func TestLoraBaseMissingIsVisible(t *testing.T) {
	base := store.EngineModel{Role: "llm", ID: "qwen3", Kind: "gguf", Enabled: true,
		Files: []store.EngineModelFile{{S3Key: "llm/q.gguf"}}}
	rows := []store.EngineModel{
		base,
		{Role: "llm", ID: "ok", Kind: "lora", Enabled: true, BaseModel: "qwen3"},
		{Role: "llm", ID: "orphan", Kind: "lora", Enabled: true, BaseModel: "gone"},
		{Role: "llm", ID: "nameless", Kind: "lora", Enabled: true},
	}
	for _, tc := range []struct {
		id   string
		want bool
	}{{"ok", true}, {"orphan", false}, {"nameless", false}} {
		var lora store.EngineModel
		for _, m := range rows {
			if m.ID == tc.id {
				lora = m
			}
		}
		if got := LoraBasePresent(lora, rows); got != tc.want {
			t.Errorf("%s: base present = %v, want %v", tc.id, got, tc.want)
		}
	}
	// A base that exists but is SWITCHED OFF is the same answer: the preset section it would be
	// pinned into is not written at all.
	off := []store.EngineModel{
		{Role: "llm", ID: "qwen3", Kind: "gguf", Enabled: false},
		{Role: "llm", ID: "ok", Kind: "lora", Enabled: true, BaseModel: "qwen3"},
	}
	if LoraBasePresent(off[1], off) {
		t.Error("a disabled base counted as present")
	}
	// And a LoRA never counts as another LoRA's base.
	lora2lora := []store.EngineModel{
		{Role: "llm", ID: "a", Kind: "lora", Enabled: true},
		{Role: "llm", ID: "b", Kind: "lora", Enabled: true, BaseModel: "a"},
	}
	if LoraBasePresent(lora2lora[1], lora2lora) {
		t.Error("a LoRA was accepted as the base of another LoRA")
	}
}

// What the vocabulary is FOR: refusing a row that would be registered, enabled, offered in
// generate_image's model enum, and only then fail at generation.
func TestEngineBaseModelValidation(t *testing.T) {
	for _, c := range []struct {
		provider, baseModel string
		want                bool
		why                 string
	}{
		{"comfy", "sdxl", true, "a declared family"},
		{"comfy", "flux2-klein", true, "a declared family with a dash"},
		{"comfy", "", false, "no family at all — the seeded row's shape, and ComfyUI cannot use it"},
		{"comfy", "SDXL 1.0", false, "Civitai's display name, which is what the ingest path used to store"},
		{"comfy", "sdxl-turbo", false, "a plausible-looking id that names no template"},
		{"sdcpp", "", true, "sdcpp holds one checkpoint and never reads this"},
		{"sdcpp", "SDXL 1.0", true, "and so has no opinion about how it is spelled"},
		{"llamacpp", "anything", true, "nor has any other provider"},
	} {
		if got := BaseModelValid(c.provider, c.baseModel); got != c.want {
			t.Errorf("BaseModelValid(%q, %q) = %v, want %v — %s", c.provider, c.baseModel, got, c.want, c.why)
		}
	}
	if engine.BaseModelsFor("sdcpp") != nil {
		t.Error("sdcpp was given a vocabulary; a panel would then offer a choice that changes nothing")
	}
	if len(engine.BaseModelsFor("comfy")) == 0 {
		t.Error("comfy has no vocabulary — the Console has nothing to build a selector from")
	}
	// ADR 0082 decision 2: a row's free-text KEY ("comfy-lan") must never be mistaken for its
	// declared Provider ("comfy") — every caller here passes e.def.Provider, and this is the
	// negative control that catches the day one of them is changed to pass e.def.Key instead.
	if len(engine.BaseModelsFor("comfy-lan")) != 0 {
		t.Error("a row's KEY was read as if it were its Provider — the family vocabulary must come from Provider alone")
	}
	if len(FileFlagsFor("comfy-lan")) != 0 {
		t.Error("a row's KEY was read as if it were its Provider — the file-flag vocabulary must come from Provider alone")
	}
}

// A database that stops answering keeps the rows it last gave. "No models" would stop a running
// GPU and refuse everybody using it.
func TestAReadThatFailsKeepsThePreviousRows(t *testing.T) {
	fail := false
	c := New(nil, "llm")
	c.Source = func(context.Context) ([]store.EngineModel, error) {
		if fail {
			return nil, errors.New("database is down")
		}
		return []store.EngineModel{{ID: "m", Kind: "gguf", Enabled: true}}, nil
	}
	if !c.HasModels(t.Context()) {
		t.Fatal("the row was not read at all")
	}
	fail = true
	c.Invalidate()
	if got := c.List(t.Context()); len(got) != 1 || got[0].ID != "m" {
		t.Errorf("rows after a failed read = %+v, want the previous ones", got)
	}
}

type fakeSSM struct {
	in  []ssm.PutParameterInput
	err error
}

func (f *fakeSSM) PutParameter(_ context.Context, in *ssm.PutParameterInput, _ ...func(*ssm.Options)) (*ssm.PutParameterOutput, error) {
	f.in = append(f.in, *in)
	return &ssm.PutParameterOutput{}, f.err
}

// The parameter exists after the first publish, so a write that does not overwrite is refused
// and the box goes on loading the old model.
func TestPublishActiveSetOverwritesItsOwnParameter(t *testing.T) {
	rows := []store.EngineModel{{ID: "m", Kind: "gguf", Enabled: true,
		Files: []store.EngineModelFile{{S3Key: "llm/m.gguf"}}}}
	w := &fakeSSM{}
	if err := PublishActiveSet(t.Context(), w, "/x/llm/active", "llm", rows); err != nil {
		t.Fatal(err)
	}
	if len(w.in) != 1 {
		t.Fatalf("%d writes, want one", len(w.in))
	}
	in := w.in[0]
	if aws.ToString(in.Name) != "/x/llm/active" || !aws.ToBool(in.Overwrite) ||
		aws.ToString(in.Value) != `{"v":1,"key":"llm","start":"m","models":[{"id":"m","f":["llm/m.gguf"]}]}` {
		t.Errorf("wrote %s = %s (overwrite %v)", aws.ToString(in.Name), aws.ToString(in.Value), aws.ToBool(in.Overwrite))
	}

	w.err = errors.New("denied")
	if err := PublishActiveSet(t.Context(), w, "/x/llm/active", "llm", rows); err == nil || !strings.Contains(err.Error(), "/x/llm/active") {
		t.Errorf("err = %v, want the refusal with the parameter it was about", err)
	}
	rows[0].Files[0].S3Key = "llm/my model.gguf"
	if err := PublishActiveSet(t.Context(), w, "/x/llm/active", "llm", rows); err == nil || len(w.in) != 2 {
		t.Errorf("a set the box cannot read was published (%v, %d writes)", err, len(w.in))
	}
}
