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
// by time. While the subagent runs that later turn is not recorded, so nothing moves (#6413).
func TestFoldWaitsForARunningSubagent(t *testing.T) {
	UseTempUsageDir(t)
	m := openMeta("oc10")
	a, c, late := openCall("msg_a", 1, false, 1), openCall("msg_c", 4, false, 9), openCall("msg_s", 8, true, 8)
	wantCost(t, m, []transcript.Turn{openUser, a, stillRunning(openTask), c, openUser}, 0)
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

// A reading that failed in part arrives with its first turn Open: nothing until the settle.
func TestFoldHoldsAReadingOpenFromItsFirstTurn(t *testing.T) {
	UseTempUsageDir(t)
	m := openMeta("oc13")
	turns := []transcript.Turn{stillRunning(openUser), openCall("msg_a", 1, false, 1), openUser, openCall("msg_c", 4, false, 9), openUser}
	wantCost(t, m, turns, 0)
	if n := foldOnce(t, m, turns, true); n != 2 {
		t.Fatalf("settle = %d rows, want 2", n)
	}
}

// A settle asks once more for a reading that failed or is held from its first turn, and keeps
// what it has when the second one is no better.
func TestFoldSettleAsksAgainForAReadingThatFailed(t *testing.T) {
	a, c := openCall("msg_a", 1, false, 1), openCall("msg_c", 4, false, 9)
	whole := []transcript.Turn{openUser, a, openUser, c}
	held := []transcript.Turn{stillRunning(openUser), a}
	type reading struct {
		turns []transcript.Turn
		ok    bool
	}
	prev := foldUsageSource
	t.Cleanup(func() { foldUsageSource = prev })
	for _, tc := range []struct {
		name          string
		first, second reading
		want          float64
	}{
		{"failed, then whole", reading{nil, false}, reading{whole, true}, 5},
		{"held, then whole", reading{held, true}, reading{whole, true}, 5},
		{"held, then failed", reading{held, true}, reading{nil, false}, 1},
		{"held, then shorter", reading{held, true}, reading{nil, true}, 1},
		{"held, then failed with turns", reading{held, true}, reading{whole, false}, 1},
		{"failed twice", reading{nil, false}, reading{nil, false}, 0},
	} {
		UseTempUsageDir(t)
		m := openMeta("oc14")
		asked := 0
		foldUsageSource = func(session.Meta) (string, func() ([]transcript.Turn, bool)) {
			return "", func() ([]transcript.Turn, bool) {
				asked++
				if asked == 1 {
					return tc.first.turns, tc.first.ok
				}
				return tc.second.turns, tc.second.ok
			}
		}
		FinalizeSessionUsage(m)
		var sum float64
		for _, r := range usagex.ReadRows() {
			sum += r.CostUSD
		}
		if sum != tc.want || asked != 2 {
			t.Errorf("%s: ledger = $%v after %d reads, want $%v after 2", tc.name, sum, asked, tc.want)
		}
	}
}
