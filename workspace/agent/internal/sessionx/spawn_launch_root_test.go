package sessionx

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// repointedAlias is a session that was started through a link into was, which leads into now since.
func repointedAlias(t *testing.T, env *spawnEnv, name, was, now string) session.Meta {
	t.Helper()
	link := filepath.Join(env.home, name+"-link")
	if err := os.Symlink(was, link); err != nil {
		t.Fatal(err)
	}
	m := session.Meta{Name: name, Kind: session.KindClaude, Dir: link, Origin: session.OriginUser}
	stampLaunchRoot(&m)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(now, link); err != nil {
		t.Fatal(err)
	}
	env.fixture(m)
	return m
}

func emptyDirs(t *testing.T, env *spawnEnv, names ...string) []string {
	t.Helper()
	out := make([]string, 0, len(names))
	for _, n := range names {
		d := filepath.Join(env.home, "repos", n)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		out = append(out, realOf(t, d))
	}
	return out
}

func busyFor(ref *SpawnRefusal, name string) bool {
	return ref != nil && ref.Code == "spawn_working_copy_busy" && strings.Contains(ref.Message, name)
}

// A running session holds the folder it was launched in, not the one its link leads to now; a
// stopped one holds neither.
func TestSpawnGuardFollowsTheLaunchRootOfARepointedAlias(t *testing.T) {
	env, _, _, _ := sharedCopyEnv(t)
	d := emptyDirs(t, env, "was", "now")
	was, now := d[0], d[1]
	repointedAlias(t, env, "alias1", was, now)
	sessionAliveFn = func(m session.Meta) bool { return m.Name == "alias1" }
	ref := spawnWorkingCopyRefusal(was, "parent1", false)
	if !busyFor(ref, "alias1") || !strings.Contains(ref.Message, was) {
		t.Fatalf("the folder the process runs in: %+v, want a refusal naming it and alias1", ref)
	}
	if ref := spawnWorkingCopyRefusal(now, "parent1", false); ref != nil {
		t.Fatalf("the folder only the link leads to: %+v, want no refusal", ref)
	}
	sessionAliveFn = func(session.Meta) bool { return false }
	if ref := spawnWorkingCopyRefusal(was, "parent1", false); ref != nil {
		t.Fatalf("a stopped session still holds the folder: %+v", ref)
	}
}

// `link/..` is the parent of link's target, for the running session (with or without a recorded
// root) and for the spawn. With a subdir a launch cleans the path first, so there it is link's own
// parent.
func TestSpawnGuardReadsLinkDotDotAsTheKernelDoes(t *testing.T) {
	env, _, _, _ := sharedCopyEnv(t)
	d := emptyDirs(t, env, "target", "holder")
	target, holder := d[0], d[1]
	for _, dir := range []string{filepath.Join(target, "sub"), filepath.Join(holder, "sub")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	jump := filepath.Join(holder, "jump")
	if err := os.Symlink(filepath.Join(target, "sub"), jump); err != nil {
		t.Fatal(err)
	}
	behind := jump + "/.."
	sessionAliveFn = func(m session.Meta) bool { return m.Name == "runs1" }
	check := func(what, dir, subdir string, busy bool) {
		t.Helper()
		if ref, _ := spawnWorkingCopyCheck(dir, subdir, "parent1", false); busyFor(ref, "runs1") != busy {
			t.Errorf("%s: refusal = %+v, want busy %v", what, ref, busy)
		}
	}

	for _, recorded := range []bool{true, false} {
		m := session.Meta{Name: "runs1", Kind: session.KindClaude, Dir: behind, Origin: session.OriginUser}
		if recorded {
			stampLaunchRoot(&m)
		}
		env.fixture(m)
		check("into the target's parent", target, "", true)
		check("into the link's parent", holder, "", false)
	}
	env.fixture(session.Meta{Name: "runs1", Kind: session.KindClaude, Dir: target, Origin: session.OriginUser})
	check("spawn spelt link/..", behind, "", true)
	check("spawn spelt link/.. with a subdir", behind, "sub", false)

	code, raw := env.create(spawnBody(map[string]any{"dir": behind, "worktree": false, "subdir": "sub", "idempotency_key": "sub"}))
	if code != http.StatusCreated {
		t.Errorf("create spelt link/.. with a subdir = %d %s, want 201: it runs in %s", code, raw, holder)
	}
}

// A share of a child's copy is refused while a stranger runs there through a link re-pointed since,
// at the root or below it, and not for one that has stopped.
func TestSharedChildCopySeesAStrangerBehindARepointedAlias(t *testing.T) {
	for _, below := range []bool{false, true} {
		env, wt, alive, _, _ := childCopyEnv(t)
		was := wt
		if below {
			was = filepath.Join(wt, "console")
		}
		repointedAlias(t, env, "alias1", was, emptyDirs(t, env, "now")[0])
		if sibs, blocker, _ := spawnChildWorkingCopy("parent1", wt); blocker != "" || len(sibs) != 1 {
			t.Fatalf("below %v, stopped: siblings %v, blocker %q, want impl alone", below, sibs, blocker)
		}
		alive["alias1"] = true
		if _, blocker, _ := spawnChildWorkingCopy("parent1", wt); !strings.Contains(blocker, "alias1") {
			t.Fatalf("below %v, running: blocker %q, want alias1", below, blocker)
		}
	}
}

// A stored Dir that is canonical now proves nothing when a real folder has replaced the link it was
// at launch: neither the parent nor a running child there is a basis for a share.
func TestSharedCopyNeedsTheLaunchRootToMatch(t *testing.T) {
	env, wt, alive, _, _ := childCopyEnv(t)
	elsewhere := emptyDirs(t, env, "elsewhere")[0]
	impl, _ := session.ReadMeta("impl")
	impl.LaunchRoot = elsewhere
	session.WriteMeta(impl)
	if _, blocker, _ := spawnChildWorkingCopy("parent1", wt); !strings.Contains(blocker, "impl") {
		t.Fatalf("running child launched elsewhere: blocker %q, want impl", blocker)
	}
	alive["impl"] = false // its next launch enters wt
	if sibs, blocker, _ := spawnChildWorkingCopy("parent1", wt); blocker != "" || len(sibs) != 1 {
		t.Fatalf("stopped child: siblings %v, blocker %q, want impl", sibs, blocker)
	}

	p, _ := session.ReadMeta("parent1")
	repo := realOf(t, p.Dir)
	p.Dir = repo
	for root, want := range map[string]bool{"": true, repo: true, elsewhere: false} {
		p.LaunchRoot = root
		session.WriteMeta(p)
		if got := spawnOwnWorkingCopy("parent1", repo); got != want {
			t.Errorf("own copy with launch root %q = %v, want %v", root, got, want)
		}
	}
}

// The checkout guard's list of running sessions follows the launch root, and the count that
// includes stopped sessions does not.
func TestSessionsInDirFollowTheLaunchRootWhileRunning(t *testing.T) {
	env, _, _, _ := sharedCopyEnv(t)
	d := emptyDirs(t, env, "was", "now")
	metas := []session.Meta{repointedAlias(t, env, "alias1", d[0], d[1])}
	running := func(session.Meta) bool { return true }
	if got := sessionsInDir(metas, running, d[0]); len(got) != 1 {
		t.Errorf("running in the folder it entered = %v, want alias1", got)
	}
	if got := countSessionsInDir(metas, d[0]); got != 0 {
		t.Errorf("sessions the folder may hold = %d, want 0", got)
	}
}
