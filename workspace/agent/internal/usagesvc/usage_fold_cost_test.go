package usagesvc

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

func asstCost(model string, in, out, read int, cost float64) transcript.Turn {
	t := asst(model, in, out, read, 0, false)
	t.CostUSD = cost
	return t
}

// opencode reports each message's own cost (one LLM call each). A turn's cost is the sum of
// its messages, it lands in cost_usd only, and re-folding never adds it twice.
func TestFoldOpencodeReportedCost(t *testing.T) {
	UseTempUsageDir(t)
	const model = "big-pickle"
	turns := []transcript.Turn{
		{Role: "user", Text: "1"},
		asstCost(model, 5858, 41, 1913, 0.0187629), // a tool-call step
		asstCost(model, 55, 11, 7771, 0.0026613),   // the answer
		{Role: "user", Text: "compaction"},
		asstCost(model, 900, 120, 0, 0.00552), // the compaction summary is a billed call too
		{Role: "user", Text: "3"},
		asstCost(model, 100, 10, 0, 0.001), // still open
	}
	m := session.Meta{Name: "oc01", Kind: session.KindOpencode}
	fold := func() int {
		t.Helper()
		usageFoldMu.Lock()
		defer usageFoldMu.Unlock()
		st := readUsageFoldState()
		n, err := foldSessionUsageWithTurns(m, &st, turns, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeUsageFoldState(st); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := fold(); n != 2 {
		t.Fatalf("first pass = %d rows, want 2", n)
	}
	if n := fold(); n != 0 {
		t.Fatalf("re-fold added %d rows", n)
	}
	rows := usagex.ReadRows()
	if len(rows) != 2 {
		t.Fatalf("ledger = %d rows, want 2", len(rows))
	}
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-12 }
	if !near(rows[0].CostUSD, 0.0187629+0.0026613) || !near(rows[1].CostUSD, 0.00552) {
		t.Fatalf("cost_usd = %v / %v, want the per-message sums 0.0214242 / 0.00552", rows[0].CostUSD, rows[1].CostUSD)
	}
	// Tokens keep their own rule (output summed, input replaced): the cost is not derived from them.
	if rows[0].Out != 52 || rows[0].In != 55 {
		t.Fatalf("tokens = in %d out %d, want in 55 out 52", rows[0].In, rows[0].Out)
	}
	agg := aggregateUsageRows(rows, map[string]bool{})
	var total float64
	for _, a := range agg {
		total += a.CostUSD
	}
	if !near(total, 0.0187629+0.0026613+0.00552) {
		t.Fatalf("aggregate cost_usd = %v, want each message counted once", total)
	}
}

// A kind that reports no cost keeps an empty cost_usd.
func TestFoldWithoutReportedCostLeavesCostEmpty(t *testing.T) {
	UseTempUsageDir(t)
	turns := []transcript.Turn{
		{Role: "user", Text: "1"},
		asst("claude-haiku-4-5", 100, 10, 0, 20, false),
		{Role: "user", Text: "2"},
	}
	st := readUsageFoldState()
	if _, err := foldSessionUsageWithTurns(session.Meta{Name: "c01", Kind: session.KindClaude}, &st, turns, false); err != nil {
		t.Fatal(err)
	}
	if rows := usagex.ReadRows(); len(rows) != 1 || rows[0].CostUSD != 0 {
		t.Fatalf("rows = %+v, want one row with no cost_usd", rows)
	}
}

func costOnly(cost float64, sidechain bool, ts string) transcript.Turn {
	return costOnlyID(fmt.Sprintf("msg_%v_%v_%s", cost, sidechain, ts), cost, sidechain, ts)
}

func costOnlyID(id string, cost float64, sidechain bool, ts string) transcript.Turn {
	return transcript.Turn{Role: "assistant", CostOnly: true, CostUSD: cost, Sidechain: sidechain, TS: ts, AnchorID: id}
}

func foldOnce(t *testing.T, m session.Meta, turns []transcript.Turn, includeTrailing bool) int {
	t.Helper()
	usageFoldMu.Lock()
	defer usageFoldMu.Unlock()
	st := readUsageFoldState()
	n, err := foldSessionUsageWithTurns(m, &st, turns, includeTrailing)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeUsageFoldState(st); err != nil {
		t.Fatal(err)
	}
	return n
}

// The session ends on a billed call with nothing to display, with no assistant turn after it:
// the settle on archive/delete still records its cost, once. A subagent call does not wait for it.
func TestFoldTrailingCostOnlySettles(t *testing.T) {
	UseTempUsageDir(t)
	m := session.Meta{Name: "oc02", Kind: session.KindOpencode, Model: "opencode/big-pickle"}
	turns := []transcript.Turn{
		{Role: "user", Text: "1"},
		costOnly(0.5, false, "2026-10-04T00:00:01Z"),
		costOnly(0.125, true, "2026-10-04T00:00:02Z"),
	}
	if n := foldOnce(t, m, turns, false); n != 1 {
		t.Fatalf("open segment folded %d rows, want 1 (the subagent call)", n)
	}
	if n := foldOnce(t, m, turns, true); n != 1 {
		t.Fatalf("settle = %d rows, want 1 (main)", n)
	}
	if n := foldOnce(t, m, turns, true); n != 0 {
		t.Fatalf("second settle added %d rows", n)
	}
	rows := usagex.ReadRows()
	if len(rows) != 2 || rows[1].CostUSD != 0.5 || rows[1].Sidechain || rows[0].CostUSD != 0.125 || !rows[0].Sidechain {
		t.Fatalf("rows = %+v, want 0.5 main + 0.125 sidechain", rows)
	}
	// The subagent call is numbered in its own sequence and unkeyed (it may grow); the main
	// conversation's is a keyed cost-only row.
	if rows[0].Spend != 0 || rows[0].Agent == "" || rows[0].Key != "" || rows[0].Idx != 1 {
		t.Fatalf("subagent row = %+v", rows[0])
	}
	if rows[1].Spend != 0 || rows[1].Agent != "" || rows[1].Key == "" || rows[1].Idx != 0 {
		t.Fatalf("cost-only row = %+v, want idx 0, keyed and no tokens", rows[1])
	}
	if mark := readUsageFoldState().Sessions[m.Name]; mark.Groups != 0 || len(mark.OrphanKeys) != 2 {
		t.Fatalf("watermark = %+v, want groups 0 / two orphan keys", mark)
	}
}

// Cost-only turns never open, close or split a logical turn: the logical turns and their
// numbering are exactly what they are without them, and each cost lands once.
func TestFoldCostOnlyKeepsLogicalTurns(t *testing.T) {
	const model = "big-pickle"
	plain := []transcript.Turn{
		{Role: "user", Text: "1"},
		asstCost(model, 100, 10, 0, 1),
		asstCost(model, 120, 5, 0, 1),
		{Role: "user", Text: "2"},
		asstCost(model, 200, 20, 0, 1),
		{Role: "user", Text: "3"},
	}
	with := []transcript.Turn{
		{Role: "user", Text: "1"},
		costOnly(0.5, false, ""), // before the turn's first shown reply: joins it
		asstCost(model, 100, 10, 0, 1),
		costOnly(0.25, true, ""), // a subagent's empty call mid-turn: must not split the turn
		asstCost(model, 120, 5, 0, 1),
		costOnly(0.125, false, ""), // inside the open turn: joins it
		{Role: "user", Text: "2"},
		costOnly(4, false, ""), // a turn with nothing shown: its own cost-only row
		{Role: "user", Text: "2b"},
		asstCost(model, 200, 20, 0, 1),
		{Role: "user", Text: "3"},
	}
	a, b := foldTurnRows(plain, false), foldTurnRows(with, false)
	var logical []usageTurnRow
	var orphan []usageTurnRow
	for _, r := range b {
		if r.Orphan {
			orphan = append(orphan, r)
		} else {
			logical = append(logical, r)
		}
	}
	if len(logical) != len(a) {
		t.Fatalf("logical turns = %d, want %d", len(logical), len(a))
	}
	for i := range a {
		if logical[i].Idx != a[i].Idx || logical[i].Tokens != a[i].Tokens {
			t.Fatalf("turn %d = %+v, want %+v", i, logical[i], a[i])
		}
	}
	if logical[0].CostUSD != 2.625 || logical[1].CostUSD != 1 {
		t.Fatalf("turn costs = %v / %v, want 2.625 / 1", logical[0].CostUSD, logical[1].CostUSD)
	}
	if len(orphan) != 2 || orphan[0].CostUSD != 0.25 || !orphan[0].Sidechain || orphan[1].CostUSD != 4 || orphan[0].OrphanKey == "" || orphan[0].OrphanKey == orphan[1].OrphanKey {
		t.Fatalf("cost-only rows = %+v, want sidechain 0.25 then main 4", orphan)
	}
	if got, want := sessionx.AggregateUsage(with).Cumulative, sessionx.AggregateUsage(plain).Cumulative; got != want {
		t.Fatalf("get_session_usage with cost-only turns = %+v, want %+v", got, want)
	}
}

// A watermark written before cost-only rows existed: the logical turns are not folded again,
// and the cost-only rows are taken once.
func TestFoldCostOnlyAgainstOldWatermark(t *testing.T) {
	UseTempUsageDir(t)
	m := session.Meta{Name: "oc03", Kind: session.KindOpencode}
	turns := []transcript.Turn{
		{Role: "user", Text: "1"},
		asstCost("big-pickle", 100, 10, 0, 1),
		{Role: "user", Text: "2"},
		{Role: "user", Text: "3"},
	}
	if n := foldOnce(t, m, turns, false); n != 1 {
		t.Fatalf("first fold = %d, want 1", n)
	}
	turns = []transcript.Turn{
		{Role: "user", Text: "1"},
		asstCost("big-pickle", 100, 10, 0, 1),
		{Role: "user", Text: "2"},
		costOnly(0.5, false, "2026-10-04T00:00:01Z"),
		{Role: "user", Text: "3"},
	}
	if n := foldOnce(t, m, turns, false); n != 1 {
		t.Fatalf("fold with the cost-only call = %d, want 1 (only it)", n)
	}
	if n := foldOnce(t, m, turns, false); n != 0 {
		t.Fatalf("re-fold added %d", n)
	}
	var total float64
	for _, r := range usagex.ReadRows() {
		total += r.CostUSD
	}
	if total != 1.5 {
		t.Fatalf("total cost_usd = %v, want 1.5", total)
	}
}

// The same session moves to another conversation (a new one, a relaunch that could not resume):
// its cost-only rows are told apart by message id, not by count or time, so the new one folds.
func TestFoldCostOnlyAfterConversationSwap(t *testing.T) {
	UseTempUsageDir(t)
	m := session.Meta{Name: "oc04", Kind: session.KindOpencode}
	a := []transcript.Turn{{Role: "user", Text: "1"}, costOnlyID("msg_a", 0.5, false, "2026-10-04T00:00:01Z"), {Role: "user", Text: "2"}}
	b := []transcript.Turn{{Role: "user", Text: "1"}, costOnlyID("msg_b", 0.75, false, "2026-10-04T01:00:01Z"), {Role: "user", Text: "2"}}
	if n := foldOnce(t, m, a, false); n != 1 {
		t.Fatalf("conversation A = %d rows, want 1", n)
	}
	if n := foldOnce(t, m, b, false); n != 1 {
		t.Fatalf("conversation B = %d rows, want 1 (its cost-only call is new)", n)
	}
	if n := foldOnce(t, m, b, false); n != 0 {
		t.Fatalf("re-fold of B added %d", n)
	}
	if n := foldOnce(t, m, a, false); n != 0 {
		t.Fatalf("swapping back to A added %d", n)
	}
	var total float64
	for _, r := range usagex.ReadRows() {
		total += r.CostUSD
	}
	if total != 1.25 {
		t.Fatalf("total cost_usd = %v, want 1.25", total)
	}
}

// The append succeeded and the watermark write did not: the next pass re-appends the cost-only
// row, and the aggregation still counts its cost once (Key dedup).
func TestFoldCostOnlyCrashWindowIsNotDoubleCounted(t *testing.T) {
	UseIsolatedUsageDir(t)
	m := session.Meta{Name: "oc05", Kind: session.KindOpencode}
	turns := []transcript.Turn{
		{Role: "user", Text: "1"},
		asstCost("big-pickle", 100, 10, 0, 1),
		{Role: "user", Text: "2"},
		costOnlyID("msg_e", 0.5, false, "2026-07-26T00:00:00Z"),
		{Role: "user", Text: "3"},
	}
	fold := func(persist bool) {
		t.Helper()
		usageFoldMu.Lock()
		defer usageFoldMu.Unlock()
		st := readUsageFoldState()
		if _, err := foldSessionUsageWithTurns(m, &st, turns, false); err != nil {
			t.Fatal(err)
		}
		if persist {
			if err := writeUsageFoldState(st); err != nil {
				t.Fatal(err)
			}
		}
	}
	fold(false) // rows written, died before the watermark
	fold(true)  // the next pass appends both again
	if n := len(usagex.ReadRows()); n != 4 {
		t.Fatalf("ledger = %d rows, want 4 (the crash window is not reproduced)", n)
	}
	day := "2026-07-26"
	got := getSeries(t, "from="+day+"&to="+day)
	if math.Abs(got.Totals.CostUSD-1.5) > 1e-12 {
		t.Fatalf("totals cost_usd = %v, want 1.5 (each counted once)", got.Totals.CostUSD)
	}
}

// A reading of a conversation that had no content for its billed calls put their cost on keyed
// rows. A later, fuller reading shows the same messages as logical turns, which must not record
// that cost again, whether the recorded key is the turn's own message or a billed call that shows
// nothing inside it (a compaction). Turns after them are recorded as usual.
func TestFoldTurnsWhoseCostAlreadyWentToCostOnlyRows(t *testing.T) {
	UseTempUsageDir(t)
	m := session.Meta{Name: "oc03", Kind: session.KindOpencode, Model: "opencode/big-pickle"}
	ts := func(n int) string { return fmt.Sprintf("2026-10-04T00:00:%02dZ", n) }
	user := transcript.Turn{Role: "user", Text: "u"}
	asst := func(id string, cost float64, at int) transcript.Turn {
		tn := asstCost("big-pickle", 100, 10, 0, cost)
		tn.AnchorID, tn.TS = id, ts(at)
		return tn
	}
	before := []transcript.Turn{
		user, costOnlyID("msg_a", 1, false, ts(1)), costOnlyID("msg_compact", 0.25, false, ts(2)),
		user, costOnlyID("msg_b", 2, false, ts(3)),
		user,
	}
	if n := foldOnce(t, m, before, false); n != 2 {
		t.Fatalf("first reading = %d rows, want 2 cost-only", n)
	}
	after := []transcript.Turn{
		user, asst("msg_a", 1, 1), costOnlyID("msg_compact", 0.25, false, ts(2)),
		user, asst("msg_b", 2, 3),
		user, asst("msg_d", 4, 4),
		user,
	}
	if n := foldOnce(t, m, after, false); n != 1 {
		t.Fatalf("second reading = %d rows, want only the new turn's", n)
	}
	if n := foldOnce(t, m, after, false); n != 0 {
		t.Fatalf("third reading added %d rows", n)
	}
	var sum float64
	for _, r := range usagex.ReadRows() {
		sum += r.CostUSD
	}
	if sum != 7.25 {
		t.Fatalf("ledger = $%v, want $7.25 (rows %+v)", sum, usagex.ReadRows())
	}
}

// The keyed row holds every billed step of its stretch of the main conversation under the last
// one's id. A later reading that also shows the subagent splits that stretch into several turns;
// none of the steps already recorded may be appended again, and the subagent's own cost is new.
func TestFoldKeyedCostStaysCountedWhenASubagentSplitsItsStretch(t *testing.T) {
	UseTempUsageDir(t)
	m := session.Meta{Name: "oc04", Kind: session.KindOpencode, Model: "opencode/big-pickle"}
	user := transcript.Turn{Role: "user", Text: "u"}
	asst := func(id string, cost float64, side bool, ts string) transcript.Turn {
		tn := asstCost("big-pickle", 100, 10, 0, cost)
		tn.AnchorID, tn.TS, tn.Sidechain = id, ts, side
		return tn
	}
	compact := costOnlyID("msg_compact", 0.25, false, "2026-10-04T00:00:02Z")
	foldOnce(t, m, []transcript.Turn{
		user, costOnlyID("msg_a", 1, false, "2026-10-04T00:00:01Z"), compact,
		costOnlyID("msg_b", 2, false, "2026-10-04T00:00:05Z"), user,
	}, false)
	after := []transcript.Turn{
		user, asst("msg_a", 1, false, "2026-10-04T00:00:01Z"), compact,
		{Role: "user", Text: "task", Sidechain: true}, asst("msg_child", 3, true, "2026-10-04T00:00:03Z"),
		asst("msg_b", 2, false, "2026-10-04T00:00:05Z"), user,
	}
	foldOnce(t, m, after, false)
	foldOnce(t, m, after, false)
	var sum float64
	for _, r := range usagex.ReadRows() {
		sum += r.CostUSD
	}
	if sum != 6.25 {
		t.Fatalf("ledger = $%v, want $6.25 (rows %+v)", sum, usagex.ReadRows())
	}
}

// A keyed row from a full reading (a step that really showed nothing) covers what came before it,
// not what the same stretch gets afterwards.
func TestFoldKeyedCostDoesNotCoverLaterTurns(t *testing.T) {
	UseTempUsageDir(t)
	m := session.Meta{Name: "oc05", Kind: session.KindOpencode, Model: "opencode/big-pickle"}
	turns := []transcript.Turn{
		{Role: "user", Text: "u"}, costOnlyID("msg_empty", 1, false, "2026-10-04T00:00:01Z"),
		{Role: "user", Text: "task", Sidechain: true},
	}
	foldOnce(t, m, turns, false)
	later := asstCost("big-pickle", 100, 10, 0, 2)
	later.AnchorID, later.TS = "msg_later", "2026-10-04T00:00:02Z"
	foldOnce(t, m, append(turns, later, transcript.Turn{Role: "user", Text: "u2"}), false)
	var sum float64
	for _, r := range usagex.ReadRows() {
		sum += r.CostUSD
	}
	if sum != 3 {
		t.Fatalf("ledger = $%v, want $3 (rows %+v)", sum, usagex.ReadRows())
	}
}

// An opencode conversation read with a failure is not folded: its answered calls would come out as
// cost-only rows, recorded a second time.
func TestFoldSkipsAnOpencodeReadThatFailed(t *testing.T) {
	UseTempUsageDir(t)
	m := session.Meta{Name: "oc06", Kind: session.KindOpencode, Model: "opencode/big-pickle"}
	read := []transcript.Turn{{Role: "user", Text: "u"}, costOnlyID("msg_a", 1, false, "2026-10-04T00:00:01Z"), {Role: "user", Text: "u2"}}
	whole := false
	prev := foldUsageSource
	foldUsageSource = func(session.Meta) (string, func() ([]transcript.Turn, bool)) {
		return "", func() ([]transcript.Turn, bool) { return read, whole }
	}
	t.Cleanup(func() { foldUsageSource = prev })
	fold := func() int {
		t.Helper()
		n, err := commitSessionUsageFold(m, false)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := fold(); n != 0 {
		t.Fatalf("a failed read folded %d rows", n)
	}
	whole = true
	if n := fold(); n != 1 {
		t.Fatalf("the next whole read folded %d rows, want 1", n)
	}
}

// The earlier reading had a logical turn after a keyed stretch (content still inline, or a failure
// it could show), so that turn is recorded under a number. The fuller reading numbers the restored
// turns ahead of it, which must not make it new, with or without a subagent's turn in between.
func TestFoldRecordedTurnStaysRecordedWhenRestoredTurnsRenumberIt(t *testing.T) {
	user := transcript.Turn{Role: "user", Text: "u"}
	asst := func(id string, cost float64, side bool, ts string) transcript.Turn {
		tn := asstCost("big-pickle", 100, 10, 0, cost)
		tn.AnchorID, tn.TS, tn.Sidechain = id, ts, side
		return tn
	}
	a := asst("msg_a", 1, false, "2026-10-04T00:00:01Z")
	b := asst("msg_b", 2, false, "2026-10-04T00:00:05Z")
	child := []transcript.Turn{{Role: "user", Text: "task", Sidechain: true}, asst("msg_child", 4, true, "2026-10-04T00:00:03Z")}
	for name, restored := range map[string][]transcript.Turn{
		"turns":          {user, a, user, b, user},
		"with subagents": append(append([]transcript.Turn{user, a}, child...), user, b, user),
	} {
		t.Run(name, func(t *testing.T) {
			UseTempUsageDir(t)
			m := session.Meta{Name: "oc07", Kind: session.KindOpencode, Model: "opencode/big-pickle"}
			total := func() (sum float64) {
				for _, r := range usagex.ReadRows() {
					sum += r.CostUSD
				}
				return sum
			}
			earlierFold(t, m, []transcript.Turn{user, costOnlyID("msg_a", 1, false, a.TS), user, b, user})
			foldOnce(t, m, restored, false)
			foldOnce(t, m, restored, false)
			if total() != 3 {
				t.Fatalf("ledger = $%v, want $3 (rows %+v)", total(), usagex.ReadRows())
			}
			next := append(restored[:len(restored):len(restored)], asst("msg_c", 8, false, "2026-10-04T00:00:09Z"), user)
			foldOnce(t, m, next, false)
			if total() != 11 {
				t.Fatalf("ledger after a new turn = $%v, want $11 (rows %+v)", total(), usagex.ReadRows())
			}
		})
	}
}

// earlierFold records turns the way an earlier Agent left them: by one position, and its state
// file has no keyedReconciled field.
func earlierFold(t *testing.T, m session.Meta, turns []transcript.Turn) {
	t.Helper()
	positionalFold(t, m, turns)
	var st map[string]map[string]map[string]any
	b, err := os.ReadFile(usageStatePath())
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	delete(st["sessions"][m.Name], "keyedReconciled")
	if b, err = json.Marshal(st); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(usageStatePath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	dropUsageStateCache()
}

// The renumbering of a watermark happens once. Every later pass still sees the keyed turns, and
// moving Groups again would swallow a turn recorded no later than the newest one.
func TestFoldKeyedRenumberingHappensOnce(t *testing.T) {
	user := transcript.Turn{Role: "user", Text: "u"}
	asst := func(id string, cost float64, side bool, sec int) transcript.Turn {
		tn := asstCost("big-pickle", 100, 10, 0, cost)
		tn.AnchorID, tn.TS, tn.Sidechain = id, fmt.Sprintf("2026-10-04T00:00:%02dZ", sec), side
		return tn
	}
	keyedA := costOnlyID("msg_a", 1, false, "2026-10-04T00:00:01Z")
	a, b := asst("msg_a", 1, false, 1), asst("msg_b", 2, false, 5)
	c, d := asst("msg_c", 4, false, 9), asst("msg_d", 8, false, 9)
	lateChild := []transcript.Turn{{Role: "user", Text: "task", Sidechain: true}, asst("msg_child", 8, true, 4), user}
	for name, tc := range map[string]struct {
		earlier []transcript.Turn
		passes  [][]transcript.Turn
		want    float64
	}{
		"mixed history, then two turns in one second": {
			earlier: []transcript.Turn{user, keyedA, user, b, user},
			passes:  [][]transcript.Turn{{user, a, user, b, user}, {c, user}, {d, user}},
			want:    15,
		},
		"a subagent turn that closes late": {
			earlier: []transcript.Turn{user, keyedA, user, b, user},
			passes:  [][]transcript.Turn{{user, a, user, b, user}, {c, user}, lateChild},
			want:    15,
		},
		"all keyed, then two turns in one second": {
			earlier: []transcript.Turn{user, keyedA, user},
			passes:  [][]transcript.Turn{{user, a, user}, {c, user}, {d, user}},
			want:    13,
		},
	} {
		t.Run(name, func(t *testing.T) {
			UseTempUsageDir(t)
			m := session.Meta{Name: "oc08", Kind: session.KindOpencode, Model: "opencode/big-pickle"}
			earlierFold(t, m, tc.earlier)
			var turns []transcript.Turn
			for _, more := range tc.passes {
				turns = append(turns, more...)
				foldOnce(t, m, turns, false)
			}
			var sum float64
			for _, r := range usagex.ReadRows() {
				sum += r.CostUSD
			}
			if sum != tc.want {
				t.Fatalf("ledger = $%v, want $%v (rows %+v)", sum, tc.want, usagex.ReadRows())
			}
		})
	}
}

// The pass that renumbers may have nothing to append, and must save the fact all the same.
func TestFoldKeyedRenumberingIsSavedWithoutRows(t *testing.T) {
	UseTempUsageDir(t)
	m := session.Meta{Name: "oc09", Kind: session.KindOpencode, Model: "opencode/big-pickle"}
	user := transcript.Turn{Role: "user", Text: "u"}
	earlierFold(t, m, []transcript.Turn{user, costOnlyID("msg_a", 1, false, "2026-10-04T00:00:01Z"), user})
	a := asstCost("big-pickle", 100, 10, 0, 1)
	a.AnchorID, a.TS = "msg_a", "2026-10-04T00:00:01Z"
	prev := foldUsageSource
	foldUsageSource = func(session.Meta) (string, func() ([]transcript.Turn, bool)) {
		return "", func() ([]transcript.Turn, bool) { return []transcript.Turn{user, a, user}, true }
	}
	t.Cleanup(func() { foldUsageSource = prev })
	if n, err := commitSessionUsageFold(m, false); err != nil || n != 0 {
		t.Fatalf("fold = %d, %v; want no rows", n, err)
	}
	dropUsageStateCache()
	b, err := os.ReadFile(usageStatePath())
	if err != nil {
		t.Fatal(err)
	}
	var st map[string]map[string]map[string]any
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	if st["sessions"][m.Name]["keyedReconciled"] != true {
		t.Fatalf("state = %s", b)
	}
}

// positionalFold records the whole reading by one position, as a session recorded before subagent
// calls were recorded apart is.
func positionalFold(t *testing.T, m session.Meta, turns []transcript.Turn) {
	t.Helper()
	usageFoldMu.Lock()
	defer usageFoldMu.Unlock()
	st := readUsageFoldState()
	if _, err := foldByPosition(m, &st, turns, false); err != nil {
		t.Fatal(err)
	}
	if err := writeUsageFoldState(st); err != nil {
		t.Fatal(err)
	}
}
