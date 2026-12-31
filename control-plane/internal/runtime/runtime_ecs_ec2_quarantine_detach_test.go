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
	h.rt.ec2 = describeWrap{ec2API: h.ec2, describe: func(context.Context, *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error, bool) {
		// The first look, of stopIfQuarantined, still sees an ordinary running slot.
		if looks++; looks == 2 {
			h.ec2.setInstanceTag("i-bad", EC2TagRole, ec2RoleQuarantined)
			h.ec2.instances["i-bad"].State = &ec2types.InstanceState{Name: ec2types.InstanceStateNameStopping}
		}
		return nil, nil, false
	}}
	if err := h.rt.releaseSlot(context.Background()); !errors.Is(err, errQuarantinedSlotUp) {
		t.Errorf("err = %v, want errQuarantinedSlotUp", err)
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
	if !errors.Is(err, errQuarantinedSlotUp) {
		t.Fatalf("err = %v, want errQuarantinedSlotUp", err)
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
