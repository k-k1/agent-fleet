package main

import "github.com/k-k1/agent-fleet/control-plane/internal/enginerun/enginetest"

// The shared engine fixtures (internal/enginerun/enginetest), under the names these tests have for them.
type (
	engineTestECS  = enginetest.ECS
	fakeFleet      = enginetest.Fleet
	offerBox       = enginetest.OfferBox
	offerECS       = enginetest.OfferECS
	fakePendingSSM = enginetest.PendingSSM
)

var (
	newTestEngine              = enginetest.NewEngine
	acceptInterruption         = enginetest.AcceptInterruption
	newOfferTestEngine         = enginetest.NewOfferEngine
	offerTrailResults          = enginetest.OfferTrail
	tickIntoAStart             = enginetest.TickIntoAStart
	newClassTestEngine         = enginetest.NewClassEngine
	newComfyAuthStub           = enginetest.NewComfyAuthStub
	fakeComfyObjectInfo        = enginetest.ComfyObjectInfo
	newTestExternalComfyEngine = enginetest.NewExternalComfyEngine
	comfyStub                  = enginetest.ComfyStub
	newTestExternalEngine      = enginetest.NewExternalEngine
	testSettingsStore          = enginetest.SettingsStore
	newTestImageEngine         = enginetest.NewImageEngine
	newTestComfyEngine         = enginetest.NewComfyEngine
	testMembership             = enginetest.Membership
	comfyTestPrompt            = enginetest.ComfyPrompt
)

const twoOffers = enginetest.TwoOffers
