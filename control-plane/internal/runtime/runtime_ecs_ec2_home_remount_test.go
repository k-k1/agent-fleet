package runtime

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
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
	var events []SlotWedged
	f.onSlotWedged = func(_ context.Context, ev SlotWedged) { events = append(events, ev) }
	return h, f, &events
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

func remountScripts(h *ec2Harness) (home int, efs string) {
	h.ssmc.mu.Lock()
	defer h.ssmc.mu.Unlock()
	for i, c := range h.ssmc.commands {
		if c == "af-mount vol-1 /af-home/M-1 --mkfs" {
			home++
		}
		if strings.Contains(h.ssmc.scripts[i], "mount -t efs") {
			efs = h.ssmc.scripts[i]
		}
	}
	return home, efs
}

func TestSweepRemountsAHomeLeftUnmountedByAReboot(t *testing.T) {
	ctx := context.Background()
	h, f, events := remountHarness(t)

	_ = f.sweep(ctx)
	home, efs := remountScripts(h)
	if home != 1 {
		t.Fatalf("home mounts = %d, want 1; commands %q", home, h.ssmc.commands)
	}
	for _, want := range []string{"mnt fsap-claude " + ec2EFSMountBase + "/M-1/fsap-claude", "mnt fsap-keep " + ec2EFSMountBase + "/M-1/fsap-keep"} {
		if !strings.Contains(efs, want) {
			t.Fatalf("EFS script lacks %q:\n%s", want, efs)
		}
	}
	if len(*events) != 1 {
		t.Fatalf("events = %+v, want one", *events)
	}
	ev := (*events)[0]
	if ev.Action != homeActionRemounted || ev.Signal != homeSignalNotMounted || ev.Slot != "i-dark" ||
		ev.Volume != "vol-1" || ev.Workspace != "af-ws-acme-alice" || ev.MembershipID != "M-1" {
		t.Fatalf("event = %+v", ev)
	}

	// The same failure, read again on the next pass, asks for nothing more.
	_ = f.sweep(ctx)
	if home, _ := remountScripts(h); home != 1 || len(*events) != 1 {
		t.Fatalf("second pass re-mounted again: mounts=%d events=%d", home, len(*events))
	}

	// A start that fails again after the re-mount (the slot rebooted once more) asks again.
	h.ci.stopping = append(h.ci.stopping, failedStartTask("arn:task/after-second-boot", -time.Second, unmountedHomeReason))
	_ = f.sweep(ctx)
	if home, _ := remountScripts(h); home != 2 || len(*events) != 2 {
		t.Fatalf("a later failure was not acted on: mounts=%d events=%d", home, len(*events))
	}
}

func TestSweepReportsAFailedRemount(t *testing.T) {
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
	_ = f.sweep(ctx)
	if len(*events) != 1 {
		t.Fatalf("a failed re-mount was reported again for the same failure: %+v", *events)
	}
}

// Each of these is a home that must not be touched.
func TestSweepRemountLeavesOtherHomesAlone(t *testing.T) {
	ctx := context.Background()
	for name, mutate := range map[string]func(h *ec2Harness){
		"task stopped for another reason": func(h *ec2Harness) {
			h.ci.stopping = []ecstypes.Task{failedStartTask("arn:task/x", time.Minute, "Essential container in task exited")}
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
		"a Start is in flight": func(h *ec2Harness) {
			h.ec2.setTag("vol-1", EC2TagClaim, "i-dark")
			h.ec2.setTag("vol-1", ec2TagClaimAt, time.Now().UTC().Format(time.RFC3339))
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, f, events := remountHarness(t)
			mutate(h)
			_ = f.sweep(ctx)
			if home, efs := remountScripts(h); home != 0 || efs != "" {
				t.Fatalf("re-mounted: home=%d efs=%q", home, efs)
			}
			if len(*events) != 0 {
				t.Fatalf("events = %+v", *events)
			}
		})
	}
}
