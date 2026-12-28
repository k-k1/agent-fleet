package engine_test

import (
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
)

func TestImageProviderServable(t *testing.T) {
	for _, tc := range []struct {
		api, provider string
		want          bool
	}{
		{engine.APIImages, "comfy", true},
		{engine.APIImages, "openai-compat", true},
		{engine.APIImages, "sdcpp", false},
		{engine.APIImages, "", false},
		// Off the images API this ADR does not touch the chat vocabulary at all.
		{engine.APIChat, "llamacpp", true},
		{engine.APIChat, "sdcpp", true},
	} {
		got := engine.ImageProviderServable(engine.Def{API: tc.api, Provider: tc.provider})
		if got != tc.want {
			t.Errorf("engine.ImageProviderServable(api=%q, provider=%q) = %v, want %v", tc.api, tc.provider, got, tc.want)
		}
	}
}
