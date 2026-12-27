// Package engineingesttest holds the stand-ins for ECS and CloudWatch Logs, for the tests of
// internal/engineingest and of package main.
package engineingesttest

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// ECS answers the two calls an ingest makes. Run is every task it was asked to start, Tasks is
// what DescribeTasks reports, and Refuse is the reason a start is refused with.
type ECS struct {
	Run    []ecs.RunTaskInput
	Tasks  []ecstypes.Task
	Refuse string
}

func (f *ECS) RunTask(_ context.Context, in *ecs.RunTaskInput, _ ...func(*ecs.Options)) (*ecs.RunTaskOutput, error) {
	f.Run = append(f.Run, *in)
	if f.Refuse != "" {
		return &ecs.RunTaskOutput{Failures: []ecstypes.Failure{{Reason: aws.String(f.Refuse)}}}, nil
	}
	return &ecs.RunTaskOutput{Tasks: []ecstypes.Task{{TaskArn: aws.String("arn:aws:ecs:x:1:task/c/abc123")}}}, nil
}

func (f *ECS) DescribeTasks(_ context.Context, _ *ecs.DescribeTasksInput, _ ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error) {
	return &ecs.DescribeTasksOutput{Tasks: f.Tasks}, nil
}

// Logs answers every log read with the same lines.
type Logs struct{ Lines []string }

func (f Logs) GetLogEvents(context.Context, string, string) ([]string, error) {
	return f.Lines, nil
}
