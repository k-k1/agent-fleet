package engineadmin_test

// The row as the subject (ADR 0085 decision 3): family × ledger state → what one press does.
//
// These are the planner's table, and they are written as a table because that is what the fault
// was. Every wall the af-sandbox operator hit was one cell of it answered by a different code
// path — 揃える said `none` beside a badge reading `不足: --diffusion-model`, and the row was
// holding 4.2 GB of exactly that.

import (
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelfile"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// ledgerOf builds a ledger from a bucket listing alone, which is every case below except the ones
// that are about a declaration.
func ledgerOf(keys ...string) *engineadmin.Ledger {
	objects := make([]modelstore.Object, 0, len(keys))
	for _, key := range keys {
		objects = append(objects, modelstore.Object{Key: key, Bytes: 1_000})
	}
	return engineadmin.LedgerJoin("image", objects, nil, nil)
}

func planActions(t *testing.T, m store.EngineModel, l *engineadmin.Ledger, b engineadmin.CompleteBody) map[string]engineadmin.CompleteFile {
	t.Helper()
	steps, aerr := engineadmin.CompletePlan(t.Context(), "image", "comfy", true, m, l, b)
	if aerr != nil {
		t.Fatalf("plan refused: %v", aerr.Message)
	}
	out := map[string]engineadmin.CompleteFile{}
	for _, s := range steps {
		out[s.Wire.Flag] = s.Wire
	}
	return out
}

// anima: both parts are attached already and the row's OWN weights are under
// `image/checkpoints/` — the exact state every Anima row on af-sandbox was in. One move, no
// download, and nothing said about the parts.
func TestCompletePlansOnlyTheMoveWhenThePartsAreAlreadyAttached(t *testing.T) {
	misplaced := "image/checkpoints/split_files/diffusion_models/anima_v1.safetensors"
	m := store.EngineModel{Role: "image", ID: "anima_v1", Kind: "checkpoint", BaseModel: "anima",
		Files: []store.EngineModelFile{
			{S3Key: misplaced, Bytes: 4_180_000_000, ArtifactIdentity: "hf:circlestone-labs/Anima@main/x#sha256:ab"},
			{Flag: "--clip_l", S3Key: "image/text_encoders/qwen_3_06b_base.safetensors"},
			{Flag: "--vae", S3Key: "image/vae/qwen_image_vae.safetensors"},
		}}
	l := ledgerOf(misplaced, "image/text_encoders/qwen_3_06b_base.safetensors",
		"image/vae/qwen_image_vae.safetensors")
	steps, aerr := engineadmin.CompletePlan(t.Context(), "image", "comfy", true, m, l, engineadmin.CompleteBody{})
	if aerr != nil {
		t.Fatalf("plan refused: %v", aerr.Message)
	}
	if len(steps) != 1 {
		t.Fatalf("plan = %+v, want the move alone", steps)
	}
	s := steps[0]
	if s.Wire.Action != engineadmin.CompleteActMove || s.Wire.Flag != "--diffusion-model" ||
		s.From != misplaced || s.To != "image/diffusion_models/anima_v1.safetensors" {
		t.Fatalf("the step = %+v (%s -> %s)", s.Wire, s.From, s.To)
	}
	// 🔴 The identity travels with the bytes. A move reaches no upstream, so an identity that
	// could not be re-derived — a gated repository, a Civitai version taken down — must not be
	// dropped from a file that still has one.
	if s.File.ArtifactIdentity != "hf:circlestone-labs/Anima@main/x#sha256:ab" {
		t.Errorf("the move lost the artifact identity: %+v", s.File)
	}
	if answer := engineadmin.CompleteAnswerOf(steps); answer.Action != engineadmin.CompleteMoving ||
		answer.BytesToDownload != 0 {
		t.Errorf("answer = %+v, want a move that costs nothing", answer)
	}
}

// krea2 reads the SAME Qwen-Image VAE as anima, and a deployment running either already has it.
// One write, zero bytes — the cheap outcome, and the common one.
func TestCompleteDeclaresAPartTheLedgerAlreadyHoldsAtTheRightKey(t *testing.T) {
	m := store.EngineModel{Role: "image", ID: "krea2", Kind: "checkpoint", BaseModel: "krea2",
		Files: []store.EngineModelFile{
			{Flag: "--diffusion-model", S3Key: "image/diffusion_models/krea2_raw.safetensors"},
			{Flag: "--clip_l", S3Key: "image/text_encoders/qwen3vl_4b_fp8_scaled.safetensors"},
		}}
	l := ledgerOf("image/diffusion_models/krea2_raw.safetensors",
		"image/text_encoders/qwen3vl_4b_fp8_scaled.safetensors",
		"image/vae/qwen_image_vae.safetensors")
	// No HTTP stub is installed, so a plan that reached the network for this part would fail —
	// which is the assertion: this answer comes from the ledger alone.
	files := planActions(t, m, l, engineadmin.CompleteBody{})
	vae := files["--vae"]
	if vae.Action != engineadmin.CompleteActDeclare || vae.Key != "image/vae/qwen_image_vae.safetensors" {
		t.Fatalf("the VAE = %+v, want it declared from what is already here", vae)
	}
	if len(files) != 1 {
		t.Errorf("plan = %+v, want the VAE alone", files)
	}
}

// A part at the wrong key is MOVED, not fetched again: the bytes are this deployment's and
// already paid for. (af-sandbox held the parts at both the wrong and the right keys.)
func TestCompleteMovesAPartTheLedgerHoldsUnderTheWrongKey(t *testing.T) {
	m := store.EngineModel{Role: "image", ID: "krea2", Kind: "checkpoint", BaseModel: "krea2",
		Files: []store.EngineModelFile{
			{Flag: "--diffusion-model", S3Key: "image/diffusion_models/krea2_raw.safetensors"},
			{Flag: "--clip_l", S3Key: "image/text_encoders/qwen3vl_4b_fp8_scaled.safetensors"},
		}}
	l := ledgerOf("image/diffusion_models/krea2_raw.safetensors",
		"image/text_encoders/qwen3vl_4b_fp8_scaled.safetensors",
		"image/vae/split_files/vae/qwen_image_vae.safetensors")
	files := planActions(t, m, l, engineadmin.CompleteBody{})
	if got := files["--vae"]; got.Action != engineadmin.CompleteActMove ||
		got.Key != "image/vae/qwen_image_vae.safetensors" {
		t.Fatalf("the VAE = %+v, want the bytes moved into place rather than downloaded again", got)
	}
}

// A family nobody measured parts for says so, naming the role a person still has to supply. It
// does NOT invent a path: an entry written from memory is a 404 minutes after a press.
func TestCompleteAnswersUnknownForAFamilyWithNoPartTable(t *testing.T) {
	m := store.EngineModel{Role: "image", ID: "klein", Kind: "checkpoint", BaseModel: "flux2-klein",
		Files: []store.EngineModelFile{{Flag: "--diffusion-model", S3Key: "image/diffusion_models/klein.safetensors"}}}
	files := planActions(t, m, ledgerOf("image/diffusion_models/klein.safetensors"), engineadmin.CompleteBody{})
	for _, flag := range []string{"--clip_l", "--vae"} {
		if got := files[flag]; got.Action != engineadmin.CompleteActUnknown {
			t.Errorf("%s = %+v, want unknown", flag, got)
		}
	}
	steps, _ := engineadmin.CompletePlan(t.Context(), "image", "comfy", true, m, ledgerOf(), engineadmin.CompleteBody{})
	if answer := engineadmin.CompleteAnswerOf(steps); answer.Action != engineadmin.CompleteUnknown {
		t.Errorf("answer = %+v, want unknown", answer)
	}
}

// 🔴 Several candidates is the one case the CP must NOT decide. It answers `choose` and does
// nothing at all — a press that picked one of two VAEs on the operator's behalf is the "the
// default choice was the only one that cannot work" fault this ADR is written around.
func TestCompleteAsksWhenARoleHasSeveralCandidates(t *testing.T) {
	m := store.EngineModel{Role: "image", ID: "klein", Kind: "checkpoint", BaseModel: "flux2-klein",
		Files: []store.EngineModelFile{{Flag: "--diffusion-model", S3Key: "image/diffusion_models/klein.safetensors"}}}
	l := ledgerOf("image/diffusion_models/klein.safetensors",
		"image/vae/ae.safetensors", "image/vae/qwen_image_vae.safetensors",
		"image/text_encoders/clip_l.safetensors")
	files := planActions(t, m, l, engineadmin.CompleteBody{})
	vae := files["--vae"]
	if vae.Action != engineadmin.CompleteActChoose || len(vae.Candidates) != 2 ||
		vae.Candidates[0].Key != "image/vae/ae.safetensors" {
		t.Fatalf("the VAE = %+v, want both candidates and no decision", vae)
	}
	// One candidate for a role no other missing role shares a directory with IS decided: the press
	// just uses it.
	if got := files["--clip_l"]; got.Action != engineadmin.CompleteActDeclare ||
		got.Key != "image/text_encoders/clip_l.safetensors" {
		t.Errorf("the encoder = %+v, want the single candidate used", got)
	}
	// And the whole press stops: `choose` outranks everything, because a request that moved two
	// files and then asked a question would have spent the irreversible half first.
	steps, _ := engineadmin.CompletePlan(t.Context(), "image", "comfy", true, m, l, engineadmin.CompleteBody{})
	if answer := engineadmin.CompleteAnswerOf(steps); answer.Action != engineadmin.CompleteChoose {
		t.Errorf("answer = %+v, want choose", answer)
	}
	// The pick resolves it, and it is made FOR this checkpoint.
	picked := planActions(t, m, l, engineadmin.CompleteBody{Choices: map[string]string{"--vae": "image/vae/ae.safetensors"}})
	if got := picked["--vae"]; got.Action != engineadmin.CompleteActDeclare || got.Key != "image/vae/ae.safetensors" {
		t.Errorf("the picked VAE = %+v", got)
	}
}

// 🔴 Two missing roles in ONE directory is also a question, even with a single candidate:
// `text_encoders/` is one directory for three roles, and a press that put a T5 in CLIP-L's slot
// would be a row that validates and fails inside ComfyUI.
func TestCompleteWillNotGuessWhichEncoderIsWhich(t *testing.T) {
	m := store.EngineModel{Role: "image", ID: "sd35", Kind: "checkpoint", BaseModel: "sd35",
		Files: []store.EngineModelFile{{S3Key: "image/checkpoints/sd35.safetensors", VaeBundled: modelfile.VaeYes}}}
	files := planActions(t, m, ledgerOf("image/checkpoints/sd35.safetensors",
		"image/text_encoders/clip_l.safetensors"), engineadmin.CompleteBody{})
	for _, flag := range []string{"--clip_l", "--clip_g", "--t5xxl"} {
		if got := files[flag]; got.Action != engineadmin.CompleteActChoose {
			t.Errorf("%s = %+v, want the operator asked", flag, got)
		}
	}
}

// The row's own weights, for a family whose template reads a WHOLE checkpoint. engineadmin.MainFileFixFor
// has nothing to say about sd15 / sdxl / sd35 — there is no role flag to gain — and their bytes
// land under `image/checkpoints/split_files/…` from exactly the same form.
func TestCompleteMovesAWholeCheckpointThatIsTooDeep(t *testing.T) {
	misplaced := "image/checkpoints/split_files/sdxl_base.safetensors"
	m := store.EngineModel{Role: "image", ID: "sdxl", Kind: "checkpoint", BaseModel: "sdxl",
		Files: []store.EngineModelFile{{S3Key: misplaced, VaeBundled: modelfile.VaeYes}}}
	fix, ok := engineadmin.CompleteMainFix("image", true, "sdxl", m)
	if !ok || fix.Flag != "" || fix.To != "image/checkpoints/sdxl_base.safetensors" {
		t.Fatalf("fix = %+v (%v), want the unflagged slot moved one directory up", fix, ok)
	}
	// And a file already where its loader looks is not a repair anybody is offered.
	m.Files[0].S3Key = "image/checkpoints/sdxl_base.safetensors"
	if _, ok := engineadmin.CompleteMainFix("image", true, "sdxl", m); ok {
		t.Error("a correctly placed checkpoint was offered a move")
	}
}

// The family VAE joins the gap by internal/engineadmin/vae.go's rule and not by set subtraction: sd15's
// template reads the checkpoint's own third output, so `--vae` is not a required flag — and a row
// whose checkpoint was READ and carries none cannot generate a picture at all.
func TestCompleteOffersTheFamilyVaeToACheckpointThatCarriesNone(t *testing.T) {
	m := store.EngineModel{Role: "image", ID: "sdxl", Kind: "checkpoint", BaseModel: "sdxl",
		Files: []store.EngineModelFile{{S3Key: "image/checkpoints/sdxl.safetensors", VaeBundled: modelfile.VaeNo}}}
	l := ledgerOf("image/checkpoints/sdxl.safetensors", "image/vae/sdxl_vae.safetensors")
	files := planActions(t, m, l, engineadmin.CompleteBody{})
	if got := files["--vae"]; got.Action != engineadmin.CompleteActDeclare ||
		got.Key != "image/vae/sdxl_vae.safetensors" {
		t.Fatalf("the family VAE = %+v, want the stock file declared from the bucket", got)
	}
	// A checkpoint that carries its own is asked nothing.
	m.Files[0].VaeBundled = modelfile.VaeYes
	if got := planActions(t, m, l, engineadmin.CompleteBody{}); len(got) != 0 {
		t.Errorf("a complete row was offered %+v", got)
	}
}

// The planner never asks about the unflagged slot, whatever the row is missing: `enginecatalog.ComfyRequiredFlags`
// lists "" for the whole-checkpoint families and that role is the row's own file, not a part.
func TestCompleteNeverAsksAboutTheWholeCheckpointSlot(t *testing.T) {
	for _, family := range engine.ComfyFamilies {
		m := store.EngineModel{Role: "image", ID: "x", Kind: "checkpoint", BaseModel: family}
		files := planActions(t, m, ledgerOf("image/checkpoints/a.safetensors",
			"image/checkpoints/b.safetensors", "image/vae/v1.safetensors",
			"image/vae/v2.safetensors", "image/text_encoders/e1.safetensors"), engineadmin.CompleteBody{})
		if got, ok := files[""]; ok {
			t.Errorf("%s put the unflagged slot on the wire as %+v", family, got)
		}
	}
}
