package main

// Repairing bytes that are in the bucket and in the wrong place (internal/engineadmin/file_move.go).
//
// The state every Anima and Krea 2 row on af-sandbox was in on 2026-09-15, read off the live
// deployment: the family's own weights declared as "the whole checkpoint" and staged under
// `image/checkpoints/split_files/diffusion_models/…`. The row reports `--diffusion-model`
// missing while holding 4.2 GB of it, and before this the remedy answered `none`.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore/modelstoretest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// the af-sandbox row, exactly: identity and all, because the move has to carry it across.
func animaMisplacedRow() store.EngineModel {
	return store.EngineModel{
		Role: "image", ID: "anima-aesthetic-v1.1", Kind: "checkpoint", BaseModel: "anima",
		Files: []store.EngineModelFile{
			{S3Key: "image/checkpoints/split_files/diffusion_models/anima-aesthetic-v1.1.safetensors",
				Bytes:  4_182_230_656,
				Source: "hf:circlestone-labs/Anima/split_files/diffusion_models/anima-aesthetic-v1.1.safetensors",
				ArtifactIdentity: "hf:circlestone-labs/Anima@f973fc41ec7545364ac9776c2440285f43ff2a30/" +
					"split_files/diffusion_models/anima-aesthetic-v1.1.safetensors#sha256:" + strings.Repeat("a", 64)},
			{Flag: "--clip_l", S3Key: "image/text_encoders/qwen_3_06b_base.safetensors", Bytes: 1_192_135_096},
			{Flag: "--vae", S3Key: "image/vae/qwen_image_vae.safetensors", Bytes: 253_806_246},
		},
	}
}

func TestMainFileFixNamesTheRoleAndTheKeyTheLoaderReads(t *testing.T) {
	fix, ok := engineadmin.MainFileFixFor("image", "anima", animaMisplacedRow())
	if !ok {
		t.Fatal("the af-sandbox row was not recognised as misplaced weights")
	}
	if fix.Flag != "--diffusion-model" {
		t.Errorf("flag = %q, want the role anima's template reads", fix.Flag)
	}
	if fix.To != "image/diffusion_models/anima-aesthetic-v1.1.safetensors" {
		// 🔴 FLAT. Keeping the repository's own `split_files/…` below the role directory is the
		// second half of the same fault: the Agent names a file by its base name, so a key one
		// directory deeper is as unreadable as one in `checkpoints/`.
		t.Errorf("to = %q, want the role's directory and the base name", fix.To)
	}
	if fix.File.ArtifactIdentity == "" || fix.File.Source == "" || fix.File.Bytes == 0 {
		t.Errorf("the move lost what is known about the bytes: %+v", fix.File)
	}
	if fix.File.Flag != "--diffusion-model" || fix.File.S3Key != fix.To {
		t.Errorf("the declaration to write = %+v, want the new role at the new key", fix.File)
	}

	// And every row there is nothing to say about.
	whole := store.EngineModel{Role: "image", ID: "sdxl", BaseModel: "sdxl",
		Files: []store.EngineModelFile{{S3Key: "image/checkpoints/sd_xl_base_1.0.safetensors"}}}
	if _, ok := engineadmin.MainFileFixFor("image", "sdxl", whole); ok {
		t.Error("a family whose template READS a whole checkpoint was called misplaced")
	}
	ok2 := func(m store.EngineModel) bool {
		_, ok := engineadmin.MainFileFixFor("image", "anima", m)
		return ok
	}
	done := animaMisplacedRow()
	done.Files[0] = store.EngineModelFile{Flag: "--diffusion-model",
		S3Key: "image/diffusion_models/anima-aesthetic-v1.1.safetensors"}
	if ok2(done) {
		t.Error("a repaired row is still offered the repair")
	}
	both := animaMisplacedRow()
	both.Files = append(both.Files, store.EngineModelFile{Flag: "--diffusion-model",
		S3Key: "image/diffusion_models/other.safetensors"})
	if ok2(both) {
		// The slot is taken: whatever the unflagged file is, moving it there would give the row
		// two files under one role and the last writer would decide what the loader gets.
		t.Error("a row that already reads weights was offered a second set")
	}
	lora := animaMisplacedRow()
	lora.Kind = "lora"
	if ok2(lora) {
		t.Error("an adapter was offered a checkpoint repair")
	}
}

// 🔴 The whole complaint, end to end: "「不足ファイルを揃える」を押しても、全てが揃わない".
// The parts are attached, the badge still reads `不足: --diffusion-model`, and the answer used
// to be `none`. Now it is one server-side move, and the row is complete when it lands.
func TestCompleteMovesMisplacedWeightsRatherThanDownloadingThemAgain(t *testing.T) {
	st := ingestStore(t)
	ctx := t.Context()
	if err := st.PutEngineModel(ctx, animaMisplacedRow()); err != nil {
		t.Fatal(err)
	}
	from := animaMisplacedRow().Files[0].S3Key
	head := &modelstoretest.Metadata{States: map[string]string{from: modelstore.Present}}
	ecsAPI := &fakeIngestECS{}
	e := newTestComfyEngine(t, "http://127.0.0.1:1", &engineTestECS{})
	e.Settings, e.Ctrl = st, nil
	e.Catalog = newEngineCatalog(st, "image")
	reg := &engineRegistry{ByKey: map[string]*engineRuntimeState{"image": e}}
	reg.Ing = newEngineIngester(engineIngesterConfig{
		Def:     engineIngestDef{TaskDef: "af-ingest", Subnets: []string{"subnet-1"}, SecurityGroups: []string{"sg-1"}},
		Cluster: "c", ECS: ecsAPI, Store: st, Models: st, Storage: modelstore.New("models", head),
	})
	a := newEngineAdminAPI(&manager{store: st}, reg, st)

	press := func(body string) (int, map[string]any) {
		t.Helper()
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost,
			"/api/admin/engines/image/models/anima-aesthetic-v1.1/complete", strings.NewReader(body))
		r.SetPathValue("key", "image")
		r.SetPathValue("id", "anima-aesthetic-v1.1")
		a.CompleteModel(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}, Super: true})
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	// What the row is told before anything is pressed, which is the other half of the fault: the
	// badge named a part to take in and nothing said the row was holding it. 🔴 `main_file_fix`
	// left the row with ADR 0085 P3 — where the bytes are is the ledger's fact — so the answer is
	// 揃える's own dry run, and it names the key the loader reads.
	if code, out := press(`{"check":true}`); code != http.StatusOK || out["action"] != engineadmin.CompleteMoving {
		t.Fatalf("the dry run = %d %v, want the move named before it is spent", code, out)
	}
	code, out := press(`{}`)
	if code != http.StatusOK || out["action"] != "moving" {
		t.Fatalf("complete = %d %v, want a move (and NOT a download of bytes this deployment owns)", code, out)
	}
	if len(ecsAPI.Run) != 1 {
		t.Fatalf("%d tasks started, want exactly the move", len(ecsAPI.Run))
	}
	env := map[string]map[string]string{}
	for _, c := range ecsAPI.Run[0].Overrides.ContainerOverrides {
		kv := map[string]string{}
		for _, pair := range c.Environment {
			kv[aws.ToString(pair.Name)] = aws.ToString(pair.Value)
		}
		env[aws.ToString(c.Name)] = kv
	}
	if env["fetch"]["MODE"] != "move" || env["fetch"]["URL"] != "" {
		t.Errorf("the fetch container = %v, want it told to download nothing", env["fetch"])
	}
	if env["upload"]["MODE"] != "move" || env["upload"]["FROM"] != from ||
		env["upload"]["KEY"] != "image/diffusion_models/anima-aesthetic-v1.1.safetensors" {
		t.Errorf("the upload container = %v, want one `aws s3 mv` inside the bucket", env["upload"])
	}

	// Nothing about the row changes at the door: the declaration follows the bytes, and it
	// follows them when the task has actually moved them.
	rows, _ := st.ListEngineModels(ctx, "image")
	if rows[0].Files[0].S3Key != from {
		t.Fatalf("the row was rewritten before the move landed: %+v", rows[0].Files)
	}
	// Pressing again while it runs must not start a second one — the key is in flight.
	if code, out := press(`{}`); code != http.StatusConflict {
		t.Errorf("a second press while the move runs = %d %v, want a refusal naming the job", code, out)
	}

	// The task lands.
	jobs, err := st.ListEngineIngestJobs(ctx, "image", 10)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs = %d (%v)", len(jobs), err)
	}
	land := func() store.EngineIngestJob {
		t.Helper()
		job := jobs[0]
		if err := st.PutEngineIngestJob(ctx, job); err != nil { // as it was while the task ran
			t.Fatal(err)
		}
		ecsAPI.Tasks = []ecstypes.Task{{
			TaskArn: aws.String(job.TaskArn), LastStatus: aws.String("STOPPED"),
			Containers: []ecstypes.Container{
				{Name: aws.String("fetch"), ExitCode: aws.Int32(0)},
				{Name: aws.String("upload"), ExitCode: aws.Int32(0)},
			},
		}}
		reg.Ing.Reconcile(ctx)
		got, _, _ := st.GetEngineIngestJob(ctx, job.ID)
		return got
	}
	if got := land(); got.State != store.EngineIngestDone {
		t.Fatalf("install: %+v", got)
	}
	rows, _ = st.ListEngineModels(ctx, "image")
	moved := rows[0].Files[0]
	if moved.Flag != "--diffusion-model" || moved.S3Key != "image/diffusion_models/anima-aesthetic-v1.1.safetensors" {
		t.Fatalf("the row still reads %+v", rows[0].Files)
	}
	if len(rows[0].Files) != 3 {
		t.Errorf("the move left the old declaration behind: %+v", rows[0].Files)
	}
	if moved.Bytes == 0 || moved.Source == "" || moved.ArtifactIdentity == "" {
		t.Errorf("the moved file lost its provenance: %+v", moved)
	}
	if got := engineMissingFileFlags("comfy", rows[0]); len(got) != 0 {
		t.Errorf("the row is still refused for %v", got)
	}
	// And the reconciler seeing the same finished task twice is a no-op, not a failure.
	if got := land(); got.State != store.EngineIngestDone {
		t.Errorf("a second install of the same finished move failed: %+v", got)
	}
}

// 🔴 A failed attempt must not fence off the repair it was attempting. Reported from af-sandbox
// 2026-09-15: the first press ran while the CP still held a deregistered task definition, RunTask
// answered 400, and the three job rows it left behind then refused every retry with "the S3 key
// image/diffusion_models/anima-aesthetic-v1.1.safetensors is already recorded" — a key nothing
// had ever written to, because no task existed to write it.
func TestCompleteRetriesAfterAnAttemptThatNeverStartedATask(t *testing.T) {
	st := ingestStore(t)
	ctx := t.Context()
	if err := st.PutEngineModel(ctx, animaMisplacedRow()); err != nil {
		t.Fatal(err)
	}
	from := animaMisplacedRow().Files[0].S3Key
	head := &modelstoretest.Metadata{States: map[string]string{from: modelstore.Present}}
	ecsAPI := &fakeIngestECS{Refuse: "TaskDefinition is inactive"}
	e := newTestComfyEngine(t, "http://127.0.0.1:1", &engineTestECS{})
	e.Settings, e.Ctrl = st, nil
	e.Catalog = newEngineCatalog(st, "image")
	reg := &engineRegistry{ByKey: map[string]*engineRuntimeState{"image": e}}
	reg.Ing = newEngineIngester(engineIngesterConfig{
		Def:     engineIngestDef{TaskDef: "af-ingest", Subnets: []string{"subnet-1"}},
		Cluster: "c", ECS: ecsAPI, Store: st, Models: st, Storage: modelstore.New("models", head),
	})
	a := newEngineAdminAPI(&manager{store: st}, reg, st)
	press := func() (int, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost,
			"/api/admin/engines/image/models/anima-aesthetic-v1.1/complete", strings.NewReader(`{}`))
		r.SetPathValue("key", "image")
		r.SetPathValue("id", "anima-aesthetic-v1.1")
		a.CompleteModel(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}, Super: true})
		return rec.Code, rec.Body.String()
	}
	if code, body := press(); code != http.StatusBadGateway {
		t.Fatalf("a refused RunTask = %d (%s), want the start failure reported", code, body)
	}
	jobs, _ := st.ListEngineIngestJobs(ctx, "image", 10)
	if len(jobs) != 1 || jobs[0].State != store.EngineIngestFailed || jobs[0].TaskArn != "" {
		t.Fatalf("the wreckage of the attempt = %+v, want one failed job with no task", jobs)
	}

	// The cause is fixed; the press has to work.
	ecsAPI.Refuse = ""
	code, body := press()
	if code != http.StatusOK || !strings.Contains(body, `"action":"moving"`) {
		t.Fatalf("the retry = %d (%s), want the move to start", code, body)
	}
}

// 🔴 Bytes two rows read are not one row's to move. The other row's declaration would go on
// naming a key with nothing at it — the silent shape of breakage this repo keeps paying for.
func TestCompleteRefusesToMoveBytesAnotherRowDeclares(t *testing.T) {
	st := ingestStore(t)
	ctx := t.Context()
	row := animaMisplacedRow()
	if err := st.PutEngineModel(ctx, row); err != nil {
		t.Fatal(err)
	}
	if err := st.PutEngineModel(ctx, store.EngineModel{
		Role: "image", ID: "anima-copy", Kind: "checkpoint", BaseModel: "anima",
		Files: []store.EngineModelFile{{Flag: "--diffusion-model", S3Key: row.Files[0].S3Key}},
	}); err != nil {
		t.Fatal(err)
	}
	from := row.Files[0].S3Key
	head := &modelstoretest.Metadata{States: map[string]string{from: modelstore.Present}}
	ecsAPI := &fakeIngestECS{}
	e := newTestComfyEngine(t, "http://127.0.0.1:1", &engineTestECS{})
	e.Settings, e.Ctrl = st, nil
	e.Catalog = newEngineCatalog(st, "image")
	reg := &engineRegistry{ByKey: map[string]*engineRuntimeState{"image": e}}
	reg.Ing = newEngineIngester(engineIngesterConfig{
		Def:     engineIngestDef{TaskDef: "af-ingest", Subnets: []string{"subnet-1"}},
		Cluster: "c", ECS: ecsAPI, Store: st, Models: st, Storage: modelstore.New("models", head),
	})
	a := newEngineAdminAPI(&manager{store: st}, reg, st)
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost,
		"/api/admin/engines/image/models/anima-aesthetic-v1.1/complete", strings.NewReader(`{}`))
	r.SetPathValue("key", "image")
	r.SetPathValue("id", "anima-aesthetic-v1.1")
	a.CompleteModel(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}, Super: true})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "anima-copy") {
		t.Fatalf("moving shared bytes = %d (%s), want a refusal naming the other row", rec.Code, rec.Body.String())
	}
	if len(ecsAPI.Run) != 0 {
		t.Error("the refusal still started a task")
	}
}

// A declaration whose object was purged is a row to take in again. Moving nothing succeeds in
// the task and leaves a row pointing at an empty key, which every check would call complete.
func TestCompleteRefusesToMoveBytesThatAreNotThere(t *testing.T) {
	st := ingestStore(t)
	if err := st.PutEngineModel(t.Context(), animaMisplacedRow()); err != nil {
		t.Fatal(err)
	}
	from := animaMisplacedRow().Files[0].S3Key
	head := &modelstoretest.Metadata{States: map[string]string{from: modelstore.Missing}}
	ecsAPI := &fakeIngestECS{}
	e := newTestComfyEngine(t, "http://127.0.0.1:1", &engineTestECS{})
	e.Settings, e.Ctrl = st, nil
	e.Catalog = newEngineCatalog(st, "image")
	reg := &engineRegistry{ByKey: map[string]*engineRuntimeState{"image": e}}
	reg.Ing = newEngineIngester(engineIngesterConfig{
		Def:     engineIngestDef{TaskDef: "af-ingest", Subnets: []string{"subnet-1"}},
		Cluster: "c", ECS: ecsAPI, Store: st, Models: st, Storage: modelstore.New("models", head),
	})
	a := newEngineAdminAPI(&manager{store: st}, reg, st)
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost,
		"/api/admin/engines/image/models/anima-aesthetic-v1.1/complete", strings.NewReader(`{}`))
	r.SetPathValue("key", "image")
	r.SetPathValue("id", "anima-aesthetic-v1.1")
	a.CompleteModel(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}, Super: true})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "taken in again") {
		t.Fatalf("moving absent bytes = %d (%s), want a refusal that says what to do", rec.Code, rec.Body.String())
	}
	if len(ecsAPI.Run) != 0 {
		t.Error("the refusal still started a task")
	}
}

// 🔴 The other half of the fault, and it is no longer refusable because it is no longer askable:
// `s3Key` and `file_flag` left the wire in ADR 0085 P3, so both spellings the af-sandbox form
// produced — the role's directory with the upstream's `split_files/…` kept below it, and another
// role's directory entirely — are simply not a thing a request can say. The CP composes the key
// from (role, flag, base name) and the press lands where the loader looks.
func TestIngestStagesWhereTheCPSaysWhateverTheRequestCarries(t *testing.T) {
	engineHFRepoStub(t, engineAnimaRepos())
	a, _, st, _ := enginePlanAPI(t)
	rec := httptest.NewRecorder()
	// A caller written against the old shape, asking for both wrong keys at once.
	body := enginePressBody(t, a, "image", `{"id":"anima-aesthetic","kind":"checkpoint",
	  "base_model":"anima","license_accepted":true,
	  "s3Key":"image/checkpoints/a.safetensors",
	  "reuse_s3_key":"image/diffusion_models/split_files/a.safetensors",
	  "file_flag":"--vae","source":{"hf":{"repo":"circlestone-labs/Anima",
	  "file":"split_files/diffusion_models/anima-aesthetic-v1.1.safetensors"}}}`)
	r := httptest.NewRequest(http.MethodPost, "/api/admin/engines/image/ingest", strings.NewReader(body))
	r.SetPathValue("key", "image")
	a.PostIngest(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}, Super: true})
	if rec.Code != http.StatusOK {
		t.Fatalf("the press = %d (%s)", rec.Code, rec.Body.String())
	}
	jobs := engineJobsOf(t, st, "image")
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d", len(jobs))
	}
	if jobs[0].S3Key != "image/diffusion_models/anima-aesthetic-v1.1.safetensors" {
		t.Errorf("staged at %q — a key the request asked for rather than the one the loader reads", jobs[0].S3Key)
	}
}
