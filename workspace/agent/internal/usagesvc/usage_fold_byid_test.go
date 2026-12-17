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

// byIDPrompt is a prompt with an id, which names the conversation when it is the first.
func byIDPrompt(id string) transcript.Turn {
	return transcript.Turn{Role: "user", Text: "u", AnchorID: id}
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

// A watermark left by an Agent that recorded by position holds no ids: the first pass appends what
// that Agent would have, and from then on a late subagent turn is counted.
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
	sameSecond := byIDCall("msg_b", 16, false, 9) // past the recorded count, no newer by time
	recorded := []transcript.Turn{byIDUser, a, byIDTask, sub, byIDUser, c, byIDUser, sameSecond, byIDUser,
		byIDTask, costOnlyID("msg_orphan", 32, true, "2026-10-04T00:00:02Z"), byIDUser}
	wantLedger(t, m, recorded, 48)
	late := byIDCall("msg_late", 8, true, 8)
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDTask, sub, byIDUser, late, c, byIDUser, sameSecond, byIDUser,
		byIDTask, costOnlyID("msg_orphan", 32, true, "2026-10-04T00:00:02Z"), byIDUser}, 56)
}

// The takeover holds the cost-only calls a recorded turn absorbed, on either side, when the turn
// splits later.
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
	mainEmpty := costOnlyID("msg_a_empty", 4, false, "2026-10-04T00:00:02Z")
	subEmpty := costOnlyID("msg_sub_empty", 8, true, "2026-10-04T00:00:03Z")
	wantLedger(t, m, []transcript.Turn{byIDUser, a, mainEmpty, byIDTask, sub, subEmpty, byIDUser}, 0)
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDTask, byIDCall("msg_late", 16, true, 1), mainEmpty, byIDUser,
		byIDTask, sub, byIDUser, subEmpty, byIDUser}, 16)
}

// A keyed row an earlier Agent recorded for two empty calls is keyed by the newer one: the older is
// part of it.
func TestFoldPositionalWatermarkKeyedRowOfTwoCalls(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc25")
	st := usageFoldState{Sessions: map[string]usageFoldMark{
		m.Name: {Uncapped: true, KeyedReconciled: true, OrphanKeys: []string{"msg_s2"}},
	}}
	if err := writeUsageFoldState(st); err != nil {
		t.Fatal(err)
	}
	wantLedger(t, m, []transcript.Turn{byIDTask, costOnlyID("msg_s1", 1, true, "2026-10-04T00:00:01Z"),
		costOnlyID("msg_s2", 4, true, "2026-10-04T00:00:02Z"), byIDUser}, 0)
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

// A keyed row of an earlier Agent whose call is not in the first reading after the update is still
// known by its key when the call turns up.
func TestFoldTakeoverKeyedCallMissingAtFirst(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc29")
	a, c := byIDCall("msg_a", 1, false, 3), byIDCall("msg_c", 4, false, 9)
	st := usageFoldState{Sessions: map[string]usageFoldMark{
		m.Name: {Groups: 2, LastTS: c.TS, Uncapped: true, KeyedReconciled: true, OrphanKeys: []string{"msg_k"}},
	}}
	if err := writeUsageFoldState(st); err != nil {
		t.Fatal(err)
	}
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDUser, c, byIDUser}, 0)
	k := byIDCall("msg_k", 8, true, 30)
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDUser, c, byIDTask, k, byIDUser}, 0)
	if rows := usagex.ReadRows(); len(rows) != 0 {
		t.Fatalf("rows = %+v, want none", rows)
	}
}

// A first pass that records nothing (everything still running) does not turn the next one into a
// takeover, which would take the waiting rows for recorded ones.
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

// Switching away and back: the first conversation keeps its own floor.
func TestFoldByIDBackToAnEarlierConversation(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc31")
	a := byIDCall("msg_a", 1, false, 9)
	wantLedger(t, m, []transcript.Turn{byIDPrompt("msg_u1"), a, byIDUser}, 1)
	wantLedger(t, m, []transcript.Turn{byIDPrompt("msg_u2"), byIDCall("msg_b", 4, false, 10), byIDUser}, 5)
	x := costOnlyID("msg_x", 8, false, "2026-10-04T00:00:03Z")
	wantLedger(t, m, []transcript.Turn{byIDPrompt("msg_u1"), x, byIDUser, a, byIDUser}, 13)
}

// A running call holds its whole row, so the row is written once with its final input.
func TestFoldByIDRunningCallHoldsItsRow(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc32")
	x := costOnlyID("msg_x", 1, true, "2026-10-04T00:00:01Z")
	s := byIDCall("msg_s", 2, true, 2)
	s.Open = true
	foldOnce(t, m, []transcript.Turn{byIDUser, byIDTask, s, x, byIDUser}, false)
	if got := len(usagex.ReadRows()); got != 0 {
		t.Fatalf("rows while running = %d, want 0", got)
	}
	s.Open = false
	wantLedger(t, m, []transcript.Turn{byIDUser, byIDTask, s, x, byIDUser}, 3)
	in := 0
	for _, r := range usagex.ReadRows() {
		in += r.In
	}
	if in != 100 {
		t.Fatalf("input = %d, want 100", in)
	}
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

// A first reading after the update that fails, or comes back short, takes nothing over: the next
// whole one does, and appends nothing the previous Agent recorded.
func TestFoldTakeoverAfterAFailedRead(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc35")
	a, c := byIDCall("msg_a", 1, false, 3), byIDCall("msg_c", 4, false, 9)
	st := usageFoldState{Sessions: map[string]usageFoldMark{
		m.Name: {Groups: 2, LastTS: c.TS, Uncapped: true, KeyedReconciled: true},
	}}
	if err := writeUsageFoldState(st); err != nil {
		t.Fatal(err)
	}
	for _, failed := range [][]transcript.Turn{nil, {byIDUser, c, byIDUser}} {
		foldOnce(t, m, failed, false)
		if got := len(usagex.ReadRows()); got != 0 {
			t.Fatalf("rows = %d, want 0", got)
		}
	}
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDUser, c, byIDUser}, 0)
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDUser, c, byIDUser, byIDCall("msg_d", 8, false, 12), byIDUser}, 8)
}

// The previous Agent recorded the trailing turn when it settled the session; the first pass after
// the update leaves a trailing turn out, and still takes that one over.
func TestFoldTakeoverOfASettledTrailingTurn(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc36")
	a, c := byIDCall("msg_a", 1, false, 3), byIDCall("msg_c", 4, false, 9)
	st := usageFoldState{Sessions: map[string]usageFoldMark{
		m.Name: {Groups: 2, LastTS: c.TS, Uncapped: true, KeyedReconciled: true},
	}}
	if err := writeUsageFoldState(st); err != nil {
		t.Fatal(err)
	}
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDUser, c}, 0)
	if readUsageFoldState().Sessions[m.Name].Floors == nil {
		t.Fatal("not taken over")
	}
	wantLedger(t, m, []transcript.Turn{byIDUser, a, byIDUser, c, byIDUser}, 0)
}

// A call recorded without its input (a keyed row) stays so when its content shows: the input of a
// call that joins the turn later is recorded.
func TestFoldByIDInputAfterAKeyedRow(t *testing.T) {
	for name, keyedByPosition := range map[string]bool{"by an earlier Agent": true, "by this one": false} {
		t.Run(name, func(t *testing.T) {
			UseTempUsageDir(t)
			m := byIDMeta("oc37")
			bare := costOnlyID("msg_a", 1, true, "2026-10-04T00:00:01Z")
			if keyedByPosition {
				st := usageFoldState{Sessions: map[string]usageFoldMark{
					m.Name: {Uncapped: true, KeyedReconciled: true, OrphanKeys: []string{"msg_a"}},
				}}
				if err := writeUsageFoldState(st); err != nil {
					t.Fatal(err)
				}
			} else {
				wantLedger(t, m, []transcript.Turn{byIDUser, byIDTask, bare, byIDUser}, 1)
			}
			a := byIDCall("msg_a", 1, true, 1)
			foldOnce(t, m, []transcript.Turn{byIDUser, byIDTask, a, byIDUser}, false)
			foldOnce(t, m, []transcript.Turn{byIDUser, byIDTask, a, byIDCall("msg_b", 4, true, 2), byIDUser}, false)
			in := 0
			for _, r := range usagex.ReadRows() {
				in += r.In
			}
			if in != 100 {
				t.Fatalf("input = %d, want 100 (rows %+v)", in, usagex.ReadRows())
			}
		})
	}
}

// A conversation switched to within the second of the newest recorded turn keeps its usage.
func TestFoldByIDAnotherConversationInTheSameSecond(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc38")
	wantLedger(t, m, []transcript.Turn{byIDPrompt("msg_u1"), byIDCall("msg_a", 1, false, 9), byIDUser}, 1)
	x := costOnlyID("msg_x", 4, false, "2026-10-04T00:00:09Z")
	wantLedger(t, m, []transcript.Turn{byIDPrompt("msg_u2"), x, byIDUser}, 5)
}

// A watermark of keyed rows only (no numbered turn) is not taken over from a failed read either:
// the next whole reading is, and the row's other call is known to be part of it.
func TestFoldTakeoverOfKeyedRowsAfterAFailedRead(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc39")
	st := usageFoldState{Sessions: map[string]usageFoldMark{
		m.Name: {Uncapped: true, KeyedReconciled: true, OrphanKeys: []string{"msg_s2"}},
	}}
	if err := writeUsageFoldState(st); err != nil {
		t.Fatal(err)
	}
	whole := []transcript.Turn{byIDTask, costOnlyID("msg_s1", 1, true, "2026-10-04T00:00:01Z"),
		costOnlyID("msg_s2", 4, true, "2026-10-04T00:00:02Z"), byIDUser}
	reading, ok := []transcript.Turn(nil), false
	prev := foldUsageSource
	foldUsageSource = func(session.Meta) (string, func() ([]transcript.Turn, bool)) {
		return "", func() ([]transcript.Turn, bool) { return reading, ok }
	}
	t.Cleanup(func() { foldUsageSource = prev })
	for i, pass := range []struct {
		turns []transcript.Turn
		ok    bool
	}{{nil, false}, {whole[:2], true}, {whole, true}} {
		reading, ok = pass.turns, pass.ok
		if _, err := commitSessionUsageFold(m, false); err != nil {
			t.Fatal(err)
		}
		if rows := usagex.ReadRows(); len(rows) != 0 {
			t.Fatalf("pass %d: rows = %+v, want none", i, rows)
		}
	}
}

// The first reading after the update is of another conversation: nothing is taken over from it, so
// coming back does not record the recorded turn again.
func TestFoldTakeoverFromAnotherConversation(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc40")
	a := byIDCall("msg_a", 4, false, 9)
	st := usageFoldState{Sessions: map[string]usageFoldMark{
		m.Name: {Groups: 1, LastTS: a.TS, Uncapped: true, KeyedReconciled: true},
	}}
	if err := writeUsageFoldState(st); err != nil {
		t.Fatal(err)
	}
	wantLedger(t, m, []transcript.Turn{byIDPrompt("msg_u2"), byIDCall("msg_b", 8, false, 3), byIDUser}, 0)
	wantLedger(t, m, []transcript.Turn{byIDPrompt("msg_u1"), a, byIDUser}, 0)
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

// Another conversation in the same session (a new one, a resumed one): what is newer than the
// newest recorded turn is taken, its older calls are not, however late they turn up.
func TestFoldByIDAnotherConversation(t *testing.T) {
	UseTempUsageDir(t)
	m := byIDMeta("oc16")
	wantLedger(t, m, []transcript.Turn{byIDPrompt("msg_u1"), byIDCall("msg_a", 1, false, 5), byIDUser}, 1)
	old := []transcript.Turn{byIDPrompt("msg_u2"), byIDCall("msg_old", 2, false, 2), byIDUser}
	wantLedger(t, m, old, 1)
	old = append(old, byIDTask, byIDCall("msg_oldsub", 4, true, 3), byIDUser)
	wantLedger(t, m, old, 1)
	wantLedger(t, m, append(old, byIDCall("msg_new", 8, false, 9), byIDUser), 9)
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
	first := byIDPrompt("msg_u1")
	wantLedger(t, m, []transcript.Turn{first, a, byIDUser, c, byIDUser}, 5)
	// Neither recorded call is in the reading, and the subagent call is older than both.
	wantLedger(t, m, []transcript.Turn{first, byIDTask, sub, byIDUser}, 13)
	wantLedger(t, m, []transcript.Turn{first, a, byIDTask, sub, byIDUser, c, byIDUser}, 13)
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
