package sessionx

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// pauseProbe is a project whose sessions run and stop on paper.
type pauseProbe struct {
	*projectProbe
	mu     sync.Mutex
	alive  map[string]bool
	halted []string
	stuck  map[string]bool // sessions that do not stop
}

func newPauseProbe(t *testing.T) *pauseProbe {
	p := &pauseProbe{projectProbe: newProjectProbe(t), alive: map[string]bool{}, stuck: map[string]bool{}}
	prev, prevLost, prevEnd := haltPaused, lostPanes, endLostPane
	lostPanes = func() (map[string][]string, error) { return nil, nil }
	haltPaused = func(m session.Meta) (session.Meta, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.stuck[m.Name] {
			return m, errors.New("probe: it does not stop")
		}
		p.alive[m.Name], p.halted = false, append(p.halted, m.Name)
		return m, nil
	}
	sessionAliveFn = func(m session.Meta) bool { // newCreateProbe puts it back
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.alive[m.Name]
	}
	var background sync.WaitGroup
	prevBackground := stopInBackground
	stopInBackground = background.Go
	t.Cleanup(func() {
		background.Wait()
		stopInBackground = prevBackground
		pass := &lockOf(p.project.ID).pass
		pass.Lock() // a stop still going reads the seam
		defer pass.Unlock()
		haltPaused, lostPanes, endLostPane = prev, prevLost, prevEnd
	})
	return p
}

// has records a running session.
func (p *pauseProbe) has(m session.Meta) {
	if m.Kind == "" {
		m.Kind = session.KindClaude
	}
	if m.Dir == "" {
		m.Dir = p.repo
	}
	p.meta(m)
	p.set(m.Name, true)
}

func (p *pauseProbe) set(name string, alive bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.alive[name] = alive
}

func (p *pauseProbe) stopped() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := slices.Clone(p.halted)
	slices.Sort(out)
	return out
}

func (p *pauseProbe) ask(h http.HandlerFunc) map[string]any {
	p.t.Helper()
	status, out := p.signed(h, map[string]any{"id": p.project.ID})
	if status != http.StatusOK || out["id"] != p.project.ID {
		p.t.Fatalf("answered %d %v", status, out)
	}
	return out["pause"].(map[string]any)
}

func (p *pauseProbe) stored() *projectx.Pause {
	p.t.Helper()
	got, err := projectx.PauseOf(p.project.ID)
	if err != nil {
		p.t.Fatal(err)
	}
	return got
}

func (p *pauseProbe) wantHalted(names ...string) {
	p.t.Helper()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if got := p.stopped(); slices.Equal(got, names) {
			return
		} else if time.Now().After(end) {
			p.t.Fatalf("stopped %v, want %v", got, names)
		}
	}
}

func TestPauseStopsEverySessionAndChild(t *testing.T) {
	p := newPauseProbe(t)
	id := p.project.ID
	p.has(session.Meta{Name: "own", ProjectID: id, Origin: session.OriginUser})
	p.has(session.Meta{Name: "child", Origin: session.OriginSession, OriginSession: "own"}) // in no project itself
	p.has(session.Meta{Name: "copy", Origin: session.OriginHandoff, OriginSession: "child"})
	p.has(session.Meta{Name: "proposed", Origin: session.OriginUser, OriginSession: "own"}) // the member started it
	p.has(session.Meta{Name: "other", Origin: session.OriginUser})
	p.has(session.Meta{Name: "idle", ProjectID: id})
	p.set("idle", false)
	out := p.ask(HandleProjectPause)
	p.wantHalted("child", "copy", "own")
	if out["stopping"] != false || out["lifted"] != "" || len(out["stopped"].([]any)) != 3 {
		t.Errorf("answered %v", out)
	}
	if got, _ := projectx.Get(id); got.Revision != p.project.Revision {
		t.Errorf("a pause changed the revision to %d", got.Revision)
	}
	// Pressed again, or sent twice: what the member has resumed goes on.
	if err := projectx.NoteResumed(context.Background(), id, "own"); err != nil {
		t.Fatal(err)
	}
	p.set("own", true)
	p.ask(HandleProjectPause)
	SweepProjectPauses()
	p.wantHalted("child", "copy", "own")
	if out := p.ask(HandleProjectLift); out["lifted"] == "" || len(out["stopped"].([]any)) != 3 {
		t.Errorf("lifted: %v", out)
	}
	p.set("child", true)
	SweepProjectPauses()
	p.wantHalted("child", "copy", "own")
}

func TestPauseGoesOnUntilAllAreStopped(t *testing.T) {
	p := newPauseProbe(t)
	p.has(session.Meta{Name: "own", ProjectID: p.project.ID})
	p.stuck["own"] = true
	if out := p.ask(HandleProjectPause); out["stopping"] != true {
		t.Errorf("answered %v", out)
	}
	p.mu.Lock()
	p.stuck["own"] = false
	p.mu.Unlock()
	SweepProjectPauses()
	p.wantHalted("own")
	if got := p.stored(); got.Stopping || !slices.Equal(got.Stopped, []string{"own"}) {
		t.Errorf("stored %+v", got)
	}
}

func TestPausedProjectRefusesStarts(t *testing.T) {
	p := newPauseProbe(t)
	own := p.launch(map[string]any{"kind": "codex", "driver": "managed"})
	status, out := p.signed(HandleProjectLaunch, map[string]any{"kind": "claude", "project_id": p.project.ID, "project_repo": "app",
		"initial_prompt": "Look.", "project_files": true})
	if status/100 != 2 {
		t.Fatalf("a launch with files: %d %v", status, out)
	}
	files := out["name"].(string)
	p.ask(HandleProjectPause)
	before := p.sideEffects()
	refused := func(what string, status int, out map[string]any) {
		t.Helper()
		if status != http.StatusConflict || errCode(out) != errCodeProjectPaused {
			t.Errorf("%s: %d %v", what, status, out)
		}
	}
	status, out = p.signed(HandleProjectLaunch, map[string]any{"kind": "claude", "project_id": p.project.ID, "project_repo": "app"})
	refused("a launch", status, out)
	status, out = p.spawn(own.Name, nil)
	refused("a child", status, out)
	if d := before.diff(p.sideEffects()); d != "" {
		t.Errorf("a refused start left: %s", d)
	}
	q, _ := projectPrompts.Read(files)
	status, out = p.signed(HandleProjectDeliver, map[string]any{"session": files, "prompt": q.ID})
	refused("a first prompt", status, out)

	start := func(name string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/sessions/"+name+"/start", nil)
		r.SetPathValue("name", name)
		rec := httptest.NewRecorder()
		HandleStartSession(rec, r)
		return rec
	}
	if rec := start(own.Name); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errCodeProjectPaused) {
		t.Errorf("a start: %d %s", rec.Code, rec.Body)
	}
	if status, out = p.signed(HandleProjectResume, map[string]any{"session": own.Name}); status != http.StatusOK {
		t.Fatalf("the member's resume: %d %v", status, out)
	}
	if out["session"] != own.Name {
		t.Errorf("the resume answered %v", out)
	}
	// That was leave for one start, not for the next one by anybody.
	if rec := start(own.Name); rec.Code != http.StatusConflict {
		t.Errorf("another start: %d %s", rec.Code, rec.Body)
	}
	if release, ref := reserveInput(own); ref != nil {
		t.Errorf("input to the resumed session: %+v", ref)
	} else {
		release()
	}
	if got := p.stored(); !slices.Equal(got.Resumed, []string{own.Name}) {
		t.Errorf("resumed: %v", got.Resumed)
	}
	// Resumed by hand, it still starts nothing itself.
	status, out = p.spawn(own.Name, nil)
	refused("a child of a resumed session", status, out)
	p.ask(HandleProjectLift)
	p.launch(nil)
}

// A start that has passed its check when the project is paused is stopped as it comes up.
func TestPauseCrossingAStart(t *testing.T) {
	p := newPauseProbe(t)
	pause := func() {
		if _, err := projectx.SetPaused(context.Background(), p.project.ID); err != nil {
			t.Error(err)
		}
		stopPaused(p.project.ID) // finds nothing yet
	}
	var up string
	launchTmuxFn = func(m session.Meta, _ bool) error {
		up = m.Name
		pause()
		return nil
	}
	status, out := p.signed(HandleProjectLaunch, map[string]any{"kind": "claude", "project_id": p.project.ID, "project_repo": "app"})
	if status != http.StatusConflict || errCode(out) != errCodeProjectPaused {
		t.Errorf("a launch: %d %v", status, out)
	}
	if _, ok := session.ReadMeta(up); up == "" || ok {
		t.Errorf("session %q was kept", up)
	}
	p.ask(HandleProjectLift)

	m := session.Meta{Name: "late", ProjectID: p.project.ID, Kind: session.KindClaude, Dir: p.repo, CreatedAt: "2026-12-31T00:00:00Z"}
	if err := persistLaunchedMeta(m, func(m session.Meta) error {
		pause()
		p.set(m.Name, true)
		return session.WriteMetaChecked(m)
	}); err != nil {
		t.Fatal(err)
	}
	p.wantHalted("late")
	p.ask(HandleProjectLift)

	pause()
	p.set("late", true)
	recordProcessStarted(m)
	p.wantHalted("late", "late")
}

// What cannot be read is not taken for a project that is not paused.
func TestUnreadablePauseRefuses(t *testing.T) {
	p := newPauseProbe(t)
	if err := os.WriteFile(filepath.Join(paths.AgentConfigDir(), "projects.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ref := pauseRefusal(session.Meta{Name: "own", ProjectID: p.project.ID}); ref == nil || ref.Code != "projects_unavailable" {
		t.Errorf("a session of the project: %+v", ref)
	}
	if ref := pauseRefusal(session.Meta{Name: "other"}); ref != nil {
		t.Errorf("a session of no project: %+v", ref)
	}
}

// A member's resume that starts nothing leaves nothing behind.
func TestAFailedResumeIsNoExemption(t *testing.T) {
	p := newPauseProbe(t)
	own := p.launch(map[string]any{"kind": "codex", "driver": "managed"})
	p.ask(HandleProjectPause)
	prev := KindStartRefusal
	KindStartRefusal = func(string) *SpawnRefusal {
		return &SpawnRefusal{Status: http.StatusConflict, Code: "probe", Message: "not installed"}
	}
	status, _ := p.signed(HandleProjectResume, map[string]any{"session": own.Name})
	KindStartRefusal = prev
	if got := p.stored(); status/100 == 2 || len(got.Resumed) != 0 {
		t.Errorf("%d, and the record is %+v", status, got)
	}
}

// The first prompt and the record of a pause never cross: a pause waits for the prompt to be on its
// way, and stops the session after that.
func TestPauseWaitsForAFirstPrompt(t *testing.T) {
	p := newPauseProbe(t)
	recorded := make(chan error, 1)
	early := false
	managedDrivers["codex"] = promptProbeDriver{h: promptProbeHandle{sent: &p.sent}}
	persistedFirst = func(m session.Meta) {
		go func() {
			_, err := changePause(context.Background(), p.project.ID, projectx.SetPaused)
			recorded <- err
		}()
		select {
		case <-recorded:
			early = true
		case <-time.After(200 * time.Millisecond):
		}
		if len(p.sent) != 0 {
			t.Error("the prompt was sent before the seam")
		}
	}
	t.Cleanup(func() { persistedFirst = nil })
	p.launch(map[string]any{"kind": "codex", "driver": "managed", "initial_prompt": "Go."})
	if early {
		t.Fatal("the pause was recorded between the session and its first prompt")
	}
	if err := <-recorded; err != nil || len(p.sent) != 1 {
		t.Errorf("pause %v, %d prompts", err, len(p.sent))
	}
}

func TestPauseIsNotDoneWhileAStartIsUnderWay(t *testing.T) {
	p := newPauseProbe(t)
	m := session.Meta{Name: "slow", ProjectID: p.project.ID, Kind: session.KindClaude, Dir: p.repo}
	p.meta(m)
	release, ref := reserveLaunch(m, &m)
	if ref != nil {
		t.Fatal(ref)
	}
	if out := p.ask(HandleProjectPause); out["stopping"] != true {
		t.Errorf("answered %v", out)
	}
	p.set("slow", true)
	release()
	SweepProjectPauses()
	p.wantHalted("slow")
	if got := p.stored(); got.Stopping || !slices.Equal(got.Stopped, []string{"slow"}) {
		t.Errorf("stored %+v", got)
	}
}

// A pane that came up just before its Agent ended has no session to be found by.
func TestPauseStopsAnUnrecordedPane(t *testing.T) {
	p := newPauseProbe(t)
	lost := map[string][]string{"ghost": {p.project.ID}, "alien": {"prj_other"}}
	var ended []string
	fail := true
	lostPanes = func() (map[string][]string, error) { return lost, nil }
	endLostPane = func(name string) error {
		if fail {
			return errors.New("probe: it does not stop")
		}
		ended = append(ended, name)
		delete(lost, name)
		return nil
	}
	if out := p.ask(HandleProjectPause); out["stopping"] != true {
		t.Errorf("answered %v", out)
	}
	fail = false
	SweepProjectPauses()
	if !slices.Equal(ended, []string{"ghost"}) || p.stored().Stopping {
		t.Errorf("ended %v, stored %+v", ended, p.stored())
	}
}

// What a session is paused with stays with it when its parent is deleted, and goes along with a
// fork and a move.
func TestPauseReachesPastTheParent(t *testing.T) {
	p := newPauseProbe(t)
	id := p.project.ID
	p.has(session.Meta{Name: "own", ProjectID: id, Origin: session.OriginUser})
	kid := p.child("own", nil)
	if kid.ProjectID != "" || !slices.Equal(kid.UnderProjects, []string{id}) {
		t.Fatalf("the child is under %v, in %q", kid.UnderProjects, kid.ProjectID)
	}
	if err := os.Remove(session.MetaPath("own")); err != nil {
		t.Fatal(err)
	}
	if got := projectsOver(forkMeta(kid, "copy", "", "", "")); !slices.Equal(got, []string{id}) {
		t.Errorf("a fork is under %v", got)
	}
	req := moveCreateReq(kid, moveRecord{Target: "moved", Kind: session.KindClaude})
	if !slices.Equal(req.underProjects, []string{id}) {
		t.Errorf("a move's target is under %v", req.underProjects)
	}
	p.set(kid.Name, true)
	p.ask(HandleProjectPause)
	p.wantHalted(kid.Name)
	var refused *moveError
	if err := checkMoveRequest(context.Background(), kid, moveRequest{Kind: "codex"}); !errors.As(err, &refused) || refused.Code != errCodeProjectPaused {
		t.Errorf("a move: %v", err)
	}
	run := &createRun{req: &req, w: httptest.NewRecorder()}
	if run.refuseStart() {
		t.Error("a move's target was let through")
	}
}

// resumeDriver is a Managed driver whose Resume does something first.
type resumeDriver struct {
	promptProbeDriver
	onResume func()
}

func (d resumeDriver) Resume(m session.Meta) (agents.ThreadHandle, error) {
	d.onResume()
	return d.promptProbeDriver.Resume(m)
}

// While the member's resume boots, nobody else's start rides on it.
func TestAResumeIsLeaveForItsOwnStartOnly(t *testing.T) {
	p := newPauseProbe(t)
	own := p.launch(map[string]any{"kind": "codex", "driver": "managed"})
	p.ask(HandleProjectPause)
	booted := false
	managedDrivers["codex"] = resumeDriver{promptProbeDriver{h: promptProbeHandle{sent: &p.sent}}, func() {
		booted = true
		if release, ref := reserveLaunch(own, &own); ref == nil {
			release()
			t.Error("another start was let through")
		}
	}}
	if status, out := p.signed(HandleProjectResume, map[string]any{"session": own.Name}); status != http.StatusOK || !booted {
		t.Fatalf("the resume: %d %v", status, out)
	}
}

// A resumed session whose runtime stops under an input is not started again by it.
func TestInputDoesNotReopenAPausedRuntime(t *testing.T) {
	p := newPauseProbe(t)
	own := p.launch(map[string]any{"kind": "codex", "driver": "managed"})
	p.ask(HandleProjectPause)
	if _, err := noteResumed(context.Background(), own); err != nil {
		t.Fatal(err)
	}
	prev := managedAlive
	managedAlive = func(session.Meta) bool { return true } // what was read before it stopped
	t.Cleanup(func() { managedAlive = prev })
	d := resumeDriver{promptProbeDriver{h: promptProbeHandle{sent: &p.sent}}, func() { t.Error("the runtime was opened again") }}
	var refused *StartRefusalError
	if _, err := resumeManagedAs(d, own, true, true); !errors.As(err, &refused) || refused.Ref.Code != errCodeProjectPaused {
		t.Errorf("answered %v", err)
	}
}

// A Terminal delivery waits for the CLI long after its request. It looks at the pause before the
// text goes in, before each Enter, and before it types a second time.
func TestPauseStopsADetachedDelivery(t *testing.T) {
	for _, c := range []struct {
		at             string
		typings, enter int
	}{{"before the text", 0, 0}, {"before the Enter", 1, 0}, {"before the second Enter", 1, 1}, {"before the retype", 1, 2}} {
		t.Run(c.at, func(t *testing.T) {
			m, _, keys, _ := rejectedPlanReply(t, false)
			enterBlocker = storedDialog
			ctx := context.Background()
			project, err := projectx.Create(ctx, projectx.Draft{Name: "Checkout"})
			if err != nil {
				t.Fatal(err)
			}
			UpdateSessionMeta(m.Name, func(cur *session.Meta) bool { cur.ProjectID = project.ID; return true })
			reach := func(at string) {
				if at != c.at {
					return
				}
				if _, err := changePause(ctx, project.ID, projectx.SetPaused); err != nil {
					t.Error(err)
				}
			}
			typings := 0
			prevPause, prevNudge, prevConfirm, prevRetry := submitPause, initialNudgePause, deliveryConfirmWindow, deliveryRetryWindow
			t.Cleanup(func() {
				submitPause, initialNudgePause, deliveryConfirmWindow, deliveryRetryWindow = prevPause, prevNudge, prevConfirm, prevRetry
			})
			deliveryConfirmWindow, deliveryRetryWindow = 300*time.Millisecond, 150*time.Millisecond
			submitPause = func(time.Duration) { typings++; reach("before the Enter") }
			initialNudgePause = func() {
				reach("before the second Enter")
				if c.at == "before the retype" {
					go func() {
						for enterCount(keys()) < 2 {
							time.Sleep(5 * time.Millisecond)
						}
						reach(c.at)
					}()
				}
			}
			reach("before the text")
			got := typeInitialPrompt(m.Name, "use tabs instead")
			if n := enterCount(keys()); got == session.InitialPromptDelivered || typings != c.typings || n != c.enter {
				t.Errorf("%s after %d typings and %d Enters, want %d and %d; keys %q", got, typings, n, c.typings, c.enter, keys())
			}
		})
	}
}

// A record that cannot be read says nothing about a pause, so no prompt goes in on it.
func TestPauseIsNotGuessedFromAnUnreadableSession(t *testing.T) {
	p := newPauseProbe(t)
	p.has(session.Meta{Name: "own", ProjectID: p.project.ID})
	if err := os.WriteFile(session.MetaPath("own"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	pressed := false
	if err := pressUnlessPaused("own", func() error { pressed = true; return nil }); err == nil || pressed {
		t.Errorf("answered %v, pressed %v", err, pressed)
	}
	if err := pressUnlessPaused("gone", func() error { pressed = true; return nil }); err != nil || !pressed {
		t.Errorf("a session without a record: %v, pressed %v", err, pressed)
	}
}

// A stop that takes long keeps no change of the pause waiting, and a start waits for it.
func TestPauseChangesDuringASlowStop(t *testing.T) {
	p := newPauseProbe(t)
	own := p.launch(map[string]any{"kind": "codex", "driver": "managed"})
	p.set(own.Name, true)
	began, finish := make(chan bool), make(chan bool)
	halt := haltPaused
	haltPaused = func(m session.Meta) (session.Meta, error) {
		began <- true
		<-finish
		return halt(m)
	}
	if _, err := changePause(context.Background(), p.project.ID, projectx.SetPaused); err != nil {
		t.Fatal(err)
	}
	go stopPaused(p.project.ID)
	<-began
	at := time.Now()
	p.ask(HandleProjectLift)
	if took := time.Since(at); took > 2*time.Second {
		t.Errorf("the lift took %s", took)
	}
	if _, ref := reserveLaunch(own, &own); ref == nil || ref.Code != "projects_busy" {
		t.Errorf("a start beside the stop: %+v", ref)
	}
	started := make(chan int, 1)
	go func() {
		status, _ := p.signed(HandleProjectResume, map[string]any{"session": own.Name})
		started <- status
	}()
	select {
	case <-started:
		t.Error("the start did not wait for the stop")
	case <-time.After(100 * time.Millisecond):
	}
	close(finish)
	if status := <-started; status != http.StatusOK {
		t.Errorf("the start after the stop: %d", status)
	}
}

// A resume that fails takes back its own note only: not that of another request for the same
// session, nor one on a later pause.
func TestAFailedResumeLeavesOthersAlone(t *testing.T) {
	p := newPauseProbe(t)
	own := p.launch(map[string]any{"kind": "codex", "driver": "managed"})
	p.ask(HandleProjectPause)
	ctx := context.Background()
	old, err := noteResumed(ctx, own)
	if err != nil || len(old) != 1 {
		t.Fatalf("%v %v", old, err)
	}
	p.ask(HandleProjectLift)
	p.ask(HandleProjectPause)
	if _, err := noteResumed(ctx, own); err != nil {
		t.Fatal(err)
	}
	noteNotResumed(own, old)
	if got := p.stored(); !slices.Equal(got.Resumed, []string{own.Name}) {
		t.Errorf("resumed: %v", got.Resumed)
	}
	second, err := noteResumed(ctx, own)
	if err != nil || len(second) != 0 {
		t.Errorf("a second request noted %v %v", second, err)
	}

	// Two at once: the second waits until the first is settled.
	p.ask(HandleProjectLift)
	p.ask(HandleProjectPause)
	entered, answer := make(chan bool, 2), make(chan bool)
	first := true
	managedDrivers["codex"] = resumeDriver{promptProbeDriver{h: promptProbeHandle{sent: &p.sent}}, func() {
		if first {
			first = false
			entered <- true
			<-answer
		}
	}}
	results := make(chan int, 2)
	resume := func() {
		status, _ := p.signed(HandleProjectResume, map[string]any{"session": own.Name})
		results <- status
	}
	go resume()
	<-entered
	go resume()
	select {
	case status := <-results:
		t.Errorf("the second resume did not wait: %d", status)
	case <-time.After(100 * time.Millisecond):
	}
	close(answer)
	if a, b := <-results, <-results; a != http.StatusOK || b != http.StatusOK {
		t.Errorf("answered %d and %d", a, b)
	}
}

// A pane whose start is under way is its owner's: a lift can let that start finish.
func TestPauseLeavesAPaneThatIsStarting(t *testing.T) {
	p := newPauseProbe(t)
	m := session.Meta{Name: "new", ProjectID: p.project.ID, Kind: session.KindClaude, Dir: p.repo}
	release, ref := reserveLaunch(m, nil)
	if ref != nil {
		t.Fatal(ref)
	}
	lostPanes = func() (map[string][]string, error) { return map[string][]string{"new": {p.project.ID}}, nil }
	ended := 0
	endLostPane = func(string) error { ended++; return nil }
	if out := p.ask(HandleProjectPause); ended != 0 || out["stopping"] != true {
		t.Errorf("stopped %d, answered %v", ended, out)
	}
	pause := p.stored().ID
	p.ask(HandleProjectLift)
	release()
	if stopLostPanes(p.project.ID, pause); ended != 0 {
		t.Error("a pane was stopped for a pause that is over")
	}
	p.ask(HandleProjectPause)
	if ended != 1 {
		t.Errorf("stopped %d, want 1", ended)
	}
}

// Work outside the project does not wait for it, and inside it a waiting change keeps nobody out.
func TestPauseLocksStayWithTheirProject(t *testing.T) {
	p := newPauseProbe(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	stopping, err := holdPauses(ctx, []string{p.project.ID}, false)
	if err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() {
		_, err := holdPauses(ctx, []string{p.project.ID}, true)
		waited <- err
	}()
	time.Sleep(20 * time.Millisecond)
	if release, err := holdPauses(ctx, []string{p.project.ID}, false); err != nil {
		t.Errorf("a reader behind a waiting change: %v", err)
	} else {
		release()
	}
	if err := <-waited; !errors.Is(err, projectx.ErrBusy) {
		t.Errorf("the change ended with %v", err)
	}
	stopping()
	changing, err := holdPauses(context.Background(), []string{p.project.ID}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer changing()
	at := time.Now()
	if rec := p.post(map[string]any{"kind": "claude", "dir": p.repo}, ""); rec.Code/100 != 2 || time.Since(at) > pauseWrite/2 {
		t.Errorf("a create outside: %d after %s", rec.Code, time.Since(at))
	}
}

// A stop ends whatever runs under the session's name, so it leaves a start alone, also when a lift
// comes in between, and comes back once the start is over.
func TestPauseStopsNothingBesideAStart(t *testing.T) {
	for _, c := range []struct {
		name    string
		reserve func(m session.Meta) (func(), *SpawnRefusal)
	}{
		{"relaunch", func(m session.Meta) (func(), *SpawnRefusal) { return reserveLaunch(m, &m) }},
		{"recreate", func(m session.Meta) (func(), *SpawnRefusal) {
			next := m
			next.Name = ""
			return reserveLaunch(next, &m)
		}},
		{"reopen", func(m session.Meta) (func(), *SpawnRefusal) { return reserveFolder(m, &m, nil, toReopen) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newPauseProbe(t)
			own := session.Meta{Name: "own", ProjectID: p.project.ID, Kind: session.KindClaude, Dir: p.repo}
			p.has(own)
			release, ref := c.reserve(own)
			if ref != nil {
				t.Fatal(ref)
			}
			if out := p.ask(HandleProjectPause); out["stopping"] != true {
				t.Errorf("answered %v", out)
			}
			p.ask(HandleProjectLift)
			release()
			p.wantHalted()
			if release, ref = c.reserve(own); ref != nil {
				t.Fatal(ref)
			}
			p.ask(HandleProjectPause)
			p.wantHalted()
			release()
			p.wantHalted("own")
		})
	}
}

// The runtime a message goes to can end just before, and its driver then opens it again.
func TestPauseStopsNothingBesideAReopenedRuntime(t *testing.T) {
	p := newPauseProbe(t)
	own := p.launch(map[string]any{"kind": "codex", "driver": "managed"})
	p.set(own.Name, true)
	prev := managedAlive
	managedAlive = func(session.Meta) bool { return true }
	t.Cleanup(func() { managedAlive = prev })
	d := resumeDriver{promptProbeDriver{h: promptProbeHandle{sent: &p.sent}}, func() {
		p.ask(HandleProjectPause)
		p.wantHalted()
	}}
	if _, err := resumeManagedAs(d, own, true, true); err != nil {
		t.Fatal(err)
	}
	p.wantHalted(own.Name)
}

// A tmux that does not answer keeps no pause from being recorded.
func TestPauseIsRecordedBesideAStalledEnter(t *testing.T) {
	p := newPauseProbe(t)
	p.has(session.Meta{Name: "own", ProjectID: p.project.ID})
	dir := t.TempDir()
	begun := filepath.Join(dir, "begun")
	script := "#!/bin/sh\n: > " + begun + "\nexec /bin/sleep 60\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	prev := enterTimeout
	enterTimeout = 2 * time.Second
	t.Cleanup(func() { enterTimeout = prev })
	pressed := make(chan error, 1)
	go func() { pressed <- pressUnlessPaused("own", func() error { return pressEnter("%3") }) }()
	for _, err := os.Stat(begun); err != nil; _, err = os.Stat(begun) {
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := changePause(context.Background(), p.project.ID, projectx.SetPaused); err != nil {
		t.Errorf("the pause: %v", err)
	}
	if err := <-pressed; err == nil {
		t.Error("a key that never arrived is reported as pressed")
	}
}

// What a pause left in the input box is told, and never typed a second time behind itself.
func TestPauseLeavesNoSecondCopy(t *testing.T) {
	const prompt = "use tabs instead"
	m, _, keys, show := rejectedPlanReply(t, false)
	enterBlocker = storedDialog
	ctx := context.Background()
	project, err := projectx.Create(ctx, projectx.Draft{Name: "Checkout"})
	if err != nil {
		t.Fatal(err)
	}
	var raised initialRaise
	send := func() (string, string) {
		UpdateSessionMeta(m.Name, func(cur *session.Meta) bool {
			cur.ProjectID, cur.InitialPromptState, cur.InitialPromptReason = project.ID, session.InitialPromptPending, ""
			return true
		})
		got := typeInitialPromptInPlace(m.Name, prompt, raised)
		cur, _ := session.ReadMeta(m.Name)
		return got, cur.InitialPromptReason
	}
	sessionLockMu.Lock()
	raised = 1
	initialRaises[m.Name] = raised
	sessionLockMu.Unlock()
	t.Cleanup(func() { sessionLockMu.Lock(); delete(initialRaises, m.Name); sessionLockMu.Unlock() })
	prevPause, prevNudge, prevConfirm, prevRetry := submitPause, initialNudgePause, deliveryConfirmWindow, deliveryRetryWindow
	t.Cleanup(func() {
		submitPause, initialNudgePause, deliveryConfirmWindow, deliveryRetryWindow = prevPause, prevNudge, prevConfirm, prevRetry
	})
	deliveryConfirmWindow, deliveryRetryWindow = 50*time.Millisecond, 50*time.Millisecond
	initialNudgePause = func() {}
	typings := 0
	submitPause = func(time.Duration) {
		typings++
		show(strings.Replace(composerFrame, "❯", "❯ "+prompt, 1))
		if _, err := changePause(ctx, project.ID, projectx.SetPaused); err != nil {
			t.Error(err)
		}
	}
	want := func(when string, n int) {
		t.Helper()
		if got, reason := send(); got != session.InitialPromptFailed || reason != errSubmitLeft.code || typings != n || enterCount(keys()) != 0 {
			t.Errorf("%s: %s %q after %d typings, want %d; keys %q", when, got, reason, typings, n, keys())
		}
	}
	want("paused before the Enter", 1)
	if _, err := changePause(ctx, project.ID, projectx.LiftPause); err != nil {
		t.Fatal(err)
	}
	want("sent again after the lift", 1)
	show(strings.Replace(composerFrame, "❯", "❯ something the member made of it", 1))
	want("sent again over an edited draft", 1)
	show(composerFrame)
	want("sent again after the member cleared it, and paused again", 2)

	// tmux takes no option: a text could not be marked, so none goes in.
	if _, err := changePause(ctx, project.ID, projectx.LiftPause); err != nil {
		t.Fatal(err)
	}
	bin, _, _ := strings.Cut(os.Getenv("PATH"), ":")
	if err := os.Remove(filepath.Join(bin, "left")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "left.broken"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	show(composerFrame)
	if got, _ := send(); got != session.InitialPromptFailed || typings != 2 {
		t.Errorf("without a mark: %s after %d typings", got, typings)
	}
}

// The watch presses Enter again while the CLI starts up. A pause met there takes the text out again,
// or says that it is still in the box.
func TestPauseMeetsTheWatch(t *testing.T) {
	for _, c := range []struct {
		prompt, code string
		screen       func(string) string
	}{
		{heldPrompt, errCodeProjectPaused, heldUntil(t, 0)},
		{linesPrompt, errSubmitLeft.code, linesHeldUntil(t, 100, nil)},
	} {
		var project atomic.Value // set once the pane is up
		var once sync.Once
		p := newHeldPane(t, "held-paused", func(keys string) string {
			frame := c.screen(keys)
			if id, _ := project.Load().(string); id != "" && strings.HasSuffix(keys, keyEnter) && frame != c.screen("") {
				once.Do(func() {
					if _, err := changePause(context.Background(), id, projectx.SetPaused); err != nil {
						t.Error(err)
					}
				})
			}
			return frame
		})
		endWatchOnAFurtherEnter()
		made, err := projectx.Create(context.Background(), projectx.Draft{Name: "Checkout"})
		if err != nil {
			t.Fatal(err)
		}
		UpdateSessionMeta(p.name, func(cur *session.Meta) bool { cur.ProjectID = made.ID; return true })
		project.Store(made.ID)
		send := func() error {
			return typeLineAndSubmitGuarded(&promptMarks{name: p.name, prompt: c.prompt, unattended: true}, p.pane, nil, nil)
		}
		err = send()
		var refused *sendRefused
		if !errors.As(err, &refused) || refused.code != c.code {
			t.Errorf("%q: %v; want %s", c.prompt, err, c.code)
		}
		erased := !errors.Is(err, errSubmitLeft)
		if marked := isMarked(t, p.pane); marked == erased {
			t.Errorf("%q: marked %v after %v", c.prompt, marked, err)
		}
		if !erased {
			if err := send(); !errors.Is(err, errPromptNotTyped) {
				t.Errorf("sent again: %v", err)
			}
		}
		if got := p.keys(); strings.Count(got, linesTail) > 1 || strings.Contains(got, keyErase) != erased {
			t.Errorf("%q: keys %q", c.prompt, got)
		}
	}
}

// A recreate ends the old process itself, so it waits for a stop of it.
func TestARecreateWaitsForThePausesStop(t *testing.T) {
	p := newPauseProbe(t)
	own := session.Meta{Name: "own", ProjectID: p.project.ID, Kind: session.KindClaude, Dir: p.repo}
	p.has(own)
	if _, err := changePause(context.Background(), p.project.ID, projectx.SetPaused); err != nil {
		t.Fatal(err)
	}
	_, done := admitStop(p.project.ID, p.stored().ID, own.Name)
	p.ask(HandleProjectLift)
	next := own
	next.Name = ""
	if _, ref := reserveLaunch(next, &own); ref == nil || ref.Code != "projects_busy" {
		t.Errorf("answered %+v", ref)
	}
	done()
	release, ref := reserveLaunch(next, &own)
	if ref != nil {
		t.Fatal(ref)
	}
	release()
}

// A resume that failed gives no leave to a process from before the pause that will not stop.
func TestAFailedResumeLeavesNoLeaveToALiveProcess(t *testing.T) {
	p := newPauseProbe(t)
	own := p.launch(map[string]any{"kind": "codex", "driver": "managed"})
	p.set(own.Name, true)
	p.stuck[own.Name] = true
	p.ask(HandleProjectPause)
	noted, err := noteResumed(context.Background(), own)
	if err != nil || len(noted) != 1 {
		t.Fatalf("%v %v", noted, err)
	}
	p.mu.Lock()
	p.stuck[own.Name] = false
	p.mu.Unlock()
	noteNotResumed(own, noted)
	if got := p.stored(); len(got.Resumed) != 0 {
		t.Errorf("resumed: %v", got.Resumed)
	}
	p.wantHalted(own.Name)
}

// The watch presses for the sender it watches for: nobody attends to a first prompt.
func TestTheWatchKeepsItsSender(t *testing.T) {
	for _, unattended := range []bool{false, true} {
		p := newHeldPane(t, "held-sender", heldUntil(t, 0))
		gate, _ := submitGate(session.KindCopilot)
		if err := os.WriteFile(session.MetaPath(p.name), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := tmuxx.Run("send-keys", "-t", p.pane, "-l", heldPrompt); err != nil {
			t.Fatal(err)
		}
		pressed := 0
		prev := pressKeys
		pressKeys = func(string, time.Duration, ...string) error { pressed++; return nil }
		held := startupFrame(t, "held")
		captureBootPane = func(context.Context, string) (string, error) { return held, nil }
		draft, _ := gate.ComposerDraft(held)
		watchSubmitFrom(gate, p.name, p.pane, heldPrompt, submitLook{emptyBox: true, unattended: unattended}, stopMark(p.name), draft)
		pressKeys = prev
		if (pressed == 0) != unattended {
			t.Errorf("unattended %v: %d further Enters", unattended, pressed)
		}
	}
}

func isMarked(t *testing.T, pane string) bool {
	t.Helper()
	out, err := tmuxx.Output("show-options", "-pqv", "-t", pane, promptLeftOption)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out)) != ""
}

// A pause met by the launch nudge, which has just seen the prompt in the box, is told as well.
func TestPauseMeetsTheNudge(t *testing.T) {
	draft := strings.Replace(startupFrame(t, "held"), "! Managed account policy is still loading.", "● Ready.", 1)
	p := newHeldPane(t, "nudge-paused", func(string) string { return draft })
	roomForASlowHost()
	ctx := context.Background()
	project, err := projectx.Create(ctx, projectx.Draft{Name: "Checkout"})
	if err != nil {
		t.Fatal(err)
	}
	UpdateSessionMeta(p.name, func(cur *session.Meta) bool { cur.ProjectID = project.ID; return true })
	if _, err := changePause(ctx, project.ID, projectx.SetPaused); err != nil {
		t.Fatal(err)
	}
	launch, _, ok := paneLaunch(ctx, session.TmuxName(p.name))
	if !ok {
		t.Fatal("no launch")
	}
	gate, _ := submitGate(session.KindCopilot)
	err = nudgeDraft(gate, p.name, p.pane, heldPrompt, launch, stopMark(p.name), nil)
	var refused *sendRefused
	if !errors.As(err, &refused) || refused.code != errSubmitLeft.code {
		t.Errorf("%v; want %s", err, errSubmitLeft.code)
	}
	if keys := p.keys(); strings.Contains(keys, keyEnter) {
		t.Errorf("keys %q", keys)
	}
}

// The stop ends Remote Control by typing a command, which must not submit a prompt in the box or on
// its way there.
func TestAStopTypesNothingBehindAPrompt(t *testing.T) {
	m, _, keys, show := rejectedPlanReply(t, false)
	pane := "%3"
	stop := func() int {
		before := len(keys())
		typeRemoteControl(m.Name, pane)
		return len(keys()) - before
	}
	show(strings.Replace(composerFrame, "❯", "❯ use tabs instead", 1))
	if n := stop(); n != 0 {
		t.Errorf("%d keys behind a draft", n)
	}
	show(composerFrame)
	box := newBoxMark(m.Name, pane)
	if err := box.set(true); err != nil {
		t.Fatal(err)
	}
	if n := stop(); n != 0 {
		t.Errorf("%d keys beside a prompt on its way", n)
	}
	box.remove()
	if n := stop(); n == 0 {
		t.Error("an empty box got no command")
	}
}

// The other way round: a send waits until the stop's command is through, however the box looks.
func TestASendWaitsForTheStopsCommand(t *testing.T) {
	m, _, keys, show := rejectedPlanReply(t, false)
	show(composerFrame)
	const pane = "%3"
	prev := submitPause
	t.Cleanup(func() { submitPause = prev })
	sent := make(chan error, 1)
	var once sync.Once
	var during []string
	submitPause = func(time.Duration) {
		once.Do(func() { // the command is typed, its Enter is not
			go func() { sent <- typeLineAndSubmit(m.Name, pane, "use tabs instead") }()
			time.Sleep(100 * time.Millisecond)
			during = keys()
		})
	}
	typeRemoteControl(m.Name, pane)
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(during, "\n"), "use tabs instead") {
		t.Errorf("typed behind the command: %q", during)
	}
	if !strings.Contains(strings.Join(keys(), "\n"), "use tabs instead") {
		t.Errorf("never typed: %q", keys())
	}
}

// A launch that has no word of its turn leaves the mark while the box does not read empty: its CLI may
// have swallowed each Enter, or refuse it only now.
func TestALaunchKeepsTheMarkWithItsPrompt(t *testing.T) {
	quiet := strings.Replace(startupFrame(t, "held"), "! Managed account policy is still loading.", "● Ready.", 1)
	for name, c := range map[string]struct {
		later  string // the screen from the nudge on
		fail   bool   // tmux sends no further Enter
		marked bool
	}{
		"refused late":    {startupFrame(t, "held"), false, true},
		"no second Enter": {quiet, true, true},
		"taken":           {startupFrame(t, "erased-after-refusal"), false, false},
	} {
		t.Run(name, func(t *testing.T) {
			var nudged atomic.Bool
			empty := startupFrame(t, "erased-after-refusal")
			p := newHeldPane(t, "launch-marks", func(keys string) string {
				switch {
				case nudged.Load():
					return c.later
				case strings.Contains(keys, keyEnter):
					return quiet
				}
				return empty
			})
			prevNudge, prevPress := initialNudgePause, pressKeys
			t.Cleanup(func() { initialNudgePause, pressKeys = prevNudge, prevPress })
			initialNudgePause = func() {
				nudged.Store(true)
				if c.fail {
					pressKeys = func(string, time.Duration, ...string) error { return errors.New("probe: no key") }
				}
			}
			state := typeInitialPrompt(p.name, heldPrompt)
			if !nudged.Load() || isMarked(t, p.pane) != c.marked {
				t.Errorf("%s, nudged %v, marked %v, want %v", state, nudged.Load(), !c.marked, c.marked)
			}
		})
	}
}

// panesMark is the mark on dialogPane's pane, "" for none.
func panesMark(t *testing.T) string {
	t.Helper()
	token, err := newBoxMark("", "%3").read()
	if err != nil {
		t.Fatal(err)
	}
	return token
}

const leftPrompt = "use tabs instead"

func shortDelivery(t *testing.T) {
	prevConfirm, prevRetry, prevBusy := deliveryConfirmWindow, deliveryRetryWindow, deliveryPaneBusy
	t.Cleanup(func() {
		deliveryConfirmWindow, deliveryRetryWindow, deliveryPaneBusy = prevConfirm, prevRetry, prevBusy
	})
	deliveryConfirmWindow, deliveryRetryWindow = 50*time.Millisecond, 50*time.Millisecond
}

// The repair of a delivery leaves the mark while the box shows the prompt, also when a spinner, which
// can be that of other work, has it judged as started.
func TestAResendKeepsTheMarkWithItsPrompt(t *testing.T) {
	m, _, keys, show := rejectedPlanReply(t, false)
	enterBlocker = storedDialog
	shortDelivery(t)
	shown := strings.Replace(composerFrame, "❯", "❯ "+leftPrompt, 1)
	for name, c := range map[string]struct{ spinner, taken bool }{
		"no sign": {false, false}, "a spinner": {true, false}, "gone from the box": {true, true},
	} {
		deliveryPaneBusy = func(string) bool { return false } // the case before may have emptied the box
		show(shown)
		_, _ = newBoxMark("", "%3").option("set-option", "-p", "-u", "-t", "%3", promptLeftOption)
		before := enterCount(keys())
		base := deliveryBaseline(m)
		base.paneBusy = false
		deliveryPaneBusy = func(string) bool {
			if enterCount(keys()) == before {
				return false
			}
			if c.taken {
				show(composerFrame)
			}
			return c.spinner
		}
		_, err := confirmPromptDelivery(m, "%3", leftPrompt, base, pendingPlanOf(m.Name))
		if (err == nil) != c.spinner || enterCount(keys()) != before+1 {
			t.Fatalf("%s: %v; keys %q", name, err, keys())
		}
		if left := panesMark(t); (left == "") != c.taken {
			t.Errorf("%s: mark %q", name, left)
		}
	}
}

// A send that ends late takes away its own mark only.
func TestAMarkIsItsSendsOwn(t *testing.T) {
	m, _, _, show := rejectedPlanReply(t, false)
	show(composerFrame)
	older, newer := newBoxMark(m.Name, "%3"), newBoxMark(m.Name, "%3")
	for _, b := range []*boxMark{older, newer} {
		if err := b.set(true); err != nil {
			t.Fatal(err)
		}
	}
	older.release(true, false)
	if got := panesMark(t); got != newer.token {
		t.Errorf("the mark is %q, want the newer send's", got)
	}
	newer.release(true, false)
	if got := panesMark(t); got != "" {
		t.Errorf("the mark %q stays", got)
	}
}

// A further Enter waits for a send that is at the box, and does not submit what that one left.
func TestAFurtherEnterIsNotForAnotherSendsText(t *testing.T) {
	m, _, keys, show := rejectedPlanReply(t, false)
	enterBlocker = storedDialog
	for name, press := range map[string]func(*boxMark){
		"resend": func(b *boxMark) { _, _ = resendEnter(m, b, leftPrompt, pendingPlanOf(m.Name)) },
		"nudge":  func(b *boxMark) { nudgeEnter(b) },
	} {
		show(strings.Replace(composerFrame, "❯", "❯ "+leftPrompt, 1))
		before := enterCount(keys())
		release := holdBox(m.Name)
		done := make(chan struct{})
		go func() { defer close(done); press(newBoxMark(m.Name, "%3")) }()
		time.Sleep(100 * time.Millisecond)
		if n := enterCount(keys()) - before; n != 0 {
			t.Errorf("%s: %d Enters beside another send", name, n)
		}
		other := newBoxMark(m.Name, "%3")
		if err := other.set(false); err != nil {
			t.Fatal(err)
		}
		show(strings.Replace(composerFrame, "❯", "❯ [Pasted text #1 +5 lines]", 1))
		release()
		<-done
		if n := enterCount(keys()) - before; n != 0 {
			t.Errorf("%s: %d Enters for the text of another send", name, n)
		}
		other.remove()
	}
}

// A prompt typed a second time can get the receipt of the first copy, which says nothing of the second.
func TestAReceiptIsNotForASecondCopy(t *testing.T) {
	m, sid, _, show := rejectedPlanReply(t, false)
	enterBlocker = storedDialog
	shortDelivery(t)
	ctx := context.Background()
	project, err := projectx.Create(ctx, projectx.Draft{Name: "Checkout"})
	if err != nil {
		t.Fatal(err)
	}
	UpdateSessionMeta(m.Name, func(cur *session.Meta) bool { cur.ProjectID = project.ID; return true })
	prev := submitPause
	t.Cleanup(func() { submitPause = prev })
	base := deliveryBaseline(m)
	submitPause = func(time.Duration) { // the retype is in the box
		show(strings.Replace(composerFrame, "❯", "❯ "+leftPrompt, 1))
		appendUserLine(t, sid, leftPrompt)
		if _, err := changePause(ctx, project.ID, projectx.SetPaused); err != nil {
			t.Error(err)
		}
	}
	if _, err := confirmPromptDelivery(m, "%3", leftPrompt, base, pendingPlanOf(m.Name)); !errors.Is(err, errSubmitLeft) {
		t.Errorf("answered %v", err)
	}
	if !promptReceived(m, base, leftPrompt) {
		t.Fatal("the receipt is not seen: the case is not set up")
	}
	if panesMark(t) == "" {
		t.Error("the mark of the second copy is gone")
	}
}

// A second try that fails before it looks at the box leaves the mark of the first.
func TestAFailedRetypeKeepsTheFirstMark(t *testing.T) {
	m, _, _, show := rejectedPlanReply(t, false)
	show(composerFrame)
	box := newBoxMark(m.Name, "%3")
	marks := func() *promptMarks {
		return &promptMarks{name: m.Name, prompt: "first\nsecond", unattended: true, box: box}
	}
	if err := typeLineAndSubmitGuarded(marks(), "%3", nil, nil); err != nil {
		t.Fatal(err)
	}
	bin, _, _ := strings.Cut(os.Getenv("PATH"), ":")
	script, err := os.ReadFile(filepath.Join(bin, "tmux"))
	if err != nil {
		t.Fatal(err)
	}
	failing := strings.Replace(string(script), "case \"$1\" in\n", "case \"$1\" in\n  load-buffer|send-keys) echo \"can't find pane\"; exit 1 ;;\n", 1)
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(failing), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := typeLineAndSubmitGuarded(marks(), "%3", nil, nil); !errors.Is(err, errPromptNotTyped) || box.placed {
		t.Fatalf("answered %v, placed %v: the case is not set up", err, box.placed)
	}
	if got := panesMark(t); got != box.token {
		t.Errorf("the mark is %q, want the first try's", got)
	}
}

// No key goes to a box whose mark cannot be read.
func TestAFurtherEnterNeedsToKnowTheMark(t *testing.T) {
	m, _, keys, show := rejectedPlanReply(t, false)
	enterBlocker = storedDialog
	show(strings.Replace(composerFrame, "❯", "❯ "+leftPrompt, 1))
	bin, _, _ := strings.Cut(os.Getenv("PATH"), ":")
	if err := os.WriteFile(filepath.Join(bin, "left.broken"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if nudgeEnter(newBoxMark(m.Name, "%3")) {
		t.Error("the nudge says it was sent")
	}
	if _, err := resendEnter(m, newBoxMark(m.Name, "%3"), leftPrompt, pendingPlanOf(m.Name)); err == nil {
		t.Error("the resend says it was sent")
	}
	if n := enterCount(keys()); n != 0 {
		t.Errorf("%d Enters", n)
	}
}

func appendUserLine(t *testing.T, sid, text string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p", sid+".jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := fmt.Fprintf(f, `{"type":"user","timestamp":%q,"message":{"role":"user","content":%q}}`+"\n", time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), text); err != nil {
		t.Fatal(err)
	}
}

// A stop outlives the lift of its pause. No input goes to the process that it is about to end.
func TestNoInputBesideAStopThatIsUnderWay(t *testing.T) {
	for _, change := range []string{"lift", "resume"} {
		t.Run(change, func(t *testing.T) {
			p := newPauseProbe(t)
			own := session.Meta{Name: "own", ProjectID: p.project.ID, Kind: session.KindClaude, Dir: p.repo}
			p.has(own)
			ctx := context.Background()
			if _, err := changePause(ctx, p.project.ID, projectx.SetPaused); err != nil {
				t.Fatal(err)
			}
			_, done := admitStop(p.project.ID, p.stored().ID, own.Name)
			if change == "lift" {
				p.ask(HandleProjectLift)
			} else if _, err := noteResumed(ctx, own); err != nil {
				t.Fatal(err)
			}
			pressed := 0
			press := func() error { pressed++; return nil }
			for _, unattended := range []bool{true, false} {
				var refused *sendRefused
				if err := pressUnlessPausedFor(own.Name, unattended, time.Time{}, press); !errors.As(err, &refused) || refused.code != "projects_busy" {
					t.Errorf("unattended %v: answered %v", unattended, err)
				}
			}
			if _, ref := reserveInput(own); ref == nil || ref.Code != "projects_busy" {
				t.Errorf("a live runtime: %+v", ref)
			}
			// The stop is known by name, also when the record cannot be read.
			record, err := os.ReadFile(session.MetaPath(own.Name))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(session.MetaPath(own.Name), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, unattended := range []bool{true, false} {
				if err := pressUnlessPausedFor(own.Name, unattended, time.Time{}, press); err == nil {
					t.Errorf("unattended %v: pressed without a record", unattended)
				}
			}
			if err := os.WriteFile(session.MetaPath(own.Name), record, 0o600); err != nil {
				t.Fatal(err)
			}
			if pressed != 0 {
				t.Errorf("%d Enters beside the stop", pressed)
			}
			done()
			if err := pressUnlessPaused(own.Name, press); err != nil || pressed != 1 {
				t.Errorf("after the stop: %v, %d Enters", err, pressed)
			}
			release, ref := reserveInput(own)
			if ref != nil {
				t.Fatal(ref)
			}
			release()
		})
	}
}
