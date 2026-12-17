package usagesvc

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

func byIDMeta(name string) session.Meta {
	return session.Meta{Name: name, Kind: session.KindOpencode, Model: "opencode/big-pickle"}
}

func byIDCall(id string, cost float64, side bool, sec int) transcript.Turn {
	tn := asstCost("big-pickle", 100, 10, 0, cost)
	tn.AnchorID, tn.Sidechain = id, side
	return atMS(tn, int64(sec)*1000)
}

// byIDEpoch is 2026-10-04T00:00:00Z in unix ms.
const byIDEpoch = 1791072000000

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

// A cost-only call that turns up ahead of a recorded cost-only one is counted: the recorded one is
// known by id, and its key covers nothing else.
func TestFoldByIDLateCostOnlyCallAheadOfARecordedOne(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc26")
	k := costOnlyID("msg_k", 1, false, "2026-10-04T00:00:05Z")
	wantLedger(t, m, []transcript.Turn{byIDUser, k, byIDUser}, 1)
	x := costOnlyID("msg_x", 4, false, "2026-10-04T00:00:02Z")
	wantLedger(t, m, []transcript.Turn{byIDUser, x, k, byIDUser}, 5)
}

// A call that joins a turn already recorded adds its output and cost, not the turn's input again nor
// another call, and is priced at its own input size.
func TestFoldByIDLateCallJoinsARecordedTurn(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc27")
	b := byIDCall("msg_b", 2, true, 5)
	wantLedger(t, m, []transcript.Turn{byIDUser, byIDTask, byIDTask, b, byIDUser}, 2)
	a := byIDCall("msg_a", 4, true, 3)
	turns := []transcript.Turn{byIDUser, byIDTask, byIDTask, a, b, byIDUser}
	wantLedger(t, m, turns, 6)
	var in, out, calls int
	for _, r := range usagex.ReadRows() {
		in, out = in+r.In, out+r.Out
		if !r.TokensOnly {
			calls++
		} else if r.Ctx != 100 {
			t.Fatalf("joined row priced at input size %d, want 100: %+v", r.Ctx, r)
		}
	}
	session := foldTurnRows(turns, true)
	if len(session) != 1 || in != session[0].Tokens.In || out != session[0].Tokens.Out || calls != 1 {
		t.Fatalf("ledger in %d out %d calls %d, want the one turn %+v", in, out, calls, session)
	}
}

// The batch is saved before it is appended: after a crash that left the watermark behind, it is
// replayed as it was, and a late call ahead of it does not take its number.
func TestFoldByIDCrashThenLateCall(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc28")
	a, b := byIDCall("msg_a", 1, false, 1), byIDCall("msg_b", 4, false, 9)
	foldOnce(t, m, []transcript.Turn{byIDUser, a, byIDUser}, false)
	lost := readUsageFoldState() // the pass whose last save never happens
	if _, err := foldSessionUsageWithTurns(m, &lost, []transcript.Turn{byIDUser, a, byIDUser, b, byIDUser}, false); err != nil {
		t.Fatal(err)
	}
	if got := len(readUsageFoldState().Sessions[m.Name].Pending); got != 1 {
		t.Fatalf("saved batch = %d rows, want 1", got)
	}
	turns := []transcript.Turn{byIDUser, a, byIDTask, byIDCall("msg_sub", 8, true, 3), byIDUser, b, byIDUser}
	foldOnce(t, m, turns, false)
	if got := ledgerCost(); got != 13 {
		t.Fatalf("ledger = $%v, want $13 (rows %+v)", got, usagex.ReadRows())
	}
	if got := len(readUsageFoldState().Sessions[m.Name].Pending); got != 0 {
		t.Fatalf("batch still pending: %d rows", got)
	}
}

// A first pass that records nothing (everything still running) leaves the watermark folding by id,
// and the waiting rows are counted later.
func TestFoldByIDFirstPassRecordsNothing(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc30")
	open := byIDCall("msg_sub", 8, true, 2)
	open.Open = true
	foldOnce(t, m, []transcript.Turn{byIDUser, byIDTask, open, byIDUser}, false)
	if got := ledgerCost(); got != 0 {
		t.Fatalf("ledger = $%v, want $0", got)
	}
	open.Open = false
	wantLedger(t, m, []transcript.Turn{byIDUser, byIDTask, open, byIDUser}, 8)
}

// A call that joins a turn of which only a cost was recorded brings the turn's input with it, and
// no second call.
func TestFoldByIDCallJoinsARecordedCost(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc33")
	x := costOnlyID("msg_x", 1, true, "2026-10-04T00:00:01Z")
	wantLedger(t, m, []transcript.Turn{byIDUser, byIDTask, x, byIDUser}, 1)
	wantLedger(t, m, []transcript.Turn{byIDUser, byIDTask, x, byIDCall("msg_s", 2, true, 2), byIDUser}, 3)
	wantCallsAndInput(t, 1, 100)
}

// A cost-only call that joins a recorded turn late adds its cost and no call.
func TestFoldByIDLateCostJoinsARecordedTurn(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc34")
	a := byIDCall("msg_a", 1, false, 1)
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDUser}, 1)
	wantLedger(t, m, []transcript.Turn{byIDUser, a, costOnlyID("msg_x", 4, false, "2026-10-04T00:00:02Z"), byIDUser}, 5)
	wantCallsAndInput(t, 1, 100)
}

func wantCallsAndInput(t *testing.T, calls, in int) {
	t.Helper()
	gotCalls, gotIn := 0, 0
	for _, r := range usagex.ReadRows() {
		gotIn += r.In
		if !r.TokensOnly {
			gotCalls++
		}
	}
	if gotCalls != calls || gotIn != in {
		t.Fatalf("calls %d input %d, want %d and %d (rows %+v)", gotCalls, gotIn, calls, in, usagex.ReadRows())
	}
}

// A watermark written by position, with numbered turns or keyed rows only, stays by position: a
// late subagent turn is treated as before, and nothing already recorded is appended again.
func TestFoldPositionalWatermarkStaysPositional(t *testing.T) {
	a, sub, c := byIDCall("msg_a", 1, false, 1), byIDCall("msg_sub", 2, true, 3), byIDCall("msg_c", 4, false, 9)
	for name, mark := range map[string]usageFoldMark{
		"numbered turns":  {Groups: 3, LastTS: c.TS, Uncapped: true, KeyedReconciled: true},
		"keyed rows only": {Uncapped: true, KeyedReconciled: true, OrphanKeys: []string{"msg_k"}},
	} {
		t.Run(name, func(t *testing.T) {
			UseTempUsageDir(t)
			m := byIDMeta("oc14")
			st := usageFoldState{Sessions: map[string]usageFoldMark{m.Name: mark}}
			if err := writeUsageFoldState(st); err != nil {
				t.Fatal(err)
			}
			turns := []transcript.Turn{byIDUser, a, byIDTask, sub, byIDUser, c, byIDUser}
			foldOnce(t, m, turns, false)
			got := readUsageFoldState().Sessions[m.Name]
			if got.Floors != nil || got.Calls != nil {
				t.Fatalf("mark switched to ids: %+v", got)
			}
			if name == "numbered turns" && len(usagex.ReadRows()) != 0 {
				t.Fatalf("rows = %+v, want none", usagex.ReadRows())
			}
		})
	}
}

// A call recorded without its input (a keyed row) stays so when its content shows: the input of a
// call that joins the turn later is recorded.
func TestFoldByIDInputAfterAKeyedRow(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc37")
	wantLedger(t, m, []transcript.Turn{byIDUser, byIDTask, costOnlyID("msg_a", 1, true, "2026-10-04T00:00:01Z"), byIDUser}, 1)
	a := byIDCall("msg_a", 1, true, 1)
	wantLedger(t, m, []transcript.Turn{byIDUser, byIDTask, a, byIDUser}, 1)
	wantLedger(t, m, []transcript.Turn{byIDUser, byIDTask, a, byIDCall("msg_b", 4, true, 2), byIDUser}, 5)
	wantCallsAndInput(t, 1, 100)
}

// inConv marks turns as read in the conversation conv.
func inConv(conv string, turns ...transcript.Turn) []transcript.Turn {
	for i := range turns {
		turns[i].Conv = conv
	}
	return turns
}

// atMS sets when a turn was created, in milliseconds after the hour.
func atMS(t transcript.Turn, ms int64) transcript.Turn {
	t.At = byIDEpoch + ms
	t.TS = time.UnixMilli(t.At).UTC().Format(time.RFC3339)
	return t
}

// A call that is missing from one reading and back in the next is neither counted again nor lost.
func TestFoldByIDCallMissingForAWhile(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc15")
	a, sub, c := byIDCall("msg_a", 1, false, 1), byIDCall("msg_sub", 8, true, 3), byIDCall("msg_c", 4, false, 9)
	wantLedger(t, m, inConv("ses_1", byIDUser, a, byIDUser, c, byIDUser), 5)
	// Neither recorded call is in the reading, and the subagent call is older than both.
	wantLedger(t, m, inConv("ses_1", byIDUser, byIDTask, sub, byIDUser), 13)
	wantLedger(t, m, inConv("ses_1", byIDUser, a, byIDTask, sub, byIDUser, c, byIDUser), 13)
}

// Another conversation in the same session (a new one, a resumed one): what is newer than the
// newest recorded call is taken, its older calls are not, however late they turn up.
func TestFoldByIDAnotherConversation(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc16")
	wantLedger(t, m, inConv("ses_1", byIDUser, byIDCall("msg_a", 1, false, 5), byIDUser), 1)
	old := []transcript.Turn{byIDUser, byIDCall("msg_old", 2, false, 2), byIDUser}
	wantLedger(t, m, inConv("ses_2", old...), 1)
	old = append(old, byIDTask, byIDCall("msg_oldsub", 4, true, 3), byIDUser)
	wantLedger(t, m, inConv("ses_2", old...), 1)
	wantLedger(t, m, inConv("ses_2", append(old, byIDCall("msg_new", 8, false, 9), byIDUser)...), 9)
}

// Switching away and back: the first conversation keeps having no floor, whatever its prompts
// show by then.
func TestFoldByIDBackToAnEarlierConversation(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc31")
	a := byIDCall("msg_a", 1, false, 9)
	wantLedger(t, m, inConv("ses_1", byIDUser, a, byIDUser), 1)
	wantLedger(t, m, inConv("ses_2", byIDUser, byIDCall("msg_b", 4, false, 10), byIDUser), 5)
	x := atMS(costOnlyID("msg_x", 8, false, ""), 3000)
	prompt := transcript.Turn{Role: "user", Text: "typed later", AnchorID: "msg_u"}
	wantLedger(t, m, inConv("ses_1", prompt, x, byIDUser, a, byIDUser), 13)
}

// The floor is kept in milliseconds: in the second of the newest recorded call, what came after
// it is counted and what came before is not.
func TestFoldByIDAnotherConversationInTheSameSecond(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc38")
	a := atMS(byIDCall("msg_a", 1, false, 9), 9500)
	wantLedger(t, m, inConv("ses_1", byIDUser, a, byIDUser), 1)
	before := atMS(costOnlyID("msg_before", 2, false, ""), 9100)
	wantLedger(t, m, inConv("ses_2", byIDUser, before, byIDUser), 1)
	after := atMS(costOnlyID("msg_after", 4, false, ""), 9900)
	wantLedger(t, m, inConv("ses_2", byIDUser, before, byIDUser, after, byIDUser), 5)
	same := atMS(costOnlyID("msg_same", 8, false, ""), 9500) // only strictly older is history
	wantLedger(t, m, inConv("ses_2", byIDUser, before, byIDUser, same, byIDUser, after, byIDUser), 13)
}

// A running call waits; what is finished in its row is recorded at once, and the call adds no
// second call when it is done.
func TestFoldByIDRunningCallWaits(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc32")
	x := costOnlyID("msg_x", 1, true, "2026-10-04T00:00:01Z")
	s := byIDCall("msg_s", 2, true, 2)
	s.Open = true
	foldOnce(t, m, []transcript.Turn{byIDUser, byIDTask, s, x, byIDUser}, false)
	if got := ledgerCost(); got != 1 {
		t.Fatalf("ledger = $%v, want $1 (rows %+v)", got, usagex.ReadRows())
	}
	wantCallsAndInput(t, 1, 0)
	s.Open = false
	wantLedger(t, m, []transcript.Turn{byIDUser, byIDTask, s, x, byIDUser}, 3)
	wantCallsAndInput(t, 1, 100)
}

// A finished subagent call beside a running one is kept although it is gone from the next reading.
func TestFoldByIDFinishedCallGoneBeforeItsSibling(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc41")
	a, b := byIDCall("msg_a", 4, true, 1), byIDCall("msg_b", 0, true, 2)
	b.Open = true
	foldOnce(t, m, []transcript.Turn{byIDUser, byIDTask, byIDTask, a, b, byIDUser}, false)
	wantCallsAndInput(t, 1, 100)
	b.Open, b.CostUSD = false, 2
	wantLedger(t, m, []transcript.Turn{byIDUser, byIDTask, b, byIDUser}, 6)
	wantCallsAndInput(t, 2, 200)
}

// A running cost-only call gives the row of the finished one beside it neither its key nor its
// model, so its own row is not dropped as a replay of that one.
func TestFoldByIDRunningCostOnlyCall(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc42")
	a := costOnlyID("msg_a", 4, true, "2026-10-04T00:00:01Z")
	b := costOnlyID("msg_b", 2, true, "2026-10-04T00:00:02Z")
	a.Model, b.Model, b.Open = "model-a", "model-b", true
	foldOnce(t, m, []transcript.Turn{byIDUser, byIDTask, a, b, byIDUser}, false)
	if rows := usagex.ReadRows(); len(rows) != 1 || rows[0].CostUSD != 4 || rows[0].ModelRaw != "model-a" {
		t.Fatalf("rows while running = %+v", rows)
	}
	b.Open, b.CostUSD = false, 8
	wantLedger(t, m, []transcript.Turn{byIDUser, byIDTask, a, b, byIDUser}, 12)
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
