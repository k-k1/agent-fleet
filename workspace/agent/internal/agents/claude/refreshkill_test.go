package claude

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	dir, lock := refreshEnv(t, refreshingScript("sleep 1", `{"loggedIn":true,"email":"a@example.com"}`))
	mkLock(t, lock, time.Now())
	setVar(t, &statusExecCeiling, 300*time.Millisecond)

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
			tc.setup(t, dir, lock)

			ctx, cancel := context.WithCancel(context.Background())
			cmd := exec.CommandContext(ctx, "claude")
			KillAfterRefresh(cmd)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			cancel()
			err := cmd.Wait()
			took := time.Since(start)
			if err == nil {
				t.Fatal("the hung process was not killed")
			}
			if took < tc.min || took > 30*time.Second {
				t.Errorf("killed after %v, want at least %v and no long wait", took, tc.min)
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
	setVar(t, &bundledProbeTimeout, 300*time.Millisecond)
	resetBundled := func() {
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
	resetBundled()
	t.Cleanup(resetBundled)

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
