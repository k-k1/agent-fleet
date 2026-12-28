package engineadmin_test

// The bucket read as the ledger (ADR 0085 decisions 2, 3 and 7).
//
// The fault these cover is not a crash: it is 24 GB the panel could not show, in a deployment
// whose rows had been forgotten — and an operator with no road back to bytes they are paying for.

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginecatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// 🔴 The golden. These are the two shapes af-sandbox's bytes were in on 2026-09-15 (ADR 0085
// Context): a split family's weights under `image/checkpoints/` because the role selector's
// default is "the whole checkpoint", and everything under `split_files/…` because the key kept
// the path inside the upstream repository. Both are files no ComfyUI loader can list, and the
// difference between them and the three correct keys below is the whole of `placement`.
//
// ⚠️ The list is RECONSTRUCTED from the ADR's Context and the part table rather than re-read: the
// operator chose to clear those bytes in P0 (about 24 GB, MODE=delete), so the deployment cannot
// be asked again. What it pins is the classification, which is what the screen acts on.
func TestLedgerPinsTheSandboxPlacementClassification(t *testing.T) {
	want := map[string]struct{ dir, placement string }{
		// The eight the operator could not see, and could not repair without a row.
		"image/checkpoints/split_files/diffusion_models/anima_v1.safetensors":       {"checkpoints", engineadmin.ObjectPlacementMisplaced},
		"image/checkpoints/split_files/diffusion_models/krea2_raw.safetensors":      {"checkpoints", engineadmin.ObjectPlacementMisplaced},
		"image/checkpoints/split_files/text_encoders/qwen_3_06b_base.safetensors":   {"checkpoints", engineadmin.ObjectPlacementMisplaced},
		"image/checkpoints/split_files/vae/qwen_image_vae.safetensors":              {"checkpoints", engineadmin.ObjectPlacementMisplaced},
		"image/diffusion_models/split_files/diffusion_models/anima_v1.safetensors":  {"diffusion_models", engineadmin.ObjectPlacementMisplaced},
		"image/text_encoders/split_files/text_encoders/qwen_3_06b_base.safetensors": {"text_encoders", engineadmin.ObjectPlacementMisplaced},
		"image/text_encoders/text_encoders/qwen3vl_4b_fp8_scaled.safetensors":       {"text_encoders", engineadmin.ObjectPlacementMisplaced},
		"image/vae/split_files/vae/qwen_image_vae.safetensors":                      {"vae", engineadmin.ObjectPlacementMisplaced},
		// And the three that were right all along — the parts were at BOTH keys.
		"image/diffusion_models/anima_v1.safetensors":     {"diffusion_models", engineadmin.ObjectPlacementOK},
		"image/text_encoders/qwen_3_06b_base.safetensors": {"text_encoders", engineadmin.ObjectPlacementOK},
		"image/vae/qwen_image_vae.safetensors":            {"vae", engineadmin.ObjectPlacementOK},
		// Listed rather than hidden (ADR 0085 decision 2): not a model file, so the table has no
		// opinion about where it belongs — but it is still bytes in the bucket.
		"image/checkpoints/anima_v1.json": {engineadmin.ObjectRoleDirOther, engineadmin.ObjectPlacementOK},
		// The llm role's shards, whose first segment is a model name rather than a loader
		// directory (ADR 0085 open question 3). Under `image/` here only to prove the rule is the
		// path's and not the role's.
		"image/qwen3-30b/model-00001-of-00002.gguf": {engineadmin.ObjectRoleDirOther, engineadmin.ObjectPlacementOK},
	}
	for key, w := range want {
		dir := engineadmin.ObjectRoleDir("image", key)
		if dir != w.dir {
			t.Errorf("%s: role_dir = %q, want %q", key, dir, w.dir)
		}
		if got := engineadmin.ObjectPlacement("image", key, dir); got != w.placement {
			t.Errorf("%s: placement = %q, want %q", key, got, w.placement)
		}
	}
}

// The classification is enginecatalog.ComfyKeyFor read backwards, so the key that function COMPOSES must
// classify as ok — otherwise the ledger would mark every freshly taken-in file as misplaced and
// the repair button would move files that are already right.
func TestLedgerAgreesWithTheKeyTheIngestComposes(t *testing.T) {
	for _, flag := range enginecatalog.ComfyFileFlags {
		for _, lora := range []bool{false, true} {
			key := enginecatalog.ComfyKeyFor("image", flag, "split_files/x/model.safetensors", lora)
			dir := engineadmin.ObjectRoleDir("image", key)
			if dir == engineadmin.ObjectRoleDirOther {
				t.Errorf("%s (flag %q, lora %v) classified as %q", key, flag, lora, dir)
				continue
			}
			if got := engineadmin.ObjectPlacement("image", key, dir); got != engineadmin.ObjectPlacementOK {
				t.Errorf("%s (flag %q, lora %v) = %q, want ok", key, flag, lora, got)
			}
		}
	}
}

// The join: the bucket says what exists, the database says who reads it, and a row pointing at
// nothing is a ledger fact rather than a silence.
func TestLedgerJoinsTheBucketWithTheCatalogueAndTheJobs(t *testing.T) {
	now := time.Date(2026, 9, 15, 4, 0, 0, 0, time.UTC)
	l := engineadmin.LedgerJoin("image",
		[]modelstore.Object{
			{Key: "image/vae/qwen_image_vae.safetensors", Bytes: 253_800_000, LastModified: now},
			{Key: "image/checkpoints/orphan.safetensors", Bytes: 42},
		},
		[]store.EngineModel{{
			Role: "image", ID: "anima-v1", LicenseName: "apache-2.0", LicenseAcceptedTenant: "t1",
			Files: []store.EngineModelFile{
				{Flag: "--vae", S3Key: "image/vae/qwen_image_vae.safetensors", Source: "hf:circlestone-labs/Anima"},
				{Flag: "--diffusion-model", S3Key: "image/diffusion_models/gone.safetensors"},
				// Another engine's prefix: its own ledger's business, not this one's.
				{Flag: "", S3Key: "llm/elsewhere.gguf"},
			},
		}},
		[]store.EngineIngestJob{{
			ID: "j1", S3Key: "image/text_encoders/qwen_3_06b_base.safetensors",
			State: store.EngineIngestFailed, Message: "sha256 mismatch", CreatedAt: "2026-09-15T03:42:00Z",
			TenantID: "t2",
		}})

	vae := l.At("image/vae/qwen_image_vae.safetensors")
	if vae == nil || vae.State != modelstore.Present || len(vae.DeclaredBy) != 1 ||
		vae.DeclaredBy[0].ModelID != "anima-v1" || vae.DeclaredBy[0].Flag != "--vae" {
		t.Fatalf("the declared VAE = %+v", vae)
	}
	if vae.License != "apache-2.0" || vae.LastModified != "2026-09-15T04:00:00Z" {
		t.Errorf("the declared VAE lost its licence or its date: %+v", vae)
	}
	// 🔴 The line the old storage route could not draw at all: bytes nobody reads.
	if orphan := l.At("image/checkpoints/orphan.safetensors"); orphan == nil ||
		len(orphan.DeclaredBy) != 0 || orphan.State != modelstore.Present {
		t.Errorf("the orphan = %+v, want present and declared by nobody", l.At("image/checkpoints/orphan.safetensors"))
	}
	// And its opposite: a row pointing at a key the bucket does not hold.
	if gone := l.At("image/diffusion_models/gone.safetensors"); gone == nil || gone.State != modelstore.Missing {
		t.Errorf("the purged key = %+v, want missing", l.At("image/diffusion_models/gone.safetensors"))
	}
	if l.At("llm/elsewhere.gguf") != nil {
		t.Error("the ledger claimed a key outside its own engine's prefix")
	}
	// A failed job is its destination object's state, with the one act it earns (decision 6).
	failed := l.At("image/text_encoders/qwen_3_06b_base.safetensors")
	if failed == nil || failed.State != engineadmin.ObjectFailed || failed.Job == nil || failed.Job.ID != "j1" {
		t.Fatalf("the failed job's key = %+v", failed)
	}
	if failed.Job.Message != "sha256 mismatch" {
		t.Errorf("the failure lost the task's own words: %+v", failed.Job)
	}
	// Visibility follows the job list's rule: each tenant sees what it put there.
	// t1's row declares two of them — including the key whose bytes are gone, which is the one a
	// tenant most needs to see. The orphan and the other tenant's failed job are not its business.
	for _, tc := range []struct {
		tenant string
		want   []string
	}{
		{"t1", []string{"image/diffusion_models/gone.safetensors", "image/vae/qwen_image_vae.safetensors"}},
		{"t2", []string{"image/text_encoders/qwen_3_06b_base.safetensors"}},
		{"t3", nil},
	} {
		got := engineadmin.LedgerVisible(l, engineadmin.IngestGrant{TenantID: tc.tenant})
		var keys []string
		for _, row := range got {
			keys = append(keys, row.Key)
		}
		if strings.Join(keys, " ") != strings.Join(tc.want, " ") {
			t.Errorf("%s sees %v, want %v", tc.tenant, keys, tc.want)
		}
	}
	if got := engineadmin.LedgerVisible(l, engineadmin.IngestGrant{Super: true}); len(got) != 4 {
		t.Errorf("the operator sees %d rows, want every one of them", len(got))
	}
}

// 🔴 Found while adding the button that completes a row, and older than it: 揃える composed its destination with
// ComfyUI's layout whatever the role, so an llm row whose weights are exactly where the preset
// points was planned a move to `llm/checkpoints/…` — a directory llama-server never looks in. The
// press an operator reaches for to REPAIR a row would have taken a working one out of service.
func TestCompletePlansNoMoveForAFlatChatRow(t *testing.T) {
	m := store.EngineModel{Role: "llm", ID: "qwen2", Kind: "gguf",
		Files: []store.EngineModelFile{{S3Key: "llm/qwen2.5-coder-1.5b-instruct-q4_k_m.gguf"}}}
	if fix, ok := engineadmin.CompleteMainFix("llm", false, "", m); ok {
		t.Fatalf("揃える would move the row's weights to %q", fix.To)
	}
	steps, aerr := engineadmin.CompletePlan(t.Context(), "llm", "llamacpp", false, m, ledgerOf(), engineadmin.CompleteBody{})
	if aerr != nil {
		t.Fatalf("plan = %+v", aerr)
	}
	if len(steps) != 0 {
		t.Fatalf("plan = %+v, want nothing to do", steps)
	}
	// A shard staged under a directory of its own IS a repair, and the destination is the role's
	// own flat layout rather than a loader directory that does not exist for this role.
	deep := store.EngineModel{Role: "llm", ID: "qwen2", Kind: "gguf",
		Files: []store.EngineModelFile{{S3Key: "llm/qwen3-30b/qwen3.gguf"}}}
	fix, ok := engineadmin.CompleteMainFix("llm", false, "", deep)
	if !ok || fix.To != "llm/qwen3.gguf" {
		t.Fatalf("fix = %+v (%v), want a move to the role's own root", fix, ok)
	}
}

// The id proposed from a key is the model's name, not the file's: two quantisations of one model
// propose one id, and the catalogue's own collision is what refuses the second.
func TestObjectIDFromKeyDropsTheQuantisationTag(t *testing.T) {
	for key, want := range map[string]string{
		"image/checkpoints/split_files/diffusion_models/anima_v1.safetensors": "anima_v1",
		"image/text_encoders/qwen3vl_4b_fp8_scaled.safetensors":               "qwen3vl_4b_fp8_scaled",
		"llm/qwen2.5-coder-0.5b-instruct-q4_k_m.gguf":                         "qwen2.5-coder-0.5b-instruct",
		"image/checkpoints/Model-BF16.safetensors":                            "model",
	} {
		if got := engineadmin.ObjectIDFromKey(key); got != want {
			t.Errorf("engineadmin.ObjectIDFromKey(%q) = %q, want %q", key, got, want)
		}
	}
	// A proposal that collides is suffixed; an id the operator SUPPLIED is refused instead, because
	// answering "anima" with a row called "anima-2" is how the wrong model gets enabled.
	rows := []store.EngineModel{{ID: "anima_v1"}}
	got, aerr := engineadmin.ObjectProposedID("", "image/checkpoints/anima_v1.safetensors", rows)
	if aerr != nil || got != "anima_v1-2" {
		t.Errorf("proposal = %q %v, want the suffixed id", got, aerr)
	}
	if _, aerr := engineadmin.ObjectProposedID("anima_v1", "", rows); aerr == nil || aerr.Status != http.StatusConflict {
		t.Errorf("a supplied id that collides = %v, want 409", aerr)
	}
}

// 🔴 Measured on af-sandbox (2026-09-15, build 0a89569e): 消す ran MODE=delete, the object really
// went — and the key came back in the ledger as `バイト列がありません` with no button on it,
// because a `done` job still named it. To the operator that reads as "消す did not work".
//
// No bytes and nobody pointing at them is not a ledger entry: a finished job is provenance ON an
// object (decision 6), not a record OF one. `missing` is kept for the case it was written for —
// a ROW pointing at nothing — because that is a fault with a button.
func TestLedgerDropsAKeyWithNeitherBytesNorADeclaration(t *testing.T) {
	l := engineadmin.LedgerJoin("image", nil,
		[]store.EngineModel{{Role: "image", ID: "krea2", Files: []store.EngineModelFile{
			{Flag: "--vae", S3Key: "image/vae/declared-but-purged.safetensors"},
		}}},
		[]store.EngineIngestJob{
			// The memory of a delete that worked: the job finished months ago, the object is gone.
			{ID: "j-done", S3Key: "image/checkpoints/deleted.safetensors", State: store.EngineIngestDone},
			// A failed attempt that never wrote anything is still a line: it has a dismiss button.
			{ID: "j-failed", S3Key: "image/checkpoints/never-landed.safetensors",
				State: store.EngineIngestFailed, Message: "sha256 mismatch"},
		})
	var keys []string
	for _, row := range l.Objects {
		keys = append(keys, row.Key)
	}
	want := []string{"image/checkpoints/never-landed.safetensors", "image/vae/declared-but-purged.safetensors"}
	if strings.Join(keys, " ") != strings.Join(want, " ") {
		t.Fatalf("ledger = %v, want %v", keys, want)
	}
	if l.At("image/vae/declared-but-purged.safetensors").State != modelstore.Missing {
		t.Error("a row pointing at nothing lost its missing mark, which is the fault it reports")
	}
}

// An object being deleted is not one to declare or move onto: the bytes are on their way out.
func TestLedgerWillNotOfferAnObjectThatIsBeingDeleted(t *testing.T) {
	l := engineadmin.LedgerJoin("image", []modelstore.Object{
		{Key: "image/vae/qwen_image_vae.safetensors", Bytes: 10},
	}, nil, nil)
	l.ApplyDeleting(map[string]time.Time{"image/vae/qwen_image_vae.safetensors": time.Now()})
	if l.Present("image/vae/qwen_image_vae.safetensors") != nil {
		t.Error("a key with a deletion in flight was offered as usable")
	}
	if len(l.InDir("vae")) != 0 {
		t.Error("a key with a deletion in flight was offered as a candidate")
	}
}
