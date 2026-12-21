package opencode

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// The record of a launch is demand for the serve it was read from until the launch confirmed it:
// an idle grace that ends between the probe and the Managed handle's registration must not fold
// the serve up (#6306).

func resetLaunchHolds(t *testing.T) {
	t.Helper()
	launchHolds.mu.Lock()
	launchHolds.at = nil
	launchHolds.mu.Unlock()
	t.Cleanup(func() {
		launchHolds.mu.Lock()
		launchHolds.at = nil
		launchHolds.mu.Unlock()
	})
}

func TestLaunchHoldCountsAsDemandUntilReleased(t *testing.T) {
	resetLaunchHolds(t)
	base := dependents()
	release := holdServeForLaunch()
	if got := dependents(); got != base+1 {
		t.Fatalf("dependents = %d with a launch hold, want %d", got, base+1)
	}
	release()
	release() // more than once is safe
	if got := dependents(); got != base {
		t.Fatalf("dependents = %d after the release, want %d", got, base)
	}
}

func TestLaunchHoldExpires(t *testing.T) {
	resetLaunchHolds(t)
	old := launchHoldTTL
	launchHoldTTL = 30 * time.Millisecond
	t.Cleanup(func() { launchHoldTTL = old })
	base := dependents()
	holdServeForLaunch() // never released: a launch that did not reach its check
	if got := dependents(); got != base+1 {
		t.Fatalf("dependents = %d, want %d", got, base+1)
	}
	time.Sleep(60 * time.Millisecond)
	if got := dependents(); got != base {
		t.Fatalf("dependents = %d after the hold lapsed, want %d", got, base)
	}
}

func TestStopIfIdleRefusesWhileALaunchHoldsTheServe(t *testing.T) {
	resetLaunchHolds(t)
	release := holdServeForLaunch()
	s := &Supervisor{up: true, watching: true}
	if s.stopIfIdle() {
		t.Fatal("the serve was folded up between a launch's probe and its confirmation")
	}
	if !s.up {
		t.Fatal("up was cleared even though the stop was skipped")
	}
	release()
}

// The hold runs from the probe to the check, and only a record that was returned keeps it.
func TestDefaultModelLaunchHoldsTheServeUntilTheCheck(t *testing.T) {
	resetLaunchHolds(t)
	m := session.Meta{Name: "s", Kind: session.KindOpencode, Driver: session.DriverManaged, Dir: realTemp(t)}
	freeView(t)
	serveWith(t, &fakeDirServe{providers: onlyOpencode, def: freeDefault})
	base := dependents()
	l, check := (agentImpl{}).ResolveDefaultLaunch(m, time.Now())
	if l != freeLaunch || check == nil {
		t.Fatalf("ResolveDefaultLaunch = %+v (check %v), want %+v with a check", l, check != nil, freeLaunch)
	}
	if got := dependents(); got != base+1 {
		t.Fatalf("dependents = %d after the record was read, want %d", got, base+1)
	}
	if !check() {
		t.Fatal("the check refused the serve the record was read from")
	}
	if got := dependents(); got != base {
		t.Fatalf("dependents = %d after the check, want %d", got, base)
	}
}

func TestDefaultModelLaunchWithoutARecordHoldsNothing(t *testing.T) {
	resetLaunchHolds(t)
	m := session.Meta{Name: "s", Kind: session.KindOpencode, Driver: session.DriverManaged, Dir: realTemp(t)}
	freeView(t)
	serveWith(t, &fakeDirServe{providers: opencodeAcme, def: freeDefault})
	base := dependents()
	if l, check := (agentImpl{}).ResolveDefaultLaunch(m, time.Now()); l != (routes.Launch{}) || check != nil {
		t.Fatalf("an unproven folder gave %+v, check %v", l, check != nil)
	}
	if got := dependents(); got != base {
		t.Fatalf("dependents = %d after a refused record, want %d", got, base)
	}
}
