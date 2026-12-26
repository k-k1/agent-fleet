package sessionx

import (
	"slices"
	"sync"
)

// acceptedTurnIDs is how many client message ids are kept per session.
const acceptedTurnIDs = 64

// acceptedTurns remembers the client message ids /turn has handed to a Managed driver. A retry
// after a lost HTTP response must be answered without reaching the handler's "working" write: the
// driver's ledger refuses to run the input again, so no turn would ever clear that state. Kept in
// memory only: after an Agent restart the ledger still stops the second run.
var acceptedTurns = turnIDs{byName: map[string][]string{}}

type turnIDs struct {
	mu     sync.Mutex
	byName map[string][]string
}

func (t *turnIDs) has(name, id string) bool {
	if id == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Contains(t.byName[name], id)
}

func (t *turnIDs) add(name, id string) {
	if id == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	ids := append(t.byName[name], id)
	if len(ids) > acceptedTurnIDs {
		ids = slices.Clone(ids[len(ids)-acceptedTurnIDs:])
	}
	t.byName[name] = ids
}
