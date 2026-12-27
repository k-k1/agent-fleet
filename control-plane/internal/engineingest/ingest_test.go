package engineingest

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/engineingest/engineingesttest"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginetoken"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginetoken/enginetokentest"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelfile"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
)

// freeDestination lets every key through. Package main's own check is tested there.
func freeDestination(context.Context, *modelstore.Bucket, string, string) *APIError { return nil }

func testIngester(t *testing.T, api *engineingesttest.ECS, logs LogsAPI) (*Ingester, *store.SQL) {
	t.Helper()
	st, err := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(Config{
		Def: engine.IngestDef{TaskDef: "af-ingest", Subnets: []string{"subnet-1"},
			SecurityGroups: []string{"sg-1"}, LogGroup: "/af/x/engines", HasToken: false},
		Cluster: "c", ECS: api, Logs: logs, Store: st, Models: st, DestinationUnused: freeDestination,
	}), st
}

func ingestReq() Request {
	return Request{
		Role: "llm", ModelID: "qwen2.5-coder-1.5b", Kind: "gguf",
		S3Key: "llm/qwen2.5-coder-1.5b-instruct-q4_k_m.gguf", AcceptedBy: "u1",
		AcceptedTenant: "t-acme", AcceptedLicense: "apache-2.0",
		ContextTokens: 32768, MaxOutput: 4096,
		Resolved: modelsource.Resolved{
			DownloadURL: "https://huggingface.co/x/y/resolve/main/f.gguf",
			SHA256:      strings.Repeat("a", 64), Bytes: 1117320768,
			License: "apache-2.0", Source: "hf:x/y/f.gguf",
			ArtifactIdentity: modelsource.HFArtifactIdentity("x/y", "f.gguf", "commit-a", strings.Repeat("a", 64)),
		},
	}
}

// The catalogue row appears only when the TASK succeeded, and it appears DISABLED.
func TestEngineIngestJobCreatesTheRowOnlyWhenTheTaskSucceeds(t *testing.T) {
	api := &engineingesttest.ECS{}
	ing, st := testIngester(t, api, nil)
	ctx := context.Background()

	job, aerr := ing.Start(ctx, ingestReq())
	if aerr != nil {
		t.Fatalf("start: %v", aerr.Message)
	}
	if job.State != store.EngineIngestRunning || job.TaskArn == "" {
		t.Fatalf("job = %+v", job)
	}
	// What the task was told: the resolved URL and the sha256 in the fetch container, the key
	// in the upload one. A missing sha256 here is a download nothing verifies.
	env := map[string]string{}
	for _, c := range api.Run[0].Overrides.ContainerOverrides {
		for _, kv := range c.Environment {
			env[aws.ToString(c.Name)+"."+aws.ToString(kv.Name)] = aws.ToString(kv.Value)
		}
	}
	if env["fetch.SHA256"] != strings.Repeat("a", 64) || env["fetch.URL"] == "" {
		t.Errorf("fetch overrides = %v", env)
	}
	if env["upload.KEY"] != "llm/qwen2.5-coder-1.5b-instruct-q4_k_m.gguf" {
		t.Errorf("upload overrides = %v", env)
	}

	// While it runs there is a job and NO catalogue row: a row now would offer a model whose
	// bytes are still coming down the wire.
	if rows, _ := st.ListEngineModels(ctx, "llm"); len(rows) != 0 {
		t.Fatalf("a catalogue row appeared before the task finished: %+v", rows)
	}

	api.Tasks = []ecstypes.Task{{
		TaskArn: aws.String("arn:aws:ecs:x:1:task/c/abc123"), LastStatus: aws.String("STOPPED"),
		Containers: []ecstypes.Container{
			{Name: aws.String("fetch"), ExitCode: aws.Int32(0)},
			{Name: aws.String("upload"), ExitCode: aws.Int32(0)},
		},
	}}
	ing.Reconcile(ctx)

	rows, _ := st.ListEngineModels(ctx, "llm")
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	m := rows[0]
	if m.Enabled {
		t.Error("the row was created enabled — 'staged' and 'offered' are different facts")
	}
	if len(m.Files) != 1 || m.Files[0].Bytes != 1117320768 {
		t.Errorf("files = %+v", m.Files)
	}
	if m.Files[0].ArtifactIdentity != ingestReq().Resolved.ArtifactIdentity {
		t.Errorf("immutable artifact identity was not persisted: %+v", m.Files[0])
	}
	// The whole tuple ADR 0072 open question 11 asks for — (tenant, member, when, licence) —
	// and it has to survive the round trip through job.Spec, which is where it actually lives
	// between the request and the row minutes later.
	if m.LicenseAcceptedBy != "u1" || m.LicenseAcceptedAt == "" {
		t.Errorf("acceptance not recorded: %q / %q", m.LicenseAcceptedBy, m.LicenseAcceptedAt)
	}
	if m.LicenseAcceptedTenant != "t-acme" || m.LicenseAcceptedLicense != "apache-2.0" {
		t.Errorf("the tenant axis of the acceptance was lost: tenant=%q licence=%q",
			m.LicenseAcceptedTenant, m.LicenseAcceptedLicense)
	}
	if m.CommercialUse != "yes" || m.ContextTokens != 32768 {
		t.Errorf("row = %+v", m)
	}
	if got, _, _ := st.GetEngineIngestJob(ctx, job.ID); got.State != store.EngineIngestDone {
		t.Errorf("job state = %q", got.State)
	}
}

func TestEngineIngestMarksCatalogueInstallFailureAsFailed(t *testing.T) {
	api := &engineingesttest.ECS{}
	ing, st := testIngester(t, api, nil)
	req := ingestReq()
	job, aerr := ing.Start(t.Context(), req)
	if aerr != nil {
		t.Fatal(aerr.Message)
	}
	if err := st.PutEngineModel(t.Context(), store.EngineModel{
		Role: req.Role, ID: req.ModelID, Description: "the row that won the race",
	}); err != nil {
		t.Fatal(err)
	}
	api.Tasks = []ecstypes.Task{{
		TaskArn: aws.String(job.TaskArn), LastStatus: aws.String("STOPPED"),
		Containers: []ecstypes.Container{{Name: aws.String("fetch"), ExitCode: aws.Int32(0)},
			{Name: aws.String("upload"), ExitCode: aws.Int32(0)}},
	}}
	ing.Reconcile(t.Context())
	got, ok, err := st.GetEngineIngestJob(t.Context(), job.ID)
	if err != nil || !ok || got.State != store.EngineIngestFailed || !strings.Contains(got.Message, "object was stored") {
		t.Fatalf("job after catalogue collision = %+v, found=%v, err=%v", got, ok, err)
	}
	rows, _ := st.ListEngineModels(t.Context(), req.Role)
	if len(rows) != 1 || rows[0].Description != "the row that won the race" {
		t.Fatalf("catalogue collision overwrote the winning row: %+v", rows)
	}
}

// 🔴 The revision the table names is the revision the task runs on, and the CP has to keep
// reading it. Reported from af-sandbox 2026-09-15, one stack update after this branch's own
// change to the ingest task definition:
//
//	取り込みタスクを起動できませんでした: operation error ECS: RunTask, …
//	InvalidParameterException: TaskDefinition is inactive
//
// CloudFormation registers a NEW revision and DEREGISTERS the previous one, the table publishes
// the new ARN within the same update — and the ingester went on naming the one it booted with,
// because the reloader only ever re-pointed its storage checker. Every ingest, every move and
// every purge on that deployment failed until the Control Plane itself was replaced.
func TestEngineIngestTakesTheTaskDefinitionTheTableNowNames(t *testing.T) {
	api := &engineingesttest.ECS{}
	ing, _ := testIngester(t, api, nil)
	was := ing.Def()
	if _, aerr := ing.Start(t.Context(), ingestReq()); aerr != nil {
		t.Fatalf("first start: %#v", aerr)
	}
	if got := aws.ToString(api.Run[0].TaskDefinition); got != "af-ingest" {
		t.Fatalf("task definition = %q, want the one it booted with", got)
	}

	next := was
	next.TaskDef = "af-ingest:4"
	if !ing.Adopt(next, nil) {
		t.Fatal("a table naming another revision was not adopted")
	}
	if ing.Adopt(next, nil) {
		t.Error("an unchanged table was reported as a change")
	}
	second := ingestReq()
	second.ModelID, second.S3Key = "another", "llm/another.gguf"
	if _, aerr := ing.Start(t.Context(), second); aerr != nil {
		t.Fatalf("second start: %#v", aerr)
	}
	if got := aws.ToString(api.Run[1].TaskDefinition); got != "af-ingest:4" {
		t.Fatalf("task definition = %q, want the revision the table now names", got)
	}
	// An incomplete block is not an adoption: a table read during the migration window carries
	// no ingest at all, and taking it would leave the runner unable to start anything.
	if ing.Adopt(engine.IngestDef{}, nil) || ing.Def().TaskDef != "af-ingest:4" {
		t.Error("an empty ingest block replaced a working declaration")
	}
}

// 🔴 ADR 0072 P2 欠落 6. The row an ingest wrote was always `[{S3Key, Bytes}]` with no flag —
// "one whole checkpoint" — so a SPLIT model could not be assembled by taking its parts in.
// Measured on af-sandbox: the four files of `flux1-dev-fp8` had to be staged as three throwaway
// rows and the real row re-typed through `POST /models`, which is also how two rows came to
// point at the same `clip_l.safetensors`.
//
// Both halves are pinned: the flag reaches the row, and a second download joins the row that is
// already there rather than replacing it.
func TestEngineIngestDeclaresWhatTheFileIsAndAttachesTheRest(t *testing.T) {
	api := &engineingesttest.ECS{}
	ing, st := testIngester(t, api, nil)
	ctx := context.Background()

	stopped := func(arn string) {
		api.Tasks = []ecstypes.Task{{
			TaskArn: aws.String(arn), LastStatus: aws.String("STOPPED"),
			Containers: []ecstypes.Container{
				{Name: aws.String("fetch"), ExitCode: aws.Int32(0)},
				{Name: aws.String("upload"), ExitCode: aws.Int32(0)},
			},
		}}
		ing.Reconcile(ctx)
	}

	unet := ingestReq()
	unet.Role, unet.ModelID, unet.Kind = "image", "flux1-dev-fp8", "checkpoint"
	unet.BaseModel, unet.FileFlag = "flux1", "--diffusion-model"
	unet.S3Key = "image/diffusion_models/flux1-dev-fp8.safetensors"
	unet.Resolved.Bytes = 11900000000
	job, aerr := ing.Start(ctx, unet)
	if aerr != nil {
		t.Fatalf("start: %v", aerr.Message)
	}
	stopped(job.TaskArn)

	rows, _ := st.ListEngineModels(ctx, "image")
	if len(rows) != 1 || len(rows[0].Files) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].Files[0].Flag != "--diffusion-model" {
		t.Fatalf("the file's role was not recorded: %+v — the row reads as a whole checkpoint", rows[0].Files[0])
	}

	// The text encoder is a second download onto the SAME row.
	clip := unet
	clip.FileFlag, clip.S3Key = "--clip_l", "image/text_encoders/clip_l.safetensors"
	clip.Resolved.Bytes = 246144152
	clip.Attach = true
	clip.BaseModel = "" // an attach declares no family: the row settled that when it was created
	job2, aerr := ing.Start(ctx, clip)
	if aerr != nil {
		t.Fatalf("attach start: %v", aerr.Message)
	}
	stopped(job2.TaskArn)

	rows, _ = st.ListEngineModels(ctx, "image")
	if len(rows) != 1 {
		t.Fatalf("the attach created a second row: %+v", rows)
	}
	m := rows[0]
	if len(m.Files) != 2 || m.Files[1].Flag != "--clip_l" || m.Files[1].Bytes != 246144152 {
		t.Fatalf("files = %+v", m.Files)
	}
	// Everything the row already said is still what it says: an attach carries a file and
	// nothing else, which is the whole reason it is not an upsert.
	if m.BaseModel != "flux1" || m.Kind != "checkpoint" || m.LicenseAcceptedBy != "u1" {
		t.Errorf("the attach rewrote the row: %+v", m)
	}
	if m.Files[0].S3Key != "image/diffusion_models/flux1-dev-fp8.safetensors" {
		t.Errorf("the first file was disturbed: %+v", m.Files)
	}

	// A reconcile that sees the same finished task twice must not list the file twice — the
	// active set would then pass `--clip_l` to the engine two times.
	stopped(job2.TaskArn)
	rows, _ = st.ListEngineModels(ctx, "image")
	if len(rows[0].Files) != 2 {
		t.Errorf("a re-reconciled attach duplicated the file: %+v", rows[0].Files)
	}

	// And attaching to a row that is not there says so rather than writing one: the bytes are
	// in the bucket and the operator has to be told which id they were meant for.
	orphan := clip
	orphan.ModelID, orphan.S3Key = "forgotten", "image/text_encoders/t5xxl_fp8.safetensors"
	job3, aerr := ing.Start(ctx, orphan)
	if aerr != nil {
		t.Fatalf("orphan start: %v", aerr.Message)
	}
	stopped(job3.TaskArn)
	rows, _ = st.ListEngineModels(ctx, "image")
	if len(rows) != 1 {
		t.Errorf("an attach to a missing row created one: %+v", rows)
	}
}

// A CP replaced mid-download still writes the row: the spec is on the job, not in memory.
func TestEngineIngestSurvivesAControlPlaneRestart(t *testing.T) {
	api := &engineingesttest.ECS{}
	ing, st := testIngester(t, api, nil)
	ctx := context.Background()
	if _, aerr := ing.Start(ctx, ingestReq()); aerr != nil {
		t.Fatalf("start: %v", aerr.Message)
	}
	// A brand-new ingester over the same database is what a replaced task looks like.
	fresh := New(Config{Def: ing.Def(), Cluster: "c", ECS: api, Store: st, Models: st, DestinationUnused: freeDestination})
	api.Tasks = []ecstypes.Task{{
		TaskArn: aws.String("arn:aws:ecs:x:1:task/c/abc123"), LastStatus: aws.String("STOPPED"),
		Containers: []ecstypes.Container{{Name: aws.String("upload"), ExitCode: aws.Int32(0)}},
	}}
	fresh.Reconcile(ctx)
	if rows, _ := st.ListEngineModels(ctx, "llm"); len(rows) != 1 {
		t.Fatalf("the row was lost with the process that started the job: %+v", rows)
	}
}

// A failed container reports the task's OWN WORDS, not an exit code: "sha256 mismatch" and
// "401" need completely different things from the person reading them.
func TestEngineIngestFailureCarriesTheReason(t *testing.T) {
	api := &engineingesttest.ECS{}
	ing, st := testIngester(t, api, engineingesttest.Logs{Lines: []string{
		"ingest: fetched 12 bytes in 1s",
		"ingest: sha256 mismatch: got dead… want beef…",
	}})
	ctx := context.Background()
	job, _ := ing.Start(ctx, ingestReq())
	api.Tasks = []ecstypes.Task{{
		TaskArn: aws.String("arn:aws:ecs:x:1:task/c/abc123"), LastStatus: aws.String("STOPPED"),
		Containers: []ecstypes.Container{{Name: aws.String("fetch"), ExitCode: aws.Int32(1)}},
	}}
	ing.Reconcile(ctx)

	got, _, _ := st.GetEngineIngestJob(ctx, job.ID)
	if got.State != store.EngineIngestFailed {
		t.Fatalf("state = %q", got.State)
	}
	if !strings.Contains(got.Message, "sha256 mismatch") {
		t.Errorf("message = %q, want the task's own line", got.Message)
	}
	if rows, _ := st.ListEngineModels(ctx, "llm"); len(rows) != 0 {
		t.Error("a failed ingest created a catalogue row")
	}
}

// RunTask can refuse without an error (200 with a failure list), and a job that never got a
// task must still be visible with the reason — otherwise the panel shows nothing and the
// operator presses again.
func TestEngineIngestRecordsARefusedRunTask(t *testing.T) {
	api := &engineingesttest.ECS{Refuse: "Capacity is unavailable"}
	ing, st := testIngester(t, api, nil)
	ctx := context.Background()
	job, aerr := ing.Start(ctx, ingestReq())
	if aerr == nil {
		t.Fatal("a refused RunTask reported success")
	}
	got, ok, _ := st.GetEngineIngestJob(ctx, job.ID)
	if !ok || got.State != store.EngineIngestFailed || !strings.Contains(got.Message, "Capacity") {
		t.Errorf("job = %+v (found=%v)", got, ok)
	}
}

// 🔴 The act the catalogue had no word for: the SAME model, a different file.
//
// `attach` refuses a flag the row already declares, and the unlabelled slot — the checkpoint
// itself — cannot be attached to at all, so moving a model to another quantisation meant
// forgetting the row and building it again. The row is where the licence acceptance lives (a
// record of a HUMAN act, ADR 0072 decision 10), with the family, the params, the enabled state
// and the provenance. All of it was thrown away for what a person thinks of as one file
// changing.
//
// So what this pins is what SURVIVES, plus the one thing that must NOT: the KV geometry, which
// describes the file that just left.
func TestEngineIngestReplaceKeepsTheRowAndRewritesTheGeometry(t *testing.T) {
	api := &engineingesttest.ECS{}
	ing, st := testIngester(t, api, nil)
	ctx := context.Background()

	// The row as it stands: enabled, licence accepted by a person, and carrying the geometry of
	// the q4 it was created from (28 layers — a 1.5B).
	if err := st.PutEngineModel(ctx, store.EngineModel{
		Role: "llm", ID: "qwen2.5-coder-1.5b", Kind: "gguf", Enabled: true,
		Files: []store.EngineModelFile{{S3Key: "llm/old-q4_k_m.gguf", Bytes: 1117320768,
			Source: "hf:x/y/old-q4_k_m.gguf"}},
		ContextTokens: 32768, MaxOutputTokens: 4096,
		License: "apache-2.0", LicenseAcceptedBy: "u1", LicenseAcceptedTenant: "t-acme",
		LicenseAcceptedLicense: "apache-2.0", BaseModel: "", Description: "the one in the menu",
		KVLayers: 28, KVHeadsKV: 2, KVKeyLen: 128, KVValueLen: 128,
	}); err != nil {
		t.Fatal(err)
	}

	req := ingestReq()
	req.Replace = true
	req.S3Key = "llm/new-q8_0.gguf"
	req.Resolved.Source = "hf:x/y/new-q8_0.gguf"
	req.Resolved.Bytes = 1_894_532_000
	// The new file's own header, read at the start of the job exactly as a creating ingest does.
	req.KVGeom = modelfile.Geometry{Layers: 48, HeadsKV: 4, KeyLen: 128, ValLen: 128}
	// None of these may reach the row: a replace changes one file.
	req.ContextTokens, req.MaxOutput = 1024, 128
	req.AcceptedBy, req.AcceptedTenant = "u2", "t-other"
	req.Description = "typed into a form nobody meant to edit"

	job, aerr := ing.Start(ctx, req)
	if aerr != nil {
		t.Fatalf("start: %v", aerr.Message)
	}
	api.Tasks = []ecstypes.Task{{
		TaskArn: aws.String(job.TaskArn), LastStatus: aws.String("STOPPED"),
		Containers: []ecstypes.Container{
			{Name: aws.String("fetch"), ExitCode: aws.Int32(0)},
			{Name: aws.String("upload"), ExitCode: aws.Int32(0)},
		},
	}}
	ing.Reconcile(ctx)

	rows, err := st.ListEngineModels(ctx, "llm")
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %d (%v) — a replace must not create a second row", len(rows), err)
	}
	got := rows[0]
	if len(got.Files) != 1 || got.Files[0].S3Key != "llm/new-q8_0.gguf" {
		t.Fatalf("files = %+v, want the one file swapped", got.Files)
	}
	// 🔴 Per FILE, because the row's own source now names a file that is not there any more.
	if got.Files[0].Source != "hf:x/y/new-q8_0.gguf" {
		t.Errorf("file source = %q — the row points at bytes whose vendor nothing records", got.Files[0].Source)
	}
	if got.Files[0].Bytes != 1_894_532_000 {
		t.Errorf("bytes = %d — the size is what the VRAM floor is computed from", got.Files[0].Bytes)
	}
	// What the ingest knows nothing about and must leave alone. Enabled especially: the model is
	// in the launch menu, and an ingest that switched it off would take it out of every member's
	// picker for a file swap.
	if !got.Enabled {
		t.Error("the row was switched off by a file swap")
	}
	if got.LicenseAcceptedBy != "u1" || got.LicenseAcceptedTenant != "t-acme" {
		t.Errorf("the licence acceptance was rewritten: %q/%q — it records who agreed, and that person did",
			got.LicenseAcceptedBy, got.LicenseAcceptedTenant)
	}
	if got.ContextTokens != 32768 || got.MaxOutputTokens != 4096 || got.Description != "the one in the menu" {
		t.Errorf("the row's own settings were overwritten: ctx=%d out=%d desc=%q",
			got.ContextTokens, got.MaxOutputTokens, got.Description)
	}
	// 🔴 And the geometry IS rewritten. The row holds one set of KV numbers and only the create
	// path ever wrote them, so keeping the old ones would estimate this model's VRAM off a file
	// that no longer exists — 3072 MiB at 32k rather than 448, in the panel that decides whether
	// a GPU can hold it.
	if got.KVLayers != 48 || got.KVHeadsKV != 4 {
		t.Errorf("kv geometry = %d layers / %d kv heads, want the new file's 48/4",
			got.KVLayers, got.KVHeadsKV)
	}
	// The OLD object stays in the bucket. The CP has no s3:DeleteObject (ADR 0072 decision 7) and
	// this runs in the reconciler, with nobody to report a refusal to — and the keys are shared
	// (`clip_l.safetensors` was pointed at from two rows on af-sandbox), so a purge here breaks
	// models nobody touched. The download's own task was run; none of them is a delete.
	if len(api.Run) == 0 {
		t.Fatal("no task was run at all, so the check below proves nothing")
	}
	for _, in := range api.Run {
		for _, o := range in.Overrides.ContainerOverrides {
			for _, kv := range o.Environment {
				if aws.ToString(kv.Name) == "MODE" && aws.ToString(kv.Value) == "delete" {
					t.Error("a replace deleted bytes from the bucket: the keys may be shared, and nothing here could report what it refused to delete")
				}
			}
		}
	}
}

// A replace whose slot is gone by the time the download finishes. The bytes are in the bucket
// and nothing points at them, which is the one outcome worth a log line rather than a silent
// success — and it must NOT fall back to creating a row or appending a second checkpoint.
func TestEngineIngestReplaceOfAForgottenRowWritesNothing(t *testing.T) {
	api := &engineingesttest.ECS{}
	ing, st := testIngester(t, api, nil)
	ctx := context.Background()

	req := ingestReq()
	req.Replace = true
	job, aerr := ing.Start(ctx, req)
	if aerr != nil {
		t.Fatalf("start: %v", aerr.Message)
	}
	api.Tasks = []ecstypes.Task{{
		TaskArn: aws.String(job.TaskArn), LastStatus: aws.String("STOPPED"),
		Containers: []ecstypes.Container{
			{Name: aws.String("fetch"), ExitCode: aws.Int32(0)},
			{Name: aws.String("upload"), ExitCode: aws.Int32(0)},
		},
	}}
	ing.Reconcile(ctx)

	if rows, err := st.ListEngineModels(ctx, "llm"); err != nil || len(rows) != 0 {
		t.Fatalf("rows = %d (%v) — a replace with no row to replace in must write nothing", len(rows), err)
	}
	if got, _, _ := st.GetEngineIngestJob(ctx, job.ID); got.State != store.EngineIngestFailed ||
		!strings.Contains(got.Message, "object was stored") {
		t.Fatalf("orphaned replacement was shown as successful: %+v", got)
	}
}

// sealed stands in for the Control Plane's custodian: what is stored is the token itself.
type sealed struct{}

func (sealed) SealTenantSecret(_ context.Context, ref, secret string) (string, string, error) {
	return secret, ref, nil
}

func (sealed) OpenTenantSecret(_ context.Context, enc, _ string) (string, error) { return enc, nil }

// Without the registered token in the stack's secret the download fails minutes later with a 401
// that blames the licence, so a secret that cannot be written stops the ingest, in the token
// package's own words.
func TestStartIsRefusedWhenARegisteredTokenCannotBeStaged(t *testing.T) {
	for _, tc := range []struct {
		setting string
		tokens  func(store.SettingsStore, *enginetokentest.Secrets) (*enginetoken.HF, *enginetoken.Civitai)
	}{
		{enginetoken.HFSetting, func(st store.SettingsStore, sm *enginetokentest.Secrets) (*enginetoken.HF, *enginetoken.Civitai) {
			return enginetoken.NewHF(engine.IngestDef{TokenSecret: "arn"}, st, sealed{}, sm), nil
		}},
		{enginetoken.CivitaiSetting, func(st store.SettingsStore, sm *enginetokentest.Secrets) (*enginetoken.HF, *enginetoken.Civitai) {
			return nil, enginetoken.NewCivitai(engine.IngestDef{CivitaiTokenSecret: "arn"}, st, sealed{}, sm)
		}},
	} {
		api := &engineingesttest.ECS{}
		with, st := testIngester(t, api, nil)
		if err := st.SetSetting(t.Context(), tc.setting, "tok"); err != nil {
			t.Fatal(err)
		}
		sm := &enginetokentest.Secrets{Fail: errors.New("denied")}
		hf, civitai := tc.tokens(st, sm)
		ing := New(Config{Def: with.Def(), Cluster: "c", ECS: api, Store: st, Models: st,
			HF: hf, Civitai: civitai, DestinationUnused: freeDestination})
		_, aerr := ing.Start(t.Context(), ingestReq())
		if aerr == nil || aerr.Status != http.StatusBadGateway || aerr.Code == "" || !strings.Contains(aerr.Message, "denied") {
			t.Errorf("%s: start = %+v, want the token package's refusal", tc.setting, aerr)
		}
		jobs, err := st.ListActiveEngineIngestJobs(t.Context())
		if err != nil || len(jobs) != 0 || len(api.Run) != 0 {
			t.Errorf("%s: %d job(s) and %d task(s) left behind (%v)", tc.setting, len(jobs), len(api.Run), err)
		}
	}
}
