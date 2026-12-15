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
		hung := filepath.Join(t.TempDir(), "hung")
		t.Setenv("PROMOTE_HUNG", hung)
		start := time.Now()
		w := promoteGet(t, "project="+a.Project.ID)
		// The named read is the one that hung, and its own bound ended it, not the shim's sleep.
		if b, _ := os.ReadFile(hung); len(b) == 0 {
			t.Errorf("git %q was never run", pattern)
		}
		if d := time.Since(start); d > 45*time.Second {
			t.Errorf("%s: the read was not bounded (%s)", pattern, d)
		}
		want := memorypromote.RuleUnpublished + "=" + agentMemPromoteUnread
		if got := strings.Join(promoteHeldRules(w, "release-steps"), ";"); got != want {
			t.Errorf("%s timed out: %q, candidates %v", pattern, got, promoteNames(w))
		}
	}
}

// A store history that cannot be looked at is unread too, not a history that does not exist.
func TestAgentMemoryPromoteHistoryNotReadable(t *testing.T) {
	_, a, b := promoteRepo(t)
	promoteSave(t, a, "release-steps", "procedure", "Run scripts/release.sh.", "scripts/release.sh")
	promoteConfirm(t, "release-steps", 1, a, b)
	// A link to itself: stat fails with something other than "not there".
	dir := memoryRepoDir()
	if err := os.Rename(dir, dir+".aside"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, dir); err != nil {
		t.Fatal(err)
	}
	w := promoteGet(t, "project="+a.Project.ID)
	want := memorypromote.RuleUnpublished + "=" + agentMemPromoteUnread
	if got := strings.Join(promoteHeldRules(w, "release-steps"), ";"); got != want {
		t.Fatalf("%q, candidates %v", got, promoteNames(w))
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

// A hook that repoints pre-commit itself while it runs prints the new script's path afterwards:
// the link is read again after the hook, so that path is scrubbed too.
func TestAgentMemoryPromoteProposalScrubsARepointedHookLink(t *testing.T) {
	clone, a, b := promoteRepo(t)
	promoteSave(t, a, "release-steps", "procedure", "Run scripts/release.sh.", "scripts/release.sh")
	promoteConfirm(t, "release-steps", 1, a, b)
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(outside, "first-private-layout", "scan.sh")
	// The new link text goes through a directory link, so what readlink and realpath print differ
	// and each has to be scrubbed on its own.
	realDir := filepath.Join(outside, "second-private-layout-real")
	linkDir := filepath.Join(outside, "second-private-layout-link")
	second := filepath.Join(linkDir, "scan.sh")
	link := filepath.Join(clone, ".githooks", "pre-commit")
	for _, d := range []string{filepath.Dir(first), realDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho \"before $(realpath \"$0\")\" >&2\nln -sfn '" + strings.ReplaceAll(second, "'", `'\''`) + "' \"$0\"\n" +
		"echo \"after $(realpath \"$0\") via $(readlink \"$0\")\" >&2\nexit 1\n"
	if err := os.WriteFile(first, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "scan.sh"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(first, link); err != nil {
		t.Fatal(err)
	}
	code, w, raw := promotePropose(t, agentMemProposeReq{Project: a.Project.ID, Name: "release-steps"})
	if want := "before <hook>\nafter <hook> via <hook>"; code != http.StatusOK || w.Scans.PreCommit.Output != want ||
		strings.Contains(raw, "private-layout") {
		t.Errorf("%d %s", code, raw)
	}
}

// A path the output bound cuts in the middle does not match as a whole, so its leading directories
// would stay in the answer; the cut tail is shown as the path's label instead (the cut falls in the
// part of the clone's path that its throwaway directory shares, and the first label wins).
func TestAgentMemoryPromoteProposalScrubsAPathCutByTheOutputBound(t *testing.T) {
	clone, a, b := promoteRepo(t)
	promoteSave(t, a, "release-steps", "procedure", "Run scripts/release.sh.", "scripts/release.sh")
	promoteConfirm(t, "release-steps", 1, a, b)
	// $PWD is the throwaway clone. The filler leaves room for 25 bytes of it and the bound cuts the
	// rest. git hook run sends the hook's stdout to its own stderr, so the cut is in that stream.
	fill := agentMemProposeOutputMax - 25
	promoteSetHook(t, clone, "#!/bin/sh\nhead -c "+strconv.Itoa(fill)+" /dev/zero | tr '\\0' x\nprintf '%s' \"$PWD\"\nexit 1\n")
	code, w, raw := promotePropose(t, agentMemProposeReq{Project: a.Project.ID, Name: "release-steps"})
	out := w.Scans.PreCommit.Output
	if code != http.StatusOK || strings.Contains(raw, "af-memory-promote") || !strings.HasPrefix(out, "xxxx") ||
		!strings.HasSuffix(out, "x<clone>") {
		t.Errorf("%d %.100s ... %.300s", code, out, raw[max(0, len(raw)-300):])
	}
}

// Each stream is scrubbed on its own before the two are joined: a stdout cut in the middle of a
// path is not completed by the first bytes of stderr, and an uncut output keeps what looks like a
// path's beginning.
func TestAgentMemoryProposeShowOutputScrubsEachCutTail(t *testing.T) {
	paths := map[string]string{
		"clone": "/work/private/repo", "home": "/home/demo", "hooklink": "/home/demo/private-release/scan.sh",
		"hook": "/opt/hooks/scan", "hook-after": "/opt/hooks/scan-private-release",
		"hooks": "/work/privé/hooks", "root": "/srv/project",
	}
	for _, c := range []struct {
		name           string
		stdout, stderr string
		outCut, errCut bool
		want           string
	}{
		{"stdout cut", "see /work/priv", "/work/private/repo failed", true, false, "see <clone>\n<clone> failed"},
		{"stderr cut", "ok", "at /srv/proj", false, true, "ok\nat <root>"},
		{"both cut", "a /work/pri", "b /srv/proj", true, true, "a <clone>\nb <root>"},
		{"a lone slash stays", "a /", "", true, false, "a /"},
		{"not cut", "see /work/priv", "", false, false, "see /work/priv"},
		{"whole path", "see /work/private/repo", "", true, false, "see <clone>"},
		// A whole parent directory in the cut path is not replaced ahead of the tail.
		{"parent in the cut path", "", "x /home/demo/private-release/sc", false, true, "x <hook>"},
		// The bound ended on a newline: the path before it was complete, not cut.
		{"newline at the bound", "see /work/priv\n", "", true, false, "see /work/priv"},
		{"newline then a cut", "see /work/priv\n/work/pr", "", true, false, "see /work/priv\n<clone>"},
		// Cut inside a character of a path.
		{"in a character", "see /work/priv\xc3", "", true, false, "see <hooks>"},
		// One hook path begins another: the longer is replaced whole.
		{"one path begins another", "a /opt/hooks/scan b /opt/hooks/scan-private-release c", "", false, false, "a <hook> b <hook> c"},
	} {
		got := agentMemProposeShowOutput(paths, []byte(c.stdout), []byte(c.stderr), c.outCut, c.errCut)
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// Directories whose paths overlap are replaced in key order, as they always were; only the hook's
// own files are replaced longest first.
func TestAgentMemoryProposeScrubKeepsTheDirectoryOrder(t *testing.T) {
	// The hook's files keep their key order too; only a path that begins another goes first. The
	// target "/srv/private/opt/task" is replaced before the link text "/opt/task-tools/..." that
	// starts inside it, as it always was; and at one start the longer path wins.
	hook := map[string]string{"hook": "/srv/private/opt/task", "hooklink": "/opt/task-tools/current/pre-commit.sh"}
	if got := agentMemProposeShowOutput(hook, nil, []byte("/srv/private/opt/task-tools/current/pre-commit.sh"), false, false); got != "<hook>-tools/current/pre-commit.sh" {
		t.Errorf("files that start apart: %q", got)
	}
	same := map[string]string{"hook": "/opt/hooks/scan", "hook-after": "/opt/hooks/scan-v2"}
	if got := agentMemProposeShowOutput(same, nil, []byte("/opt/hooks/scan-v2 /opt/hooks/scan"), false, false); got != "<hook> <hook>" {
		t.Errorf("files that start together: %q", got)
	}
	// A line end is dropped before whole paths are matched, as it always was.
	if got := agentMemProposeShowOutput(map[string]string{"hook": "/opt/hooks/scan\n"}, []byte("x /opt/hooks/scan\n"), nil, false, false); got != "x /opt/hooks/scan" {
		t.Errorf("a candidate with a line end: %q", got)
	}
	paths := map[string]string{"hooks": "/srv/team/home", "home": "/home/long-user-name"}
	got := agentMemProposeShowOutput(paths, nil, []byte("/srv/team/home/long-user-name/check.log"), false, false)
	if want := "<hooks>/long-user-name/check.log"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

// An output that ends exactly at the bound was not cut: what looks like the beginning of a longer
// path at its end is a whole path (the throwaway directory is the clone's path minus "/repo"), and
// is not relabelled as a cut one.
func TestAgentMemoryPromoteProposalOutputExactlyAtTheBoundIsNotCut(t *testing.T) {
	clone, a, b := promoteRepo(t)
	promoteSave(t, a, "release-steps", "procedure", "Run scripts/release.sh.", "scripts/release.sh")
	promoteConfirm(t, "release-steps", 1, a, b)
	promoteSetHook(t, clone, "#!/bin/sh\ntmp=${PWD%/repo}\nn=$(printf '%s' \"$tmp\" | wc -c)\nhead -c $(( "+strconv.Itoa(agentMemProposeOutputMax)+" - n )) /dev/zero | tr '\\0' x\nprintf '%s' \"$tmp\"\nexit 1\n")
	code, w, raw := promotePropose(t, agentMemProposeReq{Project: a.Project.ID, Name: "release-steps"})
	if out := w.Scans.PreCommit.Output; code != http.StatusOK || !strings.HasSuffix(out, "x<tmp>") || strings.Contains(raw, "af-memory-promote") {
		t.Errorf("%d %.100s ... %.300s", code, out, raw[max(0, len(raw)-300):])
	}
}

// pre-commit may be a link to a script outside the hooks directory: the answer names neither the
// script's path nor the directories above it, also when a link on the way is switched while the
// hook runs.
func TestAgentMemoryPromoteProposalScrubsALinkedHook(t *testing.T) {
	clone, a, b := promoteRepo(t)
	promoteSave(t, a, "release-steps", "procedure", "Run scripts/release.sh.", "scripts/release.sh")
	promoteConfirm(t, "release-steps", 1, a, b)
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	hooks := filepath.Join(clone, ".githooks")
	link := filepath.Join(hooks, "pre-commit")
	// One target outside every other scrubbed path, one under the home directory; the link's own
	// text absolute, then relative.
	for _, c := range []struct {
		dir      string
		relative bool
	}{
		{filepath.Join(outside, "private-layout"), false},
		{filepath.Join(home, "private-layout"), false},
		{filepath.Join(outside, "private-layout-rel"), true},
	} {
		// The link names the script through a linked directory, as a "current" release link does;
		// the hook switches that link to v2 while it runs.
		echo := "echo \"refused by $real via $(readlink \"$0\")\" >&2\n"
		want := "refused by <hook> via <hook>\nnow <hook>"
		if c.relative {
			// A relative link text is no local path of its own, so it is not asked for.
			echo, want = "echo \"refused by $real\" >&2\n", "refused by <hook>\nnow <hook>"
		}
		script := "#!/bin/sh\nreal=$(realpath \"$0\")\n" + echo +
			"ln -sfn v2 \"$(dirname \"$real\")/../current\"\necho \"now $(realpath \"$0\")\" >&2\nexit 1\n"
		for _, v := range []string{"v1", "v2"} {
			if err := os.MkdirAll(filepath.Join(c.dir, v), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(c.dir, v, "scan.sh"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink("v1", filepath.Join(c.dir, "current")); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(c.dir, "current", "scan.sh")
		if c.relative {
			if target, err = filepath.Rel(hooks, target); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		code, w, raw := promotePropose(t, agentMemProposeReq{Project: a.Project.ID, Name: "release-steps"})
		if code != http.StatusOK || w.Scans.PreCommit.Output != want || strings.Contains(raw, "private-layout") {
			t.Errorf("%s: %d %s", c.dir, code, raw)
		}
	}
}
