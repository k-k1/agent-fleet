// Package limitforecast is the subscription limit forecast (ADR 0148 decision 3).
package limitforecast

// The subscription limit forecast (ADR 0148 decision 3): a pure function over the current
// account's runs of one unit. It answers only for the window that is open now and only from a
// recent real observation; past either, or after the account was switched or the board was off,
// it answers nothing rather than a stale band.

import (
	"math"
	"sort"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	// runOutMargin is how far past 100% a projection must land to count as a run-out: float error
	// on a pace that ends exactly at 100% at the reset is far below it.
	runOutMargin = 1e-6

	// fresh is how old the newest observation may be, the board's own stale line.
	fresh = 60 * time.Minute
	// Recent pace needs this many distinct times spanning at least this long, within this look-back.
	recentLookback = 60 * time.Minute
	recentMinSpan  = 15 * time.Minute
	recentMinTimes = 3
)

type State string

const (
	None      State = "none"
	Pace      State = "forecast"
	Exhausted State = "exhausted"
)

// Line is one pace drawn from the newest observation to the reset.
type Line struct {
	// UsedAtReset is the used percent the pace reaches at the reset (or 100 when it runs out).
	UsedAtReset float64 `json:"usedAtReset"`
	// RunOutAt is when the pace reaches 100% used before the reset, nil when it does not.
	RunOutAt *time.Time `json:"runOutAt,omitempty"`
}

// Forecast is the answer for one (kind, unit) of the current account.
type Forecast struct {
	State      State     `json:"state"`
	ObservedAt time.Time `json:"observedAt,omitempty"`
	UsedPct    float64   `json:"usedPct,omitempty"`
	ResetsAt   time.Time `json:"resetsAt,omitempty"`
	Average    *Line     `json:"average,omitempty"`
	Recent     *Line     `json:"recent,omitempty"`
	// RunOutFrom / RunOutTo: the interval (both set), "from" (only From), or none.
	RunOutFrom *time.Time `json:"runOutFrom,omitempty"`
	RunOutTo   *time.Time `json:"runOutTo,omitempty"`
	// BandWiden is how many points the DRAWN band is widened by (claude reports whole numbers);
	// it moves no run-out time.
	BandWiden float64 `json:"bandWiden,omitempty"`
}

// In is what the function needs. Runs are the unit's runs of the CURRENT epoch,
// oldest first; EpochSince and Period are the current generation and collection period.
type In struct {
	Runs       []store.LimitRun
	EpochSince string
	Period     int
	Now        time.Time
	// Whole says the source reports whole-number percentages (claude).
	Whole bool
}

func parseTime(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, s)
	return t, err == nil
}

// Of is the decision. It never panics on odd input: anything it cannot be sure of
// is "none".
func Of(in In) Forecast {
	none := Forecast{State: None}
	if len(in.Runs) == 0 {
		return none
	}
	newest := in.Runs[0]
	for _, r := range in.Runs[1:] {
		if r.LastObservedAt > newest.LastObservedAt || (r.LastObservedAt == newest.LastObservedAt && r.FirstObservedAt > newest.FirstObservedAt) {
			newest = r
		}
	}
	// Only the current generation and collection period speak for the account as it is now: after
	// A, B, A or an off and on, earlier runs wait for a new observation.
	if newest.EpochSince != in.EpochSince || newest.Period != in.Period {
		return none
	}
	if newest.WindowMins <= 0 || newest.WindowReset == "" {
		return none
	}
	reset, ok := parseTime(newest.WindowReset)
	if !ok {
		return none
	}
	obs, ok := parseTime(newest.LastObservedAt)
	if !ok {
		return none
	}
	start := reset.Add(-time.Duration(newest.WindowMins) * time.Minute)
	if !(start.Before(obs) && obs.Before(reset)) {
		return none
	}
	if in.Now.Sub(obs) > fresh || !in.Now.Before(reset) {
		return none
	}
	out := Forecast{State: Pace, ObservedAt: obs, UsedPct: newest.UsedPct, ResetsAt: reset}
	if newest.UsedPct >= 100 {
		out.State = Exhausted
		return out
	}
	if in.Whole {
		out.BandWiden = 1
	}
	used := newest.UsedPct
	remainH := reset.Sub(obs).Hours()
	line := func(perHour float64) *Line {
		if perHour < 0 || math.IsNaN(perHour) || math.IsInf(perHour, 0) {
			perHour = 0
		}
		projected := used + perHour*remainH
		l := &Line{UsedAtReset: math.Min(100, math.Max(0, projected))}
		// A run-out is claimed only when the line clearly crosses 100% before the reset. A pace
		// that lands on 100% at the reset to within float error is not one, and the time is never
		// computed from a slope too small to matter (hours beyond what a Duration holds). The
		// clearly-crossing test is on the projection, not on a rounded time.
		if projected > 100+runOutMargin {
			hours := (100 - used) / perHour
			t := obs.Add(time.Duration(hours * float64(time.Hour)))
			if t.After(obs) && t.Before(reset) {
				l.RunOutAt = &t
				l.UsedAtReset = 100
			}
		}
		return l
	}
	out.Average = line(used / obs.Sub(start).Hours())
	if slope, ok := recentSlope(in.Runs, newest, obs); ok {
		out.Recent = line(slope)
	}
	// Run-out interval over the lines that run out.
	var times []time.Time
	for _, l := range []*Line{out.Average, out.Recent} {
		if l != nil && l.RunOutAt != nil {
			times = append(times, *l.RunOutAt)
		}
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	switch len(times) {
	case 0:
	case 1:
		// One line runs out (the only line, or the faster of two): "from HH:MM".
		from := times[0]
		out.RunOutFrom = &from
	default:
		from, to := times[0], times[len(times)-1]
		out.RunOutFrom, out.RunOutTo = &from, &to
	}
	return out
}

// recentSlope is the least-squares used-percent per hour over the last 60 minutes before the
// newest observation, using each run's first and last observation of the same window as points.
// It needs at least three distinct times spanning 15 minutes or more.
func recentSlope(runs []store.LimitRun, newest store.LimitRun, obs time.Time) (float64, bool) {
	type pt struct {
		t time.Time
		y float64
	}
	var pts []pt
	seen := map[int64]bool{}
	add := func(s string, y float64) {
		t, ok := parseTime(s)
		if !ok || obs.Sub(t) > recentLookback || t.After(obs) || seen[t.Unix()] {
			return
		}
		seen[t.Unix()] = true
		pts = append(pts, pt{t, y})
	}
	for _, r := range runs {
		if r.WindowID != newest.WindowID || r.EpochSince != newest.EpochSince || r.Period != newest.Period {
			continue
		}
		add(r.FirstObservedAt, r.UsedPct)
		add(r.LastObservedAt, r.UsedPct)
	}
	if len(pts) < recentMinTimes {
		return 0, false
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i].t.Before(pts[j].t) })
	if pts[len(pts)-1].t.Sub(pts[0].t) < recentMinSpan {
		return 0, false
	}
	var sx, sy, sxx, sxy float64
	n := float64(len(pts))
	t0 := pts[0].t
	for _, p := range pts {
		x := p.t.Sub(t0).Hours()
		sx += x
		sy += p.y
		sxx += x * x
		sxy += x * p.y
	}
	den := n*sxx - sx*sx
	if den == 0 {
		return 0, false
	}
	return (n*sxy - sx*sy) / den, true
}
