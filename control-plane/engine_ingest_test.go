package main

// engine_ingest_test.go — resolving a source, and the life of an ingest job (ADR 0072 P4).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineingest"
	"github.com/k-k1/agent-fleet/control-plane/internal/engineingest/engineingesttest"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelfile"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelfile/modelfiletest"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource/modelsourcetest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func hfStub(t *testing.T) *httptest.Server { return modelsourcetest.HuggingFace(t) }

func civitaiStub(t *testing.T, download int) *httptest.Server {
	return modelsourcetest.Civitai(t, &modelsource.CivitaiBase, download)
}

func engineResolveHFFile(ctx context.Context, hf engineIngestHF) (engineResolved, *apiError) {
	return engineIngestResolve(ctx, engineIngestSource{HF: &hf})
}

func engineResolveCivitaiVersion(ctx context.Context, c engineIngestCivitai) (engineResolved, *apiError) {
	return engineIngestResolve(ctx, engineIngestSource{Civitai: &c})
}

// Where a row came from outlives the job that created it.
//
// 🔴 The id is deliberately short — unique only within one role in one deployment, because it is
// what a member reads in the launch menu and every character also rides in the 4,096-character
// SSM active set. Two vendors publishing a model of the same name is therefore a collision the
// ingest refuses, not one the id prevents. What refusing does NOT do is say which vendor the
// row that is already there came from, and engine_ingest_jobs.source answers that only while
// the job row lives.
func TestEngineIngestRowRemembersWhereItCameFrom(t *testing.T) {
	api := &fakeIngestECS{}
	ing, st := testIngester(t, api, nil)
	ctx := context.Background()
	req := ingestReq()
	req.Resolved.Source = "hf:black-forest-labs/FLUX.1-dev/flux1-dev.safetensors"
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

	rows, err := st.ListEngineModels(ctx, req.Role)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %d (%v)", len(rows), err)
	}
	if rows[0].Source != "hf:black-forest-labs/FLUX.1-dev/flux1-dev.safetensors" {
		t.Errorf("source = %q — the catalogue cannot say which vendor this model is", rows[0].Source)
	}
	// And the panel says it. A column nothing renders is a column nobody can use.
	if engineAdminModelRow(rows[0])["source"] != rows[0].Source {
		t.Error("the provenance is stored but never shown")
	}
	// Absent, not "unknown", for a row that came from the stack rather than a URL.
	if _, ok := engineAdminModelRow(store.EngineModel{ID: "seeded"})["source"]; ok {
		t.Error("a seeded row claims a provenance nobody recorded")
	}
}

// 🔴 And every PART remembers its own, which the row above cannot say for a split model.
//
// A FLUX.1 row is four files and they arrive as four downloads: the first creates the row, the
// other three are attaches, and an attach writes only the file. So the row's own source
// describes file one — while a reader takes one `hf:…/FLUX.1-dev/…` line under a four-file row
// as the provenance of all four. The parts really do come from different repositories: the
// text encoders in ADR 0072's table are not published by whoever published the diffusion model.
func TestEngineIngestAttachedPartRemembersItsOwnSource(t *testing.T) {
	api := &fakeIngestECS{}
	ing, st := testIngester(t, api, nil)
	ctx := context.Background()
	finish := func(req engineIngestRequest) {
		t.Helper()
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
	}
	first := ingestReq()
	first.Resolved.Source = "hf:black-forest-labs/FLUX.1-dev/flux1-dev.safetensors"
	first.S3Key = "image/diffusion_models/flux1-dev.safetensors"
	finish(first)

	part := ingestReq()
	part.Attach, part.FileFlag = true, "--t5xxl"
	part.S3Key = "image/text_encoders/t5xxl_fp8_e4m3fn.safetensors"
	part.Resolved.Source = "hf:comfyanonymous/flux_text_encoders/t5xxl_fp8_e4m3fn.safetensors"
	finish(part)

	rows, err := st.ListEngineModels(ctx, first.Role)
	if err != nil || len(rows) != 1 || len(rows[0].Files) != 2 {
		t.Fatalf("rows = %d (%v)", len(rows), err)
	}
	for i, want := range []string{first.Resolved.Source, part.Resolved.Source} {
		if got := rows[0].Files[i].Source; got != want {
			t.Errorf("file %d source = %q, want %q — a part taken in from another repository"+
				" has no provenance of its own once the job row is gone", i, got, want)
		}
	}
	// The row still says where IT came from: the two facts are both kept, because the licence
	// that was accepted belongs to the repository the row was created from.
	if rows[0].Source != first.Resolved.Source {
		t.Errorf("the row's own source = %q, want %q", rows[0].Source, first.Resolved.Source)
	}
	// And the panel is told, per file. A column nothing renders is a column nobody can use.
	fileRows, _ := engineAdminModelRow(rows[0])["file_rows"].([]map[string]any)
	if len(fileRows) != 2 || fileRows[1]["source"] != part.Resolved.Source {
		t.Errorf("file_rows = %+v — the per-file provenance is stored but never shown", fileRows)
	}
	// Absent, not empty: a file staged by hand has no upstream, and an empty string in the
	// answer is a claim that somebody looked and found nothing.
	bare := engineModelFileRows(store.EngineModel{Files: []store.EngineModelFile{{S3Key: "llm/x.gguf"}}})
	if _, ok := bare[0]["source"]; ok {
		t.Error("a hand-staged file claims a provenance nobody recorded")
	}
}

// engineSourceURL is the inverse of the `Source:` lines the resolvers write, and the panel draws
// a link ONLY when it answers — the rest stay text, which is what an operator can still read.
func TestEngineSourceURL(t *testing.T) {
	for _, c := range []struct{ what, source, want string }{
		{"a Hugging Face file", "hf:Qwen/Qwen2.5-Coder-1.5B-Instruct-GGUF/qwen2.5-coder-1.5b-instruct-q4_k_m.gguf",
			"https://huggingface.co/Qwen/Qwen2.5-Coder-1.5B-Instruct-GGUF/blob/main/qwen2.5-coder-1.5b-instruct-q4_k_m.gguf"},
		{"a file in a subdirectory", "hf:unsloth/Qwen3-30B-GGUF/Q4_K_M/qwen3-30b-Q4_K_M.gguf",
			"https://huggingface.co/unsloth/Qwen3-30B-GGUF/blob/main/Q4_K_M/qwen3-30b-Q4_K_M.gguf"},
		// 🔴 The whole reason this is composed in the Control Plane. `civitai:<id>` is a model
		// VERSION id, and the model id in the page's URL is a different number — so
		// `civitai.com/models/<id>` opens A DIFFERENT MODEL.
		//
		// 🔴 And it is the REDIRECT, not `/models/?modelVersionId=<id>`: that form answers 200
		// with the model LIST (measured 2026-09-15, reported from the panel as a link that
		// "opens the wrong page"), while `/model-versions/<id>` is a 308 to
		// `/models/4451?modelVersionId=5038` and on to the slug. A link that opens SOMETHING is
		// the kind nobody reports as broken. The same form goes to LicenseURL.
		{"a Civitai version", "civitai:1759168", "https://civitai.com/model-versions/1759168"},
		// 🔴 A url source is the direct download of the weights (22 GB in ADR 0072's table).
		// A link in a panel that says "where this came from" must not start one.
		{"a plain url", "https://example.invalid/m.safetensors", ""},
		// Two segments cannot be told apart: `hf:gpt2/model.gguf` is either a legacy
		// single-segment repository plus a file, or an owner and a repository with no file.
		{"a two-segment hf source", "hf:gpt2/model.gguf", ""},
		{"an hf source with no file", "hf:Qwen/Qwen2.5-Coder-1.5B-Instruct-GGUF/", ""},
		{"a civitai source that is not a number", "civitai:v3", ""},
		{"a seeded row", "", ""},
		{"something nobody has written yet", "ollama:qwen3", ""},
	} {
		if got := engineSourceURL(c.source); got != c.want {
			t.Errorf("%s (%q) = %q, want %q", c.what, c.source, got, c.want)
		}
	}
	// And the row carries it beside the text, absent when it could not be composed — the panel
	// branches on the field arriving rather than parsing the string a second time.
	row := engineAdminModelRow(store.EngineModel{ID: "x", Source: "civitai:1759168"})
	if row["source_url"] != "https://civitai.com/model-versions/1759168" {
		t.Errorf("source_url = %v", row["source_url"])
	}
	plain := engineAdminModelRow(store.EngineModel{ID: "x", Source: "https://example.invalid/m.safetensors"})
	if _, ok := plain["source_url"]; ok {
		t.Error("a url source was turned into a link — that click is a 22 GB download")
	}
	if plain["source"] != "https://example.invalid/m.safetensors" {
		t.Error("the source text was dropped along with the link — the operator can read it")
	}
}

// What the resolve found out reaches the panel: the identity a reuse is compared on, and that a
// source with no wall can be taken in.
func TestEngineResolvedRowCarriesWhatTheResolveAnswered(t *testing.T) {
	old := modelsource.HFBase
	modelsource.HFBase = hfStub(t).URL
	t.Cleanup(func() { modelsource.HFBase = old })

	got, aerr := engineResolveHFFile(t.Context(), engineIngestHF{Repo: "Qwen/Qwen2.5-Coder-1.5B-Instruct-GGUF",
		File: "qwen2.5-coder-1.5b-instruct-q4_k_m.gguf"})
	if aerr != nil {
		t.Fatalf("resolve: %v", aerr.message)
	}
	if row := engineResolvedRow(got, engineDeploymentTokens{}, "", modelfile.Geometry{}); got.ArtifactIdentity == "" ||
		row["artifact_identity"] != got.ArtifactIdentity {
		t.Errorf("resolve wire artifact_identity = %v, want %q", row["artifact_identity"], got.ArtifactIdentity)
	}

	civitaiStub(t, http.StatusOK)
	got, aerr = engineResolveCivitaiVersion(t.Context(), engineIngestCivitai{VersionID: 128713})
	if aerr != nil {
		t.Fatalf("resolve: %v", aerr.message)
	}
	if row := engineResolvedRow(got, engineDeploymentTokens{}, "", modelfile.Geometry{}); row["can_ingest"] != true {
		t.Errorf("can_ingest = %v for an asset with no wall at all", row["can_ingest"])
	}
}

// 🔴 The context length is a CEILING, not a setting. Hugging Face answers what the architecture
// allows (the 30B in this deployment says 262144); what fits in an L4 is a different question
// and the deployment runs that model at 32768. So it rides as its own field for the panel to
// OFFER, and nothing here or below ever writes it into a row by itself.
func TestEngineResolveCarriesTheModelsOwnContextLength(t *testing.T) {
	srv := hfStub(t)
	old := modelsource.HFBase
	modelsource.HFBase = srv.URL
	t.Cleanup(func() { modelsource.HFBase = old })

	got, aerr := engineResolveHFFile(context.Background(), engineIngestHF{
		Repo: "Qwen/Qwen2.5-Coder-0.5B-Instruct-GGUF", File: "qwen2.5-coder-0.5b-instruct-q4_k_m.gguf"})
	if aerr != nil {
		t.Fatalf("resolve: %v", aerr.message)
	}
	if got.ContextLength != 32768 {
		t.Errorf("context_length = %d, want 32768", got.ContextLength)
	}
	if row := engineResolvedRow(got, engineDeploymentTokens{}, "", modelfile.Geometry{}); row["context_length"] != 32768 {
		t.Errorf("the panel is not told the context length: %v", row["context_length"])
	}

	// A repository with no GGUF has no such field, and an absent one must not surface as 0 —
	// the panel would offer a window of zero tokens as though it had been measured.
	flux, aerr := engineResolveHFFile(context.Background(), engineIngestHF{
		Repo: "black-forest-labs/FLUX.1-dev", File: "flux1-dev.safetensors"})
	if aerr != nil {
		t.Fatalf("gated resolve: %v", aerr.message)
	}
	if _, ok := engineResolvedRow(flux, engineDeploymentTokens{}, "", modelfile.Geometry{})["context_length"]; ok {
		t.Error("a repository with no gguf metadata reported a context length")
	}
}

// 🔴 The KV cache is the half of the VRAM answer that used to arrive four minutes and one
// purchased GPU too late: a borrowed llm engine took 17 GB of weights onto an L4 (24 GB) and
// then died with `cudaMalloc failed: out of memory ... failed to allocate buffer for kv cache`
// for the 16 GB its window wanted. So the resolve — the answer the panel draws BEFORE the
// button — carries what the cache costs per 1024 tokens, and the panel multiplies.
//
// Per 1024 tokens rather than at some assumed window, because the window is still being typed
// when this is read; the cache is linear in it, so one number answers every value.
func TestEngineResolvedRowCarriesTheKVCostPerThousandTokens(t *testing.T) {
	// The 30B this deployment runs: 48 layers, 4 KV heads, 128/128 — 3072 MiB at 32768 tokens
	// (internal/modelfile/gguf_test.go), so 96 MiB per 1024.
	row := engineResolvedRow(engineResolved{}, engineDeploymentTokens{}, "", modelfile.Geometry{Layers: 48, HeadsKV: 4, KeyLen: 128, ValLen: 128})
	if row["kv_mib_per_1k_tokens"] != 96 {
		t.Errorf("kv_mib_per_1k_tokens = %v, want 96", row["kv_mib_per_1k_tokens"])
	}
	// 🔴 ABSENT, not zero. The header read is best-effort and silent by design, and a 0 on the
	// wire is a model whose window is free — which is the lie this whole field exists to stop.
	// A partial geometry is the same case: three numbers out of four answer nothing.
	for _, g := range []modelfile.Geometry{{}, {Layers: 48, HeadsKV: 4, KeyLen: 128}} {
		if v, ok := engineResolvedRow(engineResolved{}, engineDeploymentTokens{}, "", g)["kv_mib_per_1k_tokens"]; ok {
			t.Errorf("geometry %+v reported a KV cost of %v — unread must not read as measured", g, v)
		}
	}
}

// 🔴 ADR 0072 P2 欠落 5. Civitai's metadata call answers 200 with the hash, the size and the
// download URL for assets whose UPLOADER requires a logged-in account — so the resolve said
// `can_ingest: true`, a Fargate task ran for nine minutes and died with
// `curl: (22) The requested URL returned error: 401`, which is what reached the operator.
// Measured on af-sandbox: five assets, split 200 / 401 / 403.
//
// Hugging Face's equivalent is refused up front (`gated_no_token`) and this now is too — with
// its own code, because no token registered anywhere on this deployment would change the
// answer.
func TestEngineResolveCivitaiSpotsAnAssetThatNeedsAnAccount(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		civitaiStub(t, status)
		got, aerr := engineResolveCivitaiVersion(context.Background(), engineIngestCivitai{VersionID: 128713})
		if aerr != nil {
			// Not an error: everything the panel shows about the asset is still true, and the
			// licence has to be on screen before the refusal makes sense.
			t.Fatalf("resolve of a %d asset: %v", status, aerr.message)
		}
		if !got.LoginRequired {
			t.Errorf("a %d download resolved as freely fetchable", status)
		}
		row := engineResolvedRow(got, engineDeploymentTokens{HF: true}, "", modelfile.Geometry{})
		if row["can_ingest"] != false || row["login_required"] != true {
			t.Errorf("the panel is not told (%d): %v", status, row)
		}
		// NOT reported as gated: that word sends somebody to the Hugging Face token field,
		// which cannot help here — and neither does registering one, which is why the row above
		// is built WITH an hf token and still refuses.
		if row["gated"] == true {
			t.Errorf("a Civitai login wall was reported as a gated repository (%d)", status)
		}
		// 🔴 The account that DOES answer this wall. The fetch container has sent
		// `Authorization: Bearer $CIVITAI_TOKEN` since the token was registrable, so refusing
		// here was refusing a download that could have run. It is a warning rather than a
		// promise: the CP resolves anonymously and cannot ask whether that account satisfies
		// this uploader, the same honesty `gated_needs_acceptance` is built on.
		withCivitai := engineResolvedRow(got, engineDeploymentTokens{Civitai: true}, "", modelfile.Geometry{})
		if withCivitai["can_ingest"] != true || withCivitai["civitai_needs_account"] != true {
			t.Errorf("a registered Civitai token still cannot start the download (%d): %v", status, withCivitai)
		}
		if withCivitai["login_required"] != true {
			t.Errorf("the wall stopped being mentioned once a token existed (%d): %v", status, withCivitai)
		}
	}

	// It fails OPEN in the directions it cannot read. A CDN that dislikes a ranged GET is not a
	// login wall, and neither is a probe that could not be made at all.
	civitaiStub(t, http.StatusMethodNotAllowed)
	got, aerr := engineResolveCivitaiVersion(context.Background(), engineIngestCivitai{VersionID: 128713})
	if aerr != nil || got.LoginRequired {
		t.Errorf("a 405 was read as a login wall (%v)", aerr)
	}
}

// 🔴 401 and 403 on a gated Hugging Face repository are two different failures with two
// different fixes, and the ingest task reports both as one line of curl.
//
// Measured on af-sandbox (ADR 0072 P5 実機検証): with ONE registered token, FLUX.1-dev came
// down and SD3.5 Medium died on `curl: (22) The requested URL returned error: 403`; accepting
// that repository's terms on Hugging Face with the token's account made the retry work. So 403
// is "the token arrived and that account has not accepted THIS repository" — nothing to do
// with registering a token, which is what 401 means.
//
// Both statuses are asserted: with only one, a classifier with no branch at all passes.
func TestEngineIngestFailureTellsTheTwoGatedRefusalsApart(t *testing.T) {
	const curl403 = "curl: (22) The requested URL returned error: 403"
	const curl401 = "curl: (22) The requested URL returned error: 401"
	for _, c := range []struct {
		source, msg, want, why string
	}{
		{"hf:stabilityai/stable-diffusion-3.5-medium/sd3.5_medium.safetensors", curl403,
			errCodeIngestGatedNotAccepted, "the token arrived; that account has not accepted the terms"},
		{"hf:black-forest-labs/FLUX.1-dev/flux1-dev.safetensors", curl401,
			errCodeIngestGatedNoToken, "no token reached the task at all"},
		{"hf:x/y/z.gguf", "HTTP/1.1 403 Forbidden", errCodeIngestGatedNotAccepted,
			"a verbose run prints the status line instead of curl's sentence"},
		{"civitai:128713", curl401, errCodeIngestCivitaiNoToken,
			"no Civitai token reached the task at all"},
		{"civitai:128713", curl403, errCodeIngestCivitaiLogin,
			"a Civitai token arrived and this deployment's account still cannot have the file"},
		{"https://example.com/m.gguf", curl403, "",
			"somebody's own server refusing is not something this can advise on"},
		{"hf:x/y/z.gguf", "sha256 mismatch: got aa… want bb…", "",
			"the failure that is not about access at all"},
		{"hf:x/y/model-403b.gguf", "curl: (56) connection reset", "",
			"a filename is not a diagnosis"},
	} {
		if got := engineIngestFailureCode(c.source, c.msg); got != c.want {
			t.Errorf("engineIngestFailureCode(%q, %q) = %q, want %q — %s", c.source, c.msg, got, c.want, c.why)
		}
	}

	// And it reaches the panel beside the task's own words rather than instead of them: the
	// curl line is sometimes the only detail there is.
	row := engineIngestJobRow(store.EngineIngestJob{
		ID: "j1", ModelID: "sd35-medium", State: store.EngineIngestFailed,
		Source: "hf:stabilityai/stable-diffusion-3.5-medium/sd3.5_medium.safetensors", Message: curl403,
	})
	if row["code"] != errCodeIngestGatedNotAccepted || row["message"] != curl403 {
		t.Errorf("job row = %v", row)
	}
	if _, ok := engineIngestJobRow(store.EngineIngestJob{ID: "j2", State: store.EngineIngestDone})["code"]; ok {
		t.Error("a job that did not fail carries a diagnosis")
	}
}

// --- the job's life -----------------------------------------------------------

type (
	fakeIngestECS  = engineingesttest.ECS
	fakeIngestLogs = engineingesttest.Logs
)

func ingestStore(t *testing.T) *store.SQL {
	t.Helper()
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return st
}

func testIngester(t *testing.T, api *fakeIngestECS, logs engineingest.LogsAPI) (*engineIngester, *store.SQL) {
	t.Helper()
	st := ingestStore(t)
	return newEngineIngester(engineIngesterConfig{
		Def: engineIngestDef{TaskDef: "af-ingest", Subnets: []string{"subnet-1"},
			SecurityGroups: []string{"sg-1"}, LogGroup: "/af/x/engines", HasToken: false},
		Cluster: "c", ECS: api, Logs: logs, Store: st, Models: st,
	}), st
}

func ingestReq() engineIngestRequest {
	return engineIngestRequest{
		Role: "llm", ModelID: "qwen2.5-coder-1.5b", Kind: "gguf",
		S3Key: "llm/qwen2.5-coder-1.5b-instruct-q4_k_m.gguf", AcceptedBy: "u1",
		AcceptedTenant: "t-acme", AcceptedLicense: "apache-2.0",
		ContextTokens: 32768, MaxOutput: 4096,
		Resolved: engineResolved{
			DownloadURL: "https://huggingface.co/x/y/resolve/main/f.gguf",
			SHA256:      strings.Repeat("a", 64), Bytes: 1117320768,
			License: "apache-2.0", Source: "hf:x/y/f.gguf",
			ArtifactIdentity: modelsource.HFArtifactIdentity("x/y", "f.gguf", "commit-a", strings.Repeat("a", 64)),
		},
	}
}

// VAE follow-ups start from the reconciler rather than PostIngest, so the ingester itself has to
// retain the destination fence. Otherwise a second task could overwrite a known object before
// either task has a chance to install its catalogue change.
func TestEngineIngestStartRefusesARecordedDestinationBeforeRunTask(t *testing.T) {
	api := &fakeIngestECS{}
	ing, st := testIngester(t, api, nil)
	req := ingestReq()
	if err := st.PutEngineModel(t.Context(), store.EngineModel{
		Role: req.Role, ID: "already-there", Files: []store.EngineModelFile{{S3Key: req.S3Key}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, aerr := ing.Start(t.Context(), req); aerr == nil || aerr.Status != http.StatusConflict ||
		!strings.Contains(aerr.Message, "already recorded") {
		t.Fatalf("recorded destination start = %#v, want conflict", aerr)
	}
	if len(api.Run) != 0 {
		t.Fatalf("recorded destination started %d ingest task(s)", len(api.Run))
	}
}

// The gate that costs nothing and saves a Fargate task: a gated repository on a deployment
// with no HF token is refused at the API, before anything is started.
func TestEngineResolvedRowRefusesGatedWithoutAToken(t *testing.T) {
	res := engineResolved{Gated: true, LicenseName: "flux-1-dev-non-commercial-license"}
	row := engineResolvedRow(res, engineDeploymentTokens{}, "", modelfile.Geometry{})
	if row["can_ingest"] != false {
		t.Error("a gated model read as ingestible with no token")
	}
	if row["commercial_use"] != "no" {
		t.Errorf("commercial_use = %v", row["commercial_use"])
	}
	if engineResolvedRow(res, engineDeploymentTokens{HF: true}, "", modelfile.Geometry{})["can_ingest"] != true {
		t.Error("a gated model with a token configured was still refused")
	}
	// An ungated model needs no token at all.
	if engineResolvedRow(engineResolved{}, engineDeploymentTokens{}, "", modelfile.Geometry{})["can_ingest"] != true {
		t.Error("an ungated model was refused")
	}
	b, _ := json.Marshal(row)
	if strings.Contains(string(b), "token\":\"") {
		t.Error("a token value reached the wire")
	}
}

// --- forgetting a row of the history (the delete the table never had) ---------

// adminIngestDelete drives DELETE …/ingest/{id} the way the mux does, and answers the code and
// the body so a test can assert both the refusal and what the panel would then draw.
func adminIngestDelete(t *testing.T, a engineAdminAPI, g engineIngestGrant, key, id string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("DELETE", "/api/admin/engines/"+key+"/ingest/"+id, nil)
	r.SetPathValue("key", key)
	r.SetPathValue("id", id)
	a.DeleteIngest(rec, r, g)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func seedIngestJob(t *testing.T, st store.Store, id, role, state, tenant, s3key string) {
	t.Helper()
	if err := st.PutEngineIngestJob(t.Context(), store.EngineIngestJob{
		ID: id, Role: role, ModelID: id, S3Key: s3key, Source: "hf:x/" + id,
		State: state, TenantID: tenant,
	}); err != nil {
		t.Fatalf("seed %s: %v", id, err)
	}
}

// 🔴 A job that is still going may NOT be forgotten, and this is the reason the state is
// checked at all: the row is not the task. Deleting it leaves the ECS task downloading, and
// minutes later that task writes its catalogue row with nothing on screen that says where the
// model came from — while the reconciler, which would have moved this row to `done`, finds
// nothing to update and the outcome (a sha256 mismatch, say) is lost.
func TestIngestHistoryKeepsAJobThatIsStillRunning(t *testing.T) {
	a, _, st := engineModelAdminAPI(t)
	super := engineIngestGrant{Ident: store.Identity{ID: "u1"}, Super: true}
	seedIngestJob(t, st, "j-running", "image", store.EngineIngestRunning, "", "image/a.safetensors")
	seedIngestJob(t, st, "j-pending", "image", store.EngineIngestPending, "", "image/b.safetensors")

	for _, id := range []string{"j-running", "j-pending"} {
		code, out := adminIngestDelete(t, a, super, "image", id)
		if code != http.StatusConflict {
			t.Fatalf("delete %s = %d (%v), want 409 — the task outlives the row", id, code, out)
		}
		if err, _ := out["error"].(map[string]any); err == nil || err["code"] != errCodeIngestJobLive {
			t.Errorf("the refusal does not name itself: %v", out)
		}
		if _, ok, _ := st.GetEngineIngestJob(t.Context(), id); !ok {
			t.Errorf("%s was deleted anyway", id)
		}
	}

	// Positive control, in the same test: the SAME row, once it has stopped, goes. Without
	// this, an implementation that refused every delete would pass the assertions above.
	seedIngestJob(t, st, "j-running", "image", store.EngineIngestDone, "", "image/a.safetensors")
	code, out := adminIngestDelete(t, a, super, "image", "j-running")
	if code != http.StatusOK {
		t.Fatalf("delete of a finished job = %d (%v)", code, out)
	}
	if _, ok, _ := st.GetEngineIngestJob(t.Context(), "j-running"); ok {
		t.Error("a finished job survived its own deletion")
	}
	// And the answer is the remaining list, so the panel draws the server's list rather than
	// one it edited locally.
	jobs, _ := out["jobs"].([]any)
	if len(jobs) != 1 {
		t.Fatalf("the answer's list = %v, want the one job that is left", out["jobs"])
	}
	if first, _ := jobs[0].(map[string]any); first["id"] != "j-pending" {
		t.Errorf("the remaining job = %v", jobs[0])
	}
	// A `failed` job is forgettable too: it created no row, and the whole point of the delete
	// is that a shelf of dead attempts can be cleared.
	seedIngestJob(t, st, "j-failed", "image", store.EngineIngestFailed, "", "image/c.safetensors")
	if code, out := adminIngestDelete(t, a, super, "image", "j-failed"); code != http.StatusOK {
		t.Fatalf("delete of a failed job = %d (%v)", code, out)
	}
}

// The delete is narrowed by the SAME rule the list is (ADR 0072 open question 11). Without it
// the reduced panel a granted tenant_admin gets is a read-only view of one tenant's jobs with a
// delete button for every tenant's — and the ids are in the answer they already hold.
//
// 🔴 The operator's own jobs carry NO tenant, so `j.TenantID != g.TenantID` has to be a
// comparison and never "narrow only when a tenant was resolved": written the second way, a
// tenant_admin deletes exactly the deployment-wide jobs they cannot see.
func TestIngestHistoryDeleteIsNarrowedToTheCallersTenant(t *testing.T) {
	a, _, st := engineModelAdminAPI(t)
	acme := engineIngestGrant{Ident: store.Identity{ID: "u-acme"}, TenantID: "t-acme"}
	seedIngestJob(t, st, "j-acme", "image", store.EngineIngestDone, "t-acme", "image/acme.safetensors")
	seedIngestJob(t, st, "j-beta", "image", store.EngineIngestDone, "t-beta", "image/beta.safetensors")
	seedIngestJob(t, st, "j-operator", "image", store.EngineIngestDone, "", "image/op.safetensors")

	for _, id := range []string{"j-beta", "j-operator"} {
		code, out := adminIngestDelete(t, a, acme, "image", id)
		if code != http.StatusNotFound {
			t.Fatalf("acme deleting %s = %d (%v), want 404", id, code, out)
		}
		// 404 and not 403: "you may not touch job X" would confirm that job X exists, and the
		// id is the only thing a caller needs to guess.
		if err, _ := out["error"].(map[string]any); err == nil || err["code"] != errCodeIngestJobUnknown {
			t.Errorf("the refusal names the wrong thing: %v", out)
		}
		if _, ok, _ := st.GetEngineIngestJob(t.Context(), id); !ok {
			t.Errorf("%s was deleted by another tenant", id)
		}
	}
	// Positive control: their own job goes, so the 404s above are the narrowing and not a
	// delete that never works.
	if code, out := adminIngestDelete(t, a, acme, "image", "j-acme"); code != http.StatusOK {
		t.Fatalf("acme deleting their own job = %d (%v)", code, out)
	}
	if _, ok, _ := st.GetEngineIngestJob(t.Context(), "j-acme"); ok {
		t.Error("acme's own job survived")
	}
	// And the operator, who has no tenant to be acting for, reaches both of the others.
	super := engineIngestGrant{Ident: store.Identity{ID: "u0"}, Super: true}
	for _, id := range []string{"j-beta", "j-operator"} {
		if code, out := adminIngestDelete(t, a, super, "image", id); code != http.StatusOK {
			t.Fatalf("the operator deleting %s = %d (%v)", id, code, out)
		}
	}
}

// A job of ANOTHER role is not this engine's to forget, and an id that never existed answers the
// same way. Both are 404 with one sentence: the caller cannot tell them apart and must not.
func TestIngestHistoryDeleteIsScopedToTheEngineInThePath(t *testing.T) {
	a, _, st := engineModelAdminAPI(t)
	super := engineIngestGrant{Ident: store.Identity{ID: "u0"}, Super: true}
	seedIngestJob(t, st, "j-llm", "llm", store.EngineIngestDone, "", "llm/x.gguf")
	if code, _ := adminIngestDelete(t, a, super, "image", "j-llm"); code != http.StatusNotFound {
		t.Errorf("deleting another role's job through this engine = %d, want 404", code)
	}
	if _, ok, _ := st.GetEngineIngestJob(t.Context(), "j-llm"); !ok {
		t.Error("the llm job was deleted through the image engine's path")
	}
	if code, _ := adminIngestDelete(t, a, super, "image", "j-nothing"); code != http.StatusNotFound {
		t.Errorf("deleting an id that never existed = %d, want 404", code)
	}
}

// 🔴 What the panel needs before it lets anybody press delete: whether the file this job took in
// is written down ANYWHERE else. While no catalogue row points at the key, the job row is the
// last written record of it — the CP cannot list the bucket at all (ADR 0072 review R3) — so the
// panel asks a second time before forgetting exactly those.
//
// The same field answers the opposite question when a key is registered again: a SHARED key is
// normal (decision 2 — `text_encoders/` is one file SD3.5 and FLUX.1 both read), so the panel
// names who has it instead of refusing.
func TestIngestHistorySaysWhichCatalogueRowStillUsesTheFile(t *testing.T) {
	a, e, st := engineModelAdminAPI(t)
	ctx := t.Context()
	if err := st.PutEngineModel(ctx, store.EngineModel{
		Role: "image", ID: "sd35-medium", Kind: "checkpoint",
		Files: []store.EngineModelFile{
			{S3Key: "image/checkpoints/sd3.5_medium.safetensors"},
			{Flag: "--clip_l", S3Key: "image/text_encoders/clip_l.safetensors"},
		},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	e.Catalog.Invalidate()
	// One job whose file a row points at, one whose file nothing does.
	seedIngestJob(t, st, "j-shared", "image", store.EngineIngestDone, "", "image/text_encoders/clip_l.safetensors")
	seedIngestJob(t, st, "j-orphan", "image", store.EngineIngestDone, "", "image/checkpoints/forgotten.safetensors")

	// Read through the body builder itself: the list route left with the job history tab (ADR
	// 0085 decision 6), and what still answers this is the body the dismiss hands back.
	r := httptest.NewRequest("DELETE", "/api/admin/engines/image/ingest/j-none", nil)
	r.SetPathValue("key", "image")
	body, err := a.IngestListBody(r, engineIngestGrant{Ident: store.Identity{ID: "u0"}, Super: true}, "image")
	if err != nil {
		t.Fatalf("jobs: %v", err)
	}
	rows, _ := body["jobs"].([]map[string]any)
	got := map[string]any{}
	for _, j := range rows {
		got[j["id"].(string)] = j["key_used_by"]
	}
	// 🔴 The row that keeps the file alive is NAMED, because "still used" with no name is an
	// answer nobody can act on — and it is named across roles, since the two rows that share a
	// text encoder need not be in the same role.
	if got["j-shared"] != "image/sd35-medium" {
		t.Errorf("the shared key's job says key_used_by=%v, want image/sd35-medium", got["j-shared"])
	}
	// And the orphan says NOTHING rather than "" or "nobody": absent is what makes the panel
	// ask twice, and it must not be produced by a row that simply forgot to look.
	if v, ok := got["j-orphan"]; ok && v != nil {
		t.Errorf("a key no row points at claimed a user: %v", v)
	}
}

// The ingest reads a GGUF's geometry at the source. The registered token goes along only for a
// gated repository, whose file is refused without it: any other source must not be shown it.
func TestIngestGeometryReadsTheSourceAndSendsTheTokenOnlyWhenGated(t *testing.T) {
	header := modelfiletest.Qwen35Header(t)
	var auth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Header.Get("Authorization"))
		if strings.HasPrefix(r.URL.Path, "/gated") && r.Header.Get("Authorization") != "Bearer hf_abc" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(header)
	}))
	defer srv.Close()
	tokens, _, _ := hfTokenFixture(t)
	if aerr := tokens.Set(t.Context(), "hf_abc", "admin1"); aerr != nil {
		t.Fatalf("set: %v", aerr.Message)
	}
	for _, tc := range []struct {
		name, kind, path string
		gated            bool
		tokens           *engineHfTokens
		layers           int
		auth             []string
	}{
		{"open repository", "gguf", "/open.gguf", false, tokens, 65, []string{""}},
		{"gated with a token", "GGUF", "/gated.gguf", true, tokens, 65, []string{"Bearer hf_abc"}},
		{"gated without one", "gguf", "/gated.gguf", true, nil, 0, []string{""}},
		{"not a GGUF", "checkpoint", "/open.gguf", false, tokens, 0, nil},
	} {
		auth = nil
		got := engineIngestGeometry(t.Context(), tc.kind, engineResolved{DownloadURL: srv.URL + tc.path, Gated: tc.gated}, tc.tokens)
		if got.Layers != tc.layers {
			t.Errorf("%s: layers = %d, want %d", tc.name, got.Layers, tc.layers)
		}
		if len(auth) == 0 && len(tc.auth) == 0 {
			continue
		}
		if len(auth) == 0 || auth[0] != append(tc.auth, "no request")[0] {
			t.Errorf("%s: Authorization = %q, want %q first", tc.name, auth, tc.auth)
		}
	}
}

func TestEngineIngestRefusalKeepsItsStatusCodeAndWords(t *testing.T) {
	got := engineIngestErr(&engineingest.APIError{Status: 409, Code: "taken", Message: "held"})
	if got == nil || got.status != 409 || got.code != "taken" || got.message != "held" {
		t.Errorf("refusal = %+v", got)
	}
	if engineIngestErr(nil) != nil {
		t.Error("no refusal became one")
	}
}
