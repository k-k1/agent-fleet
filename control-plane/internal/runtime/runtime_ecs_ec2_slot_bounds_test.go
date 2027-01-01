package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/smithy-go"
)

func TestSlotCommandBoundsAt(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	run := 5*time.Minute + 30*time.Second
	lease := func(left time.Duration) *homeLockGuard {
		return &homeLockGuard{store: true, held: now.Add(left)}
	}
	for name, tc := range map[string]struct {
		gs        []*homeLockGuard
		wantStart time.Duration
		wantOK    bool
	}{
		"no lock":                      {nil, slotCommandDeliveryBound, true},
		"process-local lock only":      {[]*homeLockGuard{{store: false}}, slotCommandDeliveryBound, true},
		"lease far ahead":              {[]*homeLockGuard{lease(90 * time.Second)}, slotCommandDeliveryBound, true},
		"lease nearer than the bound":  {[]*homeLockGuard{lease(20 * time.Second)}, 15 * time.Second, true},
		"the nearer of two leases":     {[]*homeLockGuard{lease(90 * time.Second), lease(12 * time.Second)}, 7 * time.Second, true},
		"lease within the clock skew":  {[]*homeLockGuard{lease(4 * time.Second)}, -time.Second, false},
		"lease exactly the skew ahead": {[]*homeLockGuard{lease(5 * time.Second)}, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			b, ok := slotCommandBoundsAt(now, 5*time.Second, run, tc.gs...)
			if ok != tc.wantOK {
				t.Errorf("ok = %v, want %v", ok, tc.wantOK)
			}
			if got := b.start.Sub(now); got != tc.wantStart {
				t.Errorf("start = now%+v, want now%+v", got, tc.wantStart)
			}
			if got := b.until.Sub(b.start); got != run+5*time.Second {
				t.Errorf("until = start+%v, want start+run+skew", got)
			}
		})
	}
}

// The guard is what makes a command delivered after its bound harmless: whatever follows
// it never runs once the slot's clock is past the start.
func TestSlotCommandGuardRefusesALateStart(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	run := func(start time.Time, path string) (stdout, stderr string, code int) {
		cmd := exec.Command(sh, "-c", slotCommandGuard(start)+"\necho ran")
		if path != "" {
			cmd.Env = []string{"PATH=" + path}
		}
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return out.String(), errb.String(), code
	}
	if out, _, code := run(time.Now().Add(time.Minute), ""); code != 0 || out != "ran\n" {
		t.Errorf("before its start: code %d, stdout %q; want the command run", code, out)
	}
	for name, tc := range map[string]struct {
		start time.Time
		path  string
	}{
		"past its start": {time.Now().Add(-time.Second), ""},
		"no clock":       {time.Now().Add(time.Minute), t.TempDir()},
	} {
		out, errOut, code := run(tc.start, tc.path)
		if code != 97 || out != "" || !strings.Contains(errOut, slotCommandExpiredMarker) {
			t.Errorf("%s: code %d, stdout %q, stderr %q; want it refused before the command", name, code, out, errOut)
		}
	}
}

var guardStart = regexp.MustCompile(`-lt (\d+) \]`)

func sentStart(t *testing.T, in *ssm.SendCommandInput) time.Time {
	t.Helper()
	lines := in.Parameters["commands"]
	if len(lines) != 2 {
		t.Fatalf("commands = %q, want the guard and the command", lines)
	}
	m := guardStart.FindStringSubmatch(lines[0])
	if m == nil || !strings.Contains(lines[0], slotCommandExpiredMarker) {
		t.Fatalf("first line %q is not the start guard", lines[0])
	}
	at, _ := strconv.ParseInt(m[1], 10, 64)
	return time.Unix(at, 0)
}

// Every send is bounded in delivery; one under a home lock is bounded in execution too, and
// its start is held within the lease.
func TestECSEC2SlotCommandsCarryTheirBounds(t *testing.T) {
	ctx := context.Background()
	h, a, _, _ := twoReplicas(t)
	homeOnSlot(h)

	t0 := time.Now()
	if err := a.runOnSlot(ctx, "i-hot", "xfs_growfs /af-home/M-1"); err != nil {
		t.Fatal(err)
	}
	in := h.ssmc.sent[0]
	if got := aws.ToInt32(in.TimeoutSeconds); got != 30 {
		t.Errorf("TimeoutSeconds = %d, want 30", got)
	}
	if _, set := in.Parameters["executionTimeout"]; set {
		t.Errorf("executionTimeout = %q outside a lock, want SSM's default", in.Parameters["executionTimeout"])
	}
	if d := sentStart(t, in).Sub(t0); d < 28*time.Second || d > 31*time.Second {
		t.Errorf("start = send%+v, want about 30s", d)
	}

	a.leaseTTL = 20 * time.Second
	lctx, unlock, err := a.lockHome(ctx, homeLockMount)
	if err != nil {
		t.Fatal(err)
	}
	held := homeGuardOf(lctx).deadline()
	if err := a.runOnSlot(lctx, "i-hot", "af-umount /af-home/M-1"); err != nil {
		t.Fatal(err)
	}
	unlock()
	in = h.ssmc.sent[1]
	if got := in.Parameters["executionTimeout"]; len(got) != 1 || got[0] != "300" {
		t.Errorf("executionTimeout = %q under a lock, want 300", got)
	}
	if start := sentStart(t, in); start.After(held.Add(-slotClockSkew)) {
		t.Errorf("start %s is past the lease's deadline %s less the skew", start, held)
	}
}

// A command the guard refused, or one SSM gave up delivering, is sent again; any other
// final status is the answer. Only the guard's refusal proves nothing ran: SSM also reports
// a delivery timeout for a command whose answer it never got.
func TestECSEC2UndeliveredSlotCommandIsSentAgain(t *testing.T) {
	timedOut := func(details string) *ssm.GetCommandInvocationOutput {
		return &ssm.GetCommandInvocationOutput{Status: ssmtypes.CommandInvocationStatusTimedOut, StatusDetails: aws.String(details)}
	}
	failed := func(code int32, stderr string) *ssm.GetCommandInvocationOutput {
		return &ssm.GetCommandInvocationOutput{Status: ssmtypes.CommandInvocationStatusFailed, ResponseCode: code,
			StandardErrorContent: aws.String(stderr)}
	}
	refused := failed(slotCommandExpiredCode, slotCommandExpiredMarker+": not started by 1\n")
	for name, tc := range map[string]struct {
		inv      *ssm.GetCommandInvocationOutput
		resent   bool
		provedNo bool // nothing ran: errSlotCommandNotSent once the caller gives up
	}{
		"delivery timed out":                 {timedOut("Delivery Timed Out"), true, false},
		"delivery timed out, other spelling": {timedOut("DeliveryTimedOut"), true, false},
		"refused as late":                    {refused, true, true},
		"execution timed out":                {timedOut("Execution Timed Out"), false, false},
		"a failure that names the marker":    {failed(1, "boom: "+slotCommandExpiredMarker), false, false},
		"exit 97 without the marker":         {failed(slotCommandExpiredCode, "boom"), false, false},
		"the guard's line with another exit": {failed(1, slotCommandExpiredMarker+": not started by 1"), false, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newEC2Harness(t)
			var asked atomic.Int32
			h.ssmc.invocation = func(string) *ssm.GetCommandInvocationOutput {
				if asked.Add(1) == 1 {
					return tc.inv
				}
				return nil
			}
			var waited time.Duration
			h.rt.sleep = func(_ context.Context, d time.Duration) error { waited = max(waited, d); return nil }
			t0 := time.Now()
			err := h.rt.runOnSlot(context.Background(), "i-hot", "xfs_growfs /af-home/M-1")
			// After a delivery timeout the next send waits until the first's start has
			// passed by the slot's clock too, so the two cannot both start.
			if tc.resent && !tc.provedNo {
				if start := sentStart(t, h.ssmc.sent[0]); t0.Add(waited).Before(start.Add(slotClockSkew - time.Second)) {
					t.Errorf("sent again after %s; the first could start until %s past", waited, start.Sub(t0)+slotClockSkew)
				}
			}
			if n := len(h.ssmc.sent); tc.resent && (err != nil || n != 2) {
				t.Fatalf("runOnSlot = %v after %d sends, want the second send's success", err, n)
			} else if !tc.resent && (err == nil || n != 1) {
				t.Fatalf("runOnSlot = %v after %d sends, want the first send's failure", err, n)
			}
			if !tc.resent {
				return
			}

			h = newEC2Harness(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			asked.Store(0)
			h.ssmc.invocation = func(string) *ssm.GetCommandInvocationOutput {
				if asked.Add(1) == 3 {
					cancel() // the third ended the same way, and the caller gives up
				}
				return tc.inv
			}
			h.rt.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
			err = h.rt.runOnSlot(ctx, "i-hot", "xfs_growfs /af-home/M-1")
			if got := errors.Is(err, errSlotCommandNotSent); got != tc.provedNo {
				t.Errorf("runOnSlot = %v; errSlotCommandNotSent = %v, want %v", err, got, tc.provedNo)
			}
			if n := len(h.ssmc.sent); n != 3 {
				t.Errorf("sends = %d, want 3", n)
			}
		})
	}
}

// numberedSSM gives every accepted command an id of its own (the fake's is its text), so a
// command sent again is a second record.
type numberedSSM struct {
	*fakeSSMCmd
	n atomic.Int32
}

func (s *numberedSSM) SendCommand(ctx context.Context, in *ssm.SendCommandInput, opts ...func(*ssm.Options)) (*ssm.SendCommandOutput, error) {
	out, err := s.fakeSSMCmd.SendCommand(ctx, in, opts...)
	if err == nil {
		out.Command.CommandId = aws.String(fmt.Sprintf("%s#%d", aws.ToString(out.Command.CommandId), s.n.Add(1)))
	}
	return out, err
}

// Under a lock, a command that timed out stays recorded until its bounds: SSM's total
// timeout is no proof the slot has stopped it. One the guard refused is ended at once.
func TestECSEC2TimedOutSlotCommandStaysOnTheLock(t *testing.T) {
	for name, tc := range map[string]struct {
		inv  *ssm.GetCommandInvocationOutput
		kept bool
	}{
		"execution timed out": {&ssm.GetCommandInvocationOutput{Status: ssmtypes.CommandInvocationStatusTimedOut,
			StatusDetails: aws.String("Execution Timed Out")}, true},
		"delivery timed out": {&ssm.GetCommandInvocationOutput{Status: ssmtypes.CommandInvocationStatusTimedOut,
			StatusDetails: aws.String("Delivery Timed Out")}, true},
		"refused as late": {&ssm.GetCommandInvocationOutput{Status: ssmtypes.CommandInvocationStatusFailed,
			ResponseCode: slotCommandExpiredCode, StandardErrorContent: aws.String(slotCommandExpiredMarker + ": not started by 1")}, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newEC2Harness(t)
			t.Cleanup(func() { homeMountLocks.Delete("af-ws-acme-alice"); homeDetachLocks.Delete("af-ws-acme-alice") })
			h.rt.ssmc = &numberedSSM{fakeSSMCmd: h.ssmc}
			h.ssmc.invocation = func(id string) *ssm.GetCommandInvocationOutput {
				if strings.HasSuffix(id, "#1") {
					return tc.inv
				}
				return nil
			}
			lctx, unlock, err := h.rt.lockHome(context.Background(), homeLockMount)
			if err != nil {
				t.Fatal(err)
			}
			_ = h.rt.runOnSlot(lctx, "i-hot", "af-umount /af-home/M-1")
			g := homeGuardOf(lctx)
			cmds, _ := g.open()
			if _, kept := cmds["af-umount /af-home/M-1#1"]; kept != tc.kept || len(cmds) > 1 {
				t.Errorf("recorded on the lock: %v, want the first send kept = %v and nothing else", cmds, tc.kept)
			}
			g.ended("af-umount /af-home/M-1#1")
			unlock()
		})
	}
}

// SendCommand is not repeated by the SDK: a repeat after a lost answer runs a second
// command whose first copy nobody recorded.
func TestECSEC2SendCommandHasNoSDKRetry(t *testing.T) {
	h := newEC2Harness(t)
	if err := h.rt.runOnSlot(context.Background(), "i-hot", "xfs_growfs /af-home/M-1"); err != nil {
		t.Fatal(err)
	}
	o := ssm.Options{Retryer: retry.NewStandard()}
	for _, fn := range h.ssmc.sentOpts[0] {
		fn(&o)
	}
	if _, nop := o.Retryer.(aws.NopRetryer); !nop {
		t.Errorf("SendCommand's retryer = %T, want aws.NopRetryer", o.Retryer)
	}
}

// The EFS mount runs under its own limits: the helper's install and two mounts, each under
// a `timeout` whose process group the agent's kill does not reach. So each `timeout` must
// end its group itself: the mounts by SIGKILL to the group at their limit, the install with
// a kill-after; and the tail covers the longest of them.
func TestECSEC2EFSMountCarriesItsOwnLimits(t *testing.T) {
	script, err := efsMountCommand("fs-1", []string{"fsap-1", "fsap-2"}, ec2EFSMountBase+"/M-1", slotMountInfo)
	if err != nil {
		t.Fatal(err)
	}
	timeouts := regexp.MustCompile(`timeout (-k (\d+) |-s KILL )?(\d+) (\S+)`).FindAllStringSubmatch(script, -1)
	if len(timeouts) != 2 {
		t.Fatalf("the script runs %d timeouts, want the install's and the mount's:\n%s", len(timeouts), script)
	}
	var budget time.Duration
	for _, m := range timeouts {
		limit, _ := strconv.Atoi(m[3])
		kill, _ := strconv.Atoi(m[2])
		switch {
		case m[4] == "mount" && m[1] != "-s KILL ":
			t.Errorf("%q: a mount's group must be killed at its limit, not sent TERM first", m[0])
		case m[4] != "mount" && m[1] == "":
			t.Errorf("%q sends no SIGKILL: a child that ignores TERM outlives every bound", m[0])
		}
		budget = max(budget, time.Duration(limit+kill)*time.Second)
	}
	if efsMountLimits.tail < budget {
		t.Errorf("tail %s is short of the longest timeout and its kill-after, %s", efsMountLimits.tail, budget)
	}
	if efsMountLimits.exec < (efsHelperInstallTimeoutSec+2*efsMountTimeoutSec)*time.Second+time.Minute {
		t.Errorf("exec %s leaves the script's own timeouts no room", efsMountLimits.exec)
	}
	if got, want := (&ecsEC2Runtime{}).slotCommandRunBound(efsMountLimits),
		efsMountLimits.exec+efsMountLimits.tail+slotCommandKillMargin; got != want {
		t.Errorf("run bound = %s, want %s", got, want)
	}

	h := newEC2Harness(t)
	homeOnSlot(h)
	t.Cleanup(func() { homeMountLocks.Delete("af-ws-acme-alice"); homeDetachLocks.Delete("af-ws-acme-alice") })
	h.rt.base.cfg.efsFileSystem = "fs-1"
	h.rt.base.membershipID = "M-1"
	err = h.rt.mountMemberEFS(context.Background(), ec2Placement{volumeID: "vol-1", instanceID: "i-hot"},
		ec2Prep{claudeAP: "fsap-1", keepAP: "fsap-2"})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.ssmc.sent[0].Parameters["executionTimeout"]; len(got) != 1 || got[0] != "600" {
		t.Errorf("executionTimeout = %q, want 600", got)
	}
}

// The mount's `timeout` form ends the whole tree at its limit: a mount that exits on TERM
// leaves no child below it that ignored TERM to complete the mount later.
func TestEFSMountTimeoutLeavesNoChildBehind(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	// What is checked is GNU coreutils' group kill, what the slots (Amazon Linux) run.
	// Another `timeout` (uutils', on newer Ubuntu runners) signals only its child.
	if v, err := exec.Command("timeout", "--version").Output(); err != nil || !strings.Contains(string(v), "GNU coreutils") {
		first, _, _ := strings.Cut(string(v), "\n")
		t.Skipf("timeout here is not GNU coreutils' (%q, %v)", first, err)
	}
	script, err := efsMountCommand("fs-1", []string{"fsap-1"}, ec2EFSMountBase+"/M-1", slotMountInfo)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`timeout (-s KILL |-k \d+ )?\d+ mount `).FindStringSubmatch(script)
	if m == nil {
		t.Fatalf("no mount timeout in:\n%s", script)
	}
	dir := t.TempDir()
	started, landed := filepath.Join(dir, "started"), filepath.Join(dir, "landed")
	// mount exits on TERM; the mount.nfs4 it started ignores TERM, marks that it runs, and
	// lands 2s on. The paths go in as arguments.
	tree := `sh -c 'trap "" TERM; touch "$1"; sleep 2; touch "$2"' mount.nfs4 "$1" "$2" & wait`
	args := append(strings.Fields(m[1]), "1", sh, "-c", tree, "mount", started, landed)
	err = exec.Command("timeout", args...).Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("timeout %s1 = %v, want it ended by its limit", m[1], err)
	}
	if ws, ok := ee.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Errorf("timeout %s1 ended with %v, want SIGKILL to its group, itself included", m[1], ee)
	}
	time.Sleep(2500 * time.Millisecond)
	if _, err := os.Stat(started); err != nil {
		t.Fatalf("the child never ran, so its absence proves nothing: %v", err)
	}
	if _, err := os.Stat(landed); err == nil {
		t.Fatalf("a child of the mount outlived `timeout %s1` and landed", m[1])
	}
}

// The re-mount after a reboot sends the same EFS script under the same limits, and its home
// commands under the home's.
func TestRemountSendsEachScriptUnderItsLimits(t *testing.T) {
	h, f, _ := remountHarness(t)
	_ = f.sweep(context.Background())
	h.ssmc.mu.Lock()
	defer h.ssmc.mu.Unlock()
	efs := 0
	for _, in := range h.ssmc.sent {
		lines := in.Parameters["commands"]
		want := "300"
		if strings.Contains(lines[len(lines)-1], "mount -t efs") {
			want = "600"
			efs++
		}
		if got := in.Parameters["executionTimeout"]; len(got) != 1 || got[0] != want {
			t.Errorf("%q: executionTimeout = %q, want %s", slotCommandLabel(lines[len(lines)-1]), got, want)
		}
	}
	if efs != 1 {
		t.Fatalf("EFS mounts sent = %d, want 1", efs)
	}
}

// lostOnce answers the first SendCommand of a command containing hold the way a lost answer
// looks (a server fault) after the fake has taken it, or, with dial set, the way a
// connection that was never opened does (and takes nothing).
type lostOnce struct {
	*fakeSSMCmd
	hold string
	dial bool
	done atomic.Bool
}

func (s *lostOnce) SendCommand(ctx context.Context, in *ssm.SendCommandInput, opts ...func(*ssm.Options)) (*ssm.SendCommandOutput, error) {
	lines := in.Parameters["commands"]
	if !strings.Contains(lines[len(lines)-1], s.hold) || s.done.Swap(true) {
		return s.fakeSSMCmd.SendCommand(ctx, in, opts...)
	}
	if s.dial {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	}
	if _, err := s.fakeSSMCmd.SendCommand(ctx, in, opts...); err != nil {
		return nil, err
	}
	return nil, &smithy.GenericAPIError{Code: "InternalServerError", Fault: smithy.FaultServer}
}

// Under a lock, a send that may have run unseen — its answer lost, or SSM's delivery timed
// out — is not followed by another until it can no longer run: neither the same command
// again nor whatever the caller does next under the lock. A connection that never opened
// sent nothing and is retried at once.
func TestECSEC2MaybeRunSendIsWaitedOutUnderALock(t *testing.T) {
	deliveryTimedOut := func(id string) *ssm.GetCommandInvocationOutput {
		if strings.HasSuffix(id, "#1") {
			return &ssm.GetCommandInvocationOutput{Status: ssmtypes.CommandInvocationStatusTimedOut,
				StatusDetails: aws.String("Delivery Timed Out")}
		}
		return nil
	}
	for name, tc := range map[string]struct {
		lost       bool
		dial       bool
		invocation func(string) *ssm.GetCommandInvocationOutput
		waitsOut   bool
	}{
		"answer lost":        {lost: true, waitsOut: true},
		"delivery timed out": {invocation: deliveryTimedOut, waitsOut: true},
		"never connected":    {lost: true, dial: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newEC2Harness(t)
			t.Cleanup(func() { homeMountLocks.Delete("af-ws-acme-alice"); homeDetachLocks.Delete("af-ws-acme-alice") })
			num := &numberedSSM{fakeSSMCmd: h.ssmc}
			h.rt.ssmc = num
			if tc.lost {
				h.rt.ssmc = &lostOnce{fakeSSMCmd: h.ssmc, hold: "af-umount", dial: tc.dial}
			}
			h.ssmc.invocation = tc.invocation
			// The clock moves only by the waits, and each send is stamped by it, so what is
			// checked is when the next send went out.
			t0 := time.Now()
			var elapsed atomic.Int64
			h.rt.now = func() time.Time { return t0.Add(time.Duration(elapsed.Load())) }
			h.rt.sleep = func(_ context.Context, d time.Duration) error { elapsed.Add(int64(d)); return nil }
			var sentAt []time.Time
			h.ssmc.onSend = func(string) { sentAt = append(sentAt, h.rt.now()) }
			lctx, unlock, err := h.rt.lockHome(context.Background(), homeLockMount)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			if err := h.rt.runOnSlot(lctx, "i-hot", "af-umount /af-home/M-1"); err != nil {
				t.Fatalf("runOnSlot = %v, want the later send's success", err)
			}
			_, unknownUntil := homeGuardOf(lctx).open()
			last := sentAt[len(sentAt)-1]
			if tc.dial {
				if last.Sub(t0) > 3*time.Second || !unknownUntil.IsZero() {
					t.Errorf("sent %s on, unknown until %v: a send that never connected was taken as possibly run",
						last.Sub(t0), unknownUntil)
				}
				return
			}
			if len(sentAt) != 2 {
				t.Fatalf("sends = %d, want 2", len(sentAt))
			}
			start := sentStart(t, h.ssmc.sent[0])
			until := start.Add(h.rt.slotCommandRunBound(homeCommandLimits) + slotClockSkew)
			if last.Before(until.Add(-time.Second)) {
				t.Errorf("sent again %s on; the first could run until %s on", last.Sub(t0), until.Sub(t0))
			}
		})
	}
}

// A context that has already ended sends nothing, and leaves nothing for the lock to wait for.
func TestECSEC2EndedContextSendsNothing(t *testing.T) {
	h := newEC2Harness(t)
	t.Cleanup(func() { homeMountLocks.Delete("af-ws-acme-alice"); homeDetachLocks.Delete("af-ws-acme-alice") })
	lctx, unlock, err := h.rt.lockHome(context.Background(), homeLockMount)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithCancel(lctx)
	cancel()
	err = h.rt.runOnSlot(ctx, "i-hot", "af-umount /af-home/M-1")
	if !errors.Is(err, errSlotCommandNotSent) {
		t.Errorf("runOnSlot = %v, want errSlotCommandNotSent", err)
	}
	cmds, unknownUntil := homeGuardOf(lctx).open()
	if n := len(h.ssmc.sent); n != 0 || len(cmds) != 0 || !unknownUntil.IsZero() {
		t.Errorf("sends %d, recorded %v, unknown until %v; want nothing", n, cmds, unknownUntil)
	}
}

// pendingSSM keeps every command containing hold Pending: an agent that is away.
type pendingSSM struct {
	*fakeSSMCmd
	hold string
}

func (s *pendingSSM) GetCommandInvocation(ctx context.Context, in *ssm.GetCommandInvocationInput, opts ...func(*ssm.Options)) (*ssm.GetCommandInvocationOutput, error) {
	if strings.Contains(aws.ToString(in.CommandId), s.hold) {
		return &ssm.GetCommandInvocationOutput{Status: ssmtypes.CommandInvocationStatusPending}, nil
	}
	return s.fakeSSMCmd.GetCommandInvocation(ctx, in, opts...)
}

// A mount left Pending keeps the home's lease, renewed, well past the lease's own length,
// and gives it up once its bounds have passed although it was never seen ending: from then
// on it can no longer run, so another replica's release may umount and detach.
func TestECSEC2PendingMountKeepsTheLeaseUntilItsBounds(t *testing.T) {
	ctx := context.Background()
	h, a, b, _ := twoReplicas(t)
	homeOnSlot(h)
	a.ssmc = &pendingSSM{fakeSSMCmd: h.ssmc, hold: "af-mount"}
	a.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	a.leaseTTL = 150 * time.Millisecond
	a.clockSkew = time.Millisecond
	a.runBound = 900 * time.Millisecond

	mctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	err := a.mountHome(mctx, ec2Placement{volumeID: "vol-1", instanceID: "i-hot"})
	cancel()
	if err == nil {
		t.Fatal("mountHome returned nil although its af-mount never left Pending")
	}
	sent := time.Now()
	released := make(chan error, 1)
	go func() { released <- b.releaseSlot(ctx) }()
	time.Sleep(500 * time.Millisecond) // more than three leases
	if calls := ec2Calls(h); firstCall(calls, "SSM af-umount") >= 0 || firstCall(calls, "DetachVolume") >= 0 {
		t.Fatalf("B's release ran while A's af-mount could still start: %q", calls)
	}
	select {
	case err := <-released:
		if err != nil {
			t.Fatalf("B's release after A's mount's bounds: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("B's release never ran after A's mount's bounds passed")
	}
	if d := time.Since(sent); d < a.runBound {
		t.Errorf("B's release ran %s after the mount; its bounds were at least %s", d, a.runBound)
	}
	calls := ec2Calls(h)
	if mount, umount, detach := firstCall(calls, "SSM af-mount"), firstCall(calls, "SSM af-umount"), firstCall(calls, "DetachVolume"); !(mount < umount && umount < detach) {
		t.Fatalf("want A's mount, then B's umount, then its detach: %q", calls)
	}
}

// Without a lease the process-local lock is kept the same way, by the clock: past the five
// minutes a lock was once kept for, and until the command's bounds.
func TestECSEC2PendingMountKeepsTheLocalLockUntilItsBounds(t *testing.T) {
	ctx := context.Background()
	h := newEC2Harness(t)
	homeOnSlot(h)
	t.Cleanup(func() { homeMountLocks.Delete("af-ws-acme-alice"); homeDetachLocks.Delete("af-ws-acme-alice") })
	rt := h.rt
	rt.ssmc = &pendingSSM{fakeSSMCmd: h.ssmc, hold: "af-mount"}
	rt.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	rt.leasePoll = 2 * time.Millisecond
	var skew atomic.Int64
	rt.now = func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }

	mctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	err := rt.mountHome(mctx, ec2Placement{volumeID: "vol-1", instanceID: "i-hot"})
	cancel()
	if err == nil {
		t.Fatal("mountHome returned nil although its af-mount never left Pending")
	}
	released := make(chan error, 1)
	go func() {
		_, unlock, err := rt.lockHome(ctx, homeLockMount)
		if err == nil {
			unlock()
		}
		released <- err
	}()
	// Start + run bound + skew is 30s + 5m30s + 5s after the send.
	skew.Store(int64(6 * time.Minute))
	select {
	case err := <-released:
		t.Fatalf("the lock was taken (%v) six minutes after a mount that could still run", err)
	case <-time.After(150 * time.Millisecond):
	}
	skew.Store(int64(6*time.Minute + 10*time.Second))
	select {
	case err := <-released:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the lock was never given back after the mount's bounds passed")
	}
}

// lostAnswerSSM answers every SendCommand with a server fault: the command may have been
// accepted under an id nobody knows.
type lostAnswerSSM struct{ *fakeSSMCmd }

func (lostAnswerSSM) SendCommand(context.Context, *ssm.SendCommandInput, ...func(*ssm.Options)) (*ssm.SendCommandOutput, error) {
	return nil, &smithy.GenericAPIError{Code: "InternalServerError", Fault: smithy.FaultServer}
}

// A send whose answer was lost cannot be asked about, so its lock is kept until its bounds
// have passed, and given back then.
func TestECSEC2LostSendAnswerKeepsTheLockUntilItsBounds(t *testing.T) {
	ctx := context.Background()
	h := newEC2Harness(t)
	t.Cleanup(func() { homeMountLocks.Delete("af-ws-acme-alice"); homeDetachLocks.Delete("af-ws-acme-alice") })
	rt := h.rt
	rt.ssmc = lostAnswerSSM{h.ssmc}
	rt.leasePoll = 2 * time.Millisecond
	var skew atomic.Int64
	rt.now = func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }

	lctx, unlock, err := rt.lockHome(ctx, homeLockMount)
	if err != nil {
		t.Fatal(err)
	}
	sctx, cancel := context.WithCancel(lctx)
	rt.sleep = func(context.Context, time.Duration) error { cancel(); return context.Canceled }
	err = rt.runOnSlot(sctx, "i-hot", "af-mount vol-1 /af-home/M-1 --mkfs")
	if err == nil || errors.Is(err, errSlotCommandNotSent) {
		t.Fatalf("runOnSlot = %v, want an error that may have sent the command", err)
	}
	unlock()
	released := make(chan error, 1)
	go func() {
		_, unlock, err := rt.lockHome(ctx, homeLockMount)
		if err == nil {
			unlock()
		}
		released <- err
	}()
	skew.Store(int64(6 * time.Minute))
	select {
	case err := <-released:
		t.Fatalf("the lock was taken (%v) while the lost send could still run", err)
	case <-time.After(150 * time.Millisecond):
	}
	skew.Store(int64(6*time.Minute + 10*time.Second))
	select {
	case err := <-released:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the lock was never given back after the lost send's bounds passed")
	}
}

// hungSSM never answers GetCommandInvocation for a command containing hold: the call
// returns only when its context ends.
type hungSSM struct {
	*fakeSSMCmd
	hold string
}

func (s *hungSSM) GetCommandInvocation(ctx context.Context, in *ssm.GetCommandInvocationInput, opts ...func(*ssm.Options)) (*ssm.GetCommandInvocationOutput, error) {
	if strings.Contains(aws.ToString(in.CommandId), s.hold) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return s.fakeSSMCmd.GetCommandInvocation(ctx, in, opts...)
}

// An SSM API that stops answering does not keep the lease, renewed, past the command's
// bounds: each poll is cut off at them.
func TestECSEC2HungInvocationPollDoesNotKeepTheLease(t *testing.T) {
	ctx := context.Background()
	h, a, b, _ := twoReplicas(t)
	homeOnSlot(h)
	a.ssmc = &hungSSM{fakeSSMCmd: h.ssmc, hold: "af-mount"}
	a.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	a.leaseTTL = 150 * time.Millisecond
	a.clockSkew = time.Millisecond
	a.runBound = 600 * time.Millisecond

	mctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	err := a.mountHome(mctx, ec2Placement{volumeID: "vol-1", instanceID: "i-hot"})
	cancel()
	if err == nil {
		t.Fatal("mountHome returned nil although its af-mount was never answered for")
	}
	released := make(chan error, 1)
	go func() { released <- b.releaseSlot(ctx) }()
	select {
	case err := <-released:
		if err != nil {
			t.Fatalf("B's release after A's mount's bounds: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("B's release never ran: a hung poll kept A's lease past the mount's bounds")
	}
}

// fakeDate is a PATH directory whose `date` prints at as the time.
func fakeDate(t *testing.T, at time.Time) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\necho " + strconv.FormatInt(at.Unix(), 10) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "date"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The payload a CP sent before it died, delivered while the next holder's release is
// between its umount and its detach, does nothing on the slot: its start was drawn in to the
// dead CP's lease, which the next holder can only have taken after. Run with the slot's
// clock right and with it behind by the whole skew.
func TestECSEC2LateMountFromADeadCPDoesNothing(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	ctx := context.Background()
	h, a, b, st := twoReplicas(t)
	homeOnSlot(h)
	a.ssmc = &pendingSSM{fakeSSMCmd: h.ssmc, hold: "af-mount"}
	a.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	a.leaseTTL = time.Second
	a.clockSkew = 500 * time.Millisecond
	// A dies: from here on no renewal of the mount lock is confirmed, so its lease lapses.
	st.renewals = func(_ context.Context, name, _ string) (bool, error) {
		if strings.HasPrefix(name, homeLockMount) {
			return false, errors.New("the CP is gone")
		}
		return true, nil
	}

	mctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	err = a.mountHome(mctx, ec2Placement{volumeID: "vol-1", instanceID: "i-hot"})
	cancel()
	if err == nil {
		t.Fatal("mountHome returned nil although its af-mount never left Pending")
	}
	h.ssmc.mu.Lock()
	late := h.ssmc.sent[0].Parameters["commands"]
	h.ssmc.mu.Unlock()
	if !strings.Contains(late[1], "af-mount") {
		t.Fatalf("the first command sent is %q, want A's af-mount", late[1])
	}
	payload := late[0] + "\necho MOUNTED\n"

	ran := 0
	h.ssmc.onSend = func(cmd string) {
		if !strings.HasPrefix(cmd, "af-umount") {
			return
		}
		now := time.Now()
		for name, slot := range map[string]time.Time{"clock right": now, "clock behind by the skew": now.Add(-a.clockSkew)} {
			ran++
			c := exec.Command(sh, "-c", payload)
			c.Env = []string{"PATH=" + fakeDate(t, slot)}
			out, err := c.Output()
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ExitCode() != slotCommandExpiredCode || strings.Contains(string(out), "MOUNTED") {
				t.Errorf("%s: A's late af-mount during B's release: %v, stdout %q; want it refused", name, err, out)
			}
		}
	}
	if err := b.releaseSlot(ctx); err != nil {
		t.Fatalf("B's release: %v", err)
	}
	if ran == 0 {
		t.Fatal("B's release sent no af-umount")
	}
	if calls := ec2Calls(h); firstCall(calls, "DetachVolume") < 0 {
		t.Fatalf("B's release did not detach: %q", calls)
	}
}

// A command SSM reported undelivered may have run: when the sends after it are all refused,
// the error does not claim that nothing was sent.
func TestECSEC2DeliveryTimeoutCountsAsMaybeSent(t *testing.T) {
	h := newEC2Harness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.ssmc.invocation = func(string) *ssm.GetCommandInvocationOutput {
		return &ssm.GetCommandInvocationOutput{Status: ssmtypes.CommandInvocationStatusTimedOut,
			StatusDetails: aws.String("Delivery Timed Out")}
	}
	var sends atomic.Int32
	h.ssmc.refuse = func(string) bool {
		if sends.Add(1) == 1 {
			return false
		}
		cancel() // the slot's agent is gone, and the caller gives up
		return true
	}
	h.rt.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	err := h.rt.runOnSlot(ctx, "i-hot", "af-umount /af-home/M-1")
	if err == nil || errors.Is(err, errSlotCommandNotSent) {
		t.Fatalf("runOnSlot = %v, want an error that leaves the first send possibly run", err)
	}
}
