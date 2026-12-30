package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// drainingHarness is a workspace just after a Stop: the service counts nothing, and the task
// is still in the given state on the slot that holds the home.
func drainingHarness(t *testing.T, lastStatus string) *ec2Harness {
	t.Helper()
	h := newEC2Harness(t)
	h.ec2.addHomeVolume("vol-1", "M-1", "af-ws-acme-alice", "ap-northeast-1a")
	h.ec2.addSlot("i-slot", "ap-northeast-1a", "m7i.large", true, false)
	h.ec2.attach("vol-1", "i-slot", time.Now())
	h.ci.registered["i-slot"] = true
	h.ecs.services["af-ws-acme-alice"] = ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 0}
	h.ci.stopping = []ecstypes.Task{{
		TaskArn:              aws.String("arn:task/old"),
		LastStatus:           aws.String(lastStatus),
		DesiredStatus:        aws.String("STOPPED"),
		ContainerInstanceArn: aws.String("arn:ci/i-slot"),
	}}
	return h
}

func wantHomeUntouched(t *testing.T, h *ec2Harness) {
	t.Helper()
	if u, d := callIndex(h, "SSM af-umount"), callIndex(h, "DetachVolume"); u >= 0 || d >= 0 {
		t.Fatalf("the home was taken from a running container: %q", h.ec2.calls)
	}
}

func wantReleased(t *testing.T, h *ec2Harness) {
	t.Helper()
	if d := callIndex(h, "DetachVolume"); d < 0 {
		t.Fatalf("the home was not detached: %q", h.ec2.calls)
	}
}

// The service's counts are 0 as soon as the task is asked to stop, in every one of these.
func TestECSEC2ReleaseWaitsForTheTaskToBeStopped(t *testing.T) {
	for _, last := range []string{"RUNNING", "DEACTIVATING", "STOPPING", "DEPROVISIONING"} {
		t.Run(last, func(t *testing.T) {
			h := drainingHarness(t, last)
			polls := 0
			h.rt.sleep = func(context.Context, time.Duration) error {
				if polls++; polls == 3 {
					h.ci.stopping[0].LastStatus = aws.String("STOPPED")
				} else if polls < 3 {
					wantHomeUntouched(t, h)
				}
				return nil
			}
			if err := h.rt.releaseSlot(context.Background()); err != nil {
				t.Fatal(err)
			}
			if polls < 3 {
				t.Fatalf("released after %d polls, while the task was %s", polls, last)
			}
			wantReleased(t, h)
		})
	}
}

func TestECSEC2ReleaseRefusesWhileATaskMayHoldTheHome(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*ec2Harness)
		want   string
	}{
		"never stops": {func(*ec2Harness) {}, "arn:task/old is STOPPING"},
		"the task cannot be described": {func(h *ec2Harness) {
			h.ci.taskFailures = []ecstypes.Failure{{Arn: aws.String("arn:task/old"), Reason: aws.String("MISSING")}}
		}, "could not be read"},
		"the tasks cannot be listed": {func(h *ec2Harness) {
			h.rt.ci = struct{ ecsContainerInstanceAPI }{h.ci}
		}, "cannot be listed"},
		"its container instance is unknown": {func(h *ec2Harness) {
			h.ci.missing = map[string]bool{"i-slot": true}
		}, "arn:task/old is STOPPING"},
		"the service is deleted": {func(h *ec2Harness) {
			delete(h.ecs.services, "af-ws-acme-alice")
		}, "arn:task/old is STOPPING"},
		"started again": {func(h *ec2Harness) {
			h.ecs.services["af-ws-acme-alice"] = ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 1}
		}, "at desired 1"},
		"on a later page": {func(h *ec2Harness) {
			done := h.ci.stopping[0]
			done.TaskArn, done.LastStatus = aws.String("arn:task/done"), aws.String("STOPPED")
			h.ci.stopping = []ecstypes.Task{done, h.ci.stopping[0]}
			h.ci.taskPageSize = 1
		}, "arn:task/old is STOPPING"},
	} {
		t.Run(name, func(t *testing.T) {
			h := drainingHarness(t, "STOPPING")
			tc.change(h)
			err := h.rt.releaseSlot(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			wantHomeUntouched(t, h)
		})
	}
}

// A task that never reports its stop must not pin a slot where it cannot be running.
func TestECSEC2ReleaseIsNotPinnedByATaskThatCannotHoldTheHome(t *testing.T) {
	t.Run("the slot is stopped", func(t *testing.T) {
		h := drainingHarness(t, "STOPPING")
		h.ec2.addSlot("i-slot", "ap-northeast-1a", "m7i.large", false, false)
		h.ec2.attach("vol-1", "i-slot", time.Now())
		if err := h.rt.releaseSlot(context.Background()); err != nil {
			t.Fatal(err)
		}
		wantReleased(t, h)
	})
	t.Run("the task is on another slot", func(t *testing.T) {
		h := drainingHarness(t, "STOPPING")
		h.ci.stopping[0].ContainerInstanceArn = aws.String("arn:ci/i-lost")
		if err := h.rt.releaseSlot(context.Background()); err != nil {
			t.Fatal(err)
		}
		wantReleased(t, h)
	})
}

// A wipe that ran beside the old container would delete files it is still writing.
func TestECSEC2WipeWaitsForTheTaskToBeStopped(t *testing.T) {
	h := drainingHarness(t, "STOPPING")
	err := h.rt.wipeMountedHome(context.Background(), ec2Placement{volumeID: "vol-1", instanceID: "i-slot", wipe: HomeWipeRepos})
	if err == nil || !strings.Contains(err.Error(), "wait for the old task") {
		t.Fatalf("err = %v, want the wait's", err)
	}
	if i := callIndex(h, "SSM"); i >= 0 {
		t.Fatalf("the wipe ran: %q", h.ec2.calls)
	}
}

func TestHomeReleaseScriptWaitsForOtherMountNamespaces(t *testing.T) {
	const home, other = "vol0abc", "vol0def"
	for name, tc := range map[string]struct {
		xfs, block []string          // /sys/fs/xfs and /sys/class/block entries
		serials    map[string]string // by device name
		flag       string
		sleep      string // what the sleep shim does
		ok         bool
	}{
		"gone": {[]string{"nvme0n1p1", "stats"}, []string{"nvme0n1p1", "nvme2n1"},
			map[string]string{"nvme0n1p1": "", "nvme2n1": home}, "", "exit 1", true},
		"another volume is live": {[]string{"nvme1n1"}, []string{"nvme1n1", "nvme2n1"},
			map[string]string{"nvme1n1": other, "nvme2n1": home}, "", "exit 1", true},
		"still in a container": {[]string{"nvme2n1"}, []string{"nvme2n1"},
			map[string]string{"nvme2n1": home}, "", "exit 0", false},
		"let go while waiting": {[]string{"nvme2n1"}, []string{"nvme2n1"},
			map[string]string{"nvme2n1": home}, "", `rm -f "$FAKE/xfs/nvme2n1"`, true},
		"a dead mount of a lost device": {[]string{"nvme2n1"}, nil, nil, "", "exit 1", true},
		"the serial cannot be read": {[]string{"nvme2n1"}, []string{"nvme2n1"},
			map[string]string{"nvme2n1": home}, "lsblk-fails", "exit 0", false},
		"the umount fails": {nil, nil, nil, "af-umount-fails", "exit 1", false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSlotScriptWorld(t)
			w.device("259:0")
			w.device("259:2")
			w.mounts(miRoot, miHomeLive)
			for dir, names := range map[string][]string{"xfs": tc.xfs, "block": tc.block} {
				if err := os.Mkdir(filepath.Join(w.dir, dir), 0o755); err != nil {
					t.Fatal(err)
				}
				for _, n := range names {
					w.write(filepath.Join(dir, n), "")
				}
			}
			for n, s := range tc.serials {
				w.write("serial-"+n, s+"\n")
			}
			if tc.flag != "" {
				w.write(tc.flag, "")
			}
			if err := os.WriteFile(filepath.Join(w.dir, "bin", "sleep"), []byte("#!/bin/sh\n"+tc.sleep+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			calls, ok := w.run(homeReleaseCommand("vol-0abc", "/af-home/M-1",
				filepath.Join(w.dir, "mountinfo"), filepath.Join(w.dir, "sysblock"),
				filepath.Join(w.dir, "xfs"), filepath.Join(w.dir, "block")))
			if ok != tc.ok || !equalCalls(calls, "af-umount /af-home/M-1") {
				t.Fatalf("ok=%v calls=%q, want ok=%v after one af-umount", ok, calls, tc.ok)
			}
		})
	}
}

// The release sends the check, not the bare umount, and a failed one stops the detach.
func TestECSEC2ReleaseChecksTheWholeSlotBeforeTheDetach(t *testing.T) {
	h := drainingHarness(t, "STOPPED")
	h.ssmc.fail["af-umount"] = true
	if err := h.rt.releaseSlot(context.Background()); err == nil {
		t.Fatal("the release went on after a failed umount")
	}
	if callIndex(h, "DetachVolume") >= 0 {
		t.Fatalf("detached after a failed umount: %q", h.ec2.calls)
	}
	want := homeReleaseCommand("vol-1", "/af-home/M-1", slotMountInfo, slotSysBlock, slotXFSStats, slotBlockDir)
	if len(h.ssmc.scripts) == 0 || h.ssmc.scripts[0] != want {
		t.Fatalf("sent %q, want the umount with the live-home check", h.ssmc.scripts)
	}
}
