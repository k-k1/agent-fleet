// Package gitx is the single wrapper for running git (docs/log/23 P1-W1). Adding -C dir,
// GIT_TERMINAL_PROMPT=0 (fail fast instead of hanging when there are no credentials) and
// trimming the output all live here. Only callers that need to tailor the environment or
// the I/O themselves use Cmd directly.
package gitx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// gitEnv is added to every git the agent runs. GIT_OPTIONAL_LOCKS=0 keeps the background
// `git status` polls from taking index.lock to refresh the index: a poll killed while
// holding it (a container stop) leaves the lock behind, and every later write in that
// working copy fails until it is removed. It also stops the polls from colliding
// with the user's own commit. Locks a write needs are not optional and stay in force.
var gitEnv = []string{"GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0"}

// Cmd builds a git command rooted at dir (dir=="" inherits the cwd) with
// terminal prompts disabled, so a missing credential fails instead of hanging.
// A dir held by PinOwnRepo is run on its own repository only.
func Cmd(dir string, args ...string) *exec.Cmd {
	return CmdContext(context.Background(), dir, args...)
}

// CmdContext is Cmd bound to ctx: when ctx is cancelled or its deadline passes,
// the git process is killed. Use it for the network-touching ops (fetch, submodule
// update) that GIT_TERMINAL_PROMPT=0 does NOT bound — a slow or unresponsive remote
// can otherwise hang the caller indefinitely.
func CmdContext(ctx context.Context, dir string, args ...string) *exec.Cmd {
	if ownRepoPinned(dir) {
		return ownRepoCmd(ctx, dir, args...)
	}
	return plainCmd(ctx, dir, args...)
}

func plainCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	spawned.Add(1)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(os.Environ(), gitEnv...)
	return cmd
}

// Run runs git and returns trimmed stdout. On failure the error also carries
// git's trimmed stderr (the useful part), so callers can %v it directly.
func Run(dir string, args ...string) (string, error) { return runEnv(dir, nil, args...) }

// runEnv is Run with env appended to git's environment (a later entry wins).
func runEnv(dir string, env []string, args ...string) (string, error) {
	s, err := runRaw(dir, env, args...)
	return strings.TrimSpace(s), err
}

// runRaw is runEnv with stdout as git printed it, for output in which white space at
// either end belongs to a value.
func runRaw(dir string, env []string, args ...string) (string, error) {
	cmd := Cmd(dir, args...)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if msg := strings.TrimSpace(string(ee.Stderr)); msg != "" {
				err = fmt.Errorf("%v: %s", err, msg)
			}
		}
	}
	return string(out), err
}

// refOutput is runEnv for output that ends in a ref name: only the final newline is
// removed, because a name may end in a Unicode space.
func refOutput(dir string, env []string, args ...string) (string, error) {
	cmd := Cmd(dir, args...)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.Output()
	return strings.TrimSuffix(string(out), "\n"), err
}

// Combined returns trimmed stdout+stderr interleaved — for handlers that
// surface git's own message verbatim to the Console.
func Combined(dir string, args ...string) (string, error) {
	out, err := Cmd(dir, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// combinedEnv is Combined with env appended to git's environment.
func combinedEnv(dir string, env []string, args ...string) (string, error) {
	cmd := Cmd(dir, args...)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// Stream runs git bound to ctx with stdout+stderr going to w as they are produced,
// instead of being accumulated. For the long network ops whose output IS the progress
// (clone), where buffering it all would both hide the progress and hold a large
// repository's per-file lines in memory. env is appended to git's environment.
//
// git runs in a process group of its own, so that a cancel also stops what it started:
// killed alone, git leaves a git-lfs downloading into the folder and holding the output open.
func Stream(ctx context.Context, w io.Writer, dir string, env []string, args ...string) error {
	cmd := CmdContext(ctx, dir, args...)
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdout, cmd.Stderr = w, w
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	// Reported only when git itself succeeded and something it left behind still holds the
	// output. Calling that a failure would delete a good clone.
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return err
}

// OK reports whether git exits 0 — for existence/state probes where the
// output doesn't matter.
func OK(dir string, args ...string) bool {
	return Cmd(dir, args...).Run() == nil
}
