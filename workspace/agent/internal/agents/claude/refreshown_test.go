package claude

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/procx"
)

// heldScript is a claude in the middle of its own refresh: the lock and the owner record, a child,
// then once "answered" is there the save and the release in the real one's order, and a model
// request a while later.
//
// A held stop ends the holder's children, with SIGTERM and then SIGKILL. Only the first child is
// there to be ended: the commands after it stand for work the real claude does in its own process.
// So a removal is repeated until the file is gone, and the shell keeps the request's time itself,
// read with builtins: an ended sleep neither brings the request on nor puts it off.
const heldScript = `cd "$CLAUDE_CONFIG_DIR"
set -- $(cat /proc/$$/stat)
mkdir .oauth_refresh.lock
echo "{\"pid\":$$,\"procStart\":\"${22}\"}" > .oauth_refresh.lock.owner
sleep 600 &
echo $! > child
echo $$ > pid
touch ready
while [ ! -e answered ]; do sleep 0.02; done
echo rotated > saved
while [ -e .oauth_refresh.lock.owner ]; do rm -f .oauth_refresh.lock.owner; done
while [ -e .oauth_refresh.lock ]; do rmdir .oauth_refresh.lock; done
read up _ < /proc/uptime
end=$((${up%.*}${up#*.} + 500))
while read up _ < /proc/uptime; [ ${up%.*}${up#*.} -lt $end ]; do sleep 0.05; done
: > called
exec sleep 60
`

func waitFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never appeared", filepath.Base(path))
		}
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

// runningProc names the process whose pid dir/file holds, with its start time. Call it while that
// process still runs: once it has ended, its pid may be another process's.
func runningProc(t *testing.T, dir, file string) refreshHolder {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	pi, ok := procx.Fresh()[pid]
	if !ok || pi.State == 'Z' {
		t.Fatalf("%s: process %d is not running", file, pid)
	}
	return refreshHolder{pid: pid, start: pi.StartTicks}
}

// waitEnded waits for p to be gone or a zombie.
func waitEnded(t *testing.T, p refreshHolder, msg string) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if pi, ok := procx.Fresh()[p.pid]; !ok || pi.StartTicks != p.start || pi.State == 'Z' {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(msg)
		}
	}
}

// A process that has taken over the pid does not count as the one that was waited for.
func TestWaitEndedWhenThePidIsTakenOver(t *testing.T) {
	waitEnded(t, refreshHolder{pid: os.Getpid(), start: selfStart(t) + 1}, "waited for another process with that pid")
}

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func ownerRecord(pid int, start uint64) string {
	return fmt.Sprintf(`{"pid":%d,"procStart":"%d"}`, pid, start)
}

func selfStart(t *testing.T) uint64 {
	t.Helper()
	b, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	pi, _ := procx.Parse(os.Getpid(), string(b))
	return pi.StartTicks
}

// startHeld starts the fake claude under KillAfterOwnRefresh and returns once it is ready.
func startHeld(t *testing.T, dir string) (cmd *exec.Cmd, cancel context.CancelFunc, held chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cmd = exec.CommandContext(ctx, "claude")
	held = make(chan struct{})
	KillAfterOwnRefresh(cmd, func() { close(held) })
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	waitFile(t, filepath.Join(dir, "ready"))
	return cmd, cancel, held
}

func isClosed(c chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func TestKillAfterOwnRefreshLetsTheLoginBeSavedAndNothingElse(t *testing.T) {
	dir, _ := refreshEnv(t, heldScript)
	cmd, cancel, held := startHeld(t, dir)
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	child := runningProc(t, dir, "child")
	cancel()
	select {
	case <-held:
	case <-time.After(20 * time.Second):
		t.Fatal("the kill did not wait for the process's own refresh")
	}
	waitEnded(t, child, "what the held process had started went on running")
	if isClosed(done) {
		t.Fatal("the process was killed before the token arrived")
	}
	touch(t, filepath.Join(dir, "answered"))
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the process was not killed after the refresh")
	}
	if !exists(filepath.Join(dir, "saved")) {
		t.Error("the process was killed before the rotated token was saved")
	}
	if exists(filepath.Join(dir, "called")) {
		t.Error("the process went on to the model after the refresh")
	}
}

// Only the process's own live refresh holds its kill. In each case "answered" never comes, so a
// kill that waited would fail the test.
func TestKillAfterOwnRefreshDoesNotWaitForAnyoneElse(t *testing.T) {
	for name, owner := range map[string]func(pid int) string{
		"no record":                    func(int) string { return "" },
		"another process":              func(int) string { return ownerRecord(os.Getpid(), selfStart(t)) },
		"a dead process with that pid": func(pid int) string { return ownerRecord(pid, 1) },
		"an unreadable record":         func(int) string { return "{" },
	} {
		t.Run(name, func(t *testing.T) {
			dir, lock := refreshEnv(t, heldScript)
			cmd, cancel, held := startHeld(t, dir)
			rec := owner(cmd.Process.Pid)
			if err := os.WriteFile(lock+".owner", []byte(rec), 0o644); err != nil {
				t.Fatal(err)
			}
			if rec == "" {
				if err := os.Remove(lock + ".owner"); err != nil {
					t.Fatal(err)
				}
			}
			cancelAndWait(t, cancel, cmd)
			if isClosed(held) {
				t.Error("the kill waited")
			}
		})
	}
}

func TestKillAfterOwnRefreshIsCapped(t *testing.T) {
	const limit = 300 * time.Millisecond
	dir, _ := refreshEnv(t, heldScript)
	setVar(t, &ownRefreshCap, limit)
	cmd, cancel, held := startHeld(t, dir)
	if took := cancelAndWait(t, cancel, cmd); took < limit {
		t.Errorf("killed after %v, before the %v cap", took, limit)
	}
	if !isClosed(held) {
		t.Error("the caller was not told that the kill waits")
	}
}

// A config dir that does not answer neither delays a stop for long nor takes a watcher per stop.
func TestKillAfterOwnRefreshWhenTheLockCannotBeRead(t *testing.T) {
	dir, _ := refreshEnv(t, heldScript)
	slots := make(chan struct{}, 1)
	setVar(t, &ownRefreshWatchers, slots)
	stuck := make(chan struct{})
	var watching atomic.Int32
	setVar(t, &readRefreshHolder, func() (refreshHolder, bool) { watching.Add(1); <-stuck; return refreshHolder{}, false })
	t.Cleanup(func() { close(stuck); slots <- struct{}{} }) // the watcher has let go
	for range 2 {
		for _, f := range []string{"ready", ".oauth_refresh.lock.owner", ".oauth_refresh.lock"} {
			_ = os.Remove(filepath.Join(dir, f))
		}
		cmd, cancel, held := startHeld(t, dir)
		cancelAndWait(t, cancel, cmd)
		if isClosed(held) {
			t.Error("the kill waited for a refresh nobody could see")
		}
	}
	if n := watching.Load(); n != 1 {
		t.Errorf("%d watchers are stuck on the config dir, want the 1 there is room for", n)
	}
}

func TestEndPaneAfterRefresh(t *testing.T) {
	dir, lock := refreshEnv(t, heldScript)
	// The release is seen most of a second late on purpose, so that sweeps of the children fall
	// between it and the kill, as they can on a loaded host.
	setVar(t, &ownRefreshPoll, 10*childSweep)
	// A failure can leave a call running, which has to be over before the poll is put back.
	// Cleanups run last first: after those that kill the fake claudes, before that restore.
	// "answered" lets go of a claude they miss, the one under the pane's shell.
	var calls sync.WaitGroup
	t.Cleanup(func() {
		_ = os.WriteFile(filepath.Join(dir, "answered"), nil, 0o644)
		calls.Wait()
	})
	asked := 0
	end := func(root int) chan bool {
		done := make(chan bool, 1)
		calls.Go(func() {
			done <- EndPaneAfterRefresh(func() []int { asked++; return []int{root} }, time.Minute)
		})
		return done
	}
	want := func(done chan bool, ended bool, what string) {
		t.Helper()
		select {
		case got := <-done:
			if got != ended {
				t.Errorf("%s: ended = %v, want %v", what, got, ended)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: still waiting", what)
		}
	}
	waits := func(done chan bool) {
		t.Helper()
		select {
		case <-done:
			t.Fatal("did not wait for the pane's own claude")
		case <-time.After(300 * time.Millisecond):
		}
	}
	want(end(os.Getpid()), false, "no refresh at all")
	if asked != 0 {
		t.Error("the panes were asked for with no refresh in flight")
	}

	// The pane's claude dies without letting go of the lock.
	cmd, _, _ := startHeld(t, dir)
	want(end(1<<30), false, "a claude outside the panes")
	dying := end(cmd.Process.Pid)
	waits(dying)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	want(dying, false, "a dead claude")
	if !exists(lock) {
		t.Fatal("the lock went away: the case proved nothing")
	}

	// One under a shell that would record its end.
	for _, f := range []string{"ready", ".oauth_refresh.lock.owner", ".oauth_refresh.lock"} {
		_ = os.Remove(filepath.Join(dir, f))
	}
	pane := exec.Command("sh", "-c", `claude; touch "$CLAUDE_CONFIG_DIR/recorded"`)
	if err := pane.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pane.Process.Kill() })
	waitFile(t, filepath.Join(dir, "ready"))
	claude := runningProc(t, dir, "pid")
	done := end(pane.Process.Pid)
	waits(done)
	touch(t, filepath.Join(dir, "answered"))
	want(done, true, "the pane's claude")
	_ = pane.Wait()
	// The shell's end says nothing about the claude under it.
	waitEnded(t, claude, "the pane's claude went on running")
	for _, c := range []struct {
		file string
		want bool
		what string
	}{
		{"saved", true, "the rotated token was saved"},
		{"called", false, "the claude went on to the model"},
		{"recorded", false, "the pane's shell recorded a crash"},
	} {
		if exists(filepath.Join(dir, c.file)) != c.want {
			t.Errorf("%s: %v, want %v", c.what, !c.want, c.want)
		}
	}
}

func TestPaneChain(t *testing.T) {
	const shell, main, tool, nested = 1 << 29, 1<<29 + 1, 1<<29 + 2, 1<<29 + 3
	tab := map[int]procInfo{
		shell:  {PPID: 1, Comm: "bash"},
		main:   {PPID: shell, Comm: "claude"},
		tool:   {PPID: main, Comm: "bash"},
		nested: {PPID: tool, Comm: "claude"},
	}
	for _, tc := range []struct {
		name  string
		pid   int
		panes []int
		want  []int
	}{
		{"the pane's claude", main, []int{shell}, []int{shell, main}},
		{"a claude that is the pane itself", main, []int{main}, []int{main}},
		{"one of several panes", main, []int{7, shell}, []int{shell, main}},
		{"another pane", main, []int{7}, nil},
		{"no panes", main, nil, nil},
		{"a claude started by the pane's claude", nested, []int{shell}, nil},
	} {
		if got := paneChain(tc.pid, tc.panes, tab); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
