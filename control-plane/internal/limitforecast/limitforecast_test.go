package limitforecast

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

var fcT0 = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

func fcRun(first, last time.Duration, used float64) store.LimitRun {
	return store.LimitRun{
		Kind: "claude", Unit: "5h", Epoch: "e", EpochSince: "g1", WindowID: "w1", Period: 1,
		WindowReset: fcT0.Add(5 * time.Hour).Format(time.RFC3339), WindowMins: 300, UsedPct: used,
		FirstObservedAt: fcT0.Add(first).Format(time.RFC3339), LastObservedAt: fcT0.Add(last).Format(time.RFC3339),
	}
}

func fcIn(now time.Duration, runs ...store.LimitRun) In {
	return In{Runs: runs, EpochSince: "g1", Period: 1, Now: fcT0.Add(now)}
}

func TestLimitForecastNone(t *testing.T) {
	base := fcRun(0, time.Hour, 20)
	cases := map[string]In{
		"no runs":                      fcIn(time.Hour),
		"stale newest observation":     fcIn(2*time.Hour+time.Minute, base),
		"past the reset":               fcIn(5*time.Hour+time.Minute, fcRun(4*time.Hour, 4*time.Hour+50*time.Minute, 20)),
		"another generation":           func() In { i := fcIn(time.Hour, base); i.EpochSince = "g2"; return i }(),
		"another period":               func() In { i := fcIn(time.Hour, base); i.Period = 2; return i }(),
		"no window length":             func() In { r := base; r.WindowMins = 0; return fcIn(time.Hour, r) }(),
		"no reset":                     func() In { r := base; r.WindowReset = ""; return fcIn(time.Hour, r) }(),
		"observed at the window start": fcIn(time.Minute, fcRun(-5*time.Hour, -5*time.Hour, 0)),
		"observed after the reset":     fcIn(5*time.Hour, fcRun(5*time.Hour, 5*time.Hour, 3)),
	}
	for name, in := range cases {
		if got := Of(in); got.State != None {
			t.Errorf("%s: state = %s, want none", name, got.State)
		}
	}
}

// After A, B, A the earlier runs of A carry an older generation: no band until a new observation.
func TestLimitForecastAfterASwitchBackWaitsForANewObservation(t *testing.T) {
	old := fcRun(0, time.Hour, 20)
	old.EpochSince = "g1"
	in := fcIn(time.Hour+time.Minute, old)
	in.EpochSince = "g3" // A again, a newer login generation
	if got := Of(in); got.State != None {
		t.Fatalf("state = %s, want none", got.State)
	}
	fresh := fcRun(time.Hour+30*time.Second, time.Hour+time.Minute, 22)
	fresh.EpochSince = "g3"
	in.Runs = append(in.Runs, fresh)
	if got := Of(in); got.State != Pace {
		t.Fatalf("after a new observation state = %s, want forecast", got.State)
	}
}

func TestLimitForecastExhausted(t *testing.T) {
	got := Of(fcIn(2*time.Hour, fcRun(time.Hour, 90*time.Minute, 100)))
	if got.State != Exhausted || got.Average != nil || got.Recent != nil || got.RunOutFrom != nil {
		t.Fatalf("got %+v, want exhausted with no estimate", got)
	}
}

func TestLimitForecastAveragePaceOnly(t *testing.T) {
	// 20% in the first hour: 20 per hour, so 100% is reached after 4 more hours (at 5h from start - on the reset).
	got := Of(fcIn(time.Hour, fcRun(0, time.Hour, 20)))
	if got.State != Pace || got.Recent != nil || got.Average == nil {
		t.Fatalf("got %+v", got)
	}
	// reaches 100 exactly at the reset: not a run-out.
	if got.Average.RunOutAt != nil || got.RunOutFrom != nil {
		t.Fatalf("a pace that reaches 100%% exactly at the reset ran out: %+v", got)
	}
	if got.Average.UsedAtReset != 100 {
		t.Fatalf("usedAtReset = %v, want 100", got.Average.UsedAtReset)
	}
	faster := Of(fcIn(time.Hour, fcRun(0, time.Hour, 40)))
	if faster.Average.RunOutAt == nil || faster.RunOutFrom == nil || faster.RunOutTo != nil {
		t.Fatalf("a single running-out line must give only a from: %+v", faster)
	}
	want := fcT0.Add(time.Hour).Add(90 * time.Minute) // 60 more percent at 40/h
	if !faster.Average.RunOutAt.Equal(want) {
		t.Fatalf("run-out = %v, want %v", faster.Average.RunOutAt, want)
	}
}

func TestLimitForecastRecentPaceNeedsThreeTimesAndFifteenMinutes(t *testing.T) {
	two := Of(fcIn(time.Hour, fcRun(30*time.Minute, time.Hour, 20)))
	if two.Recent != nil {
		t.Fatal("two observation times drew a recent pace")
	}
	short := Of(fcIn(time.Hour, fcRun(55*time.Minute, 56*time.Minute, 20), fcRun(56*time.Minute+time.Second, 60*time.Minute, 21)))
	if short.Recent != nil {
		t.Fatal("a span under 15 minutes drew a recent pace")
	}
	ok := Of(fcIn(time.Hour, fcRun(30*time.Minute, 40*time.Minute, 10), fcRun(41*time.Minute, time.Hour, 20)))
	if ok.Recent == nil {
		t.Fatal("three distinct times over 30 minutes drew no recent pace")
	}
}

func TestLimitForecastTwoLinesGiveAnInterval(t *testing.T) {
	// Average: 30% in 1h = 30/h. Recent: climbing quickly over the last half hour.
	in := fcIn(time.Hour, fcRun(0, 30*time.Minute, 5), fcRun(31*time.Minute, 45*time.Minute, 15), fcRun(46*time.Minute, time.Hour, 30))
	got := Of(in)
	if got.Average == nil || got.Recent == nil {
		t.Fatalf("got %+v", got)
	}
	if got.RunOutFrom == nil || got.RunOutTo == nil || got.RunOutTo.Before(*got.RunOutFrom) {
		t.Fatalf("two running-out lines must give an interval: %+v", got)
	}
}

func TestLimitForecastOnlyTheFasterRunsOut(t *testing.T) {
	// Average pace 20/h stays under 100 by the reset (exactly 100 at the reset is not a run-out),
	// the recent pace is faster.
	in := fcIn(time.Hour, fcRun(30*time.Minute, 40*time.Minute, 5), fcRun(41*time.Minute, 50*time.Minute, 12), fcRun(51*time.Minute, time.Hour, 20))
	got := Of(in)
	if got.Average == nil || got.Recent == nil || got.Average.RunOutAt != nil || got.Recent.RunOutAt == nil {
		t.Fatalf("got %+v", got)
	}
	if got.RunOutFrom == nil || got.RunOutTo != nil || !got.RunOutFrom.Equal(*got.Recent.RunOutAt) {
		t.Fatalf("only the faster running out must give a from alone: %+v", got)
	}
}

func TestLimitForecastNeitherRunsOut(t *testing.T) {
	got := Of(fcIn(time.Hour, fcRun(0, time.Hour, 5)))
	if got.State != Pace || got.RunOutFrom != nil || got.RunOutTo != nil {
		t.Fatalf("got %+v, want a pace with no run-out", got)
	}
}

func TestLimitForecastNegativeSlopeCountsAsZeroAndValuesClamp(t *testing.T) {
	in := fcIn(time.Hour, fcRun(30*time.Minute, 40*time.Minute, 30), fcRun(41*time.Minute, 50*time.Minute, 25), fcRun(51*time.Minute, time.Hour, 20))
	got := Of(in)
	if got.Recent == nil || got.Recent.UsedAtReset != 20 || got.Recent.RunOutAt != nil {
		t.Fatalf("a falling slope must count as zero: %+v", got.Recent)
	}
	for _, l := range []*Line{got.Average, got.Recent} {
		if l.UsedAtReset < 0 || l.UsedAtReset > 100 {
			t.Fatalf("value out of range: %+v", l)
		}
	}
}

func TestLimitForecastWholeNumberSourceWidensTheBandOnly(t *testing.T) {
	in := fcIn(time.Hour, fcRun(0, time.Hour, 40))
	plain := Of(in)
	in.Whole = true
	whole := Of(in)
	if whole.BandWiden != 1 || plain.BandWiden != 0 {
		t.Fatalf("widen = %v / %v", whole.BandWiden, plain.BandWiden)
	}
	if !whole.Average.RunOutAt.Equal(*plain.Average.RunOutAt) {
		t.Fatal("the widened band moved the run-out time")
	}
}

func TestLimitForecastIgnoresAnEarlierWindowsPointsForThePace(t *testing.T) {
	prev := fcRun(30*time.Minute, 40*time.Minute, 90)
	prev.WindowID = "w0"
	got := Of(fcIn(time.Hour, prev, fcRun(50*time.Minute, time.Hour, 10)))
	// The previous window's 90% must not reach the least squares; with one window's two points
	// there is no recent pace.
	if got.Recent != nil {
		t.Fatalf("an earlier window fed the recent pace: %+v", got.Recent)
	}
}

// A pace that lands on exactly 100% at the reset is not a run-out, however float rounding falls:
// 0.65% after 117 s of a 5-hour window is 20 points an hour.
func TestLimitForecastAPaceEndingExactlyAtTheResetIsNotARunOut(t *testing.T) {
	got := Of(fcIn(117*time.Second, fcRun(117*time.Second, 117*time.Second, 0.65)))
	if got.State != Pace || got.Average == nil {
		t.Fatalf("state = %s, want a forecast", got.State)
	}
	if got.Average.RunOutAt != nil || got.Average.UsedAtReset != 100 || got.RunOutFrom != nil {
		t.Fatalf("average = %+v from %v: no run-out expected at exactly 100%% on the reset", got.Average, got.RunOutFrom)
	}
}

// A positive slope too small to matter never produces a time: the hours it would take overflow a
// Duration, and the line simply does not run out.
func TestLimitForecastATinySlopeNeverRunsOut(t *testing.T) {
	r1 := fcRun(time.Hour, time.Hour, 50)
	r2 := fcRun(time.Hour+10*time.Minute, time.Hour+10*time.Minute, 50.0000000001)
	r3 := fcRun(time.Hour+20*time.Minute, time.Hour+20*time.Minute, 50.0000000002)
	got := Of(fcIn(time.Hour+21*time.Minute, r1, r2, r3))
	if got.State != Pace || got.Recent == nil {
		t.Fatalf("state = %s recent = %v, want a forecast with a recent line", got.State, got.Recent)
	}
	if got.Recent.RunOutAt != nil {
		t.Fatalf("recent = %+v: a tiny slope must not claim a run-out", got.Recent)
	}
}

// The window start and the reset are open bounds, the freshness limit is inclusive: each boundary
// is held on both sides by a case of its own, so moving any of them is caught.
func TestLimitForecastBoundaries(t *testing.T) {
	cases := []struct {
		name string
		now  time.Duration
		obs  time.Duration
		want State
	}{
		{"observed exactly at the window start", time.Minute, 0, None},
		{"one second after the window start", time.Minute, time.Second, Pace},
		{"observed exactly at the reset", 5*time.Hour - time.Second, 5 * time.Hour, None},
		{"one second before the reset", 5*time.Hour - time.Second, 5*time.Hour - 2*time.Second, Pace},
		{"now is the reset", 5 * time.Hour, 4*time.Hour + 30*time.Minute, None},
		{"now is one second before the reset", 5*time.Hour - time.Second, 4*time.Hour + 30*time.Minute, Pace},
		{"the observation is exactly an hour old", 90 * time.Minute, 30 * time.Minute, Pace},
		{"the observation is an hour and a second old", 90*time.Minute + time.Second, 30 * time.Minute, None},
	}
	for _, c := range cases {
		if got := Of(fcIn(c.now, fcRun(c.obs, c.obs, 10))); got.State != c.want {
			t.Errorf("%s: state = %s, want %s", c.name, got.State, c.want)
		}
	}
}
