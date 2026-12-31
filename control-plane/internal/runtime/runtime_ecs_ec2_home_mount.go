package runtime

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
)

// homeMountLocks serialises, per workspace, a mount of its home against the umount→detach
// half of a release. Without it a Start's background launch and a release (a golden seed's
// teardown, an eviction, Destroy) drive the same slot and the same mountpoint at once, and
// the interleaving "release umounts (nothing mounted yet) → launch mounts → release
// detaches" leaves a mount whose device is gone. That mount answers every later stat of
// /af-home/<id> with EIO, so each later mount of the same membership on that slot fails and
// the slot is quarantined (measured on a sandbox pool: SSM history shows the af-mount
// landing one second after the DetachVolume, twice, on two slots).
//
// The mutex serialises one process; across CP replicas the store lease lockHome takes
// with it does (homeLockMount). The slot-side recovery in staleHomeMountScript still saves
// a slot where neither held.
var homeMountLocks sync.Map // replica + workspace name -> homeSem

// errHomeLeftSlot is a mount that found the home no longer attached to the slot it was
// placed on: a release took it off in the meantime. It says nothing about the slot, so the
// caller must not quarantine for it.
var errHomeLeftSlot = fmt.Errorf("the home is no longer attached to the slot it was placed on")

// homeStillOn reports whether p's volume is still the home and still attached to p's slot.
// An unreadable answer counts as yes: the mount then runs and fails or succeeds on its own
// merits, which is what it did before this check existed.
func (e *ecsEC2Runtime) homeStillOn(ctx context.Context, p ec2Placement) bool {
	vol, err := e.homeVolume(ctx)
	if err != nil {
		return true
	}
	return vol != nil && aws.ToString(vol.VolumeId) == p.volumeID && attachedInstance(vol) == p.instanceID
}

// homeShownOn is homeStillOn for a step that stops or re-tags the box: nil only when the
// home was read to be on it. errHomeLeftSlot says it is not; any other error says nothing
// about it, and the box may be another member's.
//
// The volume and the instance both have to say so. Each view is eventually consistent, and a
// volume can still read as attached to a box that another home is on by now.
func (e *ecsEC2Runtime) homeShownOn(ctx context.Context, volumeID, instanceID string) error {
	for try := 1; ; try++ {
		err := e.homeOnBothViews(ctx, volumeID, instanceID)
		if err == nil || errors.Is(err, errHomeLeftSlot) {
			return err
		}
		if try >= homeShownTries {
			return fmt.Errorf("read where %s is attached: %w", volumeID, err)
		}
		if serr := e.sleep(ctx, 2*time.Second); serr != nil {
			return fmt.Errorf("read where %s is attached: %w", volumeID, err)
		}
	}
}

// homeShownTries is how often homeShownOn reads before it gives up on a throttled API, or on
// an instance that does not list a fresh attachment yet.
const homeShownTries = 3

func (e *ecsEC2Runtime) homeOnBothViews(ctx context.Context, volumeID, instanceID string) error {
	left := fmt.Errorf("%s on %s: %w", volumeID, instanceID, errHomeLeftSlot)
	vols, err := e.ec2.DescribeVolumes(ctx, &ec2.DescribeVolumesInput{VolumeIds: []string{volumeID}})
	if isAWSNotFound(err) {
		return left
	}
	if err != nil {
		return err
	}
	if len(vols.Volumes) != 1 || attachedInstance(&vols.Volumes[0]) != instanceID {
		return left
	}
	inst, err := e.readSlot(ctx, instanceID)
	if err != nil {
		return err
	}
	for _, m := range inst.BlockDeviceMappings {
		if aws.ToString(m.DeviceName) != ec2HomeDevice || m.Ebs == nil {
			continue
		}
		if aws.ToString(m.Ebs.VolumeId) == volumeID {
			return nil
		}
		return left
	}
	return fmt.Errorf("slot %s does not list %s", instanceID, volumeID)
}

// quarantineUmountBudget bounds quarantineSlot's unmount: up to slotCommandDeliveryBound for
// the command to start, and some 20 s for the check that no container holds the home.
const quarantineUmountBudget = 75 * time.Second

// quarantineLockBudget bounds quarantine's wait for the home's mount lock, and
// quarantineCleanupBudget everything up to the re-tag and the detach. The instance
// stop and the claim have quarantineStopBudget each: the stop has to be sent even when
// another holder keeps the lock, the store cannot be reached, or SSM never answers.
const (
	quarantineCleanupBudget = 4 * time.Minute
	quarantineStopBudget    = time.Minute
)

var quarantineLockBudget = 30 * time.Second // a var only so a test can shorten it

// claimGenLocks serialises, per workspace, a Start's increment of its Start count against
// unclaimIfOurs's last check of it through the end of its DeleteTags. Without it the
// delete can be in flight (slow, retried by the SDK) while a later Start increments the
// count and writes its own claim on the same slot; the key-only delete then lands after
// and removes that claim. Held only for one tag call, never across a Start's work. Across
// replicas the store lease lockHome takes with it (homeLockClaim) does the same.
var claimGenLocks sync.Map // replica + workspace name -> homeSem

// beginStart counts a Start and returns its number: in the store where there is one, so a
// release on any replica sees it (startedSince).
func (e *ecsEC2Runtime) beginStart(ctx context.Context) (int64, error) {
	lctx, unlock, err := e.lockHome(ctx, homeLockClaim)
	if err != nil {
		return 0, err
	}
	defer unlock()
	var gen int64
	if e.leases == nil {
		gen = e.generation().Add(1)
	} else {
		gen, err = e.leases.BumpCPCounter(lctx, homeStartGen+e.base.name)
		if err = homeGuardOf(lctx).outcome(err); err != nil {
			// A count that landed after the lock was lost stays: a higher count only makes a
			// release or a failed launch leave the home alone.
			return 0, fmt.Errorf("count the start of %s: %w", e.base.name, err)
		}
	}
	if err := e.carryAfterBump(lctx, gen); err != nil {
		return 0, fmt.Errorf("count the start of %s: %w", e.base.name, err)
	}
	return gen, nil
}

// unclaimIfOurs drops the claim a failed launch placed, and only that one: the claim must
// still name the launch's slot, and no Start may have begun since the one the placement
// belongs to (p.gen). A claim carries no owner beyond the slot id, so the Start count is
// what tells a later Start's claim on the same slot from this one's. The last check and the
// delete run under homeLockClaim, so a Start that begins after the check, on any replica,
// cannot write its claim before the delete has completed. An unreadable count keeps the
// claim: it expires on its own.
func (e *ecsEC2Runtime) unclaimIfOurs(ctx context.Context, p ec2Placement) {
	if p.gen == 0 {
		return
	}
	if moved, err := e.startedSince(ctx, p.gen); err != nil || moved {
		return
	}
	vol, err := e.homeVolume(ctx)
	if err != nil || vol == nil || aws.ToString(vol.VolumeId) != p.volumeID {
		return
	}
	lctx, unlock, err := e.lockHome(ctx, homeLockClaim)
	if err != nil {
		return
	}
	defer unlock()
	if ec2TagValue(vol.Tags, EC2TagClaim) != p.instanceID {
		return
	}
	if moved, err := e.startedSince(lctx, p.gen); err != nil || moved {
		return
	}
	if homeGuardOf(lctx).check() != nil {
		return
	}
	e.unclaim(lctx, p.volumeID)
}

// Paths on the slot that the mount and umount commands read. Parameters rather than
// literals only so the test can run the same script against a fake /proc and /sys.
const (
	slotMountInfo = "/proc/self/mountinfo"
	slotSysBlock  = "/sys/dev/block"
)

// safeHomeMountPoint is the scope of everything below: one directory directly under
// /af-home, named with characters that need no quoting and no mountinfo escaping. A path
// outside it gets the plain helper call and nothing that could unmount anything.
var safeHomeMountPoint = regexp.MustCompile(`^` + ec2HomeMountBase + `/[A-Za-z0-9][A-Za-z0-9._-]*$`)

// staleHomeMountScript lazily unmounts a dead XFS mount at $MP: one whose block device is
// gone from $SYSBLOCK, which is what a volume detached while mounted leaves. Only a device
// that is confirmed gone qualifies. A mount whose device is still there is never lazily
// unmounted, even when its root cannot be read: that is an attached home with an I/O fault,
// possibly still in use, and a lazy umount would hide it from the umount check below while
// the release detaches it. Anything that is not XFS is left alone, and no path other than
// $MP is ever touched. It loops because a dead mount can sit under another one.
//
// The dead mount itself keeps the old NVMe namespace (and so its dev_t) referenced, so a
// newly attached volume cannot take over the dev_t while the dead mount is there.
//
// The slot's own af-mount carries the same lines (40-ec2-pool.yaml; a test keeps the two in
// step), but slots launched from an older launch template keep the af-mount they booted
// with, so the CP sends these lines in front of every mount and after every umount too.
//
// POSIX sh and no "${": the CFN copy sits inside Fn::Sub.
const staleHomeMountScript = `for _ in 1 2 3 4; do
  top=$(awk -v m="$MP" '$5 == m { d = $3; f = ""; for (i = 7; i < NF; i++) if ($i == "-") { f = $(i + 1); break } } END { print d " " f }' "$MOUNTINFO")
  devt=$(echo "$top" | cut -d ' ' -f 1)
  fstype=$(echo "$top" | cut -d ' ' -f 2)
  [ "$fstype" = xfs ] || break
  [ -e "$SYSBLOCK/$devt" ] && break
  echo "dead mount at $MP (device $devt is gone); detaching it lazily"
  umount -l "$MP" || break
done
`

func homeMountVars(mp, mountinfo, sysblock string) string {
	return fmt.Sprintf("MP=%s MOUNTINFO=%s SYSBLOCK=%s\n", mp, mountinfo, sysblock)
}

// unmountedHomeGuardScript makes the directory under $MP immutable while nothing is
// mounted at it. Nothing on the slot mounts the home at boot (only this CP does, over SSM),
// so after an in-place reboot ECS restarts the task before the home is back; without the
// guard Docker creates the bind source $MP/dev on the root disk, root-owned, and the Agent
// runs against that and exits. With it the task fails to start with an error naming
// $MP/dev, which is what sweepUnmountedHomes looks for. A filesystem mounted over the
// directory is not affected.
//
// A dev/ that a start (or a hand) left there would still be bound, so it goes: removed when
// empty, otherwise moved aside under a name no task binds, where the mounted home then hides
// it. Only then is the flag lifted, briefly, and it is asked again until dev/ is gone,
// because ECS may be retrying the task meanwhile and Docker can create dev/ in that window.
// A mountpoint already guarded with no dev/ is never unguarded: the re-mount runs exactly
// while ECS retries. Best-effort: a slot that cannot set the flag still mounts. $GROOT is
// empty on a slot; a test points it at a directory of its own.
const unmountedHomeGuardScript = `if ! awk -v m="$MP" '$5 == m { found = 1 } END { exit !found }' "$MOUNTINFO"; then
  G="$GROOT$MP"
  mkdir -p "$G"
  n=0
  while [ -e "$G/dev" ] && [ "$n" -lt 3 ]; do
    n=$((n + 1))
    chattr -i "$G" 2>/dev/null
    rmdir "$G/dev" 2>/dev/null || mv "$G/dev" "$G/dev.unmounted.$$.$n"
    chattr +i "$G" 2>/dev/null
  done
  chattr +i "$G" || echo "could not make $MP immutable; a task started while the home is not mounted would run on the root disk" >&2
  [ ! -e "$G/dev" ] || echo "$MP/dev is still there; a task started while the home is not mounted would bind it" >&2
fi
`

// homeMountCommand is the SSM script for a mount: clear a dead mount at the mountpoint,
// guard the bare mountpoint, then the slot's af-mount. af-mount's status is the script's.
func homeMountCommand(volumeID, mp, mountinfo, sysblock string) string {
	return homeMountCommandAt(volumeID, mp, mountinfo, sysblock, "")
}

// homeMountCommandAt is homeMountCommand with the guard's filesystem operations under groot,
// which only a test sets.
func homeMountCommandAt(volumeID, mp, mountinfo, sysblock, groot string) string {
	mount := fmt.Sprintf("af-mount %s %s --mkfs", volumeID, mp)
	if !safeHomeMountPoint.MatchString(mp) {
		return mount
	}
	return homeMountVars(mp, mountinfo, sysblock) + "GROOT='" + groot + "'\n" + staleHomeMountScript + unmountedHomeGuardScript + mount
}

// homeUmountCommand is the SSM script for an umount, and it succeeds only once nothing at
// all is mounted at the mountpoint — the confirmation releaseSlot's detach rests on. The
// af-umount of an older slot takes off one mount and calls a path whose stat fails "not
// mounted", so on its own it reports success over a second, stacked mount and over a dead
// one; the loop and the dead-mount pass are what close those. Each round clears dead
// mounts first, so a newer af-umount, which refuses to report success while anything is
// mounted, is never asked to unmount one.
func homeUmountCommand(mp, mountinfo, sysblock string) string {
	umount := fmt.Sprintf("af-umount %s", mp)
	if !safeHomeMountPoint.MatchString(mp) {
		return umount
	}
	var b strings.Builder
	b.WriteString(homeMountVars(mp, mountinfo, sysblock))
	clearedOrDone := staleHomeMountScript +
		`awk -v m="$MP" '$5 == m { found = 1 } END { exit !found }' "$MOUNTINFO" || exit 0` + "\n"
	b.WriteString("for _ in 1 2 3 4; do\n")
	b.WriteString(clearedOrDone)
	b.WriteString(umount + " || exit 1\n")
	b.WriteString("done\n")
	// The last af-umount may have taken off the last mount.
	b.WriteString(clearedOrDone)
	b.WriteString(`echo "$MP is still mounted" >&2` + "\n")
	b.WriteString("exit 1")
	return b.String()
}
