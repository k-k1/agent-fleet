package usagesvc

import (
	"fmt"
	"slices"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

func apartMeta(name string) session.Meta {
	return session.Meta{Name: name, Kind: session.KindOpencode, Model: "opencode/big-pickle"}
}

// apartCall is one call with 100 input and 10 output tokens.
func apartCall(id string, cost float64, side bool, sec int) transcript.Turn {
	tn := asstCost("big-pickle", 100, 10, 0, cost)
	tn.AnchorID, tn.Sidechain = id, side
	tn.TS = fmt.Sprintf("2026-10-04T00:00:%02dZ", sec)
	return tn
}

var (
	apartUser = transcript.Turn{Role: "user", Text: "u"}
	apartTask = transcript.Turn{Role: "user", Text: "task", Sidechain: true}
)

// wantApart folds turns twice (a second pass over the same reading must add nothing) and checks
// what the aggregation makes of the ledger, replayed rows dropped as it drops them.
func wantApart(t *testing.T, m session.Meta, turns []transcript.Turn, cost float64, calls, in int) {
	t.Helper()
	// A reading numbers its turns by position.
	turns = slices.Clone(turns)
	for i := range turns {
		turns[i].Idx = i
	}
	foldOnce(t, m, turns, false)
	if n := foldOnce(t, m, turns, false); n != 0 {
		t.Fatalf("the same reading folded %d more rows", n)
	}
	checkApart(t, cost, calls, in)
}

func checkApart(t *testing.T, cost float64, calls, in int) {
	t.Helper()
	seen := usageDedupIndex{}
	var gotCost float64
	var gotCalls, gotIn int
	for _, r := range usagex.ReadRows() {
		if !seen.accept(r, usageRowTime(r, "")) {
			continue
		}
		gotCost, gotIn = gotCost+r.CostUSD, gotIn+r.In
		if !r.TokensOnly {
			gotCalls++
		}
	}
	if gotCost != cost || gotCalls != calls || gotIn != in {
		t.Fatalf("ledger = $%v, %d calls, %d input; want $%v, %d, %d (rows %+v)",
			gotCost, gotCalls, gotIn, cost, calls, in, usagex.ReadRows())
	}
}

// A subagent's answer that turns up after a later turn of the conversation was recorded is inserted
// ahead of it by time. It is counted, and the recorded turn is not counted again (#6413).
func TestFoldLateSubagentTurn(t *testing.T) {
	a, c := apartCall("msg_a", 1, false, 1), apartCall("msg_c", 4, false, 9)
	sub, late := apartCall("msg_s", 2, true, 2), apartCall("msg_late", 8, true, 8)
	UseTempUsageDir(t)
	m := apartMeta("oc10")
	wantApart(t, m, []transcript.Turn{apartUser, a, apartTask, sub, apartUser, c, apartUser}, 7, 3, 300)
	turns := []transcript.Turn{apartUser, a, apartTask, sub, apartUser, late, c, apartUser}
	wantApart(t, m, turns, 15, 4, 400)
	wantApart(t, m, append(turns, apartCall("msg_d", 16, false, 10), apartUser), 31, 5, 500)
	// One ahead of a recorded subagent call moves that call along, which changes nothing for it.
	early := apartCall("msg_early", 32, true, 1)
	turns = []transcript.Turn{apartUser, a, apartTask, early, sub, apartUser, late, c, apartUser,
		apartCall("msg_d", 16, false, 10), apartUser}
	wantApart(t, m, turns, 63, 6, 600)
}

// A subagent call that changed has its row taken back and written anew, as one call. Its input is
// the last step's figure, which can be smaller than before, and its model can change.
func TestFoldGrowingSubagentCall(t *testing.T) {
	UseTempUsageDir(t)
	m := apartMeta("oc11")
	sub := apartCall("msg_s", 2, true, 3)
	sub.Model = "model-a"
	wantApart(t, m, []transcript.Turn{apartUser, apartTask, sub}, 2, 1, 100)
	sub.CostUSD, sub.InTok, sub.CacheRead, sub.Model = 5, 40, 90, "model-b"
	wantApart(t, m, []transcript.Turn{apartUser, apartTask, sub}, 5, 1, 40)
	rows := usagex.ReadRows()
	in := map[string]int{}
	for _, r := range rows {
		in[r.ModelRaw] += r.In
	}
	if in["model-a"] != 0 || in["model-b"] != 40 {
		t.Fatalf("input per model = %v (rows %+v)", in, rows)
	}
	if first, back := rows[0], rows[1]; back.In != -first.In || back.Out != -first.Out || back.Spend != -first.Spend ||
		back.CostUSD != -first.CostUSD || back.Ctx != first.Ctx || first.Ctx != 100 || rows[2].Ctx != 130 {
		t.Fatalf("rows = %+v", rows)
	}
	// A read without it takes nothing back.
	wantApart(t, m, []transcript.Turn{apartUser, apartTask}, 5, 1, 40)
}

// A call whose figures go to zero for a while, as a free model's next step does, is not counted
// again when they come back.
func TestFoldSubagentCallBackFromZero(t *testing.T) {
	UseTempUsageDir(t)
	m := apartMeta("oc19")
	sub := apartCall("msg_s", 0, true, 3)
	zero := sub
	zero.InTok, zero.OutTok = 0, 0
	wantApart(t, m, []transcript.Turn{apartUser, apartTask, sub}, 0, 1, 100)
	wantApart(t, m, []transcript.Turn{apartUser, apartTask, zero}, 0, 1, 0)
	wantApart(t, m, []transcript.Turn{apartUser, apartTask, sub}, 0, 1, 100)
}

// The session's budget folds the calls as the ledger does: each subagent's input is its own.
func TestSessionSpendRowsCountEachSubagentCall(t *testing.T) {
	a, b := apartCall("msg_a", 0, false, 1), apartCall("msg_b", 0, false, 4)
	turns := []transcript.Turn{apartUser, a, apartTask, apartCall("msg_s", 0, true, 2), apartTask,
		apartCall("msg_t", 0, true, 3), b}
	in := 0
	rows := sessionSpendRows(apartMeta("oc20"), turns)
	for _, r := range rows {
		in += r.Tokens.In
	}
	// One row for the conversation (the last step's input), one per subagent call.
	if in != 300 || len(rows) != 3 {
		t.Fatalf("input = %d over %d rows, want 300 over 3", in, len(rows))
	}
	claude := session.Meta{Name: "cl", Kind: session.KindClaude}
	if got, want := len(sessionSpendRows(claude, turns)), len(foldTurnRows(turns, true)); got != want {
		t.Fatalf("another kind: %d rows, want %d", got, want)
	}
}

// A subagent call with nothing billed yet is counted by the first row it has.
func TestFoldSubagentCallStillEmpty(t *testing.T) {
	UseTempUsageDir(t)
	m := apartMeta("oc12")
	sub := transcript.Turn{Role: "assistant", AnchorID: "msg_s", Sidechain: true, TS: "2026-10-04T00:00:01Z"}
	wantApart(t, m, []transcript.Turn{apartUser, apartTask, sub}, 0, 0, 0)
	wantApart(t, m, []transcript.Turn{apartUser, apartTask, apartCall("msg_s", 2, true, 1)}, 2, 1, 100)
}

// Cost-only subagent calls are recorded by id too: two side by side, one of which grows, and an
// error turn that shares its id with the cost-only one.
func TestFoldCostOnlySubagentCalls(t *testing.T) {
	UseTempUsageDir(t)
	m := apartMeta("oc13")
	x := costOnlyID("msg_x", 1, true, "2026-10-04T00:00:02Z")
	y := costOnlyID("msg_y", 4, true, "2026-10-04T00:00:03Z")
	failed := transcript.Turn{Role: "assistant", AnchorID: "msg_y", Sidechain: true, TS: y.TS}
	wantApart(t, m, []transcript.Turn{apartUser, apartTask, x, failed, y}, 5, 2, 0)
	y.CostUSD = 8
	wantApart(t, m, []transcript.Turn{apartUser, apartTask, x, failed, y}, 9, 2, 0)
	// A call read late, ahead of them, moves both along.
	early := costOnlyID("msg_w", 16, true, "2026-10-04T00:00:01Z")
	wantApart(t, m, []transcript.Turn{apartUser, apartTask, early, x, failed, y}, 25, 3, 0)
}

// A crash after the subagent rows were appended and before the mark without them was saved replays
// them: the aggregation drops the replay.
func TestFoldSubagentCallsReplayPending(t *testing.T) {
	UseTempUsageDir(t)
	m := apartMeta("oc14")
	turns := []transcript.Turn{apartUser, apartTask, apartCall("msg_s", 2, true, 3)}
	st := usageFoldState{Sessions: map[string]usageFoldMark{}, Subagents: map[string]usageAgentMark{}}
	usageFoldMu.Lock()
	_, err := foldSessionUsageWithTurns(m, &st, turns, false)
	usageFoldMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	// st was not saved: what is on disk is the mark from before the append, with Pending.
	if n := foldOnce(t, m, turns, false); n == 0 {
		t.Fatal("the pending batch was not replayed")
	}
	if n := foldOnce(t, m, turns, false); n != 0 {
		t.Fatalf("replayed again: %d rows", n)
	}
	if rows := usagex.ReadRows(); len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	checkApart(t, 2, 1, 100)
}

// A subagent call at the end of an open turn is already recorded, so an earlier Agent, rolled back
// to and settling the session, does not record it.
func TestFoldApartRollbackWithAnOpenTurn(t *testing.T) {
	for name, sub := range map[string]transcript.Turn{
		"answer":    apartCall("msg_s", 4, true, 2),
		"cost only": costOnlyID("msg_s", 4, true, "2026-10-04T00:00:02Z"),
	} {
		t.Run(name, func(t *testing.T) {
			UseTempUsageDir(t)
			m := apartMeta("oc21")
			turns := []transcript.Turn{apartUser, apartTask, sub}
			foldOnce(t, m, turns, false)
			usageFoldMu.Lock()
			defer usageFoldMu.Unlock()
			st := readUsageFoldState()
			if n, err := foldByPosition(m, &st, turns, true); err != nil || n != 0 {
				t.Fatalf("an earlier Agent would record %d more rows (err %v)", n, err)
			}
		})
	}
}

// An Agent that records by one position, rolled back to, finds nothing to record a second time.
func TestFoldApartRollback(t *testing.T) {
	UseTempUsageDir(t)
	m := apartMeta("oc15")
	turns := []transcript.Turn{apartUser, apartCall("msg_a", 1, false, 1), apartTask,
		apartCall("msg_s", 2, true, 2), apartTask, costOnlyID("msg_x", 4, true, "2026-10-04T00:00:03Z"),
		apartUser, apartCall("msg_c", 8, false, 9), apartUser}
	wantApart(t, m, turns, 15, 4, 300)
	// A later conversation with fewer turns is still taken by time there.
	other := []transcript.Turn{apartUser, apartCall("msg_new", 16, false, 30), apartUser}
	t.Cleanup(func() {
		usageFoldMu.Lock()
		defer usageFoldMu.Unlock()
		st := readUsageFoldState()
		if n, err := foldByPosition(m, &st, other, false); err != nil || n != 1 {
			t.Errorf("an earlier Agent would record %d rows of a later conversation, want 1 (err %v)", n, err)
		}
	})
	usageFoldMu.Lock()
	defer usageFoldMu.Unlock()
	st := readUsageFoldState()
	if n, err := foldByPosition(m, &st, turns, false); err != nil || n != 0 {
		t.Fatalf("an earlier Agent would record %d more rows (err %v)", n, err)
	}
}

// A watermark that recorded by one position stays that way: the whole reading cannot be split
// after the fact.
func TestFoldPositionalWatermarkStaysPositional(t *testing.T) {
	UseTempUsageDir(t)
	m := apartMeta("oc16")
	turns := []transcript.Turn{apartUser, apartCall("msg_a", 1, false, 1), apartUser}
	positionalFold(t, m, turns)
	wantApart(t, m, append(turns, apartTask, apartCall("msg_s", 2, true, 2), apartUser), 3, 2, 200)
	for _, r := range usagex.ReadRows() {
		if r.Agent != "" {
			t.Fatalf("a positional watermark recorded a call apart: %+v", r)
		}
	}
}

// Subagent rows carry what set their turn off.
func TestFoldSubagentCallTrigger(t *testing.T) {
	UseTempUsageDir(t)
	task := apartTask
	task.Source = "schedule"
	foldOnce(t, apartMeta("oc17"), []transcript.Turn{apartUser, task, apartCall("msg_s", 2, true, 3)}, false)
	rows := usagex.ReadRows()
	if len(rows) != 1 || rows[0].Trigger != usageTriggerFromTurnSource("schedule") || rows[0].Trigger == usagex.TriggerUser ||
		!rows[0].Sidechain || rows[0].Key != "" {
		t.Fatalf("rows = %+v", rows)
	}
}

// Calls the route gateway records itself are not recorded from the transcript again.
func TestFoldSubagentCallsCountedByTheGateway(t *testing.T) {
	UseTempUsageDir(t)
	sub := apartCall("msg_s", 2, true, 3)
	sub.Route = usagex.RouteBedrockTenant
	wantApart(t, apartMeta("oc18"), []transcript.Turn{apartUser, apartTask, sub}, 0, 0, 0)
}
