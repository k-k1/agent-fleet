package enginetest

// model-id-lint:allow-file the catalogue rows are fixtures

import (
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/enginecatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginetable"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// NewPendingEngine is a comfy image engine with a two-model catalogue, the shape 欠落 7 was
// measured on: one model is what the instance started with, the other is still coming down.
func NewPendingEngine(t *testing.T, ssmc enginetable.SSMAPI) (*enginerun.State, store.Store) {
	t.Helper()
	st := SettingsStore(t)
	e := NewComfyEngine(t, "http://127.0.0.1:1", &ECS{Desired: 1, Running: 1})
	e.Settings, e.Ctrl = st, nil
	e.Catalog = enginecatalog.New(st, "image")
	e.Pending = enginecatalog.NewPending(ssmc, "/af-ws/engines", "image")
	for _, m := range []store.EngineModel{
		{Role: "image", ID: "flux-2-klein", Kind: "checkpoint", BaseModel: "flux2-klein", Enabled: true, Selected: true,
			Files: []store.EngineModelFile{{Flag: "--diffusion-model", S3Key: "image/diffusion_models/flux-2-klein-4b.safetensors"}}},
		{Role: "image", ID: "z-image-turbo", Kind: "checkpoint", BaseModel: "zimage", Enabled: true,
			Files: []store.EngineModelFile{
				{Flag: "--diffusion-model", S3Key: "image/diffusion_models/z_image_turbo_bf16.safetensors"},
				{Flag: "--vae", S3Key: "image/vae/ae.safetensors"},
			}},
	} {
		if err := st.PutEngineModel(t.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
	e.Catalog.Invalidate()
	return e, st
}
