package enginetoken

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginetoken/enginetokentest"
)

// The operator's Hugging Face token registered from the Console (ADR 0072 decision 6 as
// revised, phase P5). What is pinned here is the part that has no second chance to be noticed:
// a panel that says "registered" while every ingest goes out anonymous, a "remove" that leaves
// a working token in the path the task reads, and a stack that was rebuilt under a registered
// token and now holds the sentinel.

// A registered token reaches BOTH places, and neither of them is readable as itself: the
// settings row is ciphertext, and the only plaintext copy went to the secret the CP cannot
// read back.
func TestHfTokenIsSealedAtRestAndCarriedToTheSecret(t *testing.T) {
	tok, st, sm := hfTokenFixture(t)
	ctx := context.Background()

	if aerr := tok.Set(ctx, "hf_secret_value", "admin1"); aerr != nil {
		t.Fatalf("set: %v", aerr.Message)
	}
	if got := sm.Last(); got != "hf_secret_value" {
		t.Errorf("the secret holds %q, want the token — the ingest task reads this one", got)
	}
	stored, err := st.GetSetting(ctx, HFSetting)
	if err != nil || stored == "" {
		t.Fatalf("setting: %q %v", stored, err)
	}
	if strings.Contains(stored, "hf_secret_value") {
		t.Errorf("the settings row holds the token in clear: %q", stored)
	}
	if ref, _ := st.GetSetting(ctx, HFRefSetting); ref != HFKeyRef {
		t.Errorf("key ref = %q, want %q (an unsealable row is unrecoverable)", ref, HFKeyRef)
	}
	// And it comes back out: a sealed value nobody can open is the same as no token, discovered
	// nine minutes into a Fargate task.
	plain, aerr := tok.Plaintext(ctx)
	if aerr != nil || plain != "hf_secret_value" {
		t.Errorf("plaintext = %q %v, want the token back", plain, aerr)
	}
}

// The view the panel reads never carries the value, and it does carry who and when.
func TestHfTokenViewNeverCarriesTheToken(t *testing.T) {
	tok, _, _ := hfTokenFixture(t)
	ctx := context.Background()
	if v := tok.View(ctx); !v.Available || v.Configured {
		t.Fatalf("before registering: %+v, want available and not configured", v)
	}
	if aerr := tok.Set(ctx, "hf_secret_value", "admin1"); aerr != nil {
		t.Fatalf("set: %v", aerr.Message)
	}
	v := tok.View(ctx)
	if !v.Configured || v.UpdatedBy != "admin1" || v.UpdatedAt == "" {
		t.Errorf("view = %+v, want configured with who and when", v)
	}
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), "hf_secret") {
		t.Errorf("the token leaked into the panel's answer: %s", b)
	}
}

// 🔴 A `PutSecretValue` that fails must leave NOTHING registered. The other order — save, then
// try to carry — produces a deployment whose panel says a token is registered and whose every
// ingest goes out anonymous, and the 401 that follows names the licence, not the token.
func TestHfTokenIsNotRegisteredWhenTheSecretRefusesTheWrite(t *testing.T) {
	tok, st, sm := hfTokenFixture(t)
	ctx := context.Background()
	sm.Fail = errors.New("AccessDeniedException: not authorized to perform secretsmanager:PutSecretValue")

	aerr := tok.Set(ctx, "hf_secret_value", "admin1")
	if aerr == nil {
		t.Fatal("a refused secret write was reported as success")
	}
	if aerr.Code != codeHFTokenPutFailed {
		t.Errorf("code = %q, want %q (IAM is the thing to go and look at)", aerr.Code, codeHFTokenPutFailed)
	}
	if v, _ := st.GetSetting(ctx, HFSetting); v != "" {
		t.Errorf("the setting was written anyway: %q", v)
	}
	if tok.View(ctx).Configured {
		t.Error("the panel would claim a token this deployment cannot use")
	}
	if tok.Configured(ctx) {
		t.Error("a gated ingest would be allowed to start and fail with a 401 about the licence")
	}
}

// Removing it puts the sentinel back rather than leaving the last token in the secret. Nobody
// would check for that: the row is gone, the panel is honest, and the task still has a token.
func TestHfTokenRemovalPutsTheSentinelBack(t *testing.T) {
	tok, st, sm := hfTokenFixture(t)
	ctx := context.Background()
	if aerr := tok.Set(ctx, "hf_secret_value", "admin1"); aerr != nil {
		t.Fatalf("set: %v", aerr.Message)
	}
	if aerr := tok.Clear(ctx, "admin2"); aerr != nil {
		t.Fatalf("clear: %v", aerr.Message)
	}
	if got := sm.Last(); got != HFSentinel {
		t.Errorf("the secret still holds %q after a removal", got)
	}
	if v, _ := st.GetSetting(ctx, HFSetting); v != "" {
		t.Errorf("the sealed row survived the removal: %q", v)
	}
	if tok.View(ctx).Configured {
		t.Error("the panel still claims a token")
	}
}

// 🔴 Every ingest carries the token into the secret again. Not "when it looks stale" — nothing
// can look stale here, because the CP has no GetSecretValue: a stack torn down and stood up
// again holds the sentinel while the DB holds a token, and the only symptom would be a 401.
func TestHfTokenIsStagedBeforeEveryIngest(t *testing.T) {
	tok, _, sm := hfTokenFixture(t)
	ctx := context.Background()
	if aerr := tok.Set(ctx, "hf_secret_value", "admin1"); aerr != nil {
		t.Fatalf("set: %v", aerr.Message)
	}
	before := sm.Count()
	if aerr := tok.Stage(ctx); aerr != nil {
		t.Fatalf("stage: %v", aerr.Message)
	}
	if sm.Count() != before+1 || sm.Last() != "hf_secret_value" {
		t.Errorf("stage wrote %d time(s) (last %q), want one more write of the token",
			sm.Count()-before, sm.Last())
	}
	// With no token registered there is nothing to carry, and staging must not overwrite the
	// secret with an empty value (Secrets Manager refuses one) or with the sentinel (a stack
	// parameter deployment would lose its own token).
	tok2, _, sm2 := hfTokenFixture(t)
	if aerr := tok2.Stage(ctx); aerr != nil {
		t.Fatalf("stage without a token: %v", aerr.Message)
	}
	if sm2.Count() != 0 {
		t.Errorf("staging without a registered token wrote %q", sm2.Last())
	}
}

// A stack that predates P5 declares `hasToken` and no secret. Registration is refused in a way
// that names the fix, and the deployment keeps working: its gated repositories still resolve.
func TestHfTokenOnAPreP5StackRefusesRegistrationAndKeepsWorking(t *testing.T) {
	st := &fakeSettings{}
	tok := NewHF(engine.IngestDef{TaskDef: "af-ingest", HasToken: true}, st, fakeSealer{}, &enginetokentest.Secrets{})
	ctx := context.Background()

	if tok.Available() {
		t.Fatal("a stack with no secret reported itself as able to keep a token")
	}
	aerr := tok.Set(ctx, "hf_secret_value", "admin1")
	if aerr == nil || aerr.Code != codeHFTokenUnsupported {
		t.Fatalf("set on a pre-P5 stack = %v, want %q", aerr, codeHFTokenUnsupported)
	}
	if !tok.Configured(ctx) {
		t.Error("the stack's own token stopped counting — gated repositories would be refused")
	}
	v := tok.View(ctx)
	if v.Available || !v.Configured || !v.StackToken {
		t.Errorf("view = %+v, want {available:false configured:true stack_token:true}", v)
	}
}
