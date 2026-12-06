package opencode

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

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
		"pinned, Ensure":             {gen: "pinned", restart: true},
		"pinned, policy listener":    {gen: "pinned", listener: true, restart: true},
		"control: started open":      {gen: openGen},
		"control: open, listener":    {gen: openGen, listener: true},
		"control: adopted, Ensure":   {gen: ""},
		"control: adopted, listener": {gen: "", listener: true},
	} {
		t.Run(name, func(t *testing.T) {
			isolatedHome(t)
			t.Setenv("AF_SECRET_KEY", "")
			t.Setenv("AF_OPENCODE_DRAIN_TIMEOUT_SEC", "1")
			fakeIdleServe(t)
			useIsolationPolicy(t, lifted)
			cmd, exited := startOwnedDaemon(t)
			s := &Supervisor{up: true, cmd: cmd, exited: exited, credGen: tc.gen}
			if tc.gen == "" {
				s.cmd, s.exited = nil, nil // adopted: no process handle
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

// startOwnedDaemon is a process standing in for a daemon this supervisor started, with the exit
// channel Ensure gives it (waitDaemon closes it once the process is reaped).
func startOwnedDaemon(t *testing.T) (*exec.Cmd, chan struct{}) {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })
	return cmd, exited
}

// A lift restart drains the pinned daemon, so a running turn is not aborted at once; and when that
// daemon is replaced meanwhile (a restriction imposed again replaces it with a security restart),
// the drain ends without aborting the replacement's turns, and the replacement is neither stopped
// nor torn down.
func TestLiftRestartLeavesTheDaemonThatReplacedItAlone(t *testing.T) {
	isolatedHome(t)
	t.Setenv("AF_SECRET_KEY", "")
	t.Setenv("AF_OPENCODE_DRAIN_TIMEOUT_SEC", "60")
	aborted := fakeBusyServe(t)
	useIsolationPolicy(t, routepolicy.Policy{Revision: 1, Allowed: []string{}})
	cmd1, exited1 := startOwnedDaemon(t)
	cmd2, exited2 := startOwnedDaemon(t)
	s := &Supervisor{up: true, cmd: cmd1, exited: exited1, credGen: "pinned", gen: 1}
	var reconciles atomic.Int32
	prev := startReconcile
	startReconcile = func(string) { reconciles.Add(1) }
	t.Cleanup(func() { startReconcile = prev })

	start := time.Now()
	s.mu.Lock()
	s.liftRestartLocked()
	s.mu.Unlock()
	time.Sleep(700 * time.Millisecond) // the drain is waiting on the busy turn
	if a := aborted(); a != "" {
		t.Fatalf("the lift restart aborted a running turn instead of draining: %s", a)
	}
	s.mu.Lock()
	s.cmd, s.exited, s.gen, s.credGen = cmd2, exited2, 2, "other"
	s.mu.Unlock()
	reconcileInflight.Wait()

	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("the drain went on for %v after its daemon was replaced", d)
	}
	if a := aborted(); a != "" {
		t.Errorf("a turn on the replacement was aborted: %s", a)
	}
	s.mu.Lock()
	up, cur, lifting := s.up, s.cmd, s.lifting
	s.mu.Unlock()
	if !up || cur != cmd2 || lifting {
		t.Errorf("after the lift restart: up %v, replacement kept %v, lifting %v", up, cur == cmd2, lifting)
	}
	select {
	case <-exited2:
		t.Error("the replacement daemon was stopped")
	default:
	}
	// The replacement's owner reconciles; a second reconcile from here would resume sessions twice.
	if n := reconciles.Load(); n != 0 {
		t.Errorf("the superseded lift restart started %d reconciles", n)
	}
}

// Under a restriction the connection is judged on the view's store reading but on the account the
// gate read: a workspace connected by its account alone is not refused because the view's cached
// account is not current.
func TestServeGateFromUsesTheGatesAccount(t *testing.T) {
	v := policyView{p: anthropicOnly, restricted: true, pref: UsageZen}
	if !serveGateFrom(v, false, oauthState{known: true, connected: true}) {
		t.Error("an account-only workspace was refused on the gate's own account")
	}
	if serveGateFrom(v, false, oauthState{}) {
		t.Error("control: with no account, no key and no free tier the gate passed")
	}
	v.keys = map[string]string{"ANTHROPIC_API_KEY": "a"}
	if !serveGateFrom(v, false, oauthState{}) {
		t.Error("a stored key in the view was not counted")
	}
	if serveGateFrom(policyView{}, true, oauthState{}) {
		t.Error("unrestricted, a custom-only start passed: nothing pins the custom provider then")
	}
	if !serveGateFrom(policyView{}, false, oauthState{}) {
		t.Error("unrestricted, the gate's own answer was not kept")
	}
}
