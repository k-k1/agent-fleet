package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// stopAfterCall stops the workspace once, right after the first answer to call that comes while
// a Start is counted and armed says so (nil: at once).
type stopAfterCall struct {
	ec2API
	t     *testing.T
	h     *ec2Harness
	call  string
	armed func() bool
	done  bool
}

func (w *stopAfterCall) fire(call string) {
	if w.done || call != w.call || w.h.rt.generation().Load() == 0 || (w.armed != nil && !w.armed()) {
		return
	}
	w.done = true
	if err := w.h.rt.Stop(context.Background()); err != nil {
		w.t.Errorf("Stop: %v", err)
	}
}

func (w *stopAfterCall) AttachVolume(ctx context.Context, in *ec2.AttachVolumeInput, o ...func(*ec2.Options)) (*ec2.AttachVolumeOutput, error) {
	out, err := w.ec2API.AttachVolume(ctx, in, o...)
	w.fire("AttachVolume")
	return out, err
}

func (w *stopAfterCall) RunInstances(ctx context.Context, in *ec2.RunInstancesInput, o ...func(*ec2.Options)) (*ec2.RunInstancesOutput, error) {
	out, err := w.ec2API.RunInstances(ctx, in, o...)
	w.fire("RunInstances")
	return out, err
}

func (w *stopAfterCall) DescribeVolumes(ctx context.Context, in *ec2.DescribeVolumesInput, o ...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error) {
	out, err := w.ec2API.DescribeVolumes(ctx, in, o...)
	w.fire("DescribeVolumes")
	return out, err
}

// stopAt puts the Stop in front of the harness' EC2.
func stopAt(t *testing.T, h *ec2Harness, call string) *stopAfterCall {
	t.Helper()
	t.Cleanup(func() { h.rt.setPhase("") })
	w := &stopAfterCall{ec2API: h.ec2, t: t, h: h, call: call}
	h.rt.ec2 = w
	return w
}

// homelessHarness: alice's home is on no slot, and i-hot is free and registered.
func homelessHarness(t *testing.T) *ec2Harness {
	t.Helper()
	h := memberWipeHarness(t)
	h.ec2.instances["i-hot"].BlockDeviceMappings = nil
	homeOff(h)
	return h
}

// wantStopped fails unless the workspace looks as the Stop left it.
func wantStopped(t *testing.T, h *ec2Harness, w *stopAfterCall) {
	t.Helper()
	if !w.done {
		t.Fatal("positive control: the Stop never came")
	}
	if got := ec2TagValue(h.ec2.volumes["vol-1"].Tags, EC2TagClaim); got != "" {
		t.Errorf("the overtaken Start wrote a claim on %s", got)
	}
	if got := h.rt.State(context.Background()); got != "stopped" {
		t.Errorf("State = %q, want stopped", got)
	}
	if phase := h.rt.BootPhase(); phase != "" {
		t.Errorf("phase = %q after the Stop, want none", phase)
	}
	if scaledUp(h) {
		t.Error("the overtaken Start scaled the service up")
	}
}

// Every claim a placement writes is ordered against a Stop: one that lands in front of it
// leaves the workspace stopped, and the next Start is not turned away as already starting.
func TestECSEC2StopDuringThePlacementLeavesNoClaim(t *testing.T) {
	for _, tc := range []struct {
		name  string
		call  string // the Stop lands right after this call
		setup func(t *testing.T) *ec2Harness
	}{
		{"on a free slot", "AttachVolume", homelessHarness},
		{"on the slot it is on", "DescribeVolumes", memberWipeHarness},
		{"on a slot of the wrong size", "DescribeVolumes", func(t *testing.T) *ec2Harness {
			h := memberWipeHarness(t)
			h.rt.instanceType = "m7i.xlarge"
			return h
		}},
		{"on a reclaimed slot", "AttachVolume", func(t *testing.T) *ec2Harness {
			h := homelessHarness(t)
			h.rt.pool.maxSlots = 1
			h.ec2.addHomeVolume("vol-bob", "M-BOB", "af-ws-bob", "ap-northeast-1a")
			h.ec2.attach("vol-bob", "i-hot", time.Now().Add(-3*time.Hour))
			h.ec2.setTag("vol-bob", EC2TagIdleSince, time.Now().Add(-2*time.Hour).UTC().Format(time.RFC3339))
			h.ecs.services["af-ws-bob"] = ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 0}
			return h
		}},
		{"on a slot being launched", "RunInstances", func(t *testing.T) *ec2Harness {
			h := homelessHarness(t)
			delete(h.ec2.instances, "i-hot")
			return h
		}},
		{"on the replacement of a reserved slot", "RunInstances", func(t *testing.T) *ec2Harness {
			return reservedSlotHarness(t, true)
		}},
		{"on the replacement of an outdated slot", "RunInstances", func(t *testing.T) *ec2Harness {
			h, _ := outdatedSlotHarness(t)
			return h
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := tc.setup(t)
			w := stopAt(t, h, tc.call)
			if err := h.rt.Start(ctx); !errors.Is(err, errStartSuperseded) {
				t.Errorf("Start = %v, want errStartSuperseded", err)
			}
			if len(h.deferred) != 0 {
				t.Errorf("the overtaken Start left %d background steps", len(h.deferred))
			}
			wantStopped(t, h, w)

			if err := h.rt.Start(ctx); err != nil {
				t.Fatalf("the Start after the Stop: %v", err)
			}
			if !scaledUp(h) && len(h.deferred) == 0 {
				t.Error("the Start after the Stop did nothing")
			}
		})
	}
}

// The same for the two callers that place a home again in the background half.
func TestECSEC2StopDuringTheReplacementLeavesNoClaim(t *testing.T) {
	lost := func(inline bool) func(t *testing.T) *ec2Harness {
		return func(t *testing.T) *ec2Harness {
			h := wedgedSlotHarness(t)
			h.ec2.addSlot("i-good", "ap-northeast-1a", "m7i.large", true, false)
			h.ci.registered["i-good"] = true
			if inline {
				h.ci.registered["i-dead"] = true
				calls := 0
				h.ci.onDescribeCI = func() {
					if calls++; calls > 1 {
						h.ci.registered["i-dead"] = false
					}
				}
			}
			return h
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T) *ec2Harness
	}{
		{"after a size change", func(t *testing.T) *ec2Harness {
			h := memberWipeHarness(t)
			h.rt.instanceType = "m7i.xlarge"
			h.ec2.addSlot("i-big", "ap-northeast-1a", "m7i.xlarge", true, false)
			h.ci.registered["i-big"] = true
			return h
		}},
		{"after a lost slot found in the background", lost(false)},
		{"after a lost slot found by the request", lost(true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := tc.setup(t)
			w := stopAt(t, h, "AttachVolume")
			if err := h.rt.Start(ctx); err != nil {
				t.Fatal(err)
			}
			if w.done {
				t.Fatal("positive control: the home was placed again on the request")
			}
			h.runDeferred(ctx)
			wantStopped(t, h, w)
		})
	}
}

// A Stop clears the phase once. A placement that goes on past it, here to launch a slot and make
// a home there, must not publish its next step: the Console shows any phase as preparing.
func TestECSEC2StopDuringThePlacementLeavesNoPhase(t *testing.T) {
	ctx := context.Background()
	h := newEC2Harness(t)
	h.ecs.services["af-ws-acme-alice"] = ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 0}
	w := stopAt(t, h, "DescribeVolumes")
	if err := h.rt.Start(ctx); !errors.Is(err, errStartSuperseded) {
		t.Errorf("Start = %v, want errStartSuperseded", err)
	}
	if !w.done || callIndex(h, "RunInstances") < 0 || callIndex(h, "CreateVolume") < 0 {
		t.Fatalf("positive control: stopped = %v, calls %q", w.done, h.ec2.calls)
	}
	if phase := h.rt.BootPhase(); phase != "" {
		t.Errorf("phase = %q after the Stop, want none", phase)
	}
}

// The replacement an overtaken Start launched may already be a newer Start's, whose claim is on
// the same home and so does not show in slotHolder's answer. It is left running.
func TestECSEC2OvertakenStartLeavesItsReplacementToTheNextOne(t *testing.T) {
	ctx := context.Background()
	h := reservedSlotHarness(t, true)
	w := stopAt(t, h, "RunInstances")
	if err := h.rt.Start(ctx); !errors.Is(err, errStartSuperseded) {
		t.Errorf("Start = %v, want errStartSuperseded", err)
	}
	if !w.done || len(terminatedInstances(h)) != 0 {
		t.Fatalf("stopped = %v, terminated %v, want none", w.done, terminatedInstances(h))
	}
	if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-old" {
		t.Errorf("the home is on %q, want it left on i-old", got)
	}
	if err := h.rt.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if got := ec2TagValue(h.ec2.volumes["vol-1"].Tags, EC2TagClaim); got != "i-new1" {
		t.Errorf("the next Start claimed %q, want the slot already launched", got)
	}
}

// A count that cannot be read for a moment does not cost a deferred Start its claim. One that
// stays unreadable may hide a Stop, so nothing is written.
func TestECSEC2PlacementClaimOnAnUnreadCount(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reads int
		want  string
	}{{"back at once", 3, "i-hot"}, {"stays unreadable", 1000, ""}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := homelessHarness(t)
			t.Cleanup(func() { h.rt.setPhase("") })
			h.ci.registered["i-hot"] = false
			st := &countBlinks{fakeLeaseStore: newFakeLeaseStore()}
			h.rt.leases = st
			h.ec2.onAttach = func(string) { h.ec2.onAttach, st.left = nil, tc.reads }
			err := h.rt.Start(ctx)
			if (err == nil) != (tc.want != "") || (err != nil && !errors.Is(err, errStartCountUnknown)) {
				t.Errorf("Start = %v", err)
			}
			if h.ec2.onAttach != nil {
				t.Fatal("positive control: the home was never attached")
			}
			if got := ec2TagValue(h.ec2.volumes["vol-1"].Tags, EC2TagClaim); got != tc.want {
				t.Errorf("claim = %q, want %q", got, tc.want)
			}
		})
	}
}
