package sessionx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func beginScheduledRun(t *testing.T, name string) scheduledRun {
	t.Helper()
	status, out := post(HandleScheduledRun, name, "", "")
	var run scheduledRun
	if err := json.Unmarshal([]byte(out), &run); status != http.StatusOK || err != nil {
		t.Fatalf("%s: %d %s", name, status, out)
	}
	if at, err := time.Parse(time.RFC3339Nano, run.At); err != nil || time.Since(at) > time.Minute {
		t.Fatalf("%s: began at %q", name, run.At)
	}
	return run
}

func TestAScheduledRunLearnsOfThePause(t *testing.T) {
	p := newArrivalProbe(t)
	p.has(session.Meta{Name: "shelved", ProjectID: p.project.ID, Archived: true})
	p.has(session.Meta{Name: "child", UnderProjects: []string{p.project.ID}})
	p.has(session.Meta{Name: "gone", ProjectID: p.project.ID})
	for _, name := range []string{"gone", "other"} {
		m, _ := session.ReadMeta(name)
		NoteDeletedOfProject(m)
		session.RemoveMeta(name)
	}
	look := func(when string, paused bool) {
		for name, ofProject := range map[string]bool{"own": true, "shelved": true, "child": true, "gone": true, "other": false, "never": false} {
			if run := beginScheduledRun(t, name); run.OfProject != ofProject || run.Paused != (paused && ofProject) {
				t.Errorf("%s, %s: %+v", when, name, run)
			}
		}
	}
	look("paused", true)
	p.ask(HandleProjectLift)
	look("lifted", false)
	p.ask(HandleProjectPause)
	project, err := projectx.Get(p.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := projectx.Delete(context.Background(), project.ID, project.Revision); err != nil {
		t.Fatal(err)
	}
	look("the project deleted", false)
}

// Every request of a run is refused during a pause, and when the pause has come and gone since the
// run began. A later run goes on.
func TestAPauseEndsAScheduledRun(t *testing.T) {
	p := newArrivalProbe(t)
	p.ask(HandleProjectLift)
	before := beginScheduledRun(t, "own").At
	requests := []struct {
		name string
		h    http.HandlerFunc
		body string
	}{
		{"halt", HandleHaltSession, `{"disarm_report":true}`},
		{"start", HandleStartSession, ``},
		{"input", HandleSessionInput, `{"prompt":"x","source":"schedule","schedule_id":"s1"}`},
		{"stop after the run", HandleSessionStopAfterTurn, `{"on":true}`},
	}
	send := func(when, at string, refused bool) {
		t.Helper()
		for _, q := range requests {
			status, out := post(q.h, "own", "?origin=automatic&"+scheduledRunQuery+"="+url.QueryEscape(at), q.body)
			if got := status == http.StatusConflict && strings.Contains(out, `"project_paused"`); got != refused {
				t.Errorf("%s, %s: %d %s", when, q.name, status, out)
			}
		}
	}
	p.ask(HandleProjectPause)
	if _, err := noteResumed(context.Background(), p.own); err != nil {
		t.Fatal(err)
	}
	send("paused", before, true)
	send("paused, an instant nobody can read", "x", true)
	if status, out := post(HandleSessionStopAfterTurn, "own", "", `{"on":true}`); status != http.StatusOK {
		t.Errorf("the member's own: %d %s", status, out)
	}
	if status, out := post(HandleSessionStopAfterTurn, "own", "", `{"on":false}`); status != http.StatusOK {
		t.Errorf("the member's own: %d %s", status, out)
	}
	p.ask(HandleProjectLift)
	send("come and gone", before, true)
	if m := readBack(t, "own"); m.StopAfterTurnAt != "" {
		t.Error("a later turn was given the run's stop")
	}
	send("a later run", beginScheduledRun(t, "own").At, false)
}
