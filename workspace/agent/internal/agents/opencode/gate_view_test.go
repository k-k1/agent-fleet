package opencode

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
)

// Under a restriction the connection gate and the pin are judged on one reading: a direct key
// deleted after the gate counted it must not start a serve whose pin was built without it. The
// control starts the same serve when nothing moves, so the refusal is the deletion and not the fake.
func TestSharedServeIsNotSpawnedWhenTheCountedKeyIsDeletedAfterTheGate(t *testing.T) {
	for name, deleted := range map[string]bool{"key deleted after the gate": true, "control: nothing moves": false} {
		t.Run(name, func(t *testing.T) {
			isolatedHome(t)
			t.Setenv("AF_SECRET_KEY", "")
			_ = newFakeDaemon(t)
			useMajor(t, 2)
			stubUsagePref(t, UsageOwn)
			t.Setenv(standaloneEnv, "")
			t.Setenv("AF_OPENCODE_SERVE_DISABLE", "")
			storeKeys(t, map[string]string{"ANTHROPIC_API_KEY": "a"})
			useIsolationPolicy(t, anthropicOnly)
			if deleted {
				serveBeforeView = func() { storeKeys(t, nil) }
				t.Cleanup(func() { serveBeforeView = nil })
			}

			env, err := startServeForEnv(t)
			if !deleted {
				if errors.Is(err, ErrNotConnected) || env == "" {
					t.Fatalf("control: Ensure = %v (spawned %v), want the serve spawned", err, env != "")
				}
				return
			}
			if !errors.Is(err, ErrNotConnected) {
				t.Errorf("Ensure = %v, want ErrNotConnected", err)
			}
			if env != "" {
				t.Errorf("a serve was spawned without the key the gate counted:\n%s", env)
			}
		})
	}
}

// fakeIdleServe is a healthy daemon with no turn running.
func fakeIdleServe(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/info":
			_, _ = w.Write([]byte(`{"version":"2.0.28"}`))
		case "/api/session/active":
			_, _ = w.Write([]byte(`{"data":{}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv(serveAddrEnv, srv.URL)
}

func liftRestarts() int {
	n := 0
	for _, e := range Lifecycle() {
		if e.Event == "restart" && e.Reason == liftRestartReason {
			n++
		}
	}
	return n
}

// A daemon this supervisor started under a restriction is not reused once the restriction is
// lifted: Ensure refuses it and its restart is started, once however often Ensure asks, and the
// policy listener starts the same restart. A daemon started unrestricted is used and left alone.
func TestLiftedRestrictionRestartsAServeStartedUnderIt(t *testing.T) {
	lifted := routepolicy.Policy{Revision: 1, Allowed: []string{}}
	for name, tc := range map[string]struct {
		gen      string
		listener bool
		restart  bool
	}{
		"pinned, Ensure":           {gen: "pinned", restart: true},
		"pinned, policy listener":  {gen: "pinned", listener: true, restart: true},
		"control: started open":    {gen: openGen},
		"control: open, listener":  {gen: openGen, listener: true},
		"control: adopted, Ensure": {gen: ""},
	} {
		t.Run(name, func(t *testing.T) {
			isolatedHome(t)
			t.Setenv("AF_SECRET_KEY", "")
			t.Setenv("AF_OPENCODE_DRAIN_TIMEOUT_SEC", "1")
			fakeIdleServe(t)
			useIsolationPolicy(t, lifted)
			cmd := exec.Command("sleep", "60")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
			s := &Supervisor{up: true, cmd: cmd, credGen: tc.gen}
			if tc.gen == "" {
				s.cmd = nil // adopted: no process handle
			}
			lifecycleMu.Lock()
			lifecycle = nil // the ledger is a ring: a count across a full one would drift
			lifecycleMu.Unlock()
			before := liftRestarts()

			var err error
			if tc.listener {
				s.onPolicyChange(lifted)
			} else {
				s.mu.Lock()
				err = s.policyAdmitLocked(serveAddr())
				err2 := s.policyAdmitLocked(serveAddr()) // a second Ensure while the first restart runs
				s.mu.Unlock()
				if tc.restart && !errors.Is(err2, ErrServeLiftRestart) {
					t.Errorf("a second Ensure was admitted while the restart ran: %v", err2)
				}
			}
			reconcileInflight.Wait()

			s.mu.Lock()
			up, owned, lifting := s.up, s.cmd != nil, s.lifting
			s.mu.Unlock()
			if !tc.restart {
				if err != nil {
					t.Errorf("Ensure refused the daemon: %v", err)
				}
				if !up || liftRestarts() != before {
					t.Errorf("the daemon was restarted (up %v, restarts %d -> %d)", up, before, liftRestarts())
				}
				return
			}
			if !tc.listener && !errors.Is(err, ErrServeLiftRestart) {
				t.Errorf("Ensure = %v, want ErrServeLiftRestart", err)
			}
			if up || owned || lifting {
				t.Errorf("after the restart: up %v, owned %v, lifting %v; want the daemon gone", up, owned, lifting)
			}
			if got := liftRestarts() - before; got != 1 {
				t.Errorf("%d restarts started, want 1", got)
			}
			if err := s.policyAdmitLocked(serveAddr()); err != nil {
				t.Errorf("the next Ensure was refused once the pinned daemon was gone: %v", err)
			}
		})
	}
}
