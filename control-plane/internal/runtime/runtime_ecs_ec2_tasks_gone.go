package runtime

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// tasksGonePolls x 3 s bounds how long waitTasksGone waits for a task that was asked to stop.
// The longest ordinary stop is the 120 s stop timeout plus the task's own teardown (measured:
// a task was STOPPED about 55 s after its container had exited). Past the bound the slot is
// not reporting stops, and that is the dark-slot handling's to resolve, not this wait's.
const tasksGonePolls = 100

// waitTasksGone waits until no task of the workspace can hold the home on the slot
// instanceID. Detaching while the container still holds the mount is the failure mode this
// exists to prevent.
//
// The service's running and pending counts alone do not say so: a task that was asked to stop
// is in neither, while its container runs on for up to the stop timeout. The host's umount
// does not fail then either (the container has its own mount namespace), so the detach would
// take the disk away under a live filesystem. Every task has to be STOPPED, and a task list
// that could not be read is not an answer.
func (e *ecsEC2Runtime) waitTasksGone(ctx context.Context, instanceID string) error {
	for stopping := 0; ; {
		s, ok, err := e.base.describeService(ctx)
		if err != nil {
			return err
		}
		counted := ok && (s.RunningCount > 0 || s.PendingCount > 0)
		holding := ""
		if !counted {
			if holding = e.taskHoldingSlot(ctx, instanceID); holding == "" {
				return nil
			}
			// A box that is down, or on its way down, runs no container for much longer and
			// never reports the stop; the release waits out `stopping` itself. Without this
			// a slot that was stopped with a task on it could never be reclaimed.
			switch e.slotStateName(ctx, instanceID) {
			case "stopping", "stopped", "shutting-down", "terminated", "gone":
				return nil
			}
			if stopping++; stopping >= tasksGonePolls {
				return fmt.Errorf("the previous task of %s may still hold the home on slot %s: %s", e.base.name, instanceID, holding)
			}
		}
		if ok && s.DesiredCount > 0 {
			return fmt.Errorf("service %s is at desired %d; not releasing its slot", e.base.name, s.DesiredCount)
		}
		if err := e.sleep(ctx, 3*time.Second); err != nil {
			if holding != "" {
				return fmt.Errorf("%w (%s)", err, holding)
			}
			return err
		}
	}
}

// taskHoldingSlot names what keeps the home on the slot in use: a task that is not STOPPED,
// or a read that failed. "" means every task was read and none can be running there.
func (e *ecsEC2Runtime) taskHoldingSlot(ctx context.Context, instanceID string) string {
	tasks, err := e.workspaceTasks(ctx)
	if err != nil {
		return err.Error()
	}
	for _, t := range tasks {
		last := aws.ToString(t.LastStatus)
		if last == string(ecstypes.DesiredStatusStopped) || e.taskOnOtherSlot(ctx, t, instanceID) {
			continue
		}
		return fmt.Sprintf("task %s is %s", aws.ToString(t.TaskArn), last)
	}
	return ""
}

// taskOnOtherSlot is true only when ECS names another box for the task. The home is attached
// to one box, so a task stuck on a lost slot does not hold it on the next one.
func (e *ecsEC2Runtime) taskOnOtherSlot(ctx context.Context, t ecstypes.Task, instanceID string) bool {
	arn := aws.ToString(t.ContainerInstanceArn)
	if arn == "" {
		return false
	}
	out, err := e.ci.DescribeContainerInstances(ctx, &ecs.DescribeContainerInstancesInput{
		Cluster: aws.String(e.base.cfg.cluster), ContainerInstances: []string{arn},
	})
	if err != nil || len(out.ContainerInstances) != 1 {
		return false
	}
	on := aws.ToString(out.ContainerInstances[0].Ec2InstanceId)
	return on != "" && on != instanceID
}

// workspaceTasks reads every task of the workspace, stopping and recently stopped ones
// included. They are listed by the task definition family, which carries the workspace's
// name: a listing by service is refused once the service is deleted, and a deleted service's
// last task can still be stopping. A listed task that is not described is an error.
func (e *ecsEC2Runtime) workspaceTasks(ctx context.Context) ([]ecstypes.Task, error) {
	lister, ok := e.ci.(ecsTaskLister)
	if !ok {
		return nil, fmt.Errorf("the tasks of %s cannot be listed", e.base.name)
	}
	cluster := aws.String(e.base.cfg.cluster)
	var arns []string
	for _, desired := range []ecstypes.DesiredStatus{ecstypes.DesiredStatusRunning, ecstypes.DesiredStatusStopped} {
		var next *string
		for {
			listed, err := lister.ListTasks(ctx, &ecs.ListTasksInput{
				Cluster: cluster, Family: aws.String(e.base.name), DesiredStatus: desired, NextToken: next,
			})
			if err != nil {
				return nil, fmt.Errorf("list the tasks of %s: %w", e.base.name, err)
			}
			arns = append(arns, listed.TaskArns...)
			if aws.ToString(listed.NextToken) == "" {
				break
			}
			next = listed.NextToken
		}
	}
	var tasks []ecstypes.Task
	for _, chunk := range chunkStrings(arns, 100) {
		described, err := lister.DescribeTasks(ctx, &ecs.DescribeTasksInput{Cluster: cluster, Tasks: chunk})
		if err != nil {
			return nil, fmt.Errorf("describe the tasks of %s: %w", e.base.name, err)
		}
		if len(described.Failures) > 0 || len(described.Tasks) != len(chunk) {
			return nil, fmt.Errorf("%d of %d tasks of %s could not be read", len(chunk)-len(described.Tasks), len(chunk), e.base.name)
		}
		tasks = append(tasks, described.Tasks...)
	}
	return tasks, nil
}

// Paths on the slot that the live-home check reads; parameters of the script for a test.
const (
	slotXFSStats = "/sys/fs/xfs"
	slotBlockDir = "/sys/class/block"
)

// homeLiveCheckScript fails while the volume's filesystem is still mounted in any mount
// namespace. /proc/self/mountinfo shows this namespace only, and a container's bind mount
// keeps the filesystem alive after the host's umount; /sys/fs/xfs has one entry per live XFS
// filesystem of the whole kernel, named after its device. An entry whose device is gone is
// a dead mount (staleHomeMountScript) and not this volume. A serial that cannot be read
// counts as live. The wait is for the teardown that follows a container's exit.
const homeLiveCheckScript = `home_live() {
  for d in "$XFSDIR"/*; do
    n=$(basename "$d")
    [ -e "$BLOCKDIR/$n" ] || continue
    serial=$(lsblk -ndo SERIAL "/dev/$n") || return 0
    [ "$(echo "$serial" | tr -d ' -')" = "$VOL" ] && return 0
  done
  return 1
}
for _ in 1 2 3 4 5 6 7 8 9 10; do
  home_live || exit 0
  sleep 2
done
echo "$VOL is unmounted here but still in use by another mount namespace (a running container)" >&2
exit 1`

// homeReleaseCommand is homeUmountCommand followed by the check that nothing else on the slot
// keeps the filesystem alive: the second half of what a detach rests on. It does not trust
// ECS, whose listings are eventually consistent.
func homeReleaseCommand(volumeID, mp, mountinfo, sysblock, xfsdir, blockdir string) string {
	return fmt.Sprintf("VOL=%s XFSDIR=%s BLOCKDIR=%s\n", strings.ReplaceAll(volumeID, "-", ""), xfsdir, blockdir) +
		"(\n" + homeUmountCommand(mp, mountinfo, sysblock) + "\n) || exit 1\n" + homeLiveCheckScript
}

// umountHomeForDetach is umountHome for a release: it succeeds only once the home's
// filesystem is gone from the whole slot.
func (e *ecsEC2Runtime) umountHomeForDetach(ctx context.Context, volumeID, instanceID string) error {
	return e.runOnSlot(ctx, instanceID,
		homeReleaseCommand(volumeID, e.homeMountPoint(), slotMountInfo, slotSysBlock, slotXFSStats, slotBlockDir))
}
