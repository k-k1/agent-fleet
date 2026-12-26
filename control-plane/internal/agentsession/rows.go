package agentsession

import "github.com/k-k1/agent-fleet/control-plane/internal/store"

// storePlace is the mirror row's form of the relay's place.
func storePlace(p *Place) *store.SessionPlace {
	if p == nil {
		return nil
	}
	return &store.SessionPlace{Kind: p.Kind, ID: p.ID, Parent: p.Parent}
}

// Rows turns the Agent's session list into DB mirror rows. Every writer of the
// mirror goes through it: ReplaceSessions swaps the whole set, so a writer that leaves
// out Carried, Studio or Links erases them for the next reader (the stopped-workspace list).
func Rows(list []Session) []store.SessionRow {
	rows := make([]store.SessionRow, 0, len(list))
	moveTargets := make(map[string]bool)
	for _, s := range list {
		if s.MovedTo != "" {
			moveTargets[s.MovedTo] = true
		}
	}
	for _, s := range list {
		state := "stopped"
		if s.Alive {
			state = "running"
		}
		rows = append(rows, store.SessionRow{
			Name: s.Name, Kind: s.Kind, Dir: s.Dir, Repo: s.Repo,
			Label: s.Label, CreatedAt: s.CreatedAt, State: state, StoppedAt: stoppedAtOf(s),
			Carried: s.Carried, Studio: s.Studio,
			Origin: s.Origin, OriginSession: s.OriginSession, ScheduleID: s.ScheduleID, QueueCategoryID: s.QueueCategoryID,
			Move: store.SessionMove{Moving: s.Moving, MovedTo: s.MovedTo, QueueReplaces: s.QueueReplaces, QueueSuccessor: s.QueueSuccessor,
				PromptPending: s.InitialPromptState == "pending" && (len(s.QueueReplaces) != 0 || moveTargets[s.Name]),
				StoppedLimit:  s.StoppedLimit},
			Place: storePlace(s.Place),
			Links: store.SessionLinksFromJSON(s.Links),
		})
	}
	return rows
}

// stoppedAtOf is the instant to mirror for s: only a stopped row has one, so a session that was
// revived keeps no stale stop in the mirror.
func stoppedAtOf(s Session) string {
	if s.Alive {
		return ""
	}
	return s.StoppedAt
}
