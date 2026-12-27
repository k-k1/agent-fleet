package enginerun

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginecatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginectl"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginefleet"
)

// stoppedECS is a service at desired 0 with one box of the given type registered ("" = none).
type stoppedECS struct {
	enginectl.ECSAPI
	box string
}

// countingFleet sells a box to whoever asks and counts the purchases.
type countingFleet struct {
	enginefleet.API
	bought int
}

func (f *countingFleet) CreateFleet(context.Context, *ec2.CreateFleetInput, ...func(*ec2.Options)) (*ec2.CreateFleetOutput, error) {
	f.bought++
	return &ec2.CreateFleetOutput{Instances: []ec2types.CreateFleetInstance{{InstanceIds: []string{"i-9"}, InstanceType: "g6e.xlarge"}}}, nil
}

func (f *countingFleet) DescribeInstances(context.Context, *ec2.DescribeInstancesInput, ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	return &ec2.DescribeInstancesOutput{}, nil
}

func (f *stoppedECS) DescribeServices(context.Context, *ecs.DescribeServicesInput, ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error) {
	return &ecs.DescribeServicesOutput{Services: []ecstypes.Service{{Status: aws.String("ACTIVE")}}}, nil
}

func (f *stoppedECS) UpdateService(context.Context, *ecs.UpdateServiceInput, ...func(*ecs.Options)) (*ecs.UpdateServiceOutput, error) {
	return &ecs.UpdateServiceOutput{}, nil
}

func (f *stoppedECS) ListContainerInstances(context.Context, *ecs.ListContainerInstancesInput, ...func(*ecs.Options)) (*ecs.ListContainerInstancesOutput, error) {
	if f.box == "" {
		return &ecs.ListContainerInstancesOutput{}, nil
	}
	return &ecs.ListContainerInstancesOutput{ContainerInstanceArns: []string{"arn:ci/i-1"}}, nil
}

func (f *stoppedECS) DescribeContainerInstances(context.Context, *ecs.DescribeContainerInstancesInput, ...func(*ecs.Options)) (*ecs.DescribeContainerInstancesOutput, error) {
	return &ecs.DescribeContainerInstancesOutput{ContainerInstances: []ecstypes.ContainerInstance{{
		ContainerInstanceArn: aws.String("arn:ci/i-1"), Ec2InstanceId: aws.String("i-1"),
		Status: aws.String("ACTIVE"), AgentConnected: true,
		Attributes: []ecstypes.Attribute{
			{Name: aws.String(enginectl.BoxRoleAttr), Value: aws.String("engine-image")},
			{Name: aws.String(enginectl.BoxTypeAttr), Value: aws.String(f.box)},
		},
	}}}, nil
}

func stoppedEngine(box string) (*State, *countingFleet) {
	f := &countingFleet{}
	return &State{
		Def:     engine.Def{Key: "image", Service: "af-image"},
		ECS:     &enginectl.ECS{API: &stoppedECS{box: box}, Key: "image", Cluster: "c", Service: "af-image", RoleAttr: "engine-image"},
		Catalog: enginecatalog.New(nil, "image"),
		Classes: engine.ParseClasses("l40s|L40S|44000|g6e.xlarge|4-8|30000-65536"),
		Offers:  engine.NewOfferRun(engine.OfferBudgetDefault),
		Fleet:   enginefleet.New(f, "image", "c", "lt-1", []string{"subnet-a"}),
	}, f
}

// A waiting request asks EnsureStarted every few seconds, and each purchase it makes is a GPU.
func TestAWaitingRequestBuysOneBoxAndOnlyWhenItMay(t *testing.T) {
	e, f := stoppedEngine("")
	for range 3 {
		if err := e.EnsureStarted(t.Context()); err != nil {
			t.Fatalf("a box that is joining is not a failure: %v", err)
		}
	}
	if f.bought != 1 {
		t.Fatalf("three polls of one wait bought %d boxes, want one", f.bought)
	}

	// The box of the class chosen before is still there. "Not yet" is no error: the caller waits.
	e, f = stoppedEngine("g6.xlarge")
	if err := e.EnsureStarted(t.Context()); err != nil || f.bought != 0 {
		t.Errorf("beside a box of another class: bought %d, %v; want none", f.bought, err)
	}
}

// Two ticks can meet the same new role. The one that is serving stays.
func TestAdoptKeepsTheEngineThatIsServing(t *testing.T) {
	r := &Registry{ByKey: map[string]*State{}, Build: func(d engine.Def) *State { return &State{Def: d} }}
	if !r.Adopt(engine.Def{Key: "llm", URL: "http://192.0.2.1"}) {
		t.Fatal("a new role was not adopted")
	}
	first := r.Get("llm")
	if r.Adopt(engine.Def{Key: "llm", URL: "http://192.0.2.2"}) || r.Get("llm") != first {
		t.Error("a second adoption replaced the engine that is serving")
	}
}

type fixedParam string

func (p fixedParam) GetParameter(context.Context, *ssm.GetParameterInput, ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
	return &ssm.GetParameterOutput{Parameter: &ssmtypes.Parameter{Value: aws.String(string(p))}}, nil
}

// A table nobody can read is reported once, not every ten seconds, and the engines stay.
func TestAnUnreadableTableIsReportedOnce(t *testing.T) {
	var buf bytes.Buffer
	was := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(was)
	reg := &Registry{ByKey: map[string]*State{"image": {Def: engine.Def{Key: "image"}}}}
	r := NewTableReloader(fixedParam("{not json"), "/af-ws/engines", reg, "")
	for range 3 {
		if r.Tick(t.Context()) {
			t.Error("an unreadable table changed something")
		}
	}
	if n := strings.Count(buf.String(), "cannot be read"); n != 1 {
		t.Errorf("reported %d times, want once: %s", n, buf.String())
	}
	if reg.Get("image") == nil {
		t.Error("an unreadable table took an engine away")
	}
}
