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
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

// --- mount / umount (SSM) ---

func (e *ecsEC2Runtime) homeMountPoint() string {
	return ec2HomeMountBase + "/" + e.base.membershipID
}

// mountHome runs `af-mount <volume-id> <mountpoint> --mkfs` on the slot. The helper is
// placed by the launch template's user-data, resolves the NVMe device from the volume
// id (the device name we asked for is not what the kernel shows on Nitro), and only
// formats when blkid finds no filesystem — which is why --mkfs can be passed
// unconditionally and a retried mount never eats a home.
//
// It holds homeLockMount, and under it first confirms the home is still on the slot: a
// release that ran while this launch was on its way has detached it, and mounting then
// would either wait out af-mount's device search and fail, or — had the release not yet
// detached — mount a filesystem the release is about to pull (see homeMountLocks).
func (e *ecsEC2Runtime) mountHome(ctx context.Context, p ec2Placement) error {
	// The wait is outside the lock on purpose: a Stop's release needs homeLockMount to
	// unmount and detach, and must not queue behind a slow attach. mountHomeLocked
	// re-checks that the home is still on the slot once the lock is held.
	if err := e.waitHomeAttached(ctx, p); err != nil {
		return err
	}
	var err error
	for attempt := 0; ; attempt++ {
		err = e.mountHomeOnce(ctx, p)
		// The attachment read `attached` but the guest has not enumerated the device yet
		// (af-mount gave up after 30s): not a broken slot until it has happened a few
		// times in a row. The lock is dropped between attempts.
		if !errors.Is(err, errDeviceNotFound) || attempt >= homeDeviceRetries {
			return err
		}
		log.Printf("ecs-ec2: %s: device for %s not visible on %s yet, retrying the mount", e.base.name, p.volumeID, p.instanceID)
		if serr := e.sleep(ctx, homeAttachPoll); serr != nil {
			return serr
		}
	}
}

func (e *ecsEC2Runtime) mountHomeOnce(ctx context.Context, p ec2Placement) error {
	lctx, unlock, err := e.lockHome(ctx, homeLockMount)
	if err != nil {
		return err
	}
	defer unlock()
	err = e.mountHomeLocked(lctx, p)
	if err != nil && strings.Contains(err.Error(), "device for "+p.volumeID+" not found") {
		err = fmt.Errorf("%w: %w", errDeviceNotFound, err)
	}
	return homeGuardOf(lctx).outcome(err)
}

func (e *ecsEC2Runtime) mountHomeLocked(ctx context.Context, p ec2Placement) error {
	if !e.homeStillOn(ctx, p) {
		return fmt.Errorf("%s on %s: %w", p.volumeID, p.instanceID, errHomeLeftSlot)
	}
	// No attachment wait here: release.go re-mounts a home that was already attached and
	// mounted, and the wait belongs outside the lock (see mountHome).
	return e.runOnSlot(ctx, p.instanceID, homeMountCommand(p.volumeID, e.homeMountPoint(), slotMountInfo, slotSysBlock))
}

// homeAttachBudget bounds how long a mount waits for the home's attachment to leave
// `attaching`. AttachVolume answers while the attachment is still `attaching`, and the
// guest only sees the NVMe device once it is `attached`; af-mount itself gives up after
// 30s, so sending it early turns a slow attach into a quarantined healthy slot. A
// var only so a test can shorten it.
var homeAttachBudget = 3 * time.Minute

const (
	homeAttachPoll = 2 * time.Second
	// homeDeviceRetries is how many more times a mount is sent after af-mount reports the
	// device missing although the attachment is `attached`.
	homeDeviceRetries = 2
)

// errHomeAttachUnknown is a wait that ran out while DescribeVolumes could not be read: no
// evidence about the slot, so the caller must not quarantine for it.
var errHomeAttachUnknown = errors.New("the home's attachment state could not be read")

// errDeviceNotFound marks af-mount's "device for vol-... not found".
var errDeviceNotFound = errors.New("af-mount did not find the home's device")

// waitHomeAttached returns once the home's attachment to p.instanceID reads `attached`.
// It ends with the Start's context (that error is returned as is), and with
// homeAttachBudget. Still `attaching` at the end is a broken slot and a plain error (the
// caller quarantines); an unreadable API at the end is errHomeAttachUnknown (it does not).
// A read error is retried like `attaching`, backing off, because a slow EBS is when
// DescribeVolumes throttles. A missing volume or attachment is errHomeLeftSlot.
func (e *ecsEC2Runtime) waitHomeAttached(ctx context.Context, p ec2Placement) error {
	var elapsed time.Duration
	readErrs := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		delay := homeAttachPoll
		out, err := e.ec2.DescribeVolumes(ctx, &ec2.DescribeVolumesInput{VolumeIds: []string{p.volumeID}})
		unreadable := err != nil
		if unreadable {
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			readErrs++
			delay = homeAttachPoll << min(readErrs, 3)
		} else {
			readErrs = 0
			if len(out.Volumes) == 0 {
				return fmt.Errorf("%s on %s: %w", p.volumeID, p.instanceID, errHomeLeftSlot)
			}
			state, found := ec2types.VolumeAttachmentState(""), false
			for _, a := range out.Volumes[0].Attachments {
				if aws.ToString(a.InstanceId) == p.instanceID {
					state, found = a.State, true
				}
			}
			switch {
			case !found || state == ec2types.VolumeAttachmentStateDetaching || state == ec2types.VolumeAttachmentStateDetached:
				return fmt.Errorf("%s on %s: %w", p.volumeID, p.instanceID, errHomeLeftSlot)
			case state != ec2types.VolumeAttachmentStateAttaching:
				return nil
			}
		}
		if elapsed >= homeAttachBudget {
			if unreadable {
				return fmt.Errorf("%s on %s: %w: %v", p.volumeID, p.instanceID, errHomeAttachUnknown, err)
			}
			return fmt.Errorf("volume %s still attaching to %s after %s", p.volumeID, p.instanceID, homeAttachBudget)
		}
		if err := e.sleep(ctx, delay); err != nil {
			return err
		}
		elapsed += delay
	}
}

// umountHome succeeds only when nothing is left mounted at the home's mountpoint
// (homeUmountCommand). Callers that detach afterwards hold homeLockMount across both.
func (e *ecsEC2Runtime) umountHome(ctx context.Context, instanceID string) error {
	return e.runOnSlot(ctx, instanceID, homeUmountCommand(e.homeMountPoint(), slotMountInfo, slotSysBlock))
}

// errSlotCommandNotSent matches a runOnSlot error after which no command can be running on
// the slot: nothing was accepted, so nothing needs undoing or recording.
var errSlotCommandNotSent = errors.New("the slot command was not sent")

// slotCommandNotSent keeps the error's own text and adds errSlotCommandNotSent to its chain.
type slotCommandNotSent struct{ error }

func (e slotCommandNotSent) Unwrap() []error { return []error{e.error, errSlotCommandNotSent} }

type alsoHeldKey struct{}

// withAlsoHeld makes runOnSlot check g before each send, besides the guard of the lock ctx
// runs under. A command is recorded on the latter only.
func withAlsoHeld(ctx context.Context, g *homeLockGuard) context.Context {
	return context.WithValue(ctx, alsoHeldKey{}, g)
}

func alsoHeldOf(ctx context.Context) *homeLockGuard {
	g, _ := ctx.Value(alsoHeldKey{}).(*homeLockGuard)
	return g
}

// slotCommandLabel is how a command is named in an error or a log line: its first line, and
// how many more there are. A script sent whole (the EFS mounts) would otherwise put some
// twenty lines into every line that mentions it; what went wrong is in the command's
// stderr, which the caller appends.
func slotCommandLabel(command string) string {
	first, rest, more := strings.Cut(command, "\n")
	if !more {
		return command
	}
	return fmt.Sprintf("%s … (+%d lines)", first, strings.Count(strings.TrimRight(rest, "\n"), "\n")+1)
}

// Slot command bounds. A command SSM accepted can sit Pending for as long as the slot's
// agent is away, and nothing the CP holds (a home lock, a lease) outlives every such wait:
// delivered after the lock was let go, a mount lands between a release's umount and its
// detach. So every command carries the time it may still start by, and refuses past it.
const (
	// slotCommandDeliveryBound is how long after its send a command may still start. SSM is
	// given it as TimeoutSeconds (30 s is the least it takes), and the script checks it
	// itself (slotCommandGuard), so a command is harmless after it even when SSM's own count
	// differs, or the CP that sent it is gone.
	slotCommandDeliveryBound = 30 * time.Second
	// slotClockSkew is how far the slot's clock may be off the CP's. Both follow the
	// Amazon Time Sync Service, which keeps them within milliseconds.
	slotClockSkew = 5 * time.Second
	// slotCommandKillMargin covers the agent's kill and report after executionTimeout.
	slotCommandKillMargin = 30 * time.Second
	// slotCommandExpiredMarker is what slotCommandGuard prints when it refuses, and
	// slotCommandExpiredCode the status it exits with.
	slotCommandExpiredMarker = "af-slot-command-expired"
	slotCommandExpiredCode   = 97
	// slotCommandPollTimeout bounds one GetCommandInvocation, so a call that never answers
	// cannot keep a lock past its command's bounds.
	slotCommandPollTimeout = 20 * time.Second
)

// slotCommandLimits is how long a command sent under a home lock may run once started.
type slotCommandLimits struct {
	// exec is the command's executionTimeout: the agent kills the script's process group then.
	exec time.Duration
	// tail is how long a child may outlive that kill: `timeout` puts the command it runs in a
	// process group of its own, out of the agent's reach, so such a child ends only at its
	// own limit. The longest `timeout` the script runs; 0 when it runs none.
	tail time.Duration
}

// homeCommandLimits is for af-mount, af-umount and the checks around them: af-mount waits up
// to 30 s for the device and then formats a fresh home; measured, a mount runs in 3 s at
// most (docs/log/64 §64.38).
var homeCommandLimits = slotCommandLimits{exec: 5 * time.Minute}

// slotCommandBounds are the times one send of a slot command is held to.
type slotCommandBounds struct {
	// start is the last moment the script may begin, by the slot's clock.
	start time.Time
	// until is when the command can no longer run at all, by the CP's clock: start, the
	// run bound (slotCommandRunBound) and the skew. A home lock is kept until then.
	until time.Time
}

// slotCommandBoundsAt is the bounds of a command sent at now under the leases of gs, given
// the clock skew and the run bound. The start is drawn in to the earliest lease's deadline
// less the clock skew: a CP that dies right after the send stops renewing, and the next
// holder takes the lease at that deadline, so a late start must already be refused by then.
// ok is false when no start is left before that (the lease is about to run out: wait for
// its renewal). Only the start is held within the lease: a command that passed its guard
// before a dead CP's lease lapsed can still run past it, for up to its run bound, as no
// other CP knows of it.
func slotCommandBoundsAt(now time.Time, skew, run time.Duration, gs ...*homeLockGuard) (b slotCommandBounds, ok bool) {
	b.start = now.Add(slotCommandDeliveryBound)
	for _, g := range gs {
		if held, lease := g.leaseDeadline(); lease && held.Add(-skew).Before(b.start) {
			b.start = held.Add(-skew)
		}
	}
	b.until = b.start.Add(run + skew)
	return b, b.start.After(now)
}

// slotCommandGuard is the line a slot script starts with: at or past start by the slot's
// clock (to the second, rounded down), or with no clock to read, it exits before anything
// else runs.
func slotCommandGuard(start time.Time) string {
	at := start.Unix()
	return fmt.Sprintf(`[ "$(date +%%s)" -lt %d ] 2>/dev/null || { echo "%s: not started by %d" >&2; exit %d; }`,
		at, slotCommandExpiredMarker, at, slotCommandExpiredCode)
}

// slotCommandRefusedLate reports an invocation the guard refused: nothing else in the
// script ran. Its exit status and its marker both, so a failure whose output only happens
// to mention the marker is not taken for one.
func slotCommandRefusedLate(inv *ssm.GetCommandInvocationOutput) bool {
	return inv.Status == ssmtypes.CommandInvocationStatusFailed && inv.ResponseCode == slotCommandExpiredCode &&
		strings.HasPrefix(strings.TrimSpace(aws.ToString(inv.StandardErrorContent)), slotCommandExpiredMarker+":")
}

// slotCommandDeliveryTimedOut reports an invocation SSM gave up delivering. SSM says the same
// when it delivered the command and never heard back, so it is no proof that nothing ran.
// The API documents the detail with spaces; the other spelling is accepted as well.
func slotCommandDeliveryTimedOut(inv *ssm.GetCommandInvocationOutput) bool {
	if inv.Status != ssmtypes.CommandInvocationStatusTimedOut {
		return false
	}
	d := aws.ToString(inv.StatusDetails)
	return d == "Delivery Timed Out" || d == "DeliveryTimedOut"
}

func (e *ecsEC2Runtime) slotClockSkew() time.Duration {
	if e.clockSkew > 0 {
		return e.clockSkew
	}
	return slotClockSkew
}

// slotCommandRunBound is how long after its start a command under limits can still run.
func (e *ecsEC2Runtime) slotCommandRunBound(limits slotCommandLimits) time.Duration {
	if e.runBound > 0 {
		return e.runBound
	}
	return limits.exec + limits.tail + slotCommandKillMargin
}

// noSDKRetry turns the SDK's own retries off for one call. A SendCommand the service
// accepted and whose answer was lost would otherwise be sent again under the same input,
// and only the second command's id come back: the first runs unrecorded.
func noSDKRetry(o *ssm.Options) { o.Retryer = aws.NopRetryer{} }

// runOnSlot is runOnSlotWithin for the home's own commands (homeCommandLimits).
func (e *ecsEC2Runtime) runOnSlot(ctx context.Context, instanceID, command string) error {
	return e.runOnSlotWithin(ctx, instanceID, command, homeCommandLimits)
}

// runOnSlotWithin sends one shell command through SSM and waits for it. SendCommand is
// retried for a while because a freshly booted slot registers with SSM a little after
// it registers with ECS, and an InvalidInstanceId there is a timing artifact rather
// than a failure.
//
// Every send is bounded (slotCommandBounds): it starts within slotCommandDeliveryBound or
// not at all. One the guard refused is sent again at once. One that may have run without
// being seen (SSM gave up delivering it, or the send's answer was lost) is sent again only
// after resendAfter, so a slot whose agent is away is waited for as long as ctx lasts.
//
// Under a home lock (homeGuardOf) each send is preceded by the lock's check, its start is
// held within the lease, it runs for at most limits.exec, and it is recorded on the lock
// until it is seen ending or its bounds pass, so the lock is not let go while it may still
// run. There, a send that may have run unseen is waited out before the next, so two copies
// never run together and nothing the caller does next under the lock is overtaken by it;
// outside a lock only its start is, and a copy may still be running when the next starts. A timed-out command is not seen ending: the agent may not have stopped it yet. A
// second lock the caller holds (withAlsoHeld) is checked, and bounds the start, too.
//
// An error that leaves no command possibly run on the slot (every send was refused or
// refused by the guard, or none was made) matches errSlotCommandNotSent.
func (e *ecsEC2Runtime) runOnSlotWithin(ctx context.Context, instanceID, command string, limits slotCommandLimits) error {
	g := homeGuardOf(ctx)
	also := alsoHeldOf(ctx)
	maybeSent := false
	notSent := func(err error) error {
		if maybeSent {
			return err
		}
		return slotCommandNotSent{err}
	}
	attempt := 0
	for {
		var cmdID string
		var b slotCommandBounds
		for {
			attempt++
			if err := g.check(); err != nil {
				return notSent(fmt.Errorf("ssm send %q to %s: %w", slotCommandLabel(command), instanceID, err))
			}
			if err := also.check(); err != nil {
				return notSent(fmt.Errorf("ssm send %q to %s: %w", slotCommandLabel(command), instanceID, err))
			}
			if err := ctx.Err(); err != nil {
				return notSent(fmt.Errorf("ssm send %q to %s: %w", slotCommandLabel(command), instanceID, err))
			}
			var ok bool
			b, ok = slotCommandBoundsAt(e.now(), e.slotClockSkew(), e.slotCommandRunBound(limits), g, also)
			var err error
			wait := 3 * time.Second
			if ok {
				// A map per send: the input is not to be changed once handed over.
				params := map[string][]string{"commands": {slotCommandGuard(b.start), command}}
				if g != nil {
					params["executionTimeout"] = []string{fmt.Sprint(int(limits.exec / time.Second))}
				}
				var out *ssm.SendCommandOutput
				out, err = e.ssmc.SendCommand(ctx, &ssm.SendCommandInput{
					DocumentName:   aws.String("AWS-RunShellScript"),
					InstanceIds:    []string{instanceID},
					Parameters:     params,
					TimeoutSeconds: aws.Int32(int32(slotCommandDeliveryBound / time.Second)),
					Comment:        aws.String(slotVolumeCommandComment),
				}, noSDKRetry)
				if err == nil && out.Command != nil {
					cmdID = aws.ToString(out.Command.CommandId)
					g.sent(cmdID, instanceID, b.until)
					break
				}
				if err == nil || !(ssmSendRefused(err) || ssmSendNotMade(err)) {
					g.sendUnknown(b.until)
					maybeSent = true
					wait = e.resendAfter(g, b)
				}
			} else {
				err = errors.New("the home's lease is about to run out; waiting for its renewal")
			}
			// SAY SOMETHING. A slot whose SSM agent never came back swallows every mount and
			// unmount silently, and the workspace just sits at `starting` with no clue why —
			// which is exactly how a live run burned ten minutes before anyone could tell
			// that SSM, not ECS, was the thing that was stuck.
			if attempt%5 == 1 {
				log.Printf("ecs-ec2: slot %s is not answering SSM yet (attempt %d, %q): %v",
					instanceID, attempt, slotCommandLabel(command), err)
			}
			if err := e.sleep(ctx, wait); err != nil {
				return notSent(fmt.Errorf("ssm send %q to %s: %w", slotCommandLabel(command), instanceID, err))
			}
		}
		inv, err := e.waitSlotCommand(ctx, g, cmdID, instanceID)
		if err != nil {
			return err
		}
		switch {
		case slotCommandRefusedLate(inv):
		case slotCommandDeliveryTimedOut(inv):
			// It stays recorded until its bounds pass (waitSlotCommand did not end it).
			maybeSent = true
			wait := e.resendAfter(g, b)
			if attempt%5 == 1 {
				log.Printf("ecs-ec2: %q was not delivered to %s within its bound (attempt %d); sending it again in %s",
					slotCommandLabel(command), instanceID, attempt, wait.Round(time.Second))
			}
			if err := e.sleep(ctx, wait); err != nil {
				return fmt.Errorf("ssm send %q to %s: %w", slotCommandLabel(command), instanceID, err)
			}
			continue
		case inv.Status == ssmtypes.CommandInvocationStatusSuccess:
			return nil
		default:
			return fmt.Errorf("%q on %s: %s: %s", slotCommandLabel(command), instanceID, inv.Status,
				strings.TrimSpace(aws.ToString(inv.StandardErrorContent)))
		}
		if attempt%5 == 1 {
			log.Printf("ecs-ec2: %q was not started on %s within its bound (attempt %d); sending it again",
				slotCommandLabel(command), instanceID, attempt)
		}
		if err := e.sleep(ctx, 3*time.Second); err != nil {
			return notSent(fmt.Errorf("ssm send %q to %s: %w", slotCommandLabel(command), instanceID, err))
		}
	}
}

// resendAfter is how long to wait before sending again after a send b that may have run
// unseen. Under a lock, until it can no longer run (b.until): SSM's word that it was not
// delivered is no proof, and a copy still running could undo what the next send, or the
// caller's next step under the same lock, does. Outside a lock, where every command is one
// that may run twice in a row (a wipe, a grow, an EFS unmount), until it can no longer start.
func (e *ecsEC2Runtime) resendAfter(g *homeLockGuard, b slotCommandBounds) time.Duration {
	at := b.until
	if g == nil {
		at = b.start.Add(e.slotClockSkew())
	}
	return max(3*time.Second, at.Sub(e.now()))
}

// waitSlotCommand polls one sent command until SSM reports it final, and returns its last
// invocation. It is ended on g only when that also means it has stopped (ssmCommandEnded).
//
// Poll on a ramp rather than a flat 2s, and ask EARLY. Measured on the production
// deployment's pool (docs/log/64 §64.38, n=37 mounts over 5 days): `af-mount` itself runs
// in 0.6s median / 3.0s max, and SSM queues it in another 0.2–0.7s — so the command
// is almost always finished before the CP has even asked once. A flat 2s pre-sleep
// therefore spent ~1.5s per call doing nothing, twice on the swap path (umount on the
// old slot, mount on the new one). The ramp keeps the tail cheap: the poll widens to
// the same 2s within a few rounds, so a mount that genuinely takes a minute (mkfs on
// a fresh 50 GiB home) costs the same number of API calls it always did.
//
// ⚠️ This is a small win on purpose. The measurement it comes from is that the mount
// was NEVER the 10–30s the earlier estimate charged it (§64.17.5); it is ~2–4s out of
// a 110–147s Start. Do not expect a Start to get noticeably faster from this.
func (e *ecsEC2Runtime) waitSlotCommand(ctx context.Context, g *homeLockGuard, cmdID, instanceID string) (*ssm.GetCommandInvocationOutput, error) {
	delay := 300 * time.Millisecond
	for {
		if err := e.sleep(ctx, delay); err != nil {
			return nil, err
		}
		if delay < 2*time.Second {
			if delay *= 2; delay > 2*time.Second {
				delay = 2 * time.Second
			}
		}
		pctx, cancel := context.WithTimeout(ctx, slotCommandPollTimeout)
		inv, err := e.ssmc.GetCommandInvocation(pctx, &ssm.GetCommandInvocationInput{
			CommandId:  aws.String(cmdID),
			InstanceId: aws.String(instanceID),
		})
		cancel()
		if err != nil {
			continue // InvocationDoesNotExist right after SendCommand is normal
		}
		if ssmCommandEnded(inv.Status) {
			g.ended(cmdID)
		}
		if ssmCommandEnded(inv.Status) || inv.Status == ssmtypes.CommandInvocationStatusTimedOut {
			return inv, nil
		}
	}
}
