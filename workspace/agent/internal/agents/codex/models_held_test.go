package codex

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

func TestHeldModels(t *testing.T) {
	modelsMu.Lock()
	wasList, wasAt := modelsList, modelsAt
	modelsList, modelsAt = []agents.ModelChoice{{ID: "gpt-9"}}, time.Now()
	modelsMu.Unlock()
	t.Cleanup(func() { modelsMu.Lock(); modelsList, modelsAt = wasList, wasAt; modelsMu.Unlock() })
	if list, known := HeldModels(); !known || len(list) != 1 {
		t.Errorf("fresh: %v, %v", list, known)
	}
	modelsMu.Lock()
	modelsAt = time.Now().Add(-time.Minute)
	if list, known := HeldModels(); known || list != nil {
		t.Errorf("during a read: %v, %v", list, known)
	}
	modelsMu.Unlock()
	if list, known := HeldModels(); !known || list != nil {
		t.Errorf("expired: %v, %v", list, known)
	}
}
