package enginerun_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/enginecatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun/enginetest"
)

// The candidates ARE the filenames ComfyUI itself enumerates, a checkpoint whose name matches
// the family table carries a SUGGESTION, and nothing here writes a catalogue row at all — the
// probe alone must not be able to create the row that decision 6 says only a person may
// (ADR 0082 decision 6, ADR 0072 decision 2).
func TestEngineDiscoverProbeOffersCandidatesWithoutWritingTheCatalogue(t *testing.T) {
	up := enginetest.ComfyObjectInfo(t, map[string][]string{
		"CheckpointLoaderSimple": {"sdxl-base-1.0.safetensors", "unknown-arch-9000.safetensors"},
		"LoraLoader":             {"illustrious-detail.safetensors"},
		"VAELoader":              {"sdxl-vae.safetensors"},
	})
	defer up.Close()

	e := enginetest.NewExternalComfyEngine(up.URL)
	st := enginetest.SettingsStore(t)
	e.Catalog = enginecatalog.New(st, "comfy-lan")

	res, err := e.Discover.Get(context.Background(), e.Dial())
	if err != nil {
		t.Fatalf("discovery = %v, want no error", err)
	}
	if len(res.Checkpoints) != 2 {
		t.Fatalf("checkpoints = %#v, want 2", res.Checkpoints)
	}
	// Sorted by name: "sdxl-base-1.0.safetensors" < "unknown-arch-9000.safetensors".
	if res.Checkpoints[0].Name != "sdxl-base-1.0.safetensors" {
		t.Errorf("checkpoints[0].Name = %q", res.Checkpoints[0].Name)
	}
	if res.Checkpoints[0].BaseModelSuggest != "sdxl" {
		t.Errorf("checkpoints[0].BaseModelSuggest = %q, want sdxl", res.Checkpoints[0].BaseModelSuggest)
	}
	// A filename the family table does not recognise gets no suggestion at all — never a
	// guess, and never the empty string standing in for one (ADR 0072 decision 2).
	if res.Checkpoints[1].BaseModelSuggest != "" {
		t.Errorf("checkpoints[1].BaseModelSuggest = %q, want empty (unrecognised architecture)", res.Checkpoints[1].BaseModelSuggest)
	}
	if len(res.Loras) != 1 || res.Loras[0].Name != "illustrious-detail.safetensors" {
		t.Errorf("loras = %#v", res.Loras)
	}
	// A LoRA candidate carries no suggestion at all: base_model there is a future compatibility
	// target, not a workflow dispatch key, and this probe only ever answers the dispatch
	// question (ADR 0072 decision 2's own commentary on the LoRA case).
	if res.Loras[0].BaseModelSuggest != "" {
		t.Errorf("loras[0].BaseModelSuggest = %q, want empty", res.Loras[0].BaseModelSuggest)
	}
	if len(res.Vaes) != 1 || res.Vaes[0].Name != "sdxl-vae.safetensors" {
		t.Errorf("vaes = %#v", res.Vaes)
	}

	// Nothing was ever written. The probe has to be incapable of creating a row, not merely
	// disinclined to.
	rows, err := st.ListEngineModels(context.Background(), "comfy-lan")
	if err != nil {
		t.Fatalf("ListEngineModels: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("the probe wrote %d catalogue row(s); it must write none", len(rows))
	}
}

// A host that never answers gets a bounded wait, not the gateway's 5-second health budget —
// this runs on the admin panel's own synchronous list handler (ADR 0076 decision 8, reused by
// ADR 0082 decision 7), and the message is the same sentence a generation would have been
// refused with.
func TestEngineDiscoverProbeGivesUpWithinBudgetWhenTheHostIsDown(t *testing.T) {
	block := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block // never answers within the probe's own timeout
	}))
	// 🔴 Order matters: httptest.Server.Close() waits for outstanding connections, and the
	// handler above only releases them once `block` closes — deferred in the wrong order this
	// deadlocks the test itself rather than the engine. `block` must close FIRST.
	defer up.Close()
	defer close(block)

	e := enginetest.NewExternalComfyEngine(up.URL)
	st := enginetest.SettingsStore(t)
	e.Catalog = enginecatalog.New(st, "comfy-lan")

	start := time.Now()
	_, err := e.Discover.Get(context.Background(), e.Dial())
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("discovery = nil error, want the host-down refusal")
	}
	if !strings.Contains(err.Error(), "is not answering") {
		t.Errorf("error = %q, want the same sentence ensureStarted refuses a generation with", err.Error())
	}
	// The dial budget is 2s; three loaders run CONCURRENTLY, so the whole probe must
	// not cost anywhere near 3x that — generous slack for a loaded CI host, but well short of
	// the gateway's own 5-second health budget this must not reuse.
	if elapsed > 4*time.Second {
		t.Errorf("discovery blocked for %s against a host that never answers; want well under the gateway's 5s health budget", elapsed)
	}
}

// Pressing the button twice inside the cache window must not cost the LAN box a second round
// trip (ADR 0076 decision 8's 10-second TTL, reused by ADR 0082 decision 7).
func TestEngineDiscoverProbeCachesWithinTTL(t *testing.T) {
	// Written by the server's handler goroutines (discovery probes several nodes), read by the test.
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		node := strings.TrimPrefix(r.URL.Path, "/object_info/")
		f := map[string]string{"CheckpointLoaderSimple": "ckpt_name", "LoraLoader": "lora_name", "VAELoader": "vae_name"}[node]
		_ = json.NewEncoder(w).Encode(map[string]any{
			node: map[string]any{"input": map[string]any{"required": map[string]any{f: []any{[]string{}, map[string]any{}}}}},
		})
	}))
	defer up.Close()

	e := enginetest.NewExternalComfyEngine(up.URL)
	st := enginetest.SettingsStore(t)
	e.Catalog = enginecatalog.New(st, "comfy-lan")

	if _, err := e.Discover.Get(context.Background(), e.Dial()); err != nil {
		t.Fatalf("first discovery: %v", err)
	}
	first := hits.Load()
	if _, err := e.Discover.Get(context.Background(), e.Dial()); err != nil {
		t.Fatalf("second discovery: %v", err)
	}
	if n := hits.Load(); n != first {
		t.Errorf("a second press within the TTL cost %d more upstream requests, want 0 (cached)", n-first)
	}
}
