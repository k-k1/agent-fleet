package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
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
				// twoReplicas for its keys in the process-wide lock maps: a lock made in one
				// bubble cannot be used in another.
				h, _, _, _ := twoReplicas(t)
				wedgeSlot(h)
				h.rt.pool.slotLostAfter = 5 * time.Minute
				h.rt.bg = backgroundWithin(10 * time.Minute) // the default of AF_ECS_EC2_WAIT_SEC
				h.ec2.addSlot("i-good", "ap-northeast-1a", "m7i.large", true, false)
				h.ci.registered["i-good"] = true
				if !tc.stops {
					h.rt.ec2 = neverStops{h.ec2, h}
				}
				t.Cleanup(func() { h.rt.setPhase("") })
				goneAfterTheFirstLook(h)

				ctx, cancel := context.WithCancel(context.Background())
				began := time.Now()
				// Looked at from the waiting goroutine itself: the fakes hand out what they store,
				// so a read beside it would be a race.
				waiting, gaveUp := "", false
				h.rt.sleep = func(c context.Context, d time.Duration) error {
					if waiting == "" && time.Since(began) >= time.Minute {
						waiting, gaveUp = h.rt.State(context.Background()), callIndex(h, "StopInstances") >= 0
					}
					return sleepCtx(c, d)
				}
				err := h.rt.Start(ctx)
				cancel() // the handler has answered
				if err != nil {
					t.Fatalf("Start: %v", err)
				}
				if took := time.Since(began); took > 5*time.Second {
					t.Errorf("Start answered after %s", took)
				}

				time.Sleep(30 * time.Minute)
				synctest.Wait()
				if waiting != "starting" || gaveUp {
					t.Errorf("after a minute: state %q, the slot given up %v: want starting and the slot waited for", waiting, gaveUp)
				}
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

// firstUpdateFails is an ECS whose first UpdateService, the move to the new revision, fails.
type firstUpdateFails struct {
	ecsAPI
	failed bool
}

func (w *firstUpdateFails) UpdateService(ctx context.Context, in *ecs.UpdateServiceInput, o ...func(*ecs.Options)) (*ecs.UpdateServiceOutput, error) {
	if !w.failed {
		w.failed = true
		return nil, errors.New("throttled")
	}
	return w.ecsAPI.UpdateService(ctx, in, o...)
}

// A look that says nothing lasting about the slot (the agent reconnects, the call fails, the
// client hangs up during it) costs the hand-over alone: the Start ends on the same slot, and
// goes on from what the request did to the service instead of doing it again.
func TestECSEC2StartFinishesOnASlotThatCameBack(t *testing.T) {
	for name, second := range map[string]func(h *ec2Harness, hangUp func()){
		"the agent reconnects": func(h *ec2Harness, _ func()) { h.ci.registered["i-hot"] = false },
		"the look fails":       func(h *ec2Harness, _ func()) { h.ci.describeErr = errors.New("throttled") },
		"the client hangs up":  func(h *ec2Harness, hangUp func()) { h.ci.describeErr = context.Canceled; hangUp() },
	} {
		for _, pointed := range []bool{true, false} {
			t.Run(name+map[bool]string{true: "", false: ", the service not moved yet"}[pointed], func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				h := newEC2Harness(t)
				homeOnSlot(h)
				h.ecs.services["af-ws-acme-alice"] = ecstypes.Service{
					Status: aws.String("ACTIVE"), DesiredCount: 0, TaskDefinition: aws.String("arn:task/old:1"),
				}
				if !pointed {
					h.rt.base.ecs = &firstUpdateFails{ecsAPI: h.ecs}
				}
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
				byRequest := len(h.ecs.updateCalls)
				if want := map[bool]int{true: 1, false: 0}[pointed]; byRequest != want {
					t.Fatalf("positive control: %d service updates by the request, want %d", byRequest, want)
				}
				h.runDeferred(context.Background())

				if on := attachedInstance(h.ec2.volumes["vol-1"]); on != "i-hot" {
					t.Errorf("home on %q, want i-hot", on)
				}
				if callIndex(h, "StopInstances") >= 0 {
					t.Errorf("the slot was stopped: %q", h.ec2.calls)
				}
				if n := len(h.ecs.regCalls); n != 1 {
					t.Errorf("%d task definitions registered, want 1", n)
				}
				svc := h.ecs.services["af-ws-acme-alice"]
				if got := aws.ToString(svc.TaskDefinition); got == "arn:task/old:1" || h.ecs.taskDefs[got] == nil || svc.DesiredCount != 1 {
					t.Errorf("service on %q at %d, want the registered revision at 1", got, svc.DesiredCount)
				}
				late := h.ecs.updateCalls[byRequest:]
				if len(late) != 1 {
					t.Fatalf("%d service updates in the background, want 1", len(late))
				}
				// A service already moved takes the count alone: a second deployment would retire
				// the one that has just been made.
				if moved := late[0].TaskDefinition != nil; moved == pointed || late[0].ForceNewDeployment == pointed {
					t.Errorf("the background update names a revision: %v, forces a deployment: %v; the request had moved the service: %v",
						moved, late[0].ForceNewDeployment, pointed)
				}
				if phase := h.rt.BootPhase(); phase != "" {
					t.Errorf("phase = %q after the Start ended", phase)
				}
			})
		}
	}
}

// A cluster that does not answer says nothing about the slot, which may be healthy. The Start
// ends with that reason and leaves the slot and the home alone, whether the polls run out
// first or, where each failing look takes long, the background budget.
func TestECSEC2StartGivesUpNoSlotItCouldNotLookAt(t *testing.T) {
	for _, tc := range []struct {
		name string
		look time.Duration
		ends error
	}{{"the polls run out", 0, nil}, {"the budget runs out", 10 * time.Second, context.DeadlineExceeded}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// twoReplicas: see TestECSEC2StartHandsOverASlotThatLeftTheCluster.
				h, _, _, _ := twoReplicas(t)
				wedgeSlot(h)
				h.rt.pool.slotLostAfter = 5 * time.Minute
				h.rt.ec2 = neverStops{h.ec2, h} // refuses to drop a claim on an ended context
				var ended error
				h.rt.sleep = func(c context.Context, d time.Duration) error {
					ended = sleepCtx(c, d)
					return ended
				}
				h.rt.bg = backgroundWithin(10 * time.Minute) // the default of AF_ECS_EC2_WAIT_SEC
				t.Cleanup(func() { h.rt.setPhase("") })
				h.ci.registered["i-dead"] = true
				looks := 0
				h.ci.onDescribeCI = func() {
					if looks++; looks > 1 {
						h.ci.describeErr = errors.New("AccessDeniedException")
					}
					if looks > 2 { // the background's
						time.Sleep(tc.look)
					}
				}
				if err := h.rt.Start(context.Background()); err != nil {
					t.Fatalf("Start: %v", err)
				}
				time.Sleep(30 * time.Minute)
				synctest.Wait()

				if looks < 3 || !errors.Is(ended, tc.ends) {
					t.Fatalf("positive control: %d looks, the last wait ended with %v, want %v", looks, ended, tc.ends)
				}
				if callIndex(h, "StopInstances") >= 0 || callIndex(h, "DetachVolume") >= 0 || len(h.ci.deregistered) > 0 {
					t.Errorf("the slot was given up: %q, deregistered %v", h.ec2.calls, h.ci.deregistered)
				}
				if role := instTag(h, "i-dead", EC2TagRole); role != ec2RoleSlot {
					t.Errorf("af-role = %q, want %q", role, ec2RoleSlot)
				}
				if got := ec2TagValue(h.ec2.volumes["vol-1"].Tags, EC2TagClaim); got != "" {
					t.Errorf("the claim on %s was kept, so the member cannot start again", got)
				}
				if phase := h.rt.BootPhase(); !strings.HasPrefix(phase, blockedPhasePrefix+registrationUnknownWhy) {
					t.Errorf("phase = %q, want the reason", phase)
				}
			})
		})
	}
}

// stopAfterRead is a lease store that runs stop once, right after the nth read of the start
// count made outside a lock (a Stop needs the lock itself). That read answers the old count.
type stopAfterRead struct {
	*fakeLeaseStore
	n    int
	stop func()
}

func (s *stopAfterRead) CPCounter(ctx context.Context, name string) (int64, error) {
	got, err := s.fakeLeaseStore.CPCounter(ctx, name)
	if homeGuardOf(ctx) == nil && s.stop != nil {
		if s.n--; s.n == 0 {
			stop := s.stop
			s.stop = nil
			stop()
		}
	}
	return got, err
}

// A Stop may land between any look at the start count and the step that follows it. It clears
// the phase once, so the background half must write none after it: the Console shows a stopped
// workspace that has one as preparing.
func TestECSEC2StopAfterTheHandOverLeavesNoPhase(t *testing.T) {
	ctx := context.Background()
	for n := 1; ; n++ {
		h := newEC2Harness(t)
		homeOnSlot(h)
		st := &stopAfterRead{fakeLeaseStore: newFakeLeaseStore()}
		h.rt.leases = st
		looks := 0
		h.ci.onDescribeCI = func() {
			looks++
			h.ci.registered["i-hot"] = looks != 2
		}
		h.ci.registered["i-hot"] = true
		if err := h.rt.Start(ctx); err != nil {
			t.Fatal(err)
		}
		if len(h.deferred) != 1 {
			t.Fatalf("positive control: %d background steps, want 1", len(h.deferred))
		}
		st.n, st.stop = n, func() {
			if err := h.rt.Stop(ctx); err != nil {
				t.Error(err)
			}
		}
		h.runDeferred(ctx)
		if st.stop != nil {
			if n < 4 {
				t.Errorf("positive control: only %d reads of the start count", n-1)
			}
			return // n is past the last read
		}
		if phase := h.rt.BootPhase(); phase != "" {
			t.Errorf("a Stop after read %d: phase = %q, want none", n, phase)
		}
		if got := h.rt.State(ctx); got != "stopped" {
			t.Errorf("a Stop after read %d: state = %q, want stopped", n, got)
		}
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
