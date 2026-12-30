package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// Bounds of waitTasksGone, in polls 3 s apart. The longest ordinary stop is the 120 s stop
// timeout plus the task's own teardown (measured: a task was STOPPED about 55 s after its
// container had exited). Past the bound the slot is not reporting stops, and that is the
// dark-slot handling's to resolve, not this wait's.
const (
	tasksGonePolls = 100
	// tasksGoneOneLook is for a release that has somewhere else to go. A Start that takes a
	// dormant home's slot runs on the request's thread, which the ingress cuts at 60 s, and
	// tries the next victim instead; the sweeper's stages share one budget, and its next pass
	// asks again.
	tasksGoneOneLook = 1
)

// errTasksNotGone is waitTasksGone running out of polls.
var errTasksNotGone = errors.New("the previous task may still hold the home")

type tasksGonePollsKey struct{}

// withTasksGonePolls bounds the waitTasksGone of the release that runs under ctx.
func withTasksGonePolls(ctx context.Context, polls int) context.Context {
	return context.WithValue(ctx, tasksGonePollsKey{}, polls)
}

// waitTasksGone waits until no task of the workspace can hold the home on the slot
// instanceID. Detaching while the container still holds the mount is the failure mode this
// exists to prevent.
//
// The service's running and pending counts alone do not say so: a task that was asked to stop
// is in neither, while its container runs on for up to the stop timeout. The host's umount
// does not fail then either (the container has its own mount namespace), so the detach would
// take the disk away under a live filesystem. Every task has to be STOPPED, and a task list
// that could not be read is not an answer. The listings are eventually consistent, so what
// follows this wait asks the slot itself as well (homeLiveCheckScript, homeInUseCheckScript).
func (e *ecsEC2Runtime) waitTasksGone(ctx context.Context, instanceID string) error {
	limit, ok := ctx.Value(tasksGonePollsKey{}).(int)
	if !ok {
		limit = tasksGonePolls
	}
	for poll := 1; ; poll++ {
		s, ok, err := e.base.describeService(ctx)
		if err != nil {
			return err
		}
		wanted := ok && s.DesiredCount > 0
		counted := ok && (s.RunningCount > 0 || s.PendingCount > 0)
		holding := ""
		if counted {
			holding = fmt.Sprintf("the service counts %d running and %d pending", s.RunningCount, s.PendingCount)
		} else if holding = e.taskHoldingSlot(ctx, instanceID); holding == "" {
			return nil
		}
		// A box that is down, or on its way down, runs no container for much longer and never
		// reports the stop; the release waits out `stopping` itself. Without this a slot that
		// was stopped with a task on it could never be reclaimed.
		if !counted || !wanted {
			switch e.slotStateName(ctx, instanceID) {
			case "stopping", "stopped", "shutting-down", "terminated", "gone":
				return nil
			}
		}
		if wanted {
			return fmt.Errorf("service %s is at desired %d; not releasing its slot", e.base.name, s.DesiredCount)
		}
		if poll >= limit {
			return fmt.Errorf("%w: %s on slot %s: %s", errTasksNotGone, e.base.name, instanceID, holding)
		}
		if err := e.sleep(ctx, 3*time.Second); err != nil {
			return fmt.Errorf("%w (%s)", err, holding)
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
		if last == "STOPPED" || last == "DELETED" || e.taskOnOtherSlot(ctx, t, instanceID) {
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
	listedAlready := map[string]bool{} // a task asked to stop between the two listings is in both
	for _, desired := range []ecstypes.DesiredStatus{ecstypes.DesiredStatusRunning, ecstypes.DesiredStatusStopped} {
		var next *string
		for {
			listed, err := lister.ListTasks(ctx, &ecs.ListTasksInput{
				Cluster: cluster, Family: aws.String(e.base.name), DesiredStatus: desired, NextToken: next,
			})
			if err != nil {
				return nil, fmt.Errorf("list the tasks of %s: %w", e.base.name, err)
			}
			for _, arn := range listed.TaskArns {
				if !listedAlready[arn] {
					listedAlready[arn] = true
					arns = append(arns, arn)
				}
			}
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

// Paths on the slot that the checks below read; parameters of the scripts for a test.
const (
	slotXFSStats = "/sys/fs/xfs"
	slotBlockDir = "/sys/class/block"
	slotProc     = "/proc"
)

// homeLiveCheckScript fails while the volume's filesystem is still mounted in any mount
// namespace. /proc/self/mountinfo shows this namespace only, and a container's bind mount
// keeps the filesystem alive after the host's umount; /sys/fs/xfs has one entry per live XFS
// filesystem of the whole kernel, named after its device. The device is found by its EBS
// serial first: a volume that no readable disk carries is not on this box, but one that could
// be behind a disk whose serial did not read is unknown, which is a failure. The wait is for
// the teardown that follows a container's exit.
const homeLiveCheckScript = `if [ ! -d "$XFSDIR" ] || [ ! -d "$BLOCKDIR" ]; then
  echo "cannot tell whether $VOL is in use: $XFSDIR or $BLOCKDIR is missing" >&2
  exit 1
fi
dev=
unread=
for d in "$BLOCKDIR"/nvme*; do
  [ -e "$d" ] || continue
  [ -e "$d/partition" ] && continue
  n=$(basename "$d")
  serial=$(lsblk -ndo SERIAL "/dev/$n" | tr -d ' -')
  if [ -z "$serial" ]; then
    unread="$unread $n"
  elif [ "$serial" = "$VOL" ]; then
    dev=$n
  fi
done
if [ -z "$dev" ]; then
  [ -z "$unread" ] && exit 0
  echo "cannot tell whether $VOL is in use: no serial for$unread" >&2
  exit 1
fi
for _ in 1 2 3 4 5 6 7 8 9 10; do
  live=
  for x in "$XFSDIR/$dev" "$XFSDIR/$dev"p[0-9]*; do
    [ -e "$x" ] && live=$x
  done
  [ -n "$live" ] || exit 0
  sleep 2
done
echo "$VOL ($dev) is unmounted on the host but another mount namespace still uses it" >&2
exit 1`

// homeInUseCheckScript fails while a container holds the mounted home: a mount of the same
// device outside the directory the slot mounts homes under. A host service with a mount
// namespace of its own has a copy of the slot's mount at its own path, which is not a use.
// A process whose mounts cannot be read is unknown, which is a failure too, unless it has
// ended: a gone process, or a zombie, has no mount namespace any more.
const homeInUseCheckScript = `DEV=$(awk -v m="$MP" '$5 == m { d = $3 } END { print d }' "$PROCDIR/self/mountinfo")
[ -n "$DEV" ] || { echo "no device is mounted at $MP" >&2; exit 1; }
# 0: a container uses the home, 1: none does, 2: cannot tell
home_use() {
  for p in "$PROCDIR"/[0-9]*; do
    if ! mounts=$(cat "$p/mountinfo" 2>/dev/null); then
      [ -e "$p" ] || continue
      case $(awk '/^State:/ { print $2 }' "$p/status" 2>/dev/null) in Z|X) continue ;; esac
      why="the mounts of process $(basename "$p") cannot be read"
      return 2
    fi
    printf '%s\n' "$mounts" | awk -v d="$DEV" -v base="$MPBASE/" '$3 == d && index($5, base) != 1 { found = 1 } END { exit found ? 10 : 11 }'
    case $? in
      10) why="process $(basename "$p") in a container still uses it"; return 0 ;;
      11) ;;
      *) why="the mounts of process $(basename "$p") cannot be parsed"; return 2 ;;
    esac
  done
  return 1
}
n=0
while :; do
  home_use
  [ $? -eq 1 ] && break
  n=$((n + 1))
  [ "$n" -lt 10 ] || { echo "not clearing the home at $MP: $why" >&2; exit 1; }
  sleep 2
done
`

func homeLiveCheckCommand(volumeID, xfsdir, blockdir string) string {
	return fmt.Sprintf("VOL=%s XFSDIR=%s BLOCKDIR=%s\n", strings.ReplaceAll(volumeID, "-", ""), xfsdir, blockdir) + homeLiveCheckScript
}

// homeReleaseCommand is homeUmountCommand followed by the check that nothing else on the slot
// keeps the filesystem alive: the second half of what a detach rests on.
func homeReleaseCommand(volumeID, mp, mountinfo, sysblock, xfsdir, blockdir string) string {
	return "(\n" + homeUmountCommand(mp, mountinfo, sysblock) + "\n) || exit 1\n" +
		homeLiveCheckCommand(volumeID, xfsdir, blockdir)
}

// umountHomeForDetach is umountHome for a release: it succeeds only once the home's
// filesystem is gone from the whole slot.
func (e *ecsEC2Runtime) umountHomeForDetach(ctx context.Context, volumeID, instanceID string) error {
	return e.runOnSlot(ctx, instanceID,
		homeReleaseCommand(volumeID, e.homeMountPoint(), slotMountInfo, slotSysBlock, slotXFSStats, slotBlockDir))
}

// checkHomeNotLive is that check alone, for a release whose umount ran before its wait.
func (e *ecsEC2Runtime) checkHomeNotLive(ctx context.Context, volumeID, instanceID string) error {
	return e.runOnSlot(ctx, instanceID, homeLiveCheckCommand(volumeID, slotXFSStats, slotBlockDir))
}

// guardedWipeCommand is a home wipe that starts only once no container uses the home.
func guardedWipeCommand(mp, proc, wipe string) string {
	return fmt.Sprintf("mountpoint -q %[1]s || { echo %[1]s is not mounted >&2; exit 1; }\nMP=%[1]s MPBASE=%[2]s PROCDIR=%[3]s\n",
		shellQuote(mp), ec2HomeMountBase, proc) + homeInUseCheckScript + wipe
}
