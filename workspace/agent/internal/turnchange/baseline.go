// Package turnchange compares a Git working copy at the two ends of one agent turn and records
// which files the turn left changed (issue #5333). It exists for writes no transcript names: a
// shell redirection, a script or a generator run is only a command line there.
//
// The answer is an account of the WORKING COPY, not of a process. Another session, the user or a
// background job editing the same checkout during the turn is included, and nothing here can tell
// them apart; whatever displays a record has to say so. What it does separate is history: a path
// that only a branch update brought in (pull, merge, rebase, checkout, reset) is not a change of
// the turn, and a file the turn committed still is.
//
// Out of reach by construction: ignored files, submodule contents, files outside the working copy,
// paths that are not UTF-8 (JSON would rename them), and an edit undone before the turn ended.
package turnchange

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
)

const (
	// maxDirty bounds the uncommitted paths a comparison takes on. Past it (an unignored
	// node_modules, say) there is no record rather than one that lists part of the tree.
	maxDirty = 5000
	// maxHashFile and maxHashTotal bound what a baseline reads. A file past either is told apart
	// by size and mtime instead.
	maxHashFile  = 4 << 20
	maxHashTotal = 64 << 20
	maxGitOutput = 32 << 20
)

// ErrTooManyChanges is a working copy with more uncommitted paths than maxDirty.
var ErrTooManyChanges = errors.New("too many uncommitted paths to compare")

// ErrNoRepository is a directory git does not find a working copy for.
var ErrNoRepository = errors.New("not in a git working copy")

// Baseline is a working copy as a turn found it. It is stored while the turn runs, so that an
// Agent restarted in the middle can still compare; it holds digests, never file contents.
type Baseline struct {
	Root string    `json:"root"`
	Head string    `json:"head,omitempty"` // "" = no commit yet
	At   time.Time `json:"at"`
	// Reflog is the end of HEAD's reflog then, nil when it has none.
	Reflog *reflogMark `json:"reflog,omitempty"`
	// Dirty holds every path that already differed from Head, or was untracked. A path missing
	// here was clean: its content is Head's.
	Dirty map[string]fingerprint `json:"dirty,omitempty"`
}

// fingerprint identifies a file's content without keeping it.
type fingerprint struct {
	Kind  string `json:"kind"` // one of the kind constants
	Size  int64  `json:"size,omitempty"`
	MTime int64  `json:"mtime,omitempty"`
	Sum   string `json:"sum,omitempty"` // "" = not read (the bounds above)
}

const (
	kindAbsent = "absent"
	kindFile   = "file"
	kindExec   = "exec"
	kindLink   = "link"
	kindOther  = "other"
)

func (a fingerprint) same(b fingerprint) bool {
	if a.Kind != b.Kind {
		return false
	}
	if a.Sum != "" && b.Sum != "" {
		return a.Sum == b.Sum
	}
	return a.Size == b.Size && a.MTime == b.MTime
}

// Take records dir's working copy. dir may be any directory inside it.
func Take(ctx context.Context, dir string) (Baseline, error) {
	at := time.Now()
	out, err := runGit(ctx, dir, "rev-parse", "--show-toplevel")
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) {
		return Baseline{}, fmt.Errorf("%w: %v", ErrNoRepository, err)
	}
	if err != nil {
		return Baseline{}, err
	}
	b := Baseline{Root: strings.TrimSuffix(string(out), "\n"), At: at}
	st, err := readStatus(ctx, b.Root)
	if err != nil {
		return Baseline{}, err
	}
	b.Head = st.head
	if b.Reflog, err = markReflog(ctx, b.Root, b.Head); err != nil {
		return Baseline{}, err
	}
	paths := make([]string, 0, len(st.dirty))
	for p := range st.dirty {
		paths = append(paths, p)
	}
	if b.Dirty, err = fingerprints(ctx, b.Root, paths); err != nil {
		return Baseline{}, err
	}
	return b, nil
}

// workStatus is one `git status`: the commit it was taken against, and every path that differs
// from it, true when untracked.
type workStatus struct {
	head  string
	dirty map[string]bool
}

func readStatus(ctx context.Context, root string) (workStatus, error) {
	out, err := runGit(ctx, root, "status", "--porcelain=v2", "-z", "--branch", "--no-renames",
		"--untracked-files=all", "--ignore-submodules=all")
	if err != nil {
		return workStatus{}, err
	}
	return parseStatus(out)
}

// parseStatus reads porcelain v2 with -z. Renames are turned off by the caller, so every record
// is one NUL-terminated field and the path is whatever follows a fixed number of columns.
func parseStatus(out []byte) (workStatus, error) {
	st := workStatus{dirty: map[string]bool{}}
	for rec := range strings.SplitSeq(string(out), "\x00") {
		if rec == "" {
			continue
		}
		columns := 0
		switch rec[0] {
		case '#':
			if oid, ok := strings.CutPrefix(rec, "# branch.oid "); ok && oid != "(initial)" {
				st.head = oid
			}
			continue
		case '1':
			columns = 8
		case 'u':
			columns = 10
		case '?':
			columns = 1
		default:
			return workStatus{}, fmt.Errorf("git status: unexpected record %q", rec)
		}
		f := strings.SplitN(rec, " ", columns+1)
		if len(f) != columns+1 {
			return workStatus{}, fmt.Errorf("git status: short record %q", rec)
		}
		path := f[columns]
		// A trailing slash is an untracked repository nested in this one, not a file.
		if !utf8.ValidString(path) || strings.HasSuffix(path, "/") {
			continue
		}
		st.dirty[path] = rec[0] == '?'
		if len(st.dirty) > maxDirty {
			return workStatus{}, ErrTooManyChanges
		}
	}
	return st, nil
}

// fingerprints reads paths below root. It goes through os.Root because the paths come from a
// listing taken a moment ago: a directory replaced by a symlink since must not lead outside.
func fingerprints(ctx context.Context, root string, paths []string) (map[string]fingerprint, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	paths = slices.Sorted(slices.Values(paths))
	out := make(map[string]fingerprint, len(paths))
	budget := int64(maxHashTotal)
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out[p] = fingerprintOf(r, p, &budget)
	}
	return out, nil
}

func fingerprintOf(r *os.Root, path string, budget *int64) fingerprint {
	fi, err := r.Lstat(path)
	if err != nil {
		return fingerprint{Kind: kindAbsent}
	}
	fp := fingerprint{Kind: kindOther, Size: fi.Size(), MTime: fi.ModTime().UnixNano()}
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		fp.Kind = kindLink
		if target, err := r.Readlink(path); err == nil {
			fp.Sum = digest([]byte(target))
		}
	case fi.Mode().IsRegular():
		fp.Kind = kindFile
		if fi.Mode()&0o100 != 0 {
			fp.Kind = kindExec // git tracks this bit, so a chmod is a change
		}
		if fi.Size() <= maxHashFile && fi.Size() <= *budget {
			*budget -= fi.Size()
			fp.Sum = hashFile(r, path)
		}
	}
	return fp
}

// hashFile returns "" when the file cannot be read. O_NONBLOCK: it may have become a FIFO since
// the Lstat, and an open must not wait for a writer.
func hashFile(r *os.Root, path string) string {
	f, err := r.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if n, err := io.Copy(h, io.LimitReader(f, maxHashFile+1)); err != nil || n > maxHashFile {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// runGit runs a read-only git in dir. The repository's configuration is not trusted to be the
// member's own: core.fsmonitor would start a program it names. GIT_NO_LAZY_FETCH keeps a partial
// clone from going to the network for a comparison. git runs in its own process group so that a
// cancelled run also takes the filters and merge drivers it started.
func runGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := gitx.CmdContext(ctx, dir, append([]string{"-c", "core.fsmonitor=false"}, args...)...)
	cmd.Env = append(cmd.Env, "GIT_NO_LAZY_FETCH=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	stdout := &cappedBuffer{limit: maxGitOutput}
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
		}
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return stdout.Bytes(), nil
}

// cappedBuffer fails the write that would pass limit, which ends the command.
type cappedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.limit {
		return 0, errors.New("output too large")
	}
	return b.Buffer.Write(p)
}
