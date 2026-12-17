package usagesvc

import (
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// settlingOpencode fails every ordinary reading and answers a settle.
type settlingOpencode struct {
	agents.Agent
	turns []transcript.Turn
}

func (settlingOpencode) KeyedCostRecorder() {}

func (settlingOpencode) UsageSource(session.Meta) (agents.UsageSource, bool) {
	return agents.UsageSource{Turns: func() ([]transcript.Turn, bool) { return nil, false }}, true
}

func (s settlingOpencode) SettleUsage(session.Meta) ([]transcript.Turn, bool) { return s.turns, true }

// A settle records from the kind's last reading; an ordinary pass never asks for it.
func TestFoldSettleUsesTheSettleReading(t *testing.T) {
	UseTempUsageDir(t)
	m := openMeta("oc13")
	turns := []transcript.Turn{openUser, openCall("msg_a", 1, false, 1), openUser, openCall("msg_c", 4, false, 9)}
	t.Cleanup(agentreg.SwapForTest(session.KindOpencode, settlingOpencode{agentreg.Of(session.KindOpencode), turns}))
	if n, err := commitSessionUsageFold(m, false); n != 0 || err != nil {
		t.Fatalf("an ordinary pass = %d rows, %v", n, err)
	}
	FinalizeSessionUsage(m)
	var sum float64
	for _, r := range usagex.ReadRows() {
		sum += r.CostUSD
	}
	if sum != 5 {
		t.Fatalf("ledger = $%v, want $5 (rows %+v)", sum, usagex.ReadRows())
	}
}
