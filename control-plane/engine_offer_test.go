package main

// The offers as the panel shows and sets them (ADR 0075, ADR 0077). What a purchase itself does is
// pinned in internal/enginerun/offer_test.go.

import (
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --- ADR 0077 done item 3: desired 1 only after the box registered -------------------------

// The other half of done item 3, on the TREE rather than on the behaviour: a guard inside a
// function nobody has to go through is decoration. Every route that asks this service for a task
// is in internal/enginerun/offer.go, and the only one an engine with offers can reach is the one behind
// `registered()`.
func TestOnlyOneFileAsksForTheTask(t *testing.T) {
	t.Parallel()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	// SetEnabled is exported, so any package could make the call.
	if err := filepath.WalkDir("internal", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".go") {
			names = append(names, path)
		}
		return err
	}); err != nil {
		t.Fatalf("walk: %v", err)
	}
	hits := map[string]int{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "SetEnabled(ctx, true)") {
				hits[name]++
			}
		}
	}
	// Positive control: the scanner really does find them. An empty result and a scanner that
	// never ran look identical.
	if hits["internal/enginerun/offer.go"] == 0 {
		t.Fatalf("the scanner found no start at all in internal/enginerun/offer.go — it is not looking at anything")
	}
	delete(hits, "internal/enginerun/offer.go")
	if len(hits) != 0 {
		t.Fatalf("a second file asks for the task: %v — every start has to go through the walk that owns the box", hits)
	}
}

// --- one start, one box --------------------------------------------------------------------

// 🔴 The admin toggle starts the box itself because somebody is watching, and the controller's
// next tick agrees a second later. On the ADR 0075 deployment those two raced and `offer_trail`
// read `[spot3 active, spot3 active]` — a lie about the walk. Here the second one would be a
// second GPU.
func TestTheAdminToggleAndTheControllerBuyOneBoxBetweenThem(t *testing.T) {
	t.Parallel()
	st := testSettingsStore(t)
	fleet := &fakeFleet{Instance: "i-77"}
	api := &offerECS{}
	const offers = "spotA|Spot A|22000|g6.xlarge|4-8|15000-65536|1.57|spot;" + twoOffers
	e := newOfferTestEngine(t, api, fleet, offers, st)
	acceptInterruption(t, st, "image")
	a := newEngineAdminAPI(&manager{store: st}, &engineRegistry{ByKey: map[string]*engineRuntimeState{"image": e}}, st)

	if code, out := adminPut(t, a, "image", `{"mode":"on"}`); code != http.StatusOK {
		t.Fatalf("on = %d (%v) — a box on its way up is not a failed request", code, out)
	}
	if len(fleet.Creates) != 1 {
		t.Fatalf("%d purchases from the toggle, want one", len(fleet.Creates))
	}
	e.Ctrl.Tick(t.Context())
	if len(fleet.Creates) != 1 {
		t.Fatalf("%d purchases after the controller's own tick: %+v", len(fleet.Creates), fleet.Creates)
	}
	if got := offerTrailResults(e); got != "spotA=active" {
		t.Fatalf("offer_trail = %q after both start paths ran, want one row for one demand", got)
	}
}

// --- contract B: what the panel is handed --------------------------------------------------

func TestTheAdminRowCarriesTheOffersTheTrailAndTheOfferOnTheBox(t *testing.T) {
	t.Parallel()
	st := testSettingsStore(t)
	fleet := &fakeFleet{Instance: "i-77"}
	api := &offerECS{}
	const offers = "spotA|Spot A|22000|g6.xlarge|4-8|15000-65536|1.57|spot;" +
		"l4|L4|22000|g6.xlarge|4-8|15000-65536|1.26|od"
	e := newOfferTestEngine(t, api, fleet, offers, st)
	a := newEngineAdminAPI(&manager{store: st}, &engineRegistry{ByKey: map[string]*engineRuntimeState{"image": e}}, st)

	row := a.Row(t.Context(), e)
	offerRows, _ := row["offers"].([]map[string]any)
	if len(offerRows) != 2 || offerRows[0]["buy"] != engineBuySpot || offerRows[1]["buy"] != engineBuyOnDemand {
		t.Fatalf("offers = %v", row["offers"])
	}
	// The ADR 0074 fields ride unchanged beside them: this row is read by a Console that may be
	// older than the CP, and ADR 0077 changes contract B in no way at all.
	for _, k := range []string{"classes", "class", "class_default", "class_is_default"} {
		if _, ok := row[k]; !ok {
			t.Fatalf("%q disappeared from the row: %v", k, row)
		}
	}
	if _, said := row["offer_trail"]; said {
		t.Errorf("a trail was reported before anything was tried: %v", row["offer_trail"])
	}
	if _, said := row["offer"]; said {
		t.Errorf("offer = %v with no box up", row["offer"])
	}
	// What the ADMINISTRATOR accepted, beside what the operator declared. A declared spot row
	// with this false is an offer that exists and will not be bought, and the panel cannot draw
	// that from the offers alone.
	if row["spot_allowed"] != false {
		t.Errorf("spot_allowed = %v before anybody accepted interruption", row["spot_allowed"])
	}

	acceptInterruption(t, st, "image")
	if row := a.Row(t.Context(), e); row["spot_allowed"] != true {
		t.Errorf("spot_allowed = %v after accepting interruption", row["spot_allowed"])
	}
	tickIntoAStart(t, e, st)
	e.Fleet.Invalidate()

	row = a.Row(t.Context(), e)
	trail, _ := row["offer_trail"].([]map[string]any)
	if len(trail) != 1 || trail[0]["id"] != "spotA" || trail[0]["result"] != engineOfferActive {
		t.Fatalf("offer_trail = %v", row["offer_trail"])
	}
	// 🔴 `offer` comes from THE BOX'S OWN TAGS (ADR 0077 decision 8). The service has no strategy
	// to read any more, and the tags were written by the call that paid for the hardware — so the
	// panel answers the same after a CP restart, which is what ADR 0075 decision 11 could not.
	cur, _ := row["offer"].(map[string]any)
	if cur == nil || cur["id"] != "spotA" || cur["buy"] != engineBuySpot {
		t.Fatalf("offer = %v, want the row the box's tags name", row["offer"])
	}
}

// Decision 8's contract with the Console: `{"class": ""}` takes the pin off. It is the only way
// back to automatic, so it cannot be a no-op.
func TestPutClassWithAnEmptyIdUnpins(t *testing.T) {
	t.Parallel()
	st := testSettingsStore(t)
	fleet := &fakeFleet{}
	e := newOfferTestEngine(t, &offerECS{}, fleet, twoOffers, st)
	a := newEngineAdminAPI(&manager{store: st}, &engineRegistry{ByKey: map[string]*engineRuntimeState{"image": e}}, st)

	if code, out := putClass(t, a, `{"class":"l40s"}`); code != http.StatusOK {
		t.Fatalf("pin = %d (%v)", code, out)
	}
	if v, _ := st.GetSetting(t.Context(), engineClassSettingKey("image")); v != "l40s" {
		t.Fatalf("stored = %q", v)
	}
	code, out := putClass(t, a, `{"class":""}`)
	if code != http.StatusOK {
		t.Fatalf("unpin = %d (%v)", code, out)
	}
	if v, _ := st.GetSetting(t.Context(), engineClassSettingKey("image")); v != "" {
		t.Fatalf("stored = %q after unpinning, want nothing", v)
	}
	if out["class_is_default"] != true {
		t.Errorf("class_is_default = %v after unpinning", out["class_is_default"])
	}
	// Neither a pin nor an unpin buys anything: the choice reaches hardware at the next start.
	if fleet.Writes() != 0 {
		t.Errorf("%d EC2 write(s) for a stored choice", fleet.Writes())
	}
}

// --- the second CP pass: what the P1 hardware run found ------------------------------------

// The other half of forgetting the box: the admin toggle calls the start unconditionally on
// `mode=on`, so a press while the engine is ALREADY RUNNING must not begin the walk again. Under
// the fix above the run no longer says "in flight", so this is the guard that stops the second
// purchase — and a second purchase is a second GPU.
func TestAStartOnAnEngineThatIsAlreadyUpBuysNothing(t *testing.T) {
	t.Parallel()
	st := testSettingsStore(t)
	fleet := &fakeFleet{Instance: "i-77"}
	api := &offerECS{}
	e := newOfferTestEngine(t, api, fleet, twoOffers, st)
	a := newEngineAdminAPI(&manager{store: st}, &engineRegistry{ByKey: map[string]*engineRuntimeState{"image": e}}, st)

	tickIntoAStart(t, e, st)
	api.Register("i-77", "engine-image", "g6.xlarge")
	e.ECS.InvalidateBox()
	tickIntoAStart(t, e, st)
	api.Mu.Lock()
	api.Running = 1
	api.Boxes["i-77"] = offerBox{Role: "engine-image", Tasks: 1}
	api.Mu.Unlock()
	e.ECS.Invalidate()

	if code, out := adminPut(t, a, "image", `{"mode":"on"}`); code != http.StatusOK {
		t.Fatalf("on = %d (%v)", code, out)
	}
	if len(fleet.Creates) != 1 {
		t.Fatalf("%d purchases after pressing ON on a running engine, want the one from the start", len(fleet.Creates))
	}
}

// 🔴 A `mode: on` pressed on an engine that is ALREADY RUNNING must not touch the trail.
//
// It never bought a box — the start's own "already asked for" guard holds (P1 hardware run 2
// confirmed that on the deployment) — but the admin toggle presses the start GATE first, and the
// gate's first act is `begin()`, which empties the trail. So the panel lost `offer_trail` for the
// demand it was serving: the operator's own click deleted the answer to "why is it on this box".
//
// The fix is an ordering one, so the positive control has to be about the order: the same press
// on a STOPPED engine does begin a new walk, which is what proves the gate still reaches begin().
func TestModeOnWhileRunningKeepsTheTrail(t *testing.T) {
	t.Parallel()
	st := testSettingsStore(t)
	fleet := &fakeFleet{Instance: "i-77"}
	api := &offerECS{}
	e := newOfferTestEngine(t, api, fleet, twoOffers, st)
	a := newEngineAdminAPI(&manager{store: st}, &engineRegistry{ByKey: map[string]*engineRuntimeState{"image": e}}, st)

	// A start that got its box and its task.
	tickIntoAStart(t, e, st)
	api.Register("i-77", "engine-image", "g6.xlarge")
	e.ECS.InvalidateBox()
	tickIntoAStart(t, e, st)
	api.Mu.Lock()
	api.Running = 1
	api.Boxes["i-77"] = offerBox{Role: "engine-image", Tasks: 1}
	api.Mu.Unlock()
	e.ECS.Invalidate()
	if got := offerTrailResults(e); got != "l4=active" {
		t.Fatalf("trail = %q before the press", got)
	}

	if code, out := adminPut(t, a, "image", `{"mode":"on"}`); code != http.StatusOK {
		t.Fatalf("on = %d (%v)", code, out)
	}

	if got := offerTrailResults(e); got != "l4=active" {
		t.Fatalf("trail = %q after pressing ON on a running engine — the panel lost the walk it is serving", got)
	}
	if row := a.Row(t.Context(), e); row["offer_trail"] == nil {
		t.Errorf("offer_trail is absent from the panel row: %v", row)
	}
	if len(fleet.Creates) != 1 {
		t.Errorf("%d purchases, want the one from the start", len(fleet.Creates))
	}

	// Positive control: the engine is stopped, and the same press DOES begin a new walk. Without
	// this, a gate that had simply stopped calling begin() would pass the assertion above.
	api.Mu.Lock()
	api.Desired, api.Running = 0, 0
	api.Mu.Unlock()
	e.ECS.Invalidate()
	e.Offers.DropBox()
	if ok, why := e.StartGate(t.Context()); !ok {
		t.Fatalf("the gate refused a start on a stopped engine (%s)", why)
	}
	if got := offerTrailResults(e); got != "" {
		t.Fatalf("trail = %q after the gate began a new walk, want it emptied", got)
	}
}
