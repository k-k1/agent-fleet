package enginerun_test

// Which box an engine buys, and who buys it (ADR 0075 P0, rebuilt on ADR 0077 P1). What is
// pinned here is what a reader of the panel — or of the bill — cannot check for themselves:
//
//   - a deployment that declares no offer, or no launch template, never asks EC2 anything. Every
//     claim of that shape carries its positive control, because "the fake was never called" and
//     "the fake cannot be called" look identical;
//   - an ADR 0074 ladder is an all-on-demand offer list, unchanged. That is the whole migration;
//   - one CreateFleet response separates "try the next row" from "this whole purchase option is
//     full" from "this row can never be bought";
//   - 🔴 THE DESIRED COUNT ONLY EVER GOES TO 1 AFTER A BOX HAS REGISTERED. That is the reversal
//     ADR 0077 exists for, and it is asserted twice: on the behaviour and on the tree, because a
//     guard in a function nobody has to go through is decoration;
//   - an `od` offer's overrides carry `Priority` in the declared order, because `prioritized`
//     reads that field and not the order of the list.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginecatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginectl"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginefleet"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginemode"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun/enginetest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// --- the engine under test ---------------------------------------------------------------

func seedOfferModel(t *testing.T, st store.Store, id string, vram int) {
	t.Helper()
	if err := st.PutEngineModel(t.Context(), store.EngineModel{
		Role: "image", ID: id, Kind: "checkpoint", VramMiB: vram, Enabled: true,
	}); err != nil {
		t.Fatalf("seed model: %v", err)
	}
}

func offerIDs(list []engine.Class) string {
	ids := make([]string, 0, len(list))
	for _, c := range list {
		ids = append(ids, c.ID)
	}
	return strings.Join(ids, ",")
}

// --- ADR 0077 done item 1: no offers, no EC2 ----------------------------------------------

// 🔴 ADR 0074 decision 3, which 0075 and 0077 both inherit: a deployment that declares no offer
// must not gain a single EC2 call. The same for one that declares offers and no launch template
// — a CP upgraded before its stack, which has to keep serving. The positive control is the last
// third, because a fake that was never called proves nothing on its own.
func TestADeploymentWithNoOffersNeverAsksEC2ForABox(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)

	t.Run("no offers at all", func(t *testing.T) {
		fleet := &enginetest.Fleet{}
		api := &enginetest.OfferECS{}
		e := enginetest.NewOfferEngine(t, api, fleet, "", st)

		enginetest.TickIntoAStart(t, e, st)

		if fleet.Calls() != 0 {
			t.Errorf("EC2 was called %d time(s) for a role that declares no offer: %+v", fleet.Calls(), fleet.Creates)
		}
		if got := api.DesiredWrites(); len(got) != 1 || got[0] != 1 {
			t.Fatalf("desired writes = %v, want the one plain start", got)
		}
		// One DescribeServices — the controller's own look — and no container-instance walk:
		// a role with no box of its own has nothing to recognise on the cluster.
		if api.Lists != 0 {
			t.Errorf("the cluster was walked %d time(s) for a role that owns no box", api.Lists)
		}
	})

	t.Run("offers but no launch template", func(t *testing.T) {
		fleet := &enginetest.Fleet{}
		api := &enginetest.OfferECS{}
		e := enginetest.NewOfferEngineWith(t, api, fleet, enginetest.TwoOffers, "", st)

		enginetest.TickIntoAStart(t, e, st)

		if fleet.Calls() != 0 {
			t.Errorf("EC2 was called %d time(s) for a role with no launch template", fleet.Calls())
		}
		if got := api.DesiredWrites(); len(got) != 1 || got[0] != 1 {
			t.Fatalf("desired writes = %v — a CP upgraded before its stack still starts its engine", got)
		}
	})

	t.Run("positive control: one offer and a template, and the box is bought", func(t *testing.T) {
		fleet := &enginetest.Fleet{}
		api := &enginetest.OfferECS{}
		e := enginetest.NewOfferEngine(t, api, fleet, "l4|L4|21000|g6.xlarge|4-8|15000-65536|1.26|od", st)

		enginetest.TickIntoAStart(t, e, st)

		if len(fleet.Creates) != 1 {
			t.Fatalf("%d CreateFleet call(s) with one offer declared — the two cases above prove nothing", len(fleet.Creates))
		}
		if got := api.DesiredWrites(); len(got) != 0 {
			t.Fatalf("desired writes = %v before the box registered", got)
		}
	})
}

// The hooks are the whole mechanism, so "inert" has to mean they are not there.
func TestWireOffersAttachesNothingWithoutAnOfferOrATemplate(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	for _, tc := range []struct{ name, offers, template string }{
		{"no offers", "", "lt-image"},
		{"no launch template", enginetest.TwoOffers, ""},
	} {
		e := enginetest.NewOfferEngineWith(t, &enginetest.OfferECS{}, &enginetest.Fleet{}, tc.offers, tc.template, st)
		if e.Fleet != nil || e.Ctrl.StartGate != nil || e.Ctrl.StartWith != nil || e.Ctrl.BoxStep != nil {
			t.Fatalf("%s: hooks attached: fleet=%v gate=%v start=%v box=%v",
				tc.name, e.Fleet != nil, e.Ctrl.StartGate != nil, e.Ctrl.StartWith != nil, e.Ctrl.BoxStep != nil)
		}
	}
	// Positive control: one row and a template, and all of them are wired.
	e := enginetest.NewOfferEngine(t, &enginetest.OfferECS{}, &enginetest.Fleet{}, "l4|L4|21000|g6.xlarge|4-8|15000-65536", st)
	if e.Fleet == nil || e.Ctrl.StartGate == nil || e.Ctrl.StartWith == nil || e.Ctrl.BoxStep == nil {
		t.Fatal("a declared offer with a launch template left a hook unattached")
	}
}

// The engine is `draining` for as long as EC2 has the box, whatever the cluster says: that is the
// fleet's answer, and WireOffers is what hands it to the ECS side.
func TestWireOffersLetsEC2SayTheEngineIsDraining(t *testing.T) {
	t.Parallel()
	fleet := &enginetest.Fleet{}
	e := enginetest.NewOfferEngine(t, &enginetest.OfferECS{}, fleet, "l4|L4|21000|g6.xlarge|4-8|15000-65536", enginetest.SettingsStore(t))
	if v, err := e.ECS.View(t.Context()); err != nil || v.State != "stopped" {
		t.Fatalf("no box: state = %q, %v, want stopped", v.State, err)
	}
	fleet.AddForeignBox("i-1", enginefleet.BoxRole(e.Def))
	e.Fleet.Invalidate()
	e.ECS.Invalidate()
	if v, err := e.ECS.View(t.Context()); err != nil || v.State != "draining" {
		t.Errorf("a box of ours still in EC2: state = %q, %v, want draining", v.State, err)
	}
}

// --- the offer list itself ----------------------------------------------------------------

// The existing `<role>InstanceClasses` string, character for character, is a list of on-demand
// offers. This is the entire migration story (ADR 0075), and it is what lets a stack move a
// ladder to `offers` without an edit.
func TestAnInstanceClassLadderReadsAsAllOnDemandOffers(t *testing.T) {
	t.Parallel()
	const ladder = "l4|L4 24GB (g6.xlarge)|22000|g6.xlarge,g5.xlarge|4-8|15000-65536|1.26;" +
		"l40s|L40S 48GB (g6e.xlarge)|44000|g6e.xlarge|4-8|30000-65536|2.91"
	d := engine.Def{Classes: ladder}
	if d.OffersSpec() != ladder {
		t.Fatalf("offersSpec = %q, want the ladder verbatim", d.OffersSpec())
	}
	list := engine.ParseClasses(d.OffersSpec())
	if len(list) != 2 {
		t.Fatalf("parsed %d offers", len(list))
	}
	for _, c := range list {
		if c.BuyOption() != engine.BuyOnDemand {
			t.Errorf("offer %s reads as %q, want on-demand", c.ID, c.BuyOption())
		}
	}
	// And `offers` wins where both are declared.
	both := engine.Def{Classes: ladder, Offers: "spot|S|22000|g6.xlarge|4-8|15000-65536|1.57|spot"}
	if got := engine.ParseClasses(both.OffersSpec()); len(got) != 1 || got[0].BuyOption() != engine.BuySpot {
		t.Fatalf("offers = %+v, want the declared list to win", got)
	}
}

func TestParseEngineOffersReadsTheBuyColumn(t *testing.T) {
	t.Parallel()
	list := engine.ParseClasses(
		"a|A|22000|g6.xlarge|4-8|15000-65536|1.26|spot;" +
			"b|B|22000|g6.xlarge|4-8|15000-65536|1.26|OD;" +
			"c|C|22000|g6.xlarge|4-8|15000-65536|1.26|;" +
			"d|D|22000|g6.xlarge|4-8|15000-65536|1.26|sport")
	if len(list) != 3 {
		t.Fatalf("parsed %d offers, want the misspelt one dropped: %s", len(list), offerIDs(list))
	}
	if list[0].BuyOption() != engine.BuySpot || list[1].BuyOption() != engine.BuyOnDemand || list[2].BuyOption() != engine.BuyOnDemand {
		t.Fatalf("buy column = %s/%s/%s", list[0].BuyOption(), list[1].BuyOption(), list[2].BuyOption())
	}
}

const spotAndOdOffers = "spot|Spot|22000|g6.xlarge|4-8|15000-65536|0.57|spot;" +
	"od|OD|22000|g6.xlarge|4-8|15000-65536|1.17|od"

// ADR 0077 decision 9 amended: a `spot` offer is bought where an administrator ACCEPTED
// INTERRUPTION, and nowhere else. This is the automatic path — no pin — which is the one a gate
// on the panel's picker would never have covered.
func TestASpotOfferIsACandidateOnlyWhereInterruptionIsAccepted(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	e := enginetest.NewOfferEngine(t, &enginetest.OfferECS{}, &enginetest.Fleet{}, spotAndOdOffers, st)

	if got := offerIDs(e.CandidateOffers(t.Context())); got != "od" {
		t.Fatalf("candidates = %q, want the spot row left out until somebody accepts interruption", got)
	}
	enginetest.AcceptInterruption(t, st, "image")
	if got := offerIDs(e.CandidateOffers(t.Context())); got != "spot,od" {
		t.Fatalf("candidates with interruption accepted = %q, want both in declaration order", got)
	}
	// And the way back: the tick is the only thing that changed, so it is the only thing that
	// may change the answer.
	if err := st.SetSetting(t.Context(), engine.SpotSettingKey("image"), ""); err != nil {
		t.Fatalf("withdraw: %v", err)
	}
	if got := offerIDs(e.CandidateOffers(t.Context())); got != "od" {
		t.Fatalf("candidates after withdrawing = %q, want the spot row left out again", got)
	}
}

// A pin is an explicit intent and still does not buy an interruptible box without the tick. It
// falls back to AUTOMATIC — the same reading as a pin naming an offer nobody declares any more —
// because the pin cannot be honoured and an engine that refuses to start is not what "I have not
// accepted interruption" asked for.
func TestAPinnedSpotOfferIsNotBoughtWithoutConsent(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	e := enginetest.NewOfferEngine(t, &enginetest.OfferECS{}, &enginetest.Fleet{}, spotAndOdOffers, st)
	if err := st.SetSetting(t.Context(), engine.ClassSettingKey("image"), "spot"); err != nil {
		t.Fatalf("pin: %v", err)
	}

	if got := offerIDs(e.CandidateOffers(t.Context())); got != "od" {
		t.Fatalf("candidates = %q, want the pin ignored and the on-demand offer chosen automatically", got)
	}
	// Positive control: with interruption accepted the very same pin IS honoured, and alone —
	// so the assertion above is about consent and not about a pin that stopped working.
	enginetest.AcceptInterruption(t, st, "image")
	if got := offerIDs(e.CandidateOffers(t.Context())); got != "spot" {
		t.Fatalf("pinned candidates = %q, want the pinned spot offer alone", got)
	}
}

// The role the amendment is FOR. ADR 0075 decision 9 and ADR 0077 decision 9 refused a `spot`
// row for the chat role at parse time; it is declarable now, and the consent is what decides.
func TestTheChatRoleMayDeclareASpotOfferAndBuysItOnlyWithConsent(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	d := engine.Def{
		Key: "llm", API: engine.APIChat, Service: "af-llm",
		LaunchTemplate: "lt-llm", Offers: spotAndOdOffers,
	}
	e := &enginerun.State{Def: d, Classes: engine.ParseClasses(d.OffersSpec())}
	e.Settings = st
	e.Catalog = enginecatalog.New(st, "llm")
	e.WireOffers(enginefleet.New(&enginetest.Fleet{}, "llm", "cluster", "lt-llm", []string{"subnet-a"}))

	if got := offerIDs(e.ClassList()); got != "spot,od" {
		t.Fatalf("llm offers = %q, want the spot row to survive the table: it is declarable now", got)
	}
	if got := offerIDs(e.CandidateOffers(t.Context())); got != "od" {
		t.Fatalf("llm candidates = %q, want on-demand only until interruption is accepted", got)
	}
	enginetest.AcceptInterruption(t, st, "llm")
	if got := offerIDs(e.CandidateOffers(t.Context())); got != "spot,od" {
		t.Fatalf("llm candidates with interruption accepted = %q, want both", got)
	}
}

// Decision 2: an offer smaller than the largest enabled model is not a candidate.
func TestOffersAreFilteredByWhatTheModelsNeed(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	e := enginetest.NewOfferEngine(t, &enginetest.OfferECS{}, &enginetest.Fleet{}, enginetest.TwoOffers, st)
	if got := offerIDs(e.CandidateOffers(t.Context())); got != "l4,l40s" {
		t.Fatalf("candidates with no model = %q, want both in declaration order", got)
	}
	seedOfferModel(t, st, "big", 30000)
	e.Catalog.Invalidate()
	if got := offerIDs(e.CandidateOffers(t.Context())); got != "l40s" {
		t.Fatalf("candidates = %q, want the 22 GB offer dropped for a 30 GB model", got)
	}
}

// Decision 2's refusal: every offer is smaller than the model, so there is no box to buy and the
// engine does not start on the biggest one either.
func TestNoCandidateMeansNoStart(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	fleet := &enginetest.Fleet{}
	api := &enginetest.OfferECS{}
	e := enginetest.NewOfferEngine(t, api, fleet, enginetest.TwoOffers, st)
	seedOfferModel(t, st, "huge", 90000)
	e.Catalog.Invalidate()

	ok, why := e.StartGate(t.Context())
	if ok || why != enginectl.ReasonNoOffer {
		t.Fatalf("gate = %v %q, want the start refused because no offer holds 90000 MiB", ok, why)
	}
	enginetest.TickIntoAStart(t, e, st)
	if len(fleet.Creates) != 0 || len(api.Updates) != 0 {
		t.Fatalf("the engine was started anyway: %d purchase(s), %d update(s)", len(fleet.Creates), len(api.Updates))
	}

	// Positive control: a model that fits, and the same engine starts on the offer that holds it.
	seedOfferModel(t, st, "huge", 30000)
	e.Catalog.Invalidate()
	if ok, why := e.StartGate(t.Context()); !ok {
		t.Fatalf("gate still refusing with a model that fits (%s)", why)
	}
}

func TestAPinnedOfferDoesNotFallThroughAndUnpinningRestoresTheChoice(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	e := enginetest.NewOfferEngine(t, &enginetest.OfferECS{}, &enginetest.Fleet{}, enginetest.TwoOffers, st)

	if err := st.SetSetting(t.Context(), engine.ClassSettingKey("image"), "l40s"); err != nil {
		t.Fatalf("pin: %v", err)
	}
	if got := offerIDs(e.CandidateOffers(t.Context())); got != "l40s" {
		t.Fatalf("a pinned offer left %q as candidates, want it alone — a pin does not fall through", got)
	}
	// Even a pin that is too small for the models stays: an explicit intent is not overruled
	// (the panel warns; ADR 0074 decision 6 does not refuse).
	seedOfferModel(t, st, "big", 30000)
	e.Catalog.Invalidate()
	if got := offerIDs(e.CandidateOffers(t.Context())); got != "l40s" {
		t.Fatalf("candidates = %q", got)
	}
	if err := st.SetSetting(t.Context(), engine.ClassSettingKey("image"), ""); err != nil {
		t.Fatalf("unpin: %v", err)
	}
	if got := offerIDs(e.CandidateOffers(t.Context())); got != "l40s" {
		t.Fatalf("unpinned candidates = %q, want the filtered list", got)
	}
}

// --- ADR 0077 done item 6: the request one offer becomes ----------------------------------

// ⚠️ `prioritized` reads each override's OWN `Priority` field, not the order of the list. An
// implementation that relied on the order would be correct on the page and wrong on the invoice —
// EC2 would spread across the types instead of preferring the cheapest declared one — and nothing
// but the bill would ever say so.
func TestAnOnDemandOfferWritesPriorityInTheDeclaredOrder(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	fleet := &enginetest.Fleet{}
	e := enginetest.NewOfferEngine(t, &enginetest.OfferECS{}, fleet,
		"l4|L4|22000|g6.xlarge,g5.xlarge|4-8|15000-65536|1.26|od", st)

	enginetest.TickIntoAStart(t, e, st)

	if len(fleet.Creates) != 1 {
		t.Fatalf("%d CreateFleet call(s), want one per offer row", len(fleet.Creates))
	}
	in := fleet.Creates[0]
	if in.Type != ec2types.FleetTypeInstant {
		t.Errorf("fleet type = %q, want instant: everything else is asynchronous", in.Type)
	}
	if aws.ToInt32(in.TargetCapacitySpecification.TotalTargetCapacity) != 1 {
		t.Errorf("target capacity = %v, want exactly one box", in.TargetCapacitySpecification.TotalTargetCapacity)
	}
	if in.TargetCapacitySpecification.DefaultTargetCapacityType != ec2types.DefaultTargetCapacityTypeOnDemand {
		t.Errorf("capacity type = %q", in.TargetCapacitySpecification.DefaultTargetCapacityType)
	}
	if in.OnDemandOptions == nil || in.OnDemandOptions.AllocationStrategy != ec2types.FleetOnDemandAllocationStrategyPrioritized {
		t.Fatalf("on-demand options = %+v, want prioritized", in.OnDemandOptions)
	}
	// Two types × two subnets, in the declared order, each carrying its own priority.
	var got []string
	for _, o := range in.LaunchTemplateConfigs[0].Overrides {
		if o.Priority == nil {
			t.Fatalf("override %s/%s carries no Priority — `prioritized` would ignore the declaration",
				o.InstanceType, aws.ToString(o.SubnetId))
		}
		got = append(got, fmt.Sprintf("%s/%s#%g", o.InstanceType, aws.ToString(o.SubnetId), *o.Priority))
	}
	want := "g6.xlarge/subnet-a#1 g6.xlarge/subnet-b#2 g5.xlarge/subnet-a#3 g5.xlarge/subnet-b#4"
	if strings.Join(got, " ") != want {
		t.Errorf("overrides = %q,\n want %q", strings.Join(got, " "), want)
	}
	if got := aws.ToString(in.LaunchTemplateConfigs[0].LaunchTemplateSpecification.LaunchTemplateId); got != "lt-image" {
		t.Errorf("launch template = %q", got)
	}
	if got := aws.ToString(in.LaunchTemplateConfigs[0].LaunchTemplateSpecification.Version); got != "$Latest" {
		t.Errorf("template version = %q, want $Latest — CloudFormation owns the template", got)
	}
}

// The Spot half of the same request, and the tags that make the box findable afterwards.
func TestASpotOfferAsksForPriceCapacityOptimizedAndTagsTheBox(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	fleet := &enginetest.Fleet{}
	e := enginetest.NewOfferEngine(t, &enginetest.OfferECS{}, fleet,
		"spot3|Spot|22000|g6.xlarge,g5.xlarge,g6.2xlarge|4-8|15000-65536|1.57|spot", st)
	enginetest.AcceptInterruption(t, st, "image")

	enginetest.TickIntoAStart(t, e, st)

	in := fleet.Creates[0]
	if in.TargetCapacitySpecification.DefaultTargetCapacityType != ec2types.DefaultTargetCapacityTypeSpot {
		t.Errorf("capacity type = %q, want spot", in.TargetCapacitySpecification.DefaultTargetCapacityType)
	}
	if in.SpotOptions == nil || in.SpotOptions.AllocationStrategy != ec2types.SpotAllocationStrategyPriceCapacityOptimized {
		// ADR 0075 run 3 bought a g6e.xlarge from a three-type Spot row because Managed Instances
		// has no allocation strategy at all. This is the field that fixes it.
		t.Fatalf("spot options = %+v, want price-capacity-optimized", in.SpotOptions)
	}
	if in.OnDemandOptions != nil {
		t.Errorf("a spot row carried on-demand options: %+v", in.OnDemandOptions)
	}
	for _, o := range in.LaunchTemplateConfigs[0].Overrides {
		if o.Priority != nil {
			t.Errorf("a spot override carries Priority %v — the allocation strategy chooses here", *o.Priority)
			break
		}
	}
	// 🔴 The tags are what lets a restarted CP find this box at all (ADR 0045 decision 29). They
	// go on at launch AND are written again afterwards: a box whose tags did not land is a GPU
	// nothing can enumerate.
	tags := fleet.TagsOf("i-1")
	for k, want := range map[string]string{
		"af-pool": "cluster", "af-role": "engine-image",
		"af-engine-offer": "spot3", "af-engine-buy": "spot", "af-managed-by": "agent-fleet",
	} {
		if tags[k] != want {
			t.Errorf("tag %s = %q, want %q", k, tags[k], want)
		}
	}
	// 🔴 And they arrive with the PURCHASE: `TagSpecifications` merges with the launch
	// template's own tags (measured, ADR 0077 P0), so there is no second call to lose.
	if len(fleet.Creates[0].TagSpecifications) != 1 ||
		fleet.Creates[0].TagSpecifications[0].ResourceType != ec2types.ResourceTypeInstance {
		t.Errorf("tag specifications = %+v, want one for the instance", fleet.Creates[0].TagSpecifications)
	}
}

// The audit line a purchase writes names the literal type EC2 Fleet bought and the row's
// declared price, not just the offer id — a row widened to several types (like the spot3 row
// above) cannot otherwise say which of them actually landed, or what it was expected to cost, to
// anyone reading the ledger later (internal/enginerun/offer.go's noteOffer).
func TestAPurchaseAuditsTheInstanceTypeAndPrice(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	fleet := &enginetest.Fleet{}
	e := enginetest.NewOfferEngine(t, &enginetest.OfferECS{}, fleet,
		"spot3|Spot|22000|g6.xlarge,g5.xlarge,g6.2xlarge|4-8|15000-65536|1.57|spot", st)
	enginetest.AcceptInterruption(t, st, "image")

	enginetest.TickIntoAStart(t, e, st)

	rows, err := st.ListAuditByTenant(context.Background(), "", 10)
	if err != nil {
		t.Fatalf("ListAuditByTenant: %v", err)
	}
	var found *store.AuditLog
	for i := range rows {
		if rows[i].Action == "engine.image.offer" && rows[i].Target == "spot3" {
			found = &rows[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("no engine.image.offer audit row for spot3 among %d rows", len(rows))
	}
	// The fake always launches the FIRST declared type (it does not simulate EC2's own choice
	// among several) — what this test pins is that whatever CreateFleet answered with reaches
	// the ledger, not which type a real price-capacity-optimized purchase would pick.
	for _, want := range []string{"buy=spot", "instance=i-1", "type=g6.xlarge", "price=1.57"} {
		if !strings.Contains(found.Detail, want) {
			t.Errorf("audit detail = %q, want it to contain %q", found.Detail, want)
		}
	}
}

// --- ADR 0077 done item 2: the failure-code table (internal/enginefleet) -------------------

// The table where it matters: what the walk does with it.
func TestTheWalkBranchesOnTheFailureCode(t *testing.T) {
	t.Parallel()
	// A Spot row, a second Spot row, and an on-demand one — the shape that makes "skip the rest
	// of this purchase option" different from "take the next row".
	const offers = "spotA|Spot A|22000|g6.xlarge|4-8|15000-65536|1.57|spot;" +
		"spotB|Spot B|22000|g5.xlarge|4-8|15000-65536|1.57|spot;" +
		"l4|L4|22000|g6.xlarge|4-8|15000-65536|1.26|od"

	t.Run("no stock takes the very next row", func(t *testing.T) {
		st := enginetest.SettingsStore(t)
		fleet := &enginetest.Fleet{Answers: []enginetest.FleetAnswer{
			{Codes: []string{"InsufficientInstanceCapacity"}}, {Instance: "i-9"},
		}}
		e := enginetest.NewOfferEngine(t, &enginetest.OfferECS{}, fleet, offers, st)
		enginetest.AcceptInterruption(t, st, "image")
		enginetest.TickIntoAStart(t, e, st)

		if got := enginetest.OfferTrail(e); got != "spotA=insufficient,spotB=active" {
			t.Fatalf("trail = %q, want the very next row tried", got)
		}
		if len(fleet.Creates) != 2 {
			t.Fatalf("%d purchases, want one per row tried", len(fleet.Creates))
		}
	})

	t.Run("a quota skips the rest of that purchase option", func(t *testing.T) {
		st := enginetest.SettingsStore(t)
		fleet := &enginetest.Fleet{Answers: []enginetest.FleetAnswer{
			{Codes: []string{"MaxSpotInstanceCountExceeded"}}, {Instance: "i-9"},
		}}
		e := enginetest.NewOfferEngine(t, &enginetest.OfferECS{}, fleet, offers, st)
		enginetest.AcceptInterruption(t, st, "image")
		enginetest.TickIntoAStart(t, e, st)

		// spotB is never asked for: the two quotas are separate, so another Spot row hits the
		// same wall, and asking would be a call that cannot succeed.
		if got := enginetest.OfferTrail(e); got != "spotA=quota,l4=active" {
			t.Fatalf("trail = %q, want the second Spot row skipped entirely", got)
		}
		cur, _ := e.Offers.Current()
		if cur.BuyOption() != engine.BuyOnDemand {
			t.Fatalf("moved to a %s offer after a quota error", cur.BuyOption())
		}
		if len(fleet.Creates) != 2 {
			t.Fatalf("%d purchases, want spotB not to have been asked for at all", len(fleet.Creates))
		}
	})

	t.Run("a type EC2 refuses is unusable, and the walk steps over it", func(t *testing.T) {
		st := enginetest.SettingsStore(t)
		fleet := &enginetest.Fleet{Answers: []enginetest.FleetAnswer{
			{Codes: []string{"InvalidFleetConfiguration"}}, {Instance: "i-9"},
		}}
		e := enginetest.NewOfferEngine(t, &enginetest.OfferECS{}, fleet, offers, st)
		enginetest.AcceptInterruption(t, st, "image")
		enginetest.TickIntoAStart(t, e, st)

		// 🔴 `unusable` rather than a failure of the whole start: under ADR 0075 a misspelt type
		// was refused by UpdateCapacityProvider, the CP logged it and started anyway, and the
		// provider still held the PREVIOUS offer's requirements when the box was bought.
		if got := enginetest.OfferTrail(e); got != "spotA=unusable,spotB=active" {
			t.Fatalf("trail = %q, want the refused row recorded rather than silently skipped", got)
		}
	})

	// 🔴 The failure that looks exactly like "there was no stock" and is not (measured, ADR 0077
	// P0): a missing `iam:PassRole` comes back as `UnauthorizedOperation` INSIDE a 200 response,
	// in `Errors[]`, where every capacity answer also lives. Read as "next", it would walk the
	// whole offer list against a deployment that cannot launch anything — once per demand, for
	// ever, with a log line per row and nothing naming the grant.
	t.Run("a missing grant stops the walk instead of spending it", func(t *testing.T) {
		st := enginetest.SettingsStore(t)
		fleet := &enginetest.Fleet{Answers: []enginetest.FleetAnswer{{Codes: []string{"UnauthorizedOperation"}}}}
		api := &enginetest.OfferECS{}
		e := enginetest.NewOfferEngine(t, api, fleet, offers, st)
		enginetest.AcceptInterruption(t, st, "image")
		enginetest.TickIntoAStart(t, e, st)

		if len(fleet.Creates) != 1 {
			t.Fatalf("%d purchases, want the walk abandoned after the first refusal", len(fleet.Creates))
		}
		if got := enginetest.OfferTrail(e); got != "spotA=unusable" {
			t.Fatalf("trail = %q, want the one row it got to", got)
		}
		// Still ONE failed start, so the cooldown holds the next demand off rather than a busy
		// loop asking the same impossible question.
		failures, _ := e.Ctrl.FailureStreak()
		if failures != 1 {
			t.Fatalf("failures = %d after a refusal, want 1", failures)
		}
		// Positive control: the identical fixture answering "no stock" instead DOES walk on.
		st2 := enginetest.SettingsStore(t)
		fleet2 := &enginetest.Fleet{Answers: []enginetest.FleetAnswer{{Codes: []string{"InsufficientInstanceCapacity"}}}}
		e2 := enginetest.NewOfferEngine(t, &enginetest.OfferECS{}, fleet2, offers, st2)
		enginetest.AcceptInterruption(t, st2, "image")
		enginetest.TickIntoAStart(t, e2, st2)
		if len(fleet2.Creates) < 2 {
			t.Fatalf("%d purchases for a capacity failure — the assertion above is about the code, not about the walk stopping", len(fleet2.Creates))
		}
	})

	// The top-level spelling of the same fact: P0 measured `SsmAccessDenied` coming back as the
	// call's own error when the role cannot resolve the AMI parameter.
	t.Run("a denied call stops the walk too", func(t *testing.T) {
		st := enginetest.SettingsStore(t)
		fleet := &enginetest.Fleet{CreateErr: fmt.Errorf("SsmAccessDenied: User is not authorized to perform ssm:GetParameters")}
		e := enginetest.NewOfferEngine(t, &enginetest.OfferECS{}, fleet, offers, st)
		enginetest.AcceptInterruption(t, st, "image")
		enginetest.TickIntoAStart(t, e, st)
		if len(fleet.Creates) != 1 {
			t.Fatalf("%d purchases, want the walk abandoned after the first denial", len(fleet.Creates))
		}
	})

	t.Run("going round the whole list is one failed start", func(t *testing.T) {
		st := enginetest.SettingsStore(t)
		fleet := &enginetest.Fleet{Answers: []enginetest.FleetAnswer{{Codes: []string{"InsufficientInstanceCapacity"}}}}
		api := &enginetest.OfferECS{}
		e := enginetest.NewOfferEngine(t, api, fleet, offers, st)
		enginetest.AcceptInterruption(t, st, "image")
		enginetest.TickIntoAStart(t, e, st)

		if got := enginetest.OfferTrail(e); got != "spotA=insufficient,spotB=insufficient,l4=insufficient" {
			t.Fatalf("trail = %q", got)
		}
		// One failure, not three: the cooldown doubles per consecutive failure, and counting per
		// offer would take a three-row list to the four-hour cooldown three times as fast.
		failures, _ := e.Ctrl.FailureStreak()
		if failures != 1 {
			t.Fatalf("failures = %d after the list was spent, want exactly 1", failures)
		}
		if got := api.DesiredWrites(); len(got) != 0 {
			t.Errorf("desired writes = %v after a start that bought nothing", got)
		}
	})
}

// --- ADR 0077 done item 3: desired 1 only after the box registered -------------------------

// 🔴 The reversal this whole ADR is for, as a NEGATIVE claim: there is no route that asks ECS for
// a task before the box is in the cluster. Under ADR 0075 the desired count was what sent ECS
// shopping, and everything the three hardware rounds found lives in that gap — two boxes bought,
// one offer's echo read as the next offer's answer, a start that waited 2 m 35 s for a
// deployment to settle.
//
// The positive control is at the end: the identical fixture with the box registered writes the
// count immediately. Removing the `registered()` guard in StartOnOffer makes the first half fail.
func TestTheDesiredCountOnlyFollowsARegisteredBox(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	fleet := &enginetest.Fleet{Instance: "i-77"}
	api := &enginetest.OfferECS{}
	e := enginetest.NewOfferEngine(t, api, fleet, enginetest.TwoOffers, st)

	// Several ticks with the box bought and NOT registered — the seconds a real box spends
	// booting (21 s measured, ADR 0045 decision 22).
	for range 3 {
		enginetest.TickIntoAStart(t, e, st)
	}
	if len(fleet.Creates) != 1 {
		t.Fatalf("%d purchases for one start, want exactly one — every extra one is a GPU", len(fleet.Creates))
	}
	if got := api.DesiredWrites(); len(got) != 0 {
		t.Fatalf("desired writes = %v while no box had registered; that is a task ECS would have to place itself", got)
	}
	if !e.Offers.StartInFlight() {
		t.Fatal("the run does not know a box is on its way; a second start path would buy another")
	}

	// The box boots and joins the cluster. Positive control for everything above: the same tick
	// now writes the count.
	api.Register("i-77", "engine-image", "g6.xlarge")
	e.ECS.InvalidateBox()
	enginetest.TickIntoAStart(t, e, st)
	if got := api.DesiredWrites(); len(got) != 1 || got[0] != 1 {
		t.Fatalf("desired writes = %v once the box registered, want one write of 1", got)
	}
	if len(fleet.Creates) != 1 {
		t.Errorf("%d purchases in total, want the one", len(fleet.Creates))
	}
	// The write carries the desired count and NOTHING else: no strategy to replace a running
	// task with, and no forced deployment (ADR 0077 decision 2).
	last := api.Updates[len(api.Updates)-1]
	if len(last.CapacityProviderStrategy) != 0 || last.ForceNewDeployment {
		t.Errorf("the start wrote %+v, want the desired count alone", last)
	}
}

// A box that is registered but whose agent is NOT connected is not a box ECS will place on. The
// slot pool waits for exactly this pair (ACTIVE and agentConnected), and asking for the task a
// moment early is a task that sits PENDING.
func TestABoxIsNotReadyUntilItsAgentIsConnected(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	fleet := &enginetest.Fleet{Instance: "i-77"}
	api := &enginetest.OfferECS{Boxes: map[string]enginetest.OfferBox{"i-77": {Role: "engine-image", Disconnected: true}}}
	e := enginetest.NewOfferEngine(t, api, fleet, enginetest.TwoOffers, st)

	enginetest.TickIntoAStart(t, e, st)
	enginetest.TickIntoAStart(t, e, st)
	if got := api.DesiredWrites(); len(got) != 0 {
		t.Fatalf("desired writes = %v while the box's agent was disconnected", got)
	}
	// Positive control: the agent connects and the next tick writes the count.
	api.Register("i-77", "engine-image", "")
	e.ECS.InvalidateBox()
	enginetest.TickIntoAStart(t, e, st)
	if got := api.DesiredWrites(); len(got) != 1 {
		t.Fatalf("desired writes = %v once the agent connected", got)
	}
}

// --- the registration ceiling ------------------------------------------------------------

// The budget's whole remaining meaning (ADR 0077 decision 1): a box that never joins the cluster
// is terminated — it is ours and it is billing — and the next offer is tried. Under ADR 0075 this
// clock timed "can this provider produce a box", which the purchase call now answers outright.
func TestABoxThatNeverRegistersIsEndedAndTheNextOfferTried(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	fleet := &enginetest.Fleet{}
	api := &enginetest.OfferECS{}
	e := enginetest.NewOfferEngine(t, api, fleet, enginetest.TwoOffers, st)
	clk := time.Now()
	e.Offers.SetClock(func() time.Time { return clk })

	enginetest.TickIntoAStart(t, e, st)
	if len(fleet.Creates) != 1 || len(fleet.Terminated) != 0 {
		t.Fatalf("after the first tick: %d purchase(s), %d terminate(s)", len(fleet.Creates), len(fleet.Terminated))
	}
	// Inside the ceiling, nothing moves.
	clk = clk.Add(engine.OfferBudgetDefault - time.Second)
	enginetest.TickIntoAStart(t, e, st)
	if len(fleet.Creates) != 1 {
		t.Fatalf("the walk moved on after %s, inside the ceiling", engine.OfferBudgetDefault-time.Second)
	}
	// Past it: the box goes, and the next offer is bought.
	clk = clk.Add(2 * time.Second)
	enginetest.TickIntoAStart(t, e, st)
	if len(fleet.Terminated) != 1 || fleet.Terminated[0] != "i-1" {
		t.Fatalf("terminated = %v, want the box that never registered", fleet.Terminated)
	}
	if got := enginetest.OfferTrail(e); got != "l4=budget,l40s=active" {
		t.Fatalf("trail = %q", got)
	}
	if got := api.DesiredWrites(); len(got) != 0 {
		t.Errorf("desired writes = %v — no box ever registered", got)
	}
}

// --- ADR 0077 decision 5: the box leaves when the service does -----------------------------

func TestTheBoxIsEndedOnceTheServiceIsStoppedAndEmpty(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	fleet := &enginetest.Fleet{Instance: "i-77"}
	api := &enginetest.OfferECS{}
	e := enginetest.NewOfferEngine(t, api, fleet, enginetest.TwoOffers, st)

	// Start, register, and let the task come up.
	enginetest.TickIntoAStart(t, e, st)
	api.Register("i-77", "engine-image", "g6.xlarge")
	e.ECS.InvalidateBox()
	enginetest.TickIntoAStart(t, e, st)
	api.Mu.Lock()
	api.Running, api.Boxes["i-77"] = 1, enginetest.OfferBox{Role: "engine-image", Tasks: 1}
	api.Mu.Unlock()
	e.ECS.InvalidateBox()
	e.Fleet.Invalidate()

	// A running engine's box is never swept, whatever the tick sees.
	e.SweepBoxes(t.Context(), enginectl.ServiceView{State: "running", Desired: 1, Running: 1})
	if len(fleet.Terminated) != 0 {
		t.Fatalf("the box of a RUNNING engine was terminated: %v", fleet.Terminated)
	}

	// The idle window closes: desired 0, and the task goes.
	api.Mu.Lock()
	api.Desired, api.Running = 0, 0
	api.Boxes["i-77"] = enginetest.OfferBox{Role: "engine-image"}
	api.Mu.Unlock()
	e.ECS.InvalidateBox()
	e.Offers.DropBox() // the start is over; this is what the desired-count write leaves behind

	e.SweepBoxes(t.Context(), enginectl.ServiceView{State: "stopped"})

	// 🔴 Out of the cluster FIRST, then out of EC2 (ADR 0045 decision 3-2): a terminated instance
	// stays registered as ACTIVE with no agent, and a ghost that looks ACTIVE still satisfies
	// placement constraints.
	if len(api.Deregistered) != 1 || api.Deregistered[0] != "i-77" {
		t.Fatalf("deregistered = %v, want the container instance taken out first", api.Deregistered)
	}
	if len(fleet.Terminated) != 1 || fleet.Terminated[0] != "i-77" {
		t.Fatalf("terminated = %v, want the box ended once nothing is running on it", fleet.Terminated)
	}
}

// Direction (b) of the same sweep: ECS keeps a container instance whose EC2 instance is gone, and
// the slot pool's own ghost sweep no longer sees an engine box (decision 3). A ghost that looks
// ACTIVE still satisfies placement constraints, so the next task is aimed at a box that is not
// there.
func TestAGhostContainerInstanceIsDeregistered(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	fleet := &enginetest.Fleet{}
	api := &enginetest.OfferECS{Boxes: map[string]enginetest.OfferBox{"i-gone": {Role: "engine-image"}}}
	e := enginetest.NewOfferEngine(t, api, fleet, enginetest.TwoOffers, st)

	e.SweepBoxes(t.Context(), enginectl.ServiceView{State: "stopped"})
	if len(api.Deregistered) != 1 || api.Deregistered[0] != "i-gone" {
		t.Fatalf("deregistered = %v, want the ghost taken out of the cluster", api.Deregistered)
	}
	if len(fleet.Terminated) != 0 {
		t.Errorf("an instance that does not exist was terminated: %v", fleet.Terminated)
	}

	// Positive control: a container instance whose EC2 instance IS there, with the engine's task
	// on it, is left alone.
	fleet.AddForeignBox("i-live", "engine-image")
	api.Mu.Lock()
	api.Boxes["i-live"] = enginetest.OfferBox{Role: "engine-image", Tasks: 1}
	api.Mu.Unlock()
	e.ECS.InvalidateBox()
	e.Fleet.Invalidate()
	before := len(api.Deregistered)
	e.SweepBoxes(t.Context(), enginectl.ServiceView{State: "running", Desired: 1, Running: 1})
	if len(api.Deregistered) != before {
		t.Fatalf("deregistered %v — a live box was read as a ghost", api.Deregistered[before:])
	}
}

// The sweep must not touch a box it does not own, and the filter that keeps it out is the one
// sent to DescribeInstances. A workspace slot is in the same pool and carries the same af-pool
// tag; the only thing that separates them is af-role.
func TestTheSweepLeavesSomebodyElsesBoxAlone(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	fleet := &enginetest.Fleet{}
	fleet.AddForeignBox("i-slot", "slot")
	fleet.AddForeignBox("i-llm", "engine-llm")
	api := &enginetest.OfferECS{}
	e := enginetest.NewOfferEngine(t, api, fleet, enginetest.TwoOffers, st)

	e.SweepBoxes(t.Context(), enginectl.ServiceView{State: "stopped"})
	if len(fleet.Terminated) != 0 {
		t.Fatalf("terminated %v — a workspace slot and the other role's GPU are not this engine's", fleet.Terminated)
	}
	// Positive control: the same sweep, with a box of THIS role in the same list.
	fleet.AddForeignBox("i-mine", "engine-image")
	e.Fleet.Invalidate()
	e.SweepBoxes(t.Context(), enginectl.ServiceView{State: "stopped"})
	if len(fleet.Terminated) != 1 || fleet.Terminated[0] != "i-mine" {
		t.Fatalf("terminated = %v, want this role's box and only it", fleet.Terminated)
	}
}

// --- contract B: what the panel is handed --------------------------------------------------

// The registration ceiling travels live, like the offer list and the launch template. Without it,
// raising it needs a Control Plane replacement and the panel's figure is not the one in force.
func TestTheOfferBudgetIsCarriedLive(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	e := enginetest.NewOfferEngine(t, &enginetest.OfferECS{}, &enginetest.Fleet{}, enginetest.TwoOffers, st)
	reg := &enginerun.Registry{ByKey: map[string]*enginerun.State{"image": e}}
	row := func(budget int) string {
		return `{"engines":[{"key":"image","service":"af-image","url":"http://127.0.0.1:1",` +
			`"health":"/v1/models","provider":"sdcpp","api":"images","idleSec":900,` +
			`"startDeadlineSec":900,"launchTemplate":"lt-image",` +
			`"offers":"` + enginetest.TwoOffers + `","offerBudgetSec":` + fmt.Sprint(budget) + `}]}`
	}
	ssmc := &enginetest.PendingSSM{Value: row(900)}
	r := enginerun.NewTableReloader(ssmc, "/af-ws/engines", reg, "")

	if got := e.Offers.Budget(); got != engine.OfferBudgetDefault {
		t.Fatalf("the fixture starts at %s, want the default", got)
	}
	if !r.Tick(t.Context()) {
		t.Fatal("a table with a new offer budget changed nothing")
	}
	if got := e.Offers.Budget(); got != 900*time.Second {
		t.Fatalf("budget = %s after the reload, want 900s", got)
	}
	// Positive control for the poll: the same reloader on an unchanged value reports no change,
	// so the assertion above is about the new figure and not about Tick() always answering true.
	ssmc.Value = row(900)
	if r.Tick(t.Context()) {
		t.Error("an unchanged table reported a change")
	}
}

// --- the second CP pass: what the P1 hardware run found ------------------------------------

// 🔴 Decision 5's departure never ran once, and this is the line that let it.
//
// `startInFlight` means "a box is bought and the desired count is not written yet", and the
// sweep stands down while it is true — a box we bought seconds ago has no task on it by
// construction. But until the fix the only things that cleared it were the registration ceiling
// and the NEXT start, so a start that SUCCEEDED left it true for the rest of the demand: the idle
// window closed, the task went, and the sweep returned at its first line. Measured twice on
// hardware (ADR 0077 P1 run): `mode=off`, no task, and the box still running four minutes later.
func TestASuccessfulStartEndsTheWalkSoTheBoxCanLeave(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	fleet := &enginetest.Fleet{Instance: "i-77"}
	api := &enginetest.OfferECS{}
	e := enginetest.NewOfferEngine(t, api, fleet, enginetest.TwoOffers, st)

	enginetest.TickIntoAStart(t, e, st)
	api.Register("i-77", "engine-image", "g6.xlarge")
	e.ECS.InvalidateBox()
	enginetest.TickIntoAStart(t, e, st)
	if got := api.DesiredWrites(); len(got) != 1 || got[0] != 1 {
		t.Fatalf("desired writes = %v, want the start to have finished", got)
	}
	// 🔴 The claim: the walk is over the moment the count is written.
	if e.Offers.StartInFlight() {
		t.Fatal("the run still says a start is in flight after the desired count was written")
	}

	// The engine is switched off and the task goes. The very next sweep must end the box.
	api.Mu.Lock()
	api.Desired, api.Running = 0, 0
	api.Boxes["i-77"] = enginetest.OfferBox{Role: "engine-image"}
	api.Mu.Unlock()
	e.ECS.InvalidateBox()
	e.Fleet.Invalidate()

	e.SweepBoxes(t.Context(), enginectl.ServiceView{State: "stopped"})
	if len(fleet.Terminated) != 1 || fleet.Terminated[0] != "i-77" {
		t.Fatalf("terminated = %v, want the box ended once the engine stopped", fleet.Terminated)
	}

	// The positive control is the defect itself: with the box still remembered — which is what a
	// start that never cleared it leaves behind — the identical sweep does nothing at all.
	fleet2 := &enginetest.Fleet{Instance: "i-78"}
	api2 := &enginetest.OfferECS{Boxes: map[string]enginetest.OfferBox{"i-78": {Role: "engine-image"}}}
	e2 := enginetest.NewOfferEngine(t, api2, fleet2, enginetest.TwoOffers, st)
	enginetest.TickIntoAStart(t, e2, st)
	if !e2.Offers.StartInFlight() {
		t.Fatal("the control fixture has no box in flight")
	}
	e2.SweepBoxes(t.Context(), enginectl.ServiceView{State: "stopped"})
	if len(fleet2.Terminated) != 0 {
		t.Fatalf("terminated %v while a start was in flight — the sweep would end the box it just bought", fleet2.Terminated)
	}
}

// 🔴 `<Role>Enabled=true` recreates the service, and CloudFormation creates it at **desired 1**
// with no box to place on (measured: the stack update sits in stabilisation until somebody
// writes desired 0). The controller has to be the one that writes it — whoever set the count —
// or the migration's second half needs a human with a shell.
func TestModeOffTakesTheDesiredCountDownWhoeverWroteIt(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	fleet := &enginetest.Fleet{}
	// desired 1, nothing running, no box anywhere: exactly what CloudFormation leaves behind.
	api := &enginetest.OfferECS{Desired: 1}
	e := enginetest.NewOfferEngine(t, api, fleet, enginetest.TwoOffers, st)
	if err := st.SetSetting(t.Context(), enginerun.SettingsFor("image").Mode, enginemode.Off); err != nil {
		t.Fatal(err)
	}
	e.Demand.Stamp(t.Context())

	e.Ctrl.Tick(t.Context())

	if got := api.DesiredWrites(); len(got) != 1 || got[0] != 0 {
		t.Fatalf("desired writes = %v, want the count taken down to 0", got)
	}
	if len(fleet.Creates) != 0 {
		t.Errorf("%d purchases while the mode is off", len(fleet.Creates))
	}
	// Positive control: the same fixture with the mode ON leaves the count alone (it is already
	// where it wants it), so the assertion above is about `off` and not about a tick that always
	// writes 0.
	st2 := enginetest.SettingsStore(t)
	api2 := &enginetest.OfferECS{Desired: 1}
	e2 := enginetest.NewOfferEngine(t, &enginetest.OfferECS{}, &enginetest.Fleet{}, enginetest.TwoOffers, st2)
	e2.ECS.API = api2
	if err := st2.SetSetting(t.Context(), enginerun.SettingsFor("image").Mode, enginemode.On); err != nil {
		t.Fatal(err)
	}
	e2.Demand.Stamp(t.Context())
	e2.Ctrl.Tick(t.Context())
	if got := api2.DesiredWrites(); len(got) != 0 {
		t.Fatalf("desired writes = %v with the mode on, want none", got)
	}
}

// --- ADR 0077 decision 4: the box was taken away -------------------------------------------

// interruptedEngine is an engine whose start succeeded: a box bought, registered, the task
// running, and the controller's previous observation recorded as `running`.
func interruptedEngine(t *testing.T, st store.Store, offers string) (*enginerun.State, *enginetest.OfferECS, *enginetest.Fleet) {
	t.Helper()
	fleet := &enginetest.Fleet{}
	api := &enginetest.OfferECS{}
	e := enginetest.NewOfferEngine(t, api, fleet, offers, st)
	enginetest.TickIntoAStart(t, e, st)
	api.Register("i-1", "engine-image", "g6.xlarge")
	e.ECS.InvalidateBox()
	enginetest.TickIntoAStart(t, e, st)
	api.Mu.Lock()
	api.Running = 1
	api.Boxes["i-1"] = enginetest.OfferBox{Role: "engine-image", Tasks: 1}
	api.Mu.Unlock()
	e.ECS.Invalidate()
	e.ECS.InvalidateBox()
	// The controller's previous observation. `running` → `starting` is the transition decision 4
	// is read from, and it exists nowhere but between two ticks.
	e.Ctrl.Tick(t.Context())
	return e, api, fleet
}

// interrupt takes the box away the way EC2 does: the instance goes, and the service falls back to
// `starting` with the desired count still 1.
func interrupt(t *testing.T, e *enginerun.State, api *enginetest.OfferECS, fleet *enginetest.Fleet, id string) {
	t.Helper()
	fleet.Mu.Lock()
	if inst := fleet.Instances[id]; inst != nil {
		inst.State = &ec2types.InstanceState{Name: ec2types.InstanceStateNameTerminated}
	}
	fleet.Mu.Unlock()
	api.Mu.Lock()
	api.Running = 0
	delete(api.Boxes, id)
	api.Mu.Unlock()
	e.ECS.Invalidate()
	e.ECS.InvalidateBox()
	e.Fleet.Invalidate()
}

// offerBought is the offer id the nth purchase carried, read off the tags the call asked for —
// which is also what the box will be found by afterwards.
func offerBought(t *testing.T, fleet *enginetest.Fleet, n int) string {
	t.Helper()
	fleet.Mu.Lock()
	defer fleet.Mu.Unlock()
	if n >= len(fleet.Creates) {
		t.Fatalf("only %d purchase(s)", len(fleet.Creates))
	}
	return enginefleet.TagValue(fleet.Creates[n].TagSpecifications[0].Tags, enginefleet.TagOffer)
}

// 🔴 (i) The rebuild: the box is gone, the task is PENDING, and the CP buys again FROM THE TOP of
// the list without touching the desired count. ECS places the pending task on the new box the
// moment it registers, which is why the count must not be written: it is already 1, and ADR 0075
// decision 6's "write only when the first candidate differs" restriction existed to avoid racing
// ECS's own re-placement — and ECS buys nothing here.
func TestAnInterruptionRebuildsFromTheTopWithoutWritingTheDesiredCount(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	e, api, fleet := interruptedEngine(t, st, enginetest.TwoOffers)
	writes := len(api.DesiredWrites())
	if got := enginetest.OfferTrail(e); got != "l4=active" {
		t.Fatalf("trail = %q before the interruption", got)
	}

	interrupt(t, e, api, fleet, "i-1")
	e.Ctrl.Tick(t.Context())

	if len(fleet.Creates) != 2 {
		t.Fatalf("%d purchases, want a second one for the rebuild", len(fleet.Creates))
	}
	// From the TOP: the first offer is what the operator asked for, and an interruption says
	// nothing about the offers above the one that was reclaimed.
	if got := offerBought(t, fleet, 1); got != "l4" {
		t.Errorf("the rebuild bought offer %q, want the top of the list", got)
	}
	if got := api.DesiredWrites(); len(got) != writes {
		t.Fatalf("the rebuild wrote the desired count (%v); the task is already asked for", got)
	}
	if got := enginetest.OfferTrail(e); got != "l4=interrupted,l4=active" {
		t.Fatalf("trail = %q, want the interruption recorded and the rebuild in flight", got)
	}
	// Not a failure (rule 3: a Spot box dying suddenly is acceptable).
	failures, _ := e.Ctrl.FailureStreak()
	if failures != 0 {
		t.Errorf("failures = %d after an interruption, want 0", failures)
	}
	// And the new box finishes the walk without a desired write, so the departure sweep can
	// collect it after the next idle window (the #584 shape).
	api.Register("i-2", "engine-image", "g6.xlarge")
	e.ECS.InvalidateBox()
	e.Ctrl.Tick(t.Context())
	if e.Offers.StartInFlight() {
		t.Error("the rebuild's walk never ended; the departure sweep would stand down for ever")
	}
	if got := api.DesiredWrites(); len(got) != writes {
		t.Errorf("desired writes = %v, want the count untouched throughout the rebuild", got)
	}
}

// 🔴 (ii) The positive control that matters most: a task replaced WITH THE BOX STILL THERE is not
// an interruption. An OOM kill and a failed health check produce the identical service transition
// (measured, ADR 0071 P0), and rebuilding then would buy a second GPU for a task ECS is already
// placing on the first one.
func TestATaskReplacedOnALiveBoxIsNotAnInterruption(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	e, api, fleet := interruptedEngine(t, st, enginetest.TwoOffers)

	// The task goes; the box does not.
	api.Mu.Lock()
	api.Running = 0
	api.Boxes["i-1"] = enginetest.OfferBox{Role: "engine-image"}
	api.Mu.Unlock()
	e.ECS.Invalidate()
	e.ECS.InvalidateBox()
	e.Fleet.Invalidate()

	e.Ctrl.Tick(t.Context())

	if n := len(fleet.Creates); n != 1 {
		t.Fatalf("%d purchases, want no rebuild while the box is still here", n)
	}
	if got := enginetest.OfferTrail(e); got != "l4=active" {
		t.Fatalf("trail = %q, want the walk untouched", got)
	}
}

// (iii) An offer interrupted TWICE IN A ROW is skipped for the rest of the demand: a Spot pool
// that is reclaiming this shape now will reclaim it again in a minute, and the operator's list
// has another row for exactly this.
func TestAnOfferInterruptedTwiceInARowIsSkipped(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	e, api, fleet := interruptedEngine(t, st, enginetest.TwoOffers)

	// First interruption: rebuilt on the same (top) offer.
	interrupt(t, e, api, fleet, "i-1")
	e.Ctrl.Tick(t.Context())
	if got := offerBought(t, fleet, 1); got != "l4" {
		t.Fatalf("the first rebuild bought %q", got)
	}
	api.Register("i-2", "engine-image", "g6.xlarge")
	e.ECS.InvalidateBox()
	e.Ctrl.Tick(t.Context())
	// The task comes up on it, so the controller sees running → starting again.
	api.Mu.Lock()
	api.Running = 1
	api.Boxes["i-2"] = enginetest.OfferBox{Role: "engine-image", Tasks: 1}
	api.Mu.Unlock()
	e.ECS.Invalidate()
	e.Ctrl.Tick(t.Context())

	// Second interruption of the same offer.
	interrupt(t, e, api, fleet, "i-2")
	e.Ctrl.Tick(t.Context())

	if len(fleet.Creates) != 3 {
		t.Fatalf("%d purchases, want a third", len(fleet.Creates))
	}
	if got := offerBought(t, fleet, 2); got != "l40s" {
		t.Errorf("the second rebuild bought %q, want the NEXT offer — the top one has been taken twice", got)
	}
	if got := enginetest.OfferTrail(e); got != "l4=interrupted,l4=interrupted,l40s=active" {
		t.Fatalf("trail = %q", got)
	}
}

// (iv) An interruption is not a failure; a rebuild that cannot get a box is. The cooldown is what
// stands between "the Spot pool is empty right now" and a CreateFleet per tick for ever.
func TestARebuildThatGetsNoBoxIsAFailedStart(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	e, api, fleet := interruptedEngine(t, st, enginetest.TwoOffers)
	// Every purchase from here answers "no stock", so the rebuild walks the list and spends it.
	fleet.Mu.Lock()
	fleet.Answers = []enginetest.FleetAnswer{{Codes: []string{"InsufficientInstanceCapacity"}}}
	fleet.Next = 0
	fleet.Mu.Unlock()

	interrupt(t, e, api, fleet, "i-1")
	e.Ctrl.Tick(t.Context())

	failures, _ := e.Ctrl.FailureStreak()
	if failures != 1 {
		t.Fatalf("failures = %d after a rebuild that got no box, want exactly 1", failures)
	}
	if got := enginetest.OfferTrail(e); got != "l4=interrupted,l4=insufficient,l40s=insufficient" {
		t.Fatalf("trail = %q", got)
	}
	// The desired count is still 1 throughout: the rebuild never writes it, and giving up on the
	// list is the start deadline's business (it stops the service), not the rebuild's.
	if api.DesiredCount() != 1 {
		t.Errorf("desired = %d", api.DesiredCount())
	}
	// 🔴 And the interruption is not detected a SECOND time. The ledger was consumed when it
	// fired, so a rebuild that spent the whole list leaves nothing for the next tick to act on —
	// otherwise the detection would begin a walk every thirty seconds against a pool that has
	// just said no three times, which is exactly what the cooldown exists to stop.
	spent := len(fleet.Creates)
	e.Ctrl.Tick(t.Context())
	e.Ctrl.Tick(t.Context())
	if len(fleet.Creates) != spent {
		t.Fatalf("%d purchases after two more ticks, want %d — the interruption was detected again",
			len(fleet.Creates), spent)
	}
}

// A rebuild the operator switched off mid-flight has a box to end. Nothing would drive that walk
// again — the rebuild's premise is a task the service wants — so it is ended here rather than
// left for the sweep's ceiling backstop.
func TestARebuildAbandonedByAStopEndsItsBox(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	e, api, fleet := interruptedEngine(t, st, enginetest.TwoOffers)

	interrupt(t, e, api, fleet, "i-1")
	e.Ctrl.Tick(t.Context())
	if len(fleet.Creates) != 2 || !e.Offers.Rebuilding() {
		t.Fatalf("the rebuild did not start: %d purchase(s)", len(fleet.Creates))
	}

	// The engine is switched off while the replacement box is still booting.
	if err := st.SetSetting(t.Context(), enginerun.SettingsFor("image").Mode, enginemode.Off); err != nil {
		t.Fatal(err)
	}
	api.Mu.Lock()
	api.Desired, api.Running = 0, 0
	api.Mu.Unlock()
	e.ECS.Invalidate()

	e.Ctrl.Tick(t.Context())

	if len(fleet.Terminated) != 1 || fleet.Terminated[0] != "i-2" {
		t.Fatalf("terminated = %v, want the replacement box ended", fleet.Terminated)
	}
	if e.Offers.StartInFlight() {
		t.Error("the abandoned walk is still in flight; the departure sweep would stand down")
	}
}

// A second box with no task on it, next to one that IS carrying the task, is the two-box leak ADR
// 0075 produced three times out of three — and the sweep collects it while the engine runs.
//
// 🔴 The second condition ("another box is busy") is what separates it from an ordinary task
// replacement, where the engine's ONLY box has zero tasks for a few seconds. The positive control
// is that shape: the same sweep, the same ages, one box, and nothing is terminated.
func TestASecondIdleBoxIsSweptWhileTheEngineRuns(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	fleet := &enginetest.Fleet{}
	fleet.AddForeignBox("i-busy", "engine-image")
	fleet.AddForeignBox("i-idle", "engine-image")
	api := &enginetest.OfferECS{
		Desired: 1, Running: 1,
		Boxes: map[string]enginetest.OfferBox{
			"i-busy": {Role: "engine-image", Tasks: 1},
			"i-idle": {Role: "engine-image"},
		},
	}
	e := enginetest.NewOfferEngine(t, api, fleet, enginetest.TwoOffers, st)

	e.SweepBoxes(t.Context(), enginectl.ServiceView{State: "running", Desired: 1, Running: 1})

	if len(fleet.Terminated) != 1 || fleet.Terminated[0] != "i-idle" {
		t.Fatalf("terminated = %v, want the idle second box and only it", fleet.Terminated)
	}

	// The positive control: no box is carrying the task (a replacement in flight), so the idle
	// one is the engine's own and must be left for ECS to place on.
	fleet2 := &enginetest.Fleet{}
	fleet2.AddForeignBox("i-only", "engine-image")
	api2 := &enginetest.OfferECS{Desired: 1, Boxes: map[string]enginetest.OfferBox{"i-only": {Role: "engine-image"}}}
	e2 := enginetest.NewOfferEngine(t, api2, fleet2, enginetest.TwoOffers, st)
	e2.SweepBoxes(t.Context(), enginectl.ServiceView{State: "starting", Desired: 1})
	if len(fleet2.Terminated) != 0 {
		t.Fatalf("terminated %v — a task being re-placed is not a stray box", fleet2.Terminated)
	}
}

// 🔴 The interruption that has NO state transition to be read from, measured on hardware (ADR
// 0077 P2 run): the box is taken away while its task is still PENDING, so the service was
// `starting` and stays `starting`. ADR 0075 decision 6's `running` → `starting` never happens,
// `startInFlight` is already down because the box had registered, and nothing else holds a clock
// — the engine sat at desired 1 with no box and no log line, and its only automatic way out was
// throwing the demand away after the 900-second idle window. Against a measured cold start of
// 4 min 45 s that window is anything but rare.
//
// So "no box of this role is alive while the ledger holds one" is sufficient on its own.
func TestABoxLostBeforeItsTaskRanIsStillAnInterruption(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	fleet := &enginetest.Fleet{}
	api := &enginetest.OfferECS{}
	e := enginetest.NewOfferEngine(t, api, fleet, enginetest.TwoOffers, st)

	// A start that got its box and asked for the task — and the task is still coming up.
	enginetest.TickIntoAStart(t, e, st)
	api.Register("i-1", "engine-image", "g6.xlarge")
	e.ECS.InvalidateBox()
	enginetest.TickIntoAStart(t, e, st)
	if api.DesiredCount() != 1 || len(fleet.Creates) != 1 {
		t.Fatalf("the fixture did not start: desired=%d purchases=%d", api.DesiredCount(), len(fleet.Creates))
	}
	// Two ticks of `starting`, so there is no `running` anywhere in this process's memory.
	e.Ctrl.Tick(t.Context())
	e.Ctrl.Tick(t.Context())

	// The box goes. The service is `starting` before and after.
	interrupt(t, e, api, fleet, "i-1")
	writes := len(api.DesiredWrites())
	e.Ctrl.Tick(t.Context())

	if len(fleet.Creates) != 2 {
		t.Fatalf("%d purchases, want the rebuild — nothing else would ever notice", len(fleet.Creates))
	}
	if got := offerBought(t, fleet, 1); got != "l4" {
		t.Errorf("the rebuild bought %q, want the top of the list", got)
	}
	if got := api.DesiredWrites(); len(got) != writes {
		t.Errorf("the rebuild wrote the desired count (%v); the task is already asked for", got)
	}
	failures, _ := e.Ctrl.FailureStreak()
	if failures != 0 {
		t.Errorf("failures = %d after an interruption, want 0", failures)
	}
	// Detected ONCE: the ledger is consumed, so the next tick walks the rebuild instead of
	// beginning a second one.
	e.Ctrl.Tick(t.Context())
	if len(fleet.Creates) != 2 {
		t.Fatalf("%d purchases after a second tick — the detection fired again", len(fleet.Creates))
	}
	if got := enginetest.OfferTrail(e); got != "l4=interrupted,l4=active" {
		t.Fatalf("trail = %q", got)
	}
}

// The positive control for the same rule, and the shape it must never fire on: the box is ALIVE
// and the start is merely slow (the measured cold start is 4 min 45 s, most of which looks like
// this). Nothing is bought.
func TestASlowStartOnALiveBoxIsNotAnInterruption(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	fleet := &enginetest.Fleet{}
	api := &enginetest.OfferECS{}
	e := enginetest.NewOfferEngine(t, api, fleet, enginetest.TwoOffers, st)

	enginetest.TickIntoAStart(t, e, st)
	api.Register("i-1", "engine-image", "g6.xlarge")
	e.ECS.InvalidateBox()
	enginetest.TickIntoAStart(t, e, st)
	// The box is up and the task is pending on it, tick after tick.
	api.Mu.Lock()
	api.Boxes["i-1"] = enginetest.OfferBox{Role: "engine-image", Tasks: 1}
	api.Mu.Unlock()
	e.ECS.InvalidateBox()
	for range 3 {
		e.Ctrl.Tick(t.Context())
	}

	if len(fleet.Creates) != 1 {
		t.Fatalf("%d purchases, want the one — a slow start is not a loss", len(fleet.Creates))
	}
	if got := enginetest.OfferTrail(e); got != "l4=active" {
		t.Fatalf("trail = %q, want the walk untouched", got)
	}
	if len(fleet.Terminated) != 0 {
		t.Errorf("terminated %v while the task was being placed", fleet.Terminated)
	}
}

// And the other side of the ledger: at desired 0 a box that is gone is a DEPARTURE, not an
// interruption. Nothing is rebuilt — which is what keeps an engine the operator switched off
// from buying a box every thirty seconds for ever.
func TestABoxGoneAtDesiredZeroIsNotAnInterruption(t *testing.T) {
	t.Parallel()
	st := enginetest.SettingsStore(t)
	fleet := &enginetest.Fleet{}
	api := &enginetest.OfferECS{}
	e := enginetest.NewOfferEngine(t, api, fleet, enginetest.TwoOffers, st)

	enginetest.TickIntoAStart(t, e, st)
	api.Register("i-1", "engine-image", "g6.xlarge")
	e.ECS.InvalidateBox()
	enginetest.TickIntoAStart(t, e, st)
	// Switched off; the task and then the box go (the ordinary departure).
	if err := st.SetSetting(t.Context(), enginerun.SettingsFor("image").Mode, enginemode.Off); err != nil {
		t.Fatal(err)
	}
	api.Mu.Lock()
	api.Desired, api.Running = 0, 0
	api.Mu.Unlock()
	interrupt(t, e, api, fleet, "i-1")

	for range 3 {
		e.Ctrl.Tick(t.Context())
	}

	if len(fleet.Creates) != 1 {
		t.Fatalf("%d purchases, want the one — a stopped engine rebuilds nothing", len(fleet.Creates))
	}
	// Positive control that the fixture could have rebuilt: the same engine with the demand back
	// and the desired count at 1 does buy again.
	if err := st.SetSetting(t.Context(), enginerun.SettingsFor("image").Mode, enginemode.On); err != nil {
		t.Fatal(err)
	}
	e.Ctrl.Tick(t.Context())
	if len(fleet.Creates) != 2 {
		t.Fatalf("%d purchases after the engine was asked for again", len(fleet.Creates))
	}
}
