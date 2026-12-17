package usagesvc

import (
	"fmt"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

func apartMeta(name string) session.Meta {
	return session.Meta{Name: name, Kind: session.KindOpencode, Model: "opencode/big-pickle"}
}

func apartCall(id string, cost float64, side bool, sec int) transcript.Turn {
	tn := asstCost("big-pickle", 100, 10, 0, cost)
	tn.AnchorID, tn.TS, tn.Sidechain = id, fmt.Sprintf("2026-10-04T00:00:%02dZ", sec), side
	return tn
}

var (
	apartUser = transcript.Turn{Role: "user", Text: "u"}
	apartTask = transcript.Turn{Role: "user", Text: "task", Sidechain: true}
)

// ledgerCost is what the aggregation counts: replayed rows are dropped as it drops them.
func ledgerCost() (sum float64) {
	seen := usageDedupIndex{}
	for _, r := range usagex.ReadRows() {
		at := usageRowTime(r, "")
		if seen.accept(r, at) {
			sum += r.CostUSD
		}
	}
	return sum
}

// wantLedger folds turns twice: a second pass over the same reading must add nothing.
func wantLedger(t *testing.T, m session.Meta, turns []transcript.Turn, want float64) {
	t.Helper()
	foldOnce(t, m, turns, false)
	if n := foldOnce(t, m, turns, false); n != 0 {
		t.Fatalf("the same reading folded %d more rows", n)
	}
	if got := ledgerCost(); got != want {
		t.Fatalf("ledger = $%v, want $%v (rows %+v)", got, want, usagex.ReadRows())
	}
}

// A subagent's answer that turns up after a later turn of the conversation was recorded is inserted
// ahead of it by time. It is counted, and the recorded turn is not counted again (#6413).
func TestFoldLateSubagentTurn(t *testing.T) {
	a, c, late := apartCall("msg_a", 1, false, 1), apartCall("msg_c", 4, false, 9), apartCall("msg_sub", 8, true, 8)
	for name, tc := range map[string]struct{ before, after []transcript.Turn }{
		"between two recorded turns": {
			before: []transcript.Turn{apartUser, a, apartTask, c, apartUser},
			after:  []transcript.Turn{apartUser, a, apartTask, late, c, apartUser},
		},
		"with a new prompt between them": {
			before: []transcript.Turn{apartUser, a, apartTask, apartUser, c, apartUser},
			after:  []transcript.Turn{apartUser, a, apartTask, apartUser, late, c, apartUser},
		},
		"inside one run of the conversation": {
			before: []transcript.Turn{apartUser, a, c, apartUser},
			after:  []transcript.Turn{apartUser, a, apartTask, late, c, apartUser},
		},
	} {
		t.Run(name, func(t *testing.T) {
			UseTempUsageDir(t)
			m := apartMeta("oc10")
			wantLedger(t, m, tc.before, 5)
			wantLedger(t, m, tc.after, 13)
			next := append(tc.after[:len(tc.after):len(tc.after)], apartCall("msg_d", 16, false, 10), apartUser)
			wantLedger(t, m, next, 29)
		})
	}
}

// A subagent call that can still grow is left until it stops, and is taken then however much older
// than the recorded turns it is.
func TestFoldOpenSubagentCall(t *testing.T) {
	UseTempUsageDir(t)
	m := apartMeta("oc11")
	a, c := apartCall("msg_a", 1, false, 1), apartCall("msg_c", 4, false, 9)
	open := apartCall("msg_sub", 2, true, 3)
	open.Open = true
	wantLedger(t, m, []transcript.Turn{apartUser, a, apartTask, open, apartUser, c, apartUser}, 5)
	wantLedger(t, m, []transcript.Turn{apartUser, a, apartTask, apartCall("msg_sub", 8, true, 3), apartUser, c, apartUser}, 13)
}

// A store read does not say which subagent runs, so a call can be recorded before it ends. Later
// growth is added as a row that does not count the call again.
func TestFoldSubagentCallGrowth(t *testing.T) {
	UseTempUsageDir(t)
	m := apartMeta("oc12")
	a := apartCall("msg_a", 1, false, 1)
	read := func(sub transcript.Turn) []transcript.Turn {
		return []transcript.Turn{apartUser, a, apartTask, sub, apartUser}
	}
	wantLedger(t, m, read(apartCall("msg_sub", 2, true, 3)), 3)
	grown := apartCall("msg_sub", 8, true, 3)
	grown.OutTok = 30
	wantLedger(t, m, read(grown), 9)
	var out int
	calls := map[string]bool{}
	for _, r := range usagex.ReadRows() {
		if r.Sidechain {
			out += r.Out
			calls[r.Call] = true
		}
	}
	if out != 30 || len(calls) != 1 {
		t.Fatalf("subagent rows: out %d, calls %d; want 30 in one call (rows %+v)", out, len(calls), usagex.ReadRows())
	}
}

// A crash after the rows were appended and before the watermark was saved replays them: the
// aggregation drops the replayed subagent row by its key.
func TestFoldSubagentCallCrashWindow(t *testing.T) {
	UseTempUsageDir(t)
	m := apartMeta("oc13")
	turns := []transcript.Turn{apartUser, apartTask, apartCall("msg_sub", 2, true, 3), apartUser}
	for range 2 {
		st := usageFoldState{Sessions: map[string]usageFoldMark{}, Subagents: map[string]usageAgentMark{}}
		if _, err := foldSessionUsageWithTurns(m, &st, turns, false); err != nil {
			t.Fatal(err)
		}
	}
	if rows := usagex.ReadRows(); len(rows) != 2 || ledgerCost() != 2 {
		t.Fatalf("counted $%v, want $2 from the replayed pair (rows %+v)", ledgerCost(), rows)
	}
}

// A watermark left by an Agent that recorded by position holds its turns: none is appended again,
// what it had not recorded is, and a later late subagent turn is counted.
func TestFoldPositionalWatermarkTakenOver(t *testing.T) {
	UseTempUsageDir(t)
	m := apartMeta("oc14")
	a, sub, c := apartCall("msg_a", 1, false, 1), apartCall("msg_sub", 2, true, 3), apartCall("msg_c", 4, false, 9)
	st := usageFoldState{Sessions: map[string]usageFoldMark{
		m.Name: {Groups: 3, LastTS: c.TS, Uncapped: true, KeyedReconciled: true},
	}}
	if err := writeUsageFoldState(st); err != nil {
		t.Fatal(err)
	}
	recorded := []transcript.Turn{apartUser, a, apartTask, sub, apartUser, c, apartUser}
	wantLedger(t, m, recorded, 0)
	late := apartCall("msg_late", 8, true, 8)
	d := apartCall("msg_d", 16, false, 10)
	wantLedger(t, m, []transcript.Turn{apartUser, a, apartTask, sub, apartUser, late, c, apartUser, d, apartUser}, 24)
}

// The takeover also holds the cost-only calls a recorded turn absorbed, on either side.
func TestFoldPositionalWatermarkHoldsCostOnlyCalls(t *testing.T) {
	UseTempUsageDir(t)
	m := apartMeta("oc18")
	a, sub := apartCall("msg_a", 1, false, 1), apartCall("msg_sub", 2, true, 3)
	st := usageFoldState{Sessions: map[string]usageFoldMark{
		m.Name: {Groups: 2, LastTS: sub.TS, Uncapped: true, KeyedReconciled: true},
	}}
	if err := writeUsageFoldState(st); err != nil {
		t.Fatal(err)
	}
	wantLedger(t, m, []transcript.Turn{apartUser, a, costOnlyID("msg_a_empty", 4, false, "2026-10-04T00:00:02Z"),
		apartTask, sub, costOnlyID("msg_sub_empty", 8, true, "2026-10-04T00:00:03Z"), apartUser}, 0)
}

// A rollback reads Groups as the count of the one sequence, so it must not be lower than that.
func TestFoldApartKeepsGroupsForRollback(t *testing.T) {
	UseTempUsageDir(t)
	m := apartMeta("oc15")
	turns := []transcript.Turn{apartUser, apartCall("msg_a", 1, false, 1), apartTask, apartCall("msg_sub", 2, true, 3),
		apartCall("msg_c", 4, false, 9), apartUser}
	foldOnce(t, m, turns, false)
	if got := readUsageFoldState().Sessions[m.Name].Groups; got != 3 {
		t.Fatalf("groups = %d, want 3", got)
	}
}

// Another conversation in the same session (a new one, a reverted one): the recorded call is gone,
// so what is newer is taken and older calls, the subagents' too, are not.
func TestFoldApartAnotherConversation(t *testing.T) {
	UseTempUsageDir(t)
	m := apartMeta("oc16")
	wantLedger(t, m, []transcript.Turn{apartUser, apartCall("msg_a", 1, false, 5), apartUser}, 1)
	wantLedger(t, m, []transcript.Turn{apartUser, apartCall("msg_old", 2, false, 2), apartTask, apartCall("msg_oldsub", 4, true, 3),
		apartUser, apartCall("msg_new", 8, false, 9), apartUser}, 9)
}

// A subagent's trailing call is left like any trailing turn and settles with the session.
func TestFoldApartTrailingCallSettles(t *testing.T) {
	UseTempUsageDir(t)
	m := apartMeta("oc17")
	turns := []transcript.Turn{apartUser, apartCall("msg_a", 1, false, 1), apartTask, apartCall("msg_sub", 2, true, 3)}
	wantLedger(t, m, turns, 0) // the conversation's turn is still open too
	foldOnce(t, m, turns, true)
	if got := ledgerCost(); got != 3 {
		t.Fatalf("settled ledger = $%v, want $3 (rows %+v)", got, usagex.ReadRows())
	}
}
