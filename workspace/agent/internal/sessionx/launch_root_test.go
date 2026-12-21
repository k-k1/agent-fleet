package sessionx

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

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

// A start of an existing session records the root it is about to enter, through reserveLaunch, and
// leaves a running one alone: its process keeps the root it entered whatever a later start sees.
func TestReserveLaunchRecordsTheRootOfAStoppedSessionOnly(t *testing.T) {
	newCreateProbe(t)
	f := newRepointFixture(t)
	session.WriteMeta(session.Meta{Name: "again", Kind: session.KindClaude, Dir: f.link, LaunchRoot: "/stale"})
	session.WriteMeta(session.Meta{Name: "up", Kind: session.KindClaude, Dir: f.link, LaunchRoot: realOf(t, f.a.Dir)})
	f.repoint(t)
	sessionAliveFn = func(m session.Meta) bool { return m.Name == "up" }

	for _, name := range []string{"again", "up"} {
		m, _ := session.ReadMeta(name)
		release, ref := reserveLaunch(m, &m)
		if ref != nil {
			t.Fatalf("reserve %s refused: %+v", name, ref)
		}
		release()
	}
	if m, _ := session.ReadMeta("again"); m.LaunchRoot != realOf(t, f.b.Dir) {
		t.Errorf("stopped session root = %q, want %q (where Dir leads now)", m.LaunchRoot, realOf(t, f.b.Dir))
	}
	if m, _ := session.ReadMeta("up"); m.LaunchRoot != realOf(t, f.a.Dir) {
		t.Errorf("running session root = %q, want %q (unchanged)", m.LaunchRoot, realOf(t, f.a.Dir))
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

// A new session publishes its meta from the value its create launched, so that value carries the
// root: the meta on disk after a create names the folder the process entered.
func TestCreatePublishesTheRootItLaunchedIn(t *testing.T) {
	p := newCreateProbe(t)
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
	want := realOf(t, sp.Dir)
	if launched.LaunchRoot != want {
		t.Errorf("launched meta root = %q, want %q", launched.LaunchRoot, want)
	}
	if got, _ := session.ReadMeta(launched.Name); got.LaunchRoot != want {
		t.Errorf("published meta root = %q, want %q", got.LaunchRoot, want)
	}
}

// A recreate and a fork start a new process under a new name, so each stamps the value it launches.
func TestRecreateAndForkLaunchWithTheRoot(t *testing.T) {
	home := writebackEnv(t)
	want := realOf(t, home)
	orig := launchTmuxFn
	var launched session.Meta
	launchTmuxFn = func(m session.Meta, _ bool) error { launched = m; return http.ErrAbortHandler }
	t.Cleanup(func() { launchTmuxFn = orig })

	session.WriteMeta(session.Meta{Name: "rootrec1", Dir: home, Kind: session.KindClaude})
	callHandler(HandleRecreateSession, http.MethodPost, "rootrec1", "")
	if launched.Name == "" || launched.Name == "rootrec1" || launched.LaunchRoot != want {
		t.Errorf("recreate launched %q with root %q, want a new name and %q", launched.Name, launched.LaunchRoot, want)
	}

	usePolicy(t, zenOnly)
	swapDefaultOpencode(t, freeLaunch)
	got := useLaunchProbe(t)
	session.WriteMeta(session.Meta{Name: "rootfork1", Dir: home, Kind: session.KindOpencode, Driver: session.DriverManaged})
	rec := callHandler(HandleForkSession, http.MethodPost, "rootfork1", "")
	if got.Name == "" || got.Name == "rootfork1" || got.LaunchRoot != want {
		t.Errorf("fork (%d %s) launched %q with root %q, want a new name and %q", rec.Code, rec.Body, got.Name, got.LaunchRoot, want)
	}
}
