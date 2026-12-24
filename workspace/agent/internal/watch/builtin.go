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
//     stays quiet (coverLocked, noteUserDeliveryLocked), so a session is
//     not told twice. Of a head's condition the built-in takes as told only what that watch told;
//     while the watch may still tell it, the built-in waits, and it tells what is still owed once
//     the watch is gone. Review feedback is covered by type while the watch lives.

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
			s.confirm(ev)
			continue
		}
		if ev.Type == typeChecksFailed {
			e.weighSavedCoverLocked(s, ev, now)
		}
		if s.wasTold(ev) {
			// Told stays as it is: it can be a claim in flight, or a head a watch covered, and
			// either would go out again if a remembered head replaced it.
			continue
		}
		if s.Max > 0 && s.Sent-e.inflight[s.ID] >= s.Max {
			// Spent. A delivery still in flight may yet fail, so what it may give back stays.
			continue
		}
		if s.Notify == "" && e.takeTombLocked(s.Owner, ev, now) {
			// The session's own watch told it this a moment ago.
			s.setTold(ev)
			s.confirm(ev)
			continue
		}
		pending = append(pending, ev)
	}
	s.Pending = pending
	s.Observed = true
	return !sameSub(before, *s)
}

// toldHeads is how many confirmed heads a built-in remembers per head-keyed type.
const toldHeads = 20

// wasTold reports that ev needs no notice from the built-in s.
func (s *Subscription) wasTold(ev Event) bool {
	if v, ok := s.Told[ev.Type]; ok && v == ev.Version {
		return true
	}
	return slices.Contains(s.ToldHeads[ev.Type], ev.Version)
}

// confirm remembers ev's head once it is certain that it was told: a delivery of it succeeded,
// the built-in's own or a session watch's, or it is history. Never from a claim, a watch's Told
// (a claim too: an until-deadline watch keeps it though a crash lost the notice) or a run read
// later: either could leave a head remembered that nobody heard of.
func (s *Subscription) confirm(ev Event) {
	if s.Builtin == "" || !headKeyed(ev.Type) || ev.Version == "" {
		return
	}
	heads := append(slices.DeleteFunc(slices.Clone(s.ToldHeads[ev.Type]), func(h string) bool { return h == ev.Version }), ev.Version)
	if n := len(heads) - toldHeads; n > 0 {
		heads = heads[n:]
	}
	if s.ToldHeads == nil {
		s.ToldHeads = map[string][]string{}
	}
	s.ToldHeads[ev.Type] = heads
}

// confirmLocked confirms delivered evs on the built-in id, live or retired since its claim.
func (e *Engine) confirmLocked(id string, evs []Event) {
	var s *Subscription
	if i := e.subIndexLocked(id); i >= 0 {
		s = &e.state.Subs[i]
	} else if r, ok := e.state.Retired[id]; ok {
		defer func() { e.state.Retired[id] = r }()
		s = &r
	} else {
		return // ended since
	}
	for _, ev := range evs {
		s.confirm(ev)
	}
}

func (s *Subscription) setTold(ev Event) {
	if s.Told == nil {
		s.Told = map[string]string{}
	}
	s.Told[ev.Type] = ev.Version
	switch ev.Type {
	case typeChecksCompleted:
		s.RunSeen = ev.Version
	case typeChecksFailed:
		s.SavedCover = nil // a record of its own; setSavedCover marks the other kind again
	}
}

// weighSavedCoverLocked looks after a cover on unread runs when ev, a failed head, is observed.
// A remembered head tells nothing new, so it does not replace the cover, but marks it: nobody
// may have told the covered head. When that head comes back and no watch is left to read its
// run, the cover is given back and the failure is owed again. Not sooner: a run read as failed
// meanwhile makes the record the built-in's own.
func (e *Engine) weighSavedCoverLocked(s *Subscription, ev Event, now time.Time) {
	c := s.SavedCover
	switch {
	case c == nil:
	case ev.Version != c.Head:
		if s.wasTold(ev) {
			c.Left = true
		}
	case c.Left && !slices.ContainsFunc(e.state.Subs, func(w Subscription) bool {
		_, holds := c.Runs[w.ID]
		return holds && !w.Done && now.Before(w.Expires)
	}):
		s.giveBackSavedCover()
	}
}

// giveBackSavedCover puts back the record the built-in had before it took a head for unread runs.
func (s *Subscription) giveBackSavedCover() {
	c := s.SavedCover
	if s.Told[typeChecksFailed] == c.Head {
		if c.Prev == "" {
			delete(s.Told, typeChecksFailed)
		} else {
			s.Told[typeChecksFailed] = c.Prev
		}
	}
	s.SavedCover = nil
}

// sameSub compares what matchBuiltinLocked may change, ignoring each event's At, which moves on
// every observation.
func sameSub(a, b Subscription) bool {
	if a.Observed != b.Observed || len(a.Pending) != len(b.Pending) || len(a.Told) != len(b.Told) {
		return false
	}
	if a.SavedCover != nil && b.SavedCover != nil && a.SavedCover.Left != b.SavedCover.Left {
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

	typeChangesRequested = "pr.review.changes_requested"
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
	// not offer it: the watch's notice settles it (noteUserDeliveryLocked), and if the watch ends
	// first, the built-in tells what is still owed then.
	coverWait
	// coverType: a live watch of the owner selects a type whose versions the built-in cannot
	// compare with the watch's (review feedback). The built-in takes it as told at its own claim
	// and tells nothing of it while the watch lives: the watch tells every new one it reads (a
	// new review ID, a rise in threads).
	coverType
	// coverSaved: no watch is known to have told the failure, but one saved by an earlier agent
	// told a run of the head whose result no read has shown (runUnseen). The built-in takes it as
	// told at its own claim, and gives that back if the run turns out to have passed.
	coverSaved
)

// coverLocked decides, for a built-in's pending ev to owner, from owner's live watches on its
// subject. For a head's condition (failed checks, ready) a watch that selects the type covers ev
// only once it told it: its Told of ev's own type is of the same head. A run it told under
// pr.checks.completed counts only once its failure was injected (noteFailureToldLocked): a
// successful run is no evidence of a later failure on the head; a run of the head that a watch
// saved by an earlier agent told, whose result no read has shown yet, keeps the cover by type
// (coverSaved, with the watches and run versions it rests on). A watch that has not told it only
// makes the built-in wait, and its notice settles the built-in once it was injected
// (noteUserDeliveryLocked): the head can move before the watch reads it, and a built-in that took
// it as told at once then lost it for good. Any other type keeps the cover by type alone
// (coverType): its versions cannot be compared (review IDs and head pairs against the built-in's
// episode counts), so neither a watch's Told nor the order of the two reads says which change
// request the watch told, and a rule that guesses tells one twice or loses one.
func (e *Engine) coverLocked(owner string, ev Event, now time.Time) (cover, map[string]string) {
	out := coverNone
	var saved map[string]string // watch ID -> the unread run it told
	for _, s := range e.state.Subs {
		if s.Builtin != "" || s.Done || s.Owner != owner || s.Subject != ev.Subject || !now.Before(s.Expires) {
			continue
		}
		for _, t := range coverTypes(ev.Type) {
			if !selects(s.Types, t) {
				continue
			}
			if !headKeyed(ev.Type) {
				return coverType, nil
			}
			if v, ok := s.Told[ev.Type]; ok && headTold(v, ev) {
				return coverTold, nil
			}
			if t == typeChecksCompleted && runUnseen(s, ev) {
				if saved == nil {
					saved = map[string]string{}
				}
				saved[s.ID] = s.Told[typeChecksCompleted]
				continue
			}
			out = coverWait
		}
	}
	if saved != nil {
		return coverSaved, saved
	}
	return out, nil
}

// headKeyed reports a built-in type whose version is the PR's head, which a watch's version of
// the same type starts with.
func headKeyed(typ string) bool { return typ == typeChecksFailed || typ == typeReady }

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
// offered event no watch of the owner may still tell. Otherwise b takes no turn of the owner's,
// and the owner's other notices go first. A covered event is offered: the built-in's own claim,
// once its owner is ready, is where it is taken as told (coverTold, coverType). Taking it as told
// sooner, without asking the owner, loses it when the watch's record was claimed and never
// injected (a crash between the two), where the claim would tell it once that watch is gone.
func (e *Engine) offersOwnerLocked(b Subscription, now time.Time) bool {
	if spent(b) {
		return false
	}
	return slices.ContainsFunc(b.offer(), func(ev Event) bool {
		c, _ := e.coverLocked(b.Owner, ev, now)
		return c != coverWait
	})
}

// runUnseen reports a watch s, saved by an earlier agent, that told a run of failure ev's head
// under pr.checks.completed whose result no read since has shown (RunSeen). That run may be the
// failure: until a read settles it (recallRun), the built-in keeps the cover by type, as before
// the watch kept a record of the failures it told. Waiting instead tells the failure again once
// the watch ends with its reads still failing.
func runUnseen(s Subscription, ev Event) bool {
	v := s.Told[typeChecksCompleted]
	return v != "" && s.RunSeen != v && headTold(v, ev) && !selects(s.Types, typeChecksFailed)
}

// recallRun settles, from a read of run ev, the result of the run that watch s told under
// pr.checks.completed when s was saved by an earlier agent (runUnseen): the version it told is the
// run's, so a read of the same version shows that run's result. A failed run is recorded as a told
// pr.checks.failed of that head, as noteFailureToldLocked records one this agent told; a
// successful one is no evidence and drops the cover by type, what a built-in already took under it
// included (settleSavedCoverLocked). A record this agent claimed was seen at its claim and is left
// to noteFailureToldLocked: its notice may still be in flight, or lost to a crash before the
// injection.
func (e *Engine) recallRun(s *Subscription, ev Event) {
	if ev.Type != typeChecksCompleted || ev.Version == "" || s.Told[typeChecksCompleted] != ev.Version ||
		s.RunSeen == ev.Version || selects(s.Types, typeChecksFailed) {
		return
	}
	s.RunSeen = ev.Version
	if ev.Failed {
		s.Told[typeChecksFailed] = ev.Version
	}
	e.settleSavedCoverLocked(s.ID, ev.Version, ev.Failed)
}

// SavedCover is a head's failure a built-in took as told because a watch saved by an earlier agent
// may have told it (coverSaved). It is kept apart from a record of its own so that it can be given
// back: left in Told, a later re-run's failure on the head is never told. A watch that ends with
// its run unread stays in Runs, so the record stands.
type SavedCover struct {
	Head string `json:"head"`           // the version taken as told
	Prev string `json:"prev,omitempty"` // the built-in's own record before it
	// Runs is the run version each watch told, by watch ID, for those no read has shown.
	Runs map[string]string `json:"runs"`
	// Left marks a head that went away to a remembered one since (weighSavedCoverLocked).
	Left bool `json:"left,omitempty"`
}

// setSavedCover takes ev as told on the strength of runs alone.
func (s *Subscription) setSavedCover(ev Event, runs map[string]string) {
	prev := s.Told[ev.Type]
	if c := s.SavedCover; c != nil && c.Head == prev {
		prev = c.Prev
	}
	s.setTold(ev)
	s.SavedCover = &SavedCover{Head: ev.Version, Prev: prev, Runs: runs}
}

// settleSavedCoverLocked applies what a read showed of the run that watch id told to the built-ins
// resting on it, retired ones too. A failed run makes the record their own. Once every run they
// rest on passed, they get their earlier record back, and the next observation of a failure of
// that head is owed again.
func (e *Engine) settleSavedCoverLocked(id, run string, failed bool) {
	settle := func(s *Subscription) {
		c := s.SavedCover
		if c == nil || c.Runs[id] != run {
			return
		}
		if !failed {
			delete(c.Runs, id)
			if len(c.Runs) == 0 {
				s.giveBackSavedCover()
			}
			return
		}
		s.SavedCover = nil
	}
	e.eachBuiltinRecordLocked(settle)
}

// keepSavedCoverLocked makes the record of ev's head their own on every built-in of the subject,
// once a session's watch told that failure. Whose watch it was is not asked: a built-in can be
// retired or held by another session just then, and keeping a record never tells anything twice.
// It is remembered too where the notice went to the built-in's own owner (confirm).
func (e *Engine) keepSavedCoverLocked(owner string, ev Event) {
	told := Tomb{Version: ev.Version}
	e.eachBuiltinRecordLocked(func(s *Subscription) {
		if c := s.SavedCover; c != nil && s.Subject == ev.Subject && told.standsFor(Event{Type: typeChecksFailed, Version: c.Head}) {
			if s.Notify == "" && s.Owner == owner {
				s.confirm(Event{Type: typeChecksFailed, Version: c.Head})
			}
			s.SavedCover = nil
		}
	})
}

// eachBuiltinRecordLocked calls f on every built-in's record, live or retired.
func (e *Engine) eachBuiltinRecordLocked(f func(*Subscription)) {
	for i := range e.state.Subs {
		if e.state.Subs[i].Builtin != "" {
			f(&e.state.Subs[i])
		}
	}
	for k, s := range e.state.Retired {
		f(&s)
		e.state.Retired[k] = s
	}
}

// noteFailureToldLocked records, once a session's watch id told evs, a failed run it told under
// pr.checks.completed as a told pr.checks.failed of that head, unless the watch keeps its own
// record of that type: its notice told the failure a built-in holds (coverLocked), while a
// successful run it told is no evidence of a later failure.
func (e *Engine) noteFailureToldLocked(id string, evs []Event) {
	i := e.subIndexLocked(id)
	if i < 0 {
		return
	}
	s := &e.state.Subs[i]
	if selects(s.Types, typeChecksFailed) {
		return
	}
	for _, ev := range evs {
		if ev.Type == typeChecksCompleted && ev.Failed {
			if s.Told == nil {
				s.Told = map[string]string{}
			}
			s.Told[typeChecksFailed] = ev.Version
		}
	}
}

// unreachableLocked reports an owner that can take no notice at all, asked without side
// effects: its built-ins fall back to the member even while its watches select their types.
func (e *Engine) unreachableLocked(owner string) bool {
	r, ok := e.sink.(interface{ Unreachable(owner string) bool })
	return ok && r.Unreachable(owner)
}

// noteUserDeliveryLocked runs after a session's own watch told its owner evs, once the injection
// succeeded: a crash between the watch's claim and its injection loses the watch's notice and
// leaves the built-in owing it. A built-in to the same owner that has the same type pending takes
// it as told; one that has not seen it yet (its cache trails the watch) gets a tomb that stands in
// for its next notice of that type within tombWindow. A built-in that told the owner within that
// window keeps no tomb of a type matched by type alone (review feedback): the watch may be the
// late one, and the next condition is news. A head's tomb stands for that head only, so it is
// kept.
func (e *Engine) noteUserDeliveryLocked(owner string, evs []Event, now time.Time) {
	for _, ev := range evs {
		typ := toldAs(ev)
		if typ == "" {
			continue
		}
		if typ == typeChecksFailed {
			e.keepSavedCoverLocked(owner, ev)
		}
		if headKeyed(typ) {
			// A head already remembered gets no tomb consumed: refreshed here, it stays among the
			// recent ones. One not remembered yet is left to the pending match or the tomb below:
			// the owner heard of it, but a built-in that falls back to the member still owes it.
			head, _, _ := strings.Cut(ev.Version, ":")
			e.eachBuiltinRecordLocked(func(s *Subscription) {
				if s.Notify == "" && s.Owner == owner && s.Subject == ev.Subject && slices.Contains(s.ToldHeads[typ], head) {
					s.confirm(Event{Type: typ, Version: head})
				}
			})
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
					s.setTold(s.Pending[j])
					s.confirm(s.Pending[j])
					s.Pending = slices.Delete(s.Pending, j, j+1)
					continue
				}
				// The built-in already holds a newer state (another head, more threads) than the
				// watch told: that stays owed. The tomb still covers the told one should a later
				// observation show it.
				e.addTombLocked(owner, typ, ev, now)
				continue
			}
			if !headKeyed(typ) && !s.SentAt.IsZero() && now.Sub(s.SentAt) < tombWindow {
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

func (e *Engine) addTombLocked(owner, typ string, ev Event, now time.Time) {
	if e.state.Tombs == nil {
		e.state.Tombs = map[string]Tomb{}
	}
	e.state.Tombs[tombKey(owner, ev.Subject, typ)] = Tomb{At: now.UTC(), Version: ev.Version, Count: ev.Count}
}
