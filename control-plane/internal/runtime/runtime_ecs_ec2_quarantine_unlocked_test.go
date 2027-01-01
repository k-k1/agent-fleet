package runtime

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
)

// detachHook runs before a DetachVolume is carried out, and fails it as the SDK does when its
// context has ended meanwhile.
type detachHook struct {
	ec2API
	before func()
}

func (d detachHook) DetachVolume(ctx context.Context, in *ec2.DetachVolumeInput, o ...func(*ec2.Options)) (*ec2.DetachVolumeOutput, error) {
	d.before()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return d.ec2API.DetachVolume(ctx, in, o...)
}

// unlockedQuarantine is A's quarantine of i-hot while another Control Plane has the home's
// mount lock, and gives back two replicas, the lock's release, and the quarantine to run.
func unlockedQuarantine(t *testing.T) (h *ec2Harness, b *ecsEC2Runtime, free, quarantine func()) {
	t.Helper()
	ctx := context.Background()
	h, a, b, st := twoReplicas(t)
	homeOnSlot(h)
	for _, e := range []*ecsEC2Runtime{a, b} {
		e.sleep = sleepCtx
		e.leasePoll = 100 * time.Millisecond
	}
	gen, err := a.beginStart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	synctest.Wait() // beginStart gives its claim lease back in the background
	lease := homeLockMount + a.base.name
	if ok, _ := st.AcquireCPLease(ctx, lease, "other-cp", time.Hour); !ok {
		t.Fatal("seed lease")
	}
	free = func() {
		if err := st.ReleaseCPLease(ctx, lease, "other-cp"); err != nil {
			t.Error(err)
		}
	}
	return h, b, free, func() {
		a.quarantineSlot(ctx, ec2Placement{gen: gen, volumeID: "vol-1", instanceID: "i-hot"}, errors.New("mount failed"))
	}
}

// onQuarantineTag runs fn while the re-tag of a slot is on its way, before it lands.
func onQuarantineTag(h *ec2Harness, fn func()) {
	h.ec2.onCreateTags = func(_ context.Context, in *ec2.CreateTagsInput) {
		for _, tag := range in.Tags {
			if aws.ToString(tag.Key) == EC2TagRole && aws.ToString(tag.Value) == ec2RoleQuarantined {
				h.ec2.onCreateTags = nil
				fn()
				return
			}
		}
	}
}

// A's quarantine has no mount lock. It has seen A's home on the slot and its re-tag is slow;
// meanwhile the lock comes free and B's Start evicts A. The slot must not be B's when the tag
// lands.
func TestECSEC2SlowUnlockedRetagCannotLandOnAnotherMembersSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		h, b, free, quarantine := unlockedQuarantine(t)
		markDormant(h, "vol-1", time.Hour)
		h.ec2.addHomeVolume("vol-2", "M-2", "af-ws-acme-bob", "ap-northeast-1a")
		bob, base := *b, *b.base
		base.name, base.membershipID = "af-ws-acme-bob", "M-2"
		bob.base = &base

		tried := false
		onQuarantineTag(h, func() {
			tried = true
			free()
			began := time.Now()
			slot, _, err := bob.evictLongestIdle(ctx, "")
			if took := time.Since(began); took > oneLookBudget+2*time.Second {
				t.Errorf("the eviction kept its request for %s", took)
			}
			if err != nil {
				if !errors.Is(err, errSlotNotReady) {
					t.Errorf("the eviction ended with %v, want errSlotNotReady", err)
				}
				return
			}
			if err := bob.attachHomeWithRetry(ctx, "vol-2", slot); err != nil {
				t.Errorf("attach: %v", err)
			}
		})
		quarantine()
		if !tried {
			t.Fatal("positive control: the eviction never ran")
		}
		if len(ssmCommands(h, "")) == 0 {
			t.Error("positive control: the eviction never reached the unmount")
		}
		if got := instTag(h, "i-hot", EC2TagRole); got != ec2RoleQuarantined {
			t.Errorf("af-role = %q, want the broken slot out of the pool", got)
		}
		if got := attachedInstance(h.ec2.volumes["vol-2"]); got != "" {
			t.Errorf("B's home is on %s, which was quarantined under it: %q", got, ec2Calls(h))
		}
		if firstCall(ec2Calls(h), "StopInstances i-hot") < 0 {
			t.Errorf("the quarantined slot was not stopped: %q", ec2Calls(h))
		}
		// The next eviction finds the box by its tag.
		if slot, _, err := bob.evictLongestIdle(ctx, ""); err == nil {
			t.Errorf("a later eviction handed out %s", slot)
		}
		synctest.Wait()
	})
}

// A release that is not in a hurry waits for the re-tag and then takes the home, so the tag is
// there for whoever reads the box next.
func TestECSEC2ReleaseDetachesAfterAnUnlockedRetag(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, b, free, quarantine := unlockedQuarantine(t)
		released := make(chan error, 1)
		onQuarantineTag(h, func() {
			free()
			go func() { released <- b.releaseSlot(context.Background()) }()
			time.Sleep(20 * time.Second)
			synctest.Wait() // the SSM fake writes the call log without its lock
			if firstCall(ec2Calls(h), "DetachVolume") >= 0 {
				t.Errorf("detached while the re-tag was on its way: %q", ec2Calls(h))
			}
			if len(ssmCommands(h, "")) == 0 {
				t.Error("positive control: the release never reached the unmount")
			}
		})
		quarantine()
		if err := <-released; err != nil {
			t.Errorf("release: %v", err)
		}
		if got := instTag(h, "i-hot", EC2TagRole); got != ec2RoleQuarantined {
			t.Errorf("af-role = %q, want quarantined", got)
		}
		if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "" {
			t.Errorf("the home is still on %s", got)
		}
		synctest.Wait()
	})
}

// The other order: the release is at its detach when the quarantine looks. The look waits for
// it and finds the home gone, so the box stays an ordinary one.
func TestECSEC2UnlockedQuarantineWaitsForADetachUnderWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		defer func(d time.Duration) { quarantineLockBudget = d }(quarantineLockBudget)
		quarantineLockBudget = time.Second
		h, b, free, quarantine := unlockedQuarantine(t)
		done := make(chan struct{})
		b.ec2 = detachHook{ec2API: h.ec2, before: func() {
			go func() {
				defer close(done)
				quarantine()
			}()
			// Past the quarantine's wait for the mount lock, which this release holds.
			time.Sleep(releaseClaimBudget - time.Second)
		}}
		free()
		if err := b.releaseSlot(context.Background()); err != nil {
			t.Fatal(err)
		}
		<-done
		if got := instTag(h, "i-hot", EC2TagRole); got != ec2RoleSlot {
			t.Errorf("af-role = %q, want the released slot left alone", got)
		}
		if firstCall(ec2Calls(h), "StopInstances") >= 0 {
			t.Errorf("the released slot was stopped: %q", ec2Calls(h))
		}
		synctest.Wait()
	})
}

// A Start counted while the release waits for the claim lock keeps its home.
func TestECSEC2ReleaseLooksForAStartAgainUnderTheClaimLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		h, a, b, st := twoReplicas(t)
		homeOnSlot(h)
		a.sleep, a.leasePoll = sleepCtx, 100*time.Millisecond
		claim := homeLockClaim + a.base.name
		if ok, _ := st.AcquireCPLease(ctx, claim, "starting-cp", time.Hour); !ok {
			t.Fatal("seed lease")
		}
		released := make(chan error, 1)
		go func() { released <- a.releaseSlot(ctx) }()
		time.Sleep(30 * time.Second)
		if len(ssmCommands(h, "")) == 0 {
			t.Fatal("positive control: the release never reached the unmount")
		}
		if _, err := st.BumpCPCounter(ctx, homeStartGen+b.base.name); err != nil {
			t.Fatal(err)
		}
		if err := st.ReleaseCPLease(ctx, claim, "starting-cp"); err != nil {
			t.Fatal(err)
		}
		if err := <-released; !errors.Is(err, errSlotNotReady) || !strings.Contains(err.Error(), "was started again") {
			t.Errorf("err = %v, want the release to step aside", err)
		}
		if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-hot" {
			t.Errorf("the home was taken from a Start: %q", ec2Calls(h))
		}
		synctest.Wait()
	})
}

// With neither lock nothing keeps the home on the box, so the quarantine leaves it alone.
func TestECSEC2QuarantineWithNeitherLockTagsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, b, _, quarantine := unlockedQuarantine(t)
		if ok, _ := b.leases.AcquireCPLease(context.Background(), homeLockClaim+b.base.name, "other-cp", time.Hour); !ok {
			t.Fatal("seed lease")
		}
		quarantine()
		if got := instTag(h, "i-hot", EC2TagRole); got != ec2RoleSlot {
			t.Errorf("af-role = %q, want the slot left alone", got)
		}
		if firstCall(ec2Calls(h), "StopInstances") >= 0 {
			t.Errorf("the slot was stopped: %q", ec2Calls(h))
		}
		synctest.Wait()
	})
}

// The claim lease runs out by the clock while the last look is answered, before the timer that
// ends its context has run. The re-tag must not go out on it.
func TestECSEC2UnlockedQuarantineTagsNothingOnALapsedClaimLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _, _, quarantine := unlockedQuarantine(t)
		a := h.rt
		var lapsed atomic.Bool
		a.now = func() time.Time {
			if lapsed.Load() {
				return time.Now().Add(2 * homeLeaseTTL)
			}
			return time.Now()
		}
		a.ec2 = describeWrap{ec2API: h.ec2, describe: func(context.Context, *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error, bool) {
			lapsed.Store(true)
			return nil, nil, false
		}}
		quarantine()
		if !lapsed.Load() {
			t.Fatal("positive control: the box was never read")
		}
		if got := instTag(h, "i-hot", EC2TagRole); got != ec2RoleSlot {
			t.Errorf("af-role = %q, want the slot left alone", got)
		}
		synctest.Wait()
	})
}

// claimLapses keeps the claim lease from being renewed, and runs counted before each read of
// the Start count made while that lease is held.
type claimLapses struct {
	*fakeLeaseStore
	claim   string
	counted func()
}

func (s claimLapses) CPCounter(ctx context.Context, name string) (int64, error) {
	s.mu.Lock()
	_, held := s.leases[s.claim]
	s.mu.Unlock()
	if held {
		s.counted()
	}
	return s.fakeLeaseStore.CPCounter(ctx, name)
}

func (s claimLapses) RenewCPLease(ctx context.Context, name, holder string, ttl time.Duration) (bool, error) {
	if name == s.claim {
		return false, errors.New("the store does not answer")
	}
	return s.fakeLeaseStore.RenewCPLease(ctx, name, holder, ttl)
}

// Only the claim lease has run out, by the clock, when the release has read the Start count
// under it. The mount lease is still good, and that alone is not enough to detach on.
func TestECSEC2ReleaseDoesNotDetachOnALapsedClaimLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, a, _, st := twoReplicas(t)
		homeOnSlot(h)
		a.sleep = sleepCtx
		a.leaseTTL = 6 * time.Second
		var ahead atomic.Int64
		a.now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
		a.leases = claimLapses{fakeLeaseStore: st, claim: homeLockClaim + a.base.name, counted: func() {
			time.Sleep(4 * time.Second) // the mount lease is renewed meanwhile
			ahead.Store(int64(3 * time.Second))
		}}
		if err := a.releaseSlot(context.Background()); !errors.Is(err, errHomeLockLost) {
			t.Errorf("err = %v, want errHomeLockLost", err)
		}
		if ahead.Load() == 0 {
			t.Fatal("positive control: the count was never read under the claim lock")
		}
		if firstCall(ec2Calls(h), "DetachVolume") >= 0 {
			t.Errorf("detached on a lapsed lease: %q", ec2Calls(h))
		}
		synctest.Wait()
	})
}

// A detach AWS takes a minute to carry out gives the claim lock back, so that a Start or a Stop
// on another Control Plane can count itself. It keeps the mount lock until it has taken effect:
// a Start that mounted the home before that would lose it.
func TestECSEC2SlowDetachGivesBackTheClaimLockAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		h, a, b, _ := twoReplicas(t)
		homeOnSlot(h)
		a.sleep, b.sleep = sleepCtx, sleepCtx
		b.leasePoll = 100 * time.Millisecond
		sent := make(chan struct{})
		a.ec2 = detachHook{ec2API: h.ec2, before: func() {
			close(sent)
			time.Sleep(time.Minute)
		}}
		released := make(chan error, 1)
		go func() { released <- a.releaseSlot(ctx) }()
		<-sent
		began := time.Now()
		gen, err := b.beginStart(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if took := time.Since(began); took > releaseClaimBudget+time.Second {
			t.Errorf("the other Control Plane waited %s for the claim lock", took)
		}
		err = b.mountHome(ctx, ec2Placement{gen: gen, volumeID: "vol-1", instanceID: "i-hot"})
		if !errors.Is(err, errHomeLeftSlot) {
			t.Errorf("mount = %v, want errHomeLeftSlot", err)
		}
		if took := time.Since(began); took < time.Minute {
			t.Errorf("the mount got the lock after %s, before the detach had taken effect", took)
		}
		if len(ssmCommands(h, "af-mount ")) > 0 {
			t.Error("the home was mounted while its detach was on its way")
		}
		if err := <-released; err != nil {
			t.Errorf("release: %v", err)
		}
		synctest.Wait()
	})
}

// slowCount never answers a read of the Start count made while the claim lease is held.
type slowCount struct {
	*fakeLeaseStore
	claim string
	asked chan struct{}
}

func (s slowCount) CPCounter(ctx context.Context, name string) (int64, error) {
	s.mu.Lock()
	_, held := s.leases[s.claim]
	s.mu.Unlock()
	if !held {
		return s.fakeLeaseStore.CPCounter(ctx, name)
	}
	close(s.asked)
	<-ctx.Done()
	return 0, ctx.Err()
}

// A count the store does not answer, while it still renews the leases, does not keep the claim
// lock either, and the home stays where it is.
func TestECSEC2SlowStartCountGivesBackTheClaimLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, a, b, st := twoReplicas(t)
		homeOnSlot(h)
		a.sleep = sleepCtx
		b.leasePoll = 100 * time.Millisecond
		asked := make(chan struct{})
		a.leases = slowCount{st, homeLockClaim + a.base.name, asked}
		released := make(chan error, 1)
		go func() {
			released <- a.releaseSlot(withTasksGonePolls(context.Background(), tasksGoneOneLook))
		}()
		<-asked
		began := time.Now()
		if _, err := b.beginStart(context.Background()); err != nil {
			t.Error(err)
		}
		if took := time.Since(began); took > releaseClaimBudget+time.Second {
			t.Errorf("the other Control Plane waited %s for the claim lock", took)
		}
		if err := <-released; !errors.Is(err, errSlotNotReady) {
			t.Errorf("err = %v, want errSlotNotReady", err)
		}
		if firstCall(ec2Calls(h), "DetachVolume") >= 0 {
			t.Errorf("detached without a count: %q", ec2Calls(h))
		}
		synctest.Wait()
	})
}

// A Start that lands on the first candidate while the eviction waits for its claim lock keeps
// its home, and the eviction takes the next dormant slot.
func TestECSEC2EvictionGoesOnWhenTheVictimStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		h, a, b, st := twoReplicas(t)
		homeOnSlot(h)
		markDormant(h, "vol-1", 2*time.Hour)
		h.ec2.addHomeVolume("vol-3", "M-3", "af-ws-acme-carol", "ap-northeast-1a")
		h.ec2.addSlot("i-carol", "ap-northeast-1a", "m7i.large", true, false)
		h.ec2.attach("vol-3", "i-carol", time.Now())
		markDormant(h, "vol-3", time.Hour)
		a.sleep, a.leasePoll = sleepCtx, 100*time.Millisecond
		t.Cleanup(func() {
			homeMountLocks.Delete("A/af-ws-acme-carol")
			claimGenLocks.Delete("A/af-ws-acme-carol")
		})
		claim := homeLockClaim + b.base.name
		if ok, _ := st.AcquireCPLease(ctx, claim, "starting-cp", time.Hour); !ok {
			t.Fatal("seed lease")
		}
		go func() {
			time.Sleep(oneLookBudget / 2)
			if _, err := st.BumpCPCounter(ctx, homeStartGen+b.base.name); err != nil {
				t.Error(err)
			}
			if err := st.ReleaseCPLease(ctx, claim, "starting-cp"); err != nil {
				t.Error(err)
			}
		}()
		got, _, err := asBob(h).evictLongestIdle(ctx, "")
		if err != nil || got != "i-carol" {
			t.Errorf("evicted %q, %v; want the next dormant slot", got, err)
		}
		if on := attachedInstance(h.ec2.volumes["vol-1"]); on != "i-hot" {
			t.Errorf("the home was taken from a Start: %q", ec2Calls(h))
		}
		synctest.Wait()
	})
}
