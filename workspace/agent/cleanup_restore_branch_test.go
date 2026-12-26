package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
)

// restoreOverHTTP restores through the route, so the test reads the names the Console reads.
func restoreOverHTTP(t *testing.T, id string) map[string]json.RawMessage {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /cleanup/archives/{id}/restore", handleRestoreCleanupArchive)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/cleanup/archives/"+id+"/restore", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("restore = %d %s", rec.Code, rec.Body)
	}
	var body struct {
		Restored map[string]json.RawMessage `json:"restored"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Restored
}

// TestCleanupRestoreReportsMissedBranches: a restore answers with every branch it could not
// recreate, and never counts one that is already there.
func TestCleanupRestoreReportsMissedBranches(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	app := filepath.Join(gitx.ReposRoot(), "app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, app, "init", "-q", "-b", "main")
	gitRun(t, app, "commit", "-q", "--allow-empty", "-m", "base")
	head, err := gitx.Run(app, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	gitRun(t, app, "branch", "kept")
	gitRun(t, app, "branch", "prefix")
	// The folder around the working copies is a repository here, so a folder that lost
	// its .git resolves to it.
	outer := gitx.ReposRoot()
	gitRun(t, outer, "init", "-q", "-b", "main")
	gitRun(t, outer, "commit", "-q", "--allow-empty", "-m", "outer")
	outerHead, err := gitx.Run(outer, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	for _, broken := range []string{"plain", filepath.Join("hollow", ".git")} {
		if err := os.MkdirAll(filepath.Join(outer, broken), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// "gone" and "taken" are repositories until their .git vanishes mid-restore. The
	// enclosing one already holds a branch of the name "taken" is asked for.
	for _, name := range []string{"gone", "taken"} {
		dir := filepath.Join(outer, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		gitRun(t, dir, "init", "-q", "-b", "main")
	}
	gitRun(t, outer, "branch", "theirs")
	// A linked worktree has a .git file rather than a directory.
	gitRun(t, app, "worktree", "add", "-q", "--detach", filepath.Join(outer, "app@wt"))
	// "raced" appears between the restore's decision to create it and its own git call.
	restoreBeforeBranch = func(dir, name string) {
		switch name {
		case "raced":
			gitRun(t, dir, "branch", name, head)
		case "vanished", "theirs":
			if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(func() { restoreBeforeBranch = nil })

	man := cleanupManifest{
		ID: newCleanupID(time.Date(2026, 7, 20, 9, 0, 0, 0, time.UTC), "b"),
		At: "2026-07-20T09:00:00Z", Reason: "delete_branch",
		Branches: []cleanupArchivedBranch{
			{Repo: "app", Name: "back", SHA: head},
			{Repo: "app", Name: "kept", SHA: head},
			{Repo: "app", Name: "collected", SHA: strings.Repeat("0123456789", 4)},
			{Repo: "app", Name: "no-sha"},
			{Repo: "app", Name: "prefix/below", SHA: head},
			{Repo: "removed", Name: "orphan", SHA: head},
			{Repo: "plain", Name: "stray", SHA: outerHead},
			{Repo: "hollow", Name: "lost", SHA: outerHead},
			{Repo: "app@wt", Name: "viawt", SHA: head},
			{Repo: "app", Name: "raced", SHA: head},
			{Repo: "gone", Name: "vanished", SHA: outerHead},
			{Repo: "taken", Name: "theirs", SHA: outerHead},
		},
	}
	if err := writeCleanupArchive(&man, nil); err != nil {
		t.Fatal(err)
	}
	res := restoreOverHTTP(t, man.ID)
	var branches []string
	if err := json.Unmarshal(res["branches"], &branches); err != nil || !reflect.DeepEqual(branches, []string{"back", "viawt"}) {
		t.Fatalf("branches = %s err=%v", res["branches"], err)
	}
	var got []map[string]string
	if err := json.Unmarshal(res["branchesFailed"], &got); err != nil {
		t.Fatalf("branchesFailed = %s: %v", res["branchesFailed"], err)
	}
	want := []map[string]string{
		{"repo": "app", "name": "collected"},
		{"repo": "app", "name": "no-sha"},
		{"repo": "app", "name": "prefix/below"},
		{"repo": "removed", "name": "orphan"},
		{"repo": "plain", "name": "stray"},
		{"repo": "hollow", "name": "lost"},
		{"repo": "gone", "name": "vanished"},
		{"repo": "taken", "name": "theirs"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("branchesFailed = %v, want %v", got, want)
	}
	for _, name := range []string{"stray", "lost", "vanished"} {
		if gitx.GitBranchExists(outer, name) {
			t.Fatalf("%s was created in the enclosing repository", name)
		}
	}

	// The same archive again, with every branch in place: the key is absent.
	man.ID = newCleanupID(time.Date(2026, 7, 20, 9, 0, 0, 0, time.UTC), "c")
	man.Branches = man.Branches[:2]
	if err := writeCleanupArchive(&man, nil); err != nil {
		t.Fatal(err)
	}
	res = restoreOverHTTP(t, man.ID)
	if got, ok := res["branchesFailed"]; ok {
		t.Fatalf("branchesFailed = %s for branches that exist", got)
	}
}

// TestCleanupRestoreBranchRepository: what a restore accepts as the working copy's own
// repository — never an enclosing one, never one git's ownership check refuses, never
// one named by the environment.
func TestCleanupRestoreBranchRepository(t *testing.T) {
	for _, key := range []string{"GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_CONFIG_GLOBAL",
		"GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	// A safe.directory of the host's would let the untrusted cases through.
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	home := t.TempDir()
	t.Setenv("HOME", home)
	newRepo := func(dir string) string {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		gitRun(t, dir, "init", "-q", "-b", "main")
		// A message of its own: two repositories must never share a commit, or an object
		// read from the wrong one would pass.
		gitRun(t, dir, "commit", "-q", "--allow-empty", "-m", "base of "+dir)
		head, err := gitx.Run(dir, "rev-parse", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return head
	}
	repos := gitx.ReposRoot()
	app := filepath.Join(repos, "app")
	head := newRepo(app)
	other := filepath.Join(home, "other")
	newRepo(other)
	// Working copies that are links, into a repository and into one whose folder name
	// holds the list separator of GIT_CEILING_DIRECTORIES.
	elsewhere := filepath.Join(home, "elsewhere")
	elsewhereHead := newRepo(elsewhere)
	unlistable := filepath.Join(home, "a"+string(filepath.ListSeparator)+"b")
	unlistableHead := newRepo(unlistable)
	for link, target := range map[string]string{
		"linked":   filepath.Join(elsewhere, "linked"),
		"gone":     filepath.Join(elsewhere, "gone"),
		"odd":      filepath.Join(unlistable, "odd"),
		"odd-gone": filepath.Join(unlistable, "odd-gone"),
	} {
		newRepo(target)
		if err := os.Symlink(target, filepath.Join(repos, link)); err != nil {
			t.Fatal(err)
		}
	}
	headOf := func(repo string) string {
		t.Helper()
		sha, err := gitx.Run(filepath.Join(repos, repo), "rev-parse", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return sha
	}
	linkedHead, oddHead := headOf("linked"), headOf("odd")
	// The repository around odd-gone holds a branch of the name it is asked for.
	gitRun(t, unlistable, "branch", "theirs")
	restoreBeforeBranch = func(dir, name string) {
		if name == "vanished" || name == "theirs" {
			if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(func() { restoreBeforeBranch = nil })

	restore := func(slug string, want, wantFailed []string, branches ...cleanupArchivedBranch) {
		t.Helper()
		man := cleanupManifest{
			ID: newCleanupID(time.Date(2026, 7, 20, 9, 0, 0, 0, time.UTC), slug),
			At: "2026-07-20T09:00:00Z", Reason: "delete_branch", Branches: branches,
		}
		if err := writeCleanupArchive(&man, nil); err != nil {
			t.Fatal(err)
		}
		res := restoreOverHTTP(t, man.ID)
		var got []string
		if raw := res["branches"]; raw != nil {
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
		}
		var missed []cleanupMissedBranch
		if raw, ok := res["branchesFailed"]; ok {
			if err := json.Unmarshal(raw, &missed); err != nil {
				t.Fatal(err)
			}
		}
		var gotFailed []string
		for _, m := range missed {
			gotFailed = append(gotFailed, m.Name)
		}
		if !slices.Equal(got, want) || !slices.Equal(gotFailed, wantFailed) {
			t.Fatalf("%s: branches = %v, failed = %v; want %v and %v", slug, got, gotFailed, want, wantFailed)
		}
	}

	restore("links", []string{"through-link", "odd-path"}, []string{"vanished", "vanished", "theirs"},
		cleanupArchivedBranch{Repo: "linked", Name: "through-link", SHA: linkedHead},
		cleanupArchivedBranch{Repo: "gone", Name: "vanished", SHA: elsewhereHead},
		cleanupArchivedBranch{Repo: "odd", Name: "odd-path", SHA: oddHead},
		cleanupArchivedBranch{Repo: "odd-gone", Name: "vanished", SHA: unlistableHead},
		cleanupArchivedBranch{Repo: "odd-gone", Name: "theirs", SHA: unlistableHead},
	)
	for _, around := range []string{elsewhere, unlistable} {
		if gitx.GitBranchExists(around, "vanished") {
			t.Fatalf("vanished was created in %s, around the link's target", around)
		}
	}

	// Git's own switch for its tests: every repository reads as someone else's.
	t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "1")
	foreign := []cleanupArchivedBranch{
		{Repo: "app", Name: "foreign", SHA: head},
		{Repo: "app", Name: "main"},
		{Repo: "odd", Name: "foreign-odd", SHA: oddHead},
		{Repo: "odd", Name: "main"},
	}
	restore("untrusted", nil, []string{"foreign", "main", "foreign-odd", "main"}, foreign...)
	for _, repo := range []string{"app", "odd"} {
		real, err := filepath.EvalSymlinks(filepath.Join(repos, repo))
		if err != nil {
			t.Fatal(err)
		}
		gitRun(t, app, "config", "--file", filepath.Join(home, ".gitconfig"), "--add", "safe.directory", real)
	}
	restore("trusted", []string{"foreign", "foreign-odd"}, nil, foreign...)
	t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "0")

	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_COMMON_DIR", filepath.Join(other, ".git"))
	restore("environment", []string{"mine"}, nil, cleanupArchivedBranch{Repo: "app", Name: "mine", SHA: head})
	for _, key := range []string{"GIT_DIR", "GIT_COMMON_DIR"} {
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	if !gitx.GitBranchExists(app, "mine") || gitx.GitBranchExists(other, "mine") {
		t.Fatal("mine was not created in the working copy's own repository")
	}
}
