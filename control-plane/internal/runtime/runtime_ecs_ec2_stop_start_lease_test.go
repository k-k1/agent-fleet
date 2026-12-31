// Lease-loss cases of the stop-while-starting guards: a claim lease that ran out while the
// work was in flight must stop it, however the timer callbacks interleave.
package runtime

import (
	"context"
	"errors"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"sync/atomic"
	"testing"
	"time"
)

// claimLostEC2 runs hook at the quarantine's re-tag, the step under the claim lock right
// before the detach.
type claimLostEC2 struct {
	ec2API
	hook func(context.Context)
}

func (w *claimLostEC2) CreateTags(ctx context.Context, in *ec2.CreateTagsInput, opt ...func(*ec2.Options)) (*ec2.CreateTagsOutput, error) {
	if f := w.hook; f != nil {
		w.hook = nil
		f(ctx)
	}
	return w.ec2API.CreateTags(ctx, in, opt...)
}

func TestECSEC2QuarantineKeepsTheHomeAfterTheClaimLeaseIsLost(t *testing.T) {
	ctx := context.Background()
	h, a, b, st := twoReplicas(t)
	homeOnSlot(h)
	gen, err := a.beginStart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	w := &claimLostEC2{ec2API: h.ec2}
	a.ec2 = w
	stopped := false
	w.hook = func(c context.Context) {
		g := homeGuardOf(c)
		if g == nil {
			t.Fatal("positive control: the re-tag has no claim guard")
		}
		g.markLost()
		st.mu.Lock()
		delete(st.leases, homeLockClaim+a.base.name)
		st.mu.Unlock()
		if err := b.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		stopped = true
		if attachedInstance(h.ec2.volumes["vol-1"]) != "i-hot" {
			t.Fatal("positive control: home was already detached before Stop")
		}
	}
	a.quarantineSlot(ctx, ec2Placement{gen: gen, volumeID: "vol-1", instanceID: "i-hot"}, errors.New("mount failed"))
	if !stopped {
		t.Fatal("positive control: Stop never ran")
	}
	if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-hot" {
		t.Errorf("quarantine detached after claim lease lost and another replica Stop returned: %q", got)
	}
}

type countHookStore struct {
	HomeLeaseStore
	hook func(context.Context)
}

func (w *countHookStore) CPCounter(ctx context.Context, name string) (int64, error) {
	n, err := w.HomeLeaseStore.CPCounter(ctx, name)
	if f := w.hook; f != nil {
		w.hook = nil
		f(ctx)
	}
	return n, err
}
func TestECSEC2UnderStartDoesNotRaiseAfterItsLeaseExpired(t *testing.T) {
	ctx := context.Background()
	h, a, b, st := twoReplicas(t)
	homeOnSlot(h)
	var skew atomic.Int64
	a.now = func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }
	w := &countHookStore{HomeLeaseStore: st}
	a.leases = w
	gen, err := a.beginStart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	w.hook = func(c context.Context) {
		skew.Store(int64(2 * homeLeaseTTL))
		if !errors.Is(homeGuardOf(c).check(), errHomeLockLost) {
			t.Fatal("positive control: lease did not expire")
		}
		st.mu.Lock()
		delete(st.leases, homeLockClaim+a.base.name)
		st.mu.Unlock()
		if err := b.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		stopped = true
	}
	err = a.underStart(ctx, ec2Placement{gen: gen, volumeID: "vol-1", instanceID: "i-hot"}, a.scaleUpService)
	if !stopped {
		t.Fatal("positive control: Stop never ran")
	}
	if got := h.ecs.services[a.base.name].DesiredCount; got != 0 {
		t.Errorf("old Start raised desiredCount after its lease expired and Stop returned: %d (error %v)", got, err)
	}
}

// ifGenCurrent reads the count under a claim lease; a lease that ran out while the answer
// was in flight must not let a stale phase write through after another replica's Stop.
func TestECSEC2GenCurrentDoesNotWriteAfterItsLeaseExpired(t *testing.T) {
	ctx := context.Background()
	h, a, b, st := twoReplicas(t)
	homeOnSlot(h)
	var skew atomic.Int64
	a.now = func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }
	w := &countHookStore{HomeLeaseStore: st}
	a.leases = w
	gen, err := a.startGenNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a.setPhase("")
	stopped := false
	w.hook = func(c context.Context) {
		skew.Store(int64(2 * homeLeaseTTL))
		if !errors.Is(homeGuardOf(c).check(), errHomeLockLost) {
			t.Fatal("positive control: lease did not expire")
		}
		st.mu.Lock()
		delete(st.leases, homeLockClaim+a.base.name)
		st.mu.Unlock()
		if err := b.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		stopped = true
	}
	ran := a.ifGenCurrent(ctx, gen, func() { a.setPhase(blockedPhasePrefix + "stale") })
	if !stopped {
		t.Fatal("positive control: Stop never ran")
	}
	if ran || a.BootPhase() != "" {
		t.Errorf("a stale diagnosis wrote after its lease expired and Stop returned: ran=%v phase=%q", ran, a.BootPhase())
	}
}

// While another replica holds the claim lease, ifGenCurrent gives up at its caller's deadline
// instead of waiting out its own budget: State is bounded by callers such as the notification
// drain, and a Start can hold the lease for longer than they wait.
func TestECSEC2GenCurrentKeepsTheCallersDeadline(t *testing.T) {
	ctx := context.Background()
	h, a, b, _ := twoReplicas(t)
	homeOnSlot(h)
	gen, err := a.startGenNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, unlock, err := b.lockHome(ctx, homeLockClaim)
	if err != nil {
		t.Fatal(err)
	}
	dctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	ran := a.ifGenCurrent(dctx, gen, func() {})
	if took := time.Since(start); ran || took > 3*time.Second {
		t.Fatalf("ifGenCurrent under a held lease: ran=%v after %s, want false within the caller's 300ms", ran, took)
	}
	unlock()
	if !a.ifGenCurrent(ctx, gen, func() {}) {
		t.Fatal("positive control: ifGenCurrent did not run once the lease was free")
	}
}

// With the lease free, a cancelled caller still has its diagnosis recorded (the wait is
// detached from cancellation), but a caller whose deadline has already passed does not.
func TestECSEC2GenCurrentIgnoresCancelButNotAPassedDeadline(t *testing.T) {
	ctx := context.Background()
	h, a, _, _ := twoReplicas(t)
	homeOnSlot(h)
	gen, err := a.startGenNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The passed deadline goes first: the lock and lease the other case takes are given back
	// asynchronously, and this case must meet them free.
	dctx, dcancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer dcancel()
	ran := false
	if a.ifGenCurrent(dctx, gen, func() { ran = true }) || ran {
		t.Fatal("a caller whose deadline had passed still had f run")
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	ran = false
	if !a.ifGenCurrent(cctx, gen, func() { ran = true }) || !ran {
		t.Fatal("a cancelled caller with no deadline skipped the write")
	}
}
