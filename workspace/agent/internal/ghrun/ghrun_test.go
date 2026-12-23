package ghrun

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// The test binary re-executes itself as `workspace-agent gh-run`, so a signal sent to the wrapper
// is a signal to a real process.
func init() {
	if os.Getenv("AF_GHRUN_HELPER") == "1" {
		_ = os.Unsetenv("AF_GHRUN_HELPER")
		if os.Getenv("AF_GHRUN_EARLY_TERM") == "1" {
			beforeSupervise = func() {
				_ = syscall.Kill(syscall.Getpid(), syscall.SIGTERM)
				time.Sleep(200 * time.Millisecond)
			}
		}
		Run(os.Args[1:])
	}
}

const serverError = "HTTP 503: Service Unavailable (https://api.github.com/graphql)"

// ghRun prepares gh-run on a stand-in gh: a shell script that sees the gh arguments.
func ghRun(t *testing.T, script string, args ...string) *exec.Cmd {
	t.Helper()
	gh := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(gh, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, append([]string{gh}, args...)...)
	cmd.Env = []string{"AF_GHRUN_HELPER=1", "PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "DIR=" + t.TempDir()}
	return cmd
}

func dirOf(cmd *exec.Cmd) string {
	for _, e := range cmd.Env {
		if d, ok := strings.CutPrefix(e, "DIR="); ok {
			return d
		}
	}
	return ""
}

// finish waits with a bound and returns the wait status.
func finish(t *testing.T, cmd *exec.Cmd) syscall.WaitStatus {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var ee *exec.ExitError
		if err != nil && !errors.As(err, &ee) {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("gh-run did not end")
	}
	return cmd.ProcessState.Sys().(syscall.WaitStatus)
}

func start(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestHintFollowsAFailed5xxOnly(t *testing.T) {
	hint := "agent-fleet: GitHub answered 503 (" + watch.GitHubStatusHint + ")\n"
	for name, c := range map[string]struct {
		stderr string
		code   int
		args   []string
		want   string
	}{
		"5xx":               {serverError + "\n", 1, []string{"pr", "view"}, serverError + "\n" + hint},
		"5xx, no newline":   {serverError, 1, []string{"pr", "view"}, serverError + "\n" + hint},
		"5xx, another code": {"gh: HTTP 503\n", 4, []string{"api", "user"}, "gh: HTTP 503\n" + hint},
		"success":           {serverError + "\n", 0, []string{"pr", "view"}, serverError + "\n"},
		"4xx":               {"gh: Not Found (HTTP 404)\n", 1, []string{"api", "x"}, "gh: Not Found (HTTP 404)\n"},
		"silent failure":    {"", 8, []string{"pr", "checks"}, ""},
		"another host":      {"gh: HTTP 503\n", 1, []string{"api", "--hostname", "ghe.example.com", "x"}, "gh: HTTP 503\n"},
	} {
		cmd := ghRun(t, `printf 'out %s\n' "$*"; printf %s "$MSG" >&2; exit "$CODE"`, c.args...)
		cmd.Env = append(cmd.Env, "MSG="+c.stderr, "CODE="+strconv.Itoa(c.code))
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		start(t, cmd)
		if ws := finish(t, cmd); ws.ExitStatus() != c.code {
			t.Errorf("%s: exit %d, want %d", name, ws.ExitStatus(), c.code)
		}
		if want := "out " + strings.Join(c.args, " ") + "\n"; stdout.String() != want {
			t.Errorf("%s: stdout %q, want %q", name, stdout.String(), want)
		}
		if stderr.String() != c.want {
			t.Errorf("%s: stderr %q, want %q", name, stderr.String(), c.want)
		}
	}
}

// Every byte is in the caller's file, in order, when gh-run has exited, not some time later.
func TestStderrIsCompleteAtExit(t *testing.T) {
	cmd := ghRun(t, `i=0; while [ $i -lt 20000 ]; do echo "line $i"; i=$((i+1)); done >&2; echo "`+serverError+`" >&2; exit 1`)
	path := filepath.Join(t.TempDir(), "err")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cmd.Stderr = f
	start(t, cmd)
	finish(t, cmd)
	var want bytes.Buffer
	for i := range 20000 {
		fmt.Fprintf(&want, "line %d\n", i)
	}
	fmt.Fprintf(&want, "%s\nagent-fleet: GitHub answered 503 (%s)\n", serverError, watch.GitHubStatusHint)
	if b, _ := os.ReadFile(path); !bytes.Equal(b, want.Bytes()) {
		t.Fatalf("%d bytes, want %d; end %q", len(b), want.Len(), b[max(0, len(b)-300):])
	}
}

// stderr passes as gh writes it, not at the end.
func TestStderrStreams(t *testing.T) {
	cmd := ghRun(t, `echo progress >&2; while [ ! -e "$DIR/go" ]; do sleep 0.02; done`)
	r, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	start(t, cmd)
	got := make(chan string, 1)
	go func() {
		b := make([]byte, 64)
		n, _ := r.Read(b)
		got <- string(b[:n])
	}()
	select {
	case s := <-got:
		if s != "progress\n" {
			t.Errorf("read %q", s)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("nothing arrived while gh ran")
	}
	_ = os.WriteFile(filepath.Join(dirOf(cmd), "go"), nil, 0o600)
	finish(t, cmd)
}

func TestSignalToTheWrapperReachesGh(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGUSR1} {
		cmd := ghRun(t, `trap 'echo got >&2; exit 7' TERM INT HUP USR1; : >"$DIR/up"; while :; do sleep 0.02; done`)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		start(t, cmd)
		waitFor(t, "gh", func() bool { return exists(filepath.Join(dirOf(cmd), "up")) })
		_ = cmd.Process.Signal(sig)
		if ws := finish(t, cmd); ws.ExitStatus() != 7 || stderr.String() != "got\n" {
			t.Errorf("%v: status %v, stderr %q", sig, ws, stderr.String())
		}
	}
}

// A signal that comes before gh was started is not lost: gh never gets to work.
func TestSignalBeforeGhStarted(t *testing.T) {
	cmd := ghRun(t, `sleep 1; : >"$DIR/worked"`)
	cmd.Env = append(cmd.Env, "AF_GHRUN_EARLY_TERM=1")
	start(t, cmd)
	ws := finish(t, cmd)
	if !ws.Signaled() || ws.Signal() != syscall.SIGTERM || exists(filepath.Join(dirOf(cmd), "worked")) {
		t.Errorf("status %v (signaled %v)", ws, ws.Signaled())
	}
}

// Ctrl-C reaches the whole group; gh's own answer to it is what the caller sees.
func TestGroupInterruptKeepsGhsStatus(t *testing.T) {
	for name, c := range map[string]struct {
		script string
		ok     func(syscall.WaitStatus) bool
	}{
		"handled": {`trap 'exit 2' INT; : >"$DIR/up"; while :; do sleep 0.02; done`,
			func(ws syscall.WaitStatus) bool { return ws.ExitStatus() == 2 }},
		"default": {`: >"$DIR/up"; exec sleep 60`,
			func(ws syscall.WaitStatus) bool { return ws.Signaled() && ws.Signal() == syscall.SIGINT }},
	} {
		cmd := ghRun(t, c.script)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		start(t, cmd)
		waitFor(t, "gh", func() bool { return exists(filepath.Join(dirOf(cmd), "up")) })
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
		if ws := finish(t, cmd); !c.ok(ws) {
			t.Errorf("%s: status %v (signaled %v)", name, ws, ws.Signaled())
		}
	}
}

func TestKilledWrapperTakesGhAndLeavesNoFile(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		cmd := ghRun(t, `trap '' TERM HUP; echo $$ >"$DIR/pid.tmp"; mv "$DIR/pid.tmp" "$DIR/pid"; echo x >&2; exec sleep 60`)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		tmp := t.TempDir()
		cmd.Env = append(cmd.Env, "TMPDIR="+tmp)
		start(t, cmd)
		pid := ghPid(t, cmd)
		if stopped {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGSTOP)
			waitFor(t, "both to stop", func() bool { return procState(pid) == "T" && procState(cmd.Process.Pid) == "T" })
		}
		_ = cmd.Process.Kill()
		finish(t, cmd)
		waitFor(t, "gh to die", func() bool { st := procState(pid); return st == "" || st == "Z" })
		if left, _ := os.ReadDir(tmp); len(left) != 0 {
			t.Errorf("left behind: %v", left)
		}
	}
}

// ghPid waits for the stand-in gh to write its process id.
func ghPid(t *testing.T, cmd *exec.Cmd) int {
	t.Helper()
	path := filepath.Join(dirOf(cmd), "pid")
	waitFor(t, "gh", func() bool { return exists(path) })
	b, _ := os.ReadFile(path)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// A process gh leaves running may keep its stderr; the caller does not wait for it.
func TestLeftoverProcessDoesNotHoldTheCaller(t *testing.T) {
	cmd := ghRun(t, `sleep 60 & echo $! >"$DIR/bg"; echo "`+serverError+`" >&2; exit 1`)
	path := filepath.Join(t.TempDir(), "err")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cmd.Stderr = f
	start(t, cmd)
	ws := finish(t, cmd)
	if b, err := os.ReadFile(filepath.Join(dirOf(cmd), "bg")); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	b, _ := os.ReadFile(path)
	if ws.ExitStatus() != 1 || strings.Count(string(b), "\n") != 2 {
		t.Errorf("status %v, stderr %q", ws, b)
	}
}

// A leftover that keeps writing does not hold the caller either, nor hide gh's own last words.
func TestLeftoverWriterDoesNotHoldTheCaller(t *testing.T) {
	for range 5 {
		cmd := ghRun(t, `echo "`+serverError+`" >&2; yes >&2 & exit 7`)
		f, err := os.Create(filepath.Join(t.TempDir(), "err"))
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stderr = f
		began := time.Now()
		start(t, cmd)
		ws := finish(t, cmd)
		f.Close()
		b, _ := os.ReadFile(f.Name())
		if ws.ExitStatus() != 7 || !strings.HasPrefix(string(b), serverError+"\n") {
			t.Errorf("status %v, stderr starts %q", ws, b[:min(len(b), 100)])
		}
		if d := time.Since(began); d > 10*time.Second {
			t.Errorf("took %v", d)
		}
	}
}

// Descriptors reach gh as the caller set them: its stdin, a closed stdout (which Go, and so gh
// itself, opens as /dev/null) and an open one above 2 (`--body-file <(…)`).
func TestDescriptorsReachGh(t *testing.T) {
	inner := ghRun(t, `in=$(readlink /proc/$$/fd/0); out=$(readlink /proc/$$/fd/1); printf "%s\\n" "$in" "$out" >"$DIR/fds"; cat <&5 >"$DIR/five"; echo "`+serverError+`" >&2; exit 1`)
	dir := dirOf(inner)
	cmd := exec.Command("bash", append([]string{"-c", `exec "$@" <"$DIR/stdin" 1>&- 5<"$DIR/in"`, "sh"}, inner.Args...)...)
	cmd.Env = inner.Env
	for name, body := range map[string]string{"stdin": "", "in": "body"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	start(t, cmd)
	ws := finish(t, cmd)
	five, _ := os.ReadFile(filepath.Join(dir, "five"))
	if ws.ExitStatus() != 1 || string(five) != "body" || !strings.Contains(stderr.String(), watch.GitHubStatusHint) {
		t.Errorf("status %v, fd 5 %q, stderr %q", ws, five, stderr.String())
	}
	if fds, _ := os.ReadFile(filepath.Join(dir, "fds")); string(fds) != filepath.Join(dir, "stdin")+"\n/dev/null\n" {
		t.Errorf("gh's stdin and stdout are %q", fds)
	}
}

// O_NONBLOCK belongs to the open file the caller shares with gh, so it stays as it was.
func TestNonblockOfTheCallersDescriptorsIsKept(t *testing.T) {
	for _, flag := range []int{0, unix.O_NONBLOCK} {
		cmd := ghRun(t, `echo out; echo err >&2`)
		var files []*os.File
		for range 2 {
			var p [2]int
			if err := unix.Pipe2(p[:], unix.O_CLOEXEC|flag); err != nil {
				t.Fatal(err)
			}
			r, w := os.NewFile(uintptr(p[0]), "r"), os.NewFile(uintptr(p[1]), "w")
			defer r.Close()
			defer w.Close()
			files = append(files, w)
		}
		cmd.Stdout, cmd.Stderr = files[0], files[1]
		start(t, cmd)
		if ws := finish(t, cmd); ws.ExitStatus() != 0 {
			t.Errorf("status %v", ws)
		}
		for i, f := range files {
			if got, err := unix.FcntlInt(f.Fd(), unix.F_GETFL, 0); err != nil || got&unix.O_NONBLOCK != flag {
				t.Errorf("fd %d: O_NONBLOCK %#x (%v), want %#x", i+1, got&unix.O_NONBLOCK, err, flag)
			}
		}
	}
}

// With nobody reading stderr the call ends by SIGPIPE, as gh itself does, whether the reader was
// gone before gh started or left while it ran.
func TestClosedStderrReaderIsSIGPIPE(t *testing.T) {
	for _, before := range []bool{true, false} {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd := ghRun(t, `: >"$DIR/up"; while [ ! -e "$DIR/go" ]; do sleep 0.02; done; echo one >&2; : >"$DIR/after"; exec sleep 60`)
		cmd.Stderr = w
		if before {
			r.Close()
		}
		start(t, cmd)
		w.Close()
		waitFor(t, "gh", func() bool { return exists(filepath.Join(dirOf(cmd), "up")) })
		r.Close()
		_ = os.WriteFile(filepath.Join(dirOf(cmd), "go"), nil, 0o600)
		if ws := finish(t, cmd); !ws.Signaled() || ws.Signal() != syscall.SIGPIPE {
			t.Errorf("gone before the start %v: status %v (signaled %v)", before, ws, ws.Signaled())
		}
		// Without a reader from the start, gh itself is what ends, at that write.
		if before && exists(filepath.Join(dirOf(cmd), "after")) {
			t.Error("gh went on after a write nobody could read")
		}
	}
}

// filledPipe is a small pipe with room left for `room` bytes and nobody reading.
func filledPipe(t *testing.T, room int) (r, w *os.File, held int) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	size, err := unix.FcntlInt(w.Fd(), unix.F_SETPIPE_SZ, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(bytes.Repeat([]byte{'.'}, size-room)); err != nil {
		t.Fatal(err)
	}
	return r, w, size - room
}

// A signal ends the call even when nobody empties a full stderr, whether gh dies of it or handles
// it and exits.
func TestSignalEndsTheCallWhenStderrIsStalled(t *testing.T) {
	for name, c := range map[string]struct {
		script string
		sig    syscall.Signal
		ok     func(syscall.WaitStatus) bool
	}{
		"dies": {`echo x >&2; : >"$DIR/up"; exec sleep 60`, syscall.SIGTERM,
			func(ws syscall.WaitStatus) bool { return ws.Signaled() && ws.Signal() == syscall.SIGTERM }},
		"handles": {`trap 'exit 2' INT; echo x >&2; : >"$DIR/up"; while :; do sleep 0.02; done`, syscall.SIGINT,
			func(ws syscall.WaitStatus) bool { return ws.ExitStatus() == 2 }},
	} {
		_, w, _ := filledPipe(t, 0)
		cmd := ghRun(t, c.script)
		cmd.Stderr = w
		start(t, cmd)
		waitFor(t, "gh", func() bool { return exists(filepath.Join(dirOf(cmd), "up")) })
		_ = cmd.Process.Signal(c.sig)
		if ws := finish(t, cmd); !c.ok(ws) {
			t.Errorf("%s: status %v", name, ws)
		}
	}
}

// The same when gh has handled the group's Ctrl-C and exited before this process got to see it.
func TestGroupInterruptSeenLateEndsAStalledCall(t *testing.T) {
	for range 4 {
		_, w, _ := filledPipe(t, 0)
		cmd := ghRun(t, `trap 'exit 2' INT; echo x >&2; echo $$ >"$DIR/pid.tmp"; mv "$DIR/pid.tmp" "$DIR/pid"; while :; do sleep 0.02; done`)
		cmd.Stderr = w
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		start(t, cmd)
		pid := ghPid(t, cmd)
		_ = cmd.Process.Signal(syscall.SIGSTOP)
		waitFor(t, "the wrapper to stop", func() bool { return allThreadsStopped(cmd.Process.Pid) })
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
		waitFor(t, "gh to exit", func() bool { return procState(pid) == "Z" })
		_ = cmd.Process.Signal(syscall.SIGCONT)
		if ws := finish(t, cmd); ws.ExitStatus() != 2 {
			t.Errorf("status %v (signaled %v)", ws, ws.Signaled())
		}
	}
}

// The hint is dropped rather than waited for when only it does not fit.
func TestHintDoesNotHoldACallThatWouldHaveEnded(t *testing.T) {
	_, w, _ := filledPipe(t, len(serverError)+1)
	cmd := ghRun(t, `echo "`+serverError+`" >&2; exit 1`)
	cmd.Stderr = w
	start(t, cmd)
	if ws := finish(t, cmd); ws.ExitStatus() != 1 {
		t.Errorf("status %v", ws)
	}
}

// The shell's codes for a command that cannot be run.
func TestUnrunnableGh(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for gh, code := range map[string]int{
		filepath.Join(dir, "none"): 127, plain + "/gh": 127, "no-such-gh": 127, plain: 126,
	} {
		cmd := ghRun(t, "")
		cmd.Args[1] = gh
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		start(t, cmd)
		if ws := finish(t, cmd); ws.ExitStatus() != code || stderr.Len() == 0 {
			t.Errorf("%s: status %v, want %d, stderr %q", gh, ws, code, stderr.String())
		}
	}
}

// What is still in gh's pipe when it exits reaches a caller that reads late.
func TestLateReaderGetsWhatGhLeftInThePipe(t *testing.T) {
	r, w, held := filledPipe(t, 0)
	// The relay takes the first write and is stuck with it; the second stays in the pipe.
	cmd := ghRun(t, `echo $$ >"$DIR/pid.tmp"; mv "$DIR/pid.tmp" "$DIR/pid"; echo first >&2; sleep 0.2; echo second >&2`)
	cmd.Stderr = w
	start(t, cmd)
	w.Close()
	pid := ghPid(t, cmd)
	waitFor(t, "gh to exit", func() bool { st := procState(pid); return st == "" || st == "Z" })
	time.Sleep(50 * time.Millisecond)
	_ = r.SetReadDeadline(time.Now().Add(20 * time.Second))
	b, err := io.ReadAll(r)
	if err != nil || string(b[min(held, len(b)):]) != "first\nsecond\n" {
		t.Errorf("read %d bytes (%v), end %q", len(b), err, b[min(held, len(b)):])
	}
	if ws := finish(t, cmd); ws.ExitStatus() != 0 {
		t.Errorf("status %v", ws)
	}
}

func procState(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	return string(b[bytes.LastIndexByte(b, ')')+2:][:1])
}

// allThreadsStopped reports whether every thread of pid is stopped. /proc/<pid>/stat shows the
// first thread alone, and each of the others stops only when it is next scheduled: the one in
// wait4 can still reap a child that exits in that window, so the child is never seen as a zombie
// (measured under load: a thread still "R" while the first was "T").
func allThreadsStopped(pid int) bool {
	tasks, _ := filepath.Glob("/proc/" + strconv.Itoa(pid) + "/task/*")
	for _, task := range tasks {
		tid, err := strconv.Atoi(filepath.Base(task))
		if err != nil || procState(tid) != "T" {
			return false
		}
	}
	return len(tasks) > 0
}

// A stop request to the wrapper alone stops gh as well.
func TestStopAndContinueReachGh(t *testing.T) {
	cmd := ghRun(t, `echo $$ >"$DIR/pid.tmp"; mv "$DIR/pid.tmp" "$DIR/pid"; while [ ! -e "$DIR/go" ]; do sleep 0.02; done; exit 5`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	start(t, cmd)
	pid := ghPid(t, cmd)
	_ = cmd.Process.Signal(syscall.SIGTSTP)
	waitFor(t, "both to stop", func() bool { return procState(pid) == "T" && procState(cmd.Process.Pid) == "T" })
	_ = os.WriteFile(filepath.Join(dirOf(cmd), "go"), nil, 0o600)
	_ = cmd.Process.Signal(syscall.SIGCONT)
	if ws := finish(t, cmd); ws.ExitStatus() != 5 {
		t.Errorf("status %v", ws)
	}
}
