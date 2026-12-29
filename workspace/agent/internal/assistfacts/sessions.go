package assistfacts

import (
	"cmp"
	"sort"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

func sessionKey(name string) string { return "session:" + name }

// gone reports a row that is only the trace of a session now living elsewhere.
func gone(s session.Session) bool { return s.MovedTo != "" || s.Retired || s.Archived }

// waitReason is why s waits for the member, "" when it does not. It follows the Console's
// needsAttention (lib/sessionview.ts), so the Assistant and the session list agree. A session
// waiting for a usage limit to reset is not in it: nobody has to act. Nor is a carried question of
// a session that runs again: the member may have answered it in words, which nothing records.
func waitReason(s session.Session) string {
	if !s.Alive {
		if s.StoppedLimit == agents.StateSpendLimit {
			return agents.StateSpendLimit
		}
		// Without its folder the session cannot be started, so its question has no answer.
		if s.Resumable {
			return s.Carried
		}
		return ""
	}
	switch s.State {
	case "question", "plan", "permission", agents.StateBlocked, agents.StateSpendLimit:
		return s.State
	}
	return ""
}

// sessionFacts answers the sessions that wait or failed, and the agent sign-ins that ended.
func (v *view) sessionFacts() (waiting, signIns []Fact) {
	ended := map[string][]session.Session{}
	var kinds []string
	signInEnded := func(s session.Session) {
		if ended[s.Kind] == nil {
			kinds = append(kinds, s.Kind)
		}
		ended[s.Kind] = append(ended[s.Kind], s)
	}
	for _, s := range v.rows {
		if gone(s) {
			continue
		}
		if s.Alive && s.State == agents.StateAuth {
			signInEnded(s)
			continue
		}
		f := Fact{Key: sessionKey(s.Name), Kind: KindSession, Title: s.Display, Sessions: []SessionRef{ref(s)},
			Branch: s.Branch, ObservedAt: v.at, Seen: SeenNow, source: SourceSessions}
		if why := waitReason(s); why != "" {
			f.Reasons = []string{why}
			if m, ok := v.metas[s.Name]; ok {
				if a, ok := v.r.Ask(m, s.Alive); ok && a.Kind == why {
					f.AskID = a.ID
					v.asks[s.Name] = a
					if o, ok := sessionx.AskOfferOf(m, s.Alive, a); ok {
						f.Answer = &o
					}
				}
			}
			// Shown once too often rather than taken for the dialog before it.
			f.mark = mark{State: why, Detail: cmp.Or(f.AskID, v.asks[s.Name].Put)}
			waiting = append(waiting, f)
			continue
		}
		end := v.ends[s.Name]
		// A refusal by a usage limit is waited out, not dealt with (see waitReason).
		failed := (!s.Alive || s.State == "idle") && end.Reason == status.TurnEndReasonFailed && !end.Limit
		// Stopping a session does not repair its sign-in.
		if m, ok := v.metas[s.Name]; ok && !s.Alive && s.Resumable && v.r.SignInEnded(m, failed) {
			signInEnded(s)
			continue
		}
		if failed {
			f.Reasons = []string{"turn_failed"}
			if at, err := time.Parse(time.RFC3339Nano, end.At); err == nil {
				f.EndedAt = at.UTC().Format(time.RFC3339)
			}
			f.mark = mark{State: "turn_failed", Detail: end.At}
			waiting = append(waiting, f)
		}
	}
	// One credential serves every session of a kind, so its end is one fact and not one per session.
	sort.Strings(kinds)
	for _, kind := range kinds {
		f := Fact{Key: "sign_in:agent:" + kind, Kind: KindSignIn, Reasons: []string{"sign_in_again"}, Provider: "agent",
			Item: kind, ObservedAt: v.at, Seen: SeenNow, source: SourceAgents, mark: mark{State: "sign_in_again"}}
		for _, s := range ended[kind] {
			f.Sessions = append(f.Sessions, ref(s))
			// When the ended credential was written, which only some rows can tell.
			f.mark.Detail = max(f.mark.Detail, s.AuthOkAt)
		}
		signIns = append(signIns, f)
	}
	return waiting, signIns
}
