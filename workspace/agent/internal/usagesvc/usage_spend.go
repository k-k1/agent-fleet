package usagesvc

// The spend the per-session budget compares with (#1054, session.Spend).
//
// It is priced from the session's own transcript, and from its subagents' transcripts where the
// CLI keeps them apart (claude), through the same turn fold the ledger uses (foldTurnRows) and
// the same price table the usage view uses (usageEstCostUSD). The ledger folds the subagents'
// transcripts too (foldSubagentUsage), so a session's usage-view row and its budget chip price
// the same turns. The ledger itself is not read: it has no per-session query, it folds lazily on
// read, and adding its rows to a transcript sum would count every turn twice.

import (
	"sort"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

func SessionSpend(m session.Meta) session.Spend {
	return spendOfRows(m, sessionSpendRows(m, sessionx.UsageTurns(m)), subagentSpendRows(m))
}

// sessionSpendRows folds the session's turns as the ledger records them: for a kind that lists its
// subagents' calls among them, each of those apart (foldApart).
func sessionSpendRows(m session.Meta, turns []transcript.Turn) []usageTurnRow {
	if !recordsApart(m.Kind) {
		return foldTurnRows(turns, true)
	}
	var own []transcript.Turn
	for _, t := range turns {
		if !t.Sidechain {
			own = append(own, t)
		}
	}
	rows := append(foldTurnRows(own, true), subagentCallRows(turns, true)...)
	sort.SliceStable(rows, func(i, j int) bool { return rowEnd(rows[i].TS).Before(rowEnd(rows[j].TS)) })
	return rows
}

// subagentRowsCache holds each session's subagent transcripts already folded into priced rows.
// The budget sweep prices a capped session every spendCacheTTL: re-reading a Workflow run's
// hundred-odd agents each time costs tens of megabytes per tick on network storage, while only
// the agents still running ever change. The usage view keeps its own instance of the same
// cache (sessionx; the same rules), so both read the same files by the same rules.
var subagentRowsCache = sessionx.NewSubagentFolds[[]usageTurnRow](subagentRowsIdle)

// subagentRowsIdle drops a session's folded rows once nobody has priced it for this long.
const subagentRowsIdle = 10 * time.Minute

// subagentSpendRows folds each of the session's subagent transcripts on its own (an agent
// reports only its own context, so two agents must never share a logical turn), re-reading
// only the files that changed since the last call.
func subagentSpendRows(m session.Meta) []usageTurnRow {
	return subagentSpendRowsAt(m, time.Now())
}

func subagentSpendRowsAt(m session.Meta, now time.Time) []usageTurnRow {
	var rows []usageTurnRow
	for _, r := range subagentRowsCache.Fold(m, now, func(turns []transcript.Turn) []usageTurnRow {
		return foldTurnRows(turns, true)
	}) {
		rows = append(rows, r...)
	}
	return rows
}

// spendOfTurns prices one session's own turns, without subagents.
func spendOfTurns(m session.Meta, turns []transcript.Turn) session.Spend {
	return spendOfRows(m, foldTurnRows(turns, true), nil)
}

// spendOfRows prices one session's folded turns. Per logical turn: the CLI's reported cost when it
// gave one, otherwise the list-price estimate of the turn's tokens. The two are alternatives,
// never added — the usage view shows them side by side for the same reason.
//
// The open turn is included (includeTrailing): the hard limit exists for a turn that is still
// running, and a transcript written per message already carries its spend so far.
//
// Turns whose timestamp is before the session's own start (session.SpendStart) are skipped. Claude and codex forks
// start from a copy of the source's history with the source's own timestamps; opencode zeroes
// the copied cost but keeps the tokens, which the estimate would price. A turn with no usable
// timestamp is counted — undercounting is the failure the budget exists to prevent.
//
// Subagent rows are priced like the session's own and merged in by time: the Marks have to run
// oldest first for SpendCrossingBound to find the last turn that stayed under the cap.
func spendOfRows(m session.Meta, rows, subagentRows []usageTurnRow) session.Spend {
	if len(subagentRows) > 0 {
		// A subagent row has no known input size in the ledger (usageRecordOf), so it is priced
		// at the base tier here too: both views must give one amount.
		subs := make([]usageTurnRow, len(subagentRows))
		for i, r := range subagentRows {
			r.sizeUnknown = true
			subs[i] = r
		}
		rows = append(rows[:len(rows):len(rows)], subs...)
		sort.SliceStable(rows, func(i, j int) bool { return rowEnd(rows[i].TS).Before(rowEnd(rows[j].TS)) })
	}
	var sp session.Spend
	born, bornOK := session.SpendStart(m)
	for _, r := range rows {
		if bornOK && r.TS != "" {
			if ts, err := time.Parse(time.RFC3339Nano, r.TS); err == nil && ts.Before(born) {
				continue
			}
		}
		if r.CostUSD > 0 {
			sp.USD += r.CostUSD
			sp.Priced, sp.Reported = true, true
			sp.Marks = append(sp.Marks, session.SpendMark{End: rowEnd(r.TS), USD: sp.USD})
			continue
		}
		agg := usageAgg{In: r.Tokens.In, Out: r.Tokens.Out,
			CacheRead: r.Tokens.CacheRead, CacheCreate: r.Tokens.CacheCreate}
		// The row's input is one call's snapshot, so it picks the context tier (usage_tier.go).
		// Same rule as the ledger's ctx: not for subagent or orphan rows.
		if !r.sizeUnknown && !r.Orphan {
			agg.addBand(r.Tokens.In+r.Tokens.CacheRead+r.Tokens.CacheCreate, agg.In, agg.Out, agg.CacheRead, agg.CacheCreate)
		}
		if agg.In+agg.Out+agg.CacheRead+agg.CacheCreate == 0 {
			continue
		}
		model := r.Model
		if model == "" {
			model, _ = usagex.ModelFallback(m.Model)
		}
		usd, _, ok := usageEstCostUSD(m.Kind, model, agg)
		if !ok {
			sp.Unpriced = true
			continue
		}
		sp.USD += usd
		sp.Priced = true
		sp.Marks = append(sp.Marks, session.SpendMark{End: rowEnd(r.TS), USD: sp.USD})
	}
	return sp
}

// rowEnd is a folded turn's timestamp (its last event), zero when there is none to parse.
func rowEnd(ts string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return time.Time{}
	}
	return t
}
