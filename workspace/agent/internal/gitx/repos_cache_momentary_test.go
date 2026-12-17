package gitx

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// around runs the matched Git between set and undo, so the change is there for that run only.
func around(set, undo string) string {
	return set + `; "$AF_TEST_NEXT_GIT" "$@"; rc=$?; ` + undo + `; exit $rc`
}

// A declared include that is not there can appear for one Git run and be gone again. Its own
// signature is "absent" before and after, so only the directory that gains and loses it tells.
func TestRepoCacheForgetsAnAnswerReadWithAnIncludeThatAppeared(t *testing.T) {
	type site struct {
		name, include, lookup string
		// prepare returns a reader; healthy says whether the answer is the one Git gives
		// without the include.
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
					return fmt.Sprintf("status %+v", st), st.Behind == 0
				}
			}},
		{name: "identity", lookup: "*get-url*",
			include: "[url \"https://github.com/acme/\"]\n\tinsteadOf = acme:\n",
			prepare: func(t *testing.T, f *cacheFixture) func(*repoCache) (string, bool) {
				d := f.copyDir
				mustGit(t, d, "config", "remote.origin.url", "acme:widgets.git")
				return func(c *repoCache) (string, bool) {
					_, id := c.inspect(d, f.global)
					return fmt.Sprintf("identity %+v", id), id.remotePath != "acme/widgets"
				}
			}},
		// The include gives the parent an upstream it otherwise lacks. The other way round,
		// targetConfirmed would refuse the answer before the way is looked at.
		{name: "integration", lookup: "*--symbolic-full-name*",
			include: "[branch \"main\"]\n\tremote = origin\n\tmerge = refs/heads/main\n",
			prepare: func(t *testing.T, f *cacheFixture) func(*repoCache) (string, bool) {
				d := f.copyDir
				wt := filepath.Join(filepath.Dir(d), "copy@wt")
				mustGit(t, d, "worktree", "add", "-b", "temp/wt", wt)
				mustGit(t, d, "config", "--remove-section", "branch.main")
				return func(c *repoCache) (string, bool) {
					i := c.integration(wt, d, "main", f.global)
					return fmt.Sprintf("integration %+v", i), !i.TargetUpstream && i.TargetBranch == "main"
				}
			}},
		{name: "mapping", lookup: "*for-each-ref*'%(upstream)'*",
			include: "[branch \"main\"]\n\tremote = .\n",
			prepare: func(t *testing.T, f *cacheFixture) func(*repoCache) (string, bool) {
				return func(c *repoCache) (string, bool) {
					c.inspect(f.copyDir, f.global)
					ref := c.entry(f.copyDir).mappedUpstream.val.ref
					return fmt.Sprintf("mapped upstream %q", ref), ref == "refs/remotes/origin/main"
				}
			}},
	}
	for _, tc := range []struct {
		name   string
		global bool
		// Under a temporary directory: declared is the include's path, link ("name>target")
		// a link to make first, and set / undo what makes the file appear and vanish.
		declared, link, set, undo string
	}{
		{name: "local include", declared: "real/tracking.cfg",
			set:  `cp "$AF_TEST_DIR/body" "$AF_TEST_DIR/real/tracking.cfg"`,
			undo: `rm "$AF_TEST_DIR/real/tracking.cfg"`},
		{name: "global include", declared: "real/tracking.cfg", global: true,
			set:  `cp "$AF_TEST_DIR/body" "$AF_TEST_DIR/real/tracking.cfg"`,
			undo: `rm "$AF_TEST_DIR/real/tracking.cfg"`},
		{name: "include in a directory that appears with it", declared: "real/new/tracking.cfg",
			set:  `mkdir "$AF_TEST_DIR/real/new" && cp "$AF_TEST_DIR/body" "$AF_TEST_DIR/real/new/tracking.cfg"`,
			undo: `rm -r "$AF_TEST_DIR/real/new"`},
		{name: "include behind a dangling link", declared: "link.cfg", link: "link.cfg>real/tracking.cfg",
			set:  `cp "$AF_TEST_DIR/body" "$AF_TEST_DIR/real/tracking.cfg"`,
			undo: `rm "$AF_TEST_DIR/real/tracking.cfg"`},
		{name: "include behind a linked directory", declared: "settings/tracking.cfg", link: "settings>real",
			set:  `cp "$AF_TEST_DIR/body" "$AF_TEST_DIR/real/tracking.cfg"`,
			undo: `rm "$AF_TEST_DIR/real/tracking.cfg"`},
	} {
		for _, at := range sites {
			// A global include is read before the repository config, which names the
			// branch's remote itself: the include cannot change the mapping.
			if tc.global && at.name == "mapping" {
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
				writeFile(t, filepath.Join(dir, "body"), at.include)
				if name, target, ok := strings.Cut(tc.link, ">"); ok {
					if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
						t.Fatal(err)
					}
				}
				declared := filepath.Join(dir, tc.declared)
				read := at.prepare(t, f)
				if tc.global {
					declareInclude(t, os.Getenv("GIT_CONFIG_GLOBAL"), declared)
					f.global = globalConfigPaths()
				} else {
					declareInclude(t, filepath.Join(d, ".git", "config"), declared)
				}
				t.Setenv("AF_TEST_DIR", dir)
				c := newTestCache()
				restore := onGitCall(t, at.lookup, around(tc.set, tc.undo))
				if answer, healthy := read(c); healthy {
					t.Fatalf("the fault did not change the answer: %s", answer)
				}
				restore()
				if answer, healthy := read(c); !healthy {
					t.Errorf("answer with the include gone again: %s", answer)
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

// Only the directory that misses an include is held to its change time, and only while Git
// runs: entries made beside the include between listings cost nothing.
func TestRepoCacheKeepsAnswersBesideAMissingInclude(t *testing.T) {
	count := gitShim(t)
	f := newCacheFixture(t)
	d := f.copyDir
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	declareInclude(t, filepath.Join(d, ".git", "config"), filepath.Join(dir, "real", "missing.cfg"))
	// One inside .git, where nothing the listing's own Git does may look like an appearance.
	declareInclude(t, filepath.Join(d, ".git", "config"), filepath.Join(d, ".git", "missing.cfg"))
	t.Setenv("AF_TEST_DIR", dir)
	// One level above the missing include's directory, while Git runs.
	onGitCall(t, "*--porcelain=v2*|*for-each-ref*|*get-url*", `: >"$AF_TEST_DIR/beside.$$"`)
	c := newTestCache()
	c.inspect(d, f.global)
	writeFile(t, filepath.Join(dir, "real", "beside"), "x")
	before := count()
	c.inspect(d, f.global)
	if n := count() - before; n != 0 {
		t.Errorf("warm inspect started %d Git processes, want 0", n)
	}
}

// relink points the link at link to target, as `ln -sfn` in two steps.
func relink(link, target string) string {
	return fmt.Sprintf(`rm "%s" && ln -s "%s" "%s"`, link, target, link)
}

// A gitfile or a commondir file can reach the git directory through a link. Re-pointed for
// one Git run and back, it leaves every watched file of the fingerprinted directory alone.
func TestRepoCacheForgetsAnAnswerReadThroughARepointedGitLink(t *testing.T) {
	type site struct {
		name, lookup string
		read         func(c *repoCache, f *cacheFixture, wt string) (answer string, healthy bool)
		// differ makes the other git directory, a copy of .git, answer differently.
		differ []string
		// prepare, when set, runs before that copy is made.
		prepare func(t *testing.T, f *cacheFixture)
	}
	// child stands for a commit on top of HEAD, made before the copy so both directories hold it.
	const child = "<child>"
	sites := []site{
		{name: "status", lookup: "*--porcelain=v2*",
			differ: []string{"update-ref", "refs/remotes/origin/main", child},
			read: func(c *repoCache, f *cacheFixture, wt string) (string, bool) {
				st, _ := c.inspect(wt, f.global)
				return fmt.Sprintf("status %+v", st), st.Behind == 0
			}},
		{name: "identity", lookup: "*get-url*",
			differ: []string{"config", "remote.origin.url", "https://github.com/acme/widgets.git"},
			read: func(c *repoCache, f *cacheFixture, wt string) (string, bool) {
				_, id := c.inspect(wt, f.global)
				return fmt.Sprintf("identity %+v", id), id.remotePath != "acme/widgets"
			}},
		// The parent is read through its own .git, which names no link; the worktree's HEAD
		// is what comes from the other directory.
		{name: "integration", lookup: "*rev-parse*--verify*HEAD*|*rev-list*",
			differ: []string{"update-ref", "refs/heads/temp/wt", child},
			read: func(c *repoCache, f *cacheFixture, wt string) (string, bool) {
				i := c.integration(wt, f.copyDir, "main", f.global)
				return fmt.Sprintf("integration %+v", i), i.Relation == "same"
			}},
		// An include, even an empty one, makes Git resolve the upstream.
		{name: "mapping", lookup: "*for-each-ref*'%(upstream)'*",
			differ: []string{"config", "--remove-section", "branch.temp/wt"},
			prepare: func(t *testing.T, f *cacheFixture) {
				empty := filepath.Join(f.copyDir, ".git", "empty.cfg")
				writeFile(t, empty, "")
				declareInclude(t, filepath.Join(f.copyDir, ".git", "config"), empty)
			},
			read: func(c *repoCache, f *cacheFixture, wt string) (string, bool) {
				c.inspect(wt, f.global)
				ref := c.entry(wt).mappedUpstream.val.ref
				return fmt.Sprintf("mapped upstream %q", ref), ref == "refs/remotes/origin/main"
			}},
	}
	for _, via := range []string{"gitfile", "commondir"} {
		for _, at := range sites {
			t.Run(at.name+"/"+via, func(t *testing.T) {
				count := gitShim(t)
				f := newCacheFixture(t)
				d := f.copyDir
				wt := filepath.Join(filepath.Dir(d), "copy@wt")
				mustGit(t, d, "worktree", "add", "--track", "-b", "temp/wt", wt, "origin/main")
				dir := t.TempDir()
				link, main, other := filepath.Join(dir, "link"), filepath.Join(d, ".git"), filepath.Join(dir, "other")
				if at.prepare != nil {
					at.prepare(t, f)
				}
				args := append([]string{"--git-dir=" + other}, at.differ...)
				if i := slices.Index(args, child); i >= 0 {
					args[i] = childCommit(t, d)
				}
				if err := os.CopyFS(other, os.DirFS(main)); err != nil {
					t.Fatal(err)
				}
				mustGit(t, d, args...)
				if err := os.Symlink(main, link); err != nil {
					t.Fatal(err)
				}
				if via == "gitfile" {
					writeFile(t, filepath.Join(wt, ".git"), "gitdir: "+link+"/worktrees/copy@wt\n")
				} else {
					writeFile(t, filepath.Join(main, "worktrees", "copy@wt", "commondir"), link+"\n")
				}
				c := newTestCache()
				restore := onGitCall(t, at.lookup, around(relink(link, other), relink(link, main)))
				if answer, healthy := at.read(c, f, wt); healthy {
					t.Fatalf("the fault did not change the answer: %s", answer)
				}
				restore()
				if answer, healthy := at.read(c, f, wt); !healthy {
					t.Errorf("answer with the link back: %s", answer)
				}
				before := count()
				at.read(c, f, wt)
				if n := count() - before; n != 0 {
					t.Errorf("warm read started %d Git processes, want 0", n)
				}
			})
		}
	}
}

// The git directory is resolved before the links on the way are listed. A link re-pointed in
// between stays that way until after Git, so the way alone would not show it.
func TestRepoCacheHoldsNothingOnceAGitLinkLeftItsDirectory(t *testing.T) {
	f := newCacheFixture(t)
	d := f.copyDir
	wt := filepath.Join(filepath.Dir(d), "copy@wt")
	mustGit(t, d, "worktree", "add", "-b", "temp/wt", wt)
	dir := t.TempDir()
	link, main, other := filepath.Join(dir, "link"), filepath.Join(d, ".git"), filepath.Join(dir, "other")
	if err := os.CopyFS(other, os.DirFS(main)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(main, link); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wt, ".git"), "gitdir: "+link+"/worktrees/copy@wt\n")
	fp, ok := identFingerprint(wt, f.global)
	if !ok {
		t.Fatal("no fingerprint")
	}
	if fp.hold(false) == nil {
		t.Fatal("an untouched copy is not held")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	if fp.hold(false) != nil {
		t.Error("held with the link reaching another directory than the fingerprinted one")
	}
}

// A dangling link is followed only once. Listed first for a file that is merely absent, it
// must still lead to the directory that misses the include.
func TestWaysToWatchesAMissingIncludeBehindALinkListedEarlier(t *testing.T) {
	dir := t.TempDir()
	link, target := filepath.Join(dir, "link"), filepath.Join(dir, "real", "file")
	if err := os.Mkdir(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	var fp fingerprint
	fp.record(link, fileSig{})
	fp.record(link, fileSig{include: true})
	held := fp.hold(false)
	if held == nil || !held() {
		t.Fatal("an untouched fingerprint is not held")
	}
	time.Sleep(20 * time.Millisecond) // a change time apart from the setup's
	writeFile(t, target, "")
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if held() {
		t.Error("held after the include appeared and vanished")
	}
}

// Every linked worktree reaches the common directory through its commondir file, and work
// in that directory goes on all the time. None of it may cost the worktree's answers.
func TestRepoCacheKeepsAWorktreeThroughWorkInTheCommonDir(t *testing.T) {
	count := gitShim(t)
	f := newCacheFixture(t)
	d := f.copyDir
	wt := filepath.Join(filepath.Dir(d), "copy@wt")
	mustGit(t, d, "worktree", "add", "-b", "temp/wt", wt)
	WorkingCopyID(wt)
	c := newTestCache()
	c.inspect(wt, f.global)
	writeFile(t, filepath.Join(d, ".git", "beside"), "x")
	before := count()
	c.inspect(wt, f.global)
	if n := count() - before; n != 0 {
		t.Errorf("warm inspect started %d Git processes, want 0", n)
	}
}
