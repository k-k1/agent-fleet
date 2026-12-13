package gitx

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRepoListCachesGlobalConfigIncludes(t *testing.T) {
	count := gitShim(t)
	f := newCacheFixture(t)
	home := os.Getenv("HOME")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	if err := os.Unsetenv("GIT_CONFIG_GLOBAL"); err != nil {
		t.Fatal(err)
	}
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
	writeFile(t, filepath.Join(home, ".config", "git", "config"), "[include]\n\tpath = ~/shared/first.cfg\n")
	writeFile(t, filepath.Join(home, "shared", "first.cfg"), "[include]\n\tpath = \"extra settings.cfg\"\n")
	extra := filepath.Join(home, "shared", "extra settings.cfg")
	c := newTestCache()

	check := func(provider, target string, behind int, relation string) {
		t.Helper()
		repos := []Repo{
			{Name: "copy", Path: d},
			{Name: "copy@one", Path: filepath.Join(ReposRoot(), "copy@one")},
			{Name: "copy@two", Path: filepath.Join(ReposRoot(), "copy@two")},
		}
		global := globalConfigPaths()
		defer global.done()
		fillGitFacts(c, repos, []int{0, 1, 2}, global)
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
	checkColdAndWarm := func(provider, target string, behind int, relation string) {
		t.Helper()
		before := count()
		check(provider, target, behind, relation)
		if count() == before {
			t.Error("changed list started no Git processes")
		}
		before = count()
		check(provider, target, behind, relation)
		if n := count() - before; n != 0 {
			t.Errorf("warm list started %d Git processes, want zero", n)
		}
	}

	checkColdAndWarm("github", "main", 0, "same")
	writeFile(t, extra, "[url \"https://gitlab.com/\"]\n\tinsteadOf = https://github.com/\n"+
		"[branch \"main\"]\n\tremote = origin\n\tmerge = refs/heads/review\n")
	checkColdAndWarm("gitlab", "origin/review", 0, "same")
	writeFile(t, filepath.Join(f.other, "b.txt"), "b\n")
	mustGit(t, f.other, "add", "b.txt")
	mustGit(t, f.other, "commit", "-m", "advance")
	mustGit(t, d, "fetch", "--no-write-fetch-head", "--no-auto-maintenance", "--refmap=", f.other, "main:refs/remotes/origin/review")
	checkColdAndWarm("gitlab", "origin/review", 1, "contained")
	writeFile(t, extra, "[url \"https://bitbucket.org/\"]\n\tinsteadOf = https://github.com/\n")
	checkColdAndWarm("bitbucket", "main", 0, "same")
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	checkColdAndWarm("github", "main", 0, "same")
}

func TestRepoCacheKeepsConditionalGlobalIncludesLive(t *testing.T) {
	count := gitShim(t)
	f := newCacheFixture(t)
	d := f.copyDir
	mustGit(t, d, "remote", "set-url", "origin", "https://github.com/acme/one.git")
	cfg := os.Getenv("GIT_CONFIG_GLOBAL")
	extra := filepath.Join(filepath.Dir(cfg), "extra.cfg")
	writeFile(t, cfg, "[includeIf \"onbranch:main\"]\n\tpath = extra.cfg\n")
	writeFile(t, extra, "[url \"https://gitlab.com/\"]\n\tinsteadOf = https://github.com/\n")
	c := newTestCache()
	if _, id := c.inspect(d, globalConfigPaths()); id.provider != "gitlab" {
		t.Fatalf("conditional include gave provider %q", id.provider)
	}
	before := count()
	c.inspect(d, globalConfigPaths())
	if count() == before {
		t.Fatal("a warm listing cached a conditional include")
	}
	before = count()
	writeFile(t, extra, "[url \"https://bitbucket.org/\"]\n\tinsteadOf = https://github.com/\n")
	if _, id := c.inspect(d, globalConfigPaths()); id.provider != "bitbucket" || count() == before {
		t.Fatalf("edited conditional include gave provider %q and started %d Git processes", id.provider, count()-before)
	}
}

func TestGlobalConfigDeclinesAnUnreadableInclude(t *testing.T) {
	f := newCacheFixture(t)
	cfg := os.Getenv("GIT_CONFIG_GLOBAL")
	extra := filepath.Join(filepath.Dir(cfg), "extra.cfg")
	writeFile(t, cfg, "[include]\n\tpath = extra.cfg\n")
	if err := os.Symlink("extra.cfg", extra); err != nil {
		t.Fatal(err)
	}
	if g := globalConfigPaths(); g.followable || g.statusEnv != nil {
		t.Fatal("an include with a lookup error was treated as missing")
	}
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	writeFile(t, extra, "[status]\n\tshowUntrackedFiles = no\n")
	writeFile(t, filepath.Join(f.copyDir, "untracked.txt"), "u\n")
	c := newTestCache()
	beforeEdit := globalConfigPaths()
	writeFile(t, extra, "[status]\n\tshowUntrackedFiles = normal\n")
	if st, _ := c.inspect(f.copyDir, beforeEdit); st.Untracked != 1 || c.entry(f.copyDir).status.valid {
		t.Fatalf("listing raced a global include edit and cached its result: %+v", st)
	}
	if st, _ := c.inspect(f.copyDir, globalConfigPaths()); st.Untracked != 1 || !c.entry(f.copyDir).status.valid {
		t.Fatalf("listing did not recover after the global include settled: %+v", st)
	}
}

func TestRepoCacheKeepsGitDirectoryOverridesLive(t *testing.T) {
	f := newCacheFixture(t)
	c := newTestCache()
	d := f.copyDir
	mustGit(t, d, "remote", "set-url", "origin", "https://github.com/acme/one.git")
	mustGit(t, f.other, "remote", "set-url", "origin", "https://gitlab.com/acme/one.git")
	if _, id := c.inspect(d, f.global); id.provider != "github" {
		t.Fatalf("initial provider = %q, want github", id.provider)
	}
	t.Setenv("GIT_DIR", filepath.Join(f.other, ".git"))
	if _, id := c.inspect(d, f.global); id.provider != "gitlab" {
		t.Fatalf("provider with GIT_DIR override = %q, want gitlab", id.provider)
	}
	mustGit(t, f.other, "remote", "set-url", "origin", "https://bitbucket.org/acme/one.git")
	if _, id := c.inspect(d, f.global); id.provider != "bitbucket" {
		t.Fatalf("provider after editing only the override's Git directory = %q, want bitbucket", id.provider)
	}
}

func TestRepoCacheTracksLocalUpstreamFromGlobalConfig(t *testing.T) {
	count := gitShim(t)
	f := newCacheFixture(t)
	d := f.copyDir
	mustGit(t, d, "config", "--remove-section", "branch.main")
	mustGit(t, d, "branch", "review")
	writeFile(t, os.Getenv("GIT_CONFIG_GLOBAL"), "[branch \"main\"]\n\tremote = .\n\tmerge = refs/heads/review\n")
	c := newTestCache()
	g := globalConfigPaths()
	c.inspect(d, g)
	before := count()
	if st, _ := c.inspect(d, g); st.Behind != 0 || count() != before {
		t.Fatalf("warm status behind = %d, Git processes = %d", st.Behind, count()-before)
	}
	writeFile(t, filepath.Join(f.other, "b.txt"), "b\n")
	mustGit(t, f.other, "add", "b.txt")
	mustGit(t, f.other, "commit", "-m", "advance")
	mustGit(t, d, "fetch", "--no-write-fetch-head", "--no-auto-maintenance", f.other, "main:refs/heads/review")
	if st, _ := c.inspect(d, g); st.Behind != 1 {
		t.Fatalf("behind after moving only the upstream = %d, want 1", st.Behind)
	}
}

func TestRepoCacheTracksAbsoluteSystemConfigOverride(t *testing.T) {
	count := gitShim(t)
	f := newCacheFixture(t)
	d := f.copyDir
	mustGit(t, d, "remote", "set-url", "origin", "https://github.com/acme/one.git")
	dir := t.TempDir()
	cfg := filepath.Join(dir, "system.cfg")
	t.Setenv("GIT_CONFIG_SYSTEM", cfg)
	writeFile(t, cfg, "[include]\n\tpath = extra.cfg\n")
	extra := filepath.Join(dir, "extra.cfg")
	writeFile(t, extra, "[url \"https://gitlab.com/\"]\n\tinsteadOf = https://github.com/\n")
	c := newTestCache()
	if _, id := c.inspect(d, globalConfigPaths()); id.provider != "gitlab" {
		t.Fatalf("system include gave provider %q", id.provider)
	}
	before := count()
	c.inspect(d, globalConfigPaths())
	if count() != before {
		t.Errorf("warm system include started %d Git processes", count()-before)
	}
	writeFile(t, extra, "[url \"https://bitbucket.org/\"]\n\tinsteadOf = https://github.com/\n")
	if _, id := c.inspect(d, globalConfigPaths()); id.provider != "bitbucket" {
		t.Fatalf("editing only the system include gave provider %q", id.provider)
	}
}
