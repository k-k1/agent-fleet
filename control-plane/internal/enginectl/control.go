// control.go — the on-demand controller for the VOICEVOX engine (ADR 0070 P1).
//
// The engine is an ECS service that costs about $0.12 an hour while it runs and nothing
// while it does not, so it is started when somebody wants to be read to and stopped once
// the room goes quiet. Three parts, deliberately separated:
//
//   - Demand records *intent*: the characters of every synthesis request that would
//     have gone to the engine had it been up, never where the request actually went.
//     Counting the outcome flaps by construction — while the VOICEVOX engine starts, every
//     request is served by Polly, so demand would read as zero for exactly the two minutes
//     that matter and the controller would stop what it just started. For an inference
//     engine intent and request are the same thing (there is no Polly standing in), which
//     is why the unit of demand is the caller's to define.
//   - decide is the whole judgement, as a pure function over one snapshot,
//     so the rules can be read and table-tested without AWS.
//   - Controller is the shell around it: it polls the service, applies the decision,
//     warms a fresh engine before anyone is told it is ready, and audits every automatic
//     start and stop — a bill nobody can explain is a bill nobody trusts.
package enginectl

import (
	"context"
	"errors"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginemode"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Settings names the three rows one engine keeps in the settings store. Values rather
// than constants because there is more than one engine now and each keeps its own; the
// VOICEVOX names are frozen at what ADR 0070 shipped, so no deployment has to migrate a
// setting to gain this.
//
//   - Mode:     off | on | ondemand — the admin's intent (the desired count is not).
//   - ModeAt:   when mode was last written (unix seconds). The undo window of decision 5
//     debounces the stop that follows an explicit OFF, and the window has to survive the CP
//     restart that would otherwise cancel it.
//   - DemandAt: the last demand timestamp (unix seconds). Held in memory only, a restarted
//     CP reads "no demand" and stops an engine out from under somebody who is using it.
//
// Settings names the settings rows one engine owns. `Negative` is empty for VOICEVOX,
// which has nothing to exclude from a voice — a row name that is never read and never written.
type Settings struct{ Mode, ModeAt, DemandAt, Negative, Idle string }

// --- demand -------------------------------------------------------------------

// demandBucket is the resolution the rolling window is kept at. Per-request samples
// would be unbounded; 10-second buckets hold the 5-minute window in 30 entries.
const demandBucket = 10 * time.Second

// demandWriteEvery throttles the persisted timestamp to one write a minute (decision 6).
// The value is only ever compared against an idle window measured in minutes, so a minute
// of staleness changes no decision, and a synthesis request must not pay a DB write.
const demandWriteEvery = time.Minute

// Demand is the intent counter: a rolling character window for the start trigger and a
// last-wanted timestamp for the idle window. Safe for concurrent use — every synthesis
// request touches it.
type Demand struct {
	mu        sync.Mutex
	buckets   map[int64]int // unix second / bucket -> units of intent
	last      time.Time     // most recent intent seen by this process
	persisted time.Time     // last value written to the store
	window    time.Duration
	// key is the settings row the last-wanted mark is persisted under. Per engine, because
	// two engines sharing one row would each read the other's activity as their own.
	key      string
	settings store.SettingsStore // nil = nothing to persist to (tests, unmanaged engines)
	Now      func() time.Time    // test seam
	// since is when THIS PROCESS started counting. The buckets are in memory and nothing
	// else, so a CP that was replaced two minutes ago honestly reports "0 requests in the
	// last 5 minutes" while somebody is mid-conversation with the engine. Only the mark is
	// persisted (decision 6), and widening the window would not help — the counts are simply
	// not there. Anything that displays units() has to display this next to it, or the panel
	// states a confident zero it has no basis for.
	since time.Time
}

func NewDemand(settings store.SettingsStore, key string, window time.Duration) *Demand {
	return &Demand{
		buckets: map[int64]int{}, window: window, key: key, settings: settings,
		Now: time.Now, since: time.Now(),
	}
}

// Record adds one request's units of demand to the window and refreshes the last-wanted
// mark. The unit is the caller's: characters for speech, one per request for inference.
// The store write is throttled and detached from the request's cancellation: a client that
// hangs up mid-sentence still wanted to be read to.
func (d *Demand) Record(ctx context.Context, units int) {
	if d == nil || units <= 0 {
		return
	}
	now := d.Now()
	d.mu.Lock()
	d.buckets[now.UnixNano()/int64(demandBucket)] += units
	d.last = now
	cutoff := now.Add(-d.window).UnixNano() / int64(demandBucket)
	for k := range d.buckets {
		if k < cutoff {
			delete(d.buckets, k)
		}
	}
	write := d.settings != nil && (d.persisted.IsZero() || now.Sub(d.persisted) >= demandWriteEvery)
	if write {
		d.persisted = now
	}
	d.mu.Unlock()
	if write {
		if err := d.settings.SetSetting(context.WithoutCancel(ctx), d.key, strconv.FormatInt(now.Unix(), 10)); err != nil {
			log.Printf("engine: recording demand for %s failed: %v", d.key, err)
		}
	}
}

// CountedFor is how much of the window this process can actually speak for: the whole window
// once it has been up that long, less than that right after a restart, and zero when there is
// no counter at all. A caller rendering units() must render this too — see `since`.
func (d *Demand) CountedFor() time.Duration {
	if d == nil || d.since.IsZero() {
		return 0
	}
	if up := d.Now().Sub(d.since); up < d.window {
		if up < 0 {
			return 0
		}
		return up
	}
	return d.window
}

// Units is the demand inside the rolling window.
func (d *Demand) Units() int {
	if d == nil {
		return 0
	}
	now := d.Now()
	cutoff := now.Add(-d.window).UnixNano() / int64(demandBucket)
	d.mu.Lock()
	defer d.mu.Unlock()
	total := 0
	for k, n := range d.buckets {
		if k >= cutoff {
			total += n
		}
	}
	return total
}

// LastAt is the most recent intent this process has seen, merged with the stored value.
// The merge is what makes two CP replicas safe during a deployment: neither can stop the
// engine on the strength of its own short memory. A zero return means nobody has ever
// stamped it, which the decision function treats as "stamp only, judge nothing".
func (d *Demand) LastAt(ctx context.Context) time.Time {
	if d == nil {
		return time.Time{}
	}
	d.mu.Lock()
	last := d.last
	d.mu.Unlock()
	if d.settings == nil {
		return last
	}
	v, _ := d.settings.GetSetting(ctx, d.key)
	if secs, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && secs > 0 {
		if stored := time.Unix(secs, 0); stored.After(last) {
			return stored
		}
	}
	return last
}

// Stamp writes the current time as demand without counting characters. Used on the
// controller's first pass when nothing is stored yet: it must not judge on that pass, and
// leaving the mark unset would make every later pass the first one.
func (d *Demand) Stamp(ctx context.Context) {
	if d == nil {
		return
	}
	now := d.Now()
	d.mu.Lock()
	if now.After(d.last) {
		d.last = now
	}
	d.persisted = now
	d.mu.Unlock()
	if d.settings == nil {
		return // nothing to persist to; the in-memory mark is all there is
	}
	if err := d.settings.SetSetting(ctx, d.key, strconv.FormatInt(now.Unix(), 10)); err != nil {
		log.Printf("engine: stamping demand for %s failed: %v", d.key, err)
	}
}

// --- the decision -------------------------------------------------------------

// What the controller may do to the desired count, and why. The reason is not decoration:
// it is what lands in the audit ledger next to a charge, and "deadline" is the one the
// shell has to treat differently (it is a failure, and failures cool down).
const (
	actionNone  = "none"
	actionStart = "start"
	actionStop  = "stop"

	ReasonNoService  = "no_service"     // INACTIVE or missing: nothing to drive
	ReasonOff        = "off"            // mode off, engine already stopped
	ReasonOffGrace   = "off_grace"      // mode off inside the undo window
	ReasonAdminOff   = "admin_off"      // mode off, undo window expired
	ReasonAdminOn    = "admin_on"       // mode on, engine not running
	ReasonOn         = "on"             // mode on, engine already running
	ReasonCooldown   = "cooldown"       // a start failed recently
	ReasonDemand     = "demand"         // the rolling window crossed the threshold
	ReasonBelow      = "below_start"    // not enough intent to be worth the money
	ReasonIdle       = "idle"           // nobody has wanted it for the idle window
	ReasonInUse      = "in_use"         // somebody wanted it inside the idle window
	ReasonDeadline   = "start_deadline" // desired 1 but never became running
	ReasonNoIdleStop = "idle_disabled"  // the idle window is 0, so never stop
	ReasonFirstPass  = "first_pass"     // no demand mark yet: stamp, judge nothing
	ReasonDraining   = "draining"       // stopped, but the box has not gone yet
	ReasonNoModel    = "no_model"       // the catalogue is empty: nothing to serve at any price
	ReasonNoOffer    = "no_offer"       // Controller.StartGate refused: no declared offer fits, and only an operator can change that
	ReasonUnwarmed   = "unwarmed"       // RUNNING for longer than a start takes, and still not answering
)

// Config is the controller's tuning, all of it from the environment.
type Config struct {
	Interval   time.Duration // how often the controller looks (0 = the controller does not run)
	Window     time.Duration // the rolling demand window (decision 4)
	StartUnits int           // units of intent inside the window that buy a start
	Idle       time.Duration // stop after this long without intent; 0 = never stop
	Deadline   time.Duration // a start that has not become running by now has failed
	Cooldown   time.Duration // base wait after a failed start, doubling per consecutive failure
	OffGrace   time.Duration // the undo window on an explicit OFF (decision 5)
}

// snapshot is everything the decision is allowed to look at.
type snapshot struct {
	state       string    // running | starting | draining | stopped | none
	desired     int32     // the service's desired count
	lastStart   time.Time // when the running deployment was created (DescribeServices)
	mode        string    // off | on | ondemand
	modeAt      time.Time // when the mode was last written; zero = long ago
	lastDemand  time.Time // most recent intent; zero = never stamped
	windowUnits int       // units of intent inside cfg.window
	failures    int       // consecutive failed starts
	lastFailure time.Time
	// noModels says the engine's catalogue holds nothing enabled (ADR 0072 decision 1(c)).
	// Stated in the negative so the zero value — every engine that has no catalogue at all,
	// VOICEVOX included — means "there is something to serve" and behaves exactly as before.
	noModels bool
	// warm is whether the engine has actually answered since it came up, and unwarmedSince is
	// the moment the clock on "it has not" started: the latest of the running deployment's
	// creation, this process's own start, and the last time the engine WAS warm.
	//
	// Both exist because of a failure measured on the dev deployment (ADR 0072's P0
	// measurements): a task that started before the Control Plane had published the active set
	// came up as the idle placeholder, reached RUNNING, and never warmed. `starting` is the
	// only state the start deadline covered, so nothing ever judged it — the box billed at
	// $1.26/hour and the panel said "preparing" for as long as anybody left it.
	//
	// The zero value means "do not judge", which is what every caller that does not track it
	// gets (the VOICEVOX controller, and every table case written before this).
	warm          bool
	unwarmedSince time.Time
}

// decide is the whole of the controller's judgement (decisions 5 and 9).
//
// Invariants worth keeping when this is edited:
//   - the idle window is clamped to no less than the start deadline, or a window shorter
//     than a cold start stops the service while it is still starting and the next sentence
//     starts it again — a flap the intent rule cannot prevent;
//   - a stop for the mode being off waits out the undo window, because the UI lets somebody
//     press OFF and then ON again and the second press must not cost a 2 GB pull;
//   - with no demand mark stored, nothing is decided at all;
//   - `draining` (ADR 0071 decision 7) is a kind of stopped, NOT a kind of running. The
//     desired count is already 0, so there is nothing left to stop, and a start from here is
//     the cheap one — the box, its image layers and its model file are all still there.
//     Reading it as running instead would make the controller try to "stop" an engine that
//     is already stopping, once per tick, for the seven minutes AWS takes.
func decide(now time.Time, s snapshot, cfg Config) (action, reason string) {
	if s.state == "" || s.state == "none" {
		return actionNone, ReasonNoService
	}
	// The desired count, not the state: `draining` and `stopped` are both desired 0.
	up := s.desired >= 1

	if s.mode == enginemode.Off {
		if !up {
			return actionNone, ReasonOff
		}
		// The undo window is a debounce of the desired count, not a delay of the stop:
		// return to ON inside it and the count never moved, so the restart costs nothing.
		// It is a minute rather than the idle window's thirty because while the mode is
		// off routing sends everything to Polly anyway — an engine kept alive during the
		// grace is of no use to anybody, it is only cheaper to keep than to buy again.
		if cfg.OffGrace > 0 && !s.modeAt.IsZero() && now.Sub(s.modeAt) < cfg.OffGrace {
			return actionNone, ReasonOffGrace
		}
		return actionStop, ReasonAdminOff
	}

	// Nothing in the catalogue: there is no price at which this box is worth buying (ADR 0072
	// decision 1(c)). It is checked BELOW the off branch so an engine an administrator switched
	// off still audits as `admin_off` — the reason lands next to a charge and the two facts are
	// different — and ABOVE the mode branches because `on` otherwise starts the placeholder
	// container. That placeholder is the trap: it reaches RUNNING and never warms, and
	// `running && !warmed` is not a failure state, so the controller would re-examine it every
	// five seconds for ever while the deployment pays $1.26/hour for `sleep infinity`.
	//
	// Stopping (rather than merely not starting) is deliberate: an engine that was up when its
	// last model was disabled is the same waste, and the administrator who disabled it is the
	// one who asked for this.
	if s.noModels {
		if up {
			return actionStop, ReasonNoModel
		}
		return actionNone, ReasonNoModel
	}

	// RUNNING but never able to answer, for longer than a start is allowed to take. This is a
	// FAILED START that happens to have reached RUNNING first, and it is treated as one:
	// stopped, counted, and cooled down, so `mode=on` retries with a backoff instead of paying
	// for a wedged task for ever.
	//
	// The clock starts at the LATEST of the deployment's creation, this process's start and the
	// last time the engine was warm — never at "it is not warm right now". Judging on the
	// instant would stop a healthy engine over one failed probe, and judging from the
	// deployment alone would stop a healthy one on the first tick after a CP restart.
	if up && s.state == "running" && !s.warm && cfg.Deadline > 0 &&
		!s.unwarmedSince.IsZero() && now.Sub(s.unwarmedSince) >= cfg.Deadline {
		return actionStop, ReasonUnwarmed
	}

	if s.mode == enginemode.On {
		if up {
			return actionNone, ReasonOn
		}
		if cooldownLeft(now, s, cfg) > 0 {
			return actionNone, ReasonCooldown
		}
		return actionStart, ReasonAdminOn
	}

	// ondemand
	if up {
		// A service that cannot place its task sits at desired 1 forever and eventually
		// starts an engine nobody is waiting for. Give up instead, and let the cooldown
		// keep the next sentence from buying another 2 GB pull straight away.
		if s.state == "starting" && !s.lastStart.IsZero() && cfg.Deadline > 0 && now.Sub(s.lastStart) >= cfg.Deadline {
			return actionStop, ReasonDeadline
		}
		if cfg.Idle <= 0 {
			return actionNone, ReasonNoIdleStop
		}
		if s.lastDemand.IsZero() {
			return actionNone, ReasonFirstPass
		}
		// IdleWindow, not the raw cfg.idle: the admin panel counts down to the same
		// moment and the two must not drift (uptime.go).
		if now.Sub(s.lastDemand) >= IdleWindow(cfg) {
			return actionStop, ReasonIdle
		}
		return actionNone, ReasonInUse
	}
	if cooldownLeft(now, s, cfg) > 0 {
		return actionNone, ReasonCooldown
	}
	if cfg.StartUnits > 0 && s.windowUnits >= cfg.StartUnits {
		return actionStart, ReasonDemand
	}
	if s.state == "draining" {
		// Not "below_start": the two look the same from the desired count and cost very
		// differently, and an operator reading the log needs to know a box was sitting there
		// unused when nobody asked for it.
		return actionNone, ReasonDraining
	}
	return actionNone, ReasonBelow
}

// cooldownMaxDoublings caps the doubling at 16x the base (four hours at the default 15
// minutes). A failure that has repeated five times is not going to be fixed by waiting
// longer, and an unbounded cooldown would hide a recovered service for a day.
const cooldownMaxDoublings = 4

// cooldownLeft is how much of the post-failure cooldown is still to run.
func cooldownLeft(now time.Time, s snapshot, cfg Config) time.Duration {
	if s.failures <= 0 || s.lastFailure.IsZero() || cfg.Cooldown <= 0 {
		return 0
	}
	d := cfg.Cooldown * time.Duration(int64(1)<<min(s.failures-1, cooldownMaxDoublings))
	if left := s.lastFailure.Add(d).Sub(now); left > 0 {
		return left
	}
	return 0
}

// --- the shell ----------------------------------------------------------------

// Auditor is the audit ledger, narrowed to the one method the controller needs so a
// test can pass a recorder.
type Auditor interface {
	InsertAudit(context.Context, store.AuditLog) error
}

// Controller is the loop around decide: read the service, decide, act,
// warm, audit. One per engine.
type Controller struct {
	eng  *ECS
	keys Settings
	// warmup answers "has this engine actually served something since it came up". It is
	// separate from ECS RUNNING because RUNNING only says the container started: VOICEVOX
	// answers /version before any voice model is loaded, and llama-server binds its port
	// before the weights are in VRAM (the measured 267 seconds of a 527-second cold start).
	// nil = the engine has no such gap and is ready as soon as it is running.
	//
	// It is called on EVERY tick, warm or not — the point is also to notice the engine going
	// away — and is passed the current verdict so the expensive half (VOICEVOX's throwaway
	// synthesis) runs only on the way up.
	warmup func(ctx context.Context, alreadyWarm bool) bool
	// HasModels answers "is there anything this engine could serve" (ADR 0072). nil = the
	// engine has no catalogue — VOICEVOX, and any engine on a CP with no store — and is then
	// treated as having something, so nothing about those engines changes.
	HasModels func(ctx context.Context) bool
	// StartGate is asked immediately before a start and can refuse it, returning the reason
	// (ADR 0074). It is not part of decide because it is not a judgement over a
	// snapshot: it calls AWS — it re-applies the chosen instance class — and that function is
	// deliberately pure. nil = no gate, which is every engine without a GPU ladder.
	StartGate func(ctx context.Context) (bool, string)
	// StartWith replaces the plain desired 0 → 1 for an engine that buys its own box: it walks
	// the offer list, buys one instant fleet per offer, and writes the desired count only once
	// the box has registered with the cluster (ADR 0077 decisions 1 and 2). nil = every engine
	// without offers, which keeps exactly the start path it had.
	StartWith func(ctx context.Context) error
	// StartSettling reports whether a start is in flight — a box is bought and the desired count
	// is waiting for it to register. It suppresses the start gate on the retries: the gate has
	// already chosen the offer and the money is already spent, so re-running it every five
	// seconds would begin the walk again and buy a second GPU. nil = no offers.
	StartSettling func() bool
	// BoxStep is ADR 0077 decision 5, asked on every tick: the box goes when the service does,
	// and a ghost either side of that is repaired. It is the controller's because the idle window
	// is — nothing else knows the engine has been asked for nothing for half an hour. nil = an
	// engine that owns no box.
	BoxStep func(ctx context.Context, view ServiceView)
	// RebuildStep is ADR 0077 decision 4, asked on every tick while the service wants a task. It
	// is given whether THIS tick saw the replacement transition (see noteReplacement), because
	// that is a fact about two consecutive observations and only the controller holds them. It
	// answers with the rebuild walk's error: an interruption is not a failure, a rebuild that
	// cannot get a box is. nil = an engine that owns no box.
	RebuildStep func(ctx context.Context, view ServiceView, replaced bool) error
	Demand      *Demand
	settings    store.SettingsStore
	audit       Auditor
	// Uptime is where each tick's observation is recorded (uptime.go). nil = not
	// recorded, which is what the VOICEVOX engine does: its panel has no heatmap, and an
	// INSERT every 30 seconds for a series nothing reads is a cost with no reader.
	Uptime UptimeStore
	Cfg    Config
	Now    func() time.Time // test seam

	mu          sync.Mutex
	warm        bool
	failures    int
	lastFailure time.Time
	prevState   string    // the service state at the previous tick, for spotting a replacement
	lastSample  time.Time // when this process last recorded an observation; zero = never
	// lastWarmAt is when this process last saw the engine answer, and watchSince is when it
	// started looking. Together they are what stops the "running but never warm" rule from
	// firing on a healthy engine right after a CP restart — see snapshot.unwarmedSince.
	lastWarmAt time.Time
	watchSince time.Time
	// memberState/memberDesired are the RAW service view this tick just observed, cached for
	// the member-facing row to read (ADR 0084 decision 3). A member request must not call
	// c.eng.View itself: viewTTL is 3s and the events tick is 4s, so a fresh call per
	// subscriber per tick would turn one admin panel's DescribeServices rate into one per
	// member with a tab open (ecs.go's note on the TTS mistake this repeats otherwise).
	// memberAt is zero until the first tick lands, which the member row reads as "say nothing"
	// rather than a guess.
	memberState   string
	memberDesired int32
	memberAt      time.Time
}

// NoteMemberSnapshot records what THIS tick observed, for MemberSnapshot to read. Called only
// from tick, never from a member request.
func (c *Controller) NoteMemberSnapshot(state string, desired int32, at time.Time) {
	c.mu.Lock()
	c.memberState, c.memberDesired, c.memberAt = state, desired, at
	c.mu.Unlock()
}

// MemberSnapshot is the controller's last observation, or ok=false before the first tick — see
// the field comments above. nil-safe: an unmanaged row (external, remote) has no controller at
// all, and its member row must omit state/stop_eta outright rather than call this.
func (c *Controller) MemberSnapshot() (state string, desired int32, ok bool) {
	if c == nil {
		return "", 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.memberState, c.memberDesired, !c.memberAt.IsZero()
}

// NewController wires one engine's parts together. warmup may be nil.
func NewController(eng *ECS, keys Settings, warmup func(context.Context, bool) bool,
	demand *Demand, settings store.SettingsStore, audit Auditor, cfg Config) *Controller {
	return &Controller{
		eng: eng, keys: keys, warmup: warmup, Demand: demand,
		settings: settings, audit: audit, Cfg: cfg, Now: time.Now,
		watchSince: time.Now(),
	}
}

// The bounds an administrator's idle window is held to.
const (
	IdleMinSeconds = 60
	IdleMaxSeconds = 24 * 60 * 60
)

// ConfigWithStoredIdle is cfg with the idle window an administrator stored, when there is a usable one.
func ConfigWithStoredIdle(ctx context.Context, cfg Config, settings store.SettingsStore, key string) Config {
	if settings == nil || key == "" {
		return cfg
	}
	v, err := settings.GetSetting(ctx, key)
	if err != nil || strings.TrimSpace(v) == "" {
		return cfg
	}
	seconds, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || seconds < IdleMinSeconds || seconds > IdleMaxSeconds {
		return cfg
	}
	cfg.Idle = time.Duration(seconds) * time.Second
	return cfg
}

// Warmed reports whether the engine has actually served something since it last came up.
// It is the gate behind ttssrv.Server.VoicevoxReady and behind the /engine/* gateway's "is it up
// yet", so an engine that is RUNNING but has not loaded its model still reads as not ready.
func (c *Controller) Warmed() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.warm
}

func (c *Controller) setWarm(v bool) {
	c.mu.Lock()
	if v {
		// Stamped on every warm observation, not only on the transition: it is the moment the
		// "has not answered for too long" clock restarts from.
		c.lastWarmAt = c.Now()
	}
	if c.warm != v {
		c.warm = v
		if v {
			log.Printf("%s: warmed up (ready)", c.eng.LogKey())
		}
	}
	c.mu.Unlock()
}

// NoteFailedStart counts one more start in a row that did not work, which is what the cooldown
// grows with.
func (c *Controller) NoteFailedStart(at time.Time) {
	c.mu.Lock()
	c.failures, c.lastFailure = c.failures+1, at
	c.mu.Unlock()
}

// FailureStreak is how many starts in a row have failed, and when the last one did.
func (c *Controller) FailureStreak() (int, time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failures, c.lastFailure
}

// NoteAdminAction clears the failure streak when a person takes over. A cooldown is there
// to stop an automatic retry loop, never to refuse an admin who pressed the button.
func (c *Controller) NoteAdminAction() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.failures, c.lastFailure = 0, time.Time{}
	c.mu.Unlock()
}

// Run drives one tick per interval until ctx ends. While the engine is starting, or running
// but not yet warm, it looks more often: those are the seconds somebody spends waiting on a
// worse answer (Polly reading, or a held-open request), and the interval is otherwise sized
// for a quiet deployment.
func (c *Controller) Run(ctx context.Context) {
	if c.Cfg.Interval <= 0 {
		return
	}
	for {
		next := c.Tick(ctx)
		t := time.NewTimer(next)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

const busyInterval = 5 * time.Second

// Tick performs one round and returns how long to wait before the next one.
func (c *Controller) Tick(ctx context.Context) time.Duration {
	view, err := c.eng.View(ctx)
	if err != nil {
		log.Printf("%s: describing the engine service failed: %v", c.eng.LogKey(), err)
		return c.Cfg.Interval
	}
	now := c.Now()
	// The member row's whole source (ADR 0084 decision 3), stamped before any of the judgement
	// below — even a first pass with nothing stamped yet observed the service just as well as
	// any other tick.
	c.NoteMemberSnapshot(view.State, view.Desired, now)
	replaced := c.noteReplacement(ctx, view)
	// The RAW state, not engineadmin.DisplayState's: the heatmap records what the hardware did,
	// and the display state is a statement about the button that was just pressed.
	// Deliberately above the first-pass return below — that tick observed the engine just as
	// well as any other, it merely has nothing to decide.
	c.recordUptime(ctx, now, view.State)
	// The box's own lifecycle, before any decision is taken about the service: a box with no
	// task on it is costing money whatever the mode says, and the ordinary departure is exactly
	// this — the tick after the one that wrote desired 0 (ADR 0077 decision 5).
	if c.BoxStep != nil {
		c.BoxStep(ctx, view)
	}
	// The box was taken away, or a rebuild is already walking (ADR 0077 decision 4). Above the
	// mode and the demand on purpose: what this answers is "the hardware under a task the service
	// still wants has gone", which is true whatever the operator has since asked for — and a
	// rebuild left un-walked is an engine `starting` for ever. Called at every desired count,
	// because a rebuild the operator switched off mid-flight has a box to end.
	if c.RebuildStep != nil {
		if err := c.RebuildStep(ctx, view, replaced); err != nil && !errors.Is(err, engine.ErrBoxRegistering) {
			// A rebuild that could not get a box IS a failed start (decision 4), so the cooldown
			// governs when the next one may try. An interruption itself never reaches here.
			log.Printf("%s: the rebuild after an interruption failed: %v", c.eng.LogKey(), err)
			c.NoteFailedStart(now)
		}
	}
	mode := enginemode.Read(c.setting(ctx, c.keys.Mode), true)
	lastDemand := c.Demand.LastAt(ctx)
	if lastDemand.IsZero() {
		// First pass with nothing stored: stamp and judge nothing. Anything else stops an
		// engine somebody may be listening to, on the strength of a value that was never
		// written down.
		c.Demand.Stamp(ctx)
		return c.Cfg.Interval
	}
	// Outside the lock: this reads the catalogue (a cached database query), and c.mu guards
	// only the failure counters and the warm flag.
	noModels := c.HasModels != nil && !c.HasModels(ctx)
	c.mu.Lock()
	snap := snapshot{
		state: view.State, desired: view.Desired, lastStart: view.LastStart,
		mode: mode, modeAt: c.settingTime(ctx, c.keys.ModeAt),
		lastDemand: lastDemand, windowUnits: c.Demand.Units(),
		failures: c.failures, lastFailure: c.lastFailure,
		noModels: noModels,
		warm:     c.warm,
	}
	snap.unwarmedSince = latestTime(view.LastStart, c.watchSince, c.lastWarmAt)
	c.mu.Unlock()

	cfg := ConfigWithStoredIdle(ctx, c.Cfg, c.settings, c.keys.Idle)
	action, reason := decide(now, snap, cfg)
	// The gate is consulted after the decision, never inside it: what it does — waiting for a
	// box of the previous instance class to leave, and re-applying the class — is an act with
	// AWS in it, and decide is a pure function over one snapshot (ADR 0074).
	if action == actionStart && c.StartGate != nil && !c.isSettling() {
		if ok, why := c.StartGate(ctx); !ok {
			log.Printf("%s: holding the start back (%s after %s)", c.eng.LogKey(), why, reason)
			if why == ReasonNoOffer {
				// Nothing is on its way here. The refusal is a contradiction between two
				// declarations (ADR 0075 decision 2) and only an operator can resolve it, so
				// polling it every five seconds would be a busy loop against a fixed answer.
				return c.Cfg.Interval
			}
			// Come back soon: the thing being waited for is a box going away, which takes
			// minutes, and the person who pressed the button is watching.
			return busyInterval
		}
	}
	switch action {
	case actionStart:
		// 🔴 Rule 2 lives inside this call now (ADR 0077 decision 1). Under ADR 0075 the start
		// asked ECS for a box and a separate step read the service's events to find out what had
		// happened; a `CreateFleet` answers in the same breath, so walking the offer list is what
		// one start DOES rather than something the controller has to drive tick by tick.
		if err := c.apply(ctx, true, reason, ""); errors.Is(err, engine.ErrBoxRegistering) {
			// The box is bought and joining the cluster. Come back at the busy interval rather
			// than at the quiet one: somebody is waiting for this engine, and the next attempt is
			// one short call.
			return busyInterval
		}
	case actionStop:
		detail := ""
		// Both of these ARE failed starts, and both have to cool down: without a cooldown
		// `mode=on` restarts the same wedged task on the next tick, for ever.
		if reason == ReasonDeadline || reason == ReasonUnwarmed {
			// The real reason a start failed ("no container instances met the placement
			// constraints", a pull failure) is only ever written into the service events.
			detail = strings.Join(view.EventMessages(), " | ")
			c.NoteFailedStart(now)
		}
		_ = c.apply(ctx, false, reason, detail)
	}

	// Never re-warm what was just stopped: the view still says "running" for a moment
	// after the desired count reaches 0, and a warm gate left open there routes a listener
	// to a task that is draining — which surfaces as a 502 the client silently skips.
	if action != actionStop {
		c.maintainWarm(ctx, view.State)
	}
	switch {
	case reason == ReasonOffGrace:
		// Come back when the undo window closes rather than at the next quiet tick, or an
		// OFF that nobody undid keeps paying for up to a whole interval past its grace.
		if left := snap.modeAt.Add(c.Cfg.OffGrace).Sub(now); left > 0 && left < c.Cfg.Interval {
			return left
		}
	case view.State == "starting", view.State == "running" && !c.Warmed():
		// The seconds somebody spends waiting for the engine they asked for: look often.
		return busyInterval
	}
	return c.Cfg.Interval
}

// latestTime is the most recent of the times given, ignoring the zero ones.
func latestTime(ts ...time.Time) time.Time {
	var out time.Time
	for _, t := range ts {
		if !t.IsZero() && t.After(out) {
			out = t
		}
	}
	return out
}

// noteReplacement records an engine that went away without being asked to. The controller
// only ever leaves `running` by writing desired 0, which shows up as `stopped`; a service
// that goes from running back to starting while desired is still 1 lost its task to
// something else — the OOM kill P0 measured, a health-check replacement, a Fargate
// interruption. Telling that apart from the controller's own starts and stops is what keeps
// the ledger readable: this is not a charge anybody decided to make.
//
// The transition is judged from this process's previous observation, so a CP that restarted
// in between says nothing rather than inventing an event.
//
// It REPORTS the transition as well as recording it: ADR 0077 decision 4's rebuild needs the
// same two consecutive observations, and they exist nowhere else. Whether the box went with the
// task — a Spot reclaim — or only the task did — an OOM kill, a health check — is the engine's
// question and not this one's (stepRebuild).
func (c *Controller) noteReplacement(ctx context.Context, view ServiceView) bool {
	c.mu.Lock()
	prev := c.prevState
	c.prevState = view.State
	c.mu.Unlock()
	if prev != "running" || view.State != "starting" || view.Desired < 1 {
		return false
	}
	detail := strings.TrimSpace(view.rollout + " " + strings.Join(view.EventMessages(), " | "))
	log.Printf("%s: the engine task was replaced without being asked: %s", c.eng.LogKey(), detail)
	if c.audit == nil {
		return true
	}
	_ = c.audit.InsertAudit(context.WithoutCancel(ctx), store.AuditLog{
		ID: store.NewID(), TenantID: "", ActorKind: "system", ActorID: c.actorID(),
		Action: c.auditAction("replaced"), Target: "restart", Detail: detail, At: store.NowTS(),
	})
	return true
}

// apply moves the desired count and records why. Every automatic movement is audited:
// this is the only place a charge for a Fargate task can be explained afterwards.
// It answers with the error the move came back with, so the caller can tell "not yet" from
// "failed": a start whose strategy is settling (ADR 0075) is neither a success to audit nor a
// failure to cool down, and the tick uses it to come back sooner.
func (c *Controller) apply(ctx context.Context, on bool, reason, detail string) error {
	target := "stop"
	if on {
		target = "start"
	}
	if err := c.setDesired(ctx, on); err != nil {
		if errors.Is(err, engine.ErrBoxRegistering) {
			// Not a failed start: the box is bought and only the desired count is outstanding.
			// The next tick takes the short path and writes it. Counting this would double a
			// cooldown over a call that did the expensive half.
			log.Printf("%s: %s (%s) waits for its box to register before the desired count",
				c.eng.LogKey(), target, reason)
			return err
		}
		log.Printf("%s: %s failed (%s): %v", c.eng.LogKey(), target, reason, err)
		// Count an UpdateService failure as a failed start too: without a cooldown the
		// next tick repeats it, and a permission or quota error repeats forever.
		if on {
			c.NoteFailedStart(c.Now())
		}
		return err
	}
	if on {
		c.mu.Lock()
		c.failures, c.lastFailure = 0, time.Time{}
		c.mu.Unlock()
	} else {
		c.setWarm(false)
	}
	log.Printf("%s: %s (%s) %s", c.eng.LogKey(), target, reason, detail)
	if c.audit == nil {
		return nil
	}
	_ = c.audit.InsertAudit(context.WithoutCancel(ctx), store.AuditLog{
		ID: store.NewID(), TenantID: "", ActorKind: "system", ActorID: c.actorID(),
		Action: c.auditAction("auto"), Target: target, Detail: strings.TrimSpace(reason + " " + detail),
		At: store.NowTS(),
	})
	return nil
}

// isSettling reports whether a start is between its two halves. False for every engine without
// offers, which has only one half.
func (c *Controller) isSettling() bool {
	return c.StartSettling != nil && c.StartSettling()
}

// setDesired moves the desired count the way this engine starts. An engine with offers goes
// through StartWith, which buys the box and writes the count once it has registered (ADR 0077
// decisions 1 and 2); everything else moves the count alone, exactly as before.
//
// A STOP is always the plain call. What follows it — the task going, the container instance being
// deregistered, the instance terminated — is BoxStep's, on the next tick: the desired count is
// what ECS is told, and the box is what the CP owns.
func (c *Controller) setDesired(ctx context.Context, on bool) error {
	if on && c.StartWith != nil {
		return c.StartWith(ctx)
	}
	return c.eng.SetEnabled(ctx, on)
}

// The ledger's names. VOICEVOX keeps the exact strings ADR 0070 shipped — an audit trail
// whose action name changes under a reader is worse than an inconsistent one — and every
// engine added since is `engine.<key>.<what>`.
func (c *Controller) actorID() string {
	if c.eng == nil || c.eng.Key == "" || c.eng.Key == "tts" {
		return "tts-controller"
	}
	return "engine-" + c.eng.Key + "-controller"
}

func (c *Controller) auditAction(what string) string {
	if c.eng == nil || c.eng.Key == "" || c.eng.Key == "tts" {
		return "tts.engine." + what
	}
	return "engine." + c.eng.Key + "." + what
}

// maintainWarm keeps the readiness gate honest (ADR 0070 decision 16). ECS RUNNING says the
// container started, nothing more; a task ECS replaced under us (the VOICEVOX engine is
// OOM-killed by a single oversized request — measured, and its container health check stays
// HEALTHY throughout) comes back cold, so the gate drops the moment the engine stops
// answering.
//
// An engine with no warmup hook is warm as soon as it is running, which is the honest
// answer for one whose readiness endpoint does not lie.
func (c *Controller) maintainWarm(ctx context.Context, state string) {
	if state != "running" {
		c.setWarm(false)
		return
	}
	if c.warmup == nil {
		c.setWarm(true)
		return
	}
	c.setWarm(c.warmup(ctx, c.Warmed()))
}

func (c *Controller) setting(ctx context.Context, key string) string {
	if c.settings == nil {
		return ""
	}
	v, _ := c.settings.GetSetting(ctx, key)
	return v
}

// settingTime reads a unix-second setting. Unreadable or unset is the zero time, which
// every caller reads as "long ago" — the safe direction for the undo window, since a
// missing mark means the stop is not held up.
func (c *Controller) settingTime(ctx context.Context, key string) time.Time {
	secs, err := strconv.ParseInt(strings.TrimSpace(c.setting(ctx, key)), 10, 64)
	if err != nil || secs <= 0 {
		return time.Time{}
	}
	return time.Unix(secs, 0)
}
