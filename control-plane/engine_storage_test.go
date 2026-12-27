package main

import (
	"encoding/json"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelfile"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore/modelstoretest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func TestEngineKnownArtifactsUsesOnlyTheNewestSuccessfulUpload(t *testing.T) {
	key := "image/models/a.safetensors"
	current := "hf:org/repo@new/a.safetensors#sha256:new"
	old := "hf:org/repo@old/a.safetensors#sha256:old"
	spec := func(identity string) string {
		b, _ := json.Marshal(engineIngestRequest{Resolved: engineResolved{ArtifactIdentity: identity}})
		return string(b)
	}
	known := engineadmin.KnownArtifacts(
		[]store.EngineModel{{Role: "image", ID: "a", Files: []store.EngineModelFile{{S3Key: key, ArtifactIdentity: current}}}},
		[]store.EngineIngestJob{
			{ID: "new", S3Key: key, State: store.EngineIngestDone, Spec: spec(current)},
			{ID: "old", S3Key: key, State: store.EngineIngestDone, Spec: spec(old)},
		},
	)[key]
	if known == nil || known.Ambiguous || known.ArtifactIdentity != current || !known.Reusable {
		t.Fatalf("current artifact provenance = %+v", known)
	}

	withActive := engineadmin.KnownArtifacts(
		[]store.EngineModel{{Role: "image", ID: "a", Files: []store.EngineModelFile{{S3Key: key, ArtifactIdentity: current}}}},
		[]store.EngineIngestJob{
			{ID: "running", S3Key: key, State: store.EngineIngestRunning},
			{ID: "new", S3Key: key, State: store.EngineIngestDone, Spec: spec(current)},
		},
	)[key]
	if withActive == nil || !withActive.InFlight {
		t.Fatalf("active upload did not fence reuse: %+v", withActive)
	}
}

func TestEngineKnownArtifactsRefusesMixedLegacyProvenance(t *testing.T) {
	key := "image/models/a.safetensors"
	identity := "hf:org/repo@commit/a.safetensors#sha256:new"
	known := engineadmin.KnownArtifacts([]store.EngineModel{
		{Role: "image", ID: "current", Files: []store.EngineModelFile{{S3Key: key, ArtifactIdentity: identity}}},
		{Role: "image", ID: "legacy", Files: []store.EngineModelFile{{S3Key: key, Source: "hf:org/repo/a.safetensors"}}},
	}, nil)[key]
	if known == nil || !known.Ambiguous || known.Reusable {
		t.Fatalf("mixed legacy provenance remained reusable: %+v", known)
	}
}

// 🔴 The geometry a reuse carries has to be the WHOLE geometry. Reuse replaces the freshly read
// header with this one (engineIngestResolve), so a field left out of it is written as a zero
// over the row — and a row with no ceiling is offered no re-fit at all. Found by review round 2,
// tested here at review round 3's suggestion, which is where the pure function lives.
func TestEngineKnownArtifactsCarriesTheWholeGeometryOfTheMainFile(t *testing.T) {
	main := "llm/qwen.gguf"
	part := "llm/text_encoders/t5.gguf"
	model := store.EngineModel{
		Role: "llm", ID: "qwen",
		KVLayers: 65, KVHeadsKV: 4, KVKeyLen: 256, KVValueLen: 256,
		KVNextN: 1, KVFullAttnInterval: 4, ContextCeiling: 262144,
		Files: []store.EngineModelFile{
			// The identity is what makes an artifact reusable at all, so it is what the geometry
			// rides on (engineadmin.KnownArtifacts returns early without one).
			{S3Key: main, ArtifactIdentity: "hf:org/repo@v1/qwen.gguf#sha256:aa"},
			{S3Key: part, Flag: "--t5xxl", ArtifactIdentity: "hf:org/repo@v1/t5.gguf#sha256:bb"},
		},
	}
	known := engineadmin.KnownArtifacts([]store.EngineModel{model}, nil)

	got, ok := known[main]
	if !ok {
		t.Fatalf("the main file is not known: %v", known)
	}
	want := modelfile.Geometry{
		Layers: 65, HeadsKV: 4, KeyLen: 256, ValLen: 256,
		NextN: 1, FullAttnInterval: 4, Ceiling: 262144,
	}
	if got.KVGeom != want {
		t.Errorf("main geometry = %+v, want %+v", got.KVGeom, want)
	}
	// And a PART carries none of it: a text encoder's header says nothing about the model that
	// loads it, so writing the checkpoint's shape onto it would be a lie in the other direction.
	if p, ok := known[part]; !ok || p.KVGeom != (modelfile.Geometry{}) {
		t.Errorf("part geometry = %+v, want the zero value", p.KVGeom)
	}
}

func TestEngineTableReloadAddsStorageToAnExistingIngester(t *testing.T) {
	ing := newEngineIngester(engineIngesterConfig{})
	reg := &engineRegistry{ByKey: map[string]*engineRuntimeState{}, Ing: ing}
	head := &modelstoretest.Metadata{}
	reg.StartIngest = func(def engineIngestDef) bool {
		return ing.SetStorage(modelstore.New(def.Bucket, head))
	}
	raw := `{"engines":[],"ingest":{"taskDef":"ingest:1","subnets":["subnet-a"],"bucket":"models"}}`
	reloader := enginerun.NewTableReloader(&fakePendingSSM{value: raw}, "/af-ws/engines", reg, "")
	if !reloader.Tick(t.Context()) {
		t.Fatal("adding the bucket to an existing ingest runner reported no live change")
	}
	if got := ing.Storage(); got == nil || got.Scope() != "models" || !got.Configured() {
		t.Fatalf("storage checker = %+v", got)
	}
}
