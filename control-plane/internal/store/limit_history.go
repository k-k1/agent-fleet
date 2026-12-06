package store

// Pure decisions of the subscription limit history (ADR 0148 decision 1): which window an
// observation belongs to and what it does to the series' runs. Nothing here touches the
// database, so the table tests need no store and no clock.

import "time"

// Tolerances for "the same reset", by the precision the stored precision allows. A reset read
// from a minutes-resolution line (agy's TUI) can differ by up to a minute from the exact one.
const (
	limitResetTolExact  = 60 * time.Second
	limitResetTolApprox = 2 * time.Minute
)

// LimitHistoryRetention is how long a run is kept after its last observation, and also how old
// an observation may be and still be taken, so a capture re-sent after its run was pruned does
// not come back.
const LimitHistoryRetention = 90 * 24 * time.Hour

// LimitRun is one stored run (a limit_history_run row).
type LimitRun struct {
	MembershipID, Kind, Unit, Epoch, EpochSince string
	WindowID                                    string
	// WindowReset is the window's reset, "" when unknown. ResetApprox says it was derived from
	// a coarse source. WindowMins is the window length, 0 when unknown.
	WindowReset string
	ResetApprox bool
	WindowMins  int
	UsedPct     float64
	// FirstObservedAt and LastObservedAt are RFC3339 UTC seconds.
	FirstObservedAt, LastObservedAt string
	Period                          int
}

// limitWindow is a window as the series knows it: what its runs agree on.
type limitWindow struct {
	ID          string
	Reset       string
	ResetApprox bool
	Mins        int
}

func (r LimitRun) window() limitWindow {
	return limitWindow{ID: r.WindowID, Reset: r.WindowReset, ResetApprox: r.ResetApprox, Mins: r.WindowMins}
}

// limitHistoryObs is one observation as history takes it.
type limitHistoryObs struct {
	UsedPct     float64
	Reset       string
	ResetApprox bool
	Mins        int
	At          string
	EpochSince  string
	Period      int
}

type limitRunAction int

const (
	// limitRunSkip: nothing to write (a resend, a late point, or one older than the series' newest).
	limitRunSkip limitRunAction = iota
	// limitRunDrop: a re-report of an earlier window or a newer reading of an older one. Left out
	// of history and counted.
	limitRunDrop
	// limitRunExtend: the newest run's last_observed_at moves to the observation (and the window
	// may be refined).
	limitRunExtend
	// limitRunNew: a new run, in the current window or a new one.
	limitRunNew
)

// limitRunDecision is what to do with one observation. Window is the window the observation
// belongs to after the decision, with its refined reset and length. Refined says the window's
// reset precision or length improved, so every run of the window takes the new values.
type limitRunDecision struct {
	Action  limitRunAction
	Window  limitWindow
	Refined bool
}

// limitResetsMatch reports whether two resets are the same instant within the stored
// precision: 2 minutes when either is approximate, 60 s when both are exact. earlier says b is
// before a beyond the tolerance, and later after it. Unparseable or unknown resets never match.
func limitResetsMatch(a string, aApprox bool, b string, bApprox bool) (same, later bool) {
	ta, err1 := time.Parse(time.RFC3339, a)
	tb, err2 := time.Parse(time.RFC3339, b)
	if err1 != nil || err2 != nil {
		return false, false
	}
	tol := limitResetTolExact
	if aApprox || bApprox {
		tol = limitResetTolApprox
	}
	d := tb.Sub(ta)
	if d < 0 {
		d = -d
	}
	if d <= tol {
		return true, false
	}
	return false, tb.After(ta)
}

// decideLimitRun places one observation in a series. tail is the series' newest run (by
// last_observed_at), nil for an empty series. earlier lists the windows of the series' older
// runs (distinct window ids, any order, the tail's window may be among them). The caller has
// already refused what is too old or from before the board was switched back on.
//
// Order of checks: an observation not after the tail's last observation is a resend (skip), or
// at the same second with the same value in the same window it may only refine the window's
// reset precision or fill in an unknown length. Then the window match (decision 1, Windows),
// then the value: any change, a decrease included, is a new run.
func decideLimitRun(tail *LimitRun, earlier []limitWindow, o limitHistoryObs) limitRunDecision {
	fresh := limitWindow{ID: o.At, Reset: o.Reset, ResetApprox: o.ResetApprox && o.Reset != "", Mins: o.Mins}
	if tail == nil {
		return limitRunDecision{Action: limitRunNew, Window: fresh}
	}
	if o.At < tail.LastObservedAt {
		return limitRunDecision{Action: limitRunSkip}
	}
	cur := tail.window()
	win, status := matchLimitWindow(cur, earlier, fresh)
	switch status {
	case matchDropped:
		if o.At == tail.LastObservedAt {
			return limitRunDecision{Action: limitRunSkip}
		}
		return limitRunDecision{Action: limitRunDrop}
	case matchNewWindow:
		if o.At == tail.LastObservedAt {
			return limitRunDecision{Action: limitRunSkip}
		}
		return limitRunDecision{Action: limitRunNew, Window: fresh}
	}
	refined := win.Reset != cur.Reset || win.ResetApprox != cur.ResetApprox || win.Mins != cur.Mins
	sameValue := o.UsedPct == tail.UsedPct
	if o.At == tail.LastObservedAt {
		// Same second: only an improvement of the window is news.
		if sameValue && refined {
			return limitRunDecision{Action: limitRunExtend, Window: win, Refined: true}
		}
		return limitRunDecision{Action: limitRunSkip}
	}
	if sameValue && o.EpochSince == tail.EpochSince && o.Period == tail.Period {
		return limitRunDecision{Action: limitRunExtend, Window: win, Refined: refined}
	}
	return limitRunDecision{Action: limitRunNew, Window: win, Refined: refined}
}

type limitMatch int

const (
	matchSame limitMatch = iota
	matchNewWindow
	matchDropped
)

// matchLimitWindow compares an observation's window with the series' current one. It returns the
// window the observation belongs to (the current one refined, for matchSame).
func matchLimitWindow(cur limitWindow, earlier []limitWindow, obs limitWindow) (limitWindow, limitMatch) {
	// A unit sent with no reset (copilot's pools) is a window with an unknown reset: it matches
	// only another unknown-reset window. It is never forecast.
	if cur.Reset == "" || obs.Reset == "" {
		if cur.Reset == "" && obs.Reset == "" {
			if cur.Mins != 0 && obs.Mins != 0 && cur.Mins != obs.Mins {
				return obs, matchNewWindow
			}
			out := cur
			if out.Mins == 0 {
				out.Mins = obs.Mins
			}
			return out, matchSame
		}
		return obs, matchNewWindow
	}
	// A known length that differs from the current window's is checked first against the series'
	// earlier windows: one with that length and a reset within tolerance is a re-report of it.
	// Otherwise it is a new window, whatever the reset's direction.
	if cur.Mins != 0 && obs.Mins != 0 && cur.Mins != obs.Mins {
		for _, w := range earlier {
			if w.Mins != obs.Mins || w.Reset == "" {
				continue
			}
			if same, _ := limitResetsMatch(w.Reset, w.ResetApprox, obs.Reset, obs.ResetApprox); same {
				return w, matchDropped
			}
		}
		return obs, matchNewWindow
	}
	same, later := limitResetsMatch(cur.Reset, cur.ResetApprox, obs.Reset, obs.ResetApprox)
	if !same {
		if later {
			return obs, matchNewWindow
		}
		// An earlier reset beyond the tolerance, with no length change: a newer reading of an
		// older window (codex picks per window from several sources).
		return cur, matchDropped
	}
	out := cur
	if cur.ResetApprox && !obs.ResetApprox {
		// An exact reset replaces an approximate one and the window keeps its id.
		out.Reset, out.ResetApprox = obs.Reset, false
	}
	if out.Mins == 0 {
		out.Mins = obs.Mins
	}
	return out, matchSame
}

// limitHistoryTakes is the admission rule for history: an observation that is not older than
// the retention, and not from before the board was last switched back on plus the clock skew
// margin (resumedAt is "" when the board was never switched off and on). now is the CP's.
func limitHistoryTakes(obsAt, resumedAt string, now time.Time, skew time.Duration) bool {
	t, err := time.Parse(time.RFC3339, obsAt)
	if err != nil {
		return false
	}
	if t.Before(now.Add(-LimitHistoryRetention)) {
		return false
	}
	if resumedAt != "" {
		r, err := time.Parse(limitResumedLayout, resumedAt)
		if err != nil || t.Before(r.Add(skew)) {
			return false
		}
	}
	return true
}

// limitResumedLayout is how resumed_at is stored: UTC with fixed-width nanoseconds, the CP's own
// clock. The boundary is that instant, not the commit, and not the second it falls in.
const limitResumedLayout = "2006-01-02T15:04:05.000000000Z"
