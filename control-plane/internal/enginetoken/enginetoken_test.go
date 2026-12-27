package enginetoken

import (
	"context"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginetoken/enginetokentest"
)

// pairSettings can read a value and its reference in one statement, like the SQL store. Its
// single reads answer the reference of an older seal, as a rewrap between two reads would.
type pairSettings struct{ fakeSettings }

func (p *pairSettings) GetSettingPair(_ context.Context, valueKey, refKey string) (value, ref string, err error) {
	return p.rows[valueKey], p.rows[refKey], nil
}

func (p *pairSettings) GetSetting(ctx context.Context, key string) (string, error) {
	if key == HFRefSetting || key == CivitaiRefSetting {
		return "an-older-reference", nil
	}
	return p.fakeSettings.GetSetting(ctx, key)
}

func TestTokenAndItsReferenceAreReadTogetherWhereTheStoreCan(t *testing.T) {
	st, sm := &pairSettings{}, &enginetokentest.Secrets{}
	def := engine.IngestDef{TokenSecret: "arn-hf", CivitaiTokenSecret: "arn-civitai"}
	hf, civitai := NewHF(def, st, fakeSealer{}, sm), NewCivitai(def, st, fakeSealer{}, sm)
	if aerr := hf.Set(t.Context(), "hf_value", "admin1"); aerr != nil {
		t.Fatal(aerr.Message)
	}
	if aerr := civitai.Set(t.Context(), "civitai_value", "admin1"); aerr != nil {
		t.Fatal(aerr.Message)
	}
	if got, aerr := hf.Plaintext(t.Context()); aerr != nil || got != "hf_value" {
		t.Errorf("hf plaintext = %q %v", got, aerr)
	}
	if got, aerr := civitai.Plaintext(t.Context()); aerr != nil || got != "civitai_value" {
		t.Errorf("civitai plaintext = %q %v", got, aerr)
	}
}

// With nothing to seal with, a registration is refused before the token is written anywhere.
func TestTokenIsRefusedWithoutASealer(t *testing.T) {
	sm := &enginetokentest.Secrets{}
	def := engine.IngestDef{TokenSecret: "arn-hf", CivitaiTokenSecret: "arn-civitai"}
	if aerr := NewHF(def, &fakeSettings{}, nil, sm).Set(t.Context(), "v", "a"); aerr == nil || aerr.Code != codeHFTokenUnsupported {
		t.Errorf("hf set = %v, want %s", aerr, codeHFTokenUnsupported)
	}
	if aerr := NewCivitai(def, &fakeSettings{}, nil, sm).Set(t.Context(), "v", "a"); aerr == nil || aerr.Code != codeCivitaiTokenUnsupported {
		t.Errorf("civitai set = %v, want %s", aerr, codeCivitaiTokenUnsupported)
	}
	if sm.Count() != 0 {
		t.Errorf("a refused registration wrote %q", sm.Last())
	}
}
