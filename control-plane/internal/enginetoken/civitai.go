package enginetoken

// The operator's Civitai token, registered from the Console the same way as the Hugging Face
// token (hf.go) and for the same reason: a Civitai account whose owner has accepted
// an uploader's terms, or paid for early access, is what turns a "login required" download into
// one the ingest task can fetch — and the CP has nowhere else to put that account's key.
//
// The two tokens are unrelated accounts on unrelated services, so this is its own secret and its
// own settings rows rather than a second value crammed into the Hugging Face ones: a deployment
// may register either, both or neither, and clearing one must never touch the other.

import (
	"context"
	"log"
	"net/http"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The settings rows. Deployment-wide, like the Hugging Face token: the account buys access to
// assets for the whole deployment's catalogue, not for one tenant's.
const (
	CivitaiSetting    = "engine_civitai_token"
	CivitaiRefSetting = "engine_civitai_token_key_ref"
	civitaiBySetting  = "engine_civitai_token_by"
	civitaiAtSetting  = "engine_civitai_token_at"
)

// CivitaiKeyRef is the custodian key this deployment-wide value is sealed under —
// its own ref, not the Hugging Face token's, so the two can be rotated or cleared independently.
const CivitaiKeyRef = "deployment-civitai"

// CivitaiSentinel is what the stack creates the secret holding, and what a cleared
// token writes back. The fetch container reads it as "no token".
const CivitaiSentinel = "-"

// Civitai is the registered token: the settings rows, the seal around them, and the
// secret it is carried through. Shares its two ports (SecretWriter, Sealer)
// with HF rather than redeclaring them — both are already named for the operation,
// not for Hugging Face.
type Civitai struct {
	settings store.SettingsStore
	sealer   Sealer
	sm       SecretWriter
	// arn is the stack's secret. Empty on a stack that predates this feature, where there is
	// nothing to write to.
	arn string
}

// Available reports whether this deployment can be given a token at all.
func (t *Civitai) Available() bool {
	return t != nil && t.settings != nil && t.sm != nil && strings.TrimSpace(t.arn) != ""
}

// CivitaiStatus is what the panel reads. It never carries the token: the CP cannot
// read the secret back, and a screen has no use for the value.
type CivitaiStatus struct {
	Available  bool   `json:"available"`
	Configured bool   `json:"configured"`
	UpdatedBy  string `json:"updated_by,omitempty"`
	UpdatedAt  string `json:"updated_at,omitempty"`
}

// View is what the panel shows.
func (t *Civitai) View(ctx context.Context) CivitaiStatus {
	if t == nil || !t.Available() {
		return CivitaiStatus{}
	}
	out := CivitaiStatus{Available: true}
	enc, err := t.settings.GetSetting(ctx, CivitaiSetting)
	if err != nil {
		log.Printf("engines: civitai token setting unreadable: %v", err)
		return out
	}
	if strings.TrimSpace(enc) == "" {
		return out
	}
	out.Configured = true
	if by, err := t.settings.GetSetting(ctx, civitaiBySetting); err == nil {
		out.UpdatedBy = by
	}
	if at, err := t.settings.GetSetting(ctx, civitaiAtSetting); err == nil {
		out.UpdatedAt = at
	}
	return out
}

// Configured is View()'s one bit, for the paths that only need to know whether a download could
// carry an account — the same question HF.Configured answers, and the same
// tie-break: a store that cannot be read is NOT a deployment without a token. Saying "no" here
// would put "pick another asset" in front of somebody whose token is fine, when the honest
// outcome is to let the download fail with the real reason.
func (t *Civitai) Configured(ctx context.Context) bool {
	if t == nil || !t.Available() {
		return false
	}
	enc, err := t.settings.GetSetting(ctx, CivitaiSetting)
	if err != nil {
		log.Printf("engines: civitai token setting unreadable: %v", err)
		return true
	}
	return strings.TrimSpace(enc) != ""
}

// Set seals the token, writes it down and carries it to the secret, in that order — see
// HF.Set for why the secret goes first.
func (t *Civitai) Set(ctx context.Context, token, by string) *APIError {
	token = strings.TrimSpace(token)
	if token == "" {
		return &APIError{http.StatusBadRequest, codeCivitaiTokenEmpty, "the token is empty"}
	}
	if !t.Available() {
		return t.Unsupported()
	}
	if err := t.put(ctx, token); err != nil {
		return err
	}
	enc, ref, err := t.sealer.SealTenantSecret(ctx, CivitaiKeyRef, token)
	if err != nil {
		return &APIError{http.StatusInternalServerError, codeCivitaiTokenStoreFailed, err.Error()}
	}
	if err := t.write(ctx, enc, ref, by); err != nil {
		return err
	}
	return nil
}

// Clear forgets the token in both places.
func (t *Civitai) Clear(ctx context.Context, by string) *APIError {
	if !t.Available() {
		return t.Unsupported()
	}
	if err := t.put(ctx, CivitaiSentinel); err != nil {
		return err
	}
	return t.write(ctx, "", "", by)
}

// Stage writes the stored token into the secret before an ingest that might need it. Run
// unconditionally, like the Hugging Face token's — the CP has no `GetSecretValue`, so nothing
// can be checked for staleness, and every ingest job carries whichever source it was given.
func (t *Civitai) Stage(ctx context.Context) *APIError {
	if !t.Available() {
		return nil
	}
	tok, err := t.Plaintext(ctx)
	if err != nil {
		return err
	}
	if tok == "" {
		return nil
	}
	return t.put(ctx, tok)
}

// Plaintext unseals the stored token.
func (t *Civitai) Plaintext(ctx context.Context) (string, *APIError) {
	enc, ref, err := readSettingPair(ctx, t.settings, CivitaiSetting, CivitaiRefSetting)
	if err != nil {
		return "", &APIError{http.StatusInternalServerError, codeCivitaiTokenStoreFailed, err.Error()}
	}
	if strings.TrimSpace(enc) == "" {
		return "", nil
	}
	tok, err := t.sealer.OpenTenantSecret(ctx, enc, ref)
	if err != nil {
		return "", &APIError{http.StatusInternalServerError, codeCivitaiTokenStoreFailed,
			"the stored Civitai token could not be unsealed: " + err.Error()}
	}
	return strings.TrimSpace(tok), nil
}

func (t *Civitai) put(ctx context.Context, value string) *APIError {
	_, err := t.sm.PutSecretValue(ctx, &secretsmanager.PutSecretValueInput{
		SecretId: aws.String(t.arn), SecretString: aws.String(value),
	})
	if err != nil {
		return &APIError{http.StatusBadGateway, codeCivitaiTokenPutFailed,
			"could not write the token into the deployment's secret: " + err.Error()}
	}
	return nil
}

func (t *Civitai) write(ctx context.Context, enc, ref, by string) *APIError {
	rows := [][2]string{
		{CivitaiSetting, enc},
		{CivitaiRefSetting, ref},
		{civitaiBySetting, by},
		{civitaiAtSetting, store.NowTS()},
	}
	if enc == "" {
		rows[3][1] = ""
	}
	for _, kv := range rows {
		if err := t.settings.SetSetting(ctx, kv[0], kv[1]); err != nil {
			return &APIError{http.StatusInternalServerError, codeCivitaiTokenStoreFailed, err.Error()}
		}
	}
	return nil
}

func (t *Civitai) Unsupported() *APIError {
	return &APIError{http.StatusConflict, codeCivitaiTokenUnsupported,
		"this deployment's engine stack has no secret to write the token into: update 60-engines"}
}

// NewCivitai wires the token onto an ingester. Nil-safe in every direction, like
// newEngineHfTokens.
func NewCivitai(def engine.IngestDef, settings store.SettingsStore,
	sealer Sealer, sm SecretWriter) *Civitai {
	t := &Civitai{settings: settings, sealer: sealer, sm: sm,
		arn: strings.TrimSpace(def.CivitaiTokenSecret)}
	if sealer == nil {
		t.arn = ""
	}
	return t
}
