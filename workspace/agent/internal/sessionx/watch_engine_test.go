package sessionx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/jirax"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/teamsx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

type watchFixture struct {
	alive, ready map[string]bool
	sent         []string
	started      []string
}

func newWatchFixture(t *testing.T) *watchFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	f := &watchFixture{alive: map[string]bool{}, ready: map[string]bool{}}
	oa, or, ob, oi, os := watchAlive, watchReady, watchBusy, watchInject, watchStart
	watchAlive = func(m session.Meta) bool { return f.alive[m.Name] }
	watchReady = func(m session.Meta) bool { return f.ready[m.Name] }
	watchBusy = func(session.Meta) bool { return false }
	watchInject = func(name, prompt string, _ agents.Origin, _ time.Time) error {
		f.sent = append(f.sent, name+"|"+prompt)
		return nil
	}
	watchStart = func(name string) error { f.started = append(f.started, name); return nil }
	t.Cleanup(func() { watchAlive, watchReady, watchBusy, watchInject, watchStart = oa, or, ob, oi, os })
	return f
}

func TestWatchSinkWaitsForTwoReadyLooksAndStartsAStoppedOwner(t *testing.T) {
	f := newWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: t.TempDir()})
	s := newWatchSink()
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)

	if got := s.Ready("a", now); got != watch.Wait || len(f.started) != 1 {
		t.Fatalf("stopped owner: %v started=%v", got, f.started)
	}
	if s.Ready("a", now.Add(5*time.Second)); len(f.started) != 1 {
		t.Fatal("started the same owner twice")
	}
	f.alive["a"], f.ready["a"] = true, true
	if got := s.Ready("a", now.Add(10*time.Second)); got != watch.Wait {
		t.Fatalf("first ready look: %v", got)
	}
	if got := s.Ready("a", now.Add(15*time.Second)); got != watch.Ready {
		t.Fatalf("second ready look: %v", got)
	}
	if got := s.Ready("a", now.Add(20*time.Second)); got != watch.Wait {
		t.Fatalf("the look after a delivery should start over: %v", got)
	}
	sub := watch.Subscription{ID: "w1", Owner: "a", Until: watch.UntilFirst}
	ev := watch.Event{Source: "github", Subject: "github:o/r#1", Type: "pr.merged", Summary: "PR o/r#1 was merged."}
	if err := s.Inject(sub, []watch.Event{ev}); err != nil || len(f.sent) != 1 {
		t.Fatalf("inject: %v sent=%v", err, f.sent)
	}
	if !strings.HasPrefix(f.sent[0], "a|[agent-fleet:notice kind=watch source=github type=pr.merged subject=github:o/r#1 watch=w1 reply=none] ") {
		t.Fatalf("notice = %q", f.sent[0])
	}
}

// A live stop-after-turn arm holds the notice: injectSessionPrompt would refuse it, and the
// engine would claim and release the event on every tick. Released, the usual two looks follow.
func TestWatchSinkWaitsWhileArmedToStop(t *testing.T) {
	f := newWatchFixture(t)
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: t.TempDir(),
		StopAfterTurnAt: now.Format(time.RFC3339)})
	f.alive["a"], f.ready["a"] = true, true
	s := newWatchSink()
	for i := 0; i < 3; i++ {
		if got := s.Ready("a", now.Add(time.Duration(i)*5*time.Second)); got != watch.Wait {
			t.Fatalf("look %d on an armed owner: %v", i, got)
		}
	}
	setStopArm("a", false)
	if got := s.Ready("a", now.Add(20*time.Second)); got != watch.Wait {
		t.Fatalf("first look after the release: %v", got)
	}
	if got := s.Ready("a", now.Add(25*time.Second)); got != watch.Ready {
		t.Fatalf("second look after the release: %v", got)
	}
}

func TestWatchSinkGoneOwnerFreesTheStartSlot(t *testing.T) {
	f := newWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: t.TempDir()})
	session.WriteMeta(session.Meta{Name: "b", Kind: session.KindClaude, Dir: t.TempDir()})
	s := newWatchSink()
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	s.Ready("a", now) // starts a
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: t.TempDir(), Archived: true})
	if got := s.Ready("a", now.Add(time.Second)); got != watch.Unreachable {
		t.Fatalf("archived owner: %v", got)
	}
	s.Ready("b", now.Add(2*time.Second))
	if strings.Join(f.started, ",") != "a,b" {
		t.Fatalf("b waited for an archived owner's start slot: started=%v", f.started)
	}
}

func TestWatchSinkEndsWithAnArchivedOwner(t *testing.T) {
	newWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "old", Kind: session.KindClaude, Dir: t.TempDir(), Archived: true})
	s := newWatchSink()
	if s.OwnerExists("old") || s.OwnerExists("missing") {
		t.Fatal("an archived or missing owner exists")
	}
	if got := s.Ready("old", time.Now()); got != watch.Unreachable {
		t.Fatalf("archived owner: %v", got)
	}
	if got := s.Ready("missing", time.Now()); got != watch.Gone {
		t.Fatalf("missing owner: %v", got)
	}
}

func TestWatchSinkWordsABuiltinByItsPurpose(t *testing.T) {
	f := newWatchFixture(t)
	s := newWatchSink()
	sub := watch.Subscription{ID: "b:test:github:o/r#1", Owner: "a", Builtin: "test-purpose"}
	evs := []watch.Event{{Type: "pr.checks.failed", Version: "h"}, {Type: "pr.review.changes_requested", Version: "1"}}
	if err := s.Inject(sub, evs); err == nil {
		t.Fatal("a built-in without wording was injected")
	}
	if err := s.Notify(sub, evs); err == nil {
		t.Fatal("a built-in without a member notification reported success")
	}
	var got []watch.Event
	builtinNoticeText["test-purpose"] = func(_ watch.Subscription, e []watch.Event) (string, *transcript.Notice) {
		got = e
		return "worded", &transcript.Notice{Kind: "test"}
	}
	builtinMemberNotice["test-purpose"] = func(_ watch.Subscription, e []watch.Event) error { got = e; return nil }
	t.Cleanup(func() { delete(builtinNoticeText, "test-purpose"); delete(builtinMemberNotice, "test-purpose") })
	if err := s.Inject(sub, evs); err != nil || len(f.sent) != 1 || f.sent[0] != "a|worded" || len(got) != 2 {
		t.Fatalf("inject: %v sent=%v got=%v", err, f.sent, got)
	}
	got = nil
	if err := s.Notify(sub, evs); err != nil || len(got) != 2 {
		t.Fatalf("notify: %v got=%v", err, got)
	}
}

type stubSource struct{}

func (stubSource) Kind() string    { return "github" }
func (stubSource) Types() []string { return []string{"pr.merged"} }
func (stubSource) Resolve(_ context.Context, ref, def string) (watch.Resolved, error) {
	if ref == "#1" && def == "" {
		return watch.Resolved{}, &watch.ErrRefused{Reason: "no repo"}
	}
	return watch.Resolved{Subject: "github:o/r#1"}, nil
}
func (stubSource) Poll(context.Context, watch.SubjectID, json.RawMessage, []string) ([]watch.Event, json.RawMessage, watch.Hint, error) {
	return nil, nil, watch.Hint{}, nil
}

func useWatchEngine(t *testing.T, e *watch.Engine) {
	t.Helper()
	watchEngineOnce = sync.Once{}
	watchEngineOnce.Do(func() { watchEngineInst = e })
	t.Cleanup(func() { watchEngineOnce = sync.Once{}; watchEngineInst = nil })
}

func TestWatchRoutesCreateListDelete(t *testing.T) {
	newWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: t.TempDir()})
	useWatchEngine(t, watch.New(watchDiskStore{}, newWatchSink(), stubSource{}))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sessions/{name}/watches", HandleWatchCreate)
	mux.HandleFunc("GET /sessions/{name}/watches", HandleWatchList)
	mux.HandleFunc("DELETE /sessions/{name}/watches/{id}", HandleWatchDelete)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}

	if rec := do("POST", "/sessions/a/watches", `{"ref":"o/r#1","types":["pr.closed"]}`); rec.Code != 400 || !strings.Contains(rec.Body.String(), "cannot report") {
		t.Fatalf("unoffered type: %d %s", rec.Code, rec.Body)
	}
	if rec := do("POST", "/sessions/ghost/watches", `{"ref":"o/r#1","types":["pr.merged"]}`); rec.Code != 404 {
		t.Fatalf("unknown session: %d", rec.Code)
	}
	rec := do("POST", "/sessions/a/watches", `{"ref":"o/r#1","types":["pr.merged"]}`)
	if rec.Code != 200 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var created struct{ Watch watch.Subscription }
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if created.Watch.ID == "" || created.Watch.Subject != "github:o/r#1" {
		t.Fatalf("created = %+v", created)
	}
	if rec := do("GET", "/sessions/a/watches", ""); !strings.Contains(rec.Body.String(), created.Watch.ID) {
		t.Fatalf("list: %s", rec.Body)
	}
	if b, ok := watchStateStore.Read(watchStateKey); !ok || len(b.Subs) != 1 {
		t.Fatalf("state not on disk: %+v %v", b, ok)
	}
	session.WriteMeta(session.Meta{Name: "b", Kind: session.KindClaude, Dir: t.TempDir()})
	if rec := do("DELETE", "/sessions/b/watches/"+created.Watch.ID, ""); rec.Code != 404 {
		t.Fatalf("another session ended a watch: %d", rec.Code)
	}
	if rec := do("GET", "/sessions/b/watches", ""); strings.Contains(rec.Body.String(), created.Watch.ID) {
		t.Fatalf("another session lists a's watch: %s", rec.Body)
	}
	for _, h := range []string{"721", "9223372036"} {
		if rec := do("POST", "/sessions/a/watches", `{"ref":"o/r#1","types":["pr.merged"],"expires_in_hours":`+h+`}`); rec.Code != 400 {
			t.Fatalf("expires_in_hours %s: %d %s", h, rec.Code, rec.Body)
		}
	}
	if rec := do("DELETE", "/sessions/a/watches/"+created.Watch.ID, ""); rec.Code != 200 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if rec := do("GET", "/sessions/a/watches", ""); strings.Contains(rec.Body.String(), created.Watch.ID) {
		t.Fatalf("still listed: %s", rec.Body)
	}
}

func TestWatchNotifyParentBelongsToTheParent(t *testing.T) {
	newWatchFixture(t)
	dir := t.TempDir()
	session.WriteMeta(session.Meta{Name: "p", Kind: session.KindClaude, Dir: dir})
	session.WriteMeta(session.Meta{Name: "c", Kind: session.KindClaude, Dir: dir, OriginSession: "p", Origin: session.OriginSession})
	session.WriteMeta(session.Meta{Name: "h", Kind: session.KindClaude, Dir: dir, OriginSession: "p", Origin: session.OriginUser})
	useWatchEngine(t, watch.New(watchDiskStore{}, newWatchSink(), stubSource{}))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sessions/{name}/watches", HandleWatchCreate)
	mux.HandleFunc("GET /sessions/{name}/watches", HandleWatchList)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}
	rec := do("POST", "/sessions/c/watches", `{"ref":"o/r#1","types":["pr.merged"],"notify":"parent"}`)
	if rec.Code != 200 {
		t.Fatalf("child notify parent: %d %s", rec.Code, rec.Body)
	}
	var created struct{ Watch watch.Subscription }
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if created.Watch.Owner != "p" || created.Watch.Requester != "c" {
		t.Fatalf("owner %q requester %q", created.Watch.Owner, created.Watch.Requester)
	}
	if !strings.Contains(do("GET", "/sessions/p/watches", "").Body.String(), created.Watch.ID) ||
		strings.Contains(do("GET", "/sessions/c/watches", "").Body.String(), created.Watch.ID) {
		t.Fatal("the watch is not listed by the parent alone")
	}
	mux.HandleFunc("DELETE /sessions/{name}/watches/{id}", HandleWatchDelete)
	if rec := do("DELETE", "/sessions/c/watches/"+created.Watch.ID, ""); rec.Code != 404 {
		t.Fatalf("the child ended its parent's watch: %d", rec.Code)
	}
	// A handoff successor and a top-level session have no parent to notify.
	for _, n := range []string{"h", "p"} {
		if rec := do("POST", "/sessions/"+n+"/watches", `{"ref":"o/r#1","types":["pr.merged"],"notify":"parent"}`); rec.Code != 400 {
			t.Fatalf("%s notify parent: %d %s", n, rec.Code, rec.Body)
		}
	}
	// The child being archived does not end it; the parent being archived does.
	session.WriteMeta(session.Meta{Name: "c", Kind: session.KindClaude, Dir: dir, Archived: true})
	watchEngine().Tick(context.Background())
	if !strings.Contains(do("GET", "/sessions/p/watches", "").Body.String(), created.Watch.ID) {
		t.Fatal("archiving the child ended the parent's watch")
	}
	session.WriteMeta(session.Meta{Name: "p", Kind: session.KindClaude, Dir: dir, Archived: true})
	watchEngine().Tick(context.Background())
	if l := watchEngine().List("p"); len(l) != 0 {
		t.Fatalf("archiving the parent left its watch: %+v", l)
	}
}

func TestABuiltinsSubjectIsTheOneASessionsWatchGets(t *testing.T) {
	// A session's own watch covers a built-in only on the same subject: both lower-case the repo.
	for _, c := range []struct{ provider, key, ref string }{
		{"github", "O/R#1", "O/R#1"},
		{"bitbucket", "W/X#2", "https://bitbucket.org/W/X/pull-requests/2"},
	} {
		var repo string
		var n int
		var ok bool
		if c.provider == "github" {
			repo, n, ok = watch.ParseGitHubRef(c.ref, "")
		} else {
			repo, n, ok = watch.ParseBitbucketRef(c.ref, "")
		}
		if want := watch.SubjectID(fmt.Sprintf("%s:%s#%d", c.provider, repo, n)); !ok || prSubject(c.provider, c.key, nil) != want {
			t.Errorf("prSubject(%s, %s) = %s, a watch gets %s", c.provider, c.key, prSubject(c.provider, c.key, nil), want)
		}
	}
}

type bbStub struct{ stubSource }

func (bbStub) Kind() string { return "bitbucket" }
func (bbStub) Resolve(context.Context, string, string) (watch.Resolved, error) {
	return watch.Resolved{Subject: "bitbucket:w/x#2"}, nil
}

type stubActions struct{ stubSource }

func (stubActions) Kind() string { return watch.ActionsKind }
func (stubActions) Types() []string {
	return []string{watch.EventRunCompleted, watch.EventRunFailed}
}
func (stubActions) TypeAliases() map[string]string {
	return map[string]string{"github.workflow_run": "ci.run"}
}
func (stubActions) Resolve(context.Context, string, string) (watch.Resolved, error) {
	return watch.Resolved{Subject: "github:o/r/actions/runs/5"}, nil
}

type stubPipelines struct{}

func (stubPipelines) Kind() string    { return watch.PipelinesKind }
func (stubPipelines) Types() []string { return []string{watch.EventRunCompleted, watch.EventRunFailed} }
func (stubPipelines) Poll(context.Context, watch.SubjectID, json.RawMessage, []string) ([]watch.Event, json.RawMessage, watch.Hint, error) {
	return nil, nil, watch.Hint{}, nil
}
func (stubPipelines) Resolve(context.Context, string, string) (watch.Resolved, error) {
	return watch.Resolved{Subject: "bitbucket:w/r/pipelines/runs/5"}, nil
}

// A Pipelines run URL goes to its source whatever the source field says; the bare forms, which
// are the Actions shapes, go there only with source bitbucket.
func TestWatchRoutesAPipelinesReferenceToItsSource(t *testing.T) {
	newWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: t.TempDir()})
	useWatchEngine(t, watch.New(watchDiskStore{}, newWatchSink(), stubSource{}, stubActions{}, stubPipelines{}))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sessions/{name}/watches", HandleWatchCreate)
	do := func(body string) (int, watch.Subscription) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/sessions/a/watches", strings.NewReader(body)))
		var c struct{ Watch watch.Subscription }
		_ = json.Unmarshal(rec.Body.Bytes(), &c)
		return rec.Code, c.Watch
	}
	for _, body := range []string{
		`{"ref":"https://bitbucket.org/w/r/pipelines/results/5","types":["ci.run.completed"]}`,
		`{"source":"bitbucket","ref":"https://bitbucket.org/w/r/pipelines/results/5","types":["ci.run.*"]}`,
		`{"source":"bitbucket","ref":"w/r:run/5","types":["ci.run.failed"]}`,
		`{"source":"bitbucket","ref":"w/r:pipelines@main","types":["ci.run.completed"]}`,
	} {
		if code, w := do(body); code != 200 || w.Source != watch.PipelinesKind {
			t.Fatalf("%s: %d %+v", body, code, w)
		}
	}
	// The same bare shape with the default source is still an Actions run.
	if code, w := do(`{"ref":"o/r:run/5","types":["ci.run.completed"]}`); code != 200 || w.Source != watch.ActionsKind {
		t.Fatalf("actions shape: %d %+v", code, w)
	}
	// A pull request on Bitbucket stays a pull request.
	if code, w := do(`{"source":"bitbucket","ref":"w/r#1","types":["pr.merged"]}`); code == 200 && w.Source == watch.PipelinesKind {
		t.Fatalf("bitbucket pr rerouted: %d %+v", code, w)
	}
}

// A workflow run reference sent with the default source is a run watch; a pull request
// reference stays a pull request watch.
func TestWatchRoutesAnActionsReferenceToItsSource(t *testing.T) {
	newWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: t.TempDir()})
	useWatchEngine(t, watch.New(watchDiskStore{}, newWatchSink(), stubSource{}, stubActions{}))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sessions/{name}/watches", HandleWatchCreate)
	do := func(body string) (int, watch.Subscription) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/sessions/a/watches", strings.NewReader(body)))
		var c struct{ Watch watch.Subscription }
		_ = json.Unmarshal(rec.Body.Bytes(), &c)
		return rec.Code, c.Watch
	}
	code, w := do(`{"ref":"https://github.com/o/r/actions/runs/5","types":["github.workflow_run.completed"]}`)
	if code != 200 || w.Source != watch.ActionsKind {
		t.Fatalf("run ref: %d %+v", code, w)
	}
	code, w = do(`{"source":"github","ref":"o/r:ci.yml@main","types":["github.workflow_run.*"]}`)
	if code != 200 || w.Source != watch.ActionsKind {
		t.Fatalf("workflow ref: %d %+v", code, w)
	}
	code, w = do(`{"ref":"o/r#1","types":["pr.merged"]}`)
	if code != 200 || w.Source != "github" {
		t.Fatalf("pr ref: %d %+v", code, w)
	}
	// A PR type asked for a run is refused by the source's own type list.
	if code, _ = do(`{"ref":"o/r:run/5","types":["pr.merged"]}`); code != 400 {
		t.Fatalf("pr type on a run: %d", code)
	}
}

// An issue reference goes to the issues source: an issue URL always, the pull request shapes
// only when the watch asks for an issue type. A pull request type on an issue is refused by the
// issues source's own type list.
func TestWatchRoutesAnIssueReferenceToItsSource(t *testing.T) {
	newWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: t.TempDir()})
	useWatchEngine(t, watch.New(watchDiskStore{}, newWatchSink(), stubSource{},
		stubIssues{stubReleases{kind: watch.IssuesKind, subject: "github:o/r/issues/3"}}))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sessions/{name}/watches", HandleWatchCreate)
	do := func(body string) (int, watch.Subscription) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/sessions/a/watches", strings.NewReader(body)))
		var c struct{ Watch watch.Subscription }
		_ = json.Unmarshal(rec.Body.Bytes(), &c)
		return rec.Code, c.Watch
	}
	if code, w := do(`{"ref":"o/r#3","types":["issue.closed"]}`); code != 200 || w.Source != watch.IssuesKind {
		t.Fatalf("issue ref: %d %+v", code, w)
	}
	if code, w := do(`{"ref":"https://github.com/o/r/issues/3","types":["issue.*"]}`); code != 200 || w.Source != watch.IssuesKind {
		t.Fatalf("issue url: %d %+v", code, w)
	}
	if code, _ := do(`{"ref":"https://github.com/o/r/issues/3","types":["pr.merged"]}`); code == 200 {
		t.Fatal("an issue watch accepted a pull request type")
	}
	// A mixed list goes to the issues source, whose type check refuses the pull request part.
	if code, _ := do(`{"ref":"o/r#3","types":["pr.merged","issue.closed"]}`); code != 400 {
		t.Fatalf("mixed pull request and issue types: %d", code)
	}
	if code, w := do(`{"ref":"o/r#1","types":["pr.merged"]}`); code != 200 || w.Source != "github" {
		t.Fatalf("pr ref: %d %+v", code, w)
	}
}

// A watch that asks for Jira types goes to the Jira source even when its source was left at the
// github default; an explicit source jira works too.
func TestWatchRoutesJiraTypesToTheJiraSource(t *testing.T) {
	newWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: t.TempDir()})
	useWatchEngine(t, watch.New(watchDiskStore{}, newWatchSink(), stubSource{},
		stubJira{stubReleases{kind: watch.JiraKind, subject: "jira:acme.atlassian.net/PROJ-7"}}))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sessions/{name}/watches", HandleWatchCreate)
	do := func(body string) (int, watch.Subscription) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/sessions/a/watches", strings.NewReader(body)))
		var c struct{ Watch watch.Subscription }
		_ = json.Unmarshal(rec.Body.Bytes(), &c)
		return rec.Code, c.Watch
	}
	if code, w := do(`{"ref":"PROJ-7:done","types":["jira.status.changed"]}`); code != 200 || w.Source != watch.JiraKind {
		t.Fatalf("default source: %d %+v", code, w)
	}
	if code, w := do(`{"source":"jira","ref":"PROJ-7","types":["jira.resolved"]}`); code != 200 || w.Source != watch.JiraKind {
		t.Fatalf("source jira: %d %+v", code, w)
	}
	if code, _ := do(`{"source":"jira","ref":"PROJ-7","types":["pr.merged"]}`); code == 200 {
		t.Fatal("a Jira watch accepted a pull request type")
	}
}

// A refused read keeps its status only, and a failed one a fixed text: Jira's error body and the
// renewal path's text (which can name the bridge) never reach a watch error.
func TestJiraWatchAnswerHidesProviderText(t *testing.T) {
	ctx := context.Background()
	a, err := jiraWatchAnswer(ctx, jirax.OnceAnswer{Body: []byte("Jira could not parse: SECRET-BODY"), Status: http.StatusBadRequest, Sent: 1}, nil)
	if a.Status != http.StatusBadRequest || err != nil || a.Body != nil || a.Sent != 1 {
		t.Fatalf("http error: %+v %v", a, err)
	}
	a, err = jiraWatchAnswer(ctx, jirax.OnceAnswer{Status: http.StatusTooManyRequests, RetryAfter: time.Minute, Sent: 2}, nil)
	if a.Status != http.StatusTooManyRequests || a.RetryAfter != time.Minute || a.Sent != 2 || err != nil {
		t.Fatalf("429: %+v %v", a, err)
	}
	a, err = jiraWatchAnswer(ctx, jirax.OnceAnswer{Sent: 1}, errors.New("POST https://cp.internal/bridge/refresh?t=SECRET-TOKEN: 502"))
	if a.Status != 0 || a.Sent != 1 || err == nil || strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "internal") {
		t.Fatalf("plain error: %+v %v", a, err)
	}
	done, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = jiraWatchAnswer(done, jirax.OnceAnswer{}, errors.New("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cut read: %v", err)
	}
	a, err = jiraWatchAnswer(ctx, jirax.OnceAnswer{Body: []byte(`{"key":"PROJ-7"}`), Status: http.StatusOK, Sent: 1}, nil)
	if a.Status != http.StatusOK || err != nil || string(a.Body) != `{"key":"PROJ-7"}` {
		t.Fatalf("ok: %+v %v", a, err)
	}
}

type stubJira struct{ stubReleases }

func (s stubJira) Types() []string { return (&watch.Jira{}).Types() }

func TestJiraSiteHost(t *testing.T) {
	for in, want := range map[string]string{
		"https://Acme.atlassian.net":  "acme.atlassian.net",
		"https://acme.atlassian.net/": "acme.atlassian.net",
		"https://jira.corp:8443":      "jira.corp:8443",
		"":                            "",
		"acme.atlassian.net":          "",
		"ftp://acme.atlassian.net":    "",
	} {
		if got := jiraSiteHost(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// Discussions are two sources: a repository's, and one discussion's.
func TestWatchRoutesADiscussionReferenceToItsSource(t *testing.T) {
	newWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: t.TempDir()})
	useWatchEngine(t, watch.New(watchDiskStore{}, newWatchSink(), stubSource{},
		stubDiscussions{stubReleases{kind: watch.DiscussionsKind, subject: "github:o/r/discussions"}, watch.NewGitHubDiscussions(nil).Types()},
		stubDiscussions{stubReleases{kind: watch.DiscussionKind, subject: "github:o/r/discussions/3"}, watch.NewGitHubDiscussion(nil).Types()}))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sessions/{name}/watches", HandleWatchCreate)
	for body, want := range map[string]string{
		`{"ref":"o/r:discussions","types":["discussion.created"]}`:                                   watch.DiscussionsKind,
		`{"ref":"https://github.com/o/r/discussions","types":["discussion.*"]}`:                      watch.DiscussionsKind,
		`{"ref":"https://github.com/o/r/discussions/3","types":["discussion.answered"]}`:             watch.DiscussionKind,
		`{"ref":"o/r#3","types":["discussion.commented"]}`:                                           watch.DiscussionKind,
		`{"ref":"o/r#1","types":["pr.merged"]}`:                                                      "github",
		`{"ref":"o/r:discussions","types":["discussion.answered"]}`:                                  "",
		`{"ref":"https://github.com/o/r/discussions/3","types":["discussion.created"]}`:              "",
		`{"ref":"https://github.com/o/r/discussions/3","types":["pr.merged","discussion.answered"]}`: "",
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/sessions/a/watches", strings.NewReader(body)))
		var c struct{ Watch watch.Subscription }
		_ = json.Unmarshal(rec.Body.Bytes(), &c)
		if c.Watch.Source != want || (rec.Code == 200) != (want != "") {
			t.Errorf("%s: %d, source %q, want %q", body, rec.Code, c.Watch.Source, want)
		}
	}
}

type stubDiscussions struct {
	stubReleases
	types []string
}

func (s stubDiscussions) Types() []string { return s.types }

type stubIssues struct{ stubReleases }

func (s stubIssues) Types() []string { return watch.NewGitHubIssues(nil).Types() }

type stubReleases struct {
	stubSource
	kind, subject, typ string
}

func (s stubReleases) Kind() string    { return s.kind }
func (s stubReleases) Types() []string { return []string{s.typ} }
func (s stubReleases) Resolve(context.Context, string, string) (watch.Resolved, error) {
	return watch.Resolved{Subject: watch.SubjectID(s.subject)}, nil
}

// A releases or tags reference with the default source goes to its own source, so a releases
// watch cannot be asked for a tag type; a pull request reference is left alone.
func TestWatchRoutesAReleasesReferenceToItsSource(t *testing.T) {
	newWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: t.TempDir()})
	useWatchEngine(t, watch.New(watchDiskStore{}, newWatchSink(), stubSource{},
		stubReleases{kind: watch.ReleasesKind, subject: "github:o/r/releases/after/1-2", typ: watch.EventReleasePublished},
		stubReleases{kind: watch.TagsKind, subject: "github:o/r/tags/after/2", typ: watch.EventTagCreated}))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sessions/{name}/watches", HandleWatchCreate)
	do := func(body string) (int, watch.Subscription) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/sessions/a/watches", strings.NewReader(body)))
		var c struct{ Watch watch.Subscription }
		_ = json.Unmarshal(rec.Body.Bytes(), &c)
		return rec.Code, c.Watch
	}
	if code, w := do(`{"ref":"o/r:releases@v2.*","types":["github.release.published"]}`); code != 200 || w.Source != watch.ReleasesKind {
		t.Fatalf("releases ref: %d %+v", code, w)
	}
	if code, w := do(`{"ref":"https://github.com/o/r/releases","types":["github.release.*"]}`); code != 200 || w.Source != watch.ReleasesKind {
		t.Fatalf("releases url: %d %+v", code, w)
	}
	if code, w := do(`{"source":"github","ref":"o/r:tags@v*","types":["github.tag.created"]}`); code != 200 || w.Source != watch.TagsKind {
		t.Fatalf("tags ref: %d %+v", code, w)
	}
	if code, _ := do(`{"ref":"o/r:releases","types":["github.tag.created"]}`); code == 200 {
		t.Fatal("a releases watch accepted a tag event type")
	}
	if code, w := do(`{"ref":"o/r#1","types":["pr.merged"]}`); code != 200 || w.Source != "github" {
		t.Fatalf("pr ref: %d %+v", code, w)
	}
}

// Unreachable agrees with Ready on who can take no notice, and starts nobody. A gone owner (no
// meta) is Gone, not Unreachable: its built-ins do not go to the member.
func TestWatchSinkUnreachableStartsNobody(t *testing.T) {
	f := newWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: t.TempDir()})
	session.WriteMeta(session.Meta{Name: "old", Kind: session.KindClaude, Dir: t.TempDir(), Archived: true})
	s := newWatchSink()
	if s.Unreachable("a") || !s.Unreachable("old") || s.Unreachable("missing") {
		t.Fatalf("a %v, old %v, missing %v", s.Unreachable("a"), s.Unreachable("old"), s.Unreachable("missing"))
	}
	if r := s.Ready("missing", time.Now()); r != watch.Gone {
		t.Fatalf("Ready(missing) = %v", r)
	}
	if len(f.started) != 0 {
		t.Fatalf("started %v", f.started)
	}
}

// The disk store tells the engine a damaged state, which it may save over, from one it could not
// read, which it must not.
func TestWatchDiskStoreTellsDamageFromAFailedRead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path := watchStateStore.Path(watchStateKey)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{"empty": {}, "cut": []byte(`{"subs":[`)} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, found, err := (watchDiskStore{}).LoadState(); found || !errors.Is(err, watch.ErrStateDamaged) {
			t.Fatalf("%s: found=%v err=%v, want ErrStateDamaged", name, found, err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil { // a read that fails
		t.Fatal(err)
	}
	if _, found, err := (watchDiskStore{}).LoadState(); found || err == nil || errors.Is(err, watch.ErrStateDamaged) {
		t.Fatalf("a failed read: found=%v err=%v, want an error that is not ErrStateDamaged", found, err)
	}
}

// An unwatch asked for while the state cannot be read is not "no such watch": the watch is in the
// state that cannot be read yet, so the caller is told to try again.
func TestWatchDeleteWhileTheStateCannotBeReadIsUnavailable(t *testing.T) {
	newWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: t.TempDir()})
	if err := os.MkdirAll(watchStateStore.Path(watchStateKey), 0o700); err != nil { // a read that fails
		t.Fatal(err)
	}
	useWatchEngine(t, watch.New(watchDiskStore{}, newWatchSink(), stubSource{}))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("DELETE", "/sessions/a/watches/w1", nil)
	req.SetPathValue("name", "a")
	req.SetPathValue("id", "w1")
	HandleWatchDelete(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "state_unreadable") {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
}

// A watch asked for while the state cannot be read is answered as a passing failure of this
// Workspace, not of the provider, so the caller knows to try again.
func TestWatchCreateWhileTheStateCannotBeReadIsUnavailable(t *testing.T) {
	newWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: t.TempDir()})
	if err := os.MkdirAll(watchStateStore.Path(watchStateKey), 0o700); err != nil { // a read that fails
		t.Fatal(err)
	}
	useWatchEngine(t, watch.New(watchDiskStore{}, newWatchSink(), stubSource{}))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/sessions/a/watches", strings.NewReader(`{"ref":"o/r#1","types":["pr.merged"]}`))
	req.SetPathValue("name", "a")
	HandleWatchCreate(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "state_unreadable") {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
}

// Only a notice whose replies the member allowed is armed, and it goes through the send that arms it.
func TestWatchSinkArmsANoticeWithAllowedReplies(t *testing.T) {
	f := newWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: t.TempDir()})
	armed := 0
	old := watchArmed
	watchArmed = func(_, _ string, arm func(), _ time.Time) error { armed++; return nil }
	t.Cleanup(func() { watchArmed = old })
	sub := watch.Subscription{ID: "w1", Owner: "a", Source: teamsx.WatchKind, Until: watch.UntilDeadline}
	evs := []watch.Event{{Source: teamsx.WatchKind, Type: teamsx.EventMention, Version: "1", Data: []watch.DataItem{{Text: "x", Key: "1/2"}}}}
	s := newWatchSink()
	if err := s.Inject(sub, evs); err != nil || armed != 0 || len(f.sent) != 1 {
		t.Fatalf("without a permission: %v, armed %d, sent %d", err, armed, len(f.sent))
	}
	sub.RepliesUntil = time.Now().Add(time.Hour)
	if err := s.Inject(sub, evs); err != nil || armed != 1 || len(f.sent) != 1 {
		t.Fatalf("with one: %v, armed %d, sent %d", err, armed, len(f.sent))
	}
}

func TestTellsTurns(t *testing.T) {
	for _, c := range []struct {
		m    session.Meta
		want bool
	}{
		{session.Meta{Kind: session.KindClaude}, true},
		{session.Meta{Kind: session.KindClaude, Driver: session.DriverManaged}, false},
		{session.Meta{Kind: session.KindCodex}, false},
	} {
		if got := tellsTurns(c.m); got != c.want {
			t.Errorf("%s %s: %v", c.m.Kind, c.m.Driver, got)
		}
	}
}
