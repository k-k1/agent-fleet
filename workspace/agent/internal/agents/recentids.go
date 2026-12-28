package agents

import (
	"log"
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
//
// Never add an input that may still run or may have run: the member gets its text back and sends
// it again under a new id, so it would run twice.
var Withdrawn = &withdrawnIDs{files: NewMsgLedger("withdrawn-inputs")}

// withdrawnIDs is kept on disk, like the drivers' ledgers: after an Agent restart those still
// refuse a resend, and without this record the refusal would again read as accepted. The memory
// copy covers an id whose write failed.
type withdrawnIDs struct {
	recent RecentIDs
	files  *MsgLedger
}

func (w *withdrawnIDs) Has(name, id string) bool {
	return w.recent.Has(name, id) || w.files.Seen(name, id)
}

func (w *withdrawnIDs) Add(name, id string) {
	if id == "" {
		return
	}
	w.recent.Add(name, id)
	if err := w.files.Record(name, id); err != nil {
		log.Printf("withdrawn input: %s: record %s: %v", name, id, err)
	}
}

// Forget drops a session's ids, once nothing can bring the session back.
func (w *withdrawnIDs) Forget(name string) {
	w.recent.Forget(name)
	w.files.Remove(name)
}
