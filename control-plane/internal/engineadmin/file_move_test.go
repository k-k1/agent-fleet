package engineadmin_test

import (
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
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
