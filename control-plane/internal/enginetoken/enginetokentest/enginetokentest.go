// Package enginetokentest holds the stand-in for Secrets Manager, for the tests of
// internal/enginetoken and of package main.
package enginetokentest

import (
	"context"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

// Secrets is the Secrets Manager the CP is allowed to have: it writes, and there is no
// read. Every value it was ever given is kept so a test can assert the LAST one — the ingest
// reads whatever is current, not what was written first.
type Secrets struct {
	mu     sync.Mutex
	writes []string
	// Fail is what every write answers with, when set.
	Fail error
}

func (f *Secrets) PutSecretValue(_ context.Context, in *secretsmanager.PutSecretValueInput,
	_ ...func(*secretsmanager.Options)) (*secretsmanager.PutSecretValueOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Fail != nil {
		return nil, f.Fail
	}
	f.writes = append(f.writes, aws.ToString(in.SecretString))
	return &secretsmanager.PutSecretValueOutput{}, nil
}

func (f *Secrets) Last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.writes) == 0 {
		return ""
	}
	return f.writes[len(f.writes)-1]
}

func (f *Secrets) Count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.writes)
}
