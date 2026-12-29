package projectx

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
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
	p, err := Create(d)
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
	q, err := Update(p.ID, 1, Draft{Name: "Billing 2"})
	if err != nil || q.Revision != 2 || q.Name != "Billing 2" || len(q.Repos) != 0 || q.CreatedAt != p.CreatedAt {
		t.Fatalf("updated %+v, %v", q, err)
	}
	if got, err := Get(p.ID); err != nil || got.Name != "Billing 2" {
		t.Fatalf("read back %+v, %v", got, err)
	}
	if _, err := Update(p.ID, 1, Draft{Name: "old tab"}); !errors.Is(err, ErrChanged) {
		t.Errorf("an edit of an old revision: %v", err)
	}
	if err := Delete(p.ID, 1); !errors.Is(err, ErrChanged) {
		t.Errorf("a delete of an old revision: %v", err)
	}
	if err := Delete(p.ID, 2); err != nil {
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
			_, err := Create(c.d)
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
		if got := r.State(); got != want {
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
	check("a fork: same history, other remote", RepoReplaced)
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
	p, err := Update(p.ID, p.Revision, Draft{Name: "missing", Repos: []RepoRef{{Folder: "api"}}})
	if err != nil {
		t.Fatalf("a project with a missing repository cannot be edited: %v", err)
	}
	clone(t, h, source(t, h, "other"), "api")
	p, err = Update(p.ID, p.Revision, Draft{Name: "replaced", Repos: []RepoRef{{Folder: "api"}}})
	if err != nil || p.Repos[0].State() != RepoReplaced {
		t.Fatalf("after an edit: %v, %v", p.Repos[0].State(), err)
	}
	p, err = Update(p.ID, p.Revision, Draft{Name: "linked", Repos: []RepoRef{{Folder: "api", Relink: true}}})
	if err != nil || p.Repos[0].State() != RepoOK {
		t.Fatalf("after linking again: %v, %v", p.Repos[0].State(), err)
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
		if _, err := Create(Draft{Name: "a"}); err == nil {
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
			if _, err := Create(Draft{Name: "new"}); err != nil {
				t.Error(err)
			}
			switch _, err := Update(p.ID, p.Revision, Draft{Name: "edit"}); {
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
	git(t, dir, "remote", "set-url", "origin", "https://user:"+pass+"@Example.com/Team/App.git?x="+pass)
	p := mustCreate(t, Draft{Name: "p", Repos: []RepoRef{{Folder: "api"}}})
	if got := p.Repos[0].Identity.Remote; got != "https://example.com/team/app" {
		t.Errorf("remote %q", got)
	}
	if b, _ := os.ReadFile(storePath()); strings.Contains(string(b), pass) {
		t.Error("the password is in the store")
	}
	if a, b := gitx.RemoteKey("git@example.com:team/app.git"), gitx.RemoteKey("https://example.com/team/app"); a != b {
		t.Errorf("ssh %q and https %q differ", a, b)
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
	if got := r.State(); got != RepoOK {
		t.Errorf("checked out again: %s", got)
	}
	checkout("two")
	if got := r.State(); got != RepoReplaced {
		t.Errorf("another repository: %s", got)
	}
}
