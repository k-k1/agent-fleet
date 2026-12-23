package claude

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// GET /connections used to carry `claude auth status` inline. On a busy workspace that CLI
// takes 21-28s (futex contention over the shared CLAUDE_CONFIG_DIR), the ALB cuts the client
// at 60s, and the Settings card never rendered. These pin the contract that replaced it:
// the probe runs off the request path, an overrun serves the previous answer, and a poll
// never launches a second CLI while one is still out.

// The tests run in synctest bubbles: the real budgets elapse on virtual time, so no result
// depends on how soon a loaded host schedules the probe goroutine.

// statusProbe swaps in a probe the test drives.
//
// An overrunning probe outlives the Status call that launched it, and the goroutine around it
// writes stLast and stRunning after the probe body has returned. Waiting for the body alone is
// not enough: a late stRunning = false lands in the next test and lets that one launch a second
// probe. synctest.Test does not return before that goroutine has exited, and the Wait in
// cleanup lets it finish before probeStatus is restored.
type statusProbe struct {
	gate    chan struct{} // closed to release probes parked in park()
	started atomic.Int32
}

// install replaces probeStatus with body for the test's life. Call it inside synctest.Test.
func install(t *testing.T, body func(p *statusProbe) map[string]any) *statusProbe {
	t.Helper()
	p := &statusProbe{gate: make(chan struct{})}

	orig := probeStatus
	setLast(nil, false)
	probeStatus = func() map[string]any {
		p.started.Add(1)
		return body(p)
	}

	t.Cleanup(func() {
		close(p.gate)
		synctest.Wait()
		probeStatus = orig
		setLast(nil, false)
	})
	return p
}

func setLast(m map[string]any, running bool) {
	stMu.Lock()
	stLast, stRunning = m, running
	stMu.Unlock()
}

// park blocks the probe until the test releases it, standing in for the 20s CLI.
func (p *statusProbe) park() { <-p.gate }

func TestStatusServesPreviousAnswerWhenProbeOverruns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var slow atomic.Bool
		install(t, func(p *statusProbe) map[string]any {
			if slow.Load() {
				p.park()
				return map[string]any{"connected": true, "email": "late@example.com"}
			}
			return map[string]any{"connected": true, "email": "first@example.com"}
		})

		if got, _ := Status()["email"].(string); got != "first@example.com" {
			t.Fatalf("first probe: email = %q, want first@example.com", got)
		}

		// The probe now overruns. The card must still say what it said last time rather than
		// claiming the person is signed out.
		slow.Store(true)
		start := time.Now()
		m := Status()
		if elapsed := time.Since(start); elapsed != statusBudget {
			t.Fatalf("Status blocked for %v, want the budget %v", elapsed, statusBudget)
		}
		if got, _ := m["email"].(string); got != "first@example.com" {
			t.Fatalf("overrun: email = %q, want the previous answer first@example.com", got)
		}
		if c, _ := m["connected"].(bool); !c {
			t.Fatal("overrun: connected = false; a timeout is not evidence of being signed out")
		}
	})
}

func TestStatusDoesNotLaunchASecondProbeWhileOneIsOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := install(t, func(p *statusProbe) map[string]any {
			p.park()
			return map[string]any{"connected": true}
		})

		// Three polls at the Console's rate while the first CLI is still running. Launching one
		// per poll is what would feed the contention that makes the CLI slow in the first place.
		for range 3 {
			Status()
		}
		synctest.Wait() // every launched probe has reached its body
		if got := p.started.Load(); got != 1 {
			t.Fatalf("launched %d CLI probes, want exactly 1 while one is in flight", got)
		}
	})
}

func TestStatusLetsARealSignedOutAnswerReplaceAStaleOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out, slow atomic.Bool
		install(t, func(p *statusProbe) map[string]any {
			if slow.Load() {
				p.park()
			}
			if out.Load() {
				return map[string]any{"connected": false}
			}
			return map[string]any{"connected": true, "email": "someone@example.com"}
		})

		if c, _ := Status()["connected"].(bool); !c {
			t.Fatal("seed: connected = false, want true")
		}
		// Signing out is an ANSWER, not an overrun: the fallback must not keep serving the stale
		// "connected" card once the probe has actually reported otherwise.
		out.Store(true)
		if c, _ := Status()["connected"].(bool); c {
			t.Fatal("after sign-out: connected = true, want the completed probe's answer")
		}

		// The return above is the probe's own result whether or not it was stored. A poll whose
		// probe overruns has only the stored answer to return.
		slow.Store(true)
		if c, ok := Status()["connected"].(bool); !ok || c {
			t.Fatalf("overrun after sign-out: connected = %v (present %v); a completed probe must replace the stored answer", c, ok)
		}
	})
}
