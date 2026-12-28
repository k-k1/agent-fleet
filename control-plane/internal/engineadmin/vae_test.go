package engineadmin_test

import (
	"encoding/binary"
	"errors"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelfile"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelfile/modelfiletest"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore/modelstoretest"
)

// vaeOversizedHeader is a file that DECLARES a header longer than the ceiling. Not a synthetic
// impossibility: it is also the shape a `.ckpt` and a truncated upload land in, and all three have
// to answer "nobody read it" rather than "no VAE in it".
func vaeOversizedHeader() []byte {
	out := make([]byte, 8, 64)
	binary.LittleEndian.PutUint64(out, 17<<20)
	return append(out, []byte(`{"first_stage_model.decoder.conv_in.weight":{}}`)...)
}

// The verdict read out of THIS deployment's bucket, which is the only road a row registered from
// bytes already here has — there is no upstream URL, and there may never have been one the CP can
// still reach (ADR 0085 P3 took the routes that re-read headers away).
func TestEngineVaeOfObjectReadsTheStoredFile(t *testing.T) {
	const key = "image/checkpoints/a.safetensors"
	bundled := modelfiletest.Safetensors(t, []string{
		"model.diffusion_model.input_blocks.0.0.weight",
		"first_stage_model.decoder.conv_in.weight",
	})
	none := modelfiletest.Safetensors(t, []string{"model.diffusion_model.input_blocks.0.0.weight"})
	for _, tc := range []struct {
		name string
		head []byte
		err  error
		want string
	}{
		{name: "bundled", head: bundled, want: modelfile.VaeYes},
		{name: "none", head: none, want: modelfile.VaeNo},
		// 🔴 The two that must NOT come out "no". A mark is a refusal to enable the row, and
		// neither a header past the ceiling nor a bucket that would not answer is evidence about
		// what the file contains.
		{name: "header past the ceiling", head: vaeOversizedHeader(), want: modelfile.VaeUnknown},
		{name: "unreadable", err: errors.New("AccessDenied"), want: modelfile.VaeUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bucket := &modelstoretest.Metadata{Head: map[string][]byte{key: tc.head}}
			if tc.err != nil {
				bucket.PrefixErr = map[string]error{key: tc.err}
			}
			got := engineadmin.VaeOfObject(t.Context(), "comfy", "checkpoint", key, modelstore.New("models", bucket))
			if got != tc.want {
				t.Fatalf("verdict = %q, want %q", got, tc.want)
			}
			if len(bucket.PrefixCalls[key]) == 0 {
				t.Fatal("the bucket was never read")
			}
			if w := bucket.PrefixCalls[key][0]; w != 1<<20 {
				t.Errorf("the first window was %d, want the cheap one (%d)", w, 1<<20)
			}
		})
	}
}

// Everything the question does not apply to answers unknown without touching the bucket: a
// megabyte pulled per registered part is a cost, and a verdict about a part or a LoRA is a fact
// about the wrong file.
func TestEngineVaeOfObjectAsksOnlyWhereItMeansSomething(t *testing.T) {
	const key = "image/checkpoints/a.safetensors"
	head := map[string][]byte{key: modelfiletest.Safetensors(t, []string{"first_stage_model.decoder.conv_in.weight"})}
	for _, tc := range []struct{ name, provider, kind, key string }{
		{"llm role", "llamacpp", "gguf", key},
		{"lora", "comfy", engine.ModelKindLora, key},
		{"pickle checkpoint", "comfy", "checkpoint", "image/checkpoints/a.ckpt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bucket := &modelstoretest.Metadata{Head: head}
			if got := engineadmin.VaeOfObject(t.Context(), tc.provider, tc.kind, tc.key,
				modelstore.New("models", bucket)); got != modelfile.VaeUnknown {
				t.Fatalf("verdict = %q, want unknown", got)
			}
			if len(bucket.PrefixCalls) != 0 {
				t.Fatalf("the bucket was read anyway: %v", bucket.PrefixCalls)
			}
		})
	}
	// And a deployment with no bucket at all, which must not panic on the way to unknown.
	if got := engineadmin.VaeOfObject(t.Context(), "comfy", "checkpoint", key, nil); got != modelfile.VaeUnknown {
		t.Fatalf("verdict with no bucket = %q, want unknown", got)
	}
}
