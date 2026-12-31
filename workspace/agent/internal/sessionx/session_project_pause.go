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
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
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
	// pauseChange bounds how long a change by the member waits for its turn.
	pauseChange = 20 * time.Second
	// pauseStoppers is how many sessions are stopped at a time.
	pauseStoppers = 4
)

// projectsOver lists the projects m counts under: its own, those noted when it was made, and those
// of every session above it.
func projectsOver(m session.Meta) []string { return projectsOverBy(m, session.ReadMeta) }

// projectsOverIn is projectsOver over records that the caller has read already.
func projectsOverIn(m session.Meta, metas map[string]session.Meta) []string {
	return projectsOverBy(m, func(name string) (session.Meta, bool) { above, ok := metas[name]; return above, ok })
}

func projectsOverBy(m session.Meta, read func(name string) (session.Meta, bool)) []string {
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
		above, ok := read(m.OriginSession)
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

// pauseRefusal refuses to start m while a project it counts under is paused, or while that cannot be
// found out. That the member has resumed it before is no leave to start it again.
func pauseRefusal(m session.Meta) *SpawnRefusal {
	return refusedByPause(projectsHolding(m, (*projectx.Pause).InForce))
}

// pausedInputRefusal refuses what the member's resume allows: that very start, and input while the
// session runs. A stop that the pause has begun goes on after a lift or a resume, and would end the
// process that took the input.
func pausedInputRefusal(m session.Meta) *SpawnRefusal {
	if ref := refusedByPause(pausesHolding(m)); ref != nil {
		return ref
	}
	if stopUnderWay(m.Name) {
		return refusedByPause(nil, projectx.ErrBusy)
	}
	return nil
}

// pausedSend looks at the pause before a prompt is typed by a delivery that nobody waits for: its
// session can have been paused during its waits.
func pausedSend(name string) error {
	return pressUnlessPaused(name, func() error { return nil })
}

// pressUnlessPaused presses the keys that submit a prompt, unless the session is paused. The pause
// cannot be recorded between the look and the keys: recorded before, no turn starts, and recorded
// after, its stop finds the turn.
func pressUnlessPaused(name string, press func() error) error {
	return pressUnlessPausedFor(name, true, arrival{}, press)
}

// pressUnlessPausedFor is pressUnlessPaused for a sender that may be there. A record that cannot be
// read holds back what nobody attends to, and lets the member's own input through as elsewhere, unless
// a stop for a pause is known to be under way. arrived is as for arrivalRefusal, asked together with
// the rest: a pause that came and went since then counts too.
func pressUnlessPausedFor(name string, unattended bool, arrived arrival, press func() error) error {
	release, err := keepPauseOut(name, unattended, arrived)
	if err != nil {
		return err
	}
	defer release()
	return press()
}

// keepPauseOut is the look of pressUnlessPausedFor. No pause is recorded until release.
func keepPauseOut(name string, unattended bool, arrived arrival) (release func(), err error) {
	m, st := readMetaDecide(name)
	if st == session.MetaUnreadable && !unattended && arrived.IsZero() && !stopUnderWay(name) {
		return func() {}, nil
	}
	if st == session.MetaUnreadable {
		return nil, &sendRefused{status: http.StatusInternalServerError, code: "meta_unreadable",
			msg: "the session's record could not be read, so nothing was sent"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), pauseWrite)
	defer cancel()
	release, err = holdPauses(ctx, projectsOver(m), false)
	if err != nil {
		ref := refusedByPause(nil, err)
		return nil, &sendRefused{status: ref.Status, code: ref.Code, msg: ref.Message}
	}
	ref := pausedInputRefusal(m)
	if ref == nil {
		ref = heldBackRefusal(m, arrived)
	}
	if ref != nil {
		release()
		return nil, &sendRefused{status: ref.Status, code: ref.Code, msg: ref.Message}
	}
	return release, nil
}

// errLeftByPause is errSubmitLeft for a pause that came between the text and its Enter. It keeps the
// code, by which every sender knows not to send the text again.
var errLeftByPause = &sendRefused{status: http.StatusConflict, code: errSubmitLeft.code, gate: true,
	msg: "プロジェクトが一時停止されたため送信していません。文面が端末の入力欄に残っています。端末で確認して、送信するか消してください / " +
		"the project was paused, so this was not submitted; it is still in the terminal's input box, " +
		"submit or clear it there"}

// errErasedByPause is the same with the text taken out again.
var errErasedByPause = &sendRefused{status: http.StatusConflict, code: errCodeProjectPaused,
	msg: "the project was paused, so this was not submitted"}

func leftByPause() error { return fmt.Errorf("%w: %w", errLeftByPause, errSubmitLeft) }

// promptLeftOption marks a pane whose input box may hold a prompt that was not submitted. It ends with
// the pane, and outlives the Agent as the text does.
const promptLeftOption = "@af_prompt_left"

// boxMark is that mark for one send, whose token is the option's value. It is set before the text goes
// in and removed once the text is gone, so a text that stays has it whatever fails in between: with no
// mark, nothing is typed. A send that finds the mark of an earlier one puts its own in the place, and
// the earlier one then has nothing left to remove.
//
// Everything but release needs the box held (holdBox).
type boxMark struct {
	name, pane, token string
	arrived           arrival // promptMarks.arrived
	on                bool    // set by this send
	placed            bool    // the same, by its latest try to type
	stays             bool    // the box may hold a text that is not this send's, or that this send leaves
	again             bool    // the prompt was typed twice, so a receipt may be the first copy's
}

var boxMarks atomic.Uint64

func newBoxMark(name, pane string) *boxMark {
	return &boxMark{name: name, pane: pane, token: fmt.Sprintf("%x-%x", time.Now().UnixNano(), boxMarks.Add(1))}
}

func (b *boxMark) option(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), enterTimeout)
	defer cancel()
	return tmuxx.CombinedOutputContext(ctx, args...)
}

// read answers the token on the pane, "" for none.
func (b *boxMark) read() (string, error) {
	out, err := b.option("show-options", "-p", "-q", "-v", "-t", b.pane, promptLeftOption)
	return strings.TrimSpace(string(out)), err
}

// foreign says whether the pane has the mark of another send. When in doubt, true.
func (b *boxMark) foreign() bool {
	token, err := b.read()
	return err != nil || token != "" && token != b.token
}

// set marks the pane. alone asks for an input box with nothing else in it: text typed behind a prompt
// that was left there would be submitted with it. When in doubt that is refused, and a restart of the
// session clears the way.
func (b *boxMark) set(alone bool) error {
	out, err := b.option("set-option", "-p", "-o", "-t", b.pane, promptLeftOption, b.token)
	b.stays = err != nil && strings.Contains(string(out), "already set")
	if b.stays {
		if alone {
			if empty, _ := boxEmpty(b.name, b.pane); !empty {
				return errSubmitLeft
			}
			b.stays = false
		}
		out, err = b.option("set-option", "-p", "-t", b.pane, promptLeftOption, b.token)
	}
	if err != nil {
		return textErr(err, out)
	}
	b.on, b.placed = true, true
	return nil
}

func (b *boxMark) remove() {
	if !b.on {
		return
	}
	token, err := b.read()
	if err == nil && token != "" && token != b.token {
		return
	}
	if err == nil {
		_, err = b.option("set-option", "-p", "-u", "-t", b.pane, promptLeftOption)
	}
	if err != nil {
		log.Printf("session %s: its input box may stay marked as holding a prompt: %v", b.name, err)
	}
}

// release ends a send whose Enters are through. Each of them can have been swallowed, so the mark goes
// only when the prompt is known to be received or the box is seen empty, or when the box cannot be read and took
// the Enters.
func (b *boxMark) release(received, enterFailed bool) {
	defer holdBox(b.name)()
	if !received || b.again {
		if empty, reads := boxEmpty(b.name, b.pane); !empty && (reads || enterFailed) {
			return
		}
	}
	b.remove()
}

// boxWriters has a lock for each session. It is held from the look at the input box until the Enter
// that follows from it is settled, by a send, by its later Enters and by the command a stop types. The
// mark cannot serve for that: it says that a text may be left, not that somebody is at work. It comes
// after the terminal lock and before the locks of the pause.
var boxWriters sync.Map

func boxWriter(name string) *sync.Mutex {
	l, _ := boxWriters.LoadOrStore(name, &sync.Mutex{})
	return l.(*sync.Mutex)
}

func holdBox(name string) (release func()) {
	l := boxWriter(name)
	l.Lock()
	return l.Unlock
}

// boxEmpty says whether the input box is seen to hold nothing, and whether the kind's box can be read
// at all.
func boxEmpty(name, pane string) (empty, reads bool) {
	a, _ := RegisteredAgent(promptKind(name))
	composer, ok := a.(agents.EmptyComposerReader)
	_, confirms := a.(agents.DeliveryBaseliner) // confirmPromptDelivery reads the same box
	if !ok && !confirms {
		return false, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), enterTimeout)
	defer cancel()
	frame, err := captureStyledPane(ctx, pane)
	switch {
	case err != nil:
		return false, true
	case ok:
		return composer.ComposerEmpty(frame), true
	}
	return composerEmpty(withoutComposerHint(frame)), true
}

func inProject(name string) bool {
	m, ok := session.ReadMeta(name)
	return ok && len(projectsOver(m)) > 0
}

func refusedByPause(held []string, err error) *SpawnRefusal {
	switch {
	case errors.Is(err, projectx.ErrBusy):
		return &SpawnRefusal{Status: http.StatusServiceUnavailable, Code: "projects_busy", Message: err.Error()}
	case err != nil:
		return &SpawnRefusal{Status: http.StatusInternalServerError, Code: "projects_unavailable", Message: err.Error()}
	case len(held) > 0:
		return &SpawnRefusal{Status: http.StatusConflict, Code: errCodeProjectPaused,
			Message: "the project of this session is paused, so nothing was started or sent"}
	}
	return nil
}

// launches are the sessions being started that count under a project, from the check of the pause to
// the end of the reservation (reserveFolder). Both ends run inside the launch gate. The value is
// replacedName.
var launches = map[*session.Meta]string{}

func noteLaunch(m session.Meta, src *session.Meta) (done func()) {
	if len(projectsOver(m)) == 0 {
		return func() {}
	}
	launches[&m] = replacedName(m, src)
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

// startOf says whether the pane name may belong to a start that is still under way, whose owner
// records or stops it. A recreate reserves without a name, so any of those counts.
func startOf(name string) (on bool) {
	gitx.WithLaunchGate(func() {
		for m := range launches {
			on = on || m.Name == name || m.Name == ""
		}
	})
	return on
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
func stopLostPanes(project, pause string) bool {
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
		if startOf(name) {
			all = false
			continue
		}
		// Asked after the start: one that ended since the panes were listed has left its meta.
		if _, st := session.ReadMetaState(name); st != session.MetaAbsent {
			continue
		}
		if !underPause(project, pause, name, func() error { return endLostPane(name) }) {
			log.Printf("project %s: the unrecorded pane %s was not stopped", project, name)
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
		stopInBackground(func() { stopPaused(id) })
	}
}

var (
	// pauseLocks has one projectLock for each project that was asked for.
	pauseLocks sync.Map
	// haltPaused is a test seam.
	haltPaused = haltSessionMeta
	// stopInBackground is a test seam: a test waits for what it has started.
	stopInBackground = func(f func()) { go f() }
)

type projectLock struct {
	// state is held for reading from the last look at the pause until what follows from it has
	// begun, a stop or a prompt, and for writing while the pause changes. It comes before the lock of
	// the projects file. Take it through holdPauses only.
	state sync.RWMutex
	// pass admits one round of stopping at a time.
	pass sync.Mutex
}

func lockOf(project string) *projectLock {
	l, _ := pauseLocks.LoadOrStore(project, &projectLock{})
	return l.(*projectLock)
}

// holdPauses takes the state locks of the projects, or gives up with ErrBusy when ctx ends. It
// tries again and again rather than queue: a first prompt can hold a lock for seconds, and a writer
// that queues behind it would keep every new reader out.
func holdPauses(ctx context.Context, projects []string, change bool) (release func(), err error) {
	var held []func()
	release = func() {
		for _, unlock := range held {
			unlock()
		}
	}
	projects = slices.Sorted(slices.Values(projects)) // one order for all
	for _, id := range projects {
		l := lockOf(id)
		try, unlock := l.state.TryRLock, l.state.RUnlock
		if change {
			try, unlock = l.state.TryLock, l.state.Unlock
		}
		if !tryUntil(ctx, try) {
			release()
			return func() {}, projectx.ErrBusy
		}
		held = append(held, unlock)
	}
	return release, nil
}

// changePause runs a change of the project's pause.
func changePause(ctx context.Context, project string, change func(context.Context, string) (projectx.Project, error)) (projectx.Project, error) {
	ctx, cancel := context.WithTimeout(ctx, pauseChange)
	defer cancel()
	release, err := holdPauses(ctx, []string{project}, true)
	if err != nil {
		return projectx.Project{}, err
	}
	defer release()
	defer agents.ChangeHold()()
	return change(ctx, project)
}

// stopPaused stops every running session the pause of the project holds. It can run any number of
// times, and the reconciler does so for as long as the pause is in force.
func stopPaused(project string) {
	pass := &lockOf(project).pass
	pass.Lock()
	defer pass.Unlock()
	p, err := projectx.PauseOf(project)
	if err != nil {
		return
	}
	if !p.InForce() { // lifted before this pass: the runs that waited are over all the same
		if metas, unreadable, err := session.ListMetasChecked(); p != nil && err == nil {
			if dropPausedRuns(project, metas) && len(unreadable) == 0 {
				runsDropped.Store(project, p.ID)
			}
		}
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
	dropPausedRuns(project, metas) // after the stops, whose sessions take none any more
	lost := stopLostPanes(project, p.ID)
	if (p.Stopping || len(run) > 0) && lost && !starting && len(unreadable) == 0 && !slices.Contains(failed, true) {
		if err := notePause(func(ctx context.Context) error { return projectx.NoteStopped(ctx, project, p.ID) }); err != nil {
			log.Printf("project %s: the end of its stop was not recorded: %v", project, err)
		}
	}
}

// stopHeld stops m unless the pause no longer holds it, and says whether nothing is left to do.
func stopHeld(project, pause string, m session.Meta) bool {
	return underPause(project, pause, m.Name, func() error {
		_, err := haltPaused(m)
		if err != nil {
			log.Printf("project %s: session %s could not be stopped for the pause: %v", project, m.Name, err)
		}
		return err
	})
}

// underPause runs stop if that very pause holds the session, and says whether nothing is left to do
// for it. A stop can take many seconds, so the pause can change meanwhile; a start of the session
// waits for it (awaitStop).
func underPause(project, pause, name string, stop func() error) bool {
	over, done := admitStop(project, pause, name)
	if done == nil {
		return over
	}
	defer done()
	return stop() == nil
}

// admitStop decides on a stop and announces it as one step. done is nil when there is none to run,
// and over then says whether that is because the pause does not hold the session.
//
// A stop goes by the session's name, so it must not run beside a start, whose new process it would
// end even after a lift. Either is refused while the other is under way, and both are decided inside
// the launch gate (reserveFolder). The end of the start asks for the stop again.
func admitStop(project, pause, name string) (over bool, done func()) {
	ctx, cancel := context.WithTimeout(context.Background(), pauseWrite)
	defer cancel()
	release, err := holdPauses(ctx, []string{project}, false)
	if err != nil {
		return false, nil
	}
	defer release()
	p, err := projectx.PauseOf(project)
	if err != nil {
		return false, nil
	}
	if !p.Holds(name) || p.ID != pause {
		return true, nil
	}
	return false, announceStop(name)
}

// announceStop announces a stop of the session, unless a start of it is under way: nil then. done ends it.
func announceStop(name string) (done func()) {
	starting := false
	gitx.WithLaunchGate(func() {
		for _, replaces := range launches {
			starting = starting || replaces == name
		}
		if !starting {
			pauseStops.Lock()
			defer pauseStops.Unlock()
			pauseStops.n[name]++
		}
	})
	if starting {
		return nil
	}
	return func() {
		pauseStops.Lock()
		defer pauseStops.Unlock()
		if pauseStops.n[name]--; pauseStops.n[name] == 0 {
			delete(pauseStops.n, name)
		}
	}
}

// pauseStops counts the stops for a pause that are under way, by session.
var pauseStops = struct {
	sync.Mutex
	n map[string]int
}{n: map[string]int{}}

func stopUnderWay(name string) bool {
	pauseStops.Lock()
	defer pauseStops.Unlock()
	return pauseStops.n[name] > 0
}

// awaitStop waits for a stop that a pause has begun: a start beside it would be stopped as well.
func awaitStop(ctx context.Context, name string) bool {
	ctx, cancel := context.WithTimeout(ctx, pauseChange)
	defer cancel()
	return tryUntil(ctx, func() bool { return !stopUnderWay(name) })
}

// tryUntil tries until it works, or until ctx ends.
func tryUntil(ctx context.Context, try func() bool) bool {
	for !try() {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(5 * time.Millisecond):
		}
	}
	return true
}

// runsDropped has, by project, the ended pause whose runs this process has dropped.
var runsDropped sync.Map

func notePause(write func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), pauseWrite)
	defer cancel()
	return write(ctx)
}

// SweepProjectPauses stops what still runs in a paused project (the reconciler's tick): a session
// that could not be stopped, or a stop that an Agent's end cut short. A pause that has ended gets one
// complete pass per process, for the runs it ended.
func SweepProjectPauses() {
	ps, err := projectx.Pauses()
	if err != nil {
		return // the member is told by every request about a project
	}
	var wg sync.WaitGroup
	for id, p := range ps {
		if done, _ := runsDropped.Load(id); p.InForce() || done != p.ID {
			wg.Go(func() { stopPaused(id) })
		}
	}
	wg.Wait()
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
	p, err := changePause(r.Context(), q.ID, projectx.SetPaused)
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
	p, err := changePause(r.Context(), q.ID, projectx.LiftPause)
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
	// One at a time for a session: a request that fails takes back only what it noted itself.
	l, _ := resumeLocks.LoadOrStore(q.Session, &sync.Mutex{})
	turn := l.(*sync.Mutex)
	if !tryUntil(r.Context(), turn.TryLock) {
		projectx.AnswerPause(w, projectx.Project{}, projectx.ErrBusy)
		return
	}
	defer turn.Unlock()
	var noted []resumeNote
	m, ok := session.ReadMeta(q.Session)
	if ok && !m.Archived {
		var err error
		if noted, err = noteResumed(r.Context(), m); err != nil {
			noteNotResumed(m, noted)
			projectx.AnswerPause(w, projectx.Project{}, err)
			return
		}
	}
	if startSession(w, r, q.Session, toStartByMember) {
		httpx.WriteJSON(w, http.StatusOK, projectResumeWire{OK: true, Session: q.Session})
		return
	}
	noteNotResumed(m, noted)
}

// resumeLocks has one lock for each session the member has resumed.
var resumeLocks sync.Map

// resumeNote is a pause on which the member's resume of a session was noted.
type resumeNote struct{ project, pause string }

// projectResumeWire names the session, which is what the Control Plane audits.
type projectResumeWire struct {
	OK      bool   `json:"ok"`
	Session string `json:"session"`
}

// noteNotResumed takes the notes of a resume that failed back, so that what runs from before the
// pause is not left alone for it.
func noteNotResumed(m session.Meta, noted []resumeNote) {
	for _, n := range noted {
		_, err := changePause(context.Background(), n.project, func(ctx context.Context, id string) (projectx.Project, error) {
			return projectx.Project{}, projectx.NoteNotResumed(ctx, id, n.pause, m.Name)
		})
		if err != nil && !errors.Is(err, projectx.ErrNotFound) {
			log.Printf("project %s: that session %s was not resumed is not recorded: %v", n.project, m.Name, err)
		}
	}
	if len(noted) > 0 {
		stopIfPaused(m)
	}
}

// noteResumed notes the member's resume on every pause that holds the session, and lists those.
func noteResumed(ctx context.Context, m session.Meta) (noted []resumeNote, err error) {
	ctx, cancel := context.WithTimeout(ctx, pauseChange)
	defer cancel()
	over := projectsOver(m)
	release, err := holdPauses(ctx, over, true)
	if err != nil {
		return nil, err
	}
	defer release()
	for _, id := range over {
		p, err := projectx.PauseOf(id)
		if err != nil {
			return noted, err
		}
		if !p.Holds(m.Name) {
			continue
		}
		if err := projectx.NoteResumed(ctx, id, m.Name); err != nil {
			return noted, err
		}
		noted = append(noted, resumeNote{id, p.ID})
	}
	return noted, nil
}

func decodeProjectReq(w http.ResponseWriter, r *http.Request, v any) bool {
	if serr := httpx.DecodeStrictJSON(r, v, projectx.MaxRequest); serr != nil {
		httpx.WriteErr(w, serr.Status, serr.Code, serr.Message)
		return false
	}
	return true
}
