package enginetest

import (
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginecatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginectl"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginefleet"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginemode"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func NewClassEngine(t *testing.T, api enginectl.ECSAPI, fleet enginefleet.API, ladder string, st store.Store) *enginerun.State {
	t.Helper()
	e := NewImageEngine(t, "http://127.0.0.1:1", api)
	e.Def.LaunchTemplate = "lt-image"
	e.Def.Classes = ladder
	e.ECS.RoleAttr = enginefleet.BoxRole(e.Def)
	e.Classes = engine.ParseClasses(ladder)
	e.Cluster = "cluster"
	e.Settings = st
	e.Audit = st
	e.Offers = engine.NewOfferRun(engine.OfferBudgetDefault)
	e.Ctrl = nil
	if len(e.Classes) > 0 {
		e.Fleet = enginefleet.New(fleet, "image", "cluster", "lt-image", []string{"subnet-a"})
	}
	return e
}

// NewOfferEngine is the `image` role as newEngineRegistry wires it: the offer list parsed the
// way the registry parses it, a controller, and the ADR 0077 hooks attached through the one
// function that decides whether they exist at all.
func NewOfferEngine(t *testing.T, api enginectl.ECSAPI, fleet enginefleet.API, offers string, st store.Store) *enginerun.State {
	t.Helper()
	return NewOfferEngineWith(t, api, fleet, offers, "lt-image", st)
}

func NewOfferEngineWith(t *testing.T, api enginectl.ECSAPI, fleet enginefleet.API, offers, template string, st store.Store) *enginerun.State {
	t.Helper()
	e := NewImageEngine(t, "http://127.0.0.1:1", api)
	e.Def.LaunchTemplate = template
	e.Def.Offers = offers
	e.ECS.RoleAttr = enginefleet.BoxRole(e.Def)
	e.Classes = engine.ParseClasses(e.Def.OffersSpec())
	e.Cluster = "cluster"
	e.Settings = st
	e.Catalog = enginecatalog.New(st, "image")
	e.Offers = engine.NewOfferRun(engine.OfferBudgetDefault)
	e.Audit = st
	cfg := enginerun.ControlCfgFor(e.Def)
	e.Demand = enginectl.NewDemand(st, enginerun.SettingsFor("image").DemandAt, cfg.Window)
	e.Ctrl = enginectl.NewController(e.ECS, enginerun.SettingsFor("image"), nil, e.Demand, st, st, cfg)
	e.WireOffers(enginefleet.New(fleet, "image", "cluster", template, []string{"subnet-a", "subnet-b"}))
	return e
}

// TickIntoAStart drives one controller tick with the engine pinned on, which is the shortest real
// path to "the controller decided to start".
func TickIntoAStart(t *testing.T, e *enginerun.State, st store.Store) {
	t.Helper()
	if err := st.SetSetting(t.Context(), enginerun.SettingsFor("image").Mode, enginemode.On); err != nil {
		t.Fatalf("mode: %v", err)
	}
	e.Demand.Stamp(t.Context())
	e.Ctrl.Tick(t.Context())
}

// AcceptInterruption is the administrator ticking "this engine may be taken away" — without it a
// `spot` offer is not a candidate at all, so every test about what a Spot purchase LOOKS LIKE has
// to say it first.
func AcceptInterruption(t *testing.T, st store.Store, role string) {
	t.Helper()
	if err := st.SetSetting(t.Context(), engine.SpotSettingKey(role), "true"); err != nil {
		t.Fatalf("accept interruption: %v", err)
	}
}

const TwoOffers = "l4|L4 24GB|22000|g6.xlarge|4-8|15000-65536|1.26;" +
	"l40s|L40S 48GB|44000|g6e.xlarge|4-8|30000-65536|2.91"

func OfferTrail(e *enginerun.State) string {
	parts := make([]string, 0, 4)
	for _, a := range e.Offers.Attempts() {
		parts = append(parts, a.ID+"="+a.Result)
	}
	return strings.Join(parts, ",")
}
