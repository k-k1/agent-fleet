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
// by a fake source answering every minute.
type coverRig struct {
	t    *testing.T
	src  *fakeSource
	sink *fakeSink
	e    *Engine
	c    *clock
}

func newCoverRig(t *testing.T) *coverRig {
	src := &fakeSource{hint: Hint{After: time.Minute}, types: []string{
		"pr.checks.completed", "pr.checks.failing", "pr.checks.failed", "pr.review.changes_requested", typeThreads,
	}}
	sink := &fakeSink{answer: Wait}
	e, _, c := newTestEngine(src, sink)
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	e.SyncBuiltins("review", []BuiltinSpec{{Subject: bSubject, Owner: "a", Types: []string{"pr.review.changes_requested", typeThreads}, Combine: true}})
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

func (r *coverRig) builtin(purpose string) Subscription {
	r.e.mu.Lock()
	defer r.e.mu.Unlock()
	return cloneSub(r.e.state.Subs[r.e.subIndexLocked(BuiltinID(purpose, bSubject))])
}

func (r *coverRig) told() string { return strings.Join(r.sink.told, ",") }

// threads is a threads event of count threads.
func threads(version string, count int) Event {
	e := ev(typeThreads, version)
	e.Count = count
	return e
}

// The case of #5924: the session makes a watch while its built-in holds a failure on h1, and the
// head moves before the watch's first read. That read shows h2, so the watch will never tell h1,
// and the built-in does.
func TestBuiltinTellsWhatAWatchMadeLaterReadPast(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h2:fp")}
	r.sink.answer = Ready
	r.tick()
	r.tick()
	if got := r.told(); got != "a:pr.checks.failed:h1,a:pr.checks.failed:h2:fp" {
		t.Fatalf("told = %s", got)
	}
}

// Until the watch's first read the built-in neither tells nor takes it as told; when that read
// shows the same failure, the watch alone tells it, and an until-first watch ends on it.
func TestBuiltinWaitsForTheWatchsFirstReadAndLetsItTellTheSameFailure(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	r.watch(UntilFirst, typeChecksFailed)
	r.sink.answer = Ready
	r.src.err = errors.New("provider down")
	r.tick()
	if b := r.builtin("ci"); r.told() != "" || len(b.Pending) != 1 || b.Told[typeChecksFailed] != "" {
		t.Fatalf("before the watch read: told %s, built-in %+v", r.told(), b)
	}
	r.src.err = nil
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.e.mu.Lock()
	r.e.state.Subjects[bSubject] = SubjectState{} // the retry is due now
	r.e.mu.Unlock()
	for range 3 {
		r.tick()
	}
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

// A watch saved before Seen existed, with the same failure already matched, still covers the
// built-in: one notice after an upgrade.
func TestBuiltinIsCoveredByAPendingEventOfAWatchFromBeforeSeen(t *testing.T) {
	r := newCoverRig(t)
	w := r.watch(UntilDeadline, typeChecksFailed)
	r.e.mu.Lock()
	i := r.e.subIndexLocked(w.ID)
	r.e.state.Subs[i].Pending = []Event{ev(typeChecksFailed, "h1:fp")}
	r.e.state.Subs[i].Seen = nil
	r.e.state.Subjects[bSubject] = SubjectState{NextPoll: r.c.now().Add(time.Hour)}
	r.e.mu.Unlock()
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.sink.answer = Ready
	for range 3 {
		r.tick()
	}
	if got := r.told(); got != "a:pr.checks.failed:h1:fp" {
		t.Fatalf("told = %s", got)
	}
	if b := r.builtin("ci"); b.Told[typeChecksFailed] != "h1" || len(b.Pending) != 0 {
		t.Fatalf("built-in = %+v", b)
	}
}

// The built-in dates a state from when it first saw it: observing it again (its cache trails the
// watch) does not move it past the watch's read.
func TestBuiltinDatesAStateFromItsFirstSight(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h2:fp")}
	r.tick() // the watch reads h2; the owner is busy
	r.c.add(time.Minute)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.sink.answer = Ready
	r.e.mu.Lock()
	r.e.state.Subjects[bSubject] = SubjectState{NextPoll: r.c.now().Add(time.Hour)}
	r.e.mu.Unlock()
	r.tick()
	if got := r.told(); got != "a:pr.checks.failed:h1" {
		t.Fatalf("told = %s", got)
	}
}

// A read that could not observe the threads (the threads call failed) is no sight of them: the
// review built-in keeps waiting until a read that did.
func TestBuiltinTreatsAPartialReadAsNoSightOfTheUnreadType(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, threads("1", 2))
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeThreads)
	r.sink.answer = Ready
	r.src.hint = Hint{After: time.Minute, Unread: []string{typeThreads}}
	r.tick()
	if r.told() != "" {
		t.Fatalf("told after a partial read: %s", r.told())
	}
	r.src.hint = Hint{After: time.Minute}
	r.src.events = []Event{threads("0.2", 2)}
	for range 3 {
		r.tick()
	}
	if got := r.told(); got != "a:pr.review.threads_unresolved:0.2" {
		t.Fatalf("told = %s", got)
	}
}

// A read that was already on its way when the watch was made was not made for it: it shows the
// watch nothing, and the built-in keeps waiting.
func TestBuiltinIgnoresAReadThatBeganBeforeTheWatch(t *testing.T) {
	r := newCoverRig(t)
	if _, err := r.e.Subscribe(context.Background(), Request{Owner: "z", Source: "fake", Ref: "o/r#1", Types: []string{typeChecksFailed}, Until: UntilDeadline}); err != nil {
		t.Fatal(err)
	}
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.sink.answer = Ready
	r.c.add(time.Minute)
	r.src.onPoll = func() {
		r.src.onPoll = nil
		r.watch(UntilDeadline, typeChecksFailed) // at the very instant the read began
	}
	r.tick()
	if r.told() != "" {
		t.Fatalf("told on a read that began before the watch: %s", r.told())
	}
}

// A source that answers from a cache older than the built-in's sight shows nothing newer.
func TestBuiltinIgnoresACachedAnswerOlderThanItsSight(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	o := r.c.now()
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeChecksFailed)
	r.sink.answer = Ready
	r.src.hint = Hint{After: time.Minute, View: &SubjectView{State: ViewOpen, ReadAt: o.Add(-time.Minute)}}
	r.tick()
	if r.told() != "" {
		t.Fatalf("told on an answer read before the built-in saw the failure: %s", r.told())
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

// A change request the watch's read showed after the built-in saw it covers the built-in; the
// built-in's own episode count and the watch's review ID are not compared.
func TestBuiltinChangeRequestIsCoveredByTheWatchsLaterSight(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev("pr.review.changes_requested", "1"))
	r.c.add(time.Minute)
	w := r.watch(UntilDeadline, "pr.review.changes_requested")
	r.src.events = []Event{ev("pr.review.changes_requested", "777")}
	r.sink.answer = Ready
	for range 3 {
		r.tick()
	}
	if got := r.told(); got != "a:pr.review.changes_requested:777" {
		t.Fatalf("told = %s", got)
	}
	// What the reads saw is bookkeeping: neither the answer nor the list carries it.
	if again := r.watch(UntilDeadline, "pr.review.changes_requested"); again.ID != w.ID || again.Seen != nil {
		t.Fatalf("answer = %+v", again)
	}
	if l := r.e.List("a"); len(l) != 1 || l[0].Seen != nil {
		t.Fatalf("list = %+v", l)
	}
}

// A watch that told a failure long before its built-in saw it (past the tomb's window) covers it
// once a later read shows that failure again: the built-in takes it as told, with no notice.
func TestBuiltinIsCoveredByWhatTheWatchToldAndStillSees(t *testing.T) {
	src := &fakeSource{hint: Hint{After: time.Minute}, events: []Event{ev(typeChecksFailed, "h1:fp")}}
	sink := &fakeSink{answer: Ready}
	e, _, c := newTestEngine(src, sink)
	r := &coverRig{t, src, sink, e, c}
	r.watch(UntilDeadline, typeChecksFailed)
	r.tick()
	if r.told() != "a:pr.checks.failed:h1:fp" {
		t.Fatalf("told = %s", r.told())
	}
	r.c.add(tombWindow)
	r.e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	observe(r.e, ev(typeChecksFailed, "h1"))
	for range 3 {
		r.tick()
	}
	if r.told() != "a:pr.checks.failed:h1:fp" {
		t.Fatalf("told = %s", r.told())
	}
	if b := r.builtin("ci"); b.Told[typeChecksFailed] != "h1" || len(b.Pending) != 0 {
		t.Fatalf("built-in = %+v", b)
	}
}

// A failure the watch holds pending is not yet told: a newer head can replace it before it goes
// out, and then the built-in tells the older one.
func TestBuiltinDoesNotCountOnAWatchsPendingEvent(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.tick() // the watch holds h1 pending; the owner is busy
	if b := r.builtin("ci"); len(b.Pending) != 1 {
		t.Fatalf("built-in = %+v", b)
	}
	r.src.events = []Event{ev(typeChecksFailed, "h2:fp")}
	r.tick() // replaced by h2 before it went out
	r.sink.answer = Ready
	r.tick()
	r.tick()
	if got := r.told(); got != "a:pr.checks.failed:h1,a:pr.checks.failed:h2:fp" {
		t.Fatalf("told = %s", got)
	}
}

// The same with the owner ready: the watch's notice of h1 goes out first and stands for the
// built-in's, and a newer head is then the watch's alone to tell.
func TestBuiltinWaitsForAWatchsPendingEventToGoOut(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeChecksFailed)
	r.src.events = []Event{ev(typeChecksFailed, "h1:fp")}
	r.sink.answer = Ready
	r.tick()
	r.src.events = []Event{ev(typeChecksFailed, "h2:fp")}
	r.tick()
	r.tick()
	if got := r.told(); got != "a:pr.checks.failed:h1:fp,a:pr.checks.failed:h2:fp" {
		t.Fatalf("told = %s", got)
	}
}

// failedWith is a watch's failure on version, naming the failed checks.
func failedWith(version string, checks ...string) Event {
	e := ev(typeChecksFailed, version)
	for _, c := range checks {
		e.Data = append(e.Data, DataItem{Text: c, URL: "https://ci.test/" + c})
	}
	return e
}

// A watch that holds h1 pending still tells it after a newer head whose checks run: its read
// shows no failure, but the h1 it holds goes out, and the built-in waits for that.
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
	for range 3 {
		r.tick()
	}
	if got := r.told(); got != "a:pr.checks.failed:h1:fp" {
		t.Fatalf("told = %s", got)
	}
}

// The same for a watch saved before Seen existed, whose first read after the upgrade is empty.
func TestBuiltinWaitsForAPendingEventOfAWatchFromBeforeSeen(t *testing.T) {
	r := newCoverRig(t)
	w := r.watch(UntilDeadline, typeChecksFailed)
	r.e.mu.Lock()
	i := r.e.subIndexLocked(w.ID)
	r.e.state.Subs[i].Pending = []Event{ev(typeChecksFailed, "h1:fp")}
	r.e.mu.Unlock()
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.tick() // the first read shows no failure; the owner is busy
	r.sink.answer = Ready
	for range 3 {
		r.tick()
	}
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

// A CI result the built-in told after the watch read past it (a newer head) is not told again by
// the watch when the head moves back with the same failed checks; an until-first watch ends.
// Another result on that head (a re-run) is news.
func TestBuiltinFailureIsNotToldAgainWhenTheHeadMovesBack(t *testing.T) {
	for _, rerun := range []bool{false, true} {
		r := newCoverRig(t)
		b := failedWith("h1", "unit")
		observe(r.e, b)
		r.c.add(time.Minute)
		r.watch(UntilFirst, typeChecksFailed)
		r.src.events = nil // the watch's first read sees h2, still running
		r.sink.answer = Ready
		r.tick()
		if r.told() != "a:pr.checks.failed:h1" {
			t.Fatalf("rerun %v: told = %s", rerun, r.told())
		}
		back := failedWith("h1:fp", "unit")
		if rerun {
			back = failedWith("h1:fp2", "unit-again")
		}
		r.src.events = []Event{back}
		for range 3 {
			r.tick()
		}
		want := "a:pr.checks.failed:h1"
		if rerun {
			want += ",a:pr.checks.failed:h1:fp2"
		}
		if r.told() != want {
			t.Fatalf("rerun %v: told = %s", rerun, r.told())
		}
		if l := r.e.List("a"); len(l) != 0 {
			t.Fatalf("rerun %v: the until-first watch still runs: %+v", rerun, l)
		}
	}
}

// The threads a watch read from a cache date from that cache's answer, not from the poll.
func TestBuiltinDatesThreadsFromTheCachedAnswer(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, threads("1", 2))
	o := r.c.now()
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeThreads)
	r.sink.answer = Ready
	r.src.hint = Hint{After: time.Minute, ReadAt: map[string]time.Time{typeThreads: o.Add(-time.Second)}}
	r.tick()
	if r.told() != "" {
		t.Fatalf("told on threads read before the built-in saw them: %s", r.told())
	}
}

// The last delivery a review built-in may make drops what it still had waiting, so a part that
// waited does not go out past Max.
func TestBuiltinWaitingPartDoesNotGoPastMax(t *testing.T) {
	r := newCoverRig(t)
	r.e.SyncBuiltins("review", []BuiltinSpec{{Subject: bSubject, Owner: "a", Types: []string{"pr.review.changes_requested", typeThreads}, Combine: true, Max: 1}})
	observe(r.e, ev("pr.review.changes_requested", "1"), threads("1", 2))
	r.c.add(time.Minute)
	w := r.watch(UntilDeadline, typeThreads)
	r.src.err = errors.New("provider down") // the threads wait for the watch's read
	r.sink.answer = Ready
	r.tick()
	if r.told() != "a:pr.review.changes_requested:1" {
		t.Fatalf("told = %s", r.told())
	}
	// Nothing is left pending either, which would hold an idle owner for a notice never sent.
	if b := r.builtin("review"); len(b.Pending) != 0 {
		t.Fatalf("built-in = %+v", b)
	}
	r.e.Unsubscribe("a", w.ID)
	r.tick()
	r.tick()
	if r.told() != "a:pr.review.changes_requested:1" {
		t.Fatalf("told past Max: %s", r.told())
	}
}

// A session that can take no notice at all is not waited for: its built-in goes to the member.
func TestBuiltinThatWaitsStillFallsBackToTheMember(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, ev(typeChecksFailed, "h1"))
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeChecksFailed)
	r.src.err = errors.New("provider down")
	r.sink.answer = Unreachable
	r.tick()
	if strings.Join(r.sink.member, ",") != "a:pr.checks.failed:h1" {
		t.Fatalf("member = %v, told = %s", r.sink.member, r.told())
	}
}

// A Combine built-in whose parts are all told or waiting takes no turn: the owner's other notice
// goes out in the same tick, and what the watch told is settled.
func TestBuiltinWithNothingForTheSessionTakesNoTurn(t *testing.T) {
	r := newCoverRig(t)
	r.src.events = []Event{ev("pr.review.changes_requested", "777")}
	r.sink.answer = Ready
	r.watch(UntilDeadline, "pr.review.changes_requested", typeThreads)
	r.tick() // the watch tells the change request
	r.c.add(tombWindow)
	observe(r.e, ev("pr.review.changes_requested", "1"), threads("1", 2))
	if _, err := r.e.Subscribe(context.Background(), Request{Owner: "a", Source: "fake", Ref: "o/r#2", Types: []string{"pr.checks.completed"}, Until: UntilDeadline}); err != nil {
		t.Fatal(err)
	}
	r.src.eventsFor = map[SubjectID][]Event{"fake:o/r#2": {{Source: "fake", Subject: "fake:o/r#2", Type: "pr.checks.completed", Version: "x:fp", Summary: "s"}}}
	r.src.hint = Hint{After: time.Minute, Unread: []string{typeThreads}} // the change request is seen, the threads are not
	r.e.mu.Lock()
	r.e.state.Subjects[bSubject] = SubjectState{}
	r.e.mu.Unlock()
	r.tick()
	if got := r.told(); got != "a:pr.review.changes_requested:777,a:pr.checks.completed:x:fp" {
		t.Fatalf("told = %s", got)
	}
	if b := r.builtin("review"); b.Told["pr.review.changes_requested"] != "1" {
		t.Fatalf("built-in = %+v", b)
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

// A built-in notice that could not be delivered is not remembered by the watch: the same result
// shown again is the watch's to tell.
func TestBuiltinFailedNoticeLeavesTheWatchNothingHeard(t *testing.T) {
	r := newCoverRig(t)
	observe(r.e, failedWith("h1", "unit"))
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeChecksFailed)
	r.sink.answer = Ready
	r.sink.injectErr = errors.New("pane gone")
	r.tick()
	r.e.SyncBuiltins("ci", nil) // the built-in is retired before it could tell
	r.sink.injectErr = nil
	r.src.events = []Event{failedWith("h1:fp", "unit")}
	for range 2 {
		r.tick()
	}
	if got := r.told(); got != "a:pr.checks.failed:h1:fp" {
		t.Fatalf("told = %s", got)
	}
}

// A last delivery that fails gives back what it dropped.
func TestBuiltinFailedLastDeliveryKeepsWhatWaited(t *testing.T) {
	r := newCoverRig(t)
	r.e.SyncBuiltins("review", []BuiltinSpec{{Subject: bSubject, Owner: "a", Types: []string{"pr.review.changes_requested", typeThreads}, Combine: true, Max: 1}})
	observe(r.e, ev("pr.review.changes_requested", "1"), threads("1", 2))
	r.c.add(time.Minute)
	r.watch(UntilDeadline, typeThreads)
	r.src.err = errors.New("provider down")
	r.sink.answer = Ready
	r.sink.injectErr = errors.New("pane gone")
	r.tick()
	if b := r.builtin("review"); len(b.Pending) != 2 || b.Sent != 0 {
		t.Fatalf("built-in = %+v", b)
	}
}
