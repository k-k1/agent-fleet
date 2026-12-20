package grok

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

func TestParseModelCatalog(t *testing.T) {
	choices, ok := parseModelCatalog("You are not authenticated.\r\n" +
		"Default model: fixture-one\r\n\r\n" +
		"Available models:\r\n  *\tfixture-one (default)\r\n" +
		"  - vendor/fixture-two:high\r\n  - fixture-one\r\n" +
		"  -\tcustom  model\r\n  - \x1b[31mnot-a-model\r\n" +
		"Listing finished\r\n  - not-a-model\r\n")
	want := []agents.ModelChoice{
		{ID: "fixture-one", Label: "fixture-one"},
		{ID: "vendor/fixture-two:high", Label: "vendor/fixture-two:high"},
		{ID: "custom  model", Label: "custom  model"},
	}
	if !ok || !reflect.DeepEqual(choices, want) {
		t.Fatalf("catalog = %+v, ok = %v, want %+v", choices, ok, want)
	}
	if _, ok := parseModelCatalog("Default model: fixture-one\n  - not-a-model"); ok {
		t.Fatal("treated output with no catalog as a successful probe")
	}
}

func TestModelCatalogIsInvalidatedWithTheLogin(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "grok")
	modelFile := filepath.Join(dir, "model.txt")
	t.Setenv("AGENT_GROK_BIN", binary)
	t.Setenv("AF_TEST_GROK_MODEL_FILE", modelFile)
	t.Cleanup(func() {
		agents.AwaitProbes()
		modelCatalog.Invalidate()
	})
	if err := os.WriteFile(binary, []byte(`#!/bin/sh
set -eu
test "$1" = --no-auto-update
test "$2" = models
printf 'Available models:\n  - %s\n' "$(cat "$AF_TEST_GROK_MODEL_FILE")"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	setModel := func(id string) {
		t.Helper()
		if err := os.WriteFile(modelFile, []byte(id), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	expectModel := func(id string) {
		t.Helper()
		got := (agentImpl{}).ListModels(agents.ModelQuery{})
		if len(got.Models) != 1 || got.Models[0].ID != id {
			t.Fatalf("models = %+v, want %q", got.Models, id)
		}
	}
	invalidateLoginStatus()
	setModel("old-account-model")
	expectModel("old-account-model")
	setModel("new-account-model")
	expectModel("old-account-model")
	invalidateLoginStatus()
	expectModel("new-account-model")
}
