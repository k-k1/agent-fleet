package engineadmin

import (
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineingest"
)

func TestEngineIngestRefusalKeepsItsStatusCodeAndWords(t *testing.T) {
	got := engineIngestErr(&engineingest.APIError{Status: 409, Code: "taken", Message: "held"})
	if got == nil || got.Status != 409 || got.Code != "taken" || got.Message != "held" {
		t.Errorf("refusal = %+v", got)
	}
	if engineIngestErr(nil) != nil {
		t.Error("no refusal became one")
	}
}
