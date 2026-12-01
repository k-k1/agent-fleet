package runtime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// --- the slot scripts, run for real against a fake /proc and /sys ---

// slotScriptWorld is a directory standing in for one slot: a mountinfo file, a
// /sys/dev/block with the devices that exist, and shims for the commands the scripts call.
// The shims log every call and do to mountinfo what the real command would.
type slotScriptWorld struct {
	t   *testing.T
	dir string
}

const slotShimPrelude = `#!/bin/sh
MI="$FAKE/mountinfo"
echo "$(basename "$0") $*" >> "$FAKE/calls"
drop_top() { awk -v m="$1" '{ l[NR] = $0; if ($5 == m) last = NR } END { for (i = 1; i <= NR; i++) if (i != last) print l[i] }' "$MI" > "$MI.new" && mv "$MI.new" "$MI"; }
`

func newSlotScriptWorld(t *testing.T) *slotScriptWorld {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	w := &slotScriptWorld{t: t, dir: t.TempDir()}
	for _, d := range []string{"bin", "sysblock"} {
		if err := os.Mkdir(filepath.Join(w.dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w.write("mountinfo", "")
	shims := map[string]string{
		// Only the lazy form is expected from the scripts; anything else is logged and fails.
		"umount": `[ "$1" = -l ] || exit 1
drop_top "$2"`,
		"stat":     `[ ! -e "$FAKE/stat-eio" ]`,
		"af-mount": `exit 0`,
		"af-umount": `[ -e "$FAKE/af-umount-fails" ] && exit 1
[ -e "$FAKE/af-umount-stuck" ] || drop_top "$1"`,
	}
	for name, body := range shims {
		p := filepath.Join(w.dir, "bin", name)
		if err := os.WriteFile(p, []byte(slotShimPrelude+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// lsblk answers the serial a test wrote for a device name (`lsblk -ndo SERIAL /dev/<n>`).
	lsblk := "#!/bin/sh\n[ -e \"$FAKE/lsblk-fails\" ] && exit 1\ncat \"$FAKE/serial-$(basename \"$3\")\" 2>/dev/null\n"
	if err := os.WriteFile(filepath.Join(w.dir, "bin", "lsblk"), []byte(lsblk), 0o755); err != nil {
		t.Fatal(err)
	}
	// The guard's directory operations run for real under $FAKE/root (mountCommand sets the
	// guard's root there); chattr, which needs root, is a shim that records the flag in a
	// file beside the directory and logs to its own file, so the tests above that list the
	// mount and umount calls are not about it.
	chattr := `#!/bin/sh
echo "chattr $*" >> "$FAKE/guard"
[ -e "$FAKE/chattr-fails" ] && exit 1
case "$1" in +i) touch "$2.immutable" ;; -i) rm -f "$2.immutable" ;; esac
`
	if err := os.WriteFile(filepath.Join(w.dir, "bin", "chattr"), []byte(chattr), 0o755); err != nil {
		t.Fatal(err)
	}
	return w
}

// guardCalls is what chattr was asked to do, in order.
func (w *slotScriptWorld) guardCalls() []string {
	w.t.Helper()
	b, _ := os.ReadFile(filepath.Join(w.dir, "guard"))
	if s := strings.TrimSpace(string(b)); s != "" {
		return strings.Split(s, "\n")
	}
	return nil
}

// homeDir is the bare mountpoint under the guard's root.
func (w *slotScriptWorld) homeDir() string { return filepath.Join(w.dir, "root", "af-home", "M-1") }

func (w *slotScriptWorld) write(name, body string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.dir, name), []byte(body), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func (w *slotScriptWorld) device(devt string) { w.write(filepath.Join("sysblock", devt), "") }

func (w *slotScriptWorld) mounts(lines ...string) {
	w.write("mountinfo", strings.Join(lines, "\n")+"\n")
}

func (w *slotScriptWorld) run(script string) (calls []string, ok bool) {
	w.t.Helper()
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append(os.Environ(), "FAKE="+w.dir, "PATH="+filepath.Join(w.dir, "bin")+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		w.t.Fatalf("running the script: %v\n%s", err, out)
	}
	b, _ := os.ReadFile(filepath.Join(w.dir, "calls"))
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		// stat is an implementation detail of the liveness check, not an action.
		if l != "" && !strings.HasPrefix(l, "stat ") {
			calls = append(calls, l)
		}
	}
	return calls, err == nil
}

func (w *slotScriptWorld) mountCommand() string {
	return homeMountCommandAt("vol-1", "/af-home/M-1", filepath.Join(w.dir, "mountinfo"), filepath.Join(w.dir, "sysblock"), filepath.Join(w.dir, "root"))
}

func (w *slotScriptWorld) umountCommand() string {
	return homeUmountCommand("/af-home/M-1", filepath.Join(w.dir, "mountinfo"), filepath.Join(w.dir, "sysblock"))
}

// mountinfo lines. 259:x is an NVMe namespace; whether it exists is the sysblock dir's say.
const (
	miRoot      = "22 1 259:0 / / rw,noatime shared:1 - xfs /dev/nvme0n1p1 rw"
	miHomeDead  = "40 22 259:1 / /af-home/M-1 rw,noatime shared:20 - xfs /dev/nvme1n1 rw,nouuid"
	miHomeLive  = "41 40 259:2 / /af-home/M-1 rw,noatime shared:21 - xfs /dev/nvme2n1 rw,nouuid"
	miHomeLive2 = "42 41 259:2 / /af-home/M-1 rw,noatime shared:22 - xfs /dev/nvme2n1 rw,nouuid"
	miOtherDead = "43 22 259:3 / /af-home/M-2 rw,noatime - xfs /dev/nvme3n1 rw,nouuid"
	miHomeTmpfs = "44 22 0:50 / /af-home/M-1 rw - tmpfs tmpfs rw"
)

func equalCalls(got []string, want ...string) bool {
	return strings.Join(got, "|") == strings.Join(want, "|")
}

// The slot state both quarantined sandbox slots were in: the previous attach of this
// membership's home was detached while mounted, so a dead XFS mount sits at its path.
func TestHomeMountScriptClearsADeadMountFirst(t *testing.T) {
	w := newSlotScriptWorld(t)
	w.device("259:0")
	w.mounts(miRoot, miHomeDead)
	calls, ok := w.run(w.mountCommand())
	if !ok || !equalCalls(calls, "umount -l /af-home/M-1", "af-mount vol-1 /af-home/M-1 --mkfs") {
		t.Fatalf("ok=%v calls=%q, want the dead mount lazily unmounted, then af-mount", ok, calls)
	}
}

// After an in-place reboot nothing is mounted at the home's path. The mountpoint is made
// immutable before af-mount, so a task ECS starts before the next mount cannot get its bind
// source created on the root disk; an empty dev/ an earlier such start left goes first.
func TestHomeMountScriptGuardsTheBareMountpoint(t *testing.T) {
	w := newSlotScriptWorld(t)
	w.device("259:0")
	w.mounts(miRoot)
	if err := os.MkdirAll(filepath.Join(w.homeDir(), "dev"), 0o755); err != nil {
		t.Fatal(err)
	}
	calls, ok := w.run(w.mountCommand())
	if !ok || !equalCalls(calls, "af-mount vol-1 /af-home/M-1 --mkfs") {
		t.Fatalf("ok=%v calls=%q", ok, calls)
	}
	g := w.homeDir()
	if !equalCalls(w.guardCalls(), "chattr -i "+g, "chattr +i "+g, "chattr +i "+g) {
		t.Fatalf("guard calls = %q", w.guardCalls())
	}
	assertGuarded(t, g)
}

// The re-mount after a reboot finds the mountpoint guarded and bare, while ECS keeps
// retrying the task: the guard must not be lifted even for a moment.
func TestHomeMountScriptNeverUnguardsAGuardedBarePath(t *testing.T) {
	w := newSlotScriptWorld(t)
	w.device("259:0")
	w.mounts(miRoot)
	if err := os.MkdirAll(w.homeDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	w.write(filepath.Join("root", "af-home", "M-1.immutable"), "")
	if _, ok := w.run(w.mountCommand()); !ok {
		t.Fatal("mount failed")
	}
	if g := w.guardCalls(); !equalCalls(g, "chattr +i "+w.homeDir()) {
		t.Fatalf("guard calls = %q, want only the flag set again", g)
	}
	assertGuarded(t, w.homeDir())
}

// A dev/ with something in it (a hand, a start that ran as root) cannot be removed, and a
// bind of it would still succeed: it is moved aside, never deleted.
func TestHomeMountScriptMovesANonEmptyDevAside(t *testing.T) {
	w := newSlotScriptWorld(t)
	w.device("259:0")
	w.mounts(miRoot)
	if err := os.MkdirAll(filepath.Join(w.homeDir(), "dev", ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.run(w.mountCommand()); !ok {
		t.Fatal("mount failed")
	}
	assertGuarded(t, w.homeDir())
	kept, _ := filepath.Glob(filepath.Join(w.homeDir(), "dev.unmounted.*", ".claude"))
	if len(kept) != 1 {
		t.Fatalf("the old dev/ was not kept aside: %v", kept)
	}
}

// assertGuarded is the guard's postcondition: no dev/ to bind, and the flag set.
func assertGuarded(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, "dev")); !os.IsNotExist(err) {
		t.Fatalf("%s/dev is still there to bind (%v)", dir, err)
	}
	if _, err := os.Stat(dir + ".immutable"); err != nil {
		t.Fatalf("%s was not made immutable", dir)
	}
}

// A dead mount is cleared first, and then the path is bare: the guard applies to it too.
func TestHomeMountScriptGuardsAfterClearingADeadMount(t *testing.T) {
	w := newSlotScriptWorld(t)
	w.device("259:0")
	w.mounts(miRoot, miHomeDead)
	if _, ok := w.run(w.mountCommand()); !ok {
		t.Fatal("mount failed")
	}
	assertGuarded(t, w.homeDir())
}

// A home that is still mounted (a retained slot) is left exactly as it is: the flag would
// land on the mounted filesystem's root, which the member's task writes under.
func TestHomeMountScriptLeavesAMountedHomeUnguarded(t *testing.T) {
	w := newSlotScriptWorld(t)
	w.device("259:0")
	w.device("259:2")
	w.mounts(miRoot, miHomeLive)
	calls, ok := w.run(w.mountCommand())
	if !ok || !equalCalls(calls, "af-mount vol-1 /af-home/M-1 --mkfs") {
		t.Fatalf("ok=%v calls=%q", ok, calls)
	}
	if g := w.guardCalls(); len(g) != 0 {
		t.Fatalf("guard ran over a mounted home: %q", g)
	}
	if _, err := os.Stat(w.homeDir()); !os.IsNotExist(err) {
		t.Fatalf("the guard touched the path of a mounted home (%v)", err)
	}
}

// A slot without chattr (or a filesystem that refuses the flag) still mounts the home.
func TestHomeMountScriptMountsWhenTheGuardCannotBeSet(t *testing.T) {
	w := newSlotScriptWorld(t)
	w.device("259:0")
	w.mounts(miRoot)
	w.write("chattr-fails", "")
	calls, ok := w.run(w.mountCommand())
	if !ok || !equalCalls(calls, "af-mount vol-1 /af-home/M-1 --mkfs") {
		t.Fatalf("ok=%v calls=%q, want af-mount to run anyway", ok, calls)
	}
}

// A volume stacked on top of the dead one (the sandbox's second attach) does not hide it:
// both layers are dead once that volume is gone too.
func TestHomeMountScriptClearsStackedDeadMounts(t *testing.T) {
	w := newSlotScriptWorld(t)
	w.device("259:0")
	w.mounts(miRoot, miHomeDead, strings.Replace(miHomeLive, "259:2", "259:4", 1))
	calls, ok := w.run(w.mountCommand())
	if !ok || !equalCalls(calls, "umount -l /af-home/M-1", "umount -l /af-home/M-1", "af-mount vol-1 /af-home/M-1 --mkfs") {
		t.Fatalf("ok=%v calls=%q", ok, calls)
	}
}

// The device is still there but its root cannot be read: an attached home with an I/O
// fault, maybe still in use. That is not a dead mount, and a lazy umount would hide it
// from the umount check while the release detaches it.
func TestHomeMountScriptLeavesAnUnreadableAttachedMountAlone(t *testing.T) {
	w := newSlotScriptWorld(t)
	w.device("259:0")
	w.device("259:2")
	w.mounts(miRoot, miHomeLive)
	w.write("stat-eio", "")
	calls, _ := w.run(w.mountCommand())
	if !equalCalls(calls, "af-mount vol-1 /af-home/M-1 --mkfs") {
		t.Fatalf("calls=%q, want af-mount alone", calls)
	}
}

// What must never be touched: a live home (a retried mount finds it already there), a dead
// mount at somebody else's path, and anything that is not XFS.
func TestHomeMountScriptLeavesLiveAndForeignMountsAlone(t *testing.T) {
	for name, lines := range map[string][]string{
		"live home":         {miRoot, miHomeLive},
		"other membership":  {miRoot, miOtherDead},
		"not xfs":           {miRoot, miHomeTmpfs},
		"nothing mounted":   {miRoot},
		"dead root, ignore": {strings.Replace(miRoot, "259:0", "259:9", 1)},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSlotScriptWorld(t)
			w.device("259:0")
			w.device("259:2")
			w.mounts(lines...)
			calls, ok := w.run(w.mountCommand())
			if !ok || !equalCalls(calls, "af-mount vol-1 /af-home/M-1 --mkfs") {
				t.Fatalf("ok=%v calls=%q, want af-mount alone", ok, calls)
			}
		})
	}
}

func TestHomeUmountScriptConfirmsNothingIsLeftMounted(t *testing.T) {
	cases := []struct {
		name  string
		lines []string
		flag  string
		ok    bool
		calls []string
	}{
		{"nothing mounted", []string{miRoot}, "", true, nil},
		{"one live mount", []string{miRoot, miHomeLive}, "", true,
			[]string{"af-umount /af-home/M-1"}},
		// Two concurrent mounts of the same home stack; one af-umount takes off one.
		{"stacked live mounts", []string{miRoot, miHomeLive, miHomeLive2}, "", true,
			[]string{"af-umount /af-home/M-1", "af-umount /af-home/M-1"}},
		// The sandbox's state when the release ran: live volume B on top of dead volume A.
		{"live over dead", []string{miRoot, miHomeDead, miHomeLive}, "", true,
			[]string{"af-umount /af-home/M-1", "umount -l /af-home/M-1"}},
		{"af-umount fails", []string{miRoot, miHomeLive}, "af-umount-fails", false,
			[]string{"af-umount /af-home/M-1"}},
		// Device present, root unreadable, and busy: the ordinary umount refuses, and the
		// script must refuse with it rather than lazily detach a home still in use.
		{"unreadable, busy, device present", []string{miRoot, miHomeLive}, "af-umount-fails+stat-eio", false,
			[]string{"af-umount /af-home/M-1"}},
		// An older af-umount takes off one layer per call; four rounds clear four.
		{"four stacked mounts", []string{miRoot, miHomeLive, miHomeLive2, miHomeLive2, miHomeLive2}, "", true,
			[]string{"af-umount /af-home/M-1", "af-umount /af-home/M-1", "af-umount /af-home/M-1", "af-umount /af-home/M-1"}},
		{"five stacked mounts", []string{miRoot, miHomeLive, miHomeLive2, miHomeLive2, miHomeLive2, miHomeLive2}, "", false,
			[]string{"af-umount /af-home/M-1", "af-umount /af-home/M-1", "af-umount /af-home/M-1", "af-umount /af-home/M-1"}},
		// An af-umount that reports success over a mount that is still there is the
		// "not mounted" answer the sandbox got; the detach must not follow it.
		{"af-umount claims success", []string{miRoot, miHomeLive}, "af-umount-stuck", false,
			[]string{"af-umount /af-home/M-1", "af-umount /af-home/M-1", "af-umount /af-home/M-1", "af-umount /af-home/M-1"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newSlotScriptWorld(t)
			w.device("259:0")
			w.device("259:2")
			w.mounts(c.lines...)
			for _, f := range strings.Split(c.flag, "+") {
				if f != "" {
					w.write(f, "")
				}
			}
			calls, ok := w.run(w.umountCommand())
			if ok != c.ok || !equalCalls(calls, c.calls...) {
				t.Fatalf("ok=%v calls=%q, want ok=%v calls=%q", ok, calls, c.ok, c.calls)
			}
		})
	}
}

// Outside one plain directory under /af-home the scripts are the bare helper calls: the
// dead-mount pass unmounts things, so it gets no path it was not written for.
func TestHomeMountCommandsScopeToAHomePath(t *testing.T) {
	for _, mp := range []string{"/af-home/M-1/x", "/af-home/", "/af-home/..", "/srv/M-1", "/af-home/M 1", "/af-home/M-1;reboot"} {
		if got, want := homeMountCommand("vol-1", mp, slotMountInfo, slotSysBlock), "af-mount vol-1 "+mp+" --mkfs"; got != want {
			t.Errorf("mount %q = %q, want the bare helper", mp, got)
		}
		if got, want := homeUmountCommand(mp, slotMountInfo, slotSysBlock), "af-umount "+mp; got != want {
			t.Errorf("umount %q = %q, want the bare helper", mp, got)
		}
	}
	if got := homeMountCommand("vol-1", "/af-home/06ad4a2b-1c3d", slotMountInfo, slotSysBlock); !strings.Contains(got, "umount -l") {
		t.Errorf("a real membership path did not get the dead-mount pass: %q", got)
	}
}

// New slots get the same lines in their own af-mount; slots from an older template get
// them from the CP. Two copies of a recovery are one copy that drifts, so pin them.
func TestSlotUserDataAfMountCarriesTheDeadMountPass(t *testing.T) {
	b, err := os.ReadFile("../../../deploy/aws/ecs/cfn/40-ec2-pool.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)cat > /usr/local/bin/af-mount <<'SH'\n(.*?)\n\s*SH\n`).FindSubmatch(b)
	if m == nil {
		t.Fatal("no af-mount heredoc in the slot user data")
	}
	var have []string
	for _, l := range strings.Split(string(m[1]), "\n") {
		have = append(have, strings.TrimSpace(l))
	}
	at := 0
	for _, l := range strings.Split(staleHomeMountScript, "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		for at < len(have) && have[at] != l {
			at++
		}
		if at == len(have) {
			t.Fatalf("af-mount in 40-ec2-pool.yaml is missing (or reorders) the line\n  %s\nof staleHomeMountScript", l)
		}
	}
	if !strings.Contains(string(m[1]), "MOUNTINFO=/proc/self/mountinfo SYSBLOCK=/sys/dev/block") {
		t.Error("af-mount does not point the dead-mount pass at the real /proc and /sys")
	}
}

// --- the CP side: who may mount while a release is under way ---

// The sandbox interleaving, forced: a launch's mount reaches the slot while a release is
// between its umount and its detach. The mount must wait for the detach, then find the
// home gone and leave the slot alone; it must never land in between.
func TestECSEC2ReleaseKeepsAMountOutUntilItsDetach(t *testing.T) {
	ctx := context.Background()
	h := newEC2Harness(t)
	h.ec2.addHomeVolume("vol-1", "M-1", "af-ws-acme-alice", "ap-northeast-1a")
	h.ec2.addSlot("i-hot", "ap-northeast-1a", "m7i.large", true, false)
	h.ec2.attach("vol-1", "i-hot", time.Now())
	h.ecs.services["af-ws-acme-alice"] = ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 0}

	var started sync.Once
	mountErr := make(chan error, 1)
	h.ssmc.onSend = func(cmd string) {
		if strings.HasPrefix(ssmHelperLine(cmd), "af-umount") {
			started.Do(func() {
				go func() {
					mountErr <- h.rt.mountHome(ctx, ec2Placement{volumeID: "vol-1", instanceID: "i-hot"})
				}()
			})
		}
	}
	// The release's first wait (polling its umount) gives the racing mount every chance to
	// reach the slot first, which is what happened on the sandbox.
	var waited atomic.Bool
	h.rt.sleep = func(context.Context, time.Duration) error {
		if waited.CompareAndSwap(false, true) {
			for deadline := time.Now().Add(300 * time.Millisecond); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
				h.ssmc.mu.Lock()
				n := len(h.ssmc.commands)
				h.ssmc.mu.Unlock()
				if n > 1 {
					break
				}
			}
		}
		return nil
	}

	if err := h.rt.releaseSlot(ctx); err != nil {
		t.Fatalf("releaseSlot: %v", err)
	}
	var err error
	select {
	case err = <-mountErr:
	case <-time.After(5 * time.Second):
		t.Fatal("the racing mount never finished")
	}
	h.ec2.mu.Lock()
	calls := append([]string(nil), h.ec2.calls...)
	h.ec2.mu.Unlock()
	umount, detach, mount := -1, -1, -1
	for i, c := range calls {
		switch {
		case strings.HasPrefix(c, "SSM af-umount") && umount < 0:
			umount = i
		case strings.HasPrefix(c, "DetachVolume") && detach < 0:
			detach = i
		case strings.HasPrefix(c, "SSM af-mount") && mount < 0:
			mount = i
		}
	}
	if mount >= 0 && mount < detach {
		t.Fatalf("a mount landed between the release's umount and its detach — the detach pulls a mounted filesystem: %q", calls)
	}
	if umount < 0 || detach < umount {
		t.Fatalf("umount=%d detach=%d in %q", umount, detach, calls)
	}
	if !errors.Is(err, errHomeLeftSlot) {
		t.Errorf("racing mount = %v, want errHomeLeftSlot (the home is gone, nothing to mount)", err)
	}
}

// A launch whose home a release took off in the meantime fails, and the slot stays a
// slot: quarantining it for the release's doing took healthy boxes out of the pool.
func TestECSEC2LaunchDoesNotQuarantineWhenTheHomeWasReleased(t *testing.T) {
	ctx := context.Background()
	h := newEC2Harness(t)
	h.ec2.addHomeVolume("vol-1", "M-1", "af-ws-acme-alice", "ap-northeast-1a")

	if err := h.rt.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(h.deferred) != 1 {
		t.Fatalf("deferred = %d, want the convergence handed off", len(h.deferred))
	}
	h.ec2.instances["i-new1"].State = &ec2types.InstanceState{Name: ec2types.InstanceStateNameRunning}
	h.ci.registered["i-new1"] = true
	// A release (the golden baker's teardown on the sandbox) runs while the slot boots:
	// once the background half has attached the home, it is taken straight off again.
	h.ec2.onAttach = func(string) {
		h.ec2.onAttach = nil
		h.ec2.mu.Lock()
		h.ec2.volumes["vol-1"].Attachments = nil
		h.ec2.mu.Unlock()
	}
	h.runDeferred(ctx)

	slot := h.ec2.instances["i-new1"]
	if got := ec2TagValue(slot.Tags, EC2TagRole); got == ec2RoleQuarantined {
		t.Fatalf("the slot was quarantined for a home that a release had taken off it")
	}
	for _, c := range h.ec2.calls {
		if strings.HasPrefix(c, "SSM af-mount") || strings.HasPrefix(c, "StopInstances") {
			t.Fatalf("%q: nothing may be mounted or stopped for a home that has left the slot; calls %q", c, h.ec2.calls)
		}
	}
	// The failed launch's claim is gone, so the member is not left at `starting` until the
	// claim TTL and a retry is a real Start.
	if got := h.rt.State(ctx); got != "stopped" {
		t.Fatalf("State after the failed launch = %q, want stopped", got)
	}
	// The retry is a real Start: it places the home again (a claim that makes it read
	// `starting`), rather than returning early on a claim that is still there.
	if err := h.rt.Start(ctx); err != nil {
		t.Fatalf("retry Start: %v", err)
	}
	if got := ec2TagValue(h.ec2.volumes["vol-1"].Tags, EC2TagClaim); got == "" || len(h.deferred) == 0 {
		t.Errorf("the retry Start placed nothing (claim %q, %d background steps)", got, len(h.deferred))
	}
	if got := h.rt.State(ctx); got != "starting" {
		t.Errorf("State after the retry = %q, want starting", got)
	}
}

// A newer Start's claim is not the failed launch's to drop, including one written while
// the launch was reading the volume.
func TestECSEC2FailedLaunchKeepsALaterStartsClaim(t *testing.T) {
	ctx := context.Background()
	claimed := func(h *ec2Harness) string { return ec2TagValue(h.ec2.volumes["vol-1"].Tags, EC2TagClaim) }
	setup := func(t *testing.T, claim string) (*ec2Harness, ec2Placement) {
		h := newEC2Harness(t)
		h.ec2.addHomeVolume("vol-1", "M-1", "af-ws-acme-alice", "ap-northeast-1a")
		h.ec2.setTag("vol-1", EC2TagClaim, claim)
		h.ec2.setTag("vol-1", ec2TagClaimAt, time.Now().UTC().Format(time.RFC3339))
		return h, ec2Placement{volumeID: "vol-1", instanceID: "i-new1", gen: h.rt.generation().Add(1)}
	}
	t.Run("claim on another slot", func(t *testing.T) {
		h, p := setup(t, "i-other")
		h.rt.unclaimIfOurs(ctx, p)
		if got := claimed(h); got != "i-other" {
			t.Errorf("claim = %q, want it kept", got)
		}
	})
	t.Run("a Start began before the read", func(t *testing.T) {
		h, p := setup(t, "i-new1")
		h.rt.generation().Add(1)
		h.rt.unclaimIfOurs(ctx, p)
		if got := claimed(h); got != "i-new1" {
			t.Errorf("claim = %q, want the later Start's claim kept", got)
		}
	})
	t.Run("a Start began during the read", func(t *testing.T) {
		h, p := setup(t, "i-new1")
		h.ec2.afterDescribeVolumes = func() {
			h.ec2.afterDescribeVolumes = nil
			h.rt.generation().Add(1)
			h.ec2.setTag("vol-1", ec2TagClaimAt, time.Now().Add(time.Second).UTC().Format(time.RFC3339))
		}
		h.rt.unclaimIfOurs(ctx, p)
		if got := claimed(h); got != "i-new1" {
			t.Errorf("claim = %q, want the later Start's claim kept", got)
		}
	})
	// The delete is slow (or retried) and a Start begins and claims the same slot while
	// it is in flight: the Start must wait for the delete, so its claim is what is left.
	t.Run("a Start began during the delete", func(t *testing.T) {
		h, p := setup(t, "i-new1")
		started := make(chan struct{})
		var once sync.Once
		h.rt.ec2 = &deleteTagsHook{ec2API: h.ec2, before: func() {
			once.Do(func() {
				go func() {
					defer close(started)
					_, _ = h.rt.beginStart(ctx)
					h.ec2.mu.Lock()
					h.ec2.setTag("vol-1", EC2TagClaim, "i-new1")
					h.ec2.setTag("vol-1", ec2TagClaimAt, time.Now().Add(time.Second).UTC().Format(time.RFC3339))
					h.ec2.mu.Unlock()
				}()
				// Give the Start every chance to claim before the delete is processed.
				select {
				case <-started:
				case <-time.After(200 * time.Millisecond):
				}
			})
		}}
		h.rt.unclaimIfOurs(ctx, p)
		<-started
		h.ec2.mu.Lock()
		got := claimed(h)
		h.ec2.mu.Unlock()
		if got != "i-new1" {
			t.Errorf("claim = %q, want the Start's claim written after the delete", got)
		}
	})
	t.Run("a placement no Start made", func(t *testing.T) {
		h, p := setup(t, "i-new1")
		p.gen = 0
		h.rt.unclaimIfOurs(ctx, p)
		if got := claimed(h); got != "i-new1" {
			t.Errorf("claim = %q, want it kept", got)
		}
	})
	t.Run("its own claim", func(t *testing.T) {
		h, p := setup(t, "i-new1")
		h.rt.unclaimIfOurs(ctx, p)
		if got := claimed(h); got != "" {
			t.Errorf("claim = %q, want it dropped", got)
		}
	})
}

// A failed af-mount can leave the home mounted; quarantine unmounts before it detaches.
func TestECSEC2QuarantineUnmountsBeforeDetach(t *testing.T) {
	ctx := context.Background()
	h := newEC2Harness(t)
	h.ec2.addHomeVolume("vol-1", "M-1", "af-ws-acme-alice", "ap-northeast-1a")
	h.ec2.addSlot("i-bad", "ap-northeast-1a", "m7i.large", true, false)
	h.ci.registered["i-bad"] = true
	h.ssmc.fail["af-mount"] = true

	if err := h.rt.Start(ctx); err == nil {
		t.Fatal("Start returned nil although the home could not be mounted")
	}
	if got := ec2TagValue(h.ec2.instances["i-bad"].Tags, EC2TagRole); got != ec2RoleQuarantined {
		t.Fatalf("af-role = %q, want quarantined", got)
	}
	umount, detach := callIndex(h, "SSM af-umount"), callIndex(h, "DetachVolume")
	if umount < 0 || detach < 0 || umount > detach {
		t.Fatalf("want umount before detach, got umount=%d detach=%d in %q", umount, detach, h.ec2.calls)
	}
	// The member's EFS access points go with the home: the box is kept, stopped, for an
	// operator to look at.
	if efs := callIndex(h, "SSM EFSDIR=/af-efs/M-1 "); efs < umount || efs > detach {
		t.Fatalf("want the access points unmounted after the home and before the detach, got %d in %q", efs, h.ec2.calls)
	}
}

// deleteTagsHook runs before before every DeleteTags reaches the fake.
type deleteTagsHook struct {
	ec2API
	before func()
}

func (d *deleteTagsHook) DeleteTags(ctx context.Context, in *ec2.DeleteTagsInput, opts ...func(*ec2.Options)) (*ec2.DeleteTagsOutput, error) {
	d.before()
	return d.ec2API.DeleteTags(ctx, in, opts...)
}

// The re-mount's check answers "mounted" only for this very volume, live, at the path.
func TestHomeMountCheckScript(t *testing.T) {
	for name, tc := range map[string]struct {
		mounts  []string
		devices []string
		serial  string // of 259:2
		unread  bool
		fails   string // a command made to fail
		exit    int
	}{
		"nothing mounted":               {mounts: []string{miRoot}, exit: 0},
		"this volume, live":             {mounts: []string{miRoot, miHomeLive}, devices: []string{"259:2"}, serial: "vol1", exit: 1},
		"a dead mount":                  {mounts: []string{miRoot, miHomeDead}, exit: 0},
		"another volume, live":          {mounts: []string{miRoot, miHomeLive}, devices: []string{"259:2"}, serial: "vol9", exit: 3},
		"a tmpfs over the path":         {mounts: []string{miRoot, miHomeTmpfs}, exit: 3},
		"mountinfo that cannot be read": {unread: true, exit: 2},
		"awk fails reading mountinfo":   {mounts: []string{miRoot, miHomeLive}, devices: []string{"259:2"}, serial: "vol1", fails: "awk", exit: 2},
		"lsblk fails":                   {mounts: []string{miRoot, miHomeLive}, devices: []string{"259:2"}, serial: "vol1", fails: "lsblk", exit: 2},
		"a device with no serial":       {mounts: []string{miRoot, miHomeLive}, devices: []string{"259:2"}, exit: 2},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSlotScriptWorld(t)
			w.device("259:0")
			for _, d := range tc.devices {
				w.device(d)
			}
			w.mounts(tc.mounts...)
			if tc.serial != "" {
				w.write("serial-259:2", tc.serial+"\n")
			}
			switch tc.fails {
			case "awk":
				w.write(filepath.Join("bin", "awk"), "#!/bin/sh\nexit 2\n")
				if err := os.Chmod(filepath.Join(w.dir, "bin", "awk"), 0o755); err != nil {
					t.Fatal(err)
				}
			case "lsblk":
				w.write("lsblk-fails", "")
			}
			mi := filepath.Join(w.dir, "mountinfo")
			if tc.unread {
				mi = filepath.Join(w.dir, "no-such-mountinfo")
			}
			cmd := exec.Command("sh", "-c", homeMountCheckCommand("vol-1", "/af-home/M-1", mi, filepath.Join(w.dir, "sysblock")))
			cmd.Env = append(os.Environ(), "FAKE="+w.dir, "PATH="+filepath.Join(w.dir, "bin")+":"+os.Getenv("PATH"))
			out, err := cmd.CombinedOutput()
			code := 0
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				code = exit.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if code != tc.exit || (code == 1) != strings.Contains(string(out), homeMountedMarker) ||
				(code == 3) != strings.Contains(string(out), homeForeignMarker) {
				t.Fatalf("exit %d, output %q; want exit %d", code, out, tc.exit)
			}
		})
	}
}
