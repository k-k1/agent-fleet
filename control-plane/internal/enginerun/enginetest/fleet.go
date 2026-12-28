package enginetest

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginectl"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginefleet"
)

// OfferBox is one container instance as the cluster reports it.
type OfferBox struct {
	Role         string // the af-role attribute; "" is a workspace slot
	instanceType string
	status       string // "" reads as ACTIVE
	Disconnected bool
	Tasks        int32
}

// OfferECS is the engine's ECS service plus the cluster's container instances. Every
// UpdateService is recorded verbatim: most of what follows is about WHAT was written — a desired
// count, and never a strategy — rather than that something was.
type OfferECS struct {
	Mu               sync.Mutex
	Desired, Running int32
	Updates          []*ecs.UpdateServiceInput
	describes        int
	Lists            int
	// boxes are the cluster's container instances, keyed by EC2 instance id.
	Boxes        map[string]OfferBox
	Deregistered []string
}

func (f *OfferECS) DescribeServices(context.Context, *ecs.DescribeServicesInput, ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.describes++
	return &ecs.DescribeServicesOutput{Services: []ecstypes.Service{{
		Status: aws.String("ACTIVE"), DesiredCount: f.Desired, RunningCount: f.Running,
		Deployments: []ecstypes.Deployment{{Status: aws.String("PRIMARY"), Id: aws.String("ecs-svc/1")}},
	}}}, nil
}

func (f *OfferECS) UpdateService(_ context.Context, in *ecs.UpdateServiceInput, _ ...func(*ecs.Options)) (*ecs.UpdateServiceOutput, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Updates = append(f.Updates, in)
	if in.DesiredCount != nil {
		f.Desired = *in.DesiredCount
	}
	return &ecs.UpdateServiceOutput{}, nil
}

func (f *OfferECS) ListContainerInstances(context.Context, *ecs.ListContainerInstancesInput, ...func(*ecs.Options)) (*ecs.ListContainerInstancesOutput, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Lists++
	out := &ecs.ListContainerInstancesOutput{}
	for id := range f.Boxes {
		out.ContainerInstanceArns = append(out.ContainerInstanceArns, "arn:ci/"+id)
	}
	return out, nil
}

func (f *OfferECS) DescribeContainerInstances(_ context.Context, in *ecs.DescribeContainerInstancesInput, _ ...func(*ecs.Options)) (*ecs.DescribeContainerInstancesOutput, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	out := &ecs.DescribeContainerInstancesOutput{}
	for _, arn := range in.ContainerInstances {
		id := strings.TrimPrefix(arn, "arn:ci/")
		b, ok := f.Boxes[id]
		if !ok {
			continue
		}
		status := b.status
		if status == "" {
			status = "ACTIVE"
		}
		ci := ecstypes.ContainerInstance{
			ContainerInstanceArn: aws.String(arn), Ec2InstanceId: aws.String(id),
			Status: aws.String(status), AgentConnected: !b.Disconnected,
			RunningTasksCount: b.Tasks, RegisteredAt: aws.Time(time.Now().Add(-time.Hour)),
		}
		if b.Role != "" {
			ci.Attributes = append(ci.Attributes, ecstypes.Attribute{
				Name: aws.String(enginectl.BoxRoleAttr), Value: aws.String(b.Role),
			})
		}
		if b.instanceType != "" {
			ci.Attributes = append(ci.Attributes, ecstypes.Attribute{
				Name: aws.String(enginectl.BoxTypeAttr), Value: aws.String(b.instanceType),
			})
		}
		out.ContainerInstances = append(out.ContainerInstances, ci)
	}
	return out, nil
}

func (f *OfferECS) DeregisterContainerInstance(_ context.Context, in *ecs.DeregisterContainerInstanceInput, _ ...func(*ecs.Options)) (*ecs.DeregisterContainerInstanceOutput, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	id := strings.TrimPrefix(aws.ToString(in.ContainerInstance), "arn:ci/")
	f.Deregistered = append(f.Deregistered, id)
	delete(f.Boxes, id)
	return &ecs.DeregisterContainerInstanceOutput{}, nil
}

// register puts a box into the cluster, which is what the launch template's user data does when
// the instance finishes booting.
func (f *OfferECS) Register(id, role, instanceType string) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if f.Boxes == nil {
		f.Boxes = map[string]OfferBox{}
	}
	f.Boxes[id] = OfferBox{Role: role, instanceType: instanceType}
}

func (f *OfferECS) DesiredCount() int32 {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.Desired
}

// desiredWrites is every desired count this service was asked for, in order. The whole of ADR
// 0077 done item 3 is a statement about this list.
func (f *OfferECS) DesiredWrites() []int32 {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	var out []int32
	for _, u := range f.Updates {
		if u.DesiredCount != nil {
			out = append(out, *u.DesiredCount)
		}
	}
	return out
}

// FleetAnswer is one CreateFleet response: an instance, or the error codes that say why not.
type FleetAnswer struct {
	Instance string
	Codes    []string
}

// Fleet is EC2 as this feature uses it. It behaves like the real API in the two ways that
// decide whether a test means anything: `DescribeInstances` applies the FILTERS it is given (a
// walk that forgot `af-role` would see every box in the pool), and an instance bought by
// CreateFleet appears in it afterwards, tagged with whatever the call asked for.
type Fleet struct {
	Mu sync.Mutex
	// answers are handed out in order and the last one repeats. Empty = every purchase succeeds
	// with a generated id.
	Answers []FleetAnswer
	// instance forces every purchase to answer with this id, for a test that wants to line it
	// up with a container instance.
	Instance string

	Creates    []*ec2.CreateFleetInput
	Terminated []string
	describes  int
	// createErr is what the CALL itself answers with, for the top-level refusals (P0 measured
	// `SsmAccessDenied` when the role cannot resolve the AMI parameter).
	CreateErr error

	Instances map[string]*ec2types.Instance
	Next      int
}

// writes is every call that changes something: a purchase or a terminate. `calls` includes the
// reads as well, which the panel legitimately makes.
func (f *Fleet) Writes() int {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return len(f.Creates) + len(f.Terminated)
}

func (f *Fleet) Calls() int {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return len(f.Creates) + len(f.Terminated) + f.describes
}

func (f *Fleet) CreateFleet(_ context.Context, in *ec2.CreateFleetInput, _ ...func(*ec2.Options)) (*ec2.CreateFleetOutput, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Creates = append(f.Creates, in)
	if f.CreateErr != nil {
		return nil, f.CreateErr
	}
	ans := FleetAnswer{Instance: f.Instance}
	if len(f.Answers) > 0 {
		ans = f.Answers[min(f.Next, len(f.Answers)-1)]
	}
	f.Next++
	out := &ec2.CreateFleetOutput{FleetId: aws.String(fmt.Sprintf("fleet-%d", len(f.Creates)))}
	if len(ans.Codes) > 0 {
		for _, c := range ans.Codes {
			out.Errors = append(out.Errors, ec2types.CreateFleetError{
				ErrorCode: aws.String(c), ErrorMessage: aws.String("fake: " + c),
			})
		}
		return out, nil
	}
	id := ans.Instance
	if id == "" {
		id = fmt.Sprintf("i-%d", len(f.Creates))
	}
	inst := &ec2types.Instance{
		InstanceId: aws.String(id),
		State:      &ec2types.InstanceState{Name: ec2types.InstanceStateNameRunning},
		LaunchTime: aws.Time(time.Now().Add(-time.Hour)),
	}
	if len(in.LaunchTemplateConfigs) > 0 && len(in.LaunchTemplateConfigs[0].Overrides) > 0 {
		inst.InstanceType = in.LaunchTemplateConfigs[0].Overrides[0].InstanceType
	}
	for _, ts := range in.TagSpecifications {
		inst.Tags = append(inst.Tags, ts.Tags...)
	}
	if f.Instances == nil {
		f.Instances = map[string]*ec2types.Instance{}
	}
	f.Instances[id] = inst
	out.Instances = []ec2types.CreateFleetInstance{{InstanceIds: []string{id}, InstanceType: inst.InstanceType}}
	return out, nil
}

func (f *Fleet) DescribeInstances(_ context.Context, in *ec2.DescribeInstancesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.describes++
	out := &ec2.DescribeInstancesOutput{}
	for _, inst := range f.Instances {
		if !fleetMatches(inst, in.Filters) {
			continue
		}
		out.Reservations = append(out.Reservations, ec2types.Reservation{Instances: []ec2types.Instance{*inst}})
	}
	return out, nil
}

// fleetMatches applies the filters the way EC2 does — every filter must match, and a value
// list is an OR. Without this the fake would be more forgiving than the API and a walk that asked
// for the wrong things would pass.
func fleetMatches(inst *ec2types.Instance, filters []ec2types.Filter) bool {
	for _, fl := range filters {
		name := aws.ToString(fl.Name)
		got := ""
		switch {
		case strings.HasPrefix(name, "tag:"):
			got = enginefleet.TagValue(inst.Tags, strings.TrimPrefix(name, "tag:"))
		case name == "instance-state-name":
			if inst.State != nil {
				got = string(inst.State.Name)
			}
		default:
			return false
		}
		ok := false
		for _, v := range fl.Values {
			if v == got {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

func (f *Fleet) TerminateInstances(_ context.Context, in *ec2.TerminateInstancesInput, _ ...func(*ec2.Options)) (*ec2.TerminateInstancesOutput, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Terminated = append(f.Terminated, in.InstanceIds...)
	for _, id := range in.InstanceIds {
		if inst := f.Instances[id]; inst != nil {
			inst.State = &ec2types.InstanceState{Name: ec2types.InstanceStateNameShuttingDown}
		}
	}
	return &ec2.TerminateInstancesOutput{}, nil
}

// addForeignBox puts somebody else's instance into the pool — a workspace slot — so that a walk
// which forgot to filter on the role would find it.
func (f *Fleet) AddForeignBox(id, role string) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if f.Instances == nil {
		f.Instances = map[string]*ec2types.Instance{}
	}
	f.Instances[id] = &ec2types.Instance{
		InstanceId: aws.String(id),
		State:      &ec2types.InstanceState{Name: ec2types.InstanceStateNameRunning},
		LaunchTime: aws.Time(time.Now().Add(-time.Hour)),
		Tags: []ec2types.Tag{
			{Key: aws.String("af-pool"), Value: aws.String("cluster")},
			{Key: aws.String("af-role"), Value: aws.String(role)},
		},
	}
}

func (f *Fleet) TagsOf(id string) map[string]string {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	out := map[string]string{}
	if inst := f.Instances[id]; inst != nil {
		for _, t := range inst.Tags {
			out[aws.ToString(t.Key)] = aws.ToString(t.Value)
		}
	}
	return out
}
