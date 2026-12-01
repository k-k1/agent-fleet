package runtime

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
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

	// homeRemountHandled names, in cp_counter, one failed task the re-mount acted on: the
	// first replica to bump it owns that failure, so no failed start is acted on twice. A
	// counter rather than a volume tag because EC2 tags are eventually consistent, and a
	// replica that takes the lock right after another wrote one can still read the old value.
	homeRemountHandled = "ec2-home-remount/"

	// ec2TagHomeRemount on a home volume is `<RFC 3339 nano time>/<ok|failed>/<attach time,
	// unix seconds>`: the last re-mount sent to that attachment. It only paces retries after a
	// failure (homeRemountBackoff); a stale read costs one early retry, never a duplicate.
	ec2TagHomeRemount  = "af-home-remount"
	homeRemountOK      = "ok"
	homeRemountFailed  = "failed"
	homeRemountBackoff = 15 * time.Minute

	// homeRemountBudget bounds one slot's re-mount (the attachment wait, the locks, the
	// check and the mounts), and homeRemountPassBudget the whole stage: it runs last in the
	// sweep and must not hold the next pass back behind slots whose SSM agent is silent.
	homeRemountBudget     = 3 * time.Minute
	homeRemountPassBudget = 5 * time.Minute
	// homeRemountRecordBudget bounds the volume tag and the audit of an attempt, each on a
	// context of its own: the attempt's may have run out, and the attempt must be recorded.
	homeRemountRecordBudget = 15 * time.Second

	// homeMountedMarker is what the check command prints when the home is mounted already.
	homeMountedMarker = "af-home-already-mounted"
)

// errRemountNotWanted is a re-mount that the check under the locks called off: a Stop, a
// Start, a release or a rescue moved since the decision, another replica took the failure,
// or a read failed.
var errRemountNotWanted = errors.New("the re-mount is no longer wanted")

// errHomeAlreadyMounted is a slot that answered that the home is mounted: the failure the
// decision rested on was not (or is no longer) an unmounted home.
var errHomeAlreadyMounted = errors.New("the home is already mounted on the slot")

// homeRemountSeen stands in for homeRemountHandled where there is no store (one process).
var homeRemountSeen sync.Map // failed task ARN -> struct{}

// sweepUnmountedHomes walks the homes that are attached to a slot with no live claim (a
// Start in flight mounts the home itself) and re-mounts the ones whose task failed to start
// because the home was not mounted. The candidates are taken in random order, so a slot that
// uses up the budget every pass does not keep the ones behind it waiting.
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
	rand.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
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
// this slot and under the service's current task definition, failed because the home's bind
// source could not be created, after the home was attached, and no replica has acted on that
// failure yet. A read that fails is not an answer and does nothing.
func (f *ecsEC2Factory) remountIfUnmounted(ctx context.Context, slot string, vol *ec2types.Volume) {
	rt := f.runtimeForVolume(vol)
	if rt == nil {
		return
	}
	// Read before anything else, so that a Start or Stop landing while the rest is read is
	// seen as a moved count under the locks.
	gen, err := rt.startGenNow(ctx)
	if err != nil {
		return
	}
	s, ok, err := rt.base.describeService(ctx)
	if err != nil || !ok || s.DesiredCount < 1 {
		return // a stopped workspace has no task to start; Start mounts the home again
	}
	attachedAt := aws.ToTime(attachment(vol).AttachTime)
	if remountBackingOff(vol, attachedAt) {
		return
	}
	tasks, ok := f.serviceTasks(ctx, rt.base.name)
	if !ok {
		return
	}
	failed, reason := unmountedHomeFailure(tasks, rt.homeMountPoint()+"/dev", attachedAt)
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
	failedTask := aws.ToString(failed.TaskArn)
	if handled, err := rt.remountHandled(ctx, failedTask); err != nil || handled {
		return
	}
	cmds, err := rt.remountCommands(ctx, taskDef, vol)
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
	sent, err := rt.remountHome(rctx, ec2Placement{volumeID: ev.Volume, instanceID: slot}, cmds, homeRemountWant{
		gen: gen, attachedAt: attachedAt, failedTask: failedTask,
	})
	switch {
	case errors.Is(err, errHomeAlreadyMounted):
		log.Printf("ecs-ec2 sweep: the home of %s is mounted on slot %s already; nothing to re-mount", rt.base.name, slot)
		return
	case !sent:
		if err != nil {
			log.Printf("ecs-ec2 sweep: re-mount of the home of %s on slot %s not sent: %v", rt.base.name, slot, err)
		}
		return
	}
	actx, acancel := context.WithTimeout(context.WithoutCancel(ctx), homeRemountRecordBudget)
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

// remountBackingOff reports whether the last re-mount of this very attachment failed less
// than homeRemountBackoff ago. A failure recorded against an earlier attachment (the home
// has moved since, or was detached and attached again) does not hold a new one back.
func remountBackingOff(vol *ec2types.Volume, attachedAt time.Time) bool {
	at, state, attach, ok := parseHomeRemount(ec2TagValue(vol.Tags, ec2TagHomeRemount))
	return ok && state == homeRemountFailed && attach == attachedAt.Unix() && time.Since(at) < homeRemountBackoff
}

// remountHandled reports whether some replica has already acted on the failed task.
func (e *ecsEC2Runtime) remountHandled(ctx context.Context, failedTask string) (bool, error) {
	if e.leases == nil {
		_, seen := homeRemountSeen.Load(failedTask)
		return seen, nil
	}
	n, err := e.leases.CPCounter(ctx, homeRemountHandled+failedTask)
	return n > 0, err
}

// takeRemount claims the failed task for this attempt: true for the first caller only.
func (e *ecsEC2Runtime) takeRemount(ctx context.Context, failedTask string) (bool, error) {
	if e.leases == nil {
		_, seen := homeRemountSeen.LoadOrStore(failedTask, struct{}{})
		return !seen, nil
	}
	n, err := e.leases.BumpCPCounter(ctx, homeRemountHandled+failedTask)
	return err == nil && n == 1, err
}

// homeRemountCmds are the scripts of one re-mount, built before anything is sent so that a
// value no script can carry stops it with nothing sent.
type homeRemountCmds struct {
	check, efs, home string
}

func (e *ecsEC2Runtime) remountCommands(ctx context.Context, taskDef string, vol *ec2types.Volume) (homeRemountCmds, error) {
	mp := e.homeMountPoint()
	if !safeHomeMountPoint.MatchString(mp) {
		return homeRemountCmds{}, fmt.Errorf("mountpoint %q is not one this script can carry", mp)
	}
	c := homeRemountCmds{
		check: homeMountVars(mp, slotMountInfo, slotSysBlock) +
			`if awk -v m="$MP" '$5 == m { found = 1 } END { exit !found }' "$MOUNTINFO"; then echo "` + homeMountedMarker + `" >&2; exit 1; fi`,
		home: homeMountCommand(aws.ToString(vol.VolumeId), mp, slotMountInfo, slotSysBlock),
	}
	prep, err := e.efsAccessPointsOf(ctx, taskDef)
	if err != nil {
		return c, err
	}
	if prep.claudeAP != "" || prep.keepAP != "" {
		if c.efs, err = efsMountCommand(e.base.cfg.efsFileSystem, []string{prep.claudeAP, prep.keepAP}, e.efsMountDir(), slotMountInfo); err != nil {
			return c, err
		}
	}
	return c, nil
}

// homeRemountWant is what the decision to re-mount rested on, re-checked under the locks.
type homeRemountWant struct {
	gen        int64     // the Start count read before the decision
	attachedAt time.Time // the attachment the failure was read against
	failedTask string    // the failed start acted on
}

// remountHome sends the re-mount: a check that the home is in fact not mounted, the member's
// EFS access points, and the home last. The home's bind source is what the guard holds back,
// so until it is mounted ECS cannot start a task that would bind the bare EFS directories on
// the root disk (a bind mount does not see a mount made on the host after the container
// started); if the EFS mounts fail the home is not mounted, and the next start fails the
// same way.
//
// It holds homeLockMount and, inside it, homeLockClaim, the order the rescues take them in,
// from the re-check through the last command. The mount lock keeps a release's umount and
// detach out; the claim lock keeps a Start's or Stop's count and a rescue's marker from
// moving between the re-check and a send, so a rescue that lists the slot's commands sees
// every one this sends. A Start or Stop waits for it, at most homeRemountBudget.
//
// sent reports whether a command went to the slot; only then is the attempt recorded on the
// volume and reported. Nothing is quarantined: the slot was working until it rebooted.
func (e *ecsEC2Runtime) remountHome(ctx context.Context, p ec2Placement, cmds homeRemountCmds, want homeRemountWant) (sent bool, err error) {
	if err := e.waitHomeAttached(ctx, p); err != nil {
		return false, err
	}
	mctx, unlockMount, err := e.lockHome(ctx, homeLockMount)
	if err != nil {
		return false, err
	}
	defer unlockMount()
	cctx, unlockClaim, err := e.lockHome(mctx, homeLockClaim)
	if err != nil {
		return false, err
	}
	defer unlockClaim()
	mg, cg := homeGuardOf(mctx), homeGuardOf(cctx)
	held := func() error {
		if err := mg.check(); err != nil {
			return err
		}
		return cg.check()
	}
	if err := e.remountStillWanted(cctx, p, want); err != nil {
		return false, err
	}
	if err := held(); err != nil {
		return false, err
	}
	if took, err := e.takeRemount(cctx, want.failedTask); err != nil || !took {
		return false, fmt.Errorf("%w: another replica took this failure (or the count failed: %v)", errRemountNotWanted, err)
	}
	if err := held(); err != nil {
		return false, err
	}
	if err := cg.outcome(e.runOnSlot(cctx, p.instanceID, cmds.check)); err != nil {
		if strings.Contains(err.Error(), homeMountedMarker) {
			return false, errHomeAlreadyMounted
		}
		return e.recordRemount(cctx, p, want, fmt.Errorf("check the home's mount: %w", err))
	}
	if cmds.efs != "" {
		if err := held(); err != nil {
			return e.recordRemount(cctx, p, want, err)
		}
		if err := cg.outcome(e.runOnSlot(cctx, p.instanceID, cmds.efs)); err != nil {
			return e.recordRemount(cctx, p, want, fmt.Errorf("mount the EFS access points: %w", err))
		}
	}
	if err := held(); err != nil {
		return e.recordRemount(cctx, p, want, err)
	}
	err = cg.outcome(e.runOnSlot(cctx, p.instanceID, cmds.home))
	if err != nil {
		err = fmt.Errorf("mount the home: %w", err)
	}
	return e.recordRemount(cctx, p, want, err)
}

// recordRemount writes the attempt's outcome on the volume, on a short context of its own
// (the attempt's may have run out) and only while both locks still hold. It returns sent =
// true and the attempt's error.
func (e *ecsEC2Runtime) recordRemount(lctx context.Context, p ec2Placement, want homeRemountWant, attempt error) (bool, error) {
	state := homeRemountOK
	if attempt != nil {
		state = homeRemountFailed
	}
	if err := homeGuardOf(lctx).check(); err != nil {
		log.Printf("ecs-ec2: not recording the re-mount of %s on %s, its lock lapsed: %v", p.volumeID, p.instanceID, err)
		return true, attempt
	}
	tctx, cancel := context.WithTimeout(context.WithoutCancel(lctx), homeRemountRecordBudget)
	defer cancel()
	value := e.now().UTC().Format(time.RFC3339Nano) + "/" + state + "/" + strconv.FormatInt(want.attachedAt.Unix(), 10)
	if _, err := e.ec2.CreateTags(tctx, &ec2.CreateTagsInput{
		Resources: []string{p.volumeID},
		Tags:      []ec2types.Tag{{Key: aws.String(ec2TagHomeRemount), Value: aws.String(value)}},
	}); err != nil {
		log.Printf("ecs-ec2: recording the re-mount of %s on %s failed (only the retry pace is lost): %v", p.volumeID, p.instanceID, err)
	}
	return true, attempt
}

// remountStillWanted re-reads, under both locks, everything the decision rested on. Unlike
// homeStillOn an unreadable answer is "no": this mount is optional, and sending it into a
// release that is between its umount and its detach is what the locks exist to prevent.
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
	if remountBackingOff(vol, want.attachedAt) {
		return notWanted("a re-mount of this attachment failed less than %s ago", homeRemountBackoff)
	}
	if handled, err := e.remountHandled(lctx, want.failedTask); err != nil || handled {
		return notWanted("the failure was taken already (or the count could not be read: %v)", err)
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
	return nil
}

func parseHomeRemount(v string) (at time.Time, state string, attach int64, ok bool) {
	parts := strings.Split(v, "/")
	if len(parts) != 3 {
		return time.Time{}, "", 0, false
	}
	at, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, "", 0, false
	}
	attach, err = strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return time.Time{}, "", 0, false
	}
	return at, parts[1], attach, true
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
// gave, when that reason is Docker failing to create, or finding missing, bindSource: the
// start the guarded, unmounted mountpoint refused. Another error that merely mentions the
// path (a mount type mismatch inside the container) does not count. A newer task that
// stopped for another reason, or one that is running, means the home is not the problem
// (any more), and the answer is nil.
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
		if bindSourceMissing(r, bindSource) {
			return newest, r
		}
	}
	return nil, ""
}

// bindSourceMissing matches Docker's two shapes of a bind source it could not have: the
// legacy Binds path ("error while creating mount source path '<p>': mkdir <p>: ...", what
// the ECS agent uses) and the Mounts API ("bind source path does not exist: <p>").
func bindSourceMissing(reason, bindSource string) bool {
	return strings.Contains(reason, "mkdir "+bindSource+":") ||
		strings.Contains(reason, "bind source path does not exist: "+bindSource)
}
