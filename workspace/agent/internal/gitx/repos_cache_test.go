package gitx

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// gitShim puts a `git` on PATH that appends a line per invocation to a log and then runs the
// real one, so a test can count the git processes a call started.
func gitShim(t *testing.T) (count func() int) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	// The paths travel in the environment and are double-quoted in the script: %q would
	// write a Go literal, and a `$` in TMPDIR would then be expanded by the shell.
	t.Setenv("AF_TEST_SHIM_LOG", log)
	t.Setenv("AF_TEST_SHIM_GIT", real)
	script := "#!/bin/sh\necho x >> \"$AF_TEST_SHIM_LOG\"\nexec \"$AF_TEST_SHIM_GIT\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() int {
		b, _ := os.ReadFile(log)
		return strings.Count(string(b), "\n")
	}
}

// failGitMatching rejects a command before it reaches the Git shim or the real Git.
func failGitMatching(t *testing.T, pattern string, also ...string) (restore func()) {
	t.Helper()
	path := os.Getenv("PATH")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	shim := t.TempDir()
	const script = `#!/bin/sh
case "$*" in $AF_TEST_GIT_FAIL_GLOB) exit 1;; esac
case "$*" in $AF_TEST_GIT_FAIL_ALSO) exit 1;; esac
exec "$AF_TEST_NEXT_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(shim, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AF_TEST_GIT_FAIL_GLOB", pattern)
	t.Setenv("AF_TEST_GIT_FAIL_ALSO", strings.Join(also, ""))
	t.Setenv("AF_TEST_NEXT_GIT", git)
	t.Setenv("PATH", shim+string(os.PathListSeparator)+path)
	return func() { t.Setenv("PATH", path) }
}

func mustGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir,
		"-c", "user.email=t@example.com", "-c", "user.name=t", "-c", "commit.gpgsign=false",
		"-c", "protocol.file.allow=always"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// cacheFixture is a bare "origin", a clone of it (the copy under test) and a second clone
// used to push from, so fetch/ahead/behind can be driven.
type cacheFixture struct {
	origin, copyDir, other string
	global                 gitGlobals
}

func newCacheFixture(t *testing.T) *cacheFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(os.Getenv("HOME"), ".gitconfig"))
	root := t.TempDir()
	// The copy sits directly under ~/repos: a listed worktree names a parent only there.
	repos := ReposRoot()
	if err := os.MkdirAll(repos, 0o755); err != nil {
		t.Fatal(err)
	}
	f := &cacheFixture{origin: filepath.Join(root, "origin.git"), copyDir: filepath.Join(repos, "copy"), other: filepath.Join(root, "other")}
	mustGit(t, root, "init", "--bare", "-b", "main", f.origin)
	mustGit(t, root, "clone", f.origin, f.other)
	writeFile(t, filepath.Join(f.other, "a.txt"), "a\n")
	mustGit(t, f.other, "add", ".")
	mustGit(t, f.other, "commit", "-m", "first")
	mustGit(t, f.other, "push", "origin", "HEAD:main")
	mustGit(t, root, "clone", f.origin, f.copyDir)
	f.global = globalConfigPaths()
	return f
}

func (f *cacheFixture) fresh(t *testing.T, dir string) (RepoStatus, repoIdent) {
	t.Helper()
	st, err := GitStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := computeIdent(dir, nil)
	st.OnRemote = id.worktree && HeadOnRemote(dir)
	return st, id
}

// check asserts the cached answer equals a from-scratch one.
func (f *cacheFixture) check(t *testing.T, dir, what string) {
	t.Helper()
	gotSt, gotID := listCache.inspect(dir, f.global)
	wantSt, wantID := f.fresh(t, dir)
	if gotSt != wantSt {
		t.Errorf("%s: status = %+v, want %+v", what, gotSt, wantSt)
	}
	if gotID != wantID {
		t.Errorf("%s: ident = %+v, want %+v", what, gotID, wantID)
	}
}

func TestRepoCacheWarmCallStartsNoGit(t *testing.T) {
	count := gitShim(t)
	f := newCacheFixture(t)
	listCache.inspect(f.copyDir, f.global)
	cold := count()
	if cold == 0 {
		t.Fatal("cold call started no git; the shim is not in the path")
	}
	listCache.inspect(f.copyDir, f.global)
	listCache.inspect(f.copyDir, f.global)
	if got := count(); got != cold {
		t.Errorf("warm calls started %d git processes, want 0", got-cold)
	}
}

// Each mutation below is something a user or the Agent does to a working copy. After it, the
// cached answer must equal a fresh one — never the answer from before.
func TestRepoCacheInvalidatesOnGitChanges(t *testing.T) {
	f := newCacheFixture(t)
	d := f.copyDir
	f.check(t, d, "initial")

	mustGit(t, d, "checkout", "-b", "feature/x")
	f.check(t, d, "checkout -b")
	if st, _ := listCache.inspect(d, f.global); st.Branch != "feature/x" {
		t.Fatalf("branch = %q after checkout", st.Branch)
	}

	writeFile(t, filepath.Join(d, "b.txt"), "b\n")
	mustGit(t, d, "add", "b.txt")
	f.check(t, d, "add")
	mustGit(t, d, "commit", "-m", "b")
	f.check(t, d, "commit")

	mustGit(t, d, "push", "-u", "origin", "feature/x")
	f.check(t, d, "push -u (upstream appears)")
	writeFile(t, filepath.Join(d, "c.txt"), "c\n")
	mustGit(t, d, "add", "c.txt")
	mustGit(t, d, "commit", "-m", "c")
	if st, _ := listCache.inspect(d, f.global); st.Ahead != 1 {
		t.Fatalf("ahead = %d after a local commit, want 1", st.Ahead)
	}
	f.check(t, d, "commit ahead")
	mustGit(t, d, "push")
	if st, _ := listCache.inspect(d, f.global); st.Ahead != 0 {
		t.Fatalf("ahead = %d after push, want 0", st.Ahead)
	}

	// Someone else pushes to the same branch; only a fetch makes it visible here.
	mustGit(t, f.other, "fetch", "origin")
	mustGit(t, f.other, "checkout", "-b", "feature/x", "origin/feature/x")
	writeFile(t, filepath.Join(f.other, "d.txt"), "d\n")
	mustGit(t, f.other, "add", ".")
	mustGit(t, f.other, "commit", "-m", "d")
	mustGit(t, f.other, "push")
	f.check(t, d, "remote moved, not fetched")
	mustGit(t, d, "fetch", "origin")
	if st, _ := listCache.inspect(d, f.global); st.Behind != 1 {
		t.Fatalf("behind = %d after fetch, want 1", st.Behind)
	}
	f.check(t, d, "fetch")
	// A fetch that packs refs (gc) moves them to packed-refs.
	mustGit(t, d, "pack-refs", "--all")
	f.check(t, d, "pack-refs")
	mustGit(t, d, "merge", "--ff-only", "origin/feature/x")
	f.check(t, d, "merge")

	mustGit(t, d, "checkout", "--detach")
	f.check(t, d, "detach")
	mustGit(t, d, "remote", "set-url", "origin", "https://github.com/acme/widgets.git")
	f.check(t, d, "set-url")
	if _, id := listCache.inspect(d, f.global); id.provider != "github" || id.remotePath != "acme/widgets" {
		t.Fatalf("ident after set-url = %+v", id)
	}
	// A global insteadOf rewrites what `remote get-url` reports.
	writeFile(t, filepath.Join(os.Getenv("HOME"), ".gitconfig"), "[url \"https://gitlab.com/\"]\n\tinsteadOf = https://github.com/\n")
	f.global = globalConfigPaths()
	f.check(t, d, "global insteadOf")
	if _, id := listCache.inspect(d, f.global); id.provider != "gitlab" {
		t.Fatalf("provider = %q after a global insteadOf, want gitlab", id.provider)
	}
}

func TestRepoCacheDirtyFollowsTheTreeAfterMaxAge(t *testing.T) {
	f := newCacheFixture(t)
	d := f.copyDir
	f.check(t, d, "clean")
	old := maxStatusAge
	t.Cleanup(func() { maxStatusAge = old })
	maxStatusAge = 0
	writeFile(t, filepath.Join(d, "a.txt"), "edited\n") // no git metadata moves
	if st, _ := listCache.inspect(d, f.global); !st.Dirty {
		t.Fatal("dirty = false after editing a tracked file")
	}
	writeFile(t, filepath.Join(d, "new.txt"), "x\n")
	f.check(t, d, "untracked")
}

func TestRepoCacheLinkedWorktree(t *testing.T) {
	f := newCacheFixture(t)
	wt := filepath.Join(filepath.Dir(f.copyDir), "copy@wt")
	f.check(t, f.copyDir, "parent before")
	mustGit(t, f.copyDir, "worktree", "add", "-b", "temp/wt", wt)
	f.check(t, wt, "worktree add")
	if _, id := listCache.inspect(wt, f.global); !id.worktree || id.parent != "copy" {
		t.Fatalf("worktree ident = %+v", id)
	}
	in := listCache.integration(wt, f.copyDir, "main", f.global)
	if want := GitWorktreeIntegration(f.copyDir, wt, "main"); in != want {
		t.Fatalf("integration = %+v, want %+v", in, want)
	}
	if in.Relation != "same" {
		t.Fatalf("relation = %q, want same", in.Relation)
	}
	writeFile(t, filepath.Join(wt, "w.txt"), "w\n")
	mustGit(t, wt, "add", ".")
	f.check(t, wt, "worktree add (index only; .git is a file there)")
	if st, _ := listCache.inspect(wt, f.global); st.Dirty != true {
		t.Fatal("staged change not reported dirty")
	}
	mustGit(t, wt, "commit", "-m", "w")
	if got := listCache.integration(wt, f.copyDir, "main", f.global); got.Relation != "unmerged" || got.WorktreeUnique != 1 {
		t.Fatalf("integration after a worktree commit = %+v", got)
	}
	// The parent's upstream moves: the worktree is now diverged from it.
	mustGit(t, f.other, "pull", "origin", "main")
	writeFile(t, filepath.Join(f.other, "o.txt"), "o\n")
	mustGit(t, f.other, "add", ".")
	mustGit(t, f.other, "commit", "-m", "o")
	mustGit(t, f.other, "push", "origin", "HEAD:main")
	mustGit(t, f.copyDir, "fetch", "origin")
	got := listCache.integration(wt, f.copyDir, "main", f.global)
	if want := GitWorktreeIntegration(f.copyDir, wt, "main"); got != want || got.Relation != "diverged" {
		t.Fatalf("integration after the parent's upstream moved = %+v, want %+v (diverged)", got, want)
	}
	// Remove and re-add under the same folder name: a new generation, never the old answer.
	mustGit(t, f.copyDir, "worktree", "remove", "--force", wt)
	mustGit(t, f.copyDir, "worktree", "add", "-b", "temp/wt2", wt)
	f.check(t, wt, "worktree re-added")
	if st, _ := listCache.inspect(wt, f.global); st.Branch != "temp/wt2" {
		t.Fatalf("branch = %q after re-adding the worktree", st.Branch)
	}
}

func TestRepoCacheSingleFlight(t *testing.T) {
	count := gitShim(t)
	f := newCacheFixture(t)
	listCache.inspect(f.copyDir, f.global)
	listCache.prune(map[string]bool{})

	before := count()
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); listCache.inspect(f.copyDir, f.global) }()
	}
	wg.Wait()
	cold := count() - before
	listCache.prune(map[string]bool{})
	b2 := count()
	listCache.inspect(f.copyDir, f.global)
	oneCold := count() - b2
	if cold != oneCold {
		t.Errorf("24 concurrent cold calls started %d git processes, one cold call starts %d", cold, oneCold)
	}
}

func TestRepoCacheUncacheableConfigIsComputedLive(t *testing.T) {
	count := gitShim(t)
	f := newCacheFixture(t)
	mustGit(t, f.copyDir, "config", "includeIf.onbranch:main.path", "extra.cfg")
	listCache.inspect(f.copyDir, f.global)
	b := count()
	listCache.inspect(f.copyDir, f.global)
	if count() == b {
		t.Error("a copy with a conditional config include was served from the cache")
	}
}

func TestRepoListCachesCustomFetchRefspec(t *testing.T) {
	count := gitShim(t)
	f := newCacheFixture(t)
	d := f.copyDir
	wt := filepath.Join(filepath.Dir(d), "copy@wt")
	mustGit(t, d, "worktree", "add", "-b", "temp/wt", wt)
	WorkingCopyID(d)
	WorkingCopyID(wt)
	c := &repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 2), max: 2}
	setFetch := func(dst string) {
		mustGit(t, d, "config", "remote.origin.fetch", "+refs/heads/main:refs/remotes/"+dst)
	}
	check := func(behind int, target string, upstream bool, relation string) {
		t.Helper()
		repos := []Repo{{Name: "copy", Path: d}, {Name: "copy@wt", Path: wt}}
		fillGitFacts(c, repos, []int{0, 1}, f.global)
		if repos[0].Behind != behind {
			t.Errorf("behind = %d, want %d", repos[0].Behind, behind)
		}
		i := repos[1].Integration
		if i == nil || i.TargetBranch != target || i.TargetUpstream != upstream || i.Relation != relation {
			t.Errorf("integration = %+v, want %s, upstream=%t, %s", i, target, upstream, relation)
		}
	}
	setFetch("origin/main")
	before := count()
	check(0, "origin/main", true, "same")
	if cold := count(); cold == before {
		t.Fatal("cold list started no git")
	}
	before = count()
	check(0, "origin/main", true, "same")
	if n := count() - before; n != 0 {
		t.Errorf("warm list started %d git processes, want 0", n)
	}
	// This refspec cannot map branch.main.merge. The status stays live, but Git
	// need only look for the mapping once while the config is unchanged.
	mustGit(t, d, "config", "remote.origin.fetch", "+refs/heads/other:refs/remotes/origin/other")
	c.inspect(d, f.global)
	before = count()
	c.inspect(d, f.global)
	if n := count() - before; n != 1 {
		t.Errorf("warm status with no mapped upstream started %d Git processes, want 1", n)
	}

	// Keep origin/main in place. Only the new mapping and then its destination change.
	setFetch("mirror/tracked")
	check(0, "main", false, "same")
	writeFile(t, filepath.Join(f.other, "b.txt"), "b\n")
	mustGit(t, f.other, "add", "b.txt")
	mustGit(t, f.other, "commit", "-m", "advance")
	mustGit(t, f.other, "push", "origin", "HEAD:main")
	mustGit(t, d, "fetch", "--no-write-fetch-head", "--no-auto-maintenance", "--refmap=", "origin", "main:refs/remotes/mirror/tracked")
	check(1, "mirror/tracked", true, "contained")
	before = count()
	check(1, "mirror/tracked", true, "contained")
	if n := count() - before; n != 0 {
		t.Errorf("warm remapped list started %d git processes, want 0", n)
	}

	// A symbolic destination can move without its own file changing.
	mustGit(t, d, "symbolic-ref", "refs/remotes/mirror/tracked", "refs/remotes/mirror/target")
	mustGit(t, d, "update-ref", "refs/remotes/mirror/target", "HEAD")
	f.check(t, d, "symbolic upstream at HEAD")
	mustGit(t, d, "fetch", "--no-write-fetch-head", "--no-auto-maintenance", "--refmap=", "origin", "main:refs/remotes/mirror/target")
	f.check(t, d, "only the symbolic upstream's target moved")
}

func TestRepoCacheRetriesFailedGitFacts(t *testing.T) {
	count := gitShim(t)
	f := newCacheFixture(t)
	d := f.copyDir
	wt := filepath.Join(filepath.Dir(d), "copy@wt")
	mustGit(t, d, "worktree", "add", "-b", "temp/wt", wt)
	mustGit(t, d, "config", "remote.origin.fetch", "+refs/heads/main:refs/remotes/origin/main")

	t.Run("fetch mapping", func(t *testing.T) {
		c := &repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 2), max: 2}
		restore := failGitMatching(t, "*for-each-ref*%(upstream)*")
		if s, _ := c.inspect(d, f.global); s.Branch != "main" {
			t.Fatalf("expected live status after a failed mapping, got %+v", s)
		}
		restore()
		before := count()
		c.inspect(d, f.global)
		if count() == before {
			t.Fatal("status was cached during the failed mapping lookup")
		}
		before = count()
		c.inspect(d, f.global)
		if n := count() - before; n != 0 {
			t.Errorf("warm status after a failed mapping started %d Git processes, want 0", n)
		}
	})
	t.Run("integration target", func(t *testing.T) {
		c := &repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 2), max: 2}
		restore := failGitMatching(t, "*rev-parse*--symbolic-full-name*")
		if i := c.integration(wt, d, "main", f.global); i.TargetUpstream || i.TargetBranch != "main" || i.Relation != "same" {
			t.Fatalf("expected the parent HEAD fallback, got %+v", i)
		}
		restore()
		if i := c.integration(wt, d, "main", f.global); !i.TargetUpstream || i.TargetBranch != "origin/main" || i.Relation != "same" {
			t.Errorf("integration did not recover on the next call: %+v", i)
		}
	})
	t.Run("remote reachability", func(t *testing.T) {
		c := &repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 2), max: 2}
		restore := failGitMatching(t, "*for-each-ref*--contains=HEAD*")
		if s, id := c.inspect(wt, f.global); !id.worktree || s.OnRemote {
			t.Fatalf("expected a linked worktree with unconfirmed reachability, got %+v, %+v", s, id)
		}
		restore()
		if s, _ := c.inspect(wt, f.global); !s.OnRemote {
			t.Errorf("remote reachability did not recover on the next call: %+v", s)
		}
	})
	t.Run("unborn worktree", func(t *testing.T) {
		c := &repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 2), max: 2}
		mustGit(t, wt, "symbolic-ref", "HEAD", "refs/heads/temp/unborn")
		if s, id := c.inspect(wt, f.global); !id.worktree || !s.Unborn || s.OnRemote {
			t.Fatalf("expected an unborn worktree with no remote commit, got %+v, %+v", s, id)
		}
		before := count()
		c.inspect(wt, f.global)
		if n := count() - before; n != 0 {
			t.Errorf("warm status for an unborn worktree started %d Git processes, want 0", n)
		}
	})
}

// The clone's default fetch refspec: the upstream is read from the config text, so no Git
// mapping is on hand to check a parent-HEAD comparison against.
func TestRepoCacheRetriesFailedDefaultUpstream(t *testing.T) {
	count := gitShim(t)
	f := newCacheFixture(t)
	d := f.copyDir
	wt := filepath.Join(filepath.Dir(d), "copy@wt")
	mustGit(t, d, "worktree", "add", "-b", "temp/wt", wt)

	const lookup = "*rev-parse*--symbolic-full-name*"
	for _, fault := range []struct {
		name, pattern string
		also          []string
	}{
		{name: "upstream name", pattern: lookup},
		{name: "upstream commit", pattern: "*rev-parse*refs/remotes/origin/main*"},
		{name: "name and confirmation", pattern: lookup, also: []string{"*for-each-ref*%(upstream)*"}},
	} {
		t.Run(fault.name, func(t *testing.T) {
			c := &repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 2), max: 2}
			restore := failGitMatching(t, fault.pattern, fault.also...)
			if i := c.integration(wt, d, "main", f.global); i.TargetUpstream || i.Relation != "same" {
				t.Fatalf("expected the parent HEAD fallback, got %+v", i)
			}
			restore()
			if i := c.integration(wt, d, "main", f.global); !i.TargetUpstream || i.TargetBranch != "origin/main" {
				t.Fatalf("integration did not recover on the next call: %+v", i)
			}
			before := count()
			c.integration(wt, d, "main", f.global)
			if n := count() - before; n != 0 {
				t.Errorf("warm integration started %d Git processes, want 0", n)
			}
		})
	}
}

// onUpstreamLookup runs script just before Git resolves the parent's upstream, which is
// after the fingerprint was taken. restore puts the plain PATH back.
func onUpstreamLookup(t *testing.T, script string) (restore func()) {
	t.Helper()
	return onGitCall(t, "*--symbolic-full-name*", script)
}

// onGitCall runs script just before each git whose arguments match the shell pattern.
// restore puts the plain PATH back.
func onGitCall(t *testing.T, pattern, script string) (restore func()) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	shim := t.TempDir()
	body := "#!/bin/sh\ncase \"$*\" in " + pattern + ") " + script + ";; esac\nexec \"$AF_TEST_NEXT_GIT\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(shim, "git"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	t.Setenv("AF_TEST_NEXT_GIT", real)
	t.Setenv("PATH", shim+string(os.PathListSeparator)+path)
	return func() { t.Setenv("PATH", path) }
}

// A file that is away or unreadable for one lookup comes back with the signature it had,
// so whatever was answered without it must not be remembered.
func TestRepoCacheRetriesAfterAMomentaryFileFault(t *testing.T) {
	const away = `mv "$AF_TEST_FILE" "$AF_TEST_FILE.away"`
	for _, tc := range []struct {
		name, fault string
		// prepare sets the repository up and returns the file the fault hits and the
		// upstream a healthy comparison names.
		prepare func(t *testing.T, d, oid string) (file, upstream string)
		heal    func(file string) error
	}{
		{"unreadable loose ref", `chmod 000 "$AF_TEST_FILE"`, func(t *testing.T, d, oid string) (string, string) {
			return looseRef(t, d, "origin/main", oid), "origin/main"
		}, func(file string) error { return os.Chmod(file, 0o644) }},
		{"loose ref away", away, func(t *testing.T, d, oid string) (string, string) {
			mustGit(t, d, "update-ref", "-d", "refs/remotes/origin/main")
			return looseRef(t, d, "origin/main", oid), "origin/main"
		}, func(file string) error { return os.Rename(file+".away", file) }},
		{"include that maps the upstream away", away, func(t *testing.T, d, oid string) (string, string) {
			file := filepath.Join(d, ".git", "settings", "tracking.cfg")
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, file, "[remote \"origin\"]\n\tfetch = +refs/heads/main:refs/remotes/origin/custom\n")
			config := filepath.Join(d, ".git", "config")
			body, err := os.ReadFile(config)
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, config, "[include]\n\tpath = settings/tracking.cfg\n"+string(body))
			looseRef(t, d, "origin/custom", oid)
			return file, "origin/custom"
		}, func(file string) error { return os.Rename(file+".away", file) }},
		{"include that sets the upstream away", away, func(t *testing.T, d, _ string) (string, string) {
			file := filepath.Join(d, ".git", "settings", "tracking.cfg")
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, file, "[branch \"main\"]\n\tremote = origin\n\tmerge = refs/heads/main\n")
			mustGit(t, d, "config", "--remove-section", "branch.main")
			mustGit(t, d, "config", "include.path", "settings/tracking.cfg")
			return file, "origin/main"
		}, func(file string) error { return os.Rename(file+".away", file) }},
		{"config behind a link away", away, func(t *testing.T, d, _ string) (string, string) {
			config := filepath.Join(d, ".git", "config")
			file := filepath.Join(d, ".git", "settings", "local.cfg")
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(config, file); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("settings/local.cfg", config); err != nil {
				t.Fatal(err)
			}
			return file, "origin/main"
		}, func(file string) error { return os.Rename(file+".away", file) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.fault != away && os.Getuid() == 0 {
				t.Skip("root reads a mode 000 file")
			}
			f := newCacheFixture(t)
			d := f.copyDir
			wt := filepath.Join(filepath.Dir(d), "copy@wt")
			mustGit(t, d, "worktree", "add", "-b", "temp/wt", wt)
			oid, err := runEnv(d, nil, "rev-parse", "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			file, upstream := tc.prepare(t, d, oid)
			t.Setenv("AF_TEST_FILE", file)
			c := &repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 2), max: 2}
			restore := onUpstreamLookup(t, tc.fault)
			if i := c.integration(wt, d, "main", f.global); i.TargetBranch == upstream {
				t.Fatalf("the fault did not change the comparison: %+v", i)
			}
			restore()
			if err := tc.heal(file); err != nil {
				t.Fatal(err)
			}
			if i := c.integration(wt, d, "main", f.global); !i.TargetUpstream || i.TargetBranch != upstream {
				t.Errorf("integration did not recover: %+v", i)
			}
		})
	}
}

// Git reads a config include that is not there as empty. A mapping asked for during such a
// moment says "no upstream", and must not be kept under the signatures of the healthy files.
func TestRepoCacheForgetsAMappingReadWithoutItsInclude(t *testing.T) {
	const away = `mv "$AF_TEST_FILE" "$AF_TEST_FILE.away"`
	const back = away + `; "$AF_TEST_NEXT_GIT" "$@"; rc=$?; mv "$AF_TEST_FILE.away" "$AF_TEST_FILE"; exit $rc`
	for _, tc := range []struct {
		name, fault   string
		global, stays bool // where the include is declared; whether it is still away afterwards
		// links, "name>target" under the include's directory, lead from the declared path to
		// the file; swapped is what goes away, the file itself when empty.
		links             []string
		declared, swapped string
	}{
		{name: "local include still away after Git", fault: away, stays: true},
		{name: "local include back before Git returns", fault: back},
		{name: "global include back before Git returns", fault: back, global: true},
		{name: "link to the include", fault: back,
			links: []string{"link.cfg>real/tracking.cfg"}, declared: "link.cfg", swapped: "link.cfg"},
		{name: "link in the middle of a chain", fault: back,
			links: []string{"link.cfg>middle.cfg", "middle.cfg>real/tracking.cfg"}, declared: "link.cfg", swapped: "middle.cfg"},
		{name: "linked directory of the include", fault: back,
			links: []string{"settings>real"}, declared: "settings/tracking.cfg", swapped: "settings"},
		{name: "directory of the include", fault: back, declared: "real/tracking.cfg", swapped: "real"},
		{name: "directory further above the include", fault: back, declared: "real/tracking.cfg", swapped: "."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count := gitShim(t)
			f := newCacheFixture(t)
			d := f.copyDir
			wt := filepath.Join(filepath.Dir(d), "copy@wt")
			mustGit(t, d, "worktree", "add", "-b", "temp/wt", wt)
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "real"), 0o755); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, "real", "tracking.cfg")
			writeFile(t, file, "[branch \"main\"]\n\tremote = origin\n\tmerge = refs/heads/main\n")
			for _, link := range tc.links {
				name, target, _ := strings.Cut(link, ">")
				if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}
			declared, swapped := file, file
			if tc.declared != "" {
				declared, swapped = filepath.Join(dir, tc.declared), filepath.Join(dir, tc.swapped)
			}
			mustGit(t, d, "config", "--remove-section", "branch.main")
			if tc.global {
				writeFile(t, os.Getenv("GIT_CONFIG_GLOBAL"), "[include]\n\tpath = "+declared+"\n")
				f.global = globalConfigPaths()
			} else {
				mustGit(t, d, "config", "include.path", declared)
			}
			other := childCommit(t, d)
			t.Setenv("AF_TEST_FILE", swapped)
			c := newTestCache()
			restore := onGitCall(t, "*for-each-ref*'%(upstream)'*", tc.fault)
			c.inspect(d, f.global)
			restore()
			if tc.stays {
				if err := os.Rename(swapped+".away", swapped); err != nil {
					t.Fatal(err)
				}
			}
			if tc.global {
				f.global = globalConfigPaths() // the next request
			}
			if i := c.integration(wt, d, "main", f.global); i.TargetBranch != "origin/main" || i.Relation != "same" {
				t.Fatalf("integration with the include back = %+v", i)
			}
			before := count()
			c.integration(wt, d, "main", f.global)
			if n := count() - before; n != 0 {
				t.Errorf("warm integration started %d Git processes, want 0", n)
			}
			// A mapping kept as "no upstream" leaves the upstream's ref unwatched.
			mustGit(t, d, "update-ref", "refs/remotes/origin/main", other)
			if i := c.integration(wt, d, "main", f.global); i.TargetUnique != 1 {
				t.Errorf("integration after the upstream moved = %+v, want 1 commit behind", i)
			}
		})
	}
}

// A link gone before the links are listed is not among them: the files are checked between
// that listing and Git.
func TestRepoCacheChecksTheFilesBeforeAskingForAMapping(t *testing.T) {
	f := newCacheFixture(t)
	d := f.copyDir
	dir := t.TempDir()
	file, link := filepath.Join(dir, "tracking.cfg"), filepath.Join(dir, "link.cfg")
	writeFile(t, file, "[branch \"main\"]\n\tremote = origin\n\tmerge = refs/heads/main\n")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	mustGit(t, d, "config", "--remove-section", "branch.main")
	var fp fingerprint
	fp.add(link)
	if err := os.Rename(link, link+".away"); err != nil {
		t.Fatal(err)
	}
	mustGit(t, d, "config", "include.path", link)
	t.Setenv("AF_TEST_FILE", link)
	onGitCall(t, "*for-each-ref*", `"$AF_TEST_NEXT_GIT" "$@"; rc=$?; mv "$AF_TEST_FILE.away" "$AF_TEST_FILE"; exit $rc`)
	c := newTestCache()
	if _, ok := c.mappedRefsFingerprint(nil, d, f.global, fp, filepath.Join(d, ".git"), "refs/heads/main", true); ok {
		t.Error("a mapping was accepted with a watched file missing when Git was asked")
	}
}

// Links past the cap cannot be compared, so no mapping is accepted over them.
func TestRepoCacheKeepsNoMappingPastTheLinkCap(t *testing.T) {
	f := newCacheFixture(t)
	d := f.copyDir
	for _, tc := range []struct {
		links int
		want  bool
	}{{maxWatchedLinks, true}, {maxWatchedLinks + 1, false}} {
		// The cap counts every link on the way, so the temp directory must add none.
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "file")
		writeFile(t, file, "")
		var fp fingerprint
		for i := range tc.links {
			link := filepath.Join(dir, fmt.Sprintf("link%d", i))
			if err := os.Symlink(file, link); err != nil {
				t.Fatal(err)
			}
			fp.add(link)
		}
		_, ok := newTestCache().mappedRefsFingerprint(nil, d, f.global, fp, filepath.Join(d, ".git"), "refs/heads/main", true)
		if ok != tc.want {
			t.Errorf("%d links: mapping accepted = %t, want %t", tc.links, ok, tc.want)
		}
	}
}

// declareInclude appends an include of file to the git config at config. The path is quoted:
// `git config` writes one with spaces bare, which the fingerprint does not follow, and the
// temp directory may hold spaces.
func declareInclude(t *testing.T, config, file string) {
	t.Helper()
	body, err := os.ReadFile(config)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	writeFile(t, config, string(body)+"[include]\n\tpath = \""+file+"\"\n")
}

// Git reads a config include that is not there as empty and exits 0. Whatever was read during
// such a moment must not be kept under the signatures of the healthy files.
func TestRepoCacheForgetsAnAnswerReadWithoutItsInclude(t *testing.T) {
	const away = `mv "$AF_TEST_FILE" "$AF_TEST_FILE.away"`
	const back = away + `; "$AF_TEST_NEXT_GIT" "$@"; rc=$?; mv "$AF_TEST_FILE.away" "$AF_TEST_FILE"; exit $rc`
	// A site is one remembered answer. read reports it, healthy says whether it is the one
	// Git gives with the include in place.
	type site struct {
		name, include, lookup string
		// prepare makes the answer depend on the include and returns the reader.
		prepare func(t *testing.T, f *cacheFixture) (read func(c *repoCache) (answer string, healthy bool))
	}
	sites := []site{
		{name: "status", lookup: "*--porcelain=v2*",
			include: "[branch \"main\"]\n\tremote = origin\n\tmerge = refs/heads/main\n",
			prepare: func(t *testing.T, f *cacheFixture) func(*repoCache) (string, bool) {
				d := f.copyDir
				mustGit(t, d, "config", "--remove-section", "branch.main")
				mustGit(t, d, "update-ref", "refs/remotes/origin/main", childCommit(t, d))
				return func(c *repoCache) (string, bool) {
					st, _ := c.inspect(d, f.global)
					return fmt.Sprintf("status %+v", st), st.Behind == 1
				}
			}},
		{name: "identity", lookup: "*get-url*",
			include: "[remote \"origin\"]\n\turl = https://github.com/acme/widgets.git\n",
			prepare: func(t *testing.T, f *cacheFixture) func(*repoCache) (string, bool) {
				d := f.copyDir
				mustGit(t, d, "config", "--unset", "remote.origin.url")
				return func(c *repoCache) (string, bool) {
					_, id := c.inspect(d, f.global)
					return fmt.Sprintf("identity %+v", id), id.remotePath == "acme/widgets"
				}
			}},
		// The include makes the parent track its own branch, so the comparison is with the
		// parent's HEAD. Without it Git names origin/main, and the mapping, which holds no
		// remote-tracking ref, has nothing to refuse that with.
		{name: "integration", lookup: "*--symbolic-full-name*",
			include: "[branch \"main\"]\n\tremote = .\n",
			prepare: func(t *testing.T, f *cacheFixture) func(*repoCache) (string, bool) {
				d := f.copyDir
				wt := filepath.Join(filepath.Dir(d), "copy@wt")
				mustGit(t, d, "worktree", "add", "-b", "temp/wt", wt)
				return func(c *repoCache) (string, bool) {
					i := c.integration(wt, d, "main", f.global)
					return fmt.Sprintf("integration %+v", i), !i.TargetUpstream && i.TargetBranch == "main"
				}
			}},
	}
	for _, tc := range []struct {
		name, fault   string
		global, stays bool // where the include is declared; whether it is still away afterwards
		// link, "name>target" under the include's directory, leads from the declared path to
		// the file; swapped is what goes away.
		link, declared, swapped string
	}{
		{name: "local include still away after Git", fault: away, stays: true,
			declared: "real/tracking.cfg", swapped: "real/tracking.cfg"},
		{name: "local include back before Git returns", fault: back,
			declared: "real/tracking.cfg", swapped: "real/tracking.cfg"},
		{name: "global include back before Git returns", fault: back, global: true,
			declared: "real/tracking.cfg", swapped: "real/tracking.cfg"},
		{name: "link to the local include", fault: back,
			link: "link.cfg>real/tracking.cfg", declared: "link.cfg", swapped: "link.cfg"},
		{name: "directory of the local include", fault: back,
			declared: "real/tracking.cfg", swapped: "real"},
	} {
		for _, at := range sites {
			// A global include is read before the repository config, which names the
			// parent's remote itself: the include cannot change the comparison.
			if tc.global && at.name == "integration" {
				continue
			}
			t.Run(at.name+"/"+tc.name, func(t *testing.T) {
				count := gitShim(t)
				f := newCacheFixture(t)
				d := f.copyDir
				dir := t.TempDir()
				if err := os.Mkdir(filepath.Join(dir, "real"), 0o755); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(dir, "real", "tracking.cfg"), at.include)
				if name, target, ok := strings.Cut(tc.link, ">"); ok {
					if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
						t.Fatal(err)
					}
				}
				declared, swapped := filepath.Join(dir, tc.declared), filepath.Join(dir, tc.swapped)
				read := at.prepare(t, f)
				if tc.global {
					declareInclude(t, os.Getenv("GIT_CONFIG_GLOBAL"), declared)
					f.global = globalConfigPaths()
				} else {
					declareInclude(t, filepath.Join(d, ".git", "config"), declared)
				}
				t.Setenv("AF_TEST_FILE", swapped)
				c := newTestCache()
				restore := onGitCall(t, at.lookup, tc.fault)
				if answer, healthy := read(c); healthy {
					t.Fatalf("the fault did not change the answer: %s", answer)
				}
				restore()
				if tc.stays {
					if err := os.Rename(swapped+".away", swapped); err != nil {
						t.Fatal(err)
					}
				}
				if tc.global {
					f.global = globalConfigPaths() // the next request
				}
				if answer, healthy := read(c); !healthy {
					t.Errorf("answer with the include back: %s", answer)
				}
				before := count()
				read(c)
				if n := count() - before; n != 0 {
					t.Errorf("warm read started %d Git processes, want 0", n)
				}
			})
		}
	}
}

// A config with many includes behind links is unusual but readable, and its answers must stay
// cached. Both HEADs are detached, so no upstream mapping is looked up first.
func TestRepoCacheKeepsAnswersBehindManyLinks(t *testing.T) {
	count := gitShim(t)
	f := newCacheFixture(t)
	d := f.copyDir
	mustGit(t, d, "checkout", "--detach")
	wt := filepath.Join(filepath.Dir(d), "copy@wt")
	mustGit(t, d, "worktree", "add", "--detach", wt)
	dir := t.TempDir()
	for i := range maxGitConfigFiles - 10 {
		target := filepath.Join(dir, fmt.Sprintf("%d.cfg", i))
		writeFile(t, target, "")
		for hop := range 3 {
			link := filepath.Join(dir, fmt.Sprintf("%d.link%d", i, hop))
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			target = link
		}
		declareInclude(t, filepath.Join(d, ".git", "config"), target)
	}
	c := newTestCache()
	c.inspect(d, f.global)
	before := count()
	c.inspect(d, f.global)
	if n := count() - before; n != 0 {
		t.Errorf("warm inspect started %d Git processes, want 0", n)
	}
	c.integration(wt, d, "main", f.global)
	before = count()
	c.integration(wt, d, "main", f.global)
	if n := count() - before; n != 0 {
		t.Errorf("warm integration started %d Git processes, want 0", n)
	}
}

// Files are created beside the watched ones all the time. That moves a directory's change time
// as a rename does, and must not cost the answers Git gave meanwhile.
func TestRepoCacheKeepsAnswersWhenEntriesAppearOnTheWay(t *testing.T) {
	f := newCacheFixture(t)
	d := f.copyDir
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "real", "tracking.cfg")
	writeFile(t, file, "[branch \"main\"]\n\tremote = origin\n\tmerge = refs/heads/main\n")
	mustGit(t, d, "config", "--remove-section", "branch.main")
	declareInclude(t, filepath.Join(d, ".git", "config"), file)
	wt := filepath.Join(filepath.Dir(d), "copy@wt")
	mustGit(t, d, "worktree", "add", "-b", "temp/wt", wt)
	t.Setenv("AF_TEST_DIR", dir)
	lookups := []string{"--porcelain=v2", "%(upstream)", "get-url", "--symbolic-full-name"}
	onGitCall(t, "*--porcelain=v2*|*for-each-ref*'%(upstream)'*|*get-url*|*--symbolic-full-name*",
		`printf '%s\n' "$*" >>"$AF_TEST_DIR/ran"; : >"$AF_TEST_DIR/real/beside.$$"; : >"$AF_TEST_DIR/beside.$$"; : >"$AF_TEST_DIR/real/gone.$$"; rm "$AF_TEST_DIR/real/gone.$$"`)
	c := newTestCache()
	c.inspect(d, f.global)
	c.integration(wt, d, "main", f.global)
	ran, err := os.ReadFile(filepath.Join(dir, "ran"))
	if err != nil {
		t.Fatal(err)
	}
	for _, lookup := range lookups {
		if !strings.Contains(string(ran), lookup) {
			t.Fatalf("the fault did not run for %s:\n%s", lookup, ran)
		}
	}
	e := c.entry(d)
	if !e.mappedUpstream.valid {
		t.Error("the mapping was not kept")
	}
	if !e.status.valid {
		t.Error("the status was not kept")
	}
	if !e.ident.valid {
		t.Error("the identity was not kept")
	}
	if !c.entry(wt).integ.valid {
		t.Error("the integration was not kept")
	}
}

// childCommit makes a commit on top of HEAD without moving any ref.
func childCommit(t *testing.T, d string) string {
	t.Helper()
	oid, err := runEnv(d, nil, "-c", "user.email=t@example.com", "-c", "user.name=t",
		"commit-tree", "-p", "HEAD", "-m", "other", "HEAD^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	return oid
}

// A remote branch ending in a Unicode space does not take the name without it: a rename to
// that name must not be refused.
func TestBranchNameStatusKeepsAUnicodeSpace(t *testing.T) {
	f := newCacheFixture(t)
	mustGit(t, f.copyDir, "update-ref", "refs/remotes/origin/draft ", "HEAD")
	if local, remote := BranchNameStatus(f.copyDir, "draft"); local || remote {
		t.Errorf("draft: local %t, remote %t, want neither", local, remote)
	}
	if _, remote := BranchNameStatus(f.copyDir, "draft "); !remote {
		t.Error("the remote branch ending in U+00A0 was not found under its own name")
	}
}

// With no upstream and a clean tree, "# branch.head" is the last line git status prints.
func TestRepoListKeepsAUnicodeSpaceEndingTheStatusOutput(t *testing.T) {
	const branch = "draft\u00a0"
	f := newCacheFixture(t)
	d := f.copyDir
	wt := filepath.Join(ReposRoot(), "copy@wt")
	mustGit(t, d, "worktree", "add", "-b", "temp/wt", wt)
	mustGit(t, d, "checkout", "-b", branch)
	WorkingCopyID(d)
	WorkingCopyID(wt)
	repos := []Repo{{Name: "copy", Path: d}, {Name: "copy@wt", Path: wt}}
	fillGitFacts(newTestCache(), repos, []int{0, 1}, f.global)
	if repos[0].Branch != branch || repos[0].Dirty {
		t.Fatalf("parent = %q (dirty %t), want the clean branch %q", repos[0].Branch, repos[0].Dirty, branch)
	}
	if i := repos[1].Integration; i == nil || i.TargetUpstream || i.TargetBranch != branch {
		t.Errorf("integration = %+v, want the parent HEAD comparison labelled %q", i, branch)
	}
}

// looseRef writes refs/remotes/<name> as its own file and returns the path.
func looseRef(t *testing.T, d, name, oid string) string {
	t.Helper()
	ref := filepath.Join(d, ".git", "refs", "remotes", filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(ref), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, ref, oid+"\n")
	return ref
}

func TestFingerprintLacksRef(t *testing.T) {
	const ref = "refs/remotes/origin/main"
	loose := filepath.FromSlash(ref)
	sha := strings.Repeat("a", 40)
	listed := map[string]string{"packed-refs": "# pack-refs\n" + sha + " " + ref + "\n"}
	unlisted := map[string]string{"packed-refs": sha + " " + ref + "2\n"}
	nbsp := ref + "\u00a0branch"
	spaced := map[string]string{"packed-refs": sha + " " + nbsp + "\n"}
	for _, tc := range []struct {
		name  string
		ref   string // ref when empty
		files map[string]string
		after func(dir string) error // what happens once the fingerprint is taken
		want  bool
	}{
		{name: "packed, Unicode space in the name", ref: nbsp, files: spaced},
		{name: "only a longer name with a Unicode space", files: spaced, want: true},
		{name: "nothing", want: true},
		{name: "another packed ref", files: unlisted, want: true},
		{name: "loose", files: map[string]string{loose: sha}},
		{name: "packed", files: listed},
		{name: "packed, tab separated", files: map[string]string{"packed-refs": sha + "\t" + ref + "\n"}},
		{name: "loose ref gone since", files: map[string]string{loose: sha}, after: func(dir string) error {
			return os.Remove(filepath.Join(dir, loose))
		}},
		{name: "packed-refs gone since", files: listed, after: func(dir string) error {
			return os.Remove(filepath.Join(dir, "packed-refs"))
		}},
		{name: "packed-refs replaced since", files: listed, after: func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "packed-refs"), nil, 0o644)
		}},
		{name: "packed-refs unreadable", files: unlisted, after: func(dir string) error {
			if os.Getuid() == 0 {
				t.Skip("root reads a mode 000 file")
			}
			return os.Chmod(filepath.Join(dir, "packed-refs"), 0)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, body := range tc.files {
				p := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				writeFile(t, p, body)
			}
			name := ref
			if tc.ref != "" {
				name = tc.ref
			}
			var fp fingerprint
			fp.add(filepath.Join(dir, filepath.FromSlash(name)))
			fp.add(filepath.Join(dir, "packed-refs"))
			if tc.after != nil {
				if err := tc.after(dir); err != nil {
					t.Fatal(err)
				}
			}
			if got := fp.lacksRef(dir, name); got != tc.want {
				t.Errorf("lacksRef = %t, want %t", got, tc.want)
			}
		})
	}
	if (fingerprint{}).lacksRef(t.TempDir(), ref) {
		t.Error("a ref the fingerprint never watched was reported missing")
	}
}

// Git reads an upper-case object ID in a loose ref as a direct ref.
func TestRepoCacheWarmCallWithUpperCaseRef(t *testing.T) {
	count := gitShim(t)
	f := newCacheFixture(t)
	oid, err := runEnv(f.copyDir, nil, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	ref := filepath.Join(f.copyDir, ".git", "refs", "remotes", "origin", "main")
	if err := os.MkdirAll(filepath.Dir(ref), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, ref, strings.ToUpper(oid)+"\n")
	c := &repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 2), max: 2}
	c.inspect(f.copyDir, f.global)
	before := count()
	c.inspect(f.copyDir, f.global)
	if n := count() - before; n != 0 {
		t.Errorf("warm status started %d Git processes, want 0", n)
	}
}

// A comparison against the parent's HEAD that is the right answer stays cached.
func TestRepoCacheRemembersExpectedHeadComparison(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup []string
	}{
		{"upstream ref is gone", []string{"update-ref", "-d", "refs/remotes/origin/main"}},
		{"no upstream", []string{"branch", "--unset-upstream"}},
		{"local upstream", []string{"branch", "--set-upstream-to=temp/wt"}},
		{"detached parent", []string{"checkout", "--detach"}},
		{"remote without a fetch line", []string{"config", "--unset", "remote.origin.fetch"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count := gitShim(t)
			f := newCacheFixture(t)
			d := f.copyDir
			wt := filepath.Join(filepath.Dir(d), "copy@wt")
			mustGit(t, d, "worktree", "add", "-b", "temp/wt", wt)
			mustGit(t, d, tc.setup...)
			c := &repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 2), max: 2}
			if i := c.integration(wt, d, "main", f.global); i.TargetUpstream || i.Relation != "same" {
				t.Fatalf("expected the parent HEAD comparison, got %+v", i)
			}
			before := count()
			c.integration(wt, d, "main", f.global)
			if n := count() - before; n != 0 {
				t.Errorf("warm integration started %d Git processes, want 0", n)
			}
		})
	}
}

// Git allows a Unicode space in a ref or remote name, also as its last character, where
// trimming it would name the neighbour that lacks it.
func TestRepoCacheKeepsUnicodeSpacesInNames(t *testing.T) {
	const nbsp = "\u00a0"
	// upstream "" means the named ref does not exist: the comparison is with the parent's HEAD.
	for _, tc := range []struct {
		name, upstream string
		setup          func(t *testing.T, d, other string)
	}{
		// An include makes the cache ask Git for the mapping instead of reading it.
		{"mapped upstream branch", "origin/review" + nbsp, func(t *testing.T, d, other string) {
			mustGit(t, d, "update-ref", "refs/remotes/origin/review", "HEAD")
			mustGit(t, d, "update-ref", "refs/remotes/origin/review"+nbsp, other)
			mustGit(t, d, "config", "branch.main.merge", "refs/heads/review"+nbsp)
			mustGit(t, d, "config", "include.path", "none.cfg")
		}},
		{"mapped upstream that is gone", "", func(t *testing.T, d, _ string) {
			mustGit(t, d, "config", "branch.main.merge", "refs/heads/gone"+nbsp)
			mustGit(t, d, "config", "include.path", "none.cfg")
		}},
		{"upstream branch", "origin/review" + nbsp, func(t *testing.T, d, other string) {
			mustGit(t, d, "update-ref", "refs/remotes/origin/review", "HEAD")
			mustGit(t, d, "update-ref", "refs/remotes/origin/review"+nbsp, other)
			mustGit(t, d, "config", "branch.main.merge", "refs/heads/review"+nbsp)
		}},
		{"remote", "origin" + nbsp + "/main", func(t *testing.T, d, other string) {
			mustGit(t, d, "remote", "add", "origin"+nbsp, d)
			mustGit(t, d, "update-ref", "refs/remotes/origin"+nbsp+"/main", other)
			mustGit(t, d, "config", "branch.main.remote", "origin"+nbsp)
		}},
		{"checked-out branch", "origin/topic", func(t *testing.T, d, other string) {
			mustGit(t, d, "checkout", "-b", "main"+nbsp)
			mustGit(t, d, "update-ref", "refs/remotes/origin/topic", other)
			mustGit(t, d, "config", "branch.main"+nbsp+".remote", "origin")
			mustGit(t, d, "config", "branch.main"+nbsp+".merge", "refs/heads/topic")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count := gitShim(t)
			f := newCacheFixture(t)
			d := f.copyDir
			wt := filepath.Join(filepath.Dir(d), "copy@wt")
			mustGit(t, d, "worktree", "add", "-b", "temp/wt", wt)
			other, err := runEnv(d, nil, "-c", "user.email=t@example.com", "-c", "user.name=t",
				"commit-tree", "-p", "HEAD", "-m", "other", "HEAD^{tree}")
			if err != nil {
				t.Fatal(err)
			}
			tc.setup(t, d, other)
			WorkingCopyID(d)
			c := &repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 2), max: 2}
			c.inspect(d, f.global)
			i := c.integration(wt, d, "main", f.global)
			if tc.upstream == "" {
				if i.TargetUpstream || i.Relation != "same" {
					t.Fatalf("integration = %+v, want the parent HEAD comparison", i)
				}
			} else if i.TargetBranch != tc.upstream || i.TargetUnique != 1 {
				t.Fatalf("integration = %+v, want 1 commit behind %q", i, tc.upstream)
			}
			before := count()
			c.inspect(d, f.global)
			c.integration(wt, d, "main", f.global)
			if n := count() - before; n != 0 {
				t.Errorf("warm list started %d Git processes, want 0", n)
			}
		})
	}
}

// Moving the target of a symbolic ref leaves the ref file the cache would watch unchanged.
func TestRepoCacheFollowsSymbolicRefTargets(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, d, first string)
		moved string // the ref only the symbolic one points at
		// what moving it changes: the parent's status, the worktree's comparison, or both
		status, integ bool
	}{
		{"upstream", func(t *testing.T, d, first string) {
			mustGit(t, d, "update-ref", "refs/remotes/origin/target", first)
			mustGit(t, d, "symbolic-ref", "refs/remotes/origin/main", "refs/remotes/origin/target")
		}, "refs/remotes/origin/target", true, true},
		{"symlink HEAD", func(t *testing.T, d, _ string) {
			head := filepath.Join(d, ".git", "HEAD")
			if err := os.Remove(head); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("refs/heads/main", head); err != nil {
				t.Fatal(err)
			}
		}, "refs/remotes/origin/main", true, true},
		{"tracking branch", func(t *testing.T, d, _ string) {
			mustGit(t, d, "symbolic-ref", "refs/heads/alias", "refs/heads/main")
			mustGit(t, d, "symbolic-ref", "HEAD", "refs/heads/alias")
			mustGit(t, d, "config", "branch.alias.remote", "origin")
			mustGit(t, d, "config", "branch.alias.merge", "refs/heads/main")
		}, "refs/heads/main", true, false},
		{"branch without its own upstream", func(t *testing.T, d, _ string) {
			mustGit(t, d, "symbolic-ref", "refs/heads/alias", "refs/heads/main")
			mustGit(t, d, "symbolic-ref", "HEAD", "refs/heads/alias")
		}, "refs/heads/main", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCacheFixture(t)
			d := f.copyDir
			first, err := runEnv(d, nil, "rev-parse", "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			second, err := runEnv(d, nil, "-c", "user.email=t@example.com", "-c", "user.name=t",
				"commit-tree", "-p", first, "-m", "second", "HEAD^{tree}")
			if err != nil {
				t.Fatal(err)
			}
			wt := filepath.Join(filepath.Dir(d), "copy@wt")
			mustGit(t, d, "worktree", "add", "-b", "temp/wt", wt)
			tc.setup(t, d, first)
			WorkingCopyID(d)
			c := &repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 2), max: 2}
			before, _ := c.inspect(d, f.global)
			beforeInteg := c.integration(wt, d, "main", f.global)

			mustGit(t, d, "update-ref", tc.moved, second)
			want, err := GitStatus(d)
			if err != nil {
				t.Fatal(err)
			}
			if changed := want.Ahead != before.Ahead || want.Behind != before.Behind; changed != tc.status {
				t.Fatalf("moving %s: status changed = %t, want %t: %+v", tc.moved, changed, tc.status, want)
			}
			if got, _ := c.inspect(d, f.global); got != want {
				t.Errorf("status = %+v, want %+v", got, want)
			}
			wantInteg := GitWorktreeIntegration(d, wt, "main")
			if changed := wantInteg != beforeInteg; changed != tc.integ {
				t.Fatalf("moving %s: integration changed = %t, want %t: %+v", tc.moved, changed, tc.integ, wantInteg)
			}
			if got := c.integration(wt, d, "main", f.global); got != wantInteg {
				t.Errorf("integration = %+v, want %+v", got, wantInteg)
			}
		})
	}
}

func TestRepoCacheIsBounded(t *testing.T) {
	c := &repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 1)}
	for i := 0; i < maxCacheEntries+50; i++ {
		c.entry(fmt.Sprintf("/x/%d", i))
	}
	if n := len(c.entries); n > maxCacheEntries {
		t.Errorf("%d entries, cap is %d", n, maxCacheEntries)
	}
	c.prune(map[string]bool{"/x/60": true})
	if len(c.entries) > 1 {
		t.Errorf("prune left %d entries, want at most 1", len(c.entries))
	}
}

func TestUpstreamRef(t *testing.T) {
	cfg := "[remote \"origin\"]\n\turl = x\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n[branch \"main\"]\n\tremote = origin\n\tmerge = refs/heads/main\n"
	cases := []struct {
		name, cfg, branch, want string
		ok                      bool
	}{
		{"tracked", cfg, "main", "refs/remotes/origin/main", true},
		{"no upstream", cfg, "other", "", true},
		{"local upstream", "[branch \"a\"]\n\tremote = .\n\tmerge = refs/heads/b\n", "a", "refs/heads/b", true},
		{"include", cfg + "[include]\n\tpath = x\n", "main", "", false},
		{"custom refspec", strings.Replace(cfg, "refs/remotes/origin/*", "refs/remotes/o/*", 1), "main", "", false},
		{"other-case branch", strings.Replace(cfg, `branch "main"`, `branch "Main"`, 1), "main", "", true},
		{"reftable", cfg + "[extensions]\n\trefStorage = reftable\n", "main", "", false},
		{"leading BOM", "\ufeff[branch \"main\"]\n\tremote = origin\n\tmerge = refs/heads/main\n", "main", "refs/remotes/origin/main", true},
		{"inline comments", "[branch \"main\"] # comment\n\tremote = \"origin\" # remote\n\tmerge = refs/heads/main ; head\n", "main", "refs/remotes/origin/main", true},
	}
	for _, c := range cases {
		got, _, ok := upstreamRef(c.cfg, c.branch)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: upstreamRef = %q,%v want %q,%v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestRepoCacheFollowsConditionalIncludesLive(t *testing.T) {
	f := newCacheFixture(t)
	d := f.copyDir
	extra := filepath.Join(filepath.Dir(d), "extra.cfg")

	mustGit(t, d, "remote", "set-url", "origin", "https://github.com/acme/one.git")
	writeFile(t, extra, "[url \"https://gitlab.com/\"]\n\tinsteadOf = https://github.com/\n")
	mustGit(t, d, "config", "includeIf.onbranch:main.path", extra)
	f.check(t, d, "include, first")
	writeFile(t, extra, "[url \"https://bitbucket.org/\"]\n\tinsteadOf = https://github.com/\n")
	f.check(t, d, "include, changed only in the included file")
	if _, id := listCache.inspect(d, f.global); id.provider != "bitbucket" {
		t.Fatalf("ident = %+v after the included file changed", id)
	}
}

func TestRepoListCachesLocalConfigIncludes(t *testing.T) {
	count := gitShim(t)
	f := newCacheFixture(t)
	d := f.copyDir
	for _, name := range []string{"copy@one", "copy@two"} {
		wt := filepath.Join(ReposRoot(), name)
		mustGit(t, d, "worktree", "add", "-b", name, wt)
		WorkingCopyID(wt)
	}
	WorkingCopyID(d)
	mustGit(t, d, "remote", "set-url", "origin", "https://github.com/acme/one.git")
	mustGit(t, d, "config", "--remove-section", "branch.main")
	mustGit(t, d, "update-ref", "refs/remotes/origin/review", "HEAD")
	mustGit(t, d, "config", "include.path", "settings/first.cfg")
	cfgDir := filepath.Join(d, ".git", "nested", "settings")
	writeFile(t, filepath.Join(cfgDir, "first.cfg"), "[Include] ; local settings\n\tPath = \"../extra settings.cfg\"\n")
	if err := os.Symlink(cfgDir, filepath.Join(d, ".git", "settings")); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(d, ".git", "nested", "extra settings.cfg")
	c := &repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 2), max: 3}

	check := func(provider, target string, behind int, relation string) {
		t.Helper()
		repos := []Repo{
			{Name: "copy", Path: d},
			{Name: "copy@one", Path: filepath.Join(ReposRoot(), "copy@one")},
			{Name: "copy@two", Path: filepath.Join(ReposRoot(), "copy@two")},
		}
		fillGitFacts(c, repos, []int{0, 1, 2}, f.global)
		for _, r := range repos {
			if r.Provider != provider {
				t.Errorf("%s provider = %q, want %q", r.Name, r.Provider, provider)
			}
			if r.Name == "copy" {
				if r.Behind != behind {
					t.Errorf("parent behind = %d, want %d", r.Behind, behind)
				}
			} else if i := r.Integration; i == nil || i.TargetBranch != target || i.Relation != relation {
				t.Errorf("%s integration = %+v, want target %q and relation %q", r.Name, i, target, relation)
			}
		}
	}
	checkWarm := func(provider, target string, behind int, relation string) {
		t.Helper()
		before := count()
		check(provider, target, behind, relation)
		if n := count() - before; n != 0 {
			t.Errorf("warm list started %d Git processes, want 0", n)
		}
	}

	before := count()
	check("github", "main", 0, "same")
	if count() == before {
		t.Fatal("cold list started no Git processes")
	}
	checkWarm("github", "main", 0, "same")

	// Git initially ignores the missing include. It contributes both an identity
	// rewrite and the parent's tracking configuration as soon as it appears.
	writeFile(t, extra, "[url \"https://gitlab.com/\"]\n\tinsteadOf = https://github.com/\n"+
		"[branch \"main\"]\n\tremote = origin\n\tmerge = refs/heads/review\n")
	check("gitlab", "origin/review", 0, "same")
	checkWarm("gitlab", "origin/review", 0, "same")

	writeFile(t, filepath.Join(f.other, "b.txt"), "b\n")
	mustGit(t, f.other, "add", "b.txt")
	mustGit(t, f.other, "commit", "-m", "advance")
	mustGit(t, f.other, "push", "origin", "HEAD:main")
	mustGit(t, d, "fetch", "--no-write-fetch-head", "--no-auto-maintenance", "--refmap=", f.origin, "main:refs/remotes/origin/review")
	check("gitlab", "origin/review", 1, "contained")
	checkWarm("gitlab", "origin/review", 1, "contained")

	writeFile(t, extra, "[url \"https://bitbucket.org/\"]\n\tinsteadOf = https://github.com/\n")
	check("bitbucket", "main", 0, "same")
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	check("github", "main", 0, "same")

	absolute := filepath.Join(t.TempDir(), "shared.cfg")
	mustGit(t, d, "config", "include.path", absolute)
	writeFile(t, absolute, "[url \"https://gitlab.com/\"]\n\tinsteadOf = https://github.com/\n"+
		"[branch \"main\"]\n\tremote = origin\n\tmerge = refs/heads/review\n")
	check("gitlab", "origin/review", 1, "contained")
	checkWarm("gitlab", "origin/review", 1, "contained")
	writeFile(t, absolute, "[url \"https://bitbucket.org/\"]\n\tinsteadOf = https://github.com/\n"+
		"[branch \"main\"]\n\tremote = origin\n\tmerge = refs/heads/main\n")
	check("bitbucket", "origin/main", 0, "same")

	mustGit(t, d, "checkout", "--detach")
	check("bitbucket", "(detached)", 0, "same")
	checkWarm("bitbucket", "(detached)", 0, "same")
}

func TestRepoCacheComputesLocalIncludesWithLegacyRemotesLive(t *testing.T) {
	for _, tc := range []struct{ name, initial, changed string }{
		{"branches", "https://gitlab.com/acme/one.git\n", "https://bitbucket.org/acme/one.git\n"},
		{"remotes", "URL: https://gitlab.com/acme/one.git\n", "URL: https://bitbucket.org/acme/one.git\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count := gitShim(t)
			f := newCacheFixture(t)
			d := f.copyDir
			mustGit(t, d, "remote", "remove", "origin")
			mustGit(t, d, "config", "include.path", "extra.cfg")
			writeFile(t, filepath.Join(d, ".git", "extra.cfg"), "[user]\n\tname = Local Fixture\n")
			c := &repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 1), max: 1}

			c.inspect(d, f.global)
			before := count()
			if _, id := c.inspect(d, f.global); id.provider != "" || count() != before {
				t.Fatalf("warm list with no remote: provider = %q, Git processes = %d", id.provider, count()-before)
			}
			path := filepath.Join(d, ".git", tc.name, "origin")
			writeFile(t, path, tc.initial)
			if _, id := c.inspect(d, f.global); id.provider != "gitlab" {
				t.Fatalf("provider after creating legacy remote = %q, want gitlab", id.provider)
			}
			before = count()
			if _, id := c.inspect(d, f.global); id.provider != "gitlab" || count() == before {
				t.Fatalf("warm list with legacy remote: provider = %q, Git processes = %d", id.provider, count()-before)
			}
			writeFile(t, path, tc.changed)
			if _, id := c.inspect(d, f.global); id.provider != "bitbucket" {
				t.Fatalf("provider after editing legacy remote = %q, want bitbucket", id.provider)
			}
		})
	}
}

func TestRepoConfigFingerprintLeavesUnresolvedIncludesLive(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config")
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe.cfg"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("loop.cfg", filepath.Join(dir, "loop.cfg")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "extensions.cfg"), "[extensions]\n\tworktreeConfig = true\n")
	writeFile(t, filepath.Join(dir, "nested.cfg"), "[includeIf \"onbranch:main\"]\n\tpath = extra.cfg\n")
	for _, tc := range []struct{ name, config string }{
		{"inline", "[include] path = extra.cfg\n"},
		{"cycle", "[include]\n\tpath = config\n"},
		{"nonregular", "[include]\n\tpath = pipe.cfg\n"},
		{"lookup error", "[include]\n\tpath = loop.cfg\n"},
		{"worktree config", "[include]\n\tpath = extensions.cfg\n"},
		{"named home expansion", "[include]\n\tpath = ~somebody/extra.cfg\n"},
		{"prefix expansion", "[include]\n\tpath = %(prefix)/extra.cfg\n"},
		{"path qualifier", "[include]\n\tpath = :(optional)extra.cfg\n"},
		{"conditional in nested file", "[include]\n\tpath = nested.cfg\n"},
		{"continuation", "[include]\n\tpath = extra\\\n.cfg\n"},
		{"NUL", "[include]\n\tpath = extra\x00.cfg\n"},
		{"too many files", "[include]\n" + strings.Repeat("\tpath = missing.cfg\n", maxGitConfigFiles)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFile(t, cfg, tc.config)
			var fp fingerprint
			if _, _, ok := repoConfigFingerprint(&fp, dir, dir); ok {
				t.Error("fingerprint accepted an unresolved include")
			}
		})
	}
	writeFile(t, cfg, "[include]\n\tpath = extra.cfg\n")
	writeFile(t, filepath.Join(dir, "remotes"), "regular file\n")
	if _, _, ok := repoConfigFingerprint(&fingerprint{}, dir, dir); ok {
		t.Error("fingerprint accepted a legacy remote directory replaced by a file")
	}
}

func TestRepoCacheFollowsPerWorktreeConfig(t *testing.T) {
	f := newCacheFixture(t)
	wt := filepath.Join(filepath.Dir(f.copyDir), "copy@wt")
	mustGit(t, f.copyDir, "config", "extensions.worktreeConfig", "true")
	mustGit(t, f.copyDir, "worktree", "add", "-b", "temp/wt", wt)
	mustGit(t, wt, "remote", "set-url", "origin", "https://github.com/acme/one.git")
	mustGit(t, wt, "config", "--worktree", "url.https://gitlab.com/.insteadOf", "https://github.com/")
	f.check(t, wt, "config.worktree insteadOf, first")
	mustGit(t, wt, "config", "--worktree", "url.https://bitbucket.org/.insteadOf", "https://github.com/")
	mustGit(t, wt, "config", "--worktree", "--unset", "url.https://gitlab.com/.insteadOf")
	f.check(t, wt, "config.worktree insteadOf, changed")
}

func TestRepoCacheFollowsAGlobalUpstream(t *testing.T) {
	f := newCacheFixture(t)
	d := f.copyDir
	// The upstream is named only in ~/.gitconfig; the repo config has no [branch] section.
	mustGit(t, d, "config", "--remove-section", "branch.main")
	writeFile(t, filepath.Join(os.Getenv("HOME"), ".gitconfig"), "[branch \"main\"]\n\tremote = origin\n\tmerge = refs/heads/main\n")
	f.global = globalConfigPaths()
	mustGit(t, d, "fetch", "origin")
	f.check(t, d, "warm after the first fetch (FETCH_HEAD exists now)")
	writeFile(t, filepath.Join(f.other, "n.txt"), "n\n")
	mustGit(t, f.other, "add", ".")
	mustGit(t, f.other, "commit", "-m", "n")
	mustGit(t, f.other, "push", "origin", "HEAD:main")
	mustGit(t, d, "fetch", "origin")
	f.check(t, d, "fetch moved the globally named upstream")
	if st, _ := listCache.inspect(d, f.global); st.Behind != 1 {
		t.Fatalf("behind = %d, want 1", st.Behind)
	}
}

// A git call that failed is not an answer: it must not be remembered for minutes.
func TestRepoCacheDoesNotRememberAFailedGit(t *testing.T) {
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	f := newCacheFixture(t)
	mustGit(t, f.copyDir, "remote", "set-url", "origin", "https://github.com/acme/one.git")
	dir := t.TempDir()
	flag := filepath.Join(dir, "failed")
	script := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *get-url*) if [ ! -e %q ]; then : > %q; exit 1; fi;; esac\nexec %q \"$@\"\n", flag, flag, real)
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, id := listCache.inspect(f.copyDir, f.global); id.provider != "" {
		t.Fatalf("the shim did not fail the first get-url: %+v", id)
	}
	if _, id := listCache.inspect(f.copyDir, f.global); id.provider != "github" || id.remotePath != "acme/one" {
		t.Fatalf("a failed get-url was cached: %+v", id)
	}
	// A remote that is simply not configured IS an answer and is remembered.
	mustGit(t, f.copyDir, "remote", "remove", "origin")
	f.check(t, f.copyDir, "no origin")
}

// The entry cap is a performance bound: with fewer slots than copies, evictions between the
// two phases of a listing must not change any answer (a lost parent dir once became "").
func TestFillGitFactsSurvivesEvictionBetweenPhases(t *testing.T) {
	f := newCacheFixture(t)
	root := filepath.Dir(f.copyDir)
	repos := []Repo{{Name: "copy", Path: f.copyDir}}
	for _, n := range []string{"a", "b", "c", "d"} {
		wt := filepath.Join(root, "copy@"+n)
		mustGit(t, f.copyDir, "worktree", "add", "-b", "temp/"+n, wt)
		repos = append(repos, Repo{Name: "copy@" + n, Path: wt})
	}
	idx := []int{0, 1, 2, 3, 4}
	c := &repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 2), max: 2}
	fillGitFacts(c, repos, idx, f.global)
	if len(c.entries) > 2 {
		t.Fatalf("%d entries, cap is 2", len(c.entries))
	}
	for _, r := range repos[1:] {
		want := GitWorktreeIntegration(f.copyDir, r.Path, repos[0].Branch)
		if r.Integration == nil || *r.Integration != want || want.Relation != "same" {
			t.Errorf("%s: integration = %+v, want %+v", r.Name, r.Integration, want)
		}
		if r.Parent != "copy" {
			t.Errorf("%s: parent = %q", r.Name, r.Parent)
		}
	}
}

// A fetch refspec in the global config remaps where the upstream lives; the fingerprint
// would keep watching refs/remotes/origin/*.
func TestRepoCacheFollowsAGlobalFetchRefspec(t *testing.T) {
	f := newCacheFixture(t)
	d := f.copyDir
	writeFile(t, filepath.Join(os.Getenv("HOME"), ".gitconfig"), "[remote \"origin\"]\n\tfetch = +refs/heads/*:refs/remotes/custom/*\n")
	f.global = globalConfigPaths()
	mustGit(t, d, "fetch", "origin")
	f.check(t, d, "warm after the first fetch")
	writeFile(t, filepath.Join(f.other, "n.txt"), "n\n")
	mustGit(t, f.other, "add", ".")
	mustGit(t, f.other, "commit", "-m", "n")
	mustGit(t, f.other, "push", "origin", "HEAD:main")
	// --refmap= stops git's opportunistic update of origin/main, moving only the real upstream.
	mustGit(t, d, "fetch", "--refmap=", "origin", "main:refs/remotes/custom/main")
	f.check(t, d, "fetch moved the remapped upstream only")
}

// A listed worktree names a parent by the rule of the session's stored place (LinkedWorktreeMain):
// the main copy must sit directly under ~/repos and own the common git directory. Before, the
// folder above the common dir was named whatever it was.
func TestListedWorktreeParentFollowsThePlaceRule(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	repos := ReposRoot()
	commit := func(dir string) {
		writeFile(t, filepath.Join(dir, "a.txt"), "a\n")
		mustGit(t, dir, "add", ".")
		mustGit(t, dir, "commit", "-m", "first")
	}
	mk := func(dir string, args ...string) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		mustGit(t, dir, append([]string{"init", "-b", "main"}, args...)...)
	}

	// The control: a main copy directly under ~/repos is named.
	app := filepath.Join(repos, "app")
	mk(app)
	commit(app)
	okWT := filepath.Join(repos, "app@ok")
	mustGit(t, app, "worktree", "add", "-b", "temp/ok", okWT)

	// A main copy outside ~/repos, next to an unrelated ~/repos/app of the same folder name.
	other := filepath.Join(home, "elsewhere", "app")
	mk(other)
	commit(other)
	stray := filepath.Join(repos, "stray")
	mustGit(t, other, "worktree", "add", "-b", "temp/stray", stray)

	// A worktree of a --separate-git-dir copy: the common dir is no folder of a working copy,
	// and one called .git still hangs off a folder outside ~/repos.
	sepDir := filepath.Join(home, "gitdirs", "sep.git")
	sep := filepath.Join(repos, "sep")
	if err := os.MkdirAll(filepath.Dir(sepDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sep, 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, sep, "init", "-b", "main", "--separate-git-dir", sepDir)
	commit(sep)
	sepWT := filepath.Join(repos, "sep@wt")
	mustGit(t, sep, "worktree", "add", "-b", "temp/sep", sepWT)
	dotDir := filepath.Join(home, "gitdirs", "dot", ".git")
	dot := filepath.Join(repos, "dot")
	if err := os.MkdirAll(filepath.Dir(dotDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dot, 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, dot, "init", "-b", "main", "--separate-git-dir", dotDir)
	commit(dot)
	dotWT := filepath.Join(repos, "dot@wt")
	mustGit(t, dot, "worktree", "add", "-b", "temp/dot", dotWT)

	// A git directory kept inside a folder under ~/repos that is not the copy's own: the copy
	// (~/repos/vaulted) points at ~/repos/vault/.git through core.worktree, so the candidate
	// passes the ~/repos filter and only git's answer rules it out.
	vaultGit := filepath.Join(repos, "vault", ".git")
	vaulted := filepath.Join(repos, "vaulted")
	if err := os.MkdirAll(filepath.Dir(vaultGit), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(vaulted, 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, vaulted, "init", "-b", "main", "--separate-git-dir", vaultGit)
	mustGit(t, vaulted, "config", "core.worktree", vaulted)
	commit(vaulted)
	vaultWT := filepath.Join(repos, "vaulted@wt")
	mustGit(t, vaulted, "worktree", "add", "-b", "temp/vault", vaultWT)

	// Worktrees of bare repositories, one called like a working copy's git directory.
	bare := filepath.Join(repos, "bare")
	mk(bare, "--bare")
	mustGit(t, other, "push", bare, "main")
	bareWT := filepath.Join(repos, "bare@wt")
	mustGit(t, bare, "worktree", "add", "-b", "temp/bare", bareWT, "main")
	bareDot := filepath.Join(repos, "baredot")
	mk(filepath.Join(bareDot, ".git"), "--bare")
	mustGit(t, other, "push", filepath.Join(bareDot, ".git"), "main")
	bareDotWT := filepath.Join(repos, "baredot@wt")
	mustGit(t, filepath.Join(bareDot, ".git"), "worktree", "add", "-b", "temp/baredot", bareDotWT, "main")

	cases := []struct {
		name, dir, parent string
	}{
		{"control", okWT, "app"},
		{"parent outside ~/repos", stray, ""},
		{"separate git dir", sepWT, ""},
		{"separate git dir called .git", dotWT, ""},
		{"git directory in another folder under ~/repos", vaultWT, ""},
		{"bare repository", bareWT, ""},
		{"bare repository called .git", bareDotWT, ""},
	}
	repoList := []Repo{{Name: "app", Path: app}}
	idx := []int{0}
	for _, c := range cases {
		repoList = append(repoList, Repo{Name: filepath.Base(c.dir), Path: c.dir})
		idx = append(idx, len(repoList)-1)
	}
	fillGitFacts(&repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 2), max: 16}, repoList, idx, globalConfigPaths())
	for i, c := range cases {
		r := repoList[i+1]
		if !r.Worktree {
			t.Errorf("%s: not reported as a worktree", c.name)
		}
		if r.Parent != c.parent {
			t.Errorf("%s: parent = %q, want %q", c.name, r.Parent, c.parent)
		}
		if (r.Integration != nil) != (c.parent != "") {
			t.Errorf("%s: integration = %+v, want one only with a parent", c.name, r.Integration)
		}
	}
}

// ~/repos reached through a symlink, and a worktree added from another worktree, still name the
// parent: the rule compares physical paths.
func TestListedWorktreeParentThroughSymlinkedRepos(t *testing.T) {
	real := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(real, home); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	app := filepath.Join(ReposRoot(), "app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, app, "init", "-b", "main")
	writeFile(t, filepath.Join(app, "a.txt"), "a\n")
	mustGit(t, app, "add", ".")
	mustGit(t, app, "commit", "-m", "first")
	first := filepath.Join(ReposRoot(), "app@one")
	mustGit(t, app, "worktree", "add", "-b", "temp/one", first)
	second := filepath.Join(ReposRoot(), "app@one@two")
	mustGit(t, first, "worktree", "add", "-b", "temp/two", second)
	repoList := []Repo{{Name: "app", Path: app}, {Name: "app@one", Path: first}, {Name: "app@one@two", Path: second}}
	fillGitFacts(&repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 2), max: 16}, repoList, []int{0, 1, 2}, globalConfigPaths())
	for _, r := range repoList[1:] {
		if !r.Worktree || r.Parent != "app" || r.Integration == nil || r.Integration.Relation != "same" {
			t.Errorf("%s: worktree=%v parent=%q integration=%+v", r.Name, r.Worktree, r.Parent, r.Integration)
		}
	}
}

// A git that fails while confirming the parent is not an answer: the empty parent must not be
// remembered, or the row loses its parent and its comparison for minutes after git recovers.
func TestRepoCacheDoesNotRememberAFailedParentCheck(t *testing.T) {
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	f := newCacheFixture(t)
	wt := filepath.Join(filepath.Dir(f.copyDir), "copy@wt")
	mustGit(t, f.copyDir, "worktree", "add", "-b", "temp/wt", wt)
	dir := t.TempDir()
	flag := filepath.Join(dir, "failed")
	script := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *--is-bare-repository*) if [ ! -e %q ]; then : > %q; exit 1; fi;; esac\nexec %q \"$@\"\n", flag, flag, real)
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, id := listCache.inspect(wt, f.global); !id.worktree || id.parent != "" {
		t.Fatalf("the shim did not fail the parent check once: %+v", id)
	}
	if _, id := listCache.inspect(wt, f.global); id.parent != "copy" || id.parentDir == "" {
		t.Fatalf("a failed parent check was cached: %+v", id)
	}
}

// A file read that failed after git's own guard succeeded is not an answer: the identity is left
// out of the cache, so the next listing reads the worktree again. computeIdent is called
// directly because the cache's fingerprint (gitLocation) reads the same commondir and refuses an
// unreadable one on its own, which would hide the cross-check.
func TestComputeIdentIsIncompleteWhenAMetadataReadFailed(t *testing.T) {
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	f := newCacheFixture(t)
	wt := filepath.Join(filepath.Dir(f.copyDir), "copy@wt")
	mustGit(t, f.copyDir, "worktree", "add", "-b", "temp/wt", wt)
	out, err := exec.Command(real, "-C", wt, "rev-parse", "--absolute-git-dir").Output()
	if err != nil {
		t.Fatal(err)
	}
	gitDir := strings.TrimSpace(string(out))
	commondir := filepath.Join(gitDir, "commondir")
	// The shim answers the two calls that need the metadata itself, so the failure is the Go
	// side's read alone (a mode 000 file stands for a transient EIO).
	dir := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *get-url*) exit 2;; *--absolute-git-dir*) echo %q; exit 0;; esac\nexec %q \"$@\"\n", gitDir, real)
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.Chmod(commondir, 0); err != nil {
		t.Fatal(err)
	}
	if id, complete := computeIdent(wt, nil); complete || !id.worktree || id.parent != "" {
		t.Fatalf("unreadable commondir: complete=%v ident=%+v, want a worktree without a parent, not remembered", complete, id)
	}
	if err := os.Chmod(commondir, 0o644); err != nil {
		t.Fatal(err)
	}
	if id, complete := computeIdent(wt, nil); !complete || !id.worktree || id.parent != "copy" {
		t.Fatalf("readable commondir: complete=%v ident=%+v", complete, id)
	}
	// The whole git dir unreachable: commondir cannot even be looked for, which is no answer.
	if err := os.Chmod(gitDir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(gitDir, 0o755) })
	if id, complete := computeIdent(wt, nil); complete || !id.worktree || id.parent != "" {
		t.Fatalf("unreachable git dir: complete=%v ident=%+v, want a worktree without a parent, not remembered", complete, id)
	}
	if err := os.Chmod(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if id, complete := computeIdent(wt, nil); !complete || !id.worktree || id.parent != "copy" {
		t.Fatalf("reachable git dir: complete=%v ident=%+v", complete, id)
	}
}

// A plain copy whose git dir sits under a folder called "worktrees" is still an ordinary,
// cacheable copy: only a commondir in the git dir marks a linked worktree.
func TestComputeIdentCachesACopyWhoseGitDirIsUnderAFolderCalledWorktrees(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	app := filepath.Join(ReposRoot(), "app")
	if err := os.MkdirAll(filepath.Join(home, "worktrees"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, app, "init", "-b", "main", "--separate-git-dir", filepath.Join(home, "worktrees", "app"))
	if id, complete := computeIdent(app, nil); !complete || id.worktree {
		t.Fatalf("complete=%v ident=%+v, want a remembered plain copy", complete, id)
	}
}

// ~/repos re-pointed while git confirms the parent: the parent found under the old target is not
// named, and the answer is not remembered.
func TestComputeIdentDropsAParentWhenReposIsRepointedDuringTheCheck(t *testing.T) {
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	a, b := filepath.Join(home, "a"), filepath.Join(home, "b")
	for _, d := range []string{a, b} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(a, ReposRoot()); err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(ReposRoot(), "app")
	if err := os.Mkdir(app, 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, app, "init", "-b", "main")
	writeFile(t, filepath.Join(app, "a.txt"), "a\n")
	mustGit(t, app, "add", ".")
	mustGit(t, app, "commit", "-m", "first")
	wt := filepath.Join(ReposRoot(), "app@wt")
	mustGit(t, app, "worktree", "add", "-b", "temp/wt", wt)
	if id, complete := computeIdent(wt, nil); !complete || id.parent != "app" {
		t.Fatalf("before the swap: complete=%v ident=%+v", complete, id)
	}
	// The shim re-points ~/repos while the parent is being confirmed.
	dir := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *--is-bare-repository*) ln -sfn %q %q;; esac\nexec %q \"$@\"\n", b, ReposRoot(), real)
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if id, complete := computeIdent(wt, nil); complete || id.parent != "" || !id.worktree {
		t.Fatalf("during the swap: complete=%v ident=%+v, want a worktree with no parent, not remembered", complete, id)
	}
}

// A pipe planted at the parent's config.worktree stops the parent check without a git run; once
// it is gone the same cache must name the parent again.
func TestRepoCacheRecoversWhenAPlantedPipeIsRemoved(t *testing.T) {
	f := newCacheFixture(t)
	wt := filepath.Join(filepath.Dir(f.copyDir), "copy@wt")
	mustGit(t, f.copyDir, "worktree", "add", "-b", "temp/wt", wt)
	pipe := filepath.Join(f.copyDir, ".git", "config.worktree")
	if err := syscall.Mkfifo(pipe, 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	if _, id := listCache.inspect(wt, f.global); !id.worktree || id.parent != "" {
		t.Fatalf("the pipe did not stop the parent check: %+v", id)
	}
	if err := os.Remove(pipe); err != nil {
		t.Fatal(err)
	}
	if _, id := listCache.inspect(wt, f.global); id.parent != "copy" {
		t.Fatalf("an unanswered parent check was cached: %+v", id)
	}
}

// ~/repos that cannot be resolved says nothing about the candidate parent: the answer must not
// be remembered as "outside ~/repos".
func TestComputeIdentIsIncompleteWhenReposRootCannotBeResolved(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	app := filepath.Join(home, "elsewhere", "app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, app, "init", "-b", "main")
	writeFile(t, filepath.Join(app, "a.txt"), "a\n")
	mustGit(t, app, "add", ".")
	mustGit(t, app, "commit", "-m", "first")
	wt := filepath.Join(home, "elsewhere", "app@wt")
	mustGit(t, app, "worktree", "add", "-b", "temp/wt", wt)
	if id, complete := computeIdent(wt, nil); complete || !id.worktree {
		t.Fatalf("no ~/repos: complete=%v ident=%+v, want a worktree that is not remembered", complete, id)
	}
	if err := os.MkdirAll(ReposRoot(), 0o755); err != nil {
		t.Fatal(err)
	}
	if id, complete := computeIdent(wt, nil); !complete || !id.worktree || id.parent != "" {
		t.Fatalf("with ~/repos: complete=%v ident=%+v, want a remembered worktree without a parent", complete, id)
	}
}

// A commondir file that points at the git dir itself (git resolves "." to it) does not make a
// plain copy a worktree.
func TestComputeIdentKeepsAPlainCopyWithASelfPointingCommondir(t *testing.T) {
	f := newCacheFixture(t)
	writeFile(t, filepath.Join(f.copyDir, ".git", "commondir"), ".\n")
	if id, complete := computeIdent(f.copyDir, nil); !complete || id.worktree {
		t.Fatalf("complete=%v ident=%+v, want a remembered plain copy", complete, id)
	}
}

// The list carries HeadOnRemote for linked worktrees only: a worktree whose commit a remote
// has reads pushed, one past it does not, and a base clone is never marked.
func TestRepoListMarksPushedWorktrees(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	app := filepath.Join(ReposRoot(), "app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, app, "init", "-b", "main")
	writeFile(t, filepath.Join(app, "a.txt"), "a\n")
	mustGit(t, app, "add", ".")
	mustGit(t, app, "commit", "-m", "first")
	bare := filepath.Join(t.TempDir(), "origin.git")
	mustGit(t, app, "init", "--bare", bare)
	mustGit(t, app, "remote", "add", "origin", bare)
	mustGit(t, app, "push", "-u", "origin", "main")
	pushed := filepath.Join(ReposRoot(), "app@pushed")
	mustGit(t, app, "worktree", "add", "-b", "temp/pushed", pushed)
	local := filepath.Join(ReposRoot(), "app@local")
	mustGit(t, app, "worktree", "add", "-b", "temp/local", local)
	writeFile(t, filepath.Join(local, "b.txt"), "b\n")
	mustGit(t, local, "add", ".")
	mustGit(t, local, "commit", "-m", "local only")
	repoList := []Repo{{Name: "app", Path: app}, {Name: "app@pushed", Path: pushed}, {Name: "app@local", Path: local}}
	fillGitFacts(&repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, 2), max: 16}, repoList, []int{0, 1, 2}, globalConfigPaths())
	for i, want := range []bool{false, true, false} {
		if repoList[i].Pushed != want {
			t.Errorf("%s: pushed=%v, want %v", repoList[i].Name, repoList[i].Pushed, want)
		}
	}
}

// The same hand-made commondir in a copy that sits in a folder called "worktrees": the git dir's
// parent folder and the commondir file together used to read as git's linked-worktree shape, so
// the copy was listed as a worktree and never remembered.
func TestComputeIdentKeepsAPlainCopyInAFolderCalledWorktreesWithASelfPointingCommondir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(os.Getenv("HOME"), ".gitconfig"))
	dir := filepath.Join(ReposRoot(), "worktrees")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, dir, "init", "-b", "main")
	for _, content := range []string{".\n", "../.git\n", filepath.Join(dir, ".git") + "\n"} {
		writeFile(t, filepath.Join(dir, ".git", "commondir"), content)
		if id, complete := computeIdent(dir, nil); !complete || id.worktree || id.parent != "" {
			t.Fatalf("commondir %q: complete=%v ident=%+v, want a remembered plain copy", content, complete, id)
		}
	}
	// A commondir that names another repository is still the linked-worktree shape.
	other := filepath.Join(os.Getenv("HOME"), "other.git")
	mustGit(t, os.Getenv("HOME"), "init", "--bare", "-b", "main", other)
	writeFile(t, filepath.Join(dir, ".git", "commondir"), other+"\n")
	if id, _ := computeIdent(dir, nil); !id.worktree {
		t.Fatalf("foreign commondir: ident=%+v, want a worktree", id)
	}
}

// A pipe that appears at the parent's config.worktree after a warm read must reach the next
// listing: the parent check refuses to run git against it, so the cached name is stale.
func TestRepoCacheDropsTheParentWhenAPipeAppearsAfterAWarmRead(t *testing.T) {
	f := newCacheFixture(t)
	wt := filepath.Join(filepath.Dir(f.copyDir), "copy@wt")
	mustGit(t, f.copyDir, "worktree", "add", "-b", "temp/wt", wt)
	if _, id := listCache.inspect(wt, f.global); id.parent != "copy" {
		t.Fatalf("warm read: %+v", id)
	}
	if err := syscall.Mkfifo(filepath.Join(f.copyDir, ".git", "config.worktree"), 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	if _, id := listCache.inspect(wt, f.global); !id.worktree || id.parent != "" {
		t.Fatalf("the cached parent outlived the planted pipe: %+v", id)
	}
}

// A commondir rewritten in place, after a self-pointing one was remembered, must reach the next
// listing: a .git directory does not move when a file inside it is overwritten.
func TestRepoCacheFollowsACommondirRewrittenAfterAWarmRead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(os.Getenv("HOME"), ".gitconfig"))
	dir := filepath.Join(ReposRoot(), "worktrees")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, dir, "init", "-b", "main")
	commondir := filepath.Join(dir, ".git", "commondir")
	writeFile(t, commondir, ".\n")
	global := globalConfigPaths()
	if _, id := listCache.inspect(dir, global); id.worktree {
		t.Fatalf("self-pointing commondir: %+v", id)
	}
	other := filepath.Join(os.Getenv("HOME"), "other.git")
	mustGit(t, os.Getenv("HOME"), "init", "--bare", "-b", "main", other)
	writeFile(t, commondir, other+"\n")
	if _, id := listCache.inspect(dir, global); !id.worktree {
		t.Fatalf("the remembered plain copy outlived the rewritten commondir: %+v", id)
	}
}

// The parent check follows the physical common dir; a worktree whose git dir is reached through a
// link in another repository must be watched at that same place, not at the link's lexical one.
func TestRepoCacheWatchesThePhysicalCommonDirsConfigWorktree(t *testing.T) {
	f := newCacheFixture(t)
	wt := filepath.Join(filepath.Dir(f.copyDir), "copy@wt")
	mustGit(t, f.copyDir, "worktree", "add", "-b", "temp/wt", wt)
	other := filepath.Join(filepath.Dir(f.copyDir), "elsewhere")
	mustGit(t, filepath.Dir(f.copyDir), "clone", f.origin, other)
	if err := os.MkdirAll(filepath.Join(other, ".git", "worktrees"), 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(other, ".git", "worktrees", "alias")
	if err := os.Symlink(filepath.Join(f.copyDir, ".git", "worktrees", filepath.Base(wt)), alias); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wt, ".git"), "gitdir: "+alias+"\n")
	if _, id := listCache.inspect(wt, f.global); id.parent != "copy" {
		t.Fatalf("warm read through the link: %+v", id)
	}
	if err := syscall.Mkfifo(filepath.Join(f.copyDir, ".git", "config.worktree"), 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	if _, id := listCache.inspect(wt, f.global); id.parent != "" {
		t.Fatalf("the cached parent outlived the planted pipe: %+v", id)
	}
}

// A config.worktree whose state cannot be told (a link to itself) is no better than a pipe for the
// parent check, and it must not read as "missing" in the fingerprint.
func TestRepoCacheDropsTheParentWhenConfigWorktreeBecomesASelfLoop(t *testing.T) {
	f := newCacheFixture(t)
	wt := filepath.Join(filepath.Dir(f.copyDir), "copy@wt")
	mustGit(t, f.copyDir, "worktree", "add", "-b", "temp/wt", wt)
	if _, id := listCache.inspect(wt, f.global); id.parent != "copy" {
		t.Fatalf("warm read: %+v", id)
	}
	loop := filepath.Join(f.copyDir, ".git", "config.worktree")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	if _, id := listCache.inspect(wt, f.global); !id.worktree || id.parent != "" {
		t.Fatalf("the cached parent outlived the self-looping link: %+v", id)
	}
}

// The path a commondir names can run through a link that is re-pointed while the file stays as it
// is; the link sits outside .git here so no directory mtime invalidates the entry by accident.
func TestRepoCacheFollowsALinkTheCommondirPathRunsThrough(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(os.Getenv("HOME"), ".gitconfig"))
	dir := filepath.Join(ReposRoot(), "worktrees")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, dir, "init", "-b", "main")
	link := filepath.Join(os.Getenv("HOME"), "common-link")
	if err := os.Symlink(filepath.Join(dir, ".git"), link); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, ".git", "commondir"), link+"\n")
	global := globalConfigPaths()
	if _, id := listCache.inspect(dir, global); id.worktree {
		t.Fatalf("self-pointing through a link: %+v", id)
	}
	other := filepath.Join(os.Getenv("HOME"), "other.git")
	mustGit(t, os.Getenv("HOME"), "init", "--bare", "-b", "main", other)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	if _, id := listCache.inspect(dir, global); !id.worktree {
		t.Fatalf("the remembered plain copy outlived the re-pointed link: %+v", id)
	}
}

// A linked worktree's identity fingerprint must not move when the parent's git dir only gains a
// file (every ref write does): that would rerun git for every worktree on every listing.
func TestIdentFingerprintIgnoresTheCommonDirsOwnMtime(t *testing.T) {
	f := newCacheFixture(t)
	wt := filepath.Join(filepath.Dir(f.copyDir), "copy@wt")
	mustGit(t, f.copyDir, "worktree", "add", "-b", "temp/wt", wt)
	before, ok := identFingerprint(wt, f.global)
	if !ok {
		t.Fatal("no fingerprint")
	}
	writeFile(t, filepath.Join(f.copyDir, ".git", "ORIG_HEAD"), "0000000000000000000000000000000000000000\n")
	after, ok := identFingerprint(wt, f.global)
	if !ok || !before.equal(after) {
		t.Fatalf("a new file in the common dir changed the identity fingerprint (ok=%v)", ok)
	}
}

// A `$` in the temp directory must reach the shim literally.
func TestGitShimSurvivesDollarInTmpdir(t *testing.T) {
	base := filepath.Join(t.TempDir(), "a$HOME$(echo x)")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	// A subtest creates its own temp directory, so it is the one that lands under TMPDIR.
	t.Run("shim", func(t *testing.T) {
		t.Setenv("TMPDIR", base)
		count := gitShim(t)
		if out, err := exec.Command("git", "--version").CombinedOutput(); err != nil {
			t.Fatalf("git --version: %v\n%s", err, out)
		}
		if n := count(); n != 1 {
			t.Errorf("shim counted %d git processes, want 1", n)
		}
	})
}
