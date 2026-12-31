package watch

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Readiness is a sink's answer to "can this owner be told now?".
type Readiness int

const (
	// Wait: the owner cannot take a notice now (busy, starting, not ready); ask again later.
	Wait Readiness = iota
	// Ready: inject now.
	Ready
	// Gone: the owner no longer exists; its subscriptions end.
	Gone
	// Unreachable: the owner exists but can never take a notice (archived, or a kind that takes
	// no prompt). A session's watches end as for Gone; a built-in with a member Fallback goes to
	// the member instead.
	Unreachable
)

// Sink delivers events to the session that owns a subscription. Its methods are called without
// the engine's lock held: starting a session or injecting a prompt can take seconds, and watch /
// list_watches must not wait for that.
type Sink interface {
	// OwnerExists is false for a session that was deleted or archived.
	OwnerExists(owner string) bool
	// Ready decides whether owner can take a notice now. It may start a stopped owner. It is
	// asked at most once per owner per tick.
	Ready(owner string, now time.Time) Readiness
	// Forget drops whatever the sink keeps about an owner whose subscriptions ended.
	Forget(owner string)
	// Inject tells the owner about evs: one event, or every pending one of a Combine built-in.
	Inject(sub Subscription, evs []Event) error
	// Notify tells the member about evs, for a built-in delivered to the member or falling back
	// to it. It must be safe to repeat: a claim released after a failed save is offered again.
	Notify(sub Subscription, evs []Event) error
}

// Store persists the engine's state across Agent restarts.
type Store interface {
	Load() (State, bool)
	Save(State) error
}

// State is what the engine keeps on disk.
type State struct {
	Subs     []Subscription             `json:"subs"`
	Subjects map[SubjectID]SubjectState `json:"subjects"`
	// Built-in bookkeeping (builtin.go): retired subscriptions by ID, the cursor of each subject a
	// built-in observes, and the watch deliveries that stand in for a built-in's next notice.
	Retired map[string]Subscription       `json:"retired,omitempty"`
	Cursors map[SubjectID]json.RawMessage `json:"builtin_cursors,omitempty"`
	Tombs   map[string]Tomb               `json:"tombs,omitempty"`
	// Wakes are the Control Plane bookings made for time watches and not yet confirmed gone. A
	// booking leaves the list only when the Control Plane has answered that it no longer holds it
	// (wake.go), so a watch that ended while the Control Plane was unreachable is cleaned up later.
	Wakes []string `json:"wakes,omitempty"`
}

// SubjectState is the engine's bookkeeping for one subject, shared by every subscription to it.
type SubjectState struct {
	Cursor   json.RawMessage `json:"cursor,omitempty"`
	NextPoll time.Time       `json:"next_poll"`
	LastPoll time.Time       `json:"last_poll,omitempty"`
	Fails    int             `json:"fails,omitempty"`
	// Gone counts consecutive reads that said the subject no longer exists (ErrGone).
	Gone    int    `json:"gone,omitempty"`
	LastErr string `json:"last_err,omitempty"`
	Settled bool   `json:"settled,omitempty"`
	// View is the latest successful read's snapshot of the subject. A failed read leaves it as
	// it was, so a transient provider error does not blank a row that still has the error shown.
	// An old state file has none until the next read.
	View *SubjectView `json:"view,omitempty"`
	// PokedAt is when a webhook poke last brought this subject's read forward and no read has
	// followed it yet. The read carries it (PokedSince) so a source behind a cache does not answer
	// with an entry from before the delivery.
	PokedAt time.Time `json:"poked_at,omitempty"`
}

// maxPollsPerTick bounds the reads of one tick. After a restart every subject is due at once;
// without a bound, 200 subscriptions would spend a GitHub budget in one sweep and the tick's
// deadline would cut the rest off.
const maxPollsPerTick = 20

// Engine is the watch engine. All methods are safe for concurrent use.
type Engine struct {
	mu sync.Mutex
	// tickMu runs one Tick at a time: the state a tick's authorization check saw (read before it
	// takes mu for the sweep) must be the one it sweeps, and only Tick replaces it
	// (retryLoadLocked). Other calls take mu alone and are not held up by a tick.
	tickMu  sync.Mutex
	sources map[string]Source
	sink    Sink
	store   Store
	state   State
	loaded  bool
	now     func() time.Time
	// pollTimeout bounds one Poll.
	pollTimeout time.Duration
	// Wake bookkeeping (wake.go).
	waker       Waker
	booking     map[string]bool // bookings made by a Subscribe that has not finished
	wakeRetryAt time.Time
	// Dynamic finds a source that is not built in, by kind (the member-added MCP sources of ADR
	// 0133 §8, which come and go with the member's definitions). Built-in kinds win; it is
	// consulted for every other kind and must be safe for concurrent use.
	Dynamic func(kind string) (Source, bool)
	// Barred says an owner may hold no new subscription that could start it (a retired session,
	// ADR 0137 §6). It is asked under the engine's lock when a subscription is added, so one that
	// was being made while the owner was retired is refused instead of surviving the retire. Nil
	// bars nobody; it must be cheap and must not call back into the engine.
	Barred func(owner string) bool
	// loadFailed: the stored state exists and could not be read, so the empty state in use is
	// a fallback and not a fact (Wakers). retryLoadLocked reads again while it is set
	// (loadTriedAt: when the last read was). loadDamaged: the last read found the state damaged
	// rather than failing, so save may replace it; otherwise save refuses while loadFailed is set
	// (saveRefusedLogged: that refusal has been logged since the read failed).
	loadFailed        bool
	loadDamaged       bool
	saveRefusedLogged bool
	loadTriedAt       time.Time
	// inflight counts, per subscription ID, the claimed notices being delivered: a capped
	// built-in has nothing pending then and a deadline watch may cross its deadline, yet the
	// notice is still going into the owner (Wakers, EndOwner).
	inflight map[string]int
	// reading holds, for each subject of a StaleJudge whose read has been sent and not yet taken
	// in, the Seed of each watch Subscribe made on it meanwhile, by subscription ID. readingMu
	// guards it and is never held while waiting for mu, so a read does not wait for mu, which is
	// held across the store's writes. Lock order: mu, then readingMu.
	readingMu sync.Mutex
	reading   map[SubjectID]map[string]json.RawMessage
	// OnRead, when set, is called after every successful read that produced a view, outside the
	// lock and before delivery. age is how long ago the read began (a monotonic difference, so it
	// does not depend on this machine's clock agreeing with anyone else's): the Control Plane
	// stamps the read as now minus age. It must not block or call back into the engine.
	OnRead func(source string, subject SubjectID, v SubjectView, age time.Duration)
}

// New builds an engine over the given sources.
func New(store Store, sink Sink, sources ...Source) *Engine {
	e := &Engine{sources: map[string]Source{}, sink: sink, store: store, now: time.Now, pollTimeout: 30 * time.Second}
	for _, s := range sources {
		e.sources[s.Kind()] = s
	}
	return e
}

// Source returns the adapter of kind.
func (e *Engine) Source(kind string) (Source, bool) {
	if s, ok := e.sources[kind]; ok {
		return s, true
	}
	if e.Dynamic != nil {
		return e.Dynamic(kind)
	}
	return nil, false
}

// loadRetryEvery bounds how often a state that could not be read is read again.
const loadRetryEvery = 30 * time.Second

// stateRead is what one read of the store found.
type stateRead int

const (
	stateFound stateRead = iota
	stateAbsent
	// stateFailed: the read failed. It may pass, and the stored state behind it be good.
	stateFailed
	// stateDamaged: the state was read and is no state (ErrStateDamaged).
	stateDamaged
)

// readState reads the store once. A StateLoader answers found, absent, failed or damaged from that
// one read; otherwise a failed Load is told apart by a second look (Unreadable), which can see a
// file the first one could not and call it absent, and cannot say damaged, so it answers failed.
func (e *Engine) readState() (State, stateRead) {
	if l, ok := e.store.(StateLoader); ok {
		st, found, err := l.LoadState()
		switch {
		case errors.Is(err, ErrStateDamaged):
			return State{}, stateDamaged
		case err != nil:
			return State{}, stateFailed
		case !found:
			return State{}, stateAbsent
		}
		return st, stateFound
	}
	if st, ok := e.store.Load(); ok {
		return st, stateFound
	}
	if u, can := e.store.(StateUnreadable); can && u.Unreadable() {
		return State{}, stateFailed
	}
	return State{}, stateAbsent
}

func (e *Engine) load() {
	if e.loaded {
		return
	}
	e.loaded, e.loadTriedAt = true, e.now()
	st, got := e.readState()
	switch got {
	case stateFound:
		e.state = st
	case stateFailed, stateDamaged:
		log.Printf("watch: the stored state could not be read; reading it again every %s", loadRetryEvery)
		e.loadFailed, e.loadDamaged = true, got == stateDamaged
	}
	e.normalizeLocked()
}

// retryLoadLocked reads the state again while the last read failed, at most every
// loadRetryEvery: kept failed for the process's life, one passing I/O error held every queue
// delivery on the workspace open as "unknown" until the Agent restarted. Only Tick calls it, at
// its start: Tick is the only deliverer, so no notice is being injected (a claimed Done
// subscription would be dropped by the normalisation), and the subscriptions it adopts reach
// the tick's authorization check before anything is polled or delivered.
func (e *Engine) retryLoadLocked() {
	e.load()
	if !e.loadFailed || e.now().Sub(e.loadTriedAt) < loadRetryEvery {
		return
	}
	e.loadTriedAt = e.now()
	st, got := e.readState()
	switch got {
	case stateFailed, stateDamaged:
		e.loadDamaged = got == stateDamaged
		return // still the fallback already in use
	case stateAbsent:
		// Gone since: nothing is stored, so the state in use is all there is.
		log.Printf("watch: the stored state is gone; keeping the state in use")
		e.loadFailed, e.saveRefusedLogged = false, false
		return
	}
	log.Printf("watch: the stored state can be read again")
	e.state, e.loadFailed, e.saveRefusedLogged = st, false, false
	e.normalizeLocked()
}

// normalizeLocked prepares a state just read for use.
func (e *Engine) normalizeLocked() {
	if e.state.Subjects == nil {
		e.state.Subjects = map[SubjectID]SubjectState{}
	}
	if e.state.Cursors == nil {
		e.state.Cursors = map[SubjectID]json.RawMessage{}
	}
	// A Done subscription was claimed for an injection the Agent did not live to confirm.
	var keep []Subscription
	for _, s := range e.state.Subs {
		if !s.Done {
			keep = append(keep, s)
		}
	}
	e.state.Subs = keep
	e.migrateAliasedLocked()
	e.dropUnwatchedLocked()
	// A restart re-reads every live subject (ADR 0133 §5, the start-up poll); maxPollsPerTick
	// spreads the reads over the first ticks.
	for id, ss := range e.state.Subjects {
		ss.NextPoll = time.Time{}
		e.state.Subjects[id] = ss
	}
}

// ErrStateUnreadable is Subscribe's and Unsubscribe's answer while the stored state could not be
// read and saves are refused: nothing was booked, recorded or ended, and the same call can
// succeed once a read passes.
var ErrStateUnreadable = errors.New("the watch state cannot be read right now, so nothing was changed; try again in a minute")

// savesRefusedLocked reports whether save refuses now: the last read failed, and not because the
// state is damaged.
func (e *Engine) savesRefusedLocked() bool { return e.loadFailed && !e.loadDamaged }

// save writes the state, and reports whether it is on disk. While the stored state could not be
// read it refuses, unless that read found the state damaged: the state in use is then the
// fallback plus what changed since, and writing it would replace every watch and timer the
// stored state holds when the read failed only for a passing I/O error. A refusal is a failed
// save to every caller, as a full disk is: what changed stays in memory, and the next read that
// succeeds replaces it with the stored state.
func (e *Engine) save() bool {
	if e.savesRefusedLocked() {
		if !e.saveRefusedLogged {
			log.Printf("watch: not saving over a stored state that could not be read")
			e.saveRefusedLogged = true
		}
		return false
	}
	if err := e.store.Save(e.state); err != nil {
		log.Printf("watch: could not save state: %v", err)
		return false
	}
	return true
}

// Request is one watch call.
type Request struct {
	Owner       string
	Requester   string // set when the owner is not the session that asked
	Source      string
	Ref         string
	DefaultRepo string
	Types       []string
	Until       string
	Lifetime    time.Duration // 0 = DefaultLifetime
	// Wake asks for a Control Plane booking that starts a stopped workspace when a time watch is
	// due (ADR 0133 §7). Only the time source takes it.
	Wake bool
}

// maker is the session that made the request.
func (r Request) maker() string {
	if r.Requester != "" {
		return r.Requester
	}
	return r.Owner
}

// maxRefLen bounds the reference a session may pass; it is kept on disk and shown back.
const maxRefLen = 300

// Subscribe resolves the reference, checks the limits and records the subscription. The
// subject is read on the next tick, so a condition that already holds is delivered then.
func (e *Engine) Subscribe(ctx context.Context, r Request) (Subscription, error) {
	src, ok := e.Source(r.Source)
	if !ok {
		return Subscription{}, &ErrRefused{fmt.Sprintf("unknown source %q", r.Source)}
	}
	if len(r.Ref) > maxRefLen {
		return Subscription{}, &ErrRefused{fmt.Sprintf("ref is longer than %d bytes", maxRefLen)}
	}
	if len(r.Types) == 0 && len(src.Types()) == 1 {
		r.Types = src.Types() // a source with one type (time) needs none asked for
	}
	r.Types = canonPatterns(r.Types, aliasesOf(src))
	if tc, ok := src.(TypeChecker); ok {
		if err := tc.CheckTypes(r.Types); err != nil {
			return Subscription{}, err
		}
	} else if err := checkTypes(r.Types, src.Types()); err != nil {
		return Subscription{}, err
	}
	until := r.Until
	if until == "" {
		until = UntilFirst
	}
	if until != UntilFirst && until != UntilDeadline {
		return Subscription{}, &ErrRefused{"until must be first or deadline"}
	}
	life := r.Lifetime
	if life == 0 {
		life = DefaultLifetime
	}
	if life < 0 || life > MaxLifetime {
		return Subscription{}, &ErrRefused{fmt.Sprintf("a watch lives at most %d days", int(MaxLifetime/(24*time.Hour)))}
	}
	// The limits are checked before Resolve spends a request, and again after it. A call that
	// repeats a watch the owner holds by the same reference skips the early check: it adds no
	// record, and the later check still judges it if Resolve finds it is not a repeat.
	e.mu.Lock()
	e.load()
	var err error
	if e.savesRefusedLocked() {
		// Before Resolve and a wake booking: neither could be recorded.
		err = ErrStateUnreadable
	} else if !e.mayRepeatLocked(r, until) {
		if err = e.limitsLocked(r.Owner); err == nil {
			if err = e.requesterLimitLocked(r.maker()); err == nil {
				err = e.sourceLimitLocked(src)
			}
		}
	}
	e.mu.Unlock()
	if err != nil {
		return Subscription{}, err
	}
	res, err := src.Resolve(WithTypes(WithOwner(WithSubscriber(ctx, r.maker()), r.Owner), r.Types), r.Ref, r.DefaultRepo)
	if err != nil {
		return Subscription{}, err
	}
	if !TokenOK(string(res.Subject)) {
		return Subscription{}, &ErrRefused{"the source returned a subject that cannot be written into a notice"}
	}
	now := e.now()
	sub := Subscription{
		ID: newID(), Owner: r.Owner, Requester: r.Requester, Source: r.Source, Subject: res.Subject, Ref: r.Ref, URL: res.URL, Name: CleanText(res.Name, 200),
		Types: append([]string(nil), r.Types...), Until: until, Created: now.UTC(), Expires: now.Add(life).UTC(),
	}
	if len(res.Told) > 0 {
		sub.Told = make(map[string]string, len(res.Told))
		for k, v := range res.Told {
			sub.Told[k] = v
		}
	}
	timed := !res.At.IsZero()
	if r.Wake && !timed {
		return Subscription{}, &ErrRefused{"wake applies to time watches only"}
	}
	if timed {
		if err := e.timeTerms(&sub, res.At, r); err != nil {
			return Subscription{}, err
		}
	}
	if r.Wake {
		// Booked before the lock is taken (the call is a network round trip), and recorded as
		// outstanding at once: a failure past this point leaves it for reconcileWakes to cancel.
		id, err := e.bookWake(ctx, res.At)
		if err != nil {
			return Subscription{}, err
		}
		sub.Wake, sub.WakeID = true, id
		defer e.endBooking(id)
	}
	e.mu.Lock()
	e.load()
	// Checked under the lock that appends, so two concurrent identical calls end in one record.
	// Before the limits: repeating a watch the session already holds is not a new watch.
	if i := e.findSameLocked(sub, now); i >= 0 {
		existing, err := e.extendExistingLocked(i, sub.Expires)
		e.mu.Unlock()
		if sub.WakeID != "" {
			// This call's booking is not needed: the existing watch has its own. It is outstanding
			// in state.Wakes and no subscription holds it, so reconcile cancels it.
			e.endBooking(sub.WakeID)
			e.reconcileWakes(ctx)
		}
		return existing, err
	}
	defer e.mu.Unlock()
	if e.Barred != nil && e.Barred(r.Owner) {
		return Subscription{}, &ErrRefused{fmt.Sprintf("session %s was retired and holds no new watches; resume it to use watch again", r.Owner)}
	}
	// An expired twin of this watch, not yet swept by a tick, is dropped: it neither counts
	// against the limits nor lends its Told versions to the new watch.
	e.state.Subs = slices.DeleteFunc(e.state.Subs, func(s Subscription) bool {
		return s.Builtin == "" && !now.Before(s.Expires) && sameWatch(s, sub)
	})
	if err := e.limitsLocked(r.Owner); err != nil {
		return Subscription{}, err
	}
	if err := e.sourceLimitLocked(src); err != nil {
		return Subscription{}, err
	}
	if err := e.requesterLimitLocked(r.maker()); err != nil {
		return Subscription{}, err
	}
	// Read the subject on the next tick, so even a subject another watch already reads
	// answers this one without waiting for its schedule.
	ss := e.state.Subjects[sub.Subject]
	ss.NextPoll = time.Time{}
	if len(res.Seed) > 0 {
		if bs, ok := src.(BaselineSeeder); ok {
			ss.Cursor, sub.Own = bs.SplitSeed(ss.Cursor, res.Seed)
		} else if cs, ok := src.(CursorSeeder); ok {
			ss.Cursor = cs.SeedCursor(ss.Cursor, res.Seed)
		}
	}
	e.state.Subs = append(e.state.Subs, sub)
	e.state.Subjects[sub.Subject] = ss
	if !e.save() {
		e.state.Subs = e.state.Subs[:len(e.state.Subs)-1]
		e.dropUnwatchedLocked()
		if e.savesRefusedLocked() {
			return Subscription{}, ErrStateUnreadable
		}
		return Subscription{}, errors.New("the watch could not be saved")
	}
	e.readingMu.Lock()
	if late := e.reading[sub.Subject]; late != nil {
		late[sub.ID] = res.Seed
	}
	e.readingMu.Unlock()
	return answerOf(sub), nil
}

// startReading records that a read of the subjects is about to be sent, for a source that judges
// late watches (StaleJudge) or keeps a watch's own history until a read made for it
// (BaselineSeeder).
func (e *Engine) startReading(src Source, ids ...SubjectID) {
	_, judge := src.(StaleJudge)
	_, base := src.(BaselineSeeder)
	if !judge && !base {
		return
	}
	e.readingMu.Lock()
	defer e.readingMu.Unlock()
	if e.reading == nil {
		e.reading = map[SubjectID]map[string]json.RawMessage{}
	}
	for _, id := range ids {
		e.reading[id] = map[string]json.RawMessage{}
	}
}

// sameWatch reports whether a and b are one watch asked for twice: the same owner on the same
// subject through the same source, for the same canonical set of types, ending the same way,
// with the same wake and (for a timer) due time, made by the same session. The maker is part of
// it: a source's SubscriptionAuthorizer judges the maker for as long as the watch lives, so a
// parent's own watch must not take over a child's notify parent watch and be ended with it.
// Delivery (collapseTwinsLocked) still tells the owner once.
func sameWatch(a, b Subscription) bool {
	if a.Owner != b.Owner || a.Requester != b.Requester || a.Source != b.Source || a.Subject != b.Subject || a.Until != b.Until ||
		a.Wake != b.Wake || !a.Due.Equal(b.Due) {
		return false
	}
	at, bt := slices.Clone(a.Types), slices.Clone(b.Types)
	slices.Sort(at)
	slices.Sort(bt)
	return slices.Equal(slices.Compact(at), slices.Compact(bt))
}

// findSameLocked is the index of the live session watch that sub repeats, or -1.
func (e *Engine) findSameLocked(sub Subscription, now time.Time) int {
	for i, s := range e.state.Subs {
		if !s.Done && s.Builtin == "" && !endedPending(s) && now.Before(s.Expires) && sameWatch(s, sub) {
			return i
		}
	}
	return -1
}

// mayRepeatLocked is the cheap guess, before Resolve, that r repeats a watch its owner holds: the
// same source, types, until, wake and maker. The reference is not compared, because another
// spelling of it (#1, a URL) names the same subject; whether it is a repeat is decided after
// Resolve. Only the early limit check relies on it, and the check after Resolve still refuses a
// watch that is not one.
func (e *Engine) mayRepeatLocked(r Request, until string) bool {
	probe := Subscription{Owner: r.Owner, Requester: r.Requester, Source: r.Source, Types: r.Types, Until: until, Wake: r.Wake}
	for _, s := range e.state.Subs {
		if s.Builtin == "" && !s.Done && !endedPending(s) {
			probe.Subject, probe.Due = s.Subject, s.Due
			if sameWatch(s, probe) {
				return true
			}
		}
	}
	return false
}

// extendExistingLocked answers a repeated watch call with the watch already held, its expiry
// raised to the later of the two. The returned copy carries Existing; the stored record does not.
func (e *Engine) extendExistingLocked(i int, expires time.Time) (Subscription, error) {
	s := &e.state.Subs[i]
	if expires.After(s.Expires) {
		prev := s.Expires
		s.Expires = expires
		if !e.save() {
			s.Expires = prev
			return Subscription{}, errors.New("the watch could not be saved")
		}
	}
	out := answerOf(cloneSub(*s))
	out.Existing = true
	return out, nil
}

// answerOf is s as a watch answer carries it: without the baseline bookkeeping (Own), which
// lists tag names the session never asked about, nor the run whose result the agent saw
// (RunSeen), which is bookkeeping for built-ins.
func answerOf(s Subscription) Subscription {
	s.Own = nil
	s.RunSeen = ""
	s.Heard, s.HeardAt = nil, time.Time{}
	return s
}

// SourceLimiter is a source that bounds its own live subscriptions per workspace, because its
// provider's request budget is too small for the engine's general limits.
type SourceLimiter interface {
	MaxSubscriptions() int
}

func (e *Engine) sourceLimitLocked(src Source) error {
	l, ok := src.(SourceLimiter)
	if !ok {
		return nil
	}
	n := 0
	for _, s := range e.state.Subs {
		if !s.Done && s.Builtin == "" && s.Source == src.Kind() {
			n++
		}
	}
	if n >= l.MaxSubscriptions() {
		return &ErrRefused{fmt.Sprintf("this workspace already has %d %s watches, the limit for that provider's request budget", n, src.Kind())}
	}
	return nil
}

// requesterLimitLocked counts every watch a session made, its own and those it made for its
// parent, against that session's limit, so a child adds at most MaxPerOwner watches in all.
func (e *Engine) requesterLimitLocked(requester string) error {
	n := 0
	for _, s := range e.state.Subs {
		if !s.Done && s.Builtin == "" && (s.Owner == requester || s.Requester == requester) {
			n++
		}
	}
	if n >= MaxPerOwner {
		return &ErrRefused{fmt.Sprintf("this session already has %d watches of its own or for its parent, the limit", MaxPerOwner)}
	}
	return nil
}

func (e *Engine) limitsLocked(owner string) error {
	total, n := 0, 0
	for _, s := range e.state.Subs {
		if s.Done || s.Builtin != "" {
			continue
		}
		total++
		if s.Owner == owner {
			n++
		}
	}
	if total >= MaxTotal {
		return &ErrRefused{fmt.Sprintf("this workspace already has %d watches, the limit", MaxTotal)}
	}
	if n >= MaxPerOwner {
		return &ErrRefused{fmt.Sprintf("this session already has %d watches, the limit; end one with unwatch", MaxPerOwner)}
	}
	return nil
}

// Unsubscribe ends one of owner's subscriptions, pending events included. It reports whether
// there was one. While the stored state could not be read and saves are refused it answers
// ErrStateUnreadable instead of false: the empty fallback holds none of the stored watches, and
// they come back, timers included, once a read passes. When it was the owner's last, the sink
// forgets the owner, as on expiry, so a later watch is not held back by an earlier start.
func (e *Engine) Unsubscribe(owner, id string) (bool, error) {
	e.mu.Lock()
	found, last := false, true
	e.load()
	if e.savesRefusedLocked() {
		e.mu.Unlock()
		return false, ErrStateUnreadable
	}
	for i, s := range e.state.Subs {
		if s.ID == id && s.Owner == owner && !s.Done && s.Builtin == "" {
			e.state.Subs = append(e.state.Subs[:i], e.state.Subs[i+1:]...)
			e.dropUnwatchedLocked()
			e.save()
			found = true
			break
		}
	}
	for _, s := range e.state.Subs {
		if s.Owner == owner && s.Builtin == "" {
			last = false
		}
	}
	e.mu.Unlock()
	if found && last {
		e.sink.Forget(owner)
	}
	return found, nil
}

// Listed is one subscription with its subject's health, for list_watches.
type Listed struct {
	Subscription
	LastPoll time.Time `json:"last_poll,omitempty"`
	NextPoll time.Time `json:"next_poll,omitempty"`
	LastErr  string    `json:"last_error,omitempty"`
	// View is the subject as the latest successful read saw it; nil before one, for a source that
	// shows nothing, and for an ended watch.
	View *SubjectView `json:"view,omitempty"`
}

// WaitsSince is when the owner should have been told first.
func (ev Event) WaitsSince() time.Time {
	if ev.Since.IsZero() {
		return ev.At
	}
	return ev.Since
}

// WaitsSince is when the oldest event that owner has not been told was seen, ok false for none.
func (e *Engine) WaitsSince(owner string) (since time.Time, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.load()
	for _, s := range e.state.Subs {
		if s.Owner != owner || s.Done || s.Notify == NotifyMember || spent(s) {
			continue
		}
		for _, ev := range s.Pending {
			if at := ev.WaitsSince(); !ok || at.Before(since) {
				since, ok = at, true
			}
		}
	}
	return since, ok
}

// List returns owner's subscriptions, oldest first.
// isListed is what List shows an owner as its watches: not a built-in, not a claimed notice. The
// session row's listed count (WakersListed) uses the same rule so the two never disagree.
func isListed(s Subscription) bool { return !s.Done && s.Builtin == "" }

func (e *Engine) List(owner string) []Listed {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.load()
	out := []Listed{}
	for _, s := range e.state.Subs {
		if s.Owner != owner || !isListed(s) {
			continue
		}
		ss := e.state.Subjects[s.Subject]
		l := Listed{Subscription: s, LastPoll: ss.LastPoll, NextPoll: ss.NextPoll, LastErr: ss.LastErr, View: ss.View}
		if endedPending(s) {
			// An ended watch reports nothing of the subject, which another watcher may still read.
			l.LastPoll, l.NextPoll, l.LastErr, l.View = time.Time{}, time.Time{}, "", nil
		}
		if src, ok := e.Source(s.Source); ok && l.LastErr == "" && !endedPending(s) {
			if w, ok := src.(Warner); ok {
				l.LastErr = w.Warn(ss.Cursor, s)
			}
		}
		l.Subscription = answerOf(s)
		l.Told, l.Pending = nil, nil
		out = append(out, l)
	}
	return out
}

// Tick runs one sweep: end expired and orphaned subscriptions, read the subjects that are due,
// and deliver what is pending. ctx bounds the reads.
func (e *Engine) Tick(ctx context.Context) {
	e.tickMu.Lock()
	defer e.tickMu.Unlock()
	revoked := e.refusedSubscriptions()
	e.mu.Lock()
	e.load()
	now := e.now()
	ended := e.expireLocked(now)
	dirty := len(ended) > 0
	if e.endRevokedLocked(revoked, now) {
		dirty = true
	}
	if e.pruneBuiltinLocked(now) {
		dirty = true
	}
	due := e.dueLocked(now)
	e.mu.Unlock()
	for _, o := range ended {
		e.sink.Forget(o)
	}

	// Reads happen without the lock: a slow provider must not block watch / list_watches.
	type polled struct {
		id     SubjectID
		events []Event
		cursor json.RawMessage
		hint   Hint
		err    error
		// poked is the poke time the read was given (zero for none).
		poked time.Time
		// source is the kind that read it and started when the read began.
		source  string
		started time.Time
	}
	var results []polled
	batches := map[string][]dueSubject{}
	var batchOrder []string
	for _, d := range due {
		if ctx.Err() != nil {
			break // the rest stay due for the next tick
		}
		src, ok := e.Source(d.source)
		if !ok {
			continue
		}
		if _, ok := src.(BatchPoller); ok {
			if _, seen := batches[d.source]; !seen {
				batchOrder = append(batchOrder, d.source)
			}
			batches[d.source] = append(batches[d.source], d)
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, e.pollTimeout)
		if !d.freshSince.IsZero() {
			pctx = WithPokedSince(pctx, d.freshSince)
		}
		e.startReading(src, d.id)
		started := e.now()
		evs, cur, hint, err := src.Poll(pctx, d.id, d.cursor, d.want)
		cancel()
		if err != nil && ctx.Err() != nil {
			break // cut off by the tick's deadline, not the provider's fault: no backoff
		}
		results = append(results, polled{d.id, evs, cur, hint, err, d.pokedAt, d.source, started})
	}
	// A batch source reads up to MaxBatch subjects in one call, least recently read first (the
	// order of due).
	for _, kind := range batchOrder {
		src, ok := e.Source(kind)
		if !ok {
			continue
		}
		bp := src.(BatchPoller)
		items := batches[kind]
		for len(items) > 0 && ctx.Err() == nil {
			n := min(len(items), max(bp.MaxBatch(), 1))
			chunk := items[:n]
			items = items[n:]
			req := make([]PollItem, len(chunk))
			for i, d := range chunk {
				req[i] = PollItem{Subject: d.id, Cursor: d.cursor, Want: d.want}
			}
			pctx, cancel := context.WithTimeout(ctx, e.pollTimeout)
			ids := make([]SubjectID, len(chunk))
			for i, d := range chunk {
				ids[i] = d.id
			}
			e.startReading(src, ids...)
			started := e.now()
			got := bp.PollBatch(pctx, req)
			cancel()
			if ctx.Err() != nil {
				break
			}
			byID := map[SubjectID]PollResult{}
			for _, r := range got {
				byID[r.Subject] = r // a result for a subject that was not asked is never looked up
			}
			for _, d := range chunk {
				r, ok := byID[d.id]
				if !ok {
					r = PollResult{Subject: d.id, Err: errors.New("the source did not answer for this subject")}
				}
				results = append(results, polled{d.id, r.Events, r.Cursor, r.Hint, r.Err, d.pokedAt, kind, started})
			}
		}
	}

	type observed struct {
		source  string
		id      SubjectID
		view    SubjectView
		started time.Time
	}
	var seen []observed
	e.mu.Lock()
	e.readingMu.Lock()
	reading := e.reading
	e.reading = nil
	e.readingMu.Unlock()
	now = e.now()
	for _, p := range results {
		ss, ok := e.state.Subjects[p.id]
		if !ok {
			continue // unwatched while it was being read
		}
		dirty = true
		ss.LastPoll = now.UTC()
		// The poke time is consumed only by a read that served it: a failed read, or one the
		// source says could not refresh what the poke was about, keeps it for the retry, and a
		// poke that landed during the read (a different time) is never consumed by it.
		newerPoke := !ss.PokedAt.IsZero() && !ss.PokedAt.Equal(p.poked)
		if p.err == nil && !p.hint.PokeUnserved && !newerPoke {
			ss.PokedAt = time.Time{}
		}
		if p.err != nil {
			ss.Fails++
			ss.LastErr = p.err.Error()
			var gone *ErrGone
			if errors.As(p.err, &gone) {
				if ss.Gone++; ss.Gone >= goneConfirm {
					e.endGoneLocked(p.id, gone.Reason, now)
				}
			} else {
				ss.Gone = 0
			}
			var rl *ErrRateLimited
			if errors.As(p.err, &rl) && rl.Until.After(now) {
				ss.NextPoll = rl.Until
				// Being told when to come back is no failed read: counted, a long wait would make
				// the first failure after it back off for the longest time. One stays, so that a
				// poke does not cut the wait short.
				ss.Fails = max(ss.Fails-1, 1)
			} else {
				ss.NextPoll = now.Add(backoff(ss.Fails))
			}
			e.state.Subjects[p.id] = ss
			continue
		}
		ss.Fails, ss.Gone, ss.LastErr = 0, 0, p.hint.Partial
		ss.Cursor = p.cursor
		ss.Settled = p.hint.Settled
		ss.View = nil
		if v := p.hint.View; v != nil {
			c := *v
			if c.ReadAt.IsZero() {
				c.ReadAt = now.UTC()
			}
			ss.View = &c
			seen = append(seen, observed{p.source, p.id, c, p.started})
		}
		after := p.hint.After
		if after <= 0 {
			after = time.Minute
		}
		if newerPoke {
			after = min(after, pokeMinGap)
		}
		ss.NextPoll = now.Add(after)
		e.state.Subjects[p.id] = ss
		late := reading[p.id]
		var stale func(Subscription, Event) bool
		var rebase func(Event, json.RawMessage) (Event, bool)
		var settle func(json.RawMessage) json.RawMessage
		var narrow func(Event, Subscription) (Event, bool)
		if src, ok := e.Source(p.source); ok {
			if j, ok := src.(StaleJudge); ok && len(late) > 0 {
				stale = func(s Subscription, ev Event) bool {
					seed, made := late[s.ID]
					return made && len(seed) > 0 && j.Stale(ev, p.cursor, seed)
				}
			}
			if n, ok := src.(Narrower); ok {
				narrow = func(ev Event, s Subscription) (Event, bool) { return n.Narrow(ev, p.cursor, s, s.Told[ev.Type]) }
			}
			if bs, ok := src.(BaselineSeeder); ok {
				rebase = func(ev Event, own json.RawMessage) (Event, bool) { return bs.Rebase(ev, p.cursor, own) }
				settle = func(own json.RawMessage) json.RawMessage { return bs.Settle(own, p.cursor) }
			}
		}
		e.matchLocked(p.id, p.events, stale, narrow, rebase, settle, late)
	}
	if dirty {
		e.save()
	}
	cands := e.candidatesLocked(now)
	onRead := e.OnRead
	e.mu.Unlock()

	if onRead != nil {
		for _, o := range seen {
			onRead(o.source, o.id, o.view, max(e.now().Sub(o.started), 0))
		}
	}
	e.deliver(cands, now)
	e.reconcileWakes(ctx)
}

// endedPending reports a subscription whose ended notice is waiting for delivery: it is no longer
// read for, matched against, listed with the subject's health or rewritten by a later failure.
func endedPending(s Subscription) bool {
	return len(s.Pending) > 0 && s.Pending[0].Type == EventEnded
}

// refusedSubscriptions asks each authorizing source about its live subscriptions, without the
// lock (the answer can read the disk) and before anything is matched or delivered this tick.
func (e *Engine) refusedSubscriptions() map[string]bool {
	e.mu.Lock()
	e.retryLoadLocked()
	var subs []Subscription
	for _, s := range e.state.Subs {
		if s.Done || s.Builtin != "" || endedPending(s) {
			continue
		}
		if src, ok := e.Source(s.Source); ok {
			if _, ok := src.(SubscriptionAuthorizer); ok {
				subs = append(subs, s)
			}
		}
	}
	e.mu.Unlock()
	var out map[string]bool
	for _, s := range subs {
		src, _ := e.Source(s.Source)
		if !src.(SubscriptionAuthorizer).Authorize(s) {
			if out == nil {
				out = map[string]bool{}
			}
			out[s.ID] = true
		}
	}
	return out
}

// endRevokedLocked replaces what the refused subscriptions had pending with one ended notice.
func (e *Engine) endRevokedLocked(refused map[string]bool, now time.Time) bool {
	changed := false
	for i := range e.state.Subs {
		s := &e.state.Subs[i]
		if !refused[s.ID] || s.Done {
			continue
		}
		s.Until = UntilFirst
		s.Pending = []Event{{
			Source: s.Source, Subject: s.Subject, Type: EventEnded, Version: "revoked",
			Summary: "This watch has ended: that session is no longer one you can see", At: now.UTC(),
		}}
		changed = true
	}
	return changed
}

// candidate is what one subscription offers this tick: its first pending event, or every
// pending one of a Combine built-in.
type candidate struct {
	subID  string
	owner  string
	key    string // the offered events' type|version, joined
	member bool   // delivered to the member: no readiness to ask
}

// offer is what s delivers next.
func (s Subscription) offer() []Event {
	if s.Combine {
		return s.Pending
	}
	return s.Pending[:1]
}

func eventsKey(evs []Event) string {
	var b strings.Builder
	for i, ev := range evs {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(ev.Type + "|" + ev.Version)
	}
	return b.String()
}

// candidatesLocked picks, per owner, the offer of its oldest subscription to that session that
// has one: one notice per owner per tick, the next waits for the turn the first one starts.
// What goes to the member waits for no turn, so every such subscription offers.
func (e *Engine) candidatesLocked(now time.Time) []candidate {
	seen := map[string]bool{}
	var out []candidate
	for _, s := range e.state.Subs {
		if s.Done || len(s.Pending) == 0 || spent(s) {
			continue // a spent built-in tells nothing more, and takes no turn
		}
		if s.Notify == NotifyMember {
			out = append(out, candidate{s.ID, s.Owner, eventsKey(s.offer()), true})
			continue
		}
		if s.Builtin != "" && !e.offersOwnerLocked(s, now) &&
			(s.Fallback != NotifyMember || !e.unreachableLocked(s.Owner)) {
			// What it holds is the owner's watches' to tell. An owner that can take no notice at
			// all goes to the member instead: its watches will tell nothing.
			continue
		}
		if seen[s.Owner] {
			continue
		}
		seen[s.Owner] = true
		s = e.commentTurnLocked(s)
		out = append(out, candidate{s.ID, s.Owner, eventsKey(s.offer()), false})
	}
	return out
}

// commentTurnLocked is the watch to deliver from when it is s's turn to tell comments on an issue:
// of the owner's watches on that issue, the one that has waited longest with what another's notice
// did not show (hear). Behind an older watch that has news every time it would wait for good, and
// its Heard would grow. It takes the turn of a comment notice only, and only to tell comments: a
// watch that has something else to tell first, such as the close, waits for its own place.
func (e *Engine) commentTurnLocked(s Subscription) Subscription {
	if s.Builtin != "" || !isIssueComment(s.offer()[0].Type) {
		return s
	}
	next := s
	for _, t := range e.state.Subs {
		if e.twinLocked(s, t) && len(t.Pending) > 0 && isIssueComment(t.offer()[0].Type) && len(t.Heard) > 0 &&
			(len(next.Heard) == 0 || t.HeardAt.Before(next.HeardAt)) {
			next = t
		}
	}
	return next
}

// twinLocked reports whether t is another session watch of s's owner on the same subject.
func (e *Engine) twinLocked(s, t Subscription) bool {
	return t.ID != s.ID && !t.Done && t.Builtin == "" && t.Notify != NotifyMember && t.Owner == s.Owner && t.Subject == s.Subject
}

// claimed is an offer recorded as told on disk and about to be delivered.
type claimed struct {
	sub    Subscription // as it was before the claim
	evs    []Event
	wasEnd bool
	member bool
	// extra are the claiming watch's own pending events that the notice also covered; they are
	// consumed and restored with evs but not delivered.
	extra []Event
	// twins are the owner's other watches on the same subject that held the same events and
	// were advanced by this one notice, without a notice of their own.
	twins []claimed
	// heard are the comments that a twin still had to tell and that this notice shows (hear).
	heard []string
}

// deliver asks each candidate's owner whether it can take a notice (without the lock), claims
// the ready ones on disk, delivers them, and releases a claim whose delivery failed. A crash
// between the claim and the delivery loses that one notice rather than repeating it: a notice
// an agent acts on twice costs a turn and can repeat its action, while a lost one only waits for
// the condition's next version (a new head, a new episode).
func (e *Engine) deliver(cands []candidate, now time.Time) {
	if len(cands) == 0 {
		return
	}
	ready := map[string]Readiness{}
	for _, c := range cands {
		if _, asked := ready[c.owner]; !c.member && !asked {
			ready[c.owner] = e.sink.Ready(c.owner, now)
		}
	}

	e.mu.Lock()
	var claims []claimed
	var gone []string
	changed := false
	for _, c := range cands {
		i := e.subIndexLocked(c.subID)
		if i < 0 {
			continue // unwatched since the candidates were picked
		}
		s := &e.state.Subs[i]
		if s.Owner != c.owner || (s.Notify == NotifyMember) != c.member {
			continue // its feature moved it since the candidates were picked; offered again next tick
		}
		member := c.member
		if !member {
			switch r := ready[c.owner]; {
			case r == Ready:
			case (r == Gone || r == Unreachable) && s.Builtin == "":
				if e.dropOwnerLocked(c.owner) {
					changed = true
				}
				gone = append(gone, c.owner)
				continue
			case r == Unreachable && s.Fallback == NotifyMember:
				member = true
			default:
				// Waiting, or a built-in with nowhere else to go: its feature retires it once the
				// owner stops holding the subject.
				continue
			}
		}
		if len(s.Pending) == 0 || eventsKey(s.offer()) != c.key {
			continue // replaced by a newer state; the next tick offers that one
		}
		if spent(*s) {
			// A spent built-in tells nothing more, whichever route it takes: its spec may also
			// have changed its route or Max since the candidates were picked.
			continue
		}
		evs := append([]Event(nil), s.offer()...)
		if s.Builtin != "" && !member {
			// What the session's own watch told is recorded as told, so it does not come again
			// once that watch ends; what that watch may still tell stays pending for it.
			var left []Event
			for _, ev := range evs {
				c, runs := e.coverLocked(s.Owner, ev, now)
				switch c {
				case coverTold, coverType:
					s.setTold(ev)
					s.dropPending(ev.Type)
					changed = true
				case coverSaved:
					s.setSavedCover(ev, runs)
					s.dropPending(ev.Type)
					changed = true
				case coverWait:
				default:
					left = append(left, ev)
				}
			}
			if evs = left; len(evs) == 0 {
				continue
			}
		}
		before := cloneSub(*s)
		for _, ev := range evs {
			s.setTold(ev)
			s.dropPending(ev.Type)
		}
		var extra []Event
		if s.Builtin == "" && !member {
			// What this watch still holds that tells the same thing (a failed run's completed and
			// failed events) is told by this notice too.
			for _, p := range slices.Clone(s.Pending) {
				if slices.ContainsFunc(evs, func(ev Event) bool { return sameResult(p, ev) }) {
					s.setTold(p)
					s.dropPending(p.Type)
					extra = append(extra, p)
				}
			}
		}
		end := false
		if s.Builtin != "" {
			s.Sent++
			if !member {
				s.SentAt = now.UTC()
			}
		} else if s.Until == UntilFirst {
			s.Done, end = true, true
		}
		cl := claimed{sub: before, evs: evs, extra: extra, wasEnd: end, member: member}
		if s.Builtin == "" && !member {
			cl.twins = e.collapseTwinsLocked(i, evs)
		}
		claims = append(claims, cl)
		changed = true
	}
	if changed && !e.save() {
		// Not on disk: delivering now could repeat after a restart. Undo and try next tick.
		for _, c := range claims {
			e.releaseLocked(c)
		}
		claims = nil
	}
	for _, c := range claims {
		e.markInflightLocked(c, 1)
	}
	e.mu.Unlock()
	for _, o := range gone {
		e.sink.Forget(o)
	}

	for _, c := range claims {
		var err error
		if c.member {
			err = e.sink.Notify(c.sub, c.evs)
		} else {
			err = e.sink.Inject(c.sub, c.evs)
		}
		e.mu.Lock()
		e.markInflightLocked(c, -1)
		if err != nil {
			e.releaseLocked(c)
		} else {
			if c.sub.Builtin == "" {
				for _, d := range append([]claimed{c}, c.twins...) {
					e.noteFailureToldLocked(d.sub.ID, append(slices.Clone(d.evs), d.extra...))
				}
				e.noteUserDeliveryLocked(c.sub.Owner, c.evs, now)
			} else {
				e.confirmLocked(c.sub.ID, c.evs)
				if i := e.subIndexLocked(c.sub.ID); i >= 0 && spent(e.state.Subs[i]) {
					// Its last delivery: a part that waited for a watch is no longer owed.
					e.state.Subs[i].Pending = nil
				}
			}
			for _, d := range append([]claimed{c}, c.twins...) {
				if d.wasEnd {
					if i := e.subIndexLocked(d.sub.ID); i >= 0 {
						e.state.Subs = append(e.state.Subs[:i], e.state.Subs[i+1:]...)
						e.dropUnwatchedLocked()
					}
				}
			}
		}
		e.save()
		e.mu.Unlock()
		if err != nil {
			log.Printf("watch: could not deliver %s to %s: %v", eventsKey(c.evs), c.sub.Owner, err)
		}
	}
}

// sameResult reports whether a and b tell a session the same thing. Equal type and version is
// the same event. A failed CI result is also reported as X.completed and X.failed with one
// version for the families that are known to do so (pr.checks, ci.run): an X.failed exists only
// when the run failed, and the version names that run. Any other pair of types is never merged,
// however equal the versions: a source a member adds gives each of its types an independent
// version.
func sameResult(a, b Event) bool {
	if a.Subject != b.Subject || a.Version != b.Version {
		return false
	}
	return a.Type == b.Type || ciPair[a.Type] == b.Type
}

// toldBy reports whether a twin watch's pending p is told by the notice of ev, so the twin is
// consumed without a notice of its own. Two watches with different baselines (BaselineSeeder)
// can hold events of one read that tell different sets of tags, under the same newest tag or
// not: the twin is told only when ev's set holds all of p's. So can two watches of one subject's
// discussions, or one issue's comments, that were made at different times (Narrower), and there one
// comment is told under either comment type. Every other pair is sameResult, and of one type it must
// also read the same.
func toldBy(p, ev Event) bool {
	if p.Type == EventTagCreated && ev.Type == EventTagCreated {
		return p.Subject == ev.Subject && tagsCover(ev, p)
	}
	if p.Type == ev.Type && (p.Type == EventDiscussionCreated || p.Type == EventDiscussionCommented) {
		return p.Subject == ev.Subject && postsCover(ev, p)
	}
	if isIssueComment(p.Type) && isIssueComment(ev.Type) {
		return p.Subject == ev.Subject && postsCover(ev, p)
	}
	if !sameResult(p, ev) {
		return false
	}
	return p.Type != ev.Type || p.Summary == ev.Summary && slices.EqualFunc(p.Data, ev.Data, DataItem.same)
}

var ciPair = map[string]string{
	"pr.checks.completed": "pr.checks.failed", "pr.checks.failed": "pr.checks.completed",
	EventRunCompleted: EventRunFailed, EventRunFailed: EventRunCompleted,
}

// collapseTwinsLocked advances the owner's other session watches on the same subject that hold
// one of evs (same type and version) as pending, because one notice already tells it: two watches
// of one session on one PR (pr.checks.completed and pr.checks.*, or duplicates from before
// Subscribe was idempotent) would otherwise cost the session a turn each. Each twin's Told,
// Pending and until bookkeeping advance as if it had delivered the event itself, so an until
// first watch still ends. Only the same owner is collapsed: another owner (the parent of a
// notify parent watch) is a different reader, and a different version is a different event.
func (e *Engine) collapseTwinsLocked(i int, evs []Event) []claimed {
	src := &e.state.Subs[i]
	var out []claimed
	for j := range e.state.Subs {
		t := &e.state.Subs[j]
		if !e.twinLocked(*src, *t) {
			continue
		}
		var same []Event
		for _, ev := range evs {
			for _, p := range t.Pending {
				if toldBy(p, ev) && !slices.ContainsFunc(same, func(x Event) bool { return x.Type == p.Type }) {
					same = append(same, p)
				}
			}
		}
		before := cloneSub(*t)
		if len(same) == 0 {
			if heard := t.hear(evs, e.now()); len(heard) > 0 {
				t.Heard = keptComments(e.state.Subjects[t.Subject].Cursor, t.Heard)
				out = append(out, claimed{sub: before, heard: heard})
			}
			continue
		}
		for _, ev := range same {
			t.setTold(ev)
			t.dropPending(ev.Type)
		}
		end := false
		if t.Until == UntilFirst {
			t.Done, end = true, true
		}
		out = append(out, claimed{sub: before, evs: same, wasEnd: end})
	}
	return out
}

// hear takes out of what s holds the comments on an issue that evs, another watch's notice, shows,
// and returns their links. Two watches made at different times, or one on each comment type, can
// each hold a comment the other lacks: neither notice covers the other, and what they share would
// come twice. A comment that evs only counts stays with s, which shows other ones than evs does. (A
// watch that would show the same ones is told by evs as a whole, see toldBy.)
func (s *Subscription) hear(evs []Event, now time.Time) []string {
	var heard []string
	for _, ev := range evs {
		if !isIssueComment(ev.Type) {
			continue
		}
		shown := ev.Data[:dataShown(ev.Data)]
		for i, p := range s.Pending {
			if !isIssueComment(p.Type) {
				continue
			}
			var left []DataItem
			for _, d := range p.Data {
				if d.URL != "" && slices.ContainsFunc(shown, d.same) {
					heard = append(heard, d.URL)
				} else {
					left = append(left, d)
				}
			}
			if len(left) < len(p.Data) {
				p.Data = left
				p.sumIssueComments(p.Result != "")
				s.Pending[i] = p
			}
		}
	}
	if len(s.Heard) == 0 && len(heard) > 0 {
		s.HeardAt = now.UTC()
	}
	s.Heard = append(s.Heard, heard...)
	return heard
}

// unhear undoes hear, for a notice that was not delivered. before is s as it was.
func (s *Subscription) unhear(heard []string, before Subscription) {
	s.Heard = slices.DeleteFunc(s.Heard, func(u string) bool { return slices.Contains(heard, u) })
	if len(s.Heard) == 0 {
		s.HeardAt = time.Time{}
	}
	for i, p := range s.Pending {
		for _, old := range before.Pending {
			if isIssueComment(p.Type) && old.Type == p.Type && old.Version == p.Version {
				s.Pending[i] = old
			}
		}
	}
}

func (s *Subscription) dropPending(typ string) {
	if j := slices.IndexFunc(s.Pending, func(p Event) bool { return p.Type == typ }); j >= 0 {
		s.Pending = slices.Delete(s.Pending, j, j+1)
	}
}

func cloneSub(s Subscription) Subscription {
	c := s
	c.Pending = append([]Event(nil), s.Pending...)
	c.Heard = slices.Clone(s.Heard)
	if s.Told != nil {
		c.Told = make(map[string]string, len(s.Told))
		for k, v := range s.Told {
			c.Told[k] = v
		}
	}
	if s.ToldHeads != nil {
		c.ToldHeads = make(map[string][]string, len(s.ToldHeads))
		for k, v := range s.ToldHeads {
			c.ToldHeads[k] = slices.Clone(v)
		}
	}
	if s.SavedCover != nil {
		sc := *s.SavedCover
		sc.Runs = maps.Clone(sc.Runs)
		c.SavedCover = &sc
	}
	return c
}

// releaseLocked undoes one claim whose delivery failed or was not saved. It undoes the claim
// only, not the subscription: a feature may have changed its owner or routes, observed a newer
// state or retired it while the delivery ran, and none of that may be lost. A type whose Told
// moved meanwhile (an observation took a watch's tomb for a newer state) keeps the newer record.
func (e *Engine) releaseLocked(c claimed) {
	for _, t := range c.twins {
		e.releaseLocked(t)
	}
	var s *Subscription
	if i := e.subIndexLocked(c.sub.ID); i >= 0 {
		s = &e.state.Subs[i]
	} else if r, ok := e.state.Retired[c.sub.ID]; ok {
		defer func() { e.state.Retired[c.sub.ID] = r }()
		s = &r
	} else {
		return // ended since
	}
	if len(c.heard) > 0 {
		s.unhear(c.heard, c.sub)
	}
	all := append(slices.Clone(c.evs), c.extra...)
	for i := len(all) - 1; i >= 0; i-- {
		ev := all[i]
		if v, ok := s.Told[ev.Type]; !ok || v != ev.Version {
			continue
		}
		if prev, ok := c.sub.Told[ev.Type]; ok {
			s.Told[ev.Type] = prev
		} else {
			delete(s.Told, ev.Type)
		}
		switch ev.Type {
		case typeChecksCompleted:
			s.RunSeen = c.sub.RunSeen
		case typeChecksFailed:
			s.SavedCover = c.sub.SavedCover
		case EventIssueCommented, EventIssueCommentedAny:
			s.Heard, s.HeardAt = slices.Clone(c.sub.Heard), c.sub.HeardAt
		}
		// First in line again, unless a newer state of the type is pending by now. A built-in's
		// next observation replaces it if it no longer holds.
		if !slices.ContainsFunc(s.Pending, func(p Event) bool { return p.Type == ev.Type }) {
			s.Pending = slices.Insert(s.Pending, 0, ev)
		}
	}
	if s.Builtin != "" {
		s.Sent = max(s.Sent-1, 0)
		s.SentAt = c.sub.SentAt
	} else {
		s.Done = c.sub.Done
	}
}

func (e *Engine) subIndexLocked(id string) int {
	for i, s := range e.state.Subs {
		if s.ID == id {
			return i
		}
	}
	return -1
}

func (e *Engine) dropOwnerLocked(owner string) bool {
	var keep []Subscription
	for _, s := range e.state.Subs {
		if s.Owner != owner || s.Builtin != "" {
			keep = append(keep, s)
		}
	}
	if len(keep) == len(e.state.Subs) {
		return false
	}
	e.state.Subs = keep
	e.dropUnwatchedLocked()
	return true
}

type dueSubject struct {
	id     SubjectID
	source string
	cursor json.RawMessage
	want   []string
	// pokedAt is SubjectState.PokedAt at the time the subject came due.
	pokedAt time.Time
	// freshSince is the bound a source's cache must beat: the poke time, or after a "gone"
	// answer the time of that read, so the confirming read is a real request and not the
	// cached answer that was just given.
	freshSince time.Time
}

// dueLocked lists the subjects whose next read has come, least recently read first so one busy
// subject cannot keep the rest waiting, at most maxPollsPerTick of them.
func (e *Engine) dueLocked(now time.Time) []dueSubject {
	srcOf := map[SubjectID]string{}
	want := map[SubjectID][]string{}
	for _, s := range e.state.Subs {
		if !s.Done && s.Builtin == "" && !endedPending(s) {
			srcOf[s.Subject] = s.Source
			want[s.Subject] = append(want[s.Subject], s.Types...)
		}
	}
	var out []dueSubject
	for id, ss := range e.state.Subjects {
		src, ok := srcOf[id]
		if !ok || now.Before(ss.NextPoll) {
			continue
		}
		// A read that carries a poke time bypasses the source's cache, so it keeps the poke
		// gap whatever moved NextPoll (a second watch on the subject resets it to zero).
		if !ss.PokedAt.IsZero() && now.Before(ss.LastPoll.Add(pokeMinGap)) {
			continue
		}
		if s, ok := e.Source(src); ok {
			// A source may bound how often a subject is read whatever its hint, a restart and a
			// new watch on the subject included (LastPoll is on disk).
			if mi, ok := s.(MinIntervaler); ok && !ss.LastPoll.IsZero() && now.Before(ss.LastPoll.Add(mi.MinPollInterval())) {
				continue
			}
		}
		fresh := ss.PokedAt
		if ss.Gone > 0 && ss.LastPoll.After(fresh) {
			fresh = ss.LastPoll
		}
		out = append(out, dueSubject{id, src, ss.Cursor, want[id], ss.PokedAt, fresh})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := e.state.Subjects[out[i].id].LastPoll, e.state.Subjects[out[j].id].LastPoll
		if !a.Equal(b) {
			return a.Before(b)
		}
		return out[i].id < out[j].id
	})
	if len(out) > maxPollsPerTick {
		out = out[:maxPollsPerTick]
	}
	return out
}

// matchLocked queues, for every subscription to id, the events it selects and was not told in
// that version. A newer state of a type replaces an older one still pending, so a session that
// could not be told for a while hears the latest state per type, not the whole history. stale,
// when set, keeps from a watch made during the read an event its source shows had ended for it
// (StaleJudge). narrow, when set, keeps of an event what the watch was not told yet (Narrower).
// rebase, when set, narrows an event to what is news to a watch that holds its own history
// (BaselineSeeder), and settle then narrows that history after a read made for the watch. late holds the watches made while the read was in flight: the read was not made for
// them, so their Own stays as it is.
func (e *Engine) matchLocked(id SubjectID, events []Event, stale func(Subscription, Event) bool, narrow func(Event, Subscription) (Event, bool),
	rebase func(Event, json.RawMessage) (Event, bool), settle func(json.RawMessage) json.RawMessage,
	late map[string]json.RawMessage) {
	for i := range e.state.Subs {
		s := &e.state.Subs[i]
		if s.Subject != id || s.Done || s.Builtin != "" || endedPending(*s) {
			continue // an ended notice is the last thing that subscription hears
		}
		for _, ev := range events {
			if !selects(s.Types, ev.Type) || !TokenOK(ev.Type) {
				continue
			}
			if !ev.Occurred.IsZero() && !ev.Occurred.After(s.Created) {
				continue // it happened before this subscription was made: history for it
			}
			e.recallRun(s, ev)
			if stale != nil && stale(*s, ev) {
				continue
			}
			if narrow != nil {
				var news bool
				if ev, news = narrow(ev, *s); !news {
					continue
				}
			}
			if rebase != nil && len(s.Own) > 0 {
				var news bool
				if ev, news = rebase(ev, s.Own); !news {
					continue
				}
			}
			if v, ok := s.Told[ev.Type]; ok && v == ev.Version {
				continue
			}
			replaced := false
			ev.Since = e.now().UTC()
			for j := range s.Pending {
				if s.Pending[j].Type == ev.Type {
					ev.Since = s.Pending[j].WaitsSince()
					s.Pending[j], replaced = ev, true
					break
				}
			}
			if !replaced {
				s.Pending = append(s.Pending, ev)
			}
		}
		if _, made := late[s.ID]; !made && settle != nil && len(s.Own) > 0 {
			s.Own = settle(s.Own)
		}
	}
}

func selects(patterns []string, typ string) bool {
	for _, p := range patterns {
		if MatchType(p, typ) {
			return true
		}
	}
	return false
}

// expireLocked ends subscriptions past their deadline or whose owner is gone, and returns the
// owners whose subscriptions all ended.
func (e *Engine) expireLocked(now time.Time) []string {
	var keep []Subscription
	exists := map[string]bool{}
	for _, s := range e.state.Subs {
		if s.Builtin != "" {
			keep = append(keep, s) // its feature retires it
			continue
		}
		ok, seen := exists[s.Owner]
		if !seen {
			ok = e.sink.OwnerExists(s.Owner)
			exists[s.Owner] = ok
		}
		if ok && now.Before(s.Expires) {
			keep = append(keep, s)
		}
	}
	if len(keep) == len(e.state.Subs) {
		return nil
	}
	e.state.Subs = keep
	e.dropUnwatchedLocked()
	left := map[string]bool{}
	for _, s := range keep {
		if s.Builtin == "" {
			left[s.Owner] = true
		}
	}
	var ended []string
	for o := range exists {
		if !left[o] {
			ended = append(ended, o)
		}
	}
	return ended
}

// dropUnwatchedLocked forgets subjects nobody subscribes to any more.
func (e *Engine) dropUnwatchedLocked() {
	live := map[SubjectID]bool{}
	for _, s := range e.state.Subs {
		if s.Builtin == "" {
			live[s.Subject] = true
		}
	}
	for id := range e.state.Subjects {
		if !live[id] {
			delete(e.state.Subjects, id)
		}
	}
}

// endGoneLocked turns every watch on a vanished subject into a final notice: its pending events
// are replaced by watch.ended, and it ends after that is delivered (as a first-match watch does).
// The notice goes through the usual readiness rules, so a busy owner hears it when idle.
func (e *Engine) endGoneLocked(id SubjectID, reason string, now time.Time) {
	for i := range e.state.Subs {
		s := &e.state.Subs[i]
		if s.Subject != id || s.Done || s.Builtin != "" || endedPending(*s) {
			continue // a revoked watch keeps its own ended notice
		}
		s.Until = UntilFirst
		s.Pending = []Event{{
			Source: s.Source, Subject: id, Type: EventEnded, Version: "ended",
			Summary: "This watch has ended: " + reason, At: now.UTC(),
		}}
	}
}

// backoff after n consecutive failures: 1, 2, 4, 8, then 15 minutes.
func backoff(n int) time.Duration {
	d := time.Minute
	for i := 1; i < n && d < 15*time.Minute; i++ {
		d *= 2
	}
	return min(d, 15*time.Minute)
}

func newID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "w" + hex.EncodeToString(b[:])
}
