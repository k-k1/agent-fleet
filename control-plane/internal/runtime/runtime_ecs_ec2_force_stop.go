package runtime

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

// slotVolumeCommandComment tags every SSM command the CP sends to a slot for a home volume
// (mount, umount, wipe). ForceStopSlot cancels exactly those and nothing else on the box.
const slotVolumeCommandComment = "agent-fleet slot volume"

// slotForceStopGrace is how long a graceful stop may take before the same stop is repeated
// with Force. EC2's own shutdown of an unresponsive instance can run for several minutes;
// three is long enough for a thrashing kernel to flush and unmount the home, and short
// enough that a box that will never answer ACPI does not sit in `stopping` for the hour.
const slotForceStopGrace = 3 * time.Minute

// The request waits for the answer behind a 60 s idle ingress timeout, so forceStopBudget
// bounds that wait (and the work before the token, and the homeless path, which stays on the
// request). Once the rescue token is taken the work runs detached (forceStopDetached) and is
// bounded by forceStopRunBudget instead: a task ENI takes from a few seconds to over a
// minute to go (42 s measured, #4098), so the ENI stage gets forceStopENIBudget there, with
// forceStopStopReserve left for the stop. Both stay well under forceStopAdoptAfter, the age
// at which another operator may take the marker over. Variables only so a test can shorten them.
var (
	forceStopBudget      = 50 * time.Second
	forceStopRunBudget   = 6 * time.Minute
	forceStopENIBudget   = 3 * time.Minute
	forceStopStopReserve = 10 * time.Second
	// forceStopENIPolls caps the owned path's ENI polls (2 s apart); the ENI deadline binds first.
	forceStopENIPolls = 150
)

// Refusals ForceStopSlot adds to the ones TerminateQuarantinedSlot exports.
var (
	// ErrSlotHealthy: both agents answer, so this is not a wedged slot and a workspace may
	// be running on it. Overridable on purpose, by an operator who knows better.
	ErrSlotHealthy = errors.New("slot is neither dark nor wedged by the sweeper's predicates (its agents answer, or it has only just started)")
	// ErrSlotHealthUnknown: a health signal could not be read, so the predicates cannot say.
	// Overridable like ErrSlotHealthy.
	ErrSlotHealthUnknown = errors.New("could not tell whether the slot is dark or wedged")
	// ErrSlotRescueActive: a rescue or release of this slot's home holds its ownership token
	// and has not failed or aged enough for an operator to take it over.
	ErrSlotRescueActive = errors.New("a rescue of this slot is in progress; try again when it shows blocked")
	// ErrSlotNotRunning: nothing to stop. A stopped slot with a task still STOPPING is a
	// different job (start it once; SlotView.StoppingTask says so).
	ErrSlotNotRunning = errors.New("slot is not running")
)

// ssmSlotCommands is the part of the SSM client ForceStopSlot needs beyond
// ssmCommandAPI. It is asked for by type assertion, as ecsTaskLister is, so a client
// without it (a test double) makes the action refuse rather than half-run.
type ssmSlotCommands interface {
	ListCommands(context.Context, *ssm.ListCommandsInput, ...func(*ssm.Options)) (*ssm.ListCommandsOutput, error)
	CancelCommand(context.Context, *ssm.CancelCommandInput, ...func(*ssm.Options)) (*ssm.CancelCommandOutput, error)
	DescribeInstanceInformation(context.Context, *ssm.DescribeInstanceInformationInput, ...func(*ssm.Options)) (*ssm.DescribeInstanceInformationOutput, error)
}

// SlotForceStop is what ForceStopSlot reports, and what the audit line and the Console
// show. Every field is the state at the moment of the call.
type SlotForceStop struct {
	InstanceID    string `json:"instance_id"`
	Workspace     string `json:"workspace"` // the occupant whose Start was ended, "" = none
	PreviousState string `json:"previous_state"`
	// AgentConnected / SSMOnline are the two health signals the refusal is made on.
	AgentConnected bool `json:"agent_connected"`
	SSMOnline      bool `json:"ssm_online"`
	// Predicate is which shared predicate of ADR 0121 the slot met when the operator did not
	// override: "dark" or "wedged". Empty when it was overridden or met neither.
	Predicate string `json:"predicate,omitempty"`
	// OverrodeHealthy: the slot looked healthy and the operator said stop it anyway.
	OverrodeHealthy   bool `json:"overrode_healthy"`
	CancelledCommands int  `json:"cancelled_commands"`
	// CancelFailed counts commands that were listed but could not be cancelled.
	CancelFailed int `json:"cancel_failed"`
	// Forced: this StopInstances carried Force. ForceAfterSec is the delay before the
	// background re-stop with Force, 0 when none is pending.
	Forced        bool `json:"forced"`
	ForceAfterSec int  `json:"force_after_sec"`
	// Deregistered: the slot held a task ENI, so its container instance was force-deregistered
	// and the ENI waited out before the stop.
	Deregistered bool `json:"deregistered,omitempty"`
	// Retired: the deregistered slot was reserved for replacement, so no Start is placed on
	// it and the occupant's next Start moves the home to a new slot (#4086).
	Retired bool `json:"retired,omitempty"`
	// StoppingTask is the ECS status of a task that is still STOPPING on the slot ("" = none).
	StoppingTask string `json:"stopping_task,omitempty"`
}

// ForceStopSlot stops a slot that is wedged — running, status checks ok, yet its ECS agent
// and SSM no longer answer — because an operator said so.
//
// What it does, in this order, and why:
//
//  1. Refuse a slot that answers on both agents (ErrSlotHealthy) unless overrideHealthy:
//     a workspace may be running on it. An unreadable health signal refuses too, unless
//     overridden: "when in doubt, do not stop it". A quarantined slot is refused
//     (ErrSlotQuarantined): it is already out of service.
//  2. End the occupant's Start with the runtime's own Stop (beginStart under the claim
//     lock, desiredCount 0, the claim dropped). A member who is mid-Start on this slot is
//     overtaken rather than finding the box gone, and sees `stopped`.
//  3. Cancel the CP's own pending SSM commands (slotVolumeCommandComment). A queued umount
//     or mount holds the home's mount lock for as long as the command lives and no agent
//     will ever finish it; cancelling is what lets the lock holder see it end.
//  4. When a task ENI is still attached (the agent is gone, so ECS never cleans it up),
//     force-deregister the container instance and wait up to 30 s for the ENI to go
//     (releaseSlotTaskENI). Not released: refuse with ErrSlotTaskENIHeld and leave the
//     box running, because a box stopped with a task ENI comes back multi-ENI and, on a
//     public subnet, without egress (ADR 0045 decision 3-3). The operator presses again.
//  5. StopInstances (with the deregistration, under the occupant's Start fence: a Start
//     accepted after step 2 makes both give up with ErrSlotStartedAgain). Graceful first, because a wedged box may still have the home mounted
//     and Force is a power cut with no unmount; a background re-stop with Force follows
//     after slotForceStopGrace if the same stop has not finished. A slot already
//     `stopping` (the operator pressing again) is forced at once.
//
// Since #3966 a slot that holds a home takes steps 1-5 on the rescue's ownership token and
// guarded section (runtime_ecs_ec2_force_stop_owned.go): the health gate is the shared dark or
// wedged predicate, the Start fence is the af-rescue marker and count, and the ENI stage is the
// rescue's. The numbered steps above remain the direct path for a slot with no home.
//
// The slot is NOT quarantined and the home stays where it is. A slot that was NOT
// deregistered is woken by the member's next Start through the ordinary path (the home is
// attached, the instance is stopped); the reboot clears whatever thrashed, and the slot's ECS
// agent reconnects and reports a task still STOPPING on it (#2447). A slot that WAS deregistered
// (step 4) does not come back that way: its agent never re-registers, and the Start would
// wait out the 5-minute lost-slot timeout. It is reserved for replacement instead
// (retireDeregisteredSlot), so the next Start launches a new slot and moves the home there.
// Keeping a box as evidence is quarantine's job, and routing dark slots there is #2450.
func (f *ecsEC2Factory) ForceStopSlot(ctx context.Context, instanceID string, overrideHealthy bool) (SlotForceStop, error) {
	res := SlotForceStop{InstanceID: instanceID}
	// bgCtx is what the background re-stop gets: the request's own, not the budgeted one,
	// which is cancelled when this call returns.
	bgCtx := ctx
	started := time.Now()
	ctx, cancelBudget := context.WithTimeout(ctx, forceStopBudget)
	defer cancelBudget()
	cmds, ok := f.ssmc.(ssmSlotCommands)
	if !ok {
		return res, errors.New("the SSM client cannot list or cancel commands")
	}
	insts, err := f.ec2.DescribeInstances(ctx, &ec2.DescribeInstancesInput{
		// Filtered, not looked up by id, for the reason TerminateQuarantinedSlot gives:
		// "not ours" and "not there" are one reply.
		Filters: []ec2types.Filter{
			tagFilter(EC2TagPool, f.pool.pool),
			{Name: aws.String("instance-id"), Values: []string{instanceID}},
			{Name: aws.String("instance-state-name"), Values: []string{"pending", "running", "stopping", "stopped"}},
		},
	})
	if err != nil {
		return res, err
	}
	var inst *ec2types.Instance
	for _, r := range insts.Reservations {
		for i := range r.Instances {
			if aws.ToString(r.Instances[i].InstanceId) == instanceID {
				inst = &r.Instances[i]
			}
		}
	}
	if inst == nil {
		return res, ErrSlotNotFound
	}
	role := ec2TagValue(inst.Tags, EC2TagRole)
	switch role {
	case ec2RoleSlot:
	case ec2RoleQuarantined:
		return res, ErrSlotQuarantined
	default:
		return res, ErrSlotNotFound // an engine box or something else in the pool tag
	}
	if inst.State != nil {
		res.PreviousState = string(inst.State.Name)
	}
	if inst.State == nil || inst.State.Name == ec2types.InstanceStateNameStopped {
		return res, ErrSlotNotRunning
	}
	probe := f.probeRuntime()

	// The occupant first: the shared predicates need the home, and the ownership step the
	// workspace's runtime.
	var occupant *ecsEC2Runtime
	var home *ec2types.Volume
	if holder, err := probe.slotHolder(ctx, instanceID, ""); err != nil {
		return res, fmt.Errorf("find the home on %s: %w", instanceID, err)
	} else if holder != "" {
		vols, err := f.ec2.DescribeVolumes(ctx, &ec2.DescribeVolumesInput{VolumeIds: []string{holder}})
		if err != nil {
			return res, fmt.Errorf("read the home %s: %w", holder, err)
		}
		if len(vols.Volumes) > 0 {
			home = &vols.Volumes[0]
			res.Workspace = ec2TagValue(home.Tags, EC2TagWorkspace)
			occupant = f.rescueRuntime(home)
		}
	}

	// 1. health: the dark or the wedged predicate of ADR 0121, or the operator's word.
	if err := f.forceStopHealth(ctx, cmds, probe, inst, home, overrideHealthy, &res); err != nil {
		return res, err
	}
	log.Printf("ecs-ec2: FORCE-STOPPING slot %s (state %s, ecs agent=%v, ssm online=%v, predicate %q, healthy override=%v, occupant %q)",
		instanceID, res.PreviousState, res.AgentConnected, res.SSMOnline, res.Predicate, res.OverrodeHealthy, res.Workspace)

	// A slot with a home runs on the rescue's ownership and guarded steps (ADR 0121 decision 4);
	// one without has no home to own and keeps the direct path.
	if occupant != nil && (inst.State.Name == ec2types.InstanceStateNameRunning || ec2TagValue(inst.Tags, ec2TagRescue) != "") {
		return f.forceStopOwned(ctx, bgCtx, started, cmds, inst, home, occupant, res)
	}

	// 2. the occupant.
	// owned runs the destructive calls (deregister, stop) only while no Start has been
	// accepted since the occupant's was ended, with the check and the call under the same
	// lock a Start's count bump takes. Nobody to fence (a slot without a home) runs them
	// as they are.
	owned := func(c context.Context, fn func(context.Context)) bool { fn(c); return true }
	if occupant != nil {
		gen, err := occupant.stopCounted(ctx, occupant.noteStopping)
		if err != nil {
			// Nothing destructive has happened yet, so failing here leaves the slot as it was.
			return res, fmt.Errorf("end the start of %s before stopping its slot: %w", res.Workspace, err)
		}
		owned = func(c context.Context, fn func(context.Context)) bool {
			return occupant.ifOwnedStrict(c, ec2Placement{gen: gen}, fn)
		}
	}

	// 3. the CP's own pending commands.
	res.CancelledCommands, res.CancelFailed = cancelSlotVolumeCommands(ctx, cmds, instanceID)

	// 4. the task ENI.
	eniDeadline := started.Add(forceStopENIBudget)
	if limit := started.Add(forceStopBudget - forceStopStopReserve); limit.Before(eniDeadline) {
		eniDeadline = limit
	}
	eniCtx, cancelENI := context.WithDeadline(ctx, eniDeadline)
	defer cancelENI()
	var eniErr error
	// Reserved the moment the deregistration has returned, before the wait that can give up
	// (#4098): a deregistered slot is never offered again.
	if res.Deregistered, eniErr = probe.releaseSlotTaskENI(eniCtx, instanceID, slotENIReleasePolls, owned, func() {
		res.Retired = f.retireDeregisteredSlot(ctx, instanceID)
	}); eniErr != nil {
		if errors.Is(eniErr, ErrSlotStartedAgain) {
			return res, eniErr
		}
		if !errors.Is(eniErr, ErrSlotTaskENIHeld) && ctx.Err() == nil && eniCtx.Err() != nil {
			// Only the ENI stage's own deadline ran out: an answer, not a fault.
			eniErr = fmt.Errorf("%w: gave up at the time limit of this request", ErrSlotTaskENIHeld)
		}
		return res, fmt.Errorf("not stopping %s: %w (its commands are already cancelled and the occupant's start is ended)", instanceID, eniErr)
	}

	// 5. stop.
	res.Forced = inst.State.Name == ec2types.InstanceStateNameStopping
	var stopErr error
	if !owned(ctx, func(c context.Context) {
		_, stopErr = f.ec2.StopInstances(c, &ec2.StopInstancesInput{
			InstanceIds: []string{instanceID}, Force: aws.Bool(res.Forced),
		})
	}) {
		return res, ErrSlotStartedAgain
	}
	if stopErr != nil {
		return res, fmt.Errorf("stop %s (its commands are already cancelled): %w", instanceID, stopErr)
	}
	if !res.Forced {
		res.ForceAfterSec = int(slotForceStopGrace.Seconds())
		launched := aws.ToTime(inst.LaunchTime)
		probe.bg(bgCtx, func(c context.Context) { probe.forceStopAfterGrace(c, instanceID, launched) })
	}
	infoCtx, cancelInfo := context.WithTimeout(ctx, 3*time.Second)
	res.StoppingTask, _ = probe.stoppingTaskOn(infoCtx, instanceID)
	cancelInfo()
	log.Printf("ecs-ec2: force-stop of slot %s sent (forced=%v, cancelled %d commands, %d failed, stopping task %q)",
		instanceID, res.Forced, res.CancelledCommands, res.CancelFailed, res.StoppingTask)
	return res, nil
}

// retireDeregisteredSlot reserves a slot whose container instance a force-stop deregistered.
// The reservation is the operator's "replace this box" (ec2TagSlotReplace): placement skips
// the slot, the occupant's next Start launches a new slot, detaches the home from this one
// (after it has stopped) and moves it, and the sweeper retires the empty box. Without it
// the next Start wakes this slot, which never registers again, and abandons it after the
// lost-slot wait (#4086). Smallest change that reuses the tested replacement path; the home
// is never touched here. Reports false when the tag could not be written: the stop has
// already gone out, so that is logged, not an error of the stop.
func (f *ecsEC2Factory) retireDeregisteredSlot(ctx context.Context, instanceID string) bool {
	// Owed even when the request ended: the box is already deregistered.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	_, err := f.ec2.CreateTags(ctx, &ec2.CreateTagsInput{
		Resources: []string{instanceID},
		Tags:      []ec2types.Tag{{Key: aws.String(ec2TagSlotReplace), Value: aws.String(time.Now().UTC().Format(time.RFC3339))}},
	})
	if err != nil {
		log.Printf("ecs-ec2: could not reserve the deregistered slot %s for replacement (its next Start may wait for the lost-slot timeout): %v", instanceID, err)
		return false
	}
	return true
}

// forceStopAfterGrace repeats the stop with Force when THIS stop has not finished. It acts
// only on an instance still `stopping` from the same launch (LaunchTime moves on every
// start): one that finished stopping and was started again since, for example by an operator
// clearing a STOPPING task, must never be power-cut by a stale timer.
func (e *ecsEC2Runtime) forceStopAfterGrace(ctx context.Context, instanceID string, launched time.Time) {
	if err := e.sleep(ctx, slotForceStopGrace); err != nil {
		return
	}
	out, err := e.ec2.DescribeInstances(ctx, &ec2.DescribeInstancesInput{InstanceIds: []string{instanceID}})
	if err != nil {
		return // unknown: leave it, the operator's second press forces
	}
	for _, r := range out.Reservations {
		for _, inst := range r.Instances {
			if aws.ToString(inst.InstanceId) != instanceID || inst.State == nil ||
				inst.State.Name != ec2types.InstanceStateNameStopping || !aws.ToTime(inst.LaunchTime).Equal(launched) {
				return
			}
			log.Printf("ecs-ec2: slot %s did not stop within %s; stopping it with Force", instanceID, slotForceStopGrace)
			if _, err := e.ec2.StopInstances(ctx, &ec2.StopInstancesInput{InstanceIds: []string{instanceID}, Force: aws.Bool(true)}); err != nil {
				log.Printf("ecs-ec2: force-stopping slot %s: %v", instanceID, err)
			}
			return
		}
	}
}

// ssmOnline reports whether SSM lists the instance with PingStatus Online. Not listed at
// all reads as offline: that is what a box whose agent died long ago looks like.
func ssmOnline(ctx context.Context, c ssmSlotCommands, instanceID string) (bool, error) {
	out, err := c.DescribeInstanceInformation(ctx, &ssm.DescribeInstanceInformationInput{
		Filters: []ssmtypes.InstanceInformationStringFilter{{Key: aws.String("InstanceIds"), Values: []string{instanceID}}},
	})
	if err != nil {
		return false, err
	}
	for _, i := range out.InstanceInformationList {
		if aws.ToString(i.InstanceId) == instanceID {
			return i.PingStatus == ssmtypes.PingStatusOnline, nil
		}
	}
	return false, nil
}

// cancelSlotVolumeCommands cancels the CP's own commands that have not finished on the
// instance. Best effort: a command that cannot be cancelled is counted, not fatal, since
// the stop that follows ends it anyway.
func cancelSlotVolumeCommands(ctx context.Context, c ssmSlotCommands, instanceID string) (cancelled, failed int) {
	ids, err := collectSlotVolumeCommandIDs(ctx, c, instanceID)
	if err != nil {
		log.Printf("ecs-ec2: listing SSM commands on %s: %v", instanceID, err)
		failed++
	}
	for _, id := range ids {
		if _, err := c.CancelCommand(ctx, &ssm.CancelCommandInput{
			CommandId: aws.String(id), InstanceIds: []string{instanceID},
		}); err != nil {
			log.Printf("ecs-ec2: cancelling SSM command %s on %s: %v", id, instanceID, err)
			failed++
			continue
		}
		cancelled++
	}
	return cancelled, failed
}

// stoppingTaskOn is the ECS status of a task asked to stop on the instance that has not
// reported it ("" = none), and how long ago it was asked. It reads only the container
// instance's own tasks, so it costs two calls for a slot ECS still knows, none otherwise.
func (e *ecsEC2Runtime) stoppingTaskOn(ctx context.Context, instanceID string) (status string, err error) {
	got, err := e.stoppingTasksOn(ctx, []string{instanceID})
	return got[instanceID].status, err
}

type stoppingTask struct {
	status string
	since  time.Time
}

func (e *ecsEC2Runtime) stoppingTasksOn(ctx context.Context, instanceIDs []string) (map[string]stoppingTask, error) {
	out := map[string]stoppingTask{}
	lister, ok := e.ci.(ecsTaskLister)
	if !ok || len(instanceIDs) == 0 {
		return out, nil
	}
	arns, err := e.listContainerInstanceARNs(ctx)
	if err != nil || len(arns) == 0 {
		return out, err
	}
	want := map[string]bool{}
	for _, id := range instanceIDs {
		want[id] = true
	}
	for _, chunk := range chunkStrings(arns, 100) {
		cis, err := e.ci.DescribeContainerInstances(ctx, &ecs.DescribeContainerInstancesInput{
			Cluster: aws.String(e.base.cfg.cluster), ContainerInstances: chunk,
		})
		if err != nil {
			return out, err
		}
		for _, ci := range cis.ContainerInstances {
			id := aws.ToString(ci.Ec2InstanceId)
			if !want[id] || !isPoolContainerInstance(ci) {
				continue
			}
			listed, err := lister.ListTasks(ctx, &ecs.ListTasksInput{
				Cluster:           aws.String(e.base.cfg.cluster),
				ContainerInstance: ci.ContainerInstanceArn,
				DesiredStatus:     ecstypes.DesiredStatusStopped,
			})
			if err != nil {
				return out, err
			}
			if len(listed.TaskArns) == 0 {
				continue
			}
			described, err := lister.DescribeTasks(ctx, &ecs.DescribeTasksInput{
				Cluster: aws.String(e.base.cfg.cluster), Tasks: listed.TaskArns,
			})
			if err != nil {
				return out, err
			}
			for _, t := range described.Tasks {
				last := aws.ToString(t.LastStatus)
				if aws.ToString(t.ContainerInstanceArn) != aws.ToString(ci.ContainerInstanceArn) ||
					(last != "STOPPING" && last != "DEACTIVATING" && last != "DEPROVISIONING") {
					continue
				}
				out[id] = stoppingTask{status: last, since: aws.ToTime(t.StoppingAt)}
			}
		}
	}
	return out, nil
}
