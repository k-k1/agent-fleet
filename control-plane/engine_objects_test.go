package main

// The bucket read as the ledger, through the panel's routes (ADR 0085 decisions 2, 3 and 7). The join
// itself is pinned in internal/engineadmin/ledger_test.go.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginectl"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelfile"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelfile/modelfiletest"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore/modelstoretest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// engineLedgerHarness is an admin API with a bucket behind it. The `bucket` map IS the deployment's
// storage: a key `present` in it is an object both the listing and HeadObject answer for, which
// keeps one fixture as the single statement about what exists.
type engineLedgerHarness struct {
	a      engineadmin.Panel
	e      *engineRuntimeState
	st     *store.SQL
	role   string
	bucket *modelstoretest.Metadata
	ecs    *fakeIngestECS
}

func newEngineLedgerHarness(t *testing.T) *engineLedgerHarness {
	t.Helper()
	e := newTestComfyEngine(t, "http://127.0.0.1:1", &engineTestECS{})
	return newEngineLedgerHarnessFor(t, e)
}

// newEngineLedgerChatHarness is the same deployment with the OTHER role in it. The llm role's
// layout is flat and its provider has no family vocabulary at all, and both of those are things
// the ledger's acts have to answer for — a harness that could only be an image engine is why they
// went unanswered until a chat model's bytes had no road back.
func newEngineLedgerChatHarness(t *testing.T) *engineLedgerHarness {
	t.Helper()
	e := &engineRuntimeState{Def: engineDef{
		Key: "llm", API: engineAPIChat, Service: "af-llm", URL: "http://127.0.0.1:1",
		Health: "/health", Provider: "llamacpp", IdleSec: 900, StartDeadlineSec: 900,
	}}
	e.Demand = enginectl.NewDemand(nil, engineSettingsFor("llm").DemandAt, 5*time.Minute)
	return newEngineLedgerHarnessFor(t, e)
}

func newEngineLedgerHarnessFor(t *testing.T, e *engineRuntimeState) *engineLedgerHarness {
	t.Helper()
	st := ingestStore(t)
	role := e.Def.Key
	e.Settings, e.Ctrl = st, nil
	e.Catalog = newEngineCatalog(st, role)
	reg := &engineRegistry{ByKey: map[string]*engineRuntimeState{role: e}}
	h := &engineLedgerHarness{
		e: e, st: st, role: role, ecs: &fakeIngestECS{},
		bucket: &modelstoretest.Metadata{States: map[string]string{}, Bytes: map[string]int64{}},
	}
	reg.Ing = newEngineIngester(engineIngesterConfig{
		Def: engineIngestDef{TaskDef: "af-ingest", Subnets: []string{"subnet-1"},
			SecurityGroups: []string{"sg-1"}, Bucket: "models"},
		Cluster: "c", ECS: h.ecs, Store: st, Models: st,
		Storage: modelstore.New("models", h.bucket),
	})
	h.a = newEngineAdminAPI(&manager{store: st}, reg, st)
	return h
}

// put stages bytes in the fake bucket.
func (h *engineLedgerHarness) put(key string, bytes int64) {
	h.bucket.States[key] = modelstore.Present
	h.bucket.Bytes[key] = bytes
}

// header stages what the first bytes of an object ARE, which is the only thing the VAE question
// can be answered from. A key put without one is present and unreadable — the ordinary state of
// every object in these tests, and the state whose verdict is "nobody read it".
func (h *engineLedgerHarness) header(key string, head []byte) {
	if h.bucket.Head == nil {
		h.bucket.Head = map[string][]byte{}
	}
	h.bucket.Head[key] = head
}

func (h *engineLedgerHarness) row(t *testing.T, m store.EngineModel) {
	t.Helper()
	m.Role = h.role
	if err := h.st.PutEngineModel(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	h.e.Catalog.Invalidate()
}

func (h *engineLedgerHarness) call(t *testing.T, fn func(http.ResponseWriter, *http.Request, engineadmin.IngestGrant),
	method, path, body string, values map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.SetPathValue("key", h.role)
	for k, v := range values {
		r.SetPathValue(k, v)
	}
	fn(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}, Super: true})
	return rec
}

// 🔴 An empty ledger and a refused listing are opposite facts, and the act the screen offers on an
// object nothing declares is deletion. Answering "the bucket is empty" for a listing that was
// denied is therefore the one failure this route must never have.
func TestLedgerRefusesRatherThanAnsweringAnEmptyBucket(t *testing.T) {
	h := newEngineLedgerHarness(t)
	h.bucket.ListErr = modelstore.ErrUnconfigured
	rec := h.call(t, h.a.GetObjects, "GET", "/api/admin/engines/image/objects", "", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a refused listing = %d %s, want 503", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"objects":[]`) {
		t.Error("the refusal carried an empty ledger, which reads as an empty bucket")
	}
}

func TestLedgerRouteAnswersTheJoinedTable(t *testing.T) {
	h := newEngineLedgerHarness(t)
	h.put("image/checkpoints/split_files/diffusion_models/anima_v1.safetensors", 4_180_000_000)
	h.put("image/vae/qwen_image_vae.safetensors", 253_800_000)
	h.row(t, store.EngineModel{ID: "krea2", BaseModel: "krea2", Kind: "checkpoint",
		Files: []store.EngineModelFile{{Flag: "--vae", S3Key: "image/vae/qwen_image_vae.safetensors"}}})

	rec := h.call(t, h.a.GetObjects, "GET", "/api/admin/engines/image/objects", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("getObjects = %d %s", rec.Code, rec.Body.String())
	}
	var answer engineadmin.ObjectsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Objects) != 2 || answer.CheckedAt == "" {
		t.Fatalf("answer = %+v", answer)
	}
	main := answer.Objects[0]
	if main.Placement != engineadmin.ObjectPlacementMisplaced || main.RoleDir != "checkpoints" ||
		len(main.DeclaredBy) != 0 || main.Bytes != 4_180_000_000 {
		t.Errorf("the misplaced weights = %+v", main)
	}
}

// The one object-side act, and the road back for a deployment whose rows are gone: press 登録 on
// the misplaced main file and the row is rebuilt, the bytes are moved to the key a loader lists,
// and the parts the ledger already holds are attached by the same press.
func TestRegisterRebuildsARowAndMovesItsWeights(t *testing.T) {
	h := newEngineLedgerHarness(t)
	misplaced := "image/checkpoints/split_files/diffusion_models/anima_v1.safetensors"
	h.put(misplaced, 4_180_000_000)
	h.put("image/text_encoders/qwen_3_06b_base.safetensors", 1_190_000_000)
	h.put("image/vae/qwen_image_vae.safetensors", 253_800_000)

	rec := h.call(t, h.a.PostObjectRegister, "POST", "/api/admin/engines/image/objects/register",
		`{"key":"`+misplaced+`","base_model":"anima"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("register = %d %s", rec.Code, rec.Body.String())
	}
	var answer engineadmin.ObjectRegisterAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if answer.ModelID != "anima_v1" || !answer.Moved {
		t.Fatalf("answer = %+v, want the proposed id and a move", answer)
	}
	m, ok := engineadmin.CatalogModel(t.Context(), h.e, "anima_v1")
	if !ok {
		t.Fatal("no row was created")
	}
	// 🔴 Disabled, and with NO licence acceptance: assigning bytes that are already here is not
	// the human act of accepting a licence, and the person pressing may not be the person who did.
	if m.Enabled || m.LicenseAcceptedBy != "" {
		t.Errorf("the registered row = enabled %v, accepted by %q", m.Enabled, m.LicenseAcceptedBy)
	}
	// The declaration names the key the bytes are at NOW. The job rewrites it when the move lands;
	// a row registered at the destination would have nothing to move.
	if len(m.Files) != 3 {
		t.Fatalf("files = %+v, want the weights plus the two parts the ledger held", m.Files)
	}
	var held []string
	for _, f := range m.Files {
		held = append(held, f.Flag+"@"+f.S3Key)
	}
	want := []string{
		"--clip_l@image/text_encoders/qwen_3_06b_base.safetensors",
		"--vae@image/vae/qwen_image_vae.safetensors",
		"@" + misplaced,
	}
	for _, w := range want {
		if !containsString(held, w) {
			t.Errorf("the row does not hold %s: %v", w, held)
		}
	}
	// One task, and it is a MOVE: nothing crossed the internet.
	if len(h.ecs.Run) != 1 {
		t.Fatalf("%d tasks were started, want the one move", len(h.ecs.Run))
	}
	env := engineTaskEnv(h.ecs.Run[0])
	if env["upload"]["MODE"] != "move" || env["upload"]["FROM"] != misplaced ||
		env["upload"]["KEY"] != "image/diffusion_models/anima_v1.safetensors" {
		t.Errorf("the upload container = %v, want one `aws s3 mv` inside the bucket", env["upload"])
	}
}

// 🔴 The side effect the scan's removal left behind (ADR 0085 P3, reported on PR #704): a row
// registered from the bucket never had its checkpoint header read, so an SDXL file published
// without a VAE was neither marked `vae_missing` nor offered the family's VAE by the 揃える the
// same press runs — and the next act on it is Enable, straight into `VAE is invalid: None` on
// every request. The bytes are HERE, so the header is read from the bucket.
//
// The pair is the point. A checkpoint that bundles its own VAE must come out of the same press
// with nothing attached; a rule that attached one to both would put the wrong autoencoder on half
// the catalogue.
func TestRegisterReadsTheVaeVerdictOutOfTheBucket(t *testing.T) {
	for _, tc := range []struct {
		name    string
		tensors []string
		verdict string
		attach  bool
	}{
		{
			name:    "published with no VAE",
			tensors: []string{"model.diffusion_model.input_blocks.0.0.weight"},
			verdict: modelfile.VaeNo, attach: true,
		},
		{
			name: "bundling its own",
			tensors: []string{"model.diffusion_model.input_blocks.0.0.weight",
				"first_stage_model.decoder.conv_in.weight"},
			verdict: modelfile.VaeYes, attach: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEngineLedgerHarness(t)
			const key = "image/checkpoints/somexl_v3.safetensors"
			h.put(key, 6_900_000_000)
			h.header(key, modelfiletest.Safetensors(t, tc.tensors))
			// The family's own VAE, already in the bucket: the remedy is then a declaration and
			// this test reaches no network at all.
			h.put(engineadmin.FamilyVaes["sdxl"].S3Key, 334_600_000)

			rec := h.call(t, h.a.PostObjectRegister, "POST", "/api/admin/engines/image/objects/register",
				`{"key":"`+key+`","base_model":"sdxl"}`, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("register = %d %s", rec.Code, rec.Body.String())
			}
			m, ok := engineadmin.CatalogModel(t.Context(), h.e, "somexl_v3")
			if !ok {
				t.Fatal("no row was created")
			}
			main, ok := engineadmin.VaeCheckpoint(m)
			if !ok {
				t.Fatalf("the row declares no checkpoint: %+v", m.Files)
			}
			if main.VaeBundled != tc.verdict {
				t.Fatalf("vae_bundled = %q, want %q", main.VaeBundled, tc.verdict)
			}
			var vae string
			for _, f := range m.Files {
				if f.Flag == "--vae" {
					vae = f.S3Key
				}
			}
			if tc.attach && vae != engineadmin.FamilyVaes["sdxl"].S3Key {
				t.Fatalf("--vae = %q, want the family's own VAE attached by the same press", vae)
			}
			if !tc.attach && vae != "" {
				t.Fatalf("--vae = %q was attached to a checkpoint that carries one", vae)
			}
			// And the mark follows from the verdict, which is what refuses Enable.
			if got := engineadmin.VaeMissing(h.e.Def.Provider, m); got {
				t.Errorf("the row is marked vae_missing after 揃える attached %q", vae)
			}
		})
	}
}

// 🔴 Reported from the panel on 2026-09-19: three GGUFs sitting under `llm/` that nobody declared,
// each drawn with 消す and nothing else. The road back to bytes this deployment is paying for
// existed for the image role only, because "a model's own weights" was spelled as ComfyUI's two
// loader directories — and the llm layout is FLAT, so every chat model in the bucket answered "not
// a checkpoint" and the only act on offer was to throw it away.
//
// The press has to do all three things: create the row, read the geometry out of the same bytes
// (otherwise the row answers its floor and a 262,144-token model switches on without a word), and
// move NOTHING — a flat key is already where the preset points.
func TestRegisterRebuildsAChatRowFromFlatBytes(t *testing.T) {
	h := newEngineLedgerChatHarness(t)
	const key = "llm/qwen2.5-coder-1.5b-instruct-q4_k_m.gguf"
	h.put(key, 1_120_000_000)
	h.header(key, modelfiletest.Qwen2Header(t))

	rec := h.call(t, h.a.PostObjectRegister, "POST", "/api/admin/engines/llm/objects/register",
		`{"key":"`+key+`"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("register = %d %s", rec.Code, rec.Body.String())
	}
	var answer engineadmin.ObjectRegisterAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	// The quantisation tag names the FILE, so the id is the model: two quantisations are one model.
	if answer.ModelID != "qwen2.5-coder-1.5b-instruct" {
		t.Fatalf("model_id = %q, want the file's stem without its quantisation", answer.ModelID)
	}
	if answer.Moved {
		t.Errorf("the press reports a move of bytes that are already where the preset points")
	}
	m, ok := engineadmin.CatalogModel(t.Context(), h.e, answer.ModelID)
	if !ok {
		t.Fatal("no row was created")
	}
	if m.Kind != "gguf" {
		t.Errorf("kind = %q, want gguf — a chat engine loads no checkpoint", m.Kind)
	}
	if m.Enabled || m.LicenseAcceptedBy != "" {
		t.Errorf("the registered row = enabled %v, accepted by %q", m.Enabled, m.LicenseAcceptedBy)
	}
	if len(m.Files) != 1 || m.Files[0].S3Key != key || m.Files[0].Flag != "" {
		t.Fatalf("files = %+v, want the one flat key the bytes are at", m.Files)
	}
	// 🔴 The geometry, off the same bytes. Without it the row's VRAM answer is the weights alone
	// (`vram_need_source: floor`), which fits almost any card.
	if m.KVLayers != 28 || m.KVHeadsKV != 2 || m.KVKeyLen != 128 || m.KVValueLen != 128 {
		t.Errorf("the attention geometry = %d/%d/%d/%d, want it read out of the GGUF header",
			m.KVLayers, m.KVHeadsKV, m.KVKeyLen, m.KVValueLen)
	}
	if m.ContextCeiling != 32768 {
		t.Errorf("context_ceiling = %d, want the window the model was trained for", m.ContextCeiling)
	}
	// And nothing crossed the internet or the bucket: no move, no download.
	if len(h.ecs.Run) != 0 {
		t.Errorf("%d tasks were started for bytes that are already in the right place", len(h.ecs.Run))
	}
}

// The llm role's two non-models, which the flat rule is what tells apart: an adapter is attached by
// the 揃える of the model that reads it, and one shard of a split file is not a file.
func TestRegisterRefusesAChatAdapterAndAShard(t *testing.T) {
	for _, key := range []string{"llm/loras/style-v1.gguf", "llm/qwen3-30b/model-00001-of-00002.gguf"} {
		t.Run(key, func(t *testing.T) {
			h := newEngineLedgerChatHarness(t)
			h.put(key, 42)
			rec := h.call(t, h.a.PostObjectRegister, "POST", "/api/admin/engines/llm/objects/register",
				`{"key":"`+key+`"}`, nil)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "揃える") {
				t.Errorf("register = %d %s, want a refusal naming the act that was meant",
					rec.Code, rec.Body.String())
			}
		})
	}
}

// engineTaskEnv is one RunTask's container overrides, by container and variable.
func engineTaskEnv(in ecs.RunTaskInput) map[string]map[string]string {
	env := map[string]map[string]string{}
	for _, c := range in.Overrides.ContainerOverrides {
		kv := map[string]string{}
		for _, pair := range c.Environment {
			kv[aws.ToString(pair.Name)] = aws.ToString(pair.Value)
		}
		env[aws.ToString(c.Name)] = kv
	}
	return env
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// 🔴 A part is not a model. Registering an encoder as its own row is what put parts in the
// registered list beside the checkpoints, where they can never be enabled and help nothing.
func TestRegisterRefusesAPartAndAKeyNobodyOwns(t *testing.T) {
	h := newEngineLedgerHarness(t)
	h.put("image/vae/qwen_image_vae.safetensors", 253_800_000)
	rec := h.call(t, h.a.PostObjectRegister, "POST", "/api/admin/engines/image/objects/register",
		`{"key":"image/vae/qwen_image_vae.safetensors"}`, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "揃える") {
		t.Errorf("registering a VAE = %d %s, want a refusal naming the act that was meant",
			rec.Code, rec.Body.String())
	}
	// A key with nothing at it is a 404 and never a row: HeadObject is asked, not the listing.
	h.bucket.States["image/checkpoints/never-uploaded.safetensors"] = modelstore.Missing
	rec = h.call(t, h.a.PostObjectRegister, "POST", "/api/admin/engines/image/objects/register",
		`{"key":"image/checkpoints/never-uploaded.safetensors"}`, nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("registering an absent key = %d %s, want 404", rec.Code, rec.Body.String())
	}
	// 🔴 And a bucket that could not be ASKED is a 503, never a 404. Treating an inability to look
	// as absence is what would register a row pointing at nothing — the same rule HeadObject's
	// classification is built on.
	h.bucket.States["image/checkpoints/unaskable.safetensors"] = modelstore.Unknown
	rec = h.call(t, h.a.PostObjectRegister, "POST", "/api/admin/engines/image/objects/register",
		`{"key":"image/checkpoints/unaskable.safetensors"}`, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("registering a key the bucket would not answer about = %d %s, want 503",
			rec.Code, rec.Body.String())
	}
	// And the route is not an existence oracle for somebody else's prefix.
	rec = h.call(t, h.a.PostObjectRegister, "POST", "/api/admin/engines/image/objects/register",
		`{"key":"llm/checkpoints/x.gguf"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("a key outside the role = %d %s, want 400", rec.Code, rec.Body.String())
	}
}

// An object a row declares is not an orphan, and the refusal says whose it is and what to press
// (ADR 0085 decision 5).
func TestDeleteObjectRefusesWhileARowDeclaresIt(t *testing.T) {
	h := newEngineLedgerHarness(t)
	h.put("image/vae/qwen_image_vae.safetensors", 253_800_000)
	h.put("image/checkpoints/orphan.safetensors", 42)
	h.row(t, store.EngineModel{ID: "krea2", BaseModel: "krea2", Kind: "checkpoint",
		Files: []store.EngineModelFile{{Flag: "--vae", S3Key: "image/vae/qwen_image_vae.safetensors"}}})

	rec := h.call(t, h.a.DeleteObject, "DELETE", "/api/admin/engines/image/objects",
		`{"key":"image/vae/qwen_image_vae.safetensors"}`, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("deleting a declared key = %d %s, want 409", rec.Code, rec.Body.String())
	}
	var body struct {
		Error struct {
			Holder engineadmin.Holder `json:"holder"`
			Next   engineadmin.Next   `json:"next"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Holder.Kind != "row" || body.Error.Holder.ID != "krea2" || body.Error.Next.Act != "forget_row" {
		t.Errorf("the refusal carries %+v / %+v, want the row and the act that frees it",
			body.Error.Holder, body.Error.Next)
	}
	// The orphan goes, and what comes back is a task that was started — the CP has no
	// s3:DeleteObject and never gets one.
	rec = h.call(t, h.a.DeleteObject, "DELETE", "/api/admin/engines/image/objects",
		`{"key":"image/checkpoints/orphan.safetensors"}`, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleting"`) {
		t.Fatalf("deleting the orphan = %d %s", rec.Code, rec.Body.String())
	}
	if len(h.ecs.Run) != 1 {
		t.Fatalf("%d tasks started, want the one delete", len(h.ecs.Run))
	}
}

// The other half of the same complaint: after 消す the list looked identical until the task
// finished, so the press had no visible outcome at all.
func TestDeleteObjectShowsTheDeletionInTheLedger(t *testing.T) {
	h := newEngineLedgerHarness(t)
	h.put("image/checkpoints/orphan.safetensors", 42)
	rec := h.call(t, h.a.DeleteObject, "DELETE", "/api/admin/engines/image/objects",
		`{"key":"image/checkpoints/orphan.safetensors"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	led := h.call(t, h.a.GetObjects, "GET", "/api/admin/engines/image/objects", "", nil)
	var ledger engineadmin.ObjectsResponse
	if err := json.Unmarshal(led.Body.Bytes(), &ledger); err != nil {
		t.Fatal(err)
	}
	if len(ledger.Objects) != 1 || ledger.Objects[0].Job == nil ||
		ledger.Objects[0].Job.State != engineadmin.ObjectDeleting {
		t.Fatalf("the ledger = %+v, want the object drawn as deleting", ledger.Objects)
	}
	// No id, because there is no job row to dismiss — the CP started an ECS task it does not own.
	if ledger.Objects[0].Job.ID != "" || ledger.Objects[0].Job.CreatedAt == "" {
		t.Errorf("the deletion = %+v, want no job id and the time it was pressed", ledger.Objects[0].Job)
	}
	// Pressing again is the same act, not a second task and not an error.
	again := h.call(t, h.a.DeleteObject, "DELETE", "/api/admin/engines/image/objects",
		`{"key":"image/checkpoints/orphan.safetensors"}`, nil)
	if again.Code != http.StatusOK || len(h.ecs.Run) != 1 {
		t.Fatalf("a second press = %d, %d tasks; want 200 and still one task", again.Code, len(h.ecs.Run))
	}
	// And once the bytes are gone the line goes with them, rather than turning into `missing`.
	delete(h.bucket.States, "image/checkpoints/orphan.safetensors")
	led = h.call(t, h.a.GetObjects, "GET", "/api/admin/engines/image/objects", "", nil)
	if err := json.Unmarshal(led.Body.Bytes(), &ledger); err != nil {
		t.Fatal(err)
	}
	if len(ledger.Objects) != 0 {
		t.Errorf("after the delete landed the ledger still holds %+v", ledger.Objects)
	}
}
