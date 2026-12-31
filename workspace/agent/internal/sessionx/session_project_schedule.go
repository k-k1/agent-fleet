package sessionx

// A schedule that reuses a session of a project (ADR 0158 decision 15). The Control Plane asks first
// (HandleScheduledRun), and names the instant of that answer on every request of the run. A pause
// that came since refuses them, also one that is lifted again.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// scheduledRunQuery names the instant a scheduled run began, by this Agent's clock.
const scheduledRunQuery = "scheduled_run"

// scheduledRun answers GET /sessions/{name}/scheduled-run.
type scheduledRun struct {
	At string `json:"at"`
	// Paused: a project of the session is paused, so the run is not to go on.
	Paused bool `json:"paused"`
	// OfProject: the session counts, or counted until it was deleted, under a project. It is not
	// replaced by a new one.
	OfProject bool `json:"of_project"`
}

// HandleScheduledRun is GET /sessions/{name}/scheduled-run. A session that is archived, deleted or
// unknown gets an answer too, never a 404: that is an Agent from before this route.
func HandleScheduledRun(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	at := time.Now() // before the look: a pause that comes after it is then found by the run's requests
	m, st := readMetaDecide(name)
	var ids []string
	var err error
	switch st {
	case session.MetaUnreadable:
		httpx.WriteErr(w, http.StatusInternalServerError, "meta_unreadable", "the session's record could not be read")
		return
	case session.MetaAbsent:
		ids, err = projectx.ProjectsOfDeleted(name)
	default:
		ids = projectsOver(m)
	}
	run := scheduledRunAt(r) // of a run that asks again
	paused := false
	for _, id := range ids {
		var p *projectx.Pause
		if p, err = projectx.PauseOf(id); err != nil {
			break
		}
		paused = paused || p.InForce() || !run.IsZero() && p.Covers(run.Time)
	}
	if ref := refusedByPause(nil, err); ref != nil {
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, scheduledRun{At: at.Format(time.RFC3339Nano), Paused: paused, OfProject: len(ids) > 0})
}

// scheduledRunAt is when the scheduled run began that the request belongs to, zero for any other
// request. An instant that cannot be read is now.
func scheduledRunAt(r *http.Request) arrival {
	if r.URL == nil || !r.URL.Query().Has(scheduledRunQuery) {
		return arrival{}
	}
	at, err := time.Parse(time.RFC3339Nano, r.URL.Query().Get(scheduledRunQuery))
	if err != nil {
		at = time.Now()
	}
	return arrival{Time: at, run: true}
}

// NoteDeletedOfProject keeps the projects of a session that is about to be deleted. Without the note a
// schedule would replace the session, also while its project is paused, so the deletion waits for it.
// settle is called with whether the session was deleted.
func NoteDeletedOfProject(m session.Meta) (settle func(deleted bool), err error) {
	ids := projectsOver(m)
	if len(ids) == 0 {
		return func(bool) {}, nil
	}
	if err := notePause(func(ctx context.Context) error { return projectx.NoteDeleted(ctx, m.Name, ids) }); err != nil {
		return nil, fmt.Errorf("its project could not be noted, so it was not deleted: %w", err)
	}
	return func(deleted bool) {
		// A failure leaves a note that has no effect while the session is there.
		if err := notePause(func(ctx context.Context) error { return projectx.SettleDeleted(ctx, m.Name, deleted) }); err != nil {
			log.Printf("delete %s: the note of its project was not settled: %v", m.Name, err)
		}
	}, nil
}

// admitRunHalt admits the halt that a scheduled run asks for, and announces it like a pause's stop: a
// start or an input of the member that comes after a pause and its lift must not run beside it. done is
// called when the halt is through. Any other halt is let through.
func admitRunHalt(m session.Meta, run arrival) (done func(), ref *SpawnRefusal) {
	if run.IsZero() || len(projectsOver(m)) == 0 {
		return func() {}, nil
	}
	err := pressUnlessPausedFor(m.Name, true, run, func() error {
		done = announceStop(m.Name)
		return nil
	})
	var refused *sendRefused
	switch {
	case errors.As(err, &refused):
		return nil, &SpawnRefusal{Status: refused.status, Code: refused.code, Message: refused.msg}
	case err != nil || done == nil:
		return nil, refusedByPause(nil, projectx.ErrBusy)
	}
	return done, nil
}

// dropPausedRuns takes out the scheduled prompts that wait in the sessions of a paused project. Their
// runs are over, and their histories say so. all is false when some may be left.
func dropPausedRuns(project string, metas []session.Meta) (all bool) {
	all = true
	for _, m := range metas {
		if !slices.Contains(projectsOver(m), project) {
			continue
		}
		if err := agents.DropOverRuns(m.Name); err != nil {
			log.Printf("project %s: scheduled prompts of its pause may be left in %s: %v", project, m.Name, err)
			all = false
		}
	}
	return all
}
