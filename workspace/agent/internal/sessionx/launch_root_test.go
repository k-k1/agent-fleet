package sessionx

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/managed"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
)

// repointFixture is two spaces and a link that led into the first and now leads into the second:
// the state a process that entered A through the link is left in when the link is re-pointed.
type repointFixture struct {
	a, b spacex.Space
	link string
}

func newRepointFixture(t *testing.T) repointFixture {
	t.Helper()
	a, err := spacex.Create("held")
	if err != nil {
		t.Fatal(err)
	}
	b, err := spacex.Create("resumed")
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(paths.HomeDir(), "current")
	if err := os.Symlink(a.Dir, link); err != nil {
		t.Fatal(err)
	}
	return repointFixture{a: a, b: b, link: link}
}

func (f repointFixture) repoint(t *testing.T) {
	t.Helper()
	if err := os.Remove(f.link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.b.Dir, f.link); err != nil {
		t.Fatal(err)
	}
}

func realOf(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A running process stays in the folder it entered when the link it was started through is
// re-pointed: the busy guard counts it in A, and not in B, from the root recorded at launch (#5303).
func TestBusyGuardFollowsTheRecordedRootAfterARepoint(t *testing.T) {
	newCreateProbe(t)
	f := newRepointFixture(t)
	m := session.Meta{Name: "held", Kind: session.KindClaude, Dir: f.link}
	stampLaunchRoot(&m)
	if want := realOf(t, f.a.Dir); m.LaunchRoot != want {
		t.Fatalf("stamped root = %q, want %q", m.LaunchRoot, want)
	}
	session.WriteMeta(m)
	sessionAliveFn = func(session.Meta) bool { return true }
	f.repoint(t)

	if got, busy := spaceBusySession(f.a.Dir); !busy || got.Name != "held" {
		t.Errorf("space A busy = %q, %v: the process still holds the folder it entered", got.Name, busy)
	}
	if got, busy := spaceBusySession(f.b.Dir); busy {
		t.Errorf("space B busy by %q: the process never entered it", got.Name)
	}
}

// Without a recorded root (a row from before the field) the root is derived from Dir as it
// resolves now, as it was.
func TestBusyGuardWithoutARecordedRootResolvesDirNow(t *testing.T) {
	newCreateProbe(t)
	f := newRepointFixture(t)
	session.WriteMeta(session.Meta{Name: "old-row", Kind: session.KindClaude, Dir: f.link})
	sessionAliveFn = func(session.Meta) bool { return true }
	f.repoint(t)
	if got, busy := spaceBusySession(f.b.Dir); !busy || got.Name != "old-row" {
		t.Errorf("space B busy = %q, %v, want the row Dir resolves into now", got.Name, busy)
	}
	if _, busy := spaceBusySession(f.a.Dir); busy {
		t.Error("space A busy by a row with no recorded root whose link leaves it")
	}
}

// A running row's wire space names the space its process entered; a stopped row's names where Dir
// leads now, since its next launch enters that. A Subdir row is read as before.
func TestWireSpaceOfARunningRowIsTheEnteredRoot(t *testing.T) {
	newCreateProbe(t)
	f := newRepointFixture(t)
	m := session.Meta{Name: "held", Kind: session.KindClaude, Dir: f.link}
	stampLaunchRoot(&m)
	f.repoint(t)

	if got := spaceWireOf(m, true); got == nil || *got != f.a.Folder {
		t.Errorf("running wire space = %v, want %q", got, f.a.Folder)
	}
	if got := spaceWireOf(m, false); got == nil || *got != f.b.Folder {
		t.Errorf("stopped wire space = %v, want %q", got, f.b.Folder)
	}
	// Judged as recorded even when Dir no longer resolves: the process is still where it was.
	if err := os.Remove(f.link); err != nil {
		t.Fatal(err)
	}
	if got := spaceWireOf(m, true); got == nil || *got != f.a.Folder {
		t.Errorf("running wire space with a dangling Dir = %v, want %q", got, f.a.Folder)
	}
	if got := spaceWireOf(m, false); got != nil {
		t.Errorf("stopped wire space with a dangling Dir = %q, want absent", *got)
	}
	// A recorded root outside every space is stated, not left to the stored place.
	out := session.Meta{Name: "outside", Kind: session.KindClaude, Dir: f.link, LaunchRoot: paths.HomeDir()}
	if got := spaceWireOf(out, true); got == nil || *got != "" {
		t.Errorf("running wire space outside every space = %v, want an explicit empty", got)
	}
	sub := session.Meta{Name: "sub", Kind: session.KindClaude, Dir: f.b.Dir, Subdir: "x", LaunchRoot: realOf(t, f.a.Dir)}
	if got := spaceWireOf(sub, true); got == nil || *got != f.b.Folder {
		t.Errorf("running subdir wire space = %v, want %q (the raw dir, as before)", got, f.b.Folder)
	}
}

// The wire states that a row's space came from the process's own root, so the Console can trust it
// over the stored place. Only a live row without a Subdir whose launch recorded a root says so.
func TestWireStatesWhenSpaceIsTheEnteredRoot(t *testing.T) {
	newCreateProbe(t)
	f := newRepointFixture(t)
	m := session.Meta{Name: "held", Kind: session.KindClaude, Dir: f.link}
	stampLaunchRoot(&m)
	f.repoint(t)

	if got := wireSession(m, true); !got.SpaceFromRoot || got.Space == nil || *got.Space != f.a.Folder {
		t.Errorf("running row: spaceFromRoot=%v space=%v, want true and %q", got.SpaceFromRoot, got.Space, f.a.Folder)
	}
	// A recorded root is stated even when Dir no longer resolves: the process is still where it was.
	if err := os.Remove(f.link); err != nil {
		t.Fatal(err)
	}
	if got := wireSession(m, true); !got.SpaceFromRoot || got.Space == nil || *got.Space != f.a.Folder {
		t.Errorf("running row with a dangling Dir: spaceFromRoot=%v space=%v, want true and %q", got.SpaceFromRoot, got.Space, f.a.Folder)
	}
	// A stopped row's space is read from where Dir leads now: not the root any process entered.
	if got := wireSession(m, false); got.SpaceFromRoot {
		t.Error("a stopped row states spaceFromRoot")
	}
	// A running row from before the field has no recorded root, so its space is only derived from Dir.
	old := session.Meta{Name: "old", Kind: session.KindClaude, Dir: f.link}
	if got := wireSession(old, true); got.SpaceFromRoot {
		t.Error("a running row with no recorded root states spaceFromRoot")
	}
	// A Subdir row's space is read from the raw dir, not from the recorded root.
	sub := session.Meta{Name: "sub", Kind: session.KindClaude, Dir: f.b.Dir, Subdir: "x", LaunchRoot: realOf(t, f.a.Dir)}
	if got := wireSession(sub, true); got.SpaceFromRoot {
		t.Error("a subdir row states spaceFromRoot")
	}
}

func TestStampLaunchRootSkipsTerminals(t *testing.T) {
	newCreateProbe(t)
	for _, kind := range []string{session.KindShell, session.KindSSM} {
		m := session.Meta{Name: "t", Kind: kind, Dir: paths.HomeDir()}
		stampLaunchRoot(&m)
		if m.LaunchRoot != "" {
			t.Errorf("%s recorded %q: a terminal is no second writer, its meta stays as it was", kind, m.LaunchRoot)
		}
	}
}

// A pane that has just started records its root even though the session was running when the
// switch that restarted it began (a route switch stops the pane first, then starts it).
func TestProcessStartedRecordsTheRootOfARunningSession(t *testing.T) {
	newCreateProbe(t)
	f := newRepointFixture(t)
	session.WriteMeta(session.Meta{Name: "restarted", Kind: session.KindClaude, Dir: f.link, LaunchRoot: realOf(t, f.a.Dir)})
	f.repoint(t)
	sessionAliveFn = func(session.Meta) bool { return true }
	m, _ := session.ReadMeta("restarted")
	recordProcessStarted(m)
	if got, _ := session.ReadMeta("restarted"); got.LaunchRoot != realOf(t, f.b.Dir) {
		t.Errorf("root after a restart = %q, want %q", got.LaunchRoot, realOf(t, f.b.Dir))
	}
	// A meta whose Dir changed since the root was resolved is not given a root for the old Dir.
	session.WriteMeta(session.Meta{Name: "moved", Kind: session.KindClaude, Dir: f.b.Dir})
	stale := session.Meta{Name: "moved", Kind: session.KindClaude, Dir: f.a.Dir}
	recordProcessStarted(stale)
	if got, _ := session.ReadMeta("moved"); got.LaunchRoot != "" {
		t.Errorf("root = %q written for a Dir the meta no longer has", got.LaunchRoot)
	}
}

// A root that could not be written is tried again: the one left on disk would hold the folder the
// session has left for as long as it runs.
func TestRestartRecordsItsRootAfterAFailedWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	newCreateProbe(t)
	f := newRepointFixture(t)
	was, now := realOf(t, f.a.Dir), realOf(t, f.b.Dir)
	m := session.Meta{Name: "again1", Kind: session.KindClaude, Dir: f.link, LaunchRoot: was}
	session.WriteMeta(m)
	f.repoint(t)
	sessionAliveFn = func(m session.Meta) bool { return m.Name == "again1" }
	if err := os.Chmod(session.MetaDir(), 0o500); err != nil {
		t.Fatal(err)
	}
	prev := launchRootRetryWait
	repair := func() { _ = os.Chmod(session.MetaDir(), 0o700) }
	t.Cleanup(func() { launchRootRetryWait = prev; repair() })
	failed := 0
	launchRootRetryWait = func() { failed++; repair() }

	recordProcessStarted(m)
	if failed != 1 {
		t.Fatalf("failed writes = %d, want 1: the fault was not staged", failed)
	}
	if got, _ := session.ReadMeta(m.Name); got.LaunchRoot != now {
		t.Fatalf("root = %q, want %q", got.LaunchRoot, now)
	}
	if ref := spawnWorkingCopyRefusal(now, "parent1", false); ref == nil {
		t.Error("the folder the session runs in is free to a spawn")
	}
	if ref := spawnWorkingCopyRefusal(was, "parent1", false); ref != nil {
		t.Errorf("the folder it left is still held: %+v", ref)
	}

	// A disk that stays broken does not keep the start waiting for ever.
	session.WriteMeta(m) // the old root again
	if err := os.Chmod(session.MetaDir(), 0o500); err != nil {
		t.Fatal(err)
	}
	failed, launchRootRetryWait = 0, func() { failed++ }
	recordProcessStarted(m)
	if failed != launchRootTries-1 {
		t.Errorf("waits = %d, want %d and then no more", failed, launchRootTries-1)
	}
}

// A start that is still retrying its write does not overwrite the root of a later start.
func TestARetriedRootDoesNotReplaceALaterStarts(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	newCreateProbe(t)
	f := newRepointFixture(t)
	was, now := realOf(t, f.a.Dir), realOf(t, f.b.Dir)
	for name, before := range map[string]string{"later1": "/older", "later2": now} { // later2's second start has nothing to write
		_ = os.Remove(f.link)
		if err := os.Symlink(was, f.link); err != nil {
			t.Fatal(err)
		}
		m := session.Meta{Name: name, Kind: session.KindClaude, Dir: f.link, LaunchRoot: before}
		session.WriteMeta(m)
		if err := os.Chmod(session.MetaDir(), 0o500); err != nil {
			t.Fatal(err)
		}
		prev := launchRootRetryWait
		restore := func() { launchRootRetryWait = prev; _ = os.Chmod(session.MetaDir(), 0o700) }
		t.Cleanup(restore)
		waits := 0
		launchRootRetryWait = func() {
			if waits++; waits == 1 {
				_ = os.Chmod(session.MetaDir(), 0o700)
				f.repoint(t)
				recordProcessStarted(m) // stopped and started again meanwhile
			}
		}
		recordProcessStarted(m)
		restore()
		if got, _ := session.ReadMeta(name); waits != 1 || got.LaunchRoot != now {
			t.Fatalf("%s: root = %q after %d waits, want the later start's %q", name, got.LaunchRoot, waits, now)
		}
	}
}

// The root is the one the process entered when it came up, not the one Dir led to when the start
// began: a start takes seconds, and a link re-pointed meanwhile is what the thread entered. Each
// Managed start path of a session on disk resolves it after Resume returned (#5303).
func TestManagedStartRecordsTheRootAfterResume(t *testing.T) {
	newCreateProbe(t)
	f := newRepointFixture(t)
	want := realOf(t, f.b.Dir)
	repointDuringResume := &lockingDriver{onResume: func() { f.repoint(t) }}
	useLockingDriver(t, session.KindCodex, repointDuringResume)
	fresh := func(name string) {
		session.WriteMeta(session.Meta{Name: name, Kind: session.KindCodex, Driver: session.DriverManaged, Dir: f.link, LaunchRoot: "/stale"})
		if err := os.Remove(f.link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(f.a.Dir, f.link); err != nil {
			t.Fatal(err)
		}
	}
	rootOf := func(name string) string {
		m, _ := session.ReadMeta(name)
		return m.LaunchRoot
	}
	// The seam below steers resumeManagedAs; ensureSessionTmuxFrom asks ManagedAlive itself, which
	// finds no runtime for a session this test never started.
	prev := managedAlive
	t.Cleanup(func() { managedAlive = prev })
	managedAlive = func(session.Meta) bool { return false }

	fresh("ensure1")
	if err := ensureSessionTmux(testLease(t, "ensure1"), "ensure1", false); err != nil {
		t.Fatalf("start: %v", err)
	}
	if got := rootOf("ensure1"); got != want {
		t.Errorf("/start recorded %q, want %q", got, want)
	}

	fresh("input1")
	m, _ := session.ReadMeta("input1")
	if _, err := resumeManagedAs(repointDuringResume, m, true, true); err != nil {
		t.Fatalf("input: %v", err)
	}
	if got := rootOf("input1"); got != want {
		t.Errorf("an input that started the runtime recorded %q, want %q", got, want)
	}

	// An input to a runtime that is up starts nothing, so it must not move the root.
	fresh("input2")
	managedAlive = func(session.Meta) bool { return true }
	m, _ = session.ReadMeta("input2")
	if _, err := resumeManagedAs(&lockingDriver{}, m, true, true); err != nil {
		t.Fatalf("input to a live runtime: %v", err)
	}
	if got := rootOf("input2"); got != "/stale" {
		t.Errorf("an input to a live runtime moved the root to %q", got)
	}
}

// A switch to Managed stops the old runtime and starts a new thread; the root recorded is the one
// that thread entered, even when the link moved while it started.
func TestDriverSwitchRecordsTheRootTheNewThreadEntered(t *testing.T) {
	newCreateProbe(t)
	t.Cleanup(WaitListBackground) // the wire row of a created session refreshes its overview in the background
	f := newRepointFixture(t)
	session.WriteMeta(session.Meta{Name: "flip1", Kind: session.KindCodex, Dir: f.link, LaunchRoot: realOf(t, f.a.Dir)})
	useLockingDriver(t, session.KindCodex, &lockingDriver{onResume: func() { f.repoint(t) }})
	if w := callHandler(HandleSessionDriver, http.MethodPost, "flip1", `{"driver":"managed"}`); w.Code != http.StatusOK {
		t.Fatalf("driver switch = %d %s", w.Code, w.Body)
	}
	if m, _ := session.ReadMeta("flip1"); m.LaunchRoot != realOf(t, f.b.Dir) {
		t.Errorf("root after the switch = %q, want %q", m.LaunchRoot, realOf(t, f.b.Dir))
	}
}

// A new session publishes its meta from the value its caller holds, so that value is stamped once
// the process is up: the meta on disk after a create names the folder the process entered.
func TestCreatePublishesTheRootItLaunchedIn(t *testing.T) {
	p := newCreateProbe(t)
	t.Cleanup(WaitListBackground) // the wire row of a created session refreshes its overview in the background
	var launched session.Meta
	launchTmuxFn = func(m session.Meta, _ bool) error { launched = m; return nil }
	sp, err := spacex.Create("fresh")
	if err != nil {
		t.Fatal(err)
	}
	rec := p.post(map[string]any{"kind": "claude", "space": map[string]any{"folder": sp.Folder}}, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	if got, _ := session.ReadMeta(launched.Name); got.LaunchRoot != realOf(t, sp.Dir) {
		t.Errorf("published meta root = %q, want %q", got.LaunchRoot, realOf(t, sp.Dir))
	}
}

// A Managed create publishes through its own branch, which stamps the value after the thread started.
func TestManagedCreatePublishesTheRoot(t *testing.T) {
	p := newCreateProbe(t)
	t.Cleanup(WaitListBackground) // the wire row of a created session refreshes its overview in the background
	useLockingDriver(t, session.KindCodex, &lockingDriver{})
	sp, err := spacex.Create("managed-fresh")
	if err != nil {
		t.Fatal(err)
	}
	rec := p.post(map[string]any{"kind": "codex", "driver": "managed", "space": map[string]any{"folder": sp.Folder}}, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	var made session.Session
	if err := json.Unmarshal(rec.Body.Bytes(), &made); err != nil {
		t.Fatal(err)
	}
	if got, _ := session.ReadMeta(made.Name); got.LaunchRoot != realOf(t, sp.Dir) {
		t.Errorf("published meta root = %q, want %q", got.LaunchRoot, realOf(t, sp.Dir))
	}
}

// A Managed kind's own reconcile reaches the record through the seam sessionx fills at start-up.
func TestManagedReconcileSeamIsWired(t *testing.T) {
	newCreateProbe(t)
	if managed.RecordProcessStarted == nil {
		t.Fatal("managed.RecordProcessStarted is not wired: a reconciled thread would keep a stale root")
	}
	f := newRepointFixture(t)
	session.WriteMeta(session.Meta{Name: "recon1", Kind: session.KindCodex, Driver: session.DriverManaged, Dir: f.link, LaunchRoot: "/stale"})
	m, _ := session.ReadMeta("recon1")
	managed.RecordProcessStarted(m)
	if got, _ := session.ReadMeta("recon1"); got.LaunchRoot != realOf(t, f.a.Dir) {
		t.Errorf("root = %q, want %q", got.LaunchRoot, realOf(t, f.a.Dir))
	}
}

// otherMetas is every meta on disk except those named in known.
func otherMetas(known ...string) []session.Meta {
	skip := map[string]bool{}
	for _, k := range known {
		skip[k] = true
	}
	var out []session.Meta
	for _, m := range session.ListMetas() {
		if !skip[m.Name] {
			out = append(out, m)
		}
	}
	return out
}

// A recreate and a fork start a new process under a new name, so each publishes a meta that names
// the root it entered.
func TestRecreateAndForkPublishTheRoot(t *testing.T) {
	home := writebackEnv(t)
	want := realOf(t, home)
	orig := launchTmuxFn
	launchTmuxFn = func(session.Meta, bool) error { return nil }
	t.Cleanup(func() { launchTmuxFn = orig })

	session.WriteMeta(session.Meta{Name: "rootrec1", Dir: home, Kind: session.KindClaude})
	if rec := callHandler(HandleRecreateSession, http.MethodPost, "rootrec1", ""); rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("recreate = %d %s", rec.Code, rec.Body)
	}
	metas := otherMetas("rootrec1")
	if len(metas) != 1 || metas[0].LaunchRoot != want {
		t.Fatalf("recreate published %+v, want one new meta with root %q", metas, want)
	}

	usePolicy(t, zenOnly)
	swapDefaultOpencode(t, freeLaunch)
	useLockingDriver(t, session.KindOpencode, &lockingDriver{})
	// Registered after every swap above, so it runs before they are restored: the refresh the fork's
	// wire row starts reads the kind registry, which swapDefaultOpencode writes back.
	t.Cleanup(WaitListBackground)
	session.WriteMeta(session.Meta{Name: "rootfork1", Dir: home, Kind: session.KindOpencode, Driver: session.DriverManaged})
	rec := callHandler(HandleForkSession, http.MethodPost, "rootfork1", "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("fork = %d %s", rec.Code, rec.Body)
	}
	forks := otherMetas("rootrec1", "rootfork1", metas[0].Name)
	if len(forks) != 1 || forks[0].LaunchRoot != want {
		t.Fatalf("fork published %+v, want one new meta with root %q", forks, want)
	}
}
