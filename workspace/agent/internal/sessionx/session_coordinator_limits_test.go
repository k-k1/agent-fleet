package sessionx

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// A coordinator launched with no task gets the role in the block and the Agent's own opening; a
// working session of the project gets neither.
func TestACoordinatorIsGivenItsRole(t *testing.T) {
	p := newCoordinatorProbe(t)
	status, out := p.coordinate(map[string]any{"initial_prompt": ""})
	if status/100 != 2 {
		t.Fatalf("launch: %d %v", status, out)
	}
	name := out["name"].(string)
	stored, ok := projectPrompts.Read(name)
	if !ok {
		t.Fatal("no stored prompt")
	}
	if stored.Task != projectx.CoordinatorOpening || stored.memberTask() != "" {
		t.Errorf("task %q, the member's %q", stored.Task, stored.memberTask())
	}
	if !strings.Contains(stored.Block, "you do not implement") {
		t.Errorf("the block has no role: %q", stored.Block)
	}
	if strings.Contains(stored.Block, projectx.CoordinatorOpening) {
		t.Error("the opening is in the block, which is presented again after a compaction")
	}
	appointing.Delete(name)
	again, err := blockAfterCompaction(name)
	if err != nil || again != stored.Block {
		t.Errorf("after a compaction: %q, %v", again, err)
	}

	// A coordinator from before the role existed gets it at its next compaction.
	old := stored
	old.Block = projectx.Block(p.project, nil)
	if err := projectPrompts.Write(name, old); err != nil {
		t.Fatal(err)
	}
	if again, err = blockAfterCompaction(name); err != nil || !strings.Contains(again, "you do not implement") {
		t.Errorf("an old block is presented as %q, %v", again, err)
	}

	m := p.launch(map[string]any{"initial_prompt": "Fix it."})
	if w, _ := projectPrompts.Read(m.Name); strings.Contains(w.Block, "you do not implement") {
		t.Errorf("a working session has the role: %q", w.Block)
	}
}

// A task a Console from before the change sends still reaches the coordinator, behind the role.
func TestACoordinatorKeepsATaskItIsSent(t *testing.T) {
	p := newCoordinatorProbe(t)
	m := p.starting(nil)
	stored, _ := projectPrompts.Read(m.Name)
	if stored.Task != "Plan it." || stored.memberTask() != "Plan it." || !strings.Contains(stored.Block, "you do not implement") {
		t.Errorf("stored %+v", stored)
	}
}

func TestWhereACoordinatorStartsAChild(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.coordinator(nil)
	other := filepath.Join(p.home, "repos", "other")
	gitInit(t, other)
	tree := p.repo + "@old"
	if out, err := exec.Command("git", "-C", p.repo, "worktree", "add", tree, "feature").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for name, extra := range map[string]map[string]any{
		"an unlisted repository":            {"dir": other},
		"the repository's own copy":         {"worktree": false},
		"an existing worktree":              {"dir": tree, "worktree": false},
		"its own folder":                    {"dir": boss.Dir, "worktree": false, "allow_shared_working_copy": true},
		"a copy no child of it is in":       {"dir": tree, "worktree": false, "allow_shared_working_copy": true},
		"home":                              {"dir": "", "worktree": false},
		"a space":                           {"dir": "", "worktree": false, "space": map[string]any{"name": "x"}},
		"a clone":                           {"dir": "", "worktree": false, "remote_url": "https://example.com/a.git"},
		"where another repo took its place": {"dir": "repos/gone"},
	} {
		before := p.sideEffects()
		status, out := p.spawn(boss.Name, extra)
		if status != http.StatusConflict || errCode(out) != "coordinator_child_place" {
			t.Errorf("%s: %d %v", name, status, out)
			continue
		}
		msg, _ := out["error"].(map[string]any)["message"].(string)
		if !strings.Contains(msg, p.repo) || !strings.Contains(msg, "worktree") {
			t.Errorf("%s: the refusal does not say what to do instead: %s", name, msg)
		}
		if after := p.sideEffects(); !reflect.DeepEqual(after, before) {
			t.Errorf("%s: left behind %+v", name, after)
		}
	}

	// A new worktree of a listed repository, from its base or from one of its worktrees.
	first := p.child(boss.Name, nil)
	if first.Dir == p.repo || first.ProjectID != p.project.ID {
		t.Errorf("the child is %+v", first)
	}
	if m := p.child(boss.Name, map[string]any{"dir": tree, "initial_prompt": "Another."}); m.ProjectID != p.project.ID {
		t.Errorf("from a worktree: %+v", m)
	}
	// A reviewer in the copy of a child it started.
	if m := p.child(boss.Name, map[string]any{"dir": first.Dir, "worktree": false, "allow_shared_working_copy": true,
		"initial_prompt": "Review."}); m.Dir != first.Dir {
		t.Errorf("the reviewer is %+v", m)
	}
}

// The limits are the role's: they end with it and reach nobody else.
func TestTheLimitsEndWithTheRole(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.coordinator(nil)
	p.meta(session.Meta{Name: "worker1", Kind: session.KindClaude, Origin: session.OriginUser, ProjectID: p.project.ID})
	other := filepath.Join(p.home, "repos", "other")
	gitInit(t, other)
	if status, out := p.spawn("worker1", map[string]any{"dir": other, "worktree": false}); status/100 != 2 {
		t.Errorf("a working session of the project: %d %v", status, out)
	}
	p.coordinator(map[string]any{"coordinator_replaces": boss.Name})
	if status, out := p.spawn(boss.Name, map[string]any{"dir": p.repo, "worktree": false}); status/100 != 2 {
		t.Errorf("a coordinator that was replaced: %d %v", status, out)
	}
}

// SVN has no worktree: there the listed working copy itself, under the ordinary rule.
func TestACoordinatorsChildInAListedSVNCopy(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.coordinator(nil)
	dir := filepath.Join(p.home, "repos", "app")
	if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, ".svn"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &createRun{w: httptest.NewRecorder(), req: &CreateReq{Dir: dir}, spawnParent: boss.Name}
	if !c.checkCoordinatorChild() {
		t.Errorf("refused: %s", c.w.(*httptest.ResponseRecorder).Body)
	}
}

func TestTheGuardRefusesRepositoryFiles(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.coordinator(nil)
	// The tests' folders are under the real temporary ones.
	scratch := filepath.Join(p.home, "scratch")
	prev := guardTempRoots
	guardTempRoots = func() []string { return []string{scratch} }
	t.Cleanup(func() { guardTempRoots = prev })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{filepath.Join(p.repo, "src"), scratch, boss.Dir} {
		must(os.MkdirAll(d, 0o755))
	}
	must(os.Symlink(p.repo, filepath.Join(boss.Dir, "app")))
	must(os.Symlink(filepath.Join(p.repo, "src"), filepath.Join(scratch, "deep")))
	must(os.Symlink(filepath.Join(p.repo, "src", "new.go"), filepath.Join(boss.Dir, "dangling")))
	must(os.Symlink(boss.Dir, filepath.Join(p.repo, "out")))

	deny := func(input map[string]any, cwd string) string {
		t.Helper()
		in, err := json.Marshal(map[string]any{"cwd": cwd, "tool_name": "Write", "tool_input": input})
		must(err)
		var out bytes.Buffer
		projectGuard([]string{boss.Name}, bytes.NewReader(in), &out)
		return out.String()
	}
	file := func(path string) map[string]any { return map[string]any{"file_path": path} }
	for name, path := range map[string]string{
		"a file of the repository":   filepath.Join(p.repo, "f"),
		"a new file in a new folder": filepath.Join(p.repo, "a", "b"),
		"through a link":             filepath.Join(boss.Dir, "app", "f"),
		"a link to a file not there": filepath.Join(boss.Dir, "dangling"),
		".. after a link":            scratch + "/deep/../f",
		".. read first":              p.repo + "/out/../f",
		"from a temporary folder":    filepath.Join(scratch, "deep", "x"),
		"its git folder":             filepath.Join(p.repo, ".git", "config"),
		"relative":                   "app/f",
	} {
		if got := deny(file(path), boss.Dir); !strings.Contains(got, `"permissionDecision":"deny"`) {
			t.Errorf("%s (%s): allowed: %q", name, path, got)
		}
	}
	if got := deny(map[string]any{"notebook_path": filepath.Join(p.repo, "n.ipynb")}, boss.Dir); got == "" {
		t.Error("a notebook of the repository was allowed")
	}
	for name, path := range map[string]string{
		"its own folder":  filepath.Join(boss.Dir, "notes.md"),
		"the work folder": filepath.Join(paths.SessionWorkDir(boss.Name), "body.md"),
		"a temporary one": filepath.Join(scratch, "x"),
		"agent memory":    filepath.Join(paths.ClaudeConfigDir(), "projects", "p", "memory", "m.md"),
		"elsewhere":       filepath.Join(p.home, "todo.md"),
		"relative":        "notes.md",
	} {
		if got := deny(file(path), boss.Dir); got != "" {
			t.Errorf("%s (%s): refused: %s", name, path, got)
		}
	}

	// A home directory that is itself a working copy does not take what a coordinator needs.
	gitInit(t, p.home)
	for _, path := range []string{filepath.Join(boss.Dir, "notes.md"), filepath.Join(paths.SessionWorkDir(boss.Name), "body.md"),
		filepath.Join(paths.ClaudeConfigDir(), "memory.md")} {
		if got := deny(file(path), boss.Dir); got != "" {
			t.Errorf("%s with a repository at home: refused: %s", path, got)
		}
	}

	// Nothing is refused when the role is gone, or when the hook cannot tell who asks.
	for name, args := range map[string][]string{"no name": nil, "an unknown session": {"nobody"}} {
		var out bytes.Buffer
		projectGuard(args, strings.NewReader(`{"tool_input":{"file_path":"`+p.repo+`/f"}}`), &out)
		if out.Len() != 0 {
			t.Errorf("%s: %s", name, out.String())
		}
	}
	var out bytes.Buffer
	projectGuard([]string{boss.Name}, strings.NewReader("not json"), &out)
	if out.Len() != 0 {
		t.Errorf("bad input: %s", out.String())
	}
	p.coordinator(map[string]any{"coordinator_replaces": boss.Name})
	if got := deny(file(filepath.Join(p.repo, "f")), boss.Dir); got != "" {
		t.Errorf("a coordinator that was replaced: %s", got)
	}
}
