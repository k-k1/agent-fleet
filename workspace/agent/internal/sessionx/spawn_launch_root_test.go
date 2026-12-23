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

// A running session holds the folder it was launched in after its link is re-pointed, and still the
// one the link leads to now: its recorded root may be stale (the write is best effort), so it does
// not clear that one. A stopped session holds neither.
func TestSpawnGuardFollowsTheLaunchRootOfARepointedAlias(t *testing.T) {
	env, _, _, _ := sharedCopyEnv(t)
	d := emptyDirs(t, env, "was", "now", "free")
	repointedAlias(t, env, "alias1", d[0], d[1])
	sessionAliveFn = func(m session.Meta) bool { return m.Name == "alias1" }
	for _, dir := range d[:2] {
		ref := spawnWorkingCopyRefusal(dir, "parent1", false)
		if !busyFor(ref, "alias1") || !strings.Contains(ref.Message, dir) {
			t.Errorf("%s: %+v, want a refusal naming it and alias1", dir, ref)
		}
	}
	if ref := spawnWorkingCopyRefusal(d[2], "parent1", false); ref != nil {
		t.Errorf("a folder it was never in: %+v, want no refusal", ref)
	}
	sessionAliveFn = func(session.Meta) bool { return false }
	if ref := spawnWorkingCopyRefusal(d[0], "parent1", false); ref != nil {
		t.Errorf("a stopped session still holds the folder: %+v", ref)
	}
}

// linkDotDot is a spelling that names target to the kernel and holder to a lexical clean, both of
// them folders with a sub in them.
func linkDotDot(t *testing.T, env *spawnEnv, target, holder string) string {
	t.Helper()
	for _, dir := range []string{filepath.Join(target, "sub"), filepath.Join(holder, "sub")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	jump := filepath.Join(holder, "jump")
	if err := os.Symlink(filepath.Join(target, "sub"), jump); err != nil {
		t.Fatal(err)
	}
	return jump + "/.."
}

// `link/..` is the parent of link's target to the kernel and link's own parent once cleaned. Which
// one a process enters depends on its subdir and its CLI, so both are occupied: by a session that
// runs, by one still starting, and for a spawn spelt that way.
func TestSpawnGuardCountsBothReadingsOfLinkDotDot(t *testing.T) {
	env, _, _, _ := sharedCopyEnv(t)
	d := emptyDirs(t, env, "target", "holder", "free")
	target, holder, free := d[0], d[1], d[2]
	behind := linkDotDot(t, env, target, holder)
	sessionAliveFn = func(m session.Meta) bool { return m.Name == "runs1" }
	check := func(what, dir string, busy bool) {
		t.Helper()
		if ref := spawnWorkingCopyRefusal(dir, "parent1", false); busyFor(ref, "runs1") != busy {
			t.Errorf("%s: refusal = %+v, want busy %v", what, ref, busy)
		}
	}
	for _, subdir := range []string{"", "sub"} {
		env.fixture(session.Meta{Name: "runs1", Kind: session.KindClaude, Dir: behind, Subdir: subdir, Origin: session.OriginUser})
		check("runs behind link/.., into the target's parent", target, true)
		check("runs behind link/.., into the link's parent", holder, true)
		check("runs behind link/.., elsewhere", free, false)
	}
	for _, dir := range []string{target, holder} {
		env.fixture(session.Meta{Name: "runs1", Kind: session.KindClaude, Dir: dir, Origin: session.OriginUser})
		check("spawn spelt link/.. while one runs in "+dir, behind, true)
	}
	env.fixture(session.Meta{Name: "runs1", Kind: session.KindClaude, Dir: free, Origin: session.OriginUser})
	check("spawn spelt link/.. while one runs elsewhere", behind, false)

	sessionAliveFn = func(session.Meta) bool { return false }
	for i, c := range []struct{ starting, spawn string }{{behind, holder}, {behind, target}, {holder, behind}, {target, behind}} {
		before := len(session.ListMetas())
		published := startsNow(t, session.Meta{Name: "console1", Kind: session.KindClaude, Dir: c.starting, Subdir: "sub"})
		code, raw := env.create(spawnBody(map[string]any{"dir": c.spawn, "worktree": false, "subdir": "sub",
			"idempotency_key": "starting" + string(rune('0'+i))}))
		wantLaunchingRefusal(t, code, raw, before)
		published()
	}
}

// A share is refused for a `link/..` that names two folders, whichever of them the parent or its
// child is in and with or without a subdir, and the refusal names both. Spelt plainly, the same
// copy is shared.
func TestShareRefusesADirThatNamesTwoFolders(t *testing.T) {
	env, wt, _, _, _ := childCopyEnv(t)
	parent, _ := session.ReadMeta("parent1")
	parent.Dir = realOf(t, parent.Dir)
	session.WriteMeta(parent)
	other := emptyDirs(t, env, "other-holder")[0]
	for i, d := range [][2]string{{wt, parent.Dir}, {parent.Dir, wt}, {wt, other}, {other, wt}} {
		behind := linkDotDot(t, env, d[0], d[1])
		for _, subdir := range []string{"", "sub"} {
			before := len(session.ListMetas())
			code, raw := env.create(sharedBody(behind, map[string]any{"subdir": subdir,
				"idempotency_key": "two" + subdir + string(rune('0'+i))}))
			if code != http.StatusConflict || len(session.ListMetas()) != before {
				t.Fatalf("case %d, subdir %q = %d %s, want 409 and nothing started", i, subdir, code, raw)
			}
			wantRefusalText(t, raw, "spawn_working_copy_busy", d[0]+" とも", d[1]+" とも")
		}
		if err := os.Remove(filepath.Join(d[1], "jump")); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{wt, parent.Dir} {
		code, raw := env.create(sharedBody(dir, map[string]any{"idempotency_key": "plain" + dir}))
		if code != http.StatusCreated || createdMeta(t, raw).Dir != dir {
			t.Fatalf("share of %s = %d %s, want 201 there", dir, code, raw)
		}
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
