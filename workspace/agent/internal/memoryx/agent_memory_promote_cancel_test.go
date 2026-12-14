package memoryx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/memorypromote"
)

// promoteHangShim stands in for git and hangs on the Nth command line holding $PROMOTE_HANG,
// writing $PROMOTE_HUNG first; everything else goes to the real git.
const promoteHangShim = `#!/bin/sh
case "$*" in
*"$PROMOTE_HANG"*)
  echo x >> "$PROMOTE_COUNT"
  if [ "$(wc -l < "$PROMOTE_COUNT")" -eq "$PROMOTE_NTH" ]; then
    echo "$*" > "$PROMOTE_HUNG"
    exec sleep 60
  fi ;;
esac
exec "$PROMOTE_REAL_GIT" "$@"
`

// promoteHangGit puts the shim first on PATH for the rest of the test.
func promoteHangGit(t *testing.T) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(promoteHangShim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PROMOTE_REAL_GIT", git)
	t.Setenv("PROMOTE_HANG", "no command line holds this")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// promoteCancelAt runs call with the Nth git command holding pattern hung, ends the request once
// it is, and answers what call returned. A git process that does not stop with the request holds
// call for its whole sleep, past the bound here.
func promoteCancelAt(t *testing.T, pattern string, nth int, call func(context.Context) error) error {
	t.Helper()
	hung := filepath.Join(t.TempDir(), "hung")
	t.Setenv("PROMOTE_HANG", pattern)
	t.Setenv("PROMOTE_NTH", strconv.Itoa(nth))
	t.Setenv("PROMOTE_COUNT", filepath.Join(t.TempDir(), "count"))
	t.Setenv("PROMOTE_HUNG", hung)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- call(ctx)
	}()
	// A failure must not leave the call running into the next subtest; the shim's sleep bounds
	// the wait.
	t.Cleanup(func() { cancel(); <-finished })
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if b, _ := os.ReadFile(hung); len(b) > 0 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("the call ended before git %q was run %d time(s): %v", pattern, nth, err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("git %q was never run", pattern)
		}
	}
	cancel()
	select {
	case err := <-done:
		return err
	case <-time.After(15 * time.Second):
		t.Fatalf("git %q went on after the request ended", pattern)
		return nil
	}
}

// A request that ends during the candidate selection stops the git process it is waiting for, in
// every stage of the selection, and the proposal slot is free again.
func TestAgentMemoryPromoteSelectionStopsWithTheRequest(t *testing.T) {
	clone, a, b := promoteRepo(t)
	agentMemLintOrigin(t, clone, map[string]string{"scripts/env.sh": "promoteFixtureMode=1\n"})
	promoteSave(t, a, "release-steps", "procedure", "Run scripts/release.sh.", "scripts/release.sh", "promoteFixtureMode")
	promoteConfirm(t, "release-steps", 1, a, b)
	promoteHangGit(t)
	req := agentMemProposeReq{Project: a.Project.ID, Name: "release-steps"}
	// The fixture's candidate passes through the shim, so each stage below is one a real
	// selection reaches.
	if out, err := agentMemPropose(context.Background(), req, time.Now()); err != nil || out.Patch == "" {
		t.Fatalf("control: %+v %v", out, err)
	}
	for _, c := range []struct {
		stage, pattern string
		nth            int
	}{
		{"opening the repository", "--git-common-dir", 1},
		{"the lint path check", "ls-tree -r --name-only", 1},
		{"the anchor check", "ls-tree -r --name-only", 2},
		{"the symbol search", "grep -h -o -w -F", 1},
		{"the default branch check", "symbolic-ref", 2},
		{"the history's head", "rev-parse --verify --quiet " + memoryBranch, 1},
		{"the history log", "--diff-filter=AM", 1},
		{"a published file", "cat-file blob", 1},
	} {
		t.Run(c.stage, func(t *testing.T) {
			err := promoteCancelAt(t, c.pattern, c.nth, func(ctx context.Context) error {
				_, err := agentMemPropose(ctx, req, time.Now())
				return err
			})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("a cancelled selection answered %v", err)
			}
			if !agentMemProposeBusy.TryLock() {
				t.Fatal("the slot is still held")
			}
			agentMemProposeBusy.Unlock()
		})
	}
	t.Run("the list route", func(t *testing.T) {
		rec := httptest.NewRecorder()
		_ = promoteCancelAt(t, "--diff-filter=AM", 1, func(ctx context.Context) error {
			r := httptest.NewRequestWithContext(ctx, http.MethodGet,
				"/agents/memory/entries/promotion-candidates?project="+a.Project.ID, nil)
			HandleAgentMemoryPromoteCandidates(rec, r)
			return nil
		})
		// A check that was stopped is not reported as a memory that failed it.
		if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "release-steps") {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
}

// A history read that runs out of its own time, the request still alive, holds the memory as
// unread: it says nothing about whether the memory was published or changed.
func TestAgentMemoryPromoteHistoryReadTimedOut(t *testing.T) {
	_, a, b := promoteRepo(t)
	promoteSave(t, a, "release-steps", "procedure", "Run scripts/release.sh.", "scripts/release.sh")
	promoteConfirm(t, "release-steps", 1, a, b)
	promoteHangGit(t)
	old := agentMemPromoteGitTimeout
	agentMemPromoteGitTimeout = 3 * time.Second
	t.Cleanup(func() { agentMemPromoteGitTimeout = old })
	for _, pattern := range []string{"rev-parse --verify --quiet " + memoryBranch, "--diff-filter=AM", "cat-file blob"} {
		t.Setenv("PROMOTE_HANG", pattern)
		t.Setenv("PROMOTE_NTH", "1")
		t.Setenv("PROMOTE_COUNT", filepath.Join(t.TempDir(), "count"))
		t.Setenv("PROMOTE_HUNG", filepath.Join(t.TempDir(), "hung"))
		w := promoteGet(t, "project="+a.Project.ID)
		want := memorypromote.RuleUnpublished + "=" + agentMemPromoteUnread
		if got := strings.Join(promoteHeldRules(w, "release-steps"), ";"); got != want {
			t.Errorf("%s timed out: %q, candidates %v", pattern, got, promoteNames(w))
		}
	}
}

// Every read of the repository reader stops with the context it was opened with.
func TestAgentMemoryLintRepoStopsWithItsContext(t *testing.T) {
	clone, a, _ := promoteRepo(t)
	agentMemLintOrigin(t, clone, map[string]string{"docs/more.md": "x\n"})
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range []struct {
		name string
		ctx  context.Context
	}{{"live", context.Background()}, {"ended", ended}} {
		repo, _, why := agentMemLintRepoForCtx(context.Background(), a.Project)
		if repo == nil {
			t.Fatal(why)
		}
		r := repo.(agentMemLintRepo)
		r.ctx = c.ctx
		calls := map[string]func() error{
			"Paths":       func() error { _, err := r.Paths(); return err },
			"ReadFile":    func() error { _, err := r.ReadFile("AGENTS.md"); return err },
			"FileSize":    func() error { _, err := r.FileSize("AGENTS.md"); return err },
			"RemovedKeys": func() error { _, err := r.RemovedKeys(); return err },
			"FindSymbols": func() error { _, err := r.FindSymbols([]string{"make"}); return err },
			"readRenames": func() error { _, err := r.readRenames(); return err },
			"DirFilesBefore": func() error {
				_, err := r.dirFilesBefore(r.ref, "docs")
				return err
			},
		}
		for name, call := range calls {
			if err := call(); (err != nil) != (c.name == "ended") {
				t.Errorf("%s with a %s context: %v", name, c.name, err)
			}
		}
	}
}

// pre-commit may be a link to a script outside the hooks directory: the answer names neither the
// script's path nor the directories above it.
func TestAgentMemoryPromoteProposalScrubsALinkedHook(t *testing.T) {
	clone, a, b := promoteRepo(t)
	promoteSave(t, a, "release-steps", "procedure", "Run scripts/release.sh.", "scripts/release.sh")
	promoteConfirm(t, "release-steps", 1, a, b)
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// One target outside every other scrubbed path, one under the home directory.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(clone, ".githooks", "pre-commit")
	for _, dir := range []string{filepath.Join(outside, "private-layout"), filepath.Join(home, "private-layout")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		// The link names the script through a linked directory, as a "current" release link does, so
		// its own text and its resolved form differ.
		script := filepath.Join(dir, "current", "scan.sh")
		if err := os.MkdirAll(filepath.Join(dir, "v1"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("v1", filepath.Join(dir, "current")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"refused by $(realpath \"$0\") via $(readlink \"$0\")\" >&2\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(script, link); err != nil {
			t.Fatal(err)
		}
		code, w, raw := promotePropose(t, agentMemProposeReq{Project: a.Project.ID, Name: "release-steps"})
		if code != http.StatusOK || w.Scans.PreCommit.Output != "refused by <hook> via <hook>" || strings.Contains(raw, "private-layout") {
			t.Fatalf("%s: %d %s", dir, code, raw)
		}
	}
}
