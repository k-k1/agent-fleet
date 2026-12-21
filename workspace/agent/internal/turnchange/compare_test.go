package turnchange

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// repo is a real working copy, with the remote and a second clone that a branch update needs.
type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	r := &repo{t: t, dir: filepath.Join(t.TempDir(), "wc")}
	r.gitIn(filepath.Dir(r.dir), "init", "-q", "-b", "main", r.dir)
	r.write("kept.txt", lines(1, 20))
	r.write("edited.txt", "one\n")
	r.write("removed.txt", "gone soon\n")
	r.write("sub/deep.txt", "deep\n")
	r.write(".gitignore", "ignored/\n")
	r.commitAll("base")
	return r
}

func lines(from, to int) string {
	var b strings.Builder
	for i := from; i <= to; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	return b.String()
}

func (r *repo) gitIn(dir string, args ...string) (string, error) {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com",
		"-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_EDITOR=true")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r *repo) git(args ...string) {
	r.t.Helper()
	if out, err := r.gitIn(r.dir, args...); err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// gitConflict runs a git that must stop on a conflict.
func (r *repo) gitConflict(args ...string) {
	r.t.Helper()
	if out, err := r.gitIn(r.dir, args...); err == nil || !strings.Contains(out, "CONFLICT") {
		r.t.Fatalf("git %v did not conflict: %v\n%s", args, err, out)
	}
}

func (r *repo) write(name, body string) {
	r.t.Helper()
	p := filepath.Join(r.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) commitAll(msg string) {
	r.t.Helper()
	r.git("add", "-A")
	r.git("commit", "-q", "-m", msg)
}

// upstream commits files on a branch of its own and comes back, like a fetch of someone's work.
func (r *repo) upstream(files map[string]string) {
	r.t.Helper()
	r.git("switch", "-q", "-c", "upstream")
	for name, body := range files {
		r.write(name, body)
	}
	r.commitAll("upstream work")
	r.git("switch", "-q", "main")
}

func (r *repo) take() Baseline {
	r.t.Helper()
	b, err := Take(context.Background(), r.dir)
	if err != nil {
		r.t.Fatal(err)
	}
	return b
}

func (r *repo) compare(b Baseline) Comparison {
	r.t.Helper()
	c, err := Compare(context.Background(), b)
	if err != nil {
		r.t.Fatal(err)
	}
	return c
}

func listed(c Comparison) []string {
	out := []string{}
	for _, ch := range c.Changes {
		out = append(out, ch.Verb+" "+ch.Path)
	}
	return out
}

func wantChanges(t *testing.T, c Comparison, want ...string) {
	t.Helper()
	if got := listed(c); !slices.Equal(got, want) {
		t.Errorf("changes = %q, want %q", got, want)
	}
}

func TestCompare(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		pre  func(r *repo) // before the turn
		turn func(r *repo)
		want []string
	}{
		{name: "nothing happened", turn: func(r *repo) {}},
		{
			name: "shell writes left uncommitted",
			turn: func(r *repo) {
				r.write("edited.txt", "two\n")
				r.write("new dir/日本 語.txt", "x\n")
				_ = os.Remove(filepath.Join(r.dir, "removed.txt"))
			},
			want: []string{"edit edited.txt", "add new dir/日本 語.txt", "delete removed.txt"},
		},
		{
			name: "shell writes committed in the turn",
			turn: func(r *repo) {
				r.write("edited.txt", "two\n")
				r.write("new.txt", "x\n")
				r.git("rm", "-q", "removed.txt")
				r.commitAll("work")
				r.write("sub/deep.txt", "deeper\n")
				r.commitAll("more work")
			},
			want: []string{"edit edited.txt", "add new.txt", "delete removed.txt", "edit sub/deep.txt"},
		},
		{
			name: "part committed, part not",
			turn: func(r *repo) {
				r.write("edited.txt", "two\n")
				r.commitAll("work")
				r.write("edited.txt", "three\n")
				r.write("new.txt", "x\n")
			},
			want: []string{"edit edited.txt", "add new.txt"},
		},
		{
			name: "edits from before the turn stay out, even when the turn commits them",
			pre: func(r *repo) {
				r.write("edited.txt", "the member's edit\n")
				r.write("draft.txt", "the member's file\n")
				_ = os.Remove(filepath.Join(r.dir, "removed.txt"))
			},
			turn: func(r *repo) {
				r.write("new.txt", "x\n")
				r.commitAll("everything")
			},
			want: []string{"add new.txt"},
		},
		{
			name: "a file dirty before the turn and written again by it",
			pre: func(r *repo) {
				r.write("edited.txt", "aaa\n")
				r.write("draft.txt", "aaa\n")
			},
			turn: func(r *repo) {
				r.write("edited.txt", "bbb\n") // same size, so only the content tells
				_ = os.Remove(filepath.Join(r.dir, "draft.txt"))
			},
			want: []string{"delete draft.txt", "edit edited.txt"},
		},
		{
			name: "the turn reverts an edit from before it",
			pre:  func(r *repo) { r.write("edited.txt", "aaa\n") },
			turn: func(r *repo) { r.git("checkout", "-q", "--", "edited.txt") },
			want: []string{"edit edited.txt"},
		},
		{
			name: "an edit undone within the turn",
			turn: func(r *repo) {
				r.write("edited.txt", "two\n")
				r.commitAll("work")
				r.git("revert", "--no-edit", "HEAD")
				r.write("kept.txt", "x\n")
				r.write("kept.txt", lines(1, 20))
			},
		},
		{
			name: "rewritten with the same content",
			turn: func(r *repo) { r.write("edited.txt", "one\n") },
		},
		{
			name: "chmod",
			turn: func(r *repo) { _ = os.Chmod(filepath.Join(r.dir, "edited.txt"), 0o755) },
			want: []string{"edit edited.txt"},
		},
		{
			name: "ignored files",
			turn: func(r *repo) { r.write("ignored/out.bin", "x") },
		},
		{
			name: "staging alone",
			pre:  func(r *repo) { r.write("edited.txt", "aaa\n") },
			turn: func(r *repo) { r.git("add", "-A") },
		},
		{
			name: "amended commit",
			pre: func(r *repo) {
				r.write("sub/deep.txt", "earlier turn\n")
				r.commitAll("earlier")
			},
			turn: func(r *repo) {
				r.write("edited.txt", "two\n")
				r.git("add", "-A")
				r.git("commit", "-q", "--amend", "--no-edit")
			},
			want: []string{"edit edited.txt"},
		},
		{
			name: "fast-forward update",
			pre:  func(r *repo) { r.upstream(map[string]string{"theirs.txt": "t\n", "edited.txt": "theirs\n"}) },
			turn: func(r *repo) {
				r.git("merge", "-q", "--ff-only", "upstream")
				r.write("mine.txt", "m\n")
				r.commitAll("mine")
			},
			want: []string{"add mine.txt"},
		},
		{
			name: "fast-forward update over an edit from before the turn",
			pre: func(r *repo) {
				r.upstream(map[string]string{"theirs.txt": "t\n"})
				r.write("edited.txt", "the member's edit\n")
			},
			turn: func(r *repo) { r.git("merge", "-q", "--ff-only", "upstream") },
		},
		{
			name: "merge commit that combines both sides of a file",
			pre: func(r *repo) {
				r.upstream(map[string]string{"theirs.txt": "t\n", "kept.txt": "line 0\n" + lines(1, 20)})
				r.write("kept.txt", lines(1, 21))
				r.commitAll("earlier turn")
			},
			turn: func(r *repo) {
				r.write("mine.txt", "m\n")
				r.commitAll("mine")
				r.git("merge", "-q", "--no-edit", "upstream")
			},
			want: []string{"add mine.txt"},
		},
		{
			name: "resolved merge conflict",
			pre: func(r *repo) {
				r.upstream(map[string]string{"theirs.txt": "t\n", "edited.txt": "theirs\n"})
				r.write("edited.txt", "ours\n")
				r.commitAll("earlier turn")
			},
			turn: func(r *repo) {
				r.gitConflict("merge", "upstream")
				r.write("edited.txt", "both\n")
				r.commitAll("merge")
			},
			want: []string{"edit edited.txt"},
		},
		{
			name: "turn ending on a merge conflict",
			pre: func(r *repo) {
				r.upstream(map[string]string{"theirs.txt": "t\n", "sub/deep.txt": "theirs\n", "edited.txt": "theirs\n"})
				r.write("edited.txt", "ours\n")
				r.commitAll("earlier turn")
			},
			turn: func(r *repo) { r.gitConflict("merge", "upstream") },
			want: []string{"edit edited.txt"},
		},
		{
			name: "rebase replays an earlier commit onto an update",
			pre: func(r *repo) {
				r.upstream(map[string]string{"theirs.txt": "t\n", "kept.txt": "line 0\n" + lines(1, 20)})
				r.write("kept.txt", lines(1, 21))
				r.commitAll("earlier turn")
			},
			turn: func(r *repo) {
				r.write("mine.txt", "m\n")
				r.commitAll("mine")
				r.git("rebase", "-q", "upstream")
			},
			want: []string{"add mine.txt"},
		},
		{
			name: "rebase continued after a conflict",
			pre: func(r *repo) {
				r.upstream(map[string]string{"theirs.txt": "t\n", "edited.txt": "theirs\n"})
				r.write("edited.txt", "ours\n")
				r.commitAll("earlier turn")
			},
			turn: func(r *repo) {
				r.gitConflict("rebase", "upstream")
				r.write("edited.txt", "both\n")
				r.git("add", "-A")
				r.git("rebase", "--continue")
			},
			want: []string{"edit edited.txt"},
		},
		{
			name: "pull that merges",
			pre: func(r *repo) {
				r.upstream(map[string]string{"theirs.txt": "t\n"})
				r.write("sub/deep.txt", "earlier turn\n")
				r.commitAll("earlier turn")
			},
			turn: func(r *repo) { r.git("pull", "-q", "--no-rebase", "--no-edit", ".", "upstream") },
		},
		{
			name: "pull that rebases",
			pre: func(r *repo) {
				r.upstream(map[string]string{"theirs.txt": "t\n"})
				r.write("sub/deep.txt", "earlier turn\n")
				r.commitAll("earlier turn")
			},
			turn: func(r *repo) { r.git("pull", "-q", "--rebase", ".", "upstream") },
		},
		{
			name: "branch switch and hard reset",
			pre:  func(r *repo) { r.upstream(map[string]string{"theirs.txt": "t\n", "edited.txt": "theirs\n"}) },
			turn: func(r *repo) {
				r.git("switch", "-q", "upstream")
				r.git("switch", "-q", "main")
				r.git("reset", "-q", "--hard", "upstream")
			},
		},
		{
			name: "soft reset",
			pre: func(r *repo) {
				r.write("sub/deep.txt", "earlier turn\n")
				r.commitAll("earlier turn")
			},
			turn: func(r *repo) { r.git("reset", "-q", "--soft", "HEAD~1") },
		},
		{
			name: "cherry-picked commit",
			pre:  func(r *repo) { r.upstream(map[string]string{"theirs.txt": "t\n"}) },
			turn: func(r *repo) {
				r.write("mine.txt", "m\n")
				r.commitAll("mine")
				r.git("cherry-pick", "upstream")
			},
			want: []string{"add mine.txt", "add theirs.txt"},
		},
		{
			name: "nested repository and a submodule pointer",
			turn: func(r *repo) {
				if out, err := r.gitIn(r.dir, "init", "-q", "nested"); err != nil {
					r.t.Fatal(out)
				}
				r.write("nested/f.txt", "x\n")
				r.git("update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("1", 40)+",mod")
				r.git("commit", "-q", "-m", "pointer")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			if tc.pre != nil {
				tc.pre(r)
			}
			b := r.take()
			tc.turn(r)
			c := r.compare(b)
			wantChanges(t, c, tc.want...)
			if c.HistoryUnknown || c.Truncated {
				t.Errorf("HistoryUnknown=%v Truncated=%v, want neither", c.HistoryUnknown, c.Truncated)
			}
		})
	}
}

// What the package comment promises to say out loud: a write by anyone else in the same working
// copy lands in the record, and one in another worktree of the repository does not.
func TestCompareCannotTellAConcurrentWriterApart(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	other := filepath.Join(t.TempDir(), "other")
	r.git("worktree", "add", "-q", "-b", "other", other)
	b := r.take()
	r.write("edited.txt", "someone else\n")
	o := &repo{t: t, dir: other}
	o.write("elsewhere.txt", "x\n")
	o.commitAll("other session")
	wantChanges(t, r.compare(b), "edit edited.txt")
}

func TestCompareWithoutACommit(t *testing.T) {
	t.Parallel()
	r := &repo{t: t, dir: filepath.Join(t.TempDir(), "wc")}
	r.gitIn(filepath.Dir(r.dir), "init", "-q", "-b", "main", r.dir)
	r.write("before.txt", "x\n")
	b := r.take()
	r.write("first.txt", "x\n")
	wantChanges(t, r.compare(b), "add first.txt")
	r.commitAll("first")
	c := r.compare(b)
	wantChanges(t, c, "add first.txt")
	if c.HistoryUnknown {
		t.Error("HistoryUnknown on the repository's first commit")
	}
}

// Without a reflog a committed path cannot be told from an update, so it is left out and said so.
// The uncommitted ones do not depend on it.
func TestCompareWithoutAReflog(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.git("config", "core.logAllRefUpdates", "false")
	b := r.take()
	r.write("edited.txt", "two\n")
	r.commitAll("work")
	r.write("new.txt", "x\n")
	if err := os.RemoveAll(filepath.Join(r.dir, ".git", "logs")); err != nil {
		t.Fatal(err)
	}
	c := r.compare(b)
	wantChanges(t, c, "add new.txt")
	if !c.HistoryUnknown {
		t.Error("HistoryUnknown = false with no reflog")
	}
}

func TestMovesSince(t *testing.T) {
	t.Parallel()
	e := func(commit string, at int64) reflogEntry { return reflogEntry{commit: commit, at: at} }
	old := slices.Repeat([]reflogEntry{e("o", 1)}, maxReflog-3)
	start := Baseline{Head: "a", Reflog: &reflogMark{At: 10, N: 2}}
	for _, tc := range []struct {
		name    string
		entries []reflogEntry
		base    Baseline
		want    string
		known   bool
	}{
		{"later seconds", []reflogEntry{e("c", 12), e("b", 11), e("a", 10), e("z", 10), e("y", 5)}, start, "cb", true},
		{"the second it started in", []reflogEntry{e("c", 10), e("b", 10), e("a", 10), e("z", 10)}, start, "cb", true},
		{"moves after the end", []reflogEntry{e("d", 13), e("c", 12), e("a", 10), e("z", 10)}, start, "c", true},
		{"cut below the start", []reflogEntry{e("c", 12), e("b", 11)}, start, "", false},
		{"rewritten", []reflogEntry{e("c", 12), e("x", 10), e("z", 10)}, start, "", false},
		{"end missing", []reflogEntry{e("b", 11), e("a", 10), e("z", 10)}, start, "", false},
		{"clock set back", []reflogEntry{e("c", 3), e("a", 10), e("z", 10)}, start, "", false},
		{"first commit", []reflogEntry{e("c", 12), e("b", 11)}, Baseline{}, "cb", true},
		{"reflog enabled during the turn", []reflogEntry{e("c", 12)}, Baseline{Head: "a"}, "", false},
		{"long, with the start in reach", append([]reflogEntry{e("c", 12), e("a", 10), e("z", 10)}, old...), start, "c", true},
		{"start out of reach", slices.Repeat([]reflogEntry{e("c", 12)}, maxReflog), start, "", false},
		{"first commit out of reach", slices.Repeat([]reflogEntry{e("c", 12)}, maxReflog), Baseline{}, "", false},
	} {
		moves, known := movesSince(tc.entries, tc.base, "c")
		got := ""
		for _, m := range moves {
			got += m.commit
		}
		if known != tc.known || (known && got != tc.want) {
			t.Errorf("%s: moves %q, known=%v; want %q, %v", tc.name, got, known, tc.want, tc.known)
		}
	}
}

// Files that were there all along do not become the turn's when an ignore rule stops hiding them.
func TestCompareLeavesOutUnhiddenFiles(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.write("ignored/old.txt", "x\n")
	b := r.take()
	// Instead of waiting out ctimeSlack: everything written so far counts as old.
	b.At = time.Now().Add(ctimeSlack + time.Second)
	r.write(".gitignore", "")
	r.git("rm", "-q", "--cached", "edited.txt")
	wantChanges(t, r.compare(b), "edit .gitignore")
}

func TestUntouchedSince(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, d := range []string{"stays", "moves"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, d, "f"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(50 * time.Millisecond) // past the kernel's coarse clock
	at := time.Now().Add(ctimeSlack)
	time.Sleep(50 * time.Millisecond)
	if err := os.Rename(filepath.Join(dir, "moves"), filepath.Join(dir, "moved")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if !untouchedSince(root, "stays/f", at) {
		t.Error("a file nothing touched counts as touched")
	}
	if untouchedSince(root, "moved/f", at) {
		t.Error("a file moved with its directory counts as untouched")
	}
}

func TestCompareDoesNotRunConfiguredPrograms(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	marker := filepath.Join(t.TempDir(), "ran")
	script := filepath.Join(t.TempDir(), "s.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\n"+
		"case \"$*\" in *-bsau*) cat >/dev/null; echo signature; echo '[GNUPG:] SIG_CREATED ' >&2;; esac\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.git("config", "diff.external", script)
	r.git("config", "diff.x.textconv", script)
	r.git("config", "log.showSignature", "true")
	r.git("config", "gpg.program", script)
	r.git("config", "core.fsmonitor", script)
	b := r.take()
	r.write(".gitattributes", "*.txt diff=x\n")
	r.write("edited.txt", "two\n")
	r.git("add", "-A")
	r.git("commit", "-q", "-S", "-m", "signed")
	r.write("kept.txt", "changed\n")
	_ = os.Remove(marker) // the fixture's own git may have run it
	c := r.compare(b)
	wantChanges(t, c, "add .gitattributes", "edit edited.txt", "edit kept.txt")
	if _, err := os.Stat(marker); err == nil {
		t.Error("a program named in the repository's config ran")
	}
	// The scripts do run for a git without the guards, or the check above proves nothing.
	if _, err := r.gitIn(r.dir, "status"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("control: the fsmonitor script never runs: %v", err)
	}
}

func TestTakeBounds(t *testing.T) {
	t.Parallel()
	t.Run("not a repository", func(t *testing.T) {
		t.Parallel()
		if _, err := Take(context.Background(), t.TempDir()); !errors.Is(err, ErrNoRepository) {
			t.Errorf("err = %v, want ErrNoRepository", err)
		}
	})
	t.Run("too many paths", func(t *testing.T) {
		t.Parallel()
		var b strings.Builder
		for i := range maxDirty + 1 {
			fmt.Fprintf(&b, "? f%d\x00", i)
		}
		if _, err := parseStatus([]byte(b.String())); !errors.Is(err, ErrTooManyChanges) {
			t.Errorf("err = %v, want ErrTooManyChanges", err)
		}
	})
	t.Run("special files and large ones are not read", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		big := filepath.Join(r.dir, "big.bin")
		r.write("big.bin", "")
		if err := os.Truncate(big, maxHashFile+1); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("edited.txt", filepath.Join(r.dir, "link")); err != nil {
			t.Fatal(err)
		}
		b := r.take()
		if fp := b.Dirty["big.bin"]; fp.Kind != kindFile || fp.Sum != "" {
			t.Errorf("big.bin = %+v, want an unread file", fp)
		}
		r.commitAll("the same files")
		wantChanges(t, r.compare(b))
		if err := os.Truncate(big, maxHashFile+2); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(filepath.Join(r.dir, "link"))
		_ = os.Symlink("kept.txt", filepath.Join(r.dir, "link"))
		wantChanges(t, r.compare(b), "edit big.bin", "edit link")
	})
	t.Run("cancelled", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := Take(ctx, r.dir); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	})
}
