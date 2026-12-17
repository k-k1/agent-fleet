// Package ghrun runs the real gh for the PATH wrapper (workspace/gh-auth-wrapper.sh) and adds one
// stderr line when gh failed because GitHub answered with a 5xx: a `status` watch can wait for the
// recovery (ADR 0133). Nothing creates that watch by itself.
//
// Reading gh's stderr means staying its parent, so everything a caller could see of an exec'd gh
// has to be kept: signals, wait status, stdin, stdout and inherited descriptors (cloudexec does
// the process part), and every stderr byte in order and before this process exits.
package ghrun

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudexec"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// killedDrain bounds the wait for a stalled stderr reader once a signal ended gh: an exec'd gh
// would be gone at once, whoever was reading.
const killedDrain = time.Second

// Run is `workspace-agent gh-run <real gh> [args…]`. It does not return. When the supervision
// cannot be set up, gh is exec'd as the wrapper would have done.
func Run(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: workspace-agent gh-run <gh binary> [args…]")
		os.Exit(2)
	}
	out, err := supervise(args)
	if err != nil {
		err = syscall.Exec(args[0], args, os.Environ())
		fmt.Fprintf(os.Stderr, "gh: %v\n", err)
		os.Exit(126)
	}
	out.Exit()
}

func supervise(argv []string) (cloudexec.Outcome, error) {
	// Not os.Stderr: Go ends the process on EPIPE for descriptors 1 and 2, and gh must not be
	// taken down in the middle of a change because nobody reads its messages any more.
	fd, err := unix.FcntlInt(2, unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		return cloudexec.Outcome{}, err
	}
	dst := os.NewFile(uintptr(fd), "stderr")
	r, w, err := os.Pipe()
	if err != nil {
		return cloudexec.Outcome{}, err
	}
	rl := &relay{src: r, dst: dst, done: make(chan struct{})}
	go rl.run()

	out, err := cloudexec.Supervise(cloudexec.Supervision{
		Prog: argv[0], Argv: argv, Env: os.Environ(),
		CommandStderr: w, ForwardAll: true,
	})
	if err != nil {
		return out, err
	}
	// gh is gone and the signals are back to their defaults, so a stalled reader can still be
	// interrupted.
	_ = r.SetReadDeadline(time.Unix(1, 0))
	if out.Signal != 0 {
		select {
		case <-rl.done:
		case <-time.After(killedDrain):
		}
		return out, nil
	}
	<-rl.done
	if out.Code == 0 {
		return out, nil
	}
	if status, url := rl.seen.upstream5xx(); status != "" && targetsGitHub(url, argv[1:], os.Getenv) {
		nl := ""
		if rl.last != '\n' {
			nl = "\n"
		}
		fmt.Fprintf(dst, "%sagent-fleet: GitHub answered %s (%s)\n", nl, status, watch.GitHubStatusHint)
	}
	return out, nil
}

// relay copies gh's stderr to the caller's as it comes and shows every byte to the classifier.
type relay struct {
	src, dst *os.File
	seen     classifier
	last     byte
	done     chan struct{}
}

// run copies until end of file or, once gh has exited (the read deadline), until the pipe is
// empty. It does not wait for end of file then: something gh left running may hold the pipe.
func (rl *relay) run() {
	defer close(rl.done)
	// Closed as soon as the caller's side is: gh's next write then fails as it would have.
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
	for {
		var n int
		var rerr error
		if err := conn.Read(func(fd uintptr) bool {
			n, rerr = syscall.Read(int(fd), buf)
			return true // never wait: an empty pipe is the end
		}); err != nil {
			return
		}
		if rerr == syscall.EINTR {
			continue
		}
		if rerr != nil || n <= 0 || !rl.pass(buf[:n]) {
			return
		}
	}
}

func (rl *relay) pass(p []byte) bool {
	if _, err := rl.dst.Write(p); err != nil {
		return false
	}
	rl.seen.Write(p)
	rl.last = p[len(p)-1]
	return true
}
