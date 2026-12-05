package runtime

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/smithy-go"
)

func TestSlotCommandBoundsAt(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	run := 5*time.Minute + 30*time.Second
	lease := func(left time.Duration) *homeLockGuard {
		return &homeLockGuard{store: true, held: now.Add(left)}
	}
	for name, tc := range map[string]struct {
		gs        []*homeLockGuard
		wantStart time.Duration
		wantOK    bool
	}{
		"no lock":                      {nil, slotCommandDeliveryBound, true},
		"process-local lock only":      {[]*homeLockGuard{{store: false}}, slotCommandDeliveryBound, true},
		"lease far ahead":              {[]*homeLockGuard{lease(90 * time.Second)}, slotCommandDeliveryBound, true},
		"lease nearer than the bound":  {[]*homeLockGuard{lease(20 * time.Second)}, 15 * time.Second, true},
		"the nearer of two leases":     {[]*homeLockGuard{lease(90 * time.Second), lease(12 * time.Second)}, 7 * time.Second, true},
		"lease within the clock skew":  {[]*homeLockGuard{lease(4 * time.Second)}, -time.Second, false},
		"lease exactly the skew ahead": {[]*homeLockGuard{lease(5 * time.Second)}, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			b, ok := slotCommandBoundsAt(now, 5*time.Second, run, tc.gs...)
			if ok != tc.wantOK {
				t.Errorf("ok = %v, want %v", ok, tc.wantOK)
			}
			if got := b.start.Sub(now); got != tc.wantStart {
				t.Errorf("start = now%+v, want now%+v", got, tc.wantStart)
			}
			if got := b.until.Sub(b.start); got != run+5*time.Second {
				t.Errorf("until = start+%v, want start+run+skew", got)
			}
		})
	}
}

// The guard is what makes a command delivered after its bound harmless: whatever follows
// it never runs once the slot's clock is past the start.
func TestSlotCommandGuardRefusesALateStart(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	run := func(start time.Time, path string) (stdout, stderr string, code int) {
		cmd := exec.Command(sh, "-c", slotCommandGuard(start)+"\necho ran")
		if path != "" {
			cmd.Env = []string{"PATH=" + path}
		}
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return out.String(), errb.String(), code
	}
	if out, _, code := run(time.Now().Add(time.Minute), ""); code != 0 || out != "ran\n" {
		t.Errorf("before its start: code %d, stdout %q; want the command run", code, out)
	}
	for name, tc := range map[string]struct {
		start time.Time
		path  string
	}{
		"past its start": {time.Now().Add(-time.Second), ""},
		"no clock":       {time.Now().Add(time.Minute), t.TempDir()},
	} {
		out, errOut, code := run(tc.start, tc.path)
		if code != 97 || out != "" || !strings.Contains(errOut, slotCommandExpiredMarker) {
			t.Errorf("%s: code %d, stdout %q, stderr %q; want it refused before the command", name, code, out, errOut)
		}
	}
}

var guardStart = regexp.MustCompile(`-lt (\d+) \]`)

func sentStart(t *testing.T, in *ssm.SendCommandInput) time.Time {
	t.Helper()
	lines := in.Parameters["commands"]
	if len(lines) != 2 {
		t.Fatalf("commands = %q, want the guard and the command", lines)
	}
	m := guardStart.FindStringSubmatch(lines[0])
	if m == nil || !strings.Contains(lines[0], slotCommandExpiredMarker) {
		t.Fatalf("first line %q is not the start guard", lines[0])
	}
	at, _ := strconv.ParseInt(m[1], 10, 64)
	return time.Unix(at, 0)
}

// Every send is bounded in delivery; one under a home lock is bounded in execution too, and
// its start is held within the lease.
func TestECSEC2SlotCommandsCarryTheirBounds(t *testing.T) {
	ctx := context.Background()
	h, a, _, _ := twoReplicas(t)
	homeOnSlot(h)

	t0 := time.Now()
	if err := a.runOnSlot(ctx, "i-hot", "xfs_growfs /af-home/M-1"); err != nil {
		t.Fatal(err)
	}
	in := h.ssmc.sent[0]
	if got := aws.ToInt32(in.TimeoutSeconds); got != 30 {
		t.Errorf("TimeoutSeconds = %d, want 30", got)
	}
	if _, set := in.Parameters["executionTimeout"]; set {
		t.Errorf("executionTimeout = %q outside a lock, want SSM's default", in.Parameters["executionTimeout"])
	}
	if d := sentStart(t, in).Sub(t0); d < 28*time.Second || d > 31*time.Second {
		t.Errorf("start = send%+v, want about 30s", d)
	}

	a.leaseTTL = 20 * time.Second
	lctx, unlock, err := a.lockHome(ctx, homeLockMount)
	if err != nil {
		t.Fatal(err)
	}
	held := homeGuardOf(lctx).deadline()
	if err := a.runOnSlot(lctx, "i-hot", "af-umount /af-home/M-1"); err != nil {
		t.Fatal(err)
	}
	unlock()
	in = h.ssmc.sent[1]
	if got := in.Parameters["executionTimeout"]; len(got) != 1 || got[0] != "300" {
		t.Errorf("executionTimeout = %q under a lock, want 300", got)
	}
	if start := sentStart(t, in); start.After(held.Add(-slotClockSkew)) {
		t.Errorf("start %s is past the lease's deadline %s less the skew", start, held)
	}
}

// A command that ended without running (SSM gave up delivering it, or the guard refused it)
// is sent again; one that never runs leaves nothing sent.
func TestECSEC2UndeliveredSlotCommandIsSentAgain(t *testing.T) {
	for name, undelivered := range map[string]*ssm.GetCommandInvocationOutput{
		"delivery timed out": {Status: ssmtypes.CommandInvocationStatusTimedOut, StatusDetails: aws.String("DeliveryTimedOut")},
		"refused as late": {Status: ssmtypes.CommandInvocationStatusFailed,
			StandardErrorContent: aws.String(slotCommandExpiredMarker + ": not started by 1")},
	} {
		t.Run(name, func(t *testing.T) {
			h := newEC2Harness(t)
			var asked atomic.Int32
			h.ssmc.invocation = func(string) *ssm.GetCommandInvocationOutput {
				if asked.Add(1) == 1 {
					return undelivered
				}
				return nil
			}
			if err := h.rt.runOnSlot(context.Background(), "i-hot", "xfs_growfs /af-home/M-1"); err != nil {
				t.Fatalf("runOnSlot = %v, want the second send's success", err)
			}
			if n := len(h.ssmc.sent); n != 2 {
				t.Errorf("sends = %d, want 2", n)
			}

			h = newEC2Harness(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			asked.Store(0)
			h.ssmc.invocation = func(string) *ssm.GetCommandInvocationOutput {
				if asked.Add(1) == 3 {
					cancel() // the third ended undelivered too, and the caller gives up
				}
				return undelivered
			}
			h.rt.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
			err := h.rt.runOnSlot(ctx, "i-hot", "xfs_growfs /af-home/M-1")
			if !errors.Is(err, errSlotCommandNotSent) {
				t.Errorf("runOnSlot = %v, want errSlotCommandNotSent: nothing ran", err)
			}
			if n := len(h.ssmc.sent); n != 3 {
				t.Errorf("sends = %d, want 3", n)
			}
		})
	}
}

// pendingSSM keeps every command containing hold Pending: an agent that is away.
type pendingSSM struct {
	*fakeSSMCmd
	hold string
}

func (s *pendingSSM) GetCommandInvocation(ctx context.Context, in *ssm.GetCommandInvocationInput, opts ...func(*ssm.Options)) (*ssm.GetCommandInvocationOutput, error) {
	if strings.Contains(aws.ToString(in.CommandId), s.hold) {
		return &ssm.GetCommandInvocationOutput{Status: ssmtypes.CommandInvocationStatusPending}, nil
	}
	return s.fakeSSMCmd.GetCommandInvocation(ctx, in, opts...)
}

// A mount left Pending keeps the home's lease, renewed, well past the lease's own length,
// and gives it up once its bounds have passed although it was never seen ending: from then
// on it can no longer run, so another replica's release may umount and detach.
func TestECSEC2PendingMountKeepsTheLeaseUntilItsBounds(t *testing.T) {
	ctx := context.Background()
	h, a, b, _ := twoReplicas(t)
	homeOnSlot(h)
	a.ssmc = &pendingSSM{fakeSSMCmd: h.ssmc, hold: "af-mount"}
	a.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	a.leaseTTL = 150 * time.Millisecond
	a.clockSkew = time.Millisecond
	a.runBound = 900 * time.Millisecond

	mctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	err := a.mountHome(mctx, ec2Placement{volumeID: "vol-1", instanceID: "i-hot"})
	cancel()
	if err == nil {
		t.Fatal("mountHome returned nil although its af-mount never left Pending")
	}
	sent := time.Now()
	released := make(chan error, 1)
	go func() { released <- b.releaseSlot(ctx) }()
	time.Sleep(500 * time.Millisecond) // more than three leases
	if calls := ec2Calls(h); firstCall(calls, "SSM af-umount") >= 0 || firstCall(calls, "DetachVolume") >= 0 {
		t.Fatalf("B's release ran while A's af-mount could still start: %q", calls)
	}
	select {
	case err := <-released:
		if err != nil {
			t.Fatalf("B's release after A's mount's bounds: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("B's release never ran after A's mount's bounds passed")
	}
	if d := time.Since(sent); d < a.runBound {
		t.Errorf("B's release ran %s after the mount; its bounds were at least %s", d, a.runBound)
	}
	calls := ec2Calls(h)
	if mount, umount, detach := firstCall(calls, "SSM af-mount"), firstCall(calls, "SSM af-umount"), firstCall(calls, "DetachVolume"); !(mount < umount && umount < detach) {
		t.Fatalf("want A's mount, then B's umount, then its detach: %q", calls)
	}
}

// Without a lease the process-local lock is kept the same way, by the clock: past the five
// minutes a lock was once kept for, and until the command's bounds.
func TestECSEC2PendingMountKeepsTheLocalLockUntilItsBounds(t *testing.T) {
	ctx := context.Background()
	h := newEC2Harness(t)
	homeOnSlot(h)
	t.Cleanup(func() { homeMountLocks.Delete("af-ws-acme-alice") })
	rt := h.rt
	rt.ssmc = &pendingSSM{fakeSSMCmd: h.ssmc, hold: "af-mount"}
	rt.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	rt.leasePoll = 2 * time.Millisecond
	var skew atomic.Int64
	rt.now = func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }

	mctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	err := rt.mountHome(mctx, ec2Placement{volumeID: "vol-1", instanceID: "i-hot"})
	cancel()
	if err == nil {
		t.Fatal("mountHome returned nil although its af-mount never left Pending")
	}
	released := make(chan error, 1)
	go func() {
		_, unlock, err := rt.lockHome(ctx, homeLockMount)
		if err == nil {
			unlock()
		}
		released <- err
	}()
	// Start + run bound + skew is 30s + 5m30s + 5s after the send.
	skew.Store(int64(6 * time.Minute))
	select {
	case err := <-released:
		t.Fatalf("the lock was taken (%v) six minutes after a mount that could still run", err)
	case <-time.After(150 * time.Millisecond):
	}
	skew.Store(int64(6*time.Minute + 10*time.Second))
	select {
	case err := <-released:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the lock was never given back after the mount's bounds passed")
	}
}

// lostAnswerSSM answers every SendCommand with a server fault: the command may have been
// accepted under an id nobody knows.
type lostAnswerSSM struct{ *fakeSSMCmd }

func (lostAnswerSSM) SendCommand(context.Context, *ssm.SendCommandInput, ...func(*ssm.Options)) (*ssm.SendCommandOutput, error) {
	return nil, &smithy.GenericAPIError{Code: "InternalServerError", Fault: smithy.FaultServer}
}

// A send whose answer was lost cannot be asked about, so its lock is kept until its bounds
// have passed, and given back then.
func TestECSEC2LostSendAnswerKeepsTheLockUntilItsBounds(t *testing.T) {
	ctx := context.Background()
	h := newEC2Harness(t)
	t.Cleanup(func() { homeMountLocks.Delete("af-ws-acme-alice") })
	rt := h.rt
	rt.ssmc = lostAnswerSSM{h.ssmc}
	rt.leasePoll = 2 * time.Millisecond
	var skew atomic.Int64
	rt.now = func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }

	lctx, unlock, err := rt.lockHome(ctx, homeLockMount)
	if err != nil {
		t.Fatal(err)
	}
	sctx, cancel := context.WithCancel(lctx)
	rt.sleep = func(context.Context, time.Duration) error { cancel(); return context.Canceled }
	err = rt.runOnSlot(sctx, "i-hot", "af-mount vol-1 /af-home/M-1 --mkfs")
	if err == nil || errors.Is(err, errSlotCommandNotSent) {
		t.Fatalf("runOnSlot = %v, want an error that may have sent the command", err)
	}
	unlock()
	released := make(chan error, 1)
	go func() {
		_, unlock, err := rt.lockHome(ctx, homeLockMount)
		if err == nil {
			unlock()
		}
		released <- err
	}()
	skew.Store(int64(6 * time.Minute))
	select {
	case err := <-released:
		t.Fatalf("the lock was taken (%v) while the lost send could still run", err)
	case <-time.After(150 * time.Millisecond):
	}
	skew.Store(int64(6*time.Minute + 10*time.Second))
	select {
	case err := <-released:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the lock was never given back after the lost send's bounds passed")
	}
}
