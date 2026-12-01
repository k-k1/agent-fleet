package runtime

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// Re-mounting a home after an in-place reboot of its slot (#5255). Only this CP mounts a
// home, over SSM on the Start path; the slot writes no fstab entry on purpose, because whose
// home it holds changes several times a day. A reboot the CP did not ask for (EC2
// maintenance, a kernel panic with auto-recovery, a reboot from inside the box) therefore
// leaves the home attached but not mounted, and ECS restarts the task against the bare
// mountpoint. The mount script makes that mountpoint immutable (unmountedHomeGuardScript),
// so the task fails to start with an error naming the bind source; this scan reads that
// failure and sends the same mounts a Start sends, after which ECS's next attempt starts.

const (
	// homeSignalNotMounted is the Signal of the SlotWedged events this scan reports.
	homeSignalNotMounted = "home_not_mounted"
	// Actions of those events (auditSlotWedged maps them onto their own audit actions).
	homeActionRemounted     = "remounted"
	homeActionRemountFailed = "remount_failed"

	// homeRemountBudget bounds one slot's re-mount: the attachment wait, af-mount and the
	// EFS mounts. The sweep walks slots one at a time, so one silent SSM agent must not use
	// up the pass.
	homeRemountBudget = 4 * time.Minute
)

// sweepUnmountedHomes walks the homes that are attached to a slot with no live claim (a
// Start in flight mounts the home itself) and re-mounts the ones whose task failed to start
// because the home was not mounted.
func (f *ecsEC2Factory) sweepUnmountedHomes(ctx context.Context, homes []ec2types.Volume) {
	probe := f.probeRuntime()
	byInstance := map[string]*ec2types.Volume{}
	var ids []string
	for i := range homes {
		vol := &homes[i]
		inst := attachedInstance(vol)
		if inst == "" || probe.claimLive(vol) || isBakeHome(vol) {
			continue
		}
		if a := attachment(vol); a == nil || a.State != ec2types.VolumeAttachmentStateAttached {
			continue
		}
		if _, seen := byInstance[inst]; !seen {
			ids = append(ids, inst)
		}
		byInstance[inst] = vol
	}
	for _, chunk := range chunkStrings(ids, 100) {
		out, err := f.ec2.DescribeInstances(ctx, &ec2.DescribeInstancesInput{
			Filters: []ec2types.Filter{
				tagFilter(EC2TagPool, f.pool.pool),
				{Name: aws.String("instance-id"), Values: chunk},
			},
		})
		if err != nil {
			log.Printf("ecs-ec2 sweep: unmounted-home scan skipped, cannot read the slots: %v", err)
			return
		}
		for _, r := range out.Reservations {
			for i := range r.Instances {
				inst := &r.Instances[i]
				// A quarantined box is the operator's, and the CP may not send it commands.
				if ec2TagValue(inst.Tags, EC2TagRole) != ec2RoleSlot ||
					inst.State == nil || inst.State.Name != ec2types.InstanceStateNameRunning {
					continue
				}
				id := aws.ToString(inst.InstanceId)
				if vol := byInstance[id]; vol != nil {
					f.remountIfUnmounted(ctx, id, vol)
				}
			}
		}
	}
}

// remountIfUnmounted re-mounts vol on slot when the newest failed start of its service names
// the home's bind source and happened after the home was attached and after the last
// re-mount this process sent. A read that fails is not an answer and does nothing.
func (f *ecsEC2Factory) remountIfUnmounted(ctx context.Context, slot string, vol *ec2types.Volume) {
	rt := f.runtimeForVolume(vol)
	if rt == nil {
		return
	}
	s, ok, err := rt.base.describeService(ctx)
	if err != nil || !ok || s.DesiredCount < 1 {
		return // a stopped workspace has no task to start; Start mounts the home again
	}
	tasks, ok := f.serviceTasks(ctx, rt.base.name)
	if !ok {
		return
	}
	volumeID := aws.ToString(vol.VolumeId)
	after := aws.ToTime(attachment(vol).AttachTime)
	if v, ok := f.homeRemounted.Load(volumeID); ok {
		if at := v.(time.Time); at.After(after) {
			after = at
		}
	}
	failed, reason := unmountedHomeFailure(tasks, rt.homeMountPoint()+"/dev", after)
	if failed == nil {
		return
	}
	log.Printf("ecs-ec2 sweep: %s on slot %s failed to start because its home is not mounted (%s); re-mounting %s",
		rt.base.name, slot, clipMiddle(reason, 300), volumeID)

	rctx, cancel := context.WithTimeout(ctx, homeRemountBudget)
	defer cancel()
	ev := SlotWedged{Slot: slot, Volume: volumeID, Since: time.Now(), Signal: homeSignalNotMounted,
		MembershipID: ec2TagValue(vol.Tags, EC2TagMembership), Workspace: rt.base.name}
	err = f.remountHome(rctx, rt, ec2Placement{volumeID: volumeID, instanceID: slot}, aws.ToString(failed.TaskDefinitionArn))
	// Remembered either way: a failure is reported once, and the next failed start after
	// this moment (the task's own retry) is what asks again.
	f.homeRemounted.Store(volumeID, time.Now())
	switch {
	case errors.Is(err, errHomeLeftSlot):
		return // a release took the home off meanwhile: nothing left to mount here
	case err != nil:
		ev.Reason = clipMiddle(err.Error(), 300)
		log.Printf("ecs-ec2 sweep: re-mounting the home of %s on slot %s failed: %v", rt.base.name, slot, err)
		f.reportWedged(ctx, ev, homeActionRemountFailed)
	default:
		log.Printf("ecs-ec2 sweep: re-mounted the home of %s on slot %s; ECS starts its next task on it", rt.base.name, slot)
		f.reportWedged(ctx, ev, homeActionRemounted)
	}
}

// remountHome sends the mounts a Start sends: the home, then the member's EFS access points
// as named by the task definition the failed task ran. Nothing is quarantined here: the slot
// was working until it rebooted, and the operator sees the failure in the audit log.
func (f *ecsEC2Factory) remountHome(ctx context.Context, rt *ecsEC2Runtime, p ec2Placement, taskDef string) error {
	prep, err := rt.efsAccessPointsOf(ctx, taskDef)
	if err != nil {
		return err
	}
	if err := rt.mountHome(ctx, p); err != nil {
		return fmt.Errorf("mount the home: %w", err)
	}
	if prep.claudeAP == "" && prep.keepAP == "" {
		return nil
	}
	if err := rt.mountMemberEFS(ctx, p, prep); err != nil {
		return fmt.Errorf("mount the EFS access points: %w", err)
	}
	return nil
}

// efsAccessPointsOf reads the access points a task definition binds from the slot, by the
// volume names buildTaskDef gives them.
func (e *ecsEC2Runtime) efsAccessPointsOf(ctx context.Context, taskDef string) (ec2Prep, error) {
	var prep ec2Prep
	if taskDef == "" {
		return prep, errors.New("the failed task names no task definition")
	}
	out, err := e.base.ecs.DescribeTaskDefinition(ctx, &ecs.DescribeTaskDefinitionInput{TaskDefinition: aws.String(taskDef)})
	if err != nil {
		return prep, fmt.Errorf("read task definition %s: %w", taskDef, err)
	}
	if out.TaskDefinition == nil {
		return prep, fmt.Errorf("task definition %s not found", taskDef)
	}
	prefix := e.efsMountDir() + "/"
	for _, v := range out.TaskDefinition.Volumes {
		if v.Host == nil {
			continue
		}
		ap, ok := strings.CutPrefix(aws.ToString(v.Host.SourcePath), prefix)
		if !ok {
			continue
		}
		switch aws.ToString(v.Name) {
		case "claude":
			prep.claudeAP = ap
		case "keep":
			prep.keepAP = ap
		}
	}
	return prep, nil
}

// unmountedHomeFailure returns the newest task that stopped after `after` and the reason it
// gave, when that reason names bindSource: the start Docker refused because the guarded,
// unmounted mountpoint would not let it create the bind source. A newer task that stopped
// for another reason, or one that is running, means the home is not the problem (any more),
// and the answer is nil.
func unmountedHomeFailure(tasks []ecstypes.Task, bindSource string, after time.Time) (*ecstypes.Task, string) {
	var newest *ecstypes.Task
	for i := range tasks {
		t := &tasks[i]
		switch aws.ToString(t.LastStatus) {
		case "STOPPED":
		case "RUNNING":
			return nil, ""
		default:
			continue // on its way up or down: says nothing yet
		}
		if t.StoppedAt == nil || !t.StoppedAt.After(after) {
			continue
		}
		if newest == nil || t.StoppedAt.After(*newest.StoppedAt) {
			newest = t
		}
	}
	if newest == nil {
		return nil, ""
	}
	reasons := []string{aws.ToString(newest.StoppedReason)}
	for _, c := range newest.Containers {
		reasons = append(reasons, aws.ToString(c.Reason))
	}
	for _, r := range reasons {
		if strings.Contains(r, bindSource) {
			return newest, r
		}
	}
	return nil, ""
}
