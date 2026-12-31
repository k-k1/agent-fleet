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

// coordinator launches one whose first prompt arrives, and returns it.
func (p *projectProbe) coordinator(extra map[string]any) session.Meta {
	p.t.Helper()
	m := p.starting(extra)
	appointing.Delete(m.Name)
	settled, ok := UpdateSessionMeta(m.Name, func(m *session.Meta) bool {
		m.InitialPromptState = session.InitialPromptDelivered
		return true
	})
	if !ok {
		p.t.Fatal("the coordinator was not settled")
	}
	return settled
}

// starting launches one and leaves its first prompt as the launch did.
func (p *projectProbe) starting(extra map[string]any) session.Meta {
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
	if wiredCoordinator(first) || first.ProjectID != p.project.ID {
		t.Errorf("the old one is %+v, want an ordinary session of the project", first)
	}
	first.InitialPromptState = session.InitialPromptDelivered
	if ref := refuseForCoordinator(first); ref != nil {
		t.Errorf("the old one is still refused: %+v", ref)
	}
	// The same press again finds the session it made, though the project has another coordinator now.
	if m := p.coordinator(again); m.Name != second.Name {
		t.Errorf("a repeated request made %s beside %s", m.Name, second.Name)
	}
	p.wantCoordinator(second.Name)
}

// Two launches that both pass the early look: the second to be ready is withdrawn.
func TestOneOfTwoLaunchesBecomesTheCoordinator(t *testing.T) {
	p := newCoordinatorProbe(t)
	var first string
	inside := false
	launchTmuxFn = func(session.Meta, bool) error {
		if !inside {
			inside = true
			first = p.coordinator(nil).Name
		}
		return nil
	}
	metas := len(session.ListMetas())
	if status, out := p.coordinate(nil); status != http.StatusConflict || errCode(out) != "coordinator_changed" {
		t.Errorf("the later one: %d %v", status, out)
	}
	p.wantCoordinator(first)
	if n := len(session.ListMetas()); n != metas+1 {
		t.Errorf("%d sessions, want %d", n, metas+1)
	}
}

// A prompt that certainly was not sent gives the role back; one that may have arrived keeps it.
func TestARoleFollowsTheFirstPrompt(t *testing.T) {
	p := newCoordinatorProbe(t)
	raises := make(chan initialRaise, 1)
	deliverInitialPromptFn = func(_, _ string, by initialRaise) { raises <- by }
	old := p.coordinator(nil)
	<-raises
	m := p.starting(map[string]any{"coordinator_replaces": old.Name})
	p.wantCoordinator(m.Name)
	if status, out := p.coordinate(map[string]any{"coordinator_replaces": m.Name}); status != http.StatusConflict || errCode(out) != "coordinator_launching" {
		t.Errorf("replacing one that is still being started: %d %v", status, out)
	}
	settleInitialPrompt(m.Name, <-raises, session.InitialPromptFailed)
	p.wantCoordinator(old.Name)
	if code, _ := post(HandleRecreateSession, m.Name, "", ""); code != http.StatusConflict {
		t.Errorf("recreate of one whose prompt can still be sent: %d", code)
	}

	// Sent again on the member's word, it takes the role again.
	stored, _ := projectPrompts.Read(m.Name)
	again := map[string]any{"session": m.Name, "prompt": stored.ID, "again": true, "mayDuplicate": true}
	if status, out := p.signed(HandleProjectDeliver, again); status != http.StatusAccepted {
		t.Fatalf("deliver: %d %v", status, out)
	}
	p.wantCoordinator(m.Name)
	settleInitialPrompt(m.Name, p.raises[0], session.InitialPromptUnknown)
	if status, out := p.signed(HandleProjectDeliver, again); status != http.StatusAccepted {
		t.Fatalf("deliver: %d %v", status, out)
	}
	settleInitialPrompt(m.Name, p.raises[1], session.InitialPromptFailed)
	p.wantCoordinator(m.Name) // the attempt before may have arrived
}

func TestAManagedCoordinatorThatRefusesItsPrompt(t *testing.T) {
	p := newCoordinatorProbe(t)
	old := p.coordinator(nil)
	managedDrivers["codex"] = promptProbeDriver{h: promptProbeHandle{sent: &p.sent, sendErr: errors.New("refused")}}
	m := p.starting(map[string]any{"kind": "codex", "driver": "managed", "coordinator_replaces": old.Name})
	if m.InitialPromptState != session.InitialPromptFailed {
		t.Fatalf("the first prompt is %q", m.InitialPromptState)
	}
	p.wantCoordinator(old.Name)
}

func TestACoordinatorWaitsForItsFiles(t *testing.T) {
	p := newCoordinatorProbe(t)
	old := p.coordinator(nil)
	m := p.starting(map[string]any{"coordinator_replaces": old.Name, "project_files": true})
	p.wantCoordinator(old.Name)
	if code, _ := post(HandleRecreateSession, m.Name, "", ""); code != http.StatusConflict {
		t.Errorf("recreate meanwhile: %d", code)
	}
	stored, _ := projectPrompts.Read(m.Name)
	deliver := map[string]any{"session": m.Name, "prompt": stored.ID, "files": []string{p.upload(m)}}
	if status, out := p.signed(HandleProjectDeliver, deliver); status != http.StatusAccepted {
		t.Fatalf("deliver: %d %v", status, out)
	}
	p.wantCoordinator(m.Name)

	settleInitialPrompt(m.Name, p.raises[0], session.InitialPromptDelivered)

	// Another one took the role while a third waited.
	late := p.starting(map[string]any{"coordinator_replaces": m.Name, "project_files": true})
	next := p.coordinator(map[string]any{"coordinator_replaces": m.Name})
	typed := len(p.typed)
	stored, _ = projectPrompts.Read(late.Name)
	deliver = map[string]any{"session": late.Name, "prompt": stored.ID, "files": []string{p.upload(late)}}
	if status, out := p.signed(HandleProjectDeliver, deliver); status != http.StatusConflict || errCode(out) != "coordinator_changed" {
		t.Errorf("deliver after another took over: %d %v", status, out)
	}
	if len(p.typed) != typed {
		t.Error("its prompt was sent")
	}
	p.wantCoordinator(next.Name)

	// The member is asked about the one that is there now. Only naming it helps.
	if w := projectPromptWire(mustMeta(t, late.Name)); w == nil || w.Replaces == nil || *w.Replaces != m.Name {
		t.Errorf("the row does not say whom it replaces: %+v", w)
	}
	again := map[string]any{"session": late.Name, "prompt": stored.ID, "again": true}
	if status, out := p.signed(HandleProjectDeliver, again); status != http.StatusConflict || errCode(out) != "coordinator_changed" {
		t.Errorf("deliver again without a choice: %d %v", status, out)
	}
	again["replaces"] = "no/name"
	if status, _ := p.signed(HandleProjectDeliver, again); status != http.StatusBadRequest {
		t.Errorf("deliver with a bad name: %d", status)
	}
	again["replaces"] = next.Name
	if status, out := p.signed(HandleProjectDeliver, again); status != http.StatusAccepted {
		t.Fatalf("deliver in place of the new one: %d %v", status, out)
	}
	p.wantCoordinator(late.Name)
	if len(p.typed) != typed+1 || !strings.Contains(p.typed[typed], filepath.Base(deliver["files"].([]string)[0])) {
		t.Errorf("sent without its file: %q", p.typed[typed:])
	}
}

// The session is listed before the project names it. What would strip it of its block is refused
// then too.
func TestNothingSlipsInBeforeTheAppointment(t *testing.T) {
	p := newCoordinatorProbe(t)
	looked := false
	writeCoordinatorRef = func(project string, ref coordinatorRef) error {
		looked = true
		if code, body := post(HandleArchiveSession, ref.Session, "?unless_coordinator=1", ""); code != http.StatusConflict || !strings.Contains(body, "project_prompt_busy") {
			t.Errorf("an assistant's archive: %d %s", code, body)
		}
		for name, h := range map[string]http.HandlerFunc{"recreate": HandleRecreateSession, "move": HandleSessionMove} {
			if code, body := post(h, ref.Session, "", `{"kind":"codex"}`); code != http.StatusConflict || !strings.Contains(body, "project_coordinator") {
				t.Errorf("%s: %d %s", name, code, body)
			}
		}
		return coordinatorRefs.Write(project, ref)
	}
	t.Cleanup(func() { writeCoordinatorRef = coordinatorRefs.Write })
	p.wantCoordinator(p.coordinator(nil).Name)
	if !looked {
		t.Error("the reference was not written")
	}
}

func TestAProjectDeletedWhileItsCoordinatorStarts(t *testing.T) {
	p := newCoordinatorProbe(t)
	deliverInitialPromptFn = func(string, string, initialRaise) { t.Error("the block of a deleted project was sent") }
	launchTmuxFn = func(session.Meta, bool) error {
		return projectx.Delete(t.Context(), p.project.ID, p.project.Revision)
	}
	metas := len(session.ListMetas())
	if status, out := p.coordinate(nil); status != http.StatusNotFound || errCode(out) != "project_not_found" {
		t.Errorf("answered %d %v", status, out)
	}
	if n := len(session.ListMetas()); n != metas {
		t.Errorf("%d sessions, want %d", n, metas)
	}
}

func TestACoordinatorKeepsAnExecutionMethodThatCanCoordinate(t *testing.T) {
	p := newCoordinatorProbe(t)
	m := p.coordinator(map[string]any{"kind": "codex", "driver": "managed"})
	if code, body := post(HandleSessionDriver, m.Name, "", `{"driver":"tui"}`); code != http.StatusConflict || !strings.Contains(body, "project_coordinator") {
		t.Errorf("to the terminal: %d %s", code, body)
	}
	p.wantCoordinator(m.Name)
}

// The runtime's queue takes the prompt, and the runtime then refuses it or a stop drops it.
func TestAPromptDroppedAfterTheQueueGivesTheRoleBack(t *testing.T) {
	p := newCoordinatorProbe(t)
	managed := map[string]any{"kind": "codex", "driver": "managed"}
	old := p.coordinator(managed)
	managed["coordinator_replaces"] = old.Name
	m := p.starting(managed)
	p.wantCoordinator(m.Name)
	id := func() string { return p.sent[len(p.sent)-1].ClientMessageID }

	// Until the outcome is known, it is neither replaced nor sent its prompt again.
	stored, _ := projectPrompts.Read(m.Name)
	again := map[string]any{"session": m.Name, "prompt": stored.ID, "again": true, "mayDuplicate": true}
	if status, out := p.coordinate(map[string]any{"coordinator_replaces": m.Name}); status != http.StatusConflict || errCode(out) != "coordinator_launching" {
		t.Errorf("replaced meanwhile: %d %v", status, out)
	}
	if status, out := p.signed(HandleProjectDeliver, again); status != http.StatusConflict || errCode(out) != "project_prompt_busy" {
		t.Errorf("sent again meanwhile: %d %v", status, out)
	}
	noteProjectPromptNotTaken(m.Name, id()+"0", true) // another attempt's
	p.wantCoordinator(m.Name)
	noteProjectPromptNotTaken(m.Name, id(), true)
	p.wantCoordinator(old.Name)
	if m, _ = session.ReadMeta(m.Name); m.InitialPromptState != session.InitialPromptFailed {
		t.Errorf("the dropped prompt is %q", m.InitialPromptState)
	}

	// The next attempt has no known end, so it keeps the role whatever becomes of the one after.
	for _, unsent := range []bool{false, true} {
		if status, out := p.signed(HandleProjectDeliver, again); status != http.StatusOK {
			t.Fatalf("deliver: %d %v", status, out)
		}
		noteProjectPromptNotTaken(m.Name, id(), unsent)
		p.wantCoordinator(m.Name)
	}
	p.coordinator(map[string]any{"coordinator_replaces": m.Name}) // and it can be replaced again
}

// The Agent restarts between the session's record and the appointment: the prompt is unknown, and
// sending it again can still make the session the coordinator.
func TestACandidateStaysProtectedUntilItIsSuperseded(t *testing.T) {
	p := newCoordinatorProbe(t)
	old := p.coordinator(nil)
	m := p.starting(map[string]any{"coordinator_replaces": old.Name})
	before, _ := coordinatorRefs.Read(p.project.ID)
	if err := coordinatorRefs.Write(p.project.ID, *before.Prev); err != nil {
		t.Fatal(err)
	}
	RecoverPendingInitialPrompts()
	m, _ = session.ReadMeta(m.Name)
	if m.InitialPromptState != session.InitialPromptUnknown || refuseForCoordinator(m) == nil {
		t.Errorf("a prompt that is %q does not protect its session", m.InitialPromptState)
	}
	if _, err := beginSessionMove(t.Context(), m.Name, "target1"); err == nil || asMoveError(err).Code != "project_coordinator" {
		t.Errorf("a move past its first check: %v", err)
	}
	if code, _ := post(HandleArchiveSession, m.Name, "?unless_coordinator=1", ""); code != http.StatusConflict {
		t.Errorf("an assistant's archive: %d", code)
	}
	p.coordinator(map[string]any{"coordinator_replaces": old.Name})
	if ref := refuseForCoordinator(m); ref != nil {
		t.Errorf("superseded, and still refused: %+v", ref)
	}
}

// The role goes back also when the write that gives it back fails.
func TestARoleGoesBackWithoutTheWrite(t *testing.T) {
	p := newCoordinatorProbe(t)
	old := p.coordinator(nil)
	m := p.starting(map[string]any{"kind": "codex", "driver": "managed", "coordinator_replaces": old.Name})
	failCoordinatorRef(t)
	noteProjectPromptNotTaken(m.Name, p.sent[len(p.sent)-1].ClientMessageID, true)
	p.wantCoordinator(old.Name)

	// The prompt is not sent again over a reference that still names the attempt before.
	stored, _ := projectPrompts.Read(m.Name)
	again := map[string]any{"session": m.Name, "prompt": stored.ID, "again": true}
	sent := len(p.sent)
	if status, out := p.signed(HandleProjectDeliver, again); status != http.StatusInternalServerError || len(p.sent) != sent {
		t.Errorf("sent again: %d %v", status, out)
	}
	p.wantCoordinator(old.Name)
	writeCoordinatorRef = coordinatorRefs.Write
	if status, out := p.signed(HandleProjectDeliver, again); status != http.StatusOK {
		t.Fatalf("sent again: %d %v", status, out)
	}
	p.wantCoordinator(m.Name)
	noteProjectPromptNotTaken(m.Name, p.sent[len(p.sent)-1].ClientMessageID, true)
	p.wantCoordinator(old.Name)
}

// A full disk keeps both the reference and the session's state as they were. Once there is room,
// the prompt can be sent again.
func TestARoleGoesBackWithoutAnyWrite(t *testing.T) {
	for _, state := range []string{session.InitialPromptPending, session.InitialPromptUnknown} {
		t.Run(state, func(t *testing.T) {
			p := newCoordinatorProbe(t)
			old := p.coordinator(nil)
			m := p.starting(map[string]any{"kind": "codex", "driver": "managed", "coordinator_replaces": old.Name})
			stored, _ := projectPrompts.Read(m.Name)
			again := map[string]any{"session": m.Name, "prompt": stored.ID, "again": true}
			// The second attempt gives back what it took, not what the first one did. At the third the
			// role is given back, and only the state is not saved.
			for i := range 3 {
				if i < 2 {
					failCoordinatorRef(t)
				}
				noteProjectPromptNotTaken(m.Name, p.sent[len(p.sent)-1].ClientMessageID, true)
				UpdateSessionMeta(m.Name, func(m *session.Meta) bool {
					m.InitialPromptState = state
					return true
				})
				p.wantCoordinator(old.Name)
				writeCoordinatorRef = coordinatorRefs.Write
				sent := len(p.sent)
				if status, out := p.signed(HandleProjectDeliver, again); status != http.StatusOK || len(p.sent) != sent+1 {
					t.Fatalf("sent again: %d %v, %d prompts more", status, out, len(p.sent)-sent)
				}
				p.wantCoordinator(m.Name)
			}
		})
	}
}

// An attempt that cannot be recorded as on its way is not sent.
func TestAnUnrecordedAttemptIsNotSent(t *testing.T) {
	p := newCoordinatorProbe(t)
	m := p.starting(map[string]any{"kind": "codex", "driver": "managed"})
	noteProjectPromptNotTaken(m.Name, p.sent[len(p.sent)-1].ClientMessageID, true)
	stored, _ := projectPrompts.Read(m.Name)
	dir := filepath.Dir(session.MetaPath(m.Name))
	beforeProjectRaise = func() {
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { beforeProjectRaise = nil; _ = os.Chmod(dir, 0o700) })
	again := map[string]any{"session": m.Name, "prompt": stored.ID, "again": true}
	sent := len(p.sent)
	if status, out := p.signed(HandleProjectDeliver, again); status != http.StatusInternalServerError || len(p.sent) != sent {
		t.Errorf("sent over a state that was not saved: %d %v", status, out)
	}
	p.wantCoordinator("")
	beforeProjectRaise = nil
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if status, out := p.signed(HandleProjectDeliver, again); status != http.StatusOK || len(p.sent) != sent+1 {
		t.Errorf("sent once there was room: %d %v", status, out)
	}
	p.wantCoordinator(m.Name)
}

func TestAFirstDeliveryThatCouldNotBeginStaysTheFirst(t *testing.T) {
	p := newCoordinatorProbe(t)
	m := p.starting(map[string]any{"kind": "codex", "driver": "managed", "project_files": true})
	stored, _ := projectPrompts.Read(m.Name)
	deliver := map[string]any{"session": m.Name, "prompt": stored.ID, "files": []string{p.upload(m)}}
	dir := filepath.Dir(session.MetaPath(m.Name))
	beforeProjectRaise = func() { _ = os.Chmod(dir, 0o500) }
	t.Cleanup(func() { beforeProjectRaise = nil; _ = os.Chmod(dir, 0o700) })
	if status, out := p.signed(HandleProjectDeliver, deliver); status != http.StatusInternalServerError || len(p.sent) != 0 {
		t.Errorf("sent: %d %v", status, out)
	}
	if got := projectPromptWire(m); got == nil || !got.Waiting {
		t.Errorf("the list says %+v, want one that waits for its files", got)
	}
	beforeProjectRaise = nil
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if status, out := p.signed(HandleProjectDeliver, deliver); status != http.StatusOK || len(p.sent) != 1 {
		t.Errorf("the same request once there was room: %d %v", status, out)
	}
	p.wantCoordinator(m.Name)
}

// The task arrived, and neither its receipt nor the end of its delivery could be saved.
func TestAPendingThatNobodyWillSettle(t *testing.T) {
	p := newCoordinatorProbe(t)
	m := p.starting(map[string]any{"kind": "codex", "driver": "managed"})
	noteProjectPromptTaken(m.Name, p.sent[0].ClientMessageID)
	UpdateSessionMeta(m.Name, func(m *session.Meta) bool {
		m.InitialPromptState = session.InitialPromptPending
		return true
	})
	m, _ = session.ReadMeta(m.Name)
	if got := wireSession(m, true).InitialPromptState; got != session.InitialPromptUnknown {
		t.Errorf("the list says %q", got)
	}
	// A repeat that could not be saved either leaves it as it was.
	stored, _ := projectPrompts.Read(m.Name)
	dir := filepath.Dir(session.MetaPath(m.Name))
	beforeProjectRaise = func() { _ = os.Chmod(dir, 0o500) }
	t.Cleanup(func() { beforeProjectRaise = nil; _ = os.Chmod(dir, 0o700) })
	if status, out := p.signed(HandleProjectDeliver, map[string]any{"session": m.Name, "prompt": stored.ID, "again": true, "mayDuplicate": true}); status != http.StatusInternalServerError {
		t.Errorf("a repeat that was not saved: %d %v", status, out)
	}
	beforeProjectRaise = nil
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	again := map[string]any{"session": m.Name, "prompt": stored.ID, "again": true}
	if status, out := p.signed(HandleProjectDeliver, again); status != http.StatusConflict || errCode(out) != "project_prompt_sent" {
		t.Errorf("sent again without a word about a duplicate: %d %v", status, out)
	}
	p.wantCoordinator(m.Name)
	p.coordinator(map[string]any{"coordinator_replaces": m.Name})
}

// The list can show a starting session by its pane before it has a record.
func TestALaunchGivesWayToWhoeverHoldsItsSession(t *testing.T) {
	p := newCoordinatorProbe(t)
	old := p.coordinator(nil)
	deliverInitialPromptFn = func(string, string, initialRaise) { t.Error("a prompt was sent") }
	launchTmuxFn = func(m session.Meta, _ bool) error {
		unlock, ok := moveOpLock(m.Name)
		if !ok {
			t.Fatal("the name is taken")
		}
		t.Cleanup(unlock)
		return nil
	}
	metas := len(session.ListMetas())
	if status, out := p.coordinate(map[string]any{"coordinator_replaces": old.Name}); status != http.StatusConflict || errCode(out) != "project_prompt_busy" {
		t.Errorf("answered %d %v", status, out)
	}
	if n := len(session.ListMetas()); n != metas {
		t.Errorf("%d sessions, want %d", n, metas)
	}
	p.wantCoordinator(old.Name)
}

// The refusal of one attempt comes while the member's next one is on its way in.
func TestARetryDoesNotPassTheFailureBeforeIt(t *testing.T) {
	p := newCoordinatorProbe(t)
	old := p.coordinator(nil)
	m := p.starting(map[string]any{"kind": "codex", "driver": "managed", "coordinator_replaces": old.Name})
	id, sent := p.sent[len(p.sent)-1].ClientMessageID, len(p.sent)
	appointing.Delete(m.Name) // the retry is past its look at it
	beforeProjectRaise = func() { noteProjectPromptNotTaken(m.Name, id, true) }
	t.Cleanup(func() { beforeProjectRaise = nil })
	stored, _ := projectPrompts.Read(m.Name)
	again := map[string]any{"session": m.Name, "prompt": stored.ID, "again": true, "mayDuplicate": true}
	if status, out := p.signed(HandleProjectDeliver, again); status != http.StatusConflict || errCode(out) != "project_prompt_busy" || len(p.sent) != sent {
		t.Errorf("sent again: %d %v", status, out)
	}
	p.wantCoordinator(old.Name)
}

func TestATurnCannotSpendAFirstPromptsID(t *testing.T) {
	p := newCoordinatorProbe(t)
	m := p.starting(map[string]any{"kind": "codex", "driver": "managed", "project_files": true})
	stored, _ := projectPrompts.Read(m.Name)
	stored.Attempts = 1
	for _, id := range []string{stored.messageID(), " " + stored.messageID() + "\n"} { // the ledger trims it
		body := fmt.Sprintf(`{"op":"start","prompt":"hi","clientMessageID":%q}`, id)
		if code, out := post(HandleSessionTurn, m.Name, "", body); code != http.StatusBadRequest || len(p.sent) != 0 {
			t.Errorf("a turn under %q: %d %s", id, code, out)
		}
	}
}

// While an assistant's archive runs, no delivery can make the session the coordinator.
func TestAnArchiveAndADeliveryDoNotPassEachOther(t *testing.T) {
	p := newCoordinatorProbe(t)
	old := p.coordinator(nil)
	late := p.starting(map[string]any{"coordinator_replaces": old.Name, "project_files": true})
	next := p.coordinator(map[string]any{"coordinator_replaces": old.Name})
	stored, _ := projectPrompts.Read(late.Name)
	deliver := map[string]any{"session": late.Name, "prompt": stored.ID, "files": []string{p.upload(late)}}
	tried := false
	beforeArchiveMark = func(name string) {
		if name != late.Name {
			return
		}
		tried = true
		if err := ArchiveSession(next); err != nil {
			t.Error(err)
		}
		if status, out := p.signed(HandleProjectDeliver, deliver); status != http.StatusConflict || errCode(out) != "project_prompt_busy" {
			t.Errorf("deliver during the archive: %d %v", status, out)
		}
	}
	t.Cleanup(func() { beforeArchiveMark = nil })
	code, body := post(HandleArchiveSession, late.Name, "?unless_coordinator=1", "")
	t.Logf("archive: %d %s", code, body)
	if !tried {
		t.Fatal("the archive did not get to its mark")
	}
	p.wantCoordinator("")
}

// The reference moves between two rows of one list. The rows come in no fixed order, so the list is
// read many times.
func TestAListNamesOneCoordinator(t *testing.T) {
	p := newCoordinatorProbe(t)
	first := p.coordinator(nil)
	before, _ := coordinatorRefs.Read(p.project.ID)
	second := p.coordinator(map[string]any{"coordinator_replaces": first.Name})
	after, _ := coordinatorRefs.Read(p.project.ID)
	reads := 0
	loadCoordinatorRef = func(string) (coordinatorRef, bool, error) {
		if reads++; reads == 1 {
			return before, true, nil
		}
		return after, true, nil
	}
	t.Cleanup(func() { loadCoordinatorRef = coordinatorRefs.Load })
	named := 0
	for range 40 {
		reads = 0
		rec := httptest.NewRecorder()
		HandleListSessions(rec, httptest.NewRequest(http.MethodGet, "/sessions", nil))
		n := strings.Count(rec.Body.String(), `"coordinator":true`)
		if n > 1 {
			t.Fatalf("the list names %d coordinators: %s, %s", n, first.Name, second.Name)
		}
		named += n
	}
	if named == 0 {
		t.Error("no list named one")
	}
}

func TestAnAssistantDoesNotArchiveACoordinator(t *testing.T) {
	p := newCoordinatorProbe(t)
	first := p.coordinator(nil)
	second := p.coordinator(map[string]any{"coordinator_replaces": first.Name})
	if code, body := post(HandleArchiveSession, second.Name, "?unless_coordinator=1", ""); code != http.StatusConflict || !strings.Contains(body, "project_coordinator") {
		t.Errorf("archive: %d %s", code, body)
	}
	p.wantCoordinator(second.Name)
	if code, body := post(HandleArchiveSession, first.Name, "?unless_coordinator=1", ""); code != http.StatusOK {
		t.Errorf("archive of the one before: %d %s", code, body)
	}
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
	if mayBeCoordinator(m) {
		t.Error("the session still coordinates a project that is gone")
	}
	if _, err := os.Stat(m.Dir); err != nil {
		t.Errorf("the session's folder went with the project: %v", err)
	}
}

// A delivery refused before it sent anything says nothing about the one before it.
func TestARefusedRepeatKeepsTheDoubtAboutTheFirst(t *testing.T) {
	p := newCoordinatorProbe(t)
	m := p.coordinator(nil)
	UpdateSessionMeta(m.Name, func(m *session.Meta) bool {
		m.InitialPromptState = session.InitialPromptUnknown
		return true
	})
	second := p.coordinator(map[string]any{"coordinator_replaces": m.Name})
	third := p.coordinator(map[string]any{"coordinator_replaces": second.Name})
	stored, _ := projectPrompts.Read(m.Name)
	typed := len(p.typed)
	deliver := func(replaces string, duplicate bool) (int, map[string]any) {
		return p.signed(HandleProjectDeliver, map[string]any{"session": m.Name, "prompt": stored.ID, "again": true, "mayDuplicate": duplicate, "replaces": replaces})
	}
	if status, out := deliver(second.Name, true); status != http.StatusConflict || errCode(out) != "coordinator_changed" {
		t.Fatalf("in place of one that was replaced: %d %v", status, out)
	}
	if w := projectPromptWire(mustMeta(t, m.Name)); w == nil || !w.MayHaveArrived {
		t.Errorf("the row forgot the first delivery: %+v", w)
	}
	if status, out := deliver(third.Name, false); status != http.StatusConflict || errCode(out) != "project_prompt_sent" {
		t.Errorf("without a word about a second copy: %d %v", status, out)
	}
	if len(p.typed) != typed {
		t.Fatal("sent all the same")
	}
	if status, out := deliver(third.Name, true); status != http.StatusAccepted || out["mayDuplicate"] != true {
		t.Errorf("with it: %d %v", status, out)
	}
	p.wantCoordinator(m.Name)
}

// The state of a prompt that was repeated tells of the last attempt only.
func TestARepeatStoredWithoutItsDoubtIsDoubted(t *testing.T) {
	p := newCoordinatorProbe(t)
	m := p.coordinator(nil)
	UpdateSessionMeta(m.Name, func(m *session.Meta) bool {
		m.InitialPromptState = session.InitialPromptFailed
		return true
	})
	deliver := func() (int, map[string]any) {
		stored, _ := projectPrompts.Read(m.Name)
		return p.signed(HandleProjectDeliver, map[string]any{"session": m.Name, "prompt": stored.ID, "again": true})
	}
	// Every attempt so far certainly sent nothing: no question, however many there are.
	for range 2 {
		if status, out := deliver(); status != http.StatusAccepted || out["mayDuplicate"] == true {
			t.Fatalf("after a failure: %d %v", status, out)
		}
		settleInitialPrompt(m.Name, p.raises[len(p.raises)-1], session.InitialPromptFailed)
		if w := projectPromptWire(mustMeta(t, m.Name)); w == nil || w.MayHaveArrived {
			t.Fatalf("doubted without a reason: %+v", w)
		}
	}
	stored, _ := projectPrompts.Read(m.Name)
	stored.Doubt = nil // as an earlier build stored it
	if err := projectPrompts.Write(m.Name, stored); err != nil {
		t.Fatal(err)
	}
	if w := projectPromptWire(mustMeta(t, m.Name)); w == nil || !w.MayHaveArrived {
		t.Errorf("the row says nothing: %+v", w)
	}
	if status, out := deliver(); status != http.StatusConflict || errCode(out) != "project_prompt_sent" {
		t.Errorf("without a word about a second copy: %d %v", status, out)
	}
}
