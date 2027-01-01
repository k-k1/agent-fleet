package sessionx

import (
	"bytes"
	"context"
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
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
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
	dir := filepath.Join(p.home, "repos", "legacy")
	admin, err := exec.LookPath("svnadmin")
	if err != nil {
		t.Skip("subversion is not installed")
	}
	origin := filepath.Join(p.home, "svn-origin")
	for _, cmd := range [][]string{{admin, "create", origin}, {"svn", "checkout", "file://" + origin, dir}} {
		if out, err := exec.Command(cmd[0], cmd[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v: %s", cmd, err, out)
		}
	}
	now, err := projectx.Get(p.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projectx.Update(context.Background(), now.ID, now.Revision, projectx.Draft{Name: now.Name,
		Repos: []projectx.RepoRef{{Folder: "app"}, {Folder: "legacy"}}}); err != nil {
		t.Fatal(err)
	}
	// A folder inside the copy is not another copy: named with dir, it would pass the test for a
	// copy in use.
	if err := os.Mkdir(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := p.child(boss.Name, map[string]any{"dir": dir, "worktree": false})
	if m.Dir != dir || m.ProjectID != p.project.ID {
		t.Errorf("the child is %+v", m)
	}
	prev := sessionAliveFn
	sessionAliveFn = func(other session.Meta) bool { return other.Name == m.Name }
	t.Cleanup(func() { sessionAliveFn = prev })
	status, out := p.spawn(boss.Name, map[string]any{"dir": filepath.Join(dir, "src"), "worktree": false})
	if status != http.StatusConflict || errCode(out) != "coordinator_child_place" {
		t.Errorf("a folder inside a copy in use: %d %v", status, out)
	}
	status, out = p.spawn(boss.Name, map[string]any{"dir": dir, "subdir": "src", "worktree": false})
	if status != http.StatusConflict || errCode(out) != "spawn_working_copy_busy" {
		t.Errorf("the same folder as a subdir: %d %v", status, out)
	}
}

// The role can come back to the parent between the judgement and the start.
func TestTheRoleIsAskedAgainAtTheStart(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.coordinator(nil)
	// A successor that has the role and has not been given its first prompt yet.
	next := p.starting(map[string]any{"coordinator_replaces": boss.Name})
	beforeLaunchLook = func() {
		beforeLaunchLook = func() {}
		if err := unappoint(next.Name); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { beforeLaunchLook = func() {} })
	status, out := p.spawn(boss.Name, map[string]any{"worktree": false})
	if status != http.StatusConflict || errCode(out) != "coordinator_child_place" {
		t.Errorf("%d %v", status, out)
	}
	if is, err := isCoordinator(boss); !is || err != nil {
		t.Errorf("the role did not come back: %v %v", is, err)
	}
}

// A refusal that the limits add, or a coordinator's own subdir refusal, leaves the worktree it made:
// another session can be in it, with nothing to show for it yet.
func TestARefusedChildKeepsItsWorktree(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.coordinator(nil)
	kept := func(what string, out map[string]any) {
		t.Helper()
		e, _ := out["error"].(map[string]any)
		msg, _ := e["message"].(string)
		_, rest, ok := strings.Cut(msg, "(the worktree ")
		dir, _, _ := strings.Cut(rest, " made for")
		if !ok || !session.DirExists(dir) || !strings.Contains(msg, "on branch ") {
			t.Errorf("%s: %q", what, msg)
		}
	}
	status, out := p.spawn(boss.Name, map[string]any{"subdir": "nowhere"})
	if status != http.StatusBadRequest || errCode(out) != "bad_subdir" {
		t.Errorf("%d %v", status, out)
	}
	kept("a missing subdir", out)

	commitLink(t, p.repo, "away", p.home)
	status, out = p.spawn(boss.Name, map[string]any{"subdir": "away"})
	if status != http.StatusConflict || errCode(out) != "coordinator_child_place" {
		t.Errorf("%d %v", status, out)
	}
	kept("a subdir that leads out", out)
}

// The same at the last look before the start, with another session in the worktree.
func TestARefusalAtTheStartKeepsTheWorktree(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.coordinator(nil)
	next := p.starting(map[string]any{"coordinator_replaces": boss.Name})
	made := ""
	beforeLaunchLook = func() {
		beforeLaunchLook = func() {}
		trees, err := filepath.Glob(p.repo + "@*")
		if err != nil || len(trees) != 1 {
			t.Errorf("the new worktree was not found: %v %v", trees, err)
			return
		}
		made = trees[0]
		session.WriteMeta(session.Meta{Name: "sother1", Kind: "claude", Dir: made})
		if err := unappoint(next.Name); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { beforeLaunchLook = func() {} })
	// The successor has the role while the create is judged, so the predecessor's child is let
	// through without joining the project, and is refused once the role is back.
	status, out := p.spawn(boss.Name, nil)
	if status != http.StatusConflict || errCode(out) != "coordinator_child_place" {
		t.Errorf("%d %v", status, out)
	}
	if made == "" || !session.DirExists(made) {
		t.Errorf("the worktree %q was removed", made)
	}
}

func commitLink(t *testing.T, repo, name, target string) {
	t.Helper()
	if err := os.Symlink(target, filepath.Join(repo, name)); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", name}, {"-c", "user.name=x", "-c", "user.email=x@example.com", "commit", "-m", "link"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
}

// A subdir that is a link out of the copy the child was let into would start it somewhere else.
func TestACoordinatorsChildStaysInItsCopy(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.coordinator(nil)
	other := filepath.Join(p.home, "repos", "other")
	gitInit(t, other)
	now, err := projectx.Get(p.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projectx.Update(context.Background(), now.ID, now.Revision, projectx.Draft{Name: now.Name,
		Repos: []projectx.RepoRef{{Folder: "app"}, {Folder: "other"}}}); err != nil {
		t.Fatal(err)
	}
	commitLink(t, p.repo, "away", other)

	status, out := p.spawn(boss.Name, map[string]any{"subdir": "away"})
	if status != http.StatusConflict || errCode(out) != "coordinator_child_place" {
		t.Errorf("a new worktree that leads into a listed repository: %d %v", status, out)
	}

	first := p.child(boss.Name, nil)
	status, out = p.spawn(boss.Name, map[string]any{"dir": first.Dir, "subdir": "away", "worktree": false,
		"allow_shared_working_copy": true, "initial_prompt": "Review."})
	if status != http.StatusConflict || errCode(out) != "coordinator_child_place" {
		t.Errorf("a shared copy that leads out: %d %v", status, out)
	}
}

// A repository that took the listed folder is not touched, not even by a branch.
func TestACoordinatorMakesNothingInAReplacedRepository(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.coordinator(nil)
	if err := os.Rename(p.repo, p.repo+"-old"); err != nil {
		t.Fatal(err)
	}
	gitInit(t, p.repo)
	if out, err := exec.Command("git", "-C", p.repo, "-c", "user.name=x", "-c", "user.email=x@example.com",
		"commit", "--allow-empty", "--amend", "-m", "another").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	branches := func() string {
		out, err := exec.Command("git", "-C", p.repo, "branch", "--format=%(refname)").CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return string(out)
	}
	before, had := p.sideEffects(), branches()
	status, out := p.spawn(boss.Name, nil)
	if status != http.StatusConflict || errCode(out) != "coordinator_child_place" {
		t.Errorf("%d %v", status, out)
	}
	if after := p.sideEffects(); !reflect.DeepEqual(after, before) || branches() != had {
		t.Errorf("left behind %+v, branches %q", after, branches())
	}
}

// The role as it is when the folder is settled decides, not the one the create began with.
func TestTheRoleAtTheEndDecides(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.coordinator(nil)
	place := func() bool {
		c := &createRun{w: httptest.NewRecorder(), req: &CreateReq{Dir: p.repo, projectID: p.project.ID}, spawnParent: boss.Name}
		return c.checkCoordinatorPlacement()
	}
	// The parent was no coordinator when the create was first judged, and is one again by now.
	if place() {
		t.Error("a child in the repository's own copy passed")
	}
	p.coordinator(map[string]any{"coordinator_replaces": boss.Name})
	if !place() {
		t.Error("the limits outlived the role")
	}
}

// The Agent's own task is not the member's, in the mirror or in a title.
func TestTheOpeningIsNotTheMembers(t *testing.T) {
	p := newCoordinatorProbe(t)
	status, out := p.coordinate(map[string]any{"initial_prompt": ""})
	if status/100 != 2 {
		t.Fatalf("launch: %d %v", status, out)
	}
	name := out["name"].(string)
	stored, _ := projectPrompts.Read(name)
	turns := []transcript.Turn{{Role: "user", Text: stored.prompt("claude", false)}}
	tagInjectedTurns(name, turns)
	if turns[0].Source != TurnSourceNotice || !turns[0].Project {
		t.Errorf("the turn is %q, project %v", turns[0].Source, turns[0].Project)
	}
	if real, _ := titleRealTurns(turns); len(real) != 0 {
		t.Errorf("a title would be made of %+v", real)
	}
	// The same sentence from a member is theirs.
	status, out = p.signed(HandleProjectLaunch, map[string]any{"kind": "claude", "project_id": p.project.ID,
		"project_repo": "app", "initial_prompt": projectx.CoordinatorOpening})
	if status/100 != 2 {
		t.Fatalf("launch: %d %v", status, out)
	}
	own, _ := projectPrompts.Read(out["name"].(string))
	if own.Opening || own.memberTask() != projectx.CoordinatorOpening || own.source() != "" {
		t.Errorf("a member's task is taken for the Agent's: %+v", own)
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

	// A clone under a folder the coordinator writes in is a repository all the same.
	for _, root := range []string{scratch, paths.SessionWorkDir(boss.Name), boss.Dir} {
		clone := filepath.Join(root, "clone")
		must(os.MkdirAll(clone, 0o755))
		gitInit(t, clone)
		co := filepath.Join(root, "svn-copy")
		must(os.MkdirAll(filepath.Join(co, ".svn"), 0o755))
		must(os.WriteFile(filepath.Join(co, ".svn", "wc.db"), nil, 0o644))
		for _, dir := range []string{clone, co} {
			if got := deny(file(filepath.Join(dir, "f")), boss.Dir); got == "" {
				t.Errorf("%s: allowed", dir)
			}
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
