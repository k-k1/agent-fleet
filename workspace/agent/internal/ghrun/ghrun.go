// Package ghrun runs the real gh for the PATH wrapper (workspace/gh-auth-wrapper.sh) and adds one
// stderr line when gh failed because GitHub answered with a 5xx: a `status` watch can wait for the
// recovery (ADR 0133). Nothing creates that watch by itself.
//
// Reading gh's stderr means staying its parent, so what a caller could see of an exec'd gh has to
// be kept: catchable signals, wait status, stdin, stdout and inherited descriptors (cloudexec does
// the process part), and every stderr byte in order and before this process exits. SIGSTOP sent to
// this process alone is the one signal that cannot be passed on.
package ghrun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudexec"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// stalledWait bounds every wait for a stderr reader that an exec'd gh would not have had: after a
// signal asked it to end, and for the hint.
const stalledWait = time.Second

// Run is `workspace-agent gh-run <real gh> [args…]`. It does not return. When the supervision
// cannot be set up, gh is exec'd as the wrapper would have done.
func Run(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: workspace-agent gh-run <gh binary> [args…]")
		os.Exit(2)
	}
	prog, err := exec.LookPath(args[0])
	if err == nil {
		var out cloudexec.Outcome
		if out, err = supervise(prog, args); err == nil {
			out.Exit()
		}
		err = syscall.Exec(prog, args, os.Environ())
	}
	// The shell's codes for a command it cannot run.
	fmt.Fprintf(os.Stderr, "%s: %v\n", args[0], err)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound) || errors.Is(err, syscall.ENOTDIR) {
		os.Exit(127)
	}
	os.Exit(126)
}

// supervise returns an error only when gh was not started.
func supervise(prog string, argv []string) (cloudexec.Outcome, error) {
	var none cloudexec.Outcome
	// With nobody reading, gh ends at its first message. Only its own write can do that in time.
	pfd := []unix.PollFd{{Fd: 2}}
	if _, err := unix.Poll(pfd, 0); err != nil || pfd[0].Revents != 0 {
		return none, errors.New("stderr has no reader")
	}
	// Not os.Stderr: Go ends the process on EPIPE for descriptors 1 and 2, before gh's own end.
	fd, err := unix.FcntlInt(2, unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		return none, err
	}
	dst := os.NewFile(uintptr(fd), "stderr")
	r, w, err := os.Pipe()
	if err != nil {
		return none, err
	}
	// The end of the relay hangs on a read deadline, which a pipe the poller did not take lacks.
	if err := r.SetReadDeadline(time.Time{}); err != nil {
		return none, err
	}
	// Caught beside Supervise's own handler and until the end of this process: one Ctrl-C can end gh
	// before this process has seen it, and must still bound the wait below.
	asked := make(chan os.Signal, 1)
	for _, sig := range []os.Signal{syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGHUP} {
		if !signal.Ignored(sig) {
			signal.Notify(asked, sig)
		}
	}
	rl := &relay{src: r, dst: dst, closed: make(chan struct{}), done: make(chan struct{})}
	rl.seen.api = len(argv) > 1 && argv[1] == "api"
	go rl.run()

	out, err := cloudexec.Supervise(cloudexec.Supervision{
		Prog: prog, Argv: argv, Env: os.Environ(),
		CommandStderr: w, ForwardAll: true, DeathSignal: syscall.SIGKILL,
		// Its write to a closed stderr would have been gh's end; ours comes a moment later.
		Side: func(ctx context.Context, stop func(cloudexec.Stop)) {
			select {
			case <-rl.closed:
				stop(cloudexec.Stop{})
			case <-ctx.Done():
			}
		},
		Grace: stalledWait,
	})
	if err != nil {
		return none, err
	}
	// gh is gone. A reader that is merely slow is waited for, as gh would have; one that stalls must
	// not hold a call that was told to end.
	_ = r.SetReadDeadline(time.Unix(1, 0))
	var limit <-chan time.Time
	if out.Signal != 0 {
		limit = time.After(stalledWait)
	}
wait:
	for {
		select {
		case <-rl.done:
			break wait
		case <-asked:
			if limit == nil {
				limit = time.After(stalledWait)
			}
		case <-limit:
			return out, nil
		}
	}
	if out.Signal != 0 {
		return out, nil
	}
	if rl.unread {
		return cloudexec.Outcome{Signal: syscall.SIGPIPE, Code: 128 + int(syscall.SIGPIPE)}, nil
	}
	if out.Code == 0 {
		return out, nil
	}
	if status, url := rl.seen.upstream5xx(); status != "" && targetsGitHub(url, argv[1:], os.Getenv) {
		nl := ""
		if rl.last != '\n' {
			nl = "\n"
		}
		wrote := make(chan struct{})
		go func() {
			defer close(wrote)
			fmt.Fprintf(dst, "%sagent-fleet: GitHub answered %s (%s)\n", nl, status, watch.GitHubStatusHint)
		}()
		select {
		case <-wrote:
		case <-time.After(stalledWait):
		}
	}
	return out, nil
}

// relay copies gh's stderr to the caller's as it comes and shows every byte to the classifier.
// Its other fields are read only after done is closed.
type relay struct {
	src, dst *os.File
	seen     classifier
	last     byte
	// unread is set, and closed is closed, when the caller's side turned out to be closed (EPIPE).
	unread bool
	closed chan struct{}
	done   chan struct{}
}

// run copies until end of file or, once gh has exited (the read deadline), what the pipe holds at
// that moment. It does not wait for end of file then: something gh left running may hold the pipe,
// and even keep writing to it.
func (rl *relay) run() {
	defer close(rl.done)
	// Closed as soon as the caller's side is, so that gh's next write fails as it would have.
	defer rl.src.Close()
	buf := make([]byte, 32<<10)
	for {
		n, err := rl.src.Read(buf)
		if n > 0 && !rl.pass(buf[:n]) {
			return
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			break
		}
		if err != nil {
			return
		}
	}
	_ = rl.src.SetReadDeadline(time.Time{})
	conn, err := rl.src.SyscallConn()
	if err != nil {
		return
	}
	left := 0
	if err := conn.Control(func(fd uintptr) { left, _ = unix.IoctlGetInt(int(fd), unix.TIOCINQ) }); err != nil {
		return
	}
	for left > 0 {
		var n int
		var rerr error
		if err := conn.Read(func(fd uintptr) bool {
			n, rerr = syscall.Read(int(fd), buf[:min(left, len(buf))])
			return true // never wait
		}); err != nil {
			return
		}
		if rerr == syscall.EINTR {
			continue
		}
		if rerr != nil || n <= 0 || !rl.pass(buf[:n]) {
			return
		}
		left -= n
	}
}

// pass reports whether to go on. A write that fails for another reason than a closed reader (a
// full disk) loses the message and nothing else, as it does in gh.
func (rl *relay) pass(p []byte) bool {
	_, err := rl.dst.Write(p)
	if errors.Is(err, syscall.EPIPE) {
		rl.unread = true
		close(rl.closed)
		return false
	}
	rl.seen.Write(p)
	rl.last = p[len(p)-1]
	return true
}
