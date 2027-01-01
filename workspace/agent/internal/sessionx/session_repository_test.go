package sessionx

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// repoSessionEnv is a project's coordinator "coord", a repository session "repo" it started and a
// worker "work" of that one.
func repoSessionEnv(t *testing.T) (project string) {
	t.Helper()
	archiveStoppedEnv(t)
	project = newTestProject(t)
	saveMeta(t, session.Meta{Name: "coord", Kind: session.KindClaude, Dir: t.TempDir(), Origin: session.OriginUser, ProjectID: project})
	childMeta(t, "repo", func(m *session.Meta) {
		m.OriginSession, m.ProjectID, m.RepositorySessionOf = "coord", project, project
	})
	childMeta(t, "work", func(m *session.Meta) { m.OriginSession, m.ProjectID = "repo", project })
	return project
}

func TestOnlyARepositorySessionStartsWorkers(t *testing.T) {
	project := repoSessionEnv(t)
	childMeta(t, "moved", func(m *session.Meta) { m.OriginSession, m.ProjectID = "coord", project })
	childMeta(t, "elsewhere", func(m *session.Meta) { m.OriginSession, m.RepositorySessionOf = "coord", project })
	childMeta(t, "orphan", func(m *session.Meta) {
		m.OriginSession, m.ProjectID, m.RepositorySessionOf = "gone", project, project
	})
	childMeta(t, "nested", func(m *session.Meta) {
		m.OriginSession, m.ProjectID, m.RepositorySessionOf = "repo", project, project
	})
	forked := forkMeta(readChildMeta(t, "repo"), "forked", "", "repo", "")
	saveMeta(t, forked)

	if ref := spawnDepthRefusal("repo"); ref != nil {
		t.Errorf("a repository session is refused: %+v", ref)
	}
	for _, name := range []string{"work", "moved", "elsewhere", "orphan", "nested", "forked"} {
		if ref := spawnDepthRefusal(name); ref == nil {
			t.Errorf("%s may start sessions", name)
		}
	}
	// A record that cannot be read is no right.
	if err := os.WriteFile(filepath.Join(session.MetaDir(), "coord.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ref := spawnDepthRefusal("repo"); ref == nil {
		t.Error("an unreadable coordinator record left the right")
	}
}

// The whole tree counts on the project, whoever starts.
func TestTheTreeSharesOneCountOfStarts(t *testing.T) {
	project := repoSessionEnv(t)
	UpdateSessionMeta("coord", func(m *session.Meta) bool { m.CoordinatorKey, m.Title = "key1", "Checkout lead"; return true })
	if err := writeCoordinatorRef(project, coordinatorRef{Session: "coord", Key: "key1"}); err != nil {
		t.Fatal(err)
	}
	key := projectStartsKey + project
	starts := func() int {
		n, err := startsOf(key)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := projectStarts.Write(project, projectStartCount{Count: session.SpawnStartsPerMember - 1}); err != nil {
		t.Fatal(err)
	}
	slot, err := reserveSpawnSlot("repo")
	if err != nil {
		t.Fatal(err)
	}
	if starts() != session.SpawnStartsPerMember {
		t.Fatalf("counted %d", starts())
	}
	for _, name := range []string{"repo", "coord"} {
		if n := startsCounted(readChildMeta(t, name)); n != session.SpawnStartsPerMember {
			t.Errorf("%s reads %d", name, n)
		}
		if _, err := reserveSpawnSlot(name); err == nil {
			t.Errorf("%s took one more than the tree may", name)
		}
	}
	if _, err := reserveSpawnSlot("repo"); err == nil || !strings.Contains(err.Error(), "「Checkout lead」へ書いて") {
		t.Errorf("the refusal does not name the coordinator: %v", err)
	}
	// Writing to a repository session does not count again; writing to the coordinator does, and
	// keeps what is still being created.
	memberWrote("repo")
	if starts() != session.SpawnStartsPerMember {
		t.Errorf("reset by a message to a repository session: %d", starts())
	}
	memberWrote("coord")
	if starts() != 1 {
		t.Errorf("the create in flight: %d", starts())
	}
	slot.release()
	if starts() != 0 {
		t.Errorf("a failed create left %d", starts())
	}
}

// A worker takes a slot of its repository session and none of the coordinator's.
func TestWorkersTakeNoneOfTheCoordinatorsSlots(t *testing.T) {
	repoSessionEnv(t)
	if c, r := countChildren("coord"), countChildren("repo"); c != 1 || r != 1 {
		t.Errorf("coord %d, repo %d", c, r)
	}
	if code, body := askArchive(t, "coord", "repo"); !strings.Contains(body, archiveSkipChildren) {
		t.Errorf("a repository session with a worker: %d %s", code, body)
	}
	if code, body := askArchive(t, "coord", "work"); !strings.Contains(body, archiveSkipNotChild) {
		t.Errorf("the coordinator and a worker: %d %s", code, body)
	}
}

func newTestProject(t *testing.T) string {
	t.Helper()
	p, err := projectx.Create(context.Background(), projectx.Draft{Name: "Checkout"})
	if err != nil {
		t.Fatal(err)
	}
	return p.ID
}

// Through the create: the coordinator's child is a repository session with its role, the child of
// that one joins the project without either, and starts nothing.
func TestTheThreeLevelsThroughTheCreate(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.starting(nil)
	typed := make(chan string, 4)
	deliverInitialPromptFn = func(_, text string, _ initialRaise) { typed <- text }

	repo := p.child(boss.Name, nil)
	if text := <-typed; !strings.Contains(text, "you look after this project's work") {
		t.Errorf("the repository session's prompt is %q", text)
	}
	if block, err := blockAfterCompaction(repo.Name); err != nil || !strings.Contains(block, "you look after this project's work") || strings.Contains(block, "you do not implement") {
		t.Errorf("after a compaction the repository session gets %q, %v", block, err)
	}
	if repo.RepositorySessionOf != p.project.ID {
		t.Fatalf("the coordinator's child is %+v", repo)
	}
	worker := p.child(repo.Name, map[string]any{"title": "worker"})
	if text := <-typed; !strings.Contains(text, "[agent-fleet:project id="+p.project.ID+"]") || strings.Contains(text, "Your role:") {
		t.Errorf("the worker's prompt is %q", text)
	}
	if worker.ProjectID != p.project.ID || worker.RepositorySessionOf != "" || worker.OriginSession != repo.Name {
		t.Errorf("the worker is %+v", worker)
	}
	if block, err := blockAfterCompaction(worker.Name); err != nil || block != "" {
		t.Errorf("a worker gets %q, %v", block, err)
	}
	// Without a task there is no first prompt, and the text is kept all the same: once, as it was.
	idle := p.child(boss.Name, map[string]any{"title": "idle", "initial_prompt": ""})
	for _, name := range []string{repo.Name, idle.Name} {
		block, err := blockAfterCompaction(name)
		if n := strings.Count(block, "Your role:"); n != 1 || err != nil {
			t.Errorf("%s gets the role %d times, %v", name, n, err)
		}
	}
	if code, out := p.spawn(worker.Name, map[string]any{"title": "deeper"}); code != http.StatusConflict {
		t.Errorf("a worker started a session: %d %v", code, out)
	}
}

// A repository session with a worker still being created is not archived by its parent, and an
// archived one reserves nothing.
func TestAnArchiveWaitsForAWorkerBeingCreated(t *testing.T) {
	repoSessionEnv(t)
	UpdateSessionMeta("work", func(m *session.Meta) bool { m.Archived = true; return true })
	slot, err := reserveSpawnSlot("repo")
	if err != nil {
		t.Fatal(err)
	}
	if skipped, err := markWithin(context.Background(), "repo", "coord"); skipped != archiveSkipChildren || err != nil {
		t.Errorf("with a create in flight: %q %v", skipped, err)
	}
	slot.release()
	if skipped, err := markWithin(context.Background(), "repo", "coord"); skipped != "" || err != nil {
		t.Errorf("without one: %q %v", skipped, err)
	}
	if _, err := reserveSpawnSlot("repo"); err == nil {
		t.Error("an archived session reserved a slot")
	}
}

// The right is judged again where the slot is taken.
func TestAReservationJudgesTheRightAgain(t *testing.T) {
	repoSessionEnv(t)
	for _, name := range []string{"work", "repo"} {
		if name == "repo" {
			if err := os.WriteFile(filepath.Join(session.MetaDir(), "coord.json"), []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := reserveSpawnSlot(name); err == nil {
			t.Errorf("%s reserved a slot", name)
		}
	}
}

// A replacement is no message of the member: the count stays with the project, a create claimed
// before it is given back or kept where it was counted, and the former one cannot count again.
func TestAReplacementKeepsTheCount(t *testing.T) {
	project := repoSessionEnv(t)
	UpdateSessionMeta("coord", func(m *session.Meta) bool { m.CoordinatorKey = "key1"; return true })
	saveMeta(t, session.Meta{Name: "coord2", Kind: session.KindClaude, Dir: t.TempDir(), Origin: session.OriginUser,
		ProjectID: project, CoordinatorKey: "key2"})
	key := projectStartsKey + project
	starts := func() int {
		n, err := startsOf(key)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	appointed := func(name, k string) {
		if err := writeCoordinatorRef(project, coordinatorRef{Session: name, Key: k}); err != nil {
			t.Fatal(err)
		}
	}
	appointed("coord", "key1")
	failing, err := reserveSpawnSlot("repo")
	if err != nil {
		t.Fatal(err)
	}
	late, err := reserveSpawnSlot("coord")
	if err != nil {
		t.Fatal(err)
	}
	appointed("coord2", "key2")
	if starts() != 2 || startsCounted(readChildMeta(t, "coord2")) != 2 {
		t.Errorf("after the replacement: %d", starts())
	}
	failing.release()
	if starts() != 1 {
		t.Errorf("a create that failed during it: %d", starts())
	}
	memberWrote("coord")
	if starts() != 1 {
		t.Errorf("reset by a message to the former coordinator: %d", starts())
	}
	memberWrote("coord2")
	if err := late.publish(session.Meta{Name: "late", Kind: session.KindClaude, Dir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if starts() != 1 {
		t.Errorf("a create in flight over the member's message: %d", starts())
	}
}

// A worker is named by its repository session, also when that one is archived; a fork is no worker.
func TestWorkerOf(t *testing.T) {
	repoSessionEnv(t)
	UpdateSessionMeta("repo", func(m *session.Meta) bool { m.Title, m.Archived = "App", true; return true })
	work := readChildMeta(t, "work")
	if got := workerOf(work); got != "App" {
		t.Errorf("the worker is under %q", got)
	}
	fork := forkMeta(work, "forked", "", "repo", "")
	fork.ProjectID = work.ProjectID
	if got := workerOf(fork); got != "" {
		t.Errorf("a fork is under %q", got)
	}
	if got := workerOf(readChildMeta(t, "repo")); got != "" {
		t.Errorf("the repository session is under %q", got)
	}
}

// A moved child stays a child.
func TestAMovedWorkerStartsNothing(t *testing.T) {
	repoSessionEnv(t)
	for _, name := range []string{"work", "repo"} {
		req := moveCreateReq(readChildMeta(t, name), moveRecord{Target: "moved_" + name, Kind: session.KindCodex})
		if req.lineage != readChildMeta(t, name).OriginSession {
			t.Errorf("%s moves with lineage %q", name, req.lineage)
		}
	}
}

// After a change of coordinator the repository session keeps its right, its starts count on the new
// one, and the new one may do nothing to it.
func TestAfterAChangeOfCoordinator(t *testing.T) {
	project := repoSessionEnv(t)
	saveMeta(t, session.Meta{Name: "coord2", Kind: session.KindClaude, Dir: t.TempDir(), Origin: session.OriginUser,
		ProjectID: project, CoordinatorKey: "key2"})
	if err := writeCoordinatorRef(project, coordinatorRef{Session: "coord2", Key: "key2"}); err != nil {
		t.Fatal(err)
	}
	if ref := spawnDepthRefusal("repo"); ref != nil {
		t.Errorf("the right is gone: %+v", ref)
	}
	if _, err := reserveSpawnSlot("repo"); err != nil {
		t.Fatal(err)
	}
	if n, err := startsOf(projectStartsKey + project); n != 1 || err != nil {
		t.Errorf("counted %d, %v", n, err)
	}
	if code, body := askArchive(t, "coord2", "repo"); !strings.Contains(body, archiveSkipNotChild) {
		t.Errorf("%d %s", code, body)
	}
}

// With no coordinator nobody's message counts again, and the refusal says what would: a former one
// that was archived or deleted is not named.
func TestACapWithoutACoordinator(t *testing.T) {
	for _, gone := range []string{"archived", "deleted"} {
		t.Run(gone, func(t *testing.T) {
			project := repoSessionEnv(t)
			saveMeta(t, session.Meta{Name: "second", Kind: session.KindClaude, Dir: t.TempDir(), Origin: session.OriginUser,
				ProjectID: project, CoordinatorKey: "key2", Title: "Second"})
			UpdateSessionMeta("coord", func(m *session.Meta) bool { m.CoordinatorKey = "key1"; return true })
			if err := writeCoordinatorRef(project, coordinatorRef{Session: "second", Key: "key2"}); err != nil {
				t.Fatal(err)
			}
			if err := projectStarts.Write(project, projectStartCount{Count: session.SpawnStartsPerMember}); err != nil {
				t.Fatal(err)
			}
			if gone == "archived" {
				UpdateSessionMeta("second", func(m *session.Meta) bool { m.Archived = true; return true })
			} else {
				session.RemoveMeta("second")
			}
			_, err := reserveSpawnSlot("repo")
			if err == nil || !strings.Contains(err.Error(), "まとめ役がいません") || strings.Contains(err.Error(), "Second") {
				t.Errorf("the refusal: %v", err)
			}
			memberWrote("coord")
			memberWrote("repo")
			if n, _ := startsOf(projectStartsKey + project); n != session.SpawnStartsPerMember {
				t.Errorf("counted again without a coordinator: %d", n)
			}
		})
	}
}

// An ancestor that cannot be read any more when the runtime is about to start refuses the create,
// which leaves no session behind.
func TestARightLostDuringTheCreateRefusesTheLaunch(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.starting(nil)
	deliverInitialPromptFn = func(string, string, initialRaise) {}
	repo := p.child(boss.Name, nil)
	prev := beforeLaunchLook
	t.Cleanup(func() { beforeLaunchLook = prev })
	beforeLaunchLook = func() {
		if err := os.WriteFile(filepath.Join(session.MetaDir(), boss.Name+".json"), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before := len(session.ListMetas())
	code, out := p.spawn(repo.Name, map[string]any{"title": "late"})
	if code != http.StatusConflict || errCode(out) != "spawn_depth" {
		t.Errorf("%d %v", code, out)
	}
	// The unreadable record drops out of the list; nothing new is in it.
	if n := len(session.ListMetas()); n != before-1 {
		t.Errorf("%d sessions, %d before", n, before)
	}
}

// A start refused under the member's session limit keeps neither the child slot nor the count.
func TestTheSessionLimitGivesBothReservationsBack(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.starting(nil)
	deliverInitialPromptFn = func(string, string, initialRaise) {}
	repo := p.child(boss.Name, nil)
	key := projectStartsKey + p.project.ID
	before, _ := startsOf(key)
	useQuota(t, 1, boss.Name)
	code, out := p.spawn(repo.Name, map[string]any{"title": "late"})
	if code != http.StatusTooManyRequests || errCode(out) != errCodeQuotaSessions {
		t.Fatalf("%d %v", code, out)
	}
	if n, _ := startsOf(key); n != before {
		t.Errorf("counted %d, %d before", n, before)
	}
	spawnInflight.mu.Lock()
	slots, starts := spawnInflight.n[repo.Name], spawnInflight.starts[key]
	spawnInflight.mu.Unlock()
	if slots != 0 || starts != 0 {
		t.Errorf("still held: %d slots, %d starts", slots, starts)
	}
	wantNoPlacesHeld(t)
}
