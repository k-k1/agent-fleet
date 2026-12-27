package enginectl

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/k-k1/agent-fleet/control-plane/internal/enginemode"
)

func testControlCfg() Config {
	return Config{
		Interval:   30 * time.Second,
		Window:     5 * time.Minute,
		StartUnits: 2000,
		Idle:       30 * time.Minute,
		Deadline:   5 * time.Minute,
		Cooldown:   15 * time.Minute,
		OffGrace:   time.Minute,
	}
}

// TestDecideEngineAction is the table test of the whole controller judgement (ADR 0070
// decisions 5 and 9). Every case is a rule that costs money or silence when it breaks.
func TestDecideEngineAction(t *testing.T) {
	now := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	base := snapshot{mode: enginemode.OnDemand, lastDemand: ago(time.Minute)}

	with := func(f func(s *snapshot)) snapshot {
		s := base
		f(&s)
		return s
	}

	cases := []struct {
		name       string
		snap       snapshot
		cfg        Config
		wantAction string
		wantReason string
	}{
		{
			"no service at all → never touch anything",
			with(func(s *snapshot) { s.state = "none" }),
			testControlCfg(), actionNone, ReasonNoService,
		},
		{
			"ondemand: demand over the threshold starts it",
			with(func(s *snapshot) { s.state = "stopped"; s.windowUnits = 2000 }),
			testControlCfg(), actionStart, ReasonDemand,
		},
		{
			"ondemand: a Console chiming announcements never starts it",
			with(func(s *snapshot) { s.state = "stopped"; s.windowUnits = 120 }),
			testControlCfg(), actionNone, ReasonBelow,
		},
		{
			"ondemand: idle window expired → stop",
			with(func(s *snapshot) {
				s.state, s.desired, s.lastDemand = "running", 1, ago(31*time.Minute)
			}),
			testControlCfg(), actionStop, ReasonIdle,
		},
		{
			"ondemand: somebody is still listening → leave it",
			with(func(s *snapshot) {
				s.state, s.desired, s.lastDemand = "running", 1, ago(29*time.Minute)
			}),
			testControlCfg(), actionNone, ReasonInUse,
		},
		{
			// A window shorter than a cold start would stop the service while it is still
			// starting, and the next sentence would start it again.
			"ondemand: the idle window is clamped to the start deadline",
			with(func(s *snapshot) {
				s.state, s.desired, s.lastDemand, s.lastStart = "starting", 1, ago(3*time.Minute), ago(3*time.Minute)
			}),
			func() Config { c := testControlCfg(); c.Idle = time.Minute; return c }(),
			actionNone, ReasonInUse,
		},
		{
			"ondemand: idle applies to a service stuck at starting too",
			with(func(s *snapshot) {
				s.state, s.desired, s.lastDemand, s.lastStart = "starting", 1, ago(40*time.Minute), ago(2*time.Minute)
			}),
			testControlCfg(), actionStop, ReasonIdle,
		},
		{
			"ondemand: a start that never became running is a failure, not a retry",
			with(func(s *snapshot) {
				s.state, s.desired, s.lastStart = "starting", 1, ago(6*time.Minute)
			}),
			testControlCfg(), actionStop, ReasonDeadline,
		},
		{
			"ondemand: inside the cooldown a fresh demand buys nothing",
			with(func(s *snapshot) {
				s.state, s.windowUnits, s.failures, s.lastFailure = "stopped", 9000, 1, ago(10*time.Minute)
			}),
			testControlCfg(), actionNone, ReasonCooldown,
		},
		{
			"ondemand: the cooldown doubles with the second failure",
			with(func(s *snapshot) {
				s.state, s.windowUnits, s.failures, s.lastFailure = "stopped", 9000, 2, ago(20*time.Minute)
			}),
			testControlCfg(), actionNone, ReasonCooldown,
		},
		{
			"ondemand: once the cooldown is over, demand starts it again",
			with(func(s *snapshot) {
				s.state, s.windowUnits, s.failures, s.lastFailure = "stopped", 9000, 1, ago(16*time.Minute)
			}),
			testControlCfg(), actionStart, ReasonDemand,
		},
		{
			"ondemand: no demand mark stored → stamp only, decide nothing",
			with(func(s *snapshot) {
				s.state, s.desired, s.lastDemand = "running", 1, time.Time{}
			}),
			testControlCfg(), actionNone, ReasonFirstPass,
		},
		{
			"ondemand: idle 0 means never stop",
			with(func(s *snapshot) {
				s.state, s.desired, s.lastDemand = "running", 1, ago(10*time.Hour)
			}),
			func() Config { c := testControlCfg(); c.Idle = 0; return c }(),
			actionNone, ReasonNoIdleStop,
		},
		{
			"off: inside the undo window the desired count does not move",
			with(func(s *snapshot) {
				s.state, s.desired, s.mode, s.modeAt = "running", 1, enginemode.Off, ago(20*time.Second)
			}),
			testControlCfg(), actionNone, ReasonOffGrace,
		},
		{
			"off: past the undo window it stops",
			with(func(s *snapshot) {
				s.state, s.desired, s.mode, s.modeAt = "running", 1, enginemode.Off, ago(2*time.Minute)
			}),
			testControlCfg(), actionStop, ReasonAdminOff,
		},
		{
			// A CP that restarted inside the window has no mark; stopping is the safe
			// direction, because off means routing already goes to Polly.
			"off: with no recorded mode time there is no grace to wait out",
			with(func(s *snapshot) {
				s.state, s.desired, s.mode = "running", 1, enginemode.Off
			}),
			testControlCfg(), actionStop, ReasonAdminOff,
		},
		{
			"off: already stopped → nothing to do",
			with(func(s *snapshot) { s.state, s.mode = "stopped", enginemode.Off }),
			testControlCfg(), actionNone, ReasonOff,
		},
		{
			"on: a stopped engine is started whatever the demand",
			with(func(s *snapshot) { s.state, s.mode, s.windowUnits = "stopped", enginemode.On, 0 }),
			testControlCfg(), actionStart, ReasonAdminOn,
		},
		{
			"on: an idle engine is never stopped",
			with(func(s *snapshot) {
				s.state, s.desired, s.mode, s.lastDemand = "running", 1, enginemode.On, ago(10*time.Hour)
			}),
			testControlCfg(), actionNone, ReasonOn,
		},
		// ADR 0072 decision 1(c). Without these three the placeholder container reaches
		// RUNNING, never warms, and `running && !warmed` is not a failure state — so a
		// `mode=on` deployment buys $1.26/hour for `sleep infinity` while the panel says
		// "starting" for ever.
		{
			"on: an empty catalogue is not started at any price",
			with(func(s *snapshot) { s.state, s.mode, s.noModels = "stopped", enginemode.On, true }),
			testControlCfg(), actionNone, ReasonNoModel,
		},
		{
			"on: an engine whose last model was disabled is stopped",
			with(func(s *snapshot) {
				s.state, s.desired, s.mode, s.noModels = "running", 1, enginemode.On, true
			}),
			testControlCfg(), actionStop, ReasonNoModel,
		},
		{
			"ondemand: demand over the threshold does not start an empty catalogue",
			with(func(s *snapshot) { s.state, s.windowUnits, s.noModels = "stopped", 9999, true }),
			testControlCfg(), actionNone, ReasonNoModel,
		},
		// RUNNING but never able to answer. Measured on the dev deployment: a task that started
		// before the Control Plane had published the active set came up as the idle
		// placeholder, reached RUNNING and never warmed — and `starting` was the only state
		// the deadline covered, so nothing ever judged it (ADR 0072's P0 measurements, and the
		// hole review R6 predicted).
		{
			"running but never warm past the deadline is a failed start",
			with(func(s *snapshot) {
				s.state, s.desired, s.mode = "running", 1, enginemode.On
				s.unwarmedSince = ago(10 * time.Minute) // deadline is 5
			}),
			testControlCfg(), actionStop, ReasonUnwarmed,
		},
		{
			"inside the deadline it is left alone — a cold start legitimately takes minutes",
			with(func(s *snapshot) {
				s.state, s.desired, s.mode = "running", 1, enginemode.On
				s.unwarmedSince = ago(time.Minute)
			}),
			testControlCfg(), actionNone, ReasonOn,
		},
		{
			// 🔴 The clock is NOT "it is not warm right now". Judging on the instant stops a
			// healthy engine over one failed probe, which is worse than the waste it prevents.
			"a warm engine is never stopped for this, however long it has been up",
			with(func(s *snapshot) {
				s.state, s.desired, s.mode = "running", 1, enginemode.On
				s.warm, s.unwarmedSince = true, ago(10*time.Hour)
			}),
			testControlCfg(), actionNone, ReasonOn,
		},
		{
			// The zero value means "nobody is tracking this" — every engine with no warm gate,
			// VOICEVOX included — and must not be read as "unwarmed since the epoch".
			"an untracked engine is not judged on warmth at all",
			with(func(s *snapshot) { s.state, s.desired, s.mode = "running", 1, enginemode.On }),
			testControlCfg(), actionNone, ReasonOn,
		},
		{
			// The reason lands in the audit ledger next to a charge, so "the admin switched
			// it off" must not be reported as "there was nothing to serve".
			"off wins over an empty catalogue, so the ledger says why",
			with(func(s *snapshot) {
				s.state, s.desired, s.mode, s.noModels = "running", 1, enginemode.Off, true
			}),
			Config{Cooldown: 15 * time.Minute}, actionStop, ReasonAdminOff,
		},
	}
	for _, c := range cases {
		action, reason := decide(now, c.snap, c.cfg)
		if action != c.wantAction || reason != c.wantReason {
			t.Errorf("%s: got %s/%s, want %s/%s", c.name, action, reason, c.wantAction, c.wantReason)
		}
	}
}

// TestTTSDemandWindow — the rolling window forgets, the timestamp is persisted at most
// once a minute, and a restarted CP reads the stored mark rather than "no demand".
func TestTTSDemandWindow(t *testing.T) {
	st := testSettingsStore(t)
	now := time.Date(2026, 9, 6, 9, 0, 0, 0, time.UTC)
	d := NewDemand(st, "tts_demand_at", 5*time.Minute)
	d.Now = func() time.Time { return now }

	d.Record(t.Context(), 300)
	if got := d.Units(); got != 300 {
		t.Fatalf("chars = %d, want 300", got)
	}
	// Inside the window the characters add up; the store is written only once a minute.
	now = now.Add(30 * time.Second)
	d.Record(t.Context(), 700)
	if got := d.Units(); got != 1000 {
		t.Errorf("chars after a second request = %d, want 1000", got)
	}
	if v, _ := st.GetSetting(t.Context(), "tts_demand_at"); v != strconv.FormatInt(now.Add(-30*time.Second).Unix(), 10) {
		t.Errorf("stored demand = %q, want the first request's time (writes are throttled to one a minute)", v)
	}
	// Past the window the old characters are gone, and the throttle has expired.
	now = now.Add(6 * time.Minute)
	d.Record(t.Context(), 50)
	if got := d.Units(); got != 50 {
		t.Errorf("chars after the window rolled = %d, want 50", got)
	}
	if v, _ := st.GetSetting(t.Context(), "tts_demand_at"); v != strconv.FormatInt(now.Unix(), 10) {
		t.Errorf("stored demand = %q, want %d", v, now.Unix())
	}

	// A fresh process (empty memory) reads the stored mark: this is what keeps a CP
	// restart from stopping the engine out from under somebody who is listening.
	fresh := NewDemand(st, "tts_demand_at", 5*time.Minute)
	if got := fresh.LastAt(t.Context()); !got.Equal(time.Unix(now.Unix(), 0)) {
		t.Errorf("lastAt on a fresh process = %v, want the stored %v", got, now)
	}
	if got := fresh.Units(); got != 0 {
		t.Errorf("chars on a fresh process = %d, want 0 (the window is not persisted)", got)
	}
}

// `draining` is a kind of stopped, not a kind of running: the desired count is already 0, so
// there is nothing to stop, and the controller must not try once per tick for the seven
// minutes AWS takes to take the box away.
func TestDecideEngineActionTreatsDrainingAsStopped(t *testing.T) {
	now := time.Now()
	cfg := Config{Window: 5 * time.Minute, StartUnits: 1, Idle: 30 * time.Minute,
		Deadline: 15 * time.Minute, Cooldown: 15 * time.Minute}
	base := snapshot{state: "draining", desired: 0, mode: enginemode.OnDemand,
		lastDemand: now.Add(-time.Hour)}

	action, reason := decide(now, base, cfg)
	if action != actionNone || reason != ReasonDraining {
		t.Fatalf("idle draining = %s/%s, want none/draining", action, reason)
	}
	wanted := base
	wanted.windowUnits = 1
	wanted.lastDemand = now
	if action, _ := decide(now, wanted, cfg); action != actionStart {
		t.Fatalf("a request during the drain = %s, want start — the box is still there, so this is the cheap start", action)
	}
}

// An idle window outside the bounds, or one that does not parse, is not a window at all: the
// deployment's own stays. A stored 0 would otherwise read as "never stop" and keep the box for ever.
func TestStoredIdleWindowOutsideTheBoundsIsIgnored(t *testing.T) {
	st := testSettingsStore(t)
	cfg := testControlCfg()
	for stored, want := range map[string]time.Duration{
		"":                                 cfg.Idle,
		"soon":                             cfg.Idle,
		"0":                                cfg.Idle,
		strconv.Itoa(IdleMinSeconds - 1):   cfg.Idle,
		strconv.Itoa(IdleMinSeconds):       IdleMinSeconds * time.Second,
		" " + strconv.Itoa(IdleMaxSeconds): IdleMaxSeconds * time.Second,
		strconv.Itoa(IdleMaxSeconds + 1):   cfg.Idle,
	} {
		if err := st.SetSetting(t.Context(), "idle", stored); err != nil {
			t.Fatal(err)
		}
		if got := ConfigWithStoredIdle(t.Context(), cfg, st, "idle").Idle; got != want {
			t.Errorf("stored %q: idle = %v, want %v", stored, got, want)
		}
	}
}

// A refused start is asked again soon while something is on its way, and at the ordinary interval
// when no declared offer fits: only an operator changes that answer.
func TestARefusedStartIsRetriedSoonOnlyWhenWaitingHelps(t *testing.T) {
	st := testSettingsStore(t)
	f := &fakeTTSECS{svc: &ecstypes.Service{Status: aws.String("ACTIVE")}}
	d := NewDemand(st, "demand", 5*time.Minute)
	d.Record(t.Context(), 5000)
	c := NewController(&ECS{API: f, Cluster: "c", Service: "s"}, Settings{}, nil, d, st, nil, testControlCfg())
	for why, want := range map[string]time.Duration{ReasonNoOffer: 30 * time.Second, "box_leaving": busyInterval} {
		c.StartGate = func(context.Context) (bool, string) { return false, why }
		if got := c.Tick(t.Context()); got != want {
			t.Errorf("refused with %q: next look in %v, want %v", why, got, want)
		}
	}
	if len(f.desired) != 0 {
		t.Errorf("desired writes = %v from a start the gate refused", f.desired)
	}
}
