package enginefleet

import (
	"context"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// listingAPI answers DescribeInstances only; the embedded nil API panics on a purchase or a
// terminate, which no test here may make.
type listingAPI struct {
	API
	instances []ec2types.Instance
	describes int
}

func (a *listingAPI) DescribeInstances(context.Context, *ec2.DescribeInstancesInput, ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	a.describes++
	return &ec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{Instances: a.instances}}}, nil
}

func instance(id string, state ec2types.InstanceStateName, launched time.Time) ec2types.Instance {
	return ec2types.Instance{
		InstanceId: aws.String(id),
		State:      &ec2types.InstanceState{Name: state},
		LaunchTime: aws.Time(launched),
	}
}

func TestBoxListIsCachedForTheTTL(t *testing.T) {
	api := &listingAPI{}
	f := New(api, "image", "cluster", "lt-image", nil)
	now := time.Unix(1_000_000, 0)
	f.now = func() time.Time { return now }

	f.Boxes(t.Context())
	now = now.Add(cacheTTL - time.Second)
	f.Boxes(t.Context())
	if api.describes != 1 {
		t.Fatalf("%d DescribeInstances inside the TTL, want 1", api.describes)
	}
	now = now.Add(time.Second)
	f.Boxes(t.Context())
	if api.describes != 2 {
		t.Fatalf("%d DescribeInstances after the TTL, want 2", api.describes)
	}
}

// Live is what `draining` asks: a box on its way out still bills, a terminated one does not.
func TestLiveCountsABoxOnItsWayOut(t *testing.T) {
	for state, want := range map[ec2types.InstanceStateName]bool{
		ec2types.InstanceStateNamePending:      true,
		ec2types.InstanceStateNameRunning:      true,
		ec2types.InstanceStateNameShuttingDown: true,
		ec2types.InstanceStateNameStopping:     true,
		ec2types.InstanceStateNameStopped:      false,
		ec2types.InstanceStateNameTerminated:   false,
	} {
		api := &listingAPI{instances: []ec2types.Instance{instance("i-1", state, time.Unix(1, 0))}}
		if got := New(api, "image", "cluster", "lt-image", nil).Live(t.Context()); got != want {
			t.Errorf("%s: Live = %v, want %v", state, got, want)
		}
	}
}

func TestCurrentIsTheNewestLiveBox(t *testing.T) {
	api := &listingAPI{instances: []ec2types.Instance{
		instance("i-old", ec2types.InstanceStateNameRunning, time.Unix(100, 0)),
		instance("i-new", ec2types.InstanceStateNameRunning, time.Unix(200, 0)),
		instance("i-gone", ec2types.InstanceStateNameTerminated, time.Unix(300, 0)),
	}}
	got, ok := New(api, "image", "cluster", "lt-image", nil).Current(t.Context())
	if !ok || got.InstanceID != "i-new" {
		t.Fatalf("Current = %+v/%v, want i-new", got, ok)
	}
}
