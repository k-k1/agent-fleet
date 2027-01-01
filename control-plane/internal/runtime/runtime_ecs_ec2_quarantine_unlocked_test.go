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

// asBobOn is bob's runtime on the Control Plane of e.
func asBobOn(e *ecsEC2Runtime) *ecsEC2Runtime {
	bob, base := *e, *e.base
	base.name, base.membershipID = "af-ws-acme-bob", "M-2"
	bob.base = &base
	return &bob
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
		bob := asBobOn(b)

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

// The other order: B's eviction is at a slow detach when A's quarantine gives up on the mount
// lock. The home still shows on the slot then, but it is on its way off, and B's Start gets the
// slot. The quarantine waits for the detach, finds the home gone and leaves the slot alone.
func TestECSEC2UnlockedQuarantineWaitsForADetachUnderWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		h, b, free, quarantine := unlockedQuarantine(t)
		markDormant(h, "vol-1", time.Hour)
		h.ec2.addHomeVolume("vol-2", "M-2", "af-ws-acme-bob", "ap-northeast-1a")
		done := make(chan struct{})
		b.ec2 = detachHook{ec2API: h.ec2, before: func() {
			go func() {
				defer close(done)
				quarantine()
			}()
			// Past the quarantine's wait for the mount lock, which this release holds.
			time.Sleep(quarantineLockBudget + 20*time.Second)
		}}
		// A tag call takes a moment, as the real one does.
		onQuarantineTag(h, func() { time.Sleep(time.Minute) })
		free()
		bob := asBobOn(b)
		slot, _, err := bob.evictLongestIdle(ctx, "")
		if err != nil || slot != "i-hot" {
			t.Fatalf("evicted %q, %v; want i-hot", slot, err)
		}
		if err := bob.attachHomeWithRetry(ctx, "vol-2", slot); err != nil {
			t.Fatal(err)
		}
		<-done
		if got := instTag(h, "i-hot", EC2TagRole); got != ec2RoleSlot {
			t.Errorf("af-role = %q, want B's slot left alone", got)
		}
		if firstCall(ec2Calls(h), "StopInstances") >= 0 {
			t.Errorf("B's slot was stopped: %q", ec2Calls(h))
		}
		synctest.Wait()
	})
}

// A Start counted while the release waits for the detach lock keeps its home.
func TestECSEC2ReleaseLooksForAStartAgainUnderTheDetachLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		h, a, b, st := twoReplicas(t)
		homeOnSlot(h)
		a.sleep, a.leasePoll = sleepCtx, 100*time.Millisecond
		lease := homeLockDetach + a.base.name
		if ok, _ := st.AcquireCPLease(ctx, lease, "starting-cp", time.Hour); !ok {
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
		if err := st.ReleaseCPLease(ctx, lease, "starting-cp"); err != nil {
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

// Without the detach lock nothing keeps the home on the box, and without the claim lock nobody
// can say whose Start it is, so the quarantine leaves the slot alone.
func TestECSEC2UnlockedQuarantineTagsNothingWithoutItsLocks(t *testing.T) {
	for _, lock := range []string{homeLockDetach, homeLockClaim} {
		t.Run(lock, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, b, _, quarantine := unlockedQuarantine(t)
				if ok, _ := b.leases.AcquireCPLease(context.Background(), lock+b.base.name, "other-cp", time.Hour); !ok {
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
		})
	}
}

// oneLapses never renews the lease called name, and runs counted before a read of the Start
// count made while the detach lease is held.
type oneLapses struct {
	*fakeLeaseStore
	name, detach string
	counted      func()
}

func (s oneLapses) CPCounter(ctx context.Context, name string) (int64, error) {
	s.mu.Lock()
	_, held := s.leases[s.detach]
	s.mu.Unlock()
	if held && s.counted != nil {
		s.counted()
	}
	return s.fakeLeaseStore.CPCounter(ctx, name)
}

func (s oneLapses) RenewCPLease(ctx context.Context, name, holder string, ttl time.Duration) (bool, error) {
	if name == s.name {
		return false, errors.New("the store does not answer")
	}
	return s.fakeLeaseStore.RenewCPLease(ctx, name, holder, ttl)
}

// lapseOne makes one lease of e run out by the clock when the returned function is called,
// before the timer that ends the lease's context has run. Every other lease is renewed.
func lapseOne(e *ecsEC2Runtime) func() {
	e.leaseTTL = 6 * time.Second
	var ahead atomic.Int64
	e.now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	return func() {
		if ahead.Load() == 0 {
			time.Sleep(4 * time.Second)
			ahead.Store(int64(3 * time.Second))
		}
	}
}

// One of the quarantine's leases runs out while the last look is answered. The re-tag must not
// go out on the other one alone.
func TestECSEC2UnlockedQuarantineTagsNothingOnALapsedLease(t *testing.T) {
	for _, lock := range []string{"none", homeLockDetach, homeLockClaim} {
		t.Run(lock, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, b, _, quarantine := unlockedQuarantine(t)
				a := h.rt
				a.leases = oneLapses{fakeLeaseStore: b.leases.(*fakeLeaseStore), name: lock + a.base.name}
				lapse := lapseOne(a)
				a.ec2 = describeWrap{ec2API: h.ec2, describe: func(context.Context, *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error, bool) {
					lapse()
					return nil, nil, false
				}}
				quarantine()
				want := ec2RoleSlot
				if lock == "none" {
					want = ec2RoleQuarantined // positive control
				}
				if got := instTag(h, "i-hot", EC2TagRole); got != want {
					t.Errorf("af-role = %q, want %q", got, want)
				}
				synctest.Wait()
			})
		})
	}
}

// One of the release's leases runs out while it reads the Start count for the last time. The
// other one alone is not enough to detach on.
func TestECSEC2ReleaseDoesNotDetachOnALapsedLease(t *testing.T) {
	for _, lock := range []string{"none", homeLockMount, homeLockDetach} {
		t.Run(lock, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, a, _, st := twoReplicas(t)
				homeOnSlot(h)
				a.sleep = sleepCtx
				a.leases = oneLapses{st, lock + a.base.name, homeLockDetach + a.base.name, lapseOne(a)}
				err := a.releaseSlot(context.Background())
				if lapsed := lock != "none"; errors.Is(err, errHomeLockLost) != lapsed {
					t.Errorf("err = %v, want a lost lock: %v", err, lapsed)
				} else if detached := firstCall(ec2Calls(h), "DetachVolume") >= 0; detached == lapsed {
					t.Errorf("detached = %v: %q", detached, ec2Calls(h))
				}
				synctest.Wait()
			})
		})
	}
}

// lateDetach is an EC2 that carries a detach out a minute after it was sent, whether or not the
// caller still waits for the answer.
type lateDetach struct {
	ec2API
	sent, landed chan struct{}
}

func (d lateDetach) DetachVolume(ctx context.Context, in *ec2.DetachVolumeInput, o ...func(*ec2.Options)) (*ec2.DetachVolumeOutput, error) {
	close(d.sent)
	go func() {
		defer close(d.landed)
		time.Sleep(time.Minute)
		_, _ = d.ec2API.DetachVolume(context.WithoutCancel(ctx), in, o...)
	}()
	select {
	case <-d.landed:
		return &ec2.DetachVolumeOutput{}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// A detach AWS takes a minute to carry out does not hold up the requests that count themselves, a
// Start and a Stop on another Control Plane. It keeps the mount lock until it has taken effect,
// also when the detach lease is lost meanwhile: a Start that mounted the home before that would
// lose it.
func TestECSEC2SlowUnlockedDetachKeepsTheMountLockAlone(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "both leases hold", true: "the detach lease is lost"}[lost], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				h, a, b, st := twoReplicas(t)
				homeOnSlot(h)
				a.sleep, b.sleep = sleepCtx, sleepCtx
				b.leasePoll = 100 * time.Millisecond
				if lost {
					a.leaseTTL = 6 * time.Second
					a.leases = oneLapses{fakeLeaseStore: st, name: homeLockDetach + a.base.name}
				}
				slow := lateDetach{h.ec2, make(chan struct{}), make(chan struct{})}
				a.ec2 = slow
				released := make(chan error, 1)
				go func() { released <- a.releaseSlot(ctx) }()
				<-slow.sent
				began := time.Now()
				gen, err := b.beginStart(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if took := time.Since(began); took > time.Second {
					t.Errorf("the other Control Plane's Start waited %s to count itself", took)
				}
				err = b.mountHome(ctx, ec2Placement{gen: gen, volumeID: "vol-1", instanceID: "i-hot"})
				if !errors.Is(err, errHomeLeftSlot) {
					t.Errorf("mount = %v, want errHomeLeftSlot", err)
				}
				if len(ssmCommands(h, "af-mount ")) > 0 {
					t.Error("the home was mounted while its detach was on its way")
				}
				if err := <-released; err != nil {
					t.Errorf("release: %v", err)
				}
				<-slow.landed
				synctest.Wait()
			})
		})
	}
}

// A Start that lands on the first candidate while the eviction waits for its detach lock keeps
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
			homeDetachLocks.Delete("A/af-ws-acme-carol")
			claimGenLocks.Delete("A/af-ws-acme-carol")
		})
		lease := homeLockDetach + b.base.name
		if ok, _ := st.AcquireCPLease(ctx, lease, "starting-cp", time.Hour); !ok {
			t.Fatal("seed lease")
		}
		go func() {
			time.Sleep(oneLookBudget / 2)
			if _, err := st.BumpCPCounter(ctx, homeStartGen+b.base.name); err != nil {
				t.Error(err)
			}
			if err := st.ReleaseCPLease(ctx, lease, "starting-cp"); err != nil {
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
