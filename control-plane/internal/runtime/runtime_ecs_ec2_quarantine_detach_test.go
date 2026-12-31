package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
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
	if err := h.rt.releaseSlot(context.Background()); err == nil {
		t.Error("the release reported success")
	}
	if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-bad" {
		t.Errorf("the home was detached from a running box (now on %q)", got)
	}
}

// The whole way through Start: placement leaves the quarantined box and grows a new slot.
func TestECSEC2StartAfterAKeptHomeLandsOnAnotherSlot(t *testing.T) {
	h := quarantineHarness(t)
	quarantineBad(h)
	delete(h.ssmc.fail, "af-mount")
	delete(h.ssmc.fail, "af-umount")
	p, err := h.rt.placeHome(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if p.releaseFrom != "i-bad" {
		t.Fatalf("placement = %+v, want the quarantined slot released", p)
	}
	next, ok := h.rt.releaseAndReplace(context.Background(), p)
	if !ok {
		t.Fatalf("not placed again: %q", h.ec2.calls)
	}
	if next.instanceID == "" || next.instanceID == "i-bad" {
		t.Errorf("placed on %q, want another slot", next.instanceID)
	}
}
