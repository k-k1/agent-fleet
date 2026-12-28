package engineadmin_test

// The pieces a plan is made of: the id, the key and the lookup in the ledger (ADR 0085 decisions 1 and 4).

import (
	"context"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore/modelstoretest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// 🔴 A proposed id is made unique against the catalogue, because the row is written by an upsert
// on (role, id): a second Anima taken in under the same proposal would replace a working row's
// files, licence and enabled state minutes after a press, and nothing would connect the two.
func TestPlanProposesAnIdNothingElseHolds(t *testing.T) {
	t.Parallel()
	rows := []store.EngineModel{{ID: "anima-aesthetic-v1.1"}, {ID: "anima-aesthetic-v1.1-2"}}
	if got := engineadmin.PlanID("", "split_files/anima-aesthetic-v1.1.safetensors", rows); got != "anima-aesthetic-v1.1-3" {
		t.Errorf("proposed id = %q, want the first free suffix", got)
	}
	// An id the REQUEST named is never rewritten: the refusal for a taken one is the answer, and
	// silently renaming it would register a row under a name nobody asked for.
	if got := engineadmin.PlanID("anima-aesthetic-v1.1", "x.safetensors", rows); got != "anima-aesthetic-v1.1" {
		t.Errorf("an explicit id was rewritten to %q", got)
	}
	// 🔴 The quantisation is KEPT (ADR 0090), and used to be stripped on the rule "the
	// quantisation names the file, not the model". That was true while a deployment held one
	// size of a model, and stopped being true when ADR 0089 made taking in a second size one
	// press: measured on unsloth/Qwen3.8-27B-GGUF, all four sizes proposed one id, so the second
	// row became `<name>-2` — a numeric suffix where the distinguishing fact should be, in the id
	// a member picks by.
	a, b := engineadmin.IDFromFile("qwen-q4_k_m.gguf"), engineadmin.IDFromFile("qwen-q8_0.gguf")
	if a != "qwen-q4_k_m" || b != "qwen-q8_0" {
		t.Errorf("quantisations proposed %q and %q, want each to carry its own", a, b)
	}
	if got := engineadmin.IDFromFile("Qwen3.8-27B-UD-IQ2_S.gguf"); got != "qwen3.8-27b-ud-iq2_s" {
		t.Errorf("proposed %q for a real quantisation file", got)
	}
}

// The layout follows the ROLE. A deployment whose image engine is sdcpp has no file vocabulary at
// all and its one whole checkpoint still belongs under `image/checkpoints/`; the llm role is flat.
func TestIngestKeyFollowsTheRole(t *testing.T) {
	t.Parallel()
	cases := []struct {
		role         string
		images, lora bool
		flag, file   string
		want         string
	}{
		{"image", true, false, "--diffusion-model", "split_files/diffusion_models/a.safetensors",
			"image/diffusion_models/a.safetensors"},
		{"image", true, false, "--t5xxl", "t5xxl.safetensors", "image/text_encoders/t5xxl.safetensors"},
		{"image", true, false, "", "sd_xl.safetensors", "image/checkpoints/sd_xl.safetensors"},
		{"image", true, true, "", "anime-lora.safetensors", "image/loras/anime-lora.safetensors"},
		{"llm", false, false, "", "qwen-q4_k_m.gguf", "llm/qwen-q4_k_m.gguf"},
		{"llm", false, true, "", "adapter.gguf", "llm/loras/adapter.gguf"},
	}
	for _, c := range cases {
		if got := engineadmin.IngestKeyFor(c.role, c.images, c.flag, c.file, c.lora); got != c.want {
			t.Errorf("%s %s -> %q, want %q", c.role, c.file, got, c.want)
		}
	}
}

// engineadmin.LedgerLookup is the seam decision 2's ledger replaces, and both of its proofs are
// load-bearing: a record with no object is a key whose bytes were purged, an object with no
// matching identity is bytes nobody can vouch for.
func TestLedgerLookupNeedsBothProofs(t *testing.T) {
	t.Parallel()
	key, identity := "image/vae/x.safetensors", "hf:a/b@c/x.safetensors#sha256:dd"
	head := &modelstoretest.Metadata{States: map[string]string{}, Bytes: map[string]int64{}}
	held := engineadmin.PartsHeld{
		Known: map[string]*engineadmin.KnownArtifact{
			key: {S3Key: key, ArtifactIdentity: identity, Reusable: true, ModelIDs: map[string]struct{}{}},
		},
		Storage: modelstore.New("image", head),
	}
	ctx := context.Background()
	if _, _, ok := engineadmin.LedgerLookup(ctx, held, identity); ok {
		t.Error("a record with no object was read as bytes in the bucket")
	}
	head.States[key] = modelstore.Present
	if at, _, ok := engineadmin.LedgerLookup(ctx, held, identity); !ok || at != key {
		t.Errorf("lookup = %q %v, want the key", at, ok)
	}
	if _, _, ok := engineadmin.LedgerLookup(ctx, held, "hf:somebody/else@main/x#sha256:ff"); ok {
		t.Error("a different upstream file matched the same key")
	}
	// An upload that may still replace those bytes is not something to reuse.
	held.Known[key].InFlight = true
	if _, _, ok := engineadmin.LedgerLookup(ctx, held, identity); ok {
		t.Error("a key with an ingest in flight was offered for reuse")
	}
}
