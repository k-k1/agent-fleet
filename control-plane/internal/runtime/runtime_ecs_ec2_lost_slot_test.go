package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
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

// DeleteTags refuses an ended context, as the SDK does: the claim has to be dropped on one of
// its own when the budget is what ended the Start.
func (w neverStops) DeleteTags(ctx context.Context, in *ec2.DeleteTagsInput, o ...func(*ec2.Options)) (*ec2.DeleteTagsOutput, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return w.ec2API.DeleteTags(ctx, in, o...)
}

// stopRefused refuses the stop, and every read after it says `stopped` all the same.
type stopRefused struct {
	ec2API
	h *ec2Harness
}

func (w stopRefused) StopInstances(context.Context, *ec2.StopInstancesInput, ...func(*ec2.Options)) (*ec2.StopInstancesOutput, error) {
	w.h.ec2.instances["i-dead"].State = &ec2types.InstanceState{Name: ec2types.InstanceStateNameStopped}
	return nil, errors.New("throttled")
}

// slowDetach accepts the detach and lets go of the home only after some reads of the volume:
// the first still say `attached`, the rest `detaching`.
type slowDetach struct {
	ec2API
	h     *ec2Harness
	reads int
	in    *ec2.DetachVolumeInput
}

func (w *slowDetach) DetachVolume(_ context.Context, in *ec2.DetachVolumeInput, _ ...func(*ec2.Options)) (*ec2.DetachVolumeOutput, error) {
	if w.in != nil {
		return nil, errors.New("IncorrectState: already detaching")
	}
	w.in, w.reads = in, 4
	return &ec2.DetachVolumeOutput{}, nil
}

func (w *slowDetach) DescribeVolumes(ctx context.Context, in *ec2.DescribeVolumesInput, o ...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error) {
	if w.reads > 0 {
		switch w.reads--; w.reads {
		case 2:
			w.h.ec2.volumes["vol-1"].Attachments[0].State = ec2types.VolumeAttachmentStateDetaching
		case 0:
			_, _ = w.ec2API.DetachVolume(ctx, w.in)
		}
	}
	return w.ec2API.DescribeVolumes(ctx, in, o...)
}

func (w *slowDetach) AttachVolume(ctx context.Context, in *ec2.AttachVolumeInput, o ...func(*ec2.Options)) (*ec2.AttachVolumeOutput, error) {
	if w.reads > 0 {
		return nil, errors.New("VolumeInUse: vol-1 is already attached to an instance")
	}
	return w.ec2API.AttachVolume(ctx, in, o...)
}

// countUnread is a lease store whose start count cannot be read once broken is set.
type countUnread struct {
	*fakeLeaseStore
	broken bool
}

func (s *countUnread) CPCounter(ctx context.Context, name string) (int64, error) {
	if s.broken {
		return 0, errors.New("store down")
	}
	return s.fakeLeaseStore.CPCounter(ctx, name)
}

// detachRefused fails every ordinary DetachVolume; gone says whether the home is off the box
// all the same. A forced one goes through, so a fallback to it moves the home.
type detachRefused struct {
	ec2API
	gone bool
}

func (w detachRefused) DetachVolume(ctx context.Context, in *ec2.DetachVolumeInput, o ...func(*ec2.Options)) (*ec2.DetachVolumeOutput, error) {
	if w.gone || aws.ToBool(in.Force) {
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
		{"the stop is refused and the box reads stopped", false, func(h *ec2Harness) { h.rt.ec2 = stopRefused{h.ec2, h} }},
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

// DetachVolume answers before the volume is free. The home is placed only once it is.
func TestECSEC2LostSlotWaitsForTheDetachToFinish(t *testing.T) {
	ctx := context.Background()
	d := wedgedSlotHarness(t)
	d.rt.ec2 = &slowDetach{ec2API: d.ec2, h: d}
	gen, err := d.rt.beginStart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.rt.abandonLostSlot(ctx, ec2Placement{gen: gen, volumeID: "vol-1", instanceID: "i-dead"}, errSlotLost); err != nil {
		t.Fatal(err)
	}
	if left := d.ec2.volumes["vol-1"].Attachments; len(left) != 0 {
		t.Errorf("answered that the home is off while it is %s", left[0].State)
	}

	h := wedgedSlotHarness(t)
	h.rt.ec2 = &slowDetach{ec2API: h.ec2, h: h}
	lostSlotStart(t, h)
	if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-good" {
		t.Errorf("the home is on %q, want i-good (phase %q)", got, h.rt.BootPhase())
	}
	if callIndex(h, "RunInstances") >= 0 {
		t.Errorf("the pool grew beside a free slot: %q", h.ec2.calls)
	}
}

// What changes during the waits between the steps is seen by the next step.
func TestECSEC2LostSlotLooksAgainBeforeEachStep(t *testing.T) {
	newStart := func(t *testing.T, h *ec2Harness) {
		if _, err := h.rt.beginStart(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		eni     bool // the change lands in the wait for the task ENI, else in the one for the stop
		change  func(*testing.T, *ec2Harness)
		want    error
		stopped bool
	}{
		{"the home left before the stop", true, func(_ *testing.T, h *ec2Harness) { h.ec2.volumes["vol-1"].Attachments = nil }, nil, false},
		{"a newer start before the stop", true, newStart, errStartSuperseded, false},
		{"a newer start before the detach", false, newStart, errStartSuperseded, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := wedgedSlotHarness(t)
			h.ci.stickyENI = tc.eni
			gen, err := h.rt.beginStart(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.eni {
				h.rt.ec2 = neverStops{h.ec2, h}
			}
			changed := false
			h.rt.sleep = func(context.Context, time.Duration) error {
				if changed {
					return nil
				}
				changed = true
				tc.change(t, h)
				if !tc.eni {
					h.ec2.instances["i-dead"].State = &ec2types.InstanceState{Name: ec2types.InstanceStateNameStopped}
				}
				return nil
			}
			err = h.rt.abandonLostSlot(ctx, ec2Placement{gen: gen, volumeID: "vol-1", instanceID: "i-dead"}, errSlotLost)
			if !changed {
				t.Fatal("positive control: the wait never ran")
			}
			if !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if got := callIndex(h, "StopInstances") >= 0; got != tc.stopped {
				t.Errorf("stopped = %v, want %v: %q", got, tc.stopped, h.ec2.calls)
			}
			if callIndex(h, "DetachVolume") >= 0 {
				t.Errorf("detached: %q", h.ec2.calls)
			}
		})
	}
}

// Without the home's mount lock a release may be handing the box on, and without the start
// count nobody can say whose it is. Neither is a newer Start, so the Start says why it ended.
func TestECSEC2LostSlotTouchesNothingOnADoubt(t *testing.T) {
	defer func(d time.Duration) { quarantineLockBudget = d }(quarantineLockBudget)
	quarantineLockBudget = 50 * time.Millisecond
	for _, name := range []string{"the mount lock is held", "the start count cannot be read"} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			h := wedgedSlotHarness(t)
			st := &countUnread{fakeLeaseStore: newFakeLeaseStore()}
			h.rt.leases = st
			gen, err := h.rt.beginStart(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if name == "the mount lock is held" {
				_, unlock, err := h.rt.lockHome(ctx, homeLockMount)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
			} else {
				st.broken = true
			}
			err = h.rt.abandonLostSlot(ctx, ec2Placement{gen: gen, volumeID: "vol-1", instanceID: "i-dead"}, errSlotLost)
			if !errors.Is(err, errHomeKept) {
				t.Errorf("err = %v, want errHomeKept", err)
			}
			if role := ec2TagValue(h.ec2.instances["i-dead"].Tags, EC2TagRole); role != ec2RoleSlot || len(h.ci.deregistered) > 0 {
				t.Errorf("af-role = %q, deregistered %v: want the slot untouched", role, h.ci.deregistered)
			}
		})
	}
}

// The slot a request found lost is replaced in the background. The reason the replacement
// ended with stays, as it does for a Start that began there.
func TestECSEC2LostSlotReplacementKeepsItsReason(t *testing.T) {
	h := wedgedSlotHarness(t)
	h.ci.registered["i-dead"] = true
	h.ec2.addSlot("i-next", "ap-northeast-1a", "m7i.large", true, false)
	h.ci.registered["i-next"] = false
	t.Cleanup(func() { h.rt.setPhase("") })
	calls := 0
	h.ci.onDescribeCI = func() {
		if calls++; calls > 1 {
			h.ci.registered["i-dead"] = false
		}
	}
	if err := h.rt.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.rt.ec2 = neverStops{h.ec2, h}
	h.runDeferred(context.Background())
	if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-next" {
		t.Fatalf("positive control: the home is on %q, want i-next", got)
	}
	if phase := h.rt.BootPhase(); !strings.HasPrefix(phase, blockedPhasePrefix+homeKeptWhy) {
		t.Errorf("phase = %q, want the reason", phase)
	}
}
