// Package sshhold is how one open SSH stream holds its Workspace awake against idle stop (ADR 0152,
// "Idle stop"): only until the incarnation's lease ends, and along with that lease when the member
// renews or releases it while the stream is open.
package sshhold

import (
	"sync"
	"time"
)

// Hold is one stream's hold. Nothing here waits on the database under mu, and Follow never waits on
// it at all: it is called by the loop that has to end a stream on time.
type Hold struct {
	acquire func(end time.Time) (release func(), err error)
	note    func()

	mu      sync.Mutex
	end     time.Time // the lease's end, as last read
	asOf    time.Time // when that read began
	release func()    // non-nil while the presence is registered
	bound   time.Time // the end that registration was made with
	timer   *time.Timer
	// started is set once the hand-off has made the first registration (or found the lease over):
	// until then Follow only remembers the lease, so there are never two registrations.
	started, closed   bool
	acquiring, noting bool
}

// New is a hold that registers nothing until Start. acquire registers a presence that holds
// the Workspace until end at most, and returns its release. It may wait on the database.
func New(acquire func(end time.Time) (release func(), err error)) *Hold {
	return &Hold{acquire: acquire}
}

// Start takes over what the hand-off registered until end (nil: the lease was over, nothing is
// held), the lease's end as read at asOf. A renewal or release that Follow brought meanwhile is newer
// and wins. note records that this stream holds the Workspace; it runs beside the
// caller, once now and once at every Follow that finds the Workspace held.
func (h *Hold) Start(release func(), end, asOf time.Time, note func()) {
	h.mu.Lock()
	h.bound = end
	if asOf.Before(h.asOf) {
		end, asOf = h.end, h.asOf
	}
	lapsed := time.Until(end) <= 0
	h.started, h.note = true, note
	if !lapsed {
		h.release = release
	}
	h.mu.Unlock()
	if lapsed && release != nil {
		release() // the lease ended while the registration waited
	}
	h.Follow(end, asOf)
}

// Follow makes the hold match a lease that ends at end: held until then, or not at all when that
// is past. A registration ends at the instant it was made with, so another end needs another one,
// made before the old one goes. A registration that fails is tried again by the next call. asOf is when the read of the
// lease began: a re-check that started before a renewal or release and answers after it must not
// undo it.
func (h *Hold) Follow(end, asOf time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || asOf.Before(h.asOf) {
		return
	}
	h.end, h.asOf = end, asOf
	if !h.started {
		return
	}
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
	left := time.Until(end)
	if left <= 0 {
		if rel := h.release; rel != nil {
			h.release = nil
			go rel()
		}
		return
	}
	h.timer = time.AfterFunc(left, h.lapse)
	if h.release != nil {
		h.noteLocked()
	}
	if !h.acquiring && !h.registeredLocked() {
		h.acquiring = true
		go h.get()
	}
}

// registeredLocked says whether the registration is for the lease's current end. The lease is kept
// in whole seconds, and the replica that renewed it tells its streams before that rounding.
func (h *Hold) registeredLocked() bool { return h.release != nil && h.bound.Unix() == h.end.Unix() }

// lapse ends the hold when the lease has run out. A timer that a renewal overtook finds the new
// end and leaves the hold alone: Follow has set another timer for it.
func (h *Hold) lapse() {
	h.mu.Lock()
	if h.closed || time.Until(h.end) > 0 {
		h.mu.Unlock()
		return
	}
	rel := h.release
	h.release = nil
	h.mu.Unlock()
	if rel != nil {
		rel()
	}
}

// get registers until the registration matches the lease, which may move while one waits.
func (h *Hold) get() {
	for {
		h.mu.Lock()
		end := h.end
		if h.closed || time.Until(end) <= 0 || h.registeredLocked() {
			h.acquiring = false
			h.mu.Unlock()
			return
		}
		h.mu.Unlock()
		rel, err := h.acquire(end)
		h.mu.Lock()
		if err != nil {
			h.acquiring = false
			h.mu.Unlock()
			return
		}
		// The stream may have ended, or the lease been released, while the registration waited:
		// then the new one is what goes.
		old := rel
		if !h.closed && time.Until(h.end) > 0 {
			old, h.release, h.bound = h.release, rel, end
			h.noteLocked()
		}
		h.mu.Unlock()
		if old != nil {
			go old() // beside this: a stuck release must not keep the next renewal waiting
		}
	}
}

// noteLocked records the hold beside the caller, one write at a time: a database that has stopped
// answering must not collect a goroutine per re-check.
func (h *Hold) noteLocked() {
	if h.noting {
		return
	}
	h.noting = true
	go func() {
		h.note()
		h.mu.Lock()
		h.noting = false
		h.mu.Unlock()
	}()
}

// Close ends the hold for good and returns once the presence is gone.
func (h *Hold) Close() {
	h.mu.Lock()
	h.closed = true
	if h.timer != nil {
		h.timer.Stop()
	}
	rel := h.release
	h.release = nil
	h.mu.Unlock()
	if rel != nil {
		rel()
	}
}
