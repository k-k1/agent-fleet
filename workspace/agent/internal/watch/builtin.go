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
//     stays quiet (coverLocked, noteUserDeliveryLocked), so a session is not told twice. That is
//     judged by what the watch holds and its own reads showed, not by its types alone: a
//     built-in waits for the watch's first read since it saw the condition, and tells it itself
//     when that read showed the watch will not; the watch then remembers that CI result
//     (noteBuiltinDeliveryLocked), so the same result shown again is not told twice. Both
//     records are saved with the claim of the notice they follow.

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
	e.mu.Lock()
	defer e.mu.Unlock()
	e.load()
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
		if s.Max > 0 && s.Sent >= s.Max {
			continue
		}
		if s.Notify == "" && e.takeTombLocked(s.Owner, ev, now) {
			// The session's own watch told it this a moment ago.
			s.setTold(ev)
			continue
		}
		// At is when this state was first seen pending, in the engine's clock: a session's
		// watch covers it only with a read made after that (coverLocked).
		ev.At = now.UTC()
		if j := slices.IndexFunc(before.Pending, func(p Event) bool { return p.Type == ev.Type && p.Version == ev.Version }); j >= 0 {
			ev.At = before.Pending[j].At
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

// sameSub compares what matchBuiltinLocked may change. Each event's At is left out: it is set
// only for a state first seen, which changes the pending versions too.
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
	// coverNone: no watch of the owner will tell it; the built-in does.
	coverNone cover = iota
	// coverTold: a watch's read since showed it, and the watch told it; the built-in takes it as
	// told.
	coverTold
	// coverWait: a watch may still tell it: it holds it pending, or has not read since the
	// built-in saw it.
	coverWait
)

// builtinTypes are the types a built-in may tell, the keys of Subscription.Seen.
var builtinTypes = []string{
	typeChecksFailed, typeReady, "pr.review.changes_requested", typeThreads, "pr.conflict", "pr.merged", "pr.closed",
}

// coverLocked decides, for a built-in's pending ev to owner, from what owner's live watches on
// its subject hold and saw. A watch that holds ev pending (the same head for CI) will tell it,
// and its delivery takes the built-in's as told (noteUserDeliveryLocked): the built-in waits.
// Otherwise only a read that began after the built-in first saw ev (ev.At; the same instant
// does not count) is evidence. One that showed the same condition, which the watch told, covers
// ev. One that did not show it (a newer head, the condition gone) means the watch will not tell
// ev, and the built-in does. A watch with no such read yet may still tell it, so the built-in
// waits for that read; the condition can end before it, and then neither would tell it. A watch
// that never reads again keeps the built-in waiting while it lives, as a watch that merely
// selected the type always kept it quiet.
func (e *Engine) coverLocked(owner string, ev Event, now time.Time) cover {
	out := coverNone
	for _, s := range e.state.Subs {
		if !coversType(s, owner, ev.Subject, ev.Type, now) {
			continue
		}
		if slices.ContainsFunc(s.Pending, func(p Event) bool {
			return toldAs(p) == ev.Type && Tomb{Version: p.Version, Count: p.Count}.standsFor(ev)
		}) {
			out = coverWait
			continue
		}
		sight, ok := s.Seen[ev.Type]
		if !ok || !sight.At.After(ev.At) {
			out = coverWait
			continue
		}
		if !sight.showed(ev) {
			continue // read past it: this watch will not tell it
		}
		if slices.ContainsFunc(coverTypes(ev.Type), func(t string) bool {
			return selects(s.Types, t) && s.Told[t] == sight.Version
		}) {
			return coverTold
		}
		out = coverWait
	}
	return out
}

// pastLocked lists owner's live watches whose read since the built-in first saw ev did not show
// it: they will not tell ev, and nothing tells them the built-in did.
func (e *Engine) pastLocked(owner string, ev Event, now time.Time) []int {
	var out []int
	for i, s := range e.state.Subs {
		if !coversType(s, owner, ev.Subject, ev.Type, now) {
			continue
		}
		if sight, ok := s.Seen[ev.Type]; ok && sight.At.After(ev.At) && !sight.showed(ev) {
			out = append(out, i)
		}
	}
	return out
}

// showed reports whether a read that showed version (of a watch's event, "" for none) after the
// built-in first saw ev showed ev's condition: for a head (failed checks, ready) the same head;
// for the rest the condition holding at all, as what the watch read is the newer state of it.
func (sg Sight) showed(ev Event) bool {
	if sg.Version == "" {
		return false
	}
	switch ev.Type {
	case typeChecksFailed, typeReady:
		return sameHead(sg.Version, ev.Version)
	}
	return true
}

// sameHead reports whether a watch's version (the head, then ":" and its own fingerprint) is
// about the built-in's head.
func sameHead(watchVersion, head string) bool {
	return watchVersion == head || strings.HasPrefix(watchVersion, head+":")
}

// coversType reports whether s is a live watch of owner's own on subject that tells what a
// built-in tells as typ.
func coversType(s Subscription, owner string, subject SubjectID, typ string, now time.Time) bool {
	if s.Builtin != "" || s.Done || endedPending(s) || s.Owner != owner || s.Subject != subject || !now.Before(s.Expires) {
		return false
	}
	return slices.ContainsFunc(coverTypes(typ), func(t string) bool { return selects(s.Types, t) })
}

// spent reports a built-in whose deliveries reached its Max.
func spent(s Subscription) bool { return s.Builtin != "" && s.Max > 0 && s.Sent >= s.Max }

// offersOwnerLocked reports whether b has something for its owner's session now: one offered
// event no watch of the owner will tell (or told). Otherwise b takes no turn of the owner's.
func (e *Engine) offersOwnerLocked(b Subscription, now time.Time) bool {
	if spent(b) {
		return false
	}
	return slices.ContainsFunc(b.offer(), func(ev Event) bool { return e.coverLocked(b.Owner, ev, now) == coverNone })
}

// settleCoveredLocked takes as told what the owners' own watches told of their built-ins'
// pending events (coverTold), whether or not the owner can take a notice now, so such an event
// neither holds a turn nor comes again once the watch ends.
func (e *Engine) settleCoveredLocked(now time.Time) bool {
	changed := false
	for i := range e.state.Subs {
		s := &e.state.Subs[i]
		if s.Builtin == "" || s.Notify == NotifyMember || len(s.Pending) == 0 {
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

// noteSightsLocked records, on each watch a successful read of subject was made for (subs: the
// watches on it when it came due), what that read showed of each type a built-in may tell. A
// watch made after that was not asked for; a type the read was not asked for, or could not
// observe (Hint.Unread), is not seen. The sight dates from when the read began, or from when
// the answer behind the type was read when that is older (a cache: View.ReadAt, Hint.ReadAt).
func (e *Engine) noteSightsLocked(subject SubjectID, events []Event, want []string, subs map[string]bool, hint Hint, started time.Time) {
	at := started
	if v := hint.View; v != nil && !v.ReadAt.IsZero() && v.ReadAt.Before(at) {
		at = v.ReadAt
	}
	for i := range e.state.Subs {
		s := &e.state.Subs[i]
		if s.Subject != subject || s.Done || s.Builtin != "" || endedPending(*s) || !subs[s.ID] {
			continue
		}
		for _, b := range builtinTypes {
			read, bAt := false, at
			for _, t := range coverTypes(b) {
				if slices.Contains(hint.Unread, t) {
					read = false
					break
				}
				if selects(s.Types, t) && selects(want, t) {
					read = true
				}
				if r, ok := hint.ReadAt[t]; ok && !r.IsZero() && r.Before(bAt) {
					bAt = r
				}
			}
			if !read {
				continue
			}
			sight := Sight{At: bAt.UTC()}
			for _, ev := range events {
				if ev.Subject == subject && selects(s.Types, ev.Type) && toldAs(ev) == b {
					sight.Version = ev.Version
					break
				}
			}
			if s.Seen == nil {
				s.Seen = map[string]Sight{}
			}
			s.Seen[b] = sight
		}
	}
}

// noteBuiltinDeliveryLocked runs as a built-in's notice of evs to owner is claimed, and returns
// how to undo it. A CI failure is remembered (Heard) by each watch of the owner that read past
// it: should the same result show again (the head moved back), that watch takes it as told
// rather than tell it twice.
func (e *Engine) noteBuiltinDeliveryLocked(owner string, evs []Event, now time.Time) []func() {
	var undo []func()
	for _, ev := range evs {
		if ev.Type != typeChecksFailed {
			continue
		}
		for _, i := range e.pastLocked(owner, ev, now) {
			s := &e.state.Subs[i]
			id := s.ID
			prev, had := s.Heard[ev.Type]
			if s.Heard == nil {
				s.Heard = map[string]Heard{}
			}
			h := Heard{Version: ev.Version, Data: slices.Clone(ev.Data)}
			s.Heard[ev.Type] = h
			undo = append(undo, func() {
				j := e.subIndexLocked(id)
				if j < 0 || !e.state.Subs[j].Heard[ev.Type].same(h) {
					return
				}
				if had {
					e.state.Subs[j].Heard[ev.Type] = prev
				} else {
					delete(e.state.Subs[j].Heard, ev.Type)
				}
			})
		}
	}
	return undo
}

// same reports whether two records are of one CI result.
func (h Heard) same(o Heard) bool {
	return h.Version == o.Version && sameChecks(h.Data, o.Data)
}

// tells reports whether a watch's ev is the CI result h records: the same head and the same
// failed checks, by name and link (a re-run links to new runs). Anything else is news.
func (h Heard) tells(ev Event) bool {
	return toldAs(ev) == typeChecksFailed && sameHead(ev.Version, h.Version) && len(h.Data) > 0 && sameChecks(h.Data, ev.Data)
}

func sameChecks(a, b []DataItem) bool {
	if len(a) != len(b) {
		return false
	}
	key := func(d DataItem) string { return d.Text + "\x00" + d.URL }
	as, bs := make([]string, len(a)), make([]string, len(b))
	for i := range a {
		as[i], bs[i] = key(a[i]), key(b[i])
	}
	slices.Sort(as)
	slices.Sort(bs)
	return slices.Equal(as, bs)
}

// noteUserDeliveryLocked runs as a session's own watch's notice of evs to owner is claimed, and
// returns how to undo it. A built-in to the same owner that has the same type pending takes it
// as told; one that has not seen it yet (its cache trails the watch) gets a tomb that stands in
// for its next notice of that type within tombWindow. A built-in that told the owner within that
// window keeps no tomb: the watch was the late one, and the next condition is news.
func (e *Engine) noteUserDeliveryLocked(owner string, evs []Event, now time.Time) []func() {
	var undo []func()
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
			told := Tomb{Version: ev.Version, Count: ev.Count}
			if j := slices.IndexFunc(s.Pending, func(p Event) bool { return p.Type == typ }); j >= 0 {
				if told.standsFor(s.Pending[j]) {
					p, id := s.Pending[j], s.ID
					prev, had := s.Told[typ]
					s.setTold(p)
					s.Pending = slices.Delete(s.Pending, j, j+1)
					undo = append(undo, func() {
						k := e.subIndexLocked(id)
						if k < 0 || e.state.Subs[k].Told[typ] != p.Version {
							return // moved on meanwhile: the newer record stays
						}
						b := &e.state.Subs[k]
						if had {
							b.Told[typ] = prev
						} else {
							delete(b.Told, typ)
						}
						if !slices.ContainsFunc(b.Pending, func(q Event) bool { return q.Type == typ }) {
							b.Pending = slices.Insert(b.Pending, 0, p)
						}
					})
					continue
				}
				// The built-in already holds a newer state (another head, more threads) than the
				// watch told: that stays owed. The tomb still covers the told one should a later
				// observation show it.
				undo = append(undo, e.addTombLocked(owner, typ, ev, now))
				continue
			}
			if !s.SentAt.IsZero() && now.Sub(s.SentAt) < tombWindow {
				continue
			}
			undo = append(undo, e.addTombLocked(owner, typ, ev, now))
		}
		if !matched {
			// No built-in yet: one may be made on the next sweep (the session just reached its
			// PR's branch) and must not repeat what the watch said.
			undo = append(undo, e.addTombLocked(owner, typ, ev, now))
		}
	}
	return undo
}

// addTombLocked sets the tomb for ev and returns how to undo it: the tomb it replaced comes back
// unless another one replaced it meanwhile.
func (e *Engine) addTombLocked(owner, typ string, ev Event, now time.Time) func() {
	if e.state.Tombs == nil {
		e.state.Tombs = map[string]Tomb{}
	}
	k := tombKey(owner, ev.Subject, typ)
	prev, had := e.state.Tombs[k]
	t := Tomb{At: now.UTC(), Version: ev.Version, Count: ev.Count}
	e.state.Tombs[k] = t
	return func() {
		if cur, ok := e.state.Tombs[k]; !ok || cur != t {
			return
		}
		if had {
			e.state.Tombs[k] = prev
		} else {
			delete(e.state.Tombs, k)
		}
	}
}
