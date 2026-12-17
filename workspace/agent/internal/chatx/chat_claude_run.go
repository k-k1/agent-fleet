package chatx

// Running a claude chat turn or one-shot that can be stopped while it refreshes the login.
//
// A stop (a person's, the timeout, a route the policy just forbade) ends the call at once. When the
// process is in the middle of its own token refresh, killing it there would lose the login for the
// whole workspace, so the process is left to save it, with nobody reading, and is killed right
// after (claude.KillAfterOwnRefresh).

import (
	"bytes"
	"errors"
	"io"
	"os/exec"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
)

// errClaudeStopped is what a call returns whose process is still saving its login. It reads like
// the error of a run killed on the spot, because to the caller it is one.
var errClaudeStopped = errors.New("signal: killed")

// claudeOutput is cmd.Output for such a run. On a stop in mid-refresh it returns
// errClaudeStopped without waiting for the process, and what that printed is dropped. onHold, when
// not nil, is called just before, and what it returns once the process has ended.
func claudeOutput(cmd *exec.Cmd, onHold func() (ended func())) ([]byte, error) {
	var ended func()
	held := make(chan struct{})
	claude.KillAfterOwnRefresh(cmd, func() {
		if onHold != nil {
			ended = onHold()
		}
		close(held)
	})
	var out []byte
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		out, err = cmd.Output()
		if ended != nil {
			ended()
		}
	}()
	select {
	case <-done:
		return out, err
	case <-held:
		return nil, errClaudeStopped
	}
}

// claudeStdout starts cmd and returns its output as it comes. wait is called after the reader has
// ended, and returns its stderr and how the process did. On a stop in mid-refresh the reader ends
// at once and wait returns errClaudeStopped without waiting for the process.
func claudeStdout(cmd *exec.Cmd) (stdout io.Reader, wait func() (stderr *bytes.Buffer, err error), err error) {
	held := make(chan struct{})
	pr, pw := io.Pipe()
	claude.KillAfterOwnRefresh(cmd, func() {
		close(held)
		_ = pr.CloseWithError(errClaudeStopped)
	})
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &untilHeld{w: pw, held: held}, &stderr
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	done := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		_ = pw.Close()
		done <- err
	}()
	return pr, func() (*bytes.Buffer, error) {
		select {
		case err := <-done:
			return &stderr, err
		case <-held: // stderr still belongs to the process
			return &bytes.Buffer{}, errClaudeStopped
		}
	}, nil
}

// untilHeld passes writes on until held closes and swallows them from then on: an error would close
// the process's stdout, and it could exit on that before its login is saved.
type untilHeld struct {
	w    io.Writer
	held <-chan struct{}
}

func (u *untilHeld) Write(p []byte) (int, error) {
	select {
	case <-u.held:
		return len(p), nil
	default:
	}
	n, err := u.w.Write(p)
	if err != nil {
		select {
		case <-u.held:
			return len(p), nil
		default:
		}
	}
	return n, err
}
