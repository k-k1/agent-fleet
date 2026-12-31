package opencode

import (
	"net"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// isolatedHome gives the test its own HOME and hides the image's pin list, so neither the
// machine's home nor its versions.json can decide the test.
func isolatedHome(t *testing.T) string {
	t.Helper()
	assertMonitorsEnded(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	oldPins := buildPinsPath
	buildPinsPath = filepath.Join(home, "no-versions.json")
	t.Cleanup(func() { buildPinsPath = oldPins })
	return home
}

// assertMonitorsEnded fails the test if an event monitor is still running once all cleanups
// registered after this call have run. A fixture calls it first, so it covers the whole test.
func assertMonitorsEnded(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		if n := eventMonitors.live.Load(); n != 0 {
			t.Errorf("%d event monitor(s) outlived the test: defer StopServeLoopsForTest()", n)
			StopServeLoopsForTest()
		}
	})
}

// stubTerminalSlots replaces terminalSlots for the test. The restore waits for the reconciles the
// code under test started in the background (goReconcile): they read terminalSlots, and restoring
// it under them is a data race. The same goes for the idle watchers (idleWatch) an earlier test's
// Supervisor armed: they poll terminalSlots on a timer, so they are ended before every write.
func stubTerminalSlots(t *testing.T, fn func() []session.Meta) {
	t.Helper()
	idleWatch.stop()
	old := terminalSlots
	terminalSlots = fn
	t.Cleanup(func() {
		reconcileInflight.Wait()
		restoreInflight.Wait()
		idleWatch.stop()
		terminalSlots = old
	})
}

// A Supervisor an earlier test armed leaves its zero-demand watcher polling terminalSlots; the next
// stubTerminalSlots must end it before writing the var, or -race reports the write against the
// watcher's read.
func TestStubbingTerminalSlotsEndsLeftoverIdleWatchers(t *testing.T) {
	prev := agents.IdleTickForTest(time.Millisecond)
	t.Cleanup(func() { idleWatch.stop(); agents.IdleTickForTest(prev) })
	t.Setenv(idleGraceEnv, "600")
	s := &Supervisor{}
	s.mu.Lock()
	s.armIdleWatchLocked()
	s.mu.Unlock()
	time.Sleep(20 * time.Millisecond) // several ticks: the watcher is reading terminalSlots
	t.Run("stub", func(t *testing.T) {
		stubTerminalSlots(t, func() []session.Meta { return nil })
		time.Sleep(20 * time.Millisecond)
	})
}

func freePortForTest(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
}

// seedAccount makes st the account reading that landed at at, for the card and for what is judged
// on it. The zero state is "never read".
func seedAccount(st oauthState, at time.Time) {
	oauthMu.Lock()
	oauthCache, oauthAt = st, at
	oauthMu.Unlock()
	dropHeldAccount()
	if st.known {
		holdAccount(st, startReading())
		heldMu.Lock()
		heldAt = at
		heldMu.Unlock()
	}
}
