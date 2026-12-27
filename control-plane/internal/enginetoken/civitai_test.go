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

// The operator's Civitai token registered from the Console, the same shape as the Hugging Face
// token (hf_test.go) and pinned for the same reasons: a panel that says
// "registered" while every ingest goes out anonymous, a "remove" that leaves a working token in
// the path the task reads, and the two tokens' secrets never crossing.

// A registered token reaches BOTH places, and neither is readable as itself, and it is sealed
// under its OWN key ref — not the Hugging Face token's, which would let one custodian rotation
// silently affect both accounts.
func TestCivitaiTokenIsSealedAtRestAndCarriedToTheSecret(t *testing.T) {
	tok, st, sm := civitaiTokenFixture(t)
	ctx := context.Background()

	if aerr := tok.Set(ctx, "civitai_secret_value", "admin1"); aerr != nil {
		t.Fatalf("set: %v", aerr.Message)
	}
	if got := sm.Last(); got != "civitai_secret_value" {
		t.Errorf("the secret holds %q, want the token — the ingest task reads this one", got)
	}
	stored, err := st.GetSetting(ctx, CivitaiSetting)
	if err != nil || stored == "" {
		t.Fatalf("setting: %q %v", stored, err)
	}
	if strings.Contains(stored, "civitai_secret_value") {
		t.Errorf("the settings row holds the token in clear: %q", stored)
	}
	if ref, _ := st.GetSetting(ctx, CivitaiRefSetting); ref != CivitaiKeyRef {
		t.Errorf("key ref = %q, want %q (an unsealable row is unrecoverable)", ref, CivitaiKeyRef)
	}
	if ref, _ := st.GetSetting(ctx, CivitaiRefSetting); ref == HFKeyRef {
		t.Errorf("the Civitai token is sealed under the Hugging Face token's key ref")
	}
	plain, aerr := tok.Plaintext(ctx)
	if aerr != nil || plain != "civitai_secret_value" {
		t.Errorf("plaintext = %q %v, want the token back", plain, aerr)
	}
}

// The view the panel reads never carries the value, and it does carry who and when.
func TestCivitaiTokenViewNeverCarriesTheToken(t *testing.T) {
	tok, _, _ := civitaiTokenFixture(t)
	ctx := context.Background()
	if v := tok.View(ctx); !v.Available || v.Configured {
		t.Fatalf("before registering: %+v, want available and not configured", v)
	}
	if aerr := tok.Set(ctx, "civitai_secret_value", "admin1"); aerr != nil {
		t.Fatalf("set: %v", aerr.Message)
	}
	v := tok.View(ctx)
	if !v.Configured || v.UpdatedBy != "admin1" || v.UpdatedAt == "" {
		t.Errorf("view = %+v, want configured with who and when", v)
	}
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), "civitai_secret") {
		t.Errorf("the token leaked into the panel's answer: %s", b)
	}
}

// A `PutSecretValue` that fails must leave NOTHING registered, the same order as the Hugging
// Face token's — see hf.go's Set for why the secret goes first.
func TestCivitaiTokenIsNotRegisteredWhenTheSecretRefusesTheWrite(t *testing.T) {
	tok, st, sm := civitaiTokenFixture(t)
	ctx := context.Background()
	sm.Fail = errors.New("AccessDeniedException: not authorized to perform secretsmanager:PutSecretValue")

	aerr := tok.Set(ctx, "civitai_secret_value", "admin1")
	if aerr == nil {
		t.Fatal("a refused secret write was reported as success")
	}
	if aerr.Code != codeCivitaiTokenPutFailed {
		t.Errorf("code = %q, want %q", aerr.Code, codeCivitaiTokenPutFailed)
	}
	if v, _ := st.GetSetting(ctx, CivitaiSetting); v != "" {
		t.Errorf("the setting was written anyway: %q", v)
	}
	if tok.View(ctx).Configured {
		t.Error("the panel would claim a token this deployment cannot use")
	}
}

// Removing it puts the sentinel back rather than leaving the last token in the secret.
func TestCivitaiTokenRemovalPutsTheSentinelBack(t *testing.T) {
	tok, st, sm := civitaiTokenFixture(t)
	ctx := context.Background()
	if aerr := tok.Set(ctx, "civitai_secret_value", "admin1"); aerr != nil {
		t.Fatalf("set: %v", aerr.Message)
	}
	if aerr := tok.Clear(ctx, "admin2"); aerr != nil {
		t.Fatalf("clear: %v", aerr.Message)
	}
	if got := sm.Last(); got != CivitaiSentinel {
		t.Errorf("the secret still holds %q after a removal", got)
	}
	if v, _ := st.GetSetting(ctx, CivitaiSetting); v != "" {
		t.Errorf("the sealed row survived the removal: %q", v)
	}
	if tok.View(ctx).Configured {
		t.Error("the panel still claims a token")
	}
}

// Every ingest carries the token into the secret again, the same "no way to detect staleness"
// reasoning as the Hugging Face token's.
func TestCivitaiTokenIsStagedBeforeEveryIngest(t *testing.T) {
	tok, _, sm := civitaiTokenFixture(t)
	ctx := context.Background()
	if aerr := tok.Set(ctx, "civitai_secret_value", "admin1"); aerr != nil {
		t.Fatalf("set: %v", aerr.Message)
	}
	before := sm.Count()
	if aerr := tok.Stage(ctx); aerr != nil {
		t.Fatalf("stage: %v", aerr.Message)
	}
	if sm.Count() != before+1 || sm.Last() != "civitai_secret_value" {
		t.Errorf("stage wrote %d time(s) (last %q), want one more write of the token",
			sm.Count()-before, sm.Last())
	}
	tok2, _, sm2 := civitaiTokenFixture(t)
	if aerr := tok2.Stage(ctx); aerr != nil {
		t.Fatalf("stage without a token: %v", aerr.Message)
	}
	if sm2.Count() != 0 {
		t.Errorf("staging without a registered token wrote %q", sm2.Last())
	}
}

// A stack that predates this feature declares no secret at all, and registration is refused in
// a way that names the fix — there is no legacy "the stack has its own" case here, unlike the
// Hugging Face token: Civitai never had a CloudFormation parameter to fall back on.
func TestCivitaiTokenOnAnOldStackRefusesRegistration(t *testing.T) {
	st := &fakeSettings{}
	tok := NewCivitai(engine.IngestDef{TaskDef: "af-ingest"}, st, fakeSealer{}, &enginetokentest.Secrets{})
	ctx := context.Background()

	if tok.Available() {
		t.Fatal("a stack with no secret reported itself as able to keep a token")
	}
	aerr := tok.Set(ctx, "civitai_secret_value", "admin1")
	if aerr == nil || aerr.Code != codeCivitaiTokenUnsupported {
		t.Fatalf("set on an old stack = %v, want %q", aerr, codeCivitaiTokenUnsupported)
	}
	v := tok.View(ctx)
	if v.Available || v.Configured {
		t.Errorf("view = %+v, want {available:false configured:false}", v)
	}
}
