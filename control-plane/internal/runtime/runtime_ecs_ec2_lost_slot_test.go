package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// neverStops takes a stop, forced or not, and leaves the box `stopping`.
type neverStops struct {
	ec2API
	h *ec2Harness
}

func (w neverStops) StopInstances(ctx context.Context, in *ec2.StopInstancesInput, o ...func(*ec2.Options)) (*ec2.StopInstancesOutput, error) {
	out, err := w.ec2API.StopInstances(ctx, in, o...)
	for _, id := range in.InstanceIds {
		w.h.ec2.instances[id].State = &ec2types.InstanceState{Name: ec2types.InstanceStateNameStopping}
	}
	return out, err
}

// detachRefused fails every DetachVolume; gone says whether the home is off the box all the same.
type detachRefused struct {
	ec2API
	gone bool
}

func (w detachRefused) DetachVolume(ctx context.Context, in *ec2.DetachVolumeInput, o ...func(*ec2.Options)) (*ec2.DetachVolumeOutput, error) {
	if w.gone {
		_, _ = w.ec2API.DetachVolume(ctx, in, o...)
	}
	return nil, errors.New("IncorrectState")
}

// lostSlotStart runs a Start on a lost slot with a healthy spare beside it.
func lostSlotStart(t *testing.T, h *ec2Harness) {
	t.Helper()
	t.Cleanup(func() { h.rt.setPhase("") })
	h.ec2.addSlot("i-good", "ap-northeast-1a", "m7i.large", true, false)
	h.ci.registered["i-good"] = true
	if err := h.rt.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.runDeferred(context.Background())
}

// A home comes off a lost slot only once the box reads stopped: the cluster not reaching it says
// nothing about the kernel or the container, which may still be writing. Until then the Start
// ends with a reason, and a later one moves the home.
func TestECSEC2LostSlotKeepsTheHomeUntilItStopped(t *testing.T) {
	for _, tc := range []struct {
		name string
		eni  bool
		wrap func(*ec2Harness)
	}{
		{"it never leaves stopping", false, func(h *ec2Harness) { h.rt.ec2 = neverStops{h.ec2, h} }},
		{"it holds a task ENI and never leaves stopping", true, func(h *ec2Harness) { h.rt.ec2 = neverStops{h.ec2, h} }},
		{"the stop is refused", false, func(h *ec2Harness) { h.ec2.stopErr = errors.New("throttled") }},
		{"the detach is refused", false, func(h *ec2Harness) { h.rt.ec2 = detachRefused{h.ec2, false} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := wedgedSlotHarness(t)
			h.ci.stickyENI = tc.eni
			tc.wrap(h)
			lostSlotStart(t, h)

			if callIndex(h, "DetachVolume") >= 0 {
				t.Errorf("detached from a slot that had not stopped: %q", h.ec2.calls)
			}
			if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-dead" {
				t.Fatalf("the home is on %q, want i-dead", got)
			}
			if len(h.ci.deregistered) != 1 {
				t.Errorf("deregistered = %v, want the lost slot once", h.ci.deregistered)
			}
			if phase := h.rt.BootPhase(); !strings.HasPrefix(phase, blockedPhasePrefix+homeKeptWhy) {
				t.Errorf("phase = %q, want the reason the start ended", phase)
			}
			if got := ec2TagValue(h.ec2.volumes["vol-1"].Tags, EC2TagClaim); got != "" {
				t.Errorf("the claim on %s was kept, so the member cannot start again", got)
			}

			h.rt.ec2, h.ec2.stopErr = h.ec2, nil
			h.ec2.instances["i-dead"].State = &ec2types.InstanceState{Name: ec2types.InstanceStateNameStopped}
			if err := h.rt.Start(context.Background()); err != nil {
				t.Fatalf("the later start: %v", err)
			}
			h.runDeferred(context.Background())
			if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-good" {
				t.Errorf("after the box stopped the home is on %q, want i-good", got)
			}
			if callIndex(h, "DetachVolume vol-1 force") >= 0 {
				t.Errorf("the home was forced off: %q", h.ec2.calls)
			}
		})
	}
}

// The background budget often ends during the wait for the stop. The reason is still written.
func TestECSEC2LostSlotSaysWhyWhenTheBudgetEnds(t *testing.T) {
	h := wedgedSlotHarness(t)
	h.rt.ec2 = neverStops{h.ec2, h}
	t.Cleanup(func() { h.rt.setPhase("") })
	if err := h.rt.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.rt.sleep = func(c context.Context, _ time.Duration) error {
		if callIndex(h, "StopInstances i-dead") >= 0 {
			cancel()
		}
		return c.Err()
	}
	h.runDeferred(ctx)
	if ctx.Err() == nil {
		t.Fatal("positive control: the budget never ended")
	}
	if phase := h.rt.BootPhase(); !strings.HasPrefix(phase, blockedPhasePrefix+homeKeptWhy) {
		t.Errorf("phase = %q, want the reason the start ended", phase)
	}
	if got := ec2TagValue(h.ec2.volumes["vol-1"].Tags, EC2TagClaim); got != "" {
		t.Errorf("the claim on %s was kept", got)
	}
}

// A detach that answers an error with the home off the box has done its work.
func TestECSEC2LostSlotTakesAnErrorOfADoneDetach(t *testing.T) {
	h := wedgedSlotHarness(t)
	h.rt.ec2 = detachRefused{h.ec2, true}
	lostSlotStart(t, h)
	if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-good" {
		t.Errorf("the home is on %q, want i-good", got)
	}
}

// The claim can expire during the wait for the registration, and an eviction then hands the box
// to another member without raising this one's Start count. Such a box is not torn down. Nor is
// one that cannot be shown to hold the home, or that could not be re-tagged.
func TestECSEC2LostSlotTearsDownOnlyItsOwn(t *testing.T) {
	const want = "i-dead"
	for _, tc := range []struct {
		name  string
		setup func(h *ec2Harness)
		kept  bool
		role  string
	}{
		{"the home left before the re-tag", func(h *ec2Harness) { h.ec2.volumes["vol-1"].Attachments = nil }, false, ec2RoleSlot},
		{"the home left beside the re-tag", func(h *ec2Harness) {
			h.ec2.onCreateTags = func(_ context.Context, in *ec2.CreateTagsInput) {
				if in.Resources[0] == want {
					h.ec2.volumes["vol-1"].Attachments = nil
				}
			}
		}, false, ec2RoleQuarantined},
		{"the home cannot be read", func(h *ec2Harness) {
			h.rt.ec2 = volumeReads{ec2API: h.ec2, n: new(int), fail: func(int) bool { return true }}
		}, true, ec2RoleSlot},
		{"the re-tag fails", func(h *ec2Harness) {
			h.ec2.createTagsErr = map[string]error{ec2TagQuarantineReason: errors.New("throttled")}
		}, true, ec2RoleSlot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := wedgedSlotHarness(t)
			gen, err := h.rt.beginStart(ctx)
			if err != nil {
				t.Fatal(err)
			}
			tc.setup(h)
			err = h.rt.abandonLostSlot(ctx, ec2Placement{gen: gen, volumeID: "vol-1", instanceID: want}, errSlotLost)
			if tc.kept != errors.Is(err, errHomeKept) || (!tc.kept && err != nil) {
				t.Errorf("err = %v, want errHomeKept: %v", err, tc.kept)
			}
			if callIndex(h, "StopInstances") >= 0 || callIndex(h, "DetachVolume") >= 0 || len(h.ci.deregistered) > 0 {
				t.Errorf("torn down: %q, deregistered %v", h.ec2.calls, h.ci.deregistered)
			}
			if role := ec2TagValue(h.ec2.instances[want].Tags, EC2TagRole); role != tc.role {
				t.Errorf("af-role = %q, want %q", role, tc.role)
			}
		})
	}
}

// A lost slot found on the request's own thread ends the same way, with the reason kept.
func TestECSEC2LostSlotFoundInlineSaysWhy(t *testing.T) {
	h := wedgedSlotHarness(t)
	h.ci.registered["i-dead"] = true
	h.rt.ec2 = neverStops{h.ec2, h}
	t.Cleanup(func() { h.rt.setPhase("") })
	calls := 0
	h.ci.onDescribeCI = func() {
		if calls++; calls > 1 {
			h.ci.registered["i-dead"] = false
		}
	}
	err := h.rt.Start(context.Background())
	if !errors.Is(err, errHomeKept) {
		t.Fatalf("Start = %v, want errHomeKept", err)
	}
	if phase := h.rt.BootPhase(); !strings.HasPrefix(phase, blockedPhasePrefix+homeKeptWhy) {
		t.Errorf("phase = %q, want the reason", phase)
	}
	if attachedInstance(h.ec2.volumes["vol-1"]) != "i-dead" {
		t.Error("the home left the slot")
	}
}
