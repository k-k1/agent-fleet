package store

import (
	"testing"
	"time"
)

// ts renders base+d as the RFC3339 seconds the store compares.
func lhTS(base string, d time.Duration) string {
	t, _ := time.Parse(time.RFC3339, base)
	return t.Add(d).UTC().Format(time.RFC3339)
}

const (
	lhT0    = "2026-10-01T10:00:00Z"
	lhReset = "2026-10-01T15:00:00Z"
)

func TestDecideLimitRun(t *testing.T) {
	win := func(reset string, approx bool, mins int) limitWindow {
		return limitWindow{ID: lhT0, Reset: reset, ResetApprox: approx, Mins: mins}
	}
	tail := func(w limitWindow, pct float64, last string) *LimitRun {
		return &LimitRun{WindowID: w.ID, WindowReset: w.Reset, ResetApprox: w.ResetApprox, WindowMins: w.Mins,
			UsedPct: pct, FirstObservedAt: lhT0, LastObservedAt: last, EpochSince: "g1", Period: 0}
	}
	obs := func(pct float64, reset string, approx bool, mins int, at string) limitHistoryObs {
		return limitHistoryObs{UsedPct: pct, Reset: reset, ResetApprox: approx, Mins: mins, At: at, EpochSince: "g1"}
	}
	later := lhTS(lhT0, 10*time.Minute)
	cases := []struct {
		name    string
		tail    *LimitRun
		earlier []limitWindow
		obs     limitHistoryObs
		action  limitRunAction
		// wantReset, wantApprox, wantMins and wantID are checked only for extend and new.
		wantReset   string
		wantApprox  bool
		wantMins    int
		wantID      string
		wantRefined bool
	}{
		{name: "first observation starts a window", tail: nil, obs: obs(10, lhReset, false, 300, lhT0),
			action: limitRunNew, wantReset: lhReset, wantMins: 300, wantID: lhT0},
		{name: "same value extends", tail: tail(win(lhReset, false, 300), 10, lhT0), obs: obs(10, lhReset, false, 300, later),
			action: limitRunExtend, wantReset: lhReset, wantMins: 300, wantID: lhT0},
		{name: "value increase is a new run in the same window", tail: tail(win(lhReset, false, 300), 10, lhT0),
			obs: obs(12, lhReset, false, 300, later), action: limitRunNew, wantReset: lhReset, wantMins: 300, wantID: lhT0},
		{name: "decrease is a new run too", tail: tail(win(lhReset, false, 300), 40, lhT0),
			obs: obs(35, lhReset, false, 300, later), action: limitRunNew, wantReset: lhReset, wantMins: 300, wantID: lhT0},
		{name: "older than the tail is skipped", tail: tail(win(lhReset, false, 300), 10, later),
			obs: obs(11, lhReset, false, 300, lhT0), action: limitRunSkip},
		{name: "same second same value same window is a no-op", tail: tail(win(lhReset, false, 300), 10, lhT0),
			obs: obs(10, lhReset, false, 300, lhT0), action: limitRunSkip},
		{name: "same second different value is skipped", tail: tail(win(lhReset, false, 300), 10, lhT0),
			obs: obs(11, lhReset, false, 300, lhT0), action: limitRunSkip},
		{name: "same second approx to exact improves precision", tail: tail(win(lhReset, true, 300), 10, lhT0),
			obs:    obs(10, lhTS(lhReset, 90*time.Second), false, 300, lhT0),
			action: limitRunExtend, wantReset: lhTS(lhReset, 90*time.Second), wantApprox: false, wantMins: 300, wantID: lhT0, wantRefined: true},
		{name: "same second unknown length filled in", tail: tail(win(lhReset, false, 0), 10, lhT0),
			obs: obs(10, lhReset, false, 300, lhT0), action: limitRunExtend, wantReset: lhReset, wantMins: 300, wantID: lhT0, wantRefined: true},
		{name: "approx then exact keeps the window id", tail: tail(win(lhReset, true, 300), 10, lhT0),
			obs:    obs(10, lhTS(lhReset, -100*time.Second), false, 300, later),
			action: limitRunExtend, wantReset: lhTS(lhReset, -100*time.Second), wantMins: 300, wantID: lhT0, wantRefined: true},
		{name: "exact then approx keeps the exact reset", tail: tail(win(lhReset, false, 300), 10, lhT0),
			obs:    obs(10, lhTS(lhReset, 100*time.Second), true, 300, later),
			action: limitRunExtend, wantReset: lhReset, wantMins: 300, wantID: lhT0},
		{name: "exact vs exact 59s forward is the same window", tail: tail(win(lhReset, false, 300), 10, lhT0),
			obs: obs(10, lhTS(lhReset, 59*time.Second), false, 300, later), action: limitRunExtend, wantReset: lhReset, wantMins: 300, wantID: lhT0},
		{name: "exact vs exact 61s forward is a new window", tail: tail(win(lhReset, false, 300), 10, lhT0),
			obs: obs(10, lhTS(lhReset, 61*time.Second), false, 300, later), action: limitRunNew,
			wantReset: lhTS(lhReset, 61*time.Second), wantMins: 300, wantID: later},
		{name: "exact vs exact 59s back is the same window", tail: tail(win(lhReset, false, 300), 10, lhT0),
			obs: obs(10, lhTS(lhReset, -59*time.Second), false, 300, later), action: limitRunExtend, wantReset: lhReset, wantMins: 300, wantID: lhT0},
		{name: "exact vs exact 61s back is dropped", tail: tail(win(lhReset, false, 300), 10, lhT0),
			obs: obs(10, lhTS(lhReset, -61*time.Second), false, 300, later), action: limitRunDrop},
		{name: "approx 119s forward is the same window", tail: tail(win(lhReset, true, 300), 10, lhT0),
			obs: obs(10, lhTS(lhReset, 119*time.Second), true, 300, later), action: limitRunExtend, wantReset: lhReset, wantApprox: true, wantMins: 300, wantID: lhT0},
		{name: "approx 121s forward is a new window", tail: tail(win(lhReset, true, 300), 10, lhT0),
			obs: obs(10, lhTS(lhReset, 121*time.Second), true, 300, later), action: limitRunNew,
			wantReset: lhTS(lhReset, 121*time.Second), wantApprox: true, wantMins: 300, wantID: later},
		{name: "approx 119s back is the same window", tail: tail(win(lhReset, true, 300), 10, lhT0),
			obs: obs(10, lhTS(lhReset, -119*time.Second), true, 300, later), action: limitRunExtend, wantReset: lhReset, wantApprox: true, wantMins: 300, wantID: lhT0},
		{name: "approx 121s back is dropped", tail: tail(win(lhReset, true, 300), 10, lhT0),
			obs: obs(10, lhTS(lhReset, -121*time.Second), true, 300, later), action: limitRunDrop},
		{name: "exact obs against approx window uses the wide tolerance", tail: tail(win(lhReset, true, 300), 10, lhT0),
			obs: obs(10, lhTS(lhReset, 100*time.Second), false, 300, later), action: limitRunExtend,
			wantReset: lhTS(lhReset, 100*time.Second), wantMins: 300, wantID: lhT0, wantRefined: true},
		{name: "unknown length filled in", tail: tail(win(lhReset, false, 0), 10, lhT0),
			obs: obs(10, lhReset, false, 300, later), action: limitRunExtend, wantReset: lhReset, wantMins: 300, wantID: lhT0, wantRefined: true},
		{name: "length becoming unknown keeps the known one", tail: tail(win(lhReset, false, 300), 10, lhT0),
			obs: obs(10, lhReset, false, 0, later), action: limitRunExtend, wantReset: lhReset, wantMins: 300, wantID: lhT0},
		{name: "known length changed starts a new window", tail: tail(win(lhReset, false, 300), 10, lhT0),
			obs: obs(10, lhReset, false, 10080, later), action: limitRunNew, wantReset: lhReset, wantMins: 10080, wantID: later},
		{name: "length change with an earlier reset is a new window, not a drop", tail: tail(win(lhReset, false, 300), 10, lhT0),
			obs: obs(10, lhTS(lhReset, -3*time.Hour), false, 10080, later), action: limitRunNew,
			wantReset: lhTS(lhReset, -3*time.Hour), wantMins: 10080, wantID: later},
		{name: "re-report of an earlier window after a length change is dropped",
			tail:    tail(limitWindow{ID: "w2", Reset: lhTS(lhReset, 24*time.Hour), Mins: 10080}, 10, lhT0),
			earlier: []limitWindow{win(lhReset, false, 300)},
			obs:     obs(10, lhTS(lhReset, 20*time.Second), false, 300, later), action: limitRunDrop},
		{name: "equal value in a new window is a new run", tail: tail(win(lhReset, false, 300), 10, lhT0),
			obs: obs(10, lhTS(lhReset, 5*time.Hour), false, 300, later), action: limitRunNew,
			wantReset: lhTS(lhReset, 5*time.Hour), wantMins: 300, wantID: later},
		{name: "no reset matches another no-reset window", tail: tail(win("", false, 0), 10, lhT0),
			obs: obs(10, "", false, 0, later), action: limitRunExtend, wantID: lhT0},
		{name: "no reset then a reset is a new window", tail: tail(win("", false, 0), 10, lhT0),
			obs: obs(10, lhReset, false, 300, later), action: limitRunNew, wantReset: lhReset, wantMins: 300, wantID: later},
		{name: "a reset then none is a new unknown-reset window", tail: tail(win(lhReset, false, 300), 10, lhT0),
			obs: obs(10, "", false, 0, later), action: limitRunNew, wantID: later},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := decideLimitRun(c.tail, c.earlier, c.obs)
			if d.Action != c.action {
				t.Fatalf("action = %v, want %v", d.Action, c.action)
			}
			if c.action != limitRunExtend && c.action != limitRunNew {
				return
			}
			if d.Window.Reset != c.wantReset || d.Window.ResetApprox != c.wantApprox || d.Window.Mins != c.wantMins || d.Window.ID != c.wantID {
				t.Fatalf("window = %+v, want reset=%q approx=%v mins=%d id=%q", d.Window, c.wantReset, c.wantApprox, c.wantMins, c.wantID)
			}
			if d.Refined != c.wantRefined {
				t.Fatalf("refined = %v, want %v", d.Refined, c.wantRefined)
			}
		})
	}
}

// A run never extends across a generation or a period, but the window may go on.
func TestDecideLimitRunNeverCrossesGenerationOrPeriod(t *testing.T) {
	tail := &LimitRun{WindowID: lhT0, WindowReset: lhReset, WindowMins: 300, UsedPct: 10, FirstObservedAt: lhT0, LastObservedAt: lhT0, EpochSince: "g1", Period: 1}
	at := lhTS(lhT0, time.Minute)
	for name, o := range map[string]limitHistoryObs{
		"generation": {UsedPct: 10, Reset: lhReset, Mins: 300, At: at, EpochSince: "g2", Period: 1},
		"period":     {UsedPct: 10, Reset: lhReset, Mins: 300, At: at, EpochSince: "g1", Period: 2},
	} {
		d := decideLimitRun(tail, nil, o)
		if d.Action != limitRunNew || d.Window.ID != lhT0 {
			t.Fatalf("%s: %+v, want a new run in the same window", name, d)
		}
	}
}

func TestLimitHistoryTakes(t *testing.T) {
	now, _ := time.Parse(time.RFC3339, "2026-12-01T00:00:00Z")
	resumed := "2026-11-30T10:00:00.000000000Z"
	cases := []struct {
		name, at, resumed string
		want              bool
	}{
		{"recent, never resumed", "2026-11-30T09:00:00Z", "", true},
		{"older than 90 days", "2026-08-31T23:59:59Z", "", false},
		{"exactly 90 days", "2026-09-02T00:00:00Z", "", true},
		{"one second before resumed+skew", "2026-11-30T10:04:59Z", resumed, false},
		{"at resumed+skew", "2026-11-30T10:05:00Z", resumed, true},
		{"between resumed_at and the commit, clock in step", "2026-11-30T10:00:01Z", resumed, false},
		{"clock four minutes fast, one real minute after", "2026-11-30T10:05:00Z", resumed, true},
		{"clock four minutes slow, nine real minutes after", "2026-11-30T10:05:00Z", resumed, true},
		{"before resumed_at", "2026-11-30T09:59:00Z", resumed, false},
		{"garbage", "x", "", false},
	}
	for _, c := range cases {
		if got := limitHistoryTakes(c.at, c.resumed, now, LimitClockSkew); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	// Sub-second boundary: the boundary is resumed_at itself, not the second it falls in.
	frac := "2026-11-30T10:00:00.900000000Z"
	if limitHistoryTakes("2026-11-30T10:05:00Z", frac, now, LimitClockSkew) {
		t.Error("resumed_at 10:00:00.9 + 5m is 10:05:00.9, a reading stamped 10:05:00 is before it")
	}
}
