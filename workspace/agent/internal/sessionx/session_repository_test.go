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

// The whole tree counts on the coordinator, whoever starts.
func TestTheTreeSharesOneCountOfStarts(t *testing.T) {
	repoSessionEnv(t)
	starts := func(name string) int { return readChildMeta(t, name).ChildStarts }
	UpdateSessionMeta("coord", func(m *session.Meta) bool { m.ChildStarts = session.SpawnStartsPerMember - 1; return true })
	slot, err := reserveSpawnSlot("repo")
	if err != nil {
		t.Fatal(err)
	}
	if starts("coord") != session.SpawnStartsPerMember || starts("repo") != 0 {
		t.Fatalf("coord %d repo %d", starts("coord"), starts("repo"))
	}
	if n := startsCounted(readChildMeta(t, "repo")); n != session.SpawnStartsPerMember {
		t.Errorf("the repository session reads %d", n)
	}
	for _, parent := range []string{"repo", "coord"} {
		if _, err := reserveSpawnSlot(parent); err == nil {
			t.Errorf("%s took one more than the tree may", parent)
		}
	}
	UpdateSessionMeta("coord", func(m *session.Meta) bool { m.Title = "Checkout lead"; return true })
	if _, err := reserveSpawnSlot("repo"); err == nil || !strings.Contains(err.Error(), "「Checkout lead」へ書いて") {
		t.Errorf("the refusal does not name the coordinator: %v", err)
	}
	// Writing to a repository session does not count again; writing to the coordinator does, and
	// keeps what is still being created.
	memberWrote("repo")
	if starts("coord") != session.SpawnStartsPerMember {
		t.Errorf("reset by a message to a repository session: %d", starts("coord"))
	}
	memberWrote("coord")
	if starts("coord") != 1 {
		t.Errorf("the create in flight: %d", starts("coord"))
	}
	slot.release()
	if starts("coord") != 0 {
		t.Errorf("a failed create left %d", starts("coord"))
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

// A change of coordinator is no message of the member: the tree's count goes over.
func TestAReplacementKeepsTheCount(t *testing.T) {
	project := repoSessionEnv(t)
	if err := writeCoordinatorRef(project, coordinatorRef{Session: "coord", Key: "key1"}); err != nil {
		t.Fatal(err)
	}
	UpdateSessionMeta("coord", func(m *session.Meta) bool { m.ChildStarts = session.SpawnStartsPerMember; return true })
	saveMeta(t, session.Meta{Name: "coord2", Kind: session.KindClaude, Dir: t.TempDir(), Origin: session.OriginUser,
		ProjectID: project, CoordinatorKey: "key2"})
	if err := carryStarts(project, "coord2", coordinatorRef{Session: "coord2", Key: "key2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := reserveSpawnSlot("repo"); err == nil {
		t.Error("the replacement started the count again")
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
	if n, old := readChildMeta(t, "coord2").ChildStarts, readChildMeta(t, "coord").ChildStarts; n != 1 || old != 0 {
		t.Errorf("new %d, old %d", n, old)
	}
	if code, body := askArchive(t, "coord2", "repo"); !strings.Contains(body, archiveSkipNotChild) {
		t.Errorf("%d %s", code, body)
	}
}
