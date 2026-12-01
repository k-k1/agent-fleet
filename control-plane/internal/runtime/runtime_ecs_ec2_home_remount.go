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
// failure and sends the mounts a Start sends, after which ECS's next attempt starts.

const (
	// homeSignalNotMounted is the Signal of the SlotWedged events this scan reports.
	homeSignalNotMounted = "home_not_mounted"
	// Actions of those events (auditSlotWedged maps them onto their own audit actions).
	homeActionRemounted     = "remounted"
	homeActionRemountFailed = "remount_failed"

	// ec2TagHomeRemount on a home volume is `<RFC 3339 time>/<ok|failed>`: the last re-mount
	// any replica sent. It is what keeps two replicas, or one restarted, from acting on the
	// same failed start twice: only a start that failed after it asks again.
	ec2TagHomeRemount  = "af-home-remount"
	homeRemountOK      = "ok"
	homeRemountFailed  = "failed"
	homeRemountBackoff = 15 * time.Minute // after a failed re-mount, before the next one

	// homeRemountBudget bounds one slot's re-mount (the attachment wait, the lock, the EFS
	// and home mounts), and homeRemountPassBudget the whole stage: it runs last in the sweep
	// and must not hold the next pass back behind slots whose SSM agent is silent.
	homeRemountBudget     = 3 * time.Minute
	homeRemountPassBudget = 5 * time.Minute
	// homeRemountAuditBudget bounds the report of a re-mount that was sent, on a context of
	// its own: the pass's may have run out by then, and the attempt must still be recorded.
	homeRemountAuditBudget = 15 * time.Second
)

// errRemountNotWanted is a re-mount that the check under the mount lock called off: a Stop,
// a Start, a release or a rescue moved since the decision, or a read failed.
var errRemountNotWanted = errors.New("the re-mount is no longer wanted")

// sweepUnmountedHomes walks the homes that are attached to a slot with no live claim (a
// Start in flight mounts the home itself) and re-mounts the ones whose task failed to start
// because the home was not mounted.
func (f *ecsEC2Factory) sweepUnmountedHomes(ctx context.Context, homes []ec2types.Volume) {
	ctx, cancel := context.WithTimeout(ctx, homeRemountPassBudget)
	defer cancel()
	probe := f.probeRuntime()
	byInstance := map[string]*ec2types.Volume{}
	var ids []string
	for i := range homes {
		vol := &homes[i]
		inst := attachedInstance(vol)
		if inst == "" || probe.claimLive(vol) || isBakeHome(vol) {
			continue
		}
		if a := attachment(vol); a == nil || a.State != ec2types.VolumeAttachmentStateAttached || a.AttachTime == nil {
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
				if !remountableSlot(inst) {
					continue
				}
				vol := byInstance[aws.ToString(inst.InstanceId)]
				if vol == nil {
					continue
				}
				// A slot not begun is left for the next pass, and nothing records it as handled.
				if dl, ok := ctx.Deadline(); ok && time.Until(dl) < homeRemountBudget {
					log.Printf("ecs-ec2 sweep: unmounted-home scan out of time; the rest waits for the next pass")
					return
				}
				f.remountIfUnmounted(ctx, aws.ToString(inst.InstanceId), vol)
			}
		}
	}
}

// remountableSlot is a running pool slot that no rescue or release owns. A quarantined box is
// the operator's, and the CP may not send it commands.
func remountableSlot(inst *ec2types.Instance) bool {
	return ec2TagValue(inst.Tags, EC2TagRole) == ec2RoleSlot && ec2TagValue(inst.Tags, ec2TagRescue) == "" &&
		inst.State != nil && inst.State.Name == ec2types.InstanceStateNameRunning
}

// remountIfUnmounted re-mounts vol on slot when the newest failed start of its service, on
// this slot and under the service's current task definition, names the home's bind source and
// happened after the home was attached and after the last re-mount. A read that fails is not
// an answer and does nothing.
func (f *ecsEC2Factory) remountIfUnmounted(ctx context.Context, slot string, vol *ec2types.Volume) {
	rt := f.runtimeForVolume(vol)
	if rt == nil {
		return
	}
	// Read before anything else, so that a Start landing while the rest is read is seen as a
	// moved count under the lock.
	gen, err := rt.startGenNow(ctx)
	if err != nil {
		return
	}
	s, ok, err := rt.base.describeService(ctx)
	if err != nil || !ok || s.DesiredCount < 1 {
		return // a stopped workspace has no task to start; Start mounts the home again
	}
	attachedAt := aws.ToTime(attachment(vol).AttachTime)
	after := attachedAt
	if at, state, ok := parseHomeRemount(ec2TagValue(vol.Tags, ec2TagHomeRemount)); ok {
		if state == homeRemountFailed && time.Since(at) < homeRemountBackoff {
			return
		}
		if at.After(after) {
			after = at
		}
	}
	tasks, ok := f.serviceTasks(ctx, rt.base.name)
	if !ok {
		return
	}
	failed, reason := unmountedHomeFailure(tasks, rt.homeMountPoint()+"/dev", after)
	if failed == nil {
		return
	}
	// A failure of another revision, or on another box, says nothing about this mount.
	taskDef := aws.ToString(s.TaskDefinition)
	if taskDef == "" || aws.ToString(failed.TaskDefinitionArn) != taskDef {
		return
	}
	if slots, ok := f.containerInstanceSlots(ctx, []string{aws.ToString(failed.ContainerInstanceArn)}); !ok ||
		slots[aws.ToString(failed.ContainerInstanceArn)] != slot {
		return
	}
	prep, err := rt.efsAccessPointsOf(ctx, taskDef)
	if err != nil {
		log.Printf("ecs-ec2 sweep: not re-mounting the home of %s on slot %s: %v", rt.base.name, slot, err)
		return
	}
	log.Printf("ecs-ec2 sweep: %s on slot %s failed to start because its home is not mounted (%s); re-mounting %s",
		rt.base.name, slot, clipMiddle(reason, 300), aws.ToString(vol.VolumeId))

	rctx, cancel := context.WithTimeout(ctx, homeRemountBudget)
	defer cancel()
	ev := SlotWedged{Slot: slot, Volume: aws.ToString(vol.VolumeId), Since: time.Now(), Signal: homeSignalNotMounted,
		MembershipID: ec2TagValue(vol.Tags, EC2TagMembership), Workspace: rt.base.name}
	sent, err := rt.remountHome(rctx, ec2Placement{volumeID: ev.Volume, instanceID: slot}, prep, homeRemountWant{
		gen: gen, attachedAt: attachedAt, failedAt: aws.ToTime(failed.StoppedAt),
	})
	if !sent {
		if err != nil {
			log.Printf("ecs-ec2 sweep: re-mount of the home of %s on slot %s not sent: %v", rt.base.name, slot, err)
		}
		return
	}
	actx, acancel := context.WithTimeout(context.WithoutCancel(ctx), homeRemountAuditBudget)
	defer acancel()
	if err != nil {
		ev.Reason = clipMiddle(err.Error(), 300)
		log.Printf("ecs-ec2 sweep: re-mounting the home of %s on slot %s failed: %v", rt.base.name, slot, err)
		f.reportWedged(actx, ev, homeActionRemountFailed)
		return
	}
	log.Printf("ecs-ec2 sweep: re-mounted the home of %s on slot %s; ECS starts its next task on it", rt.base.name, slot)
	f.reportWedged(actx, ev, homeActionRemounted)
}

// homeRemountWant is what the decision to re-mount rested on, re-checked under the lock.
type homeRemountWant struct {
	gen        int64     // the Start count read before the decision
	attachedAt time.Time // the attachment the failure was read against
	failedAt   time.Time // when the failed start stopped
}

// remountHome sends the mounts a Start sends, the member's EFS access points first and the
// home last: the home's bind source is what the guard holds back, so until it is mounted ECS
// cannot start a task that would bind the bare EFS directories on the root disk (a bind
// mount does not see a mount made on the host after the container started). If the EFS
// mounts fail the home is not mounted, and the next start fails the same way.
//
// Everything runs under homeLockMount, after remountStillWanted. sent reports whether any
// command went to the slot; only then is the attempt recorded on the volume (under the same
// lock, so another replica waiting for it sees the record) and reported. Nothing is
// quarantined: the slot was working until it rebooted.
func (e *ecsEC2Runtime) remountHome(ctx context.Context, p ec2Placement, prep ec2Prep, want homeRemountWant) (sent bool, err error) {
	if err := e.waitHomeAttached(ctx, p); err != nil {
		return false, err
	}
	lctx, unlock, err := e.lockHome(ctx, homeLockMount)
	if err != nil {
		return false, err
	}
	defer unlock()
	if err := e.remountStillWanted(lctx, p, want); err != nil {
		return false, err
	}
	sent = true
	err = e.remountHomeLocked(lctx, p, prep)
	state := homeRemountOK
	if err != nil {
		state = homeRemountFailed
	}
	if _, terr := e.ec2.CreateTags(lctx, &ec2.CreateTagsInput{
		Resources: []string{p.volumeID},
		Tags: []ec2types.Tag{{Key: aws.String(ec2TagHomeRemount),
			Value: aws.String(e.now().UTC().Format(time.RFC3339) + "/" + state)}},
	}); terr != nil {
		log.Printf("ecs-ec2: recording the re-mount of %s on %s failed (a later pass may send it again): %v", p.volumeID, p.instanceID, terr)
	}
	return sent, err
}

func (e *ecsEC2Runtime) remountHomeLocked(lctx context.Context, p ec2Placement, prep ec2Prep) error {
	g := homeGuardOf(lctx)
	if prep.claudeAP != "" || prep.keepAP != "" {
		cmd, err := efsMountCommand(e.base.cfg.efsFileSystem, []string{prep.claudeAP, prep.keepAP}, e.efsMountDir(), slotMountInfo)
		if err != nil {
			return fmt.Errorf("mount the EFS access points: %w", err)
		}
		if err := g.outcome(e.runOnSlot(lctx, p.instanceID, cmd)); err != nil {
			return fmt.Errorf("mount the EFS access points: %w", err)
		}
	}
	if err := g.outcome(e.runOnSlot(lctx, p.instanceID, homeMountCommand(p.volumeID, e.homeMountPoint(), slotMountInfo, slotSysBlock))); err != nil {
		return fmt.Errorf("mount the home: %w", err)
	}
	return nil
}

// remountStillWanted re-reads, under homeLockMount, everything the decision rested on. Unlike
// homeStillOn an unreadable answer is "no": this mount is optional, and sending it into a
// release that is between its umount and its detach is what the lock exists to prevent.
func (e *ecsEC2Runtime) remountStillWanted(lctx context.Context, p ec2Placement, want homeRemountWant) error {
	notWanted := func(why string, args ...any) error {
		return fmt.Errorf("%w: %s", errRemountNotWanted, fmt.Sprintf(why, args...))
	}
	if moved, err := e.startedSince(lctx, want.gen); err != nil || moved {
		return notWanted("a Start or Stop moved the count (or it could not be read: %v)", err)
	}
	vol, err := e.homeVolume(lctx)
	if err != nil || vol == nil || aws.ToString(vol.VolumeId) != p.volumeID {
		return notWanted("the home could not be read again (%v)", err)
	}
	a := attachment(vol)
	if a == nil || a.State != ec2types.VolumeAttachmentStateAttached || aws.ToString(a.InstanceId) != p.instanceID ||
		!aws.ToTime(a.AttachTime).Equal(want.attachedAt) {
		return notWanted("the home is no longer the same attachment to %s", p.instanceID)
	}
	if e.claimLive(vol) {
		return notWanted("a Start holds the claim")
	}
	if at, _, ok := parseHomeRemount(ec2TagValue(vol.Tags, ec2TagHomeRemount)); ok && !at.Before(want.failedAt) {
		return notWanted("a re-mount was already sent for this failure")
	}
	s, ok, err := e.base.describeService(lctx)
	if err != nil || !ok || s.DesiredCount < 1 {
		return notWanted("the service no longer wants a task (or could not be read: %v)", err)
	}
	out, err := e.ec2.DescribeInstances(lctx, &ec2.DescribeInstancesInput{InstanceIds: []string{p.instanceID}})
	if err != nil || len(out.Reservations) == 0 || len(out.Reservations[0].Instances) == 0 ||
		!remountableSlot(&out.Reservations[0].Instances[0]) {
		return notWanted("%s is no longer a running slot free of a rescue (or could not be read: %v)", p.instanceID, err)
	}
	return homeGuardOf(lctx).check()
}

func parseHomeRemount(v string) (time.Time, string, bool) {
	ts, state, ok := strings.Cut(v, "/")
	if !ok {
		return time.Time{}, "", false
	}
	at, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return time.Time{}, "", false
	}
	return at, state, true
}

// efsAccessPointsOf reads the access points a task definition binds from the slot, by the
// volume names buildTaskDef gives them.
func (e *ecsEC2Runtime) efsAccessPointsOf(ctx context.Context, taskDef string) (ec2Prep, error) {
	var prep ec2Prep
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
