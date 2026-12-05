package watch

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// Built-in subscriptions (ADR 0133 §10 step 3) are the ones the Agent keeps for itself: the PR
// feedback watch and the PR notices. Nobody asks for them with watch; the feature that owns a
// purpose states the whole set it wants with SyncBuiltins on each of its sweeps, and feeds what
// it already read from the session list's PR caches with ObserveBuiltin. So a built-in costs no
// request of its own, is never polled by a source, and counts against no watch limit (the
// Bitbucket limit of 10 would otherwise be spent by the sessions' own PRs alone).
//
// They differ from a session's watch in four ways:
//   - the owner can change from sweep to sweep (the PR's strongest holder), and the delivery
//     record (Told, Sent) stays with the subscription, so a PR is told once whoever holds it;
//   - a purpose's subscription that leaves the set is retired, not forgotten: its record is kept
//     for builtinRetain, so a switch turned off and on again, or a link that drops out for a
//     sweep, repeats nothing;
//   - Pending is the conditions that hold at the latest observation and were not told: a CI
//     failure superseded by a push is no longer owed;
//   - a session's own watch on the same subject and type tells it first, and the built-in then
//     stays quiet (coverLocked, settleBuiltinsLocked, noteUserDeliveryLocked), so a session is
//     not told twice. The built-in takes as told only what that watch told; while the watch may
//     still tell it, the built-in waits, and it tells what is still owed once the watch is gone.

// Delivery routes of a built-in subscription.
const (
	// NotifySelf delivers into the owner session ("" means the same).
	NotifySelf = "self"
	// NotifyMember delivers to the member's notification outbox.
	NotifyMember = "member"
)

// builtinRetain is how long a retired built-in keeps its record; the PR feedback records it
// replaces were dropped after 30 days unseen too.
const builtinRetain = 30 * 24 * time.Hour

// builtinRefresh is how often a live built-in's deadline is pushed out by its sweeps. A purpose
// whose feature no longer sweeps (renamed, removed) leaves live built-ins that nothing retires;
// they lapse builtinRetain after the last sweep that named them.
const builtinRefresh = 24 * time.Hour

// tombWindow is how long a session's own watch delivery stands in for the built-in's notice of
// the same type. The built-in reads a cache that can trail the watch's own reads by a few
// minutes; the window covers that lag and no more, so a later condition is told again.
const tombWindow = 30 * time.Minute

// BuiltinSpec is one built-in subscription as its feature wants it now.
type BuiltinSpec struct {
	Subject SubjectID // the subject as a session's watch would name it: "github:owner/repo#12"
	Owner   string    // the session it is about, and the one told unless Notify is member
	Ref     string    // the reference shown in notices: "owner/repo#12"
	URL     string
	Types   []string
	// Notify is NotifySelf or NotifyMember; Fallback NotifyMember sends to the member when the
	// owner is archived or of a kind that takes no prompt.
	Notify   string
	Fallback string
	// Max caps the deliveries; 0 is no cap.
	Max int
	// Combine delivers every pending event in one notice, counted as one delivery.
	Combine bool
	// Baseline types take their first observed state as told: a PR first seen merged is
	// history, not news.
	Baseline []string
	// Tag is the feature's own key for the subject (a PR's node ID), for the sink.
	Tag string
	// Told, Sent and Cursor seed a subscription that has no record yet, so a feature moving
	// onto the engine keeps what it already told. Ignored once the engine has a record.
	Told   map[string]string
	Sent   int
	Cursor json.RawMessage
}

// TakesBuiltins reports whether SyncBuiltins and ObserveBuiltin take their input now. They take
// none while the stored state could not be read and saves are refused: applied to the fallback,
// what they fed would be lost with it once the read passes, and fed again to the state read
// back it would be judged against cursors and records it was never observed with. The state
// read back is then where an Agent restart would leave it, and the next sweep observes the
// subjects afresh. A feature that keeps its own record of what it fed (the PR notices' link
// states) must not move that record past a change nobody has told meanwhile, or the next sweep
// takes it for history.
func (e *Engine) TakesBuiltins() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.load()
	return !e.savesRefusedLocked()
}

// BuiltinID is the ID of purpose's subscription to subject.
func BuiltinID(purpose string, subject SubjectID) string {
	return "b:" + purpose + ":" + string(subject)
}

// SyncBuiltins makes purpose's built-in subscriptions the given set: missing ones are made
// (from their retired record when there is one), present ones take the spec's owner and
// routes, and the rest are retired.
func (e *Engine) SyncBuiltins(purpose string, specs []BuiltinSpec) {
	if purpose == "" {
		return // "" is a session's own watches, which no sweep may retire
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.load()
	if e.savesRefusedLocked() {
		return // TakesBuiltins
	}
	now := e.now()
	want := map[string]BuiltinSpec{}
	var order []string
	for _, sp := range specs {
		if !TokenOK(string(sp.Subject)) {
			continue
		}
		if sp.Notify != NotifyMember && e.Barred != nil && e.Barred(sp.Owner) {
			continue // a retired owner is not started by a subscription made again for it
		}
		id := BuiltinID(purpose, sp.Subject)
		if _, dup := want[id]; !dup {
			want[id] = sp
			order = append(order, id)
		}
	}
	changed := false
	var keep []Subscription
	have := map[string]bool{}
	for _, s := range e.state.Subs {
		if s.Builtin != purpose {
			keep = append(keep, s)
			continue
		}
		sp, ok := want[s.ID]
		if !ok {
			if s.Notify == NotifyMember && len(s.Pending) > 0 {
				// The member can always be told: what is owed goes out before it is retired, or
				// a merge seen a moment before its session was archived would be lost.
				keep = append(keep, s)
				continue
			}
			e.retireLocked(s, now)
			changed = true
			continue
		}
		have[s.ID] = true
		if applySpec(&s, sp) {
			changed = true
		}
		if refreshExpiry(&s, now) {
			changed = true
		}
		keep = append(keep, s)
	}
	for _, id := range order {
		if have[id] {
			continue
		}
		sp := want[id]
		s, ok := e.state.Retired[id]
		if ok {
			delete(e.state.Retired, id)
		} else {
			s = Subscription{ID: id, Builtin: purpose, Subject: sp.Subject, Source: sourceOf(sp.Subject), Created: now.UTC(),
				Until: UntilDeadline, Told: cloneTold(sp.Told), Sent: sp.Sent, Baseline: append([]string(nil), sp.Baseline...)}
			if _, has := e.state.Cursors[sp.Subject]; !has && len(sp.Cursor) > 0 {
				e.state.Cursors[sp.Subject] = append(json.RawMessage(nil), sp.Cursor...)
			}
		}
		applySpec(&s, sp)
		s.Expires = now.Add(builtinRetain).UTC()
		keep = append(keep, s)
		changed = true
	}
	e.state.Subs = keep
	if e.pruneBuiltinLocked(now) {
		changed = true
	}
	if changed {
		e.save()
	}
}

// applySpec copies what the feature decides afresh on each sweep, and reports a change.
func applySpec(s *Subscription, sp BuiltinSpec) bool {
	before := cloneSub(*s)
	s.Owner, s.Ref, s.URL, s.Tag = sp.Owner, sp.Ref, SafeURL(sp.URL), sp.Tag
	s.Types = append([]string(nil), sp.Types...)
	s.Notify, s.Fallback, s.Max, s.Combine = route(sp.Notify), route(sp.Fallback), sp.Max, sp.Combine
	s.Baseline = append([]string(nil), sp.Baseline...)
	// Narrowed types: what is pending under a type no longer asked for is not owed.
	s.Pending = slices.DeleteFunc(s.Pending, func(ev Event) bool { return !selects(s.Types, ev.Type) })
	return s.Owner != before.Owner || s.Ref != before.Ref || s.URL != before.URL || s.Tag != before.Tag ||
		!slices.Equal(s.Types, before.Types) || s.Notify != before.Notify || s.Fallback != before.Fallback ||
		s.Max != before.Max || s.Combine != before.Combine || !slices.Equal(s.Baseline, before.Baseline) ||
		len(s.Pending) != len(before.Pending)
}

// route keeps the one other route there is; anything else is the owner session.
func route(r string) string {
	if r == NotifyMember {
		return NotifyMember
	}
	return ""
}

func refreshExpiry(s *Subscription, now time.Time) bool {
	if s.Expires.Sub(now) > builtinRetain-builtinRefresh {
		return false
	}
	s.Expires = now.Add(builtinRetain).UTC()
	return true
}

func sourceOf(id SubjectID) string {
	for i, c := range id {
		if c == ':' {
			return string(id[:i])
		}
	}
	return ""
}

func cloneTold(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// retireLocked keeps a built-in's record without its pending events: those are recomputed from
// the next observation if it comes back.
func (e *Engine) retireLocked(s Subscription, now time.Time) {
	s.Pending = nil
	s.Expires = now.Add(builtinRetain).UTC()
	if e.state.Retired == nil {
		e.state.Retired = map[string]Subscription{}
	}
	e.state.Retired[s.ID] = s
}

// pruneBuiltinLocked drops retired records past their time, the cursors no built-in refers to
// any more, and stale tombs.
func (e *Engine) pruneBuiltinLocked(now time.Time) bool {
	changed := false
	for id, s := range e.state.Retired {
		if !now.Before(s.Expires) {
			delete(e.state.Retired, id)
			changed = true
		}
	}
	keep := e.state.Subs[:0:0]
	for _, s := range e.state.Subs {
		if s.Builtin != "" && !now.Before(s.Expires) {
			changed = true // no sweep named it for builtinRetain
			continue
		}
		keep = append(keep, s)
	}
	e.state.Subs = keep
	live := map[SubjectID]bool{}
	for _, s := range e.state.Subs {
		if s.Builtin != "" {
			live[s.Subject] = true
		}
	}
	for _, s := range e.state.Retired {
		live[s.Subject] = true
	}
	for id := range e.state.Cursors {
		if !live[id] {
			delete(e.state.Cursors, id)
			changed = true
		}
	}
	for k := range e.absent {
		if !live[k.subject] {
			delete(e.absent, k)
		}
	}
	for k, t := range e.state.Tombs {
		if now.Sub(t.At) >= tombWindow {
			delete(e.state.Tombs, k)
			changed = true
		}
	}
	return changed
}

// ObserveBuiltin feeds what a feature read about subject to its live built-in subscriptions.
// observe turns the subject's cursor into the conditions that hold now and the next cursor; it
// is not called when no live built-in watches subject, so a retired subject's cursor stays as
// it was, as the features it replaces kept their records while switched off.
//
// observe answers ok false when it has nothing to go on (the cache has not answered): nothing
// changes then, so a baseline is taken only from a real first sight.
func (e *Engine) ObserveBuiltin(subject SubjectID, observe func(cursor json.RawMessage) ([]Event, json.RawMessage, bool)) {
	e.ObserveBuiltinAsOf(subject, time.Time{}, observe)
}

// ObserveBuiltinAsOf is ObserveBuiltin for a read that reflects the subject as of asOf (when the
// call that answered was sent; zero: unknown). A condition the read does not show was absent at
// asOf, which ends what a session's own watch told of it before then (absentLocked).
func (e *Engine) ObserveBuiltinAsOf(subject SubjectID, asOf time.Time, observe func(cursor json.RawMessage) ([]Event, json.RawMessage, bool)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.load()
	if e.savesRefusedLocked() {
		return // TakesBuiltins
	}
	live := false
	for _, s := range e.state.Subs {
		if s.Builtin != "" && s.Subject == subject {
			live = true
			break
		}
	}
	if !live {
		return
	}
	events, next, ok := observe(e.state.Cursors[subject])
	if !ok {
		return
	}
	changed := false
	if !bytes.Equal(next, e.state.Cursors[subject]) {
		if len(next) == 0 {
			delete(e.state.Cursors, subject)
		} else {
			e.state.Cursors[subject] = append(json.RawMessage(nil), next...)
		}
		changed = true
	}
	now := e.now()
	if !asOf.IsZero() && e.absentLocked(subject, events, asOf) {
		changed = true
	}
	for i := range e.state.Subs {
		s := &e.state.Subs[i]
		if s.Builtin == "" || s.Subject != subject {
			continue
		}
		if e.matchBuiltinLocked(s, events, now) {
			changed = true
		}
	}
	if changed {
		e.save()
	}
}

// matchBuiltinLocked sets s's pending events to the conditions that hold now and were not told,
// and reports a change.
func (e *Engine) matchBuiltinLocked(s *Subscription, events []Event, now time.Time) bool {
	before := cloneSub(*s)
	if cs := e.sights[s.ID]; cs != nil {
		cs.seen++
		cs.last = map[string]Event{}
		for _, ev := range events {
			if ev.Subject == s.Subject && selects(s.Types, ev.Type) {
				cs.last[ev.Type] = ev
			}
		}
	}
	var pending []Event
	for _, ev := range events {
		if ev.Subject != s.Subject || !selects(s.Types, ev.Type) || !TokenOK(ev.Type) {
			continue
		}
		if !s.Observed && slices.Contains(s.Baseline, ev.Type) {
			s.setTold(ev)
			continue
		}
		if v, ok := s.Told[ev.Type]; ok && v == ev.Version {
			continue
		}
		if s.Max > 0 && s.Sent-e.inflight[s.ID] >= s.Max {
			// Spent. A delivery still in flight may yet fail, so what it may give back stays.
			continue
		}
		if s.Notify == "" && e.takeTombLocked(s.Owner, ev, now) {
			// The session's own watch told it this a moment ago.
			s.setTold(ev)
			continue
		}
		pending = append(pending, ev)
	}
	s.Pending = pending
	s.Observed = true
	return !sameSub(before, *s)
}

func (s *Subscription) setTold(ev Event) {
	if s.Told == nil {
		s.Told = map[string]string{}
	}
	s.Told[ev.Type] = ev.Version
}

// sameSub compares what matchBuiltinLocked may change, ignoring each event's At, which moves on
// every observation.
func sameSub(a, b Subscription) bool {
	if a.Observed != b.Observed || len(a.Pending) != len(b.Pending) || len(a.Told) != len(b.Told) {
		return false
	}
	for i := range a.Pending {
		// Summary and Count can move within one version (fewer threads): saved, so a restart
		// does not word the notice with the older count.
		pa, pb := a.Pending[i], b.Pending[i]
		if pa.Type != pb.Type || pa.Version != pb.Version || pa.Summary != pb.Summary || pa.Count != pb.Count {
			return false
		}
	}
	for k, v := range a.Told {
		if b.Told[k] != v {
			return false
		}
	}
	return true
}

// Tomb is a session's own watch delivery that stands in for a built-in's notice.
type Tomb struct {
	At      time.Time `json:"at"`
	Version string    `json:"version,omitempty"`
	Count   int       `json:"count,omitempty"`
	// Seen is when the watch's read showed what it told (zero: unknown). A tomb of a type matched
	// by type alone stands for the condition the watch saw, which a built-in's read as of a later
	// time that no longer shows it has seen end (absentLocked).
	Seen time.Time `json:"seen,omitzero"`
}

// absentKey names one type of one subject in Engine.absent.
type absentKey struct {
	subject SubjectID
	typ     string
}

// episodic reports a type whose tomb stands for any next state of the type (standsFor): its
// versions are a built-in's episode counts against a watch's review IDs or head pairs, which
// cannot be compared. A head's condition is matched by its head, and needs no end.
func episodic(typ string) bool {
	switch typ {
	case typeChecksFailed, typeReady, typeChecksFailing, typeChecksCompleted:
		return false
	}
	return true
}

// absentLocked takes in a built-in read of subject as of asOf: each episodic type a live built-in
// selects that the read does not show had ended by asOf. That ends the tombs of it from a watch
// read made no later: the condition the watch told is over, and the next one a built-in sees
// (a new change request, threads after all were resolved) is news. Without it a tomb of a type
// matched by type alone takes a later change request that nobody told. The latest such time is
// kept in memory for a tomb made after it from an older read (noteUserDeliveryLocked).
//
// A read whose cache trails the watch's own (a cache refreshed before the change request came)
// shows the condition absent as of its own, earlier time, so it does not end a tomb of a later
// watch read: that is the lag the tombs exist for.
func (e *Engine) absentLocked(subject SubjectID, events []Event, asOf time.Time) bool {
	shown := map[string]bool{}
	for _, ev := range events {
		if ev.Subject == subject {
			shown[ev.Type] = true
		}
	}
	changed := false
	for _, s := range e.state.Subs {
		if s.Builtin == "" || s.Subject != subject {
			continue
		}
		for _, typ := range s.Types {
			if !episodic(typ) || strings.HasSuffix(typ, ".*") || shown[typ] {
				continue
			}
			k := absentKey{subject, typ}
			if e.absent == nil {
				e.absent = map[absentKey]time.Time{}
			}
			if asOf.After(e.absent[k]) {
				e.absent[k] = asOf
			}
			for tk, t := range e.state.Tombs {
				if strings.HasSuffix(tk, "|"+string(subject)+"|"+typ) && !t.seen().After(asOf) {
					delete(e.state.Tombs, tk)
					changed = true
				}
			}
		}
	}
	return changed
}

// seen is when the watch's read showed what the tomb stands for; a tomb from before Seen was
// kept, or from a source that stamps no read time, has only its delivery time, which is later.
func (t Tomb) seen() time.Time {
	if !t.Seen.IsZero() {
		return t.Seen
	}
	return t.At
}

// tombKey joins with "|", which neither a session name, a subject (a header token) nor a type
// can contain.
func tombKey(owner string, subject SubjectID, typ string) string {
	return owner + "|" + string(subject) + "|" + typ
}

// takeTombLocked reports whether a tomb stands in for ev, and consumes it when it does. A tomb
// for a head (failed checks, ready) stands only for that head: the built-in's version is the
// head, a watch's starts with it. A threads tomb stands for at most the count the watch told.
// A tomb that does not match stays: the built-in's cache may still be showing an older state,
// and the matching one comes on a later observation.
func (e *Engine) takeTombLocked(owner string, ev Event, now time.Time) bool {
	k := tombKey(owner, ev.Subject, ev.Type)
	t, ok := e.state.Tombs[k]
	if !ok {
		return false
	}
	if now.Sub(t.At) >= tombWindow {
		delete(e.state.Tombs, k)
		return false
	}
	if !t.standsFor(ev) {
		return false
	}
	delete(e.state.Tombs, k)
	return true
}

// standsFor reports whether what a watch told (t) is what a built-in's ev would tell. Change
// requests, conflicts and closes have versions the two cannot compare, so any of the type
// counts.
func (t Tomb) standsFor(ev Event) bool {
	switch ev.Type {
	case typeChecksFailed, typeReady:
		return t.Version == ev.Version || strings.HasPrefix(t.Version, ev.Version+":")
	case typeThreads:
		return ev.Count <= t.Count
	}
	return true
}

const (
	typeChecksFailing   = "pr.checks.failing"
	typeChecksFailed    = "pr.checks.failed"
	typeChecksCompleted = "pr.checks.completed"
	typeReady           = "pr.ready"
)

// coverTypes are the types a watch may select to tell what a built-in's type tells: a failure
// is reported under pr.checks.completed too, with its result.
func coverTypes(typ string) []string {
	if typ == typeChecksFailed {
		return []string{typeChecksFailed, typeChecksCompleted}
	}
	return []string{typ}
}

// toldAs is the built-in type a watch's delivered event tells, "" for none: a completed run
// stands for a failure only when it failed.
func toldAs(ev Event) string {
	if ev.Type == typeChecksFailing {
		// No built-in tells it (the PR feedback notice names pr.checks.failed), so a tomb for
		// it would never be taken.
		return ""
	}
	if ev.Type == typeChecksCompleted {
		if ev.Failed {
			return typeChecksFailed
		}
		return ""
	}
	return ev.Type
}

// cover is what a session's own watches mean for one pending event of a built-in.
type cover int

const (
	// coverNone: no live watch of the owner tells it; the built-in does.
	coverNone cover = iota
	// coverTold: a watch of the owner told it; the built-in takes it as told.
	coverTold
	// coverWait: a watch of the owner may still tell it. The built-in keeps it pending and does
	// not offer it: the watch's notice settles it (settleBuiltinsLocked), and if the watch ends
	// first, the built-in tells what is still owed then.
	coverWait
)

// coverLocked decides, for a built-in's pending ev to owner, from owner's live watches on its
// subject. A watch that selects the type covers ev only once it told it: its Told of ev's own
// type is of the same head, for a head's condition (failed checks, ready). Nothing else is
// evidence: a Told of pr.checks.completed does not say whether that run failed, and review
// feedback's versions (review IDs, thread episodes against the built-in's episode counts) cannot
// be compared, so an earlier change request would stand for a new one. A watch that has not told
// it only makes the built-in wait, and its notice settles the built-in in its claim
// (settleBuiltinsLocked): the condition can end before the watch reads it (a new head), and a
// built-in that took it as told at once then lost it for good.
func (e *Engine) coverLocked(owner string, ev Event, now time.Time) cover {
	out := coverNone
	for _, s := range e.state.Subs {
		if s.Builtin != "" || s.Done || s.Owner != owner || s.Subject != ev.Subject || !now.Before(s.Expires) {
			continue
		}
		for _, t := range coverTypes(ev.Type) {
			if !selects(s.Types, t) {
				continue
			}
			if v, ok := s.Told[t]; ok && t == ev.Type && headTold(v, ev) {
				return coverTold
			}
			out = coverWait
		}
	}
	return out
}

// headTold reports whether a watch's told version v of ev's type is ev, a head's condition.
func headTold(v string, ev Event) bool {
	switch ev.Type {
	case typeChecksFailed, typeReady:
		return v == ev.Version || strings.HasPrefix(v, ev.Version+":")
	}
	return false
}

// spent reports a built-in whose deliveries reached its Max: nothing it holds goes out.
func spent(s Subscription) bool { return s.Builtin != "" && s.Max > 0 && s.Sent >= s.Max }

// offersOwnerLocked reports whether built-in b has something for its owner's session now: an
// offered event no watch of the owner told or may still tell. Otherwise b takes no turn of the
// owner's, and the owner's other notices go first.
func (e *Engine) offersOwnerLocked(b Subscription, now time.Time) bool {
	if spent(b) {
		return false
	}
	return slices.ContainsFunc(b.offer(), func(ev Event) bool { return e.coverLocked(b.Owner, ev, now) == coverNone })
}

// settleCoveredLocked takes as told, on every tick, what the owners' own watches told of their
// built-ins' pending events, so such an event neither waits for a turn nor comes again once the
// watch ends. A built-in with a member fallback is left to its claim (candidate.settle): should
// its owner be unable to take notices by then, it goes to the member, whom no watch told.
func (e *Engine) settleCoveredLocked(now time.Time) bool {
	changed := false
	for i := range e.state.Subs {
		s := &e.state.Subs[i]
		if s.Builtin == "" || s.Notify == NotifyMember || s.Fallback == NotifyMember || len(s.Pending) == 0 {
			continue
		}
		for _, ev := range slices.Clone(s.Pending) {
			if e.coverLocked(s.Owner, ev, now) == coverTold {
				s.setTold(ev)
				s.dropPending(ev.Type)
				changed = true
			}
		}
	}
	return changed
}

// builtinLocked finds a built-in by ID, live or retired; put saves a retired one back.
func (e *Engine) builtinLocked(id string) (s *Subscription, put func()) {
	if i := e.subIndexLocked(id); i >= 0 {
		return &e.state.Subs[i], func() {}
	}
	r, ok := e.state.Retired[id]
	if !ok {
		return nil, nil
	}
	return &r, func() { e.state.Retired[id] = r }
}

// settleBuiltinsLocked runs as a session's own watch's notice of evs to owner is claimed, so it is
// saved with the claim: a crash after the delivery must not leave the built-in owing it. A
// built-in to the same owner that holds the same thing pending takes it as told. It returns the
// settled built-in types (keyed "id|type") and how to undo them should the delivery fail; the
// undo keeps whatever an observation or a sweep recorded meanwhile.
func (e *Engine) settleBuiltinsLocked(owner string, evs []Event) (settled map[string]bool, undo, finish []func()) {
	for _, ev := range evs {
		typ := toldAs(ev)
		if typ == "" {
			continue
		}
		told := Tomb{Version: ev.Version, Count: ev.Count}
		for i := range e.state.Subs {
			s := &e.state.Subs[i]
			if s.Builtin == "" || s.Notify != "" || s.Owner != owner || s.Subject != ev.Subject || !selects(s.Types, typ) {
				continue
			}
			j := slices.IndexFunc(s.Pending, func(p Event) bool { return p.Type == typ })
			if j < 0 || !told.standsFor(s.Pending[j]) {
				continue
			}
			p, id := s.Pending[j], s.ID
			prev, had := s.Told[typ]
			s.setTold(p)
			s.Pending = slices.Delete(s.Pending, j, j+1)
			if settled == nil {
				settled = map[string]bool{}
			}
			settled[id+"|"+typ] = true
			cs := e.watchSightsLocked(id)
			seen := cs.seen
			undo = append(undo, func() {
				defer e.unwatchSightsLocked(id)
				b, put := e.builtinLocked(id)
				if b == nil || b.Told[typ] != p.Version {
					return // ended, or moved on meanwhile: the newer record stays
				}
				defer put()
				if had {
					b.Told[typ] = prev
					// An observation during the delivery let prev in, as the claim's record
					// stood in for it; it was told before, so it goes again.
					b.Pending = slices.DeleteFunc(b.Pending, func(q Event) bool { return q.Type == typ && q.Version == prev })
				} else {
					delete(b.Told, typ)
				}
				// Owed again, as the latest observation since the claim showed it (which skipped it
				// only because of the claim's record), unless that observation no longer did.
				if e.subIndexLocked(id) < 0 || !selects(b.Types, typ) || slices.ContainsFunc(b.Pending, func(q Event) bool { return q.Type == typ }) {
					return
				}
				if cs.seen != seen {
					q, ok := cs.last[typ]
					if !ok || q.Version != p.Version {
						return
					}
					q.At = p.At
					p = q
				}
				b.Pending = slices.Insert(b.Pending, 0, p)
			})
			finish = append(finish, func() { e.unwatchSightsLocked(id) })
		}
	}
	return settled, undo, finish
}

// sights records the observations of a built-in made while a watch notice that settled it is
// being delivered, so that notice's undo can tell whether the condition still held.
type sights struct {
	refs, seen int
	last       map[string]Event // by type, the latest such observation's events
}

func (e *Engine) watchSightsLocked(id string) *sights {
	if e.sights == nil {
		e.sights = map[string]*sights{}
	}
	cs := e.sights[id]
	if cs == nil {
		cs = &sights{}
		e.sights[id] = cs
	}
	cs.refs++
	return cs
}

func (e *Engine) unwatchSightsLocked(id string) {
	if cs := e.sights[id]; cs != nil {
		if cs.refs--; cs.refs <= 0 {
			delete(e.sights, id)
		}
	}
}

// unreachableLocked reports an owner that can take no notice at all, asked without side
// effects: its built-ins fall back to the member even while its watches select their types.
func (e *Engine) unreachableLocked(owner string) bool {
	r, ok := e.sink.(interface{ Unreachable(owner string) bool })
	return ok && r.Unreachable(owner)
}

// noteUserDeliveryLocked runs after a session's own watch told its owner evs. A built-in to the
// same owner that has the same type pending takes it as told (unless its claim already did:
// settled); one that has not seen it yet (its cache trails the watch) gets a tomb that stands in
// for its next notice of that type within tombWindow.
func (e *Engine) noteUserDeliveryLocked(owner string, evs []Event, settled map[string]bool, now time.Time) {
	for _, ev := range evs {
		typ := toldAs(ev)
		if typ == "" {
			continue
		}
		matched := false
		for i := range e.state.Subs {
			s := &e.state.Subs[i]
			if s.Builtin == "" || s.Notify != "" || s.Owner != owner || s.Subject != ev.Subject || !selects(s.Types, typ) {
				continue
			}
			matched = true
			if settled[s.ID+"|"+typ] {
				continue
			}
			told := Tomb{Version: ev.Version, Count: ev.Count}
			if j := slices.IndexFunc(s.Pending, func(p Event) bool { return p.Type == typ }); j >= 0 {
				if told.standsFor(s.Pending[j]) {
					s.setTold(s.Pending[j])
					s.Pending = slices.Delete(s.Pending, j, j+1)
					continue
				}
				// The built-in already holds a newer state (another head, more threads) than the
				// watch told: that stays owed. The tomb still covers the told one should a later
				// observation show it.
				e.addTombLocked(owner, typ, ev, now)
				continue
			}
			e.addTombLocked(owner, typ, ev, now)
		}
		if !matched {
			// No built-in yet: one may be made on the next sweep (the session just reached its
			// PR's branch) and must not repeat what the watch said.
			e.addTombLocked(owner, typ, ev, now)
		}
	}
}

// addTombLocked keeps what a watch told for owner's built-in of typ. An episodic type a built-in
// read already showed ended at or after the watch's read is no tomb: the watch told a condition
// that is over (a late copy of one the built-in told), and it would take the next one.
func (e *Engine) addTombLocked(owner, typ string, ev Event, now time.Time) {
	k := tombKey(owner, ev.Subject, typ)
	if episodic(typ) && !ev.At.IsZero() {
		if a, ok := e.absent[absentKey{ev.Subject, typ}]; ok && !ev.At.After(a) {
			delete(e.state.Tombs, k)
			return
		}
	}
	if e.state.Tombs == nil {
		e.state.Tombs = map[string]Tomb{}
	}
	e.state.Tombs[k] = Tomb{At: now.UTC(), Version: ev.Version, Count: ev.Count, Seen: ev.At.UTC()}
}
