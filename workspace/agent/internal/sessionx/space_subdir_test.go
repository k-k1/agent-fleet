package sessionx

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/lcpp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/managed"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
)

// subdirProbe is a create probe whose parent runs in a space of its own, and every session a
// create publishes counts as running.
type subdirProbe struct {
	*createProbe
	own     spacex.Space
	mu      sync.Mutex
	dead    map[string]bool
	prompts chan string
}

func newSubdirProbe(t *testing.T) *subdirProbe {
	t.Helper()
	p := &subdirProbe{createProbe: newCreateProbe(t), dead: map[string]bool{}, prompts: make(chan string, 16)}
	own, err := spacex.Create("own")
	if err != nil {
		t.Fatal(err)
	}
	p.own = own
	p.meta(session.Meta{Name: "parent1", Kind: session.KindClaude, Dir: own.Dir, Origin: session.OriginUser})
	p.meta(session.Meta{Name: "kid", Kind: session.KindClaude, Dir: p.repo, Origin: session.OriginUser}) // takes no child slot here
	launchTmuxFn = func(session.Meta, bool) error { return nil }
	sessionAliveFn = func(m session.Meta) bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.dead[m.Name]
	}
	deliverInitialPromptFn = func(_, prompt string, _ initialRaise) { p.prompts <- prompt }
	return p
}

func (p *subdirProbe) stop(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dead[name] = true
}

func (p *subdirProbe) body(space, extra map[string]any) map[string]any {
	b := spawnBody(map[string]any{"initial_prompt": "go"})
	if space != nil {
		b["space"] = space
	}
	for k, v := range extra {
		b[k] = v
	}
	return b
}

func (p *subdirProbe) spawnIn(name string) *httptest.ResponseRecorder {
	p.t.Helper()
	return p.post(p.body(map[string]any{"folder": p.own.Folder, "new_subdir": name}, nil), "")
}

func (p *subdirProbe) made(rec *httptest.ResponseRecorder) session.Meta {
	p.t.Helper()
	if rec.Code != http.StatusCreated {
		p.t.Fatalf("create = %d %s, want 201", rec.Code, rec.Body)
	}
	var s session.Session
	_ = json.Unmarshal(rec.Body.Bytes(), &s)
	m, ok := session.ReadMeta(s.Name)
	if !ok {
		p.t.Fatalf("no meta for %q", s.Name)
	}
	return m
}

func wantRefusal(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if got := spaceErrCode(t, rec.Body.Bytes()); rec.Code != status || got != code {
		t.Fatalf("%s = %d %s, want %d %s", what, rec.Code, rec.Body, status, code)
	}
}

// The child runs in a new folder of its parent's space while the parent is live there, belongs to
// that space, and is told how far it may reach. A sibling gets a folder of its own beside it.
func TestSpawnIntoANewSubfolderOfTheParentsSpace(t *testing.T) {
	p := newSubdirProbe(t)
	before := len(spaceFolders(t))
	m := p.made(p.spawnIn("research"))
	want := filepath.Join(p.own.Dir, "research")
	if m.Dir != p.own.Dir || m.Subdir != "research" || !m.SubdirOwned || m.CWD() != want || !session.DirExists(want) {
		t.Fatalf("child meta = dir %q subdir %q owned %v cwd %q", m.Dir, m.Subdir, m.SubdirOwned, m.CWD())
	}
	if m.Place == nil || m.Place.Kind != session.PlaceSpace || m.Place.ID != p.own.Folder || m.OriginSession != "parent1" {
		t.Fatalf("child place %+v origin %q, want the parent's space", m.Place, m.OriginSession)
	}
	prompt := <-p.prompts
	if !strings.HasPrefix(prompt, "[agent-fleet:spawn from=parent1] go") || !strings.Contains(prompt, "[agent-fleet:space-subfolder]") {
		t.Fatalf("first prompt = %q", prompt)
	}
	if got := len(spaceFolders(t)); got != before {
		t.Fatalf("spaces = %d, want no new one (%d)", got, before)
	}
	p.made(p.spawnIn("writing"))
	wantNoSpaceLaunches(t)
}

// A child with no task still hears where it runs, as its first instruction.
func TestSpawnIntoASubfolderWithoutATaskStillExplainsIt(t *testing.T) {
	p := newSubdirProbe(t)
	p.made(p.post(p.body(map[string]any{"folder": p.own.Folder, "new_subdir": "x"}, map[string]any{"initial_prompt": ""}), ""))
	if got := <-p.prompts; !strings.HasPrefix(got, "[agent-fleet:spawn from=parent1] [agent-fleet:space-subfolder]") || !strings.Contains(got, "No task") {
		t.Fatalf("first prompt = %q", got)
	}
}

func TestSpaceSubdirRefusals(t *testing.T) {
	p := newSubdirProbe(t)
	other, err := spacex.Create("other")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(p.own.Dir, "taken"), 0o755); err != nil {
		t.Fatal(err)
	}
	own := func(name string) map[string]any { return map[string]any{"folder": p.own.Folder, "new_subdir": name} }
	for _, tc := range []struct {
		what   string
		body   map[string]any
		status int
		code   string
	}{
		{"a name that is there", p.body(own("taken"), nil), 409, errCodeSpaceSubdirExists},
		{"a path", p.body(own("a/b"), nil), 400, "bad_space"},
		{"the way up", p.body(own(".."), nil), 400, "bad_space"},
		{"the attachments folder", p.body(own("attachments"), nil), 400, "bad_space"},
		{"with subdir", p.body(own("x"), map[string]any{"subdir": "taken"}), 400, "bad_space"},
		{"with the shared opt-in", p.body(own("x"), map[string]any{"allow_shared_working_copy": true}), 400, "bad_space"},
		{"without a space", p.body(map[string]any{"new_subdir": "x"}, nil), 400, "bad_space"},
		{"another session's space", p.body(map[string]any{"folder": other.Folder, "new_subdir": "x"}, nil), 409, errCodeSpaceSubdirNotOwn},
		{"a person's create", map[string]any{"kind": "claude", "space": own("x")}, 400, "bad_space"},
	} {
		metas := len(session.ListMetas())
		wantRefusal(t, tc.what, p.post(tc.body, ""), tc.status, tc.code)
		if got := len(session.ListMetas()); got != metas {
			t.Fatalf("%s left a meta", tc.what)
		}
	}
	p.stop("parent1")
	wantRefusal(t, "a parent that is not running", p.spawnIn("x"), 409, errCodeSpaceSubdirNotOwn)
	for _, dir := range []string{filepath.Join(p.own.Dir, "x"), filepath.Join(other.Dir, "x")} {
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Fatalf("a refused create made %s (%v)", dir, err)
		}
	}
	wantNoSpaceLaunches(t)
}

// Two creates that name one folder at once: the mkdir lets one through.
func TestConcurrentSpawnsIntoOneSubfolder(t *testing.T) {
	p := newSubdirProbe(t)
	recs := make([]*httptest.ResponseRecorder, 3)
	var wg sync.WaitGroup
	for i := range recs {
		wg.Go(func() { recs[i] = p.spawnIn("same") })
	}
	wg.Wait()
	created := 0
	for _, rec := range recs {
		if rec.Code == http.StatusCreated {
			created++
			continue
		}
		wantRefusal(t, "the loser", rec, 409, errCodeSpaceSubdirExists)
	}
	if created != 1 {
		t.Fatalf("%d creates got the folder, want 1", created)
	}
	wantNoSpaceLaunches(t)
}

// While the child runs, the space stays busy for a launch at its root even after the parent has
// stopped, and no other session's create gets into the child's folder by its path.
func TestSubfolderChildKeepsItsSeat(t *testing.T) {
	p := newSubdirProbe(t)
	child := p.made(p.spawnIn("research"))
	seat := filepath.Join(p.own.Dir, "research")
	if err := os.Mkdir(filepath.Join(seat, "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(p.home, "alias")
	if err := os.Symlink(seat, link); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{seat, filepath.Join(seat, "deep"), link} {
		wantRefusal(t, "a spawn by dir "+dir, p.post(p.body(nil, map[string]any{"dir": dir}), ""), 409, "spawn_working_copy_busy")
		wantRefusal(t, "a shared spawn by dir "+dir, p.post(p.body(nil, map[string]any{"dir": dir, "allow_shared_working_copy": true}), ""), 409, "spawn_working_copy_busy")
	}
	// A name that only starts with the seat's is another folder.
	beside := seat + "2"
	if err := os.Mkdir(beside, 0o755); err != nil {
		t.Fatal(err)
	}
	p.made(p.post(p.body(nil, map[string]any{"dir": beside, "title": "beside"}), ""))

	p.stop("parent1")
	rec := p.post(map[string]any{"kind": "claude", "space": map[string]any{"folder": p.own.Folder}}, "")
	wantSpaceBusy(t, "a person's launch at the root", rec, "")
	if !strings.Contains(rec.Body.String(), child.Name) {
		t.Fatalf("the refusal does not name the child: %s", rec.Body)
	}
	p.stop(child.Name)
	p.made(p.post(p.body(nil, map[string]any{"dir": seat, "title": "after"}), ""))
}

// The seat is held from before the folder exists until the child's meta is published.
func TestSubfolderSeatIsHeldWhileTheChildStarts(t *testing.T) {
	p := newSubdirProbe(t)
	h := holdLaunches()
	hl, done := h.start(t, p.createProbe, "Research", false, p.body(map[string]any{"folder": p.own.Folder, "new_subdir": "research"}, nil))
	seat := filepath.Join(p.own.Dir, "research")
	rec := p.post(p.body(nil, map[string]any{"dir": seat}), "")
	wantRefusal(t, "a spawn into a seat being started", rec, 409, "spawn_working_copy_busy")
	if !strings.Contains(rec.Body.String(), "Research") {
		t.Fatalf("the refusal does not name the create in flight: %s", rec.Body)
	}
	p.stop("parent1")
	wantSpaceBusy(t, "a person's launch at the root", p.post(map[string]any{"kind": "claude", "space": map[string]any{"folder": p.own.Folder}}, ""), "Research")
	hl.open()
	p.made(<-done)
	wantNoSpaceLaunches(t)
}

// A child whose folder is gone is not started at all: CWD's usual fall-back is the folder its
// parent works in. The flag that says so follows the slot through a recreate, a fork and a move.
func TestSubfolderChildNeverStartsInTheParentsFolder(t *testing.T) {
	p := newSubdirProbe(t)
	m := p.made(p.spawnIn("research"))
	seat := filepath.Join(p.own.Dir, "research")
	start := func(m session.Meta) *SpawnRefusal {
		release, ref := reserveLaunch(m, &m)
		if release != nil {
			release()
		}
		return ref
	}
	if ref := start(m); ref != nil {
		t.Fatalf("a start with the folder there = %+v", ref)
	}
	if err := os.Remove(seat); err != nil {
		t.Fatal(err)
	}
	if ref := start(m); ref == nil || ref.Code != errCodeSpaceSubdirGone || ref.Status != http.StatusConflict {
		t.Fatalf("a start without the folder = %+v, want %s", ref, errCodeSpaceSubdirGone)
	}
	if got := m.CWD(); got != seat {
		t.Fatalf("CWD without the folder = %q, want %q", got, seat)
	}
	if got := session.CWDForUUID(session.UUID(m.Dir, m.Name)); got != seat {
		t.Fatalf("the sid's directory = %q, want %q", got, seat)
	}
	// Any other session with a Subdir falls back as before.
	plain := m
	plain.SubdirOwned = false
	if ref := start(plain); ref != nil || plain.CWD() != p.own.Dir {
		t.Fatalf("a plain subdir session = %+v cwd %q, want a start at the root", ref, plain.CWD())
	}
	if !forkMeta(m, "forked", "", "", "").SubdirOwned || !moveCreateReq(m, moveRecord{}).subdirOwned {
		t.Fatal("a fork or a move lost SubdirOwned")
	}

	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/sessions/"+m.Name+"/recreate", nil)
	r.SetPathValue("name", m.Name)
	HandleRecreateSession(rec, r)
	wantRefusal(t, "a recreate without the folder", rec, 409, errCodeSpaceSubdirGone)
	if err := os.Mkdir(seat, 0o755); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	HandleRecreateSession(rec, r)
	if rec.Code >= 300 {
		t.Fatalf("a recreate with the folder back = %d %s", rec.Code, rec.Body)
	}
	owned := 0
	for _, s := range session.ListMetas() {
		if !s.Archived && s.Subdir == "research" && s.SubdirOwned {
			owned++
		}
	}
	if owned != 1 {
		t.Fatalf("%d live slots own the folder after the recreate, want 1", owned)
	}
}

// A create that failed after making the folder keeps it, so the name is taken for the next one.
func TestFailedSubfolderCreateKeepsTheFolder(t *testing.T) {
	p := newSubdirProbe(t)
	launchTmuxFn = func(session.Meta, bool) error { return http.ErrHandlerTimeout }
	if rec := p.spawnIn("research"); rec.Code < 400 {
		t.Fatalf("a launch that fails = %d", rec.Code)
	}
	wantNoSpaceLaunches(t)
	wantRefusal(t, "the same name again", p.spawnIn("research"), 409, errCodeSpaceSubdirExists)
}

func TestCreateFingerprintSeesTheSubfolder(t *testing.T) {
	key := func(sub string) string {
		return createIdempotencyKey(&CreateReq{ReportTo: "c", Space: &SpaceTarget{Folder: "f", NewSubdir: sub}})
	}
	if key("a") == key("b") || key("a") == key("") || key("a") != key("a") {
		t.Fatal("the fingerprint does not follow new_subdir")
	}
}

// Every way a stopped child starts again holds its seat too, though none is in the in-flight table
// of creates: the reservation every launch takes carries it (gitx.Launch.Seat).
func TestSubfolderSeatIsHeldWhileTheChildRestarts(t *testing.T) {
	p := newSubdirProbe(t)
	child := p.made(p.post(p.body(map[string]any{"folder": p.own.Folder, "new_subdir": "research"}, map[string]any{"title": "Research"}), ""))
	p.stop(child.Name)
	seat := filepath.Join(p.own.Dir, "research")
	deep := filepath.Join(seat, "deep")
	if err := os.Mkdir(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	refusedInSeat := func(what string) {
		t.Helper()
		for _, dir := range []string{seat, deep} {
			wantRefusal(t, what+": a spawn into "+dir, p.post(p.body(nil, map[string]any{"dir": dir}), ""), 409, "spawn_working_copy_busy")
		}
	}
	// What a start, a Managed resume, a fork, a move and a chat start hold while they launch.
	release, ref := reserveLaunch(child, &child)
	if ref != nil {
		t.Fatalf("reserve = %+v", ref)
	}
	refusedInSeat("a start under way")
	release()

	hl := &heldLaunch{reached: make(chan struct{}), release: make(chan struct{})}
	h := holdLaunches()
	h.by["Research"] = hl
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/sessions/"+child.Name+"/recreate", nil)
		r.SetPathValue("name", child.Name)
		HandleRecreateSession(rec, r)
		done <- rec
	}()
	select {
	case <-hl.reached:
	case rec := <-done:
		t.Fatalf("the recreate ended before its launch: %d %s", rec.Code, rec.Body)
	}
	refusedInSeat("a recreate under way")
	hl.open()
	if rec := <-done; rec.Code >= 300 {
		t.Fatalf("recreate = %d %s", rec.Code, rec.Body)
	}
}

// The start endpoint and a Managed resume answer the missing folder themselves.
func TestStartEndpointsRefuseAChildWithoutItsFolder(t *testing.T) {
	p := newSubdirProbe(t)
	m := session.Meta{Name: "gone1", Kind: session.KindClaude, Dir: p.own.Dir, Subdir: "gone", SubdirOwned: true}
	p.meta(m)
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/sessions/gone1/start", nil)
	r.SetPathValue("name", "gone1")
	HandleStartSession(rec, r)
	wantRefusal(t, "start", rec, 409, errCodeSpaceSubdirGone)

	m.Name, m.Kind, m.Driver = "gone2", session.KindCodex, session.DriverManaged
	p.meta(m)
	var ref *StartRefusalError
	if _, err := managed.ReserveLaunch(m); !errors.As(err, &ref) || ref.Ref.Code != errCodeSpaceSubdirGone {
		t.Fatalf("a reconcile's reservation = %v, want %s", err, errCodeSpaceSubdirGone)
	}
	// lcpp: the one kind whose conversation can be seeded without its CLI, which a fork needs first.
	p.meta(session.Meta{Name: "gone3", Kind: session.KindLcpp, Model: "m", Driver: session.DriverManaged, Dir: p.own.Dir, Subdir: "gone", SubdirOwned: true})
	if _, err := lcpp.Open(session.UUID(p.own.Dir, "gone3")).AppendUser("hello"); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, "fork", callHandler(HandleForkSession, http.MethodPost, "gone3", ""), 409, errCodeSpaceSubdirGone)
	ref = nil
	if _, err := resumeManaged(managedDrivers[session.KindCodex], m); !errors.As(err, &ref) || ref.Ref.Code != errCodeSpaceSubdirGone {
		t.Fatalf("a managed resume = %v, want %s", err, errCodeSpaceSubdirGone)
	}
}

// The way several agents work in one of these folders on purpose is the explicit share.
func TestExplicitShareOfARunningChildsFolder(t *testing.T) {
	p := newSubdirProbe(t)
	p.made(p.spawnIn("research"))
	at := func(share bool) *httptest.ResponseRecorder {
		return p.post(p.body(map[string]any{"folder": p.own.Folder}, map[string]any{"subdir": "research", "allow_shared_working_copy": share, "title": "second"}), "")
	}
	if rec := at(false); rec.Code != http.StatusConflict {
		t.Fatalf("without the opt-in = %d %s, want 409", rec.Code, rec.Body)
	}
	if m := p.made(at(true)); m.Subdir != "research" || m.SubdirOwned {
		t.Fatalf("shared child = subdir %q owned %v, want the folder without owning it", m.Subdir, m.SubdirOwned)
	}
}

func TestSpaceSubdirNeedsAParentStartedByACanonicalPath(t *testing.T) {
	p := newSubdirProbe(t)
	alias := filepath.Join(p.home, "alias")
	if err := os.Symlink(p.own.Dir, alias); err != nil {
		t.Fatal(err)
	}
	p.meta(session.Meta{Name: "parent1", Kind: session.KindClaude, Dir: alias, Origin: session.OriginUser})
	wantRefusal(t, "a parent started through a link", p.spawnIn("x"), 409, errCodeSpaceSubdirNotOwn)
}

// The credential policy's late judgement is only for a create that makes nothing on disk.
func TestNewSubfolderIsNotJudgedInPlace(t *testing.T) {
	in := func(sp *SpaceTarget) bool { return (&createRun{req: &CreateReq{Space: sp}}).canJudgeInPlace() }
	if !in(&SpaceTarget{Folder: "f"}) || in(&SpaceTarget{Folder: "f", NewSubdir: "x"}) || in(&SpaceTarget{}) {
		t.Fatal("a create that makes its folder must be judged before it does")
	}
}
