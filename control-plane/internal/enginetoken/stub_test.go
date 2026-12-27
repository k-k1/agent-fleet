package enginetoken

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginetoken/enginetokentest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// fakeSettings is a settings table in memory. The methods it does not have panic.
type fakeSettings struct {
	store.SettingsStore
	rows map[string]string
}

func (f *fakeSettings) GetSetting(_ context.Context, key string) (string, error) {
	return f.rows[key], nil
}

func (f *fakeSettings) SetSetting(_ context.Context, key, value string) error {
	if f.rows == nil {
		f.rows = map[string]string{}
	}
	f.rows[key] = value
	return nil
}

// fakeSealer hides the value and opens it only under the reference it was sealed with. The real
// envelope is exercised by package main's route and rewrap tests.
type fakeSealer struct{}

func (fakeSealer) SealTenantSecret(_ context.Context, keyRef, secret string) (enc, ref string, err error) {
	return base64.StdEncoding.EncodeToString([]byte(keyRef + "\x00" + secret)), keyRef, nil
}

func (fakeSealer) OpenTenantSecret(_ context.Context, enc, keyRef string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return "", err
	}
	secret, ok := strings.CutPrefix(string(b), keyRef+"\x00")
	if !ok {
		return "", errors.New("sealed under another reference")
	}
	return secret, nil
}

// hfTokenFixture is a deployment whose stack declares the secret (i.e. P5 or later).
func hfTokenFixture(t *testing.T) (*HF, *fakeSettings, *enginetokentest.Secrets) {
	t.Helper()
	st, sm := &fakeSettings{}, &enginetokentest.Secrets{}
	return NewHF(engine.IngestDef{TokenSecret: "arn:aws:secretsmanager:ap-northeast-1:1:secret:af-x-hf"}, st, fakeSealer{}, sm), st, sm
}

func civitaiTokenFixture(t *testing.T) (*Civitai, *fakeSettings, *enginetokentest.Secrets) {
	t.Helper()
	st, sm := &fakeSettings{}, &enginetokentest.Secrets{}
	return NewCivitai(engine.IngestDef{CivitaiTokenSecret: "arn:aws:secretsmanager:ap-northeast-1:1:secret:af-x-civitai"}, st, fakeSealer{}, sm), st, sm
}
