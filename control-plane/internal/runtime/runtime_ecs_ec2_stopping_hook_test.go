package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// stoppingCall is what the world looked like when the CP was told a workspace is stopping.
type stoppingCall struct {
	membership, workspace string
	// desired is the service's count; stops counts the StopInstances sent so far.
	desired int32
	stops   int
}

const stoppingWorkspace = "af-ws-acme-alice"

func recordStopping(h *ec2Harness, f *ecsEC2Factory) *[]stoppingCall {
	var got []stoppingCall
	f.onStopping = func(_ context.Context, membershipID, workspace string) {
		got = append(got, stoppingCall{membershipID, workspace, h.ecs.services[stoppingWorkspace].DesiredCount, len(h.ec2.stopForce)})
	}
	return &got
}

// toldFirst: told once, about the right workspace, while the service was still up and before
// anything was stopped; and the service is at 0 now.
func toldFirst(t *testing.T, h *ec2Harness, got []stoppingCall) {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("told %d times (%+v), want once", len(got), got)
	}
	if want := (stoppingCall{membership: "M-1", workspace: stoppingWorkspace, desired: 1}); got[0] != want {
		t.Fatalf("told %+v, want %+v: the stop request must wait for the CP", got[0], want)
	}
	if d := h.ecs.services[stoppingWorkspace].DesiredCount; d != 0 {
		t.Fatalf("service desired %d, want 0", d)
	}
}

func upService(h *ec2Harness) {
	h.ecs.services[stoppingWorkspace] = ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 1, RunningCount: 1}
}

func TestForceStopTellsTheControlPlaneBeforeTheStopRequest(t *testing.T) {
	ctx := context.Background()
	t.Run("under the rescue token", func(t *testing.T) {
		h := wedgedSlot(t)
		upService(h)
		f := h.factory()
		got := recordStopping(h, f)
		if _, err := f.ForceStopSlot(ctx, "i-wedge", true); err != nil {
			t.Fatal(err)
		}
		toldFirst(t, h, *got)
	})
	t.Run("direct path, a box already stopping", func(t *testing.T) {
		h := wedgedSlot(t)
		upService(h)
		h.ec2.instances["i-wedge"].State.Name = ec2types.InstanceStateNameStopping
		f := h.factory()
		got := recordStopping(h, f)
		if _, err := f.ForceStopSlot(ctx, "i-wedge", true); err != nil {
			t.Fatal(err)
		}
		toldFirst(t, h, *got)
	})
	t.Run("taking over a wedged release", func(t *testing.T) {
		h := wedgedSlot(t)
		upService(h)
		adoptableMarker(h)
		f := h.factory()
		got := recordStopping(h, f)
		if _, err := f.ForceStopSlot(ctx, "i-wedge", true); err != nil {
			t.Fatal(err)
		}
		toldFirst(t, h, *got)
	})
}

func adoptableMarker(h *ec2Harness) {
	g, _ := h.rt.startGenNow(context.Background())
	m := rescueMarker{Volume: "vol-1", Epoch: slotEpoch(h), Phase: rescuePhaseBegun, Gen: g, Wedged: true,
		Began: time.Now().Add(-time.Hour).UTC().Truncate(time.Second)}
	h.ec2.setInstanceTag("i-wedge", ec2TagRescue, m.String())
}

// A force stop that finds the service at 0 requests no scale-down of a running workspace, so it
// closes nothing: a Start may have opened admission for itself and be waiting for the claim lock.
func TestForceStopOfAStoppedServiceTellsNobody(t *testing.T) {
	for name, set := range map[string]func(*ec2Harness){
		"under the rescue token": func(*ec2Harness) {},
		"direct path":            func(h *ec2Harness) { h.ec2.instances["i-wedge"].State.Name = ec2types.InstanceStateNameStopping },
		"takeover":               adoptableMarker,
	} {
		t.Run(name, func(t *testing.T) {
			h := wedgedSlot(t)
			h.ecs.services[stoppingWorkspace] = ecstypes.Service{Status: aws.String("ACTIVE")}
			set(h)
			f := h.factory()
			got := recordStopping(h, f)
			if _, err := f.ForceStopSlot(context.Background(), "i-wedge", true); err != nil {
				t.Fatal(err)
			}
			if len(*got) != 0 || stopsOnBox(h) != 1 {
				t.Fatalf("told %+v stops %v", *got, h.ec2.stopForce)
			}
		})
	}
}

// The force stop holds no lock while the CP is told. A Start counted meanwhile owns the service:
// it must be neither scaled to zero nor lose its slot.
func TestForceStopGivesWayToAStartCountedWhileTheControlPlaneIsTold(t *testing.T) {
	for name, state := range map[string]ec2types.InstanceStateName{
		"under the rescue token": ec2types.InstanceStateNameRunning,
		"direct path":            ec2types.InstanceStateNameStopping,
	} {
		t.Run(name, func(t *testing.T) {
			h := wedgedSlot(t)
			upService(h)
			h.ec2.instances["i-wedge"].State.Name = state
			f := h.factory()
			f.onStopping = func(context.Context, string, string) { h.rt.generation().Add(1) }
			_, err := f.ForceStopSlot(context.Background(), "i-wedge", true)
			if d := h.ecs.services[stoppingWorkspace].DesiredCount; !errors.Is(err, ErrSlotStartedAgain) || d != 1 || stopsOnBox(h) != 0 {
				t.Fatalf("err %v, service desired %d, stops %v", err, d, h.ec2.stopForce)
			}
		})
	}
}

func TestWedgedReleaseTellsTheControlPlaneBeforeTheStopRequest(t *testing.T) {
	relModes(t, func(t *testing.T, w *relWorld) {
		w.arm()
		got := recordStopping(w.h, w.f)
		w.sweep()
		toldFirst(t, w.h, *got)
		if w.attached() {
			t.Fatal("the home was not released")
		}
	})
}

// The CP's work takes time under the locks. A lease that lapsed meanwhile means a Start may own
// the service now, so the scale-down must not follow.
func TestStopRequestIsNotSentWhenALeaseLapsesWhileTheControlPlaneIsTold(t *testing.T) {
	t.Run("wedged release", func(t *testing.T) {
		for _, which := range []string{"claim", "mount"} {
			t.Run(which, func(t *testing.T) {
				w := newRelWorld(t, true)
				w.arm()
				told := 0
				w.f.onStopping = func(c context.Context, _, _ string) { told++; markGuard(c, which) }
				w.sweep()
				if d := w.h.ecs.services[stoppingWorkspace].DesiredCount; told != 1 || d != 1 {
					t.Fatalf("told %d times, service desired %d, want once and 1", told, d)
				}
			})
		}
	})
	t.Run("takeover", func(t *testing.T) {
		h := wedgedSlot(t)
		upService(h)
		adoptableMarker(h)
		f := h.factory()
		told := 0
		f.onStopping = func(c context.Context, _, _ string) { told++; markGuard(c, "claim") }
		_, err := f.ForceStopSlot(context.Background(), "i-wedge", true)
		if d := h.ecs.services[stoppingWorkspace].DesiredCount; err == nil || told != 1 || d != 1 || stopsOnBox(h) != 0 {
			t.Fatalf("err %v told %d desired %d stops %v", err, told, d, h.ec2.stopForce)
		}
	})
}

// The CP closes admission itself before a stop it asks for.
func TestStopDoesNotTellTheControlPlane(t *testing.T) {
	h := wedgedSlot(t)
	upService(h)
	f := h.factory()
	got := recordStopping(h, f)
	if err := f.runtimeForVolume(h.ec2.volumes["vol-1"]).Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d := h.ecs.services[stoppingWorkspace].DesiredCount; len(*got) != 0 || d != 0 {
		t.Fatalf("told %+v, service desired %d", *got, d)
	}
}
