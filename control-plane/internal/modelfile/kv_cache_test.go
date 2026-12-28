package modelfile_test

// A quantisation repository is one model at a dozen sizes (ADR 0089).
//
// The operator's report was two things at once: adding a second size of a model already in the
// catalogue meant finding the repository again in the 探す tab, and the screen said
// "KV キャッシュ 66560 MiB" whatever file was picked — which reads as "this can never run" about a
// model that runs on the same card at a window nobody was being shown.

import (
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/modelfile"
)

// 🔴 The number the operator saw, reproduced from the real geometry. 65 blocks x 4 KV heads x
// (256 + 256) x 2 bytes is 260 MiB per 1,024 tokens, and the model publishes a 262,144 ceiling:
// 66,560 MiB. The arithmetic was never wrong — the window was, because the panel pre-filled the
// field with a ceiling the CP sends labelled as a ceiling.
func TestKVCacheReproducesTheFigureTheOperatorReported(t *testing.T) {
	qwen := modelfile.Geometry{Layers: 65, HeadsKV: 4, KeyLen: 256, ValLen: 256}
	if got := modelfile.KVCacheMiB(qwen, 262144); got != 66560 {
		t.Errorf("KV at the published ceiling = %d MiB, want 66560", got)
	}
	// And at a window this deployment can actually run, on a card it actually has.
	if got := modelfile.KVCacheMiB(qwen, 32768); got != 8320 {
		t.Errorf("KV at 32768 = %d MiB, want 8320", got)
	}
	// Per 1,024 tokens is what rides on the wire, because the cache is linear in the window and
	// one number then answers every value somebody can type into the field.
	if got := modelfile.KVCacheMiB(qwen, 1024); got != 260 {
		t.Errorf("KV per 1k = %d MiB, want 260", got)
	}
	// The 64-block builds of the SAME repository answer 256, which is why the listing names the
	// file its figure came from instead of claiming to speak for every file.
	if got := modelfile.KVCacheMiB(modelfile.Geometry{Layers: 64, HeadsKV: 4, KeyLen: 256, ValLen: 256}, 1024); got != 256 {
		t.Errorf("KV per 1k for a 64-block build = %d MiB, want 256", got)
	}
}
