package engineadmin_test

// What a resolved source tells the panel before anything is downloaded (ADR 0072 P4, ADR 0088).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelfile"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource/modelsourcetest"
)

func hfStub(t *testing.T) *httptest.Server { return modelsourcetest.HuggingFace(t) }

func civitaiStub(t *testing.T, download int) *httptest.Server {
	return modelsourcetest.Civitai(t, &modelsource.CivitaiBase, download)
}

func resolveHFFile(ctx context.Context, hf modelsource.HF) (modelsource.Resolved, *modelsource.APIError) {
	return modelsource.Resolve(ctx, modelsource.Source{HF: &hf})
}

func resolveCivitaiVersion(ctx context.Context, c modelsource.Civitai) (modelsource.Resolved, *modelsource.APIError) {
	return modelsource.Resolve(ctx, modelsource.Source{Civitai: &c})
}

// What the resolve found out reaches the panel: the identity a reuse is compared on, and that a
// source with no wall can be taken in.
func TestEngineResolvedRowCarriesWhatTheResolveAnswered(t *testing.T) {
	old := modelsource.HFBase
	modelsource.HFBase = hfStub(t).URL
	t.Cleanup(func() { modelsource.HFBase = old })

	got, aerr := resolveHFFile(t.Context(), modelsource.HF{Repo: "Qwen/Qwen2.5-Coder-1.5B-Instruct-GGUF",
		File: "qwen2.5-coder-1.5b-instruct-q4_k_m.gguf"})
	if aerr != nil {
		t.Fatalf("resolve: %v", aerr.Message)
	}
	if row := engineadmin.ResolvedRow(got, engineadmin.DeploymentTokens{}, "", modelfile.Geometry{}); got.ArtifactIdentity == "" ||
		row["artifact_identity"] != got.ArtifactIdentity {
		t.Errorf("resolve wire artifact_identity = %v, want %q", row["artifact_identity"], got.ArtifactIdentity)
	}

	civitaiStub(t, http.StatusOK)
	got, aerr = resolveCivitaiVersion(t.Context(), modelsource.Civitai{VersionID: 128713})
	if aerr != nil {
		t.Fatalf("resolve: %v", aerr.Message)
	}
	if row := engineadmin.ResolvedRow(got, engineadmin.DeploymentTokens{}, "", modelfile.Geometry{}); row["can_ingest"] != true {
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

	got, aerr := resolveHFFile(context.Background(), modelsource.HF{
		Repo: "Qwen/Qwen2.5-Coder-0.5B-Instruct-GGUF", File: "qwen2.5-coder-0.5b-instruct-q4_k_m.gguf"})
	if aerr != nil {
		t.Fatalf("resolve: %v", aerr.Message)
	}
	if got.ContextLength != 32768 {
		t.Errorf("context_length = %d, want 32768", got.ContextLength)
	}
	if row := engineadmin.ResolvedRow(got, engineadmin.DeploymentTokens{}, "", modelfile.Geometry{}); row["context_length"] != 32768 {
		t.Errorf("the panel is not told the context length: %v", row["context_length"])
	}

	// A repository with no GGUF has no such field, and an absent one must not surface as 0 —
	// the panel would offer a window of zero tokens as though it had been measured.
	flux, aerr := resolveHFFile(context.Background(), modelsource.HF{
		Repo: "black-forest-labs/FLUX.1-dev", File: "flux1-dev.safetensors"})
	if aerr != nil {
		t.Fatalf("gated resolve: %v", aerr.Message)
	}
	if _, ok := engineadmin.ResolvedRow(flux, engineadmin.DeploymentTokens{}, "", modelfile.Geometry{})["context_length"]; ok {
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
	row := engineadmin.ResolvedRow(modelsource.Resolved{}, engineadmin.DeploymentTokens{}, "", modelfile.Geometry{Layers: 48, HeadsKV: 4, KeyLen: 128, ValLen: 128})
	if row["kv_mib_per_1k_tokens"] != 96 {
		t.Errorf("kv_mib_per_1k_tokens = %v, want 96", row["kv_mib_per_1k_tokens"])
	}
	// 🔴 ABSENT, not zero. The header read is best-effort and silent by design, and a 0 on the
	// wire is a model whose window is free — which is the lie this whole field exists to stop.
	// A partial geometry is the same case: three numbers out of four answer nothing.
	for _, g := range []modelfile.Geometry{{}, {Layers: 48, HeadsKV: 4, KeyLen: 128}} {
		if v, ok := engineadmin.ResolvedRow(modelsource.Resolved{}, engineadmin.DeploymentTokens{}, "", g)["kv_mib_per_1k_tokens"]; ok {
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
		got, aerr := resolveCivitaiVersion(context.Background(), modelsource.Civitai{VersionID: 128713})
		if aerr != nil {
			// Not an error: everything the panel shows about the asset is still true, and the
			// licence has to be on screen before the refusal makes sense.
			t.Fatalf("resolve of a %d asset: %v", status, aerr.Message)
		}
		if !got.LoginRequired {
			t.Errorf("a %d download resolved as freely fetchable", status)
		}
		row := engineadmin.ResolvedRow(got, engineadmin.DeploymentTokens{HF: true}, "", modelfile.Geometry{})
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
		withCivitai := engineadmin.ResolvedRow(got, engineadmin.DeploymentTokens{Civitai: true}, "", modelfile.Geometry{})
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
	got, aerr := resolveCivitaiVersion(context.Background(), modelsource.Civitai{VersionID: 128713})
	if aerr != nil || got.LoginRequired {
		t.Errorf("a 405 was read as a login wall (%v)", aerr)
	}
}

// The gate that costs nothing and saves a Fargate task: a gated repository on a deployment
// with no HF token is refused at the API, before anything is started.
func TestEngineResolvedRowRefusesGatedWithoutAToken(t *testing.T) {
	res := modelsource.Resolved{Gated: true, LicenseName: "flux-1-dev-non-commercial-license"}
	row := engineadmin.ResolvedRow(res, engineadmin.DeploymentTokens{}, "", modelfile.Geometry{})
	if row["can_ingest"] != false {
		t.Error("a gated model read as ingestible with no token")
	}
	if row["commercial_use"] != "no" {
		t.Errorf("commercial_use = %v", row["commercial_use"])
	}
	if engineadmin.ResolvedRow(res, engineadmin.DeploymentTokens{HF: true}, "", modelfile.Geometry{})["can_ingest"] != true {
		t.Error("a gated model with a token configured was still refused")
	}
	// An ungated model needs no token at all.
	if engineadmin.ResolvedRow(modelsource.Resolved{}, engineadmin.DeploymentTokens{}, "", modelfile.Geometry{})["can_ingest"] != true {
		t.Error("an ungated model was refused")
	}
	b, _ := json.Marshal(row)
	if strings.Contains(string(b), "token\":\"") {
		t.Error("a token value reached the wire")
	}
}

// The inverse of what the ingest wrote, and of nothing else. A `url:` source and a row with none
// both answer false, for different reasons the refusal has to keep apart.
func TestEngineSourceForReadOnlyAnswersForAPageThatExists(t *testing.T) {
	for _, c := range []struct {
		source string
		want   modelsource.Source
		ok     bool
	}{
		{"civitai:5038", modelsource.Source{Civitai: &modelsource.Civitai{VersionID: 5038}}, true},
		{"hf:unsloth/Qwen3-GGUF/q4.gguf", modelsource.Source{HF: &modelsource.HF{Repo: "unsloth/Qwen3-GGUF", File: "q4.gguf"}}, true},
		{"url:https://example.invalid/x.safetensors", modelsource.Source{}, false},
		{"", modelsource.Source{}, false},
		{"civitai:not-a-number", modelsource.Source{}, false},
		{"hf:owner-only", modelsource.Source{}, false},
	} {
		got, ok := engineadmin.SourceForRead(c.source)
		if ok != c.ok {
			t.Errorf("%q: ok = %v, want %v", c.source, ok, c.ok)
			continue
		}
		if !ok {
			continue
		}
		if (got.Civitai == nil) != (c.want.Civitai == nil) || (got.HF == nil) != (c.want.HF == nil) {
			t.Errorf("%q: shape = %+v, want %+v", c.source, got, c.want)
			continue
		}
		if got.Civitai != nil && *got.Civitai != *c.want.Civitai {
			t.Errorf("%q: civitai = %+v, want %+v", c.source, *got.Civitai, *c.want.Civitai)
		}
		if got.HF != nil && *got.HF != *c.want.HF {
			t.Errorf("%q: hf = %+v, want %+v", c.source, *got.HF, *c.want.HF)
		}
	}
}
