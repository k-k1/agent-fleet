package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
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
