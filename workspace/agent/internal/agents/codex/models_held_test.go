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
	if list, held, known := HeldModels(); !known || !held || len(list) != 1 {
		t.Errorf("fresh: %v, %v, %v", list, held, known)
	}
	modelsMu.Lock()
	modelsList = modelsList[:0]
	modelsMu.Unlock()
	if list, held, known := HeldModels(); !known || !held || len(list) != 0 {
		t.Errorf("fresh and empty: %v, %v, %v", list, held, known)
	}
	modelsMu.Lock()
	modelsAt = time.Now().Add(-time.Minute)
	if _, held, known := HeldModels(); known || held {
		t.Errorf("during a read: %v, %v", held, known)
	}
	modelsMu.Unlock()
	if _, held, known := HeldModels(); !known || held {
		t.Errorf("expired: %v, %v", held, known)
	}
}
