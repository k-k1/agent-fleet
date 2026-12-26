package assistfacts

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	storetest.Cleanup()
	os.Exit(code)
}

type fixture struct {
	t   *testing.T
	ctx context.Context
	st  *store.SQL
	mv  store.MembershipView
	now time.Time
	c   *Collector
}

func setup(t *testing.T) *fixture {
	t.Helper()
	st, err := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "sales", "Sales")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, ctx: ctx, st: st, now: time.Now().UTC().Truncate(time.Second)}
	f.mv = f.member(tn.ID, "a")
	f.c = f.collector(st)
	return f
}

func (f *fixture) collector(st store.Store) *Collector {
	return New(Reads{Store: st, Now: func() time.Time { return f.now },
		Notable: func(s string) bool { return strings.HasPrefix(s, "error") || s == "skipped_quota" },
		Hidden:  func(s store.Schedule) bool { return s.SessionMode == "wake" }})
}

func (f *fixture) member(tenant, name string) store.MembershipView {
	f.t.Helper()
	ident, err := f.st.UpsertIdentity(f.ctx, name+"@example.com", name+"-example-com", "")
	f.ok(err)
	m, err := f.st.EnsureMembership(f.ctx, ident.ID, tenant, "member")
	f.ok(err)
	return store.MembershipView{MembershipID: m.ID, TenantID: tenant}
}

func (f *fixture) ok(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) collect() Snapshot {
	f.t.Helper()
	s, err := f.c.Collect(f.ctx, f.mv)
	f.ok(err)
	return s
}

// fact answers the only fact there is.
func (f *fixture) fact() Fact {
	f.t.Helper()
	s := f.collect()
	if len(s.Facts) != 1 {
		f.t.Fatalf("facts = %+v, want one", s.Facts)
	}
	return s.Facts[0]
}

func (f *fixture) none() {
	f.t.Helper()
	if s := f.collect(); len(s.Facts) != 0 {
		f.t.Fatalf("facts = %+v, want none", s.Facts)
	}
}

func (f *fixture) source(name string) Source {
	f.t.Helper()
	for _, s := range f.collect().Sources {
		if s.Name == name {
			return s
		}
	}
	f.t.Fatalf("no source %s", name)
	return Source{}
}

func (f *fixture) reasons(want ...string) Fact {
	f.t.Helper()
	got := f.fact()
	if !reflect.DeepEqual(got.Reasons, want) {
		f.t.Fatalf("reasons = %v, want %v", got.Reasons, want)
	}
	return got
}

// --- work items ---

func (f *fixture) query(id string) {
	f.t.Helper()
	f.ok(f.st.CreateWorkItemQuery(f.ctx, store.WorkItemQuery{ID: id, MembershipID: f.mv.MembershipID, Provider: "github",
		Label: "mine " + id, Query: "is:open", Enabled: true, CreatedAt: stamp(f.now)}))
}

// fetch records a refresh of a query that found the items named "key=state".
func (f *fixture) fetch(id string, total int, items ...string) {
	f.t.Helper()
	var rows []store.WorkItem
	for _, it := range items {
		key, state, _ := strings.Cut(it, "=")
		rows = append(rows, store.WorkItem{ID: store.NewID(), MembershipID: f.mv.MembershipID, QueryID: id, Provider: "github", Kind: "issue",
			Key: key, Title: "title " + key, State: state, URL: "https://github.com/" + key, Repo: "acme/web", FetchedAt: stamp(f.now), ReadAt: f.now, Comments: -1})
	}
	_, err := f.st.ReplaceWorkItemBatch(f.ctx, f.mv.MembershipID, []string{id}, rows, store.WorkItemBatch{At: f.now,
		Fetch: map[string]store.WorkItemFetch{id: {FetchedAt: stamp(f.now), MatchTotal: total}}}, nil)
	f.ok(err)
}

func (f *fixture) fail(id string) {
	f.t.Helper()
	f.ok(f.st.RecordWorkItemFetchFailures(f.ctx, f.mv.MembershipID, f.now, []store.WorkItemFetchFailure{{QueryID: id, FetchedAt: stamp(f.now), Message: "401"}}))
}

func TestWorkItemIsOneFactWithTheSessionsStartedForIt(t *testing.T) {
	f := setup(t)
	f.query("q1")
	f.query("q2")
	f.fetch("q1", 0, "acme/web#1=open", "acme/web#2=done")
	f.fetch("q2", 0, "acme/web#1=open")
	for i, name := range []string{"old", "new"} {
		f.ok(f.st.CreateWorkItemSession(f.ctx, store.WorkItemSession{ID: name, MembershipID: f.mv.MembershipID, Provider: "github",
			ItemKey: "acme/web#1", SessionName: name, CreatedAt: stamp(f.now.Add(time.Duration(i) * time.Minute))}))
	}
	got := f.reasons("open")
	if got.Kind != KindWorkItem || got.Item != "acme/web#1" || got.ItemKind != "issue" || got.Title != "title acme/web#1" ||
		got.Seen != SeenNow || got.ObservedAt != stamp(f.now) || got.Version == "" || got.Since != stamp(f.now) {
		t.Errorf("fact = %+v", got)
	}
	if len(got.Started) != 2 || got.Started[0].Session != "new" {
		t.Errorf("started = %+v, want the newest first", got.Started)
	}
	if g := f.source(SourceWorkItems).Gaps; len(g) != 0 {
		t.Errorf("gaps = %+v", g)
	}
}

func TestWorkItemVersionFollowsItsState(t *testing.T) {
	f := setup(t)
	f.query("q")
	f.fetch("q", 0, "a#1=open")
	first := f.fact()
	f.now = f.now.Add(time.Minute)
	f.fetch("q", 0, "a#1=open")
	if again := f.fact(); again.Version != first.Version || again.Since != first.Since {
		t.Errorf("the same state got another version: %+v then %+v", first, again)
	}
	f.fetch("q", 0, "a#1=in_progress")
	moved := f.fact()
	if moved.Version == first.Version {
		t.Error("a changed state kept its version")
	}
	// Closed and reopened: the state is the same as before, the occurrence is not.
	f.now = f.now.Add(time.Minute)
	f.fetch("q", 0)
	f.none()
	f.fetch("q", 0, "a#1=in_progress")
	if back := f.fact(); back.Version == moved.Version {
		t.Error("a state that returned has the version of the one that ended")
	}
}

func TestWorkItemGapsAreNamed(t *testing.T) {
	f := setup(t)
	f.query("q")
	gap := func(want string) {
		t.Helper()
		g := f.source(SourceWorkItems).Gaps
		if len(g) != 1 || g[0].Reason != want || g[0].Key != "query:q" || g[0].Subject != "mine q" {
			t.Fatalf("gaps = %+v, want %s", g, want)
		}
	}
	gap(GapUnmeasured)
	f.fetch("q", 40, "a#1=open")
	gap(GapPartial)
	f.fetch("q", 0, "a#1=open")
	f.now = f.now.Add(freshFor + time.Second)
	gap(GapStale)
	if got := f.fact(); got.Seen != SeenLast {
		t.Errorf("seen = %s, want last", got.Seen)
	}
	f.fail("q")
	gap(GapUnreadable)
	if got := f.fact(); got.Seen != SeenLast {
		t.Errorf("seen = %s, want last", got.Seen)
	}
}

func TestWorkItemBeyondAPartialQueryKeepsItsOccurrence(t *testing.T) {
	f := setup(t)
	f.query("q")
	f.fetch("q", 40, "a#1=open")
	first := f.fact()
	f.fetch("q", 40)
	f.none()
	f.now = f.now.Add(missingKept - time.Hour)
	f.fetch("q", 40, "a#1=open")
	if got := f.fact(); got.Version != first.Version {
		t.Error("an item that was only cut off got another version")
	}
	// Seen done is an end, also in a query that leaves others out.
	f.fetch("q", 40, "a#1=done")
	f.none()
	f.fetch("q", 40, "a#1=open")
	second := f.fact()
	if second.Version == first.Version {
		t.Error("a reopened item has the version of the one that ended")
	}
	f.fetch("q", 40)
	f.none()
	f.now = f.now.Add(missingKept + time.Hour)
	f.none()
	f.fetch("q", 40, "a#1=open")
	if got := f.fact(); got.Version == second.Version {
		t.Error("a missing item is remembered for ever")
	}
}

func TestWorkItemsOfADisabledQueryAreNotTold(t *testing.T) {
	f := setup(t)
	f.query("q")
	f.fetch("q", 0, "a#1=open")
	f.fact()
	qs, err := f.st.ListWorkItemQueries(f.ctx, f.mv.MembershipID)
	f.ok(err)
	qs[0].Enabled = false
	f.ok(f.st.UpdateWorkItemQuery(f.ctx, qs[0]))
	f.none()
}

// Two queries hold one item, and the one that saw it last loses it.
func TestAnOlderObservationDoesNotTakeAnItemBack(t *testing.T) {
	f := setup(t)
	f.query("old")
	f.query("new")
	f.fetch("old", 0, "a#1=open")
	f.now = f.now.Add(5 * time.Minute)
	f.fetch("new", 0, "a#1=in_progress")
	first := f.reasons("in_progress")
	f.now = f.now.Add(time.Minute)
	f.fetch("new", 0)
	s := f.collect()
	if len(s.Facts) != 0 {
		t.Fatalf("an older state is told: %+v", s.Facts)
	}
	var g []Gap
	for _, x := range s.Sources {
		g = append(g, x.Gaps...)
	}
	if len(g) != 1 || g[0].Key != first.Key || g[0].Reason != GapStale {
		t.Fatalf("gaps = %+v, want the item as stale", g)
	}
	f.now = f.now.Add(4 * time.Minute)
	f.fetch("old", 0, "a#1=in_progress")
	if got := f.reasons("in_progress"); got.Version != first.Version {
		t.Error("a state that never changed got another version")
	}

	// Done by the newer observation: the older one does not open it again, however late.
	f.now = f.now.Add(time.Minute)
	f.fetch("new", 0, "a#1=done")
	f.none()
	f.now = f.now.Add(time.Minute)
	f.fetch("new", 0)
	f.none()
	f.now = f.now.Add(missingKept + time.Hour)
	f.none()
	f.none()
	f.fetch("old", 0, "a#1=in_progress")
	if got := f.reasons("in_progress"); got.Version == first.Version {
		t.Error("a reopened item has the version of the one that ended")
	}
}

// The older rows of a query that was off turn up again after the item has gone from every other.
func TestAnItemThatVanishedIsNotTakenBackByAQueryTurnedOnAgain(t *testing.T) {
	f := setup(t)
	f.query("old")
	f.query("new")
	enable := func(on bool) {
		t.Helper()
		q, _, err := f.st.GetWorkItemQuery(f.ctx, "old")
		f.ok(err)
		q.Enabled = on
		f.ok(f.st.UpdateWorkItemQuery(f.ctx, q))
	}
	f.fetch("old", 0, "a#1=open")
	enable(false)
	f.now = f.now.Add(time.Minute)
	f.fetch("new", 0, "a#1=open")
	f.fact()
	f.fetch("new", 0)
	f.none()
	enable(true)
	f.none()
	f.now = f.now.Add(time.Minute)
	f.fetch("old", 0, "a#1=open")
	f.reasons("open")
}

// Queries refreshed in one batch give their rows the same time.
func TestAnItemOfOneBatchIsNotTakenBackAfterItVanished(t *testing.T) {
	f := setup(t)
	f.query("old")
	f.query("new")
	enable := func(id string, on bool) {
		t.Helper()
		q, _, err := f.st.GetWorkItemQuery(f.ctx, id)
		f.ok(err)
		q.Enabled = on
		f.ok(f.st.UpdateWorkItemQuery(f.ctx, q))
	}
	f.fetch("old", 0, "a#1=open")
	f.fetch("new", 0, "a#1=open")
	f.fact()

	// Both off: nothing says that it ended, so it is told again with them.
	enable("old", false)
	enable("new", false)
	f.none()
	enable("new", true)
	first := f.fact()

	f.now = f.now.Add(time.Minute)
	f.fetch("new", 0)
	f.none()
	enable("old", true)
	f.none()
	f.now = f.now.Add(time.Minute)
	f.fetch("old", 0, "a#1=open")
	if got := f.fact(); got.Version == first.Version {
		t.Error("a reopened item has the version of the one that ended")
	}
}

func TestASupersededItemIsForgottenInTheEnd(t *testing.T) {
	f := setup(t)
	f.query("old")
	f.query("new")
	f.fetch("old", 0, "a#1=open")
	f.now = f.now.Add(time.Minute)
	f.fetch("new", 0, "a#1=in_progress")
	first := f.reasons("in_progress")
	f.fetch("new", 0)
	if s := f.collect(); len(s.Facts) != 0 {
		t.Fatalf("facts = %+v", s.Facts)
	}
	f.now = f.now.Add(missingKept + time.Hour)
	f.collect()
	f.fetch("old", 0, "a#1=in_progress")
	if got := f.reasons("in_progress"); got.Version == first.Version {
		t.Error("the version outlived missingKept")
	}
}

func TestAnOlderObservationOfTheSameStateIsToldAsLastSeen(t *testing.T) {
	f := setup(t)
	f.query("old")
	f.query("new")
	f.fetch("old", 0, "a#1=open")
	f.now = f.now.Add(time.Minute)
	f.fetch("new", 40, "a#1=open")
	first := f.fact()
	f.fetch("new", 40)
	if got := f.fact(); got.Version != first.Version || got.Seen != SeenLast {
		t.Errorf("fact = %+v, want version %s, last seen", got, first.Version)
	}
}

func TestItemKeysCompareLikeTheStoresDo(t *testing.T) {
	f := setup(t)
	f.query("q1")
	f.query("q2")
	f.fetch("q1", 0, "Acme/Web#1=open")
	f.fetch("q2", 0, "acme/web#1=open")
	session := func(name, provider, key, page string) {
		f.ok(f.st.CreateWorkItemSession(f.ctx, store.WorkItemSession{ID: name, MembershipID: f.mv.MembershipID, Provider: provider,
			ItemKey: key, SessionName: name, ItemURL: page, CreatedAt: stamp(f.now)}))
	}
	session("s1", "github", "ACME/web#1", "")
	if got := f.fact(); len(got.Started) != 1 {
		t.Errorf("started = %+v", got.Started)
	}

	f.query("lab")
	row := store.WorkItem{ID: "x", MembershipID: f.mv.MembershipID, QueryID: "lab", Provider: "gitlab", Kind: "issue", Key: "git.example/web#1",
		State: "open", URL: "http://git.example/one/web/-/issues/1", FetchedAt: stamp(f.now), ReadAt: f.now, Comments: -1}
	f.ok(f.st.ReplaceWorkItems(f.ctx, f.mv.MembershipID, []string{"lab"}, []store.WorkItem{row}))
	session("here", "gitlab", "git.example/web#1", "https://git.example/one/web/-/issues/1")
	session("unknown", "gitlab", "git.example/web#1", "")
	session("elsewhere", "gitlab", "git.example/web#1", "https://git.example/two/web/-/issues/1")
	for _, x := range f.collect().Facts {
		if x.Provider != "gitlab" {
			continue
		}
		var names []string
		for _, s := range x.Started {
			names = append(names, s.Session)
		}
		slices.Sort(names)
		if !slices.Equal(names, []string{"here", "unknown"}) {
			t.Errorf("started = %v", names)
		}
		return
	}
	t.Error("the item is not told")
}

// --- schedules ---

func (f *fixture) schedule(edit func(*store.Schedule)) store.Schedule {
	f.t.Helper()
	s := store.Schedule{ID: "s1", MembershipID: f.mv.MembershipID, TenantID: f.mv.TenantID, SpecKind: "cron", Spec: "0 9 * * *", SpecLabel: "daily",
		SessionMode: "new", Enabled: true, NextRun: stamp(f.now), CreatedAt: stamp(f.now), UpdatedAt: stamp(f.now)}
	if edit != nil {
		edit(&s)
	}
	f.ok(f.st.CreateSchedule(f.ctx, s))
	return s
}

// run records a run the way the scheduler does.
func (f *fixture) run(status string) {
	f.t.Helper()
	s, _, err := f.st.GetSchedule(f.ctx, "s1")
	f.ok(err)
	next := stamp(f.now.Add(time.Hour))
	_, err = f.st.RecordScheduleFire(f.ctx, "s1", s.Arm(), stamp(f.now), status, next, true, stamp(f.now))
	f.ok(err)
	f.ok(f.st.AppendScheduleRun(f.ctx, store.ScheduleRun{ID: store.NewID(), ScheduleID: "s1", MembershipID: f.mv.MembershipID,
		FiredAt: stamp(f.now), Status: status, Session: "sess", Slot: stamp(f.now)}, 50))
}

func TestScheduleOutcomes(t *testing.T) {
	f := setup(t)
	f.schedule(nil)
	f.none()
	f.run("fired")
	f.none()
	f.run("skipped_stopped") // the member chose not to wake the workspace
	f.none()

	f.now = f.now.Add(time.Hour)
	f.run("error:dial tcp 10.0.0.7: refused")
	failed := f.reasons(ReasonFailed)
	if b, _ := json.Marshal(failed); strings.Contains(string(b), "10.0.0.7") {
		t.Errorf("the error text is told: %s", b)
	}
	if failed.Title != "daily" || failed.Item != "s1" {
		t.Errorf("fact = %+v", failed)
	}
	if again := f.fact(); again.Version != failed.Version {
		t.Error("the same run got another version")
	}
	f.now = f.now.Add(time.Hour)
	f.run("error:dial tcp 10.0.0.7: refused")
	if next := f.reasons(ReasonFailed); next.Version == failed.Version {
		t.Error("the next failed run kept the version")
	}
	f.now = f.now.Add(time.Hour)
	f.run("skipped_quota")
	if got := f.reasons(ReasonSkipped); got.Detail != "skipped_quota" {
		t.Errorf("detail = %q", got.Detail)
	}
	f.now = f.now.Add(time.Hour)
	f.run("fired")
	f.none()

	// Delivered, and dropped before it ran: only the history says so.
	_, changed, err := f.st.MarkScheduleRunNotExecuted(f.ctx, "s1", f.mv.MembershipID, "sess", stamp(f.now), "error:not executed", "dropped")
	if err != nil || !changed {
		t.Fatalf("changed = %v, %v", changed, err)
	}
	f.reasons(ReasonFailed)
}

func TestScheduleAFailureAPersonDealtWithIsNotTold(t *testing.T) {
	f := setup(t)
	f.schedule(nil)
	f.run("error:x")
	f.reasons(ReasonFailed)
	f.ok(f.st.SetScheduleEnabled(f.ctx, "s1", f.mv.MembershipID, false, "", stamp(f.now.Add(time.Minute))))
	f.none()
	f.ok(f.st.SetScheduleEnabled(f.ctx, "s1", f.mv.MembershipID, true, stamp(f.now.Add(time.Hour)), stamp(f.now.Add(2*time.Minute))))
	f.none()
}

func TestScheduleEditedAfterItsFailureIsNotTold(t *testing.T) {
	f := setup(t)
	f.schedule(nil)
	edit := func(e func(*store.Schedule)) {
		t.Helper()
		s, _, err := f.st.GetSchedule(f.ctx, "s1")
		f.ok(err)
		from := s.Arm()
		s.UpdatedAt = stamp(f.now)
		e(&s)
		f.ok(f.st.UpdateSchedule(f.ctx, s, from))
	}
	f.run("error:x")
	f.reasons(ReasonFailed)
	f.now = f.now.Add(time.Minute)
	edit(func(s *store.Schedule) { s.Prompt = "fixed" })
	f.none()
	// An edit by a session waits for approval, and does not bring the old failure back.
	edit(func(s *store.Schedule) { s.Prompt, s.ApprovalPending = "by a session", true })
	f.reasons(ReasonApproval)
}

func TestScheduleRunCorrectedAfterAnEditIsTold(t *testing.T) {
	f := setup(t)
	f.schedule(nil)
	f.run("fired")
	slot := stamp(f.now)
	f.now = f.now.Add(time.Minute)
	s, _, err := f.st.GetSchedule(f.ctx, "s1")
	f.ok(err)
	from := s.Arm()
	s.SpecLabel, s.UpdatedAt = "renamed", stamp(f.now)
	f.ok(f.st.UpdateSchedule(f.ctx, s, from))
	_, _, err = f.st.MarkScheduleRunNotExecuted(f.ctx, "s1", f.mv.MembershipID, "sess", slot, "error:not executed", "dropped")
	f.ok(err)
	f.reasons(ReasonFailed)
	f.ok(f.st.SetScheduleEnabled(f.ctx, "s1", f.mv.MembershipID, false, "", stamp(f.now)))
	f.none()
}

func TestScheduleGateFailures(t *testing.T) {
	f := setup(t)
	f.schedule(func(s *store.Schedule) { s.GateKind, s.GateSpec = "work_items", "{}" })
	f.run("fired")
	eval := func(verdict string) {
		t.Helper()
		f.now = f.now.Add(time.Hour)
		s, _, err := f.st.GetSchedule(f.ctx, "s1")
		f.ok(err)
		ok, err := f.st.RecordScheduleGateEval(f.ctx, "s1", s.NextRun, stamp(f.now.Add(time.Hour)), stamp(f.now), verdict, "{}")
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	lose := func() {
		t.Helper()
		f.ok(f.st.AppendScheduleRun(f.ctx, store.ScheduleRun{ID: store.NewID(), ScheduleID: "s1", MembershipID: f.mv.MembershipID,
			FiredAt: stamp(f.now), Status: store.ScheduleStatusGateLost, Slot: stamp(f.now)}, 50))
	}
	eval("error:no such query")
	first := f.reasons(ReasonFailed)
	eval("error:no such query")
	if got := f.fact(); got.Version != first.Version {
		t.Error("each try of a failing gate is told as news")
	}
	s, _, err := f.st.GetSchedule(f.ctx, "s1")
	f.ok(err)
	f.ok(f.st.SetScheduleEnabled(f.ctx, "s1", f.mv.MembershipID, false, "", stamp(f.now)))
	f.none() // paused with its gate still failing
	f.ok(f.st.SetScheduleEnabled(f.ctx, "s1", f.mv.MembershipID, true, s.NextRun, stamp(f.now)))
	eval("clear")
	f.none()
	eval("error:no such query")
	if got := f.fact(); got.Version == first.Version {
		t.Error("a gate that failed again kept the version")
	}
	eval("clear")
	lose()
	f.reasons(ReasonFailed)
	resume := func() {
		t.Helper()
		f.now = f.now.Add(time.Minute)
		f.ok(f.st.SetScheduleEnabled(f.ctx, "s1", f.mv.MembershipID, false, "", stamp(f.now)))
		f.ok(f.st.SetScheduleEnabled(f.ctx, "s1", f.mv.MembershipID, true, stamp(f.now.Add(time.Hour)), stamp(f.now)))
	}
	resume()
	f.none()
	f.now = f.now.Add(time.Hour)
	lose() // the next one is lost too, before any run is recorded
	f.reasons(ReasonFailed)
	f.now = f.now.Add(time.Hour)
	f.run("fired")
	f.none()

	// Corrected, and then the gate fails: the correction must not be lost behind it.
	_, _, err = f.st.MarkScheduleRunNotExecuted(f.ctx, "s1", f.mv.MembershipID, "sess", stamp(f.now), "error:not executed", "dropped")
	f.ok(err)
	f.now = f.now.Add(time.Minute)
	f.ok(f.st.AppendScheduleRun(f.ctx, store.ScheduleRun{ID: store.NewID(), ScheduleID: "s1", MembershipID: f.mv.MembershipID,
		FiredAt: stamp(f.now), Status: "error:gate:x", Slot: stamp(f.now)}, 50))
	f.reasons(ReasonFailed)
}

func TestScheduleSpentOnceThatFailedIsTold(t *testing.T) {
	f := setup(t)
	s := f.schedule(func(s *store.Schedule) { s.SpecKind, s.Spec = "once", stamp(f.now) })
	_, err := f.st.RecordScheduleFire(f.ctx, s.ID, s.Arm(), stamp(f.now), "error:x", "", false, stamp(f.now))
	f.ok(err)
	f.reasons(ReasonFailed)
}

func TestScheduleAwaitingApproval(t *testing.T) {
	f := setup(t)
	f.schedule(func(s *store.Schedule) { s.ApprovalPending = true })
	f.reasons(ReasonApproval)
}

func TestScheduleHiddenRowIsNotTold(t *testing.T) {
	f := setup(t)
	f.schedule(func(s *store.Schedule) { s.SessionMode, s.ApprovalPending = "wake", true })
	f.none()
}

// --- queues ---

func (f *fixture) queue(edit func(*store.MemoQueue)) {
	f.t.Helper()
	f.ok(f.st.MemoTx(f.ctx, f.mv.MembershipID, func(tx store.MemoTxOps) error {
		c, err := tx.EnsureCategory("web", "chores")
		if err != nil {
			return err
		}
		q, ok, err := tx.GetQueue(c.ID)
		if err != nil {
			return err
		}
		if !ok {
			q = store.MemoQueue{CategoryID: c.ID, MembershipID: f.mv.MembershipID, AgentKind: "claude", MaxActive: 1, Batch: 1, Enabled: true,
				CreatedAt: stamp(f.now), UpdatedAt: stamp(f.now)}
		}
		if edit != nil {
			edit(&q)
		}
		return tx.PutQueue(q)
	}))
}

func (f *fixture) queueID() string {
	f.t.Helper()
	qs, err := f.st.ListMemoQueues(f.ctx, f.mv.MembershipID)
	f.ok(err)
	return qs[0].CategoryID
}

func (f *fixture) message(id, state string) {
	f.t.Helper()
	f.ok(f.st.MemoTx(f.ctx, f.mv.MembershipID, func(tx store.MemoTxOps) error {
		if err := tx.DeleteMemo(id); err != nil {
			return err
		}
		return tx.InsertMemo(store.Memo{ID: id, MembershipID: f.mv.MembershipID, Repo: "web", Category: "chores", Kind: "text", Body: "secret body " + id,
			State: state, Provenance: store.MemoProvenanceWorkspace, CreatedAt: stamp(f.now)})
	}))
}

func (f *fixture) drop(id string) {
	f.t.Helper()
	f.ok(f.st.MemoTx(f.ctx, f.mv.MembershipID, func(tx store.MemoTxOps) error { return tx.DeleteMemo(id) }))
}

func (f *fixture) queuesOn(on bool) {
	f.t.Helper()
	f.ok(f.st.SetTenantMemoQueues(f.ctx, f.mv.TenantID, on))
}

func TestQueueTellsWhatNeedsAPerson(t *testing.T) {
	f := setup(t)
	f.queuesOn(true)
	f.queue(nil)
	f.none()
	f.message("m1", store.MemoStatePending)
	f.none()
	f.message("m2", store.MemoStateHeld)
	two := f.reasons(ReasonHeld)
	if two.Title != "chores" || two.Repo != "web" || two.Item != f.queueID() || two.Messages != 1 {
		t.Errorf("fact = %+v", two)
	}
	if b, _ := json.Marshal(two); strings.Contains(string(b), "secret body") {
		t.Errorf("a message's text is told: %s", b)
	}
	f.message("m3", store.MemoStateHeld)
	three := f.fact()
	if three.Version == two.Version {
		t.Error("another message to release kept the version")
	}
	f.drop("m2")
	if got := f.fact(); got.Version != three.Version || got.Messages != 1 {
		t.Errorf("one message less is no news: %+v", got)
	}
	f.message("m4", store.MemoStateUnconfirmed)
	f.reasons(ReasonUnconfirmed, ReasonHeld)

	id := f.queueID()
	f.ok(f.st.MemoTx(f.ctx, f.mv.MembershipID, func(tx store.MemoTxOps) error {
		_, err := tx.PauseQueue(id, stamp(f.now), "three_failures")
		return err
	}))
	f.reasons(ReasonPaused, ReasonUnconfirmed, ReasonHeld)

	// Turned off by the member: only what may have run already is left to settle.
	f.queue(func(q *store.MemoQueue) { q.Enabled = false })
	f.reasons(ReasonUnconfirmed)
}

func TestQueueWaitThatEndsByItselfIsNotTold(t *testing.T) {
	f := setup(t)
	f.queuesOn(true)
	// Open for one minute a year.
	f.queue(func(q *store.MemoQueue) { q.OpenCron, q.OpenMinutes, q.TZ = "0 0 1 1 *", 1, "UTC" })
	f.message("m1", store.MemoStatePending)
	f.none()
	// A lasting reason is told although the window, too, is closed.
	f.ok(f.st.SetMemoQueueNoReport(f.ctx, f.queueID(), stamp(f.now)))
	blocked := f.reasons("no_report")
	f.ok(f.st.SetMemoQueueNoReport(f.ctx, f.queueID(), stamp(f.now.Add(time.Hour))))
	if got := f.fact(); got.Version == blocked.Version {
		t.Error("a condition that ended and came back kept the version")
	}
	f.drop("m1")
	f.none()
}

func TestQueueOfAnOrganisationThatTurnedQueuesOff(t *testing.T) {
	f := setup(t)
	f.queue(nil)
	f.message("m1", store.MemoStatePending)
	f.queuesOn(false)
	f.reasons("tenant_off")
}

// The facts are polled: reading them must not sweep, settle or write.
func TestReadingQueuesWritesNothing(t *testing.T) {
	f := setup(t)
	f.queuesOn(true)
	f.queue(nil)
	f.message("m1", store.MemoStatePending)
	f.ok(f.st.CreateMemo(f.ctx, store.Memo{ID: "sent", MembershipID: f.mv.MembershipID, Repo: "web", Kind: "text", Body: "x", CreatedAt: stamp(f.now)}))
	f.ok(f.st.MarkMemosSent(f.ctx, f.mv.MembershipID, []string{"sent"}, "2020-01-01T00:00:00Z"))
	f.c = f.collector(&brokenStore{Store: f.st, noTx: t})
	f.none()
	if _, ok, err := f.st.GetMemo(f.ctx, "sent"); err != nil || !ok {
		t.Errorf("an old sent memo was swept: %v", err)
	}
}

// --- the collection as a whole ---

type brokenStore struct {
	store.Store
	schedules, ledger error
	onRead, onQueries func()
	noTx              *testing.T
}

func (b *brokenStore) MemoTx(ctx context.Context, id string, fn func(store.MemoTxOps) error) error {
	if b.noTx != nil {
		b.noTx.Error("a read opened a transaction of the memos")
	}
	return b.Store.MemoTx(ctx, id, fn)
}

func (b *brokenStore) SweepSentMemos(ctx context.Context, before string) error {
	if b.noTx != nil {
		b.noTx.Error("a read swept the memos of every member")
	}
	return b.Store.SweepSentMemos(ctx, before)
}

func (b *brokenStore) ListSchedules(ctx context.Context, id string) ([]store.Schedule, error) {
	if b.onRead != nil {
		b.onRead()
	}
	if b.schedules != nil {
		return nil, b.schedules
	}
	return b.Store.ListSchedules(ctx, id)
}

func (b *brokenStore) ListWorkItemQueries(ctx context.Context, id string) ([]store.WorkItemQuery, error) {
	if b.onQueries != nil {
		b.onQueries()
	}
	return b.Store.ListWorkItemQueries(ctx, id)
}

func (b *brokenStore) AssistantFactLedger(ctx context.Context, id string) (string, int64, error) {
	if b.ledger != nil {
		return "", 0, b.ledger
	}
	return b.Store.AssistantFactLedger(ctx, id)
}

func TestAFailedReadIsNamedAndEndsNothing(t *testing.T) {
	f := setup(t)
	f.query("q")
	f.fetch("q", 0, "a#1=open")
	f.schedule(nil)
	f.run("error:x")
	version := func(s Snapshot, kind string) string {
		for _, x := range s.Facts {
			if x.Kind == kind {
				return x.Version
			}
		}
		return ""
	}
	first := f.collect()
	b := &brokenStore{Store: f.st, schedules: errors.New("down")}
	f.c = f.collector(b)
	s := f.collect()
	if version(s, KindSchedule) != "" || version(s, KindWorkItem) != version(first, KindWorkItem) {
		t.Errorf("facts = %+v", s.Facts)
	}
	if src := f.source(SourceSchedules); src.Read {
		t.Error("a failed read is told as read")
	}
	if src := f.source(SourceWorkItems); !src.Read {
		t.Error("one failed read took another with it")
	}
	b.schedules = nil
	if s := f.collect(); version(s, KindSchedule) != version(first, KindSchedule) {
		t.Error("a failed read ended the occurrence")
	}
}

func TestAnUnreadableLedgerIsAnError(t *testing.T) {
	f := setup(t)
	f.c = f.collector(&brokenStore{Store: f.st, ledger: errors.New("secret dsn")})
	rec := httptest.NewRecorder()
	f.c.Handle(rec, httptest.NewRequest("GET", "/api/assistant/facts", nil), store.Identity{}, f.mv)
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "secret dsn") || !strings.Contains(rec.Body.String(), `"code":"internal"`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// Facts read before another collection wrote must not take the ledger back.
func TestACollectionThatWasOvertakenReadsAgain(t *testing.T) {
	f := setup(t)
	f.query("q")
	f.fetch("q", 0, "a#1=open")
	var newer Fact
	overtaken := false
	other := f.collector(f.st)
	f.c = f.collector(&brokenStore{Store: f.st, onRead: func() {
		if overtaken {
			return
		}
		overtaken = true
		s, err := other.Collect(f.ctx, f.mv)
		f.ok(err)
		newer = s.Facts[0]
	}})
	if got := f.fact(); got.Version != newer.Version {
		t.Errorf("two collections made two versions of one occurrence: %s and %s", got.Version, newer.Version)
	}
}

// The same, when the later collection saw the end: this one must not write the start over it.
func TestAnOvertakenCollectionDoesNotReviveWhatEnded(t *testing.T) {
	f := setup(t)
	f.schedule(func(s *store.Schedule) { s.ApprovalPending = true })
	first := f.fact()
	f.query("q")
	f.fetch("q", 0, "a#1=open")
	overtaken := false
	other := f.collector(f.st)
	f.c = f.collector(&brokenStore{Store: f.st, onQueries: func() {
		if overtaken {
			return
		}
		overtaken = true // the schedules are read, the items are not
		f.ok(f.st.DeleteSchedule(f.ctx, "s1", f.mv.MembershipID))
		_, err := other.Collect(f.ctx, f.mv)
		f.ok(err)
	}})
	if got := f.fact(); got.Kind != KindWorkItem {
		t.Errorf("a schedule that is gone is told: %+v", got)
	}
	body, _, err := f.st.AssistantFactLedger(f.ctx, f.mv.MembershipID)
	if err != nil || strings.Contains(body, first.Version) {
		t.Errorf("the ledger holds what ended: %s %v", body, err)
	}
}

func TestAnotherMembersFactsStayTheirs(t *testing.T) {
	f := setup(t)
	f.query("q")
	f.fetch("q", 0, "a#1=open")
	f.schedule(func(s *store.Schedule) { s.ApprovalPending = true })
	f.queuesOn(true)
	f.queue(nil)
	f.message("m1", store.MemoStateHeld)
	if s := f.collect(); len(s.Facts) != 3 {
		t.Fatalf("facts = %+v, want one of each kind", s.Facts)
	}
	f.mv = f.member(f.mv.TenantID, "b")
	f.none()
}

func TestADamagedLedgerStartsOver(t *testing.T) {
	f := setup(t)
	if ok, err := f.st.SaveAssistantFactLedger(f.ctx, f.mv.MembershipID, "{", 0); err != nil || !ok {
		t.Fatal(ok, err)
	}
	f.none()
	if body, _, err := f.st.AssistantFactLedger(f.ctx, f.mv.MembershipID); err != nil || body != "{}" {
		t.Errorf("the ledger stays damaged while there is nothing to tell: %q %v", body, err)
	}
	f.schedule(func(s *store.Schedule) { s.ApprovalPending = true })
	if first, again := f.fact(), f.fact(); first.Version == "" || first.Version != again.Version {
		t.Errorf("versions %q and %q", first.Version, again.Version)
	}
}
