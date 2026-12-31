package runtime

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// startFailsToMount runs a Start whose home cannot be mounted on a running slot, and then the
// background half, which quarantines that slot.
func startFailsToMount(t *testing.T, ctx context.Context, h *ec2Harness) {
	t.Helper()
	if err := h.rt.Start(ctx); err == nil {
		t.Fatal("Start returned nil although the home could not be mounted")
	}
	h.runDeferred(ctx)
}

// SSM never answers the unmount, so the quarantine takes over a minute. The member gets the
// mount error at once and the workspace reads starting until the slot is out of the pool.
func TestECSEC2FailedMountAnswersBeforeTheQuarantine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, a, _, _ := twoReplicas(t)
		homeOnSlot(h)
		h.ci.registered["i-hot"] = true
		h.ssmc.fail["af-mount"] = true
		h.ssmc.status = func(cmd string) string {
			if strings.HasPrefix(cmd, "af-umount ") {
				return "InProgress"
			}
			return ""
		}
		a.sleep = sleepCtx
		a.leasePoll = time.Second
		a.bg = backgroundWithin(10 * time.Minute)

		ctx, cancel := context.WithCancel(context.Background())
		began := time.Now()
		err := a.Start(ctx)
		cancel() // the handler has answered
		if err == nil || !strings.Contains(err.Error(), "mount home on i-hot") {
			t.Fatalf("err = %v, want the failed mount", err)
		}
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("Start answered after %s", took)
		}

		ctx = context.Background()
		time.Sleep(30 * time.Second)
		synctest.Wait()
		if got := a.State(ctx); got != "starting" {
			t.Errorf("state = %q during the quarantine, want starting", got)
		}
		sent := len(ssmCommands(h, "af-mount "))
		if err := a.Start(ctx); err != nil {
			t.Errorf("a Start during the quarantine: %v", err)
		}
		if got := len(ssmCommands(h, "af-mount ")); got != sent {
			t.Error("a Start during the quarantine mounted on the slot again")
		}

		time.Sleep(quarantineUmountBudget + 30*time.Second)
		synctest.Wait()
		if got := instTag(h, "i-hot", EC2TagRole); got != ec2RoleQuarantined {
			t.Errorf("af-role = %q, want quarantined", got)
		}
		if firstCall(ec2Calls(h), "StopInstances i-hot") < 0 {
			t.Errorf("the slot was not stopped: %q", ec2Calls(h))
		}
		if got := a.State(ctx); got != "stopped" {
			t.Errorf("state = %q after the quarantine, want stopped", got)
		}
		time.Sleep(15 * time.Minute) // lets the lock's own wait for the command end
	})
}

// A mount that fails in the background half is quarantined there, not handed off once more.
func TestECSEC2FailedMountInTheBackgroundQuarantinesTheSlot(t *testing.T) {
	ctx := context.Background()
	h := newEC2Harness(t)
	h.ec2.addHomeVolume("vol-1", "M-1", "af-ws-acme-alice", "ap-northeast-1a")
	h.ec2.addSlot("i-bad", "ap-northeast-1a", "m7i.large", true, false)
	h.ssmc.fail["af-mount"] = true
	if err := h.rt.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.deferred) != 1 {
		t.Fatalf("positive control: %d background steps, want 1", len(h.deferred))
	}
	h.ci.registered["i-bad"] = true
	h.runDeferred(ctx)
	if got := instTag(h, "i-bad", EC2TagRole); got != ec2RoleQuarantined {
		t.Errorf("af-role = %q, want quarantined", got)
	}
	if why := instTag(h, "i-bad", ec2TagQuarantineReason); why == "" || strings.HasPrefix(why, "mount home on") {
		t.Errorf("reason = %q, want the cause alone", why)
	}
	if st := h.ec2.instances["i-bad"].State; st == nil || st.Name != ec2types.InstanceStateNameStopped {
		t.Errorf("state = %v, want stopped", st)
	}
	if got := ec2TagValue(h.ec2.volumes["vol-1"].Tags, EC2TagClaim); got != "" {
		t.Errorf("the claim on %s was kept", got)
	}
	if len(h.deferred) != 0 {
		t.Errorf("%d more background steps", len(h.deferred))
	}
}

// A Stop between the answer and the quarantine takes the slot over: the late half leaves it.
func TestECSEC2StopBeforeTheQuarantineKeepsTheSlot(t *testing.T) {
	ctx := context.Background()
	h := newEC2Harness(t)
	homeOnSlot(h)
	h.ci.registered["i-hot"] = true
	h.ssmc.fail["af-mount"] = true
	if err := h.rt.Start(ctx); err == nil {
		t.Fatal("Start returned nil although the home could not be mounted")
	}
	if len(h.deferred) != 1 {
		t.Fatalf("positive control: %d background steps, want 1", len(h.deferred))
	}
	if err := h.rt.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	h.runDeferred(ctx)
	if got := instTag(h, "i-hot", EC2TagRole); got != ec2RoleSlot {
		t.Errorf("af-role = %q, want the slot untouched", got)
	}
	if firstCall(ec2Calls(h), "StopInstances") >= 0 || firstCall(ec2Calls(h), "DetachVolume") >= 0 {
		t.Errorf("tore down a slot after a Stop: %q", ec2Calls(h))
	}
}

func ssmCommands(h *ec2Harness, prefix string) []string {
	h.ssmc.mu.Lock()
	defer h.ssmc.mu.Unlock()
	var out []string
	for _, c := range h.ssmc.commands {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}
