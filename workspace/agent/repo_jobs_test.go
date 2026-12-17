package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// resetRepoJobs clears the process-wide registry between tests (it is global by
// design — one Agent, one set of imports).
func resetRepoJobs(t *testing.T) {
	t.Helper()
	repoJobs.mu.Lock()
	repoJobs.m = map[string]*repoJobEntry{}
	repoJobs.seq = 0
	repoJobs.swpt = false
	repoJobs.mu.Unlock()
}

// waitRepoJob polls the registry until id leaves running.
func waitRepoJob(t *testing.T, id string) RepoJob {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		for _, j := range listRepoJobs() {
			if j.ID == id && j.State != repoJobRunning {
				return j
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("job %s never left %q", id, repoJobRunning)
	return RepoJob{}
}

// A folder still being imported is not a working copy. Listing one made launch / update /
// svn status run against a checkout in flight, which produced E155037 and E200033
// (docs/log/78).
func TestRepoJobHidesWorkingCopyWhileRunning(t *testing.T) {
	resetRepoJobs(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(gitx.ReposRoot(), "importing")
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	release := make(chan struct{})
	job := startRepoJob("git", "importing", dir, "https://example.invalid/x.git",
		func(ctx context.Context, sink *repoJobSink) error {
			<-release
			return nil
		})

	if !repoJobActive("importing") {
		t.Fatal("repoJobActive = false while the job runs")
	}
	if n := repoJobsRunning(); n != 1 {
		t.Fatalf("repoJobsRunning = %d, want 1 (this is what holds off CP's idle-stop)", n)
	}
	if names := listedRepoNames(t); len(names) != 0 {
		t.Errorf("GET /repos listed %v while importing; want none", names)
	}

	close(release)
	done := waitRepoJob(t, job.ID)
	if done.State != repoJobDone {
		t.Fatalf("state = %q, want %q (err=%q)", done.State, repoJobDone, done.Error)
	}
	if repoJobActive("importing") {
		t.Error("repoJobActive still true after the job finished")
	}
	if names := listedRepoNames(t); len(names) != 1 || names[0] != "importing" {
		t.Errorf("GET /repos = %v, want [importing] once the import finished", names)
	}
}

// listedRepoNames drives the real GET /repos handler.
func listedRepoNames(t *testing.T) []string {
	t.Helper()
	rec := httptest.NewRecorder()
	gitx.HandleListRepos(rec, httptest.NewRequest("GET", "/repos", nil))
	var repos []gitx.Repo
	if err := json.Unmarshal(rec.Body.Bytes(), &repos); err != nil {
		// The handler may wrap; fall back to an envelope shape.
		var env struct {
			Repos []gitx.Repo `json:"repos"`
		}
		if err2 := json.Unmarshal(rec.Body.Bytes(), &env); err2 != nil {
			t.Fatalf("decode repos: %v / %v: %s", err, err2, rec.Body.String())
		}
		repos = env.Repos
	}
	out := []string{}
	for _, r := range repos {
		out = append(out, r.Name)
	}
	return out
}

func TestRepoJobCancelAndDismiss(t *testing.T) {
	resetRepoJobs(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(gitx.ReposRoot(), "slow")

	job := startRepoJob("svn", "slow", dir, "https://example.invalid/svn",
		func(ctx context.Context, sink *repoJobSink) error {
			<-ctx.Done()
			return errors.New("killed: " + ctx.Err().Error())
		})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("DELETE", "/repo-jobs/"+job.ID, nil)
	req.SetPathValue("id", job.ID)
	handleDeleteRepoJob(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	got := waitRepoJob(t, job.ID)
	if got.State != repoJobCanceled {
		t.Fatalf("state = %q, want %q", got.State, repoJobCanceled)
	}
	// A canceled job stays on the list as a record: vanishing before anyone reads its outcome
	// is how it becomes "it just silently failed" again.
	if len(listRepoJobs()) != 1 {
		t.Fatalf("canceled job disappeared from the list: %+v", listRepoJobs())
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("DELETE", "/repo-jobs/"+job.ID, nil)
	req.SetPathValue("id", job.ID)
	handleDeleteRepoJob(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if len(listRepoJobs()) != 0 {
		t.Fatalf("dismiss left %+v", listRepoJobs())
	}
}

// The Agent does die mid-import (an ECS task replacement, idle-stop). Without the marker,
// only a half-finished working copy comes back to the list wearing an ordinary repository
// face - the original incident all over again.
func TestRepoJobMarkerSurvivesRestart(t *testing.T) {
	resetRepoJobs(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(gitx.ReposRoot(), "halfway")
	if err := os.MkdirAll(filepath.Join(dir, ".svn"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeRepoJobMarker(RepoJob{ID: "rj-old", Kind: "svn", Name: "halfway", URL: "https://example.invalid/svn", StartedAt: "2026-08-26T00:00:00Z"})

	sweepRepoJobMarkers()

	jobs := listRepoJobs()
	if len(jobs) != 1 || jobs[0].State != repoJobInterrupted {
		t.Fatalf("jobs = %+v, want one interrupted", jobs)
	}
	if !jobs[0].Kept {
		t.Error("Kept = false; the half-written svn working copy is still on disk and resumable")
	}
	if _, err := os.Stat(repoJobMarkerPath("halfway")); !os.IsNotExist(err) {
		t.Error("marker not cleared after the sweep (it would report the same interruption forever)")
	}
	// Interrupted is not running: as a working copy it comes back to the list and can be
	// updated or deleted.
	if repoJobActive("halfway") {
		t.Error("an interrupted job must not block the folder")
	}
}

func TestRepoJobSinkCountsLines(t *testing.T) {
	s := &repoJobSink{}
	// git overwrites progress with \r. Unless those count as lines, a clone's progress sits at
	// one item and never moves.
	_, _ = s.Write([]byte("A  a/b.txt\nA  a/c.txt\nReceiving objects:  10%\rReceiving objects:  90%\r"))
	items, progress := s.snapshot()
	if items != 4 {
		t.Errorf("items = %d, want 4", items)
	}
	if !strings.Contains(progress, "90%") {
		t.Errorf("progress = %q, want the latest line", progress)
	}
	if !strings.Contains(s.tailString(), "a/b.txt") {
		t.Errorf("tail lost the earlier output: %q", s.tailString())
	}
}

// The bytes of a clone cut off mid-transfer: redraws ended by \r, then the error right after
// the last one. Written in small pieces, as a pipe splits them anywhere.
func TestRepoJobSinkTailFoldsProgressRedraws(t *testing.T) {
	out := "Cloning into '/home/dev/repos/x'...\n" +
		"remote: Enumerating objects: 602, done.        \n" +
		"remote: Counting objects:  50% (301/602)        \r" +
		"remote: Counting objects: 100% (602/602), done.        \n" +
		"Receiving objects:   9% (55/602)\r" +
		"Receiving objects:  49% (295/602), 920.00 KiB | 368.00 KiB/s\r" +
		"Receiving objects:  59% (356/602), 1.14 MiB | 373.00 KiB/s  \r" +
		"fetch-pack: unexpected disconnect while reading sideband packet\n" +
		"error: RPC failed\r\n" +
		"fatal: early EOF\n" +
		"fatal: fetch-pack: invalid index-pack output\n"
	want := "Cloning into '/home/dev/repos/x'...\n" +
		"remote: Enumerating objects: 602, done.\n" +
		"remote: Counting objects: 100% (602/602), done.\n" +
		"Receiving objects:  59% (356/602), 1.14 MiB | 373.00 KiB/s\n" +
		"fetch-pack: unexpected disconnect while reading sideband packet\n" +
		"error: RPC failed\n" +
		"fatal: early EOF\n" +
		"fatal: fetch-pack: invalid index-pack output"
	for _, size := range []int{1, 7, len(out)} {
		s := &repoJobSink{}
		for i := 0; i < len(out); i += size {
			_, _ = s.Write([]byte(out[i:min(i+size, len(out))]))
		}
		if got := s.tailString(); got != want {
			t.Errorf("chunk size %d: tail =\n%q\nwant\n%q", size, got, want)
		}
	}
}

// Redraws are folded before the buffer is trimmed, so a long transfer does not push the
// messages that preceded it out of the error body.
func TestRepoJobSinkTailTrimsAfterFolding(t *testing.T) {
	s := &repoJobSink{}
	_, _ = s.Write([]byte("warning: early message\n"))
	for i := 0; i < 2000; i++ {
		_, _ = fmt.Fprintf(s, "Receiving objects: %3d%% (%d/2000)\r", i/20, i)
	}
	_, _ = s.Write([]byte("fatal: early EOF"))
	want := "warning: early message\nReceiving objects:  99% (1999/2000)\nfatal: early EOF"
	if got := s.tailString(); got != want {
		t.Errorf("tail = %q, want %q", got, want)
	}
}

func TestRepoJobSinkTailIsBounded(t *testing.T) {
	s := &repoJobSink{}
	for i := 0; i < 2000; i++ {
		_, _ = fmt.Fprintf(s, "A  path/to/file-%d.txt\n", i)
	}
	_, _ = s.Write([]byte(strings.Repeat("x", 3*repoJobTailMax)))
	if n := len(s.tailString()); n > repoJobTailMax {
		t.Errorf("tail is %d bytes, want at most %d", n, repoJobTailMax)
	}
	if len(s.tail) > repoJobTailMax || len(s.partial) > repoJobTailMax {
		t.Errorf("buffers grew to %d + %d bytes", len(s.tail), len(s.partial))
	}
}

// What Tail() answers when the output stops inside a line.
func TestRepoJobSinkTailUnfinishedLine(t *testing.T) {
	for name, c := range map[string]struct{ out, want string }{
		"ends on a redraw":       {"Receiving objects: 10%\rReceiving objects: 90%\r", "Receiving objects: 90%"},
		"padding after a redraw": {"Receiving objects: 90%\r   ", "Receiving objects: 90%"},
		"unfinished redraw":      {"Receiving objects: 50%\rReceiving objects: 60%", "Receiving objects: 60%"},
		"unfinished message":     {"Receiving objects: 50%\rfatal: 早期 EOF", "Receiving objects: 50%\nfatal: 早期 EOF"},
		// Lines that are not progress must not swallow one another.
		"no number in next":  {"remote: 403 Forbidden\rremote:        \n", "remote: 403 Forbidden\nremote:"},
		"no title":           {"403 Forbidden\r500 Server Error\n", "403 Forbidden\n500 Server Error"},
		"no number in both":  {"waiting\rfatal: gone\n", "waiting\nfatal: gone"},
		"identical repeated": {"waiting\rwaiting\r", "waiting"},
	} {
		s := &repoJobSink{}
		for i := range len(c.out) {
			_, _ = s.Write([]byte{c.out[i]}) // splits multi-byte characters too
		}
		if got := s.tailString(); got != c.want {
			t.Errorf("%s: tail = %q, want %q", name, got, c.want)
		}
	}
}

// A clone that kept its copy with Git LFS pointers is not a success: the row must name the
// files and stay until it is dismissed, where a done job expires by itself.
func TestRepoJobIncompleteStaysAndNamesPointers(t *testing.T) {
	resetRepoJobs(t)
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Join(gitx.ReposRoot(), "lfs")
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	job := startRepoJob("git", "lfs", dir, "https://example.invalid/x.git",
		func(ctx context.Context, sink *repoJobSink) error {
			return &gitx.LFSIncompleteError{Files: []string{"b.bin"}, Count: 1, Detail: "Object does not exist"}
		})
	got := waitRepoJob(t, job.ID)
	if got.State != repoJobIncomplete || got.PointerCount != 1 || len(got.Pointers) != 1 || got.Pointers[0] != "b.bin" {
		t.Fatalf("job = %+v", got)
	}
	if got.Error != "Object does not exist" || got.Kept {
		t.Errorf("error = %q kept = %v, want git's reason and kept=false (kept means partial)", got.Error, got.Kept)
	}

	repoJobs.mu.Lock()
	repoJobs.m[job.ID].job.EndedAt = time.Now().Add(-2 * repoJobDoneTTL).Format(time.RFC3339)
	repoJobs.mu.Unlock()
	if len(listRepoJobs()) != 1 {
		t.Fatal("an incomplete job expired by itself")
	}
	if !dismissRepoJob(job.ID) || len(listRepoJobs()) != 0 {
		t.Error("an incomplete job could not be dismissed")
	}
}

// A worktree made with Git LFS pointers gets a settled row of its own, one per folder, which
// goes with the folder.
func TestReportWorktreeLFSPointersRow(t *testing.T) {
	resetRepoJobs(t)
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Join(gitx.ReposRoot(), "lfs@work")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	reportWorktreeLFSPointers(dir, &gitx.LFSIncompleteError{Files: []string{"a.bin"}, Count: 1, Detail: "first"})
	reportWorktreeLFSPointers(dir, &gitx.LFSIncompleteError{Files: []string{"a.bin", "b.bin"}, Count: 2, Detail: "Object does not exist"})
	jobs := listRepoJobs()
	if len(jobs) != 1 {
		t.Fatalf("jobs = %+v, want one row", jobs)
	}
	got := jobs[0]
	if got.State != repoJobIncomplete || got.Op != repoJobOpWorktree || got.Name != "lfs@work" ||
		got.PointerCount != 2 || len(got.Pointers) != 2 || got.Error != "Object does not exist" || got.Kept {
		t.Fatalf("job = %+v", got)
	}
	if repoJobActive("lfs@work") {
		t.Error("the row hides the worktree from the list")
	}
	reportWorktreeLFSPointers(dir, nil)
	if jobs := listRepoJobs(); len(jobs) != 0 {
		t.Errorf("jobs = %+v, want none after a clean report", jobs)
	}
	reportWorktreeLFSPointers(dir, &gitx.LFSIncompleteError{Count: 1})
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if jobs := listRepoJobs(); len(jobs) != 0 {
		t.Errorf("jobs = %+v, want none once the folder is gone", jobs)
	}
}
