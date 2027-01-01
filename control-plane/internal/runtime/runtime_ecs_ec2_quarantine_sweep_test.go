package runtime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// quarantinedFor backdates the slot's quarantine.
func quarantinedFor(h *ec2Harness, id string, d time.Duration) {
	h.ec2.setInstanceTag(id, ec2TagQuarantineAt, time.Now().Add(-d).UTC().Format(time.RFC3339))
}

// orphanHarness is what an exit between the quarantine's detach and its stop leaves: a running
// box that reads quarantined, with its home off it.
func orphanHarness(t *testing.T, ago time.Duration) *ec2Harness {
	t.Helper()
	h := newEC2Harness(t)
	h.ec2.addHomeVolume("vol-1", "M-1", "af-ws-acme-alice", "ap-northeast-1a")
	h.ec2.addSlot("i-bad", "ap-northeast-1a", "m7i.large", true, false)
	h.ec2.setInstanceTag("i-bad", EC2TagRole, ec2RoleQuarantined)
	h.ec2.instances["i-bad"].LaunchTime = aws.Time(time.Now().Add(-24 * time.Hour))
	quarantinedFor(h, "i-bad", ago)
	return h
}

func sweepOnce(t *testing.T, h *ec2Harness) {
	t.Helper()
	if err := h.factory().sweep(context.Background()); err != nil {
		t.Fatalf("sweep: %v", err)
	}
}

// The real quarantine, with the stop lost: the home comes off, and only the sweeper is left to
// stop the box. It must not end it, however long the box stays.
func TestECSEC2SweeperStopsAQuarantinedSlotWhoseStopWasLost(t *testing.T) {
	h := quarantineHarness(t)
	delete(h.ssmc.fail, "af-umount")
	h.ec2.instances["i-bad"].LaunchTime = aws.Time(time.Now().Add(-365 * 24 * time.Hour))
	h.ec2.stopErr = errors.New("throttled")
	quarantineBad(h)
	if got := instTag(h, "i-bad", EC2TagRole); got != ec2RoleQuarantined || attachedInstance(h.ec2.volumes["vol-1"]) != "" {
		t.Fatalf("setup: af-role = %q, home on %q; want quarantined with the home off", got, attachedInstance(h.ec2.volumes["vol-1"]))
	}
	h.ec2.stopErr = nil

	sweepOnce(t, h)
	if got := stoppedInstances(h); len(got) != 0 {
		t.Fatalf("StopInstances = %v inside the grace; the quarantine may still be running", got)
	}
	quarantinedFor(h, "i-bad", 10*time.Minute)
	sweepOnce(t, h)
	if got := stoppedInstances(h); !slices.Equal(got, []string{"i-bad"}) {
		t.Fatalf("StopInstances = %v, want [i-bad]", got)
	}

	quarantinedFor(h, "i-bad", 90*24*time.Hour)
	sweepOnce(t, h)
	if got := stoppedInstances(h); len(got) != 1 {
		t.Errorf("StopInstances = %v, want no second stop of a stopped box", got)
	}
	if got := terminatedInstances(h); len(got) != 0 {
		t.Errorf("TerminateInstances = %v; the root volume is the evidence", got)
	}
}

// stopSpy counts the stops asked for, the refused ones too, and runs a hook on each.
type stopSpy struct {
	ec2API
	asked []*ec2.StopInstancesInput
	hook  func(ctx context.Context, id string)
}

func (w *stopSpy) StopInstances(ctx context.Context, in *ec2.StopInstancesInput, o ...func(*ec2.Options)) (*ec2.StopInstancesOutput, error) {
	w.asked = append(w.asked, in)
	if w.hook != nil {
		w.hook(ctx, in.InstanceIds[0])
	}
	return w.ec2API.StopInstances(ctx, in, o...)
}

// A refused stop is asked for once in each pass, and always as an ordinary shutdown.
func TestECSEC2SweeperSendsARefusedQuarantineStopAgain(t *testing.T) {
	h := orphanHarness(t, time.Hour)
	f := h.factory()
	spy := &stopSpy{ec2API: h.ec2}
	f.ec2 = spy
	h.ec2.stopErr = errors.New("throttled")
	for pass := 1; pass <= 2; pass++ {
		if err := f.sweep(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(spy.asked) != pass {
			t.Fatalf("pass %d: asked for %d stops in all, want one a pass", pass, len(spy.asked))
		}
		h.ec2.stopErr = nil
	}
	if got := stoppedInstances(h); !slices.Equal(got, []string{"i-bad"}) {
		t.Errorf("StopInstances = %v, want [i-bad] on the pass after the refusal", got)
	}
	for _, in := range spy.asked {
		if !slices.Equal(in.InstanceIds, []string{"i-bad"}) || aws.ToBool(in.Force) || aws.ToBool(in.SkipOsShutdown) || aws.ToBool(in.Hibernate) {
			t.Errorf("asked %+v, want an ordinary stop of i-bad alone", in)
		}
	}
}

func TestECSEC2SweeperChoosesWhichQuarantinedSlotsToStop(t *testing.T) {
	claimed := func(at time.Time) func(*ec2Harness) {
		return func(h *ec2Harness) {
			v := h.ec2.volumes["vol-1"]
			v.Tags = append(v.Tags, ec2Tag(EC2TagClaim, "i-bad"), ec2Tag(ec2TagClaimAt, at.UTC().Format(time.RFC3339)))
		}
	}
	for name, tc := range map[string]struct {
		set  func(*ec2Harness)
		stop bool
	}{
		"no home": {func(*ec2Harness) {}, true},
		"a slot in service with an old quarantine time": {func(h *ec2Harness) {
			h.ec2.setInstanceTag("i-bad", EC2TagRole, ec2RoleSlot)
		}, false},
		"just inside the grace": {func(h *ec2Harness) {
			quarantinedFor(h, "i-bad", 4*time.Minute+30*time.Second)
		}, false},
		"just past the grace": {func(h *ec2Harness) {
			quarantinedFor(h, "i-bad", 5*time.Minute+30*time.Second)
		}, true},
		"a home is attached": {func(h *ec2Harness) {
			h.ec2.attach("vol-1", "i-bad", time.Now())
		}, false},
		"a live claim names it":     {claimed(time.Now()), false},
		"an expired claim names it": {claimed(time.Now().Add(-time.Hour)), true},
		"the home is stuck detaching": {func(h *ec2Harness) {
			h.ec2.attach("vol-1", "i-bad", time.Now())
			h.ec2.volumes["vol-1"].Attachments[0].State = ec2types.VolumeAttachmentStateDetaching
		}, true},
		"a task ENI is left": {func(h *ec2Harness) {
			h.ec2.instances["i-bad"].NetworkInterfaces = []ec2types.InstanceNetworkInterface{
				{Description: aws.String("arn:aws:ecs:ap-northeast-1:1234:attachment/abc")},
			}
		}, true},
		"no quarantine time: set aside by hand": {func(h *ec2Harness) {
			h.ec2.setInstanceTag("i-bad", ec2TagQuarantineAt, "")
		}, false},
		"a quarantine time nobody can read": {func(h *ec2Harness) {
			h.ec2.setInstanceTag("i-bad", ec2TagQuarantineAt, "yesterday")
		}, false},
		"no launch time": {func(h *ec2Harness) {
			h.ec2.instances["i-bad"].LaunchTime = nil
		}, false},
		"launched before the quarantine": {func(h *ec2Harness) {
			h.ec2.instances["i-bad"].LaunchTime = aws.Time(time.Now().Add(-2 * time.Hour))
		}, true},
		"started by a person since": {func(h *ec2Harness) {
			h.ec2.instances["i-bad"].LaunchTime = aws.Time(time.Now().Add(-30 * time.Minute))
		}, false},
		"another pool's": {func(h *ec2Harness) {
			h.ec2.setInstanceTag("i-bad", EC2TagPool, "other")
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := orphanHarness(t, time.Hour)
			tc.set(h)
			h.factory().sweepQuarantinedSlots(context.Background())
			if got := slices.Contains(stoppedInstances(h), "i-bad"); got != tc.stop {
				t.Errorf("stopped = %v, want %v; calls %q", got, tc.stop, h.ec2.calls)
			}
		})
	}
}

// twoOrphans is orphanHarness with a second box in the same state.
func twoOrphans(t *testing.T) *ec2Harness {
	t.Helper()
	h := orphanHarness(t, time.Hour)
	h.ec2.addSlot("i-bad2", "ap-northeast-1a", "m7i.large", true, false)
	h.ec2.setInstanceTag("i-bad2", EC2TagRole, ec2RoleQuarantined)
	h.ec2.instances["i-bad2"].LaunchTime = aws.Time(time.Now().Add(-24 * time.Hour))
	quarantinedFor(h, "i-bad2", time.Hour)
	return h
}

func otherOrphan(id string) string {
	if id == "i-bad" {
		return "i-bad2"
	}
	return "i-bad"
}

func (w *stopSpy) askedFor() []string {
	var ids []string
	for _, in := range w.asked {
		ids = append(ids, in.InstanceIds...)
	}
	return ids
}

// Between the listing and a box's own stop another box's stop can take a while. What was true
// of the listing is asked again, of that box: the first one is refused its stop, so it is
// still there to be taken for the second.
func TestECSEC2SweeperLooksAgainBeforeEachQuarantineStop(t *testing.T) {
	for name, change := range map[string]func(*ec2Harness, string){
		"nothing": nil,
		"a home landed": func(h *ec2Harness, id string) {
			h.ec2.attach("vol-1", id, time.Now())
		},
		"it is back in service": func(h *ec2Harness, id string) {
			h.ec2.setInstanceTag(id, EC2TagRole, ec2RoleSlot)
		},
		"another CP stopped it and a person started it": func(h *ec2Harness, id string) {
			h.ec2.instances[id].LaunchTime = aws.Time(time.Now())
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := twoOrphans(t)
			h.ec2.stopErr = errors.New("throttled")
			f := h.factory()
			spy := &stopSpy{ec2API: h.ec2}
			spy.hook = func(_ context.Context, id string) {
				if change != nil && len(spy.asked) == 1 {
					change(h, otherOrphan(id))
				}
			}
			f.ec2 = spy
			f.sweepQuarantinedSlots(context.Background())
			got := spy.askedFor()
			if change == nil {
				slices.Sort(got)
				if !slices.Equal(got, []string{"i-bad", "i-bad2"}) {
					t.Errorf("asked to stop %v, want both", got)
				}
			} else if len(got) != 1 {
				t.Errorf("asked to stop %v, want the first one alone", got)
			}
		})
	}
}

// A box put back in service can take a home while a look at it still answers with the old
// role. The homes are read after that look.
func TestECSEC2SweeperAsksForTheHomesAfterALookAtTheBox(t *testing.T) {
	h := orphanHarness(t, time.Hour)
	f := h.factory()
	looks := 0
	f.ec2 = describeWrap{ec2API: h.ec2, describe: func(ctx context.Context, in *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error, bool) {
		out, err := h.ec2.DescribeInstances(ctx, in)
		if looks++; looks == 2 {
			h.ec2.attach("vol-1", "i-bad", time.Now())
		}
		return out, err, true
	}}
	f.sweepQuarantinedSlots(context.Background())
	if looks < 2 {
		t.Fatalf("positive control: looked at the box %d times", looks)
	}
	if got := stoppedInstances(h); len(got) != 0 {
		t.Errorf("StopInstances = %v although a home landed before the homes were read", got)
	}
}

// A box put back to af-role=slot after the first look may have been chosen by a Start that has
// not attached its home yet: the homes show nothing, only the box does.
func TestECSEC2SweeperLooksAtTheBoxAgainAfterTheHomes(t *testing.T) {
	h := orphanHarness(t, time.Hour)
	f := h.factory()
	looks := 0
	f.ec2 = describeWrap{ec2API: h.ec2, describe: func(ctx context.Context, in *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error, bool) {
		out, err := h.ec2.DescribeInstances(ctx, in)
		if looks++; looks == 2 {
			h.ec2.setInstanceTag("i-bad", EC2TagRole, ec2RoleSlot)
		}
		return out, err, true
	}}
	f.sweepQuarantinedSlots(context.Background())
	if looks < 2 {
		t.Fatalf("positive control: looked at the box %d times", looks)
	}
	if got := stoppedInstances(h); len(got) != 0 {
		t.Errorf("StopInstances = %v although the box was back in service before the homes were read", got)
	}
}

// One box AWS refuses or never answers for does not keep the other one running. The listing is
// put in order, so that the stuck one comes first in one case and last in the other.
func TestECSEC2SweeperOneStuckQuarantinedSlotDoesNotHoldTheNext(t *testing.T) {
	look := func(in *ec2.DescribeInstancesInput) string {
		for _, f := range in.Filters {
			if aws.ToString(f.Name) == "instance-id" {
				return f.Values[0]
			}
		}
		return ""
	}
	for _, stuck := range []string{"i-bad", "i-bad2"} {
		for _, tc := range []string{"its look is refused", "its stop is never answered"} {
			t.Run(stuck+": "+tc, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					h := inBubble(t, twoOrphans(t))
					f := h.factory()
					asked := 0
					f.ec2 = stuckStop{stuck: stuck, never: tc == "its stop is never answered", asked: &asked,
						ec2API: describeWrap{ec2API: h.ec2, describe: func(ctx context.Context, in *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error, bool) {
							if tc == "its look is refused" && look(in) == stuck {
								asked++
								return nil, errors.New("throttled"), true
							}
							out, err := h.ec2.DescribeInstances(ctx, in)
							for _, r := range out.Reservations {
								slices.SortFunc(r.Instances, func(a, b ec2types.Instance) int {
									return strings.Compare(aws.ToString(a.InstanceId), aws.ToString(b.InstanceId))
								})
							}
							return out, err, true
						}}}
					f.sweepQuarantinedSlots(context.Background())
					if asked != 1 {
						t.Fatalf("positive control: %s was tried %d times, want 1", stuck, asked)
					}
					if got := stoppedInstances(h); !slices.Equal(got, []string{otherOrphan(stuck)}) {
						t.Errorf("StopInstances = %v, want %s alone", got, otherOrphan(stuck))
					}
				})
			})
		}
	}
}

// stuckStop never answers the stop of one box, and refuses an ended context as the SDK does.
type stuckStop struct {
	ec2API
	stuck string
	never bool
	asked *int
}

func (w stuckStop) StopInstances(ctx context.Context, in *ec2.StopInstancesInput, o ...func(*ec2.Options)) (*ec2.StopInstancesOutput, error) {
	if w.never && in.InstanceIds[0] == w.stuck {
		*w.asked++
		<-ctx.Done()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return w.ec2API.StopInstances(ctx, in, o...)
}

// A read that fails stops nothing, whichever it is.
func TestECSEC2SweeperStopsNoQuarantinedSlotOnAFailedRead(t *testing.T) {
	for name, set := range map[string]func(*ec2Harness){
		"none fails":                func(*ec2Harness) {},
		"the occupancy":             func(h *ec2Harness) { h.ec2.describeVolumesErr = errors.New("throttled") },
		"the listing":               func(h *ec2Harness) { h.ec2.describeInstancesErr = failFrom(1) },
		"the look before the homes": func(h *ec2Harness) { h.ec2.describeInstancesErr = failFrom(2) },
		"the look after them":       func(h *ec2Harness) { h.ec2.describeInstancesErr = failFrom(3) },
	} {
		t.Run(name, func(t *testing.T) {
			h := orphanHarness(t, time.Hour)
			set(h)
			h.factory().sweepQuarantinedSlots(context.Background())
			if got := len(stoppedInstances(h)); (got == 1) != (name == "none fails") {
				t.Errorf("stopped %d slots", got)
			}
		})
	}
}

// failFrom refuses the nth call and every one after it.
func failFrom(n int) func() error {
	calls := 0
	return func() error {
		if calls++; calls >= n {
			return errors.New("throttled")
		}
		return nil
	}
}

// freeSlotsHang answers the free-slot listing only when its context ends, and refuses an ended
// context, as the SDK does.
type freeSlotsHang struct{ ec2API }

func (w freeSlotsHang) DescribeInstances(ctx context.Context, in *ec2.DescribeInstancesInput, o ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	for _, f := range in.Filters {
		if aws.ToString(f.Name) == "tag:"+EC2TagRole && slices.Equal(f.Values, []string{ec2RoleSlot}) {
			<-ctx.Done()
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return w.ec2API.DescribeInstances(ctx, in, o...)
}

// The stage has a budget of its own: an earlier stage that used up the pass does not cost it
// its stop, and a stop that AWS never answers ends with that box's share of it.
func TestECSEC2SweeperQuarantineStageHasItsOwnBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := inBubble(t, orphanHarness(t, time.Hour))
		f := h.factory()
		f.ec2 = freeSlotsHang{h.ec2}
		_ = f.sweep(context.Background())
		if got := stoppedInstances(h); !slices.Equal(got, []string{"i-bad"}) {
			t.Errorf("StopInstances = %v after a stage that used up the pass, want [i-bad]", got)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		h := inBubble(t, orphanHarness(t, time.Hour))
		f := h.factory()
		asked := 0
		f.ec2 = stuckStop{ec2API: h.ec2, stuck: "i-bad", never: true, asked: &asked}
		start := time.Now()
		f.sweepQuarantinedSlots(context.Background())
		if took := time.Since(start); asked != 1 || took != 15*time.Second {
			t.Errorf("asked for %d stops and gave up after %s, want 1 and 15s", asked, took)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		h := inBubble(t, orphanHarness(t, time.Hour))
		f := h.factory()
		f.ec2 = describeWrap{ec2API: h.ec2, describe: func(ctx context.Context, _ *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error, bool) {
			<-ctx.Done()
			return nil, ctx.Err(), true
		}}
		start := time.Now()
		f.sweepQuarantinedSlots(context.Background())
		if took := time.Since(start); took != time.Minute {
			t.Errorf("gave up on the listing after %s, want 1m", took)
		}
	})
}
