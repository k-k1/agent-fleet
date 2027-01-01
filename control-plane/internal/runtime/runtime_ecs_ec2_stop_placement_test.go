package runtime

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// stopAfterCall stops the workspace once, at the first call named call that comes while a Start
// is counted and armed says so (nil: at once): right after its answer, or for DescribeInstances
// right before it, so that the answer shows what then did.
type stopAfterCall struct {
	ec2API
	t     *testing.T
	h     *ec2Harness
	call  string
	armed func() bool
	then  func() // runs after the Stop
	done  bool
}

func (w *stopAfterCall) fire(call string) {
	if gen, _ := w.h.rt.startGenNow(context.Background()); gen == 0 || w.done || call != w.call || (w.armed != nil && !w.armed()) {
		return
	}
	w.done = true
	if err := w.h.rt.Stop(context.Background()); err != nil {
		w.t.Errorf("Stop: %v", err)
	}
	if w.then != nil {
		w.then()
	}
}

func (w *stopAfterCall) AttachVolume(ctx context.Context, in *ec2.AttachVolumeInput, o ...func(*ec2.Options)) (*ec2.AttachVolumeOutput, error) {
	out, err := w.ec2API.AttachVolume(ctx, in, o...)
	w.fire("AttachVolume")
	return out, err
}

func (w *stopAfterCall) RunInstances(ctx context.Context, in *ec2.RunInstancesInput, o ...func(*ec2.Options)) (*ec2.RunInstancesOutput, error) {
	out, err := w.ec2API.RunInstances(ctx, in, o...)
	w.fire("RunInstances")
	return out, err
}

func (w *stopAfterCall) DescribeVolumes(ctx context.Context, in *ec2.DescribeVolumesInput, o ...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error) {
	out, err := w.ec2API.DescribeVolumes(ctx, in, o...)
	w.fire("DescribeVolumes")
	return out, err
}

func (w *stopAfterCall) DescribeInstances(ctx context.Context, in *ec2.DescribeInstancesInput, o ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	w.fire("DescribeInstances")
	return w.ec2API.DescribeInstances(ctx, in, o...)
}

// claimOn is the slot the claim on alice's home names.
func claimOn(h *ec2Harness) string { return ec2TagValue(h.ec2.volumes["vol-1"].Tags, EC2TagClaim) }

// stopAt puts the Stop in front of the harness' EC2.
func stopAt(t *testing.T, h *ec2Harness, call string) *stopAfterCall {
	t.Helper()
	t.Cleanup(func() { h.rt.setPhase("") })
	w := &stopAfterCall{ec2API: h.ec2, t: t, h: h, call: call}
	h.rt.ec2 = w
	return w
}

// homelessHarness: alice's home is on no slot, and i-hot is free and registered.
func homelessHarness(t *testing.T) *ec2Harness {
	t.Helper()
	h := memberWipeHarness(t)
	h.ec2.instances["i-hot"].BlockDeviceMappings = nil
	homeOff(h)
	return h
}

// wantStopped fails unless the workspace looks as the Stop left it.
func wantStopped(t *testing.T, h *ec2Harness, w *stopAfterCall) {
	t.Helper()
	if !w.done {
		t.Fatal("positive control: the Stop never came")
	}
	if got := claimOn(h); got != "" {
		t.Errorf("the overtaken Start wrote a claim on %s", got)
	}
	if got := h.rt.State(context.Background()); got != "stopped" {
		t.Errorf("State = %q, want stopped", got)
	}
	if phase := h.rt.BootPhase(); phase != "" {
		t.Errorf("phase = %q after the Stop, want none", phase)
	}
	if scaledUp(h) {
		t.Error("the overtaken Start scaled the service up")
	}
}

// Every claim a placement writes is ordered against a Stop: one that lands in front of it
// leaves the workspace stopped, and the next Start is not turned away as already starting.
func TestECSEC2StopDuringThePlacementLeavesNoClaim(t *testing.T) {
	for _, tc := range []struct {
		name  string
		call  string // the Stop lands right after this call
		setup func(t *testing.T) *ec2Harness
	}{
		{"on a free slot", "AttachVolume", homelessHarness},
		{"on the slot it is on", "DescribeVolumes", memberWipeHarness},
		{"on a slot of the wrong size", "DescribeVolumes", func(t *testing.T) *ec2Harness {
			h := memberWipeHarness(t)
			h.rt.instanceType = "m7i.xlarge"
			return h
		}},
		{"on a reclaimed slot", "AttachVolume", func(t *testing.T) *ec2Harness {
			h := homelessHarness(t)
			h.rt.pool.maxSlots = 1
			h.ec2.addHomeVolume("vol-bob", "M-BOB", "af-ws-bob", "ap-northeast-1a")
			h.ec2.attach("vol-bob", "i-hot", time.Now().Add(-3*time.Hour))
			h.ec2.setTag("vol-bob", EC2TagIdleSince, time.Now().Add(-2*time.Hour).UTC().Format(time.RFC3339))
			h.ecs.services["af-ws-bob"] = ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 0}
			return h
		}},
		{"on a slot being launched", "RunInstances", func(t *testing.T) *ec2Harness {
			h := homelessHarness(t)
			delete(h.ec2.instances, "i-hot")
			return h
		}},
		{"on the replacement of a reserved slot", "RunInstances", func(t *testing.T) *ec2Harness {
			return reservedSlotHarness(t, true)
		}},
		{"on the replacement of an outdated slot", "RunInstances", func(t *testing.T) *ec2Harness {
			h, _ := outdatedSlotHarness(t)
			return h
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := tc.setup(t)
			w := stopAt(t, h, tc.call)
			if err := h.rt.Start(ctx); !errors.Is(err, errStartSuperseded) {
				t.Errorf("Start = %v, want errStartSuperseded", err)
			}
			if len(h.deferred) != 0 {
				t.Errorf("the overtaken Start left %d background steps", len(h.deferred))
			}
			wantStopped(t, h, w)

			if err := h.rt.Start(ctx); err != nil {
				t.Fatalf("the Start after the Stop: %v", err)
			}
			if !scaledUp(h) && len(h.deferred) == 0 {
				t.Error("the Start after the Stop did nothing")
			}
		})
	}
}

// The same for the two callers that place a home again in the background half.
func TestECSEC2StopDuringTheReplacementLeavesNoClaim(t *testing.T) {
	lost := func(inline bool) func(t *testing.T) *ec2Harness {
		return func(t *testing.T) *ec2Harness {
			h := wedgedSlotHarness(t)
			h.ec2.addSlot("i-good", "ap-northeast-1a", "m7i.large", true, false)
			h.ci.registered["i-good"] = true
			if inline {
				h.ci.registered["i-dead"] = true
				calls := 0
				h.ci.onDescribeCI = func() {
					if calls++; calls > 1 {
						h.ci.registered["i-dead"] = false
					}
				}
			}
			return h
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T) *ec2Harness
	}{
		{"after a size change", func(t *testing.T) *ec2Harness {
			h := memberWipeHarness(t)
			h.rt.instanceType = "m7i.xlarge"
			h.ec2.addSlot("i-big", "ap-northeast-1a", "m7i.xlarge", true, false)
			h.ci.registered["i-big"] = true
			return h
		}},
		{"after a lost slot found in the background", lost(false)},
		{"after a lost slot found by the request", lost(true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := tc.setup(t)
			w := stopAt(t, h, "AttachVolume")
			if err := h.rt.Start(ctx); err != nil {
				t.Fatal(err)
			}
			if w.done {
				t.Fatal("positive control: the home was placed again on the request")
			}
			h.runDeferred(ctx)
			wantStopped(t, h, w)
		})
	}
}

// A Stop clears the phase once. A placement that goes on past it, here to launch a slot and make
// a home there, must not publish its next step: the Console shows any phase as preparing.
func TestECSEC2StopDuringThePlacementLeavesNoPhase(t *testing.T) {
	ctx := context.Background()
	h := newEC2Harness(t)
	h.ecs.services["af-ws-acme-alice"] = ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 0}
	w := stopAt(t, h, "DescribeVolumes")
	if err := h.rt.Start(ctx); !errors.Is(err, errStartSuperseded) {
		t.Errorf("Start = %v, want errStartSuperseded", err)
	}
	if !w.done || callIndex(h, "RunInstances") < 0 || callIndex(h, "CreateVolume") < 0 {
		t.Fatalf("positive control: stopped = %v, calls %q", w.done, h.ec2.calls)
	}
	if phase := h.rt.BootPhase(); phase != "" {
		t.Errorf("phase = %q after the Stop, want none", phase)
	}
}

// The replacement an overtaken Start launched may already be a newer Start's, whose claim is on
// the same home and so does not show in slotHolder's answer. It is left running.
func TestECSEC2OvertakenStartLeavesItsReplacementToTheNextOne(t *testing.T) {
	ctx := context.Background()
	h := reservedSlotHarness(t, true)
	w := stopAt(t, h, "RunInstances")
	if err := h.rt.Start(ctx); !errors.Is(err, errStartSuperseded) {
		t.Errorf("Start = %v, want errStartSuperseded", err)
	}
	if !w.done || len(terminatedInstances(h)) != 0 {
		t.Fatalf("stopped = %v, terminated %v, want none", w.done, terminatedInstances(h))
	}
	if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-old" {
		t.Errorf("the home is on %q, want it left on i-old", got)
	}
	if err := h.rt.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if got := claimOn(h); got != "i-new1" {
		t.Errorf("the next Start claimed %q, want the slot already launched", got)
	}
}

// A count that cannot be read for a moment does not cost a deferred Start its claim. One that
// stays unreadable may hide a Stop, so nothing is written.
func TestECSEC2PlacementClaimOnAnUnreadCount(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reads int
		want  string
	}{{"back at once", 3, "i-hot"}, {"stays unreadable", 1000, ""}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := homelessHarness(t)
			t.Cleanup(func() { h.rt.setPhase("") })
			h.ci.registered["i-hot"] = false
			st := &countBlinks{fakeLeaseStore: newFakeLeaseStore()}
			h.rt.leases = st
			h.ec2.onAttach = func(string) { h.ec2.onAttach, st.left = nil, tc.reads }
			err := h.rt.Start(ctx)
			if (err == nil) != (tc.want != "") || (err != nil && !errors.Is(err, errStartCountUnknown)) {
				t.Errorf("Start = %v", err)
			}
			if h.ec2.onAttach != nil {
				t.Fatal("positive control: the home was never attached")
			}
			if got := claimOn(h); got != tc.want {
				t.Errorf("claim = %q, want %q", got, tc.want)
			}
		})
	}
}

// ownLocks gives a harness in a synctest bubble locks of its own, and drops them at the end: a
// channel may not be shared across a bubble's edge.
func ownLocks(h *ec2Harness) func() {
	h.rt.replica = "bubble/"
	return func() {
		for _, m := range []*sync.Map{&homeMountLocks, &homeDetachLocks, &claimGenLocks, &startGen} {
			m.Delete(h.rt.localKey())
		}
	}
}

// The count is checked and the claim written in one step: a Stop that comes while the write is
// in flight waits for it, and drops it.
func TestECSEC2PlacementClaimIsSerialisedWithStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		h := homelessHarness(t)
		defer ownLocks(h)()
		h.ci.registered["i-hot"] = false
		defer h.rt.setPhase("")
		release := make(chan struct{})
		inFlight := false
		h.ec2.onCreateTags = func(_ context.Context, in *ec2.CreateTagsInput) {
			if aws.ToString(in.Tags[0].Key) == EC2TagClaim {
				h.ec2.onCreateTags, inFlight = nil, true
				<-release
			}
		}
		go func() {
			if err := h.rt.Start(ctx); err != nil && !errors.Is(err, errStartSuperseded) {
				t.Errorf("Start: %v", err)
			}
		}()
		synctest.Wait()
		if !inFlight {
			t.Fatal("positive control: no claim is being written")
		}
		var stopped atomic.Bool
		go func() {
			if err := h.rt.Stop(ctx); err != nil {
				t.Errorf("Stop: %v", err)
			}
			stopped.Store(true)
		}()
		synctest.Wait()
		if stopped.Load() {
			t.Error("the Stop completed while the claim was being written")
		}
		close(release)
		synctest.Wait()
		if !stopped.Load() {
			t.Fatal("the Stop never completed")
		}
		if got := claimOn(h); got != "" {
			t.Errorf("the claim on %s outlived the Stop", got)
		}
	})
}

// releaseFails is a lease store that fails the next `left` releases.
type releaseFails struct {
	*fakeLeaseStore
	left atomic.Int32
}

func (s *releaseFails) ReleaseCPLease(ctx context.Context, name, holder string) error {
	if s.left.Add(-1) >= 0 {
		return errors.New("store down")
	}
	return s.fakeLeaseStore.ReleaseCPLease(ctx, name, holder)
}

// A lease that could not be given back at once is given back a moment later. Left to its expiry
// it would hold up the next step of the same Start, on the member's request.
func TestECSEC2StartOutlastsAFailedLeaseRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		h := homelessHarness(t)
		defer ownLocks(h)()
		defer h.rt.setPhase("")
		h.ci.registered["i-hot"] = false
		st := &releaseFails{fakeLeaseStore: newFakeLeaseStore()}
		st.left.Store(1)
		h.rt.leases = st
		began := time.Now()
		if err := h.rt.Start(ctx); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(began); took > 10*time.Second {
			t.Errorf("the Start took %s", took)
		}
		if st.left.Load() >= 0 || claimOn(h) != "i-hot" {
			t.Errorf("failures left %d, claim on %q, want i-hot", st.left.Load(), claimOn(h))
		}
		synctest.Wait()
	})
}

// A Stop after the claim ends the move to a replacement slot too: the home stays on the old one,
// and neither slot is terminated.
func TestECSEC2StopAfterTheReplacementClaimEndsTheMove(t *testing.T) {
	for name, setup := range map[string]func(*testing.T) *ec2Harness{
		"reserved": func(t *testing.T) *ec2Harness { return reservedSlotHarness(t, true) },
		"outdated": func(t *testing.T) *ec2Harness { h, _ := outdatedSlotHarness(t); return h },
	} {
		t.Run(name, func(t *testing.T) {
			h := setup(t)
			w := stopAt(t, h, "DescribeInstances")
			w.armed = func() bool { return claimOn(h) != "" }
			if err := h.rt.Start(context.Background()); !errors.Is(err, errStartSuperseded) {
				t.Errorf("Start = %v, want errStartSuperseded", err)
			}
			wantStopped(t, h, w)
			if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-old" {
				t.Errorf("the home is on %q, want it left on i-old", got)
			}
			if got := terminatedInstances(h); len(got) != 0 {
				t.Errorf("terminated %v, want none", got)
			}
		})
	}
}

// An overtaken Start that has to undo its placement leaves a newer Start's alone. Here its slot is
// reserved after the claim, which is what makes it undo.
func TestECSEC2OvertakenStartUndoesNothingOfANewerOne(t *testing.T) {
	reserve := func(h *ec2Harness, id string) {
		h.ec2.setInstanceTag(id, ec2TagSlotReplace, time.Now().UTC().Format(time.RFC3339))
	}
	t.Run("the replacement of a reserved slot", func(t *testing.T) {
		ctx := context.Background()
		h := reservedSlotHarness(t, true)
		w := stopAt(t, h, "DescribeInstances")
		w.armed = func() bool { return claimOn(h) != "" }
		w.then = func() {
			reserve(h, "i-new1")
			if err := h.rt.Start(ctx); err != nil {
				t.Errorf("the newer Start: %v", err)
			}
		}
		if err := h.rt.Start(ctx); !errors.Is(err, errStartSuperseded) {
			t.Errorf("Start = %v, want errStartSuperseded", err)
		}
		if got := claimOn(h); !w.done || got != "i-new2" {
			t.Errorf("stopped = %v, claim on %q, want the newer Start's on i-new2", w.done, got)
		}
		for _, id := range terminatedInstances(h) {
			if id != "i-old" {
				t.Errorf("terminated %s", id)
			}
		}
	})
	t.Run("a free slot", func(t *testing.T) {
		ctx := context.Background()
		h := homelessHarness(t)
		h.ci.registered["i-hot"] = false
		w := stopAt(t, h, "DescribeInstances")
		w.armed = func() bool { return claimOn(h) != "" }
		w.then = func() {
			if err := h.rt.Start(ctx); err != nil {
				t.Errorf("the newer Start: %v", err)
			}
			reserve(h, "i-hot")
		}
		if err := h.rt.Start(ctx); !errors.Is(err, errStartSuperseded) {
			t.Errorf("Start = %v, want errStartSuperseded", err)
		}
		if got := claimOn(h); !w.done || got != "i-hot" {
			t.Errorf("stopped = %v, claim on %q, want the newer Start's on i-hot", w.done, got)
		}
		if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-hot" {
			t.Errorf("the home is on %q, want i-hot, where the newer Start put it", got)
		}
	})
}

// A Stop that runs between the look at the count and the write of a phase has cleared it already,
// so the phase is taken back.
func TestECSEC2PhaseWrittenAcrossAStopIsTakenBack(t *testing.T) {
	ctx := context.Background()
	h := memberWipeHarness(t)
	defer h.rt.setPhase("")
	st := &countHookStore{HomeLeaseStore: newFakeLeaseStore()}
	h.rt.leases = st
	gen, err := h.rt.beginStart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h.rt.setPhaseOfStart(ctx, gen, "slot: creating")
	if got := h.rt.BootPhase(); got != "slot: creating" {
		t.Fatalf("positive control: phase = %q", got)
	}
	stopped := false
	st.hook = func(context.Context) {
		if err := h.rt.Stop(ctx); err != nil {
			t.Error(err)
		}
		stopped = true
	}
	h.rt.setPhaseOfStart(ctx, gen, "home: creating")
	if got := h.rt.BootPhase(); !stopped || got != "" {
		t.Errorf("stopped = %v, phase = %q, want none", stopped, got)
	}
}

// countSteps is a lease store that calls before ahead of, and after behind, the n-th read of the
// start count, counted from 1. What they do reads the count too, and is not counted.
type countSteps struct {
	HomeLeaseStore
	n             int
	busy          bool
	before, after func(n int)
}

func (s *countSteps) CPCounter(ctx context.Context, name string) (int64, error) {
	if s.busy {
		return s.HomeLeaseStore.CPCounter(ctx, name)
	}
	s.n++
	s.busy = true
	defer func() { s.busy = false }()
	if s.before != nil {
		s.before(s.n)
	}
	v, err := s.HomeLeaseStore.CPCounter(ctx, name)
	if s.after != nil {
		s.after(s.n)
	}
	return v, err
}

// A phase of a newer Start is neither overwritten nor taken back, whatever its text.
func TestECSEC2OvertakenStartLeavesTheNewerPhase(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first string // the older Start's phase before, "" for none
		newer string
		late  bool // the newer Start comes between the write and the second look at the count
	}{
		{"before the write, over nothing", "", "home: creating", false},
		{"before the write, over the same text", "preparing", "preparing", false},
		{"after the write, the same text", "preparing", "slot: creating", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := memberWipeHarness(t)
			t.Cleanup(func() { h.rt.setPhase("") })
			st := &countSteps{HomeLeaseStore: newFakeLeaseStore()}
			h.rt.leases = st
			gen, err := h.rt.beginStart(ctx)
			if err != nil {
				t.Fatal(err)
			}
			h.rt.setPhase(tc.first)
			came := false
			newer := func() {
				if err := h.rt.Stop(ctx); err != nil {
					t.Error(err)
				}
				g, err := h.rt.beginStart(ctx)
				if err != nil {
					t.Error(err)
				}
				h.rt.setPhaseOfStart(ctx, g, tc.newer)
				came = true
			}
			if tc.late {
				st.before = func(n int) {
					if n == 2 {
						newer()
					}
				}
			} else {
				st.after = func(n int) {
					if n == 1 {
						newer()
					}
				}
			}
			h.rt.setPhaseOfStart(ctx, gen, "slot: creating")
			if got := h.rt.BootPhase(); !came || got != tc.newer {
				t.Errorf("came = %v, phase = %q, want the newer Start's %q", came, got, tc.newer)
			}
		})
	}
}

// countHookKey carries a hook that hookedCount runs around the reads of one caller alone.
type countHookKey struct{}

type countHook struct {
	n             int
	before, after map[int]func()
	failed        func(n int) bool // the reads that fail
}

type hookedCount struct{ HomeLeaseStore }

func (s hookedCount) CPCounter(ctx context.Context, name string) (int64, error) {
	k, _ := ctx.Value(countHookKey{}).(*countHook)
	if k == nil {
		return s.HomeLeaseStore.CPCounter(ctx, name)
	}
	k.n++
	if f := k.before[k.n]; f != nil {
		f()
	}
	if k.failed != nil && k.failed(k.n) {
		return 0, errors.New("connection reset")
	}
	v, err := s.HomeLeaseStore.CPCounter(ctx, name)
	if f := k.after[k.n]; f != nil {
		f()
	}
	return v, err
}

// An overtaken Start that takes its phase back between the newer one's look and its write does
// not cost the newer one its phase.
func TestECSEC2PhaseSurvivesAnOlderOneTakenBack(t *testing.T) {
	ctx := context.Background()
	h := memberWipeHarness(t)
	t.Cleanup(func() { h.rt.setPhase("") })
	h.rt.leases = hookedCount{newFakeLeaseStore()}
	older, err := h.rt.beginStart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var newer int64
	wrote, goOn, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	a := &countHook{
		after: map[int]func(){1: func() {
			if err := h.rt.Stop(ctx); err != nil {
				t.Error(err)
			}
			if newer, err = h.rt.beginStart(ctx); err != nil {
				t.Error(err)
			}
		}},
		before: map[int]func(){2: func() { close(wrote); <-goOn }},
	}
	go func() {
		defer close(done)
		h.rt.setPhaseOfStart(context.WithValue(ctx, countHookKey{}, a), older, "slot: creating")
	}()
	<-wrote
	if got := h.rt.BootPhase(); got != "slot: creating" {
		t.Fatalf("positive control: phase = %q, want the older Start's", got)
	}
	b := &countHook{after: map[int]func(){1: func() {
		close(goOn)
		<-done
		if got := h.rt.BootPhase(); got != "" {
			t.Errorf("positive control: phase = %q, want it taken back", got)
		}
	}}}
	h.rt.setPhaseOfStart(context.WithValue(ctx, countHookKey{}, b), newer, "home: creating")
	if got := h.rt.BootPhase(); got != "home: creating" {
		t.Errorf("phase = %q, want the newer Start's", got)
	}
}

// slowUndo takes 75 s over the first call of the undo named slow. Like EC2 it has taken the
// request by then: a caller that gives up does not keep it from taking effect.
type slowUndo struct {
	ec2API
	slow string
	then func() // runs when the slow call comes
	seen bool
}

func (w *slowUndo) do(ctx context.Context, call string, apply func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.seen || call != w.slow {
		return apply(ctx)
	}
	w.seen = true
	if w.then != nil {
		go w.then()
	}
	done := make(chan error, 1)
	go func() {
		time.Sleep(75 * time.Second)
		done <- apply(context.WithoutCancel(ctx))
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *slowUndo) TerminateInstances(ctx context.Context, in *ec2.TerminateInstancesInput, o ...func(*ec2.Options)) (out *ec2.TerminateInstancesOutput, err error) {
	err = w.do(ctx, "TerminateInstances", func(c context.Context) error {
		out, err = w.ec2API.TerminateInstances(c, in, o...)
		return err
	})
	return out, err
}

func (w *slowUndo) CreateTags(ctx context.Context, in *ec2.CreateTagsInput, o ...func(*ec2.Options)) (out *ec2.CreateTagsOutput, err error) {
	call := ""
	if aws.ToString(in.Tags[0].Key) == ec2TagSlotRetire {
		call = "CreateTags"
	}
	err = w.do(ctx, call, func(c context.Context) error {
		out, err = w.ec2API.CreateTags(c, in, o...)
		return err
	})
	return out, err
}

func (w *slowUndo) DeleteTags(ctx context.Context, in *ec2.DeleteTagsInput, o ...func(*ec2.Options)) (out *ec2.DeleteTagsOutput, err error) {
	call := ""
	if aws.ToString(in.Tags[0].Key) == EC2TagClaim {
		call = "DeleteTags"
	}
	err = w.do(ctx, call, func(c context.Context) error {
		out, err = w.ec2API.DeleteTags(c, in, o...)
		return err
	})
	return out, err
}

// One slow call while a failed Start undoes its move does not leave the claim, which would keep
// the member from starting again, and does not reach the next Start's. A Stop waits for the
// delete of the claim alone: cut off, it could still land on a claim written later.
func TestECSEC2SlowUndoDropsOnlyItsOwnClaim(t *testing.T) {
	for _, call := range []string{"CreateTags", "DeleteTags", "TerminateInstances"} {
		for _, stop := range []bool{false, true} {
			t.Run(call+map[bool]string{false: "", true: ", with a Stop"}[stop], func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx := context.Background()
					h := reservedSlotHarness(t, true)
					defer ownLocks(h)()
					defer h.rt.setPhase("")
					h.ssmc.fail["af-umount"] = true // the home stays on i-old, so i-new1 is of no use
					w := &slowUndo{ec2API: h.ec2, slow: call}
					h.rt.ec2 = w
					var took atomic.Int64
					if stop {
						w.then = func() {
							began := time.Now()
							if err := h.rt.Stop(ctx); err != nil {
								t.Errorf("Stop: %v", err)
							}
							took.Store(int64(time.Since(began)))
						}
					}
					if err := h.rt.Start(ctx); err == nil {
						t.Error("Start succeeded with the home still on the reserved slot")
					}
					synctest.Wait()
					if !w.seen {
						t.Fatal("positive control: the slow call never came")
					}
					if d := time.Duration(took.Load()); call != "DeleteTags" && d > time.Second {
						t.Errorf("the Stop took %s", d)
					}
					if got := h.rt.State(ctx); claimOn(h) != "" || got != "stopped" {
						t.Errorf("State = %q, claim on %q, want stopped and none", got, claimOn(h))
					}
					if got := attachedInstance(h.ec2.volumes["vol-1"]); got != "i-old" {
						t.Errorf("the home is on %q, want i-old", got)
					}
					if !stop && len(terminatedInstances(h)) != 1 {
						t.Errorf("terminated %v, want i-new1", terminatedInstances(h))
					}

					delete(h.ssmc.fail, "af-umount")
					if err := h.rt.Start(ctx); err != nil {
						t.Fatalf("the next Start: %v", err)
					}
					claimed := claimOn(h)
					time.Sleep(2 * time.Minute)
					if got := claimOn(h); claimed == "" || got != claimed {
						t.Errorf("the next Start's claim on %q became %q", claimed, got)
					}
				})
			})
		}
	}
}

// beforeTerminate calls hook once, right before the first TerminateInstances.
type beforeTerminate struct {
	ec2API
	hook func()
}

func (w *beforeTerminate) TerminateInstances(ctx context.Context, in *ec2.TerminateInstancesInput, o ...func(*ec2.Options)) (*ec2.TerminateInstancesOutput, error) {
	if f := w.hook; f != nil {
		w.hook = nil
		f()
	}
	return w.ec2API.TerminateInstances(ctx, in, o...)
}

// The box a failed Start gives up is fenced with a tag that lifting a reservation does not take
// off, so a newer Start does not adopt it while it is being terminated.
func TestECSEC2GivenUpReplacementIsNotAdopted(t *testing.T) {
	ctx := context.Background()
	h := reservedSlotHarness(t, true)
	t.Cleanup(func() { h.rt.setPhase("") })
	h.ssmc.fail["af-umount"] = true
	came := false
	h.rt.ec2 = &beforeTerminate{ec2API: h.ec2, hook: func() {
		came = true
		delete(h.ssmc.fail, "af-umount")
		if _, err := h.factory().ReserveSlotReplacement(ctx, "i-new1", false, false); err != nil {
			t.Error(err)
		}
		if err := h.rt.Start(ctx); err != nil {
			t.Errorf("the newer Start: %v", err)
		}
	}}
	if err := h.rt.Start(ctx); err == nil {
		t.Error("Start succeeded with the home still on the reserved slot")
	}
	if got := claimOn(h); !came || got != "i-new2" {
		t.Errorf("came = %v, claim on %q, want the newer Start's on i-new2", came, got)
	}
	for _, id := range terminatedInstances(h) {
		if id == "i-new2" {
			t.Error("the newer Start's slot was terminated")
		}
	}
}

// A count that cannot be read may hide a newer Start, whose home is then not taken off its slot.
func TestECSEC2StepOffLeavesTheHomeOnAnUnreadCount(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reads int
		want  error
	}{{"back at once", 1, errStartSuperseded}, {"stays unreadable", 1000, errStartCountUnknown}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := homelessHarness(t)
			h.ci.registered["i-hot"] = false
			st := &countBlinks{fakeLeaseStore: newFakeLeaseStore()}
			h.rt.leases = st
			w := stopAt(t, h, "DescribeInstances")
			w.armed = func() bool { return claimOn(h) != "" }
			w.then = func() {
				if err := h.rt.Start(ctx); err != nil {
					t.Errorf("the newer Start: %v", err)
				}
				h.ec2.setInstanceTag("i-hot", ec2TagSlotReplace, time.Now().UTC().Format(time.RFC3339))
				st.left = tc.reads
			}
			if err := h.rt.Start(ctx); !errors.Is(err, tc.want) {
				t.Errorf("Start = %v, want %v", err, tc.want)
			}
			if got := attachedInstance(h.ec2.volumes["vol-1"]); !w.done || got != "i-hot" || claimOn(h) != "i-hot" {
				t.Errorf("stopped = %v, the home is on %q, claim on %q, want both on i-hot", w.done, got, claimOn(h))
			}
		})
	}
}

// What comes between two steps of giving up a replacement keeps its box and its claim.
func TestECSEC2GivingUpAReplacementLooksAgain(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		// after is the read of the count the other party follows; 0 is before the first.
		after int
		// claims is what it claims for the home vol, newer whether it is a newer Start of ours.
		vol, claims     string
		newer           bool
		fenced, retired bool
		claim           string
		failed          func(n int) bool
	}{
		{name: "nobody", claim: "", fenced: true, retired: true},
		{name: "a newer Start before it", vol: "vol-1", claims: "i-new1", newer: true, claim: "i-new1"},
		{name: "a newer Start before the fence", after: 1, vol: "vol-1", claims: "i-new1", newer: true, fenced: true, claim: "i-new1"},
		{name: "a newer Start before the claim is dropped", after: 2, vol: "vol-1", claims: "i-new2", newer: true, fenced: true, retired: true, claim: "i-new2"},
		{name: "a newer Start on the same box before the claim is dropped", after: 2, vol: "vol-1", claims: "i-new1", newer: true, fenced: true, claim: "i-new1"},
		{name: "the count fails once as the claim is dropped", fenced: true, retired: true, claim: "", failed: func(n int) bool { return n == 3 }},
		{name: "the count fails for good as the claim is dropped", fenced: true, claim: "i-new1", failed: func(n int) bool { return n >= 3 }},
		{name: "another home before the terminate", after: 2, vol: "vol-2", claims: "i-new1", fenced: true, claim: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := reservedSlotHarness(t, true)
			h.ec2.addSlot("i-new1", "ap-northeast-1a", "m7i.large", true, false)
			h.ec2.addHomeVolume("vol-2", "M-2", "af-ws-acme-bob", "ap-northeast-1a")
			h.rt.leases = hookedCount{newFakeLeaseStore()}
			gen, err := h.rt.beginStart(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.rt.claim(ctx, "vol-1", "i-new1"); err != nil {
				t.Fatal(err)
			}
			other := func() {
				if tc.newer {
					if _, err := h.rt.beginStart(ctx); err != nil {
						t.Error(err)
					}
				}
				if tc.vol != "" {
					if err := h.rt.claim(ctx, tc.vol, tc.claims); err != nil {
						t.Error(err)
					}
				}
			}
			k := &countHook{after: map[int]func(){tc.after: other}, failed: tc.failed}
			if tc.after == 0 {
				other()
			}
			if got := h.rt.retireUnusedReplacement(context.WithValue(ctx, countHookKey{}, k), gen, "i-new1", "vol-1"); got != tc.newer {
				t.Errorf("overtaken = %v, want %v", got, tc.newer)
			}
			if k.n < max(tc.after, 3) && !(tc.newer && k.n > 0) {
				t.Fatalf("positive control: the count was read %d times", k.n)
			}
			if got := slotRetireTagged(*h.ec2.instances["i-new1"]); got != tc.fenced {
				t.Errorf("fenced = %v, want %v", got, tc.fenced)
			}
			if got := len(terminatedInstances(h)) == 1; got != tc.retired {
				t.Errorf("terminated %v, want it retired: %v", terminatedInstances(h), tc.retired)
			}
			if got := claimOn(h); got != tc.claim {
				t.Errorf("claim on %q, want %q", got, tc.claim)
			}
		})
	}
}
