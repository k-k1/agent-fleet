package projectx

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/svnx"
)

func home(t *testing.T) string {
	t.Helper()
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	return h
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// source makes a repository with two commits outside ~/repos to clone from.
func source(t *testing.T, h, name string) string {
	t.Helper()
	dir := filepath.Join(h, "src", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "commit", "-q", "--allow-empty", "-m", "first of "+name)
	git(t, dir, "commit", "-q", "--allow-empty", "-m", "second")
	return dir
}

func clone(t *testing.T, h, src, folder string, args ...string) string {
	t.Helper()
	dir := filepath.Join(h, "repos", folder)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, h, append(append([]string{"clone", "-q"}, args...), src, dir)...)
	return dir
}

func mustCreate(t *testing.T, d Draft) Project {
	t.Helper()
	p, err := Create(t.Context(), d)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCreateEditDelete(t *testing.T) {
	h := home(t)
	clone(t, h, source(t, h, "api"), "api")
	p := mustCreate(t, Draft{Name: "  Billing ", Instructions: "a\r\nb", Repos: []RepoRef{{Folder: "api"}}})
	if p.Name != "Billing" || p.Instructions != "a\nb" || p.Revision != 1 || len(p.Repos) != 1 {
		t.Fatalf("created %+v", p)
	}
	fi, err := os.Stat(storePath())
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("store file: %v %v", fi, err)
	}
	q, err := Update(t.Context(), p.ID, 1, Draft{Name: "Billing 2"})
	if err != nil || q.Revision != 2 || q.Name != "Billing 2" || len(q.Repos) != 0 || q.CreatedAt != p.CreatedAt {
		t.Fatalf("updated %+v, %v", q, err)
	}
	if got, err := Get(p.ID); err != nil || got.Name != "Billing 2" {
		t.Fatalf("read back %+v, %v", got, err)
	}
	if _, err := Update(t.Context(), p.ID, 1, Draft{Name: "old tab"}); !errors.Is(err, ErrChanged) {
		t.Errorf("an edit of an old revision: %v", err)
	}
	if err := Delete(t.Context(), p.ID, 1); !errors.Is(err, ErrChanged) {
		t.Errorf("a delete of an old revision: %v", err)
	}
	if err := Delete(t.Context(), p.ID, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := Get(p.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("after the delete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h, "repos", "api", ".git")); err != nil {
		t.Errorf("the delete touched the working copy: %v", err)
	}
}

func TestDraftRules(t *testing.T) {
	h := home(t)
	dir := clone(t, h, source(t, h, "api"), "api")
	git(t, dir, "worktree", "add", "-q", dir+"@wt", "-b", "wt")
	if err := os.MkdirAll(filepath.Join(h, "repos", "plain"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		d    Draft
		want error
	}{
		"no name":               {Draft{Name: " "}, ErrBadName},
		"two lines":             {Draft{Name: "a\nb"}, ErrBadName},
		"reordering name":       {Draft{Name: "a\u202eb"}, ErrBadName},
		"long name":             {Draft{Name: strings.Repeat("あ", MaxName+1)}, ErrBadName},
		"longest name":          {Draft{Name: strings.Repeat("あ", MaxName)}, nil},
		"escape":                {Draft{Name: "a", Instructions: "x\x1b[A"}, ErrBadInstructions},
		"tab and line":          {Draft{Name: "a", Instructions: "x\n\ty"}, nil},
		"full instructions":     {Draft{Name: "a", Instructions: strings.Repeat("x", MaxInstructions)}, nil},
		"over instructions":     {Draft{Name: "a", Instructions: strings.Repeat("x", MaxInstructions+1)}, ErrInstructionsTooLarge},
		"too many":              {Draft{Name: "a", Repos: make([]RepoRef, MaxRepos+1)}, ErrTooManyRepos},
		string(ReasonTwice):     {Draft{Name: "a", Repos: []RepoRef{{Folder: "api"}, {Folder: "api"}}}, &RepoError{}},
		string(ReasonBadFolder): {Draft{Name: "a", Repos: []RepoRef{{Folder: "../src/api"}}}, &RepoError{}},
		string(ReasonMissing):   {Draft{Name: "a", Repos: []RepoRef{{Folder: "plain"}}}, &RepoError{}},
		string(ReasonWorktree):  {Draft{Name: "a", Repos: []RepoRef{{Folder: "api@wt"}}}, &RepoError{}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Create(t.Context(), c.d)
			if _, repo := c.want.(*RepoError); repo {
				var re *RepoError
				if !errors.As(err, &re) || string(re.Reason) != name {
					t.Fatalf("got %v", err)
				}
				return
			}
			if !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
		})
	}
}

func TestRepoState(t *testing.T) {
	h := home(t)
	src := source(t, h, "api")
	other := source(t, h, "other")
	fork := clone(t, h, src, "fork-src")
	dir := clone(t, h, src, "api")
	p := mustCreate(t, Draft{Name: "p", Repos: []RepoRef{{Folder: "api"}}})
	r := p.Repos[0]
	check := func(what string, want RepoState) {
		t.Helper()
		if got := r.State(t.Context()); got != want {
			t.Errorf("%s: %s, want %s", what, got, want)
		}
	}
	remove := func() {
		t.Helper()
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
	check("as linked", RepoOK)
	git(t, dir, "remote", "set-url", "origin", "https://example.com/moved.git")
	check("the linked folder with a new remote", RepoOK)

	remove()
	check("deleted", RepoMissing)
	clone(t, h, src, "api")
	check("cloned again", RepoOK)
	remove()
	clone(t, h, other, "api")
	check("another repository", RepoReplaced)
	remove()
	clone(t, h, fork, "api")
	check("a fork: same history, other remote", RepoUnconfirmed)
	remove()
	clone(t, h, "file://"+src, "api", "--depth", "1")
	git(t, dir, "remote", "set-url", "origin", src)
	check("a shallow clone", RepoUnconfirmed)
	remove()
	clone(t, h, src, "api")
	git(t, dir, "remote", "remove", "origin")
	check("no remote", RepoUnconfirmed)
	remove()
	if err := os.MkdirAll(filepath.Join(dir, ".svn"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".svn", "wc.db"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	check("an svn working copy", RepoReplaced)
	remove()
	git(t, fork, "worktree", "add", "-q", dir, "-b", "wt")
	git(t, fork, "remote", "set-url", "origin", src)
	check("a linked worktree of it", RepoReplaced)
}

// An edit of the name must not accept what replaced a repository; only Relink does.
func TestEditKeepsTheLink(t *testing.T) {
	h := home(t)
	dir := clone(t, h, source(t, h, "api"), "api")
	p := mustCreate(t, Draft{Name: "p", Repos: []RepoRef{{Folder: "api"}}})
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	p, err := Update(t.Context(), p.ID, p.Revision, Draft{Name: "missing", Repos: []RepoRef{{Folder: "api"}}})
	if err != nil {
		t.Fatalf("a project with a missing repository cannot be edited: %v", err)
	}
	clone(t, h, source(t, h, "other"), "api")
	p, err = Update(t.Context(), p.ID, p.Revision, Draft{Name: "replaced", Repos: []RepoRef{{Folder: "api"}}})
	if err != nil || p.Repos[0].State(t.Context()) != RepoReplaced {
		t.Fatalf("after an edit: %v, %v", p.Repos[0].State(t.Context()), err)
	}
	p, err = Update(t.Context(), p.ID, p.Revision, Draft{Name: "linked", Repos: []RepoRef{{Folder: "api", Relink: true}}})
	if err != nil || p.Repos[0].State(t.Context()) != RepoOK {
		t.Fatalf("after linking again: %v, %v", p.Repos[0].State(t.Context()), err)
	}
}

func TestUnreadableStoreIsNotReplaced(t *testing.T) {
	home(t)
	for _, body := range []string{"{", `{"version":2,"projects":[]}`} {
		if err := os.MkdirAll(filepath.Dir(storePath()), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(storePath(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := List(); err == nil {
			t.Errorf("%s: listed as if it were empty", body)
		}
		if _, err := Create(t.Context(), Draft{Name: "a"}); err == nil {
			t.Errorf("%s: a create went through", body)
		}
		if b, _ := os.ReadFile(storePath()); string(b) != body {
			t.Errorf("%s: replaced by %s", body, b)
		}
	}
}

func TestConcurrentSaves(t *testing.T) {
	home(t)
	p := mustCreate(t, Draft{Name: "p"})
	var wg sync.WaitGroup
	won := make(chan struct{}, 8)
	for range 8 {
		wg.Go(func() {
			if _, err := Create(t.Context(), Draft{Name: "new"}); err != nil {
				t.Error(err)
			}
			switch _, err := Update(t.Context(), p.ID, p.Revision, Draft{Name: "edit"}); {
			case err == nil:
				won <- struct{}{}
			case !errors.Is(err, ErrChanged):
				t.Error(err)
			}
		})
	}
	wg.Wait()
	all, err := List()
	if err != nil || len(all) != 9 || len(won) != 1 {
		t.Fatalf("%d projects and %d edits of one revision won, %v", len(all), len(won), err)
	}
}

func TestRemoteIsStoredWithoutCredentials(t *testing.T) {
	h := home(t)
	dir := clone(t, h, source(t, h, "api"), "api")
	pass := strings.Repeat("s", 12)
	for _, remote := range []string{
		"https://user:" + pass + "@example.com/team/app.git?x=" + pass,
		"ext::ssh -o SetEnv=TOKEN=" + pass + " git@example.com %S app",
	} {
		git(t, dir, "remote", "set-url", "origin", remote)
		if p := mustCreate(t, Draft{Name: "p", Repos: []RepoRef{{Folder: "api"}}}); p.Repos[0].Identity.Remote == "" {
			t.Errorf("%s: no remote stored", remote)
		}
		if b, _ := os.ReadFile(storePath()); strings.Contains(string(b), pass) {
			t.Errorf("the credential of %s is in the store", remote)
		}
	}
}

func TestRemoteKey(t *testing.T) {
	if remoteKey("https://user:x@example.com/team/app.git") != remoteKey("https://example.com/team/app.git") {
		t.Error("a login makes another repository")
	}
	for _, r := range []string{"", "../upstream", "upstream", "./a:b"} {
		if remoteKey(r) != "" {
			t.Errorf("%q has a key", r)
		}
	}
	seen := map[string]string{}
	for _, r := range []string{
		"https://example.com/team/app", "https://example.com/team/app.git", "https://example.com:8443/team/app",
		"git@example.com:team/app", "ssh://git@example.com/team/app", "/src/App", "/src/app", "/src/app ", "ext::ssh a", "ext::ssh b",
	} {
		if other, ok := seen[remoteKey(r)]; ok {
			t.Errorf("%s and %s are taken for one address", r, other)
		}
		seen[remoteKey(r)] = r
	}
}

// Facts missing on both sides are no match.
func TestCompareNeedsBothSides(t *testing.T) {
	a, b := []string{"1", "2"}, []string{"2", "3"}
	for _, c := range []struct {
		was, is Identity
		want    RepoState
	}{
		{Identity{Remote: "r", Roots: a}, Identity{Remote: "r", Roots: b}, RepoOK},
		{Identity{Roots: a}, Identity{Roots: a}, RepoUnconfirmed},
		{Identity{Remote: "r"}, Identity{Remote: "r"}, RepoUnconfirmed},
		{Identity{Remote: "r", Roots: a}, Identity{Remote: "s"}, RepoUnconfirmed},
		{Identity{Remote: "r", Roots: a}, Identity{Remote: "s", Roots: a}, RepoUnconfirmed},
		{Identity{Roots: a}, Identity{Remote: "r", Roots: []string{"9"}}, RepoReplaced},
	} {
		if got := c.was.compare(c.is); got != c.want {
			t.Errorf("%+v against %+v: %s, want %s", c.was, c.is, got, c.want)
		}
	}
}

func TestLeftoversAreNoWorkingCopy(t *testing.T) {
	h := home(t)
	dir := clone(t, h, source(t, h, "api"), "api")
	r := mustCreate(t, Draft{Name: "p", Repos: []RepoRef{{Folder: "api"}}}).Repos[0]
	if err := os.Remove(filepath.Join(dir, ".git", "HEAD")); err != nil {
		t.Fatal(err)
	}
	if got := r.State(t.Context()); got != RepoMissing {
		t.Errorf("without HEAD: %s", got)
	}
	for _, meta := range []string{".git", ".svn"} {
		if err := os.MkdirAll(filepath.Join(h, "repos", "empty"+meta, meta), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, _, err := linkRepo(t.Context(), "empty"+meta, Repo{}, rootsTimeout); err == nil {
			t.Errorf("an empty %s was linked", meta)
		}
	}
}

func TestWorktreeOfASeparateGitDir(t *testing.T) {
	h := home(t)
	dir := clone(t, h, source(t, h, "api"), "api")
	git(t, dir, "init", "-q", "--separate-git-dir", filepath.Join(h, "git-data"))
	git(t, dir, "worktree", "add", "-q", dir+"-wt", "-b", "wt")
	if _, _, err := linkRepo(t.Context(), "api", Repo{}, rootsTimeout); err != nil {
		t.Errorf("the base copy: %v", err)
	}
	var re *RepoError
	if _, _, err := linkRepo(t.Context(), "api-wt", Repo{}, rootsTimeout); !errors.As(err, &re) || re.Reason != ReasonWorktree {
		t.Errorf("the worktree: %v", err)
	}
}

// swapGit puts a git first on PATH that runs script before the real one, or before the one of an
// earlier call with another h.
func swapGit(t *testing.T, h, script string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(h, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n"+script+"\nexec "+real+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// The remote of one clone and the commits of the next must not add up to the linked repository.
func TestSwapDuringALook(t *testing.T) {
	h := home(t)
	src, other := source(t, h, "api"), source(t, h, "other")
	dir := clone(t, h, src, "api")
	r := mustCreate(t, Draft{Name: "p", Repos: []RepoRef{{Folder: "api"}}}).Repos[0]
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	clone(t, h, other, "api")
	git(t, dir, "remote", "set-url", "origin", src)
	next := clone(t, h, src, "next")
	git(t, next, "remote", "set-url", "origin", other)
	if got := r.State(t.Context()); got != RepoReplaced {
		t.Fatalf("before the swap: %s", got)
	}
	swapGit(t, h, `case "$*" in *"--verify"*) if [ -d "`+next+`" ]; then mv "`+dir+`" "`+dir+`.old"; mv "`+next+`" "`+dir+`"; fi;; esac`)
	if got := r.State(t.Context()); got != RepoUnconfirmed {
		t.Errorf("during the swap: %s", got)
	}
}

// The folder and its marker stay, and only what git answers changes.
func TestChangeInPlaceDuringALook(t *testing.T) {
	h := home(t)
	src := source(t, h, "api")
	dir := clone(t, h, src, "api")
	mine := git(t, dir, "rev-parse", "HEAD")
	r := mustCreate(t, Draft{Name: "p", Repos: []RepoRef{{Folder: "api"}}}).Repos[0]
	r.WorkingCopyID = "wc_other"
	tree := git(t, dir, "rev-parse", "HEAD^{tree}")
	git(t, dir, "reset", "-q", "--soft", git(t, dir, "commit-tree", tree, "-m", "unrelated"))
	if got := r.State(t.Context()); got != RepoReplaced {
		t.Fatalf("before the change: %s", got)
	}
	real, _ := exec.LookPath("git")
	swapGit(t, h, `case "$*" in *"--verify"*) `+real+` -C "`+dir+`" remote set-url origin /elsewhere; `+real+` -C "`+dir+`" reset -q --soft `+mine+`;; esac`)
	if got := r.State(t.Context()); got != RepoUnconfirmed {
		t.Errorf("during the change: %s", got)
	}
}

func TestReplacedCommitsAreIgnored(t *testing.T) {
	h := home(t)
	src := source(t, h, "api")
	dir := clone(t, h, src, "api")
	r := mustCreate(t, Draft{Name: "p", Repos: []RepoRef{{Folder: "api"}}}).Repos[0]
	r.WorkingCopyID = "wc_other"
	tree := git(t, dir, "rev-parse", "HEAD^{tree}")
	git(t, dir, "replace", "--graft", "HEAD", git(t, dir, "commit-tree", tree, "-m", "unrelated"))
	clear(rootsCache.m)
	if got := r.State(t.Context()); got != RepoOK {
		t.Errorf("with a local replacement: %s", got)
	}
}

// Without a marker and without a remote nothing could confirm the entry again.
func TestNothingToRecogniseItBy(t *testing.T) {
	h := home(t)
	dir := clone(t, h, source(t, h, "api"), "api")
	if err := os.Rename(filepath.Join(dir, ".git"), filepath.Join(h, "meta\ndir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(h, "meta\ndir"), filepath.Join(dir, ".git")); err != nil {
		t.Fatal(err)
	}
	r, _, err := linkRepo(t.Context(), "api", Repo{}, rootsTimeout)
	if err != nil || r.State(t.Context()) != RepoOK {
		t.Errorf("with a remote: %+v %v", r, err)
	}
	git(t, dir, "remote", "remove", "origin")
	var re *RepoError
	if _, _, err := linkRepo(t.Context(), "api", Repo{}, rootsTimeout); !errors.As(err, &re) || re.Reason != ReasonNoID {
		t.Errorf("without a remote: %v", err)
	}
}

func TestSlowWalkStillLinks(t *testing.T) {
	h := home(t)
	clone(t, h, source(t, h, "api"), "api")
	swapGit(t, h, `case "$*" in *rev-list*) exec sleep 30;; esac`)
	old := rootsTimeout
	rootsTimeout = 200 * time.Millisecond
	t.Cleanup(func() { rootsTimeout = old })
	r, _, err := linkRepo(t.Context(), "api", Repo{}, rootsTimeout)
	if err != nil || r.WorkingCopyID == "" || len(r.Identity.Roots) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	if got := r.State(t.Context()); got != RepoOK {
		t.Errorf("the linked folder: %s", got)
	}
}

func TestVeryManyRootsAreNotCut(t *testing.T) {
	h := home(t)
	src := source(t, h, "api")
	tree := git(t, src, "rev-parse", "HEAD^{tree}")
	args := []string{"commit-tree", tree, "-m", "all"}
	for i := range maxRoots + 1 {
		args = append(args, "-p", git(t, src, "commit-tree", tree, "-m", strings.Repeat("r", i+1)))
	}
	git(t, src, "reset", "-q", "--soft", git(t, src, args...))
	clone(t, h, src, "api")
	r, _, err := linkRepo(t.Context(), "api", Repo{}, rootsTimeout)
	if err != nil || len(r.Identity.Roots) != 0 || r.Identity.Remote == "" {
		t.Errorf("%d roots stored, %v", len(r.Identity.Roots), err)
	}
}

func TestSVNState(t *testing.T) {
	admin, err := exec.LookPath("svnadmin")
	if err != nil || !svnx.Available() {
		t.Skip("subversion is not installed")
	}
	h := home(t)
	run := func(name string, args ...string) {
		t.Helper()
		if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
	}
	dir := filepath.Join(h, "repos", "docs")
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	checkout := func(repo string) {
		t.Helper()
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		run("/usr/bin/svn", "checkout", "-q", "file://"+filepath.Join(h, repo), dir)
	}
	run(admin, "create", filepath.Join(h, "one"))
	run(admin, "create", filepath.Join(h, "two"))
	checkout("one")
	r := mustCreate(t, Draft{Name: "p", Repos: []RepoRef{{Folder: "docs"}}}).Repos[0]
	checkout("one")
	if got := r.State(t.Context()); got != RepoOK {
		t.Errorf("checked out again: %s", got)
	}
	checkout("two")
	if got := r.State(t.Context()); got != RepoReplaced {
		t.Errorf("another repository: %s", got)
	}
}

func TestListedCopies(t *testing.T) {
	h := home(t)
	src, other := source(t, h, "src"), source(t, h, "other")
	web, api := clone(t, h, src, "web"), clone(t, h, other, "api")
	p := mustCreate(t, Draft{Name: "P", Repos: []RepoRef{{Folder: "web"}, {Folder: "api"}}})
	listed := func(id string) (dirs []string) {
		for _, c := range ListedCopies(t.Context(), id) {
			dirs = append(dirs, c.Dir)
		}
		return dirs
	}
	if got := listed(p.ID); !slices.Equal(got, []string{web, api}) || !Exists(p.ID) {
		t.Fatalf("listed = %v", got)
	}

	// Judging one repository can take long: what happens to another one meanwhile counts.
	t.Cleanup(func() { listedJudged = nil })
	listedJudged = func() {
		if err := os.RemoveAll(web); err != nil {
			t.Error(err)
		}
		clone(t, h, other, "web")
	}
	if got := listed(p.ID); !slices.Equal(got, []string{api}) {
		t.Fatalf("with a folder replaced meanwhile = %v", got)
	}
	listedJudged = func() {
		if _, err := Update(t.Context(), p.ID, p.Revision, Draft{Name: "P", Repos: []RepoRef{{Folder: "web", Relink: true}}}); err != nil {
			t.Error(err)
		}
	}
	if got := listed(p.ID); got != nil {
		t.Fatalf("with an entry removed meanwhile = %v", got)
	}
	// A new link of the same folder does not take over the verdict on the old one.
	src2 := source(t, h, "src2")
	p = mustCreate(t, Draft{Name: "Q", Repos: []RepoRef{{Folder: "api"}}})
	listedJudged = func() {
		aside := filepath.Join(h, "aside")
		if err := os.Rename(api, aside); err != nil {
			t.Error(err)
		}
		clone(t, h, src2, "api")
		var err error
		if p, err = Update(t.Context(), p.ID, p.Revision, Draft{Name: "Q", Repos: []RepoRef{{Folder: "api", Relink: true}}}); err != nil {
			t.Error(err)
		}
		if err := errors.Join(os.RemoveAll(api), os.Rename(aside, api)); err != nil {
			t.Error(err)
		}
	}
	if got := listed(p.ID); got != nil {
		t.Fatalf("with an entry linked again meanwhile = %v", got)
	}
	listedJudged = nil
	p = mustCreate(t, Draft{Name: "R", Repos: []RepoRef{{Folder: "web"}}})

	c := ListedCopies(t.Context(), p.ID)
	if len(c) != 1 || !c[0].Still() {
		t.Fatalf("copies = %+v", c)
	}
	if err := os.RemoveAll(web); err != nil {
		t.Fatal(err)
	}
	if c[0].Still() || listed(p.ID) != nil {
		t.Fatal("a missing folder is still listed")
	}
	if got := listed("prj_gone"); got != nil || Exists("prj_gone") {
		t.Fatalf("of a deleted project = %v", got)
	}
}

// A history too long for the time a memory tool has is read in the background, for the next call.
func TestListedCopiesReadALongHistoryOnce(t *testing.T) {
	h := home(t)
	src := source(t, h, "src")
	dir := clone(t, h, src, "web")
	p := mustCreate(t, Draft{Name: "P", Repos: []RepoRef{{Folder: "web"}}})
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	clone(t, h, src, "web") // cloned again: told apart by its history only
	clear(rootsCache.m)
	swapGit(t, h, `case "$*" in *rev-list*) sleep 2;; esac`)
	look := func() int {
		ctx, cancel := context.WithTimeout(t.Context(), lookTimeout-rootsTimeout+time.Second)
		defer cancel()
		return len(ListedCopies(ctx, p.ID))
	}
	if n := look(); n != 0 {
		t.Fatalf("%d copies: the history was not cut", n)
	}
	paused := func() (dirs []string) {
		longLooks.Lock()
		defer longLooks.Unlock()
		for _, p := range longLooks.paused {
			if strings.HasPrefix(p.Dir, h) {
				dirs = append(dirs, filepath.Base(p.Dir))
			}
		}
		return dirs
	}
	longLooks.running.Wait()
	if len(paused()) > 0 {
		t.Fatal("the long look read the history and still blocks the next one")
	}
	if n := look(); n != 1 {
		t.Fatalf("%d copies after the history was read", n)
	}

	// More time does not help with an address that differs.
	addr, err := gitOut(t.Context(), dir, "remote", "get-url", "origin")
	if err != nil {
		t.Fatal(err)
	}
	git(t, dir, "remote", "set-url", "origin", "https://example.com/other.git")
	if n := look(); n != 0 || len(paused()) > 0 {
		t.Errorf("%d copies of another address, looked at again: %v", n, paused())
	}

	// A history that a whole request does not fit is not walked again and again, and does not keep
	// another repository from being read.
	git(t, dir, "remote", "set-url", "origin", addr)
	clone(t, h, src, "never")
	p, err = Update(t.Context(), p.ID, p.Revision, Draft{Name: "P", Repos: []RepoRef{{Folder: "never"}, {Folder: "web"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(h, "repos", "never")); err != nil {
		t.Fatal(err)
	}
	clone(t, h, src, "never")
	clear(rootsCache.m)
	swapGit(t, filepath.Join(h, "slow"), `case "$PWD $*" in */never*rev-list*) exec sleep 30;; esac`) // others still take 2 s
	old := rootsTimeout
	rootsTimeout = 3 * time.Second
	t.Cleanup(func() { rootsTimeout = old })
	never := Listed{Copy: copyIn("never"), project: p.ID, entry: p.Repos[0]}
	lookLonger([]Listed{never})
	longLooks.running.Wait()
	if got := paused(); !slices.Equal(got, []string{"never"}) {
		t.Fatalf("paused after a long look that was cut = %v", got)
	}
	lookLonger([]Listed{never, {Copy: copyIn("web"), project: p.ID, entry: p.Repos[1]}})
	longLooks.running.Wait()
	if got := paused(); !slices.Equal(got, []string{"never"}) {
		t.Errorf("paused = %v", got)
	}
	short, cancel := context.WithTimeout(t.Context(), lookTimeout-rootsTimeout+time.Second)
	defer cancel()
	if got := ListedCopies(short, p.ID); len(got) != 1 || filepath.Base(got[0].Dir) != "web" {
		t.Errorf("beside a history that never fits = %v", got)
	}
}

// Several histories that each fit in a whole request, but not together, are all read.
func TestLongLooksDoNotShareTheirTime(t *testing.T) {
	h := home(t)
	src := source(t, h, "src")
	var refs []RepoRef
	for i := range lookers + 1 {
		f := "r" + strconv.Itoa(i)
		clone(t, h, src, f)
		refs = append(refs, RepoRef{Folder: f})
	}
	p := mustCreate(t, Draft{Name: "P", Repos: refs})
	walked := filepath.Join(h, "walked")
	var cut []Listed
	for _, r := range p.Repos {
		if err := os.RemoveAll(filepath.Join(h, "repos", r.Folder)); err != nil {
			t.Fatal(err)
		}
		clone(t, h, src, r.Folder)
		cut = append(cut, Listed{Copy: copyIn(r.Folder), project: p.ID, entry: r})
	}
	// Not on the list any more when its turn comes.
	clone(t, h, src, "gone")
	gone := cut[0]
	gone.Copy, gone.entry.Folder = copyIn("gone"), "gone"
	clear(rootsCache.m)
	swapGit(t, h, `case "$*" in *rev-list*) echo "$PWD $*" >> `+walked+`; sleep 1.2;; esac`)
	old := rootsTimeout
	rootsTimeout = 2 * time.Second
	t.Cleanup(func() { rootsTimeout = old })
	lookLonger(append(slices.Clone(cut), gone))
	longLooks.running.Wait()
	if b, err := os.ReadFile(walked); err != nil || strings.Contains(string(b), "gone") || strings.Count(string(b), "\n") != len(cut) {
		t.Errorf("histories read: %v\n%s", err, b)
	}
	for _, l := range cut {
		if state, _ := l.entry.lookState(t.Context(), time.Millisecond); state != RepoOK {
			t.Errorf("%s: %s", l.entry.Folder, state)
		}
	}
}

// Without an id for its data a copy is told from the next one in its folder all the same.
func TestCopyWithoutIDIsNotTheNextOne(t *testing.T) {
	h := home(t)
	src := source(t, h, "src")
	noID := func(data string) Copy {
		dir := clone(t, h, src, "web")
		if err := errors.Join(os.Rename(filepath.Join(dir, ".git"), filepath.Join(h, data)), os.Symlink(filepath.Join(h, data), filepath.Join(dir, ".git"))); err != nil {
			t.Fatal(err)
		}
		c := copyIn("web")
		if c.Dir == "" || c.id != "" {
			t.Fatalf("not a copy without an id: %+v", c)
		}
		return c
	}
	first := noID("data1")
	if !first.Same(copyIn("web")) {
		t.Error("a copy is not itself")
	}
	if err := os.RemoveAll(filepath.Join(h, "repos", "web")); err != nil {
		t.Fatal(err)
	}
	if first.Same(noID("data2")) {
		t.Error("the next copy in the folder passes for the first")
	}
}
