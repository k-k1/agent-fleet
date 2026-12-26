package assistfacts

import (
	"sort"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

func sessionKey(name string) string { return "session:" + name }

// gone reports a row that is only the trace of a session now living elsewhere.
func gone(s session.Session) bool { return s.MovedTo != "" || s.Retired || s.Archived }

// waitReason is why s waits for the member, "" when it does not. It follows the Console's
// needsAttention (lib/sessionview.ts), so the Assistant and the session list agree. A session
// waiting for a usage limit to reset is not in it: nobody has to act.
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
	for _, s := range v.rows {
		if gone(s) {
			continue
		}
		if s.Alive && s.State == agents.StateAuth {
			ended[s.Kind] = append(ended[s.Kind], s)
			continue
		}
		f := Fact{Key: sessionKey(s.Name), Kind: KindSession, Title: s.Display, Sessions: []SessionRef{ref(s)},
			Branch: s.Branch, ObservedAt: v.at, Seen: SeenNow, source: SourceSessions}
		if why := waitReason(s); why != "" {
			f.Reasons = []string{why}
			if m, ok := v.metas[s.Name]; ok {
				if a, ok := v.r.Ask(m); ok && a.Kind == why {
					f.AskID = a.ID
				}
			}
			f.mark = mark{State: why, Detail: f.AskID}
			waiting = append(waiting, f)
			continue
		}
		end := v.ends[s.Name]
		idle := !s.Alive || s.State == "" || s.State == "idle"
		// A refusal by a usage limit is waited out, not dealt with (see waitReason).
		if idle && end.Reason == status.TurnEndReasonFailed && !end.Limit {
			f.Reasons = []string{"turn_failed"}
			f.mark = mark{State: "turn_failed", Detail: end.At}
			waiting = append(waiting, f)
		}
	}
	// One credential serves every session of a kind, so its end is one fact and not one per session.
	for kind, ss := range ended {
		f := Fact{Key: "sign_in:agent:" + kind, Kind: KindSignIn, Reasons: []string{"sign_in_again"}, Provider: "agent",
			Item: kind, ObservedAt: v.at, Seen: SeenNow, source: SourceSessions}
		for _, s := range ss {
			f.Sessions = append(f.Sessions, ref(s))
		}
		f.mark = mark{State: "sign_in_again", Detail: ss[0].AuthOkAt}
		signIns = append(signIns, f)
	}
	sort.Slice(signIns, func(i, j int) bool { return signIns[i].Key < signIns[j].Key })
	return waiting, signIns
}
