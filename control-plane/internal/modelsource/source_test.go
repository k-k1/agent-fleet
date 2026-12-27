package modelsource

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEngineResolveHuggingFace(t *testing.T) {
	srv := hfStub(t)
	old := HFBase
	HFBase = srv.URL
	t.Cleanup(func() { HFBase = old })
	ctx := context.Background()

	got, aerr := resolveHF(ctx, HF{Repo: "Qwen/Qwen2.5-Coder-1.5B-Instruct-GGUF",
		File: "qwen2.5-coder-1.5b-instruct-q4_k_m.gguf"})
	if aerr != nil {
		t.Fatalf("resolve: %v", aerr.Message)
	}
	if got.SHA256 != "cc324af070c2ecbfd324a30884d2f951a7ff756aba85cb811a6ec436933bb046" || got.Bytes != 1117320768 {
		t.Errorf("sha256/bytes = %s / %d", got.SHA256, got.Bytes)
	}
	if got.Gated {
		t.Error("an ungated repository read as gated")
	}
	if got.CredentialFor != "hf" {
		t.Errorf("CredentialFor = %q", got.CredentialFor)
	}
	if got.ArtifactIdentity != HFArtifactIdentity("Qwen/Qwen2.5-Coder-1.5B-Instruct-GGUF",
		"qwen2.5-coder-1.5b-instruct-q4_k_m.gguf", "commit-a", got.SHA256) {
		t.Errorf("artifact identity = %q", got.ArtifactIdentity)
	}
	if CommercialUse(got) != "yes" {
		t.Errorf("apache-2.0 read as commercial_use=%q", CommercialUse(got))
	}
	mutable, aerr := resolveHF(ctx, HF{
		Repo: "black-forest-labs/FLUX-full", File: "alt/model.safetensors",
	})
	if aerr != nil {
		t.Fatalf("resolve without an API commit: %v", aerr.Message)
	}
	if mutable.ArtifactIdentity != "" {
		t.Errorf("mutable revision was promoted to immutable identity %q", mutable.ArtifactIdentity)
	}

	// ⚠️ The whole reason the CP can resolve without holding the operator's token: a gated
	// repository answers the metadata call anonymously and refuses only the DOWNLOAD.
	flux, aerr := resolveHF(ctx, HF{Repo: "black-forest-labs/FLUX.1-dev",
		File: "flux1-dev.safetensors"})
	if aerr != nil {
		t.Fatalf("gated resolve: %v", aerr.Message)
	}
	if !flux.Gated {
		t.Error("a gated repository did not read as gated — the ingest would start and 401 nine minutes in")
	}
	// `license: other` with the real terms in `license_name` (review R8). Keeping only the
	// first shows the two non-commercial models in the ADR's table as "other" and nothing else.
	if flux.License != "other" || flux.LicenseName != "flux-1-dev-non-commercial-license" {
		t.Errorf("licence = %q / %q", flux.License, flux.LicenseName)
	}
	if CommercialUse(flux) != "no" {
		t.Errorf("a non-commercial licence read as commercial_use=%q", CommercialUse(flux))
	}

	// A file with no LFS pointer is refused rather than taken in unverified: the download would
	// work and nothing could ever say the bytes are the bytes.
	if _, aerr := resolveHF(ctx, HF{Repo: "x/no-checksum", File: "plain.bin"}); aerr == nil {
		t.Error("a file with no sha256 was accepted")
	}
	if _, aerr := resolveHF(ctx, HF{Repo: "x/no-checksum", File: "absent.bin"}); aerr == nil {
		t.Error("a file the repository does not list was accepted")
	}
}

// Civitai publishes sizes in fractional KILOBYTES and its hashes in upper case, and the version
// carries files that are not the model (measured 2026-09-09, ADR 0072 open question 4).
func TestEngineResolveCivitai(t *testing.T) {
	civitaiStub(t, http.StatusOK)

	got, aerr := resolveCivitai(context.Background(), Civitai{VersionID: 128713})
	if aerr != nil {
		t.Fatalf("resolve: %v", aerr.Message)
	}
	if got.SHA256 != "879db523c30d3b9017143d56705015e15a2cb5628762c11d086fed9538abd7fd" {
		t.Errorf("sha256 not lower-cased: %s", got.SHA256)
	}
	if got.Bytes != 2132625894 {
		t.Errorf("bytes = %d, want the KB figure times 1024", got.Bytes)
	}
	if got.BaseModel != "SD 1.5" {
		t.Errorf("baseModel = %q", got.BaseModel)
	}
	if got.CredentialFor != "civitai" {
		t.Errorf("CredentialFor = %q", got.CredentialFor)
	}
	if got.ArtifactIdentity != CivitaiArtifactIdentity(128713, "dreamshaper_8.safetensors", got.SHA256) {
		t.Errorf("artifact identity = %q", got.ArtifactIdentity)
	}
	// 🔴 The positive control for the probe below: an asset anybody can download must not be
	// marked, or the panel refuses every Civitai ingest and the check is indistinguishable from
	// a check that never runs.
	if got.LoginRequired {
		t.Error("a downloadable asset was marked as needing an account")
	}
}

// The file list exists because a filename is something a person copies between two windows, and
// 🔴 one letter short (`flux1-dev.safetensor`, measured 2026-09-09) is refused correctly and
// looks exactly like a file that is not there.
//
// What it must NOT offer is as much of the point as what it offers: a README is not a model, and
// a .gguf with no LFS pointer would be refused by the resolve a moment later, so putting either
// in front of somebody is offering a dead end.
func TestEngineIngestListOffersOnlyWhatCanBeTakenIn(t *testing.T) {
	srv := hfStub(t)
	old := HFBase
	HFBase = srv.URL
	t.Cleanup(func() { HFBase = old })

	got, aerr := List(context.Background(),
		Source{HF: &HF{Repo: "Qwen/Qwen2.5-Coder-0.5B-Instruct-GGUF"}}, "gguf")
	if aerr != nil {
		t.Fatalf("list: %v", aerr.Message)
	}
	// Sorted by name, which is the order the quantisations read in.
	want := []string{
		"qwen2.5-coder-0.5b-instruct-q2_k.gguf",
		"qwen2.5-coder-0.5b-instruct-q4_k_m.gguf",
		"qwen2.5-coder-0.5b-instruct-q8_0.gguf",
	}
	if len(got) != len(want) {
		t.Fatalf("got %d candidates, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Name != w {
			t.Errorf("candidate %d = %q, want %q", i, got[i].Name, w)
		}
	}
	// The size rides along, because "which quantisation" is a question about size and the
	// answer is otherwise a second trip to the model card.
	if got[1].Bytes != 491400064 || got[1].SHA256 != "1d9614638d18024d0fbb36575a15f1302a3adf044df10345688ec4f6e1c4ff32" {
		t.Errorf("q4_k_m = %d bytes / %s", got[1].Bytes, got[1].SHA256)
	}

	// An image engine asks the same repository a different question, and gets nothing rather
	// than a list of GGUFs it could not load.
	if c, _ := List(context.Background(),
		Source{HF: &HF{Repo: "Qwen/Qwen2.5-Coder-0.5B-Instruct-GGUF"}}, "checkpoint"); len(c) != 0 {
		t.Errorf("a checkpoint engine was offered %d gguf files", len(c))
	}

	// A plain url addresses one file; there is nothing to list, and saying so beats an empty
	// list that reads as "this repository is empty".
	if _, aerr := List(context.Background(),
		Source{URL: "https://example.invalid/m.gguf"}, "gguf"); aerr == nil {
		t.Error("a plain url was listed as though it had files")
	}
}

// 🔴 Measured on the dev deployment (2026-09-09): the picker on FLUX.1-dev offered NINE files,
// five of them shards (`…-00001-of-00003.safetensors`). A shard is not a model — taking one in
// downloads ten gigabytes and writes a catalogue row nothing can load, which is precisely the
// dead end the list was built to remove.
//
// What survives is ordered, not just filtered: the single-file checkpoint is at the top level
// and the diffusers components are in subdirectories, so top level comes first. The components
// stay on the list because ADR 0072 decision 2 stages `text_encoders/` and `vae/` in their own
// right — they are simply never what somebody opening this picker came for.
func TestEngineIngestListDropsShardsAndPutsTheCheckpointFirst(t *testing.T) {
	srv := hfStub(t)
	old := HFBase
	HFBase = srv.URL
	t.Cleanup(func() { HFBase = old })

	got, aerr := List(context.Background(),
		Source{HF: &HF{Repo: "black-forest-labs/FLUX-full"}}, "checkpoint")
	if aerr != nil {
		t.Fatalf("list: %v", aerr.Message)
	}
	names := []string{}
	for _, c := range got {
		names = append(names, c.Name)
	}
	// 🔴 `alt/…` sorts before both top-level files by name, so this order is reachable ONLY by
	// the top-level-first rule — without it the checkpoint somebody came for is third.
	want := []string{
		"ae.safetensors",
		"flux1-dev.safetensors",
		"alt/model.safetensors",
		"text_encoder/model.safetensors",
		"vae/diffusion_pytorch_model.safetensors",
	}
	if len(names) != len(want) {
		t.Fatalf("offered %d files, want %d: %v", len(names), len(want), names)
	}
	for i, w := range want {
		if names[i] != w {
			t.Errorf("candidate %d = %q, want %q (full list %v)", i, names[i], w, names)
		}
	}
	for _, n := range names {
		if isShard(n) {
			t.Errorf("%q is one shard of a split file and cannot be taken in on its own", n)
		}
	}
}

// A plain URL is the escape hatch, and the sha256 is not optional on it: no API published one,
// so nothing else in the path can tell a truncated download from a complete one.
func TestEngineResolvePlainURLNeedsASha(t *testing.T) {
	ctx := context.Background()
	if _, aerr := Resolve(ctx, Source{URL: "https://example.com/m.gguf"}); aerr == nil {
		t.Error("a url with no sha256 was accepted")
	}
	if _, aerr := Resolve(ctx, Source{URL: "http://example.com/m.gguf",
		SHA256: strings.Repeat("a", 64)}); aerr == nil {
		t.Error("a plain-http url was accepted")
	}
	got, aerr := Resolve(ctx, Source{URL: "https://example.com/m.gguf",
		SHA256: strings.Repeat("A", 64)})
	if aerr != nil {
		t.Fatalf("resolve: %v", aerr.Message)
	}
	if got.SHA256 != strings.Repeat("a", 64) {
		t.Error("the sha256 was not lower-cased")
	}
	if _, aerr := Resolve(ctx, Source{}); aerr == nil {
		t.Error("a source naming nothing was accepted")
	}
}

// The licence classifier reads a NAME as well as words, and this is the pair that made that
// necessary (ADR 0098). Nothing in "qwen-research" says non-commercial, so before the needle the
// Qwen Research License read as `unknown` — the honest answer for terms nobody has read, and the
// wrong one for terms that say "FOR NON-COMMERCIAL PURPOSES ONLY" in §2a.
//
// ⚠️ The `unknown` cases below are the guard, not filler. `unknown` is a real answer here (ADR
// 0072 decision 10: the alternative is a list of every licence in the world, and a wrong "yes" is
// the expensive direction), so a needle that widened into "any licence with a name" would take
// these too.
func TestCommercialUseReadsNamedNonCommercialLicences(t *testing.T) {
	for _, tc := range []struct{ license, name, want string }{
		// Measured 2026-09-21 on Hugging Face: Qwen/Qwen-Image-2.1's cardData is exactly this
		// pair, and the LICENSE file in that repository is the Qwen RESEARCH LICENSE AGREEMENT.
		{"other", "qwen-research", "no"},
		{"other", "Qwen Research License Agreement", "no"},
		// The two directions that already worked, as the control.
		{"apache-2.0", "", "yes"},
		{"other", "flux-1-dev-non-commercial-license", "no"},
		// 🔴 Still `unknown`, and must stay so: a bare `other` is a licence nobody read, and a
		// research-flavoured word in some OTHER vendor's name is not this one's terms.
		{"other", "", "unknown"},
		{"other", "some-research-friendly-license", "unknown"},
		{"", "", "unknown"},
	} {
		got := CommercialUse(Resolved{License: tc.license, LicenseName: tc.name})
		if got != tc.want {
			t.Errorf("commercialUse(%q / %q) = %q, want %q", tc.license, tc.name, got, tc.want)
		}
	}
}

// A plain url must not reach the fetch task if it is not https, carries userinfo, or names an
// internal destination; and it never carries a credential marker.
func TestEngineResolvePlainURLRefusesUnsafeDestinations(t *testing.T) {
	ctx := context.Background()
	sha := strings.Repeat("a", 64)
	for _, u := range []string{
		"http://example.com/m.gguf",
		"https://huggingface.co@evil.example/m.gguf",
		"https://user:pw@example.com/m.gguf",
		"https://169.254.169.254/latest/meta-data/",
		"https://127.0.0.1/m.gguf",
		"https://[::1]/m.gguf",
		"https://0.0.0.0/m.gguf",
	} {
		if _, aerr := Resolve(ctx, Source{URL: u, SHA256: sha}); aerr == nil {
			t.Errorf("%q was accepted", u)
		}
	}
	got, aerr := Resolve(ctx, Source{URL: "https://huggingface.co.evil.example/m.gguf", SHA256: sha})
	if aerr != nil {
		t.Fatalf("a public https url was refused: %s", aerr.Message)
	}
	if got.CredentialFor != "" {
		t.Errorf("a plain url carries credential marker %q", got.CredentialFor)
	}
}

// hfLadderStub points the ingest at the local Hugging Face stub. 🔴 Its own helper because
// `hfStub` only STARTS the server — the caller redirects `HFBase`, and a test that
// forgets to reads the real huggingface.co (which is how this one first "failed": nine real
// quantisations where the stub publishes three).
func hfLadderStub(t *testing.T) {
	t.Helper()
	srv := hfStub(t)
	old := HFBase
	HFBase = srv.URL
	t.Cleanup(func() { HFBase = old })
}

// 🔴 Measured live on unsloth/Qwen3.8-27B-GGUF, 2026-09-18: thirty `.gguf` files, of which one is
// an importance matrix and two are vision projectors. A plain list of "every .gguf" buries the
// fourteen quantisations that are the point of the repository — and offering an imatrix as
// something to take in is a multi-gigabyte download that builds a row nothing can load.
func TestCandidateRoleTellsAQuantisationFromTheThingsBesideIt(t *testing.T) {
	for _, c := range []struct{ name, want string }{
		{"Qwen3.8-27B-UD-IQ2_XXS.gguf", CandidateModel},
		{"Qwen3.8-27B-UD-Q4_K_XL.gguf", CandidateModel},
		{"MTP/mtp-Qwen3.8-27B-Q4_0.gguf", CandidateModel},
		{"imatrix_unsloth.gguf", candidateImatrix},
		{"mmproj-F16.gguf", candidateProjector},
		{"mmproj-BF16.gguf", candidateProjector},
		// A path is not a signal on its own: the projector is one wherever it sits, and a
		// quantisation in a subdirectory is still a quantisation.
		{"some/dir/mmproj-F16.gguf", candidateProjector},
		{"BF16/Qwen3.8-27B-BF16.gguf", CandidateModel},
	} {
		if got := candidateRole(c.name); got != c.want {
			t.Errorf("role(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

// The listing is the ladder's data: every quantisation with its size, priced against the card by
// the panel. It must carry the role so the ladder can fold the three files that are not choices,
// and it must NOT drop them — this same route is the manual file picker.
func TestIngestListCarriesTheRoleAndStillListsEverything(t *testing.T) {
	hfLadderStub(t)

	files, aerr := List(t.Context(),
		Source{HF: &HF{Repo: "Qwen/Qwen2.5-Coder-0.5B-Instruct-GGUF"}}, "gguf")
	if aerr != nil {
		t.Fatalf("list: %v", aerr.Message)
	}
	if len(files) != 3 {
		t.Fatalf("files = %+v, want the three quantisations with a sha256", files)
	}
	for _, f := range files {
		if f.Role != CandidateModel {
			t.Errorf("%s: role = %q, want every quantisation to be a model", f.Name, f.Role)
		}
	}
}

// 🔴 Measured live 2026-09-18 against civitai.com: `/api/v1/model-versions/<id>` answers
// `model.name` ("MeinaMix"), the version's own `name` ("Meina V11") and ten `images[]` in the ONE
// document the resolve already decodes for the sha256 and the licence. So the name and the
// picture cost no upstream read of their own, and the fixture is shaped like that answer.
func TestResolveCivitaiCarriesTheNameAndTheExampleImage(t *testing.T) {
	civitaiStub(t, http.StatusOK)

	got, aerr := resolveCivitai(t.Context(), Civitai{VersionID: 128713})
	if aerr != nil {
		t.Fatalf("resolve: %v", aerr.Message)
	}
	if got.DisplayName != "DreamShaper" || got.VersionName != "v8" {
		t.Errorf("name = %q / %q, want the model's name and the version's own", got.DisplayName, got.VersionName)
	}
	// The card and the lightbox, in Civitai's own path vocabulary — the same rewrite the search
	// list makes, because the two draw the same picture and must not disagree about its size.
	if want := "https://image.civitai.com/xG1nkq/3e8b/anim=false,width=256/1.jpeg"; got.ThumbURL != want {
		t.Errorf("thumb_url = %q, want the card size %q", got.ThumbURL, want)
	}
	if want := "https://image.civitai.com/xG1nkq/3e8b/anim=false,width=1024/1.jpeg"; got.PreviewURL != want {
		t.Errorf("preview_url = %q, want the lightbox size %q", got.PreviewURL, want)
	}
}

// An example hosted anywhere but Civitai's own CDN is not drawn. The transform means nothing
// there, and a model page may point an example at any host at all.
func TestResolveCivitaiRefusesAnExampleFromAnotherOrigin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"baseModel":"SD 1.5","name":"v1","model":{"name":"Elsewhere"},
		  "images":[{"url":"https://metadata.example.invalid/private.jpeg"}],
		  "files":[{"name":"m.safetensors","sizeKB":1,"type":"Model","downloadUrl":"x",
		   "hashes":{"SHA256":"879db523c30d3b9017143d56705015e15a2cb5628762c11d086fed9538abd7fd"}}]}`))
	}))
	defer srv.Close()
	old := CivitaiBase
	CivitaiBase = srv.URL
	defer func() { CivitaiBase = old }()

	got, aerr := resolveCivitai(t.Context(), Civitai{VersionID: 1})
	if aerr != nil {
		t.Fatalf("resolve: %v", aerr.Message)
	}
	if got.PreviewURL != "" || got.ThumbURL != "" {
		t.Errorf("a non-Civitai example was exposed: %q / %q", got.PreviewURL, got.ThumbURL)
	}
	if got.DisplayName != "Elsewhere" {
		t.Errorf("display_name = %q — the name is a separate fact from the picture", got.DisplayName)
	}
}
