package sessionx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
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
	prev := haltPaused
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
	t.Cleanup(func() {
		pausePass.Lock() // a stop still going reads the seam
		defer pausePass.Unlock()
		haltPaused = prev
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
	if status, out := p.signed(HandleProjectResume, map[string]any{"session": own.Name}); status != http.StatusOK {
		t.Fatalf("the member's resume: %d %v", status, out)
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
