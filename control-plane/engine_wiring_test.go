package main

import (
	"context"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

// valueSSM answers every parameter with its own name's entry.
type valueSSM map[string]string

func (v valueSSM) GetParameter(_ context.Context, in *ssm.GetParameterInput, _ ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
	return &ssm.GetParameterOutput{Parameter: &ssmtypes.Parameter{Value: aws.String(v[aws.ToString(in.Name)])}}, nil
}

// The forwarders only a deployment with AWS reaches through newEngineRegistry, which no test
// can build: without this, cutting one of them turns nothing red.
func TestEngineTableForwardersReachThePackage(t *testing.T) {
	t.Setenv("AF_ENGINES_JSON", "")
	t.Setenv("AF_ENGINES_SSM_PARAM", "/table")
	t.Setenv("AF_ECS_SUBNETS", " subnet-a, ,subnet-b ")
	api := valueSSM{
		"/table": `{"engines":[{"key":"llm","service":"s","url":"http://x"}]}`,
		"/key":   " secret ",
	}

	tab, err := loadEngineTable(t.Context(), api)
	if err != nil || len(tab.Engines) != 1 || tab.Engines[0].Key != "llm" {
		t.Fatalf("loadEngineTable = %+v, %v", tab, err)
	}
	if !engineTableNeedsAWS(tab) {
		t.Error("a managed row did not ask for AWS")
	}
	if got := readEngineAPIKey(t.Context(), api, engineDef{Key: "llm", APIKeyParam: "/key"}); got != "secret" {
		t.Errorf("readEngineAPIKey = %q, want the trimmed parameter", got)
	}
	if got := engineSubnets(); !slices.Equal(got, []string{"subnet-a", "subnet-b"}) {
		t.Errorf("engineSubnets = %q", got)
	}
}
