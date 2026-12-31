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

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
)

const bSubject = SubjectID("fake:o/r#1")

func observe(e *Engine, evs ...Event) {
	e.ObserveBuiltin(bSubject, func(cur json.RawMessage) ([]Event, json.RawMessage, bool) { return evs, cur, true })
}

func ciSpec(owner string) BuiltinSpec {
	return BuiltinSpec{Subject: bSubject, Owner: owner, Ref: "o/r#1", Types: []string{"pr.checks.failed"}, Fallback: NotifyMember}
}

func TestBuiltinIsDeliveredOnceNeverPolledListedOrCounted(t *testing.T) {
	src := &fakeSource{}
	sink := &fakeSink{answer: Ready}
	e, _, c := newTestEngine(src, sink)
	var specs []BuiltinSpec
	for i := 0; i < MaxPerOwner; i++ {
		sp := ciSpec("a")
		sp.Subject = SubjectID("fake:o/r#" + string(rune('A'+i)))
		specs = append(specs, sp)
	}
	specs = append(specs, ciSpec("a"))
	e.SyncBuiltins("ci", specs)
	observe(e, ev("pr.checks.failed", "h1"))
	e.Tick(context.Background())
	c.add(time.Minute)
	observe(e, ev("pr.checks.failed", "h1"))
	e.Tick(context.Background())
	if strings.Join(sink.told, ",") != "a:pr.checks.failed:h1" {
		t.Fatalf("told = %v", sink.told)
	}
	if src.polls != 0 {
		t.Fatalf("a built-in's subject was polled %d times; built-ins read the caches their feature already read", src.polls)
	}
	if got := e.List("a"); len(got) != 0 {
		t.Fatalf("list_watches shows built-ins: %+v", got)
	}
	if _, err := e.Subscribe(context.Background(), Request{Owner: "a", Source: "fake", Ref: "o/r#1", Types: []string{"pr.merged"}}); err != nil {
		t.Fatalf("built-ins count against the session's limit: %v", err)
	}
	if ended, _ := e.Unsubscribe("a", BuiltinID("ci", bSubject)); ended {
		t.Fatal("a session could unwatch a built-in")
	}
}

func TestBuiltinBaselineTakesTheFirstSeenTerminalStateAsHistory(t *testing.T) {
	sink := &fakeSink{answer: Ready}
	e, _, _ := newTestEngine(&fakeSource{}, sink)
	sp := BuiltinSpec{Subject: bSubject, Owner: "a", Types: []string{"pr.merged", "pr.ready"}, Notify: NotifyMember, Baseline: []string{"pr.merged"}}
	e.SyncBuiltins("n", []BuiltinSpec{sp})
	observe(e, ev("pr.merged", "t1"))
	e.Tick(context.Background())
	if len(sink.member) != 0 {
		t.Fatalf("a PR first seen merged was told: %v", sink.member)
	}
	// Another PR first seen open, merged later: news. Ready on first sight is not baselined.
	sp2 := sp
	sp2.Subject = "fake:o/r#2"
	e.SyncBuiltins("n", []BuiltinSpec{sp, sp2})
	e.ObserveBuiltin(sp2.Subject, func(c json.RawMessage) ([]Event, json.RawMessage, bool) {
		return []Event{{Subject: sp2.Subject, Type: "pr.ready", Version: "h"}}, c, true
	})
	e.Tick(context.Background())
	e.ObserveBuiltin(sp2.Subject, func(c json.RawMessage) ([]Event, json.RawMessage, bool) {
		return []Event{{Subject: sp2.Subject, Type: "pr.merged", Version: "t2"}}, c, true
	})
	e.Tick(context.Background())
	if strings.Join(sink.member, ",") != "a:pr.ready:h,a:pr.merged:t2" {
		t.Fatalf("member = %v", sink.member)
	}
	if len(sink.asked) != 0 {
		t.Fatalf("a member delivery asked the session's readiness: %v", sink.asked)
	}
}

func TestBuiltinCapAndCombine(t *testing.T) {
	sink := &fakeSink{answer: Ready}
	e, _, c := newTestEngine(&fakeSource{}, sink)
	e.SyncBuiltins("review", []BuiltinSpec{{Subject: bSubject, Owner: "a", Types: []string{"pr.review.*"}, Max: 2, Combine: true}})
	observe(e, ev("pr.review.changes_requested", "1"), ev("pr.review.threads_unresolved", "1"))
	e.Tick(context.Background())
	if len(sink.told) != 2 || len(sink.notices) != 2 {
		t.Fatalf("told = %v", sink.told)
	}
	for _, v := range []string{"2", "3"} {
		c.add(time.Minute)
		observe(e, ev("pr.review.changes_requested", "1"), ev("pr.review.threads_unresolved", v))
		e.Tick(context.Background())
	}
	// One combined delivery, then one more, then the cap.
	if strings.Join(sink.told, ",") != "a:pr.review.changes_requested:1,a:pr.review.threads_unresolved:1,a:pr.review.threads_unresolved:2" {
		t.Fatalf("told = %v", sink.told)
	}
}

func TestBuiltinFallsBackToTheMemberForAnUnreachableOwner(t *testing.T) {
	// An archived owner does not exist for a session's own watches; its built-ins stay.
	sink := &fakeSink{answer: Unreachable, gone: map[string]bool{"a": true}}
	e, _, _ := newTestEngine(&fakeSource{}, sink)
	noFallback := ciSpec("a")
	noFallback.Subject, noFallback.Fallback = "fake:o/r#2", ""
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a"), noFallback})
	observe(e, ev("pr.checks.failed", "h1"))
	e.ObserveBuiltin(noFallback.Subject, func(c json.RawMessage) ([]Event, json.RawMessage, bool) {
		return []Event{{Subject: noFallback.Subject, Type: "pr.checks.failed", Version: "h1"}}, c, true
	})
	for i := 0; i < 3; i++ {
		e.Tick(context.Background())
	}
	if strings.Join(sink.member, ",") != "a:pr.checks.failed:h1" || len(sink.told) != 0 {
		t.Fatalf("member = %v, told = %v", sink.member, sink.told)
	}
	if e.subIndexLocked(BuiltinID("ci", noFallback.Subject)) < 0 {
		t.Fatal("a built-in without a fallback was dropped instead of waiting for its feature")
	}
}

func TestRetiredBuiltinKeepsItsRecordAndAnOwnerChangeRepeatsNothing(t *testing.T) {
	sink := &fakeSink{answer: Ready}
	e, st, c := newTestEngine(&fakeSource{}, sink)
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	observe(e, ev("pr.checks.failed", "h1"))
	e.Tick(context.Background())
	e.SyncBuiltins("ci", nil) // switched off
	observe(e, ev("pr.checks.failed", "h2"))
	e.Tick(context.Background())
	if len(sink.told) != 1 {
		t.Fatalf("a retired built-in delivered: %v", sink.told)
	}
	// A restart, then switched on again with another holder as owner.
	e2 := New(st, sink, &fakeSource{})
	e2.now = c.now
	e2.SyncBuiltins("ci", []BuiltinSpec{ciSpec("b")})
	e2.ObserveBuiltin(bSubject, func(cur json.RawMessage) ([]Event, json.RawMessage, bool) {
		return []Event{ev("pr.checks.failed", "h1")}, cur, true
	})
	e2.Tick(context.Background())
	if len(sink.told) != 1 {
		t.Fatalf("the same head was told again after retire, restart and an owner change: %v", sink.told)
	}
	e2.SyncBuiltins("ci", nil)
	c.add(builtinRetain + time.Hour)
	e2.SyncBuiltins("other", nil)
	if len(e2.state.Retired) != 0 || len(e2.state.Cursors) != 0 {
		t.Fatalf("retired records outlive their time: %d retired, %d cursors", len(e2.state.Retired), len(e2.state.Cursors))
	}
}

func TestBuiltinPendingIsWhatHoldsNow(t *testing.T) {
	sink := &fakeSink{answer: Wait}
	e, _, _ := newTestEngine(&fakeSource{}, sink)
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	observe(e, ev("pr.checks.failed", "h1"))
	e.Tick(context.Background())
	observe(e) // pushed: checks running on the new head
	sink.answer = Ready
	e.Tick(context.Background())
	if len(sink.told) != 0 {
		t.Fatalf("a failure superseded by a push was told: %v", sink.told)
	}
}

func TestBuiltinLeavesWhatTheSessionsOwnWatchTells(t *testing.T) {
	src := &fakeSource{hint: Hint{After: time.Minute}}
	sink := &fakeSink{answer: Ready}
	e, _, c := newTestEngine(src, sink)
	if _, err := e.Subscribe(context.Background(), Request{Owner: "a", Source: "fake", Ref: "o/r#1", Types: []string{"pr.checks.completed"}}); err != nil {
		t.Fatal(err)
	}
	// The watch reads first: a failure on h1, told and ended (until first).
	completed := ev("pr.checks.completed", "h1:fp")
	completed.Failed = true
	src.events = []Event{completed}
	e.Tick(context.Background())
	// The built-in is made, or its cache catches up, a moment later.
	c.add(time.Minute)
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	observe(e, ev("pr.checks.failed", "h1"))
	e.Tick(context.Background())
	if strings.Join(sink.told, ",") != "a:pr.checks.completed:h1:fp" {
		t.Fatalf("told twice: %v", sink.told)
	}
	// A later head is the built-in's to tell.
	c.add(time.Minute)
	observe(e, ev("pr.checks.failed", "h2"))
	e.Tick(context.Background())
	if strings.Join(sink.told, ",") != "a:pr.checks.completed:h1:fp,a:pr.checks.failed:h2" {
		t.Fatalf("told = %v", sink.told)
	}
}

func TestBuiltinIsQuietWhileALiveWatchCoversIt(t *testing.T) {
	src := &fakeSource{hint: Hint{After: time.Hour}}
	sink := &fakeSink{answer: Ready}
	e, _, c := newTestEngine(src, sink)
	if _, err := e.Subscribe(context.Background(), Request{Owner: "a", Source: "fake", Ref: "o/r#1", Types: []string{"pr.checks.*"}, Until: UntilDeadline}); err != nil {
		t.Fatal(err)
	}
	e.Tick(context.Background()) // the watch's first read: nothing yet
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	e.SyncBuiltins("ci-b", []BuiltinSpec{{Subject: bSubject, Owner: "b", Types: []string{"pr.checks.failed"}}})
	observe(e, ev("pr.checks.failed", "h1"))
	c.add(time.Minute)
	e.Tick(context.Background())
	// "b" has no watch of its own and is told; "a"'s built-in waits for its watch to tell it.
	if strings.Join(sink.told, ",") != "b:pr.checks.failed:h1" {
		t.Fatalf("told = %v", sink.told)
	}
	src.events = []Event{ev("pr.checks.failed", "h1:fp")}
	src.hint = Hint{After: time.Minute}
	e.mu.Lock()
	e.state.Subjects[bSubject] = SubjectState{} // due now
	e.mu.Unlock()
	for i := 0; i < 2; i++ {
		c.add(time.Minute)
		e.Tick(context.Background())
	}
	// The watch tells the failure, and "a" hears it from its watch alone.
	if strings.Join(sink.told, ",") != "b:pr.checks.failed:h1,a:pr.checks.failed:h1:fp" {
		t.Fatalf("told = %v", sink.told)
	}
	if s := e.state.Subs[e.subIndexLocked(BuiltinID("ci", bSubject))]; s.Told["pr.checks.failed"] != "h1" {
		t.Fatalf("the covered notice was not recorded as told, so it would come once the watch ends: %+v", s)
	}
}

func TestBuiltinSeedsApplyOnlyToANewRecord(t *testing.T) {
	sink := &fakeSink{answer: Ready}
	e, _, _ := newTestEngine(&fakeSource{}, sink)
	sp := BuiltinSpec{Subject: bSubject, Owner: "a", Types: []string{"pr.review.*"}, Max: 3, Combine: true,
		Told: map[string]string{"pr.review.changes_requested": "1"}, Sent: 2, Cursor: json.RawMessage(`{"cr_episode":1}`)}
	e.SyncBuiltins("review", []BuiltinSpec{sp})
	if got := string(e.state.Cursors[bSubject]); got != `{"cr_episode":1}` {
		t.Fatalf("cursor seed = %s", got)
	}
	observe(e, ev("pr.review.changes_requested", "1"), ev("pr.review.threads_unresolved", "1"))
	e.Tick(context.Background())
	sp.Sent, sp.Told = 0, nil
	e.SyncBuiltins("review", []BuiltinSpec{sp})
	observe(e, ev("pr.review.changes_requested", "2"))
	e.Tick(context.Background())
	// The seeded change request is not told again; the third delivery is the last.
	if strings.Join(sink.told, ",") != "a:pr.review.threads_unresolved:1" {
		t.Fatalf("told = %v", sink.told)
	}
}

func TestBuiltinMemberDeliveryIsRetriedAfterAFailure(t *testing.T) {
	sink := &fakeSink{notifyErr: errors.New("disk full")}
	e, _, _ := newTestEngine(&fakeSource{}, sink)
	e.SyncBuiltins("n", []BuiltinSpec{{Subject: bSubject, Owner: "a", Types: []string{"pr.merged"}, Notify: NotifyMember}})
	observe(e) // first seen open
	observe(e, ev("pr.merged", "t"))
	e.Tick(context.Background())
	sink.notifyErr = nil
	e.Tick(context.Background())
	e.Tick(context.Background())
	if strings.Join(sink.member, ",") != "a:pr.merged:t" {
		t.Fatalf("member = %v", sink.member)
	}
}

func TestPRConditionsKeepTheFeedbackVersions(t *testing.T) {
	now := time.Now()
	var cur json.RawMessage
	step := func(pr branchpr.PR) map[string]string {
		var evs []Event
		evs, cur, _ = PRConditions("github:o/r#1", &pr, cur, now)
		out := map[string]string{}
		for _, e := range evs {
			out[e.Type] = e.Version
		}
		return out
	}
	open := branchpr.PR{State: "open", Head: "h1", Checks: "failure", ChecksPending: true}
	if got := step(open); got["pr.checks.failed"] != "" {
		t.Fatalf("a failure told while checks still run: %v", got)
	}
	open.ChecksPending = false
	open.ChangesRequested, open.UnresolvedThreads, open.Conflict = true, 2, true
	if evs, _, _ := PRConditions("github:o/r#1", &branchpr.PR{State: "open", UnresolvedThreads: 4}, nil, now); len(evs) != 1 || evs[0].Count != 4 {
		t.Fatalf("threads count not carried: %+v", evs)
	}
	got := step(open)
	if got["pr.checks.failed"] != "h1" || got["pr.review.changes_requested"] != "1" || got["pr.review.threads_unresolved"] != "1" || got["pr.conflict"] != "1" {
		t.Fatalf("got %v", got)
	}
	open.ChangesRequested, open.UnresolvedThreads, open.Conflict = false, 1, false
	step(open)
	open.ChangesRequested, open.UnresolvedThreads, open.Conflict = true, 2, true
	got = step(open)
	if got["pr.review.changes_requested"] != "2" || got["pr.review.threads_unresolved"] != "2" || got["pr.conflict"] != "2" {
		t.Fatalf("a change request, thread rise or conflict back again should be new: %v", got)
	}
	if got = step(open); got["pr.review.changes_requested"] != "2" || got["pr.review.threads_unresolved"] != "2" || got["pr.conflict"] != "2" {
		t.Fatalf("the same state seen again moved a version: %v", got)
	}
	// GitHub answers UNKNOWN for a while after the base moves: not the end of the conflict.
	open.Conflict, open.Mergeable = false, "UNKNOWN"
	if got = step(open); got["pr.conflict"] != "2" {
		t.Fatalf("an unknown mergeable state ended the conflict: %v", got)
	}
	open.Conflict, open.Mergeable = true, "CONFLICTING"
	if got = step(open); got["pr.conflict"] != "2" {
		t.Fatalf("the conflict after an unknown read is a new episode: %v", got)
	}
	open.Mergeable = ""
	ready := branchpr.PR{State: "open", Head: "h3", Checks: "success", Mergeable: "MERGEABLE"}
	if got := step(ready); got["pr.ready"] != "h3" {
		t.Fatalf("ready = %v", got)
	}
	if got := step(branchpr.PR{State: "merged", ClosedAt: "t1", Checks: "failure"}); len(got) != 1 || got["pr.merged"] != "t1" {
		t.Fatalf("merged = %v", got)
	}
	if got := step(branchpr.PR{State: "closed", ClosedAt: "t2"}); len(got) != 1 || got["pr.closed"] != "t2" {
		t.Fatalf("closed = %v", got)
	}
}

func TestAnUnreachableOwnersOwnWatchEndsAsForAGoneOne(t *testing.T) {
	src := &fakeSource{events: []Event{ev("pr.merged", "m")}, hint: Hint{After: time.Minute}}
	sink := &fakeSink{answer: Unreachable}
	e, _, _ := newTestEngine(src, sink)
	if _, err := e.Subscribe(context.Background(), Request{Owner: "a", Source: "fake", Ref: "o/r#1", Types: []string{"pr.merged"}}); err != nil {
		t.Fatal(err)
	}
	e.Tick(context.Background())
	if n := len(e.List("a")); n != 0 || len(sink.member) != 0 || len(sink.forgot) != 1 {
		t.Fatalf("left %d watches, member %v, forgot %v", n, sink.member, sink.forgot)
	}
}

func TestASecondPurposesSeedDoesNotOverwriteTheSubjectsCursor(t *testing.T) {
	e, _, _ := newTestEngine(&fakeSource{}, &fakeSink{answer: Wait})
	e.SyncBuiltins("a", []BuiltinSpec{{Subject: bSubject, Owner: "x", Types: []string{"pr.merged"}}})
	e.ObserveBuiltin(bSubject, func(json.RawMessage) ([]Event, json.RawMessage, bool) { return nil, json.RawMessage(`{"n":5}`), true })
	e.SyncBuiltins("b", []BuiltinSpec{{Subject: bSubject, Owner: "x", Types: []string{"pr.merged"}, Cursor: json.RawMessage(`{"n":1}`)}})
	if got := string(e.state.Cursors[bSubject]); got != `{"n":5}` {
		t.Fatalf("cursor = %s", got)
	}
}

func TestABuiltinsTypesDoNotWidenWhatAWatchedSubjectIsReadFor(t *testing.T) {
	src := &fakeSource{hint: Hint{After: time.Minute}}
	e, _, _ := newTestEngine(src, &fakeSink{answer: Wait})
	if _, err := e.Subscribe(context.Background(), Request{Owner: "a", Source: "fake", Ref: "o/r#1", Types: []string{"pr.merged"}}); err != nil {
		t.Fatal(err)
	}
	e.SyncBuiltins("r", []BuiltinSpec{{Subject: bSubject, Owner: "a", Types: []string{"pr.review.threads_unresolved"}}})
	e.Tick(context.Background())
	if strings.Join(src.want, ",") != "pr.merged" {
		t.Fatalf("the source was asked for %v; a built-in's types would make it spend requests nobody's watch asked for", src.want)
	}
}

func threadsEv(rise string, count int) Event {
	e := ev("pr.review.threads_unresolved", rise)
	e.Count = count
	return e
}

func TestATombForAnotherHeadSurvivesAStaleObservation(t *testing.T) {
	src := &fakeSource{hint: Hint{After: time.Minute}}
	sink := &fakeSink{answer: Ready}
	e, _, c := newTestEngine(src, sink)
	if _, err := e.Subscribe(context.Background(), Request{Owner: "a", Source: "fake", Ref: "o/r#1", Types: []string{"pr.checks.failed"}}); err != nil {
		t.Fatal(err)
	}
	src.events = []Event{ev("pr.checks.failed", "h2:fp")}
	e.Tick(context.Background()) // the watch tells h2 and ends
	sink.answer = Wait
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	observe(e, ev("pr.checks.failed", "h1")) // the cache still shows the older head
	c.add(time.Minute)
	observe(e, ev("pr.checks.failed", "h2"))
	sink.answer = Ready
	e.Tick(context.Background())
	e.Tick(context.Background())
	if strings.Join(sink.told, ",") != "a:pr.checks.failed:h2:fp" {
		t.Fatalf("told = %v", sink.told)
	}
}

// toldByWatch has a's own watch tell evs and end, leaving its tomb, then makes a built-in of
// types for a.
func toldByWatch(t *testing.T, types []string, evs ...Event) (*Engine, *fakeSink, *clock) {
	t.Helper()
	src := &fakeSource{events: evs, hint: Hint{After: time.Minute}}
	sink := &fakeSink{answer: Ready}
	e, _, c := newTestEngine(src, sink)
	sub, err := e.Subscribe(context.Background(), Request{Owner: "a", Source: "fake", Ref: "o/r#1", Types: []string{"pr.merged"}})
	if err != nil {
		t.Fatal(err)
	}
	// The fake source offers neither type: widen the watch by hand.
	e.state.Subs[e.subIndexLocked(sub.ID)].Types = types
	e.Tick(context.Background())
	if len(sink.told) != 1 {
		t.Fatalf("the watch told %v", sink.told)
	}
	e.SyncBuiltins("b", []BuiltinSpec{{Subject: bSubject, Owner: "a", Types: types}})
	c.add(time.Minute)
	return e, sink, c
}

func TestAThreadsTombStandsForNoMoreThanTheCountItTold(t *testing.T) {
	threads := []string{"pr.review.threads_unresolved"}
	e, sink, _ := toldByWatch(t, threads, threadsEv("0.2", 2))
	observe(e, threadsEv("1", 2)) // the two the watch told
	e.Tick(context.Background())
	if len(sink.told) != 1 {
		t.Fatalf("told twice: %v", sink.told)
	}
	e, sink, _ = toldByWatch(t, threads, threadsEv("0.2", 2))
	observe(e, threadsEv("1", 3)) // a third is news
	e.Tick(context.Background())
	if len(sink.told) != 2 {
		t.Fatalf("a rise past what the watch told was swallowed: %v", sink.told)
	}
}

func TestAReadyTombStandsForItsHeadOnly(t *testing.T) {
	ready := []string{"pr.ready"}
	e, sink, _ := toldByWatch(t, ready, ev("pr.ready", "h1:base"))
	observe(e, ev("pr.ready", "h2"))
	e.Tick(context.Background())
	if len(sink.told) != 2 {
		t.Fatalf("ready on a new head was swallowed: %v", sink.told)
	}
}

func TestNarrowedTypesDropWhatIsPendingUnderThem(t *testing.T) {
	sink := &fakeSink{answer: Wait}
	e, _, _ := newTestEngine(&fakeSource{}, sink)
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	observe(e, ev("pr.checks.failed", "h1"))
	sp := ciSpec("a")
	sp.Types = []string{"pr.review.*"}
	e.SyncBuiltins("ci", []BuiltinSpec{sp})
	sink.answer = Ready
	e.Tick(context.Background())
	if len(sink.told) != 0 {
		t.Fatalf("told a type no longer asked for: %v", sink.told)
	}
}

func TestANegativeMaxIsNoCap(t *testing.T) {
	sink := &fakeSink{answer: Ready}
	e, _, _ := newTestEngine(&fakeSource{}, sink)
	sp := ciSpec("a")
	sp.Max = -1
	e.SyncBuiltins("ci", []BuiltinSpec{sp})
	observe(e, ev("pr.checks.failed", "h1"))
	e.Tick(context.Background())
	if len(sink.told) != 1 {
		t.Fatalf("told = %v", sink.told)
	}
}

func TestAFailedDeliveryUndoesOnlyItsClaim(t *testing.T) {
	sink := &fakeSink{answer: Ready, injectErr: errors.New("busy")}
	e, _, _ := newTestEngine(&fakeSource{}, sink)
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	observe(e, ev("pr.checks.failed", "h1"))
	sink.onInject = func() {
		// While the injection runs: a push fails again and the PR changes hands.
		e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("b")})
		observe(e, ev("pr.checks.failed", "h2"))
	}
	e.Tick(context.Background())
	s := e.state.Subs[e.subIndexLocked(BuiltinID("ci", bSubject))]
	if s.Owner != "b" || s.Sent != 0 || s.Told["pr.checks.failed"] != "" || len(s.Pending) != 1 || s.Pending[0].Version != "h2" {
		t.Fatalf("after the failed delivery: %+v", s)
	}
	sink.onInject, sink.injectErr = nil, nil
	e.Tick(context.Background())
	if strings.Join(sink.told, ",") != "b:pr.checks.failed:h2" {
		t.Fatalf("told = %v", sink.told)
	}
}

func TestAFailedDeliveryOfARetiredBuiltinIsUndoneInItsRecord(t *testing.T) {
	sink := &fakeSink{answer: Ready, injectErr: errors.New("busy")}
	e, _, _ := newTestEngine(&fakeSource{}, sink)
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	observe(e, ev("pr.checks.failed", "h1"))
	sink.onInject = func() { e.SyncBuiltins("ci", nil) }
	e.Tick(context.Background())
	sink.onInject, sink.injectErr = nil, nil
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	observe(e, ev("pr.checks.failed", "h1"))
	e.Tick(context.Background())
	if strings.Join(sink.told, ",") != "a:pr.checks.failed:h1" {
		t.Fatalf("a notice whose delivery failed while it was retired was lost: told = %v", sink.told)
	}
}

func TestAnOwnerChangedWhileReadinessWasAskedIsNotToldUnasked(t *testing.T) {
	sink := &fakeSink{answers: map[string]Readiness{"a": Ready, "b": Wait}}
	e, _, _ := newTestEngine(&fakeSource{}, sink)
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	observe(e, ev("pr.checks.failed", "h1"))
	sink.onReady = func() { e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("b")}) }
	e.Tick(context.Background())
	if len(sink.told) != 0 {
		t.Fatalf("told %v to an owner whose readiness nobody asked", sink.told)
	}
}

func TestAnUnansweredReadIsNoFirstSight(t *testing.T) {
	sink := &fakeSink{answer: Ready}
	e, _, _ := newTestEngine(&fakeSource{}, sink)
	e.SyncBuiltins("n", []BuiltinSpec{{Subject: bSubject, Owner: "a", Types: []string{"pr.merged"}, Notify: NotifyMember, Baseline: []string{"pr.merged"}}})
	e.ObserveBuiltin(bSubject, func(c json.RawMessage) ([]Event, json.RawMessage, bool) {
		_, next, ok := PRConditions(bSubject, nil, c, time.Now())
		return nil, next, ok
	})
	observe(e, ev("pr.merged", "t1"))
	e.Tick(context.Background())
	if len(sink.member) != 0 {
		t.Fatalf("a PR first seen merged after an unanswered read was told: %v", sink.member)
	}
}

func TestALiveBuiltinNoSweepNamesLapses(t *testing.T) {
	e, _, c := newTestEngine(&fakeSource{}, &fakeSink{answer: Wait})
	e.SyncBuiltins("gone-purpose", []BuiltinSpec{ciSpec("a")})
	for i := 0; i < 3; i++ { // a purpose still swept keeps its built-ins however long
		c.add(builtinRetain / 2)
		e.SyncBuiltins("kept", []BuiltinSpec{{Subject: "fake:o/r#2", Owner: "a", Types: []string{"pr.merged"}}})
	}
	if e.subIndexLocked(BuiltinID("gone-purpose", bSubject)) >= 0 {
		t.Fatal("a built-in no sweep names any more never lapses")
	}
	if e.subIndexLocked(BuiltinID("kept", "fake:o/r#2")) < 0 {
		t.Fatal("a built-in its feature still sweeps lapsed")
	}
}

func TestAWatchTellingAnOlderStateLeavesTheBuiltinsNewerOneOwed(t *testing.T) {
	src := &fakeSource{hint: Hint{After: time.Minute}}
	sink := &fakeSink{answer: Wait}
	e, _, c := newTestEngine(src, sink)
	if _, err := e.Subscribe(context.Background(), Request{Owner: "a", Source: "fake", Ref: "o/r#1", Types: []string{"pr.checks.failed"}}); err != nil {
		t.Fatal(err)
	}
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	observe(e, ev("pr.checks.failed", "h2")) // the cache is ahead of the watch's backed-off reads
	sink.answer = Ready
	src.events = []Event{ev("pr.checks.failed", "h1:fp")}
	e.Tick(context.Background()) // the watch tells h1 and ends
	c.add(time.Minute)
	e.Tick(context.Background())
	if strings.Join(sink.told, ",") != "a:pr.checks.failed:h1:fp,a:pr.checks.failed:h2" {
		t.Fatalf("told = %v", sink.told)
	}
}

func TestAReleasedClaimKeepsATellRecordedWhileItRan(t *testing.T) {
	sink := &fakeSink{answer: Ready, injectErr: errors.New("busy")}
	e, _, _ := newTestEngine(&fakeSource{}, sink)
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	observe(e, ev("pr.checks.failed", "h1"))
	sink.onInject = func() {
		// While h1 is being injected, the session's own watch tells h2 and the cache shows it.
		e.mu.Lock()
		e.addTombLocked("a", "pr.checks.failed", ev("pr.checks.failed", "h2:fp"), e.now())
		e.mu.Unlock()
		observe(e, ev("pr.checks.failed", "h2"))
	}
	e.Tick(context.Background())
	sink.onInject, sink.injectErr = nil, nil
	observe(e, ev("pr.checks.failed", "h2"))
	e.Tick(context.Background())
	if len(sink.told) != 0 {
		t.Fatalf("h2, told by the watch, came again from the built-in: %v", sink.told)
	}
}

func TestAnEmptyPurposeRetiresNoWatch(t *testing.T) {
	e, _, _ := newTestEngine(&fakeSource{}, &fakeSink{answer: Wait})
	if _, err := e.Subscribe(context.Background(), Request{Owner: "a", Source: "fake", Ref: "o/r#1", Types: []string{"pr.merged"}}); err != nil {
		t.Fatal(err)
	}
	e.SyncBuiltins("", nil)
	if len(e.List("a")) != 1 {
		t.Fatal("SyncBuiltins with no purpose retired a session's own watch")
	}
}

func TestAFallingCountIsSaved(t *testing.T) {
	e, st, _ := newTestEngine(&fakeSource{}, &fakeSink{answer: Wait})
	e.SyncBuiltins("review", []BuiltinSpec{{Subject: bSubject, Owner: "a", Types: []string{"pr.review.*"}}})
	observe(e, threadsEv("1", 3))
	observe(e, threadsEv("1", 2))
	if p := st.st.Subs[0].Pending; len(p) != 1 || p[0].Count != 2 {
		t.Fatalf("on disk: %+v", p)
	}
}

func TestARouteChangedWhileReadinessWasAskedIsNotDeliveredTheOldWay(t *testing.T) {
	sink := &fakeSink{answer: Ready}
	e, _, _ := newTestEngine(&fakeSource{}, sink)
	sp := ciSpec("a")
	e.SyncBuiltins("ci", []BuiltinSpec{sp})
	observe(e, ev("pr.checks.failed", "h1"))
	sink.onReady = func() {
		sp.Notify = NotifyMember
		e.SyncBuiltins("ci", []BuiltinSpec{sp})
	}
	e.Tick(context.Background())
	if len(sink.told) != 0 {
		t.Fatalf("injected into the session after the route moved to the member: %v", sink.told)
	}
	sink.onReady = nil
	e.Tick(context.Background())
	if strings.Join(sink.member, ",") != "a:pr.checks.failed:h1" {
		t.Fatalf("member = %v", sink.member)
	}
}

func TestAClosedPRsLaterUpdatesAreNotANewClose(t *testing.T) {
	now := time.Now()
	var cur json.RawMessage
	version := func(pr branchpr.PR) string {
		evs, next, _ := PRConditions("bitbucket:w/r#1", &pr, cur, now)
		cur = next
		for _, e := range evs {
			if e.Type == "pr.merged" || e.Type == "pr.closed" {
				return e.Type + "@" + e.Version
			}
		}
		return ""
	}
	// Bitbucket reports its last update as the close time: a comment after the decline moves it.
	got := []string{
		version(branchpr.PR{State: "closed", ClosedAt: "u1"}),
		version(branchpr.PR{State: "closed", ClosedAt: "u2"}),
		version(branchpr.PR{State: "open"}),
		version(branchpr.PR{State: "closed", ClosedAt: "u3"}),
		version(branchpr.PR{State: "merged", ClosedAt: "u4"}),
		version(branchpr.PR{State: "merged", ClosedAt: "u5"}),
	}
	if strings.Join(got, ",") != "pr.closed@u1,pr.closed@u1,,pr.closed@u3,pr.merged@u4,pr.merged@u4" {
		t.Fatalf("versions = %v", got)
	}
}

// The close time of every provider but Bitbucket is a real one: a PR reopened and closed again between two observations is a
// new close even though the cursor never saw it open, and an older or missing close time (a lite
// read, a stale answer) moves nothing.
func TestAPRClosedAgainBetweenObservationsIsANewClose(t *testing.T) {
	for _, subject := range []SubjectID{"github:o/r#1", "gitlab:gl.example/g/p#1:0011aabb", "gitea:gt.example/o/r#1:0011aabb"} {
		t.Run(sourceOf(subject), func(t *testing.T) { checkClosedAgain(t, subject) })
	}
}

func checkClosedAgain(t *testing.T, subject SubjectID) {
	now := time.Now()
	var cur json.RawMessage
	version := func(pr branchpr.PR) string {
		evs, next, _ := PRConditions(subject, &pr, cur, now)
		cur = next
		for _, e := range evs {
			if e.Type == "pr.merged" || e.Type == "pr.closed" {
				return e.Type + "@" + e.Version
			}
		}
		return ""
	}
	got := []string{
		version(branchpr.PR{State: "closed", ClosedAt: "2026-12-03T10:00:00Z"}),
		version(branchpr.PR{State: "closed", ClosedAt: "2026-12-03T10:00:00Z"}),
		version(branchpr.PR{State: "closed", ClosedAt: "2026-12-03T11:00:00Z"}), // reopened and closed again
		version(branchpr.PR{State: "closed", ClosedAt: "2026-12-03T10:30:00Z"}), // a stale answer
		version(branchpr.PR{State: "closed"}),                                   // no close time
		version(branchpr.PR{State: "merged", ClosedAt: "2026-12-03T12:00:00Z"}),
	}
	want := "pr.closed@2026-12-03T10:00:00Z,pr.closed@2026-12-03T10:00:00Z,pr.closed@2026-12-03T11:00:00Z," +
		"pr.closed@2026-12-03T11:00:00Z,pr.closed@2026-12-03T11:00:00Z,pr.merged@2026-12-03T12:00:00Z"
	if strings.Join(got, ",") != want {
		t.Fatalf("versions = %v", got)
	}
}

// GitLab writes a close before its time, so the version of a close can be "" for good. A later
// close is compared with what a shared record knows: the time that arrived afterwards, or an earlier
// close's. A bare read's time is not taken for the close's own.
func TestAPRCloseFirstReadWithoutItsTimeCanCloseAgain(t *testing.T) {
	const first, second, third = "2026-12-03T10:00:00Z", "2026-12-03T11:00:00Z", "2026-12-03T12:00:00Z"
	for _, c := range []struct {
		name   string
		cursor string
		reads  []branchpr.PR
		want   []string
	}{
		{"bare reads", "", []branchpr.PR{{}, {ClosedAt: first}, {ClosedAt: second}}, []string{"", "", ""}},
		{"named by a record", "", []branchpr.PR{{}, {ClosedSeen: first}, {ClosedAt: second}},
			[]string{"", "", second}},
		{"an earlier close the record knows of", `{"closed":"closed"}`,
			[]branchpr.PR{{ClosedAt: second, ClosedAfter: first}}, []string{second}},
		{"a version that is no time", "",
			[]branchpr.PR{{ClosedAt: "after:" + first}, {ClosedAt: "after:" + first, ClosedSeen: second}, {ClosedAt: third}},
			[]string{"after:" + first, "after:" + first, third}},
		{"cursor without a seen time", `{"closed":"closed","closed_at":"` + first + `"}`,
			[]branchpr.PR{{ClosedAt: second}}, []string{second}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cur := json.RawMessage(c.cursor)
			var got []string
			for _, pr := range c.reads {
				pr.State = "closed"
				evs, next, _ := PRConditions("gitlab:gl.example/g/p#1:0011aabb", &pr, cur, time.Now())
				cur = next
				if len(evs) != 1 || evs[0].Type != "pr.closed" {
					t.Fatalf("events = %v", evs)
				}
				got = append(got, evs[0].Version)
			}
			if !slices.Equal(got, c.want) {
				t.Fatalf("versions = %q, want %q", got, c.want)
			}
		})
	}
}

// Bitbucket reports its last update as the close time, and a comment on a closed PR moves it to a
// later real timestamp: one close is one event whatever the later times are.
func TestABitbucketClosedPRsLaterRealUpdateTimesAreNotANewClose(t *testing.T) {
	now := time.Now()
	var cur json.RawMessage
	version := func(pr branchpr.PR) string {
		evs, next, _ := PRConditions("bitbucket:w/r#1", &pr, cur, now)
		cur = next
		for _, e := range evs {
			if e.Type == "pr.merged" || e.Type == "pr.closed" {
				return e.Version
			}
		}
		return ""
	}
	got := []string{
		version(branchpr.PR{State: "closed", ClosedAt: "2026-12-03T10:00:00Z"}),
		version(branchpr.PR{State: "closed", ClosedAt: "2026-12-03T11:00:00Z"}),
		version(branchpr.PR{State: "closed", ClosedAt: "2026-12-03T12:00:00Z"}),
	}
	if strings.Join(got, ",") != strings.Repeat("2026-12-03T10:00:00Z,", 2)+"2026-12-03T10:00:00Z" {
		t.Fatalf("versions = %v", got)
	}
}

func TestAMemberBuiltinLeavingTheSetDeliversWhatItOwesFirst(t *testing.T) {
	sink := &fakeSink{notifyErr: errors.New("outbox down")}
	e, _, _ := newTestEngine(&fakeSource{}, sink)
	sp := BuiltinSpec{Subject: bSubject, Owner: "a", Types: []string{"pr.merged"}, Notify: NotifyMember}
	e.SyncBuiltins("n", []BuiltinSpec{sp})
	observe(e) // first seen open
	observe(e, ev("pr.merged", "t"))
	e.Tick(context.Background()) // the outbox fails
	e.SyncBuiltins("n", nil)     // the session was archived meanwhile
	sink.notifyErr = nil
	e.Tick(context.Background())
	e.SyncBuiltins("n", nil)
	e.Tick(context.Background())
	if strings.Join(sink.member, ",") != "a:pr.merged:t" {
		t.Fatalf("member = %v", sink.member)
	}
	if e.subIndexLocked(BuiltinID("n", bSubject)) >= 0 {
		t.Fatal("still live once delivered and out of the set")
	}
	if _, ok := e.state.Retired[BuiltinID("n", bSubject)]; !ok {
		t.Fatal("not retired with its record once delivered")
	}
}

func TestASessionBuiltinLeavingTheSetOwesNothingMore(t *testing.T) {
	sink := &fakeSink{answer: Wait}
	e, _, _ := newTestEngine(&fakeSource{}, sink)
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	observe(e, ev("pr.checks.failed", "h1"))
	e.SyncBuiltins("ci", nil) // the session no longer holds the PR
	sink.answer = Ready
	e.Tick(context.Background())
	if len(sink.told) != 0 || e.subIndexLocked(BuiltinID("ci", bSubject)) >= 0 {
		t.Fatalf("a session no longer holding the PR was told %v", sink.told)
	}
}

// The cursor remembers whether the open PR's checks still run, which is what keeps an idle owner
// waiting for the CI notice; a merged PR or finished checks clear it.
func TestPRConditionsRecordRunningChecks(t *testing.T) {
	now := time.Now()
	pending := func(raw json.RawMessage, pr branchpr.PR) bool {
		_, next, _ := PRConditions("github:o/r#1", &pr, raw, now)
		var c PRCursor
		_ = json.Unmarshal(next, &c)
		return c.ChecksPending
	}
	if !pending(nil, branchpr.PR{State: "open", Head: "h", Checks: "pending", ChecksPending: true}) {
		t.Fatal("running checks were not recorded")
	}
	if pending(nil, branchpr.PR{State: "open", Head: "h", Checks: "failure"}) {
		t.Fatal("finished checks are recorded as running")
	}
	if pending(nil, branchpr.PR{State: "merged", ChecksPending: true}) {
		t.Fatal("a merged PR is recorded as having running checks")
	}
}

// A push whose checks do not exist yet must not read as settled (the owner would be let go before
// the result), only finished checks of the same head release a running state, and a state that
// is not refreshed stops holding after checksPendingTTL.
func TestChecksRunningStateAcrossAPush(t *testing.T) {
	now := time.Now()
	step := func(raw json.RawMessage, pr branchpr.PR, at time.Time) (bool, json.RawMessage) {
		_, next, _ := PRConditions("github:o/r#1", &pr, raw, at)
		var c PRCursor
		_ = json.Unmarshal(next, &c)
		return c.ChecksPending, next
	}
	_, cur := step(nil, branchpr.PR{State: "open", Head: "h1", Checks: "success"}, now)
	if on, c2 := step(cur, branchpr.PR{State: "open", Head: "h2"}, now); !on {
		t.Fatal("a new head with no checks reported yet is not held")
	} else if on, c3 := step(c2, branchpr.PR{State: "open", Head: "h2"}, now.Add(time.Minute)); !on {
		t.Fatal("the running state dropped while the same head still reports nothing")
	} else if on, _ := step(c3, branchpr.PR{State: "open", Head: "h2", Checks: "success"}, now.Add(2*time.Minute)); on {
		t.Fatal("finished checks of the same head did not release it")
	}
	// A repository without CI reports no check for ever: held while the head is new, let go after.
	_, cur = step(nil, branchpr.PR{State: "open", Head: "h3"}, now)
	if on, _ := step(cur, branchpr.PR{State: "open", Head: "h3"}, now.Add(checksUnreportedGrace-time.Minute)); !on {
		t.Fatal("released inside the grace")
	}
	if on, _ := step(cur, branchpr.PR{State: "open", Head: "h3"}, now.Add(checksUnreportedGrace+time.Minute)); on {
		t.Fatal("a head that never reports a check is held for ever")
	}
	// An unrefreshed observation is not held forever.
	e, _, c := newTestEngine(&fakeSource{}, &fakeSink{answer: Wait})
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	_, raw := step(nil, branchpr.PR{State: "open", Head: "h", Checks: "pending", ChecksPending: true}, c.now())
	e.mu.Lock()
	e.state.Cursors[bSubject] = raw
	e.mu.Unlock()
	if w, _, _ := e.Wakers("a"); w != 1 {
		t.Fatalf("fresh running state not held: %d", w)
	}
	c.add(checksPendingTTL + time.Minute)
	if w, _, _ := e.Wakers("a"); w != 0 {
		t.Fatalf("a stale running state still holds: %d", w)
	}
}

// A read that says nothing of the reviews neither tells the change request nor ends it: the read
// after it is no new one. A close ends it all the same.
func TestPRConditionsHoldAChangeRequestThroughAnUnreadReview(t *testing.T) {
	now := time.Now()
	var cur json.RawMessage
	read := func(pr branchpr.PR) string {
		var evs []Event
		evs, cur, _ = PRConditions(bSubject, &pr, cur, now)
		for _, e := range evs {
			if e.Type == "pr.review.changes_requested" {
				return e.Version
			}
		}
		return ""
	}
	requested := branchpr.PR{State: "open", ChangesRequested: true}
	unread := branchpr.PR{State: "open", ReviewUnread: true}
	for i, c := range []struct {
		pr   branchpr.PR
		want string
	}{{unread, ""}, {requested, "1"}, {unread, ""}, {requested, "1"}, {branchpr.PR{State: "open"}, ""}, {unread, ""}, {requested, "2"},
		{branchpr.PR{State: "closed", ReviewUnread: true}, ""}, {unread, ""}} {
		if got := read(c.pr); got != c.want {
			t.Fatalf("read %d: version %q, want %q", i, got, c.want)
		}
	}
}

// A failed read of the checks keeps what was seen running, under the time it was seen, past the grace
// of a new head; a read that answers settles it.
func TestPRConditionsFailedChecksReadKeepsThemRunning(t *testing.T) {
	start := time.Now()
	var raw json.RawMessage
	read := func(at time.Duration, pr branchpr.PR) PRCursor {
		pr.State, pr.Head = "open", "h1"
		_, raw, _ = PRConditions(bSubject, &pr, raw, start.Add(at))
		var cur PRCursor
		if err := json.Unmarshal(raw, &cur); err != nil {
			t.Fatal(err)
		}
		return cur
	}
	failed := branchpr.PR{ChecksCount: branchpr.ChecksCount{ReadFailed: true}}
	seen := read(20*time.Minute, branchpr.PR{Checks: "pending", ChecksPending: true}).ChecksAt
	for _, at := range []time.Duration{40 * time.Minute, 41 * time.Minute} {
		if cur := read(at, failed); !cur.ChecksPending || !cur.ChecksAt.Equal(seen) {
			t.Fatalf("after a failed read: %+v, want running as of %v", cur, seen)
		}
	}
	if cur := read(42*time.Minute, branchpr.PR{Checks: "success"}); cur.ChecksPending {
		t.Fatal("still running after an answer")
	}
	if cur := read(43*time.Minute, failed); cur.ChecksPending {
		t.Fatal("a failed read made settled checks run")
	}
}

// Neither a read that fails inside a new head's grace nor a cache that keeps giving its last answer
// moves the time the checks were seen running, so the owner is let go; an hour's rate limit is
// still waited out, and a new head has its own grace.
func TestChecksHoldEndsWithoutANewRead(t *testing.T) {
	start := time.Now()
	run := func(steps ...func(time.Time) branchpr.PR) *Engine {
		e, _, c := newTestEngine(&fakeSource{}, &fakeSink{answer: Wait})
		c.t = start
		e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
		for _, step := range steps {
			pr := step(c.t)
			pr.State = "open"
			e.ObserveBuiltin(bSubject, func(cur json.RawMessage) ([]Event, json.RawMessage, bool) {
				return PRConditions(bSubject, &pr, cur, c.t)
			})
			c.add(time.Minute)
		}
		return e
	}
	repeat := func(n int, step func(time.Time) branchpr.PR) []func(time.Time) branchpr.PR {
		return slices.Repeat([]func(time.Time) branchpr.PR{step}, n)
	}
	held := func(e *Engine) bool { w, _, _ := e.Wakers("a"); return w == 1 }
	running := func(at time.Time) branchpr.PR {
		return branchpr.PR{Head: "h1", Checks: "pending", ChecksPending: true, ObservedAt: at}
	}
	failed := func(head string) func(time.Time) branchpr.PR {
		return func(at time.Time) branchpr.PR {
			return branchpr.PR{Head: head, ObservedAt: at, ChecksCount: branchpr.ChecksCount{ReadFailed: true}}
		}
	}
	ttl := int(checksPendingTTL / time.Minute)
	if e := run(append(repeat(1, running), repeat(ttl-2, failed("h1"))...)...); !held(e) {
		t.Error("failed reads ended the wait early")
	}
	if e := run(append(repeat(1, running), repeat(ttl, failed("h1"))...)...); held(e) {
		t.Error("failed reads inside the grace put off the end of the wait")
	}
	if e := run(slices.Concat(repeat(1, running), repeat(ttl-5, failed("h1")), repeat(10, failed("h2")))...); !held(e) {
		t.Error("a new head whose checks could not be read has no grace of its own")
	}
	cached := func(time.Time) branchpr.PR { return running(start) }
	if e := run(repeat(75, cached)...); !held(e) {
		t.Error("a cached answer let go within an hour's rate limit")
	}
	if e := run(repeat(int(checksSilentMax/time.Minute)+2, cached)...); held(e) {
		t.Error("one cached answer holds the owner for good")
	}
}

// A finished failure stands through reads that get no answer about the checks: it is still owed to an
// owner not told yet, holds one that was told no longer, and is gone with a push or another result.
func TestAFinishedFailureOutlivesUnreadChecks(t *testing.T) {
	failure := branchpr.PR{Head: "h1", Checks: "failure", FailingChecks: []branchpr.Check{{Name: "unit", URL: "https://ci/1"}}}
	unread := func(head string) branchpr.PR {
		return branchpr.PR{Head: head, ChecksCount: branchpr.ChecksCount{ReadFailed: true}}
	}
	passed := branchpr.PR{Head: "h1", Checks: "success"}
	for _, c := range []struct {
		name  string
		first Readiness
		reads []branchpr.PR
		held  bool
		told  string
	}{
		{"owed", Wait, []branchpr.PR{failure, unread("h1"), unread("h1")}, true, "a:pr.checks.failed:h1"},
		{"told", Ready, []branchpr.PR{failure, unread("h1")}, false, "a:pr.checks.failed:h1"},
		{"passed since", Wait, []branchpr.PR{failure, passed, unread("h1")}, false, ""},
		{"pushed since", Wait, []branchpr.PR{failure, unread("h2")}, true, ""}, // the new head's grace
	} {
		sink := &fakeSink{answer: c.first}
		e, _, clk := newTestEngine(&fakeSource{}, sink)
		e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
		var last []Event
		for _, pr := range c.reads {
			pr.State = "open"
			e.ObserveBuiltin(bSubject, func(cur json.RawMessage) (evs []Event, next json.RawMessage, ok bool) {
				last, next, ok = PRConditions(bSubject, &pr, cur, clk.t)
				return last, next, ok
			})
			e.Tick(context.Background())
			clk.add(time.Minute)
		}
		if w, _, _ := e.Wakers("a"); (w == 1) != c.held {
			t.Errorf("%s: watches = %d, want held %v", c.name, w, c.held)
		}
		if c.told != "" && (len(last) != 1 || len(last[0].Data) != 1 || last[0].Data[0].Text != "unit") {
			t.Errorf("%s: events = %+v, want the failure with its check", c.name, last)
		}
		sink.answer = Ready
		e.Tick(context.Background())
		if got := strings.Join(sink.told, ","); got != c.told {
			t.Errorf("%s: told %q, want %q", c.name, got, c.told)
		}
	}
}

// A change request the owner was not told holds it while the reads say nothing of the reviews, until
// one tells or crUnreadTTL passes; one it was told holds nothing.
func TestUnreadReviewsHoldTheOwnerOfAnOwedRequest(t *testing.T) {
	requested, unread, settled := branchpr.PR{State: "open", ChangesRequested: true}, branchpr.PR{State: "open", ReviewUnread: true}, branchpr.PR{State: "open"}
	for _, c := range []struct {
		name   string
		answer Readiness
		reads  []branchpr.PR
		wait   time.Duration
		held   bool
	}{
		{"owed", Wait, []branchpr.PR{requested, unread, unread}, 0, true},
		{"past the time", Wait, []branchpr.PR{requested, unread}, crUnreadTTL, false},
		{"withdrawn", Wait, []branchpr.PR{requested, unread, settled}, 0, false},
		{"withdrawn, unread again", Wait, []branchpr.PR{requested, unread, settled, unread}, 0, false},
		{"seen again", Wait, []branchpr.PR{requested, unread, requested}, 0, true},
		{"merged", Wait, []branchpr.PR{requested, unread, {State: "merged", ReviewUnread: true}}, 0, false},
		{"told", Ready, []branchpr.PR{requested, unread}, 0, false},
	} {
		e, _, clk := newTestEngine(&fakeSource{}, &fakeSink{answer: c.answer})
		spec := ciSpec("a")
		spec.Types = []string{typeChangesRequested}
		e.SyncBuiltins("review", []BuiltinSpec{spec})
		for _, pr := range c.reads {
			e.ObserveBuiltin(bSubject, func(cur json.RawMessage) ([]Event, json.RawMessage, bool) {
				return PRConditions(bSubject, &pr, cur, clk.t)
			})
			e.Tick(context.Background())
			clk.add(time.Minute)
		}
		clk.add(c.wait)
		if w, _, _ := e.Wakers("a"); (w == 1) != c.held {
			t.Errorf("%s: watches = %d, want held %v", c.name, w, c.held)
		}
	}
}

// Checks that stand still until a person acts are no result on its way.
func TestPRConditionsBlockedChecksHoldNoOwner(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		pr := branchpr.PR{State: "open", Head: "h1", Checks: "pending", ChecksPending: true, ChecksBlocked: blocked}
		_, raw, _ := PRConditions(bSubject, &pr, nil, time.Now())
		var cur PRCursor
		if err := json.Unmarshal(raw, &cur); err != nil || cur.ChecksPending == blocked {
			t.Fatalf("blocked %v: pending %v %v", blocked, cur.ChecksPending, err)
		}
	}
}

// feeder observes one head for typ and lets the built-in deliver it.
func feeder(c *clock, typ string) func(*Engine, string) {
	return func(e *Engine, head string) {
		observe(e, ev(typ, head))
		c.add(time.Minute)
		e.Tick(context.Background())
	}
}

func toldHeadsOf(e *Engine, typ string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.state.Subs[e.subIndexLocked(BuiltinID("ci", bSubject))].ToldHeads[typ])
}

// #6945: a force-push back to a head told earlier repeats nothing, across a retire and a restart.
func TestBuiltinRemembersEarlierHeads(t *testing.T) {
	for _, typ := range []string{typeChecksFailed, typeReady} {
		sink := &fakeSink{answer: Ready}
		e, st, c := newTestEngine(&fakeSource{}, sink)
		spec := ciSpec("a")
		spec.Types = []string{typ}
		e.SyncBuiltins("ci", []BuiltinSpec{spec})
		feed := feeder(c, typ)
		feed(e, "h1")
		feed(e, "h2")
		feed(e, "h1")
		e.SyncBuiltins("ci", nil)
		e2 := New(st, sink, &fakeSource{})
		e2.now = c.now
		e2.SyncBuiltins("ci", []BuiltinSpec{spec})
		feed(e2, "h3")
		feed(e2, "h2")
		feed(e2, "h1")
		want := "a:" + typ + ":h1,a:" + typ + ":h2,a:" + typ + ":h3"
		if got := strings.Join(sink.told, ","); got != want {
			t.Fatalf("told = %s, want %s", got, want)
		}
	}
}

func TestBuiltinToldHeadsAreBounded(t *testing.T) {
	sink := &fakeSink{answer: Ready}
	e, _, c := newTestEngine(&fakeSource{}, sink)
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	feed := feeder(c, typeChecksFailed)
	for i := range toldHeads + 1 {
		feed(e, "h"+strconv.Itoa(i))
	}
	n := len(sink.told)
	feed(e, "h1") // the oldest of the toldHeads remembered
	if len(sink.told) != n {
		t.Fatalf("a remembered head was told again: %v", sink.told[n:])
	}
	feed(e, "h0")
	if len(sink.told) != n+1 {
		t.Fatalf("a head past the bound was not told: %v", sink.told)
	}
	if got := toldHeadsOf(e, typeChecksFailed); len(got) != toldHeads {
		t.Fatalf("told heads = %v", got)
	}
}

// A delivery that failed, or a claim that could not be saved, remembers nothing and pushes no
// told head out of a full record.
func TestBuiltinClaimNotDeliveredLeavesTheToldHeads(t *testing.T) {
	for _, saveFails := range []bool{false, true} {
		sink := &fakeSink{answer: Ready}
		e, st, c := newTestEngine(&fakeSource{}, sink)
		e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
		feed := feeder(c, typeChecksFailed)
		for i := range toldHeads {
			feed(e, "h"+strconv.Itoa(i))
		}
		before := toldHeadsOf(e, typeChecksFailed)
		observe(e, ev(typeChecksFailed, "new"))
		if saveFails {
			st.fail = errors.New("disk full")
		} else {
			sink.injectErr = errors.New("busy")
		}
		e.Tick(context.Background())
		if got := toldHeadsOf(e, typeChecksFailed); !slices.Equal(got, before) {
			t.Fatalf("save fails %v: told heads = %v, want %v", saveFails, got, before)
		}
	}
}

// A claim lost to a crash before its injection is not a told head: the head is told when a
// force-push brings it back.
func TestBuiltinClaimLostToACrashIsToldWhenTheHeadReturns(t *testing.T) {
	sink := &fakeSink{answer: Ready}
	e, st, c := newTestEngine(&fakeSource{}, sink)
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	observe(e, ev(typeChecksFailed, "h1"))
	var disk []byte
	sink.onInject = func() {
		s, _ := st.Load()
		disk, _ = json.Marshal(s)
	}
	e.Tick(context.Background())
	var snap State
	if err := json.Unmarshal(disk, &snap); err != nil {
		t.Fatal(err)
	}
	after := &fakeSink{answer: Ready}
	e2, st2, c2 := newTestEngine(&fakeSource{}, after)
	c2.t = c.now()
	st2.st, st2.saved = snap, 1
	e2.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	feed := feeder(c2, typeChecksFailed)
	feed(e2, "h2")
	feed(e2, "h1")
	if got := strings.Join(after.told, ","); got != "a:pr.checks.failed:h2,a:pr.checks.failed:h1" {
		t.Fatalf("told = %s", got)
	}
}

// Every other way of being sure a head was told remembers it too: history at first sight, and
// the tomb of a session's watch.
func TestBuiltinRemembersHistoryAndTombedHeads(t *testing.T) {
	sink := &fakeSink{answer: Ready}
	e, _, c := newTestEngine(&fakeSource{}, sink)
	spec := ciSpec("a")
	spec.Baseline = []string{typeChecksFailed}
	e.SyncBuiltins("ci", []BuiltinSpec{spec})
	feed := feeder(c, typeChecksFailed)
	feed(e, "old") // history
	e.mu.Lock()
	e.addTombLocked("a", typeChecksFailed, ev(typeChecksFailed, "watched"), e.now())
	e.mu.Unlock()
	feed(e, "watched")
	feed(e, "h1")
	feed(e, "old")
	feed(e, "watched")
	if got := strings.Join(sink.told, ","); got != "a:pr.checks.failed:h1" {
		t.Fatalf("told = %s", got)
	}
}

// A head observed again while its delivery runs, with a remembered head in between, goes out
// once, also after a crash that lost the delivery's result.
func TestBuiltinHeadSeenAgainDuringItsDeliveryIsToldOnce(t *testing.T) {
	sink := &fakeSink{answer: Ready}
	e, st, c := newTestEngine(&fakeSource{}, sink)
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	feed := feeder(c, typeChecksFailed)
	feed(e, "h1")
	var disk State
	sink.onInject = func() {
		sink.onInject = nil
		observe(e, ev(typeChecksFailed, "h1"))
		observe(e, ev(typeChecksFailed, "h2"))
		disk, _ = st.Load()
	}
	feed(e, "h2")
	c.add(time.Minute)
	e.Tick(context.Background())
	e2, st2, c2 := newTestEngine(&fakeSource{}, sink)
	c2.t = c.now()
	st2.st, st2.saved = disk, 1
	c2.add(time.Minute)
	e2.Tick(context.Background())
	if got := strings.Join(sink.told, ","); got != "a:pr.checks.failed:h1,a:pr.checks.failed:h2" {
		t.Fatalf("told = %s", got)
	}
}

// A close counts as made after a read only past the slack a forge's clock is allowed.
func TestClosedSinceAllowsForAForgesClock(t *testing.T) {
	read := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		source, closedAt string
		read             time.Time
		want             bool
	}{
		{"gitea", "2026-09-01T00:05:00Z", read, false},
		{"gitea", "2026-09-01T00:05:01Z", read, true},
		{"gitlab", "2026-08-31T23:00:00Z", read, false},
		{"gitlab", "2026-09-01T01:00:00Z", time.Time{}, false},
		{"gitlab", "after:2026-09-01T01:00:00Z#x", read, false},
		{"bitbucket", "2026-09-01T01:00:00Z", read, false},
	} {
		if got := ClosedSince(c.source, c.closedAt, c.read); got != c.want {
			t.Errorf("ClosedSince(%s, %s, %v) = %v, want %v", c.source, c.closedAt, c.read, got, c.want)
		}
	}
}

// A newer state takes the place of the one that waited, not a later place in time.
func TestBuiltinKeepsSinceWhenItWaits(t *testing.T) {
	e, _, _ := newTestEngine(&fakeSource{}, &fakeSink{answer: Wait})
	e.SyncBuiltins("ci", []BuiltinSpec{ciSpec("a")})
	first := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)
	for i, v := range []string{"h1", "h2", "h3"} {
		next := ev("pr.checks.failed", v)
		next.At = first.Add(time.Duration(i) * time.Minute)
		observe(e, next)
	}
	if at, ok := e.WaitsSince("a"); !ok || !at.Equal(first) {
		t.Errorf("waits since %v %v, want %v", at, ok, first)
	}
}
