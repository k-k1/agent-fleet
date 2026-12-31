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
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// quarantineHarness is a home on a slot whose mount fails, with an umount that cannot show
// the home unused (the previous container still has it in its own mount namespace).
func quarantineHarness(t *testing.T) *ec2Harness {
	t.Helper()
	h := newEC2Harness(t)
	h.ec2.addHomeVolume("vol-1", "M-1", "af-ws-acme-alice", "ap-northeast-1a")
	h.ec2.addSlot("i-bad", "ap-northeast-1a", "m7i.large", true, false)
	h.ec2.attach("vol-1", "i-bad", time.Now())
	h.ci.registered["i-bad"] = true
	h.ssmc.fail["af-mount"] = true
	h.ssmc.fail["af-umount"] = true
	return h
}

// inBubble gives the harness's process-wide locks keys of their own: a lock's channel belongs
// to the synctest bubble it was made in, or keeps the clock from moving when made outside.
func inBubble(t *testing.T, h *ec2Harness) *ec2Harness {
	t.Helper()
	h.rt.replica = "bubble/"
	forget := func() {
		for _, name := range []string{"af-ws-acme-alice", "af-ws-acme-bob", "af-ws-acme-carol"} {
			startGen.Delete("bubble/" + name)
			homeMountLocks.Delete("bubble/" + name)
			claimGenLocks.Delete("bubble/" + name)
		}
	}
	forget()
	t.Cleanup(forget)
	return h
}

func quarantineBad(h *ec2Harness) {
	h.rt.quarantineSlot(context.Background(), ec2Placement{volumeID: "vol-1", instanceID: "i-bad"}, errors.New("mount failed"))
}

func TestECSEC2QuarantineKeepsAHomeThatMayBeInUse(t *testing.T) {
	h := quarantineHarness(t)
	h.ec2.stopHold = true // a graceful stop takes a while
	if err := h.rt.claim(context.Background(), "vol-1", "i-bad"); err != nil {
		t.Fatal(err)
	}
	quarantineBad(h)

	want := homeReleaseCommand("vol-1", "/af-home/M-1", slotMountInfo, slotSysBlock, slotXFSStats, slotBlockDir)
	if len(h.ssmc.scripts) == 0 || h.ssmc.scripts[0] != want {
		t.Fatalf("sent %q, want the umount with the live-home check", h.ssmc.scripts)
	}
	if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-bad" || callIndex(h, "DetachVolume") >= 0 {
		t.Fatalf("the home was taken from a box that may still use it: %q", h.ec2.calls)
	}
	if got := instTag(h, "i-bad", EC2TagRole); got != ec2RoleQuarantined {
		t.Errorf("af-role = %q, want %q", got, ec2RoleQuarantined)
	}
	if callIndex(h, "StopInstances i-bad") < 0 {
		t.Errorf("the box was not stopped: %q", h.ec2.calls)
	}
	if got := ec2TagValue(h.ec2.volumes["vol-1"].Tags, EC2TagClaim); got != "" {
		t.Errorf("the claim still pins the workspace to %s", got)
	}
}

// The owner's next Start moves the home off the quarantined box, but not before it has
// stopped, whether or not the quarantine's own stop reached it.
func TestECSEC2StartMovesAHomeOffAQuarantinedSlotOnceItStopped(t *testing.T) {
	for _, tc := range []struct {
		name       string
		stopFailed bool
	}{
		{"the box is still stopping", false},
		{"the stop never took", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := quarantineHarness(t)
			h.ec2.stopHold = true
			if tc.stopFailed {
				h.ec2.stopErr = errors.New("throttled")
			}
			quarantineBad(h)
			if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-bad" {
				t.Fatalf("positive control: the home is on %q", got)
			}
			h.ec2.stopErr = nil
			delete(h.ssmc.fail, "af-mount")
			delete(h.ssmc.fail, "af-umount")

			polls, sleeps := 0, 0
			h.rt.sleep = func(context.Context, time.Duration) error {
				if sleeps++; sleeps > 500 {
					return errors.New("still waiting")
				}
				if s := h.ec2.instances["i-bad"].State; s.Name == ec2types.InstanceStateNameStopping {
					if callIndex(h, "DetachVolume") >= 0 {
						t.Errorf("detached from a stopping box: %q", h.ec2.calls)
					}
					if polls++; polls == 3 {
						s.Name = ec2types.InstanceStateNameStopped
					}
				}
				return nil
			}
			if err := h.rt.releaseSlot(context.Background()); err != nil {
				t.Fatal(err)
			}
			if polls < 3 {
				t.Errorf("released after %d polls of a stopping box", polls)
			}
			if stop, detach := callIndex(h, "StopInstances i-bad"), callIndex(h, "DetachVolume"); stop < 0 || detach < stop {
				t.Errorf("want the stop before the detach: %q", h.ec2.calls)
			}
			if len(h.ssmc.denied) > 0 {
				t.Errorf("commands sent to a quarantined box: %q", h.ssmc.denied)
			}
			if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "" {
				t.Errorf("the home is still on %s", got)
			}
		})
	}
}

// A box that cannot be stopped keeps the home: there is no proof that nothing uses it.
func TestECSEC2ReleaseKeepsTheHomeWhenAQuarantinedSlotCannotStop(t *testing.T) {
	h := quarantineHarness(t)
	h.ec2.stopErr = errors.New("throttled")
	quarantineBad(h)
	if err := h.rt.releaseSlot(context.Background()); !errors.Is(err, h.ec2.stopErr) {
		t.Errorf("err = %v, want the failed stop", err)
	}
	if len(h.ssmc.denied) > 0 {
		t.Errorf("commands sent to a quarantined box: %q", h.ssmc.denied)
	}
	if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-bad" {
		t.Errorf("the home was detached from a running box (now on %q)", got)
	}
}

// The quarantine without the mount lock can stop the box between two of the release's reads.
// `stopping` after `running` is not `stopped`.
func TestECSEC2ReleaseTakesOnlyStoppedForStopped(t *testing.T) {
	h := quarantineHarness(t)
	delete(h.ssmc.fail, "af-umount")
	h.ec2.stopHold = true
	looks := 0
	h.rt.ec2 = describeWrap{ec2API: h.ec2, describe: func(_ context.Context, in *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error, bool) {
		if len(in.InstanceIds) != 1 {
			return nil, nil, false
		}
		// The first look at the box still sees an ordinary running slot.
		if looks++; looks == 2 {
			h.ec2.setInstanceTag("i-bad", EC2TagRole, ec2RoleQuarantined)
			h.ec2.instances["i-bad"].State = &ec2types.InstanceState{Name: ec2types.InstanceStateNameStopping}
		}
		return nil, nil, false
	}}
	if err := h.rt.releaseSlot(context.Background()); !errors.Is(err, errSlotNotReady) {
		t.Errorf("err = %v, want errSlotNotReady", err)
	}
	if looks < 2 {
		t.Fatal("positive control: the box never changed under the release")
	}
	if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-bad" {
		t.Errorf("detached from a stopping box: %q", ec2Calls(h))
	}
}

// An unreadable box is neither unmounted nor detached from.
func TestECSEC2ReleaseStopsAtAnUnreadableSlot(t *testing.T) {
	h := quarantineHarness(t)
	down := errors.New("throttled")
	h.rt.ec2 = describeWrap{ec2API: h.ec2, describe: func(context.Context, *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error, bool) {
		return nil, down, true
	}}
	if err := h.rt.releaseSlot(context.Background()); !errors.Is(err, down) {
		t.Errorf("err = %v, want the failed read", err)
	}
	wantHomeUntouched(t, h)
}

// The member's own Start, with a task ECS never reports STOPPED and a quarantine whose stop
// failed: it stops the box itself, then attaches, mounts and starts the service elsewhere.
func TestECSEC2StartRecoversAKeptHomeWithAStuckTask(t *testing.T) {
	ctx := context.Background()
	h := quarantineHarness(t)
	h.ecs.services["af-ws-acme-alice"] = ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 0}
	h.ci.stopping = []ecstypes.Task{{
		TaskArn: aws.String("arn:task/old"), LastStatus: aws.String("STOPPING"), DesiredStatus: aws.String("STOPPED"),
		ContainerInstanceArn: aws.String("arn:ci/i-bad"),
	}}
	h.ec2.stopErr = errors.New("throttled")
	if err := h.rt.Start(ctx); err == nil {
		t.Fatal("positive control: the first Start must fail; the mount does")
	}
	if got := instTag(h, "i-bad", EC2TagRole); got != ec2RoleQuarantined || attachedInstance(h.ec2.volumes["vol-1"]) != "i-bad" {
		t.Fatalf("positive control: role %q, home on %q", got, attachedInstance(h.ec2.volumes["vol-1"]))
	}
	h.ec2.stopErr = nil
	delete(h.ssmc.fail, "af-mount")
	delete(h.ssmc.fail, "af-umount")
	h.rt.sleep = func(context.Context, time.Duration) error {
		h.ec2.mu.Lock()
		defer h.ec2.mu.Unlock()
		if i := h.ec2.instances["i-new1"]; i != nil {
			i.State = &ec2types.InstanceState{Name: ec2types.InstanceStateNameRunning}
			h.ci.registered["i-new1"] = true
		}
		return nil
	}
	if err := h.rt.Start(ctx); err != nil {
		t.Fatalf("second Start: %v", err)
	}
	for i := 0; i < 5 && len(h.deferred) > 0; i++ {
		h.rt.sleep(ctx, 0)
		h.runDeferred(ctx)
	}
	if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-new1" {
		t.Fatalf("the home is on %q, want i-new1: %q", got, ec2Calls(h))
	}
	calls := ec2Calls(h)
	stop, detach, attach := firstCall(calls, "StopInstances i-bad"), firstCall(calls, "DetachVolume"), firstCall(calls, "AttachVolume")
	if stop < 0 || detach < stop || attach < detach {
		t.Errorf("want stop, detach, attach in this order: %q", calls)
	}
	if got := h.ecs.services["af-ws-acme-alice"].DesiredCount; got != 1 {
		t.Errorf("desired count = %d, want the service started", got)
	}
	if len(h.ssmc.denied) > 0 {
		t.Errorf("commands sent to a quarantined box: %q", h.ssmc.denied)
	}
}

// SSM took the umount and never says how it ended. Its lock is kept until the command can no
// longer run, which must not hold back the re-tag, the claim or the stop.
func TestECSEC2QuarantineStopsTheSlotWhenSSMNeverAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		h, a, _, _ := twoReplicas(t)
		homeOnSlot(h)
		a.sleep = sleepCtx
		a.leasePoll = time.Second
		h.ssmc.status = func(cmd string) string {
			if strings.HasPrefix(cmd, "af-umount ") {
				return "InProgress"
			}
			return ""
		}
		gen, err := a.beginStart(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.claim(ctx, "vol-1", "i-hot"); err != nil {
			t.Fatal(err)
		}
		hook := &ctxStopHook{ec2API: h.ec2}
		a.ec2 = hook
		start := time.Now()
		a.quarantineSlot(ctx, ec2Placement{gen: gen, volumeID: "vol-1", instanceID: "i-hot"}, errors.New("mount failed"))
		if took := time.Since(start); took < quarantineUmountBudget || took > quarantineUmountBudget+30*time.Second {
			t.Errorf("took %s, want the umount budget and little more", took)
		}
		if !hook.stopped.Load() {
			t.Error("the slot was not stopped")
		}
		if got := instTag(h, "i-hot", EC2TagRole); got != ec2RoleQuarantined {
			t.Errorf("af-role = %q", got)
		}
		if got := ec2TagValue(h.ec2.volumes["vol-1"].Tags, EC2TagClaim); got != "" {
			t.Errorf("the claim on %s was kept", got)
		}
		if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-hot" {
			t.Errorf("detached without knowing how the umount ended: %q", ec2Calls(h))
		}
		time.Sleep(15 * time.Minute) // lets the lock's own wait for the command end
	})
}

// A release with somewhere else to go does not wait for the box: it sends the stop, and a
// later pass takes the home.
func TestECSEC2OneLookReleaseDoesNotWaitForAQuarantinedSlot(t *testing.T) {
	h := quarantineHarness(t)
	h.ec2.stopHold = true
	h.ec2.setInstanceTag("i-bad", EC2TagRole, ec2RoleQuarantined)
	h.rt.sleep = func(context.Context, time.Duration) error {
		t.Error("waited")
		return nil
	}
	err := h.rt.releaseSlot(withTasksGonePolls(context.Background(), tasksGoneOneLook))
	if !errors.Is(err, errSlotNotReady) {
		t.Fatalf("err = %v, want errSlotNotReady", err)
	}
	if callIndex(h, "StopInstances i-bad") < 0 || callIndex(h, "DetachVolume") >= 0 {
		t.Errorf("want the stop alone: %q", h.ec2.calls)
	}
}

// Its owner's Start quarantined the victim after the candidates were read. The release still
// frees the home, but the box must not be handed to the member who asked for room.
func TestECSEC2EvictionDoesNotReuseASlotQuarantinedMeanwhile(t *testing.T) {
	h := drainingHarness(t, "STOPPED")
	markDormant(h, "vol-1", 2*time.Hour)
	quarantined := false
	h.rt.ec2 = describeWrap{ec2API: h.ec2, describe: func(_ context.Context, in *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error, bool) {
		if len(in.InstanceIds) == 1 && !quarantined { // the release's first look at the victim
			quarantined = true
			h.ec2.setInstanceTag("i-slot", EC2TagRole, ec2RoleQuarantined)
			h.ec2.instances["i-slot"].State = &ec2types.InstanceState{Name: ec2types.InstanceStateNameStopped}
		}
		return nil, nil, false
	}}
	got, _, err := asBob(h).evictLongestIdle(context.Background(), "")
	if !quarantined {
		t.Fatal("positive control: the victim was never looked at")
	}
	if got != "" || err == nil {
		t.Errorf("evicted %q, %v; want the quarantined slot refused with a reason", got, err)
	}
}

// A newer Start during the release of a stopped box: nothing was unmounted, and the box takes
// no command, so there is nothing to mount back.
func TestECSEC2OvertakenReleaseOfAStoppedSlotSendsNoCommand(t *testing.T) {
	ctx := context.Background()
	h, a, _, _ := twoReplicas(t)
	homeOnSlot(h)
	h.ec2.setInstanceTag("i-hot", EC2TagRole, ec2RoleQuarantined)
	h.ec2.instances["i-hot"].State = &ec2types.InstanceState{Name: ec2types.InstanceStateNameStopping}
	overtaken, sleeps := false, 0
	a.sleep = func(context.Context, time.Duration) error {
		if sleeps++; sleeps > 500 {
			return errors.New("still waiting")
		}
		if !overtaken {
			overtaken = true
			if _, err := a.beginStart(ctx); err != nil {
				t.Error(err)
			}
			h.ec2.instances["i-hot"].State = &ec2types.InstanceState{Name: ec2types.InstanceStateNameStopped}
		}
		return nil
	}
	if err := a.releaseSlot(ctx); err == nil || !overtaken {
		t.Errorf("err = %v, overtaken = %v; want the release given up", err, overtaken)
	}
	if n := len(h.ssmc.commands) + len(h.ssmc.denied); n > 0 {
		t.Errorf("%d commands sent to a stopped box", n)
	}
	if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-hot" {
		t.Errorf("detached under a newer Start: %q", ec2Calls(h))
	}
}

// A's mount failed, and before A's quarantine ran, B's eviction took A's home off the box and
// put B's on it. A's late quarantine must not touch what is B's now, with or without the lock.
func TestECSEC2LateQuarantineLeavesASlotGivenToAnotherMember(t *testing.T) {
	for _, locked := range []bool{true, false} {
		t.Run(map[bool]string{true: "with the lock", false: "without the lock"}[locked], func(t *testing.T) {
			ctx := context.Background()
			h, a, _, st := twoReplicas(t)
			homeOnSlot(h)
			gen, err := a.beginStart(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.releaseSlotSince(ctx, gen); err != nil {
				t.Fatal(err)
			}
			h.ec2.addHomeVolume("vol-2", "M-2", "af-ws-acme-bob", "ap-northeast-1a")
			h.ec2.attach("vol-2", "i-hot", time.Now())
			if !locked {
				defer func(d time.Duration) { quarantineLockBudget = d }(quarantineLockBudget)
				quarantineLockBudget = 50 * time.Millisecond
				st.mu.Lock()
				delete(st.leases, homeLockMount+a.base.name)
				st.mu.Unlock()
				if ok, _ := st.AcquireCPLease(ctx, homeLockMount+a.base.name, "other-cp", time.Hour); !ok {
					t.Fatal("seed lease")
				}
			}
			sent := len(h.ssmc.commands)
			a.quarantineSlot(ctx, ec2Placement{gen: gen, volumeID: "vol-1", instanceID: "i-hot"}, errors.New("mount failed"))
			if got := instTag(h, "i-hot", EC2TagRole); got != ec2RoleSlot {
				t.Errorf("af-role = %q, want B's slot left alone", got)
			}
			if callIndex(h, "StopInstances") >= 0 || len(h.ssmc.commands) != sent {
				t.Errorf("B's slot was stopped or unmounted from: %q", ec2Calls(h))
			}
		})
	}
}

// The re-tag can land after the evictor's last look at the released box, so the placement
// looks at the role again around its attach.
func TestECSEC2PlacementRefusesASlotQuarantinedAfterItsRelease(t *testing.T) {
	h := quarantineHarness(t)
	if h.rt.slotNowReserved(context.Background(), "i-bad") {
		t.Fatal("positive control: an ordinary slot is refused")
	}
	h.ec2.setInstanceTag("i-bad", EC2TagRole, ec2RoleQuarantined)
	if !h.rt.slotNowReserved(context.Background(), "i-bad") {
		t.Error("a quarantined slot can be placed on")
	}
}

// The stop goes out before the claim is dropped, so a tag call that hangs does not cost it.
func TestECSEC2QuarantineStopsTheSlotBeforeASlowUnclaim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		h := inBubble(t, quarantineHarness(t))
		if err := h.rt.claim(ctx, "vol-1", "i-bad"); err != nil {
			t.Fatal(err)
		}
		hung := false
		h.rt.ec2 = hangUntag{ec2API: h.ec2, key: EC2TagClaim, hung: &hung}
		quarantineBad(h)
		if !hung {
			t.Fatal("positive control: the claim's tag call never hung")
		}
		if callIndex(h, "StopInstances i-bad") < 0 {
			t.Errorf("the slot was not stopped: %q", h.ec2.calls)
		}
	})
}

// hangUntag holds the DeleteTags of key until its context ends, and fails later calls whose
// context has ended the way the SDK does.
type hangUntag struct {
	ec2API
	key  string
	hung *bool
}

func (w hangUntag) DeleteTags(ctx context.Context, in *ec2.DeleteTagsInput, o ...func(*ec2.Options)) (*ec2.DeleteTagsOutput, error) {
	for _, tag := range in.Tags {
		if aws.ToString(tag.Key) == w.key {
			*w.hung = true
			<-ctx.Done()
			return nil, ctx.Err()
		}
	}
	return w.ec2API.DeleteTags(ctx, in, o...)
}

func (w hangUntag) StopInstances(ctx context.Context, in *ec2.StopInstancesInput, o ...func(*ec2.Options)) (*ec2.StopInstancesOutput, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return w.ec2API.StopInstances(ctx, in, o...)
}

// A quarantined slot whose stop is refused, or whose lock is held, is no reason to give up:
// the eviction goes on to the next dormant slot.
func TestECSEC2EvictionPassesOverASlotThatCannotBeReleased(t *testing.T) {
	for _, tc := range []string{"the stop is refused", "the lock is held", "its home has left it"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := inBubble(t, drainingHarness(t, "STOPPED"))
				markDormant(h, "vol-1", 2*time.Hour)
				h.ec2.addHomeVolume("vol-3", "M-3", "af-ws-acme-carol", "ap-northeast-1a")
				h.ec2.addSlot("i-carol", "ap-northeast-1a", "m7i.large", true, false)
				h.ec2.attach("vol-3", "i-carol", time.Now())
				markDormant(h, "vol-3", time.Hour)
				if tc == "the lock is held" {
					_, unlock, err := h.rt.lockHome(context.Background(), homeLockMount)
					if err != nil {
						t.Fatal(err)
					}
					defer unlock()
				} else {
					if tc == "the stop is refused" {
						h.ec2.stopErr = errors.New("throttled")
					}
					first := true
					h.rt.ec2 = describeWrap{ec2API: h.ec2, describe: func(_ context.Context, in *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error, bool) {
						if len(in.InstanceIds) == 1 && first {
							first = false
							h.ec2.setInstanceTag("i-slot", EC2TagRole, ec2RoleQuarantined)
							if tc == "its home has left it" {
								h.ec2.instances["i-slot"].BlockDeviceMappings = homeDeviceMapping("vol-9")
							}
						}
						return nil, nil, false
					}}
				}
				start := time.Now()
				got, _, err := asBob(h).evictLongestIdle(context.Background(), "")
				if err != nil || got != "i-carol" {
					t.Errorf("evicted %q, %v; want the next dormant slot", got, err)
				}
				if took := time.Since(start); took > 10*time.Second {
					t.Errorf("took %s on the request's thread", took)
				}
				if callIndex(h, "StopInstances") >= 0 {
					t.Errorf("stopped a slot: %q", h.ec2.calls)
				}
				if h.ec2.volumes["vol-1"].Attachments == nil {
					t.Error("the first home was detached")
				}
			})
		})
	}
}

// The stop is not the release's to send while the service is wanted up, or a rescue holds
// the home.
func TestECSEC2ReleaseDoesNotStopAQuarantinedSlotItMayNotTake(t *testing.T) {
	for _, tc := range []string{"the service is wanted", "a rescue holds the home"} {
		t.Run(tc, func(t *testing.T) {
			h := quarantineHarness(t)
			h.ec2.setInstanceTag("i-bad", EC2TagRole, ec2RoleQuarantined)
			if tc == "the service is wanted" {
				h.ecs.services["af-ws-acme-alice"] = ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 1}
			} else {
				h.ec2.setInstanceTag("i-bad", ec2TagRescue, "vol-1/unreadable")
			}
			err := h.rt.releaseSlot(context.Background())
			if err == nil || (tc != "the service is wanted" && !errors.Is(err, ErrReleaseFenced)) {
				t.Errorf("err = %v", err)
			}
			if callIndex(h, "StopInstances") >= 0 {
				t.Errorf("stopped: %q", h.ec2.calls)
			}
			wantHomeUntouched(t, h)
		})
	}
}

// R1 read A's home on the slot, then paused. Meanwhile the home left, the slot went to B, and
// A's late quarantine re-tagged it. R1's stop must not reach B's box, from either place.
func TestECSEC2ReleaseDoesNotStopASlotItsHomeLeft(t *testing.T) {
	for _, tc := range []struct {
		name string
		look int // the read of the box before which it changes hands
	}{{"before the wait for the tasks", 1}, {"under the mount lock", 2}} {
		t.Run(tc.name, func(t *testing.T) {
			h := quarantineHarness(t)
			h.ec2.addHomeVolume("vol-2", "M-2", "af-ws-acme-bob", "ap-northeast-1a")
			looks := 0
			h.rt.ec2 = describeWrap{ec2API: h.ec2, describe: func(_ context.Context, in *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error, bool) {
				if len(in.InstanceIds) != 1 {
					return nil, nil, false
				}
				if looks++; looks == tc.look {
					h.ec2.volumes["vol-1"].Attachments = nil
					h.ec2.attach("vol-2", "i-bad", time.Now())
					h.ec2.setInstanceTag("i-bad", EC2TagRole, ec2RoleQuarantined)
				}
				return nil, nil, false
			}}
			if err := h.rt.releaseSlot(context.Background()); !errors.Is(err, errHomeLeftSlot) {
				t.Errorf("err = %v, want errHomeLeftSlot", err)
			}
			if callIndex(h, "StopInstances") >= 0 {
				t.Errorf("B's slot was stopped: %q", h.ec2.calls)
			}
		})
	}
}

// volumeReads fails the reads of one volume by id that fail names, by their number.
type volumeReads struct {
	ec2API
	n    *int
	fail func(n int) bool
}

func (w volumeReads) DescribeVolumes(ctx context.Context, in *ec2.DescribeVolumesInput, o ...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error) {
	if len(in.VolumeIds) == 1 {
		if *w.n++; w.fail(*w.n) {
			return nil, errors.New("throttled")
		}
	}
	return w.ec2API.DescribeVolumes(ctx, in, o...)
}

// A quarantine that cannot read where the home is, or cannot re-tag the slot, cannot tell
// whose box it is and leaves it running. The claim goes all the same.
func TestECSEC2QuarantineStopsNothingItCannotShowIsItsOwn(t *testing.T) {
	for _, tc := range []struct {
		name     string
		locked   bool
		fail     func(int) bool
		retagErr bool
		stopped  bool
	}{
		{"one throttled read is read again", true, func(n int) bool { return n == 1 }, false, true},
		{"with the lock, the home cannot be read", true, func(int) bool { return true }, false, false},
		{"without the lock, it cannot be read before the re-tag", false, func(int) bool { return true }, false, false},
		{"without the lock, it cannot be read after the re-tag", false, func(n int) bool { return n > 1 }, false, false},
		{"with the lock, the re-tag fails", true, func(int) bool { return false }, true, false},
		{"without the lock, the re-tag fails", false, func(int) bool { return false }, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h, a, _, st := twoReplicas(t)
			homeOnSlot(h)
			gen, err := a.beginStart(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.claim(ctx, "vol-1", "i-hot"); err != nil {
				t.Fatal(err)
			}
			if tc.retagErr {
				h.ec2.createTagsErr = map[string]error{ec2TagQuarantineReason: errors.New("throttled")}
			}
			if !tc.locked {
				defer func(d time.Duration) { quarantineLockBudget = d }(quarantineLockBudget)
				quarantineLockBudget = 50 * time.Millisecond
				if ok, _ := st.AcquireCPLease(ctx, homeLockMount+a.base.name, "other-cp", time.Hour); !ok {
					t.Fatal("seed lease")
				}
			}
			reads := 0
			a.ec2 = volumeReads{ec2API: h.ec2, n: &reads, fail: tc.fail}
			a.quarantineSlot(ctx, ec2Placement{gen: gen, volumeID: "vol-1", instanceID: "i-hot"}, errors.New("mount failed"))
			if reads == 0 {
				t.Fatal("positive control: the home was never read")
			}
			if got := callIndex(h, "StopInstances") >= 0; got != tc.stopped {
				t.Errorf("stopped = %v, want %v: %q", got, tc.stopped, ec2Calls(h))
			}
			if got := ec2TagValue(h.ec2.volumes["vol-1"].Tags, EC2TagClaim); got != "" {
				t.Errorf("the claim on %s was kept", got)
			}
		})
	}
}

// hangStop never answers a stop until its caller gives up.
type hangStop struct{ ec2API }

func (hangStop) StopInstances(ctx context.Context, _ *ec2.StopInstancesInput, _ ...func(*ec2.Options)) (*ec2.StopInstancesOutput, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestECSEC2OneLookReleaseGivesUpOnAStopNobodyAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := inBubble(t, quarantineHarness(t))
		h.ec2.setInstanceTag("i-bad", EC2TagRole, ec2RoleQuarantined)
		h.rt.ec2 = hangStop{ec2API: h.ec2}
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		start := time.Now()
		err := h.rt.releaseSlot(withTasksGonePolls(ctx, tasksGoneOneLook))
		if !errors.Is(err, errSlotNotReady) {
			t.Errorf("err = %v, want errSlotNotReady", err)
		}
		if took := time.Since(start); took > 2*oneLookBudget {
			t.Errorf("took %s", took)
		}
	})
}

// The one-look bounds are for a quarantined slot. An ordinary one that is on its way to
// `stopped` is waited for, or the only slot an eviction could take would fail the Start.
func TestECSEC2OneLookReleaseWaitsForAnOrdinaryStoppingSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := inBubble(t, quarantineHarness(t))
		h.rt.sleep = sleepCtx
		h.ec2.instances["i-bad"].State = &ec2types.InstanceState{Name: ec2types.InstanceStateNameStopping}
		time.AfterFunc(time.Minute, func() {
			h.ec2.mu.Lock()
			defer h.ec2.mu.Unlock()
			h.ec2.instances["i-bad"].State = &ec2types.InstanceState{Name: ec2types.InstanceStateNameStopped}
		})
		if err := h.rt.releaseSlot(withTasksGonePolls(context.Background(), tasksGoneOneLook)); err != nil {
			t.Fatal(err)
		}
		wantReleased(t, h)
	})
}

// The volume's view is stale: it still names a slot whose instance already lists another
// home, or lists none. Neither shows that the slot is this home's to stop.
func TestECSEC2ReleaseDoesNotStopOnAStaleVolumeView(t *testing.T) {
	for _, tc := range []struct {
		name string
		maps []ec2types.InstanceBlockDeviceMapping
		left bool
	}{
		{"another home is listed", homeDeviceMapping("vol-2"), true},
		{"no home is listed", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := quarantineHarness(t)
			h.ec2.setInstanceTag("i-bad", EC2TagRole, ec2RoleQuarantined)
			h.ec2.instances["i-bad"].BlockDeviceMappings = tc.maps
			if err := h.rt.releaseSlot(context.Background()); err == nil || errors.Is(err, errHomeLeftSlot) != tc.left {
				t.Errorf("err = %v, want errHomeLeftSlot: %v", err, tc.left)
			}
			if callIndex(h, "StopInstances") >= 0 {
				t.Errorf("stopped: %q", h.ec2.calls)
			}
		})
	}
}

// A read of the slot that never answers costs a one-look release its budget, not the Start's.
func TestECSEC2OneLookReleaseGivesUpOnAReadNobodyAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := inBubble(t, quarantineHarness(t))
		looks := 0
		h.rt.ec2 = describeWrap{ec2API: h.ec2, describe: func(c context.Context, in *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error, bool) {
			if len(in.InstanceIds) != 1 {
				return nil, nil, false
			}
			if looks++; looks == 1 {
				return nil, nil, false
			}
			<-c.Done()
			return nil, c.Err(), true
		}}
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		start := time.Now()
		err := h.rt.releaseSlot(withTasksGonePolls(ctx, tasksGoneOneLook))
		if took := time.Since(start); !errors.Is(err, errSlotNotReady) || took > 2*oneLookBudget {
			t.Errorf("err = %v after %s, want errSlotNotReady at once", err, took)
		}
	})
}
