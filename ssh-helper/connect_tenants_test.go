package main

import (
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// connectArgsOnce runs `connect` with the given arguments and stdin text.
func connectArgsOnce(t *testing.T, a *app, input string, args ...string) int {
	t.Helper()
	pr, pw := io.Pipe()
	a.stdin = pr
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = pw.Write([]byte(input))
		time.Sleep(150 * time.Millisecond)
		pw.Close()
	}()
	rc := a.runArgs(append([]string{"connect"}, args...)...)
	pr.Close()
	wg.Wait()
	return rc
}

func streamCount(f *fakeServer) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.streamed)
}

func twoTenants(t *testing.T) (*fakeServer, *app, *view, *view) {
	t.Helper()
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	loginAs(t, a, f, "team-b")
	set := setOf(a, f.origin)
	return f, a, set.primary(), set.bySlug("team-b")
}

func TestConnectSignsAsTheDeviceTheBlockNames(t *testing.T) {
	f, a, pa, pb := twoTenants(t)
	if rc := connectArgsOnce(t, a, "x\r\n", f.origin, "--tenant", "team-b", "--membership", pb.rec.Membership); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	if rc := connectArgsOnce(t, a, "x\r\n", f.origin, "--tenant", "team-a", "--membership", pa.rec.Membership); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	f.mu.Lock()
	got := append([]string(nil), f.streamed...)
	f.mu.Unlock()
	if len(got) != 2 || got[0] != pb.rec.DeviceID || got[1] != pa.rec.DeviceID {
		t.Fatalf("streams signed by %v, want [%s %s]", got, pb.rec.DeviceID, pa.rec.DeviceID)
	}
}

func TestConnectWithNoSelectorIsThePrimaryByTheClaimAndNothingElse(t *testing.T) {
	f, a, pa, _ := twoTenants(t)
	if rc := connectArgsOnce(t, a, "x\r\n", f.origin); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	f.mu.Lock()
	got := append([]string(nil), f.streamed...)
	f.mu.Unlock()
	if len(got) != 1 || got[0] != pa.rec.DeviceID {
		t.Fatalf("streamed %v, want the primary %s", got, pa.rec.DeviceID)
	}
	// With the primary gone, the old block does not fall back to the device that is left.
	if rc := a.runArgs("logout", f.origin, "--tenant", "team-a"); rc != 0 {
		t.Fatal(rc)
	}
	n := streamCount(f)
	if rc := connectArgsOnce(t, a, "x\r\n", f.origin); rc != exitNotReady || streamCount(f) != n {
		t.Fatalf("rc=%d: a block with no tenant must not reach another tenant's device", rc)
	}
}

func TestConnectRefusesAMismatchBeforeSigningAnything(t *testing.T) {
	f, a, pa, pb := twoTenants(t)
	n := streamCount(f)
	reqs := len(f.requests(""))
	for name, args := range map[string][]string{
		"membership of another tenant under this slug": {f.origin, "--tenant", "team-a", "--membership", pb.rec.Membership},
		"a membership nobody here has":                 {f.origin, "--tenant", "team-b", "--membership", "mem_other"},
		"a slug nobody here has":                       {f.origin, "--tenant", "nobody"},
	} {
		if rc := connectArgsOnce(t, a, "x\r\n", args...); rc != exitNotReady {
			t.Errorf("%s: rc=%d stderr=%s", name, rc, a.stderr)
		}
	}
	_ = pa
	if streamCount(f) != n || len(f.requests("")) != reqs {
		t.Fatal("something was sent for a block that names the wrong device")
	}
}

func TestConnectRefusesADeviceThatTheStoreDoesNotVouchFor(t *testing.T) {
	f, a, pa, _ := twoTenants(t)
	// The owner line of the primary's alias goes missing (a hand-edited known_hosts).
	rel, err := a.store.lockKnownHosts(0)
	if err != nil {
		t.Fatal(err)
	}
	lines, _, _, _ := a.store.pinnedLines("")
	if err := a.store.writeKnownLocked(dropOwner(lines, pa.rec.Alias)); err != nil {
		t.Fatal(err)
	}
	rel()
	n := streamCount(f)
	if rc := connectArgsOnce(t, a, "x\r\n", f.origin); rc != exitNotReady || !strings.Contains(a.errs().String(), "trust") || streamCount(f) != n {
		t.Fatalf("rc=%d stderr=%s", rc, a.errs())
	}
}
