package gitx

// Recovery for a clone whose transfer succeeded and whose checkout the Git LFS smudge filter
// failed, typically on one object the server cannot serve. Deleting the folder there loses the
// whole download, and cloning again fails the same way every time. The copy is checked out
// again without the smudge and the objects are then pulled separately, so only the ones that
// cannot be fetched stay as pointers.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// lfsPointerListMax caps the paths carried to the Console; Count still says how many there are.
const lfsPointerListMax = 50

// LFSIncompleteError reports a working copy that was kept although some of its Git LFS files
// are still pointers. It is an error so that no caller can take the result for a clean clone.
type LFSIncompleteError struct {
	Files  []string // the first lfsPointerListMax pointer paths, relative to the working copy
	Count  int      // all of them; 0 when they could not be listed
	Detail string   // the tail of git's output, which says why
}

func (e *LFSIncompleteError) Error() string {
	return fmt.Sprintf("the clone was kept, but Git LFS files are still pointers: %s", e.Detail)
}

// lfsCheckoutFailed reports whether a failed clone left a repository behind because the LFS
// smudge filter failed during checkout. git removes the folder itself when the transfer fails.
// Both messages are looked for: git's is translated by locale, git-lfs's is not.
func lfsCheckoutFailed(dir, out string) bool {
	if !strings.Contains(out, "smudge filter lfs failed") && !strings.Contains(out, "Smudge error:") {
		return false
	}
	return IsGitRepo(dir) && OK(dir, "rev-parse", "--verify", "-q", "HEAD^{commit}")
}

// checkoutWithoutLFS finishes the checkout git gave up on, writing every LFS file as its
// pointer. Only ever for a clone made moments ago: reset --hard discards local changes.
func checkoutWithoutLFS(ctx context.Context, sink io.Writer, dir string) error {
	return streamGroup(ctx, sink, dir, []string{"GIT_LFS_SKIP_SMUDGE=1"}, "reset", "--hard", "HEAD")
}

// pullLFS fetches what the server can serve and reports what is left. nil means every LFS file
// has its content, which happens when the first failure was transient. When in doubt it
// answers incomplete.
func pullLFS(ctx context.Context, sink RepoJobSink, dir string) error {
	// git-lfs is silent without a terminal; forced progress keeps the import row moving.
	pullErr := streamGroup(ctx, sink, dir, []string{"GIT_LFS_FORCE_PROGRESS=1"}, "lfs", "pull")
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	files, err := lfsPointerFiles(dir)
	if err != nil {
		fmt.Fprintf(sink, "\ncould not list the Git LFS files: %v\n", err)
		return &LFSIncompleteError{Detail: sink.Tail()}
	}
	if len(files) == 0 && pullErr == nil {
		return nil
	}
	e := &LFSIncompleteError{Files: files, Count: len(files), Detail: sink.Tail()}
	if len(e.Files) > lfsPointerListMax {
		e.Files = e.Files[:lfsPointerListMax]
	}
	return e
}

// lfsPointerFiles lists the LFS files of HEAD whose working-tree file is not the content.
func lfsPointerFiles(dir string) ([]string, error) {
	out, err := Run(dir, "lfs", "ls-files", "--json")
	if err != nil {
		return nil, err
	}
	var list struct {
		Files []struct {
			Name     string `json:"name"`
			Checkout bool   `json:"checkout"`
		} `json:"files"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, err
	}
	var files []string
	for _, f := range list.Files {
		if !f.Checkout {
			files = append(files, f.Name)
		}
	}
	return files, nil
}

// streamGroup is Stream with extra environment and a process group of its own, so that a cancel
// also stops the git-lfs git started: killed alone, git leaves it downloading into the folder
// and holding the output open.
func streamGroup(ctx context.Context, w io.Writer, dir string, env []string, args ...string) error {
	cmd := CmdContext(ctx, dir, args...)
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdout, cmd.Stderr = w, w
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return err
}
