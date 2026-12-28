package main

import "github.com/k-k1/agent-fleet/control-plane/internal/enginerun/enginetest"

// The shared engine fixtures (internal/enginerun/enginetest), under the names these tests have for them.
type (
	engineTestECS  = enginetest.ECS
	catalogOverlay = enginetest.CatalogOverlay
	nopRemoteHost  = enginetest.NopRemoteHost
)

var (
	newTestEngine      = enginetest.NewEngine
	newTestImageEngine = enginetest.NewImageEngine
	newTestComfyEngine = enginetest.NewComfyEngine
	testMembership     = enginetest.Membership
	comfyTestPrompt    = enginetest.ComfyPrompt
)
