package enginegw

import (
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun/enginetest"
	"net/http/httptest"
	"testing"
)

// engineUpstreamTarget refuses on its own, so a second caller that skips serve's check cannot
// bring the escape back.
func TestEngineUpstreamTargetRefusesAnUnsafePath(t *testing.T) {
	st := enginetest.NewImageEngine(t, "http://192.0.2.20:8080", &enginetest.ECS{Desired: 1, Running: 1})
	r := httptest.NewRequest("GET", "/engine/image/v1/x", nil)
	r.SetPathValue("path", "../slots")
	if got, err := engineUpstreamTarget(st, r); err == nil {
		t.Errorf("engineUpstreamTarget = %q, want an error", got)
	}
	r.SetPathValue("path", "models")
	if got, err := engineUpstreamTarget(st, r); err != nil || got != "http://192.0.2.20:8080/v1/models" {
		t.Errorf("engineUpstreamTarget = %q, %v", got, err)
	}
}
