package sessionx

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
)

// queueSpaceBody is a space bucket's queue create as the Control Plane sends it
// (memoDeliveryCreateBody): no dir, no worktree, the space by folder, and the item's work item.
func queueSpaceBody(p *createProbe, folder, key string) map[string]any {
	body := queueBody(p, []map[string]any{{"id": "m-1", "kind": "text", "body": "", "provenance": "member",
		"reference": map[string]any{"provider": "github", "key": "acme/app#12", "url": "https://github.com/acme/app/issues/12"}}})
	body["dir"], body["worktree"] = "", false
	body["space"] = map[string]any{"folder": folder}
	body["work_item"] = map[string]any{"provider": "github", "key": "acme/app#12"}
	body["idempotency_key"] = key
	body["queue_delivery"].(map[string]any)["label"] = "spaces/" + folder + "/impl"
	return body
}

// createdName is the session name a create answered with.
func createdName(body []byte) string {
	var s struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(body, &s)
	return s.Name
}

// A queue create that names a space starts the session in that space, with the work item and
// the queue's delivery on the meta and a space place, and a retry under the same durable key
// replays that session instead of making a second one.
func TestQueueCreateInASpace(t *testing.T) {
	p := newCreateProbe(t)
	sp, err := spacex.Create("app")
	if err != nil {
		t.Fatal(err)
	}
	body := queueSpaceBody(p, sp.Folder, "q_d-space")
	rec, prompt := queueCreate(t, p, body)
	if rec.Code >= 300 || rec.Result().Header.Get(createOutcomeHeader) != "created" {
		t.Fatalf("create = %d %v %s", rec.Code, rec.Result().Header, rec.Body)
	}
	if prompt == "" {
		t.Error("the queue prompt was not delivered")
	}
	m := p.createdMeta()
	if m.Dir != sp.Dir || m.Place == nil || m.Place.Kind != session.PlaceSpace || m.Place.ID != sp.Folder {
		t.Fatalf("meta dir=%q place=%+v, want %s as space %s", m.Dir, m.Place, sp.Dir, sp.Folder)
	}
	if m.WorkItem == nil || m.WorkItem.Key != "acme/app#12" || m.Origin != session.OriginQueue || m.QueueDelivery != "d-123" {
		t.Errorf("meta workItem=%+v origin=%q queueDelivery=%q", m.WorkItem, m.Origin, m.QueueDelivery)
	}
	first := createdName(rec.Body.Bytes())
	again := p.post(body, "")
	if again.Code >= 300 || createdName(again.Body.Bytes()) != first {
		t.Errorf("retry under the same key = %d %s, want the session %s again", again.Code, again.Body, first)
	}
	if n := len(session.ListMetas()); n != 3 { // parent1, kid and the one session
		t.Errorf("%d metas after the retry, want 3", n)
	}
}

// A space that is gone, or being deleted, is refused after the durable key was claimed, so the
// answer carries the key's refused outcome and the Control Plane closes the run as not sent.
func TestQueueCreateInAMissingOrDeletedSpaceIsRefusedUnderTheKey(t *testing.T) {
	p := newCreateProbe(t)
	launchTmuxFn = func(session.Meta, bool) error { return nil }
	reserveDurable(p, "q_d-gone")
	rec := p.post(queueSpaceBody(p, "gone", "q_d-gone"), "")
	if rec.Code != http.StatusNotFound || spaceErrCode(t, rec.Body.Bytes()) != "space_not_found" ||
		rec.Result().Header.Get(createOutcomeHeader) != "refused" {
		t.Fatalf("missing space = %d %v %s, want 404 space_not_found, refused", rec.Code, rec.Result().Header, rec.Body)
	}

	sp, err := spacex.Create("going")
	if err != nil {
		t.Fatal(err)
	}
	end, ok, why := gitx.BeginDelete(sp.Dir, "")
	if !ok {
		t.Fatal(why)
	}
	defer end()
	reserveDurable(p, "q_d-going")
	rec = p.post(queueSpaceBody(p, sp.Folder, "q_d-going"), "")
	if rec.Code != http.StatusConflict || spaceErrCode(t, rec.Body.Bytes()) != gitx.ErrCodeDeleteInProgress() ||
		rec.Result().Header.Get(createOutcomeHeader) != "refused" {
		t.Fatalf("space being deleted = %d %v %s, want 409 delete in progress, refused", rec.Code, rec.Result().Header, rec.Body)
	}
	if n := len(session.ListMetas()); n != 2 {
		t.Errorf("a refused create wrote a meta: %d metas", n)
	}
}

// A queue names a repository by its folder under ~/repos: a dir there that is a symlink (here to
// a space of the same name) or nested deeper is refused under the key, with or without a
// worktree, while the real repository and a create that is not a queue's keep working.
func TestQueueCreateRefusesADirThatIsNotARepository(t *testing.T) {
	p := newCreateProbe(t)
	launchTmuxFn = func(session.Meta, bool) error { return nil }
	sp, err := spacex.Create("notes")
	if err != nil {
		t.Fatal(err)
	}
	// The link carries the space's own folder name: the same-name case of #5222.
	alias := filepath.Join(p.home, "repos", sp.Folder)
	if err := os.Symlink(sp.Dir, alias); err != nil {
		t.Fatal(err)
	}
	// A link to another listed repository is refused too: a queue must not be redirected there.
	other := filepath.Join(p.home, "repos", "other-link")
	if err := os.Symlink(p.repo, other); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(p.repo, "sub")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		dir      string
		worktree bool
		code     string
	}{
		{"repos/" + sp.Folder, false, "queue_dir_not_repository"},
		{alias, true, "queue_dir_not_repository"},
		{other, false, "queue_dir_not_repository"},
		{nested, false, "queue_dir_not_repository"},
		// A dir that cannot be read when it is judged is refused, never let through to a later
		// read that a link put in place meanwhile would lead into a space.
		{"repos/absent", false, "bad_dir"},
		{"repos/absent", true, "bad_dir"},
	} {
		key := "q_d-alias-" + string(rune('a'+i))
		reserveDurable(p, key)
		body := queueBody(p, []map[string]any{{"id": "m-1", "kind": "text", "body": "x", "provenance": "member"}})
		body["dir"], body["worktree"], body["idempotency_key"] = c.dir, c.worktree, key
		rec := p.post(body, "")
		if rec.Code != http.StatusBadRequest || spaceErrCode(t, rec.Body.Bytes()) != c.code ||
			rec.Result().Header.Get(createOutcomeHeader) != "refused" {
			t.Errorf("queue create in %s (worktree %v) = %d %v %s, want 400 %s, refused",
				c.dir, c.worktree, rec.Code, rec.Result().Header, rec.Body, c.code)
		}
	}
	if n := len(session.ListMetas()); n != 2 {
		t.Fatalf("a refused create wrote a meta: %d metas", n)
	}

	// The same symlink is fine for a create that is not a queue's (the general dir path), and
	// the real repository is fine for a queue.
	if rec := p.post(map[string]any{"kind": "shell", "dir": alias}, ""); rec.Code >= 300 {
		t.Errorf("a plain create in %s = %d %s", alias, rec.Code, rec.Body)
	}
	rec, _ := queueCreate(t, p, queueBody(p, []map[string]any{{"id": "m-1", "kind": "text", "body": "x", "provenance": "member"}}))
	if rec.Code >= 300 {
		t.Errorf("a queue create in the repository = %d %s", rec.Code, rec.Body)
	}
}

// The list carries the queueSpace marker: without it the Control Plane never sends a space's
// delivery, which an older Agent would start in home.
func TestListEnvelopeCarriesQueueSpace(t *testing.T) {
	newRetireEnv(t)
	rec := httptest.NewRecorder()
	HandleListSessions(rec, httptest.NewRequest(http.MethodGet, "/sessions", nil))
	var env map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || string(env["queueSpace"]) != "1" {
		t.Fatalf("list envelope queueSpace = %s (err %v), want 1", env["queueSpace"], err)
	}
}

// armMeta reads the place it stores again: a repository that passed the checks while the working
// copy was resolved, and was replaced by a link to the space of the same name before the meta is
// made, is refused there instead of launched into. The stages are called directly, so the
// replacement needs no timing.
func TestQueueArmMetaRefusesARepositoryReplacedByALink(t *testing.T) {
	p := newCreateProbe(t)
	sp, err := spacex.Create("app")
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(p.home, "repos", sp.Folder)
	gitInit(t, repo)
	rec := httptest.NewRecorder()
	run := &createRun{w: rec, r: httptest.NewRequest(http.MethodPost, "/sessions", nil), name: "qarm0001",
		origin: session.OriginQueue, req: &CreateReq{Dir: "repos/" + sp.Folder, QueueDelivery: &QueueDelivery{ID: "d1", Queue: "cat-1"}}}
	defer run.releaseQueueDir()
	if !run.resolveWorkingCopy() {
		t.Fatalf("the real repository was refused: %d %s", rec.Code, rec.Body)
	}
	if err := os.Rename(repo, repo+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sp.Dir, repo); err != nil {
		t.Fatal(err)
	}
	if _, ok := run.armMeta(); ok || rec.Code != http.StatusBadRequest || spaceErrCode(t, rec.Body.Bytes()) != "queue_dir_not_repository" {
		t.Fatalf("armMeta after the swap: ok=%v %d %s, want 400 queue_dir_not_repository", ok, rec.Code, rec.Body)
	}
}

// The same re-read refuses a repository replaced by a link to ANOTHER listed repository: a queue
// must not be redirected to a copy it was not given.
func TestQueueArmMetaRefusesARepositoryReplacedByALinkToAnother(t *testing.T) {
	p := newCreateProbe(t)
	repo := filepath.Join(p.home, "repos", "target")
	gitInit(t, repo)
	rec := httptest.NewRecorder()
	run := &createRun{w: rec, r: httptest.NewRequest(http.MethodPost, "/sessions", nil), name: "qarm0002",
		origin: session.OriginQueue, req: &CreateReq{Dir: "repos/target", QueueDelivery: &QueueDelivery{ID: "d1", Queue: "cat-1"}}}
	defer run.releaseQueueDir()
	if !run.resolveWorkingCopy() {
		t.Fatalf("the real repository was refused: %d %s", rec.Code, rec.Body)
	}
	if err := os.Rename(repo, repo+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(p.repo, repo); err != nil {
		t.Fatal(err)
	}
	if _, ok := run.armMeta(); ok || rec.Code != http.StatusBadRequest || spaceErrCode(t, rec.Body.Bytes()) != "queue_dir_not_repository" {
		t.Fatalf("armMeta after the swap: ok=%v %d %s, want 400 queue_dir_not_repository", ok, rec.Code, rec.Body)
	}
}

// swapForLink puts a link to target where the directory dir was.
func swapForLink(t *testing.T, dir, target string) {
	t.Helper()
	if err := os.Rename(dir, dir+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, dir); err != nil {
		t.Fatal(err)
	}
}

// sendingDriver starts a Managed session through onResume and counts what is sent to it.
type sendingDriver struct {
	agents.Driver
	onResume func()
	sent     *int
}

type sendingHandle struct {
	agents.ThreadHandle
	sent *int
}

func (d *sendingDriver) Resume(session.Meta) (agents.ThreadHandle, error) {
	d.onResume()
	return &sendingHandle{sent: d.sent}, nil
}

func (h *sendingHandle) Send(agents.TurnInput) error { *h.sent++; return nil }

// The directory a queue's create checked is the one its session starts in (#5250): a repository
// replaced while the process starts ends the create as refused under the key, with the process
// stopped, no meta and the queue's prompt never sent. Both ways a session starts are covered.
func TestQueueCreateStopsASessionWhoseRepositoryWasReplacedAtLaunch(t *testing.T) {
	for _, driver := range []string{"", session.DriverManaged} {
		for _, by := range []string{"nothing", "link to a space", "another directory"} {
			t.Run(driver+"/"+by, func(t *testing.T) {
				p := newCreateProbe(t)
				t.Cleanup(WaitListBackground)
				sp, err := spacex.Create("app2")
				if err != nil {
					t.Fatal(err)
				}
				repo := filepath.Join(p.home, "repos", sp.Folder)
				gitInit(t, repo)
				started, stopped, sent := 0, "", 0
				delivered := make(chan struct{}, 1) // the Terminal delivery is a goroutine of its own
				start := func() {
					started++
					switch by {
					case "link to a space":
						swapForLink(t, repo, sp.Dir)
					case "another directory":
						if err := os.RemoveAll(repo); err != nil {
							t.Fatal(err)
						}
						gitInit(t, repo)
					}
				}
				launchTmuxFn = func(session.Meta, bool) error { start(); return nil }
				deliverInitialPromptFn = func(string, string, initialRaise) { delivered <- struct{}{} }
				prev, had := managedDrivers[session.KindCodex]
				managedDrivers[session.KindCodex] = &sendingDriver{onResume: start, sent: &sent}
				t.Cleanup(func() {
					if had {
						managedDrivers[session.KindCodex] = prev
						return
					}
					delete(managedDrivers, session.KindCodex)
				})
				prevStop := stopUnpublishedLaunch
				t.Cleanup(func() { stopUnpublishedLaunch = prevStop })
				stopUnpublishedLaunch = func(m session.Meta) error { stopped = m.Dir; return nil }

				reserveDurable(p, "q_d-swap")
				body := queueBody(p, []map[string]any{{"id": "m-1", "kind": "text", "body": "x", "provenance": "member"}})
				body["dir"], body["idempotency_key"] = "repos/"+sp.Folder, "q_d-swap"
				body["kind"], body["driver"] = session.KindCodex, driver
				before := len(session.ListMetas())
				rec := p.post(body, "")
				made := len(session.ListMetas()) - before
				if started != 1 {
					t.Fatalf("the process was started %d times: %d %s", started, rec.Code, rec.Body)
				}
				if by == "nothing" {
					if rec.Code != http.StatusCreated || made != 1 || stopped != "" {
						t.Fatalf("create = %d %s, %d metas, stopped %q; want it created", rec.Code, rec.Body, made, stopped)
					}
					if driver == session.DriverManaged {
						if sent != 1 {
							t.Errorf("the prompt was sent %d times, want 1", sent)
						}
						return
					}
					select {
					case <-delivered:
					case <-time.After(5 * time.Second):
						t.Error("the prompt was never delivered")
					}
					return
				}
				if rec.Code != http.StatusBadRequest || spaceErrCode(t, rec.Body.Bytes()) != "queue_dir_not_repository" ||
					rec.Result().Header.Get(createOutcomeHeader) != "refused" {
					t.Fatalf("create = %d %v %s, want 400 queue_dir_not_repository, refused", rec.Code, rec.Result().Header, rec.Body)
				}
				if made != 0 || stopped != repo || sent+len(delivered) != 0 {
					t.Errorf("after the refusal: %d metas, stopped %q, %d prompts; want 0, %s, 0", made, stopped, sent+len(delivered), repo)
				}
			})
		}
	}
}

// A repository replaced after the meta was made and before the process starts is refused without
// starting anything.
func TestQueueLaunchStartsNothingInAReplacedRepository(t *testing.T) {
	p := newCreateProbe(t)
	sp, err := spacex.Create("app2")
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(p.home, "repos", sp.Folder)
	gitInit(t, repo)
	launchTmuxFn = func(session.Meta, bool) error { t.Error("the process was started"); return nil }
	rec := httptest.NewRecorder()
	run := &createRun{w: rec, r: httptest.NewRequest(http.MethodPost, "/sessions", nil), name: "qlaunch1", kind: session.KindClaude,
		slot: &spawnSlot{}, origin: session.OriginQueue,
		req: &CreateReq{Dir: "repos/" + sp.Folder, QueueDelivery: &QueueDelivery{ID: "d1", Queue: "cat-1"}}}
	defer run.releaseQueueDir()
	if !run.resolveWorkingCopy() {
		t.Fatalf("the real repository was refused: %d %s", rec.Code, rec.Body)
	}
	meta, ok := run.armMeta()
	if !ok {
		t.Fatalf("armMeta refused the real repository: %d %s", rec.Code, rec.Body)
	}
	swapForLink(t, repo, sp.Dir)
	run.launch(meta)
	if rec.Code != http.StatusBadRequest || spaceErrCode(t, rec.Body.Bytes()) != "queue_dir_not_repository" {
		t.Fatalf("launch after the swap = %d %s, want 400 queue_dir_not_repository", rec.Code, rec.Body)
	}
	if _, ok := session.ReadMeta(run.name); ok {
		t.Error("a refused launch wrote a meta")
	}
}

// armMeta refuses a real repository put in the place of the checked one, and the checked one
// itself once ~/repos no longer holds it (a ~/repos that is a link, pointed elsewhere).
func TestQueueArmMetaRefusesWhatIsNoLongerTheCheckedRepository(t *testing.T) {
	for _, by := range []string{"nothing", "another repository", "another repos root"} {
		t.Run(by, func(t *testing.T) {
			p := newCreateProbe(t)
			rootA, rootB := filepath.Join(p.home, "roota"), filepath.Join(p.home, "rootb")
			if err := os.Rename(filepath.Join(p.home, "repos"), rootA); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(rootB, 0o755); err != nil {
				t.Fatal(err)
			}
			repos := filepath.Join(p.home, "repos")
			if err := os.Symlink(rootA, repos); err != nil {
				t.Fatal(err)
			}
			repo := filepath.Join(rootA, "app")
			rec := httptest.NewRecorder()
			run := &createRun{w: rec, r: httptest.NewRequest(http.MethodPost, "/sessions", nil), name: "qarm0003",
				origin: session.OriginQueue, req: &CreateReq{Dir: repo, QueueDelivery: &QueueDelivery{ID: "d1", Queue: "cat-1"}}}
			defer run.releaseQueueDir()
			if !run.resolveWorkingCopy() {
				t.Fatalf("the real repository was refused: %d %s", rec.Code, rec.Body)
			}
			switch by {
			case "another repository":
				if err := os.Rename(repo, repo+".moved"); err != nil {
					t.Fatal(err)
				}
				gitInit(t, repo)
			case "another repos root":
				if err := os.Remove(repos); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(rootB, repos); err != nil {
					t.Fatal(err)
				}
			}
			_, ok := run.armMeta()
			if by == "nothing" {
				if !ok {
					t.Fatalf("armMeta refused the checked repository: %d %s", rec.Code, rec.Body)
				}
				return
			}
			if ok || rec.Code != http.StatusBadRequest || spaceErrCode(t, rec.Body.Bytes()) != "queue_dir_not_repository" {
				t.Fatalf("armMeta = %v %d %s, want 400 queue_dir_not_repository", ok, rec.Code, rec.Body)
			}
		})
	}
}

// The second look compares with the directory the first one held: another real repository put there
// between the two is refused, not held in its turn.
func TestQueueDirLookedAtAgainIsTheOneHeld(t *testing.T) {
	p := newCreateProbe(t)
	rec := httptest.NewRecorder()
	run := &createRun{w: rec, r: httptest.NewRequest(http.MethodPost, "/sessions", nil), queueRepo: true,
		req: &CreateReq{Dir: "repos/app", QueueDelivery: &QueueDelivery{ID: "d1", Queue: "cat-1"}}}
	defer run.releaseQueueDir()
	if !run.queueDirIsRepository() {
		t.Fatalf("the real repository was refused: %d %s", rec.Code, rec.Body)
	}
	held := run.queueDir
	run.req.Dir = p.repo // the absolute spelling resolveWorkingCopy gives it
	if !run.queueDirIsRepository() || run.queueDir != held {
		t.Fatalf("the same repository was refused or bound anew: %d %s", rec.Code, rec.Body)
	}
	if err := os.Rename(p.repo, p.repo+".moved"); err != nil {
		t.Fatal(err)
	}
	gitInit(t, p.repo)
	if run.queueDirIsRepository() || rec.Code != http.StatusBadRequest || spaceErrCode(t, rec.Body.Bytes()) != "queue_dir_not_repository" {
		t.Fatalf("a replacement was accepted: %d %s", rec.Code, rec.Body)
	}
}

// A repository replaced before the worktree is made, by one whose origin is ahead of its local
// base: the worktree is taken back before it is brought forward, since a branch that has moved is
// kept as somebody's work. The whole create runs through the real handler.
func TestQueueCreateTakesBackAWorktreeOfAReplacementBehindItsOrigin(t *testing.T) {
	p := newCreateProbe(t)
	launchTmuxFn = func(session.Meta, bool) error { t.Error("the process was started"); return nil }
	origin := filepath.Join(p.home, "origin")
	gitInit(t, origin)
	// Not the first commit gitInit makes in the queue's own repository, which has the same id when
	// both are made in one second: the undo compares the commit the worktree was made at.
	runIntegrationGit(t, origin, "commit", "-q", "--allow-empty", "-m", "another history")
	other := filepath.Join(p.home, "repos", "other")
	runIntegrationGit(t, p.home, "clone", "-q", origin, other)
	runIntegrationGit(t, origin, "commit", "-q", "--allow-empty", "-m", "ahead")
	repo := filepath.Join(p.home, "repos", "target")
	gitInit(t, repo)
	old := beforeWorktreeAdd
	t.Cleanup(func() { beforeWorktreeAdd = old })
	swapped := false
	beforeWorktreeAdd = func() {
		if !swapped {
			swapped = true
			swapForLink(t, repo, other)
		}
	}
	reserveDurable(p, "q_d-behind")
	body := queueBody(p, []map[string]any{{"id": "m-1", "kind": "text", "body": "x", "provenance": "member"}})
	body["dir"], body["worktree"], body["idempotency_key"] = repo, true, "q_d-behind"
	rec := p.post(body, "")
	if !swapped || rec.Code != http.StatusBadRequest || spaceErrCode(t, rec.Body.Bytes()) != "queue_dir_not_repository" ||
		rec.Result().Header.Get(createOutcomeHeader) != "refused" {
		t.Fatalf("create = %d %v %s, want 400 queue_dir_not_repository, refused", rec.Code, rec.Result().Header, rec.Body)
	}
	if left, _ := filepath.Glob(filepath.Join(p.home, "repos", "*@*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// The parent repository is held while its worktree is made: one replaced by another repository
// meanwhile would hand the queue a worktree of that repository, which looks like any other.
func TestQueueCreateRefusesAWorktreeOfAReplacedRepository(t *testing.T) {
	p := newCreateProbe(t)
	repo := filepath.Join(p.home, "repos", "target")
	gitInit(t, repo)
	rec := httptest.NewRecorder()
	run := &createRun{w: rec, r: httptest.NewRequest(http.MethodPost, "/sessions", nil), queueRepo: true,
		req: &CreateReq{Dir: repo, Worktree: true, QueueDelivery: &QueueDelivery{ID: "d1", Queue: "cat-1"}}}
	defer run.releaseQueueDir()
	defer run.releaseCreated()
	if !run.queueDirIsRepository() {
		t.Fatalf("the real repository was refused: %d %s", rec.Code, rec.Body)
	}
	old := beforeWorktreeAdd
	t.Cleanup(func() { beforeWorktreeAdd = old })
	beforeWorktreeAdd = func() { swapForLink(t, repo, p.repo) }
	made, err := run.ensureWorktree(repo, "", "temp/x1", "wip-x1")
	if err != nil {
		t.Fatal(err)
	}
	run.req.Dir = made
	if run.queueDirIsRepository() || rec.Code != http.StatusBadRequest || spaceErrCode(t, rec.Body.Bytes()) != "queue_dir_not_repository" {
		t.Fatalf("a worktree of the replacement was accepted: %d %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(made); !os.IsNotExist(err) {
		t.Errorf("the worktree %s was left behind (err %v)", made, err)
	}

	// Replaced already when the worktree is about to be made, which a fetch leaves time for:
	// nothing is made in the replacement.
	beforeWorktreeAdd = func() { t.Error("a worktree of the replacement was about to be made") }
	if _, err := run.ensureWorktree(repo, "", "temp/x2", "wip-x2"); !errors.Is(err, errQueueDirReplaced) {
		t.Errorf("ensureWorktree in a replaced repository = %v, want errQueueDirReplaced", err)
	}
}

// The parent moved away right after its worktree was made leaves the worktree with a link to
// nothing. It is taken back through the repository that owns it, wherever that is now, and one
// somebody wrote in stays, with the refusal naming it.
func TestQueueCreateTakesBackAWorktreeWhoseParentWasMoved(t *testing.T) {
	for _, written := range []bool{false, true} {
		t.Run(fmt.Sprintf("written=%v", written), func(t *testing.T) {
			p := newCreateProbe(t)
			repo := filepath.Join(p.home, "repos", "target")
			gitInit(t, repo)
			run := &createRun{w: httptest.NewRecorder(), r: httptest.NewRequest(http.MethodPost, "/sessions", nil), queueRepo: true,
				req: &CreateReq{Dir: repo, Worktree: true, QueueDelivery: &QueueDelivery{ID: "d1", Queue: "cat-1"}}}
			defer run.releaseQueueDir()
			defer run.releaseCreated()
			if !run.queueDirIsRepository() {
				t.Fatal("the real repository was refused")
			}
			made, err := run.ensureWorktree(repo, "", "temp/x1", "wip-x1")
			if err != nil {
				t.Fatal(err)
			}
			swapForLink(t, repo, p.repo)
			if written {
				if err := os.WriteFile(filepath.Join(made, "notes"), []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			left, err := run.checkNewWorktree(made)
			if !errors.Is(err, errQueueDirReplaced) {
				t.Fatalf("checkNewWorktree = %v, want errQueueDirReplaced", err)
			}
			if _, err := os.Stat(made); (err == nil) != written {
				t.Errorf("the worktree is there: %v, want %v", err == nil, written)
			}
			want := ` (the branch "temp/x1" made for this launch is still there)`
			if written {
				want = ` (the working copy "target@wip-x1" made for this launch is still there: it holds files)`
			}
			if left != want {
				t.Errorf("the refusal adds %q, want %q", left, want)
			}
		})
	}
}
