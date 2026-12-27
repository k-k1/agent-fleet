package enginetoken

// The operator's Hugging Face token, registered from the Console instead of from a
// CloudFormation parameter (ADR 0072 decision 6 as revised, phase P5).
//
// Two places hold it and they are not equals. The SEALED SETTING is the record of truth: it
// survives a stack that is torn down and stood up again, and it is the value every ingest is
// staged from. The stack's Secrets Manager secret is a CARRYING PATH and nothing else —
// `secrets[].valueFrom` is the only way ECS gives a container a value without putting it in
// `environment`, which `DescribeTasks` returns in clear to anyone holding `ecs:DescribeTasks`
// (measured on the dev deployment, 2026-09-09).
//
// The CP can write that secret and cannot read it: 60-engines grants `PutSecretValue` on the
// one ARN and never `GetSecretValue`. So there is no way to ask whether the secret agrees with
// the setting, and the answer is not to ask — `Stage` writes the value again before every
// ingest that needs it.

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

// The settings rows. Deployment-wide, like the egress mode: the token buys access to a
// repository for the whole deployment's catalogue, and ADR 0072 decision 6 keeps it that way
// on purpose — a per-tenant token would let tenant A's acceptance stage a model tenant B then
// uses, which is the thing decision 10 exists to prevent.
const (
	HFSetting    = "engine_hf_token"
	HFRefSetting = "engine_hf_token_key_ref"
	hfBySetting  = "engine_hf_token_by"
	hfAtSetting  = "engine_hf_token_at"
)

// HFKeyRef is the custodian key this one deployment-wide value is sealed under.
// Everything else the custodian wraps is a tenant's, so it passes a tenant id; this is not,
// and a fixed ref says so rather than borrowing some tenant's key for a value that outlives
// that tenant.
const HFKeyRef = "deployment"

// HFSentinel is what the stack creates the secret holding, and what a cleared token
// writes back. The fetch container reads it as "no token" — an empty string is not available,
// because Secrets Manager refuses to store one.
const HFSentinel = "-"

// SecretWriter is the narrow Secrets Manager port: one call, and deliberately not the
// one that reads.
type SecretWriter interface {
	PutSecretValue(context.Context, *secretsmanager.PutSecretValueInput,
		...func(*secretsmanager.Options)) (*secretsmanager.PutSecretValueOutput, error)
}

// Sealer is the envelope the setting is stored in — the manager's, so this value
// is protected exactly like a tenant's IdP client secret, degrading to plaintext on a
// deployment with no master key the same way the rest of the CP does.
type Sealer interface {
	SealTenantSecret(ctx context.Context, keyRef, secret string) (enc, ref string, err error)
	OpenTenantSecret(ctx context.Context, enc, keyRef string) (string, error)
}

// HF is the registered token: the settings rows, the seal around them, and the
// secret they are carried through.
type HF struct {
	settings store.SettingsStore
	sealer   Sealer
	sm       SecretWriter
	// arn is the stack's secret. Empty on a stack that predates P5, where the token was a
	// CloudFormation parameter — there is nothing to write to, so nothing can be registered.
	arn string
	// legacy is what such a stack declared about itself. It is the whole answer there: no
	// registration is possible, and a gated repository either works or does not.
	legacy bool
}

// Available reports whether this deployment can be given a token at all. False means the
// stack has not been updated, which is a sentence the panel has to be able to say — the
// alternative is a form that accepts a token and silently changes nothing.
func (t *HF) Available() bool {
	return t != nil && t.settings != nil && t.sm != nil && strings.TrimSpace(t.arn) != ""
}

// Configured reports whether a gated repository can be taken in. On a pre-P5 stack that is
// what the table declared; otherwise it is a fact about the settings row.
func (t *HF) Configured(ctx context.Context) bool {
	if t == nil {
		return false
	}
	if !t.Available() {
		return t.legacy
	}
	v, err := t.settings.GetSetting(ctx, HFSetting)
	if err != nil {
		// A store that cannot answer is not a deployment without a token: saying "no token"
		// here would put "accept the licence on Hugging Face first" in front of somebody whose
		// token is fine. Assume the token is there and let the ingest fail with the real
		// reason.
		log.Printf("engines: hf token setting unreadable: %v", err)
		return true
	}
	return strings.TrimSpace(v) != ""
}

// HFStatus is what the panel reads. A named type rather than a bare map: the map
// goldens can only pin what a map happens to hold today, and this shape is a contract the
// Console reads three fields out of.
//
// It never carries the token, its length or a prefix of it. The CP cannot read the secret
// back, and a screen has no use for the value.
type HFStatus struct {
	// Available is whether this deployment can be given a token at all — false on a stack that
	// predates P5, which the panel has to be able to say. The alternative is a form that
	// accepts a token and silently changes nothing.
	Available bool `json:"available"`
	// Configured is whether a gated repository can be taken in.
	Configured bool `json:"configured"`
	// StackToken marks the pre-P5 deployment whose token came from CloudFormation: a working
	// deployment with nothing to register, which is not the same as a broken one.
	StackToken bool   `json:"stack_token,omitempty"`
	UpdatedBy  string `json:"updated_by,omitempty"`
	UpdatedAt  string `json:"updated_at,omitempty"`
}

// View is what the panel shows. Not `status`: the map goldens resolve a call by method name
// alone, and another type's status would lend this site its key set.
func (t *HF) View(ctx context.Context) HFStatus {
	if t == nil {
		return HFStatus{}
	}
	if !t.Available() {
		return HFStatus{Configured: t.legacy, StackToken: t.legacy}
	}
	out := HFStatus{Available: true}
	enc, err := t.settings.GetSetting(ctx, HFSetting)
	if err != nil {
		log.Printf("engines: hf token setting unreadable: %v", err)
		return out
	}
	if strings.TrimSpace(enc) == "" {
		return out
	}
	out.Configured = true
	if by, err := t.settings.GetSetting(ctx, hfBySetting); err == nil {
		out.UpdatedBy = by
	}
	if at, err := t.settings.GetSetting(ctx, hfAtSetting); err == nil {
		out.UpdatedAt = at
	}
	return out
}

// Set seals the token, writes it down and carries it to the secret. The order is deliberate:
// the secret is written FIRST, because a setting saved against a `PutSecretValue` that will
// keep failing is a deployment whose panel says "registered" and whose every ingest is
// anonymous. A secret written and a setting that then fails to save is the harmless direction
// — the next successful registration overwrites it, and nothing reads the secret except an
// ingest this CP starts.
func (t *HF) Set(ctx context.Context, token, by string) *APIError {
	// Trimmed for the reason PARAMETERS-60-engines.md records: a trailing newline travels into
	// the Authorization header and comes back as a 401 that reads exactly like an unaccepted
	// licence.
	token = strings.TrimSpace(token)
	if token == "" {
		return &APIError{http.StatusBadRequest, codeHFTokenEmpty, "the token is empty"}
	}
	if !t.Available() {
		return t.Unsupported()
	}
	if err := t.put(ctx, token); err != nil {
		return err
	}
	enc, ref, err := t.sealer.SealTenantSecret(ctx, HFKeyRef, token)
	if err != nil {
		return &APIError{http.StatusInternalServerError, codeHFTokenStoreFailed, err.Error()}
	}
	if err := t.write(ctx, enc, ref, by); err != nil {
		return err
	}
	return nil
}

// Clear forgets the token in both places. The secret goes back to the sentinel rather than
// being left as it was: "removed" that leaves a working token in the path an ingest reads is
// the one outcome nobody would check for.
func (t *HF) Clear(ctx context.Context, by string) *APIError {
	if !t.Available() {
		return t.Unsupported()
	}
	if err := t.put(ctx, HFSentinel); err != nil {
		return err
	}
	return t.write(ctx, "", "", by)
}

// Stage writes the stored token into the secret before an ingest that needs it. It runs every
// time rather than when something looks stale, because nothing can look stale: the CP has no
// `GetSecretValue`, and a stack rebuilt under a registered token holds the sentinel with no
// way to notice.
func (t *HF) Stage(ctx context.Context) *APIError {
	if !t.Available() {
		return nil // a pre-P5 stack carries the token itself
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

// Plaintext unseals the stored token. An unreadable value is an ERROR, never an empty token,
// for the reason OpenTenantSecret gives: an anonymous fetch of a gated repository fails with a
// 401 that names the licence, and nobody traces that back to a key change.
func (t *HF) Plaintext(ctx context.Context) (string, *APIError) {
	enc, ref, err := readSettingPair(ctx, t.settings, HFSetting, HFRefSetting)
	if err != nil {
		return "", &APIError{http.StatusInternalServerError, codeHFTokenStoreFailed, err.Error()}
	}
	if strings.TrimSpace(enc) == "" {
		return "", nil
	}
	tok, err := t.sealer.OpenTenantSecret(ctx, enc, ref)
	if err != nil {
		return "", &APIError{http.StatusInternalServerError, codeHFTokenStoreFailed,
			"the stored Hugging Face token could not be unsealed: " + err.Error()}
	}
	return strings.TrimSpace(tok), nil
}

func (t *HF) put(ctx context.Context, value string) *APIError {
	_, err := t.sm.PutSecretValue(ctx, &secretsmanager.PutSecretValueInput{
		SecretId: aws.String(t.arn), SecretString: aws.String(value),
	})
	if err != nil {
		return &APIError{http.StatusBadGateway, codeHFTokenPutFailed,
			"could not write the token into the deployment's secret: " + err.Error()}
	}
	return nil
}

func (t *HF) write(ctx context.Context, enc, ref, by string) *APIError {
	rows := [][2]string{
		{HFSetting, enc},
		{HFRefSetting, ref},
		{hfBySetting, by},
		{hfAtSetting, store.NowTS()},
	}
	if enc == "" {
		rows[3][1] = ""
	}
	for _, kv := range rows {
		if err := t.settings.SetSetting(ctx, kv[0], kv[1]); err != nil {
			return &APIError{http.StatusInternalServerError, codeHFTokenStoreFailed, err.Error()}
		}
	}
	return nil
}

func (t *HF) Unsupported() *APIError {
	return &APIError{http.StatusConflict, codeHFTokenUnsupported,
		"this deployment's engine stack has no secret to write the token into: update 60-engines"}
}

// NewHF wires the token onto an ingester. Nil-safe in every direction: a
// deployment with no store, no AWS or a pre-P5 table still gets an object that answers
// `Available() == false` rather than a nil check at each call site.
func NewHF(def engine.IngestDef, settings store.SettingsStore,
	sealer Sealer, sm SecretWriter) *HF {
	t := &HF{settings: settings, sealer: sealer, sm: sm,
		arn: strings.TrimSpace(def.TokenSecret), legacy: def.HasToken}
	if sealer == nil {
		t.arn = ""
	}
	return t
}
