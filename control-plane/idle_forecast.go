package main

import (
	"sort"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
)

// idleForecast answers "when does this workspace stop, and if it doesn't, who is holding
// it open" (docs/log/75 P4). The reaper puts one in the manager on every sweep and the
// admin screen reads it.
//
// Without it an operator has nothing to look at when auto-stop appears not to work: the
// reaper only logs, and the only way to investigate was to docker exec into someone else's
// container and read a status file. There are now several ways to hold a workspace awake
// (waiting on a human, background work, presence, a pin), so an invisible decision is one
// the operator cannot explain.
type idleForecast struct {
	// Enabled reports whether tier 2 (workspace stop) is on for this tenant. A timeout of
	// 0 must read as "the feature is switched off", not "nothing scheduled" — otherwise a
	// misconfiguration is indistinguishable from an idle countdown.
	Enabled bool `json:"enabled"`
	// StopAt is when the stop would happen if the current observation holds. Meaningful
	// only while Holders is empty.
	StopAt time.Time `json:"stopAt,omitempty"`
	// Holders are the reasons not to stop. Empty = nothing is holding it (the clock is
	// running towards StopAt).
	Holders []idleHolder `json:"holders,omitempty"`
	// ObservedAt is when this was read. The screen has to be able to say as of when it is
	// talking: the value is a sweep interval old, so it must not be presented to the
	// second.
	ObservedAt time.Time `json:"observedAt"`
}

// idleHolder is one reason not to stop. Kind is the vocabulary the screen picks its wording
// from; Session names the session when there is one.
type idleHolder struct {
	// Kind: "working" (a turn is running) / "background" (background job or subagent) /
	// "pin" (pinned against auto-stop) / "watching" (a human is touching it) / "recent"
	// (recent activity) / "repojob" (a repository import is in flight — docs/log/78) /
	// "imagejob" (an image job is running or queued)
	Kind    string `json:"kind"`
	Session string `json:"session,omitempty"`
	// Until is the pin's expiry, set only when Kind=="pin".
	Until string `json:"until,omitempty"`
	// Since is when the holding session's current busy state began (RFC3339), set when Kind ==
	// "working" or "background" and the Agent reported it. Approximate; see session.Session.StateSince.
	Since string `json:"since,omitempty"`
	// LapseAt is when a "background" hold stops counting (the period's start plus
	// background_hold_max, on this process's clock); absent when the bound is off. For "working":
	// when this hold stops counting if nothing moves: the last sign of
	// progress plus agentsession.BusyProgressLapse, on this process's clock. Set only when the Agent reported
	// a progress age (absent = the hold never lapses for this row).
	LapseAt string `json:"lapseAt,omitempty"`
}

// holdersOf builds the reasons not to stop from one sweep's session list and presence. A
// pure function, fed the same inputs as the reaper's own decision and ordered the same way.
func holdersOf(sessions []agentsession.Session, watched bool, now time.Time, repoJobs, imageJobs int, bgMax time.Duration) []idleHolder {
	var out []idleHolder
	for _, s := range sessions {
		if !s.Alive {
			continue
		}
		switch {
		case agentsession.KeepAwake(s.KeepAwakeUntil, now):
			// A pin is checked before working: something the user declared explicitly
			// explains more than a turn that happens to be running right now, and it
			// points at the action that ends it (remove the pin).
			out = append(out, idleHolder{Kind: "pin", Session: s.Name, Until: s.KeepAwakeUntil})
		case s.BackgroundBusy && !agentsession.BackgroundLapsed(s, bgMax):
			// Same predicate as agentsession.ActivityAt: a lapsed background row is not a holder.
			out = append(out, backgroundHolder(s, now, bgMax))
		case s.BackgroundBusy:
			// Lapsed: no holder, and not the working arm below either — the reaper does not
			// read state for a BackgroundBusy row.
		case agentsession.BusyState(s.State) && !agentsession.ProgressLapsed(s):
			// Never enumerate state names here — go through the same predicate the
			// reaper's busy check (agentsession.ActivityOf) uses. Listing them by hand made
			// compacting machineBusy for the reaper while the screen showed empty
			// holders and a StopAt (docs/log/75 decision 11). A busy row whose progress
			// lapsed (agentsession.ProgressLapsed) is not a holder, exactly as in agentsession.ActivityOf.
			out = append(out, workingHolder(s, now))
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Session < out[j].Session })
	if repoJobs > 0 {
		// The one kind of work that belongs to no session. Leave it out and a workspace
		// mid-import looks like "holders empty, yet it sails past StopAt without
		// stopping", which the operator cannot explain.
		out = append(out, idleHolder{Kind: "repojob"})
	}
	if imageJobs > 0 {
		// Session-less for the same reason: the queue belongs to the workspace, and a job
		// enqueued from the Console has no session at all.
		out = append(out, idleHolder{Kind: "imagejob"})
	}
	if watched {
		// Placed after the session-derived reasons: "someone is watching" is not
		// something the reader can act on, whereas a running session points at a
		// concrete choice (wait for it, or stop it).
		out = append(out, idleHolder{Kind: "watching"})
	}
	return out
}

// workingHolder is the "working" holder for a row the reaper counts as busy. lapseAt is derived
// from the Agent-computed age and this process's clock, never from the Agent's absolute time,
// for the same skew reason agentsession.ProgressLapsed reads the age only.
func workingHolder(s agentsession.Session, now time.Time) idleHolder {
	h := idleHolder{Kind: "working", Session: s.Name, Since: s.StateSince}
	if s.ProgressAt != "" {
		h.LapseAt = now.Add(agentsession.BusyProgressLapse - time.Duration(s.ProgressAgeSec)*time.Second).Format(time.RFC3339)
	}
	return h
}

// backgroundHolder is the "background" holder for a row the reaper counts as busy. lapseAt comes
// from the Agent-computed age and this process's clock, like workingHolder's.
func backgroundHolder(s agentsession.Session, now time.Time, bgMax time.Duration) idleHolder {
	h := idleHolder{Kind: "background", Session: s.Name, Since: s.BackgroundSince}
	if bgMax > 0 && s.BackgroundSince != "" {
		h.LapseAt = now.Add(bgMax - time.Duration(s.BackgroundAgeSec)*time.Second).Format(time.RFC3339)
	}
	return h
}

// putIdleForecast records the reaper's latest read of one workspace.
func (m *manager) putIdleForecast(wsID string, f idleForecast) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.idleForecasts == nil {
		m.idleForecasts = map[string]idleForecast{}
	}
	m.idleForecasts[wsID] = f
}

// idleForecastFor returns the last recorded read, if any.
//
// A stale read is returned as is, never expired by a TTL: "no observation" and "an
// observation from a minute ago" mean different things on screen, and the second is
// something the reader can judge for themselves once ObservedAt is shown. A deployment
// whose reaper is not running never records anything at all, so that case stays
// distinguishable too.
func (m *manager) idleForecastFor(wsID string) (idleForecast, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.idleForecasts[wsID]
	return f, ok
}
