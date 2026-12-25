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
	if err := os.MkdirAll(filepath.Join(outer, "plain"), 0o755); err != nil {
		t.Fatal(err)
	}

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
		},
	}
	if err := writeCleanupArchive(&man, nil); err != nil {
		t.Fatal(err)
	}
	res := restoreOverHTTP(t, man.ID)
	var branches []string
	if err := json.Unmarshal(res["branches"], &branches); err != nil || !reflect.DeepEqual(branches, []string{"back"}) {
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
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("branchesFailed = %v, want %v", got, want)
	}
	if gitx.GitBranchExists(outer, "stray") {
		t.Fatal("a branch was created in the enclosing repository")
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
