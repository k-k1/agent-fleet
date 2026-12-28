package enginecatalog_test

import (
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/enginecatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The licence and the provenance reach the Agent too (ADR 0081 decision 5). They were in
// store.EngineModel from the start and AgentRow never carried them, so the pane
// that names a model's licence beside it had nothing to name — the agentsession.Session failure, one
// relay function further down.
func TestEngineCatalogRowCarriesLicenceAndSource(t *testing.T) {
	t.Parallel()
	row := enginecatalog.AgentRow(store.EngineModel{
		ID: "flux1-dev", LicenseName: "FLUX.1 [dev] Non-Commercial License",
		LicenseURL: "https://example.invalid/license", Source: "civitai:1759168",
	}, "")
	if row["license_name"] != "FLUX.1 [dev] Non-Commercial License" ||
		row["license_url"] != "https://example.invalid/license" {
		t.Errorf("row = %v, want the licence", row)
	}
	// Composed, not relayed raw: `civitai:<id>` is a VERSION id, and the page for the model it
	// belongs to is reached through Civitai's own redirect — the model id and its slug are two
	// facts a recorded source does not carry.
	if row["source_url"] != "https://civitai.com/model-versions/1759168" {
		t.Errorf("source_url = %v, want the composed page", row["source_url"])
	}
	// 🔴 A `url:` source stays unlinked here exactly as it does on the admin row: that click is
	// the weights themselves, 22 GB of them.
	plain := enginecatalog.AgentRow(store.EngineModel{
		ID: "x", Source: "https://example.invalid/m.safetensors",
	}, "")
	if _, ok := plain["source_url"]; ok {
		t.Errorf("a url source became a link: %v", plain)
	}
	// Nothing declared, nothing on the wire — the reader draws absence, never an empty licence.
	bare := enginecatalog.AgentRow(store.EngineModel{ID: "x"}, "")
	for _, k := range []string{"trained_words", "license_name", "license_url", "source_url"} {
		if _, ok := bare[k]; ok {
			t.Errorf("an undeclared %q was emitted: %v", k, bare)
		}
	}
}

func TestEngineComfyRoleDirKeepsAdaptersApart(t *testing.T) {
	if got := enginecatalog.ComfyRoleDir("", true); got != "loras/" {
		t.Errorf("an adapter's directory = %q", got)
	}
	if got := enginecatalog.ComfyRoleDir("", false); got != "checkpoints/" {
		t.Errorf("a checkpoint's directory = %q", got)
	}
}
