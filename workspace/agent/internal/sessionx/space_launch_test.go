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
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
)

// A subdir in a space must stay in that space with symlinks followed: the busy and being-deleted
// tests looked at the space, so a link out of it (into another space) would put an agent in a
// folder nobody checked. A plain folder and a link that stays inside still work, by space and by
// dir alike, and the refusal writes no meta (#5577).
func TestCreateInASpaceRefusesASubdirLinkedOutOfIt(t *testing.T) {
	p := newCreateProbe(t)
	launchTmuxFn = func(session.Meta, bool) error { return nil }
	sp, err := spacex.Create("here")
	if err != nil {
		t.Fatal(err)
	}
	other, err := spacex.Create("there")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sp.Dir, "notes", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other.Dir, filepath.Join(sp.Dir, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(sp.Dir, "notes"), filepath.Join(sp.Dir, "in")); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(p.home, "alias")
	if err := os.Symlink(sp.Dir, alias); err != nil {
		t.Fatal(err)
	}
	// ~/spaces/link -> ~/elsewhere/child, and ~/elsewhere has a folder named like the space whose
	// own "out" leads to the other space too.
	elsewhere := filepath.Join(p.home, "elsewhere")
	for _, d := range []string{filepath.Join(elsewhere, "child"), filepath.Join(elsewhere, sp.Folder)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(elsewhere, "child"), filepath.Join(spacex.Root(), "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other.Dir, filepath.Join(elsewhere, sp.Folder, "out")); err != nil {
		t.Fatal(err)
	}
	// ~/elsewhere/up -> a plain folder in the spaces root, so `up/..` is the spaces root.
	if err := os.MkdirAll(filepath.Join(spacex.Root(), "plain"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(spacex.Root(), "plain"), filepath.Join(elsewhere, "up")); err != nil {
		t.Fatal(err)
	}
	// A busy space B is what the outward link would reach.
	p.meta(session.Meta{Name: "busy", Kind: session.KindClaude, Dir: other.Dir, Origin: session.OriginUser})
	live := map[string]bool{"busy": true}
	sessionAliveFn = func(m session.Meta) bool { return live[m.Name] }

	// Concatenated, not Joined: Join would clean the `..` away before the code under test sees it.
	cases := []struct {
		name   string
		body   map[string]any
		status int
	}{
		{"plain folder by space", map[string]any{"space": map[string]any{"folder": sp.Folder}, "subdir": "notes/deep"}, http.StatusCreated},
		{"inward link by space", map[string]any{"space": map[string]any{"folder": sp.Folder}, "subdir": "in/deep"}, http.StatusCreated},
		{"outward link by space", map[string]any{"space": map[string]any{"folder": sp.Folder}, "subdir": "out"}, http.StatusBadRequest},
		{"outward link with allow_busy", map[string]any{"space": map[string]any{"folder": sp.Folder, "allow_busy": true}, "subdir": "out"}, http.StatusBadRequest},
		{"plain folder by dir", map[string]any{"dir": sp.Dir, "subdir": "notes"}, http.StatusCreated},
		{"outward link by dir", map[string]any{"dir": sp.Dir, "subdir": "out"}, http.StatusBadRequest},
		{"outward link by an alias of the space", map[string]any{"dir": alias, "subdir": "out"}, http.StatusBadRequest},
		// The launch Joins dir and subdir, which drops `link/..`: this runs in the space's own "out".
		{"outward link past link/.. into the space", map[string]any{"dir": spacex.Root() + "/link/../" + sp.Folder, "subdir": "out"}, http.StatusBadRequest},
		// And this one runs in ~/elsewhere/<folder>/out, no space, though `up/..` resolves to the
		// spaces root: a linked subdir there is the folder's own business, as before.
		{"linked subdir past up/.. outside spaces", map[string]any{"dir": elsewhere + "/up/../" + sp.Folder, "subdir": "out"}, http.StatusCreated},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Each create may leave a session; none of them makes the space busy here.
			metas := len(session.ListMetas())
			tc.body["kind"] = "claude"
			rec := p.post(tc.body, "")
			if rec.Code != tc.status {
				t.Fatalf("create = %d %s, want %d", rec.Code, rec.Body, tc.status)
			}
			if tc.status != http.StatusBadRequest {
				return
			}
			if code := spaceErrCode(t, rec.Body.Bytes()); code != "bad_subdir" || !strings.Contains(rec.Body.String(), "space") {
				t.Fatalf("refusal = %s, want bad_subdir naming the space", rec.Body)
			}
			if got := len(session.ListMetas()); got != metas {
				t.Fatalf("the refused create wrote a meta: %d -> %d", metas, got)
			}
		})
	}

	// A busy space still answers the bad subdir first: "here anyway" would not make it valid.
	p.meta(session.Meta{Name: "resident", Kind: session.KindClaude, Dir: sp.Dir, Origin: session.OriginUser})
	live["resident"] = true
	rec := p.post(map[string]any{"kind": "claude", "space": map[string]any{"folder": sp.Folder}, "subdir": "out"}, "")
	if rec.Code != http.StatusBadRequest || spaceErrCode(t, rec.Body.Bytes()) != "bad_subdir" {
		t.Fatalf("outward subdir in a busy space = %d %s, want 400 bad_subdir", rec.Code, rec.Body)
	}

	// Outside a space a subdir link is the working copy's own business, as before.
	if err := os.Symlink(other.Dir, filepath.Join(p.repo, "out")); err != nil {
		t.Fatal(err)
	}
	if rec := p.post(map[string]any{"kind": "claude", "dir": p.repo, "subdir": "out"}, ""); rec.Code != http.StatusCreated {
		t.Fatalf("a linked subdir in a repository = %d %s, want 201", rec.Code, rec.Body)
	}
}

// heldLaunch is one create whose launch is held until open, so other creates can arrive while it
// is between its busy test and its meta's publication.
type heldLaunch struct {
	reached chan struct{}
	release chan struct{}
	fail    bool
	once    sync.Once
}

func (h *heldLaunch) open() { h.once.Do(func() { close(h.release) }) }

// launchHolds holds the launch of every create whose title it was given; others launch at once.
type launchHolds struct {
	mu sync.Mutex
	by map[string]*heldLaunch
}

func holdLaunches() *launchHolds {
	h := &launchHolds{by: map[string]*heldLaunch{}}
	launchTmuxFn = func(m session.Meta, _ bool) error {
		h.mu.Lock()
		hl := h.by[m.Title]
		h.mu.Unlock()
		if hl == nil {
			return nil
		}
		close(hl.reached)
		<-hl.release
		if hl.fail {
			return errors.New("probe: launch refused")
		}
		return nil
	}
	return h
}

// start posts body titled title in the background and waits until its launch is held. A cleanup
// opens it and waits for the handler, so a test that fails meanwhile leaves no create behind.
func (h *launchHolds) start(t *testing.T, p *createProbe, title string, fail bool, body map[string]any) (*heldLaunch, <-chan *httptest.ResponseRecorder) {
	t.Helper()
	hl := &heldLaunch{reached: make(chan struct{}), release: make(chan struct{}), fail: fail}
	h.mu.Lock()
	h.by[title] = hl
	h.mu.Unlock()
	body["title"] = title
	done := make(chan *httptest.ResponseRecorder, 1)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		done <- p.post(body, "")
	}()
	t.Cleanup(func() {
		hl.open()
		<-ended
	})
	select {
	case <-hl.reached:
	case rec := <-done:
		t.Fatalf("create %q ended before its launch: %d %s", title, rec.Code, rec.Body)
	case <-time.After(10 * time.Second):
		t.Fatalf("create %q never reached its launch", title)
	}
	return hl, done
}

func wantSpaceBusy(t *testing.T, what string, rec *httptest.ResponseRecorder, display string) {
	t.Helper()
	var e struct {
		Error struct{ Code, Message, Session, Display string } `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	if rec.Code != http.StatusConflict || e.Error.Code != "space_busy" {
		t.Fatalf("%s = %d %s, want 409 space_busy", what, rec.Code, rec.Body)
	}
	if display != "" && (e.Error.Display != display || e.Error.Session != "" || !strings.Contains(e.Error.Message, display)) {
		t.Fatalf("%s names %+v, want the create in flight %q", what, e.Error, display)
	}
}

func wantNoSpaceLaunches(t *testing.T) {
	t.Helper()
	spaceLaunches.Lock()
	defer spaceLaunches.Unlock()
	if n := len(spaceLaunches.inFlight); n != 0 {
		t.Fatalf("reservations left after every create ended: %v", spaceLaunches.inFlight)
	}
}

// Two creates reaching one idle space at once: the one that arrives while the other is still
// launching is refused with 409 space_busy, before its meta could exist, and names the create in
// flight. "Here anyway" and a shell still start (#5577).
func TestConcurrentCreatesInOneSpace(t *testing.T) {
	p := newCreateProbe(t)
	sp, err := spacex.Create("shared")
	if err != nil {
		t.Fatal(err)
	}
	h := holdLaunches()
	space := map[string]any{"folder": sp.Folder}
	first, done := h.start(t, p, "First run", false, map[string]any{"kind": "claude", "space": space})

	wantSpaceBusy(t, "second create", p.post(map[string]any{"kind": "codex", "space": space}, ""), "First run")
	// A spawned child without the shared-copy opt-in meets the create in flight too.
	rec := p.post(spawn("parent1", map[string]any{"space": space}), "")
	wantSpaceBusy(t, "spawn", rec, "First run")
	if strings.Contains(rec.Body.String(), "allow_busy") {
		t.Fatalf("a spawn's refusal offers allow_busy, which cannot let it in: %s", rec.Body)
	}
	if rec := p.post(map[string]any{"kind": "shell", "space": space}, ""); rec.Code != http.StatusCreated {
		t.Fatalf("a shell next to a create in flight = %d %s, want 201", rec.Code, rec.Body)
	}
	if rec := p.post(map[string]any{"kind": "claude", "space": map[string]any{"folder": sp.Folder, "allow_busy": true}}, ""); rec.Code != http.StatusCreated {
		t.Fatalf("allow_busy next to a create in flight = %d %s, want 201", rec.Code, rec.Body)
	}
	// A create that names the space by dir is not held to the busy test, as before.
	if rec := p.post(map[string]any{"kind": "claude", "dir": sp.Dir}, ""); rec.Code != http.StatusCreated {
		t.Fatalf("a create by dir next to a create in flight = %d %s, want 201", rec.Code, rec.Body)
	}

	first.open()
	if rec := <-done; rec.Code != http.StatusCreated {
		t.Fatalf("first create = %d %s, want 201", rec.Code, rec.Body)
	}
	// Published and stopped since: the space is free again, so the reservation is gone too.
	if rec := p.post(map[string]any{"kind": "codex", "space": space}, ""); rec.Code != http.StatusCreated {
		t.Fatalf("create once the first was published = %d %s, want 201", rec.Code, rec.Body)
	}
	wantNoSpaceLaunches(t)
}

// A create that names the space by dir, by its own path or by an alias, is still a create in
// flight there: a create naming it by folder meanwhile is refused.
func TestCreateByDirReservesTheSpace(t *testing.T) {
	p := newCreateProbe(t)
	sp, err := spacex.Create("shared")
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(p.home, "alias")
	if err := os.Symlink(sp.Dir, alias); err != nil {
		t.Fatal(err)
	}
	h := holdLaunches()
	for _, tc := range []struct{ title, dir string }{{"By path", sp.Dir}, {"By alias", alias}} {
		title, dir := tc.title, tc.dir
		held, done := h.start(t, p, title, false, map[string]any{"kind": "claude", "dir": dir})
		wantSpaceBusy(t, "create by folder next to "+dir, p.post(map[string]any{"kind": "codex", "space": map[string]any{"folder": sp.Folder}}, ""), title)
		held.open()
		if rec := <-done; rec.Code != http.StatusCreated {
			t.Fatalf("create by %s = %d %s, want 201", dir, rec.Code, rec.Body)
		}
	}
	wantNoSpaceLaunches(t)
}

// With several creates in flight, a refusal names one that is still in flight, not one that has
// ended.
func TestSpaceBusyNamesACreateStillInFlight(t *testing.T) {
	p := newCreateProbe(t)
	sp, err := spacex.Create("shared")
	if err != nil {
		t.Fatal(err)
	}
	h := holdLaunches()
	first, firstDone := h.start(t, p, "First", true, map[string]any{"kind": "claude", "space": map[string]any{"folder": sp.Folder}})
	second, secondDone := h.start(t, p, "Second", false, map[string]any{"kind": "claude", "space": map[string]any{"folder": sp.Folder, "allow_busy": true}})
	first.open()
	if rec := <-firstDone; rec.Code == http.StatusCreated {
		t.Fatalf("first create = %d, want its launch to fail", rec.Code)
	}
	wantSpaceBusy(t, "create next to Second", p.post(map[string]any{"kind": "codex", "space": map[string]any{"folder": sp.Folder}}, ""), "Second")
	second.open()
	if rec := <-secondDone; rec.Code != http.StatusCreated {
		t.Fatalf("second create = %d %s, want 201", rec.Code, rec.Body)
	}
	wantNoSpaceLaunches(t)
}

// A create that gives up after reserving the space leaves no reservation behind.
func TestFailedCreateReleasesTheSpace(t *testing.T) {
	p := newCreateProbe(t)
	sp, err := spacex.Create("kept")
	if err != nil {
		t.Fatal(err)
	}
	h := holdLaunches()
	space := map[string]any{"folder": sp.Folder}
	held, done := h.start(t, p, "Doomed", true, map[string]any{"kind": "claude", "space": space})
	held.open()
	if rec := <-done; rec.Code == http.StatusCreated {
		t.Fatalf("first create = %d, want its launch to fail", rec.Code)
	}
	if rec := p.post(map[string]any{"kind": "claude", "space": space}, ""); rec.Code != http.StatusCreated {
		t.Fatalf("create after a failed one = %d %s, want 201", rec.Code, rec.Body)
	}
	wantNoSpaceLaunches(t)
}

// A space this create just made is reserved before its launch: a create naming it by folder while
// the maker is still launching is refused.
func TestCreateInANewSpaceReservesIt(t *testing.T) {
	p := newCreateProbe(t)
	h := holdLaunches()
	held, done := h.start(t, p, "Maker", false, map[string]any{"kind": "claude", "space": map[string]any{"name": "fresh"}})
	sps, err := spacex.List()
	if err != nil || len(sps) != 1 {
		t.Fatalf("spaces = %+v, %v", sps, err)
	}
	wantSpaceBusy(t, "create in a space being started", p.post(map[string]any{"kind": "claude", "space": map[string]any{"folder": sps[0].Folder}}, ""), "Maker")
	held.open()
	if rec := <-done; rec.Code != http.StatusCreated {
		t.Fatalf("first create = %d %s, want 201", rec.Code, rec.Body)
	}
	wantNoSpaceLaunches(t)
}

// The busy test of one space runs outside the reservation lock: a liveness probe stuck on a
// session in space A does not hold up a create into space B.
func TestSlowBusyTestDoesNotStallOtherSpaces(t *testing.T) {
	p := newCreateProbe(t)
	launchTmuxFn = func(session.Meta, bool) error { return nil }
	a, err := spacex.Create("a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := spacex.Create("b")
	if err != nil {
		t.Fatal(err)
	}
	p.meta(session.Meta{Name: "slow", Kind: session.KindClaude, Dir: a.Dir, Origin: session.OriginUser})
	probing, unstick := make(chan struct{}), make(chan struct{})
	var probeOnce, unstickOnce sync.Once
	sessionAliveFn = func(m session.Meta) bool {
		if m.Name != "slow" {
			return false
		}
		probeOnce.Do(func() { close(probing) })
		<-unstick
		return false
	}
	aDone := make(chan *httptest.ResponseRecorder, 1)
	aEnded := make(chan struct{})
	go func() {
		defer close(aEnded)
		aDone <- p.post(map[string]any{"kind": "claude", "space": map[string]any{"folder": a.Folder}}, "")
	}()
	t.Cleanup(func() {
		unstickOnce.Do(func() { close(unstick) })
		<-aEnded
	})
	select {
	case <-probing:
	case <-time.After(10 * time.Second):
		t.Fatal("the create into A never probed its session")
	}
	bDone := make(chan *httptest.ResponseRecorder, 1)
	bEnded := make(chan struct{})
	go func() {
		defer close(bEnded)
		bDone <- p.post(map[string]any{"kind": "claude", "space": map[string]any{"folder": b.Folder}}, "")
	}()
	t.Cleanup(func() {
		unstickOnce.Do(func() { close(unstick) })
		<-bEnded
	})
	select {
	case rec := <-bDone:
		if rec.Code != http.StatusCreated {
			t.Fatalf("create into B = %d %s, want 201", rec.Code, rec.Body)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the create into B waited for A's busy test")
	}
	unstickOnce.Do(func() { close(unstick) })
	if rec := <-aDone; rec.Code != http.StatusCreated {
		t.Fatalf("create into A = %d %s, want 201", rec.Code, rec.Body)
	}
}

// A spawn without the shared-copy opt-in passed its guard on the metas published then. A session
// published in the space after that guard read, by a create that has also left the reservations,
// is still caught: the spawn runs the busy test once it holds its own entry.
func TestSpawnIntoASpaceSeesASessionPublishedAfterItsGuard(t *testing.T) {
	p := newCreateProbe(t)
	launchTmuxFn = func(session.Meta, bool) error { return nil }
	sp, err := spacex.Create("shared")
	if err != nil {
		t.Fatal(err)
	}
	p.meta(session.Meta{Name: "late", Kind: session.KindClaude, Dir: sp.Dir, Origin: session.OriginUser})
	// The first read of "late" is the spawn guard's: not running yet. Every later read: running.
	var mu sync.Mutex
	reads := 0
	sessionAliveFn = func(m session.Meta) bool {
		if m.Name != "late" {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		reads++
		return reads > 1
	}
	rec := p.post(spawn("parent1", map[string]any{"space": map[string]any{"folder": sp.Folder}}), "")
	if rec.Code != http.StatusConflict || spaceErrCode(t, rec.Body.Bytes()) != "space_busy" || !strings.Contains(rec.Body.String(), `"session":"late"`) {
		t.Fatalf("spawn next to a session published after its guard = %d %s, want 409 space_busy naming late", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "allow_busy") {
		t.Fatalf("a spawn's refusal offers allow_busy, which cannot let it in: %s", rec.Body)
	}
	if reads < 2 {
		t.Fatalf("the session was read %d time(s); the case needs the guard's read and the busy test's", reads)
	}
	wantNoSpaceLaunches(t)
}

// A busy test that panics (the HTTP server recovers the handler) leaves no create in flight
// behind: the next create into the space starts.
func TestPanicInTheBusyTestReleasesTheSpace(t *testing.T) {
	p := newCreateProbe(t)
	launchTmuxFn = func(session.Meta, bool) error { return nil }
	sp, err := spacex.Create("shared")
	if err != nil {
		t.Fatal(err)
	}
	p.meta(session.Meta{Name: "odd", Kind: session.KindClaude, Dir: sp.Dir, Origin: session.OriginUser})
	sessionAliveFn = func(m session.Meta) bool {
		if m.Name == "odd" {
			panic("probe: liveness probe failed")
		}
		return false
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the busy test did not panic")
			}
		}()
		p.post(map[string]any{"kind": "claude", "space": map[string]any{"folder": sp.Folder}}, "")
	}()
	wantNoSpaceLaunches(t)
	sessionAliveFn = func(session.Meta) bool { return false }
	if rec := p.post(map[string]any{"kind": "claude", "space": map[string]any{"folder": sp.Folder}}, ""); rec.Code != http.StatusCreated {
		t.Fatalf("create after the panic = %d %s, want 201", rec.Code, rec.Body)
	}
}

// After ~/spaces is pointed at another real folder, a stale resolution of that root must not
// decide which launches are guarded: the space named by folder is busy-tested, the new target's
// space is one when named by dir (its subdir judged, its create reserved), and the old target's
// copy, no longer under ~/spaces, is a plain folder again.
func TestCreateAfterTheSpacesRootMoved(t *testing.T) {
	p := newCreateProbe(t)
	launchTmuxFn = func(session.Meta, bool) error { return nil }
	realA, realB := filepath.Join(p.home, "real-a"), filepath.Join(p.home, "real-b")
	if err := os.MkdirAll(realA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realA, spacex.Root()); err != nil {
		t.Fatal(err)
	}
	sp, err := spacex.Create("moved")
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(p.home, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(sp.Dir, "out")); err != nil {
		t.Fatal(err)
	}
	// Resolve the root once through the old target, then point ~/spaces at a copy of the space in
	// a new one, leaving the old one in place.
	oldDir := filepath.Join(realA, sp.Folder)
	if f := spacex.FolderOf(oldDir); f != sp.Folder {
		t.Fatalf("FolderOf through the old root = %q, want %q", f, sp.Folder)
	}
	newDir := filepath.Join(realB, sp.Folder)
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker, err := os.ReadFile(filepath.Join(oldDir, spacex.MarkerFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newDir, spacex.MarkerFile), marker, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(newDir, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(spacex.Root()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realB, spacex.Root()); err != nil {
		t.Fatal(err)
	}

	for _, dir := range []string{sp.Dir, newDir} {
		rec := p.post(map[string]any{"kind": "claude", "dir": dir, "subdir": "out"}, "")
		if rec.Code != http.StatusBadRequest || spaceErrCode(t, rec.Body.Bytes()) != "bad_subdir" {
			t.Fatalf("outward subdir by dir %s = %d %s, want 400 bad_subdir", dir, rec.Code, rec.Body)
		}
	}
	if rec := p.post(map[string]any{"kind": "claude", "dir": oldDir, "subdir": "out"}, ""); rec.Code != http.StatusCreated {
		t.Fatalf("linked subdir in the old target's folder = %d %s, want 201", rec.Code, rec.Body)
	}
	h := holdLaunches()
	held, done := h.start(t, p, "By dir", false, map[string]any{"kind": "claude", "dir": sp.Dir})
	wantSpaceBusy(t, "create by folder next to a create by dir", p.post(map[string]any{"kind": "codex", "space": map[string]any{"folder": sp.Folder}}, ""), "By dir")
	held.open()
	if rec := <-done; rec.Code != http.StatusCreated {
		t.Fatalf("create by dir = %d %s, want 201", rec.Code, rec.Body)
	}

	p.meta(session.Meta{Name: "resident", Kind: session.KindClaude, Dir: sp.Dir, Origin: session.OriginUser})
	sessionAliveFn = func(m session.Meta) bool { return m.Name == "resident" }
	rec := p.post(map[string]any{"kind": "claude", "space": map[string]any{"folder": sp.Folder}}, "")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"session":"resident"`) {
		t.Fatalf("create by folder after the root moved = %d %s, want 409 space_busy naming resident", rec.Code, rec.Body)
	}
	wantNoSpaceLaunches(t)
}

// The reservation goes by the root and folder the subdir check judged on, not by a fresh
// resolution of ~/spaces: with the link re-pointed between the two, the create still holds the
// space it was judged in. Resolving again would find no space at that root and hold nothing.
func TestReserveSpaceUsesTheResolutionItWasGiven(t *testing.T) {
	p := newCreateProbe(t)
	realA, realB := filepath.Join(p.home, "real-a"), filepath.Join(p.home, "real-b")
	for _, d := range []string{realA, realB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(realA, spacex.Root()); err != nil {
		t.Fatal(err)
	}
	sp, err := spacex.Create("judged")
	if err != nil {
		t.Fatal(err)
	}
	root := launchRootKey(sp.Dir, "")
	folder := spacex.FolderOfReal(root)
	if folder != sp.Folder {
		t.Fatalf("FolderOfReal(%s) = %q, want %q", root, folder, sp.Folder)
	}
	if err := os.Remove(spacex.Root()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realB, spacex.Root()); err != nil {
		t.Fatal(err)
	}

	run := &createRun{w: httptest.NewRecorder(), r: httptest.NewRequest(http.MethodPost, "/sessions", nil),
		req: &CreateReq{Kind: "claude", Dir: sp.Dir}}
	ok := run.reserveSpace(root, folder)
	if run.releaseSpace != nil {
		// Released even when an assertion below fails: the map is process-wide.
		defer run.releaseSpace()
	}
	if !ok || run.releaseSpace == nil {
		t.Fatalf("no reservation after the root moved: ok = %v, releaseSpace nil = %v", ok, run.releaseSpace == nil)
	}
	spaceLaunches.Lock()
	held := len(spaceLaunches.inFlight[root])
	spaceLaunches.Unlock()
	if held != 1 {
		t.Fatalf("reservations at %s = %d, want 1", root, held)
	}
}
