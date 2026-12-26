package usagesvc

import (
	"fmt"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

var (
	openUser = transcript.Turn{Role: "user", Text: "u"}
	openTask = transcript.Turn{Role: "user", Text: "task", Sidechain: true}
)

func openMeta(name string) session.Meta {
	return session.Meta{Name: name, Kind: session.KindOpencode, Model: "opencode/big-pickle"}
}

func openCall(id string, cost float64, side bool, sec int) transcript.Turn {
	tn := asstCost("big-pickle", 100, 10, 0, cost)
	tn.AnchorID, tn.Sidechain, tn.TS = id, side, fmt.Sprintf("2026-10-04T00:00:%02dZ", sec)
	return tn
}

// stillRunning is how a running subagent's newest turn arrives.
func stillRunning(t transcript.Turn) transcript.Turn {
	t.Open = true
	return t
}

// wantCost folds the reading twice (the second pass must add nothing) and sums the ledger.
func wantCost(t *testing.T, m session.Meta, turns []transcript.Turn, want float64) {
	t.Helper()
	foldOnce(t, m, turns, false)
	if n := foldOnce(t, m, turns, false); n != 0 {
		t.Fatalf("the same reading folded %d more rows", n)
	}
	var sum float64
	for _, r := range usagex.ReadRows() {
		sum += r.CostUSD
	}
	if sum != want {
		t.Fatalf("ledger = $%v, want $%v (rows %+v)", sum, want, usagex.ReadRows())
	}
}

// A subagent's answer that turns up after a later turn of the conversation is inserted ahead of it
// by time. While the subagent runs that later turn is not recorded, so nothing moves (#6413). The
// answer ahead of the subagent's prompt is closed by that prompt, and is.
func TestFoldWaitsForARunningSubagent(t *testing.T) {
	UseTempUsageDir(t)
	m := openMeta("oc10")
	a, c, late := openCall("msg_a", 1, false, 1), openCall("msg_c", 4, false, 9), openCall("msg_s", 8, true, 8)
	wantCost(t, m, []transcript.Turn{openUser, a, stillRunning(openTask), c, openUser}, 1)
	wantCost(t, m, []transcript.Turn{openUser, a, openTask, late, c, openUser}, 13)
}

// What closed ahead of the running subagent's newest turn is recorded as usual.
func TestFoldRecordsWhatIsAheadOfARunningSubagent(t *testing.T) {
	UseTempUsageDir(t)
	m := openMeta("oc11")
	a, c := openCall("msg_a", 1, false, 1), openCall("msg_c", 4, false, 9)
	wantCost(t, m, []transcript.Turn{openUser, a, openUser, stillRunning(openTask), c, openUser}, 1)
	wantCost(t, m, []transcript.Turn{openUser, a, openUser, openTask, openCall("msg_s", 8, true, 5), c, openUser}, 13)
}

// A settle records everything, running subagent or not.
func TestFoldSettleTakesWhatIsBehindARunningSubagent(t *testing.T) {
	UseTempUsageDir(t)
	m := openMeta("oc12")
	turns := []transcript.Turn{openUser, openCall("msg_a", 1, false, 1), stillRunning(openTask), openCall("msg_c", 4, false, 9)}
	if n := foldOnce(t, m, turns, true); n != 2 {
		t.Fatalf("settle = %d rows, want 2", n)
	}
}

// The caller's own answer, still growing, is held with the subagent's prompt behind it.
func TestFoldHoldsARunningCallerAheadOfAnOpenPrompt(t *testing.T) {
	UseTempUsageDir(t)
	m := openMeta("oc13")
	a, grown := openCall("msg_a", 1, false, 1), openCall("msg_a", 3, false, 1)
	wantCost(t, m, []transcript.Turn{openUser, stillRunning(a), stillRunning(openTask)}, 0)
	wantCost(t, m, []transcript.Turn{openUser, grown, stillRunning(openTask)}, 3)
	wantCost(t, m, []transcript.Turn{openUser, grown, openTask, openCall("msg_s", 8, true, 5), openUser}, 11)
}

// A cost with nothing to display, alone ahead of an open prompt, is closed by it too, once.
func TestFoldRecordsACostOnlyRowAheadOfAnOpenPrompt(t *testing.T) {
	UseTempUsageDir(t)
	m := openMeta("oc14")
	x := openCall("msg_x", 2, false, 1)
	x.CostOnly = true
	wantCost(t, m, []transcript.Turn{openUser, x, stillRunning(openTask)}, 2)
	wantCost(t, m, []transcript.Turn{openUser, x, openTask, openCall("msg_s", 8, true, 5), openUser}, 10)
}

// The conversation's later answer that ended is closed by the running subagent's answer behind it,
// which is not recorded itself.
func TestFoldRecordsAnEndedAnswerAheadOfAnOpenOne(t *testing.T) {
	UseTempUsageDir(t)
	m := openMeta("oc15")
	a, c := openCall("msg_a", 1, false, 1), openCall("msg_c", 4, false, 5)
	s, grown := openCall("msg_s", 8, true, 9), openCall("msg_s", 16, true, 9)
	wantCost(t, m, []transcript.Turn{openUser, a, openTask, c, stillRunning(s)}, 5)
	wantCost(t, m, []transcript.Turn{openUser, a, openTask, c, grown, openUser}, 21)
}
