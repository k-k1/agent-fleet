package enginerun_test

// Re-reading the engine table while the Control Plane runs (ADR 0074, the gap PR #520
// measured: a rung changed by a CloudFormation update reached a running CP only after a
// ~100-second blue/green of the CP itself).

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginefleet"
	"github.com/k-k1/agent-fleet/control-plane/internal/engineingest"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun/enginetest"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore/modelstoretest"
)

// --- decision 2: the reloader has nothing to say about an external row ---------

// The synthesised row is not in the SSM table at all, so EVERY branch of apply would fire on
// it whenever any other row changed: a "restart the Control Plane" line about a service the
// table never mentioned, ten seconds after the last one, for ever.
func TestEngineTableReloaderLeavesExternalRowsAlone(t *testing.T) {
	e := enginetest.NewExternalEngine(t, "http://192.0.2.20:8188", nil)
	r := enginerun.NewTableReloader(&enginetest.PendingSSM{}, "/af-ws/engines", &enginerun.Registry{
		ByKey: map[string]*enginerun.State{"image": e},
	}, "")
	var buf bytes.Buffer
	defer enginetest.CaptureLog(&buf)()

	// A row that differs in service, url, health and provider — four of the fields
	// the reloader compares one by one.
	if r.Apply(engine.Table{Engines: []engine.Def{{
		Key: "image", Service: "af-image", URL: "http://image.af.internal:8080",
		Health: "/health", Provider: "sdcpp",
	}}}) {
		t.Error("apply reported a change against an externally managed row")
	}
	// And a table that does not mention it, which is the ordinary case.
	if r.Apply(engine.Table{}) {
		t.Error("apply reported a change for a row the table never held")
	}
	if buf.Len() != 0 {
		t.Errorf("the reloader wrote %q about an engine it does not own", buf.String())
	}
	if e.Def.URL != "http://192.0.2.20:8188" {
		t.Errorf("the row moved to %q", e.Def.URL)
	}
}

func TestEngineTableReloadAddsStorageToAnExistingIngester(t *testing.T) {
	ing := engineingest.New(engineingest.Config{})
	reg := &enginerun.Registry{ByKey: map[string]*enginerun.State{}, Ing: ing}
	head := &modelstoretest.Metadata{}
	reg.StartIngest = func(def engine.IngestDef) bool {
		return ing.SetStorage(modelstore.New(def.Bucket, head))
	}
	raw := `{"engines":[],"ingest":{"taskDef":"ingest:1","subnets":["subnet-a"],"bucket":"models"}}`
	reloader := enginerun.NewTableReloader(&enginetest.PendingSSM{Value: raw}, "/af-ws/engines", reg, "")
	if !reloader.Tick(t.Context()) {
		t.Fatal("adding the bucket to an existing ingest runner reported no live change")
	}
	if got := ing.Storage(); got == nil || got.Scope() != "models" || !got.Configured() {
		t.Fatalf("storage checker = %+v", got)
	}
}

// errTableUnreachable stands for SSM being away, which must read as "keep what we have".
var errTableUnreachable = errors.New("dial tcp: i/o timeout")

// tableFixture is one role's row, with whatever ladder the case is about.
func tableFixture(classes string) string { return tableRow(classes, templateBefore) }

// tableRow is the same row with the launch template spelled out, for the cases about a template
// being REPLACED — the successor of the capacity provider rename #536 measured.
func tableRow(classes, template string) string {
	return `{"engines":[{"key":"image","service":"af-image","url":"http://127.0.0.1:1",` +
		`"health":"/v1/models","provider":"sdcpp","api":"images","idleSec":900,` +
		`"startDeadlineSec":900,"launchTemplate":"` + template + `","classes":"` + classes + `"}]}`
}

const (
	ladderBefore = "l4|L4 24GB|22000|g6.xlarge|4-8|16000-32000|1.26"
	ladderAfter  = "l4|L4 24GB|22000|g6.xlarge|4-8|16000-32000|1.26;l40s|L40S 48GB|44000|g6e.xlarge|4-8|32000-64000|2.50"

	templateBefore = "lt-0aaa"
	templateAfter  = "lt-0bbb"
)

func reloadFixture(t *testing.T, classes string) (*enginerun.TableReloader, *enginerun.State, *enginetest.PendingSSM) {
	t.Helper()
	r, _, e, ssmc := reloadFixtureReg(t, classes)
	return r, e, ssmc
}

// reloadFixtureReg is reloadFixture with the registry the reloader writes to.
func reloadFixtureReg(t *testing.T, classes string) (*enginerun.TableReloader, *enginerun.Registry, *enginerun.State, *enginetest.PendingSSM) {
	t.Helper()
	e := enginetest.NewImageEngine(t, "http://127.0.0.1:1", &enginetest.ECS{})
	e.Ctrl = nil
	e.Classes = engine.ParseClasses(ladderBefore)
	e.Def.LaunchTemplate = templateBefore
	e.ECS.RoleAttr = enginefleet.BoxRole(e.Def)
	e.Cluster = "cluster"
	e.Offers = engine.NewOfferRun(engine.OfferBudgetDefault)
	e.Fleet = enginefleet.New(&enginetest.Fleet{}, "image", "cluster", templateBefore, []string{"subnet-a"})
	reg := &enginerun.Registry{ByKey: map[string]*enginerun.State{"image": e}}
	ssmc := &enginetest.PendingSSM{Value: tableFixture(classes)}
	return enginerun.NewTableReloader(ssmc, "/af-ws/engines", reg, ""), reg, e, ssmc
}

// 🔴 The defect itself: the ladder is what a CloudFormation update changes, and until this the
// running process kept the one it started with. "Models are the catalogue, the chassis is the
// table" (ADR 0072 decision 7) is the whole point of the split, and it cost a CP redeployment.
func TestEngineTableReloadCarriesANewLadder(t *testing.T) {
	r, e, ssmc := reloadFixture(t, ladderAfter)

	if got := len(e.ClassList()); got != 1 {
		t.Fatalf("the fixture starts with %d rung(s), want 1", got)
	}
	if !r.Tick(t.Context()) {
		t.Fatal("a table with a new rung changed nothing")
	}
	got := e.ClassList()
	if len(got) != 2 || got[0].ID != "l4" || got[1].ID != "l40s" {
		t.Fatalf("classes = %+v, want the ladder the table now declares, in its order", got)
	}
	if got[1].VramMiB != 44000 || got[1].UsdPerHour != 2.50 {
		t.Errorf("the new rung's numbers did not come across: %+v", got[1])
	}

	// 🔴 The positive control for the poll itself: with the reload NOT run, the same registry
	// keeps the ladder it started with. Without this, a test that asserted the ladder after a
	// tick would pass on a fixture that simply started with two rungs.
	_, e2, _ := reloadFixture(t, ladderAfter)
	if got := len(e2.ClassList()); got != 1 {
		t.Errorf("the ladder changed with no tick: %+v", e2.ClassList())
	}

	// An unchanged table is a string compare and nothing else — the same ladder comes back as
	// the SAME slice, so nothing downstream sees a swap it has to be safe for.
	before := e.ClassList()
	if r.Tick(t.Context()) {
		t.Error("an unchanged table reported a change")
	}
	after := e.ClassList()
	if len(after) != len(before) || &after[0] != &before[0] {
		t.Error("an unchanged table replaced the ladder anyway")
	}
	if ssmc.Reads != 2 {
		t.Errorf("SSM was read %d times for two ticks", ssmc.Reads)
	}

	// The same VALUE arriving again is not a change either, even though the text is re-read.
	ssmc.Value = tableFixture(ladderAfter)
	if r.Tick(t.Context()) {
		t.Error("re-reading the same text reported a change")
	}
}

// 🔴 A table nobody can parse is not a table that says "no engines". The registry keeps what
// it has — the alternative is an engine list that empties itself over a bad publish, taking
// every running session's engine with it.
func TestEngineTableReloadKeepsTheOldTableWhenTheNewOneIsBroken(t *testing.T) {
	r, e, ssmc := reloadFixture(t, ladderAfter)
	if !r.Tick(t.Context()) {
		t.Fatal("the good table did not land")
	}
	ssmc.Value = `{"engines":[{"key":"image",` // truncated mid-document
	if r.Tick(t.Context()) {
		t.Error("a broken table reported a change")
	}
	if got := e.ClassList(); len(got) != 2 {
		t.Fatalf("a broken table cost the registry its ladder: %+v", got)
	}
	// Reported ONCE: the value is remembered even though it was refused, or a deployment with
	// a bad parameter logs the same line every ten seconds for ever.
	before := ssmc.Reads
	if r.Tick(t.Context()) {
		t.Error("the same broken table reported a change on the second look")
	}
	if ssmc.Reads != before+1 {
		t.Errorf("reads = %d, want one per tick", ssmc.Reads-before)
	}

	// And SSM being unreachable is not a change either — same reasoning, different failure.
	ssmc.Err = errTableUnreachable
	if r.Tick(t.Context()) {
		t.Error("an unreachable SSM reported a change")
	}
	if got := len(e.ClassList()); got != 2 {
		t.Errorf("an unreachable SSM cost the registry its ladder (%d rungs)", got)
	}
}

// What the reload deliberately does NOT do, and why each one is a log rather than an action.
func TestEngineTableReloadLeavesTheRestToARestart(t *testing.T) {
	// A field that is wired into objects this process is using right now: the ladder still
	// lands, and the rest is reported rather than half-applied.
	r, e, ssmc := reloadFixture(t, ladderAfter)
	ssmc.Value = strings.Replace(tableFixture(ladderAfter), `"url":"http://127.0.0.1:1"`,
		`"url":"http://127.0.0.1:2"`, 1)
	if !r.Tick(t.Context()) {
		t.Fatal("the ladder did not land alongside a change that cannot be taken live")
	}
	if e.Def.URL != "http://127.0.0.1:1" {
		t.Errorf("the url was swapped under a running engine: %q", e.Def.URL)
	}
	if len(e.ClassList()) != 2 {
		t.Error("the ladder was dropped because something else in the row changed")
	}

	// A role that appears in the table is not registered from inside a poll: it would come up
	// with no controller, no ECS client and none of the state the rest of the process assumes.
	r2, reg2, _, ssmc2 := reloadFixtureReg(t, ladderBefore)
	ssmc2.Value = strings.Replace(tableFixture(ladderBefore), `"engines":[`,
		`"engines":[{"key":"llm","service":"af-llm","url":"http://127.0.0.1:3","health":"/health","provider":"llamacpp","api":"chat"},`, 1)
	r2.Tick(t.Context())
	if reg2.Get("llm") != nil {
		t.Error("a role was registered from inside the poll")
	}
	if len(reg2.List()) != 1 {
		t.Errorf("the registry grew to %d engines", len(reg2.List()))
	}

	// A role that DISAPPEARS keeps running. Stopping one on the strength of one poll takes a
	// GPU away from whatever is using it; `mode=off` is the decision that does that.
	r3, reg3, e3, ssmc3 := reloadFixtureReg(t, ladderBefore)
	ssmc3.Value = `{"engines":[]}`
	r3.Tick(t.Context())
	if reg3.Get("image") != e3 {
		t.Error("an engine was unregistered because the table stopped naming it")
	}

	// 🔴 Adopting a ladder where there was none is also a restart: the capacity client and the
	// controller's start gate are attached only when a ladder exists at construction, so a
	// ladder taken live here would be one the panel shows and nothing enforces — which is the
	// "it lands quietly on the old card" failure ADR 0074 decision 4 exists for.
	r4, e4, _ := reloadFixture(t, ladderAfter)
	e4.Classes = nil
	if r4.Tick(t.Context()) {
		t.Error("a ladder was adopted live, with no start gate behind it")
	}
	if len(e4.ClassList()) != 0 {
		t.Errorf("classes = %+v, want none until a restart", e4.ClassList())
	}
}

// --- the launch template's ID (the successor of #536 step 4) --------------------------

// 🔴 The defect this inherits: replacing the resource a role buys from gives it a NEW NAME, the
// table carries it, and until this the running CP only logged "restart the Control Plane". What
// followed was measured on smkvsuu when that resource was a capacity provider: the rung apply
// went to a name that no longer existed (400), `box` matched nothing so the panel said the engine
// was up on a card it was not on, and it took 217 seconds of force-new-deployment to clear.
// A launch template is replaced the same way, and the next purchase would go to a template that
// no longer exists.
func TestEngineTableReloadTakesAReplacedLaunchTemplateLive(t *testing.T) {
	var buf bytes.Buffer
	defer enginetest.CaptureLog(&buf)()
	r, e, ssmc := reloadFixture(t, ladderBefore)
	ssmc.Value = tableRow(ladderBefore, templateAfter)

	if got := e.Fleet.LaunchTemplate(); got != templateBefore {
		t.Fatalf("the fixture starts on %q", got)
	}
	if !r.Tick(t.Context()) {
		t.Fatal("a table with a replaced launch template changed nothing")
	}
	if got := e.Fleet.LaunchTemplate(); got != templateAfter {
		t.Fatalf("launch template = %q, want the one the table now declares", got)
	}
	// 🔴 The whole point: this must not be reported as needing a restart any more.
	if strings.Contains(buf.String(), "restart the Control Plane") {
		t.Errorf("a replaced template still asks for a restart:\n%s", buf.String())
	}
	// The ladder was not touched, and nothing else in the row moved.
	if got := e.ClassList(); len(got) != 1 || got[0].ID != "l4" {
		t.Errorf("the ladder moved with the template: %+v", got)
	}
	// Idempotent: the same table again is a string compare and reports nothing.
	if r.Tick(t.Context()) {
		t.Error("re-reading the same template reported a change")
	}
	// 🔴 The positive control for the tick itself — with no reload, the same fixture keeps the
	// old id, so the assertion above is about the reload and not about the fixture.
	_, e2, _ := reloadFixture(t, ladderBefore)
	if got := e2.Fleet.LaunchTemplate(); got != templateBefore {
		t.Errorf("the template changed with no tick: %q", got)
	}
}

// Where the id is actually spent: the purchase. The destination is pinned by what the fake
// records rather than asserted about a string.
func TestEngineTableReloadPointsTheNextPurchaseAtTheNewTemplate(t *testing.T) {
	st := enginetest.SettingsStore(t)
	r, e, ssmc := reloadFixture(t, ladderBefore)
	f := &enginetest.Fleet{}
	e.Fleet = enginefleet.New(f, "image", "cluster", templateBefore, []string{"subnet-a"})
	e.Settings, e.Audit = st, st
	ssmc.Value = tableRow(ladderBefore, templateAfter)

	if !r.Tick(t.Context()) {
		t.Fatal("the replacement did not land")
	}
	if ok, why := e.StartGate(t.Context()); !ok {
		t.Fatalf("the start was held after the replacement: %s", why)
	}
	if err := e.StartOnOffer(t.Context()); err == nil {
		t.Fatal("the start did not report that it is waiting for the box")
	}
	if len(f.Creates) != 1 {
		t.Fatalf("%d purchase(s)", len(f.Creates))
	}
	got := aws.ToString(f.Creates[0].LaunchTemplateConfigs[0].LaunchTemplateSpecification.LaunchTemplateId)
	if got != templateAfter {
		t.Errorf("the box was bought from %q, want %q", got, templateAfter)
	}
}

// A row that GAINS or LOSES its launch template is a different question: the fleet is attached at
// construction, so a template appearing here would be a purchase path nothing holds — the same
// shape as adopting a ladder. It asks for a restart rather than pretending.
func TestEngineTableReloadAsksForARestartWhenTheTemplateAppears(t *testing.T) {
	var buf bytes.Buffer
	defer enginetest.CaptureLog(&buf)()
	r, _, ssmc := reloadFixture(t, ladderBefore)
	ssmc.Value = strings.Replace(tableFixture(ladderBefore), `"launchTemplate":"`+templateBefore+`"`, `"launchTemplate":""`, 1)
	r.Tick(t.Context())
	if !strings.Contains(buf.String(), "restart the Control Plane") || !strings.Contains(buf.String(), "launch template") {
		t.Errorf("dropping the launch template did not ask for a restart:\n%s", buf.String())
	}
}

// The rest of a row is unchanged: still a log, still a restart. Asserted beside the rename so
// that "the restart line is gone" is about the capacity provider and not about the line having
// stopped being written at all.
func TestEngineTableReloadStillAsksForARestartForTheOtherFields(t *testing.T) {
	for _, c := range []struct{ what, from, to, want string }{
		{"service", `"service":"af-image"`, `"service":"af-image-2"`, "service"},
		{"url", `"url":"http://127.0.0.1:1"`, `"url":"http://127.0.0.1:2"`, "url"},
		{"health", `"health":"/v1/models"`, `"health":"/healthz"`, "health"},
		{"provider", `"provider":"sdcpp"`, `"provider":"comfy"`, "provider"},
		{"idle", `"idleSec":900`, `"idleSec":600`, "idle"},
		{"start deadline", `"startDeadlineSec":900`, `"startDeadlineSec":600`, "start deadline"},
	} {
		t.Run(c.what, func(t *testing.T) {
			var buf bytes.Buffer
			defer enginetest.CaptureLog(&buf)()
			r, _, ssmc := reloadFixture(t, ladderBefore)
			next := strings.Replace(tableFixture(ladderBefore), c.from, c.to, 1)
			if next == tableFixture(ladderBefore) {
				t.Fatalf("the fixture does not contain %s — this case changes nothing", c.from)
			}
			ssmc.Value = next
			r.Tick(t.Context())
			if !strings.Contains(buf.String(), "restart the Control Plane") ||
				!strings.Contains(buf.String(), c.want) {
				t.Errorf("changing %s did not ask for a restart:\n%s", c.what, buf.String())
			}
		})
	}
}

// 🔴 The swap happens under the controller, the gateway and the admin panel — all of which
// read the ladder without knowing a poll exists. Run under -race, which is where "a pointer
// swap or an RWMutex" stops being a style question.
func TestEngineTableReloadIsSafeWhileTheLadderIsBeingRead(t *testing.T) {
	r, e, ssmc := reloadFixture(t, ladderAfter)
	e.ECS.API = &enginetest.ECS{Desired: 1, Running: 1, Instance: "engine-image", InstanceType: "g6.xlarge"}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			// The three readers of the ladder, as they are called in the process.
			_ = len(e.ClassList())
			_, _ = e.SelectedClass(t.Context())
			_ = e.ClassStartHeld(t.Context())
			// And the launch template, which moves under them for the same reason the ladder
			// does — it is the destination of the next purchase.
			_ = e.Fleet.LaunchTemplate()
			_, _ = e.ECS.Box(t.Context())
		}
	}()
	for i := 0; i < 50; i++ {
		if i%2 == 0 {
			ssmc.Value = tableRow(ladderAfter, templateAfter)
		} else {
			ssmc.Value = tableRow(ladderBefore, templateBefore)
		}
		r.Tick(t.Context())
	}
	close(stop)
	<-done
	// And it ends on whichever ladder and template the table last held, not on a half-applied one.
	got := e.ClassList()
	if len(got) != 1 || got[0].ID != "l4" {
		t.Errorf("classes = %+v, want the last table's single rung", got)
	}
	if tpl := e.Fleet.LaunchTemplate(); tpl != templateBefore {
		t.Errorf("launch template = %q, want the last table's", tpl)
	}
}

// --- a role that appears (ADR 0077 P1 hardware run) ------------------------------------

// 🔴 The window the migration opens: `<Role>Enabled=false` → apply → `true` drops the whole
// conditional half of the 60-engines stack for a minute or two, the engine TABLE among it. A
// Control Plane that starts inside that window reads a table with NO ROWS — and until this it
// answered `{"engines":[]}` for the rest of its life, because a registry was never built and no
// reloader was ever created. Measured on hardware: 86 seconds of force-new-deployment to get an
// engine back that nothing was wrong with.
//
// The registry here is the shape newEngineRegistry now leaves behind at zero rows: empty, with
// the builder boot itself uses.
func TestEngineTableReloadAdoptsARoleThatAppears(t *testing.T) {
	var buf bytes.Buffer
	defer enginetest.CaptureLog(&buf)()
	reg := &enginerun.Registry{ByKey: map[string]*enginerun.State{}}
	built := 0
	reg.Build = func(d engine.Def) *enginerun.State {
		built++
		// The controller is built with no interval, so nothing here starts a goroutine; what is
		// being pinned is that the role becomes SERVED, by the one function boot uses.
		return &enginerun.State{Def: d, Classes: engine.ParseClasses(d.OffersSpec())}
	}
	ssmc := &enginetest.PendingSSM{Value: tableFixture(ladderBefore)}
	r := enginerun.NewTableReloader(ssmc, "/af-ws/engines", reg, "")

	if reg.Get("image") != nil {
		t.Fatal("the fixture already serves the role")
	}
	if !r.Tick(t.Context()) {
		t.Fatal("a table that declares a role this process does not serve reported no change")
	}
	e := reg.Get("image")
	if e == nil {
		t.Fatalf("the role never appeared; the log said:\n%s", buf.String())
	}
	if built != 1 || e.Def.Service != "af-image" || len(e.ClassList()) != 1 {
		t.Fatalf("the adopted role was not built the way boot builds one: built=%d def=%+v", built, e.Def)
	}
	if strings.Contains(buf.String(), "restart the Control Plane") {
		t.Errorf("a role that appeared still asks for a restart:\n%s", buf.String())
	}
	// Idempotent: the same table again neither rebuilds nor reports a change.
	if r.Tick(t.Context()) {
		t.Error("re-reading the same table reported a change")
	}
	if built != 1 {
		t.Errorf("the role was built %d times", built)
	}

	// 🔴 The positive control, and it is the defect: the identical table against a registry with
	// no builder — a CP whose table is an inline AF_ENGINES_JSON, which cannot change under it —
	// adopts nothing and says so.
	var buf2 bytes.Buffer
	defer enginetest.CaptureLog(&buf2)()
	reg2 := &enginerun.Registry{ByKey: map[string]*enginerun.State{}}
	r2 := enginerun.NewTableReloader(&enginetest.PendingSSM{Value: tableFixture(ladderBefore)}, "/af-ws/engines", reg2, "")
	r2.Tick(t.Context())
	if reg2.Get("image") != nil {
		t.Fatal("a registry with no builder adopted a role anyway — the assertion above proves nothing")
	}
	if !strings.Contains(buf2.String(), "restart the Control Plane") {
		t.Errorf("nothing was said about the role it cannot take on:\n%s", buf2.String())
	}
}

// The deployment-wide ingest runner comes back through the same window: a table with no rows
// carries no `ingest` block either, so a CP that booted inside the migration could serve every
// engine and still not be able to take a model in.
func TestEngineTableReloadAttachesTheIngestRunnerThatAppears(t *testing.T) {
	reg := &enginerun.Registry{ByKey: map[string]*enginerun.State{}}
	attached := 0
	reg.StartIngest = func(def engine.IngestDef) bool {
		if !def.OK() {
			return false
		}
		// The two branches production has (engines.go): attach once, and afterwards take the
		// table's declaration again without rebuilding the runner.
		if reg.Ing != nil {
			return reg.Ing.Adopt(def, nil)
		}
		attached++
		reg.Ing = engineingest.New(engineingest.Config{Def: def})
		return true
	}
	raw := `{"engines":[],"ingest":{"taskDef":"af-ingest:3","subnets":["subnet-a"],"logGroup":"/af/ingest"}}`
	ssmc := &enginetest.PendingSSM{Value: raw}
	r := enginerun.NewTableReloader(ssmc, "/af-ws/engines", reg, "")

	if reg.Ingester() != nil {
		t.Fatal("the fixture already has an ingest runner")
	}
	if !r.Tick(t.Context()) {
		t.Fatal("a table that declares an ingest task reported no change")
	}
	if reg.Ingester() == nil || reg.IngestDef().TaskDef != "af-ingest:3" {
		t.Fatalf("ingest = %+v", reg.IngestDef())
	}
	// Once attached the RUNNER is never replaced — a running reconcile loop owns the jobs it
	// started — but what the table DECIDES is taken again every tick.
	//
	// 🔴 That half was missing and it cost af-sandbox its ingest (2026-09-15): a stack update
	// registers a new task definition revision and deregisters the previous one, and an ingester
	// still naming the old one answers `InvalidParameterException: TaskDefinition is inactive`
	// for every press until the Control Plane is replaced.
	ssmc.Value = strings.Replace(raw, "af-ingest:3", "af-ingest:4", 1)
	r.Tick(t.Context())
	if attached != 1 {
		t.Errorf("the ingest runner was rebuilt (%d times)", attached)
	}
	if reg.IngestDef().TaskDef != "af-ingest:4" {
		t.Errorf("the runner still names %s, and the table says af-ingest:4", reg.IngestDef().TaskDef)
	}
	// A tick that changes nothing is not a change: the reloader logs adoptions.
	if r.Tick(t.Context()) {
		t.Error("an unchanged table reported a change")
	}
}
