package runtime

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// errStartSuperseded ends a background Start that a Stop (or a later Start) overtook. The
// work is dropped without cleanup: the claim and the phase are no longer this Start's to
// remove, and the Stop has already cleared them.
var errStartSuperseded = errors.New("start superseded by a newer start or a stop")

// errStartLockUnavailable: the claim lock was never taken, so nothing was checked.
var errStartLockUnavailable = errors.New("claim lock unavailable")

// errStartCountUnknown: the Start count could not be read, so ownership is unknown.
var errStartCountUnknown = errors.New("start count unreadable")

// undoTries x claimLockWork bounds undoUnderStart.
const (
	undoTries     = 3
	claimLockWork = 20 * time.Second
)

// undoUnderStart runs step, a few tag calls that undo a placement and may be repeated, under the
// claim lock while the Start numbered gen has not been overtaken. A Start and a Stop wait for
// that lock on a request, so a step that is slow is cut off and the lock given back before it is
// tried again, with the owner asked again.
func (e *ecsEC2Runtime) undoUnderStart(ctx context.Context, gen int64, step func(context.Context) error) error {
	for i := 1; ; i++ {
		err := e.underStart(ctx, ec2Placement{gen: gen}, func(c context.Context) error {
			c, cancel := context.WithTimeout(c, claimLockWork)
			defer cancel()
			return step(c)
		})
		if err == nil || errors.Is(err, errStartSuperseded) || i == undoTries || e.sleep(ctx, startCountPoll) != nil {
			return err
		}
	}
}

// startSuperseded is the cheap, unlocked check at step boundaries. An unreadable count
// answers false: the locked check in underStart is the one that must not guess, and the
// steps in between leave the home attached the way a finished Stop does.
func (e *ecsEC2Runtime) startSuperseded(ctx context.Context, p ec2Placement) bool {
	if p.gen == 0 {
		return false
	}
	moved, err := e.startedSince(ctx, p.gen)
	return err == nil && moved
}

// underStart runs a service update (the task-definition pre-point, or the call that puts
// desiredCount at 1) only if no Stop or newer Start has overtaken this Start, with the check
// and the call under the same lock Stop's beginStart takes.
func (e *ecsEC2Runtime) underStart(ctx context.Context, p ec2Placement, raise func(context.Context) error) error {
	if p.gen == 0 {
		return raise(ctx)
	}
	lctx, unlock, err := e.lockHome(ctx, homeLockClaim)
	if err != nil {
		return fmt.Errorf("%w: %w", errStartLockUnavailable, err)
	}
	defer unlock()
	moved, err := e.startedSince(lctx, p.gen)
	if err != nil {
		return fmt.Errorf("%w: %w", errStartCountUnknown, err)
	}
	if moved {
		return errStartSuperseded
	}
	// The count was read under a lease that may have run out since (a paused process, a slow
	// answer): another replica's Stop can then have completed while the count still reads
	// as ours. The clock decides, not the timer callback (homeLockGuard).
	if err := homeGuardOf(lctx).check(); err != nil {
		return err
	}
	return homeGuardOf(lctx).outcome(raise(lctx))
}

// claimForStart writes the claim of a placement made by the Start numbered gen. Unlike a bare
// claim it is ordered against Stop's beginStart: written after a Stop has dropped the claim, it
// would show the stopped workspace as starting until it expires. An overtaken Start gets
// errStartSuperseded and writes nothing.
//
// A count that cannot be read is asked for again, because without a claim a deferred Start ends.
func (e *ecsEC2Runtime) claimForStart(ctx context.Context, gen int64, volumeID, instanceID string) error {
	for i := 0; ; i++ {
		err := e.underStart(ctx, ec2Placement{gen: gen}, func(c context.Context) error {
			return e.claim(c, volumeID, instanceID)
		})
		if !errors.Is(err, errStartCountUnknown) || i == startCountPolls || e.sleep(ctx, startCountPoll) != nil {
			return err
		}
	}
}

// setPhaseOfStart publishes a step of the Start numbered gen, unless a Stop or a newer Start has
// overtaken it. A Stop clears the phase once, so one written after it would stay.
//
// It takes no lock: a progress line is not worth a lease that the claim right after it may then
// have to wait for. Instead it replaces only the value it found before it looked at the count, so
// a newer Start's is never overwritten, and takes back only its own. The second look is enough,
// because a Stop counts first and clears last: one that it does not see has its clear still to
// come.
func (e *ecsEC2Runtime) setPhaseOfStart(ctx context.Context, gen int64, phase string) {
	p := ec2Placement{gen: gen}
	mine := &phase
	for written := false; !written; {
		found, had := startPhase.Load(e.base.name)
		if e.superseded(ctx, p) {
			return
		}
		// A write in between is not always a newer Start's: an older one may have taken its own
		// back. So look again rather than give up.
		if had {
			written = startPhase.CompareAndSwap(e.base.name, found, mine)
		} else {
			_, taken := startPhase.LoadOrStore(e.base.name, mine)
			written = !taken
		}
	}
	if e.superseded(ctx, p) {
		startPhase.CompareAndDelete(e.base.name, mine)
	}
}

// dropClaimOnStop removes the claim a converging Start put on the home, so State() reads
// stopped as soon as Stop returns instead of when the claim expires.
func (e *ecsEC2Runtime) dropClaimOnStop(ctx context.Context) {
	vol, err := e.homeVolume(ctx)
	if err != nil || vol == nil {
		return
	}
	if ec2TagValue(vol.Tags, EC2TagClaim) == "" {
		return
	}
	e.unclaim(ctx, aws.ToString(vol.VolumeId))
	log.Printf("ecs-ec2: stop dropped the claim of a converging start on %s", e.base.name)
}

// ifOwned runs fn (one AWS call, or a short run of them) only while this Start has not
// been overtaken, with the check and fn under the same lock Stop's beginStart takes: a Stop
// either lands before the check (fn is skipped, false) or after fn (it wins afterwards).
// Destructive steps of a failed launch go through it, because the slot or home they act on
// may already be a newer Start's. A lock that cannot be taken runs fn unguarded, as those
// steps did before: skipping a quarantine would leave a broken slot in the pool.
func (e *ecsEC2Runtime) ifOwned(ctx context.Context, p ec2Placement, fn func(context.Context)) bool {
	err := e.underStart(ctx, p, func(c context.Context) error {
		fn(c)
		return nil
	})
	if errors.Is(err, errStartSuperseded) {
		return false
	}
	if errors.Is(err, errStartCountUnknown) {
		return false
	}
	if errors.Is(err, errStartLockUnavailable) {
		log.Printf("ecs-ec2: could not take the claim lock to check ownership of %s: %v", e.base.name, err)
		fn(ctx)
		return true
	}
	// A lease lost after it was taken is not "could not lock": ownership is unknown, so the
	// step is skipped.
	return err == nil
}

// ifOwnedStrict is ifOwned for steps that must not run on a doubt (dropping a claim or a
// dormancy mark): an unreadable count or an untaken lock keeps them from running, and the
// claim expires on its own.
func (e *ecsEC2Runtime) ifOwnedStrict(ctx context.Context, p ec2Placement, fn func(context.Context)) bool {
	return e.underStart(ctx, p, func(c context.Context) error {
		fn(c)
		return nil
	}) == nil
}

// unclaimUnlessSuperseded drops this Start's claim on a failure path, unless a Stop or a
// newer Start has overtaken it: the claim then belongs to them. The check and the delete
// share one lock, so a delete in flight cannot land on a claim written after it.
func (e *ecsEC2Runtime) unclaimUnlessSuperseded(ctx context.Context, p ec2Placement) {
	e.ifOwnedStrict(ctx, p, func(c context.Context) { e.unclaim(c, p.volumeID) })
}
