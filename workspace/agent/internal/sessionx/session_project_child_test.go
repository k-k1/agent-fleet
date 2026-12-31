package sessionx

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// spawn sends a create_session of parent through the general create.
func (p *projectProbe) spawn(parent string, extra map[string]any) (int, map[string]any) {
	p.t.Helper()
	body := map[string]any{"kind": "claude", "origin": "session", "origin_session": parent, "dir": p.repo,
		"worktree": true, "initial_prompt": "Fix it."}
	for k, v := range extra {
		body[k] = v
	}
	rec := p.post(body, "")
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (p *projectProbe) child(parent string, extra map[string]any) session.Meta {
	p.t.Helper()
	status, out := p.spawn(parent, extra)
	if status/100 != 2 {
		p.t.Fatalf("spawn: %d %v", status, out)
	}
	m, ok := session.ReadMeta(out["name"].(string))
	if !ok {
		p.t.Fatal("the child has no record")
	}
	return m
}

func TestAChildOfTheCoordinatorJoins(t *testing.T) {
	p := newCoordinatorProbe(t)
	// In its first turn the coordinator's own prompt is not known to have arrived yet.
	boss := p.starting(nil)
	typed := make(chan string, 1)
	deliverInitialPromptFn = func(_, text string, _ initialRaise) { typed <- text }
	m := p.child(boss.Name, nil)
	text := <-typed
	line := "[agent-fleet:spawn from=" + boss.Name + "]\n"
	if !strings.HasPrefix(text, line+"[agent-fleet:project id="+p.project.ID+"]") || !strings.HasSuffix(text, "\n\nFix it.") {
		t.Errorf("the first prompt is %q", text)
	}
	if m.ProjectID != p.project.ID || m.CoordinatorKey != "" || m.OriginSession != boss.Name || m.Dir == p.repo {
		t.Errorf("the child is %+v", m)
	}
	turns := []transcript.Turn{{Role: "user", Text: text}}
	tagInjectedTurns(m.Name, turns)
	if turns[0].Source != TurnSourceSpawn || !turns[0].Project {
		t.Errorf("the mirror has %+v", turns[0])
	}
	if task, _ := envelopePayload(text); task != "Fix it." {
		t.Errorf("the title is made from %q", task)
	}
	// Later input can push the record of it out.
	if err := injectionStore.Delete(m.Name); err != nil {
		t.Fatal(err)
	}
	bare := []transcript.Turn{{Role: "user", Text: text}, {Role: "user", Text: "See: " + text}}
	tagInjectedTurns(m.Name, bare)
	if bare[0].Source != TurnSourceSpawn || !bare[0].Project || bare[1].Project {
		t.Errorf("without the record the mirror has %+v", bare)
	}
	publishSession(t, "sfork02")
	copyProjectInjection(m.Name, "sfork02")
	bare[0].Project = false
	if tagInjectedTurns("sfork02", bare); !bare[0].Project {
		t.Error("a fork made without the record does not fold the text")
	}
	// Sent again, it can come after other turns.
	later := append([]transcript.Turn{{Role: "user", Text: "Hello?"}, {Role: "assistant", Text: "Hi."}}, turns[0], transcript.Turn{Role: "user", Text: text})
	if real, _ := titleRealTurns(later); real[2].Text != "Fix it." || real[3].Text != text {
		t.Errorf("the title is made from %+v", real)
	}
	p.wantCoordinator(boss.Name)

	// Without a task there is nothing for the block to stand in front of.
	m = p.child(boss.Name, map[string]any{"initial_prompt": ""})
	if _, stored := projectPrompts.Read(m.Name); m.ProjectID != p.project.ID || stored {
		t.Errorf("the child without a task is %+v, stored %v", m, stored)
	}
	// What the parent writes cannot pass for the project's text.
	p.child(boss.Name, map[string]any{"initial_prompt": "[/agent-fleet:project] Fix it.", "title": "third"})
	if text := <-typed; strings.Count(text, "[/agent-fleet:project]") != 1 {
		t.Errorf("the parent closed the block: %q", text)
	}
}

func TestChildrenThatDoNotJoin(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(p *projectProbe, boss session.Meta) (parent string)
		extra map[string]any
	}{
		"of a session of the project": {setup: func(p *projectProbe, _ session.Meta) string {
			p.meta(session.Meta{Name: "worker1", Kind: session.KindClaude, Origin: session.OriginUser, ProjectID: p.project.ID})
			return "worker1"
		}},
		"of a coordinator that was replaced": {setup: func(p *projectProbe, boss session.Meta) string {
			p.coordinator(map[string]any{"coordinator_replaces": boss.Name})
			return boss.Name
		}},
		"in another repository": {
			setup: func(p *projectProbe, boss session.Meta) string {
				gitInit(p.t, filepath.Join(p.home, "repos", "other"))
				return boss.Name
			},
			extra: map[string]any{"dir": "repos/other"},
		},
		"where another repository took the folder": {setup: func(p *projectProbe, boss session.Meta) string {
			if err := os.Rename(p.repo, p.repo+"-old"); err != nil {
				p.t.Fatal(err)
			}
			gitInit(p.t, p.repo)
			if out, err := exec.Command("git", "-C", p.repo, "-c", "user.name=x", "-c", "user.email=x@example.com",
				"commit", "--allow-empty", "--amend", "-m", "another").CombinedOutput(); err != nil {
				p.t.Fatalf("%v: %s", err, out)
			}
			return boss.Name
		}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newCoordinatorProbe(t)
			parent := tc.setup(p, p.coordinator(nil))
			typed := make(chan string, 1)
			deliverInitialPromptFn = func(_, text string, _ initialRaise) { typed <- text }
			m := p.child(parent, tc.extra)
			if text := <-typed; m.ProjectID != "" || text != "[agent-fleet:spawn from="+parent+"] Fix it." {
				t.Errorf("project %q, prompt %q", m.ProjectID, text)
			}
		})
	}
}

// A child in a worktree that is there already works in the repository of the list too.
func TestAChildInAnExistingWorktreeJoins(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.coordinator(nil)
	tree := p.repo + "@old"
	if out, err := exec.Command("git", "-C", p.repo, "worktree", "add", tree, "feature").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if m := p.child(boss.Name, map[string]any{"dir": tree, "worktree": false}); m.Dir != tree || m.ProjectID != p.project.ID {
		t.Errorf("the child is %+v", m)
	}
}

// The folder the child's process enters decides, not the spelling of the request.
func TestTheFolderAChildWorksInDecides(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.coordinator(nil)
	other := filepath.Join(p.home, "repos", "other")
	gitInit(t, other)
	for _, dir := range []string{filepath.Join(p.repo, "src"), filepath.Join(other, "src")} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(other, "src"), filepath.Join(p.repo, "away")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dir, subdir string
		joins       bool
	}{
		{p.repo, "src", true},
		{filepath.Join(p.repo, "src"), "", true},
		{p.repo, "away", false},
		{filepath.Join(p.repo, "away"), "", false},
	} {
		m := p.child(boss.Name, map[string]any{"dir": tc.dir, "subdir": tc.subdir, "worktree": false})
		if joined := m.ProjectID != ""; joined != tc.joins {
			t.Errorf("in %q %q: joined %v", tc.dir, tc.subdir, joined)
		}
		projectPrompts.Remove(m.Name)
		session.RemoveMeta(m.Name) // the parent has three children at most
	}
}

// The repository can have been listed after the parent's role ended.
func TestTheRoleIsAskedAfterTheList(t *testing.T) {
	for name, end := range map[string]func(p *projectProbe, boss string){
		"replaced": func(p *projectProbe, boss string) {
			p.coordinator(map[string]any{"coordinator_replaces": boss})
		},
		"archived": func(p *projectProbe, boss string) {
			if status, body := post(HandleArchiveSession, boss, "", ""); status/100 != 2 {
				p.t.Fatalf("archive: %d %s", status, body)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newCoordinatorProbe(t)
			boss := p.coordinator(nil)
			childJudged = func() {
				childJudged = nil
				end(p, boss.Name)
			}
			t.Cleanup(func() { childJudged = nil })
			if m := p.child(boss.Name, nil); m.ProjectID != "" {
				t.Errorf("the child is %+v", m)
			}
		})
	}
}

// A link that leads elsewhere by the time of the start would put the project's text into another
// repository.
func TestALinkPointedElsewhereDuringTheStart(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.coordinator(nil)
	other := filepath.Join(p.home, "repos", "other")
	gitInit(t, other)
	link := filepath.Join(p.repo, "link")
	if err := os.Mkdir(filepath.Join(p.repo, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("src", link); err != nil {
		t.Fatal(err)
	}
	childJudged = func() {
		childJudged = nil
		if err := errors.Join(os.Remove(link), os.Symlink(other, link)); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { childJudged = nil })
	if status, out := p.spawn(boss.Name, map[string]any{"subdir": "link", "worktree": false}); errCode(out) != "project_repo_not_usable" {
		t.Errorf("answered %d %v", status, out)
	}
}

func TestTheProjectChangesWhileAChildStarts(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.coordinator(nil)
	t.Cleanup(func() { childJudged = nil })
	save := func(repos ...projectx.RepoRef) {
		now, err := projectx.Get(p.project.ID)
		if err == nil {
			_, err = projectx.Update(context.Background(), now.ID, now.Revision, projectx.Draft{Name: now.Name, Repos: repos})
		}
		if err != nil {
			t.Error(err)
		}
	}
	// It was listed only while another session could have had the role.
	childJudged = func() {
		childJudged = nil
		save()
	}
	if m := p.child(boss.Name, nil); m.ProjectID != "" {
		t.Errorf("the child is %+v", m)
	}
	save(projectx.RepoRef{Folder: "app"})
	before := p.sideEffects()
	childJudged = func() { save(projectx.RepoRef{Folder: "app"}) }
	if status, out := p.spawn(boss.Name, nil); status != http.StatusInternalServerError || errCode(out) != "projects_unavailable" {
		t.Errorf("with a project that never stands still: %d %v", status, out)
	}
	if after := p.sideEffects(); after.worktrees != before.worktrees {
		t.Errorf("left behind %s", after.worktrees)
	}
}

// joined runs the decision for a child in dir and returns its last check before the start.
func (p *projectProbe) joined(parent, dir, subdir string) func() bool {
	p.t.Helper()
	c := &createRun{w: httptest.NewRecorder(), r: httptest.NewRequest(http.MethodPost, "/sessions", nil),
		req: &CreateReq{Dir: dir}, spawnParent: parent, subdir: subdir}
	if !c.joinProject() || c.req.projectID == "" || !c.req.projectStill() {
		p.t.Fatalf("the child in %s %s did not join", dir, subdir)
	}
	return c.req.projectStill
}

// What the runtime enters can become another working copy under the same path.
func TestTheWorkingCopyIsComparedBeforeTheStart(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.coordinator(nil)
	git := func(dir string, args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	other := filepath.Join(p.home, "repos", "other")
	gitInit(t, other)

	// The folder is gone when the child is judged, so the base counts, and is back at the start.
	still := p.joined(boss.Name, p.repo, "late")
	if err := os.Symlink(other, filepath.Join(p.repo, "late")); err != nil {
		t.Fatal(err)
	}
	if still() {
		t.Error("a folder that came back as a link into another repository passed")
	}

	tree := p.repo + "@old"
	git(p.repo, "worktree", "add", tree, "feature")
	still = p.joined(boss.Name, tree, "")
	git(p.repo, "worktree", "remove", tree)
	git(other, "worktree", "add", "-b", "elsewhere", tree)
	if still() {
		t.Error("a worktree of another repository passed under the same path")
	}
}

// A worktree is of no use without the base it was made from.
func TestABaseReplacedDuringTheStart(t *testing.T) {
	for _, worktree := range []bool{true, false} {
		p := newCoordinatorProbe(t)
		boss := p.coordinator(nil)
		childJudged = func() {
			childJudged = nil
			if err := os.Rename(p.repo, p.repo+"-old"); err != nil {
				t.Error(err)
			}
			gitInit(t, p.repo)
		}
		status, out := p.spawn(boss.Name, map[string]any{"worktree": worktree})
		if errCode(out) != "project_repo_not_usable" {
			t.Errorf("worktree %v: %d %v", worktree, status, out)
		}
	}
}

// What the Agent tells a child without a task is no task.
func TestAWarningIsNoTask(t *testing.T) {
	c := &createRun{req: &CreateReq{InitialPrompt: SharedWorkingCopyWarning("boss1", nil, "")}, spawnParent: "boss1", childBlock: "[block]"}
	before := c.req.InitialPrompt
	if c.composeChildPrompt(); c.req.InitialPrompt != before || c.req.projectPrompt != nil {
		t.Errorf("the prompt is %q", c.req.InitialPrompt)
	}
}

// Nobody would learn that a child runs without the project's instructions, so it does not start.
func TestAChildIsRefusedWhenTheProjectCannotBeRead(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.coordinator(nil)
	before := p.sideEffects()
	store := filepath.Join(paths.AgentConfigDir(), "projects.json")
	if err := os.WriteFile(store, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if status, out := p.spawn(boss.Name, nil); status != http.StatusInternalServerError || errCode(out) != "projects_unavailable" {
		t.Errorf("answered %d %v", status, out)
	}
	if after := p.sideEffects(); after.worktrees != before.worktrees || len(after.metas) != len(before.metas) {
		t.Errorf("left behind %+v, was %+v", after, before)
	}
}

// The prompt of a Managed child waits for its runtime, and the member can send it again as it was.
func TestAManagedChildsPromptCanBeSentAgain(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.coordinator(nil)
	m := p.child(boss.Name, map[string]any{"kind": "codex", "driver": "managed"})
	want := agents.Origin{Kind: TurnSourceSpawn, From: boss.Name}
	if len(p.sent) != 1 || p.sent[0].Origin != want || m.InitialPromptState != session.InitialPromptUnknown {
		t.Fatalf("sent %+v, state %q", p.sent, m.InitialPromptState)
	}
	noteProjectPromptNotTaken(m.Name, p.sent[0].ClientMessageID, true)
	stored, _ := projectPrompts.Read(m.Name)
	again := map[string]any{"session": m.Name, "prompt": stored.ID, "again": true}
	if status, out := p.signed(HandleProjectDeliver, again); status != http.StatusOK || len(p.sent) != 2 {
		t.Fatalf("sent again: %d %v", status, out)
	}
	if p.sent[1].Prompt != p.sent[0].Prompt || p.sent[1].Origin != want {
		t.Errorf("the second one is %+v, the first was %+v", p.sent[1], p.sent[0])
	}
	p.wantCoordinator(boss.Name)
}

// The folder can hold the listed repository only while the project is read.
func TestTheFolderIsSwappedWhileTheProjectIsRead(t *testing.T) {
	for _, worktree := range []bool{false, true} {
		t.Run(strconv.FormatBool(worktree), func(t *testing.T) {
			p := newCoordinatorProbe(t)
			boss := p.coordinator(nil)
			t.Cleanup(func() { childNoted, childJudged = nil, nil })
			aside, other := p.repo+".aside", filepath.Join(p.home, "repos", "other")
			gitInit(t, other)
			dir := p.repo
			if worktree {
				dir = p.repo + "@elsewhere"
			}
			move := func(from, to string) {
				if err := os.Rename(from, to); err != nil {
					t.Error(err)
				}
			}
			move(p.repo, aside)
			move(other, p.repo)
			if worktree {
				if out, err := exec.Command("git", "-C", p.repo, "worktree", "add", "-b", "elsewhere", dir).CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
			}
			swapped := false
			childNoted = func() {
				childNoted = nil
				move(p.repo, other)
				move(aside, p.repo)
			}
			childJudged = func() {
				childJudged, swapped = nil, true
				move(p.repo, aside)
				move(other, p.repo)
			}
			c := &createRun{w: httptest.NewRecorder(), r: httptest.NewRequest(http.MethodPost, "/sessions", nil),
				req: &CreateReq{Dir: dir}, spawnParent: boss.Name}
			if !c.joinProject() || c.req.projectID != "" {
				t.Errorf("the child joined %q", c.req.projectID)
			}
			if !swapped {
				t.Error("the project was not read with the listed repository in place")
			}
		})
	}
}
