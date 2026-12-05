package watch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// coverRig is a session "a" whose CI and review built-ins and own watches share one subject, read
// by a fake source answering every minute. The owner starts busy.
type coverRig struct {
	t    *testing.T
	src  *fakeSource
	sink *fakeSink
	e    *Engine
	c    *clock
}

func newCoverRig(t *testing.T) *coverRig {
	src := &fakeSource{hint: Hint{After: time.Minute}, types: []string{
		"pr.checks.completed", "pr.checks.failing", "pr.checks.failed", "pr.review.changes_requested", typeThreads, typeReady,
	}}
	sink := &fakeSink{answer: Wait}
	e, _, c := newTestEngine(src, sink)
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	e.SyncBuiltins("review", []BuiltinSpec{reviewSpec()})
	return &coverRig{t, src, sink, e, c}
}

func (r *coverRig) watch(until string, types ...string) Subscription {
	r.t.Helper()
	s, err := r.e.Subscribe(context.Background(), Request{Owner: "a", Source: "fake", Ref: "o/r#1", Types: types, Until: until})
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

func (r *coverRig) tick() {
	r.c.add(time.Minute)
	r.e.Tick(context.Background())
}

func (r *coverRig) ticks(n int) {
	for range n {
		r.tick()
	}
}

// builtin is purpose's built-in as it stands, live or retired.
func (r *coverRig) builtin(purpose string) Subscription {
	r.e.mu.Lock()
	defer r.e.mu.Unlock()
	if i := r.e.subIndexLocked(BuiltinID(purpose, bSubject)); i >= 0 {
		return cloneSub(r.e.state.Subs[i])
	}
	return cloneSub(r.e.state.Retired[BuiltinID(purpose, bSubject)])
}

// after makes purpose's built-in anew after the session's watches, from its retired record, so
// a watch's notice is offered before it: the order in which a watch's claim settles it.
func (r *coverRig) after(purpose string, spec BuiltinSpec) {
	r.e.SyncBuiltins(purpose, nil)
	r.e.SyncBuiltins(purpose, []BuiltinSpec{spec})
}

// reviewSpec is the rig's review built-in.
func reviewSpec() BuiltinSpec {
	return BuiltinSpec{Subject: bSubject, Owner: "a", Types: []string{"pr.review.changes_requested", typeThreads}, Combine: true}
}

// headSpec is a Combine built-in of two head conditions to session a, capped at max deliveries:
// a part of it can wait for a watch while the other goes out.
func headSpec(max int) BuiltinSpec {
	return BuiltinSpec{Subject: bSubject, Owner: "a", Types: []string{typeChecksFailed, typeReady}, Combine: true, Max: max}
}

func (r *coverRig) told() string { return strings.Join(r.sink.told, ",") }

// threads is a threads event of count threads.
func threads(version string, count int) Event {
	e := ev(typeThreads, version)
	e.Count = count
	return e
}

// A watch the session makes while its built-in holds a failure does not cover it before it told
// it: the built-in waits, neither telling it nor taking it as told. The watch's notice settles it,
// and an until-first watch ends on it.
func TestBuiltinWaitsForAWatchThatHasNotToldIt(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	r.watch(UntilFirst, typeChecksFailed)
	r.sink.answer = Ready
	r.src.err = errors.New("provider down")
	r.tick()
	if b := r.builtin("ci"); r.told() != "" || len(b.Pending) != 1 || b.Told[typeChecksFailed] != "" {
		t.Fatalf("before the watch told it: told %s, built-in %+v", r.told(), b)
	}
	r.src.err = nil
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.e.mu.Lock()
	r.e.state.Subjects[bSubject] = SubjectState{} // the retry is due now
	r.e.mu.Unlock()
	r.ticks(3)
	if got := r.told(); got != "a:pr.checks.failed:h1:fp" {
		t.Fatalf("told = %s", got)
	}
	if b := r.builtin("ci"); b.Told[typeChecksFailed] != "h1" || len(b.Pending) != 0 {
		t.Fatalf("built-in = %+v", b)
	}
	if l := r.e.List("a"); len(l) != 0 {
		t.Fatalf("the until-first watch still runs: %+v", l)
	}
	if len(r.e.sights) != 0 {
		t.Fatalf("sights left: %v", r.e.sights)
	}
}

// The case of #5924 this part closes: the head moves before the watch's first read, so the watch
// never tells h1. The built-in keeps it while the watch lives, and tells it once the watch ends.
func TestBuiltinTellsWhatAWatchLeftUntoldOnceItEnds(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	w := r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h2:fp")}
	r.sink.answer = Ready
	r.ticks(2)
	if got := r.told(); got != "a:pr.checks.failed:h2:fp" {
		t.Fatalf("told = %s", got)
	}
	r.e.Unsubscribe("a", w.ID)
	r.tick()
	if got := r.told(); got != "a:pr.checks.failed:h2:fp,a:pr.checks.failed:h1" {
		t.Fatalf("told = %s", got)
	}
}

// The head moving back to the failed one is told once, by the watch.
func TestBuiltinHeadThatMovesBackIsToldOnce(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	w := r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = nil // the watch reads h2, still running
	r.sink.answer = Ready
	r.tick()
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.ticks(2)
	r.e.Unsubscribe("a", w.ID)
	r.ticks(2)
	if got := r.told(); got != "a:pr.checks.failed:h1:fp" {
		t.Fatalf("told = %s", got)
	}
}

// A watch that holds h1 pending tells it even after a newer head whose checks run, and the
// built-in waits for that.
func TestBuiltinWaitsWhileAWatchStillHoldsTheFailure(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.tick()           // the owner is busy; the watch holds h1
	r.src.events = nil // h2 pushed, its checks run
	r.tick()
	r.sink.answer = Ready
	r.ticks(3)
	if got := r.told(); got != "a:pr.checks.failed:h1:fp" {
		t.Fatalf("told = %s", got)
	}
}

// A watch's notice settles the built-in in the same save as its claim: an Agent that stops right
// after the injection, before anything else is saved, does not tell the built-in's copy.
func TestBuiltinSettledByAWatchsNoticeSurvivesACrashAfterTheInjection(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	r.watch(UntilFirst, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.sink.answer = Ready
	st := r.e.store.(*memStore)
	var snap State
	r.sink.onInject = func() {
		r.sink.onInject = nil
		b, _ := json.Marshal(st.st)
		_ = json.Unmarshal(b, &snap)
	}
	r.tick()
	if r.told() != "a:pr.checks.failed:h1:fp" {
		t.Fatalf("told = %s", r.told())
	}
	sink := &fakeSink{answer: Ready}
	again, _, c := newTestEngine(r.src, sink)
	c.t = r.c.now()
	again.store.(*memStore).st, again.store.(*memStore).saved = snap, 1
	for range 3 {
		c.add(time.Minute)
		again.Tick(context.Background())
	}
	if len(sink.told) != 0 {
		t.Fatalf("told again after the restart: %v", sink.told)
	}
}

// A watch's notice that could not be delivered gives the built-in back what its claim settled:
// with the watch gone, the built-in tells it.
func TestBuiltinSettledByAFailedWatchNoticeIsOwedAgain(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	w := r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.sink.answer = Ready
	r.sink.injectErr = errors.New("pane gone")
	r.tick()
	r.e.Unsubscribe("a", w.ID)
	r.sink.injectErr = nil
	r.tick()
	if got := r.told(); got != "a:pr.checks.failed:h1" {
		t.Fatalf("told = %s", got)
	}
}

// The undo of a failed watch notice reaches a built-in retired during the injection, and keeps a
// newer state an observation recorded meanwhile.
func TestBuiltinUndoReachesARetiredBuiltinAndKeepsANewerState(t *testing.T) {
	for _, retire := range []bool{true, false} {
		r := newCoverRig(t)
		observe(r.e, ev(typeChecksFailed, "h1"))
		r.c.add(time.Minute)
		w := r.watch(UntilDeadline, typeChecksFailed)
		r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
		r.sink.answer = Ready
		r.sink.injectErr = errors.New("pane gone")
		r.sink.onInject = func() {
			r.sink.onInject = nil
			if retire {
				r.e.SyncBuiltins("ci", nil)
			} else {
				observe(r.e, ev(typeChecksFailed, "h2"))
			}
		}
		r.tick()
		b := r.builtin("ci")
		if b.Told[typeChecksFailed] != "" {
			t.Fatalf("retire %v: the failed notice left the built-in told: %+v", retire, b)
		}
		if !retire && (len(b.Pending) != 1 || b.Pending[0].Version != "h2") {
			t.Fatalf("the newer state was lost: %+v", b)
		}
		if retire {
			// Made again with the watch gone: h1 is still owed.
			r.e.Unsubscribe("a", w.ID)
			r.sink.injectErr = nil
			r.e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
			observe(r.e, ev(typeChecksFailed, "h1"))
			r.tick()
			if got := r.told(); got != "a:pr.checks.failed:h1" {
				t.Fatalf("told = %s", got)
			}
		}
	}
}

// A watch that told the failure long before its built-in saw it (past the tomb's window, or with
// no tomb because the built-in told another head just before) covers it: no second notice.
func TestBuiltinIsCoveredByWhatTheWatchTold(t *testing.T) {
	for _, recent := range []bool{false, true} {
		src := &fakeSource{hint: Hint{After: time.Minute}}
		sink := &fakeSink{answer: Ready}
		e, _, c := newTestEngine(src, sink)
		r := &coverRig{t, src, sink, e, c}
		r.e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
		if recent {
			observe(r.e, ev(typeChecksFailed, "h0"))
			r.tick() // the built-in tells h0, so the watch's next notice leaves no tomb
		}
		r.watch(UntilDeadline, typeChecksFailed)
		r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
		r.tick()
		if !recent {
			r.c.add(tombWindow)
		}
		observe(r.e, ev(typeChecksFailed, "h1"))
		r.src.events = nil // the watch reads h2, still running
		r.ticks(3)
		want := "a:pr.checks.failed:h1:fp"
		if recent {
			want = "a:pr.checks.failed:h0," + want
		}
		if r.told() != want {
			t.Fatalf("recent %v: told = %s", recent, r.told())
		}
		if b := r.builtin("ci"); b.Told[typeChecksFailed] != "h1" || len(b.Pending) != 0 {
			t.Fatalf("recent %v: built-in = %+v", recent, b)
		}
	}
}

// A built-in that waits offers nothing, so the owner's other notices are not held back by it.
func TestBuiltinThatWaitsDoesNotHoldBackTheOwnersOtherNotices(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeChecksFailed)
	if _, err := r.e.Subscribe(context.Background(), Request{Owner: "a", Source: "fake", Ref: "o/r#2", Types: []string{"pr.checks.completed"}, Until: UntilDeadline}); err != nil {
		t.Fatal(err)
	}
	other := Event{Source: "fake", Subject: "fake:o/r#2", Type: "pr.checks.completed", Version: "x:fp", Summary: "s"}
	r.src.errFor = map[SubjectID]error{bSubject: errors.New("provider down")}
	r.src.eventsFor = map[SubjectID][]Event{"fake:o/r#2": {other}}
	r.sink.answer = Ready
	r.tick()
	if got := r.told(); got != "a:pr.checks.completed:x:fp" {
		t.Fatalf("told = %s", got)
	}
}

// A Combine built-in whose parts all wait for a watch takes no turn: the owner's other notice goes
// out in the same tick.
func TestBuiltinWithNothingForTheSessionTakesNoTurn(t *testing.T) {
	r := newCoverRig(t)
	r.e.SyncBuiltins("ci", nil)
	r.e.SyncBuiltins("review", []BuiltinSpec{headSpec(0)})
	observe(r.e, ev(typeChecksFailed, "h1"), ev(typeReady, "h1"))
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeChecksFailed, typeReady)
	if _, err := r.e.Subscribe(context.Background(), Request{Owner: "a", Source: "fake", Ref: "o/r#2", Types: []string{"pr.checks.completed"}, Until: UntilDeadline}); err != nil {
		t.Fatal(err)
	}
	r.src.errFor = map[SubjectID]error{bSubject: errors.New("provider down")}
	r.src.eventsFor = map[SubjectID][]Event{"fake:o/r#2": {{Source: "fake", Subject: "fake:o/r#2", Type: "pr.checks.completed", Version: "x:fp", Summary: "s"}}}
	r.sink.answer = Ready
	r.tick()
	if got := r.told(); got != "a:pr.checks.completed:x:fp" {
		t.Fatalf("told = %s", got)
	}
	if b := r.builtin("review"); len(b.Told) != 0 || len(b.Pending) != 2 {
		t.Fatalf("built-in = %+v", b)
	}
}

// The last delivery a built-in may make leaves nothing pending, so a part that waited for a watch
// neither goes out past Max nor holds an idle owner; a last delivery that fails keeps it.
func TestBuiltinWaitingPartDoesNotGoPastMax(t *testing.T) {
	for _, fail := range []bool{false, true} {
		r := newCoverRig(t)
		r.e.SyncBuiltins("ci", nil)
		r.e.SyncBuiltins("review", []BuiltinSpec{headSpec(1)})
		observe(r.e, ev(typeChecksFailed, "h1"), ev(typeReady, "h1"))
		r.c.add(time.Minute)
		w := r.watch(UntilDeadline, typeReady)
		r.src.err = errors.New("provider down") // ready waits for the watch
		r.sink.answer = Ready
		if fail {
			r.sink.injectErr = errors.New("pane gone")
		}
		r.tick()
		b := r.builtin("review")
		if fail {
			if len(b.Pending) != 2 || b.Sent != 0 {
				t.Fatalf("a failed last delivery lost what waited: %+v", b)
			}
			continue
		}
		if r.told() != "a:pr.checks.failed:h1" || len(b.Pending) != 0 {
			t.Fatalf("told %s, built-in %+v", r.told(), b)
		}
		r.e.Unsubscribe("a", w.ID)
		r.ticks(2)
		if r.told() != "a:pr.checks.failed:h1" {
			t.Fatalf("told past Max: %s", r.told())
		}
	}
}

// A change request the watch tells while the built-in holds one settles it in the watch's claim.
func TestBuiltinChangeRequestIsCoveredOnceTheWatchToldOne(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev("pr.review.changes_requested", "1"))
	r.c.add(time.Minute)
	r.watch(UntilDeadline, "pr.review.changes_requested")
	r.src.events = []Event{ev("pr.review.changes_requested", "777")}
	r.sink.answer = Ready
	r.ticks(3)
	if got := r.told(); got != "a:pr.review.changes_requested:777" {
		t.Fatalf("told = %s", got)
	}
	if b := r.builtin("review"); b.Told["pr.review.changes_requested"] != "1" {
		t.Fatalf("built-in = %+v", b)
	}
}

// The undo of a failed watch notice leaves alone a built-in whose record moved on meanwhile.
func TestBuiltinUndoKeepsARecordThatMovedOn(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.sink.answer = Ready
	r.sink.injectErr = errors.New("pane gone")
	r.sink.onInject = func() {
		r.sink.onInject = nil
		r.e.mu.Lock()
		r.e.state.Subs[r.e.subIndexLocked(BuiltinID("ci", bSubject))].Told[typeChecksFailed] = "h3"
		r.e.mu.Unlock()
	}
	r.tick()
	if b := r.builtin("ci"); b.Told[typeChecksFailed] != "h3" || len(b.Pending) != 0 {
		t.Fatalf("built-in = %+v", b)
	}
}

// A watch's notice that settled the built-in's change request in its claim leaves no tomb: the
// next change request, which that until-first watch no longer tells, is the built-in's to tell.
func TestBuiltinSettledByAWatchLeavesNoTombForTheNextState(t *testing.T) {
	r := newCoverRig(t)
	r.watch(UntilFirst, "pr.review.changes_requested")
	r.after("review", reviewSpec())
	observe(r.e, ev("pr.review.changes_requested", "1"))
	r.src.events = []Event{ev("pr.review.changes_requested", "777")}
	r.sink.answer = Ready
	r.ticks(2)
	observe(r.e, ev("pr.review.changes_requested", "2"))
	r.ticks(2)
	if got := r.told(); got != "a:pr.review.changes_requested:777,a:pr.review.changes_requested:2" {
		t.Fatalf("told = %s", got)
	}
}

// A watch's notice of a successful run on a head is no evidence that it told a later failure on
// that head: the built-in waits, and tells the failure once the watch ends without telling it.
func TestBuiltinIsNotCoveredByASuccessTheWatchTold(t *testing.T) {
	r := newCoverRig(t)
	w := r.watch(UntilDeadline, "pr.checks.completed")
	r.src.events = []Event{ev("pr.checks.completed", "h1:ok")}
	r.sink.answer = Ready
	r.tick()
	r.sink.answer = Wait
	failed := ev("pr.checks.completed", "h1:fp")
	failed.Failed = true
	r.src.events = []Event{failed} // a re-run fails; the owner is busy
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.ticks(2)
	r.e.Unsubscribe("a", w.ID)
	r.sink.answer = Ready
	r.ticks(2)
	if got := r.told(); got != "a:pr.checks.completed:h1:ok,a:pr.checks.failed:h1" {
		t.Fatalf("told = %s", got)
	}
}

// A watch that told a failure only as pr.checks.completed, before its built-in saw it, leaves a
// tomb for that head even when the built-in told another head just before.
func TestBuiltinTakesACompletedFailureFromATombAfterItsOwnNotice(t *testing.T) {
	r := newCoverRig(t)
	r.sink.answer = Ready
	observe(r.e, ev(typeChecksFailed, "h0"))
	r.tick()
	w := r.watch(UntilDeadline, "pr.checks.completed")
	failed := ev("pr.checks.completed", "h1:fp")
	failed.Failed = true
	r.src.events = []Event{failed}
	r.tick()
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.e.Unsubscribe("a", w.ID)
	r.ticks(2)
	if got := r.told(); got != "a:pr.checks.failed:h0,a:pr.checks.completed:h1:fp" {
		t.Fatalf("told = %s", got)
	}
}

// The undo of a failed watch notice gives the built-in back a failure only if no observation
// since the claim showed it gone.
func TestBuiltinUndoDoesNotReviveAFailureAnObservationEnded(t *testing.T) {
	for _, still := range []bool{false, true} {
		r := newCoverRig(t)
		observe(r.e, ev(typeChecksFailed, "h1"))
		r.c.add(time.Minute)
		w := r.watch(UntilDeadline, typeChecksFailed)
		r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
		r.sink.answer = Ready
		r.sink.injectErr = errors.New("pane gone")
		r.sink.onInject = func() {
			r.sink.onInject = nil
			if still {
				observe(r.e, ev(typeChecksFailed, "h1"))
			} else {
				observe(r.e) // h2 pushed, its checks run
			}
		}
		r.tick()
		r.e.Unsubscribe("a", w.ID)
		r.sink.injectErr = nil
		r.ticks(2)
		want := ""
		if still {
			want = "a:pr.checks.failed:h1"
		}
		if got := r.told(); got != want {
			t.Fatalf("still %v: told = %s", still, got)
		}
		if len(r.e.sights) != 0 {
			t.Fatalf("sights left: %v", r.e.sights)
		}
	}
}

// An owner that can take no notice at all, whose watch holds nothing, does not keep its
// built-in from falling back to the member.
func TestBuiltinThatWaitsFallsBackForAnUnreachableOwner(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeChecksFailed)
	r.src.err = errors.New("provider down")
	r.sink.answer = Unreachable
	r.sink.unreachable = map[string]bool{"a": true}
	r.tick()
	if got := strings.Join(r.sink.member, ","); got != "a:pr.checks.failed:h1" {
		t.Fatalf("member = %s, told %s", got, r.told())
	}
}

// A last delivery that fails keeps the part that waited, even when an observation during the
// delivery saw both parts again.
func TestBuiltinFailedLastDeliveryKeepsWhatAnObservationSawMeanwhile(t *testing.T) {
	r := newCoverRig(t)
	r.e.SyncBuiltins("ci", nil)
	r.e.SyncBuiltins("review", []BuiltinSpec{headSpec(1)})
	observe(r.e, ev(typeChecksFailed, "h1"), ev(typeReady, "h1"))
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeReady)
	r.src.err = errors.New("provider down")
	r.sink.answer = Ready
	r.sink.injectErr = errors.New("pane gone")
	r.sink.onInject = func() {
		r.sink.onInject = nil
		observe(r.e, ev(typeChecksFailed, "h1"), ev(typeReady, "h1"))
	}
	r.tick()
	if b := r.builtin("review"); len(b.Pending) != 2 || b.Sent != 0 {
		t.Fatalf("built-in = %+v", b)
	}
}

// A spent built-in that still holds a part (a stop right after its last delivery) does not count
// as something its session waits for.
func TestSpentBuiltinWithAPartLeftDoesNotHoldItsOwner(t *testing.T) {
	r := newCoverRig(t)
	r.e.SyncBuiltins("review", []BuiltinSpec{{Subject: bSubject, Owner: "a", Types: []string{"pr.review.changes_requested", typeThreads}, Combine: true, Max: 1}})
	observe(r.e, threads("1", 2))
	r.e.mu.Lock()
	r.e.state.Subs[r.e.subIndexLocked(BuiltinID("review", bSubject))].Sent = 1
	r.e.mu.Unlock()
	if w, _, ok := r.e.Wakers("a"); !ok || w != 0 {
		t.Fatalf("wakers = %d %v", w, ok)
	}
}

// A failed watch notice gives back the failure as the built-in's latest observation showed it,
// not as the claim settled it: the failed checks can change within one head.
func TestBuiltinUndoGivesBackTheLatestObservedState(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.sink.answer = Ready
	r.sink.injectErr = errors.New("pane gone")
	r.sink.onInject = func() {
		r.sink.onInject = nil
		later := ev(typeChecksFailed, "h1")
		later.Summary = "two checks failed"
		observe(r.e, later)
	}
	r.tick()
	if b := r.builtin("ci"); len(b.Pending) != 1 || b.Pending[0].Summary != "two checks failed" || len(b.Told) != 0 {
		t.Fatalf("built-in = %+v", b)
	}
}

// A change request a watch told earlier does not settle a new one the built-in holds: with the
// watch gone before it read the new one, the built-in tells it.
func TestBuiltinNewChangeRequestIsNotSettledByAnOlderOne(t *testing.T) {
	r := newCoverRig(t)
	w := r.watch(UntilDeadline, "pr.review.changes_requested")
	r.src.events = []Event{ev("pr.review.changes_requested", "777")}
	r.sink.answer = Ready
	r.tick()
	r.c.add(tombWindow)
	r.sink.answer = Wait
	r.src.err = errors.New("provider down")
	observe(r.e, ev("pr.review.changes_requested", "2"))
	r.ticks(2)
	r.e.Unsubscribe("a", w.ID)
	r.sink.answer = Ready
	r.ticks(2)
	if got := r.told(); got != "a:pr.review.changes_requested:777,a:pr.review.changes_requested:2" {
		t.Fatalf("told = %s", got)
	}
}

// An owner that can take no notice has its built-in go to the member even when its live watch
// told the same failure: the member was told nothing.
func TestBuiltinGoesToTheMemberOfAnUnreachableOwnerWhatsItsWatchTold(t *testing.T) {
	r := newCoverRig(t)
	r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.sink.answer = Ready
	r.tick()
	r.c.add(tombWindow)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.sink.answer = Unreachable
	r.sink.unreachable = map[string]bool{"a": true}
	r.tick()
	if got := strings.Join(r.sink.member, ","); got != "a:pr.checks.failed:h1" {
		t.Fatalf("member = %s", got)
	}
}

// A spent built-in that still holds a part tells nothing more, also once its route changes to
// the member, or its Max drops while its owner is asked.
func TestSpentBuiltinTellsNothingWhicheverRoute(t *testing.T) {
	for _, member := range []bool{true, false} {
		r := newCoverRig(t)
		spec := BuiltinSpec{Subject: bSubject, Owner: "a", Types: []string{"pr.review.changes_requested", typeThreads}, Combine: true, Max: 2}
		r.e.SyncBuiltins("review", []BuiltinSpec{spec})
		observe(r.e, threads("1", 2))
		r.e.mu.Lock()
		r.e.state.Subs[r.e.subIndexLocked(BuiltinID("review", bSubject))].Sent = 1
		r.e.mu.Unlock()
		spec.Max = 1
		if member {
			spec.Notify = NotifyMember
			r.e.SyncBuiltins("review", []BuiltinSpec{spec})
		} else {
			r.sink.onReady = func() {
				r.sink.onReady = nil
				r.e.SyncBuiltins("review", []BuiltinSpec{spec})
			}
		}
		r.sink.answer = Ready
		r.ticks(2)
		if r.told() != "" || len(r.sink.member) != 0 {
			t.Fatalf("member %v: told %s, member %v", member, r.told(), r.sink.member)
		}
	}
}

// The undo of a failed watch notice gives nothing back under a type its built-in no longer asks
// for.
func TestBuiltinUndoGivesNothingBackOfATypeNoLongerAsked(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.sink.answer = Ready
	r.sink.injectErr = errors.New("pane gone")
	r.sink.onInject = func() {
		r.sink.onInject = nil
		sp := ciSpec("a")
		sp.Types = []string{typeReady}
		r.e.SyncBuiltins("ci", []BuiltinSpec{sp})
	}
	r.tick()
	if b := r.builtin("ci"); len(b.Pending) != 0 {
		t.Fatalf("built-in = %+v", b)
	}
}

// A spent built-in of an owner that can take no notice takes no turn from another built-in of
// that owner that falls back to the member.
func TestSpentBuiltinDoesNotHoldBackAnotherFallback(t *testing.T) {
	src := &fakeSource{}
	sink := &fakeSink{answer: Unreachable, unreachable: map[string]bool{"a": true}}
	e, _, c := newTestEngine(src, sink)
	e.SyncBuiltins("review", []BuiltinSpec{{Subject: bSubject, Owner: "a", Types: []string{"pr.review.changes_requested", typeThreads}, Combine: true, Max: 1, Fallback: NotifyMember}})
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	observe(e, ev(typeChecksFailed, "h1"), threads("1", 2))
	e.mu.Lock()
	e.state.Subs[e.subIndexLocked(BuiltinID("review", bSubject))].Sent = 1
	e.mu.Unlock()
	c.add(time.Minute)
	e.Tick(context.Background())
	if got := strings.Join(sink.member, ","); got != "a:pr.checks.failed:h1" {
		t.Fatalf("member = %s", got)
	}
}

// A failed watch notice whose claim stood in for the built-in's record, while an observation let
// in the head told before, leaves that head told and not pending.
func TestBuiltinUndoDropsAToldStateAnObservationLetIn(t *testing.T) {
	r := newCoverRig(t)
	r.sink.answer = Ready
	observe(r.e, ev(typeChecksFailed, "h0"))
	r.tick()
	w := r.watch(UntilDeadline, typeChecksFailed)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.sink.injectErr = errors.New("pane gone")
	r.sink.onInject = func() {
		r.sink.onInject = nil
		observe(r.e, ev(typeChecksFailed, "h0")) // the head moved back
	}
	r.tick()
	r.e.Unsubscribe("a", w.ID)
	r.sink.injectErr = nil
	r.ticks(2)
	if got := r.told(); got != "a:pr.checks.failed:h0" {
		t.Fatalf("told = %s", got)
	}
}

// A watch that told a change request before tells a new one ahead of the built-in, within the
// window of the built-in's own last notice: that one is not told again once the watch ends, and
// the next one still is.
func TestBuiltinNewChangeRequestAWatchToldFirstIsToldOnce(t *testing.T) {
	r := newCoverRig(t)
	r.sink.answer = Ready
	w := r.watch(UntilDeadline, "pr.review.changes_requested")
	r.src.events = []Event{ev("pr.review.changes_requested", "700")}
	r.tick()
	// The tomb of 700 takes R0; the built-in tells the threads, so its last notice is recent.
	observe(r.e, ev("pr.review.changes_requested", "1"), threads("1", 2))
	r.tick()
	r.src.events = []Event{ev("pr.review.changes_requested", "701")}
	r.tick()
	observe(r.e, ev("pr.review.changes_requested", "2"), threads("1", 2))
	r.tick()
	r.e.Unsubscribe("a", w.ID)
	r.ticks(2)
	observe(r.e, ev("pr.review.changes_requested", "3"), threads("1", 2))
	r.ticks(2)
	want := "a:pr.review.changes_requested:700,a:pr.review.threads_unresolved:1,a:pr.review.changes_requested:701,a:pr.review.changes_requested:3"
	if got := r.told(); got != want {
		t.Fatalf("told = %s", got)
	}
}

// An owner that becomes unable to take notices between the tick's settling and its claims still
// has its built-in go to the member, though its watch told the failure.
func TestBuiltinGoesToTheMemberOfAnOwnerThatTurnsUnreachable(t *testing.T) {
	r := newCoverRig(t)
	r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.sink.answer = Ready
	r.tick()
	r.c.add(tombWindow)
	observe(r.e, ev(typeChecksFailed, "h1"))
	// Another owner's notice is asked about between the candidates and the claims.
	if _, err := r.e.Subscribe(context.Background(), Request{Owner: "b", Source: "fake", Ref: "o/r#2", Types: []string{"pr.checks.completed"}, Until: UntilDeadline}); err != nil {
		t.Fatal(err)
	}
	r.src.eventsFor = map[SubjectID][]Event{"fake:o/r#2": {{Source: "fake", Subject: "fake:o/r#2", Type: "pr.checks.completed", Version: "x:fp", Summary: "s"}}}
	r.sink.onReady = func() {
		r.sink.onReady = nil
		r.sink.answers = map[string]Readiness{"a": Unreachable}
		r.sink.unreachable = map[string]bool{"a": true}
	}
	r.tick()
	if got := strings.Join(r.sink.member, ","); got != "a:pr.checks.failed:h1" {
		t.Fatalf("member = %s", got)
	}
}

// A built-in with a member fallback is settled by what its owner's watch told at its claim,
// without asking the owner's readiness, which can start a stopped session.
func TestBuiltinSettledAtItsClaimAsksNoReadiness(t *testing.T) {
	r := newCoverRig(t)
	r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.sink.answer = Ready
	r.tick()
	r.c.add(tombWindow)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.sink.answer = Wait
	asked := r.sink.asked["a"]
	r.tick()
	if b := r.builtin("ci"); b.Told[typeChecksFailed] != "h1" || len(b.Pending) != 0 || r.sink.asked["a"] != asked {
		t.Fatalf("asked %d -> %d, built-in %+v", asked, r.sink.asked["a"], b)
	}
}

// A built-in with a member fallback whose owner is gone (Ready answers Gone; Unreachable does not
// say so) goes to nobody, though the owner's watch told it: only an owner that exists and can take
// no notice falls back to the member.
func TestBuiltinOfAGoneOwnerDoesNotGoToTheMember(t *testing.T) {
	r := newCoverRig(t)
	r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.sink.answer = Ready
	r.tick()
	r.c.add(tombWindow)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.sink.answer = Gone
	r.ticks(2)
	if len(r.sink.member) != 0 {
		t.Fatalf("member = %v", r.sink.member)
	}
}

// #5980, case 1: a deadline watch made after the built-in told R0 tells R1 as its first notice,
// within tombWindow of the built-in's notice and before the built-in's cache shows R1. No tomb is
// kept (it may be a late copy of R0), and the built-in takes R1 as told at its claim while the
// watch lives, by type: once the watch ends, R1 is not told again.
func TestBuiltinChangeRequestAWatchToldAsItsFirstNoticeIsToldOnce(t *testing.T) {
	r := newCoverRig(t)
	r.sink.answer = Ready
	observe(r.e, ev("pr.review.changes_requested", "1"))
	r.tick()
	observe(r.e) // R0 withdrawn
	w := r.watch(UntilDeadline, "pr.review.changes_requested")
	r.src.events = []Event{ev("pr.review.changes_requested", "701")}
	r.tick()
	observe(r.e, ev("pr.review.changes_requested", "2"))
	r.ticks(2)
	r.e.Unsubscribe("a", w.ID)
	r.ticks(2)
	if got := r.told(); got != "a:pr.review.changes_requested:1,a:pr.review.changes_requested:701" {
		t.Fatalf("told = %s", got)
	}
	if b := r.builtin("review"); b.Told["pr.review.changes_requested"] != "2" || len(b.Pending) != 0 {
		t.Fatalf("built-in = %+v", b)
	}
}

// #5980, case 2: a watch that told a change request before tells R1 and ends, within tombWindow of
// the built-in's notice of threads; the built-in's next read already shows another change request,
// R2 (R1 came and went between its reads). No tomb stands for R1 (it would take R2 by type), so R2
// is told.
func TestBuiltinChangeRequestAfterAWatchThatToldBeforeEndedIsTold(t *testing.T) {
	r := newCoverRig(t)
	r.sink.answer = Ready
	w := r.watch(UntilDeadline, "pr.review.changes_requested")
	r.src.events = []Event{ev("pr.review.changes_requested", "700")}
	r.tick()
	observe(r.e, ev("pr.review.changes_requested", "1"), threads("1", 2))
	// The tomb of 700 takes R0; the built-in tells the threads.
	r.tick()
	observe(r.e, threads("1", 2)) // R0 withdrawn
	r.src.events = []Event{ev("pr.review.changes_requested", "701")}
	r.tick()
	r.e.Unsubscribe("a", w.ID)
	observe(r.e, ev("pr.review.changes_requested", "2"), threads("1", 2)) // R1 withdrawn, R2 made
	r.ticks(2)
	want := "a:pr.review.changes_requested:700,a:" + typeThreads + ":1,a:pr.review.changes_requested:701,a:pr.review.changes_requested:2"
	if got := r.told(); got != want {
		t.Fatalf("told = %s", got)
	}
}

// A watch's notice of a change request the built-in also holds is claimed alone: a crash after the
// claim and before the injection, which loses the watch's notice, leaves the built-in owing it.
func TestBuiltinChangeRequestSurvivesACrashBeforeAWatchsInjection(t *testing.T) {
	r := newCoverRig(t)
	r.watch(UntilFirst, "pr.review.changes_requested")
	r.after("review", reviewSpec())
	observe(r.e, ev("pr.review.changes_requested", "1"))
	r.src.events = []Event{ev("pr.review.changes_requested", "777")}
	r.sink.answer = Ready
	st := r.e.store.(*memStore)
	var snap State
	r.sink.onInject = func() {
		r.sink.onInject = nil
		b, _ := json.Marshal(st.st) // what a restart finds: the claim, saved before the injection
		_ = json.Unmarshal(b, &snap)
	}
	r.tick()
	sink := &fakeSink{answer: Ready}
	again, _, c := newTestEngine(&fakeSource{err: errors.New("provider down")}, sink)
	c.t = r.c.now()
	again.store.(*memStore).st, again.store.(*memStore).saved = snap, 1
	for range 3 {
		c.add(time.Minute)
		again.Tick(context.Background())
	}
	if got := strings.Join(sink.told, ","); got != "a:pr.review.changes_requested:1" {
		t.Fatalf("told after the restart: %s", got)
	}
}

// Threads that rise while a watch's notice of them is injected, and that the built-in observes
// meanwhile, are matched against what the watch told once the injection succeeded: told once.
func TestBuiltinThreadsThatRiseDuringAWatchsInjectionAreToldOnce(t *testing.T) {
	r := newCoverRig(t)
	w := r.watch(UntilDeadline, typeThreads)
	r.after("review", reviewSpec())
	observe(r.e, threads("1", 2))
	r.src.events = []Event{threads("t9", 3)}
	r.sink.answer = Ready
	r.sink.onInject = func() {
		r.sink.onInject = nil
		observe(r.e, threads("2", 3))
	}
	r.tick()
	r.e.Unsubscribe("a", w.ID)
	r.ticks(2)
	if got := r.told(); got != "a:"+typeThreads+":t9" {
		t.Fatalf("told = %s", got)
	}
}
