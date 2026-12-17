package claude

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// refreshEnv gives the test its own config dir and a fake `claude` running script, which finds the
// config dir in $CLAUDE_CONFIG_DIR, and shrinks the polling to test speed.
func refreshEnv(t *testing.T, script string) (dir, lock string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "cfg")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	setVar(t, &refreshPoll, 5*time.Millisecond)
	return dir, filepath.Join(dir, ".oauth_refresh.lock")
}

func setVar[T any](t *testing.T, p *T, v T) {
	t.Helper()
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// refreshingScript is a claude that prints out, refreshes while wait runs, then saves and lets the
// lock go: the order measured on the real one. The test makes the lock itself, so a slow process start cannot lose to the deadline.
func refreshingScript(wait, out string) string {
	return `echo '` + out + `'
` + wait + `
echo rotated > "$CLAUDE_CONFIG_DIR/saved"
rmdir "$CLAUDE_CONFIG_DIR/.oauth_refresh.lock"
`
}

func mkLock(t *testing.T, path string, mtime time.Time) {
	t.Helper()
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func TestStatusProbeOutlivesItsDeadlineDuringARefresh(t *testing.T) {
	dir, lock := refreshEnv(t, refreshingScript("sleep 3", `{"loggedIn":true,"email":"a@example.com"}`))
	mkLock(t, lock, time.Now())
	setVar(t, &statusExecCeiling, 2*time.Second) // counts from before the process starts

	m := probeStatus()
	if _, err := os.Stat(filepath.Join(dir, "saved")); err != nil {
		t.Fatal("the probe was killed before the rotated token was saved")
	}
	// Once the lock is gone the process may finish or be killed, whichever comes first. Neither may
	// report a login that just renewed itself as signed out.
	if c, ok := m["connected"].(bool); ok && !c {
		t.Errorf("status = %v after a successful refresh", m)
	}
}

// Past its deadline or not, a probe that exits by itself has answered.
func TestOverrunStatusProbeCanStillReportSignedOut(t *testing.T) {
	_, lock := refreshEnv(t, "sleep 3\nexit 1\n")
	mkLock(t, lock, time.Now())
	setVar(t, &statusExecCeiling, 2*time.Second)
	if c, ok := probeStatus()["connected"].(bool); !ok || c {
		t.Error("an overrun probe that exited 1 was not read as signed out")
	}
}

func TestKilledStatusProbeKeepsThePreviousAnswer(t *testing.T) {
	refreshEnv(t, "exec sleep 60\n")
	setVar(t, &statusExecCeiling, 50*time.Millisecond)
	setVar(t, &statusBudget, 30*time.Second)
	setLast(map[string]any{"connected": true, "email": "a@example.com"}, false)
	t.Cleanup(func() { setLast(nil, false) })

	for range 2 { // the second reads what the first stored
		if m := Status(); m["email"] != "a@example.com" {
			t.Fatalf("status = %v after a killed probe, want the previous answer", m)
		}
	}
}

func TestLockWatch(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "lock")
	start := time.Now()
	mkLock(t, lock, start)
	touch := func(at time.Time) {
		if err := os.Chtimes(lock, at, at); err != nil {
			t.Fatal(err)
		}
	}
	// A clock an hour behind the lock's, so that only movement can tell.
	skew := time.Hour
	w := &lockWatch{path: lock, stale: refreshLockStale}
	for i := range 20 { // a heartbeat every 30 s, for far longer than refreshLockStale
		at := start.Add(time.Duration(i) * refreshLockStale / 2)
		touch(at.Add(skew))
		if !w.live(at) {
			t.Fatalf("a lock kept up for %v is not live", at.Sub(start))
		}
	}
	last := start.Add(19 * refreshLockStale / 2)
	if !w.live(last.Add(refreshLockStale - time.Second)) {
		t.Error("not live just inside the stale period")
	}
	if w.live(last.Add(refreshLockStale)) {
		t.Error("still live a stale period after the last heartbeat")
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if w.live(last) {
		t.Error("live with no lock there")
	}
}

// cancelAndWait cancels cmd's context and returns how long the process lived on. It never waits on
// the code under test alone: a process nobody kills is reported and cleaned up here.
func cancelAndWait(t *testing.T, cancel context.CancelFunc, cmd *exec.Cmd) time.Duration {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the hung process ended by itself")
		}
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
		}
		t.Fatal("the hung process was not killed")
	}
	return time.Since(start)
}

// The cap holds when the config dir itself does not answer, and probe after probe does not pile up
// watchers stuck on it.
func TestKillAfterRefreshCapHoldsWhenTheLocksCannotBeRead(t *testing.T) {
	const limit, slots = 200 * time.Millisecond, 3
	refreshEnv(t, "exec sleep 60\n")
	setVar(t, &refreshKillCap, limit)
	setVar(t, &refreshWatchers, make(chan struct{}, slots))
	var watching atomic.Int32
	stuck := make(chan struct{})
	setVar(t, &awaitRefresh, func(<-chan struct{}, time.Duration, time.Duration) { watching.Add(1); <-stuck })
	t.Cleanup(func() { close(stuck) })

	for range slots + 2 {
		ctx, cancel := context.WithCancel(context.Background())
		cmd := exec.CommandContext(ctx, "claude")
		KillAfterRefresh(cmd)
		if err := cmd.Start(); err != nil {
			cancel()
			t.Fatal(err)
		}
		if took := cancelAndWait(t, cancel, cmd); took < limit {
			t.Errorf("killed after %v, before the %v cap, with the locks unread", took, limit)
		}
	}
	if n := watching.Load(); n != slots {
		t.Errorf("%d watchers are stuck, want %d and no more", n, slots)
	}
}

func TestKillAfterRefreshKillsWhenNoRefreshIsLive(t *testing.T) {
	// Each case leaves the limits it is not about far away, so only its own rule can end the wait.
	const short, never = 400 * time.Millisecond, time.Hour
	for _, tc := range []struct {
		name       string
		setup      func(t *testing.T, dir, lock string)
		stale, cap time.Duration
		min        time.Duration
	}{
		{"no lock", func(*testing.T, string, string) {}, never, never, 0},
		{"a lock left behind long ago", func(t *testing.T, _, lock string) {
			mkLock(t, lock, time.Now().Add(-2*never))
		}, never, never, 0},
		{"a fresh lock nobody touches", func(t *testing.T, _, lock string) {
			mkLock(t, lock, time.Now())
		}, short, never, short / 2},
		{"a lock dated in the future", func(t *testing.T, _, lock string) {
			mkLock(t, lock, time.Now().Add(time.Hour))
		}, short, never, short},
		{"only the older versions' lock", func(t *testing.T, dir, _ string) {
			mkLock(t, dir+".lock", time.Now().Add(time.Hour))
		}, short, never, short},
		{"a lock kept up past the cap", func(t *testing.T, _, lock string) {
			mkLock(t, lock, time.Now())
			stop, done := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				for {
					select {
					case <-stop:
						return
					case <-time.After(20 * time.Millisecond):
						now := time.Now()
						_ = os.Chtimes(lock, now, now)
					}
				}
			}()
			t.Cleanup(func() { close(stop); <-done })
		}, never, short, short},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, lock := refreshEnv(t, "exec sleep 60\n")
			setVar(t, &refreshLockStale, tc.stale)
			setVar(t, &refreshKillCap, tc.cap)
			slots := make(chan struct{}, 1)
			setVar(t, &refreshWatchers, slots)
			tc.setup(t, dir, lock)

			ctx, cancel := context.WithCancel(context.Background())
			cmd := exec.CommandContext(ctx, "claude")
			KillAfterRefresh(cmd)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			if took := cancelAndWait(t, cancel, cmd); took < tc.min {
				t.Errorf("killed after %v, want at least %v", took, tc.min)
			}
			for deadline := time.Now().Add(10 * time.Second); len(slots) != 0; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the watcher kept its slot")
				}
			}
		})
	}
}

// The skills probe's caller is a person opening the picker: it must not sit out the refresh, and
// the process it leaves behind must be neither killed nor started twice.
func TestBundledSkillsReturnsOnTimeWhileItsProbeRefreshes(t *testing.T) {
	dir, lock := refreshEnv(t, `echo run >> "$CLAUDE_CONFIG_DIR/runs"
`+refreshingScript(`while [ ! -e "$CLAUDE_CONFIG_DIR/answered" ]; do sleep 0.05; done`, `{"type":"system","subtype":"init","skills":["dataviz"]}`))
	mkLock(t, lock, time.Now())
	setVar(t, &bundledProbeTimeout, time.Second) // counts from before the process starts
	resetBundled(t)

	// The refresh ends only after both calls have returned; the second joins the first's probe.
	for range 2 {
		if got := BundledSkills(); got != nil {
			t.Errorf("skills = %v during the refresh, want nil at the caller's deadline", got)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "answered"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	var got []string
	for deadline := time.Now().Add(20 * time.Second); got == nil && time.Now().Before(deadline); {
		got = BundledSkills()
	}
	if strings.Join(got, ",") != "dataviz" {
		t.Errorf("after the refresh: skills = %v, want the overrun probe's answer", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "saved")); err != nil {
		t.Error("the probe was killed before the rotated token was saved")
	}
	runs, _ := os.ReadFile(filepath.Join(dir, "runs"))
	if n := strings.Count(string(runs), "run"); n != 1 {
		t.Errorf("%d probes ran, want 1", n)
	}
}

// resetBundled empties the cache now and when the test ends, once no probe is in flight.
func resetBundled(t *testing.T) {
	t.Helper()
	reset := func() {
		bundled.mu.Lock()
		run := bundled.out
		bundled.mu.Unlock()
		if run != nil {
			<-run.done
		}
		bundled.mu.Lock()
		bundled.key, bundled.names = "", nil
		bundled.mu.Unlock()
	}
	reset()
	t.Cleanup(reset)
}

// A caller that joins a probe of the binary an update has replaced gets the new one's answer,
// whatever became of the old probe.
func TestBundledSkillsAfterAnUpdateMidProbe(t *testing.T) {
	for name, names := range map[string][]string{"old probe answered": {"old"}, "old probe failed": nil} {
		t.Run(name, func(t *testing.T) {
			refreshEnv(t, `echo '{"type":"system","subtype":"init","skills":["new"]}'
`)
			resetBundled(t)
			old := &bundledRun{key: "the replaced binary", done: make(chan struct{}), names: names}
			setOut := func(r *bundledRun) {
				bundled.mu.Lock()
				bundled.out = r
				bundled.mu.Unlock()
			}
			setOut(old)

			got := make(chan []string, 1)
			go func() { got <- BundledSkills() }()
			select {
			case old.done <- struct{}{}: // only a caller waiting on the old probe can take this
			case <-time.After(10 * time.Second):
				setOut(nil)
				t.Fatal("the caller did not join the probe in flight")
			}
			setOut(nil)
			close(old.done)
			if g := strings.Join(<-got, ","); g != "new" {
				t.Errorf("skills = %q, want the new binary's", g)
			}
		})
	}
}

// What reaches the pipe around the kill is still read, but a child that keeps the pipe open must
// not keep the probe in flight.
func TestBundledProbeDrainsItsPipeAfterTheKillButNotForever(t *testing.T) {
	const printed = `echo '{"type":"system","subtype":"init","skills":["dataviz"]}'`
	for _, tc := range []struct {
		name, child string
		drain       time.Duration
		want        string
	}{
		// The child writes only once the CLI is dead, so only the drain can pick it up; it ends
		// then, so the drain is not waited out. (A killed CLI is a zombie here, with no cmdline.)
		{"output behind the kill", `while [ -n "$(tr -d '\000' < /proc/$$/cmdline)" ]; do sleep 0.02; done; ` + printed, time.Minute, "dataviz"},
		{"a child that stays", "exec sleep 60", 50 * time.Millisecond, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setVar(t, &bundledDrain, tc.drain)
			// Longer deadlines until the child is seen to run: a kill before that proves nothing.
			for timeout := 500 * time.Millisecond; ; timeout *= 2 {
				dir, _ := refreshEnv(t, "{ touch \"$CLAUDE_CONFIG_DIR/child\"; "+tc.child+"; } &\nexec sleep 60\n")
				setVar(t, &bundledProbeTimeout, timeout)
				start := time.Now()
				names, ok := probeBundledSkills()
				took := time.Since(start)
				if _, err := os.Stat(filepath.Join(dir, "child")); err != nil {
					if timeout > 10*time.Second {
						t.Fatal("the fake claude never got to start its child")
					}
					continue
				}
				if got := strings.Join(names, ","); got != tc.want || ok != (tc.want != "") {
					t.Errorf("skills = %q, %v, want %q", got, ok, tc.want)
				}
				if took > 45*time.Second {
					t.Errorf("the probe ended after %v", took)
				}
				return
			}
		})
	}
}
