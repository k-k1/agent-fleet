package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
)

// detachHook runs before a DetachVolume is carried out.
type detachHook struct {
	ec2API
	before func()
}

func (d detachHook) DetachVolume(ctx context.Context, in *ec2.DetachVolumeInput, o ...func(*ec2.Options)) (*ec2.DetachVolumeOutput, error) {
	d.before()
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
			slot, _, err := bob.evictLongestIdle(ctx, "")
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
		h, b, free, quarantine := unlockedQuarantine(t)
		done := make(chan struct{})
		b.ec2 = detachHook{ec2API: h.ec2, before: func() {
			go func() {
				defer close(done)
				quarantine()
			}()
			// Past the quarantine's wait for the mount lock, which this release holds.
			time.Sleep(quarantineLockBudget + 20*time.Second)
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
		if err := <-released; err == nil || !strings.Contains(err.Error(), "was started again") {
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
		synctest.Wait() // beginStart's own claim lease is given back in the background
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
