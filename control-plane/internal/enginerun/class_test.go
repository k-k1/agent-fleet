package enginerun_test

// The GPU an engine buys (ADR 0074, as ADR 0077 decision 8 left it). What is pinned here is what
// a reader of the panel cannot check for themselves:
//
//   - a deployment that declares no ladder never calls AWS about a box. That is decision 3, and
//     it is the only reason it is safe to ship this without an IAM change reaching every
//     existing deployment first;
//   - the demand a class is compared against is a MAXIMUM (one model is in VRAM at a time), and
//     "nobody measured it" never reads as "it fits";
//   - a stored choice is IN FORCE the moment it is stored. ADR 0074 had to write the rung into a
//     capacity provider and could fail half-way, leaving the picker showing a card nothing held;
//     a rung is now the type set of the next purchase, so there is no second copy to keep in
//     step and `class_apply_error` has nothing left to report.

import (
	"context"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginectl"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun/enginetest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func TestEngineVramDemandIsTheMaximumAndKnowsHowWellItKnows(t *testing.T) {
	mib := func(n int64) []store.EngineModelFile {
		return []store.EngineModelFile{{S3Key: "k", Bytes: n * 1024 * 1024}}
	}
	t.Run("declared beats the file size, and the largest wins", func(t *testing.T) {
		need, source, id := enginerun.VramDemand([]store.EngineModel{
			{ID: "small", Enabled: true, VramMiB: 7000},
			{ID: "big", Enabled: true, VramMiB: 21000},
			{ID: "off", Enabled: false, VramMiB: 40000},
		})
		if need != 21000 || source != engine.VramDeclared || id != "big" {
			t.Fatalf("got %d %s %s, want the largest ENABLED model's own measurement", need, source, id)
		}
	})
	t.Run("a sum would be wrong", func(t *testing.T) {
		// Five 8 GB models are not a 40 GB demand: the router holds one at a time
		// (`--models-max 1`) and sd-server holds one checkpoint.
		rows := make([]store.EngineModel, 5)
		for i := range rows {
			rows[i] = store.EngineModel{ID: "m", Enabled: true, VramMiB: 8000}
		}
		if need, _, _ := enginerun.VramDemand(rows); need != 8000 {
			t.Fatalf("need = %d, want 8000", need)
		}
	})
	t.Run("file bytes are a floor, and say so", func(t *testing.T) {
		need, source, _ := enginerun.VramDemand([]store.EngineModel{
			{ID: "gguf", Enabled: true, Files: mib(18000)},
		})
		if need != 18000 || source != engine.VramFloor {
			t.Fatalf("got %d %s, want a floor of 18000", need, source)
		}
	})
	t.Run("one unmeasured model weakens the whole answer", func(t *testing.T) {
		// The largest KNOWN demand is still reported — a panel needs a number — but it is a
		// floor, because the model nobody measured could be bigger.
		need, source, _ := enginerun.VramDemand([]store.EngineModel{
			{ID: "known", Enabled: true, VramMiB: 9000},
			{ID: "mystery", Enabled: true},
		})
		if need != 9000 || source != engine.VramFloor {
			t.Fatalf("got %d %s, want 9000 as a floor", need, source)
		}
	})
	t.Run("nothing declared is unknown, not zero", func(t *testing.T) {
		_, source, _ := enginerun.VramDemand([]store.EngineModel{{ID: "m", Enabled: true}})
		if source != engine.VramUnknown {
			t.Fatalf("source = %s, want unknown", source)
		}
	})
	t.Run("a LoRA is not what has to fit", func(t *testing.T) {
		_, source, _ := enginerun.VramDemand([]store.EngineModel{
			{ID: "l", Enabled: true, Kind: engine.ModelKindLora, VramMiB: 99000},
		})
		if source != engine.VramUnknown {
			t.Fatalf("source = %s: a LoRA is an accessory, not the model in VRAM", source)
		}
	})
}

// --- the start gate ------------------------------------------------------------------

// Decision 3, and the reason this can ship before any deployment has the IAM grant: with no
// ladder there is no path from the start path to EC2 at all.
func TestStartGateIsInertWithoutALadder(t *testing.T) {
	f := &enginetest.Fleet{}
	e := enginetest.NewClassEngine(t, &enginetest.ECS{}, f, "", enginetest.SettingsStore(t))
	if ok, why := e.StartGate(t.Context()); !ok {
		t.Fatalf("gate refused a start with no ladder (%s)", why)
	}
	if f.Calls() != 0 {
		t.Fatalf("EC2 was called %d time(s) for a deployment that declares no classes", f.Calls())
	}
}

// 🔴 The gate chooses; it does not buy, and it does not touch AWS at all any more (ADR 0077
// decision 8 — the rung IS the request, so there is nothing to apply in advance). What it leaves
// behind is the candidate list the walk will use, in declaration order, with the stored pin at
// the head of it.
func TestStartGateChoosesTheStoredRungAndBuysNothing(t *testing.T) {
	st := enginetest.SettingsStore(t)
	f := &enginetest.Fleet{}
	e := enginetest.NewClassEngine(t, &enginetest.ECS{}, f,
		"l4|L4|21000|g6.xlarge|4-8|15000-65536;l40s|L40S|44000|g6e.xlarge|4-8|30000-65536", st)
	if err := st.SetSetting(t.Context(), engine.ClassSettingKey("image"), "l40s"); err != nil {
		t.Fatal(err)
	}
	if ok, why := e.StartGate(t.Context()); !ok {
		t.Fatalf("gate refused (%s)", why)
	}
	if cur, ok := e.Offers.Current(); !ok || cur.ID != "l40s" {
		t.Fatalf("the walk starts on %+v, want the stored choice to win over the stack's first rung", cur)
	}
	if f.Calls() != 0 {
		t.Fatalf("the gate made %d EC2 call(s); buying is the start's, not the gate's", f.Calls())
	}
}

// Decision 4: a box of the PREVIOUS rung is still registered, so a start now either exceeds the
// vCPU quota or lands the task straight back on the old card.
func TestStartGateWaitsForTheOldBoxToLeave(t *testing.T) {
	st := enginetest.SettingsStore(t)
	api := &enginetest.ECS{Instance: "engine-image", InstanceType: "g6.xlarge"}
	e := enginetest.NewClassEngine(t, api, &enginetest.Fleet{}, "l40s|L40S|44000|g6e.xlarge|4-8|30000-65536", st)
	ok, why := e.StartGate(t.Context())
	if ok || why != enginerun.ReasonClassSwapWait {
		t.Fatalf("gate = %v %q, want the start held back", ok, why)
	}
	// The box goes away; the same gate now lets the start through.
	api.Instance = ""
	e.ECS.InvalidateBox()
	if ok, why := e.StartGate(t.Context()); !ok {
		t.Fatalf("gate still refusing after the box left (%s)", why)
	}
}

// A box of the SELECTED rung is not something to wait for — that is the ordinary
// stopped-but-still-draining case ADR 0071 decision 7 calls the cheap start.
func TestStartGateDoesNotWaitForABoxOfTheSameClass(t *testing.T) {
	st := enginetest.SettingsStore(t)
	api := &enginetest.ECS{Instance: "engine-image", InstanceType: "g6.xlarge"}
	e := enginetest.NewClassEngine(t, api, &enginetest.Fleet{}, "l4|L4|21000|g6.xlarge,g5.xlarge|4-8|15000-65536", st)
	if ok, why := e.StartGate(t.Context()); !ok {
		t.Fatalf("gate = %v %q, want the start allowed", ok, why)
	}
}

// 🔴 A start already in flight is not re-judged (ADR 0077 decision 1). The offer is chosen, the
// box is bought and the desired count is waiting for it to register; beginning the walk again
// would choose an offer for the second time and buy a second GPU — which is what the three
// hardware rounds of ADR 0075 kept producing.
func TestStartGateDoesNotReopenAWalkThatHasAlreadyBought(t *testing.T) {
	st := enginetest.SettingsStore(t)
	f := &enginetest.Fleet{Instance: "i-1"}
	e := enginetest.NewClassEngine(t, &enginetest.ECS{}, f,
		"l4|L4|21000|g6.xlarge|4-8|15000-65536;l40s|L40S|44000|g6e.xlarge|4-8|30000-65536", st)
	if ok, _ := e.StartGate(t.Context()); !ok {
		t.Fatal("gate refused the first start")
	}
	if err := e.StartOnOffer(t.Context()); err == nil {
		t.Fatal("the start did not report that it is waiting for the box")
	}
	bought := len(f.Creates)
	if ok, why := e.StartGate(t.Context()); !ok {
		t.Fatalf("the gate refused while a box of this very start was registering (%s)", why)
	}
	if err := e.StartOnOffer(t.Context()); err == nil {
		t.Fatal("the second start reported success while the box is still registering")
	}
	if len(f.Creates) != bought {
		t.Fatalf("%d CreateFleet call(s) for one start, want %d — every extra one is a GPU", len(f.Creates), bought)
	}
}

// --- the admin routes ----------------------------------------------------------------

// The controller asks the gate and does not start when it says no. Without this the wait is a
// log line and the box is bought anyway.
func TestControllerHoldsTheStartBackWhenTheGateRefuses(t *testing.T) {
	f := &enginetest.ECS{Desired: 0}
	eng := &enginectl.ECS{API: f, Key: "image", Cluster: "c", Service: "s", Now: time.Now}
	c := enginectl.NewController(eng, enginerun.SettingsFor("image"), nil, nil, nil, nil, enginectl.Config{
		Interval: time.Minute, Window: time.Minute, StartUnits: 1, Idle: time.Hour, Deadline: time.Hour,
	})
	c.Demand = enginectl.NewDemand(nil, "x", time.Minute)
	c.Demand.Record(context.Background(), 5)
	c.StartGate = func(context.Context) (bool, string) { return false, enginerun.ReasonClassSwapWait }
	c.Tick(context.Background())
	if f.Updates != 0 {
		t.Fatalf("the controller started the engine %d time(s) while the gate said wait", f.Updates)
	}
	c.StartGate = func(context.Context) (bool, string) { return true, "" }
	c.Tick(context.Background())
	if f.Updates != 1 {
		t.Fatalf("the controller made %d update(s) once the gate allowed it", f.Updates)
	}
}

// The gateway's own start path (a request arriving at a stopped engine) is the third way a box
// gets bought, and it needs the same gate: without it, one request after a class change buys
// the previous rung's box.
//
// It must not fail the request either. The caller is a wait loop, so "not yet" is a nil error
// and the request ends in the retryable 503 the provider already handles.
func TestGatewayStartPathRespectsTheClassGate(t *testing.T) {
	st := enginetest.SettingsStore(t)
	api := &enginetest.ECS{Instance: "engine-image", InstanceType: "g6.xlarge"}
	e := enginetest.NewClassEngine(t, api, &enginetest.Fleet{}, "l40s|L40S|44000|g6e.xlarge|4-8|30000-65536", st)
	if err := e.EnsureStarted(t.Context()); err != nil {
		t.Fatalf("ensureStarted = %v, want the wait to continue rather than the request to fail", err)
	}
	if api.Updates != 0 {
		t.Fatalf("the gateway started the engine %d time(s) while a %s box was still registered",
			api.Updates, api.InstanceType)
	}
}
