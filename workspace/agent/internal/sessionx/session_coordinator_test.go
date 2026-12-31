package sessionx

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

func newCoordinatorProbe(t *testing.T) *projectProbe {
	t.Helper()
	p := newProjectProbe(t)
	steering(t, true)
	return p
}

// steering sets the member's switch for starting sessions from a session.
func steering(t *testing.T, on bool) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(uiprefs.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(uiprefs.Path(), fmt.Appendf(nil, `{"sessionFleetSpawn":%v}`, on), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (p *projectProbe) coordinate(extra map[string]any) (int, map[string]any) {
	p.t.Helper()
	body := map[string]any{"kind": "claude", "project_id": p.project.ID, "coordinator": true, "initial_prompt": "Plan it."}
	for k, v := range extra {
		body[k] = v
	}
	return p.signed(HandleProjectLaunch, body)
}

// coordinator launches one and returns it.
func (p *projectProbe) coordinator(extra map[string]any) session.Meta {
	p.t.Helper()
	status, out := p.coordinate(extra)
	if status/100 != 2 { // 200 when a repeated request finds its session
		p.t.Fatalf("launch: %d %v", status, out)
	}
	m, ok := session.ReadMeta(out["name"].(string))
	if !ok {
		p.t.Fatal("the coordinator has no record")
	}
	return m
}

func (p *projectProbe) wantCoordinator(name string) {
	p.t.Helper()
	if got, err := coordinatorOf(p.project.ID); err != nil || got != name {
		p.t.Fatalf("the coordinator is %q, %v, want %q", got, err, name)
	}
}

func post(h http.HandlerFunc, name, query, body string) (int, string) {
	r := httptest.NewRequest(http.MethodPost, "/sessions/"+name+"/x"+query, strings.NewReader(body))
	r.SetPathValue("name", name)
	rec := httptest.NewRecorder()
	h(rec, r)
	return rec.Code, rec.Body.String()
}

func TestLaunchACoordinator(t *testing.T) {
	p := newCoordinatorProbe(t)
	atDelivery := make(chan string, 1)
	deliverInitialPromptFn = func(name, text string, _ initialRaise) {
		if now, _ := coordinatorOf(p.project.ID); now != name {
			text = "sent before the project named it"
		}
		atDelivery <- text
	}
	m := p.coordinator(nil)
	if text := <-atDelivery; !strings.HasPrefix(text, "[agent-fleet:project id="+p.project.ID+"]") || !strings.HasSuffix(text, "\n\nPlan it.") {
		t.Errorf("the first prompt is %q", text)
	}
	dir := filepath.Join(p.home, ".af-projects", p.project.ID)
	if m.Dir != dir || m.ProjectID != p.project.ID {
		t.Errorf("the session is %+v, want it in %s", m, dir)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Errorf("the project's folder: %v", err)
	}
	p.wantCoordinator(m.Name)
	if !wireSession(m, true).Coordinator {
		t.Error("the list does not name it the coordinator")
	}
}

func TestAManagedCoordinatorIsNamedBeforeItsPrompt(t *testing.T) {
	p := newCoordinatorProbe(t)
	m := p.coordinator(map[string]any{"kind": "codex", "driver": "managed"})
	p.wantCoordinator(m.Name)
	if len(p.sent) != 1 || !strings.HasSuffix(p.sent[0].Prompt, "\n\nPlan it.") {
		t.Fatalf("sent %+v", p.sent)
	}

	p.sent = nil
	failCoordinatorRef(t)
	if status, out := p.coordinate(map[string]any{"kind": "codex", "driver": "managed", "coordinator_replaces": m.Name}); status != http.StatusInternalServerError {
		t.Fatalf("the launch answered %d %v", status, out)
	}
	if len(p.sent) != 0 {
		t.Errorf("a session the project does not name was given %+v", p.sent)
	}
	p.wantCoordinator(m.Name)
}

func failCoordinatorRef(t *testing.T) {
	prev := writeCoordinatorRef
	writeCoordinatorRef = func(string, coordinatorRef) error { return errors.New("disk full") }
	t.Cleanup(func() { writeCoordinatorRef = prev })
}

func TestAFailedLaunchLeavesTheCoordinator(t *testing.T) {
	p := newCoordinatorProbe(t)
	old := p.coordinator(nil)
	metas := len(session.ListMetas())
	deliverInitialPromptFn = func(string, string, initialRaise) { t.Error("a prompt was sent") }

	launchTmuxFn = func(session.Meta, bool) error { return errors.New("no terminal") }
	if status, _ := p.coordinate(map[string]any{"coordinator_replaces": old.Name}); status/100 == 2 {
		t.Fatal("a launch without a terminal succeeded")
	}
	p.wantCoordinator(old.Name)

	launchTmuxFn = func(session.Meta, bool) error { return nil }
	failCoordinatorRef(t)
	status, out := p.coordinate(map[string]any{"coordinator_replaces": old.Name})
	if status != http.StatusInternalServerError || errCode(out) != "coordinator_not_recorded" {
		t.Fatalf("answered %d %v", status, out)
	}
	p.wantCoordinator(old.Name)
	if n := len(session.ListMetas()); n != metas {
		t.Errorf("%d sessions, want %d: the refused one is still listed", n, metas)
	}
}

func TestReplacingACoordinator(t *testing.T) {
	p := newCoordinatorProbe(t)
	first := p.coordinator(nil)
	// The dialog did not know of it, or knew another one.
	for _, seen := range []string{"", "parent1"} {
		if status, out := p.coordinate(map[string]any{"coordinator_replaces": seen}); status != http.StatusConflict || errCode(out) != "coordinator_changed" {
			t.Errorf("replacing %q: %d %v", seen, status, out)
		}
	}
	p.wantCoordinator(first.Name)

	again := map[string]any{"coordinator_replaces": first.Name, "idempotency_key": "one-press"}
	second := p.coordinator(again)
	p.wantCoordinator(second.Name)
	first, _ = session.ReadMeta(first.Name)
	if isCoordinator(first) || first.ProjectID != p.project.ID {
		t.Errorf("the old one is %+v, want an ordinary session of the project", first)
	}
	if ref := refuseForCoordinator(first); ref != nil {
		t.Errorf("the old one is still refused: %+v", ref)
	}
	// The same press again finds the session it made, though the project has another coordinator now.
	if m := p.coordinator(again); m.Name != second.Name {
		t.Errorf("a repeated request made %s beside %s", m.Name, second.Name)
	}
	p.wantCoordinator(second.Name)
}

func TestOneCoordinatorLaunchAtATime(t *testing.T) {
	p := newCoordinatorProbe(t)
	inner := 0
	launchTmuxFn = func(session.Meta, bool) error {
		if inner++; inner == 1 {
			if status, out := p.coordinate(nil); status != http.StatusConflict || errCode(out) != "coordinator_launching" {
				t.Errorf("a second launch meanwhile: %d %v", status, out)
			}
		}
		return nil
	}
	m := p.coordinator(nil)
	p.wantCoordinator(m.Name)
	p.coordinator(map[string]any{"coordinator_replaces": m.Name}) // the project is free again
}

func TestCoordinatorLaunchRefusals(t *testing.T) {
	p := newCoordinatorProbe(t)
	for name, tc := range map[string]struct {
		with map[string]any
		code string
	}{
		"no task":           {map[string]any{"initial_prompt": " "}, "coordinator_task_required"},
		"slash command":     {map[string]any{"initial_prompt": "/review 12"}, "coordinator_task_command"},
		"terminal codex":    {map[string]any{"kind": "codex"}, "coordinator_kind_refused"},
		"unmeasured kind":   {map[string]any{"kind": "opencode"}, "coordinator_kind_refused"},
		"shell":             {map[string]any{"kind": "shell"}, "project_kind_refused"},
		"in a repository":   {map[string]any{"project_repo": "app"}, "bad_request"},
		"in a worktree":     {map[string]any{"worktree": true}, "bad_request"},
		"unknown project":   {map[string]any{"project_id": "prj_none"}, "project_not_found"},
		"replaces, no role": {map[string]any{"coordinator": false, "project_repo": "app", "coordinator_replaces": "x"}, "bad_request"},
	} {
		if status, out := p.coordinate(tc.with); status/100 != 4 || errCode(out) != tc.code {
			t.Errorf("%s: %d %v, want %s", name, status, out, tc.code)
		}
	}
	steering(t, false)
	if status, out := p.coordinate(nil); status != http.StatusConflict || errCode(out) != "coordinator_steering_off" {
		t.Errorf("steering off: %d %v", status, out)
	}
	for _, body := range []map[string]any{
		{"kind": "claude", "dir": p.repo, "coordinator": true},
		{"kind": "claude", "project_id": p.project.ID, "coordinator": true},
	} {
		if rec := p.post(body, ""); rec.Code != http.StatusForbidden {
			t.Errorf("the general create answered %d for %v", rec.Code, body)
		}
	}
	p.wantCoordinator("")
}

func TestWhatACoordinatorIsRefused(t *testing.T) {
	p := newCoordinatorProbe(t)
	m := p.coordinator(nil)
	for name, answer := range map[string]func() (int, string){
		"recreate":    func() (int, string) { return post(HandleRecreateSession, m.Name, "", "") },
		"fresh start": func() (int, string) { return post(HandleStartSession, m.Name, "?fresh=1", "") },
		"move":        func() (int, string) { return post(HandleSessionMove, m.Name, "", `{"kind":"codex"}`) },
	} {
		if code, body := answer(); code != http.StatusConflict || !strings.Contains(body, "project_coordinator") {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	p.wantCoordinator(m.Name)
}

func TestAStoppedCoordinatorDoesNotAge(t *testing.T) {
	p := newCoordinatorProbe(t)
	first := p.coordinator(nil)
	second := p.coordinator(map[string]any{"coordinator_replaces": first.Name})
	long := time.Now().Add(-1000 * time.Hour).Format(time.RFC3339)
	for name, want := range map[string]bool{first.Name: true, second.Name: false} {
		UpdateSessionMeta(name, func(m *session.Meta) bool { m.StoppedAt = long; return true })
		if _, archived := archiveExpiredStopped(name, long, time.Now()); archived != want {
			t.Errorf("%s: archived %v, want %v", name, archived, want)
		}
	}
	p.wantCoordinator(second.Name)
}

func TestArchivingEndsACoordinator(t *testing.T) {
	p := newCoordinatorProbe(t)
	m := p.coordinator(nil)
	if err := ArchiveSession(m); err != nil {
		t.Fatal(err)
	}
	p.wantCoordinator("")
	if code, body := post(HandleRestoreSession, m.Name, "", ""); code != http.StatusOK {
		t.Fatalf("restore: %d %s", code, body)
	}
	p.wantCoordinator("")
	if got, _ := session.ReadMeta(m.Name); got.Archived || got.ProjectID != p.project.ID {
		t.Errorf("restored as %+v", got)
	}
	// The dialog can still show the one that is gone.
	p.coordinator(map[string]any{"coordinator_replaces": m.Name})
}

func TestADeletedProjectHasNoCoordinator(t *testing.T) {
	p := newCoordinatorProbe(t)
	m := p.coordinator(nil)
	if err := projectx.Delete(t.Context(), p.project.ID, p.project.Revision); err != nil {
		t.Fatal(err)
	}
	if isCoordinator(m) {
		t.Error("the session still coordinates a project that is gone")
	}
	if _, err := os.Stat(m.Dir); err != nil {
		t.Errorf("the session's folder went with the project: %v", err)
	}
}
