package watch

import (
	"context"
	"errors"
	"reflect"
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
	f.bodies[statusPath] = map[string]any{"statuses": []any{map[string]any{"context": "ci/x", "state": "pending"}}}
	f.bodies[reviewsPath] = []any{}
	g := newTestGitHub(t, f)

	_, cur, hint, err := g.Poll(context.Background(), "github:o/r#7", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := &SubjectView{Title: "Add the thing", State: ViewOpen, Merge: MergeMergeable,
		Checks: ViewChecks{State: ChecksRunning, Total: 4, Pending: 2, Failed: 1}}
	if !reflect.DeepEqual(hint.View, want) {
		t.Fatalf("view = %+v, want %+v", hint.View, want)
	}
	// One request per endpoint, none for the view; the second poll is all 304s.
	first := f.served[pullPath] + f.served[runsPath] + f.served[statusPath] + f.served[reviewsPath]
	if first != 4 {
		t.Fatalf("a poll made %d requests, want 4 (pull, runs, status, reviews)", first)
	}
	if _, _, _, err := g.Poll(context.Background(), "github:o/r#7", cur, nil); err != nil || f.n304 != 4 {
		t.Fatalf("second poll: err=%v 304s=%d", err, f.n304)
	}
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
		f.bodies[runsPath] = map[string]any{"check_runs": []any{}}
		f.bodies[statusPath] = map[string]any{"statuses": []any{}}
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
	f.bodies[runsPath] = map[string]any{"check_runs": []any{map[string]any{"id": 1, "status": "completed", "conclusion": "success"}}}
	f.bodies[statusPath] = map[string]any{"statuses": []any{}}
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
	pr := bbOpen()
	pr.Title = "Bitbucket title"
	b := bbSource(&pr)
	_, cur, hint, err := b.Poll(context.Background(), "bitbucket:w/r#4", nil, nil)
	want := &SubjectView{Title: "Bitbucket title", State: ViewOpen, Merge: MergeMergeable, Checks: ViewChecks{State: ChecksPassed}}
	if err != nil || !reflect.DeepEqual(hint.View, want) {
		t.Fatalf("green: %v %+v", err, hint.View)
	}

	pr.Checks, pr.ChecksPending, pr.Mergeable = "failure", true, "UNKNOWN"
	pr.FailingChecks = []branchpr.Check{{Name: "unit"}, {Name: "lint"}}
	_, cur, hint, _ = b.Poll(context.Background(), "bitbucket:w/r#4", cur, nil)
	want = &SubjectView{Title: "Bitbucket title", State: ViewOpen, Merge: MergeUnknown, Checks: ViewChecks{State: ChecksRunning, Failed: 2}}
	if !reflect.DeepEqual(hint.View, want) {
		t.Fatalf("running with failures, unknown merge: %+v", hint.View)
	}

	pr.ChecksPending, pr.Mergeable = false, "CONFLICTING"
	_, cur, hint, _ = b.Poll(context.Background(), "bitbucket:w/r#4", cur, nil)
	if hint.View.Checks.State != ChecksFailed || hint.View.Merge != MergeConflict {
		t.Fatalf("failed, conflict: %+v", hint.View)
	}

	pr.State = "merged"
	_, _, hint, _ = b.Poll(context.Background(), "bitbucket:w/r#4", cur, nil)
	if !reflect.DeepEqual(hint.View, &SubjectView{Title: "Bitbucket title", State: ViewMerged}) {
		t.Fatalf("merged: %+v", hint.View)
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
	e.Tick(ctx)
	if l := e.List("a"); !reflect.DeepEqual(l[0].View, view) {
		t.Fatalf("after a read: %+v", l[0].View)
	}

	// A failed read keeps the last view, and the error shows beside it.
	src.err = errors.New("HTTP 502")
	c.add(2 * time.Minute)
	e.Tick(ctx)
	l := e.List("a")
	if l[0].LastErr != "HTTP 502" || !reflect.DeepEqual(l[0].View, view) {
		t.Fatalf("after a failed read: err=%q view=%+v", l[0].LastErr, l[0].View)
	}

	// The view is on disk: an Agent restart shows it before the first read.
	e2 := New(st, &fakeSink{answer: Ready}, src)
	e2.now = c.now
	if l := e2.List("a"); !reflect.DeepEqual(l[0].View, view) {
		t.Fatalf("after a restart: %+v", l[0].View)
	}

	// An ended watch reports nothing of the subject, view included.
	e.state.Subs[0].Pending = []Event{{Type: EventEnded}}
	if l := e.List("a"); l[0].View != nil {
		t.Fatalf("an ended watch shows a view: %+v", l[0].View)
	}
}

// A state file written before the view existed loads, and the view appears on the next read.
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
