package engine

import "strings"

// ComfyFamilies is the checkpoint-family vocabulary ADR 0072 decision 2 declares, and the
// ONLY spellings the comfy provider dispatches on: it picks one of six workflow graphs by this
// string and REFUSES rather than guessing a family from the model id, because a naming
// convention eventually collides. So a catalogue row whose base_model is anything else — an
// upstream display name like "SDXL 1.0", or nothing at all — is a row ComfyUI cannot generate
// from, and the honest place to say so is where the row is written.
//
// ⚠️ Duplicated from workspace/agent/internal/imagegen/comfy_workflows.go's comfyFamily
// constants. Go cannot share it: the two are separate modules (the same situation as the shared
// contract machinery in contract_wire_test.go). engine_catalog_test.go in package main reads that
// file and fails when the two drift, which is the only thing standing between "a sixth family was
// added" and "the Console never offers it".
var ComfyFamilies = []string{"sd15", "sdxl", "sd35", "flux1", "flux2-klein", "zimage", "anima", "krea2",
	"qwen-image-edit-2509", "qwen-image-edit-2511", "qwen-image-2.1"}

// BaseModelsFor is the vocabulary an engine's provider understands, or nil when the
// provider has no opinion. Nil is not "anything goes" by accident: sdcpp genuinely ignores
// base_model (it holds one checkpoint and never switches), so there is nothing to validate and
// nothing for a panel to offer.
func BaseModelsFor(provider string) []string {
	if strings.TrimSpace(provider) == "comfy" {
		return ComfyFamilies
	}
	return nil
}
