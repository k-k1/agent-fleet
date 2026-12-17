package ghrun

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// The test binary re-executes itself as `workspace-agent gh-run`, so a signal sent to the wrapper
// is a signal to a real process.
func init() {
	if os.Getenv("AF_GHRUN_HELPER") == "1" {
		_ = os.Unsetenv("AF_GHRUN_HELPER")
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

// Every byte is in the caller's file when gh-run has exited, not some time later.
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
	b, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(lines) != 20002 || lines[19999] != "line 19999" || !strings.HasPrefix(lines[20001], "agent-fleet: ") {
		t.Fatalf("%d lines, last %q", len(lines), lines[len(lines)-1])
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
	cmd := ghRun(t, `echo $$ >"$DIR/pid.tmp"; mv "$DIR/pid.tmp" "$DIR/pid"; echo x >&2; exec sleep 60`)
	tmp := t.TempDir()
	cmd.Env = append(cmd.Env, "TMPDIR="+tmp)
	start(t, cmd)
	pidFile := filepath.Join(dirOf(cmd), "pid")
	waitFor(t, "gh", func() bool { return exists(pidFile) })
	b, _ := os.ReadFile(pidFile)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	_ = cmd.Process.Kill()
	finish(t, cmd)
	waitFor(t, "gh to die", func() bool {
		st, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		return err != nil || strings.Contains(string(st), ") Z ")
	})
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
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

// Descriptors reach gh as the caller set them: a closed stdout, and an open one above 2
// (`--body-file <(…)`).
func TestDescriptorsReachGh(t *testing.T) {
	inner := ghRun(t, `echo to-stdout; cat <&5 >"$DIR/five"; echo "`+serverError+`" >&2; exit 1`)
	sh := append([]string{"-c", `exec "$@" 1>&- 5<"$DIR/in"`, "sh"}, inner.Args...)
	cmd := exec.Command("bash", sh...)
	cmd.Env = inner.Env
	if err := os.WriteFile(filepath.Join(dirOf(cmd), "in"), []byte("body"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	start(t, cmd)
	ws := finish(t, cmd)
	five, _ := os.ReadFile(filepath.Join(dirOf(cmd), "five"))
	if ws.ExitStatus() != 1 || string(five) != "body" || !strings.Contains(stderr.String(), watch.GitHubStatusHint) {
		t.Errorf("status %v, fd 5 %q, stderr %q", ws, five, stderr.String())
	}
}

// Nobody reading stderr does not take gh down before it has finished its work.
func TestClosedStderrReaderKeepsGhsStatus(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := ghRun(t, `echo one >&2; sleep 0.1; : >"$DIR/done"; exit 3`)
	cmd.Stderr = w
	r.Close()
	start(t, cmd)
	w.Close()
	if ws := finish(t, cmd); ws.ExitStatus() != 3 || !exists(filepath.Join(dirOf(cmd), "done")) {
		t.Errorf("status %v (signaled %v)", ws, ws.Signaled())
	}
}

// A signal ends the call even when the caller has stopped reading a full stderr.
func TestSignalEndsTheCallWhenStderrIsStalled(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	cmd := ghRun(t, `: >"$DIR/up"; exec yes >&2`)
	cmd.Stderr = w
	start(t, cmd)
	w.Close()
	waitFor(t, "gh", func() bool { return exists(filepath.Join(dirOf(cmd), "up")) })
	time.Sleep(200 * time.Millisecond)
	_ = cmd.Process.Signal(syscall.SIGTERM)
	if ws := finish(t, cmd); !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Errorf("status %v", ws)
	}
}

func TestMissingGhFails(t *testing.T) {
	cmd := ghRun(t, "")
	cmd.Args[1] = "/nonexistent/gh"
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	start(t, cmd)
	if ws := finish(t, cmd); ws.ExitStatus() != 126 || stderr.Len() == 0 {
		t.Errorf("status %v, stderr %q", ws, stderr.String())
	}
}

// What is still in the pipe when gh exits reaches a caller that reads late.
func TestLateReaderGetsWhatGhLeftInThePipe(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	// More than the caller's 64 KiB pipe and one relay buffer, less than those and gh's own pipe.
	const size = 130_000
	cmd := ghRun(t, `head -c `+strconv.Itoa(size)+` /dev/zero >&2; : >"$DIR/done"`)
	cmd.Stderr = w
	start(t, cmd)
	w.Close()
	waitFor(t, "gh to finish writing", func() bool { return exists(filepath.Join(dirOf(cmd), "done")) })
	time.Sleep(200 * time.Millisecond)
	n, err := io.Copy(io.Discard, r)
	if err != nil || n != size {
		t.Errorf("read %d bytes (%v), want %d", n, err, size)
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

// A stop request to the wrapper alone stops gh as well.
func TestStopAndContinueReachGh(t *testing.T) {
	cmd := ghRun(t, `echo $$ >"$DIR/pid.tmp"; mv "$DIR/pid.tmp" "$DIR/pid"; while [ ! -e "$DIR/go" ]; do sleep 0.02; done; exit 5`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	start(t, cmd)
	waitFor(t, "gh", func() bool { return exists(filepath.Join(dirOf(cmd), "pid")) })
	b, _ := os.ReadFile(filepath.Join(dirOf(cmd), "pid"))
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	_ = cmd.Process.Signal(syscall.SIGTSTP)
	waitFor(t, "both to stop", func() bool { return procState(pid) == "T" && procState(cmd.Process.Pid) == "T" })
	_ = os.WriteFile(filepath.Join(dirOf(cmd), "go"), nil, 0o600)
	_ = cmd.Process.Signal(syscall.SIGCONT)
	if ws := finish(t, cmd); ws.ExitStatus() != 5 {
		t.Errorf("status %v", ws)
	}
}
