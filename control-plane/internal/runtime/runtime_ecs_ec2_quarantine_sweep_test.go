package runtime

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// quarantinedFor backdates the slot's quarantine.
func quarantinedFor(h *ec2Harness, id string, d time.Duration) {
	h.ec2.setInstanceTag(id, ec2TagQuarantineAt, time.Now().Add(-d).UTC().Format(time.RFC3339))
}

// orphanHarness is what an exit between the quarantine's detach and its stop leaves: a running
// box that reads quarantined, with its home off it.
func orphanHarness(t *testing.T, ago time.Duration) *ec2Harness {
	t.Helper()
	h := newEC2Harness(t)
	h.ec2.addHomeVolume("vol-1", "M-1", "af-ws-acme-alice", "ap-northeast-1a")
	h.ec2.addSlot("i-bad", "ap-northeast-1a", "m7i.large", true, false)
	h.ec2.setInstanceTag("i-bad", EC2TagRole, ec2RoleQuarantined)
	quarantinedFor(h, "i-bad", ago)
	return h
}

func sweepOnce(t *testing.T, h *ec2Harness) {
	t.Helper()
	if err := h.factory().sweep(context.Background()); err != nil {
		t.Fatalf("sweep: %v", err)
	}
}

// The real quarantine, with the stop lost: the home comes off, and only the sweeper is left to
// stop the box. It must not end it, however long the box stays.
func TestECSEC2SweeperStopsAQuarantinedSlotWhoseStopWasLost(t *testing.T) {
	h := quarantineHarness(t)
	delete(h.ssmc.fail, "af-umount")
	h.ec2.stopErr = errors.New("throttled")
	quarantineBad(h)
	if got := instTag(h, "i-bad", EC2TagRole); got != ec2RoleQuarantined || attachedInstance(h.ec2.volumes["vol-1"]) != "" {
		t.Fatalf("setup: af-role = %q, home on %q; want quarantined with the home off", got, attachedInstance(h.ec2.volumes["vol-1"]))
	}
	h.ec2.stopErr = nil

	sweepOnce(t, h)
	if got := stoppedInstances(h); len(got) != 0 {
		t.Fatalf("StopInstances = %v inside the grace; the quarantine may still be running", got)
	}
	quarantinedFor(h, "i-bad", quarantineStopGrace+time.Minute)
	sweepOnce(t, h)
	if got := stoppedInstances(h); !slices.Equal(got, []string{"i-bad"}) {
		t.Fatalf("StopInstances = %v, want [i-bad]", got)
	}

	quarantinedFor(h, "i-bad", 90*24*time.Hour)
	sweepOnce(t, h)
	if got := stoppedInstances(h); len(got) != 1 {
		t.Errorf("StopInstances = %v, want no second stop of a stopped box", got)
	}
	if got := terminatedInstances(h); len(got) != 0 {
		t.Errorf("TerminateInstances = %v; the root volume is the evidence", got)
	}
}

func TestECSEC2SweeperSendsARefusedQuarantineStopAgain(t *testing.T) {
	h := orphanHarness(t, time.Hour)
	h.ec2.stopErr = errors.New("throttled")
	sweepOnce(t, h)
	h.ec2.stopErr = nil
	sweepOnce(t, h)
	if got := stoppedInstances(h); !slices.Equal(got, []string{"i-bad"}) {
		t.Errorf("StopInstances = %v, want [i-bad] on the pass after the refusal", got)
	}
}

func TestECSEC2SweeperChoosesWhichQuarantinedSlotsToStop(t *testing.T) {
	claimed := func(at time.Time) func(*ec2Harness) {
		return func(h *ec2Harness) {
			v := h.ec2.volumes["vol-1"]
			v.Tags = append(v.Tags, ec2Tag(EC2TagClaim, "i-bad"), ec2Tag(ec2TagClaimAt, at.UTC().Format(time.RFC3339)))
		}
	}
	for name, tc := range map[string]struct {
		set  func(*ec2Harness)
		stop bool
	}{
		"no home": {func(*ec2Harness) {}, true},
		"a home is attached": {func(h *ec2Harness) {
			h.ec2.attach("vol-1", "i-bad", time.Now())
		}, false},
		"a live claim names it":     {claimed(time.Now()), false},
		"an expired claim names it": {claimed(time.Now().Add(-time.Hour)), true},
		"the home is stuck detaching": {func(h *ec2Harness) {
			h.ec2.attach("vol-1", "i-bad", time.Now())
			h.ec2.volumes["vol-1"].Attachments[0].State = ec2types.VolumeAttachmentStateDetaching
		}, true},
		"a task ENI is left": {func(h *ec2Harness) {
			h.ec2.instances["i-bad"].NetworkInterfaces = []ec2types.InstanceNetworkInterface{
				{Description: aws.String("arn:aws:ecs:ap-northeast-1:1234:attachment/abc")},
			}
		}, true},
		"no quarantine time: set aside by hand": {func(h *ec2Harness) {
			h.ec2.setInstanceTag("i-bad", ec2TagQuarantineAt, "")
		}, false},
		"launched before the quarantine": {func(h *ec2Harness) {
			h.ec2.instances["i-bad"].LaunchTime = aws.Time(time.Now().Add(-2 * time.Hour))
		}, true},
		"started by a person since": {func(h *ec2Harness) {
			h.ec2.instances["i-bad"].LaunchTime = aws.Time(time.Now().Add(-30 * time.Minute))
		}, false},
		"another pool's": {func(h *ec2Harness) {
			h.ec2.setInstanceTag("i-bad", EC2TagPool, "other")
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := orphanHarness(t, time.Hour)
			tc.set(h)
			h.factory().sweepQuarantinedSlots(context.Background())
			if got := slices.Contains(stoppedInstances(h), "i-bad"); got != tc.stop {
				t.Errorf("stopped = %v, want %v; calls %q", got, tc.stop, h.ec2.calls)
			}
		})
	}
}

// homeLands attaches a home while the instances are being listed.
type homeLands struct {
	ec2API
	h *ec2Harness
}

func (w homeLands) DescribeInstances(ctx context.Context, in *ec2.DescribeInstancesInput, o ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	out, err := w.ec2API.DescribeInstances(ctx, in, o...)
	w.h.ec2.attach("vol-1", "i-bad", time.Now())
	return out, err
}

// Occupancy is read after the instances, and an occupancy that cannot be read stops nothing.
func TestECSEC2SweeperAsksForTheHomeRightBeforeStoppingAQuarantinedSlot(t *testing.T) {
	ctx := context.Background()
	h := orphanHarness(t, time.Hour)
	f := h.factory()
	f.ec2 = homeLands{ec2API: h.ec2, h: h}
	f.sweepQuarantinedSlots(ctx)
	if got := stoppedInstances(h); len(got) != 0 {
		t.Errorf("StopInstances = %v although a home is on the slot", got)
	}

	h = orphanHarness(t, time.Hour)
	h.ec2.describeVolumesErr = errors.New("throttled")
	h.factory().sweepQuarantinedSlots(ctx)
	if got := stoppedInstances(h); len(got) != 0 {
		t.Errorf("StopInstances = %v with the occupancy unreadable", got)
	}
}
