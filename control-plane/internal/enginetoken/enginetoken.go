// Package enginetoken keeps the two accounts models are fetched with, Hugging Face and Civitai:
// the token sealed in the settings, and the copy carried into the stack's secret that the ingest
// task reads. Nothing here logs a token or hands one to a screen; Plaintext is for the reads the
// Control Plane makes itself.
package enginetoken

import (
	"context"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// APIError is a refusal with the status, the code and the words the caller answers with.
type APIError struct {
	Status  int
	Code    string
	Message string
}

// The codes this package refuses with. They are part of the API: errcodes.go in package main
// holds the same strings, and the Console has a message for each.
const (
	codeHFTokenUnsupported = "hf_token_unsupported"
	codeHFTokenEmpty       = "hf_token_empty"
	codeHFTokenStoreFailed = "hf_token_store_failed"
	codeHFTokenPutFailed   = "hf_token_put_failed"

	codeCivitaiTokenUnsupported = "civitai_token_unsupported"
	codeCivitaiTokenEmpty       = "civitai_token_empty"
	codeCivitaiTokenStoreFailed = "civitai_token_store_failed"
	codeCivitaiTokenPutFailed   = "civitai_token_put_failed"
)

// settingPairReader is implemented by the SQL store: value and key reference in one statement.
type settingPairReader interface {
	GetSettingPair(ctx context.Context, valueKey, refKey string) (value, ref string, err error)
}

// readSettingPair reads a sealed setting and its key reference setting. Against the SQL store
// it is one read, because `rewrap-keys --seal-plaintext` rewrites both while the Control Plane
// runs and two reads could pair an old value with the new reference. Another SettingsStore
// (a test double) falls back to two reads.
func readSettingPair(ctx context.Context, s store.SettingsStore, valueKey, refKey string) (value, ref string, err error) {
	if pr, ok := s.(settingPairReader); ok {
		return pr.GetSettingPair(ctx, valueKey, refKey)
	}
	if value, err = s.GetSetting(ctx, valueKey); err != nil {
		return "", "", err
	}
	if ref, err = s.GetSetting(ctx, refKey); err != nil {
		return "", "", err
	}
	return value, ref, nil
}
