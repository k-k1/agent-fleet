package watch

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
)

func ghPullWith(title string, mergeable *bool, state string) map[string]any {
	p := openPull(mergeable, state)
	p["title"] = title
	return p
}

// The view comes from the reads the poll already made: the same endpoints, in the same number,
// with or without a view being asked for.
func TestGitHubViewFromTheReadsThePollAlreadyMakes(t *testing.T) {
	f := newFakeGitHub()
	f.bodies[pullPath] = ghPullWith("Add the thing", boolp(true), "clean")
	f.bodies[runsPath] = map[string]any{"total_count": 3, "check_runs": []any{
		map[string]any{"id": 1, "name": "build", "status": "completed", "conclusion": "success"},
		map[string]any{"id": 2, "name": "lint", "status": "in_progress"},
		map[string]any{"id": 3, "name": "unit", "status": "completed", "conclusion": "failure"},
	}}
	f.bodies[statusPath] = map[string]any{"total_count": 1, "statuses": []any{map[string]any{"context": "ci/x", "state": "pending"}}}
	f.bodies[reviewsPath] = []any{}
	g := newTestGitHub(t, f)

	_, cur, hint, err := g.Poll(context.Background(), "github:o/r#7", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := &SubjectView{Title: "Add the thing", State: ViewOpen, Merge: MergeMergeable, Head: "abc1234def",
		Checks: ViewChecks{State: ChecksRunning, Total: 4, Pending: 2, Failed: 1}}
	if !reflect.DeepEqual(hint.View, want) {
		t.Fatalf("view = %+v, want %+v", hint.View, want)
	}
	// Exactly the four reads the poll always made, whatever the answer: none for the view. The
	// second poll asks the same four and is answered by 304s.
	paths := []string{pullPath, runsPath, statusPath, reviewsPath}
	if !reflect.DeepEqual(sortedCopy(f.reqs), sortedCopy(paths)) {
		t.Fatalf("first poll requests = %v, want %v", f.reqs, paths)
	}
	f.reqs = nil
	if _, _, _, err := g.Poll(context.Background(), "github:o/r#7", cur, nil); err != nil || f.n304 != 4 {
		t.Fatalf("second poll: err=%v 304s=%d", err, f.n304)
	}
	if !reflect.DeepEqual(sortedCopy(f.reqs), sortedCopy(paths)) {
		t.Fatalf("second poll requests = %v, want %v", f.reqs, paths)
	}
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func TestGitHubViewMergeableNullIsUnknownAndBlockedIsNotAConflict(t *testing.T) {
	for _, c := range []struct {
		name      string
		mergeable *bool
		state     string
		want      string
	}{
		{"still computing", nil, "unknown", MergeUnknown},
		{"mergeable", boolp(true), "clean", MergeMergeable},
		{"dirty", boolp(false), "dirty", MergeConflict},
		{"false but not dirty", boolp(false), "blocked", MergeUnknown},
	} {
		f := newFakeGitHub()
		f.bodies[pullPath] = ghPullWith("t", c.mergeable, c.state)
		f.bodies[runsPath] = map[string]any{"total_count": 0, "check_runs": []any{}}
		f.bodies[statusPath] = map[string]any{"total_count": 0, "statuses": []any{}}
		f.bodies[reviewsPath] = []any{}
		_, _, hint, err := newTestGitHub(t, f).Poll(context.Background(), "github:o/r#7", nil, nil)
		if err != nil || hint.View == nil || hint.View.Merge != c.want {
			t.Fatalf("%s: err=%v view=%+v, want merge %q", c.name, err, hint.View, c.want)
		}
		// A head with no check at all has no CI state: it must not read as passed.
		if hint.View.Checks != (ViewChecks{}) {
			t.Fatalf("%s: checks = %+v", c.name, hint.View.Checks)
		}
	}
}

func TestGitHubViewOfDraftMergedAndClosed(t *testing.T) {
	f := newFakeGitHub()
	d := ghPullWith("wip", boolp(true), "draft")
	d["draft"] = true
	f.bodies[pullPath] = d
	f.bodies[runsPath] = map[string]any{"total_count": 1, "check_runs": []any{map[string]any{"id": 1, "status": "completed", "conclusion": "success"}}}
	f.bodies[statusPath] = map[string]any{"total_count": 0, "statuses": []any{}}
	f.bodies[reviewsPath] = []any{}
	g := newTestGitHub(t, f)
	_, _, hint, _ := g.Poll(context.Background(), "github:o/r#7", nil, nil)
	if hint.View == nil || hint.View.State != ViewDraft || hint.View.Checks.State != ChecksPassed {
		t.Fatalf("draft: %+v", hint.View)
	}

	f.bodies[pullPath] = map[string]any{"title": "done", "state": "closed", "merged": true}
	_, _, hint, _ = g.Poll(context.Background(), "github:o/r#7", nil, nil)
	if !reflect.DeepEqual(hint.View, &SubjectView{Title: "done", State: ViewMerged}) {
		t.Fatalf("merged: %+v", hint.View)
	}
	f.bodies[pullPath] = map[string]any{"title": "no", "state": "closed", "merged": false}
	_, _, hint, _ = g.Poll(context.Background(), "github:o/r#7", nil, nil)
	if !reflect.DeepEqual(hint.View, &SubjectView{Title: "no", State: ViewClosed}) {
		t.Fatalf("closed: %+v", hint.View)
	}
}

func TestBitbucketViewFromTheCachedRead(t *testing.T) {
	seen := time.Date(2026, 11, 12, 9, 55, 0, 0, time.UTC)
	pr := bbOpen()
	pr.Title = "Bitbucket title"
	pr.ObservedAt = seen
	pr.ChecksCount = branchpr.ChecksCount{Total: 12, Complete: true}
	reads := 0
	b := &Bitbucket{Read: func(_ context.Context, _ string, _ int) (*branchpr.PR, error) { reads++; c := *pr; return &c, nil }}
	_, cur, hint, err := b.Poll(context.Background(), "bitbucket:w/r#4", nil, nil)
	want := &SubjectView{Title: "Bitbucket title", State: ViewOpen, Merge: MergeMergeable, ReadAt: seen,
		Checks: ViewChecks{State: ChecksPassed, Total: 12}}
	if err != nil || !reflect.DeepEqual(hint.View, want) || reads != 1 {
		t.Fatalf("green: %v reads=%d %+v", err, reads, hint.View)
	}

	// Running with a failure, counted: the real count, not the length of the names list.
	pr.Checks, pr.ChecksPending = "failure", true
	pr.FailingChecks = []branchpr.Check{{Name: "unit"}}
	pr.ChecksCount = branchpr.ChecksCount{Total: 12, Failed: 3, Pending: 9, Complete: true}
	_, cur, hint, _ = b.Poll(context.Background(), "bitbucket:w/r#4", cur, nil)
	if reads != 2 || hint.View.Checks != (ViewChecks{State: ChecksRunning, Total: 12, Pending: 9, Failed: 3}) {
		t.Fatalf("running with failures: reads=%d %+v", reads, hint.View.Checks)
	}

	// An unread page of statuses: what was observed, as a lower bound, flagged partial, no total.
	pr.ChecksCount = branchpr.ChecksCount{Total: 50, Failed: 11, Pending: 2, Complete: false}
	_, cur, hint, _ = b.Poll(context.Background(), "bitbucket:w/r#4", cur, nil)
	if hint.View.Checks != (ViewChecks{State: ChecksRunning, Pending: 2, Failed: 11, Partial: true}) || hint.View.Stale {
		t.Fatalf("partial: %+v", hint.View)
	}
	// Nothing observed running or failing in the part that was read: neither passed nor running.
	pr.Checks, pr.ChecksPending, pr.FailingChecks = "pending", true, nil
	pr.ChecksCount = branchpr.ChecksCount{Total: 50, Complete: false}
	_, cur, hint, _ = b.Poll(context.Background(), "bitbucket:w/r#4", cur, nil)
	if hint.View.Checks != (ViewChecks{State: ChecksPartial, Partial: true}) {
		t.Fatalf("partial, nothing seen: %+v", hint.View.Checks)
	}
	pr.Checks, pr.ChecksPending = "failure", false
	pr.FailingChecks = []branchpr.Check{{Name: "unit"}}

	pr.ChecksPending, pr.Mergeable = false, "CONFLICTING"
	pr.ChecksCount = branchpr.ChecksCount{Total: 12, Failed: 2, Complete: true}
	_, cur, hint, _ = b.Poll(context.Background(), "bitbucket:w/r#4", cur, nil)
	if hint.View.Checks.State != ChecksFailed || hint.View.Merge != MergeConflict {
		t.Fatalf("failed, conflict: %+v", hint.View)
	}

	// The statuses and the conflict read fail while the PR itself answers: what the last view
	// showed for this head stays, marked stale, and nothing is blanked silently.
	pr.Checks, pr.Mergeable = "", "UNKNOWN"
	pr.FailingChecks = nil
	pr.ChecksCount = branchpr.ChecksCount{ReadFailed: true}
	_, cur, hint, _ = b.Poll(context.Background(), "bitbucket:w/r#4", cur, nil)
	if !hint.View.Stale || hint.View.Merge != MergeConflict || hint.View.Checks != (ViewChecks{State: ChecksFailed, Total: 12, Failed: 2}) {
		t.Fatalf("failed sub-reads: %+v", hint.View)
	}
	// A new head has nothing to keep.
	pr.Head = "deadbee"
	_, cur, hint, _ = b.Poll(context.Background(), "bitbucket:w/r#4", cur, nil)
	if !hint.View.Stale || hint.View.Merge != MergeUnknown || hint.View.Checks != (ViewChecks{}) {
		t.Fatalf("new head: %+v", hint.View)
	}

	pr.State = "merged"
	_, _, hint, _ = b.Poll(context.Background(), "bitbucket:w/r#4", cur, nil)
	if !reflect.DeepEqual(hint.View, &SubjectView{Title: "Bitbucket title", State: ViewMerged, ReadAt: seen}) {
		t.Fatalf("merged: %+v", hint.View)
	}
	pr.State = "closed"
	_, _, hint, _ = b.Poll(context.Background(), "bitbucket:w/r#4", cur, nil)
	if !reflect.DeepEqual(hint.View, &SubjectView{Title: "Bitbucket title", State: ViewClosed, ReadAt: seen}) {
		t.Fatalf("closed: %+v", hint.View)
	}
}

func TestEngineKeepsTheViewOnAFailedReadAndBlanksItForAnEndedWatch(t *testing.T) {
	view := &SubjectView{Title: "T", State: ViewOpen, Checks: ViewChecks{State: ChecksPassed}}
	src := &fakeSource{hint: Hint{After: time.Minute, View: view}}
	e, st, c := newTestEngine(src, &fakeSink{answer: Ready})
	ctx := context.Background()
	if _, err := e.Subscribe(ctx, Request{Owner: "a", Source: "fake", Ref: "o/r#1", Types: []string{"pr.merged"}}); err != nil {
		t.Fatal(err)
	}
	if l := e.List("a"); l[0].View != nil {
		t.Fatalf("a view before the first read: %+v", l[0].View)
	}
	read := c.t.UTC()
	e.Tick(ctx)
	want := *view
	want.ReadAt = read
	if l := e.List("a"); !reflect.DeepEqual(l[0].View, &want) {
		t.Fatalf("after a read: %+v", l[0].View)
	}

	// A failed read keeps the last view and the time it was read, and the error shows beside it.
	src.err = errors.New("HTTP 502")
	c.add(2 * time.Minute)
	e.Tick(ctx)
	l := e.List("a")
	if l[0].LastErr != "HTTP 502" || !reflect.DeepEqual(l[0].View, &want) {
		t.Fatalf("after a failed read: err=%q view=%+v", l[0].LastErr, l[0].View)
	}
	if !l[0].LastPoll.After(read) {
		t.Fatal("the failed read did not move LastPoll, which scheduling and the error marker rely on")
	}

	// The view and its time are on disk: an Agent restart shows them before the first read.
	e2 := New(st, &fakeSink{answer: Ready}, src)
	e2.now = c.now
	if l := e2.List("a"); !reflect.DeepEqual(l[0].View, &want) {
		t.Fatalf("after a restart: %+v", l[0].View)
	}

	// A source that says when its answer was read (a cache hit) keeps that time.
	older := read.Add(-time.Hour)
	src.err, src.hint.View = nil, &SubjectView{Title: "T", ReadAt: older}
	c.add(2 * time.Minute)
	e.Tick(ctx)
	if l := e.List("a"); !l[0].View.ReadAt.Equal(older) {
		t.Fatalf("a cached answer's time was replaced: %+v", l[0].View)
	}

	// An ended watch reports nothing of the subject, view included.
	e.state.Subs[0].Pending = []Event{{Type: EventEnded}}
	if l := e.List("a"); l[0].View != nil {
		t.Fatalf("an ended watch shows a view: %+v", l[0].View)
	}
}

func TestEngineLoadsAStateFileWithoutAView(t *testing.T) {
	src := &fakeSource{hint: Hint{After: time.Minute, View: &SubjectView{Title: "T"}}}
	e, st, c := newTestEngine(src, &fakeSink{answer: Ready})
	ctx := context.Background()
	if _, err := e.Subscribe(ctx, Request{Owner: "a", Source: "fake", Ref: "o/r#1", Types: []string{"pr.merged"}}); err != nil {
		t.Fatal(err)
	}
	for id, ss := range st.st.Subjects {
		ss.View = nil
		st.st.Subjects[id] = ss
	}
	e2 := New(st, &fakeSink{answer: Ready}, src)
	e2.now = c.now
	if l := e2.List("a"); len(l) != 1 || l[0].View != nil {
		t.Fatalf("old file: %+v", l)
	}
	e2.Tick(ctx)
	if l := e2.List("a"); l[0].View == nil || l[0].View.Title != "T" {
		t.Fatalf("after the first read: %+v", l[0].View)
	}
}

// A cursor written before the title was kept has the pull request cached with its ETag and no
// title; the same ETag would be answered 304 for ever. The first read asks without it.
func TestGitHubOldCursorGetsItsTitleOnTheFirstPoll(t *testing.T) {
	f := newFakeGitHub()
	f.bodies[pullPath] = ghPullWith("Now with a title", boolp(true), "clean")
	f.bodies[runsPath] = map[string]any{"total_count": 0, "check_runs": []any{}}
	f.bodies[statusPath] = map[string]any{"total_count": 0, "statuses": []any{}}
	f.bodies[reviewsPath] = []any{}
	g := newTestGitHub(t, f)

	// The old cursor, as the field-less JSON an old Agent wrote: the current answer's ETag, no title key.
	old := ghCursor{Pull: ghCached[ghPull]{Key: pullPath, ETag: etagOf(ghPullWith("Now with a title", boolp(true), "clean")), Val: ghPull{
		State: "open", Mergeable: boolp(true), MergeableState: "clean", HTMLURL: "https://github.com/o/r/pull/7",
	}}}
	old.Pull.Val.Head.SHA = "abc1234def"
	raw, _ := json.Marshal(old)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	delete(m["pull"].(map[string]any)["val"].(map[string]any), "title")
	delete(m, "view_v")
	raw, _ = json.Marshal(m)

	_, cur, hint, err := g.Poll(context.Background(), "github:o/r#7", raw, nil)
	if err != nil || hint.View == nil || hint.View.Title != "Now with a title" {
		t.Fatalf("first poll: err=%v view=%+v", err, hint.View)
	}
	// Once only: the pull request was read in full (200) the first time and is answered 304 now.
	servedBefore, n304Before := f.served[pullPath], f.n304
	_, _, hint, err = g.Poll(context.Background(), "github:o/r#7", cur, nil)
	if err != nil || hint.View.Title != "Now with a title" || f.served[pullPath] != servedBefore || f.n304 != n304Before+4 {
		t.Fatalf("second poll: err=%v view=%+v pull 200s %d -> %d, 304s %d -> %d (want all four answered 304)", err, hint.View, servedBefore, f.served[pullPath], n304Before, f.n304)
	}
}

func etagOf(body any) string {
	b, _ := json.Marshal(body)
	return `"` + shortHash(b) + `"`
}

// Checks past the page limit are unread: a green first page must not read as passed.
func TestGitHubViewDoesNotCallUnreadChecksPassed(t *testing.T) {
	f := newFakeGitHub()
	f.bodies[pullPath] = ghPullWith("big", boolp(true), "clean")
	f.bodies[runsPath] = map[string]any{"total_count": 150, "check_runs": []any{
		map[string]any{"id": 1, "name": "a", "status": "completed", "conclusion": "success"},
	}}
	f.bodies[statusPath] = map[string]any{"total_count": 0, "statuses": []any{}}
	f.bodies[reviewsPath] = []any{}
	// The later page comes back empty (the page limit, or checks that went away): the reported
	// total is never reached.
	f.bodies["/repos/o/r/commits/abc1234def/check-runs?per_page=100&page=2"] = map[string]any{"total_count": 150, "check_runs": []any{}}
	g := newTestGitHub(t, f)
	_, _, hint, err := g.Poll(context.Background(), "github:o/r#7", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 150 reported, 1 read, the loop stops at the empty page: 149 are unread. Nothing was seen
	// running or failing, so it is neither passed nor running, and says it is partial.
	if c := hint.View.Checks; c != (ViewChecks{State: ChecksPartial, Total: 150, Observed: 1, Partial: true}) {
		t.Fatalf("checks = %+v", c)
	}

	// Every check read: passed, with the real total.
	f.bodies[runsPath] = map[string]any{"total_count": 2, "check_runs": []any{
		map[string]any{"id": 1, "name": "a", "status": "completed", "conclusion": "success"},
		map[string]any{"id": 2, "name": "b", "status": "completed", "conclusion": "success"},
	}}
	_, _, hint, _ = g.Poll(context.Background(), "github:o/r#7", nil, nil)
	if c := hint.View.Checks; c != (ViewChecks{State: ChecksPassed, Total: 2}) {
		t.Fatalf("complete: %+v", c)
	}
}

// #5503 review: the row's view does not call a check answer confirmed when its body was not a
// whole list. The events keep their existing reading of what is there.
func TestGitHubViewMarksADefectiveCheckAnswerUnverified(t *testing.T) {
	run := func(status, conclusion string) map[string]any {
		return map[string]any{"id": 1, "name": "build", "status": status, "conclusion": conclusion}
	}
	for name, tc := range map[string]struct {
		runs, statuses map[string]any
		want           ViewChecks
	}{
		"whole and empty": {
			map[string]any{"total_count": 0, "check_runs": []any{}}, map[string]any{"total_count": 0, "statuses": []any{}},
			ViewChecks{}},
		"check runs without the array": {
			map[string]any{}, map[string]any{"total_count": 0, "statuses": []any{}},
			ViewChecks{Unverified: true}},
		"statuses without the count": {
			map[string]any{"total_count": 0, "check_runs": []any{}}, map[string]any{"statuses": []any{}},
			ViewChecks{Unverified: true}},
		"a completed run with no conclusion": {
			map[string]any{"total_count": 1, "check_runs": []any{run("completed", "")}}, map[string]any{"total_count": 0, "statuses": []any{}},
			ViewChecks{Unverified: true}},
		"a red beside a defect": {
			map[string]any{"total_count": 2, "check_runs": []any{run("completed", ""), run("completed", "failure")}}, map[string]any{},
			ViewChecks{State: ChecksFailed, Total: 1, Failed: 1, Observed: 1, Unverified: true}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeGitHub()
			f.bodies[pullPath] = openPull(boolp(true), "clean")
			f.bodies[runsPath], f.bodies[statusPath], f.bodies[reviewsPath] = tc.runs, tc.statuses, []any{}
			g := newTestGitHub(t, f)
			_, cur, hint, err := g.Poll(context.Background(), "github:o/r#7", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if hint.View.Checks != tc.want {
				t.Errorf("view = %+v, want %+v", hint.View.Checks, tc.want)
			}
			// A 304 served from the cursor keeps the verdict.
			_, _, hint, err = g.Poll(context.Background(), "github:o/r#7", cur, nil)
			if err != nil || hint.View.Checks != tc.want {
				t.Errorf("second poll: err=%v view=%+v, want %+v", err, hint.View.Checks, tc.want)
			}
		})
	}
}

// #5503 review: a pull request answer without its mergeability, head or state does not become an
// empty CI line, an "unknown" merge state or an open row. A null mergeability is GitHub's own
// "still computing" and stays a reading.
func TestGitHubViewDoesNotInventWhatTheAnswerLeftOut(t *testing.T) {
	poll := func(t *testing.T, pull map[string]any) (*SubjectView, json.RawMessage, *GitHub) {
		f := newFakeGitHub()
		f.bodies[pullPath] = pull
		f.bodies[runsPath] = map[string]any{"total_count": 0, "check_runs": []any{}}
		f.bodies[statusPath] = map[string]any{"total_count": 0, "statuses": []any{}}
		f.bodies[reviewsPath] = []any{}
		g := newTestGitHub(t, f)
		_, cur, hint, err := g.Poll(context.Background(), "github:o/r#7", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return hint.View, cur, g
	}
	full := ghPullWith("T", boolp(true), "clean")
	if v, _, _ := poll(t, full); v == nil || v.MergeUnread || v.Checks.Unverified {
		t.Errorf("a whole answer: %+v", v)
	}
	// null: still computing, a reading.
	computing := ghPullWith("T", nil, "")
	if v, _, _ := poll(t, computing); v == nil || v.MergeUnread || v.Merge != MergeUnknown {
		t.Errorf("null mergeable: %+v", v)
	}
	// absent: no reading, and a 304 served from the cursor keeps that.
	missing := ghPullWith("T", nil, "")
	delete(missing, "mergeable")
	v, cur, g := poll(t, missing)
	if v == nil || !v.MergeUnread {
		t.Errorf("a missing mergeable: %+v", v)
	}
	if _, _, h, err := g.Poll(context.Background(), "github:o/r#7", cur, nil); err != nil || h.View == nil || !h.View.MergeUnread {
		t.Errorf("second poll: err=%v view=%+v", err, h.View)
	}
	// no head: the checks were not read, which is not "no CI".
	noHead := ghPullWith("T", boolp(true), "clean")
	delete(noHead, "head")
	if v, _, _ := poll(t, noHead); v == nil || !v.Checks.Unverified {
		t.Errorf("a missing head: %+v", v)
	}
	// no state: no row to show.
	noState := ghPullWith("T", boolp(true), "clean")
	delete(noState, "state")
	if v, _, _ := poll(t, noState); v != nil {
		t.Errorf("a missing state made a view: %+v", v)
	}
}
