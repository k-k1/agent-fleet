package usagesvc

import (
	"fmt"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

func byIDMeta(name string) session.Meta {
	return session.Meta{Name: name, Kind: session.KindOpencode, Model: "opencode/big-pickle"}
}

func byIDCall(id string, cost float64, side bool, sec int) transcript.Turn {
	tn := asstCost("big-pickle", 100, 10, 0, cost)
	tn.AnchorID, tn.TS, tn.Sidechain = id, fmt.Sprintf("2026-10-04T00:00:%02dZ", sec), side
	return tn
}

var (
	byIDUser = transcript.Turn{Role: "user", Text: "u"}
	byIDTask = transcript.Turn{Role: "user", Text: "task", Sidechain: true}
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
	a, c, late := byIDCall("msg_a", 1, false, 1), byIDCall("msg_c", 4, false, 9), byIDCall("msg_sub", 8, true, 8)
	for name, tc := range map[string]struct{ before, after []transcript.Turn }{
		"between two recorded turns": {
			before: []transcript.Turn{byIDUser, a, byIDTask, c, byIDUser},
			after:  []transcript.Turn{byIDUser, a, byIDTask, late, c, byIDUser},
		},
		"with a new prompt between them": {
			before: []transcript.Turn{byIDUser, a, byIDTask, byIDUser, c, byIDUser},
			after:  []transcript.Turn{byIDUser, a, byIDTask, byIDUser, late, c, byIDUser},
		},
		"inside one run of the conversation": {
			before: []transcript.Turn{byIDUser, a, c, byIDUser},
			after:  []transcript.Turn{byIDUser, a, byIDTask, late, c, byIDUser},
		},
	} {
		t.Run(name, func(t *testing.T) {
			UseTempUsageDir(t)
			m := byIDMeta("oc10")
			wantLedger(t, m, tc.before, 5)
			wantLedger(t, m, tc.after, 13)
			next := append(tc.after[:len(tc.after):len(tc.after)], byIDCall("msg_d", 16, false, 10), byIDUser)
			wantLedger(t, m, next, 29)
		})
	}
}

// A subagent call that can still grow is left until it stops, and is taken then however much older
// than the recorded turns it is.
func TestFoldOpenSubagentCall(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc11")
	a, c := byIDCall("msg_a", 1, false, 1), byIDCall("msg_c", 4, false, 9)
	open := byIDCall("msg_sub", 2, true, 3)
	open.Open = true
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDTask, open, byIDUser, c, byIDUser}, 5)
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDTask, byIDCall("msg_sub", 8, true, 3), byIDUser, c, byIDUser}, 13)
}

// A crash after the rows were appended and before the watermark was saved replays them: the
// aggregation drops the replay.
func TestFoldByIDCrashWindow(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc13")
	turns := []transcript.Turn{byIDUser, byIDTask, byIDCall("msg_sub", 2, true, 3), byIDUser}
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

// A watermark left by an Agent that recorded by position holds no ids: nothing up to its newest
// turn is appended again, what is newer is, and a later late subagent turn is counted.
func TestFoldPositionalWatermarkTakenOver(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc14")
	a, sub, c := byIDCall("msg_a", 1, false, 1), byIDCall("msg_sub", 2, true, 3), byIDCall("msg_c", 4, false, 9)
	st := usageFoldState{Sessions: map[string]usageFoldMark{
		m.Name: {Groups: 3, LastTS: c.TS, Uncapped: true, KeyedReconciled: true},
	}}
	if err := writeUsageFoldState(st); err != nil {
		t.Fatal(err)
	}
	// msg_early turned up after the old Agent's last pass, ahead of the turn it recorded: that turn
	// must not be appended again. The early call itself cannot be told apart, and is left out.
	early := byIDCall("msg_early", 32, true, 7)
	recorded := []transcript.Turn{byIDUser, a, byIDTask, sub, byIDUser, early, c, byIDUser}
	wantLedger(t, m, recorded, 0)
	late := byIDCall("msg_late", 8, true, 8)
	d := byIDCall("msg_d", 16, false, 10)
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDTask, sub, byIDUser, early, late, c, byIDUser, d, byIDUser}, 24)
}

// The cost-only calls of an older turn are held too, on either side.
func TestFoldPositionalWatermarkHoldsCostOnlyCalls(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc18")
	a, sub := byIDCall("msg_a", 1, false, 1), byIDCall("msg_sub", 2, true, 3)
	st := usageFoldState{Sessions: map[string]usageFoldMark{
		m.Name: {Groups: 2, LastTS: sub.TS, Uncapped: true, KeyedReconciled: true},
	}}
	if err := writeUsageFoldState(st); err != nil {
		t.Fatal(err)
	}
	wantLedger(t, m, []transcript.Turn{byIDUser, a, costOnlyID("msg_a_empty", 4, false, "2026-10-04T00:00:02Z"),
		byIDTask, sub, costOnlyID("msg_sub_empty", 8, true, "2026-10-04T00:00:03Z"), byIDUser}, 0)
}

// A rollback reads Groups as the count of the one sequence, so it must not be lower than that.
func TestFoldByIDKeepsGroupsForRollback(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc15")
	sub := byIDCall("msg_sub", 2, true, 3)
	sub.Open = true
	turns := []transcript.Turn{byIDUser, byIDCall("msg_a", 1, false, 1), byIDTask, sub, byIDCall("msg_c", 4, false, 9), byIDUser}
	foldOnce(t, m, turns, false)
	if got := readUsageFoldState().Sessions[m.Name].Groups; got != 3 {
		t.Fatalf("groups = %d, want 3", got)
	}
}

// Another conversation in the same session (a new one, a reverted one): the recorded call is gone,
// so what is newer is taken and older calls, the subagents' too, are not.
func TestFoldByIDAnotherConversation(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc16")
	wantLedger(t, m, []transcript.Turn{byIDUser, byIDCall("msg_a", 1, false, 5), byIDUser}, 1)
	wantLedger(t, m, []transcript.Turn{byIDUser, byIDCall("msg_old", 2, false, 2), byIDUser,
		costOnlyID("msg_oldempty", 16, false, "2026-10-04T00:00:02Z"), byIDTask, byIDCall("msg_oldsub", 4, true, 3),
		byIDUser, byIDCall("msg_new", 8, false, 9), byIDUser}, 9)
}

// A subagent's trailing call is left like any trailing turn and settles with the session.
func TestFoldByIDTrailingCallSettles(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc17")
	turns := []transcript.Turn{byIDUser, byIDCall("msg_a", 1, false, 1), byIDTask, byIDCall("msg_sub", 2, true, 3)}
	wantLedger(t, m, turns, 1) // the subagent's prompt closes the conversation's turn
	foldOnce(t, m, turns, true)
	if got := ledgerCost(); got != 3 {
		t.Fatalf("settled ledger = $%v, want $3 (rows %+v)", got, usagex.ReadRows())
	}
}

// A read that lacks the newest recorded call for a while (a revert, a page that failed) holds no
// call it has not seen recorded.
func TestFoldByIDCallMissingForAWhile(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc19")
	a, c, sub := byIDCall("msg_a", 1, false, 1), byIDCall("msg_c", 4, false, 9), byIDCall("msg_sub", 8, true, 3)
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDUser, c, byIDUser}, 5)
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDTask, sub, byIDUser}, 13)
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDTask, sub, byIDUser, c, byIDUser}, 13)
}

// A billed call that showed nothing and turns up late is counted, whether it stands alone or falls
// in front of a recorded call of the same turn.
func TestFoldByIDLateCostOnlyCall(t *testing.T) {
	a, c := byIDCall("msg_a", 1, false, 1), byIDCall("msg_c", 4, false, 9)
	late := costOnlyID("msg_late", 8, false, "2026-10-04T00:00:05Z")
	for name, after := range map[string][]transcript.Turn{
		"alone":                  {byIDUser, a, byIDUser, late, byIDUser, c, byIDUser},
		"before a recorded call": {byIDUser, a, byIDUser, late, c, byIDUser},
	} {
		t.Run(name, func(t *testing.T) {
			UseTempUsageDir(t)
			m := byIDMeta("oc20")
			wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDUser, c, byIDUser}, 5)
			wantLedger(t, m, after, 13)
		})
	}
}

// The takeover of a positional watermark leaves no hole: a call it had not recorded is taken even
// when a later one was recorded by a keyed row.
func TestFoldPositionalWatermarkWithKeyedRow(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc21")
	a, b, k := byIDCall("msg_a", 1, false, 1), byIDCall("msg_b", 4, false, 5), byIDCall("msg_k", 2, false, 9)
	st := usageFoldState{Sessions: map[string]usageFoldMark{
		m.Name: {Groups: 1, LastTS: a.TS, Uncapped: true, OrphanKeys: []string{"msg_k"}},
	}}
	if err := writeUsageFoldState(st); err != nil {
		t.Fatal(err)
	}
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDUser, b, byIDUser, k, byIDUser}, 4)
}

// A running call that gave two turns (a failed compaction: its error and its cost) is left whole:
// no row for either until it is done.
func TestFoldRunningCallWithTwoTurns(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc22")
	failed := byIDCall("msg_comp", 0, true, 3)
	failed.InTok, failed.OutTok = 0, 0
	cost := costOnlyID("msg_comp", 2, true, "2026-10-04T00:00:03Z")
	cost.Open = true
	turns := []transcript.Turn{byIDUser, byIDCall("msg_a", 1, false, 1), byIDTask, failed, cost, byIDUser}
	wantLedger(t, m, turns, 1)
	if n := len(usagex.ReadRows()); n != 1 {
		t.Fatalf("%d rows while the call runs, want 1", n)
	}
}

// A cost-only call recorded inside a turn's row stays recorded when a late subagent call splits the
// row and leaves it alone.
func TestFoldByIDCostOnlyCallSplitFromItsRow(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc23")
	a := byIDCall("msg_a", 1, false, 1)
	empty := costOnlyID("msg_empty", 4, false, "2026-10-04T00:00:05Z")
	wantLedger(t, m, []transcript.Turn{byIDUser, a, empty, byIDUser}, 5)
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDTask, byIDCall("msg_sub", 8, true, 3), empty, byIDUser}, 13)
}

// A cost-only row an earlier Agent recorded can be newer than its newest turn (cost-only rows do
// not move it): its key keeps it from being appended again.
func TestFoldPositionalWatermarkKeyedRowNewerThanItsTurns(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc24")
	a := byIDCall("msg_a", 1, false, 1)
	st := usageFoldState{Sessions: map[string]usageFoldMark{
		m.Name: {Groups: 1, LastTS: a.TS, Uncapped: true, KeyedReconciled: true, OrphanKeys: []string{"msg_empty"}},
	}}
	if err := writeUsageFoldState(st); err != nil {
		t.Fatal(err)
	}
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDUser, costOnlyID("msg_empty", 4, false, "2026-10-04T00:00:05Z"), byIDUser}, 0)
}
