package sessionx

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin/memberorigintest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// projectProbe launches from a project that lists the probe's repository.
type projectProbe struct {
	*createProbe
	signer  *memberorigintest.Signer
	project projectx.Project
	typed   []string // what the Terminal kind was given
	raises  []initialRaise
	sent    []agents.TurnInput // what the Managed codex was given
}

func newProjectProbe(t *testing.T) *projectProbe {
	t.Helper()
	p := &projectProbe{createProbe: newCreateProbe(t), signer: memberorigintest.Install(t)}
	launchTmuxFn = func(session.Meta, bool) error { return nil }
	prevDeliver := deliverProjectPromptFn
	deliverProjectPromptFn = func(_, text string, by initialRaise) {
		p.typed, p.raises = append(p.typed, text), append(p.raises, by)
	}
	prevCodex, had := managedDrivers["codex"]
	managedDrivers["codex"] = promptProbeDriver{h: promptProbeHandle{sent: &p.sent}}
	t.Cleanup(func() {
		deliverProjectPromptFn = prevDeliver
		if had {
			managedDrivers["codex"] = prevCodex
		} else {
			delete(managedDrivers, "codex")
		}
	})
	var err error
	p.project, err = projectx.Create(context.Background(), projectx.Draft{Name: "Checkout", Instructions: "Test both.",
		Repos: []projectx.RepoRef{{Folder: "app"}}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// signed sends one request of the member through the handler.
func (p *projectProbe) signed(h http.HandlerFunc, body map[string]any) (int, map[string]any) {
	p.t.Helper()
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(http.MethodPost, "/projects/x", bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	p.signer.Sign(r, b)
	rec := httptest.NewRecorder()
	memberorigin.Require(1<<20, h).ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (p *projectProbe) launch(extra map[string]any) session.Meta {
	p.t.Helper()
	body := map[string]any{"kind": "claude", "project_id": p.project.ID, "project_repo": "app"}
	for k, v := range extra {
		body[k] = v
	}
	status, out := p.signed(HandleProjectLaunch, body)
	if status/100 != 2 {
		p.t.Fatalf("launch: %d %v", status, out)
	}
	return p.createdMeta()
}

// upload puts a file where the session's uploads are kept.
func (p *projectProbe) upload(m session.Meta) string {
	p.t.Helper()
	f := filepath.Join(pastedDir(session.UUID(m.Dir, m.Name)), "a.png")
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		p.t.Fatal(err)
	}
	return f
}

func errCode(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func TestLaunchFromAProject(t *testing.T) {
	p := newProjectProbe(t)
	got := make(chan string, 1)
	deliverInitialPromptFn = func(name, text string, _ initialRaise) {
		if q, ok := projectPrompts.Read(name); !ok || q.Attempts != 1 {
			text = "not stored before it was sent"
		}
		got <- text
	}
	m := p.launch(map[string]any{"initial_prompt": "Fix the bug."})
	text := <-got
	if !strings.HasPrefix(text, "[agent-fleet:project id="+p.project.ID+"]") || !strings.Contains(text, "Test both.") || !strings.HasSuffix(text, "\n\nFix the bug.") {
		t.Errorf("the first prompt is %q", text)
	}
	if m.ProjectID != p.project.ID || m.Dir != p.repo || m.InitialPromptState != session.InitialPromptPending {
		t.Errorf("the session is %+v", m)
	}
	if payload, _ := envelopePayload(text); payload != "Fix the bug." {
		t.Errorf("a title is made from %q", payload)
	}
	list, _ := injectionStore.Read(m.Name)
	if len(list) != 1 || list[0].Text != text || !strings.HasPrefix(text, list[0].Block) || list[0].Block == "" {
		t.Errorf("recorded for the mirror: %+v", list)
	}
}

func TestLaunchWithoutABlock(t *testing.T) {
	p := newProjectProbe(t)
	got := make(chan string, 1)
	deliverInitialPromptFn = func(_, text string, _ initialRaise) { got <- text }
	p.launch(map[string]any{"initial_prompt": "/review 12"})
	if text := <-got; text != "/review 12" {
		t.Errorf("a slash command was sent as %q", text)
	}
	p2 := newProjectProbe(t)
	m := p2.launch(nil)
	if _, ok := projectPrompts.Read(m.Name); ok || m.InitialPromptState != "" || m.ProjectID != p2.project.ID {
		t.Errorf("a launch without a task: %+v", m)
	}
}

func TestLaunchRefusals(t *testing.T) {
	p := newProjectProbe(t)
	ok := map[string]any{"kind": "claude", "project_id": p.project.ID, "project_repo": "app"}
	for _, tc := range []struct {
		name  string
		extra map[string]any
		code  string
	}{
		{"another folder", map[string]any{"project_repo": "other"}, "project_repo_not_listed"},
		{"no such project", map[string]any{"project_id": "prj_0000000000000000"}, "project_not_found"},
		{"a shell", map[string]any{"kind": "shell"}, "project_kind_refused"},
		{"another place", map[string]any{"dir": p.repo}, "bad_request"},
		{"another origin", map[string]any{"origin": "session", "origin_session": "parent1"}, "bad_request"},
	} {
		body := map[string]any{}
		for k, v := range ok {
			body[k] = v
		}
		for k, v := range tc.extra {
			body[k] = v
		}
		if status, out := p.signed(HandleProjectLaunch, body); errCode(out) != tc.code {
			t.Errorf("%s: %d %v", tc.name, status, out)
		}
	}
	// The general create, which a session's own request also reaches.
	if rec := p.post(map[string]any{"kind": "claude", "dir": p.repo, "project_id": p.project.ID}, ""); !strings.Contains(rec.Body.String(), "project_launch_only") {
		t.Errorf("the general create: %d %s", rec.Code, rec.Body)
	}
	// Another repository in the folder.
	if err := os.RemoveAll(p.repo); err != nil {
		t.Fatal(err)
	}
	gitInit(t, p.repo)
	if status, out := p.signed(HandleProjectLaunch, ok); errCode(out) != "project_repo_not_usable" {
		t.Errorf("a replaced repository: %d %v", status, out)
	}
	if m := p.createdMeta(); m.Name != "" {
		t.Errorf("a refused launch left %+v", m)
	}
}

func TestDeliverWithFiles(t *testing.T) {
	p := newProjectProbe(t)
	m := p.launch(map[string]any{"initial_prompt": "Look.", "project_files": true})
	w := projectPromptWire(m)
	if w == nil || !w.Waiting || m.InitialPromptState != "" {
		t.Fatalf("before the upload: %+v, %+v", w, m)
	}
	f := p.upload(m)
	req := map[string]any{"session": m.Name, "prompt": w.ID, "files": []string{"/etc/passwd"}}
	if _, out := p.signed(HandleProjectDeliver, req); errCode(out) != "project_prompt_bad_file" {
		t.Errorf("a file that is no upload: %v", out)
	}
	if _, out := p.signed(HandleProjectDeliver, map[string]any{"session": m.Name, "prompt": "pp_other"}); errCode(out) != "project_prompt_not_found" {
		t.Errorf("another prompt's id: %v", out)
	}
	req["files"] = []string{f}
	if status, out := p.signed(HandleProjectDeliver, req); status != http.StatusAccepted || out["state"] != session.InitialPromptPending {
		t.Fatalf("deliver: %d %v", status, out)
	}
	if len(p.typed) != 1 || !strings.Contains(p.typed[0], "Test both.") ||
		!strings.HasSuffix(p.typed[0], "\n\nLook. Open the following file(s) with the Read tool: "+f) {
		t.Fatalf("typed %q", p.typed)
	}

	// A repeat makes no second delivery while the first is on its way, or once it arrived.
	if status, out := p.signed(HandleProjectDeliver, req); status != http.StatusOK || out["state"] != session.InitialPromptPending {
		t.Errorf("repeated while pending: %d %v", status, out)
	}
	// Unknown: only the member's word sends it again, the same text, and says what that risks.
	settleInitialPrompt(m.Name, p.raises[0], session.InitialPromptUnknown)
	if w := projectPromptWire(mustMeta(t, m.Name)); w == nil || w.Waiting {
		t.Errorf("an unknown delivery is shown as %+v", w)
	}
	if _, out := p.signed(HandleProjectDeliver, req); errCode(out) != "project_prompt_sent" {
		t.Errorf("repeated after an unknown outcome: %v", out)
	}
	req["again"], req["files"] = true, nil
	if _, out := p.signed(HandleProjectDeliver, req); errCode(out) != "project_prompt_sent" || len(p.typed) != 1 {
		t.Errorf("sent again without a word on the second copy: %v", out)
	}
	req["mayDuplicate"] = true
	if status, out := p.signed(HandleProjectDeliver, req); status != http.StatusAccepted || out["mayDuplicate"] != true {
		t.Errorf("sent again: %d %v", status, out)
	}
	if len(p.typed) != 2 || p.typed[1] != p.typed[0] {
		t.Fatalf("typed %q", p.typed)
	}
	settleInitialPrompt(m.Name, p.raises[1], session.InitialPromptDelivered)
	if status, out := p.signed(HandleProjectDeliver, req); status != http.StatusOK || out["state"] != session.InitialPromptDelivered || len(p.typed) != 2 {
		t.Errorf("sent after it arrived: %d %v", status, out)
	}
	if w := projectPromptWire(mustMeta(t, m.Name)); w != nil {
		t.Errorf("an arrived prompt is still offered: %+v", w)
	}
}

func TestDeliverToManaged(t *testing.T) {
	p := newProjectProbe(t)
	m := p.launch(map[string]any{"kind": "codex", "driver": "managed", "initial_prompt": "Look.", "project_files": true})
	if len(p.sent) != 0 {
		t.Fatalf("sent before the upload: %+v", p.sent)
	}
	f := p.upload(m)
	req := map[string]any{"session": m.Name, "prompt": projectPromptWire(m).ID, "files": []string{f}}
	if status, out := p.signed(HandleProjectDeliver, req); status != http.StatusOK || out["state"] != session.InitialPromptUnknown {
		t.Fatalf("deliver: %d %v", status, out)
	}
	if len(p.sent) != 1 || !strings.HasSuffix(p.sent[0].Prompt, "\n\nLook.") || len(p.sent[0].Attachments) != 1 || p.sent[0].Attachments[0] != f {
		t.Fatalf("sent %+v", p.sent)
	}
	// Codex logs the picture's tags right after the text it was sent (#7455).
	turns := []transcript.Turn{{Role: "user", Text: p.sent[0].Prompt + `<image name=[Image #1] path="` + f + `"></image>`}}
	tagInjectedTurns(m.Name, turns)
	if !turns[0].Project {
		t.Errorf("the turn with a picture is not marked: %q", turns[0].Text)
	}
}

// Deleting the project before the first delivery drops its text, not the task.
func TestDeliverAfterTheProjectIsDeleted(t *testing.T) {
	p := newProjectProbe(t)
	m := p.launch(map[string]any{"initial_prompt": "Look.", "project_files": true})
	if err := projectx.Delete(context.Background(), p.project.ID, p.project.Revision); err != nil {
		t.Fatal(err)
	}
	f := p.upload(m)
	p.signed(HandleProjectDeliver, map[string]any{"session": m.Name, "prompt": projectPromptWire(m).ID, "files": []string{f}})
	if len(p.typed) != 1 || p.typed[0] != "Look. Open the following file(s) with the Read tool: "+f {
		t.Errorf("typed %q", p.typed)
	}
}

// A launch whose first prompt cannot be stored leaves no session behind.
func TestLaunchNeedsTheStore(t *testing.T) {
	p := newProjectProbe(t)
	dir := filepath.Dir(projectPrompts.Path("x"))
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, out := p.signed(HandleProjectLaunch, map[string]any{"kind": "claude", "project_id": p.project.ID, "project_repo": "app", "initial_prompt": "x"})
	if errCode(out) != "project_prompt_not_stored" {
		t.Errorf("launch: %v", out)
	}
	if m := p.createdMeta(); m.Name != "" {
		t.Errorf("it left %+v", m)
	}
}

// The life cycle of ADR 0158 decision 9: who continues the work keeps the project, and none of
// them gets a second block.
func TestSuccessorsKeepTheProject(t *testing.T) {
	p := newProjectProbe(t)
	src := p.launch(nil)
	if m := forkMeta(src, "fork1", "t", "", ""); m.ProjectID != p.project.ID {
		t.Errorf("a fork has project %q", m.ProjectID)
	}
	var sent string
	done := make(chan struct{})
	deliverInitialPromptFn = func(_, text string, _ initialRaise) { sent = text; close(done) }
	req := moveCreateReq(src, moveRecord{Target: "mv1", Kind: session.KindClaude, File: "/f"})
	rec := httptest.NewRecorder()
	createSession(rec, httptest.NewRequest(http.MethodPost, "/sessions", nil), req)
	if m := mustMeta(t, "mv1"); m.ProjectID != p.project.ID {
		t.Errorf("a move's target has project %q (%d %s)", m.ProjectID, rec.Code, rec.Body)
	}
	<-done
	if strings.Contains(sent, "[agent-fleet:project") {
		t.Errorf("a move's target was sent %q", sent)
	}

	r := httptest.NewRequest(http.MethodPost, "/sessions/"+src.Name+"/recreate", nil)
	r.SetPathValue("name", src.Name)
	rec = httptest.NewRecorder()
	HandleRecreateSession(rec, r)
	var out session.Session
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("recreate: %d %s", rec.Code, rec.Body)
	}
	if m := mustMeta(t, out.Name); out.Name == src.Name || m.ProjectID != p.project.ID || out.ProjectPrompt != nil {
		t.Errorf("a recreated session is %+v", m)
	}
}

// heldHandle keeps every input behind a running turn.
type heldHandle struct{ promptProbeHandle }

func (h heldHandle) SendQueued(in agents.TurnInput) (bool, error) { return true, h.Send(in) }

type heldDriver struct {
	agents.Driver
	h heldHandle
}

func (d heldDriver) Resume(session.Meta) (agents.ThreadHandle, error) { return d.h, nil }

// A held input can still be dropped by a stop, so it is not reported as arrived.
func TestHeldFirstPromptStaysOnOffer(t *testing.T) {
	p := newProjectProbe(t)
	m := p.launch(map[string]any{"kind": "codex", "driver": "managed", "initial_prompt": "Look.", "project_files": true})
	managedDrivers["codex"] = heldDriver{h: heldHandle{promptProbeHandle{sent: &p.sent}}}
	req := map[string]any{"session": m.Name, "prompt": projectPromptWire(m).ID, "files": []string{p.upload(m)}}
	if status, out := p.signed(HandleProjectDeliver, req); status != http.StatusOK || out["held"] != true || out["state"] != session.InitialPromptUnknown {
		t.Fatalf("deliver: %d %v", status, out)
	}
	if projectPromptWire(mustMeta(t, m.Name)) == nil {
		t.Error("a held prompt is no longer offered")
	}
	req["again"], req["mayDuplicate"] = true, true
	if status, out := p.signed(HandleProjectDeliver, req); status != http.StatusOK || out["mayDuplicate"] != true || len(p.sent) != 2 {
		t.Errorf("sent again: %d %v, %d inputs", status, out, len(p.sent))
	}
	if len(p.sent) == 2 && p.sent[0].ClientMessageID == p.sent[1].ClientMessageID {
		t.Error("the driver would take the second one for a repeat of the first")
	}
}

// The stop that was asked for with the launch is for the turn of this very prompt.
func TestDeferredPromptKeepsTheStop(t *testing.T) {
	p := newProjectProbe(t)
	m := p.launch(map[string]any{"kind": "codex", "driver": "managed", "initial_prompt": "Look.", "project_files": true, "stop_after_turn": true})
	if m.StopAfterTurnAt == "" {
		t.Fatal("the launch armed no stop")
	}
	p.signed(HandleProjectDeliver, map[string]any{"session": m.Name, "prompt": projectPromptWire(m).ID, "files": []string{p.upload(m)}})
	if len(p.sent) != 1 || mustMeta(t, m.Name).StopAfterTurnAt == "" {
		t.Errorf("after %d inputs the stop is %q", len(p.sent), mustMeta(t, m.Name).StopAfterTurnAt)
	}
	// One arrow in the session graph, with the task and not the block.
	files, _ := filepath.Glob(filepath.Join(paths.AgentStateDir(), "fleet-graph", "activity-*.jsonl"))
	var graph string
	for _, f := range files {
		b, _ := os.ReadFile(f)
		graph += string(b)
	}
	if strings.Count(graph, "Look.") != 1 || strings.Contains(graph, "agent-fleet:project") {
		t.Errorf("the session graph holds %s", graph)
	}
}

func TestNothingToDeliver(t *testing.T) {
	p := newProjectProbe(t)
	m := p.launch(map[string]any{"project_files": true})
	req := map[string]any{"session": m.Name, "prompt": projectPromptWire(m).ID}
	if _, out := p.signed(HandleProjectDeliver, req); errCode(out) != "empty_prompt" || len(p.typed) != 0 {
		t.Errorf("no task and no file: %v, typed %q", out, p.typed)
	}
	req["files"] = []string{p.upload(m)} // and it can still be sent once there is one
	if status, _ := p.signed(HandleProjectDeliver, req); status != http.StatusAccepted || len(p.typed) != 1 {
		t.Errorf("with a file: %d, typed %q", status, p.typed)
	}
}

// The repository is checked again around the start: the checks of the other ones, or a worktree,
// take long enough for it to be replaced.
func TestLaunchChecksTheRepositoryAgain(t *testing.T) {
	for _, when := range []string{"before the start", "during the start"} {
		p := newProjectProbe(t)
		replace := func() {
			if err := os.RemoveAll(p.repo); err != nil {
				t.Fatal(err)
			}
			gitInit(t, p.repo)
		}
		started := false
		launchTmuxFn = func(session.Meta, bool) error {
			started = true
			replace()
			return nil
		}
		launch, err := projectx.ForLaunch(context.Background(), p.project.ID, "app")
		if err != nil || !launch.Still() {
			t.Fatalf("the linked repository: %v", err)
		}
		if when == "before the start" {
			replace()
		}
		rec := httptest.NewRecorder()
		createSession(rec, httptest.NewRequest(http.MethodPost, "/projects/launch", nil),
			CreateReq{Kind: session.KindClaude, Dir: launch.Dir, ProjectID: p.project.ID, projectID: p.project.ID, projectStill: launch.Still})
		if !strings.Contains(rec.Body.String(), "project_repo_not_usable") || started != (when == "during the start") {
			t.Errorf("%s: %d %s, started %v", when, rec.Code, rec.Body, started)
		}
		if m := p.createdMeta(); m.Name != "" {
			t.Errorf("%s: it left %+v", when, m)
		}
	}
}

// An accepted prompt can still be dropped or refused by the runtime, so it stays on offer until a
// runtime has it, held behind a turn or not.
func TestManagedPromptArrivesWithTheRuntime(t *testing.T) {
	prev := agents.OnInputTaken
	WireProjectPrompts()
	t.Cleanup(func() { agents.OnInputTaken = prev })
	for name, files := range map[string]bool{"inline": false, "with files": true} {
		t.Run(name, func(t *testing.T) {
			p := newProjectProbe(t)
			m := p.launch(map[string]any{"kind": "codex", "driver": "managed", "initial_prompt": "Look.", "project_files": files})
			req := map[string]any{"session": m.Name, "prompt": projectPromptWire(m).ID}
			if files {
				req["files"] = []string{p.upload(m)}
				p.signed(HandleProjectDeliver, req)
			}
			if len(p.sent) != 1 || p.sent[0].ClientMessageID == "" {
				t.Fatalf("sent %+v", p.sent)
			}
			sid := session.UUID(m.Dir, m.Name)
			agents.MarkTurnStartRun(sid, p.sent[0]) // some drivers mark it before the input goes out
			noteProjectPromptTaken(m.Name, "pp_0000000000000000_1")
			noteProjectPromptTaken(m.Name, projectPromptWire(m).ID+"_2") // no such attempt
			noteProjectPromptTaken("other", p.sent[0].ClientMessageID)   // another session's input
			if w := projectPromptWire(mustMeta(t, m.Name)); w == nil || w.Waiting || mustMeta(t, m.Name).InitialPromptState != session.InitialPromptUnknown {
				t.Fatalf("before the runtime has it: %+v", w)
			}
			agents.NoteInputTaken(m.Name, p.sent[0])
			for end := time.Now().Add(5 * time.Second); projectPromptWire(mustMeta(t, m.Name)) != nil; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("still on offer after the runtime took it")
				}
			}
			req["again"] = true
			if code, out := p.signed(HandleProjectDeliver, req); code != http.StatusOK || out["state"] != session.InitialPromptDelivered || len(p.sent) != 1 {
				t.Errorf("sent again: %d %v, %d inputs", code, out, len(p.sent))
			}
		})
	}
}

// The directory can stay while its .git names other data, which no id tells apart when neither
// could be marked.
func TestLaunchSeesReplacedMetadata(t *testing.T) {
	p := newProjectProbe(t)
	launch, err := projectx.ForLaunch(context.Background(), p.project.ID, "app")
	if err != nil || !launch.Still() {
		t.Fatalf("the linked repository: %v", err)
	}
	id, err := os.ReadFile(filepath.Join(p.repo, ".git", "agent-fleet-working-copy-id"))
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "other")
	gitInit(t, other)
	// The same id on both sides stands for the case where neither has one.
	if err := os.WriteFile(filepath.Join(other, ".git", "agent-fleet-working-copy-id"), id, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(p.repo, ".git"), filepath.Join(t.TempDir(), "was")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.repo, ".git"), []byte("gitdir: "+filepath.Join(other, ".git")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if launch.Still() {
		t.Error("other version control data in the same directory passed")
	}
}

// A delivery that loses the race with a delete must not store the prompt again: nothing would
// remove it.
func TestNoPromptIsStoredForADeletedSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	prev, raised, err := raiseProjectPrompt("sgone01", projectPrompt{ID: "pp_1", Task: "x", Attempts: 1}, "", false, false)
	if prev != metaGone || raised != 0 || err != nil {
		t.Fatalf("raise = %q, %v, %v", prev, raised, err)
	}
	if _, ok := projectPrompts.Read("sgone01"); ok {
		t.Fatal("the prompt of a deleted session was stored")
	}
}

// Another input to the session (a route switch's carry-on) that arrives says nothing about the
// first prompt: the task stays on offer and in the trash.
func TestAnotherInputDoesNotSettleTheProjectPrompt(t *testing.T) {
	for name, c := range map[string]struct {
		state    string
		attempts int
	}{
		"oc_prompt_waiting": {"", 0},
		"oc_prompt_unknown": {session.InitialPromptUnknown, 1},
		"oc_prompt_failed":  {session.InitialPromptFailed, 1},
	} {
		t.Run(name, func(t *testing.T) {
			_, m, _, db := ocSession(t, name)
			prev := initialNudgePause
			t.Cleanup(func() { initialNudgePause = prev })
			t.Cleanup(WaitInitialDeliveries)
			UpdateSessionMeta(m.Name, func(m *session.Meta) bool {
				m.ProjectID, m.InitialPromptState = "prj_1", c.state
				return true
			})
			if err := projectPrompts.Write(m.Name, projectPrompt{ID: "pp_1", Project: "prj_1", Task: "first task", Attempts: c.attempts}); err != nil {
				t.Fatal(err)
			}
			typed := false
			initialNudgePause = func() { typed = true; ocAccept(t, db, m.CWD(), "carry on") }
			if rec := postInput(t, m.Name, `{"prompt":"carry on","when_ready":true}`); rec.Code != http.StatusAccepted {
				t.Fatalf("status = %d", rec.Code)
			}
			WaitInitialDeliveries()
			if !typed {
				t.Fatal("the input was not typed")
			}
			now := mustMeta(t, m.Name)
			if now.InitialPromptState != c.state || projectPromptWire(now) == nil {
				t.Errorf("state = %q, offered %+v", now.InitialPromptState, projectPromptWire(now))
			}
			if _, data, err := UndeliveredProjectPrompt(now); data == nil || err != nil {
				t.Errorf("the trash would drop the task: %v", err)
			}
		})
	}
}

// A first prompt of files alone is the block and the files. The block alone is a quote.
func TestAQuotedBlockIsNotAPromptOfFiles(t *testing.T) {
	isolateAgentState(t)
	publishSession(t, "sfiles1")
	m, _ := session.ReadMeta("sfiles1")
	m.Kind, m.InitialPromptState = session.KindCodex, session.InitialPromptDelivered
	session.WriteMeta(m)
	stored := projectPrompt{Block: "# Project", Files: []string{"/x/a.txt"}, Attempts: 1}
	if err := projectPrompts.Write(m.Name, stored); err != nil {
		t.Fatal(err)
	}
	turns := []transcript.Turn{
		{Role: "user", Text: stored.prompt(m.Kind, false)},
		{Role: "user", Text: stored.prompt(m.Kind, true) + "\n\n添付ファイル:\n/x/a.txt"},
		{Role: "user", Text: stored.prompt(m.Kind, true)},
	}
	if tagInjectedTurns(m.Name, turns); !turns[0].Project || !turns[1].Project || turns[2].Project {
		t.Errorf("marked %v, %v, %v", turns[0].Project, turns[1].Project, turns[2].Project)
	}
}

// Only the turn the Agent put the project's text into is marked. The same text in the member's
// own message is a quote.
func TestTheProjectTurnIsMarked(t *testing.T) {
	p := newProjectProbe(t)
	m := p.launch(map[string]any{"initial_prompt": "Look."})
	stored, ok := projectPrompts.Read(m.Name)
	if !ok || stored.Block == "" {
		t.Fatalf("stored %+v", stored)
	}
	sent := stored.prompt(m.Kind, false)
	turns := []transcript.Turn{{Role: "user", Text: sent}, {Role: "user", Text: stored.Block + "\n\nWhat does this mean?"}}
	tagInjectedTurns(m.Name, turns)
	if !turns[0].Project || turns[1].Project {
		t.Errorf("marked %v, %v", turns[0].Project, turns[1].Project)
	}

	// A fork holds a copy of the turn under its own name.
	recordInjection(m.Name, "from the operator", TurnSourceOperator)
	publishSession(t, "sfork01")
	copyProjectInjection(m.Name, "sfork01")
	turns = []transcript.Turn{{Role: "user", Text: sent}, {Role: "user", Text: "from the operator"}}
	tagInjectedTurns("sfork01", turns)
	if !turns[0].Project || turns[1].Source != "" {
		t.Errorf("the fork's turns: %+v", turns)
	}

	// Without its record the stored prompt is matched, in the form it had when it was sent.
	stored.Files = []string{"/x/a.png"}
	if err := projectPrompts.Write(m.Name, stored); err != nil {
		t.Fatal(err)
	}
	_ = injectionStore.Delete(m.Name)
	turns = []transcript.Turn{{Role: "user", Text: stored.prompt(m.Kind, false)}, {Role: "user", Text: stored.prompt(m.Kind, true)}}
	if tagInjectedTurns(m.Name, turns); !turns[0].Project || !turns[1].Project {
		t.Errorf("marked %v, %v", turns[0].Project, turns[1].Project)
	}
	// One that was never sent is nobody's turn.
	stored.Attempts = 0
	_ = projectPrompts.Write(m.Name, stored)
	turns[0].Project = false
	if tagInjectedTurns(m.Name, turns[:1]); turns[0].Project {
		t.Error("a prompt that was not sent marks a turn")
	}
}
