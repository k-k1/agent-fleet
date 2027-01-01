package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// goneAfterTheFirstLook makes the slot of wedgedSlotHarness answer placeHome's look at the
// cluster and no later one, so the request goes on to launch and finds it gone there.
func goneAfterTheFirstLook(h *ec2Harness) {
	looks := 0
	h.ci.onDescribeCI = func() {
		looks++
		h.ci.registered["i-dead"] = looks == 1
	}
}

// The ingress cuts a request after 60s and the wait for a registration takes minutes. So the
// request hands over at its first look, and what becomes of the slot does not depend on the
// request living on.
func TestECSEC2StartHandsOverASlotThatLeftTheCluster(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stops bool // the lost slot reaches `stopped`, so the home can be moved
	}{{"the slot is replaced", true}, {"the home cannot be moved", false}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := wedgedSlotHarness(t)
				h.rt.pool.slotLostAfter = 5 * time.Minute
				h.rt.sleep = sleepCtx
				h.rt.bg = backgroundWithin(30 * time.Minute)
				h.ec2.addSlot("i-good", "ap-northeast-1a", "m7i.large", true, false)
				h.ci.registered["i-good"] = true
				if !tc.stops {
					h.rt.ec2 = neverStops{h.ec2, h}
				}
				t.Cleanup(func() { h.rt.setPhase("") })
				goneAfterTheFirstLook(h)

				ctx, cancel := context.WithCancel(context.Background())
				began := time.Now()
				err := h.rt.Start(ctx)
				cancel() // the handler has answered
				if err != nil {
					t.Fatalf("Start: %v", err)
				}
				if took := time.Since(began); took > 5*time.Second {
					t.Errorf("Start answered after %s", took)
				}

				ctx = context.Background()
				time.Sleep(time.Minute)
				synctest.Wait()
				if got := h.rt.State(ctx); got != "starting" {
					t.Errorf("state = %q while the slot is waited for, want starting", got)
				}
				if callIndex(h, "StopInstances") >= 0 {
					t.Errorf("the slot was given up within a minute: %q", h.ec2.calls)
				}

				time.Sleep(29 * time.Minute)
				synctest.Wait()
				if got := ec2TagValue(h.ec2.volumes["vol-1"].Tags, EC2TagClaim); got != "" {
					t.Errorf("the claim on %s was kept", got)
				}
				on, phase := attachedInstance(h.ec2.volumes["vol-1"]), h.rt.BootPhase()
				if tc.stops {
					if on != "i-good" || !scaledUp(h) || phase != "" {
						t.Errorf("home on %q, scaled up %v, phase %q: want the workspace up on i-good", on, scaledUp(h), phase)
					}
				} else if on != "i-dead" || scaledUp(h) || !strings.HasPrefix(phase, blockedPhasePrefix+homeKeptWhy) {
					t.Errorf("home on %q, scaled up %v, phase %q: want it kept on i-dead with the reason", on, scaledUp(h), phase)
				}
			})
		})
	}
}

// A look that says nothing lasting about the slot (the agent reconnects, the call fails, the
// client hangs up during it) costs the hand-over alone: the Start ends on the same slot, with
// the revision the request registered.
func TestECSEC2StartFinishesOnASlotThatCameBack(t *testing.T) {
	for name, second := range map[string]func(h *ec2Harness, hangUp func()){
		"the agent reconnects": func(h *ec2Harness, _ func()) { h.ci.registered["i-hot"] = false },
		"the look fails":       func(h *ec2Harness, _ func()) { h.ci.describeErr = errors.New("throttled") },
		"the client hangs up":  func(h *ec2Harness, hangUp func()) { h.ci.describeErr = context.Canceled; hangUp() },
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			h := newEC2Harness(t)
			homeOnSlot(h)
			h.ci.registered["i-hot"] = true
			looks := 0
			h.ci.onDescribeCI = func() {
				h.ci.registered["i-hot"] = true
				if looks++; looks == 2 {
					second(h, cancel)
				}
			}
			if err := h.rt.Start(ctx); err != nil {
				t.Fatalf("Start: %v", err)
			}
			if len(h.deferred) != 1 || scaledUp(h) {
				t.Fatalf("%d background steps, scaled up %v: want the rest handed over", len(h.deferred), scaledUp(h))
			}
			h.runDeferred(context.Background())
			if on := attachedInstance(h.ec2.volumes["vol-1"]); on != "i-hot" || !scaledUp(h) {
				t.Errorf("home on %q, scaled up %v: want the workspace up on i-hot", on, scaledUp(h))
			}
			if callIndex(h, "StopInstances") >= 0 {
				t.Errorf("the slot was stopped: %q", h.ec2.calls)
			}
			if n := len(h.ecs.regCalls); n != 1 {
				t.Errorf("%d task definitions registered, want 1", n)
			}
			if phase := h.rt.BootPhase(); phase != "" {
				t.Errorf("phase = %q after the Start ended", phase)
			}
		})
	}
}

// A Stop during the look owns the workspace: nothing is handed over.
func TestECSEC2StartHandsNothingOverAfterAStop(t *testing.T) {
	ctx := context.Background()
	h := wedgedSlotHarness(t)
	looks := 0
	h.ci.onDescribeCI = func() {
		looks++
		h.ci.registered["i-dead"] = looks == 1
		if looks == 2 {
			if err := h.rt.Stop(ctx); err != nil {
				t.Error(err)
			}
		}
	}
	if err := h.rt.Start(ctx); !errors.Is(err, errStartSuperseded) {
		t.Errorf("Start = %v, want errStartSuperseded", err)
	}
	if len(h.deferred) != 0 {
		t.Errorf("%d background steps after a Stop", len(h.deferred))
	}
	if got := h.rt.State(ctx); got != "stopped" {
		t.Errorf("state = %q, want stopped", got)
	}
}
