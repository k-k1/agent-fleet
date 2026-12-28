package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/wslease"
)

// P3-9 idle-stop (scale-to-zero). A single background goroutine drives a
// two-tier reclaim so an OOM-prone single host (see host-oom-fleet-risk) sheds
// RAM as workspaces go cold:
//
//	Tier 1 — session auto-stop: an idle claude session (jsonl-durable, so
//	  resumable) is halted into "stopped" once it has sat idle past the tenant's
//	  session_idle_timeout. This frees the heavy claude process while the
//	  container keeps running. Shells are NOT halted here (halt = kill and a
//	  shell's live process/jobs are not durable) — they ride tier 2.
//
//	Tier 2 — workspace stop: a workspace with no live activity (no open
//	  terminal/preview connection, no working/question session, no recent
//	  request) past ws_idle_timeout is docker-stopped, reclaiming the rest.
//
//	Tier 3 — home hibernation: an ALREADY-STOPPED workspace whose home nobody
//	  has opened since home_hibernate_after is asked to put that home to sleep
//	  (ecs-ec2: snapshot the EBS volume and delete it; the next Start restores
//	  it). Runs on stopped workspaces, so it is the mirror image of tiers 1–2,
//	  and only a runtime that implements hibernatingRuntime does anything.
//
//	Tier 4 — home backup: every home_backup_every, a copy of the home is taken
//	  somewhere its Availability Zone is not. Unlike the other three this one is
//	  not about idleness at all — it runs whatever the workspace is doing, because
//	  the thing it protects against (losing the AZ) does not wait for people to go
//	  home. Only ecs-ec2 implements it; on every other runtime the home is not
//	  pinned to one AZ in the first place.
//
// Timeouts are per-tenant (tenantLimits, super_admin-editable) with a
// deployment default from env; "0" disables idle-stop for that tenant.

// connRegistry tracks the live signals the reaper needs but the DB doesn't
// carry: which workspaces have an open long-lived connection (someone is
// watching), which sessions have an attached terminal, and when each workspace
// was last touched by any request. All in-memory (resets on CP restart, which
// the reaper treats as a fresh grace window via bootTime).
type connRegistry struct {
	mu      sync.Mutex
	wsConns map[string]int // workspaceID -> open long-lived conns (terminal/preview)
	// wsAttn is the subset of wsConns that counts as presence only while a human
	// is still touching it (i.e. terminals). A presence held by a scheduled-run
	// wake-up stays on the unconditional side: nobody is typing during a delivery,
	// and reading that as absence would stop the workspace mid-delivery.
	wsAttn map[string]int
	// bounded is the subset of wsConns that holds the workspace only until a fixed instant
	// (an SSH stream's lease end). Kept by instant rather than by a timer that calls doneConn:
	// the release can be stuck behind a database write, and the hold must end regardless.
	// Never attention-bearing: watched subtracts these from the unconditional side.
	bounded   map[string]map[*boundedConn]struct{}
	attached  map[string]map[string]int // workspaceID -> session name -> attached terminals
	lastSeen  map[string]time.Time      // workspaceID -> last request activity
	lastInput map[string]time.Time      // workspaceID -> last TERMINAL keystroke
	// sessInput is lastInput per attached session, for tier 1. Kept apart from the
	// workspace-wide clock so typing into one session's terminal does not spare
	// another session whose pane was left open untouched.
	sessInput map[string]map[string]time.Time // workspaceID -> session -> last keystroke
	// parkedInput / parkedSessInput hold the clocks of a workspace / session whose last
	// terminal just detached, so an automatic reconnect (which does not stamp, see
	// addConnOpt) can take them back. Without them a connection flap that closes the old
	// socket before the new one attaches erases "typed a moment ago", while the opposite
	// order (or a second tab) keeps it — protection would depend on packet timing. Only
	// a marked reconnect consumes them; entries past presenceGrace are pruned.
	parkedInput     map[string]time.Time
	parkedSessInput map[string]map[string]time.Time
}

// boundedConn is one connection that stops counting as presence at notAfter.
type boundedConn struct{ notAfter time.Time }

const (
	workspacePresenceHeartbeat = 5 * time.Second
	workspacePresenceTTL       = 15 * time.Second
)

// presenceGrace is how long a terminal with no keystrokes still counts as
// presence. Without it, one forgotten Console tab holding a terminal pane open
// renews the presence lease every 5s and the workspace never stops — and unlike
// the other main cause of "it never stops" (a pending question), nothing on
// screen tells the user they are still being billed.
//
// Deliberately not per-tenant: this is a constant about human attention, not a
// billing policy — after 30 minutes without a keystroke nobody is at the
// keyboard. How long until a stop actually happens is still ws_idle_timeout
// (per-tenant); this value only keeps a permanently open socket from stopping
// that clock. Tier 1 applies the same bound per session: an attached terminal
// spares its session from the halt only within this grace (watchingSession).
// 0 disables it (any socket counts as presence, attached means watched).
var presenceGrace = 30 * time.Minute

func workspaceActivityAPIError(err error) *apiError {
	if errors.Is(err, agentsession.ErrWorkspaceStopping) {
		return &apiError{http.StatusConflict, "workspace_stopping", "workspace is stopping; retry after it has stopped"}
	}
	return &apiError{http.StatusServiceUnavailable, "activity_unavailable", "workspace activity could not be recorded"}
}

func newConnRegistry() *connRegistry {
	return &connRegistry{
		wsConns:   map[string]int{},
		wsAttn:    map[string]int{},
		bounded:   map[string]map[*boundedConn]struct{}{},
		attached:  map[string]map[string]int{},
		lastSeen:  map[string]time.Time{},
		lastInput: map[string]time.Time{},
		sessInput: map[string]map[string]time.Time{},

		parkedInput:     map[string]time.Time{},
		parkedSessInput: map[string]map[string]time.Time{},
	}
}

// touch records request activity against a workspace (called from every CP
// ingress). Cheap in-memory stamp — no DB write on the hot path.
func (r *connRegistry) touch(wsID string) {
	if r == nil || wsID == "" {
		return
	}
	r.mu.Lock()
	r.lastSeen[wsID] = time.Now()
	r.mu.Unlock()
}

// addConn/doneConn bracket a long-lived connection. session may be "" (preview /
// a fresh shell with no session name); a non-empty session also marks
// that specific session as terminal-attached, which spares it from tier 1 while
// keystrokes keep arriving (watchingSession).
func (r *connRegistry) addConn(wsID, session string, attention bool) {
	r.addConnOpt(wsID, session, attention, true)
}

// addConnOpt is addConn with control over the one input-clock side effect. With
// stampInput=false an attention connection still counts in wsConns/wsAttn and marks
// the session attached, but does not stamp lastInput / sessInput: the Console's
// automatic reconnect (see terminalAutoReconnect) is not a human arriving. Nothing
// else about attention changes.
func (r *connRegistry) addConnOpt(wsID, session string, attention, stampInput bool) {
	if r == nil || wsID == "" {
		return
	}
	r.mu.Lock()
	r.wsConns[wsID]++
	r.lastSeen[wsID] = time.Now()
	if attention {
		r.wsAttn[wsID]++
		// Opening it means someone is there now — start as present rather than
		// waiting for the first keystroke. Not for an automatic reconnect.
		if stampInput {
			r.lastInput[wsID] = time.Now()
		} else if p, ok := r.parkedInput[wsID]; ok {
			if p.After(r.lastInput[wsID]) {
				r.lastInput[wsID] = p
			}
			delete(r.parkedInput, wsID)
		}
	}
	if session != "" {
		if r.attached[wsID] == nil {
			r.attached[wsID] = map[string]int{}
		}
		r.attached[wsID][session]++
		if attention && stampInput {
			r.stampSessionInputLocked(wsID, session, time.Now())
		} else if attention {
			if p, ok := r.parkedSessInput[wsID][session]; ok {
				if p.After(r.sessInput[wsID][session]) {
					r.stampSessionInputLocked(wsID, session, p)
				}
				delete(r.parkedSessInput[wsID], session)
			}
		}
	}
	r.mu.Unlock()
}

// addAttentionConnAt registers a long-lived attention connection that is not a
// terminal (the visible browser pane) and raises the workspace input clock to `at`
// without moving it backwards. Unlike addConn it does not stamp "now": the pane's
// presence is the member's last real interaction, not the act of showing it.
func (r *connRegistry) addAttentionConnAt(wsID string, at time.Time) {
	if r == nil || wsID == "" {
		return
	}
	r.mu.Lock()
	r.wsConns[wsID]++
	r.wsAttn[wsID]++
	r.lastSeen[wsID] = time.Now()
	if at.After(r.lastInput[wsID]) {
		r.lastInput[wsID] = at
	}
	r.mu.Unlock()
}

// addConnUntil registers a connection that is unconditional presence before notAfter and none
// from then on, and returns the call that unregisters it. The connection stays in wsConns until
// that call; watched is what stops counting it. A zero notAfter is a bound already past, not
// "no bound": an unbounded connection goes through addConn.
func (r *connRegistry) addConnUntil(wsID string, notAfter time.Time) (done func()) {
	if r == nil || wsID == "" {
		return func() {}
	}
	c := &boundedConn{notAfter: notAfter}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.wsConns[wsID]++
	r.lastSeen[wsID] = time.Now()
	if r.bounded[wsID] == nil {
		r.bounded[wsID] = map[*boundedConn]struct{}{}
	}
	r.bounded[wsID][c] = struct{}{}
	return func() {
		// Both under one lock: a reader between the two would see an expired connection as
		// unbounded, or subtract one that is no longer counted.
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.bounded[wsID], c)
		if len(r.bounded[wsID]) == 0 {
			delete(r.bounded, wsID)
		}
		r.doneConnLocked(wsID, "", false)
	}
}

func (r *connRegistry) doneConn(wsID, session string, attention bool) {
	if r == nil || wsID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.doneConnLocked(wsID, session, attention)
}

func (r *connRegistry) doneConnLocked(wsID, session string, attention bool) {
	if r.wsConns[wsID] > 0 {
		r.wsConns[wsID]--
	}
	if r.wsConns[wsID] == 0 {
		delete(r.wsConns, wsID)
		if li, ok := r.lastInput[wsID]; ok {
			r.parkedInput[wsID] = li
		}
		delete(r.lastInput, wsID)
	}
	if attention {
		if r.wsAttn[wsID] > 0 {
			r.wsAttn[wsID]--
		}
		if r.wsAttn[wsID] == 0 {
			delete(r.wsAttn, wsID)
		}
	}
	r.lastSeen[wsID] = time.Now() // a disconnect is itself recent activity
	if session != "" && r.attached[wsID] != nil {
		if r.attached[wsID][session] > 0 {
			r.attached[wsID][session]--
		}
		if r.attached[wsID][session] == 0 {
			delete(r.attached[wsID], session)
			if r.sessInput[wsID] != nil {
				if t, ok := r.sessInput[wsID][session]; ok {
					if r.parkedSessInput[wsID] == nil {
						r.parkedSessInput[wsID] = map[string]time.Time{}
					}
					r.parkedSessInput[wsID][session] = t
				}
				delete(r.sessInput[wsID], session)
				if len(r.sessInput[wsID]) == 0 {
					delete(r.sessInput, wsID)
				}
			}
		}
		if len(r.attached[wsID]) == 0 {
			delete(r.attached, wsID)
		}
	}
	r.pruneParkedLocked(time.Now())
}

// pruneParkedLocked drops parked clocks that no reconnect could still use: older than
// presenceGrace (or all of them when the grace is disabled and nothing reads the clocks).
func (r *connRegistry) pruneParkedLocked(now time.Time) {
	stale := func(t time.Time) bool { return presenceGrace <= 0 || now.Sub(t) >= presenceGrace }
	for ws, t := range r.parkedInput {
		if stale(t) {
			delete(r.parkedInput, ws)
		}
	}
	for ws, m := range r.parkedSessInput {
		for sess, t := range m {
			if stale(t) {
				delete(m, sess)
			}
		}
		if len(m) == 0 {
			delete(r.parkedSessInput, ws)
		}
	}
}

// snapshot returns (open conns, last-seen, ok) for a workspace. The count is what is
// registered, bounded connections past their instant included; watched judges presence.
func (r *connRegistry) snapshot(wsID string) (conns int, lastSeen time.Time, ok bool) {
	if r == nil {
		return 0, time.Time{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	ls, has := r.lastSeen[wsID]
	return r.wsConns[wsID], ls, has
}

// noteInput records a terminal keystroke (or a reported interaction on the visible
// browser pane, browserViewer.noteInteraction) — the one signal that says a human is
// actually there. Pings and resizes deliberately do NOT come through here: a
// background tab sends both, and counting them would restore exactly the "an
// open socket warms the workspace forever" behaviour this exists to remove.
//
// session is the terminal's session ("" for a shell with no session name), so tier 1
// can tell which session the human is at.
func (r *connRegistry) noteInput(wsID, session string) {
	if r == nil || wsID == "" {
		return
	}
	r.mu.Lock()
	now := time.Now()
	r.lastInput[wsID] = now
	r.lastSeen[wsID] = now
	// Only while attached: a frame relayed after doneConn must not leave a clock behind.
	if session != "" && r.attached[wsID][session] > 0 {
		r.stampSessionInputLocked(wsID, session, now)
	}
	r.mu.Unlock()
}

func (r *connRegistry) stampSessionInputLocked(wsID, session string, now time.Time) {
	if r.sessInput[wsID] == nil {
		r.sessInput[wsID] = map[string]time.Time{}
	}
	r.sessInput[wsID][session] = now
}

// watched reports whether someone is present at this workspace right now.
//
// The answer is "is a human touching it", not "does a connection exist". A
// long-lived connection that is not a terminal (a scheduled-run wake-up) has no
// notion of a keystroke, so it counts as presence unconditionally — until its own
// notAfter when it has one (addConnUntil).
func (r *connRegistry) watched(wsID string, grace time.Duration, now time.Time) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	total := r.wsConns[wsID]
	for c := range r.bounded[wsID] {
		if !now.Before(c.notAfter) {
			total--
		}
	}
	if total <= 0 {
		return false
	}
	if total > r.wsAttn[wsID] {
		return true // any non-terminal connection counts as presence
	}
	if grace <= 0 {
		return true // disabled: a socket alone counts as presence
	}
	li, ok := r.lastInput[wsID]
	return ok && now.Sub(li) < grace
}

// attentionFresh reports whether the presence lease may keep being renewed
// (called from the heartbeat). Split out as a pure function so tests can pin the
// decision without waiting on the 5s goroutine.
func (r *connRegistry) attentionFresh(wsID string, grace time.Duration, now time.Time) bool {
	if r == nil || grace <= 0 {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	li, ok := r.lastInput[wsID]
	return ok && now.Sub(li) < grace
}

// watchingSession reports whether tier 1 must leave this session alone because someone
// is at its terminal: it is attached AND a keystroke reached one of ITS terminals within
// grace — the bound tier 2 applies to presence, kept per session so that typing in one
// session does not spare another left open untouched.
//
// Attachment alone is not enough: a Console tab left open with terminal panes keeps
// them attached for days, and the sessions were never folded (#3460; on a production
// deployment two idle sessions sat unhalted for two days until a CP restart cleared
// this registry). grace <= 0 restores "attached means watched".
func (r *connRegistry) watchingSession(wsID, session string, grace time.Duration, now time.Time) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.attached[wsID] == nil || r.attached[wsID][session] == 0 {
		return false
	}
	if grace <= 0 {
		return true
	}
	li, ok := r.sessInput[wsID][session]
	return ok && now.Sub(li) < grace
}

// touchWorkspace mirrors request activity both locally and into a single
// monotonic DB row. The shared watermark closes the HA blind spot where the
// reaper on CP-B could not see traffic served by CP-A.
func (m *manager) activityLockFor(wsID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activityLocks == nil {
		m.activityLocks = map[string]*sync.Mutex{}
	}
	if m.activityLocks[wsID] == nil {
		m.activityLocks[wsID] = &sync.Mutex{}
	}
	return m.activityLocks[wsID]
}

func (m *manager) touchWorkspace(ctx context.Context, wsID string) error {
	m.conns.touch(wsID)
	return m.recordWorkspaceActivity(ctx, wsID, false)
}

func (m *manager) recordWorkspaceActivity(ctx context.Context, wsID string, force bool) error {
	return m.recordWorkspaceActivityUntil(ctx, wsID, force, time.Time{})
}

// recordWorkspaceActivityUntil is recordWorkspaceActivity for a hold that ends at notAfter
// (zero = no bound): the shared connected_until never passes it, so other replicas stop
// treating the workspace as held at that instant even when the release is late. The row keeps
// the latest of all writers, so the bound does not shorten another connection's lease.
func (m *manager) recordWorkspaceActivityUntil(ctx context.Context, wsID string, force bool, notAfter time.Time) error {
	lock := m.activityLockFor(wsID)
	lock.Lock()
	defer lock.Unlock()
	now := time.Now().UTC()
	if !force {
		m.mu.Lock()
		protected := m.activityProtectedUntil[wsID]
		m.mu.Unlock()
		if protected.After(now) {
			return nil
		}
	}
	_, lastSeen, seen := m.conns.snapshot(wsID)
	if !seen {
		lastSeen = time.Now()
	}
	connectedUntil := now.Add(workspacePresenceTTL)
	// How long an unforced caller may skip its own write because this one covers it.
	protected := now.Add(workspacePresenceHeartbeat)
	if !notAfter.IsZero() && notAfter.Before(connectedUntil) {
		connectedUntil = notAfter
		if notAfter.Before(protected) {
			protected = notAfter
		}
	}
	accepted, err := m.store.RecordWorkspaceActivity(ctx, wsID, wslease.TS(lastSeen),
		wslease.TS(connectedUntil), wslease.TS(now))
	if err != nil {
		return err
	}
	if !accepted {
		return agentsession.ErrWorkspaceStopping
	}
	m.mu.Lock()
	if m.activityProtectedUntil == nil {
		m.activityProtectedUntil = map[string]time.Time{}
	}
	// Only forward: an earlier unbounded write still covers its own interval.
	if protected.After(m.activityProtectedUntil[wsID]) {
		m.activityProtectedUntil[wsID] = protected
	}
	m.mu.Unlock()
	return nil
}

// trackWorkspaceConnection publishes a renewable cross-replica presence lease
// for a scheduler keepalive. One goroutine per long-lived connection is
// bounded by the number of actual connections; DB storage remains one row per WS.
func (m *manager) trackWorkspaceConnection(ctx context.Context, wsID, session string) (func(), error) {
	return m.trackPresence(ctx, wsID, session, false)
}

// trackWorkspaceConnectionUntil is the same lease with an upper bound: from notAfter on the
// connection holds the workspace neither here nor on another replica, whether or not the
// release (or a write it waits for) has come through. The caller still releases it. notAfter
// must be set: a connection without a bound goes through trackWorkspaceConnection.
func (m *manager) trackWorkspaceConnectionUntil(ctx context.Context, wsID string, notAfter time.Time) (func(), error) {
	return m.holdPresence(ctx, wsID, false, notAfter, m.conns.addConnUntil(wsID, notAfter))
}

// trackWorkspaceTerminal is the same lease for an attached TERMINAL, with one
// difference that decides whether idle-stop works at all: the lease is renewed only
// while the human is still typing (docs/log/75 P3).
//
// Terminals need this because a socket only says "a connection exists", and a
// forgotten Console tab with a terminal pane open would renew the lease forever.
// Calling the returned noteInput on every keystroke makes the lease say "a human
// is touching it" instead. Terminal-generated replies (focus reports, DA/CPR answers,
// colour-query responses) are not keystrokes and never reach it (isTerminalPresence),
// and neither does the attach itself when the Console marked it an automatic
// reconnect (autoReconnect): only a first attach, which a human opened, starts the
// input clocks.
//
// noteInput sits on the keystroke relay path (proxy.go relay: onInput() → key
// forwarding), so any time spent blocking here is added latency before that key
// echoes back. Never make a keystroke wait on the presence write: coalescing
// only guarantees "not one write per keystroke", and the keystroke that does hit
// the write pays the full DB round trip. A terminal is judged on the
// single-character round trip.
//
// So the write goes to a dedicated goroutine behind a capacity-1 channel:
// keystrokes arriving mid-write leave at most one "do it again" and pass
// through. Presence is the monotone fact "there was a keystroke recently", so a
// dropped signal is re-derived by the next keystroke or heartbeat. The in-memory
// noteInput stays synchronous — the reaper's presence check reads it, and there
// being immediate is the point.
func (m *manager) trackWorkspaceTerminal(ctx context.Context, wsID, session string, autoReconnect bool) (release func(), noteInput func(), err error) {
	rel, err := m.trackPresenceOpt(ctx, wsID, session, true, !autoReconnect)
	if err != nil {
		return nil, nil, err
	}
	pending := make(chan struct{}, 1)
	stop := make(chan struct{})
	done := make(chan struct{})
	// Only real keystrokes are published, never the attach itself: a Console tab left
	// open reconnects on its own, and an attach stamp would keep refreshing the shared
	// clock with nobody typing, so tier 1 on another replica could never halt.
	go func() {
		defer close(done)
		var lastPublished time.Time
		var trailing <-chan time.Time
		for {
			select {
			case <-stop:
				return
			case <-trailing:
				trailing = nil
				lastPublished = time.Now()
				m.publishSessionInput(wsID, session)
			case <-pending:
				// Tier 1 on another replica reads this per-session stamp before
				// halting (sessionInputElsewhere). At most one write per interval,
				// and a keystroke that lands inside it is published when the
				// interval ends: dropping it would leave the stamp stale for good
				// if the user then stops typing.
				if wait := sessionInputPublishInterval - time.Since(lastPublished); wait <= 0 {
					lastPublished = time.Now()
					trailing = nil
					m.publishSessionInput(wsID, session)
				} else if trailing == nil {
					trailing = time.After(wait)
				}
				// The shared watermark (last_seen_at). force=false coalesces it
				// to once per 5s, so most rounds return after a lock and a map
				// lookup.
				ctxHB, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = m.recordWorkspaceActivity(ctxHB, wsID, false)
				cancel()
			}
		}
	}()
	return func() {
			close(stop)
			<-done
			rel()
		}, func() {
			m.conns.noteInput(wsID, session)
			select {
			case pending <- struct{}{}:
			default: // a write is already queued — the keystroke does not wait
			}
		}, nil
}

// sessionInputPublishInterval bounds how often one terminal writes the shared stamp.
var sessionInputPublishInterval = workspacePresenceHeartbeat

// publishSessionInput writes the shared per-session input stamp that tier 1 on other
// replicas consults. Best effort: a failed write only means a remote reaper may judge the
// session unwatched until the next keystroke publishes again. Sessionless shells have no
// tier-1 subject.
func (m *manager) publishSessionInput(wsID, session string) {
	if session == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := m.store.RecordSessionInput(ctx, wsID, session, wslease.TS(time.Now().UTC())); err != nil {
		log.Printf("presence: publish session input %s/%s: %v", wsID, session, err)
	}
}

func (m *manager) trackPresence(ctx context.Context, wsID, session string, attention bool) (func(), error) {
	return m.trackPresenceOpt(ctx, wsID, session, attention, true)
}

func (m *manager) trackPresenceOpt(ctx context.Context, wsID, session string, attention, stampInput bool) (func(), error) {
	m.conns.addConnOpt(wsID, session, attention, stampInput)
	return m.holdPresence(ctx, wsID, attention, time.Time{}, func() { m.conns.doneConn(wsID, session, attention) })
}

// holdPresence publishes and renews the shared lease of a connection the caller has just put
// in the registry; unregister takes it out again, on failure or on release. notAfter (zero =
// none) bounds every write of the lease.
func (m *manager) holdPresence(ctx context.Context, wsID string, attention bool, notAfter time.Time, unregister func()) (func(), error) {
	if err := m.recordWorkspaceActivityUntil(ctx, wsID, true, notAfter); err != nil {
		unregister()
		return nil, err
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(workspacePresenceHeartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if !notAfter.IsZero() && !time.Now().Before(notAfter) {
					return // nothing left to renew
				}
				// A terminal whose keystrokes stopped stops claiming presence.
				// The ticker keeps running, so typing again revives the lease on
				// the next tick.
				if attention && !m.conns.attentionFresh(wsID, presenceGrace, time.Now()) {
					continue
				}
				hbCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				if err := m.recordWorkspaceActivityUntil(hbCtx, wsID, true, notAfter); err != nil {
					log.Printf("workspace presence: %s: %v", wsID, err)
				}
				cancel()
			case <-stop:
				return
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stop)
			<-done
			unregister()
			flushCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = m.recordWorkspaceActivityUntil(flushCtx, wsID, true, notAfter)
			cancel()
		})
	}, nil
}

// reaper owns the sweep loop. sessionDef/wsDef are the deployment-default
// timeouts; per-tenant overrides come from tenantLimits.
type reaper struct {
	mgr        *manager
	interval   time.Duration
	sessionDef time.Duration
	// interactionDef is the default for a session parked on a human decision
	// (docs/log/75 §75.5).
	// Kept separate from plain idle because keeping the container awake until the
	// answer arrives is itself the cost.
	interactionDef time.Duration
	wsDef          time.Duration
	hibDef         time.Duration
	backupDef      time.Duration
	// backgroundDef is the deployment default of background_hold_max (0 = unbounded).
	backgroundDef time.Duration
	// refreshDef is the deployment default of image_refresh_quiet (#3656).
	refreshDef time.Duration
	// refreshStart replaces the real Start of the image refresh in tests.
	refreshStart func(ctx context.Context, ws store.Workspace) *apiError
	bootTime     time.Time

	// idleSince tracks, per live claude session, when it was first observed
	// idle-and-unattached. Reset when it goes busy/attached/away. Reaper is the
	// only writer (single goroutine) so no lock needed.
	idleSince map[string]time.Time // workspaceID|session -> first idle
}

func newReaper(mgr *manager, interval, sessionDef, interactionDef, wsDef, hibDef, backupDef, backgroundDef time.Duration) *reaper {
	return &reaper{
		mgr:            mgr,
		interval:       interval,
		sessionDef:     sessionDef,
		interactionDef: interactionDef,
		wsDef:          wsDef,
		hibDef:         hibDef,
		backupDef:      backupDef,
		backgroundDef:  backgroundDef,
		refreshDef:     defaultImageRefreshQuiet,
		bootTime:       time.Now(),
		idleSince:      map[string]time.Time{},
	}
}

func (rp *reaper) run(ctx context.Context) {
	log.Printf("idle-stop reaper: interval=%s session_default=%s interaction_default=%s ws_default=%s hibernate_default=%s backup_default=%s",
		rp.interval, rp.sessionDef, rp.interactionDef, rp.wsDef, rp.hibDef, rp.backupDef)
	t := time.NewTicker(rp.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			rp.sweep(ctx)
		}
	}
}

// sweep runs one pass over every running workspace, applying both tiers.
func (rp *reaper) sweep(ctx context.Context) {
	tenants, err := rp.mgr.store.ListTenants(ctx)
	if err != nil {
		log.Printf("idle-stop: list tenants: %v", err)
		return
	}
	live := map[string]bool{} // sessions seen this pass, to prune idleSince
	for _, t := range tenants {
		lim := parseLimits(t.Limits)
		var cl tierClocks
		cl.session, cl.sessionOn = idleTimeout(lim.SessionIdleTimeout, rp.sessionDef)
		cl.interaction, cl.interactionOn = interactionTimeout(lim, cl.session, cl.sessionOn, rp.interactionDef)
		cl.ws, cl.wsOn = idleTimeout(lim.WSIdleTimeout, rp.wsDef)
		cl.hibernate, cl.hibernateOn = idleTimeout(lim.HomeHibernateAfter, rp.hibDef)
		cl.backup, cl.backupOn = idleTimeout(lim.HomeBackupEvery, rp.backupDef)
		cl.bgMax = backgroundHoldMax(lim, rp.backgroundDef)
		cl.refresh, cl.refreshOn = idleTimeout(lim.ImageRefreshQuiet, rp.refreshDef)
		if !cl.anyOn() {
			continue // nothing enabled for this tenant
		}
		wss, err := rp.mgr.store.ListWorkspaces(ctx, t.ID)
		if err != nil {
			log.Printf("idle-stop: list workspaces (%s): %v", t.Slug, err)
			continue
		}
		for _, ws := range wss {
			rp.sweepWorkspace(ctx, ws, cl, live)
		}
	}
	// Drop trackers for sessions that no longer exist so a resumed session
	// starts its idle clock fresh.
	for k := range rp.idleSince {
		if !live[k] {
			delete(rp.idleSince, k)
		}
	}
}

// tierClocks is one tenant's resolved timeouts. A struct rather than five
// (duration, enabled) positional arguments: those would have to be fixed at
// every call site each time a tier is added, and swapping two of them still
// type-checks.
type tierClocks struct {
	session     time.Duration // tier1: idle, the turn simply ended
	interaction time.Duration // tier1: parked on a human decision (docs/log/75 §75.5)
	ws          time.Duration // tier2
	hibernate   time.Duration // tier3
	backup      time.Duration // tier4 (the only one that is not idleness — a period)
	// bgMax is background_hold_max, not a tier: how long background work may hold the
	// Workspace (0 = unbounded). Rides here so every activity test in a sweep sees one value.
	bgMax time.Duration
	// refresh is the quiet period before an opted-in workspace is restarted onto a new
	// image (image_refresh.go). Not a tier of the stop series: it restarts, it frees nothing.
	refresh time.Duration

	refreshOn     bool
	sessionOn     bool
	interactionOn bool
	wsOn          bool
	hibernateOn   bool
	backupOn      bool
}

// tier1For picks the clock for one session from its activity class. Anything
// that must not be folded away comes back on=false.
func (c tierClocks) tier1For(s agentsession.Session) (time.Duration, bool) {
	switch agentsession.ActivityOf(s, c.bgMax) {
	case agentsession.ActivityIdleWait:
		return c.session, c.sessionOn
	case agentsession.ActivityHumanWait:
		return c.interaction, c.interactionOn
	}
	return 0, false
}

func (c tierClocks) anyOn() bool {
	return c.sessionOn || c.interactionOn || c.wsOn || c.hibernateOn || c.backupOn || c.refreshOn
}

func (rp *reaper) sweepWorkspace(ctx context.Context, ws store.Workspace, cl tierClocks, live map[string]bool) {
	rt := rp.mgr.runtimeFor(ws, noSecretKeys) // secretKey unused for read/halt calls
	// Tier 4 first, and outside every state test below: a backup is not about whether
	// anybody is using this workspace. It takes no locks and changes nothing — a snapshot
	// of a volume is invisible to the volume — so there is no fence to wait behind either.
	if cl.backupOn {
		rp.backupHome(ctx, rt, ws, cl.backup)
	}
	// Only a "running" workspace is swept by tiers 1–2. "starting" (ECS cold pull) is
	// deliberately left alone — idle-stopping a workspace that is still converging would
	// cancel a legitimate launch; its idle clock starts once it actually runs.
	state := rt.State(ctx)
	if state != "running" {
		// Tier 3 is the mirror image: it only ever looks at a workspace that is ALREADY
		// stopped, which is why it lives on this side of the return. "starting" and "none"
		// are excluded on purpose — the first is a launch in flight, the second has no home
		// to put away (it may already be a snapshot).
		if cl.hibernateOn && state == "stopped" {
			rp.hibernateHome(ctx, rt, ws, cl.hibernate)
		}
		return
	}
	now := time.Now()

	// Ask the Agent for the live session list once; drives both tiers, and carries the limit
	// snapshot for the limit board (ADR 0111 decision 6), which is recorded only at the end.
	env, err := rp.mgr.agentSessionsEnvWithLimits(ctx, rt)
	if err != nil {
		// Agent unreachable (starting/unhealthy) — leave it be this pass.
		return
	}
	// Deferred so that every decision below is taken before the board touches the envelope,
	// and so that nothing the board does can return early out of this sweep.
	defer rp.mgr.recordLimitsFromEnvelope(ctx, ws, env, now)
	sessions := env.Sessions
	// busy = is there a reason to keep this workspace awake. Which state counts as
	// which lives in agentsession.ActivityOf (internal/agentsession/activity.go) and nowhere else;
	// deciding it inline here too means two places to keep in sync every time a
	// state is added, and that has drifted before.
	// A repo import (docs/log/78) is work even with zero sessions. Miss it and the
	// workspace stops in the middle of an hour-long clone/checkout, leaving a
	// half-made working copy — the interruption is detectable, the lost time is not
	// recoverable. An image job is the same case: the queue dies with the container.
	busy := env.JobsRunning()
	for _, s := range sessions {
		if agentsession.HoldsWorkspace(s, cl.bgMax) {
			busy = true
		}
		// How long before folding depends on the class: a turn that simply ended
		// uses session_idle_timeout, a wait on a human uses
		// interaction_idle_timeout. A tenant sets the two independently ("fold
		// questions away quickly to keep it cheap" vs "we want hours").
		to, on := cl.tier1For(s)
		// Gate on kind (docs/log/75 P5): for shell / ssm, halt means killing the
		// running job, so they are out of tier 1 (to protect one, use the "never
		// auto-stop" pin). Everything else — agent sessions, claude and managed
		// (codex / opencode / …) alike — has a resumable halt and may be folded.
		if !on || !agentsession.Tier1Foldable(s.Kind) || !agentsession.Tier1Reapable(s, cl.bgMax) {
			continue
		}
		key := ws.ID + "|" + s.Name
		live[key] = true
		if rp.mgr.conns.watchingSession(ws.ID, s.Name, presenceGrace, now) {
			delete(rp.idleSince, key) // someone is at its terminal
			continue
		}
		since, ok := rp.idleSince[key]
		if !ok {
			rp.idleSince[key] = now
			continue
		}
		if now.Sub(since) >= to {
			// The terminal may be held by another replica, whose connRegistry this
			// one cannot see: ask the shared stamp before the irreversible halt.
			// A failed lookup keeps the session running — halting on "don't know"
			// is what interrupts a user who is typing.
			remote, err := rp.sessionInputElsewhere(ctx, ws.ID, s.Name)
			if err != nil {
				log.Printf("idle-stop: shared session input %s/%s: %v (not halting)", ws.ContainerName, s.Name, err)
				continue
			}
			if remote {
				delete(rp.idleSince, key) // restart the idle clock
				continue
			}
			rp.haltSession(ctx, rt, ws, s.Name)
			delete(rp.idleSince, key)
		}
	}

	// Tier 2: stop the whole workspace once it is fully cold.
	_, lastSeen, seen := rp.mgr.conns.snapshot(ws.ID)
	// Presence is "did a human touch it recently", not "is a connection open".
	watched := rp.mgr.conns.watched(ws.ID, presenceGrace, now)
	base := rp.idleBase(seen, lastSeen, ws.LastActiveAt)
	// Publish the observation as-is. The admin screen only reads this and never
	// redoes the decision, so the screen for "why won't it stop" cannot give a
	// different answer than the reaper. Recorded even when wsOn is false —
	// "nothing scheduled" and "the feature is off" are not the same thing.
	// The image refresh (image_refresh.go) is not on this forecast: it is a restart that
	// frees nothing, and it leaves an audit row and a notice for "why did it restart".
	rp.mgr.putIdleForecast(ws.ID, idleForecast{
		Enabled:    cl.wsOn,
		StopAt:     base.Add(cl.ws),
		Holders:    holdersOf(sessions, watched, now, env.RepoJobs, env.ImageJobs, cl.bgMax),
		ObservedAt: now,
	})
	if cl.wsOn && !watched && !busy && now.Sub(base) >= cl.ws {
		rp.stopWorkspace(ctx, rt, ws, cl.ws, cl.bgMax)
		return
	}
	// Past tier 2 on purpose: a workspace that is cold enough to stop is stopped, and its
	// next Start picks the new image up anyway. The refresh only applies to one that is
	// quiet but not yet due to stop.
	if cl.refreshOn && !watched && !busy && now.Sub(base) >= cl.refresh {
		rp.refreshImage(ctx, rt, ws, cl)
	}
}

// idleBase is the tier-2 idle clock's start: the LATEST of the three activity
// signals — the reaper boot time (a CP restart grants a fresh grace window
// instead of reaping everything that looks stale), the in-memory last request
// (proxy/preview/chat traffic), and the DB last_active_at (bumped on every
// explicit start/stop). All three are considered unconditionally: an earlier
// version only consulted the DB when there was NO in-memory record, so a stale
// in-memory lastSeen (from an old terminal, hours ago) masked the fresh
// last_active_at written by a just-issued Start — and the reaper stopped the
// workspace within one sweep of it coming up (a manual start looked "cold").
func (rp *reaper) idleBase(seen bool, lastSeen time.Time, dbLastActive string) time.Time {
	base := rp.bootTime
	if seen && lastSeen.After(base) {
		base = lastSeen
	}
	if dbTS, err := time.Parse(time.RFC3339, dbLastActive); err == nil && dbTS.After(base) {
		base = dbTS
	}
	return base
}

// sessionInputElsewhere reports whether any replica published terminal input for the
// session within presenceGrace — the cross-replica half of watchingSession. The cutoff
// uses this replica's clock like tier 2's does; replica skew is negligible against the
// grace. With the grace disabled ("attached means watched") attachment is replica-local
// and cannot be shared, so this answers false.
func (rp *reaper) sessionInputElsewhere(ctx context.Context, wsID, session string) (bool, error) {
	if presenceGrace <= 0 {
		return false, nil
	}
	cutoff := wslease.TS(time.Now().UTC().Add(-presenceGrace))
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return rp.mgr.store.SessionHasRecentInput(ctx, wsID, session, cutoff)
}

// haltSession halts one idle claude session (Agent POST /sessions/{name}/halt).
func (rp *reaper) haltSession(ctx context.Context, rt runtime.Runtime, ws store.Workspace, name string) {
	req, _ := http.NewRequestWithContext(ctx, "POST", rt.Endpoint()+"/sessions/"+url.PathEscape(name)+"/halt", nil)
	if rt.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+rt.Token())
	}
	resp, err := agentHTTPClient.Do(req)
	if err != nil {
		log.Printf("idle-stop: halt %s/%s: %v", ws.ContainerName, name, err)
		return
	}
	_ = resp.Body.Close()
	log.Printf("idle-stop: halted idle claude session %s in %s (tenant %s)", name, ws.ContainerName, ws.TenantID)
}

// stopWorkspace stops a cold workspace through the same distributed lifecycle
// fence as explicit/admin stops. The idle reaper runs independently in every CP
// replica, so a direct Runtime.Stop could otherwise cross an approved shared
// operation or another holder's recreate/clean/start.
func (rp *reaper) stopWorkspace(ctx context.Context, rt runtime.Runtime, ws store.Workspace, wsTO, bgMax time.Duration) {
	rp.stopWorkspaceIf(ctx, rt, ws, wsTO, bgMax, nil)
}

// stopWorkspaceIf is stopWorkspace with a last word for the caller and a result. still, when
// non-nil, runs under the fences after every activity signal was re-read, and a false stops
// nothing. The result is true only when the workspace was actually stopped and recorded as
// such: the image refresh starts it again on that, and on nothing else.
func (rp *reaper) stopWorkspaceIf(ctx context.Context, rt runtime.Runtime, ws store.Workspace, wsTO, bgMax time.Duration, still func(context.Context) bool) bool {
	lock := rp.mgr.startLockFor(ws.ID)
	lock.Lock()
	defer lock.Unlock()
	lease, err := wslease.Acquire(ctx, rp.mgr.store, ws.MembershipID)
	if err != nil {
		log.Printf("idle-stop: lifecycle busy %s: %v", ws.ContainerName, err)
		return false
	}
	defer lease.Close()
	releaseFence, err := rp.mgr.acquireWorkspaceOperationFence(lease.Context(), ws.ID, rt)
	if err != nil {
		log.Printf("idle-stop: runtime fence %s: %v", ws.ContainerName, err)
		return false
	}
	defer releaseFence()
	if err := lease.Checkpoint(ctx); err != nil {
		log.Printf("idle-stop: lifecycle lost %s: %v", ws.ContainerName, err)
		return false
	}
	// A start/recreate may have won the local lock while this sweep was waiting.
	// Never turn its non-running transitional state into a fresh Stop.
	if rt.State(lease.Context()) != "running" {
		return false
	}
	// The initial idle decision was made before potentially waiting on three
	// fences. Re-read every activity signal while we own them; otherwise a proxy
	// reconnect or a session becoming busy during that wait would be stopped by a
	// stale sweep decision.
	freshWS, ok, err := rp.mgr.store.GetWorkspaceByMembership(lease.Context(), ws.MembershipID)
	if err != nil || !ok {
		log.Printf("idle-stop: refresh workspace %s: found=%v err=%v", ws.ContainerName, ok, err)
		return false
	}
	env, err := rp.mgr.agentSessionsEnv(lease.Context(), rt)
	if err != nil {
		log.Printf("idle-stop: refresh sessions %s: %v", ws.ContainerName, err)
		return false
	}
	if env.HoldsWorkspace(bgMax) {
		return false
	}
	_, lastSeen, seen := rp.mgr.conns.snapshot(ws.ID)
	if rp.mgr.conns.watched(ws.ID, presenceGrace, time.Now()) ||
		time.Since(rp.idleBase(seen, lastSeen, freshWS.LastActiveAt)) < wsTO {
		return false
	}
	checkNow := time.Now().UTC()
	recent, err := rp.mgr.store.WorkspaceHasRecentActivity(lease.Context(), ws.ID,
		wslease.TS(checkNow.Add(-wsTO)), wslease.TS(checkNow))
	if err != nil {
		log.Printf("idle-stop: shared activity %s: %v", ws.ContainerName, err)
		return false
	}
	if recent {
		return false
	}
	if still != nil && !still(lease.Context()) {
		return false
	}
	claimed, err := rp.mgr.store.ClaimWorkspaceIdleStop(lease.Context(), ws.ID, ws.MembershipID,
		lease.Token(), wslease.TS(checkNow.Add(-wsTO)), wslease.TS(checkNow))
	if err != nil || !claimed {
		if err != nil {
			log.Printf("idle-stop: claim %s: %v", ws.ContainerName, err)
		}
		return false
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = rp.mgr.store.ReleaseWorkspaceIdleStop(releaseCtx, ws.ID, lease.Token())
		cancel()
	}()
	// A CP can be paused after the intent commit. Revalidate ownership before the
	// irreversible Runtime call so an expired old holder cannot resume into Stop.
	if err := lease.Checkpoint(ctx); err != nil {
		log.Printf("idle-stop: lifecycle lost after claim %s: %v", ws.ContainerName, err)
		return false
	}
	// Drain the outbox before stopping. Agent notifications are drained only when
	// the Console comes to look, so without this "stopped with your question
	// unanswered" reaches nobody until the workspace is next woken — stopping to
	// save cost would swallow the very notice that says it stopped. A failure here
	// does not block the stop; the notification survives to the next drain.
	drainCtx, cancelDrain := context.WithTimeout(lease.Context(), 5*time.Second)
	drainAgentOutbox(drainCtx, rp.mgr.store, rt, ws.MembershipID)
	cancelDrain()
	// The drain can take seconds, and work can start inside the workspace meanwhile without
	// passing through the CP (an agent pressing Generate in a studio). Ask the Agent once more
	// right before the irreversible Stop.
	if env, err := rp.mgr.agentSessionsEnv(lease.Context(), rt); err != nil || env.HoldsWorkspace(bgMax) {
		return false
	}
	if err := rp.mgr.stopRecorded(lease.Context(), ws, rt, true); err != nil {
		log.Printf("idle-stop: stop %s: %v", ws.ContainerName, err)
		return false
	}
	if err := lease.Checkpoint(ctx); err != nil {
		log.Printf("idle-stop: lifecycle lost after stop %s: %v", ws.ContainerName, err)
		return false
	}
	if err := rp.mgr.store.SetWorkspaceState(ctx, ws.ID, "stopped"); err != nil {
		log.Printf("idle-stop: mark stopped %s: %v", ws.ContainerName, err)
	}
	log.Printf("idle-stop: stopped cold workspace %s (tenant %s)", ws.ContainerName, ws.TenantID)
	return true
}

// hibernatingRuntime is the optional capability behind tier 3: a runtime that can park a
// stopped workspace's home somewhere cheaper and bring it back on the next Start. Only
// ecs-ec2 implements it (snapshot the EBS home, delete the volume — ADR 0045 decision 4);
// every other runtime keeps the home where it is, so tier 3 is simply absent for them
// rather than half-working.
//
// The trigger lives HERE, in the reaper, and not in the ecs-ec2 sweeper, because the
// answer to "how long before this tenant's homes go to sleep" is in the database and the
// sweeper deliberately has no view of it — it derives its whole world from EC2 tags
// (ADR 0012). BeginHibernate is one STEP: it starts the capture. Advancing and finishing
// it stays with the pool sweeper, which is what makes the operation resumable across a CP
// restart (docs/log/64 §64.18.2.1).
type hibernatingRuntime interface {
	BeginHibernate(ctx context.Context) error
}

// hibernateHome is tier 3. It runs under the same three fences as tier 2, because
// hibernation releases the slot and starts a snapshot — a Start that wins the race while
// this is deciding must not find its home being taken apart underneath it.
func (rp *reaper) hibernateHome(ctx context.Context, rt runtime.Runtime, ws store.Workspace, hibTO time.Duration) {
	h, ok := rt.(hibernatingRuntime)
	if !ok {
		return // this runtime has nowhere cheaper to put a home
	}
	if !rp.homeIdleFor(ws.ID, ws.LastActiveAt, hibTO) {
		return
	}
	lock := rp.mgr.startLockFor(ws.ID)
	lock.Lock()
	defer lock.Unlock()
	lease, err := wslease.Acquire(ctx, rp.mgr.store, ws.MembershipID)
	if err != nil {
		return // someone else owns the lifecycle; the next sweep tries again
	}
	defer lease.Close()
	releaseFence, err := rp.mgr.acquireWorkspaceOperationFence(lease.Context(), ws.ID, rt)
	if err != nil {
		return
	}
	defer releaseFence()
	if err := lease.Checkpoint(ctx); err != nil {
		return
	}
	// Re-decide while holding the fences: everything below was read before we waited on
	// them, and the owner coming back in that window is exactly the case this protects.
	if rt.State(lease.Context()) != "stopped" {
		return
	}
	freshWS, ok2, err := rp.mgr.store.GetWorkspaceByMembership(lease.Context(), ws.MembershipID)
	if err != nil || !ok2 {
		return
	}
	if !rp.homeIdleFor(ws.ID, freshWS.LastActiveAt, hibTO) {
		return
	}
	if err := h.BeginHibernate(lease.Context()); err != nil {
		log.Printf("idle-stop: hibernating the home of %s: %v", ws.ContainerName, err)
	}
}

// backingUpRuntime is tier 4's capability: a runtime whose home lives in one place that
// can be lost on its own. Only ecs-ec2 has that shape — an EBS volume is pinned to a
// single Availability Zone and cannot be evacuated — so only it implements this. On
// docker and native the home is on the host it is already on, and on Fargate it is EFS,
// which is regional to begin with.
type backingUpRuntime interface {
	BackupHome(ctx context.Context, every time.Duration) error
}

// backupHome is tier 4. It is the one tier that takes no locks: a snapshot does not touch
// the volume, so there is nothing for a Start, a Stop or a hibernation to collide with,
// and whether one is due is decided from AWS rather than from anything the reaper
// remembers. Two CP replicas can therefore both fire in the same window; the cost is one
// extra incremental copy, which the retention then drops.
func (rp *reaper) backupHome(ctx context.Context, rt runtime.Runtime, ws store.Workspace, every time.Duration) {
	b, ok := rt.(backingUpRuntime)
	if !ok {
		return // this runtime's home is not pinned to one AZ
	}
	if err := b.BackupHome(ctx, every); err != nil {
		log.Printf("idle-stop: backing up the home of %s: %v", ws.ContainerName, err)
	}
}

// homeIdleFor answers "has nobody opened this workspace for hibTO". Unlike idleBase it
// does NOT consider rp.bootTime: a hibernation window is days or weeks, so a CP that
// restarts more often than that would push the deadline out forever and the setting would
// look enabled while never firing once. Only the persisted last_active_at can carry a
// clock that long — and an unreadable one therefore means "leave it alone", never
// "hibernate it now".
func (rp *reaper) homeIdleFor(wsID, dbLastActive string, hibTO time.Duration) bool {
	last, err := time.Parse(time.RFC3339, dbLastActive)
	if err != nil {
		return false
	}
	if _, lastSeen, seen := rp.mgr.conns.snapshot(wsID); seen && lastSeen.After(last) {
		last = lastSeen
	}
	return time.Since(last) >= hibTO
}

// The predicates tier 1 and tier 2 consult live in internal/agentsession/activity.go
// (agentsession.ActivityOf / agentsession.HoldsWorkspace / agentsession.Tier1Reapable).
