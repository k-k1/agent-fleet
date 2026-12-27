package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/k-k1/agent-fleet/control-plane/internal/enginectl"
)

// fakeTTSECS serves one service snapshot and records UpdateService desired counts.
type fakeTTSECS struct {
	svc      *ecstypes.Service // nil = not found
	desired  []int32           // recorded UpdateService calls
	describe int               // DescribeServices calls, for the TTL cache test
	// instances are the cluster's container instances, keyed arn -> the `af-role` ATTRIBUTE the
	// box registered itself with ("engine-llm"; "" is a workspace slot, which writes none).
	// Only an engine that owns boxes ever reads them (ADR 0077 decision 3).
	instances map[string]string
	// deregistered records the container instances taken out of the cluster, which is the first
	// half of a departure (ADR 0077 decision 5).
	deregistered []string
	// registered is the registeredAt the box reports, i.e. when it joined the cluster. Zero
	// leaves it unset, which is the shape of a cluster that has no box at all.
	registered time.Time
	// instanceType is reported the way ECS reports it — as an ATTRIBUTE, not a field — because
	// that is the only place a Managed Instances box's type can be read (ADR 0074). Empty
	// leaves the attribute off entirely, which is a real answer and not a match.
	instanceType string
	listCalls    int
}

func (f *fakeTTSECS) DescribeServices(_ context.Context, in *ecs.DescribeServicesInput, _ ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error) {
	f.describe++
	out := &ecs.DescribeServicesOutput{}
	if f.svc != nil {
		out.Services = []ecstypes.Service{*f.svc}
	}
	return out, nil
}

func (f *fakeTTSECS) UpdateService(_ context.Context, in *ecs.UpdateServiceInput, _ ...func(*ecs.Options)) (*ecs.UpdateServiceOutput, error) {
	f.desired = append(f.desired, aws.ToInt32(in.DesiredCount))
	return &ecs.UpdateServiceOutput{}, nil
}

func (f *fakeTTSECS) ListContainerInstances(_ context.Context, _ *ecs.ListContainerInstancesInput, _ ...func(*ecs.Options)) (*ecs.ListContainerInstancesOutput, error) {
	f.listCalls++
	out := &ecs.ListContainerInstancesOutput{}
	for arn := range f.instances {
		out.ContainerInstanceArns = append(out.ContainerInstanceArns, arn)
	}
	return out, nil
}

func (f *fakeTTSECS) DescribeContainerInstances(_ context.Context, in *ecs.DescribeContainerInstancesInput, _ ...func(*ecs.Options)) (*ecs.DescribeContainerInstancesOutput, error) {
	out := &ecs.DescribeContainerInstancesOutput{}
	for _, arn := range in.ContainerInstances {
		ci := ecstypes.ContainerInstance{
			ContainerInstanceArn: aws.String(arn),
			Ec2InstanceId:        aws.String("i-" + strings.TrimPrefix(arn, "arn:ci/i-")),
			Status:               aws.String("ACTIVE"),
		}
		if !f.registered.IsZero() {
			ci.RegisteredAt = aws.Time(f.registered)
		}
		ci.AgentConnected = true
		ci.Attributes = []ecstypes.Attribute{
			{Name: aws.String("ecs.availability-zone"), Value: aws.String("ap-northeast-1a")},
		}
		if role := f.instances[arn]; role != "" {
			ci.Attributes = append(ci.Attributes, ecstypes.Attribute{
				Name: aws.String(enginectl.BoxRoleAttr), Value: aws.String(role),
			})
		}
		if f.instanceType != "" {
			ci.Attributes = append(ci.Attributes, ecstypes.Attribute{
				Name: aws.String(enginectl.BoxTypeAttr), Value: aws.String(f.instanceType),
			})
		}
		out.ContainerInstances = append(out.ContainerInstances, ci)
	}
	return out, nil
}

func (f *fakeTTSECS) DeregisterContainerInstance(_ context.Context, in *ecs.DeregisterContainerInstanceInput, _ ...func(*ecs.Options)) (*ecs.DeregisterContainerInstanceOutput, error) {
	f.deregistered = append(f.deregistered, aws.ToString(in.ContainerInstance))
	return &ecs.DeregisterContainerInstanceOutput{}, nil
}

// With AF_TTS_ECS_SERVICE unset, newTTSEngineFromEnv returns nil: the engine is not
// ours to manage.
func TestTTSEngineFromEnvUnset(t *testing.T) {
	t.Setenv("AF_TTS_ECS_SERVICE", "")
	if eng := newTTSEngineFromEnv(); eng != nil {
		t.Error("engine control should be nil without AF_TTS_ECS_SERVICE")
	}
}
