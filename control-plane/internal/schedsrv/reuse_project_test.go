package schedsrv

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const runBegan = "2027-01-01T09:00:00.5+09:00"

// projectAgent is a fakeAgent that answers for the session's project, and refuses the request
// refuse names as a pause does.
type projectAgent struct {
	*fakeAgent
	answer string
	status int
	refuse string
	marked []string // the requests that named the run
}

func (a *projectAgent) serve(t *testing.T, f *WakeFirer, res *Workspace) {
	inner := a.handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verb := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if verb == "scheduled-run" {
			if a.status != 0 {
				w.WriteHeader(a.status)
			}
			_, _ = io.WriteString(w, a.answer)
			return
		}
		if r.URL.Query().Get("scheduled_run") == runBegan {
			a.marked = append(a.marked, verb)
		}
		if verb == a.refuse {
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":{"code":"project_paused","message":"paused"}}`)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	res.RT = stubRuntime{endpoint: srv.URL}
}

func TestFireReuseOfAProjectsSession(t *testing.T) {
	t.Parallel()
	const inProject = `{"at":"` + runBegan + `","paused":false,"of_project":true}`
	const paused = `{"at":"` + runBegan + `","paused":true,"of_project":true}`
	const ordinary = `{"at":"` + runBegan + `","paused":false,"of_project":false}`
	idle := []agentsession.Session{{Name: "s", Alive: true, State: "idle"}}
	busy := []agentsession.Session{{Name: "s", Alive: true, State: "working"}}
	stopped := []agentsession.Session{{Name: "s"}}
	for name, c := range map[string]struct {
		sessions []agentsession.Session
		shelf    []string
		answer   string
		refuse   string
		policy   string
		managed  bool
		want     string
		link     string
		marked   []string
		created  int
	}{
		"paused":                 {sessions: idle, answer: paused, want: "skipped_project_paused", link: "s"},
		"paused and busy":        {sessions: busy, answer: paused, want: "skipped_project_paused", link: "s"},
		"paused and archived":    {shelf: []string{"s"}, answer: paused, policy: "fail", want: "skipped_project_paused"},
		"paused and deleted":     {answer: paused, want: "skipped_project_paused"},
		"archived":               {shelf: []string{"s"}, answer: inProject, want: "skipped_target_archived"},
		"deleted":                {answer: inProject, want: "skipped_target_missing"},
		"deleted, no project":    {answer: ordinary, want: "fired", link: "new", created: 1},
		"adopted, not rotated":   {sessions: idle, answer: inProject, managed: true, want: "fired", link: "s", marked: []string{"input", "stop-after-turn"}},
		"running":                {sessions: idle, answer: inProject, want: "fired", link: "s", marked: []string{"input", "stop-after-turn"}},
		"busy, restarted":        {sessions: busy, answer: inProject, want: "fired", link: "s", marked: []string{"halt", "start", "input", "stop-after-turn"}},
		"paused before the halt": {sessions: busy, answer: inProject, refuse: "halt", want: "skipped_project_paused", link: "s", marked: []string{"halt"}},
		"paused before the start": {sessions: stopped, answer: inProject, refuse: "start", want: "skipped_project_paused", link: "s",
			marked: []string{"start"}},
		"paused after the start": {sessions: stopped, answer: inProject, refuse: "input", want: "skipped_project_paused", link: "s",
			marked: []string{"start", "input"}},
		"paused before the input": {sessions: idle, answer: inProject, refuse: "input", want: "skipped_project_paused", link: "s",
			marked: []string{"input"}},
		"paused after the input": {sessions: idle, answer: inProject, refuse: "stop-after-turn", want: "fired", link: "s",
			marked: []string{"input", "stop-after-turn"}},
	} {
		a := &projectAgent{fakeAgent: &fakeAgent{sessions: c.sessions, shelf: c.shelf, newName: "new"}, answer: c.answer, refuse: c.refuse}
		sch := store.Schedule{ID: "sch", SessionMode: "reuse", ReuseTarget: "s", MissingTargetPolicy: c.policy, OverlapPolicy: "restart",
			StopAfterRun: true, Prompt: "go"}
		if c.managed {
			sch.ReuseTarget, sch.ReuseSession, sch.ReuseRunCount, sch.Rotation = "", "s", 5, `{"every_runs":1}`
		}
		f, res, _, ctx := newReuseFixture(t, a.fakeAgent, sch)
		a.serve(t, f, res)
		status, link, err := f.fireReuse(ctx, res, sch, time.Now().UTC())
		if err != nil || status != c.want || link != c.link {
			t.Errorf("%s: %q %q %v, want %q %q", name, status, link, err, c.want, c.link)
		}
		if !slices.Equal(a.marked, c.marked) || a.created != c.created || len(a.archived) != 0 {
			t.Errorf("%s: requests %v, created %d, archived %v", name, a.marked, a.created, a.archived)
		}
	}
	if !NotifyStatus(statusProjectPaused) {
		t.Error("a run that a pause held off must notify like the other skips")
	}
}

// What the Agent cannot say is not taken for "no project".
func TestFireReuseNeedsTheAgentsAnswer(t *testing.T) {
	t.Parallel()
	for name, a := range map[string]*projectAgent{
		"unavailable": {status: http.StatusInternalServerError, answer: `{"error":{"code":"projects_unavailable","message":"no"}}`},
		"unreadable":  {answer: `<html>`},
		"empty":       {answer: `{}`},
	} {
		a.fakeAgent = &fakeAgent{newName: "new"}
		sch := store.Schedule{ID: "sch", SessionMode: "reuse", ReuseTarget: "s", Prompt: "go"}
		f, res, _, ctx := newReuseFixture(t, a.fakeAgent, sch)
		a.serve(t, f, res)
		if status, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC()); err == nil || a.created != 0 {
			t.Errorf("%s: %q %v, created %d", name, status, err, a.created)
		} else if a.status != 0 && !strings.Contains(err.Error(), "projects_unavailable") {
			t.Errorf("%s: the run's record does not say why: %v", name, err)
		}
	}
}

// A pause that stops the session while the run waits for it is met by no request of the run.
func TestFireReuseAsksAgainWhenTheSessionStaysUnready(t *testing.T) {
	t.Parallel()
	for paused, want := range map[bool]string{true: statusProjectPaused, false: ""} {
		inner := (&fakeAgent{sessions: []agentsession.Session{{Name: "s"}}, unready: map[string]bool{"s": true}}).handler()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/scheduled-run") {
				again := r.URL.Query().Get("scheduled_run") == runBegan
				_, _ = io.WriteString(w, `{"at":"`+runBegan+`","of_project":true,"paused":`+strconv.FormatBool(again && paused)+`}`)
				return
			}
			inner.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)
		sch := store.Schedule{ID: "sch", SessionMode: "reuse", ReuseTarget: "s", Prompt: "go"}
		f, res, _, ctx := newReuseFixture(t, &fakeAgent{}, sch)
		res.RT = stubRuntime{endpoint: srv.URL}
		f.sessionReadyTimeout, f.readyInterval = 50*time.Millisecond, 10*time.Millisecond
		if status, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC()); status != want || (err == nil) != paused {
			t.Errorf("paused %v: %q %v", paused, status, err)
		}
	}
}

// A session that could not be stopped for a restart still runs its turn, and gets no prompt.
func TestFireReuseNeedsItsRestartHalt(t *testing.T) {
	t.Parallel()
	fake := &fakeAgent{sessions: []agentsession.Session{{Name: "s", Alive: true, State: "working"}}}
	inner := fake.handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/halt") {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"code":"projects_busy"}}`)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	sch := store.Schedule{ID: "sch", SessionMode: "reuse", ReuseTarget: "s", OverlapPolicy: "restart", Prompt: "go"}
	f, res, _, ctx := newReuseFixture(t, &fakeAgent{}, sch)
	res.RT = stubRuntime{endpoint: srv.URL}
	if _, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC()); err == nil || len(fake.inputs) != 0 {
		t.Errorf("%v, inputs %v", err, fake.inputs)
	}
}
