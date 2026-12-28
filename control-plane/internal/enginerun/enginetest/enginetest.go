// Package enginetest is an engine with no AWS behind it, for the tests of whatever runs, relays to
// or administers one.
package enginetest

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginectl"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// ECS is an ECS that starts stopped and reports RUNNING once desired is 1.
type ECS struct {
	Desired   int32
	Running   int32
	Updates   int
	Events    []ecstypes.ServiceEvent
	LastStart time.Time
	// instance is the `af-role` attribute of the one container instance, if any ("engine-image").
	// Empty means the cluster has none at all (ADR 0077 decision 3).
	Instance string
	// instanceType is what that instance registers itself as (`ecs.instance-type`). Empty is a
	// real answer too — ADR 0074's start gate must not read a missing attribute as a match.
	InstanceType string
	// deregistered records the container instances taken out of the cluster (ADR 0077
	// decision 5's first half).
	Deregistered []string
}

func (f *ECS) DescribeServices(context.Context, *ecs.DescribeServicesInput, ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error) {
	s := ecstypes.Service{
		Status: aws.String("ACTIVE"), DesiredCount: f.Desired, RunningCount: f.Running,
		Events: f.Events,
	}
	if !f.LastStart.IsZero() {
		s.Deployments = []ecstypes.Deployment{{Status: aws.String("PRIMARY"), UpdatedAt: aws.Time(f.LastStart)}}
	}
	return &ecs.DescribeServicesOutput{Services: []ecstypes.Service{s}}, nil
}

func (f *ECS) UpdateService(_ context.Context, in *ecs.UpdateServiceInput, _ ...func(*ecs.Options)) (*ecs.UpdateServiceOutput, error) {
	f.Updates++
	f.Desired = aws.ToInt32(in.DesiredCount)
	f.Running = f.Desired
	return &ecs.UpdateServiceOutput{}, nil
}

func (f *ECS) ListContainerInstances(context.Context, *ecs.ListContainerInstancesInput, ...func(*ecs.Options)) (*ecs.ListContainerInstancesOutput, error) {
	if f.Instance == "" {
		return &ecs.ListContainerInstancesOutput{}, nil
	}
	return &ecs.ListContainerInstancesOutput{ContainerInstanceArns: []string{"arn:ci/i-1"}}, nil
}

func (f *ECS) DescribeContainerInstances(context.Context, *ecs.DescribeContainerInstancesInput, ...func(*ecs.Options)) (*ecs.DescribeContainerInstancesOutput, error) {
	ci := ecstypes.ContainerInstance{
		ContainerInstanceArn: aws.String("arn:ci/i-1"), Ec2InstanceId: aws.String("i-1"),
		Status: aws.String("ACTIVE"), AgentConnected: true,
		Attributes: []ecstypes.Attribute{{Name: aws.String(enginectl.BoxRoleAttr), Value: aws.String(f.Instance)}},
	}
	if f.InstanceType != "" {
		ci.Attributes = append(ci.Attributes, ecstypes.Attribute{
			Name: aws.String(enginectl.BoxTypeAttr), Value: aws.String(f.InstanceType),
		})
	}
	return &ecs.DescribeContainerInstancesOutput{ContainerInstances: []ecstypes.ContainerInstance{ci}}, nil
}

func (f *ECS) DeregisterContainerInstance(_ context.Context, in *ecs.DeregisterContainerInstanceInput, _ ...func(*ecs.Options)) (*ecs.DeregisterContainerInstanceOutput, error) {
	f.Deregistered = append(f.Deregistered, aws.ToString(in.ContainerInstance))
	return &ecs.DeregisterContainerInstanceOutput{}, nil
}

// NewEngine wires a gateway around one stubbed engine, with no store behind it: the
// membership lookup is the part these tests are not about, so the handler under test is
// exercised through the pieces that do not need one.
func NewEngine(t *testing.T, url string, api enginectl.ECSAPI) *enginerun.State {
	t.Helper()
	def := engine.Def{
		Key: "llm", Service: "af-llm", URL: url, Health: "/health",
		Provider: "llamacpp",
		IdleSec:  1800, StartDeadlineSec: 900,
	}
	e := &enginerun.State{
		Def: def,
		ECS: &enginectl.ECS{API: api, Key: "llm", Cluster: "c", Service: "af-llm"},
	}
	e.Demand = enginectl.NewDemand(nil, enginerun.SettingsFor("llm").DemandAt, 5*time.Minute)
	return e
}

// NewImageEngine is the `image` row: the same gateway, a different API family and a
// different health path — sd-server has no /health at all (upstream api.md), so readiness is
// GET /v1/models.
func NewImageEngine(t *testing.T, url string, api enginectl.ECSAPI) *enginerun.State {
	t.Helper()
	e := &enginerun.State{
		Def: engine.Def{
			Key: "image", API: engine.APIImages, Service: "af-image", URL: url,
			Health: "/v1/models", Provider: "sdcpp",
			IdleSec: 900, StartDeadlineSec: 900,
		},
		ECS: &enginectl.ECS{API: api, Key: "image", Cluster: "c", Service: "af-image"},
	}
	e.Demand = enginectl.NewDemand(nil, enginerun.SettingsFor("image").DemandAt, 5*time.Minute)
	return e
}

// NewComfyEngine is the `image` row when ImageEngine=comfy (ADR 0072 decision 4, phase P2):
// same gateway, same api family, but ComfyUI's native API has no /v1 of its own.
func NewComfyEngine(t *testing.T, url string, api enginectl.ECSAPI) *enginerun.State {
	t.Helper()
	e := &enginerun.State{
		Def: engine.Def{
			Key: "image", API: engine.APIImages, Service: "af-image", URL: url,
			Health: "/system_stats", Provider: "comfy",
			IdleSec: 900, StartDeadlineSec: 900,
		},
		ECS: &enginectl.ECS{API: api, Key: "image", Cluster: "c", Service: "af-image"},
	}
	e.Demand = enginectl.NewDemand(nil, enginerun.SettingsFor("image").DemandAt, 5*time.Minute)
	return e
}

// Membership is a member no store knows.
func Membership() store.MembershipView { return store.MembershipView{MembershipID: "M-1"} }

// ComfyPrompt is a ComfyUI workflow the guard lets through, with extra nodes appended.
func ComfyPrompt(extra string) string {
	return `{"prompt":{"1":{"class_type":"SaveImage","inputs":{"filename_prefix":"af-x","images":["2",0]}},` +
		`"2":{"class_type":"VAEDecode","inputs":{}}` + extra + `},"client_id":"af-agent"}`
}

// CatalogOverlay answers the far catalogue route from memory and sends every other call on to
// the real client, so a test can give a borrowed handle a mirror through the same poll production
// uses while the token exchange and the engine request still reach the fake far gateway.
type CatalogOverlay struct {
	Catalog string
	Next    engine.HTTPDoer
}

func (o CatalogOverlay) Do(req *http.Request) (*http.Response, error) {
	if req.URL.Path != "/internal/engine/catalog" {
		return o.Next.Do(req)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(o.Catalog)),
		Request:    req,
	}, nil
}

// NopRemoteHost is a registry that serves nothing and takes nothing on: the poll then does no more
// than fill the mirrors, which is all these tests want from it.
type NopRemoteHost struct{}

func (NopRemoteHost) Served(string) (engine.Def, func(), bool) { return engine.Def{}, nil, false }

func (NopRemoteHost) Adopt(engine.Def) bool { return false }

func (NopRemoteHost) NotifyCatalogChanged(context.Context, string) {}
