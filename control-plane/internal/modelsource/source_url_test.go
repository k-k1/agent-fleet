package modelsource_test

import (
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/enginecatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// SourceURL is the inverse of the `Source:` lines the resolvers write, and the panel draws
// a link ONLY when it answers — the rest stay text, which is what an operator can still read.
func TestEngineSourceURL(t *testing.T) {
	for _, c := range []struct{ what, source, want string }{
		{"a Hugging Face file", "hf:Qwen/Qwen2.5-Coder-1.5B-Instruct-GGUF/qwen2.5-coder-1.5b-instruct-q4_k_m.gguf",
			"https://huggingface.co/Qwen/Qwen2.5-Coder-1.5B-Instruct-GGUF/blob/main/qwen2.5-coder-1.5b-instruct-q4_k_m.gguf"},
		{"a file in a subdirectory", "hf:unsloth/Qwen3-30B-GGUF/Q4_K_M/qwen3-30b-Q4_K_M.gguf",
			"https://huggingface.co/unsloth/Qwen3-30B-GGUF/blob/main/Q4_K_M/qwen3-30b-Q4_K_M.gguf"},
		// 🔴 The whole reason this is composed in the Control Plane. `civitai:<id>` is a model
		// VERSION id, and the model id in the page's URL is a different number — so
		// `civitai.com/models/<id>` opens A DIFFERENT MODEL.
		//
		// 🔴 And it is the REDIRECT, not `/models/?modelVersionId=<id>`: that form answers 200
		// with the model LIST (measured 2026-09-15, reported from the panel as a link that
		// "opens the wrong page"), while `/model-versions/<id>` is a 308 to
		// `/models/4451?modelVersionId=5038` and on to the slug. A link that opens SOMETHING is
		// the kind nobody reports as broken. The same form goes to LicenseURL.
		{"a Civitai version", "civitai:1759168", "https://civitai.com/model-versions/1759168"},
		// 🔴 A url source is the direct download of the weights (22 GB in ADR 0072's table).
		// A link in a panel that says "where this came from" must not start one.
		{"a plain url", "https://example.invalid/m.safetensors", ""},
		// Two segments cannot be told apart: `hf:gpt2/model.gguf` is either a legacy
		// single-segment repository plus a file, or an owner and a repository with no file.
		{"a two-segment hf source", "hf:gpt2/model.gguf", ""},
		{"an hf source with no file", "hf:Qwen/Qwen2.5-Coder-1.5B-Instruct-GGUF/", ""},
		{"a civitai source that is not a number", "civitai:v3", ""},
		{"a seeded row", "", ""},
		{"something nobody has written yet", "ollama:qwen3", ""},
	} {
		if got := modelsource.SourceURL(c.source); got != c.want {
			t.Errorf("%s (%q) = %q, want %q", c.what, c.source, got, c.want)
		}
	}
	// And the row carries it beside the text, absent when it could not be composed — the panel
	// branches on the field arriving rather than parsing the string a second time.
	row := enginecatalog.AdminRow(store.EngineModel{ID: "x", Source: "civitai:1759168"})
	if row["source_url"] != "https://civitai.com/model-versions/1759168" {
		t.Errorf("source_url = %v", row["source_url"])
	}
	plain := enginecatalog.AdminRow(store.EngineModel{ID: "x", Source: "https://example.invalid/m.safetensors"})
	if _, ok := plain["source_url"]; ok {
		t.Error("a url source was turned into a link — that click is a 22 GB download")
	}
	if plain["source"] != "https://example.invalid/m.safetensors" {
		t.Error("the source text was dropped along with the link — the operator can read it")
	}
}
