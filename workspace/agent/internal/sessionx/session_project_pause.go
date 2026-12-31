package sessionx

// Pausing a project (ADR 0158 decision 15): every session of it, and every child of one, is stopped
// so that it can be resumed, and none is started until the pause is lifted, except by the member.
//
// The pause is recorded first. A start asks before it launches (reserveLaunch) and again once its
// process is up and its meta is written, so of a start and a pause that cross, one sees the other.

import (
	"context"
	"log"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

const (
	errCodeProjectPaused = "project_paused"
	// pauseWait is how long a pause waits for its sessions to stop before it answers. The Control
	// Plane gives up after 30 s.
	pauseWait = 15 * time.Second
	// pauseWrite bounds one write of the record.
	pauseWrite = 10 * time.Second
	// pauseStoppers is how many sessions are stopped at a time.
	pauseStoppers = 4
)

// projectsOver lists the projects m counts under: its own, and that of every session above it.
func projectsOver(m session.Meta) []string {
	var ids []string
	seen := map[string]bool{}
	for {
		if m.ProjectID != "" && !slices.Contains(ids, m.ProjectID) {
			ids = append(ids, m.ProjectID)
		}
		if !session.InUnattendedChain(m) || seen[m.OriginSession] {
			return ids
		}
		seen[m.OriginSession] = true
		above, ok := session.ReadMeta(m.OriginSession)
		if !ok {
			return ids
		}
		m = above
	}
}

// pausesHolding lists the paused projects that keep m from running.
func pausesHolding(m session.Meta) ([]string, error) {
	var held []string
	for _, id := range projectsOver(m) {
		p, err := projectx.PauseOf(id)
		if err != nil {
			return nil, err
		}
		if p.Holds(m.Name) {
			held = append(held, id)
		}
	}
	return held, nil
}

// pauseRefusal refuses to start m while a project it counts under is paused, or while that cannot be
// found out.
func pauseRefusal(m session.Meta) *SpawnRefusal {
	held, err := pausesHolding(m)
	switch {
	case err != nil:
		return &SpawnRefusal{Status: http.StatusInternalServerError, Code: "projects_unavailable", Message: err.Error()}
	case len(held) > 0:
		return &SpawnRefusal{Status: http.StatusConflict, Code: errCodeProjectPaused,
			Message: "the project of this session is paused, so nothing was started"}
	}
	return nil
}

// stopIfPaused stops m, whose process has just come up, when its project was paused meanwhile. The
// caller may hold locks a stop waits for, so it does not wait for the stop.
func stopIfPaused(m session.Meta) {
	held, err := pausesHolding(m)
	if err != nil {
		log.Printf("session %s: whether its project is paused is not known: %v", m.Name, err)
	}
	for _, id := range held {
		go stopPaused(id)
	}
}

var (
	// pauseMu is held for reading from the last look at a pause to the end of the stop it leads to,
	// and for writing while the member resumes a session or lifts the pause.
	pauseMu sync.RWMutex
	// pausePass admits one round of stopping at a time.
	pausePass sync.Mutex
	// haltPaused is a test seam.
	haltPaused = haltSessionMeta
)

// stopPaused stops every running session the pause of the project holds. It can run any number of
// times, and the reconciler does so for as long as the pause is in force.
func stopPaused(project string) {
	pausePass.Lock()
	defer pausePass.Unlock()
	p, err := projectx.PauseOf(project)
	if err != nil || !p.InForce() {
		return
	}
	metas, unreadable, err := session.ListMetasChecked()
	if err != nil {
		log.Printf("project %s: its sessions could not be listed to stop them: %v", project, err)
		return
	}
	var run []session.Meta
	var names []string
	for _, m := range metas {
		if p.Holds(m.Name) && slices.Contains(projectsOver(m), project) && sessionAliveFn(m) {
			run, names = append(run, m), append(names, m.Name)
		}
	}
	if len(run) > 0 {
		if err := notePause(func(ctx context.Context) error { return projectx.NoteStopping(ctx, project, names...) }); err != nil {
			// Stopped all the same: the list is only what the member is shown.
			log.Printf("project %s: the sessions its pause stops were not recorded: %v", project, err)
		}
	}
	failed := make([]bool, len(run))
	var wg sync.WaitGroup
	slots := make(chan struct{}, pauseStoppers)
	for i, m := range run {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			failed[i] = !stopHeld(project, m)
		}()
	}
	wg.Wait()
	if p.Stopping && len(unreadable) == 0 && !slices.Contains(failed, true) {
		if err := notePause(func(ctx context.Context) error { return projectx.NoteStopped(ctx, project) }); err != nil {
			log.Printf("project %s: the end of its stop was not recorded: %v", project, err)
		}
	}
}

// stopHeld stops m unless the pause no longer holds it, and says whether nothing is left to do.
func stopHeld(project string, m session.Meta) bool {
	pauseMu.RLock()
	defer pauseMu.RUnlock()
	p, err := projectx.PauseOf(project)
	if err != nil {
		return false
	}
	if !p.Holds(m.Name) {
		return true
	}
	if _, err := haltPaused(m); err != nil {
		log.Printf("project %s: session %s could not be stopped for the pause: %v", project, m.Name, err)
		return false
	}
	return true
}

func notePause(write func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), pauseWrite)
	defer cancel()
	return write(ctx)
}

// SweepProjectPauses stops what still runs in a paused project (the reconciler's tick): a session
// that could not be stopped, or a stop that an Agent's end cut short.
func SweepProjectPauses() {
	ps, err := projectx.List()
	if err != nil {
		return // the member is told by every request about a project
	}
	for _, p := range ps {
		if p.Pause.InForce() {
			stopPaused(p.ID)
		}
	}
}

type projectPauseReq struct {
	ID string `json:"id"`
}

// HandleProjectPause is POST /projects/pause. The answer says stopping when a session may still run;
// the stop goes on without the request.
func HandleProjectPause(w http.ResponseWriter, r *http.Request) {
	var q projectPauseReq
	if !decodeProjectReq(w, r, &q) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pauseWrite)
	defer cancel()
	p, err := projectx.SetPaused(ctx, q.ID)
	if err == nil && p.Pause.Stopping {
		done := make(chan struct{})
		go func() {
			defer close(done)
			stopPaused(q.ID)
		}()
		select {
		case <-done:
		case <-time.After(pauseWait):
		}
		if now, err := projectx.Get(q.ID); err == nil {
			p = now
		}
	}
	projectx.AnswerPause(w, p, err)
}

// HandleProjectLift is POST /projects/lift. It starts nothing.
func HandleProjectLift(w http.ResponseWriter, r *http.Request) {
	var q projectPauseReq
	if !decodeProjectReq(w, r, &q) {
		return
	}
	pauseMu.Lock()
	defer pauseMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), pauseWrite)
	defer cancel()
	p, err := projectx.LiftPause(ctx, q.ID)
	projectx.AnswerPause(w, p, err)
}

type projectResumeReq struct {
	Session string `json:"session"`
}

// HandleProjectResume is POST /projects/resume: the start of a session, which the member alone may
// ask for while its project is paused. Every other start is refused then (pauseRefusal).
func HandleProjectResume(w http.ResponseWriter, r *http.Request) {
	var q projectResumeReq
	if !decodeProjectReq(w, r, &q) {
		return
	}
	if !session.ValidName(q.Session) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	if m, ok := session.ReadMeta(q.Session); ok && !m.Archived {
		if err := noteResumed(r.Context(), m); err != nil {
			projectx.AnswerPause(w, projectx.Project{}, err)
			return
		}
	}
	r.SetPathValue("name", q.Session)
	HandleStartSession(w, r)
}

func noteResumed(ctx context.Context, m session.Meta) error {
	pauseMu.Lock()
	defer pauseMu.Unlock()
	held, err := pausesHolding(m)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, pauseWrite)
	defer cancel()
	for _, id := range held {
		if err := projectx.NoteResumed(ctx, id, m.Name); err != nil {
			return err
		}
	}
	return nil
}

func decodeProjectReq(w http.ResponseWriter, r *http.Request, v any) bool {
	if serr := httpx.DecodeStrictJSON(r, v, projectx.MaxRequest); serr != nil {
		httpx.WriteErr(w, serr.Status, serr.Code, serr.Message)
		return false
	}
	return true
}
