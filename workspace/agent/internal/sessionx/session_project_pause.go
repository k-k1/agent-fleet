package sessionx

// Pausing a project (ADR 0158 decision 15): every session of it, and every child of one, is stopped
// so that it can be resumed, and none is started until the pause is lifted, except by the member.
//
// The pause is recorded first. A start asks before it launches (reserveLaunch) and again once its
// process is up and its meta is written, so of a start and a pause that cross, one sees the other.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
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

// projectsOver lists the projects m counts under: its own, those noted when it was made, and those
// of every session above it.
func projectsOver(m session.Meta) []string {
	var ids []string
	seen := map[string]bool{}
	for {
		for _, id := range append([]string{m.ProjectID}, m.UnderProjects...) {
			if id != "" && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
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

// projectsAbove is projectsOver without m's own, for a session made from m that takes that one too.
func projectsAbove(m session.Meta) []string { return without(projectsOver(m), m.ProjectID) }

func without(ids []string, id string) []string {
	return slices.DeleteFunc(ids, func(s string) bool { return s == id })
}

// projectsHolding lists the projects m counts under whose pause meets the condition.
func projectsHolding(m session.Meta, when func(*projectx.Pause) bool) ([]string, error) {
	var held []string
	for _, id := range projectsOver(m) {
		p, err := projectx.PauseOf(id)
		if err != nil {
			return nil, err
		}
		if when(p) {
			held = append(held, id)
		}
	}
	return held, nil
}

func pausesHolding(m session.Meta) ([]string, error) {
	return projectsHolding(m, func(p *projectx.Pause) bool { return p.Holds(m.Name) })
}

// memberStarts counts the starts the member has asked for under a pause (HandleProjectResume), by
// session. Only the start in progress is let through: the record that the member resumed the
// session outlives it, and must not let anybody else start the session again.
var memberStarts = struct {
	sync.Mutex
	n map[string]int
}{n: map[string]int{}}

func memberStart(name string) (done func()) {
	memberStarts.Lock()
	defer memberStarts.Unlock()
	memberStarts.n[name]++
	return func() {
		memberStarts.Lock()
		defer memberStarts.Unlock()
		if memberStarts.n[name]--; memberStarts.n[name] == 0 {
			delete(memberStarts.n, name)
		}
	}
}

func memberStarting(name string) bool {
	memberStarts.Lock()
	defer memberStarts.Unlock()
	return memberStarts.n[name] > 0
}

// pauseRefusal refuses to start m while a project it counts under is paused, or while that cannot be
// found out.
func pauseRefusal(m session.Meta) *SpawnRefusal {
	return refusedByPause(projectsHolding(m, func(p *projectx.Pause) bool {
		return p.InForce() && (p.Holds(m.Name) || !memberStarting(m.Name))
	}))
}

// pausedInputRefusal refuses input to a running session that a pause is about to stop.
func pausedInputRefusal(m session.Meta) *SpawnRefusal { return refusedByPause(pausesHolding(m)) }

func refusedByPause(held []string, err error) *SpawnRefusal {
	switch {
	case err != nil:
		return &SpawnRefusal{Status: http.StatusInternalServerError, Code: "projects_unavailable", Message: err.Error()}
	case len(held) > 0:
		return &SpawnRefusal{Status: http.StatusConflict, Code: errCodeProjectPaused,
			Message: "the project of this session is paused, so nothing was started or sent"}
	}
	return nil
}

// launches are the sessions being started that count under a project, from the check of the pause to
// the end of the reservation (reserveFolder). Both ends run inside the launch gate.
var launches = map[*session.Meta]bool{}

func noteLaunch(m session.Meta) (done func()) {
	if len(projectsOver(m)) == 0 {
		return func() {}
	}
	launches[&m] = true
	return func() { delete(launches, &m) }
}

// startsIn says whether a start that the pause did not see is still under way in the project.
func startsIn(project string, p *projectx.Pause) (on bool) {
	gitx.WithLaunchGate(func() {
		for m := range launches {
			on = on || p.Holds(m.Name) && slices.Contains(projectsOver(*m), project)
		}
	})
	return on
}

// paneProjectsEnv carries the projects a pane counts under. A pane is up before its session's meta
// is written, and outlives an Agent that ends in between.
const paneProjectsEnv = "AF_PROJECT_IDS"

// lostPanes lists the panes without a meta, with the projects each counts under. A test seam.
var lostPanes = func() (map[string][]string, error) {
	live, err := tmuxx.LiveSessionNamesChecked()
	if err != nil {
		return nil, err
	}
	lost := map[string][]string{}
	for name := range live {
		if _, st := session.ReadMetaState(name); st != session.MetaAbsent {
			continue
		}
		out, err := tmuxx.Output("show-environment", "-t", "="+session.TmuxName(name), paneProjectsEnv)
		if _, ids, ok := strings.Cut(strings.TrimSpace(string(out)), "="); err == nil && ok {
			lost[name] = strings.Split(ids, ",") // an error means the pane is gone or carries none
		}
	}
	return lost, nil
}

// endLostPane is a test seam.
var endLostPane = func(name string) error {
	if out, err := EndPane(session.TmuxName(name), paneRefreshCap); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	return nil
}

// stopLostPanes stops the panes of the project whose session was never recorded, and says whether
// none is left.
func stopLostPanes(project string) bool {
	lost, err := lostPanes()
	if err != nil {
		log.Printf("project %s: the panes could not be listed to stop them: %v", project, err)
		return false
	}
	all := true
	for name, ids := range lost {
		if !slices.Contains(ids, project) {
			continue
		}
		if err := endLostPane(name); err != nil {
			log.Printf("project %s: the unrecorded pane %s could not be stopped: %v", project, name, err)
			all = false
		}
	}
	return all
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
	// pauseMu is held for reading from the last look at a pause to the end of what follows from it, a
	// stop or a first prompt, and for writing while the pause changes. It comes before the lock of the
	// projects file, and is never taken while a caller holds it already.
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
	// Before the sessions are listed: a start that ends in between is in the list.
	starting := startsIn(project, p)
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
		if err := notePause(func(ctx context.Context) error { return projectx.NoteStopping(ctx, project, p.ID, names...) }); err != nil {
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
			failed[i] = !stopHeld(project, p.ID, m)
		}()
	}
	wg.Wait()
	lost := stopLostPanes(project)
	if (p.Stopping || len(run) > 0) && lost && !starting && len(unreadable) == 0 && !slices.Contains(failed, true) {
		if err := notePause(func(ctx context.Context) error { return projectx.NoteStopped(ctx, project, p.ID) }); err != nil {
			log.Printf("project %s: the end of its stop was not recorded: %v", project, err)
		}
	}
}

// stopHeld stops m unless the pause no longer holds it, and says whether nothing is left to do.
func stopHeld(project, pause string, m session.Meta) bool {
	pauseMu.RLock()
	defer pauseMu.RUnlock()
	p, err := projectx.PauseOf(project)
	if err != nil {
		return false
	}
	if p == nil || p.ID != pause || !p.Holds(m.Name) {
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
	p, err := setPaused(r.Context(), q.ID)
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

func setPaused(ctx context.Context, project string) (projectx.Project, error) {
	pauseMu.Lock()
	defer pauseMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, pauseWrite)
	defer cancel()
	return projectx.SetPaused(ctx, project)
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
	defer memberStart(q.Session)()
	m, ok := session.ReadMeta(q.Session)
	if ok && !m.Archived {
		if err := noteResumed(r.Context(), m); err != nil {
			projectx.AnswerPause(w, projectx.Project{}, err)
			return
		}
	}
	if startSession(w, r, q.Session) {
		httpx.WriteJSON(w, http.StatusOK, projectResumeWire{OK: true, Session: q.Session})
	} else if ok {
		noteNotResumed(m)
	}
}

// projectResumeWire names the session, which is what the Control Plane audits.
type projectResumeWire struct {
	OK      bool   `json:"ok"`
	Session string `json:"session"`
}

// noteNotResumed takes the record back when the session does not run, so that a start from before
// the pause is not left alone for it.
func noteNotResumed(m session.Meta) {
	pauseMu.Lock()
	defer pauseMu.Unlock()
	if sessionAliveFn(m) {
		return
	}
	for _, id := range projectsOver(m) {
		err := notePause(func(ctx context.Context) error { return projectx.NoteNotResumed(ctx, id, m.Name) })
		if err != nil && !errors.Is(err, projectx.ErrNotFound) {
			log.Printf("project %s: that session %s was not resumed is not recorded: %v", id, m.Name, err)
		}
	}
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
