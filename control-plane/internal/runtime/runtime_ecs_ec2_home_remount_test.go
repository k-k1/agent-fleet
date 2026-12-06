package runtime

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// unmountedHomeReason is what Docker answers when the guarded mountpoint keeps it from
// creating the bind source; only the path in it is relied on.
const unmountedHomeReason = "CannotStartContainerError: Error response from daemon: error while creating mount source path '/af-home/M-1/dev': mkdir /af-home/M-1/dev: operation not permitted"

// remountHarness is the slot of #5255 after an in-place reboot: it still holds alice's home
// (attached two hours ago), its agents answer, the service wants one task, and the task ECS
// started after the boot stopped because the home was not mounted.
func remountHarness(t *testing.T) (*ec2Harness, *ecsEC2Factory, *[]SlotWedged) {
	t.Helper()
	h, f, _ := darkHarness(t)
	h.rt.pool.darkAction = darkActionOff
	f.pool.darkAction = darkActionOff
	f.pool.wedgedAction = wedgedActionOff
	h.ci.registered["i-dark"] = true
	h.ssmc.online = map[string]bool{"i-dark": true}
	h.ecs.services["af-ws-acme-alice"] = ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 1,
		TaskDefinition: aws.String("arn:td/alice:7")}
	if h.ecs.taskDefs == nil {
		h.ecs.taskDefs = map[string]*ecstypes.TaskDefinition{}
	}
	h.ecs.taskDefs["arn:td/alice:7"] = &ecstypes.TaskDefinition{Volumes: []ecstypes.Volume{
		{Name: aws.String("home"), Host: &ecstypes.HostVolumeProperties{SourcePath: aws.String("/af-home/M-1/dev")}},
		{Name: aws.String("claude"), Host: &ecstypes.HostVolumeProperties{SourcePath: aws.String(ec2EFSMountBase + "/M-1/fsap-claude")}},
		{Name: aws.String("keep"), Host: &ecstypes.HostVolumeProperties{SourcePath: aws.String(ec2EFSMountBase + "/M-1/fsap-keep")}},
	}}
	h.ci.running = nil
	h.ci.stopping = []ecstypes.Task{failedStartTask("arn:task/after-boot", time.Minute, unmountedHomeReason)}
	// The slot as the check sees it: a home reads mounted once its af-mount has been sent
	// (and was not set up to fail).
	h.ssmc.onSend = func(cmd string) { mountOnSend(h, cmd) }
	var events []SlotWedged
	f.onSlotWedged = func(_ context.Context, ev SlotWedged) { events = append(events, ev) }
	return h, f, &events
}

// mountOnSend runs inside the fake's SendCommand, with its lock held.
func mountOnSend(h *ec2Harness, cmd string) {
	f := strings.Fields(cmd)
	if len(f) < 2 || f[0] != "af-mount" || h.ssmc.fail["af-mount"] {
		return
	}
	if h.ssmc.fail == nil {
		h.ssmc.fail = map[string]bool{}
	}
	h.ssmc.fail["VID="+strings.ReplaceAll(f[1], "-", "")+"\n"] = true
	h.ssmc.statusErr = homeMountedMarker
}

func failedStartTask(arn string, ago time.Duration, reason string) ecstypes.Task {
	t := runningTask("af-ws-acme-alice", "i-dark")
	t.TaskArn = aws.String(arn)
	t.LastStatus = aws.String("STOPPED")
	t.DesiredStatus = aws.String("STOPPED")
	t.StoppedAt = aws.Time(time.Now().Add(-ago))
	t.TaskDefinitionArn = aws.String("arn:td/alice:7")
	t.StoppedReason = aws.String("Task failed to start")
	t.Containers = []ecstypes.Container{{Name: aws.String("workspace"), Reason: aws.String(reason)}}
	return t
}

// remountScripts counts the home mounts sent, returns the last EFS mount script, and says
// whether every EFS mount was sent before the first home mount.
func remountScripts(h *ec2Harness) (home int, efs string, efsFirst bool) {
	h.ssmc.mu.Lock()
	defer h.ssmc.mu.Unlock()
	efsFirst = true
	for i, c := range h.ssmc.commands {
		if c == "af-mount vol-1 /af-home/M-1 --mkfs" {
			home++
		}
		if strings.Contains(h.ssmc.scripts[i], "mount -t efs") {
			efs = h.ssmc.scripts[i]
			if home > 0 {
				efsFirst = false
			}
		}
	}
	return home, efs, efsFirst
}

func remountTagOf(h *ec2Harness) string {
	return ec2TagValue(h.ec2.volumes["vol-1"].Tags, ec2TagHomeRemount)
}

func remountState(h *ec2Harness) string {
	_, state, _, _ := parseHomeRemount(remountTagOf(h))
	return state
}

func TestSweepRemountsAHomeLeftUnmountedByAReboot(t *testing.T) {
	ctx := context.Background()
	h, f, events := remountHarness(t)

	_ = f.sweep(ctx)
	home, efs, efsFirst := remountScripts(h)
	if home != 1 {
		t.Fatalf("home mounts = %d, want 1; commands %q", home, h.ssmc.commands)
	}
	for _, want := range []string{"mnt fsap-claude " + ec2EFSMountBase + "/M-1/fsap-claude", "mnt fsap-keep " + ec2EFSMountBase + "/M-1/fsap-keep"} {
		if !strings.Contains(efs, want) {
			t.Fatalf("EFS script lacks %q:\n%s", want, efs)
		}
	}
	if !efsFirst {
		t.Fatal("the home was mounted before the EFS access points: a task started in between binds the bare EFS directories")
	}
	if len(*events) != 1 {
		t.Fatalf("events = %+v, want one", *events)
	}
	ev := (*events)[0]
	if ev.Action != homeActionRemounted || ev.Signal != homeSignalNotMounted || ev.Slot != "i-dark" ||
		ev.Volume != "vol-1" || ev.Workspace != "af-ws-acme-alice" || ev.MembershipID != "M-1" {
		t.Fatalf("event = %+v", ev)
	}
	if remountState(h) != homeRemountOK {
		t.Fatalf("re-mount not recorded on the volume: %q", remountTagOf(h))
	}

	// The same failure, read again on the next pass or by another replica, asks for nothing.
	_ = f.sweep(ctx)
	_ = h.factory().sweep(ctx)
	if home, _, _ := remountScripts(h); home != 1 || len(*events) != 1 {
		t.Fatalf("the same failure was acted on again: mounts=%d events=%d", home, len(*events))
	}

	// A start that fails again later (the slot rebooted once more, so the home is gone)
	// asks again.
	h.ssmc.mu.Lock()
	delete(h.ssmc.fail, "VID=vol1\n")
	h.ssmc.mu.Unlock()
	h.ci.stopping = append(h.ci.stopping, failedStartTask("arn:task/after-second-boot", -2*time.Second, unmountedHomeReason))
	_ = f.sweep(ctx)
	if home, _, _ := remountScripts(h); home != 2 || len(*events) != 2 {
		t.Fatalf("a later failure was not acted on: mounts=%d events=%d", home, len(*events))
	}
}

func TestSweepReportsAFailedRemountAndBacksOff(t *testing.T) {
	ctx := context.Background()
	h, f, events := remountHarness(t)
	h.ssmc.fail = map[string]bool{"af-mount": true}
	h.ssmc.statusErr = "mount: /af-home/M-1: wrong fs type, bad option, bad superblock on /dev/nvme1n1"

	_ = f.sweep(ctx)
	if len(*events) != 1 || (*events)[0].Action != homeActionRemountFailed || !strings.Contains((*events)[0].Reason, "bad superblock") {
		t.Fatalf("events = %+v, want one failed re-mount with its reason", *events)
	}
	if role := ec2TagValue(h.ec2.instances["i-dark"].Tags, EC2TagRole); role != ec2RoleSlot {
		t.Fatalf("the slot was taken out of the pool (role %q): a re-mount never quarantines", role)
	}
	if remountState(h) != homeRemountFailed {
		t.Fatalf("failure not recorded: %q", remountTagOf(h))
	}
	// ECS keeps retrying and failing; within the back-off nothing is sent again.
	h.ci.stopping = append(h.ci.stopping, failedStartTask("arn:task/retry", -2*time.Second, unmountedHomeReason))
	_ = f.sweep(ctx)
	if home, _, _ := remountScripts(h); home != 1 || len(*events) != 1 {
		t.Fatalf("re-sent within the back-off: mounts=%d events=%d", home, len(*events))
	}
	// Past it, the next failure asks again.
	attach := aws.ToTime(h.ec2.volumes["vol-1"].Attachments[0].AttachTime).Unix()
	h.ec2.setTag("vol-1", ec2TagHomeRemount, fmt.Sprintf("%s/%s/%d",
		time.Now().Add(-homeRemountBackoff-time.Minute).UTC().Format(time.RFC3339Nano), homeRemountFailed, attach))
	_ = f.sweep(ctx)
	if home, _, _ := remountScripts(h); home != 2 {
		t.Fatalf("mounts after the back-off = %d, want 2", home)
	}
}

// A failure recorded against an earlier attachment (the home was moved, or detached and
// attached again) does not hold back the re-mount of this one.
func TestSweepRemountBackOffIsPerAttachment(t *testing.T) {
	ctx := context.Background()
	h, f, _ := remountHarness(t)
	h.ec2.setTag("vol-1", ec2TagHomeRemount, fmt.Sprintf("%s/%s/%d",
		time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano), homeRemountFailed, time.Now().Add(-5*time.Hour).Unix()))
	_ = f.sweep(ctx)
	if home, _, _ := remountScripts(h); home != 1 {
		t.Fatalf("mounts = %d, want the new attachment re-mounted", home)
	}
}

// When the EFS mounts fail the home stays unmounted, so the guard keeps every task out.
func TestSweepRemountLeavesTheHomeUnmountedWhenEFSFails(t *testing.T) {
	ctx := context.Background()
	h, f, events := remountHarness(t)
	h.ssmc.fail = map[string]bool{"mount -t efs": true}

	_ = f.sweep(ctx)
	if home, efs, _ := remountScripts(h); home != 0 || efs == "" {
		t.Fatalf("home mounts = %d (efs sent: %v), want the EFS mount tried and the home left alone", home, efs != "")
	}
	if len(*events) != 1 || (*events)[0].Action != homeActionRemountFailed {
		t.Fatalf("events = %+v", *events)
	}
}

// The slot says the home is mounted: whatever failed the task, it was not this, and nothing
// is mounted, recorded or reported as a recovery.
func TestSweepRemountDoesNothingWhenTheHomeIsMounted(t *testing.T) {
	ctx := context.Background()
	h, f, events := remountHarness(t)
	h.ssmc.fail = map[string]bool{homeMountedMarker: true}
	h.ssmc.statusErr = homeMountedMarker

	_ = f.sweep(ctx)
	if home, efs, _ := remountScripts(h); home != 0 || efs != "" || len(*events) != 0 || remountTagOf(h) != "" {
		t.Fatalf("acted on a mounted home: home=%d efs=%v events=%d tag=%q", home, efs != "", len(*events), remountTagOf(h))
	}
}

// While the re-mount waits on the slot, a Start or Stop cannot move the count: the claim lock
// is held from the re-check through the last command, so nothing is sent after a change it
// did not see (a rescue that lists the slot's commands then sees all of them).
func TestRemountHoldsTheClaimLockAcrossItsCommands(t *testing.T) {
	ctx := context.Background()
	h, f, _ := remountHarness(t)
	other := f.runtimeForVolume(h.ec2.volumes["vol-1"])
	blocked := false
	h.ssmc.onSend = func(cmd string) {
		if !strings.Contains(cmd, "mount -t efs") {
			return
		}
		bctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		_, err := other.beginStart(bctx)
		blocked = err != nil
	}
	_ = f.sweep(ctx)
	if !blocked {
		t.Fatal("a Start counted itself while the re-mount was between its EFS and home mounts")
	}
}

// Each of these is a home that must not be touched.
func TestSweepRemountLeavesOtherHomesAlone(t *testing.T) {
	ctx := context.Background()
	for name, mutate := range map[string]func(h *ec2Harness){
		"task stopped for another reason": func(h *ec2Harness) {
			h.ci.stopping = []ecstypes.Task{failedStartTask("arn:task/x", time.Minute, "Essential container in task exited")}
		},
		"another error that names the path": func(h *ec2Harness) {
			h.ci.stopping = []ecstypes.Task{failedStartTask("arn:task/x", time.Minute,
				"CannotStartContainerError: error mounting \"/af-home/M-1/dev\" to rootfs at \"/home/dev\": not a directory")}
		},
		"a newer task is running": func(h *ec2Harness) {
			h.ci.running = []ecstypes.Task{runningTask("af-ws-acme-alice", "i-dark")}
		},
		"a newer task stopped for another reason": func(h *ec2Harness) {
			h.ci.stopping = append(h.ci.stopping, failedStartTask("arn:task/newer", 10*time.Second, "OutOfMemoryError: Container killed"))
		},
		"failure from before the home was attached": func(h *ec2Harness) {
			h.ci.stopping = []ecstypes.Task{failedStartTask("arn:task/old", 3*time.Hour, unmountedHomeReason)}
		},
		"failure of another task definition": func(h *ec2Harness) {
			old := failedStartTask("arn:task/x", time.Minute, unmountedHomeReason)
			old.TaskDefinitionArn = aws.String("arn:td/alice:6")
			h.ci.stopping = []ecstypes.Task{old}
		},
		"failure on another slot": func(h *ec2Harness) {
			h.ci.stopping = []ecstypes.Task{failedStartTask("arn:task/x", time.Minute, unmountedHomeReason)}
			h.ci.stopping[0].ContainerInstanceArn = aws.String("arn:ci/i-other")
		},
		"attachment without a time": func(h *ec2Harness) {
			h.ec2.volumes["vol-1"].Attachments[0].AttachTime = nil
		},
		"workspace stopped": func(h *ec2Harness) {
			s := h.ecs.services["af-ws-acme-alice"]
			s.DesiredCount = 0
			h.ecs.services["af-ws-acme-alice"] = s
		},
		"no service": func(h *ec2Harness) {
			delete(h.ecs.services, "af-ws-acme-alice")
		},
		"another membership's path": func(h *ec2Harness) {
			h.ci.stopping = []ecstypes.Task{failedStartTask("arn:task/x", time.Minute,
				strings.ReplaceAll(unmountedHomeReason, "/af-home/M-1/", "/af-home/M-2/"))}
		},
		"slot quarantined": func(h *ec2Harness) {
			h.ec2.setInstanceTag("i-dark", EC2TagRole, ec2RoleQuarantined)
		},
		"slot carries a rescue marker": func(h *ec2Harness) {
			h.ec2.setInstanceTag("i-dark", ec2TagRescue, "wedged/begun")
		},
		"a Start is in flight": func(h *ec2Harness) {
			h.ec2.setTag("vol-1", EC2TagClaim, "i-dark")
			h.ec2.setTag("vol-1", ec2TagClaimAt, time.Now().UTC().Format(time.RFC3339))
		},
		"re-mounted after this failure": func(h *ec2Harness) {
			attach := aws.ToTime(h.ec2.volumes["vol-1"].Attachments[0].AttachTime).Unix()
			h.ec2.setTag("vol-1", ec2TagHomeRemount, fmt.Sprintf("%s/%s/%d", time.Now().UTC().Format(time.RFC3339Nano), homeRemountOK, attach))
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, f, events := remountHarness(t)
			mutate(h)
			_ = f.sweep(ctx)
			if home, efs, _ := remountScripts(h); home != 0 || efs != "" {
				t.Fatalf("re-mounted: home=%d efs=%q", home, efs)
			}
			if len(*events) != 0 {
				t.Fatalf("events = %+v", *events)
			}
		})
	}
}

// The decision is taken outside the locks; what changed while they were awaited (a Stop or
// a release, a Start, a move, another replica, a rescue, a recent failure) calls it off, and
// nothing is sent or recorded.
func TestRemountHomeRechecksUnderTheLock(t *testing.T) {
	ctx := context.Background()
	for name, mutate := range map[string]func(h *ec2Harness, want *homeRemountWant){
		"service scaled to 0": func(h *ec2Harness, _ *homeRemountWant) {
			s := h.ecs.services["af-ws-acme-alice"]
			s.DesiredCount = 0
			h.ecs.services["af-ws-acme-alice"] = s
		},
		"a Start or Stop moved the count": func(h *ec2Harness, want *homeRemountWant) { want.gen-- },
		"re-attached since": func(h *ec2Harness, want *homeRemountWant) {
			want.attachedAt = want.attachedAt.Add(-time.Hour)
		},
		"claimed since": func(h *ec2Harness, _ *homeRemountWant) {
			h.ec2.setTag("vol-1", EC2TagClaim, "i-dark")
			h.ec2.setTag("vol-1", ec2TagClaimAt, time.Now().UTC().Format(time.RFC3339))
		},
		"a re-mount of this attachment just failed": func(h *ec2Harness, want *homeRemountWant) {
			h.ec2.setTag("vol-1", ec2TagHomeRemount, fmt.Sprintf("%s/%s/%d",
				time.Now().UTC().Format(time.RFC3339Nano), homeRemountFailed, want.attachedAt.Unix()))
		},
		"a rescue took the slot": func(h *ec2Harness, _ *homeRemountWant) {
			h.ec2.setInstanceTag("i-dark", ec2TagRescue, "wedged/begun")
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, f, _ := remountHarness(t)
			rt := f.runtimeForVolume(h.ec2.volumes["vol-1"])
			gen, err := rt.startGenNow(ctx)
			if err != nil {
				t.Fatal(err)
			}
			want := homeRemountWant{gen: gen, attachedAt: aws.ToTime(h.ec2.volumes["vol-1"].Attachments[0].AttachTime)}
			mutate(h, &want)
			before := remountTagOf(h)
			cmds, err := rt.remountCommands(ctx, "arn:td/alice:7", h.ec2.volumes["vol-1"])
			if err != nil {
				t.Fatal(err)
			}
			sent, err := rt.remountHome(ctx, ec2Placement{volumeID: "vol-1", instanceID: "i-dark"}, cmds, want)
			if sent || !errors.Is(err, errRemountNotWanted) {
				t.Fatalf("sent=%v err=%v, want it called off", sent, err)
			}
			if len(h.ssmc.commands) != 0 {
				t.Fatalf("commands sent: %q", h.ssmc.commands)
			}
			if remountTagOf(h) != before {
				t.Fatalf("a call-off was recorded: %q", remountTagOf(h))
			}
		})
	}
}

// A pass whose time is nearly gone starts no re-mount and records nothing.
func TestSweepUnmountedHomesStopsWhenThePassIsOutOfTime(t *testing.T) {
	h, f, events := remountHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), homeRemountBudget-time.Second)
	defer cancel()
	f.sweepUnmountedHomes(ctx, []ec2types.Volume{*h.ec2.volumes["vol-1"]})
	if home, efs, _ := remountScripts(h); home != 0 || efs != "" || len(*events) != 0 || remountTagOf(h) != "" {
		t.Fatalf("acted with too little time left: home=%d efs=%v events=%d tag=%q", home, efs != "", len(*events), remountTagOf(h))
	}
}

// A re-mount whose SSM command never ends still records its failure, on a context of its
// own, so the back-off holds and the next pass does not spend its budget on the same slot.
func TestRemountRecordsAFailureWhenItsTimeRunsOut(t *testing.T) {
	h, f, events := remountHarness(t)
	h.ssmc.status = func(cmd string) string {
		if strings.HasPrefix(cmd, "af-mount ") {
			return "InProgress"
		}
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	rt := f.runtimeForVolume(h.ec2.volumes["vol-1"])
	// The mount left running keeps the home's locks until it is seen ending (slotCommandBounds):
	// end it, and wait for the locks, so no later test of this workspace waits them out.
	t.Cleanup(func() {
		h.ssmc.mu.Lock()
		h.ssmc.status = nil
		h.ssmc.mu.Unlock()
		for _, which := range []string{homeLockMount, homeLockClaim} {
			lctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			_, unlock, err := rt.lockHome(lctx, which)
			cancel()
			if err != nil {
				t.Errorf("the %s lock was not given back: %v", which, err)
				continue
			}
			unlock()
		}
	})
	gen, _ := rt.startGenNow(ctx)
	cmds, err := rt.remountCommands(ctx, "arn:td/alice:7", h.ec2.volumes["vol-1"])
	if err != nil {
		t.Fatal(err)
	}
	sent, err := rt.remountHome(ctx, ec2Placement{volumeID: "vol-1", instanceID: "i-dark"}, cmds, homeRemountWant{
		gen: gen, attachedAt: aws.ToTime(h.ec2.volumes["vol-1"].Attachments[0].AttachTime)})
	if !sent || err == nil {
		t.Fatalf("sent=%v err=%v, want a failed attempt", sent, err)
	}
	if remountState(h) != homeRemountFailed {
		t.Fatalf("the failure was not recorded: %q", remountTagOf(h))
	}
	// The af-mount may still run: the mount lock stays until it is seen ending, so a release
	// cannot umount and detach under it. The claim lock carries no command and goes at once.
	lctx, lcancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	if _, unlock, err := rt.lockHome(lctx, homeLockMount); err == nil {
		unlock()
		t.Error("the mount lock was given up while the home's mount command may still run")
	}
	lcancel()
	lctx, lcancel = context.WithTimeout(context.Background(), 2*time.Second)
	if _, unlock, err := rt.lockHome(lctx, homeLockClaim); err != nil {
		t.Errorf("the claim lock was kept past the re-mount: %v", err)
	} else {
		unlock()
	}
	lcancel()
	// The real API refuses a call on a context that has ended: the record must carry a
	// deadline of its own, past the attempt's.
	attemptEnd, _ := ctx.Deadline()
	h.ec2.mu.Lock()
	recordEnd := h.ec2.createTagsDeadline[ec2TagHomeRemount]
	h.ec2.mu.Unlock()
	if !recordEnd.After(attemptEnd) {
		t.Fatalf("the record was written on the attempt's context (deadline %v, attempt's %v)", recordEnd, attemptEnd)
	}
	_ = events
}

// Right after the boot the slot's SSM agent may not be registered yet, and SendCommand
// refuses: nothing reached the slot, so nothing is recorded or reported, and the next pass
// acts on the same failure.
func TestSweepRemountRetriesAFailureWhoseCheckWasNeverSent(t *testing.T) {
	h, f, events := remountHarness(t)
	refusing := true
	h.ssmc.refuse = func(string) bool { return refusing }
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f.sleep = func(c context.Context, _ time.Duration) error {
		cancel() // one refused send is enough to see it
		return c.Err()
	}
	rt := f.runtimeForVolume(h.ec2.volumes["vol-1"])
	rt.sleep = f.sleep
	gen, _ := rt.startGenNow(context.Background())
	cmds, err := rt.remountCommands(context.Background(), "arn:td/alice:7", h.ec2.volumes["vol-1"])
	if err != nil {
		t.Fatal(err)
	}
	sent, err := rt.remountHome(ctx, ec2Placement{volumeID: "vol-1", instanceID: "i-dark"}, cmds, homeRemountWant{
		gen: gen, attachedAt: aws.ToTime(h.ec2.volumes["vol-1"].Attachments[0].AttachTime)})
	if sent || !errors.Is(err, errSlotCommandNotSent) {
		t.Fatalf("sent=%v err=%v, want a check that never reached the slot", sent, err)
	}
	if remountTagOf(h) != "" || len(*events) != 0 {
		t.Fatalf("an attempt that sent nothing was recorded: tag=%q events=%+v", remountTagOf(h), *events)
	}
	refusing = false
	f.sleep = h.rt.sleep
	_ = f.sweep(context.Background())
	if home, _, _ := remountScripts(h); home != 1 || len(*events) != 1 {
		t.Fatalf("the same failure was not acted on once SSM answered: mounts=%d events=%d", home, len(*events))
	}
}

// The candidates are taken in this process's own order, whatever order the API answers in.
func TestSweepUnmountedHomesTakesSlotsInItsOwnOrder(t *testing.T) {
	for _, first := range []string{"i-b", "i-dark"} {
		t.Run(first, func(t *testing.T) {
			h, f, _ := remountHarness(t)
			h.ec2.addSlot("i-b", "ap-northeast-1a", "m7i.large", true, false).LaunchTime = aws.Time(time.Now().Add(-2 * time.Hour))
			h.ec2.addHomeVolume("vol-2", "M-2", "af-ws-acme-bob", "ap-northeast-1a")
			h.ec2.attach("vol-2", "i-b", time.Now().Add(-2*time.Hour))
			h.ci.registered["i-b"] = true
			h.ecs.services["af-ws-acme-bob"] = ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 1, TaskDefinition: aws.String("arn:td/bob:3")}
			h.ecs.taskDefs["arn:td/bob:3"] = &ecstypes.TaskDefinition{}
			bob := failedStartTask("arn:task/bob", time.Minute, strings.ReplaceAll(unmountedHomeReason, "M-1", "M-2"))
			bob.Group = aws.String("service:af-ws-acme-bob")
			bob.ContainerInstanceArn = aws.String("arn:ci/i-b")
			bob.TaskDefinitionArn = aws.String("arn:td/bob:3")
			h.ci.stopping = append(h.ci.stopping, bob)
			old := remountShuffle
			t.Cleanup(func() { remountShuffle = old })
			remountShuffle = func(ids []string) {
				sort.Slice(ids, func(i, j int) bool { return (ids[i] == first) && ids[j] != first })
			}
			_ = f.sweep(context.Background())
			h.ssmc.mu.Lock()
			defer h.ssmc.mu.Unlock()
			var mounts []string
			for _, c := range h.ssmc.commands {
				if strings.HasPrefix(c, "af-mount ") {
					mounts = append(mounts, c)
				}
			}
			want := map[string]string{"i-b": "af-mount vol-2 /af-home/M-2 --mkfs", "i-dark": "af-mount vol-1 /af-home/M-1 --mkfs"}[first]
			if len(mounts) != 2 || mounts[0] != want {
				t.Fatalf("mounts = %q, want %q first", mounts, want)
			}
		})
	}
}

// Something else is mounted live at the home's path (a hand's mount, another volume): it is
// not touched, and the attempt is reported as failed, never as a recovery.
func TestSweepRemountLeavesAForeignMountAlone(t *testing.T) {
	h, f, events := remountHarness(t)
	h.ssmc.fail = map[string]bool{"VID=vol1\n": true}
	h.ssmc.statusErr = homeForeignMarker + ": /af-home/M-1 has tmpfs on 0:50"
	_ = f.sweep(context.Background())
	if home, efs, _ := remountScripts(h); home != 0 || efs != "" {
		t.Fatalf("wrote into a foreign mount: home=%d efs=%v", home, efs != "")
	}
	if len(*events) != 1 || (*events)[0].Action != homeActionRemountFailed || !strings.Contains((*events)[0].Reason, homeForeignMarker) {
		t.Fatalf("events = %+v, want one failure naming the foreign mount", *events)
	}
	if remountState(h) != homeRemountFailed {
		t.Fatalf("tag = %q", remountTagOf(h))
	}
}

// af-mount's success is not taken on its word: the check runs again, and a home not found
// mounted is a failure.
func TestSweepRemountConfirmsTheMount(t *testing.T) {
	h, f, events := remountHarness(t)
	h.ssmc.onSend = nil // af-mount "succeeds" and nothing is mounted
	_ = f.sweep(context.Background())
	if home, _, _ := remountScripts(h); home != 1 {
		t.Fatalf("home mounts = %d", home)
	}
	if len(*events) != 1 || (*events)[0].Action != homeActionRemountFailed || !strings.Contains((*events)[0].Reason, "not mounted") {
		t.Fatalf("events = %+v, want a failure: the home was not found mounted", *events)
	}
}

// A claim lock that lapsed before the first send stops it, and the attempt reads as never
// sent: nothing recorded, nothing reported.
func TestRemountWhoseClaimLapsedBeforeTheCheckIsNotSent(t *testing.T) {
	h, f, events := remountHarness(t)
	old := remountLockedHook
	t.Cleanup(func() { remountLockedHook = old })
	remountLockedHook = func(_, claim *homeLockGuard) { claim.markLost() }
	ctx := context.Background()
	rt := f.runtimeForVolume(h.ec2.volumes["vol-1"])
	gen, _ := rt.startGenNow(ctx)
	cmds, err := rt.remountCommands(ctx, "arn:td/alice:7", h.ec2.volumes["vol-1"])
	if err != nil {
		t.Fatal(err)
	}
	sent, err := rt.remountHome(ctx, ec2Placement{volumeID: "vol-1", instanceID: "i-dark"}, cmds, homeRemountWant{
		gen: gen, attachedAt: aws.ToTime(h.ec2.volumes["vol-1"].Attachments[0].AttachTime)})
	if sent || !errors.Is(err, errSlotCommandNotSent) || !errors.Is(err, errHomeLockLost) {
		t.Fatalf("sent=%v err=%v, want not sent, naming the lost lock", sent, err)
	}
	if len(h.ssmc.commands) != 0 || remountTagOf(h) != "" || len(*events) != 0 {
		t.Fatalf("commands=%q tag=%q events=%+v", h.ssmc.commands, remountTagOf(h), *events)
	}
}
