package agents

import (
	"slices"
	"sync"
)

// recentIDsCap is how many client message ids RecentIDs keeps per session.
const recentIDsCap = 64

// RecentIDs remembers the latest client message ids noted per session. It is kept in memory
// only, so it says nothing about what happened before an Agent restart. The zero value is ready.
type RecentIDs struct {
	mu     sync.Mutex
	byName map[string][]string
}

func (r *RecentIDs) Has(name, id string) bool {
	if id == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(r.byName[name], id)
}

func (r *RecentIDs) Add(name, id string) {
	if id == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := append(r.byName[name], id)
	if len(ids) > recentIDsCap {
		ids = slices.Clone(ids[len(ids)-recentIDsCap:])
	}
	if r.byName == nil {
		r.byName = map[string][]string{}
	}
	r.byName[name] = ids
}

// Forget drops a session's ids.
func (r *RecentIDs) Forget(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.byName, name)
}

// Withdrawn holds the ids of inputs taken out of a queue without being handed to the runtime
// again: removed, discarded by a stop or dropped by a teardown. A resend under such an id runs
// nothing, so /turn has to say so instead of answering it as accepted.
var Withdrawn RecentIDs
