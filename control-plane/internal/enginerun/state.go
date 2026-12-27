// Package enginerun is one self-hosted engine as this process runs it, and the registry of them:
// the state the gateway, the controller and the admin panel share, the choice and purchase of the
// box, and the poll that carries a changed engine table into a running process.
//
// It answers no HTTP and knows no member: who may ask, and what a refusal looks like on the wire,
// is package main's.
package enginerun

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/comfyguard"
	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginecatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginectl"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginedial"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginefleet"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginemode"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// State is one engine, fully wired: the ECS adapter, its controller, its
// demand counter and the key it presents upstream.
type State struct {
	Def  engine.Def
	ECS  *enginectl.ECS
	Ctrl *enginectl.Controller
	// Settings is where the mode lives. Held here rather than reached through Ctrl, which is
	// how it started: "what mode is this engine in" is a question about the engine, and making
	// the answer depend on whether a controller happens to exist means an admin toggle writes
	// a setting that nothing reads on any deployment that has no loop running. May be nil.
	Settings store.SettingsStore
	Demand   *enginectl.Demand
	APIKey   string // llama-server's --api-key, read from SSM at startup; "" = the engine has none
	// Catalog is what this engine may load (ADR 0072). Never nil, but its store may be — a CP
	// with no database answers "there are models" rather than stopping every engine.
	Catalog *enginecatalog.Catalog
	// SSM and ActiveParam are how the BOX is told what to load. Both empty on a dev CP with an
	// inline table: nothing is reading the parameter there.
	SSM         enginecatalog.SSMWriteAPI
	ActiveParam string
	// Pending is the other direction of the same conversation: what the INSTANCE says it has
	// not synced yet (ADR 0072 P2 欠落 7). nil on a CP with no AWS, and nil is "unknown",
	// which never holds a request.
	Pending *enginecatalog.Pending
	served  served
	// Classes is the GPU ladder (ADR 0074), which ADR 0075 turned into the offer list. Empty on
	// every deployment that declares none, and then nothing in class.go ever runs.
	//
	// 🔴 Read through ClassList() and written through setClasses(): this is the one part of
	// the engine table a running CP re-reads (reload.go), so it changes under
	// the controller, the gateway and the admin panel while they are looking at it.
	classesMu sync.RWMutex
	Classes   []engine.Class
	Cluster   string
	// Fleet is how this role buys, finds and ends its box (ADR 0077). nil on a CP with no AWS,
	// on a Fargate engine, and on a row whose stack has not been migrated to a launch template —
	// and nil is what makes "not one EC2 call" structural for all three.
	Fleet *enginefleet.Fleet
	// startMu serialises the buy. Two start paths can reach it within a second of each other —
	// the admin toggle starts the box itself because somebody is watching, and the controller's
	// next tick agrees — and two CreateFleet calls a second apart are two GPUs.
	startMu sync.Mutex
	// jobs records which membership submitted each ComfyUI prompt (internal/comfyguard); read
	// through JobOwners().
	jobsOnce sync.Once
	Jobs     *comfyguard.Owners
	// Offers is the state of rule 2 for the demand being served right now (ADR 0075 decision 5):
	// which offer the strategy was last written to, when, and what every earlier one answered.
	// Never nil, and inert for an engine that declares no offer — nothing consults it.
	Offers *engine.OfferRun
	// Audit is where "we moved to another offer" is written down. The controller has its own
	// handle on the same ledger; this one is here because the move is decided by the engine's
	// offer machinery rather than by the controller's judgement, and "why is this running on the
	// expensive box" has to be answerable afterwards.
	Audit enginectl.Auditor
	// appliedMu guards the swap wait below. It is the last of what ADR 0074 kept in memory about
	// the card: the rung this process had written to a capacity provider went with the provider
	// itself (ADR 0077 decision 8 — the declaration is the request now).
	appliedMu sync.Mutex
	// extWarm is the cached health answer an externally managed engine's panel row reports as
	// `warm` (ADR 0076 decision 8). Inert for every engine that has a controller.
	extWarm enginedial.WarmCache
	// ExtDown is the same idea for the GENERATION path: whether this external row was found not
	// answering, so the next request refuses at once instead of paying the probe again (ADR 0082
	// unresolved 1). Separate from extWarm because the two probes have different budgets — the
	// panel's is 2 seconds, the gateway's is 5 — and a panel load must not settle what a
	// generation is told, nor the other way round. Inert for every engine that has a controller.
	ExtDown enginedial.DownCache
	// Discover is the cached answer to the last press of the discovery button (ADR 0082
	// decisions 6 and 7, internal/enginedial). Inert for every row that is not an external comfy
	// one — nothing else ever populates it.
	Discover enginedial.DiscoverCache
	// Remote is the far deployment this row borrows from (ADR 0079). Non-nil ONLY for a row whose
	// lifecycle is `remote`; every method on it is nil-safe, so the branches that reach it do not
	// each need a guard. It owns the three things that differ from an external row: the token
	// exchange, the mirrored catalogue, and the warmth the far side reports.
	Remote *engine.Remote
	// swapWaitSince is when this process first refused to start because a box of the previous
	// rung was still registered. It bounds that wait (classSwapWaitMax): the end of the
	// wait belongs to AWS, and `scaleInAfter: -1` would otherwise make it never end.
	swapWaitSince time.Time
	// Inflight is the CP gateway's own count of requests it currently holds open for this row —
	// ADR 0084 decision 6-A's "A". Every row gets one, managed or not: the gateway proxies an
	// external or remote row's requests too (decision 8's gate 3 applies to all three
	// lifecycles), so all three can be waited on. Methods are nil-safe, like enginectl.Demand's,
	// for the test helpers that build a row by hand without wiring one.
	Inflight *InFlight
}

// Dial is this engine as internal/enginedial asks it.
func (e *State) Dial() enginedial.Target {
	return enginedial.Target{Def: e.Def, APIKey: e.APIKey}
}

// JobOwners is the engine's owner map, created on first use.
func (e *State) JobOwners() *comfyguard.Owners {
	e.jobsOnce.Do(func() {
		if e.Jobs == nil {
			e.Jobs = comfyguard.NewOwners()
		}
	})
	return e.Jobs
}

// served is which model this engine last answered with, and how often that changed.
//
// It exists because ADR 0072 decision 3 refuses to hide the price of `--models-max 1`: two
// sessions using two models take turns, and every turn costs an unload plus 267 seconds of
// weights going back into VRAM. A panel that showed only "warm" would show a healthy engine
// while every answer paid for a reload.
//
// In memory and nowhere else, like the demand window's buckets: a CP replaced a minute ago
// reports zero swaps while somebody is mid-conversation. The panel labels it accordingly rather
// than pretending the number spans the engine's life.
type served struct {
	mu    sync.Mutex
	model string
	swaps int
}

// NoteServed records the model an answer actually came back as. Only successful answers count:
// a 400 for a model the router does not hold did not move any weights.
func (e *State) NoteServed(model string, ok bool) {
	model = strings.TrimSpace(model)
	if model == "" || !ok {
		return
	}
	e.served.mu.Lock()
	defer e.served.mu.Unlock()
	if e.served.model != "" && e.served.model != model {
		e.served.swaps++
		log.Printf("%s: served model changed %s -> %s (%d swap(s) since this CP started)",
			e.Def.Key, e.served.model, model, e.served.swaps)
	}
	e.served.model = model
}

// ServedModel is the last model to answer, and the number of changes seen. The model is
// reported as "" once the engine is not warm — the box went away and took the weights with it,
// so naming one would tell the panel a request is cheap when it is a cold start.
func (e *State) ServedModel() (string, int) {
	e.served.mu.Lock()
	defer e.served.mu.Unlock()
	if e.Ctrl != nil && !e.Ctrl.Warmed() {
		return "", e.served.swaps
	}
	return e.served.model, e.served.swaps
}

// Mode is the engine's current mode, the stored setting winning over the stack's default.
//
// Whether anything here can start and stop the engine decides two of the answers, which is why
// it is asked rather than assumed (ADR 0076 decision 5): an externally managed engine defaults
// to `on` instead of `ondemand`, and a stored `ondemand` reads as `on` — there is no box to
// stop, and the value is reachable on such a row through a stack default or a client written
// before this distinction existed.
func (e *State) Mode(ctx context.Context) string {
	managed := e.ECS != nil
	if e.Settings != nil {
		if v, _ := e.Settings.GetSetting(ctx, SettingsFor(e.Def.Key).Mode); strings.TrimSpace(v) != "" {
			return enginemode.Read(v, managed)
		}
	}
	return enginemode.Read(e.Def.Mode, managed)
}

// warm is "does this engine have something loaded", answered the only way each kind of engine
// can answer it: a managed one has a controller keeping the flag on its own tick, and an
// external one has nothing but the health endpoint. False for an engine that has neither,
// which is the honest answer — no observation was made.
//
// NegativeAlways is what this engine's administrator excludes from every image (ADR 0072
// follow-up, negative prompts). "" when nothing was configured, when the settings store is
// absent (tests), and for an engine whose settings have no such row.
//
// Read on the catalogue path rather than held in memory: it changes from a text box in the admin
// panel, and the Agent's own catalogue cache is what bounds how often it is asked for (10
// minutes) — the same TTL that already bounds a model being enabled.
func (e *State) NegativeAlways(ctx context.Context) string {
	// A borrowed engine's exclusion list is the FAR administrator's, and it rides on the catalogue
	// this row mirrors (ADR 0079 decision 7). Reading the local setting instead would answer with
	// something nobody on the deployment that owns the engine can see — and writing one is refused
	// for the same reason.
	if e.Def.Remote() {
		return e.Remote.NegativeAlways()
	}
	keys := SettingsFor(e.Def.Key)
	if e.Settings == nil || keys.Negative == "" {
		return ""
	}
	v, _ := e.Settings.GetSetting(ctx, keys.Negative)
	return strings.TrimSpace(v)
}

func (e *State) Warm(ctx context.Context) bool {
	if e.Ctrl != nil {
		return e.Ctrl.Warmed()
	}
	// 🔴 A REMOTE row is neither of the other two answers, and this is the site ADR 0079's review
	// found broken: probing it would be the health call decision 5 refuses — from the admin panel,
	// on every load — and answering false would report every borrowed engine cold for ever. The
	// far deployment already publishes its own observation in the catalogue this row mirrors
	// (ADR 0079 decision 10), so warmth is READ rather than asked for.
	if e.Def.Remote() {
		return e.Remote.Warm()
	}
	if !e.Def.External() {
		return false
	}
	return e.extWarm.Get(ctx, e.Dial())
}

// ControlCfg is the tuning that governs this engine, whether or not a controller is running.
// Falling back to the stack's declaration rather than to a zero value matters: the admin panel
// reads the idle window out of this to say when the engine will stop by itself, and a zero
// there is configured to mean "never stops", which is the opposite of the truth for a managed
// engine that simply has no loop attached in this process.
func (e *State) ControlCfg(ctx context.Context) enginectl.Config {
	var cfg enginectl.Config
	if e.Ctrl != nil {
		cfg = e.Ctrl.Cfg
	} else {
		cfg = ControlCfgFor(e.Def)
	}
	return enginectl.ConfigWithStoredIdle(ctx, cfg, e.Settings, SettingsFor(e.Def.Key).Idle)
}

// ModelIDs are the ids this engine's provider offers, as <provider>/<id>. Read from the
// CATALOGUE, not from the stack (ADR 0072 decision 1): a model an administrator switched off
// is not something a session should find in its launch menu, and the stack no longer knows
// which those are.
func (e *State) ModelIDs(ctx context.Context) []string {
	provider := e.Def.Provider
	if provider == "" {
		provider = e.Def.Key
	}
	rows := e.Catalog.Enabled(ctx)
	out := make([]string, 0, len(rows))
	for _, m := range rows {
		if enginecatalog.IsLora(m) {
			continue
		}
		if id := strings.TrimSpace(m.ID); id != "" {
			out = append(out, provider+"/"+id)
		}
	}
	return out
}

// ModelLabel is the member-facing name (ADR 0090 decision 2) for one of this engine's ids.
//
// "" for an id the catalogue does not hold — a model disabled after it was loaded, or a name the
// router answered with that was never a catalogue row — and for a row nobody has read a model
// page for. Every reader falls back to the id in both cases, which is what ADR 0090 asks of an
// absent label and is the behaviour that existed before the field did.
func (e *State) ModelLabel(ctx context.Context, id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	for _, m := range e.Catalog.Enabled(ctx) {
		if m.ID == id {
			return enginecatalog.Label(m)
		}
	}
	return ""
}

// PublishActiveSet writes this engine's active set where its box reads it.
func (e *State) PublishActiveSet(ctx context.Context) error {
	if e.SSM == nil || e.ActiveParam == "" {
		return nil // an inline dev table, or a CP with no AWS: nothing reads it
	}
	return enginecatalog.PublishActiveSet(ctx, e.SSM, e.ActiveParam, e.Def.Key, e.Catalog.List(ctx))
}

// LogKey names one engine in a log line, for every lifecycle.
//
// 🔴 eng.ECS.LogKey() is nil-safe but ANONYMOUS: a row with no ECS adapter — external, and every
// borrowed row — prints as the bare word "engine", so two roles borrowed from the same fleet
// cannot be told apart in the one place an operator learns that a borrowed role is misbehaving
// (ADR 0079 review R11).
func (e *State) LogKey() string {
	if e == nil {
		return "engine"
	}
	if e.ECS != nil {
		return e.ECS.LogKey()
	}
	if k := strings.TrimSpace(e.Def.Key); k != "" {
		return "engine " + k
	}
	return "engine"
}

// EnsureStarted moves the desired count to 1 when it is not there already. It reads the
// service through the adapter's short cache first, so a hundred requests arriving during a
// cold start make one UpdateService call between them rather than a hundred.
func (e *State) EnsureStarted(ctx context.Context) error {
	// Nothing here owns this engine (ADR 0076 decision 4), so there is nothing to wait for: a
	// LAN ComfyUI that is not answering does not come up because the fleet held the request.
	// `engine_waking` would be worse than useless — the provider retries it for sixteen minutes
	// (ADR 0071 decision 5), a budget meant for buying a box and pulling weights from S3 — so
	// this fails at once and names the URL and the path the operator has to go and look at.
	if e.ECS == nil {
		return errors.New(enginedial.UnreachableMsg(e.Def))
	}
	view, err := e.ECS.View(ctx)
	if err != nil {
		if ctx.Err() != nil {
			// The caller's own wait ended mid-read: "not yet", so ensureReady's loop reports the
			// wait running out (errEngineWaking, which a client retries) rather than a service
			// that could not be read (engine_unavailable, which it does not).
			return nil
		}
		return fmt.Errorf("could not read the engine service: %w", err)
	}
	if view.State == "none" {
		return errors.New("the engine's ECS service does not exist")
	}
	if view.Desired >= 1 {
		return nil
	}
	// The third start path, and it needs the same gate as the controller's and the admin
	// panel's (ADR 0074 decision 4): a request arriving right after an instance class change
	// would otherwise buy the previous rung's box, or collide with the one still draining.
	//
	// Not an error. The caller is a wait loop that polls this, so "not yet" means it comes back
	// — and the request ends in the retryable `503 engine_waking` the provider already knows
	// how to answer, rather than in a failure that names a class change nobody asked about.
	if e.Offers.StartInFlight() {
		// The box for this start is bought and is joining the cluster (ADR 0077 decision 2). The
		// controller finishes it; asking the gate again here would begin the walk again on every
		// poll of this wait loop, which is every three seconds for as long as the request is
		// held — and each lap of it would buy a GPU.
		return nil
	}
	if ok, why := e.StartGate(ctx); !ok {
		log.Printf("%s: a request is waiting, but the start is held back (%s)", e.ECS.LogKey(), why)
		return nil
	}
	// Through the engine's own start, like the other two: the gate above has just chosen an
	// offer, and this is where the box is bought and — once it has registered — the desired
	// count written (ADR 0077 decisions 1 and 2). Moving the count alone here would ask for a
	// task on a cluster with no box in it.
	if err := e.StartEngine(ctx); err != nil {
		if errors.Is(err, engine.ErrBoxRegistering) {
			// Half done and not an error: the box is bought and the desired count follows on the
			// controller's next tick. The caller is a wait loop, so "not yet" is an answer it
			// already knows how to hold — the same shape as the start gate's refusal above.
			log.Printf("%s: a request is waiting; its box is bought and registering", e.ECS.LogKey())
			return nil
		}
		return fmt.Errorf("could not start the engine: %w", err)
	}
	log.Printf("%s: started on demand", e.ECS.LogKey())
	return nil
}

// WarmProbe is the controller's readiness gate for this engine.
//
// Without a WarmPath it is the same health check the gateway waits on, so the two cannot
// disagree about whether the engine is up. With one — the llm role, which is a llama.cpp ROUTER
// since ADR 0072 P1 — health and warmth stop being the same question: measured on b10853, a
// router holding NO models at all answers /health with {"status":"ok"}. Reading warmth off that
// would report an engine as ready through its whole 527-second cold start, tell the panel it is
// warm while nothing is loaded, and defuse the `unwarmed` rule that exists to stop a box which
// reached RUNNING and never came up.
func (e *State) WarmProbe(ctx context.Context, _ bool) bool {
	if strings.TrimSpace(e.Def.WarmPath) == "" {
		return enginedial.Healthy(ctx, e.Dial())
	}
	return len(enginedial.LoadedModels(ctx, e.Dial())) > 0
}
