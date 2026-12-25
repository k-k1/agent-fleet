package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
)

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
		},
	}
	if err := writeCleanupArchive(&man, nil); err != nil {
		t.Fatal(err)
	}
	res, err := restoreCleanupArchive(man.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := res["branches"]; !reflect.DeepEqual(got, []string{"back"}) {
		t.Fatalf("branches = %v", got)
	}
	want := []cleanupMissedBranch{
		{Repo: "app", Name: "collected"},
		{Repo: "app", Name: "no-sha"},
		{Repo: "app", Name: "prefix/below"},
		{Repo: "removed", Name: "orphan"},
	}
	if got := res["branchesFailed"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("branchesFailed = %v, want %v", got, want)
	}

	// The same archive again, with every branch in place: the key is absent.
	man.ID = newCleanupID(time.Date(2026, 7, 20, 9, 0, 0, 0, time.UTC), "c")
	man.Branches = man.Branches[:2]
	if err := writeCleanupArchive(&man, nil); err != nil {
		t.Fatal(err)
	}
	res, err = restoreCleanupArchive(man.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := res["branchesFailed"]; ok {
		t.Fatalf("branchesFailed = %v for branches that exist", got)
	}
}
