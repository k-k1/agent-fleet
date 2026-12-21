// Package managed is the package-level scaffold every managed kind repeats: the registry of
// live handles and the lifecycle calls the Agent makes on a kind as a whole (reconcile at boot,
// abort and shutdown on the way down, the per-session aliveness questions). The handle itself
// stays the kind's own.
package managed

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Handle is what the lifecycle asks of a kind's handle. Each answers under the handle's own
// lock.
type Handle interface {
	// Alive reports a live runtime behind the handle.
	Alive() bool
	// Busy reports a turn running or input waiting (graceful shutdown waits on it; an exclusive
	// driver switch refuses on it).
	Busy() bool
	// HoldsEntry reports an entry taken from the queue and not yet settled: a move asks this,
	// under the exclusive gate, so it never starts while the runtime may be receiving input
	// (ADR 0115 decision 11.2). Entries still queued do not count: the move carries them.
	HoldsEntry() bool
	// Abort interrupts the running turn, if there is one (graceful shutdown's per-pane Ctrl-C).
	Abort()
}

// Downer is a handle with a child to stop at Agent shutdown: Down marks it dead and returns the
// stop, which Shutdown runs once it has released the registry.
type Downer interface {
	Down() (stop func())
}

// Lifecycle is one kind's registry and its kind-wide lifecycle calls. The registry is the kind's
// own mutex and map (tests and the kind's other code reach them directly), so Mu and Handles
// point at them; Handles is a pointer to the variable because a test may swap the map.
type Lifecycle[H Handle] struct {
	Kind string // session.Kind* constant
	// Name prefixes the reconcile log line ("<Name> managed: reconcile …").
	Name    string
	Mu      *sync.Mutex
	Handles *map[string]H
	Ledger  *agents.MsgLedger

	// Resume starts or reattaches m (the kind's Driver.Resume).
	Resume func(m session.Meta) error
	// SkipReconcile leaves m alone at reconcile, after the stopped check. nil: none skipped.
	SkipReconcile func(m session.Meta) bool
	// Claim takes the claim a Managed Resume needs against a concurrent switch to Terminal.
	// ok=false skips m; release ends the claim after Resume. nil: no claim.
	Claim func(name string) (release func(), ok bool)
	// AfterReconcile runs once every meta was handled. nil: nothing.
	AfterReconcile func(reason string)
	// LogReconcile reports a failed reconcile of m. nil: the "<Name> managed: reconcile" line.
	LogReconcile func(m session.Meta, reason string, err error)
}

// Get is the handle registered for name.
func (l *Lifecycle[H]) Get(name string) (H, bool) {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	h, ok := (*l.Handles)[name]
	return h, ok
}

// GetOrAdd is the handle registered for name, registering mk()'s first.
func (l *Lifecycle[H]) GetOrAdd(name string, mk func() H) H {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	h, ok := (*l.Handles)[name]
	if !ok {
		h = mk()
		(*l.Handles)[name] = h
	}
	return h
}

// Take removes name's handle from the registry and returns it (DropHandle's first step).
func (l *Lifecycle[H]) Take(name string) (H, bool) {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	h, ok := (*l.Handles)[name]
	delete(*l.Handles, name)
	return h, ok
}

// Live snapshots the handles whose runtime is alive.
func (l *Lifecycle[H]) Live() []H {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	var out []H
	for _, h := range *l.Handles {
		if h.Alive() {
			out = append(out, h)
		}
	}
	return out
}

// Alive reports whether the session has a live runtime handle.
func (l *Lifecycle[H]) Alive(name string) bool {
	h, ok := l.Get(name)
	return ok && h.Alive()
}

// Busy reports a turn running or queued for the session.
func (l *Lifecycle[H]) Busy(name string) bool {
	h, ok := l.Get(name)
	return ok && h.Busy()
}

// InFlight reports that the session's handle holds an entry it took from the queue and has not
// settled (Handle.HoldsEntry).
func (l *Lifecycle[H]) InFlight(name string) bool {
	h, ok := l.Get(name)
	return ok && h.HoldsEntry()
}

// RemoveLedger drops the session's ClientMessageID ledger. Only for /stop, which discards the
// slot's identity as well; halt and archive keep it because those sessions can resume.
func (l *Lifecycle[H]) RemoveLedger(name string) { l.Ledger.Remove(name) }

// Abort interrupts every running turn of a live handle.
func (l *Lifecycle[H]) Abort() {
	for _, h := range l.Live() {
		h.Abort()
	}
}

// Shutdown marks every registered handle that has a child dead and stops the children, after
// releasing the registry. The conversation stays with the runtime, and the next boot's
// Reconcile reattaches.
func (l *Lifecycle[H]) Shutdown() {
	l.Mu.Lock()
	var stops []func()
	for _, h := range *l.Handles {
		if d, ok := any(h).(Downer); ok {
			stops = append(stops, d.Down())
		}
	}
	l.Mu.Unlock()
	for _, stop := range stops {
		stop()
	}
}

// reconcileGateWait bounds how long a reconcile waits for one session's lifecycle gate (a move,
// a route switch or a stopped-only archive holding it). A session it gives up on stays stopped,
// and the member's resume click retries it.
var reconcileGateWait = 30 * time.Second

// ReserveLaunch is the seam package sessionx fills with its launch reservation: it holds the
// folder m runs in against a working-copy or space delete until release, or refuses with the
// reason when a delete of it is in flight or has settled m. The default, with no sessionx linked
// in (a kind's own tests), reserves nothing.
var ReserveLaunch = func(m session.Meta) (release func(), err error) { return func() {}, nil }

// RecordProcessStarted is the seam package sessionx fills with its record of the root a started
// process entered (Meta.LaunchRoot). Reconcile calls it after it brought a session back that was not
// running; a kind's own tests leave it nil.
var RecordProcessStarted func(m session.Meta)

// Reconcile reattaches the kind's managed sessions after an Agent boot or a runtime death. It
// covers every managed meta of the kind that is not archived and not deliberately stopped. On
// failure the session stays stopped and the member's resume click retries it.
//
// Each Resume holds the session's lifecycle gate shared (lifegate), as /start does, and the meta
// is judged again inside it: a stopped-only archive decides "not running" under the gate held
// exclusively, so a reconcile working from the list read before the archive's mark must not
// bring the shelved session back to life.
//
// Resume also runs under a reservation of the session's folder (ReserveLaunch): a delete that
// decides while the runtime is down sees no running session, so without it the delete could move
// the folder away from under the session this brings back.
func (l *Lifecycle[H]) Reconcile(reason string) {
	for _, m := range session.ListMetas() {
		if l.reconcilable(m) {
			l.reconcileOne(m.Name, reason)
		}
	}
	if l.AfterReconcile != nil {
		l.AfterReconcile(reason)
	}
}

// reconcileOne is Reconcile for one session. The order is the one every Managed start takes:
// lifecycle gate, folder reservation, claim.
func (l *Lifecycle[H]) reconcileOne(name, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), reconcileGateWait)
	lease, err := lifegate.Enter(ctx, name)
	cancel()
	if err != nil {
		log.Printf("%s managed: reconcile %s (%s): not resumed: %v", l.Name, name, reason, err)
		return
	}
	defer lease.Release()
	cur, ok := session.ReadMeta(name)
	if !ok || !l.reconcilable(cur) {
		return
	}
	releaseLaunch, err := ReserveLaunch(cur)
	if err != nil {
		log.Printf("%s managed: reconcile %s (%s): not resumed: %v", l.Name, name, reason, err)
		return
	}
	defer releaseLaunch()
	if l.Claim != nil {
		releaseClaim, ok := l.Claim(name)
		if !ok {
			return
		}
		defer releaseClaim()
	}
	wasUp := l.Alive(name) // a registered handle of a dead thread is not up: its Resume is a start
	if err := l.Resume(cur); err != nil {
		if l.LogReconcile != nil {
			l.LogReconcile(cur, reason, err)
		} else {
			log.Printf("%s managed: reconcile %s (%s): %v", l.Name, name, reason, err)
		}
		return
	}
	// A thread that was already up keeps the root it entered; only a start is recorded.
	if !wasUp && RecordProcessStarted != nil {
		RecordProcessStarted(cur)
	}
}

// reconcilable reports whether Reconcile resumes m: a managed session of this kind that is not
// archived and not deliberately stopped, and that the kind does not skip.
func (l *Lifecycle[H]) reconcilable(m session.Meta) bool {
	if m.Kind != l.Kind || m.DriverKind() != session.DriverManaged || m.Archived {
		return false
	}
	if m.StoppedAt != "" {
		if _, ok := l.Get(m.Name); !ok {
			return false // deliberately stopped — resume only on user action
		}
	}
	return l.SkipReconcile == nil || !l.SkipReconcile(m)
}
