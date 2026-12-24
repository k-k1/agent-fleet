package watch

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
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

// A watch's notice of a failure the built-in also holds is claimed alone: a crash after the claim
// and before the injection, which loses the watch's notice, leaves the built-in owing it.
func TestBuiltinFailureSurvivesACrashBeforeAWatchsInjection(t *testing.T) {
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
	if got := strings.Join(sink.told, ","); got != "a:pr.checks.failed:h1" {
		t.Fatalf("told after the restart: %s", got)
	}
}

// A watch's notice that could not be delivered leaves the built-in owing it: with the watch gone,
// the built-in tells it.
func TestBuiltinOwesWhatAFailedWatchNoticeDidNotTell(t *testing.T) {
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

// A change request the built-in holds while a watch selects the type is taken as told at the
// built-in's own claim, by type: the watch tells its own.
func TestBuiltinChangeRequestIsCoveredByAWatchOfTheType(t *testing.T) {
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

// A watch's notice injected before the built-in's own claim takes the change request the built-in
// holds as told, and leaves no tomb: the next change request, which that until-first watch no
// longer tells, is the built-in's to tell.
func TestBuiltinSettledByAWatchLeavesNoTombForTheNextState(t *testing.T) {
	r := newCoverRig(t)
	r.watch(UntilFirst, "pr.review.changes_requested")
	r.after("review", reviewSpec())
	observe(r.e, ev("pr.review.changes_requested", "1"))
	r.src.events = []Event{ev("pr.review.changes_requested", "777")}
	r.sink.answer = Ready
	r.ticks(2)
	observe(r.e) // R0 withdrawn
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

// A watch's notice that could not be delivered leaves the built-in with what its own observations
// showed meanwhile: a failure an observation since showed gone is not told.
func TestBuiltinFailedWatchNoticeLeavesWhatTheBuiltinObserved(t *testing.T) {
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

// A deadline watch's claim of a failure the built-in also holds, saved before a crash that kept it
// from being injected, does not settle the built-in while its owner is not ready: once the watch
// is gone, the built-in tells it.
func TestBuiltinFailureSurvivesACrashBeforeADeadlineWatchsInjection(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	w := r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.sink.answer = Ready
	st := r.e.store.(*memStore)
	var snap State
	r.sink.onInject = func() {
		r.sink.onInject = nil
		b, _ := json.Marshal(st.st) // what a restart finds: the claim, saved before the injection
		_ = json.Unmarshal(b, &snap)
	}
	r.tick()
	sink := &fakeSink{answer: Wait} // a restarted session is not ready at once
	again, _, c := newTestEngine(&fakeSource{err: errors.New("provider down")}, sink)
	c.t = r.c.now()
	again.store.(*memStore).st, again.store.(*memStore).saved = snap, 1
	for range 3 {
		c.add(time.Minute)
		again.Tick(context.Background())
	}
	again.Unsubscribe("a", w.ID)
	sink.answer = Ready
	for range 2 {
		c.add(time.Minute)
		again.Tick(context.Background())
	}
	if got := strings.Join(sink.told, ","); got != "a:pr.checks.failed:h1" {
		t.Fatalf("told after the restart: %s", got)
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

// A head that moves back to one the built-in told while a watch's notice of the new head is
// injected is not told again: the built-in's record is not touched until the injection succeeded.
func TestBuiltinHeadToldBeforeIsNotToldAgainAfterAWatchsNotice(t *testing.T) {
	r := newCoverRig(t)
	r.sink.answer = Ready
	observe(r.e, ev(typeChecksFailed, "h0"))
	r.tick()
	w := r.watch(UntilFirst, typeChecksFailed)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.sink.onInject = func() {
		r.sink.onInject = nil
		observe(r.e, ev(typeChecksFailed, "h0")) // the head moved back
	}
	r.tick()
	r.e.Unsubscribe("a", w.ID)
	r.ticks(2)
	if got := r.told(); got != "a:pr.checks.failed:h0,a:pr.checks.failed:h1:fp" {
		t.Fatalf("told = %s", got)
	}
}

// A failure a watch told under pr.checks.completed covers the built-in's failure of that head,
// though the built-in sees it only after the tomb lapsed: it is not told again once the watch ends.
func TestBuiltinIsCoveredByAFailedRunTheWatchTold(t *testing.T) {
	r := newCoverRig(t)
	w := r.watch(UntilDeadline, typeChecksCompleted)
	done := ev(typeChecksCompleted, "h1:fp")
	done.Failed = true
	r.src.events = []Event{done}
	r.sink.answer = Ready
	r.tick()
	r.c.add(tombWindow)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.ticks(2)
	r.e.Unsubscribe("a", w.ID)
	r.ticks(2)
	if got := r.told(); got != "a:pr.checks.completed:h1:fp" {
		t.Fatalf("told = %s", got)
	}
}

// A successful run a watch told is no evidence for a failure on that head the built-in holds,
// also while the owner is ready: the built-in waits for the watch, and tells the failure once the
// watch ends without reading it.
func TestBuiltinIsNotCoveredByASuccessTheWatchToldWhileItsOwnerIsReady(t *testing.T) {
	r := newCoverRig(t)
	w := r.watch(UntilDeadline, typeChecksCompleted)
	r.src.events = []Event{ev(typeChecksCompleted, "h1:ok")}
	r.sink.answer = Ready
	r.tick()
	r.src.err = errors.New("provider down") // the re-run's failure is not read
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.ticks(2)
	r.e.Unsubscribe("a", w.ID)
	r.ticks(2)
	if got := r.told(); got != "a:pr.checks.completed:h1:ok,a:pr.checks.failed:h1" {
		t.Fatalf("told = %s", got)
	}
}

// A watch saved by an earlier agent, which told a run under pr.checks.completed and kept no record
// of its failure, covers the built-in's failure of that head once a read shows the run it told
// failed; a run it told that succeeded covers nothing.
func TestBuiltinIsCoveredByAFailedRunASavedWatchTold(t *testing.T) {
	for _, failed := range []bool{true, false} {
		r := newCoverRig(t)
		r.sink.answer = Ready
		w := r.watch(UntilDeadline, typeChecksCompleted)
		run := ev(typeChecksCompleted, "h1:ok")
		if failed {
			run = ev(typeChecksCompleted, "h1:fp")
			run.Failed = true
		}
		r.savedTold(w.ID, run.Version)
		r.src.events = []Event{run}
		r.tick()
		observe(r.e, ev(typeChecksFailed, "h1"))
		r.ticks(2)
		r.e.Unsubscribe("a", w.ID)
		r.ticks(2)
		want := ""
		if !failed {
			want = "a:pr.checks.failed:h1"
		}
		if got := r.told(); got != want {
			t.Fatalf("failed %v: told = %s", failed, got)
		}
	}
}

// #5983: while no read has shown the result of the run such a watch told, the built-in keeps the
// cover by type. The watch's first read after the upgrade fails, the built-in's claim takes the
// failure as told in the same tick, and the watch is unwatched before the read is retried: the
// failure the watch may have told is not told again.
func TestBuiltinKeepsTheCoverByTypeUntilASavedRunIsRead(t *testing.T) {
	r := newCoverRig(t)
	w := r.watch(UntilDeadline, typeChecksCompleted)
	run := ev(typeChecksCompleted, "h1:fp")
	run.Failed = true
	r.savedTold(w.ID, run.Version)
	r.src.events = []Event{run}
	r.src.err = errors.New("provider down")
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.sink.answer = Ready
	polls := r.src.polls
	r.tick()
	if n := r.src.polls - polls; n != 1 {
		t.Fatalf("reads in the tick = %d, want the first one only", n)
	}
	if b := r.builtin("ci"); len(b.Pending) != 0 || b.Told[typeChecksFailed] != "h1" {
		t.Fatalf("built-in after its claim: pending %v, told %v", b.Pending, b.Told)
	}
	r.e.Unsubscribe("a", w.ID)
	r.src.err = nil
	r.ticks(3)
	if got := r.told(); got != "" {
		t.Fatalf("told = %s", got)
	}
}

// savedTold makes watch id look saved by an agent before RunSeen: it told the run of version v
// under pr.checks.completed, and nothing says whether that run failed.
func (r *coverRig) savedTold(id, v string) {
	i := r.e.subIndexLocked(id)
	r.e.state.Subs[i].Told = map[string]string{typeChecksCompleted: v}
	r.e.state.Subs[i].RunSeen = ""
}

// A run this agent claimed under pr.checks.completed is seen at its claim: after a crash before
// that notice's injection, a read of the same run does not take the failure as told, and the
// built-in tells it once the watch ends.
func TestBuiltinOwesACompletedFailureLostToACrashBeforeTheWatchsInjection(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	w := r.watch(UntilDeadline, typeChecksCompleted)
	run := ev(typeChecksCompleted, "h1:fp")
	run.Failed = true
	r.src.events = []Event{run}
	r.sink.answer = Ready
	st := r.e.store.(*memStore)
	var snap State
	r.sink.onInject = func() {
		r.sink.onInject = nil
		b, _ := json.Marshal(st.st) // what a restart finds: the claim, saved before the injection
		_ = json.Unmarshal(b, &snap)
	}
	r.tick()
	sink := &fakeSink{answer: Ready} // the built-in's claim is where a cover is taken as told
	again, _, c := newTestEngine(&fakeSource{events: []Event{run}}, sink)
	c.t = r.c.now()
	again.store.(*memStore).st, again.store.(*memStore).saved = snap, 1
	for range 3 {
		c.add(time.Minute)
		again.Tick(context.Background())
	}
	if len(sink.told) != 0 {
		t.Fatalf("told while the watch lives: %v", sink.told)
	}
	again.Unsubscribe("a", w.ID)
	for range 2 {
		c.add(time.Minute)
		again.Tick(context.Background())
	}
	if got := strings.Join(sink.told, ","); got != "a:pr.checks.failed:h1" {
		t.Fatalf("told after the restart: %s", got)
	}
}

// A watch notice of a failed run that could not be delivered gives the run the watch told before
// it back its seen result: a success it told is no evidence while the watch retries, and the
// built-in tells the failure once the watch ends.
func TestBuiltinFailedCompletedNoticeKeepsTheSeenRunBeforeIt(t *testing.T) {
	r := newCoverRig(t)
	w := r.watch(UntilDeadline, typeChecksCompleted)
	r.src.events = []Event{ev(typeChecksCompleted, "h1:ok")}
	r.sink.answer = Ready
	r.tick()
	run := ev(typeChecksCompleted, "h1:fp")
	run.Failed = true
	r.src.events = []Event{run}
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.sink.injectErr = errors.New("pane gone")
	r.ticks(3)
	r.e.Unsubscribe("a", w.ID)
	r.sink.injectErr = nil
	r.tick()
	if got := r.told(); got != "a:pr.checks.completed:h1:ok,a:pr.checks.failed:h1" {
		t.Fatalf("told = %s", got)
	}
}

// RunSeen is bookkeeping for built-ins: neither list_watches nor the answer to a repeated watch
// call carries it.
func TestWatchAnswersDoNotCarryTheSeenRun(t *testing.T) {
	r := newCoverRig(t)
	r.watch(UntilDeadline, typeChecksCompleted)
	r.src.events = []Event{ev(typeChecksCompleted, "h1:ok")}
	r.sink.answer = Ready
	r.tick()
	if got := r.told(); got != "a:pr.checks.completed:h1:ok" {
		t.Fatalf("told = %s", got)
	}
	l := r.e.List("a")
	if len(l) != 1 || l[0].RunSeen != "" {
		t.Fatalf("listed = %+v", l)
	}
	if again := r.watch(UntilDeadline, typeChecksCompleted); !again.Existing || again.RunSeen != "" {
		t.Fatalf("repeated watch = %+v", again)
	}
}

// takenForASavedRun is the rig after its built-in took a failure of h1 on the strength of a saved
// watch whose reads fail: the watch told the run of version v, and nothing showed its result.
func takenForASavedRun(t *testing.T, v string) (*coverRig, Subscription) {
	t.Helper()
	r := newCoverRig(t)
	w := r.watch(UntilDeadline, typeChecksCompleted)
	r.savedTold(w.ID, v)
	r.src.err = errors.New("provider down")
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.sink.answer = Ready
	r.tick()
	if b := r.builtin("ci"); b.Told[typeChecksFailed] != "h1" || b.SavedCover == nil {
		t.Fatalf("built-in after its claim: %+v", b)
	}
	return r, w
}

// reads makes the next tick's read due now and answering events.
func (r *coverRig) reads(events ...Event) {
	r.src.err = nil
	r.src.events = events
	r.e.mu.Lock()
	r.e.state.Subjects[bSubject] = SubjectState{}
	r.e.mu.Unlock()
	r.tick()
}

// #5985: what the built-in took for a saved run is given back once a read shows that run passed,
// so a later re-run's failure on the head is told once the watch ends without reading it. A run
// shown failed keeps it. The record on disk carries the difference across a restart.
func TestBuiltinGivesBackWhatItTookForASavedRunThatPassed(t *testing.T) {
	for _, failed := range []bool{false, true} {
		for _, restart := range []bool{false, true} {
			run := ev(typeChecksCompleted, "h1:ok")
			if failed {
				run = ev(typeChecksCompleted, "h1:fp")
				run.Failed = true
			}
			r, w := takenForASavedRun(t, run.Version)
			if restart {
				b, err := json.Marshal(r.e.store.(*memStore).st)
				if err != nil {
					t.Fatal(err)
				}
				var snap State
				if err := json.Unmarshal(b, &snap); err != nil {
					t.Fatal(err)
				}
				again, _, c := newTestEngine(r.src, r.sink)
				c.t = r.c.now()
				again.store.(*memStore).st, again.store.(*memStore).saved = snap, 1
				r.e, r.c = again, c
				r.e.List("a") // load the stored state
			}
			r.reads(run)
			if b := r.builtin("ci"); b.SavedCover != nil || (b.Told[typeChecksFailed] == "h1") != failed {
				t.Fatalf("failed %v restart %v: built-in = %+v", failed, restart, b)
			}
			r.src.err = errors.New("provider down") // the re-run's failure is not read
			observe(r.e, ev(typeChecksFailed, "h1"))
			r.ticks(2)
			if got := r.told(); got != "" {
				t.Fatalf("failed %v restart %v: told while the watch lives: %s", failed, restart, got)
			}
			r.e.Unsubscribe("a", w.ID)
			r.ticks(2)
			want := "a:pr.checks.failed:h1"
			if failed {
				want = ""
			}
			if got := r.told(); got != want {
				t.Fatalf("failed %v restart %v: told = %s", failed, restart, got)
			}
		}
	}
}

// Giving back leaves the built-in's earlier record: a head it told itself is not told again.
func TestBuiltinGivingBackKeepsTheHeadItToldBefore(t *testing.T) {
	r := newCoverRig(t)
	r.sink.answer = Ready
	observe(r.e, ev(typeChecksFailed, "h0"))
	r.tick()
	w := r.watch(UntilDeadline, typeChecksCompleted)
	r.savedTold(w.ID, "h1:ok")
	r.src.err = errors.New("provider down")
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.tick()
	r.reads(ev(typeChecksCompleted, "h1:ok"))
	if b := r.builtin("ci"); b.Told[typeChecksFailed] != "h0" {
		t.Fatalf("built-in = %+v", b)
	}
}

// A retired built-in gives back too: it comes back without the record.
func TestRetiredBuiltinGivesBackWhatItTookForASavedRun(t *testing.T) {
	r, _ := takenForASavedRun(t, "h1:ok")
	r.e.SyncBuiltins("ci", nil)
	r.reads(ev(typeChecksCompleted, "h1:ok"))
	if b := r.builtin("ci"); b.SavedCover != nil || b.Told[typeChecksFailed] != "" {
		t.Fatalf("built-in = %+v", b)
	}
}

// With two saved watches, the record stands until the runs both told are read: one of them may be
// the failure. It goes back once both passed, and stays if the second one failed.
func TestBuiltinKeepsWhatItTookWhileAnotherSavedRunIsUnread(t *testing.T) {
	for _, failed := range []bool{false, true} {
		r := newCoverRig(t)
		w := r.watch(UntilDeadline, typeChecksCompleted)
		x := r.watch(UntilDeadline, typeChecksCompleted, typeReady)
		second := ev(typeChecksCompleted, "h1:again")
		second.Failed = failed
		r.savedTold(w.ID, "h1:ok")
		r.savedTold(x.ID, second.Version)
		r.src.err = errors.New("provider down")
		observe(r.e, ev(typeChecksFailed, "h1"))
		r.sink.answer = Ready
		r.tick()
		r.sink.answer = Wait // a watch that claimed a newer run would no longer show its saved one
		r.reads(ev(typeChecksCompleted, "h1:ok"))
		if b := r.builtin("ci"); b.Told[typeChecksFailed] != "h1" || b.SavedCover == nil {
			t.Fatalf("failed %v, after one run passed: %+v", failed, b)
		}
		r.reads(second)
		if b := r.builtin("ci"); b.SavedCover != nil || (b.Told[typeChecksFailed] == "h1") != failed {
			t.Fatalf("failed %v, after both runs were read: %+v", failed, b)
		}
	}
}

// A second head taken for a saved run, before the first one's was read, still goes back to the
// record the built-in had of its own.
func TestBuiltinGivesBackToItsOwnRecordAfterTwoSavedCovers(t *testing.T) {
	r := newCoverRig(t)
	r.sink.answer = Ready
	observe(r.e, ev(typeChecksFailed, "h0"))
	r.tick()
	w := r.watch(UntilDeadline, typeChecksCompleted)
	x := r.watch(UntilDeadline, typeChecksCompleted, typeReady)
	r.savedTold(w.ID, "h1:ok")
	r.savedTold(x.ID, "h2:ok")
	r.src.err = errors.New("provider down")
	for _, head := range []string{"h1", "h2"} {
		observe(r.e, ev(typeChecksFailed, head))
		r.tick()
		if b := r.builtin("ci"); b.SavedCover == nil || b.SavedCover.Head != head {
			t.Fatalf("%s not taken for the saved run: %+v", head, b)
		}
	}
	r.reads(ev(typeChecksCompleted, "h2:ok"))
	if b := r.builtin("ci"); b.Told[typeChecksFailed] != "h0" {
		t.Fatalf("built-in = %+v", b)
	}
}

// A head the built-in went on to tell itself is its own record, also when that is the one it had
// taken for a saved run: the run read as passed afterwards takes nothing back.
func TestBuiltinKeepsAHeadItToldItselfAfterASavedCover(t *testing.T) {
	r, _ := takenForASavedRun(t, "h1:ok")
	r.e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("b")}) // a holder with no watch
	for _, head := range []string{"h2", "h1"} {
		observe(r.e, ev(typeChecksFailed, head))
		r.tick()
	}
	if got := r.told(); got != "b:pr.checks.failed:h2,b:pr.checks.failed:h1" {
		t.Fatalf("told = %s", got)
	}
	r.reads(ev(typeChecksCompleted, "h1:ok"))
	if b := r.builtin("ci"); b.Told[typeChecksFailed] != "h1" {
		t.Fatalf("built-in = %+v", b)
	}
}

// A watch's notice of the head's failure makes the taken record the built-in's own: a saved run
// read as passed afterwards takes nothing back, also when the built-in was retired or held by
// another session at the time of the notice.
func TestBuiltinKeepsWhatAWatchsNoticeToldAfterASavedCover(t *testing.T) {
	for _, moved := range []string{"", "retired", "other owner"} {
		r, _ := takenForASavedRun(t, "h1:ok")
		switch moved {
		case "retired":
			r.e.SyncBuiltins("ci", nil)
		case "other owner":
			r.e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("b")})
		}
		r.watch(UntilDeadline, typeChecksFailed)
		r.reads(ev(typeChecksFailed, "h1:fp"))
		if got := r.told(); got != "a:pr.checks.failed:h1:fp" {
			t.Fatalf("%q: told = %s", moved, got)
		}
		r.reads(ev(typeChecksCompleted, "h1:ok"))
		if b := r.builtin("ci"); b.Told[typeChecksFailed] != "h1" || b.SavedCover != nil {
			t.Fatalf("%q: built-in = %+v", moved, b)
		}
	}
}

// A watch that told the failure itself covers it outright, whatever another saved watch leaves
// unread: that saved run reading as passed takes nothing back.
func TestBuiltinToldByAWatchIsNotTakenForASavedRun(t *testing.T) {
	r := newCoverRig(t)
	w := r.watch(UntilDeadline, typeChecksCompleted)
	r.savedTold(w.ID, "h1:ok")
	r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.sink.answer = Ready
	r.tick()
	r.c.add(tombWindow)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.reads()
	if b := r.builtin("ci"); b.Told[typeChecksFailed] != "h1" || b.SavedCover != nil {
		t.Fatalf("built-in = %+v", b)
	}
}

// A delivery of a newer head that fails restores the taken record as one that can still be given
// back.
func TestBuiltinFailedDeliveryRestoresTheSavedCover(t *testing.T) {
	r, _ := takenForASavedRun(t, "h1:ok")
	r.e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("b")})
	observe(r.e, ev(typeChecksFailed, "h2"))
	r.sink.injectErr = errors.New("pane gone")
	r.tick()
	if b := r.builtin("ci"); b.Told[typeChecksFailed] != "h1" || b.SavedCover == nil {
		t.Fatalf("after the failed delivery: %+v", b)
	}
	r.reads(ev(typeChecksCompleted, "h1:ok"))
	if b := r.builtin("ci"); b.Told[typeChecksFailed] != "" {
		t.Fatalf("after the run passed: %+v", b)
	}
}

// A head only taken for a saved run is not remembered: the run may have passed. Replaced before
// any read showed it, it is told when it returns.
func TestBuiltinDoesNotRememberAHeadItOnlyTookForASavedRun(t *testing.T) {
	r, w := takenForASavedRun(t, "h1:ok")
	r.e.Unsubscribe("a", w.ID)
	observe(r.e, ev(typeChecksFailed, "h2"))
	r.tick()
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.tick()
	if got := r.told(); got != "a:pr.checks.failed:h2,a:pr.checks.failed:h1" {
		t.Fatalf("told = %s", got)
	}
}

// A remembered head seen while another rests on unread runs does not decide that cover. The
// covered head, back again, is told once no watch is left to read its run, and stays quiet when
// the run was read as failed meanwhile.
func TestBuiltinSavedCoverAfterAMomentOnAToldHead(t *testing.T) {
	for _, read := range []bool{false, true} {
		r := newCoverRig(t)
		r.sink.answer = Ready
		observe(r.e, ev(typeChecksFailed, "h1"))
		r.tick()
		w := r.watch(UntilDeadline, typeChecksCompleted)
		r.savedTold(w.ID, "h2:fp")
		r.src.err = errors.New("provider down")
		observe(r.e, ev(typeChecksFailed, "h2"))
		r.tick()
		r.sink.answer = Wait
		observe(r.e, ev(typeChecksFailed, "h1"))
		// Saved at once: a restart must not forget that the head went away.
		if st, _ := r.e.store.Load(); !slices.ContainsFunc(st.Subs, func(s Subscription) bool { return s.SavedCover != nil && s.SavedCover.Left }) {
			t.Fatalf("the mark was not saved")
		}
		observe(r.e, ev(typeChecksFailed, "h2")) // the watch may still read the run
		r.sink.answer = Ready
		r.tick()
		if read {
			run := ev(typeChecksCompleted, "h2:fp")
			run.Failed = true
			r.reads(run)
		}
		r.e.Unsubscribe("a", w.ID)
		observe(r.e, ev(typeChecksFailed, "h2"))
		r.tick()
		want := "a:pr.checks.failed:h1,a:pr.checks.failed:h2"
		if read {
			want = "a:pr.checks.failed:h1"
		}
		if got := r.told(); got != want {
			t.Fatalf("read %v: told = %s", read, got)
		}
	}
}

// A head a watch's injected notice told is remembered, whether the built-in held it then or saw
// it afterwards.
func TestBuiltinRemembersWhatAWatchTold(t *testing.T) {
	for _, via := range []string{"unseen", "pending"} {
		r := newCoverRig(t)
		w := r.watch(UntilDeadline, typeChecksFailed)
		if via == "pending" {
			r.after("ci", ciSpec("a"))
			observe(r.e, ev(typeChecksFailed, "h1"))
		}
		r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
		r.sink.answer = Ready
		r.tick()
		if via == "unseen" {
			observe(r.e, ev(typeChecksFailed, "h1"))
		}
		r.e.Unsubscribe("a", w.ID)
		if got := r.builtin("ci").ToldHeads[typeChecksFailed]; !slices.Equal(got, []string{"h1"}) {
			t.Fatalf("via %s: told heads = %v", via, got)
		}
	}
}

// A watch telling a remembered head again keeps it among the recent ones.
func TestBuiltinHeadAWatchToldAgainStaysRemembered(t *testing.T) {
	r := newCoverRig(t)
	r.sink.answer = Ready
	for i := range toldHeads {
		observe(r.e, ev(typeChecksFailed, "h"+strconv.Itoa(i)))
		r.tick()
	}
	w := r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h0:fp")}
	r.tick()
	r.e.Unsubscribe("a", w.ID)
	r.src.events = nil
	observe(r.e, ev(typeChecksFailed, "new"))
	r.tick()
	r.c.add(tombWindow)
	n := len(r.sink.told)
	observe(r.e, ev(typeChecksFailed, "h0"))
	r.tick()
	if len(r.sink.told) != n {
		t.Fatalf("told again: %v", r.sink.told[n:])
	}
}

// An until-deadline watch keeps its Told though a crash lost the notice: the built-in takes that
// head as covered while the watch lives, but does not remember it, and tells it when it returns.
func TestBuiltinDoesNotRememberAWatchClaimLostToACrash(t *testing.T) {
	r := newCoverRig(t)
	w := r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.sink.answer = Ready
	var disk []byte
	r.sink.onInject = func() {
		s, _ := r.e.store.Load()
		disk, _ = json.Marshal(s)
	}
	r.tick()
	var snap State
	if err := json.Unmarshal(disk, &snap); err != nil {
		t.Fatal(err)
	}
	sink := &fakeSink{answer: Ready}
	e, st, c := newTestEngine(&fakeSource{types: r.src.types}, sink)
	c.t = r.c.now()
	st.st, st.saved = snap, 1
	feed := feeder(c, typeChecksFailed)
	feed(e, "h1")
	e.Unsubscribe("a", w.ID)
	feed(e, "h2")
	feed(e, "h1")
	if got := strings.Join(sink.told, ","); got != "a:pr.checks.failed:h2,a:pr.checks.failed:h1" {
		t.Fatalf("told = %s", got)
	}
}

// A saved run read as failed keeps the built-in's record of the head, but is no evidence that the
// earlier agent's claim was injected.
func TestBuiltinDoesNotRememberASavedRunReadAsFailed(t *testing.T) {
	r, _ := takenForASavedRun(t, "h1:fp")
	run := ev(typeChecksCompleted, "h1:fp")
	run.Failed = true
	r.reads(run)
	if b := r.builtin("ci"); b.Told[typeChecksFailed] != "h1" || len(b.ToldHeads[typeChecksFailed]) != 0 {
		t.Fatalf("built-in = %+v", b)
	}
}

// A head a watch covered at the built-in's claim is not remembered, but a remembered head seen for
// a moment does not replace it: it is not told again while the owner was busy both times.
func TestBuiltinCoveredHeadSurvivesAMomentOnARememberedOne(t *testing.T) {
	r := newCoverRig(t)
	r.sink.answer = Ready
	observe(r.e, ev(typeChecksFailed, "h0"))
	r.tick()
	w := r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.tick()
	r.c.add(tombWindow)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.tick()
	r.e.Unsubscribe("a", w.ID)
	r.sink.answer = Wait
	observe(r.e, ev(typeChecksFailed, "h0"))
	r.tick()
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.sink.answer = Ready
	r.tick()
	if got := r.told(); got != "a:pr.checks.failed:h0,a:pr.checks.failed:h1:fp" {
		t.Fatalf("told = %s", got)
	}
}

// A watch's notice that settles a cover on unread runs makes the head a remembered one.
func TestBuiltinRemembersASavedCoverAWatchThenTold(t *testing.T) {
	r, _ := takenForASavedRun(t, "h1:ok")
	r.e.mu.Lock()
	r.e.noteUserDeliveryLocked("a", []Event{ev(typeChecksFailed, "h1:fp")}, r.e.now())
	r.e.mu.Unlock()
	if got := r.builtin("ci").ToldHeads[typeChecksFailed]; !slices.Equal(got, []string{"h1"}) {
		t.Fatalf("told heads = %v", got)
	}
}
