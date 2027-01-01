package runtime

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/aws-sdk-go-v2/service/efs"
	efstypes "github.com/aws/aws-sdk-go-v2/service/efs/types"
)

// --- Start internals ---

// ec2Prep is the launch-type-independent half of a Start, done before any slot is
// chosen because it is cheap and its failures are the caller's to see.
type ec2Prep struct {
	claudeAP string
	keepAP   string
	secrets  []ecstypes.Secret
}

func (e *ecsEC2Runtime) prepare(ctx context.Context) (ec2Prep, error) {
	var p ec2Prep
	var err error
	// home is on EBS now, but the credentials/identity set stays on EFS: a single-AZ
	// volume is one bad day away from taking the user's logins with it, and the whole
	// keep-list is under 100 MiB (ADR 0045 decision 3-6). The entrypoint links ~ into it.
	var rec eraseRecord
	if p.keepAP, rec, err = e.ensureKeepAccessPoint(ctx); err != nil {
		return p, fmt.Errorf("efs keep access point: %w", err)
	}
	if len(rec.pending) > 0 {
		e.dropStalePendingErase(ctx, p.keepAP, rec)
	}
	if p.claudeAP, err = e.ensureAccessPoint(ctx, "claude-ec2", "/claude-config/"+e.base.membershipID); err != nil {
		return p, fmt.Errorf("efs claude access point: %w", err)
	}
	if p.secrets, err = e.base.putSecrets(ctx); err != nil {
		return p, fmt.Errorf("ssm secrets: %w", err)
	}
	return p, nil
}

// ensureAccessPoint is the EC2 variant of the Fargate adapter's access-point helper,
// and it exists for one measured reason: **the access point must NOT carry a PosixUser
// on this launch type.**
//
// On EC2, ECS hands EFS volumes to the Docker daemon, and Docker initializes a fresh
// volume by copying the image directory's ownership onto it. The workspace image ships
// /var/lib/af/claude owned by root, so Docker calls lchown(0,0) on the EFS mount — which
// an access point with PosixUser 1000 performs AS uid 1000, and only root may chown. The
// task then never starts:
//
//	CannotCreateContainerError: failed to copy file info for /var/lib/ecs/volumes/…-claude-…:
//	failed to chown …: operation not permitted
//
// Fargate never sees this because it mounts EFS itself instead of going through Docker.
// Dropping PosixUser lets the mount act as root (so the chown succeeds) while the access
// point's rootDirectory still confines the task to that membership's subtree — the
// isolation we actually wanted from it. CreationInfo still creates that directory owned
// by the container user.
//
// The role tags are distinct from the Fargate ones (claude-ec2 / keep-ec2) so the two
// adapters never hand each other an access point whose posix config breaks them, while
// the rootDirectory paths are IDENTICAL — a deployment that switches profiles keeps its
// Claude state and logins.
func (e *ecsEC2Runtime) ensureAccessPoint(ctx context.Context, role, path string) (string, error) {
	aps, err := e.base.accessPoints(ctx)
	if err != nil {
		return "", err
	}
	for _, ap := range aps {
		if tagValue(ap.Tags, "af-membership") == e.base.membershipID && tagValue(ap.Tags, "af-role") == role {
			return aws.ToString(ap.AccessPointId), nil
		}
	}
	created, err := e.base.efs.CreateAccessPoint(ctx, &efs.CreateAccessPointInput{
		FileSystemId: aws.String(e.base.cfg.efsFileSystem),
		RootDirectory: &efstypes.RootDirectory{
			Path: aws.String(path),
			CreationInfo: &efstypes.CreationInfo{
				OwnerUid:    aws.Int64(e.base.cfg.posixUID),
				OwnerGid:    aws.Int64(e.base.cfg.posixGID),
				Permissions: aws.String("0755"),
			},
		},
		// No PosixUser — see above. This is the difference from the Fargate adapter.
		Tags: appendEFSTenantTag(e.base.tenantSlug, []efstypes.Tag{
			{Key: aws.String("af-membership"), Value: aws.String(e.base.membershipID)},
			{Key: aws.String("af-role"), Value: aws.String(role)},
			{Key: aws.String("Name"), Value: aws.String(e.base.name + "-" + role)},
		}),
	})
	if err != nil {
		return "", err
	}
	return aws.ToString(created.AccessPointId), nil
}

// ec2Placement is the answer to "which slot is this user's home on".
type ec2Placement struct {
	volumeID   string
	instanceID string
	az         string
	// deferred means the volume is not attached yet (or the slot is not registered
	// with ECS yet) and the rest must run in the background.
	deferred bool
	// claimed means a claim tag was written and has to be cleared once the volume is
	// really attached.
	claimed bool
	// wake means the slot has to be started before anything can be placed on it. The
	// StartInstances itself is deferred: a slot the sweeper has just put to sleep is in
	// `stopping`, and EC2 refuses to start it from there ("IncorrectInstanceState") —
	// measured. Waiting for `stopped` is a background job, not something a Start inside
	// an HTTP request can sit on.
	wake bool
	// wipe is the home's pending mark (homeWipeKey), "" when there is none. launch
	// performs it between the mount and the task, and Start always defers a placement
	// that carries one.
	wipe HomeWipe
	// claimErr is the claim write that failed. Inline it costs nothing — the caller holds
	// the lifecycle lease until launch returns — but a background half without a claim is
	// invisible: State() does not say `starting`, and a member's wipe (HomeWipeBlocked)
	// would be let through while that half goes on to scale up past the mark.
	claimErr error
	// replacement marks a slot launched or adopted to replace a reserved one; a successful
	// launch clears its af-replaces-home link (clearReplacesHome).
	replacement bool
	// releaseFrom is the slot the home is still attached to although it no longer fits the
	// workspace's size or class. The placement is a promise, not a place: converge releases
	// that slot and then places the home again. Always deferred.
	releaseFrom string
	// gen is the Start count (startGen) of the Start this placement belongs to, taken when
	// that Start began; 0 when no Start made it. A launch may drop its claim only while
	// no later Start exists (unclaimIfOurs).
	gen int64
	// rev is the task definition already prepared for this placement, nil until then. A launch
	// run again for the same placement uses it instead of preparing a second one.
	rev *ec2Revision
}

// ec2Revision is the task definition a placement is launched on.
type ec2Revision struct {
	arn string
	// reused: the service was found on it, so nothing has to be rolled.
	reused bool
	// prepared: pointServiceAt moved the service onto it, so only the count is left to raise.
	prepared bool
}

// placeHome resolves the volume and the slot, attaching the two together when it can.
// The order follows the AZ (docs/log/64 §64.15.3): the volume pins the AZ, the AZ picks
// the candidate slots, and only a user with no volume yet is free to follow the pool.
// slotTypeMatches reports whether an instance is still the size AND class this
// workspace needs. One DescribeInstances, no caching — it is asked once per Start.
//
// An instance that has vanished (terminated between the volume read and here) counts
// as NOT matching, so the caller releases and re-places rather than pinning a task to
// a box that is gone.
//
// reserved is the other fact placeHome needs from the same read: an operator has reserved
// this slot for replacement (ec2TagSlotReplace), so it may not be reused whatever its type.
//
// outdated is the third: automatic replacement is on and the slot is below the launch
// template's $Latest (#1934). The template is read here, once per Start; unreadable means
// "not outdated", so a failing DescribeLaunchTemplates can never move anybody.
func (e *ecsEC2Runtime) slotTypeMatches(ctx context.Context, instanceID string) (matches, reserved, outdated bool, err error) {
	out, err := e.ec2.DescribeInstances(ctx, &ec2.DescribeInstancesInput{InstanceIds: []string{instanceID}})
	if err != nil {
		if isAWSNotFound(err) {
			return false, false, false, nil
		}
		return false, false, false, fmt.Errorf("describe slot %s: %w", instanceID, err)
	}
	for _, r := range out.Reservations {
		for _, inst := range r.Instances {
			// First, before the reservation or the template is read: a quarantined box is one the
			// CP may no longer command (SendCommand is granted to af-role=slot), so a home still
			// attached to it must be released and re-placed, never woken there (ADR 0121 rule 1).
			if ec2TagValue(inst.Tags, EC2TagRole) == ec2RoleQuarantined {
				return false, false, false, nil
			}
			// Rung L2: held out of the pool by a token-fenced tag. Valid only while its token is
			// the box's own; a void one (a Start moved on, a late write) must not move anybody.
			if _, held := e.quarantineInForce(ctx, inst.Tags, instanceID); held {
				return false, false, false, nil
			}
			if !e.pool.noAutoReplace {
				if lt, ltErr := e.pool.readLaunchTemplate(ctx, e.ec2); ltErr != nil {
					log.Printf("ecs-ec2: reading the slot launch template for %s: %v", e.base.name, ltErr)
				} else {
					outdated = e.pool.slotOutdated(inst, lt)
				}
			}
			// A sweeper fence on a slot a Start won anyway is the automatic move's cue too.
			outdated = outdated || (!e.pool.noAutoReplace && slotRetireTagged(inst))
			return string(inst.InstanceType) == e.instanceType, slotReserved(inst), outdated, nil
		}
	}
	return false, false, false, nil
}

// placeHome works for the Start numbered gen (0: no Start, nothing is checked). It answers
// errStartSuperseded, with no claim written, once a Stop or a newer Start has overtaken that
// one; an attachment made by then stays, as a Stop leaves it, and the next Start adopts it.
func (e *ecsEC2Runtime) placeHome(ctx context.Context, gen int64) (ec2Placement, error) {
	vol, err := e.homeVolume(ctx)
	if err != nil {
		return ec2Placement{}, fmt.Errorf("describe home volume: %w", err)
	}
	if vol != nil {
		if inst := attachedInstance(vol); inst != "" {
			// ⚠️ The attachment is AFFINITY, not a decision. It records the slot this
			// workspace used last time, for the size and class it had THEN — and both
			// can change underneath it (a memory edit moves the rung, a class edit
			// moves the ladder). Reusing a slot of the wrong instance type is not
			// merely suboptimal:
			//
			//   ACROSS ARCHITECTURES IT STRANDS THE WORKSPACE. buildTaskDef declares
			//   RuntimePlatform for the new class while the placement constraint still
			//   pins THIS instance, so ECS refuses to place the task at all — "no
			//   container instance met all of its requirements … missing an attribute
			//   required by your task" — and keeps refusing, with desiredCount 1 and
			//   nothing running, forever.
			//
			// Measured on a live deployment (docs/log/70 §70.14.5): a member moved from
			// the saver class (m6i, x86_64) to arm (m8g, arm64) and their workspace
			// could not start again. So the match is checked before the affinity is
			// honoured, and a stale slot is released rather than reused.
			matches, reserved, outdated, err := e.slotTypeMatches(ctx, inst)
			if err != nil {
				return ec2Placement{}, err
			}
			if reserved {
				// Checked before the type: a reservation is the operator saying this box
				// must not run anybody again, and a type mismatch would otherwise release
				// the home and leave the reserved box free for nobody.
				return e.replaceReservedSlot(ctx, gen, vol, inst, false)
			}
			if matches && outdated {
				// Below $Latest: the same move, unannounced. A new slot that cannot be had
				// falls through to the slot the home is on and the next Start tries again.
				p, err := e.replaceReservedSlot(ctx, gen, vol, inst, true)
				if !errors.Is(err, errAutoReplaceDeferred) {
					return p, err
				}
				// The slot may have been reserved while the launch was failing; the stale read
				// above says otherwise, and a reservation never falls back. Unreadable counts
				// as reserved.
				if e.slotNowReservedByOperator(ctx, inst) {
					return ec2Placement{}, fmt.Errorf("slot %s is reserved for replacement and no new slot could be launched "+
						"(the reservation stays; the old slot is not reused): %w", inst, err)
				}
			}
			if !matches {
				// Never released here: this runs on the request thread, and releasing is
				// waitTasksGone + umount over SSM + detach + waitDeviceFree, none of it
				// bounded in seconds. On a slot whose agents have stopped answering it
				// outlasts the ingress timeout on EVERY retry. The claim keeps State() at
				// `starting` while converge releases and re-places in the background.
				log.Printf("ecs-ec2: %s now needs %s but its home is on %s; releasing that slot in the background",
					e.base.name, e.instanceType, inst)
				volID := aws.ToString(vol.VolumeId)
				claimErr := e.claimForStart(ctx, gen, volID, inst)
				if errors.Is(claimErr, errStartSuperseded) {
					return ec2Placement{}, claimErr
				}
				if claimErr != nil {
					log.Printf("ecs-ec2 start: could not mark %s as converging: %v", volID, claimErr)
				}
				e.clearDormancy(ctx, volID)
				return ec2Placement{
					volumeID: volID, instanceID: inst, az: aws.ToString(vol.AvailabilityZone),
					deferred: true, releaseFrom: inst, wipe: homeWipeOf(vol), claimErr: claimErr,
				}, nil
			} else {
				// The home is still on a slot — the normal case now that Stop leaves it
				// there (lazy release). This is both the affinity ("the same user gets the
				// same slot") and the cheapest path: no attach, no mount to redo.
				volID := aws.ToString(vol.VolumeId)
				claimErr := e.claimForStart(ctx, gen, volID, inst)
				if errors.Is(claimErr, errStartSuperseded) {
					return ec2Placement{}, claimErr
				}
				if claimErr != nil {
					log.Printf("ecs-ec2 start: could not mark %s as converging: %v", volID, claimErr)
				}
				e.clearDormancy(ctx, volID)
				running, err := e.instanceRunning(ctx, inst)
				if err != nil {
					return ec2Placement{}, err
				}
				// ⚠️ RUNNING IS NOT ENOUGH, and asking only EC2 is what turned one wedged
				// box into hours of 504s (docs/log/64 §64.40). `deferred` decides whether the
				// rest of this Start happens on the CALLER'S THREAD, and the caller is an
				// HTTP handler behind a 60s-idle ingress — so it may only stay inline for
				// work that is measured in seconds. launch()'s first act is to wait for the
				// slot to be a usable container instance; on a box whose ECS agent has died
				// that wait cannot finish, and holding the request through it delivers a
				// 504 instead of the `starting` the Console knows how to show.
				//
				// The homeless path below has always asked both questions (s.running &&
				// s.registered). This branch asked only the first, which is the asymmetry
				// the incident found: the difference is invisible on a healthy pool,
				// because a running slot is normally a registered one.
				reg, err := e.registeredSlots(ctx)
				if err != nil {
					// Unknown, not "no": defer rather than fail. Deferring costs a
					// background hand-off; failing costs the user their Start.
					log.Printf("ecs-ec2 start: could not tell whether slot %s is registered (%v); converging in the background", inst, err)
				}
				ready := running && reg[inst]
				// A dormant slot keeps both the image cache and the attachment, so waking it
				// is the ~90s path rather than the 135s of building a new one.
				return ec2Placement{
					volumeID: volID, instanceID: inst, az: aws.ToString(vol.AvailabilityZone),
					deferred: !ready, wake: !running, wipe: homeWipeOf(vol), claimErr: claimErr,
				}, nil
			}
		}
	}
	azFilter := ""
	if vol != nil {
		azFilter = aws.ToString(vol.AvailabilityZone)
	}
	slots, err := e.freeSlots(ctx, azFilter)
	if err != nil {
		return ec2Placement{}, fmt.Errorf("list free slots: %w", err)
	}
	// A brand-new home has no AZ yet, and an EBS volume can NEVER change the one it was
	// created in — so the AZ is decided by where a slot can actually be had, and the volume
	// is created last, once that is settled.
	//
	// Creating it first, in the first pool AZ, is the same answer whenever a slot is free,
	// but it makes the two growth paths below unable to look anywhere else: a capacity
	// shortfall in that one AZ can only be answered by deleting the volume and starting
	// over, which is harmless for an empty home and DATA LOSS for a restored one —
	// createHomeVolume drops the snapshot it restored from as soon as the volume is usable.
	// Not creating it until the destination is known removes the choice entirely.
	create := func(az string) error {
		v, err := e.createHomeVolume(ctx, gen, az)
		if err != nil {
			return fmt.Errorf("create home volume: %w", err)
		}
		vol, azFilter = v, az
		return nil
	}
	if vol == nil && len(slots) > 0 {
		if err := create(slots[0].az); err != nil {
			return ec2Placement{}, err
		}
		slots = filterSlotsByAZ(slots, azFilter)
	}
	// Try the candidates in order (hot first, then stopped). A failed AttachVolume is
	// the normal outcome of losing a race for the last free slot, not an error to
	// surface — move to the next one.
	for _, s := range slots {
		volID := aws.ToString(vol.VolumeId)
		// The candidate list was read before; a reservation may have landed since.
		if e.slotNowReserved(ctx, s.id) {
			continue
		}
		if err := e.waitVolumeAttachable(ctx, volID); err != nil {
			return ec2Placement{}, err
		}
		if err := e.attachHomeWithRetry(ctx, volID, s.id); err != nil {
			log.Printf("ecs-ec2 start: slot %s did not take %s (%v); trying the next one", s.id, volID, err)
			continue
		}
		// Claim it for the whole launch, not just until the attach: State() reads this
		// tag to say `starting`, and Start early-returns on `starting`.
		claimErr := e.claimForStart(ctx, gen, volID, s.id)
		if errors.Is(claimErr, errStartSuperseded) {
			return ec2Placement{}, claimErr
		}
		if claimErr != nil {
			log.Printf("ecs-ec2 start: could not mark %s as converging: %v", volID, claimErr)
		}
		if e.slotNowReserved(ctx, s.id) {
			// Reserved between the check above and the attach. Nothing is mounted yet, so
			// stepping off is safe; see slotNowReserved for why the second check closes it.
			if err := e.backOffReservedSlot(ctx, gen, volID, s.id); err != nil {
				return ec2Placement{}, err
			}
			continue
		}
		// A hot, already-registered slot is the only case that can finish inline.
		return ec2Placement{
			volumeID: volID, instanceID: s.id, az: azFilter,
			deferred: !(s.running && s.registered), wake: !s.running, wipe: homeWipeOf(vol), claimErr: claimErr,
		}, nil
	}
	// No free slot. Growing the pool is preferred while there is room — it disturbs
	// nobody, and an extra slot at rest costs only its root volume now that idle slots
	// are stopped. The cap is therefore the real knob, and at the cap the only way to
	// serve this user is to take a slot back from the longest-dormant one.
	if full, err := e.poolFull(ctx); err != nil {
		return ec2Placement{}, err
	} else if full {
		// azFilter is "" for a home that does not exist yet, so the victim is the
		// longest-dormant one in the WHOLE pool rather than the longest-dormant one in an
		// AZ that was picked before anybody looked.
		victim, victimAZ, evictErr := e.evictLongestIdle(ctx, azFilter)
		if evictErr != nil {
			// Nothing of this SIZE can be taken back — but the cap may be held by boxes
			// this workspace could never run on, and reuse cannot turn one of those into
			// what it needs. Terminate one and build the right box instead of failing:
			// "slower" is a cost the operator accepted, "cannot start at all" is not
			// (docs/log/64 §64.33). Falls through to growPool below.
			e.setPhaseOfStart(ctx, gen, "slot: making room")
			freed, err := e.makeRoom(ctx)
			if err != nil {
				log.Printf("ecs-ec2 start: could not free a slot for %s: %v", e.base.name, err)
			}
			if !freed {
				return ec2Placement{}, evictErr // the original message is the useful one
			}
		} else {
			if vol == nil {
				if err := create(victimAZ); err != nil {
					return ec2Placement{}, err
				}
			}
			volID := aws.ToString(vol.VolumeId)
			// The victim was picked from a list read before its release; a reservation may
			// have landed since. The freed box is then free and reserved, and the sweeper
			// retires it; this Start fails rather than run on it, and the next one has room.
			errReserved := fmt.Errorf("the reclaimed slot %s was reserved for replacement during this start; start again", victim)
			if e.slotNowReserved(ctx, victim) {
				return ec2Placement{}, errReserved
			}
			if err := e.waitVolumeAttachable(ctx, volID); err != nil {
				return ec2Placement{}, err
			}
			if err := e.attachHomeWithRetry(ctx, volID, victim); err != nil {
				return ec2Placement{}, fmt.Errorf("attach %s to the reclaimed slot %s: %w", volID, victim, err)
			}
			claimErr := e.claimForStart(ctx, gen, volID, victim)
			if errors.Is(claimErr, errStartSuperseded) {
				return ec2Placement{}, claimErr
			}
			if claimErr != nil {
				log.Printf("ecs-ec2 start: could not mark %s as converging: %v", volID, claimErr)
			}
			if e.slotNowReserved(ctx, victim) {
				if err := e.backOffReservedSlot(ctx, gen, volID, victim); err != nil {
					return ec2Placement{}, err
				}
				return ec2Placement{}, errReserved
			}
			e.clearDormancy(ctx, volID)
			running, err := e.instanceRunning(ctx, victim)
			if err != nil {
				return ec2Placement{}, err
			}
			return ec2Placement{volumeID: volID, instanceID: victim, az: azFilter, deferred: true, wake: !running, wipe: homeWipeOf(vol), claimErr: claimErr}, nil
		}
	}
	// RunInstances answers immediately with a PENDING instance that cannot accept a
	// volume yet, so the claim tag carries the "starting" state until the background
	// half attaches for real.
	e.setPhaseOfStart(ctx, gen, "slot: creating")
	inst, az, err := e.growPool(ctx, azFilter)
	if err != nil {
		return ec2Placement{}, err
	}
	if vol == nil {
		if err := create(az); err != nil {
			return ec2Placement{}, err
		}
	}
	volID := aws.ToString(vol.VolumeId)
	if err := e.claimForStart(ctx, gen, volID, inst); err != nil {
		return ec2Placement{}, fmt.Errorf("claim %s for %s: %w", volID, inst, err)
	}
	return ec2Placement{volumeID: volID, instanceID: inst, az: azFilter, deferred: true, claimed: true, wipe: homeWipeOf(vol)}, nil
}

// finishStart is the background half: wait for the slot, attach if the claim path left
// that undone, then launch. Everything it does is idempotent and re-derivable, so a CP
// restart in the middle costs a retry, not a wedged workspace.
func (e *ecsEC2Runtime) finishStart(ctx context.Context, p ec2Placement, prep ec2Prep) {
	// Whatever happens — converged, failed, or gave up — the workspace is no longer
	// mid-provisioning, and the Console's dialog keys off exactly this. A blocked phase is
	// the exception: it is the reason the start gave up, and nothing else would say it.
	defer e.clearProgressPhase(ctx, p.gen)
	e.converge(ctx, p, prep, 1)
}

// ifCurrentStart runs f only while no Stop or newer Start has overtaken the Start that
// made the placement (gen), and answers whether it did. It is ifOwnedStrict on a context
// detached from ctx: the check and f share homeLockClaim with beginStart, so a
// Stop either lands before the check (f is skipped) or after f (it wins afterwards), and the
// background budget that ended the work is no reason to skip a write that explains why.
// An unreadable count or a lock that cannot be had answers false. gen 0 means no Start made
// the placement, so f runs.
func (e *ecsEC2Runtime) ifCurrentStart(ctx context.Context, gen int64, f func()) bool {
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return e.ifOwnedStrict(dctx, ec2Placement{gen: gen}, func(context.Context) { f() })
}

// clearProgressPhase drops the phase when this Start still owns it, unless it is a blocked
// one, which a failed start leaves behind on purpose (State() or Stop clears it).
//
// It asks again while the owner cannot be told: the Console reads any phase as "preparing",
// and nothing else clears this one, so a store that was down for a moment would leave a
// stopped workspace showing it until the next Start or Stop.
func (e *ecsEC2Runtime) clearProgressPhase(ctx context.Context, gen int64) {
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), startCountPolls*startCountPoll+10*time.Second)
	defer cancel()
	for i := 0; ; i++ {
		err := e.underStart(dctx, ec2Placement{gen: gen}, func(context.Context) error {
			v, ok := startPhase.Load(e.base.name)
			if !ok {
				return nil
			}
			if !strings.HasPrefix(phaseText(v), blockedPhasePrefix) {
				startPhase.CompareAndDelete(e.base.name, v)
			}
			return nil
		})
		if err == nil || errors.Is(err, errStartSuperseded) {
			return
		}
		if i == startCountPolls || e.sleep(dctx, startCountPoll) != nil {
			log.Printf("ecs-ec2 start: the progress shown for %s could not be cleared: %v", e.base.name, err)
			return
		}
	}
}

// startCountPolls x startCountPoll is how long the end of a background Start asks again for a
// start count it cannot read.
const (
	startCountPolls = 10
	startCountPoll  = 2 * time.Second
)

// stillCurrent answers nil while the Start numbered gen has not been overtaken, and
// errStartSuperseded once it has. A count that cannot be read is asked for again before the
// answer is errStartCountUnknown.
func (e *ecsEC2Runtime) stillCurrent(ctx context.Context, gen int64) error {
	if gen == 0 {
		return nil
	}
	for i := 0; ; i++ {
		moved, err := e.startedSince(ctx, gen)
		switch {
		case err == nil && moved:
			return errStartSuperseded
		case err == nil:
			return nil
		case i == startCountPolls || e.sleep(ctx, startCountPoll) != nil:
			return fmt.Errorf("%w: %w", errStartCountUnknown, err)
		}
	}
}

// supersededForSure is superseded for a Start that would be dropped on the answer: a count that
// cannot be read is asked for again before it counts as "superseded".
func (e *ecsEC2Runtime) supersededForSure(ctx context.Context, p ec2Placement) bool {
	err := e.stillCurrent(ctx, p.gen)
	if errors.Is(err, errStartCountUnknown) {
		log.Printf("ecs-ec2 start: dropping the start of %s: %v", e.base.name, err)
	}
	return err != nil
}

// superseded reports whether a later Start has begun since p's. A Stop that counts as a
// Start lands here too. An unreadable count is "superseded": this half then does nothing
// further, and the claim expires on its own.
func (e *ecsEC2Runtime) superseded(ctx context.Context, p ec2Placement) bool {
	if p.gen == 0 {
		return false
	}
	moved, err := e.startedSince(ctx, p.gen)
	return err != nil || moved
}

// clipMiddle shortens s to about max runes, keeping both ends. A slot command's error is
// "<the whole quoted script> on <instance>: <status>: <stderr>", so the cause is at the end
// and the operation at the start; cutting only the tail would keep the least useful part.
func clipMiddle(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	head := max / 3
	return string(r[:head]) + " … " + string(r[len(r)-(max-head):])
}

// giveUpStart ends a background Start with a reason the member can read: the blocked phase
// stays after the claim is gone.
//
// Ownership is asked on a detached context (as in ifCurrentStart): a failure is most often the
// background budget running out, and reading the Start count on that expired context fails
// too, which would read as "overtaken" and drop the one reason there is. Reason and claim go
// together under one ownership check: a Stop that lands after it clears both itself, and one
// that landed before leaves both alone.
func (e *ecsEC2Runtime) giveUpStart(ctx context.Context, p ec2Placement, why string, err error) {
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	e.ifOwnedStrict(dctx, p, func(c context.Context) {
		log.Printf("ecs-ec2 start: %s for %s: %v", why, e.base.name, err)
		e.setPhase(blockedPhasePrefix + why + ": " + clipMiddle(err.Error(), 300))
		e.unclaim(c, p.volumeID)
	})
}

// releaseAndReplace is the background half of a size/class change: take the home off the
// slot it no longer fits, then place it like any homeless home. ok is false when the
// start stopped here. A real failure leaves the blocked phase as its reason, because a
// bare `starting` that never ends, or a silent `stopped`, tells the member nothing.
//
// A later Start (or Stop) that overtakes this one ends it silently, touching neither phase
// nor claim: they are the newer Start's now. The claim TTL is shorter than the background
// budget, so this does happen. It is checked on entry, after the release, and again before
// and after the re-placement; the last one cannot undo an attach, which the newer Start
// adopts like any attachment.
func (e *ecsEC2Runtime) releaseAndReplace(ctx context.Context, p ec2Placement) (ec2Placement, bool) {
	fail := func(why string, err error) (ec2Placement, bool) {
		e.giveUpStart(ctx, p, why, err)
		return ec2Placement{}, false
	}
	if e.superseded(ctx, p) {
		return ec2Placement{}, false
	}
	e.ifCurrentStart(ctx, p.gen, func() { e.setPhase("slot: releasing") })
	if err := e.releaseSlotSince(asHomeOwner(ctx), p.gen); err != nil {
		return fail("the old slot could not be released", err)
	}
	if e.superseded(ctx, p) {
		return ec2Placement{}, false
	}
	next, err := e.placeHome(ctx, p.gen)
	if err == nil {
		err = next.claimErr
	}
	if err == nil && next.releaseFrom != "" {
		// The release reported success and the home is still on a mismatched slot (it was
		// re-mounted for a newer Start). Looping here would release it again forever.
		err = fmt.Errorf("home is still attached to %s", next.releaseFrom)
	}
	if err != nil {
		return fail("could not place the home after releasing the old slot", err)
	}
	next.gen = p.gen
	if e.superseded(ctx, p) {
		return ec2Placement{}, false
	}
	return next, true
}

// converge is finishStart's body, plus one budgeted retry for the single failure a Start
// can fix by itself: the slot turned out to be lost, so the home was moved off it and
// there is nothing wrong with simply trying another box.
//
// retries is 1 for a normal Start and 0 for the replacement it spawns, so one Start can
// quarantine at most one extra slot. That bound is the point: a pool failing for a reason
// this code has not understood (a bad AMI, a broken cluster) would otherwise walk every
// box into quarantine one Start at a time, turning a degraded deployment into an empty
// one. Giving up after two leaves the workspace `stopped` with the reason in the log —
// a state the user can retry from, and the operator can read.
func (e *ecsEC2Runtime) converge(ctx context.Context, p ec2Placement, prep ec2Prep, retries int) {
	if p.releaseFrom != "" {
		next, ok := e.releaseAndReplace(ctx, p)
		if !ok {
			return
		}
		p = next
	}
	if e.startSuperseded(ctx, p) {
		return
	}
	if p.wake {
		e.setPhase("slot: waking")
		if err := e.wakeSlot(ctx, p.instanceID); err != nil {
			log.Printf("ecs-ec2 start: waking slot %s for %s failed: %v", p.instanceID, e.base.name, err)
			return
		}
	}
	if p.claimed {
		e.setPhase("slot: booting")
		if err := e.waitInstanceRunning(ctx, p.instanceID); err != nil {
			log.Printf("ecs-ec2 start: slot %s for %s never came up: %v", p.instanceID, e.base.name, err)
			return
		}
		if e.startSuperseded(ctx, p) {
			return
		}
		e.setPhase("home: attaching")
		if err := e.attachHome(ctx, p.volumeID, p.instanceID); err != nil {
			log.Printf("ecs-ec2 start: attaching %s to the new slot %s failed: %v", p.volumeID, p.instanceID, err)
			return
		}
	}
	err := e.launch(ctx, p, prep, false)
	if err == nil {
		return
	}
	if errors.Is(err, errStartSuperseded) {
		log.Printf("ecs-ec2 start: %s was stopped while it converged on slot %s; leaving it stopped", e.base.name, p.instanceID)
		return
	}
	if errors.Is(err, errHomeKept) {
		e.giveUpStart(ctx, p, homeKeptWhy, err)
		return
	}
	if errors.Is(err, errRegistrationUnknown) {
		e.giveUpStart(ctx, p, registrationUnknownWhy, err)
		return
	}
	if bad := (*slotCannotMount)(nil); errors.As(err, &bad) {
		e.quarantineSlot(ctx, p, bad.cause)
	}
	if errors.Is(err, errSlotLost) && retries > 0 {
		// abandonLostSlot has already detached the home and taken the box out of the
		// pool, so placeHome now sees an ordinary homeless home and puts it somewhere
		// healthy — including growing the pool if that is what it takes.
		log.Printf("ecs-ec2 start: slot %s is not coming back; re-placing %s", p.instanceID, e.base.name)
		// Not startSuperseded: a count that cannot be read may hide a Stop, and placing the
		// home would write back the claim that Stop has dropped.
		if e.supersededForSure(ctx, p) || !e.ifCurrentStart(ctx, p.gen, func() { e.setPhase("slot: replacing") }) {
			return
		}
		next, perr := e.placeHome(ctx, p.gen)
		next.gen = p.gen
		if perr == nil {
			perr = next.claimErr // this half runs in the background: see ec2Placement.claimErr
		}
		if perr != nil {
			log.Printf("ecs-ec2 start: re-placing %s after losing slot %s: %v", e.base.name, p.instanceID, perr)
			e.unclaimUnlessSuperseded(ctx, p)
			return
		}
		e.converge(ctx, next, prep, retries-1)
		return
	}
	log.Printf("ecs-ec2 start: %s did not converge on slot %s: %v", e.base.name, p.instanceID, err)
	if errors.Is(err, errSlotLost) {
		// Out of retries: the claim abandonLostSlot deliberately kept alive has no
		// replacement coming, so drop it now instead of pinning the workspace at
		// `starting` until it expires.
		e.unclaimUnlessSuperseded(ctx, p)
	}
}

// launch takes an attached volume to a running task: register the task definition and
// point the service at it, wait for the slot to be a usable ECS container instance,
// mount the home, and only then put the service at desiredCount 1.
//
// ⚠️ The ORDER of those two service calls is the whole point, and it is worth ~40
// seconds on 40% of Starts (docs/log/64 §64.39, measured on the production pool).
//
// This used to be one call — `UpdateService(desiredCount=1 + taskDefinition=new +
// forceNewDeployment)` — issued after the mount. ECS answers a task-definition change by
// demoting the current deployment to ACTIVE and making the new one PRIMARY, and it then
// satisfies the desiredCount increase from the ACTIVE (i.e. OLD) deployment first:
//
//   - if the old revision's slot is still alive, a task from the OLD task definition
//     (old image, old env) actually RUNS for a minute or two next to the real one, and
//     Service Connect load-balances across both — the same window that silently dropped
//     an in-flight OAuth flow_id (see lastTaskDef), except it opens on EVERY Start whose
//     task definition changed, not just on a forced deployment;
//   - if that slot is gone (terminated, rebuilt in another class), the old revision's
//     `ec2InstanceId` constraint matches nothing, ECS logs "MemberOf placement constraint
//     unsatisfied" naming some OTHER instance, and the real task waits out a ~41s retry.
//
// Splitting the call fixes both, and the wait it introduces is free because it hides
// behind work we already do. Measured on a throwaway cluster (§64.39.4): the old
// deployment stops accepting tasks as soon as it leaves ACTIVE — 10-23s — while the
// slot needs ~18s to register with ECS plus the mount. Waiting for it to DISAPPEAR
// (59s) or for rolloutState=COMPLETED (90s) would cost more than the bug.
//
// inline says this runs on the request's own thread, which the ingress cuts after 60s: the
// slot's registration is then looked at once, and errSlotNotRegistered asks the caller to run
// launch again in the background, where the wait and the recovery of a lost slot belong. The
// caller sets p.rev (prepareRevision) before, so that second run goes on where this one stopped.
func (e *ecsEC2Runtime) launch(ctx context.Context, p ec2Placement, prep ec2Prep, inline bool) error {
	rev := p.rev
	if rev == nil {
		var err error
		if rev, err = e.prepareRevision(ctx, p, prep); err != nil {
			return err
		}
	}

	if e.startSuperseded(ctx, p) {
		return errStartSuperseded
	}
	// Each phase is written for this Start only: a Stop between the check above and the write
	// has cleared the phase already, and nothing would clear one written after it.
	e.setPhaseOfStart(ctx, p.gen, "slot: joining the cluster")
	if inline {
		// A failed look (the request's cancellation included) is unknown, not "gone": the
		// background asks again on a context of its own.
		if ready, err := e.registeredSlots(ctx); err != nil || !ready[p.instanceID] {
			if e.startSuperseded(ctx, p) {
				return errStartSuperseded
			}
			return errSlotNotRegistered
		}
	} else if err := e.waitSlotRegistered(ctx, p.instanceID); err != nil {
		if errors.Is(err, errSlotLost) {
			// The box is up and the cluster cannot reach it: no amount of waiting fixes
			// that. Get the home off it and out of the blast radius, then tell the caller
			// to try a different slot rather than reporting a failed Start.
			if e.startSuperseded(ctx, p) {
				// The wait outlived a Stop (and maybe a newer Start on this very slot): the
				// slot is not this Start's to tear down.
				return errStartSuperseded
			}
			if aerr := e.abandonLostSlot(ctx, p, err); aerr != nil {
				return aerr
			}
			return err
		}
		return fmt.Errorf("slot %s not registered with the cluster: %w", p.instanceID, err)
	}
	if e.startSuperseded(ctx, p) {
		return errStartSuperseded
	}
	e.setPhaseOfStart(ctx, p.gen, "home: mounting")
	if err := e.mountHome(ctx, p); err != nil {
		if errors.Is(err, errHomeLeftSlot) || errors.Is(err, errHomeLockLost) || errors.Is(err, errHomeAttachUnknown) ||
			errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			// The Start ran out of time, the attachment could not be read, a release took
			// the home off while this launch was on its way, or the home's lock could not
			// be held. None of that is evidence against the slot; this launch's claim goes,
			// so the workspace reads stopped and the next Start places it again instead of
			// waiting out the claim TTL.
			e.unclaimIfOurs(ctx, p)
			return fmt.Errorf("mount home on %s: %w", p.instanceID, err)
		}
		// A slot that cannot mount is not a slow slot, it is a broken one, and leaving it
		// in the pool means the next Start picks it too (measured: it did, for every user
		// that followed). The caller has to quarantine it (slotCannotMount).
		if e.startSuperseded(ctx, p) {
			return errStartSuperseded
		}
		return fmt.Errorf("mount home on %s: %w", p.instanceID, &slotCannotMount{cause: err})
	}
	if err := e.mountMemberEFS(ctx, p, prep); err != nil {
		// Not the slot's doing as far as anyone can tell (errEFSMount), so no quarantine:
		// a deployment whose file system does not admit its slots would otherwise lose one
		// box per Start. The claim goes, so the workspace reads stopped and can be retried.
		if errors.Is(err, errHomeLeftSlot) || errors.Is(err, errHomeLockLost) {
			e.unclaimIfOurs(ctx, p)
		} else {
			e.unclaimUnlessSuperseded(ctx, p)
		}
		return fmt.Errorf("mount the EFS access points on %s: %w", p.instanceID, err)
	}
	if p.wipe != "" {
		if err := e.wipeMountedHome(ctx, p); err != nil {
			// The mark is still on the home, so the next Start tries again; until then the
			// workspace does not start with what the member asked to have removed. Dropping
			// the claim lets State() say `stopped` now rather than when the claim expires.
			e.unclaimUnlessSuperseded(ctx, p)
			return fmt.Errorf("clear home on %s: %w", p.instanceID, err)
		}
	}
	// The home is on this box now, so the box is this person's for as long as it stays
	// there — stamp it for the bill. Deliberately AFTER the mount and best-effort: the
	// tag is read by Cost Explorer and by nothing else (ADR 0048 decision 3).
	e.tagSlotOwner(ctx, p.instanceID)
	// …and it is no longer free, so its free-pool clock stops. Same moment, opposite tag.
	e.clearSlotFree(ctx, p.instanceID)
	if e.startSuperseded(ctx, p) {
		return errStartSuperseded
	}
	e.setPhaseOfStart(ctx, p.gen, "task: starting")
	var err error
	if rev.prepared {
		// No wait here any more, and that is the whole point of ec2SingleTaskDeployment:
		// the service cannot run two tasks, so raising the count past a not-yet-retired
		// deployment can no longer hand one to the old revision. Measured A/B on one
		// substrate, same sequence, same moment (docs/log/64 §64.39.10):
		//   maximumPercent 200 → 2 tasks, the FIRST from the old revision (2 of 2)
		//   maximumPercent 100 → 1 task, always the new revision  (2 of 2)
		// Before that this spot waited 53-55s for the old deployment to leave ACTIVE.
		err = e.underStart(ctx, p, e.scaleUpService)
	} else {
		err = e.underStart(ctx, p, func(c context.Context) error {
			return e.upsertService(c, rev.arn, p, !rev.reused)
		})
	}
	if errors.Is(err, errStartSuperseded) {
		return err
	}
	if err != nil {
		return fmt.Errorf("service: %w", err)
	}
	e.finishLaunch(ctx, p)
	return nil
}

// prepareRevision gets the placement's task definition and points the service at it. Everything
// it needs (the instance the constraint pins, the AZ the ENI must land in) is already decided,
// so it can all happen while the slot is still booting.
func (e *ecsEC2Runtime) prepareRevision(ctx context.Context, p ec2Placement, prep ec2Prep) (*ec2Revision, error) {
	arn, reused, err := e.reuseOrRegisterTaskDef(ctx, p, prep)
	if err != nil {
		return nil, fmt.Errorf("register task def: %w", err)
	}
	// Best-effort: on failure `prepared` stays false and launch's tail falls back to the old
	// single call, which is a slower Start rather than a broken one.
	return &ec2Revision{arn: arn, reused: reused, prepared: !reused && e.pointServiceAt(ctx, arn, p)}, nil
}

// slotCannotMount is a launch that failed on a slot which has to be quarantined. launch leaves
// quarantineSlot to its caller, because only the caller knows which thread it is on: the
// quarantine waits minutes when SSM does not answer, and a request does not live that long.
type slotCannotMount struct{ cause error }

func (s *slotCannotMount) Error() string { return s.cause.Error() }
func (s *slotCannotMount) Unwrap() error { return s.cause }

// finishLaunch is what every successful launch ends with: the service carries the state
// now, so drop the claim and make sure the home is not counted as dormant while its task
// runs.
func (e *ecsEC2Runtime) finishLaunch(ctx context.Context, p ec2Placement) {
	if p.replacement {
		e.clearReplacesHome(ctx, p.instanceID)
	}
	// A Stop (or a newer Start) after the service was raised owns the claim and the
	// dormancy marks now; the check and the deletes share one short lock.
	e.ifOwnedStrict(ctx, p, func(c context.Context) {
		e.unclaim(c, p.volumeID)
		e.clearDormancy(c, p.volumeID)
	})
	e.base.watchReady(ctx)
}

// quarantineSlot takes a slot that failed to mount a home out of the pool, and frees the
// home so its owner can be placed somewhere that works.
//
// Order matters and every step is best-effort: this runs when something is ALREADY wrong,
// and the one outcome that must not happen is the box staying in the free list.
//
//  1. unmount the home and the member's EFS (best-effort, bounded) while the box is still
//     af-role=slot, the only role the CP may send SSM commands to.
//  2. re-tag af-role → quarantined. Every slot query filters on that tag, so this single
//     write removes it from freeSlots, from poolSize (a replacement may be created) and
//     from placement.
//  3. detach the home, only if step 1 showed that nothing on the box uses it any more. The
//     volume is the user's; it has to be able to attach elsewhere, and the operator's
//     Terminate refuses a box a home is still attached to. Otherwise it stays attached until
//     the box has stopped: the owner's next Start finds it on a quarantined box, and its
//     release (releaseSlotSince) waits for the stop and detaches then.
//  4. stop the instance. It cannot run tasks, and a wedged kernel is not something the CP
//     can repair — but it bills by the hour until an operator looks. Stopping keeps the
//     root volume (and the evidence) while ending the compute charge; terminating it is
//     still the operator's call. ⚠️ The sweeper's own terminate stage (slotTerminateAfter)
//     will NOT collect this box either: quarantineSlot re-tags it af-role=quarantined, and
//     both sweeper walks filter on af-role=slot. The evidence survives on purpose.
//  5. drop the claim, so the owner's next Start is immediate rather than waiting out the
//     claim TTL on a slot that will never work. After the stop and on a budget of its own:
//     the stop is the step that must not be lost to a slow one before it.
func (e *ecsEC2Runtime) quarantineSlot(ctx context.Context, p ec2Placement, cause error) {
	log.Printf("ecs-ec2: QUARANTINING slot %s — it could not mount %s for %s: %v",
		p.instanceID, p.volumeID, e.base.name, cause)
	// Its own bounded context: this runs when a launch has already failed, often with the
	// launch's context ending, and the stop below must still be sent.
	base := context.WithoutCancel(ctx)
	ctx, cancelAll := context.WithTimeout(base, quarantineCleanupBudget)
	defer cancelAll()
	// Every step that acts on the slot or its home runs through ifOwned: a Stop and a new
	// Start may have taken the slot since the mount failed, and the rest is theirs.
	if p.volumeID == "" {
		if !e.ifOwned(ctx, p, func(c context.Context) { e.markQuarantined(c, p.instanceID, cause) }) {
			return
		}
	} else if !e.quarantineHome(ctx, p, cause) {
		return
	}
	sctx, cancelStop := context.WithTimeout(base, quarantineStopBudget)
	defer cancelStop()
	e.ifOwned(sctx, p, func(c context.Context) {
		if _, err := e.ec2.StopInstances(c, &ec2.StopInstancesInput{InstanceIds: []string{p.instanceID}}); err != nil {
			log.Printf("ecs-ec2: stopping the quarantined slot %s: %v", p.instanceID, err)
		}
	})
	if p.volumeID != "" {
		cctx, cancelClaim := context.WithTimeout(base, quarantineStopBudget)
		defer cancelClaim()
		e.unclaimUnlessSuperseded(cctx, p)
	}
}

// quarantineHome is quarantineSlot's steps 1-3 for a slot a home was attached to. false
// means the slot must not be stopped: it is no longer this Start's (superseded, or ownership
// could not be shown), or the home was not shown to be on it, or it could not be re-tagged.
//
// The Start count alone does not show that the slot is still this Start's: an eviction takes
// a home off without raising it, and the box is then another member's.
func (e *ecsEC2Runtime) quarantineHome(ctx context.Context, p ec2Placement, cause error) bool {
	// The unmounts go out BEFORE the re-tag: the CP role may send SSM commands to
	// af-role=slot only (SsmSlotCommandInstances in cfn/20-platform.yaml), so once the box
	// reads quarantined every af-umount is AccessDenied. Until the detach the attached home
	// and its claim keep the box out of freeSlots, so the later tag still stops placement in
	// time; it is written before the detach, because once the home is off and the claim
	// dropped an af-role=slot box reads as free.
	//
	// A failed af-mount may still have mounted the home (it fails after the mount when the
	// new filesystem cannot be written), and the workspace's previous container may still
	// run here with the home in its own mount namespace, so the detach needs the same proof
	// as a release: umountHomeForDetach. Bounded: where it fails, or SSM never answers, the
	// home stays attached and quarantineSlot's instance stop unmounts on its way down.
	// Without the lock the home stays attached: a detach another replica's mount could land
	// beside is the corruption the lock exists for, and the stop unmounts.
	//
	// lockBounded, not a deadline on lockHome's context: the work under the lock inherits
	// that context, and the umount alone may take longer than the wait for the lock.
	lctx, unlock, err := e.lockBounded(ctx, homeLockMount, e.base.name, quarantineLockBudget)
	if err != nil {
		log.Printf("ecs-ec2: no mount lock for %s, so it stays attached to %s; quarantining the slot without the unmount if it is still this Start's: %v", p.volumeID, p.instanceID, err)
		// The detach lock keeps the home on the box from the look through the re-tag
		// (detachForRelease), so the box cannot be another member's by the time the tag lands.
		// Not had in time, the home may be coming off right now.
		dctx, unlockDetach, err := e.lockBounded(ctx, homeLockDetach, e.base.name, quarantineLockBudget)
		if err != nil {
			return e.leaveSlotRunning(ctx, p, err)
		}
		defer unlockDetach()
		var keep error
		if !e.ifOwned(dctx, p, func(c context.Context) {
			if keep = e.homeShownOn(c, p.volumeID, p.instanceID); keep != nil {
				return
			}
			if keep = cmp.Or(homeGuardOf(dctx).check(), homeGuardOf(c).check(), c.Err()); keep != nil {
				return
			}
			if !e.markQuarantined(c, p.instanceID, cause) {
				keep = errSlotNotRetagged
				return
			}
			// For a release another Control Plane finished on a lost lease.
			keep = e.homeShownOn(c, p.volumeID, p.instanceID)
		}) {
			log.Printf("ecs-ec2: NOT quarantining slot %s: it is no longer this Start's (a Stop or a newer Start took over)", p.instanceID)
			return false
		}
		if keep != nil {
			return e.leaveSlotRunning(ctx, p, keep)
		}
	} else {
		if err := e.homeShownOn(lctx, p.volumeID, p.instanceID); err != nil {
			unlock()
			return e.leaveSlotRunning(ctx, p, err)
		}
		// The unmounts run under the mount lock alone. A command not seen ending keeps the
		// lock it was sent under for minutes (settleSlotCommands); on the claim lock that
		// would hold back the re-tag, the claim and the stop below. The mount lock is enough
		// for them: a newer Start mounts nothing before it has it.
		var umountErr error
		owned := e.ifOwned(lctx, p, func(context.Context) {})
		if owned {
			uctx, cancel := context.WithTimeout(lctx, quarantineUmountBudget)
			umountErr = e.umountHomeForDetach(uctx, p.volumeID, p.instanceID)
			cancel()
			if umountErr == nil {
				e.umountMemberEFS(lctx, p.instanceID)
			}
		}
		retagged := false
		owned = owned && e.ifOwned(lctx, p, func(c context.Context) {
			if retagged = e.markQuarantined(c, p.instanceID, cause); !retagged {
				// Left attached, the home keeps the still af-role=slot box out of freeSlots;
				// detached, the box would be offered to the next Start at once. Whoever
				// releases it later gets the box again, and its next failed mount retries
				// the quarantine. It is not stopped either: once the lock is given back an
				// eviction may hand the box, by its tag an ordinary one, to another member.
				log.Printf("ecs-ec2: leaving %s attached to %s: the slot could not be re-tagged", p.volumeID, p.instanceID)
				return
			}
			if umountErr != nil {
				log.Printf("ecs-ec2: leaving %s attached to the quarantined slot %s until the box has stopped; it could not be shown to be unused: %v", p.volumeID, p.instanceID, umountErr)
				return
			}
			// Both locks: the mount lock keeps releases and mounts out, the claim lock (c)
			// is what a Stop on another replica waits on. Losing either leaves the home
			// attached for whoever holds the operation now.
			if err := homeGuardOf(lctx).check(); err != nil {
				log.Printf("ecs-ec2: leaving %s attached to the quarantined slot %s: %v", p.volumeID, p.instanceID, err)
			} else if err := homeGuardOf(c).check(); err != nil {
				log.Printf("ecs-ec2: leaving %s attached to the quarantined slot %s (claim lock): %v", p.volumeID, p.instanceID, err)
			} else if _, err := e.ec2.DetachVolume(c, &ec2.DetachVolumeInput{
				VolumeId:   aws.String(p.volumeID),
				InstanceId: aws.String(p.instanceID),
			}); err != nil {
				log.Printf("ecs-ec2: detaching %s from the quarantined slot %s: %v", p.volumeID, p.instanceID, err)
			}
		})
		unlock()
		if !owned {
			log.Printf("ecs-ec2: NOT quarantining slot %s: it is no longer this Start's (a Stop or a newer Start took over)", p.instanceID)
			return false
		}
		if !retagged {
			return e.leaveSlotRunning(ctx, p, errSlotNotRetagged)
		}
	}
	return true
}

var errSlotNotRetagged = errors.New("the slot could not be re-tagged")

// leaveSlotRunning ends a quarantine that may not stop the box, which may be another member's
// by now. The claim goes, so this member can start again.
func (e *ecsEC2Runtime) leaveSlotRunning(ctx context.Context, p ec2Placement, why error) bool {
	log.Printf("ecs-ec2: NOT stopping slot %s: %v", p.instanceID, why)
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), quarantineStopBudget)
	defer cancel()
	e.unclaimIfOurs(cctx, p)
	return false
}

// markQuarantined is the re-tag of both quarantine paths: the single tag write that takes a
// box out of the world, plus the owner tags that must not keep billing somebody for it.
// Split out because abandonLostSlot has to do it in a different ORDER from the rest.
//
// false: the re-tag failed and the box still reads af-role=slot.
func (e *ecsEC2Runtime) markQuarantined(ctx context.Context, instanceID string, cause error) bool {
	return e.markQuarantinedChecked(ctx, instanceID, cause, nil)
}

// markQuarantinedChecked is markQuarantined with a last word: pre, when set, is asked between
// the two writes, because a lease can run out while the first one waits for its answer. An
// error from it leaves the owner tags alone, which by then may be a newer owner's.
func (e *ecsEC2Runtime) markQuarantinedChecked(ctx context.Context, instanceID string, cause error, pre func() error) bool {
	ok := true
	reason := cause.Error()
	if len(reason) > 200 {
		reason = reason[:200]
	}
	if _, err := e.ec2.CreateTags(ctx, &ec2.CreateTagsInput{
		Resources: []string{instanceID},
		Tags: []ec2types.Tag{
			{Key: aws.String(EC2TagRole), Value: aws.String(ec2RoleQuarantined)},
			{Key: aws.String(ec2TagQuarantineReason), Value: aws.String(reason)},
			{Key: aws.String(ec2TagQuarantineAt), Value: aws.String(e.now().UTC().Format(time.RFC3339))},
		},
	}); err != nil {
		// This is the step that stops the bleeding; say so loudly when it fails, because
		// nothing else here prevents the next user from landing on the same box.
		log.Printf("ecs-ec2: could not quarantine slot %s (it will be offered again): %v", instanceID, err)
		ok = false
	}
	// A quarantined box is nobody's. On the mount-failure path it reaches here before
	// launch stamps the owner, so normally there is nothing to remove — but a previous
	// tenancy whose release failed would otherwise keep billing a person for a box they
	// can no longer use.
	if pre != nil && pre() != nil {
		return ok
	}
	e.untagSlotOwner(ctx, instanceID)
	return ok
}

// abandonLostSlot is quarantineSlot for a box whose OPERATING SYSTEM is gone rather than
// one that merely failed a mount, and the difference is why it cannot reuse that path:
// there, nothing is running on the slot yet and the kernel still answers. Here a task is
// still nominally on it, the ECS agent is unreachable, and every step of the ordinary
// teardown quietly does the wrong thing (docs/log/64 §64.40, reproduced by hand during the
// incident before it was written down):
//
//	quarantineSlot                     what a wedged box actually does
//	─────────────────────────────────  ────────────────────────────────────────────────
//	DetachVolume on a running box      hangs in `detaching` forever — the kernel can
//	                                   never flush and unmount the filesystem
//	StopInstances (graceful)           waits out an ACPI shutdown nobody is listening for
//	StopInstances while a task ENI     the box comes back MULTI-ENI and silently loses
//	  is still attached                its egress (decision 3-3) — the very trap the sweeper
//	                                   refuses to go near
//
// So the order is inverted and one step is added at the front:
//
//  1. tag af-role → quarantined. First, as always: one write and the box is out of
//     freeSlots, out of poolSize and out of placement, whatever happens below. Without it
//     nothing below runs: a box that still reads af-role=slot may be handed to another
//     member once the home is off it.
//  2. DEREGISTER the container instance, forced. This is the new step and the one that
//     breaks the deadlock: ECS cannot stop a task whose agent is gone, so it holds the
//     task — and its ENI — indefinitely. Forcing the deregistration makes ECS give up on
//     it, and the ENI then detaches on its own. Safe to force here because a slot holds
//     exactly one home and therefore at most one workspace's task: the only task this
//     can kill is the caller's own, and it is already unreachable.
//  3. give the task ENI a short while to go, THEN stop the box — forced, because an ordinary
//     stop asks an OS that may not answer. An ENI that stays does not hold the stop back:
//     losing egress matters to a box that is used again, and this one is quarantined.
//  4. detach the home, only once the box reads `stopped`. "The cluster cannot reach it" says
//     that the ECS agent is not answering, not that the kernel or the member's container has
//     stopped writing, so the home never comes off by force.
//
// nil: the home is off the box and can be placed elsewhere. The claim is then deliberately
// LEFT IN PLACE: State() reads it to keep saying `starting` while the caller places the home.
// Dropping it here would flash `stopped` at the Console mid-recovery and invite a second,
// racing Start. If the replacement never happens the claim expires on its own (claimTTL).
//
// errHomeKept: the home stays where it is and the Start has to end. The owner's next Start
// takes it off once the box has stopped (placeHome, releaseSlotSince).
func (e *ecsEC2Runtime) abandonLostSlot(ctx context.Context, p ec2Placement, cause error) error {
	log.Printf("ecs-ec2: ABANDONING slot %s — it is running but the cluster cannot reach it, so %s is being moved off it: %v",
		p.instanceID, e.base.name, cause)
	kept := func(why error) error {
		log.Printf("ecs-ec2: not moving %s off the lost slot %s: %v", p.volumeID, p.instanceID, why)
		return fmt.Errorf("%w (slot %s): %w", errHomeKept, p.instanceID, why)
	}
	// Each step that acts on the slot or its home runs under both of the home's locks (the
	// waits between them do not). The claim lock and the Start count: a Stop and a new Start
	// can land during the minutes this takes, and the new Start may be using this very slot.
	// The mount lock: the Start count does not show an eviction, and the claim that keeps one
	// away can expire during the wait for the registration. While it is held no release takes
	// the home off, so a slot the home is shown on cannot be handed to another member before
	// the step has acted.
	//
	// Not ifOwned: that one acts unguarded when the lock cannot be had, and answers
	// "overtaken" for a count it could not read, which would end this Start without a reason.
	//
	// held is asked again right before each write that follows a read: a lease can run out
	// while AWS answers, before the timer that cancels the context has run.
	step := func(fn func(c context.Context, held func() error) error) error {
		lctx, unlock, err := e.lockBounded(ctx, homeLockMount, e.base.name, quarantineLockBudget)
		if err != nil {
			return err
		}
		defer unlock()
		return e.underStart(lctx, p, func(c context.Context) error {
			held := func() error {
				return cmp.Or(c.Err(), homeGuardOf(lctx).check(), homeGuardOf(c).check())
			}
			if err := held(); err != nil {
				return err
			}
			return fn(c, held)
		})
	}
	// ended maps a step's error to abandonLostSlot's own answer.
	ended := func(err error) error {
		switch {
		case errors.Is(err, errStartSuperseded):
			return errStartSuperseded
		case errors.Is(err, errHomeLeftSlot):
			log.Printf("ecs-ec2: NOT stopping the lost slot %s: %v", p.instanceID, err)
			// It reads as left while it is still `detaching`, too.
			if err := e.waitHomeOff(ctx, p.volumeID, p.instanceID); err != nil {
				return kept(err)
			}
			return nil
		}
		return kept(err)
	}
	if err := step(func(c context.Context, held func() error) error {
		if err := e.homeShownOn(c, p.volumeID, p.instanceID); err != nil {
			return err
		}
		if err := held(); err != nil {
			return err
		}
		if !e.markQuarantinedChecked(c, p.instanceID, cause, held) {
			return errSlotNotRetagged
		}
		// For a release another Control Plane finished on a lost lease.
		if err := e.homeShownOn(c, p.volumeID, p.instanceID); err != nil {
			return err
		}
		if err := e.deregisterContainerInstanceChecked(c, p.instanceID, held); err != nil {
			// Not fatal unless the locks went: sweepGhostInstances tries it again once the
			// EC2 side is gone.
			log.Printf("ecs-ec2: deregistering the lost slot %s: %v", p.instanceID, err)
		}
		return held()
	}); err != nil {
		return ended(err)
	}
	if err := e.waitTaskENIsGoneWithin(ctx, p.instanceID, lostSlotENIPolls); err != nil {
		log.Printf("ecs-ec2: lost slot %s still holds a task ENI (%v); stopping it all the same", p.instanceID, err)
	}
	if err := step(func(c context.Context, held func() error) error {
		// The wait above is long enough for a release to have taken the home.
		if err := e.homeShownOn(c, p.volumeID, p.instanceID); err != nil {
			return err
		}
		if err := held(); err != nil {
			return err
		}
		// A refused stop ends it here: nothing below may take a `stopped` it did not cause.
		if _, err := e.ec2.StopInstances(c, &ec2.StopInstancesInput{
			InstanceIds: []string{p.instanceID},
			// A graceful stop asks the OS to shut down; that is precisely what is broken.
			Force: aws.Bool(true),
		}); err != nil {
			return fmt.Errorf("force-stop the slot: %w", err)
		}
		return nil
	}); err != nil {
		return ended(err)
	}
	if err := e.waitInstanceStopped(ctx, p.instanceID); err != nil {
		return kept(err)
	}
	if err := step(func(c context.Context, _ func() error) error {
		if _, err := e.ec2.DetachVolume(c, &ec2.DetachVolumeInput{
			VolumeId:   aws.String(p.volumeID),
			InstanceId: aws.String(p.instanceID),
		}); err != nil && !errors.Is(e.homeShownOn(c, p.volumeID, p.instanceID), errHomeLeftSlot) {
			return fmt.Errorf("detach the home from the stopped slot: %w", err)
		}
		return nil
	}); err != nil {
		return ended(err)
	}
	if err := e.waitHomeOff(ctx, p.volumeID, p.instanceID); err != nil {
		return kept(err)
	}
	return nil
}

// waitHomeOff returns once the volume is off the instance and not on its way off any. A detach
// is only accepted when it answers: placed at once, the home still reads as on the old slot, or
// is refused by the next one, and the Start fails or grows the pool for nothing. A home that is
// already attached to another slot is off this one; placeHome takes it from there.
func (e *ecsEC2Runtime) waitHomeOff(ctx context.Context, volumeID, instanceID string) error {
	last := errors.New("not read yet")
	for i := 0; i < homeOffPolls; i++ {
		out, err := e.ec2.DescribeVolumes(ctx, &ec2.DescribeVolumesInput{VolumeIds: []string{volumeID}})
		switch {
		case isAWSNotFound(err):
			return nil
		case err != nil:
			last = fmt.Errorf("its attachment cannot be read: %w", err)
		case len(out.Volumes) != 1:
			last = errors.New("its attachment cannot be read: the volume is not listed")
		default:
			last = nil
			for _, a := range out.Volumes[0].Attachments {
				if aws.ToString(a.InstanceId) == instanceID || a.State == ec2types.VolumeAttachmentStateDetaching {
					last = fmt.Errorf("it is still %s on %s", a.State, aws.ToString(a.InstanceId))
				}
			}
			if last == nil && attachedInstance(&out.Volumes[0]) == "" && out.Volumes[0].State != ec2types.VolumeStateAvailable {
				last = fmt.Errorf("it is attached nowhere and still %s", out.Volumes[0].State)
			}
			if last == nil {
				return nil
			}
		}
		if err := e.sleep(ctx, 2*time.Second); err != nil {
			return fmt.Errorf("wait for %s to come off: %w (%w)", volumeID, err, last)
		}
	}
	return fmt.Errorf("%s did not come off in time: %w", volumeID, last)
}

// homeOffPolls x 2 s bounds waitHomeOff. A stopped box lets go in seconds.
const homeOffPolls = 30

// errHomeKept is a lost slot the home could not be shown to be off: the slot was not re-tagged,
// was not shown to have stopped, or did not let go of the volume. The wrapped error says which.
var errHomeKept = errors.New("the home could not be shown to be off the slot that stopped answering")

// homeKeptWhy is what the member reads for it.
const homeKeptWhy = "the slot this workspace was on stopped answering, and its home could not be moved yet; start again in a few minutes"

// lostSlotENIPolls x 2 s is how long abandonLostSlot waits for the task ENI. Short: the wait
// for the registration has used half the background budget (waitBudget) by then, and the rest
// has to cover the stop and the new slot.
const lostSlotENIPolls = 15

// waitTaskENIsGoneWithin polls every 2s, at most `polls` times, until ECS has taken its task
// ENIs off the instance: the check the sweeper makes before stopping a slot (decision 3-3).
func (e *ecsEC2Runtime) waitTaskENIsGoneWithin(ctx context.Context, instanceID string, polls int) error {
	for i := 0; i < polls; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		out, err := e.ec2.DescribeInstances(ctx, &ec2.DescribeInstancesInput{InstanceIds: []string{instanceID}})
		if err == nil && !instancesHoldTaskENI(out) {
			return nil
		}
		if err := e.sleep(ctx, 2*time.Second); err != nil {
			return err
		}
	}
	return fmt.Errorf("task ENIs still attached to %s", instanceID)
}

func (e *ecsEC2Runtime) waitInstanceStopped(ctx context.Context, instanceID string) error {
	for i := 0; i < 90; i++ {
		out, err := e.ec2.DescribeInstances(ctx, &ec2.DescribeInstancesInput{InstanceIds: []string{instanceID}})
		if err == nil {
			for _, r := range out.Reservations {
				for _, inst := range r.Instances {
					if inst.State != nil && (inst.State.Name == ec2types.InstanceStateNameStopped ||
						inst.State.Name == ec2types.InstanceStateNameTerminated) {
						return nil
					}
				}
			}
		}
		if err := e.sleep(ctx, 2*time.Second); err != nil {
			return err
		}
	}
	return fmt.Errorf("slot %s did not reach `stopped`", instanceID)
}

// instancesHoldTaskENI reports whether any listed instance still carries an ENI that ECS
// attached for a task. The description is the only marker AWS gives us — the sweeper's
// taskENIsAttached has read it this way since decision 3-3 — so both callers share it rather
// than keeping two copies of the same string match.
func instancesHoldTaskENI(out *ec2.DescribeInstancesOutput) bool {
	for _, r := range out.Reservations {
		for _, inst := range r.Instances {
			for _, ni := range inst.NetworkInterfaces {
				if strings.Contains(aws.ToString(ni.Description), ":ecs:") {
					return true
				}
			}
		}
	}
	return false
}
