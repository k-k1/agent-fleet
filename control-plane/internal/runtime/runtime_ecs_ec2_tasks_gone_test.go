package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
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
			// Listed, and then MISSING without a task, the way ECS answers.
			tasks := h.ci.stopping
			h.ci.taskFailures = []ecstypes.Failure{{Arn: aws.String("arn:task/old"), Reason: aws.String("MISSING")}}
			h.ci.onList = func() { h.ci.stopping = tasks }
			h.ci.onDescribeTasks = func() { h.ci.stopping = nil }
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
	t.Run("the slot is stopped and the service still counts its task", func(t *testing.T) {
		h := drainingHarness(t, "RUNNING")
		h.ec2.addSlot("i-slot", "ap-northeast-1a", "m7i.large", false, false)
		h.ec2.attach("vol-1", "i-slot", time.Now())
		h.ecs.services["af-ws-acme-alice"] = ecstypes.Service{Status: aws.String("ACTIVE"), RunningCount: 1}
		if err := h.rt.releaseSlot(context.Background()); err != nil {
			t.Fatal(err)
		}
		wantReleased(t, h)
	})
	t.Run("the task is DELETED", func(t *testing.T) {
		h := drainingHarness(t, "DELETED")
		if err := h.rt.releaseSlot(context.Background()); err != nil {
			t.Fatal(err)
		}
		wantReleased(t, h)
	})
	t.Run("a stopped task is in both listings", func(t *testing.T) {
		h := drainingHarness(t, "STOPPED")
		h.ci.stopping[0].Group = aws.String("service:af-ws-acme-alice")
		h.ci.running = h.ci.stopping
		if err := h.rt.releaseSlot(withTasksGonePolls(context.Background(), 1)); err != nil {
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

// Who waits decides how long: a request's thread and the sweeper cannot take five minutes.
func TestECSEC2ReleaseWaitIsBoundedByItsCaller(t *testing.T) {
	for name, tc := range map[string]struct {
		ctx  context.Context
		want int
	}{
		"background": {context.Background(), tasksGonePolls},
		"one look":   {withTasksGonePolls(context.Background(), tasksGoneOneLook), 1},
	} {
		t.Run(name, func(t *testing.T) {
			h := drainingHarness(t, "STOPPING")
			sleeps := 0
			h.rt.sleep = func(context.Context, time.Duration) error { sleeps++; return nil }
			if err := h.rt.releaseSlot(tc.ctx); !errors.Is(err, errTasksNotGone) {
				t.Fatalf("err = %v, want errTasksNotGone", err)
			}
			if sleeps != tc.want-1 {
				t.Fatalf("waited %d times, want %d", sleeps, tc.want-1)
			}
			wantHomeUntouched(t, h)
		})
	}
}

// asBob is another member's runtime in the same pool, the one that needs a slot.
func asBob(h *ec2Harness) *ecsEC2Runtime {
	bob, base := *h.rt, *h.rt.base
	base.name, base.membershipID = "af-ws-acme-bob", "M-2"
	bob.base = &base
	return &bob
}

func markDormant(h *ec2Harness, volumeID string, d time.Duration) {
	v := h.ec2.volumes[volumeID]
	v.Tags = append(v.Tags, ec2types.Tag{Key: aws.String(EC2TagIdleSince), Value: aws.String(time.Now().Add(-d).UTC().Format(time.RFC3339))})
}

// An eviction runs on the request's thread: it does not wait, and it is not stuck behind the
// longest dormant home when that one's task has not finished stopping.
func TestECSEC2EvictionSkipsAStoppingVictim(t *testing.T) {
	h := drainingHarness(t, "STOPPING")
	markDormant(h, "vol-1", 2*time.Hour)
	h.ci.stopping[0].Group = aws.String("service:af-ws-acme-alice")
	h.rt.sleep = func(context.Context, time.Duration) error {
		t.Error("the eviction waited on the request's thread")
		return nil
	}
	if _, _, err := asBob(h).evictLongestIdle(context.Background(), ""); !errors.Is(err, errTasksNotGone) {
		t.Fatalf("err = %v, want errTasksNotGone", err)
	}
	wantHomeUntouched(t, h)

	h.rt.sleep = func(context.Context, time.Duration) error { return nil }
	h.ec2.addHomeVolume("vol-3", "M-3", "af-ws-acme-carol", "ap-northeast-1a")
	h.ec2.addSlot("i-carol", "ap-northeast-1a", "m7i.large", true, false)
	h.ec2.attach("vol-3", "i-carol", time.Now())
	markDormant(h, "vol-3", time.Hour)
	got, _, err := asBob(h).evictLongestIdle(context.Background(), "")
	if err != nil || got != "i-carol" {
		t.Fatalf("evicted %q, %v; want the next dormant slot", got, err)
	}
	if callIndex(h, "DetachVolume vol-1") >= 0 {
		t.Fatalf("the stopping home was detached: %q", h.ec2.calls)
	}
}

// A wipe whose Start was overtaken during the wait must not run: the newer one owns the home.
func TestECSEC2WipeStopsWhenItsStartWasOvertaken(t *testing.T) {
	h := drainingHarness(t, "STOPPING")
	gen, err := h.rt.beginStart(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	h.rt.sleep = func(context.Context, time.Duration) error {
		if _, err := h.rt.beginStart(context.Background()); err != nil {
			t.Error(err)
		}
		h.ci.stopping[0].LastStatus = aws.String("STOPPED")
		return nil
	}
	err = h.rt.wipeMountedHome(context.Background(), ec2Placement{volumeID: "vol-1", instanceID: "i-slot", wipe: HomeWipeRepos, gen: gen})
	if !errors.Is(err, errStartSuperseded) {
		t.Fatalf("err = %v, want errStartSuperseded", err)
	}
	if i := callIndex(h, "SSM"); i >= 0 {
		t.Fatalf("the wipe ran: %q", h.ec2.calls)
	}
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
	root := map[string]string{"nvme0n1": other, "nvme0n1p1": "partition", "zram0": ""}
	with := func(name, serial string) map[string]string {
		m := map[string]string{name: serial}
		for k, v := range root {
			m[k] = v
		}
		return m
	}
	for name, tc := range map[string]struct {
		xfs   []string          // /sys/fs/xfs entries
		disks map[string]string // /sys/class/block entries and their serials ("partition": one)
		setup string            // sh run in the world first
		sleep string            // what the sleep shim does
		ok    bool
	}{
		"gone":                   {[]string{"nvme0n1p1", "stats"}, with("nvme2n1", home), "", "exit 1", true},
		"another volume is live": {[]string{"nvme1n1"}, with("nvme2n1", home), "", "exit 1", true},
		"still in a container":   {[]string{"nvme2n1"}, with("nvme2n1", home), "", "exit 0", false},
		"its partition is live":  {[]string{"nvme2n1p1"}, with("nvme2n1", home), "", "exit 0", false},
		"let go while waiting":   {[]string{"nvme2n1"}, with("nvme2n1", home), "", `rm -f "$FAKE/xfs/nvme2n1"`, true},
		"not on this box":        {[]string{"nvme0n1p1"}, root, "", "exit 1", true},
		"its serial is empty":    {nil, with("nvme2n1", ""), "", "exit 1", false},
		"no serial can be read":  {nil, with("nvme2n1", home), `touch "$FAKE/lsblk-fails"`, "exit 1", false},
		"an unrelated serial is empty": {nil, map[string]string{"nvme0n1": "", "nvme2n1": home},
			"", "exit 1", true},
		"no sysfs for XFS": {nil, with("nvme2n1", home), `rmdir "$FAKE/xfs"`, "exit 1", false},
		"the umount fails": {nil, with("nvme2n1", home), `touch "$FAKE/af-umount-fails"`, "exit 1", false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSlotScriptWorld(t)
			w.device("259:0")
			w.device("259:2")
			w.mounts(miRoot, miHomeLive)
			w.mkdir("xfs")
			for _, n := range tc.xfs {
				w.write(filepath.Join("xfs", n), "")
			}
			for n, serial := range tc.disks {
				w.mkdir(filepath.Join("block", n))
				if serial == "partition" {
					w.write(filepath.Join("block", n, "partition"), "1")
					serial = ""
				}
				w.write("serial-"+n, serial+"\n")
			}
			w.shim("sleep", tc.sleep)
			if tc.setup != "" {
				w.run(tc.setup)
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

func (w *slotScriptWorld) mkdir(name string) {
	w.t.Helper()
	if err := os.MkdirAll(filepath.Join(w.dir, name), 0o755); err != nil {
		w.t.Fatal(err)
	}
}

func (w *slotScriptWorld) shim(name, body string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.dir, "bin", name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		w.t.Fatal(err)
	}
}

func TestGuardedWipeScriptWaitsForTheContainer(t *testing.T) {
	const (
		service   = "91 90 259:2 / /af-home/M-1 rw,noatime master:21 - xfs /dev/nvme2n1 rw,nouuid"
		container = "71 70 259:2 /dev /home/dev rw,noatime - xfs /dev/nvme2n1 rw,nouuid"
		escaped   = "71 70 259:2 /a\\040b /home/dev rw,noatime - xfs /dev/nvme2n1 rw,nouuid"
		neighbour = "71 70 259:7 /dev /home/dev rw,noatime - xfs /dev/nvme3n1 rw,nouuid"
	)
	for name, tc := range map[string]struct {
		self, other string
		setup       string // sh run in the world first
		sleep       string
		ok          bool
	}{
		"no container":           {miHomeLive, service, "", "exit 1", true},
		"another home's":         {miHomeLive, neighbour, "", "exit 1", true},
		"a container uses it":    {miHomeLive, container, "", "exit 0", false},
		"with an escaped path":   {miHomeLive, escaped, "", "exit 0", false},
		"it exits while waiting": {miHomeLive, container, "", `rm -rf "$FAKE/proc/42"`, true},
		"unreadable mounts":      {miHomeLive, service, `rm "$FAKE/proc/42/mountinfo"`, "exit 0", false},
		"nothing readable":       {miHomeLive, service, `rm "$FAKE/proc/42/mountinfo" "$FAKE/proc/42/status"`, "exit 0", false},
		"a zombie's mounts":      {miHomeLive, service, `rm "$FAKE/proc/42/mountinfo"; echo "State:	Z (zombie)" > "$FAKE/proc/42/status"`, "exit 1", true},
		"awk fails": {miHomeLive, service,
			`printf '#!/bin/sh\ncase "$*" in *base=*) exit 2 ;; esac\nexec /usr/bin/awk "$@"\n' > "$FAKE/bin/awk"; chmod +x "$FAKE/bin/awk"`, "exit 0", false},
		"the home has no device": {miRoot, service, "", "exit 1", false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSlotScriptWorld(t)
			for pid, line := range map[string]string{"self": tc.self, "1": tc.self, "42": tc.other} {
				w.mkdir(filepath.Join("proc", pid))
				w.write(filepath.Join("proc", pid, "status"), "Name:\tx\nState:\tS (sleeping)\n")
				w.write(filepath.Join("proc", pid, "mountinfo"), miRoot+"\n"+line+"\n")
			}
			w.shim("mountpoint", "exit 0")
			w.shim("sleep", tc.sleep)
			if tc.setup != "" {
				w.run(tc.setup)
			}
			w.shim("wipe", `echo wiped >> "$FAKE/calls"`)
			calls, ok := w.run(guardedWipeCommand("/af-home/M-1", filepath.Join(w.dir, "proc"), "wipe"))
			if wiped := equalCalls(calls, "wiped"); ok != tc.ok || wiped != tc.ok {
				t.Fatalf("ok=%v calls=%q, want ok and wiped = %v", ok, calls, tc.ok)
			}
		})
	}
}

// The ECS listing can miss a stopping task, so the wedged release asks the slot too.
func TestWedgedReleaseChecksTheSlotBeforeTheDetach(t *testing.T) {
	w := newRelWorld(t, false)
	w.h.ssmc.fail["VOL=vol1 "] = true
	w.arm()
	w.sweep()
	if !w.attached() || w.calls("DetachVolume") != 0 {
		t.Fatalf("detached a home that is still live on the slot: %v", w.h.ec2.calls)
	}
	if m, ok := parseRescueMarker(w.marker()); !ok || m.BlockedSince.IsZero() {
		t.Fatalf("marker %q, want blocked", w.marker())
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
