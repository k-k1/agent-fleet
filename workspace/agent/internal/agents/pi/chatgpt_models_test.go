package pi

import (
	"reflect"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

func TestPiChatGPTCatalogKeepsOnlyVisibleNativeModelsInServerOrder(t *testing.T) {
	catalog := []chatGPTModelEntry{
		{Slug: "vendor-unsupported", DisplayName: "Unsupported", Visibility: "list"},
		{Slug: "second", DisplayName: "Server's first choice", Visibility: "list"},
		{Slug: "hidden", DisplayName: "Hidden", Visibility: "hidden"},
		{Slug: "first", Visibility: "list"},
		{Slug: "second", DisplayName: "Duplicate", Visibility: "list"},
		{Slug: "other/provider", Visibility: "list"},
	}
	supported := map[string]bool{"openai/first": true, "openai/second": true, "openai/hidden": true, "openai/other/provider": true}
	want := []agents.ModelChoice{
		{ID: "openai/second", Label: "Server's first choice", Provider: "openai"},
		{ID: "openai/first", Label: "first", Provider: "openai"},
	}
	if got := selectedChatGPTModels(catalog, supported); !reflect.DeepEqual(got, want) {
		t.Fatalf("catalog = %+v, want %+v", got, want)
	}
}
