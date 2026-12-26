package usagesvc

// Folds a session's own usage from its transcript into the ledger (docs/log/46 §3-b /
// ADR0029 §5).
//
// A session's consumption is produced by a separate process (the CLI), so it cannot be
// recorded at call time the way an auxiliary call is. Instead the transcript is read, only
// the delta is folded, and a watermark makes that idempotent.
//
// Two preconditions keep it from double counting:
//  1. Only registered sessions (session.Meta) are folded. The assistant conversation writes
//     a transcript into claude's projects tree, but has no Meta, so it never mixes in.
//  2. The open trailing logical turn is not folded. If events are appended to that turn
//     after it was folded, the input snapshot (replacement semantics) is counted twice.
//     It is settled when the next user turn closes it, or on session deletion
//     (includeTrailing).
//
// No extra resident timer (memory-constrained host, docs/log/26). The triggers are a
// fold-on-read piggybacked on GET /sessions/usage (throttled to 60s) and the settle on
// deletion.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"log"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// usageFoldMark is the watermark for one session.
//
// A count (Groups) alone is not enough. claude can hold sibling jsonl files for one sid (a
// cwd change, a CLAUDE_CONFIG_DIR switch, the Remote Control stub), and the one that gets
// read is chosen by mtime (internal/agents/claude/transcript.go). When that choice flips,
// a count-based delta breaks in two ways: flipping to the shorter file makes
// `len(rows) <= Groups` stop the fold forever, and flipping to the longer one drops
// another conversation's leading turns as already folded. So an unfolded turn is decided
// by both the count and the timestamp — LastTS is not diagnostic, it decides.
type usageFoldMark struct {
	// Groups is the number of logical turns folded so far, i.e. the highest sequence
	// number reached. The transcript is append-only, so that sequence is stable across
	// kinds. Each kind's Turn.Idx (a line number) is not used because the numbering
	// scheme differs per kind and would mix watermarks.
	Groups int `json:"groups"`
	// LastTS is the greatest folded turn timestamp. Even when the transcript is swapped
	// out, it still says "turns newer than this have not been counted".
	LastTS string `json:"lastTS,omitempty"`
	// LastIdx is the transcript line number of the last folded event (diagnostic).
	LastIdx int `json:"lastIdx,omitempty"`
	// OrphanKeys are the OrphanKey of every cost-only row folded so far. They sit outside the
	// logical turn sequence, so neither a count nor a timestamp can say which are new; Groups and
	// LastTS ignore them. Rare (a billed call with nothing to display, alone in its turn).
	OrphanKeys []string `json:"orphanKeys,omitempty"`
	// Uncapped marks a watermark whose Groups counts from the first turn of the whole
	// transcript. Marks written while the claude reader was capped at the newest 1 MiB lack it:
	// their Groups counts from the first VISIBLE turn, a number that shifts once the head
	// becomes visible (see rebaseCappedMark).
	Uncapped bool `json:"uncapped,omitempty"`
	// KeyedReconciled: the keyed rows an earlier Agent recorded for an opencode session no longer
	// call for renumbering (rebaseKeyedMark), either because it was done or because there were
	// none. It is about the ledger, so nothing that happens to the transcript clears it.
	KeyedReconciled bool              `json:"keyedReconciled,omitempty"`
	PiLegacy        *piUsageMigration `json:"piLegacy,omitempty"`
	// Stamp is the digest sessionx.UsageSourceOf gives for the transcript source as it stood BEFORE the last fold
	// that fully succeeded (taken before the parse, so growth during it shows as a change next
	// time). While it is unchanged the transcript is not parsed again. Empty: never recorded
	// (older state.json, or a kind with no cheap stamp), so the next pass parses once.
	Stamp string `json:"stamp,omitempty"`
	// Convs is the watermark of every conversation of this slot that has had rows held back, by
	// conversation id (usage_fold_conv.go). The fields above do not cover those conversations.
	Convs map[string]usageConvMark `json:"convs,omitempty"`
	// Keyed is what was recorded of conversations the slot had left (usageRowSig). A fork of one,
	// opened in the slot, carries those calls again and the watermark does not cover them. Only a
	// row the reading shows to be a copy is matched against it.
	Keyed []string `json:"keyed,omitempty"`
}

// piUsageMigration records the boundary of positional charges whose native IDs
// could not be proved from retained ledger rows. Newer calls can still be folded.
type piUsageMigration struct {
	Pending bool   `json:"pending,omitempty"`
	Through string `json:"through,omitempty"`
}

type usageFoldState struct {
	Sessions map[string]usageFoldMark `json:"sessions"`
	// Subagents is one watermark per subagent / Workflow agent transcript, keyed by
	// subagentMarkKey. Each agent is its own row sequence (its own Idx numbering and its own
	// dedup entry), so folding them never renumbers a turn of the session's main sequence.
	Subagents map[string]usageAgentMark `json:"subagents,omitempty"`
}

// usageAgentMark is the watermark of one subagent transcript. It is identity-based, not a
// count: the copies of an agent are merged by timestamp, so a later copy can put an older turn
// in front, or fill in events of a turn already recorded, and the newest turn grows after it
// was recorded. A turn is told apart by the uuid of its first or last event, and what was
// written for it is kept, so every fold writes exactly the difference.
type usageAgentMark struct {
	// Seq numbers the rows written for this agent: the Idx of the next row is Seq+1. It is the
	// ledger's own replay guard (usage_dedup.go), unrelated to the transcript's order.
	Seq int `json:"seq"`
	// Turns is every turn recorded so far, with the totals written for it. Empty once the mark is
	// retired (Total set).
	Turns []usageAgentTurn `json:"turns,omitempty"`
	// Total is the sum of what was written for every turn, kept instead of Turns once the agent
	// has been quiet for usageAgentQuiet (retireAgentMark). A retired mark has no event ids, so a
	// later change is folded as the difference between the transcript's sum and Total: exact in
	// token and cost sums, but written as one row stamped with the newest turn.
	Total *usageAgentTurn `json:"total,omitempty"`
	// Pending is the batch being written: it is saved before the append, so a crash or a failed
	// save in between replays the identical rows (same Idx, same time), which the ledger's
	// dedup drops when they had already landed. Recomputing the difference instead would pick
	// up growth in between and write a different row under the same Idx.
	Pending []usagex.Record `json:"pending,omitempty"`
	// Stamp is the transcript's size and mtime at the last fold: while it is unchanged the file
	// is not read again.
	Stamp string `json:"stamp,omitempty"`
}

// usageAgentTurn is one recorded turn: hashes (usageEventHash) of every event id it has held
// and the totals written for it so far. In usageAgentMark.Total it is the sum over all turns
// and IDs is empty.
type usageAgentTurn struct {
	IDs         []string `json:"ids,omitempty"`
	In          int      `json:"in,omitempty"`
	Out         int      `json:"out,omitempty"`
	CacheRead   int      `json:"cr,omitempty"`
	CacheCreate int      `json:"cc,omitempty"`
	CostUSD     float64  `json:"cost,omitempty"`
}

// There are three separate locks. Merging them would undo the point of making
// fold-on-read asynchronous:
//
//   - usageFoldMu serializes reads and writes of state.json together with the fold of ONE
//     session. The bulk fold always releases it at each session boundary, so a concurrent
//     /usage/series, /sessions/usage or settle-on-delete waits for at most one session.
//     Holding it for a whole pass (measured ~20s over 158 sessions) blocked the second and
//     third of the three /usage/series calls the Console fires from a single screen.
//   - usageFoldRunning is the re-entry guard. It must be readable without taking a lock: a
//     call that only asks whether a fold is running must not queue behind the running one.
//   - usageFoldGate is a tiny lock protecting only the throttle timestamp (held for a few
//     instructions).
var (
	usageFoldMu      sync.Mutex  // state.json reads/writes and the fold of one session
	usageFoldRunning atomic.Bool // a bulk fold is running (lock-free re-entry guard)
	usageFoldGate    sync.Mutex  // guards usageFoldedAt only
	usageFoldedAt    time.Time   // last fold-on-read (throttle; touched under usageFoldGate)
	usageFoldPeriod  = time.Minute
)

// usageAgentQuiet is how long an agent transcript must be untouched before its mark drops the
// per-event ids (retireAgentMark). Correctness does not depend on the value: a retired mark still
// folds any later change exactly. It only decides how long the fine-grained form (one row per
// turn) is kept.
var usageAgentQuiet = 24 * time.Hour

func usageStatePath() string { return filepath.Join(usagex.Dir(), "state.json") }

// usageStateDecodes counts decodes of state.json (the seam tests use to prove a pass decodes once).
var usageStateDecodes atomic.Int64

// readUsageFoldState decodes state.json afresh and hands out a value nobody else holds. The fold
// itself goes through loadUsageFoldStateLocked instead.
func readUsageFoldState() usageFoldState {
	usageStateDecodes.Add(1)
	st := usageFoldState{Sessions: map[string]usageFoldMark{}, Subagents: map[string]usageAgentMark{}}
	b, err := os.ReadFile(usageStatePath())
	if err != nil {
		return st
	}
	if json.Unmarshal(b, &st) != nil || st.Sessions == nil {
		st.Sessions = map[string]usageFoldMark{}
	}
	if st.Subagents == nil {
		st.Subagents = map[string]usageAgentMark{}
	}
	return st
}

// usageStateCache is the decoded state.json kept between sessions of a pass. Every writer is this
// process under usageFoldMu, so the file is decoded once and then only Stat-ed (one getattr per
// session instead of a read and a decode of a file that grows with sessions and subagent
// transcripts). Stat stays as the guard because an outside edit or a restored file must not be
// served stale. The cache lives for one pass (foldAllSessions drops it at the end): a
// decoded state held between passes would cost memory on a host that has little, to save one
// decode a minute.
//
// The commit works on the cached value itself (no copy, so a pass stays linear), and that is
// sound because the value is CHECKED OUT: loadUsageFoldStateLocked takes it out of the cache,
// and only the two clean outcomes put it back — persistUsageFoldStateLocked after a successful
// write of exactly that value, and releaseUsageFoldStateLocked when the commit changed nothing
// and failed at nothing. An error, a failed write or a panic never returns it, so the next
// session decodes from disk. Nothing else holds it: readUsageFoldState gives its callers a fresh
// value, and any other writer (writeUsageFoldState) drops the cache. Requires usageFoldMu.
var usageStateCache struct {
	path string
	info os.FileInfo
	st   *usageFoldState
}

func dropUsageStateCache() { usageStateCache.st, usageStateCache.info = nil, nil }

// usageStateLease says which file a checked-out state was taken from; info nil means it is not
// cacheable (no file).
type usageStateLease struct {
	path string
	info os.FileInfo
}

// loadUsageFoldStateLocked checks the state out: the cached one while state.json is the file it
// was taken from, else a fresh decode. Requires usageFoldMu.
func loadUsageFoldStateLocked() (*usageFoldState, usageStateLease) {
	path := usageStatePath()
	fi, err := os.Stat(path)
	if err != nil {
		dropUsageStateCache()
		st := readUsageFoldState() // an absent file is an empty state, which is not cached
		return &st, usageStateLease{}
	}
	if st := usageStateCache.st; st != nil && usageStateCache.path == path &&
		os.SameFile(fi, usageStateCache.info) && fi.Size() == usageStateCache.info.Size() &&
		fi.ModTime().Equal(usageStateCache.info.ModTime()) {
		dropUsageStateCache() // checked out until a clean outcome returns it
		return st, usageStateLease{path, fi}
	}
	dropUsageStateCache()
	// The Stat precedes the read, so a change that lands in between shows as a mismatch next time.
	st := readUsageFoldState()
	return &st, usageStateLease{path, fi}
}

// releaseUsageFoldStateLocked returns a checked-out state that the commit left exactly as the
// file has it. Requires usageFoldMu.
func releaseUsageFoldStateLocked(st *usageFoldState, l usageStateLease) {
	if l.info != nil {
		usageStateCache.path, usageStateCache.info, usageStateCache.st = l.path, l.info, st
	}
}

// persistUsageFoldStateLocked writes st, which must be the value loadUsageFoldStateLocked gave
// out, and on success makes it the cache; a failed write leaves no cache. Requires usageFoldMu.
func persistUsageFoldStateLocked(st *usageFoldState) error {
	fi, err := writeUsageFoldStateInfo(*st) // drops the cache
	if err != nil {
		return err
	}
	usageStateCache.path, usageStateCache.info, usageStateCache.st = usageStatePath(), fi, st
	return nil
}

// writeUsageFoldState replaces the watermark with tmp+rename. Errors are never swallowed:
// proceeding as if a failed write had succeeded makes the next pass re-append the rows
// already written, i.e. double counting.
func writeUsageFoldState(st usageFoldState) error {
	_, err := writeUsageFoldStateInfo(st)
	return err
}

// writeUsageFoldStateInfo is writeUsageFoldState that also returns the new file's FileInfo,
// taken from the temp file before the rename: a rename keeps inode and mtime, and statting after
// it could describe a file a writer outside the lock put there in between.
func writeUsageFoldStateInfo(st usageFoldState) (os.FileInfo, error) {
	dropUsageStateCache() // whatever happens next, the file is no longer what the cache holds
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(usagex.Dir(), 0o700); err != nil {
		return nil, err
	}
	tmp := usageStatePath() + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return nil, err
	}
	fi, err := os.Stat(tmp)
	if err != nil {
		return nil, err
	}
	// a crash mid-write must not leave broken state
	if err := os.Rename(tmp, usageStatePath()); err != nil {
		return nil, err
	}
	return fi, nil
}

// usageTurnRow is one logical turn folded out of a transcript. It is the output of a pure
// function, so it can be unit-tested.
type usageTurnRow struct {
	Idx       int // logical turn sequence number (1-based)
	TS        string
	Model     string
	Trigger   string // derived from the injection source of the preceding user turn
	Sidechain bool
	Tokens    usagex.Tokens
	// CostUSD is the agent-reported cost of the turn (transcript.Turn.CostUSD). Unlike the
	// input tokens it is additive: each row is one LLM call's own cost, never a re-report.
	CostUSD float64
	LastIdx int // transcript line number of the last event (diagnostic)
	// IDs is the uuid of every event of the turn. A copy found later can add events anywhere
	// in it, so a turn is recognised by any one of them.
	IDs []string
	// covered and uncovered: the row holds calls a keyed row already recorded (their amounts are
	// zeroed, see dropKeyedCosts), and calls none did.
	covered, uncovered bool
	// copied, original: the turn holds calls a fork copied, and calls of its own.
	copied, original bool
	// Orphan marks a cost-only row: the reported cost of CostOnly turns that no logical turn on
	// their side took in before the next boundary. It is outside the logical turn sequence (Idx
	// stays 0, so the watermark's Groups never moves) and is identified by OrphanKey, the
	// segment's last message id: stable across polls, unique across conversations, so a session
	// that moves to another conversation still folds its new ones, and the ledger's Key dedup
	// drops a re-append.
	Orphan    bool
	OrphanKey string
	// sizeUnknown marks a row whose input size the ledger would not record (a subagent's); set
	// only by spendOfRows so the budget prices it like the ledger does.
	sizeUnknown bool
	// Route, Billing and Connection are the per-call evidence of the calls this row folds
	// (transcript.Turn.Route/Billing/Connection), merged by noteRoute: a row whose calls disagree
	// reads as unresolved.
	Route, Billing, Connection string
	routeSet                   bool // a call has been noted
	routeMixed                 bool // the noted calls disagreed
	// connMixed: the calls agree on route and billing and differ only in their connection (one
	// proven, one not, or two keys). The route is still proven, so only the connection is dropped.
	connMixed bool
	// segs are the row's contributions in order, adjacent ones with the same evidence merged. A
	// mixed row keeps them (settleRoute) only when every contribution proves its billing, which
	// is what makes the boundary between two of them provable; usageRecordsOf then writes one
	// ledger row per segment.
	segs []usageSeg
}

// usageSeg is a run of consecutive calls of one logical turn with the same route and billing.
// Out and CostUSD are additive. The turn's input and cache figures replace on each call (see
// foldTurnRows), so they sit on the segment of the call that last reported any, and the segments
// add up to exactly the row's totals.
type usageSeg struct {
	Route, Billing, Connection string
	Tokens                     usagex.Tokens
	CostUSD                    float64
	TS, Model                  string
}

// pushSeg appends a contribution, merging it into the last segment when the evidence is the same.
func (r *usageTurnRow) pushSeg(s usageSeg) {
	if n := len(r.segs); n > 0 && r.segs[n-1].Route == s.Route && r.segs[n-1].Billing == s.Billing && r.segs[n-1].Connection == s.Connection {
		l := &r.segs[n-1]
		l.Tokens.Out += s.Tokens.Out
		l.CostUSD += s.CostUSD
		if s.TS != "" {
			l.TS = s.TS
		}
		if s.Model != "" {
			l.Model = s.Model
		}
		if s.Tokens.In+s.Tokens.CacheRead+s.Tokens.CacheCreate > 0 {
			l.Tokens.In, l.Tokens.CacheRead, l.Tokens.CacheCreate = s.Tokens.In, s.Tokens.CacheRead, s.Tokens.CacheCreate
		}
		return
	}
	r.segs = append(r.segs, s)
}

// pushCall records one call (or cost-only step) of the turn as a contribution. A call that
// reports input takes the input and cache figures off every earlier segment: they replace.
func (r *usageTurnRow) pushCall(t transcript.Turn, withTokens bool) {
	s := usageSeg{Route: t.Route, Billing: t.Billing, Connection: t.Connection, CostUSD: t.CostUSD, TS: t.TS, Model: t.Model}
	if withTokens {
		s.Tokens.Out = t.OutTok
		if t.InTok+t.CacheRead+t.CacheCreate > 0 {
			s.Tokens.In, s.Tokens.CacheRead, s.Tokens.CacheCreate = t.InTok, t.CacheRead, t.CacheCreate
			for i := range r.segs {
				r.segs[i].Tokens.In, r.segs[i].Tokens.CacheRead, r.segs[i].Tokens.CacheCreate = 0, 0, 0
			}
		}
	}
	r.pushSeg(s)
}

// noteRoute folds one call's route and billing evidence into the row. The first call sets
// them; a later call that differs makes the whole row unresolved (empty), because one ledger
// row cannot be split across routes without renumbering the logical turns past the watermark,
// and a guess would file consumption under a route that did not serve it.
func (r *usageTurnRow) noteRoute(route, billing, connection string) {
	if !r.routeSet {
		r.Route, r.Billing, r.Connection, r.routeSet = route, billing, connection, true
		return
	}
	switch {
	case r.Route != route || r.Billing != billing:
		r.routeMixed = true
	case r.Connection != connection:
		r.connMixed = true
	}
}

// absorbRoute folds another row's already-merged evidence (cost waiting for a logical turn)
// into this one.
func (r *usageTurnRow) absorbRoute(p usageTurnRow) {
	if !p.routeSet {
		return
	}
	r.noteRoute(p.Route, p.Billing, p.Connection)
	r.routeMixed = r.routeMixed || p.routeMixed
	r.connMixed = r.connMixed || p.connMixed
}

// settleRoute clears a mixed row's route and billing before it leaves the fold.
//
// A mixed row whose every contribution proves its billing keeps its segments instead (see
// usageSeg): the boundary between two proven calls is itself proven. One contribution without
// billing evidence makes the whole row unresolved, because where the unproven call's charge
// began cannot be told.
func (r *usageTurnRow) settleRoute() {
	if !r.routeMixed {
		if !r.connMixed {
			r.segs = nil
			return
		}
		// Only the connection differs. With every contribution's billing proven the boundary
		// between them is proven and the segments stay (a self-hosted engine on two connections);
		// otherwise the route stands and the connection is dropped. opencode.ai's bindings come from
		// interval evidence that can change between two folds of the same turn, and a row's split
		// must not depend on it (a retry would number the rows differently and count a cost twice),
		// so they never split a row.
		stable := r.Route != usagex.RouteOpencodeZen && r.Route != usagex.RouteOpencodeGo
		for _, s := range r.segs {
			if s.Billing == "" || !stable {
				r.segs = nil
				r.Connection = ""
				return
			}
		}
		return
	}
	r.Route, r.Billing, r.Connection = "", "", ""
	for _, s := range r.segs {
		if s.Billing == "" {
			r.segs = nil
			return
		}
	}
}

// dropKeyedCosts is turns with the figures of every call a keyed (cost-only) row already recorded
// set to zero, and those turns' positions. It happens when a later reading shows content for calls
// that had none: an opencode conversation read from its store without the message parts.
//
// A keyed row holds every billed step of one stretch of the main conversation (between its own
// prompts) up to the step its key names. The later reading also shows subagents, whose turns cut
// that stretch into several, so the steps are matched here, before the turns are folded. A
// subagent's turn is covered only by its own id.
func dropKeyedCosts(turns []transcript.Turn, keys []string) ([]transcript.Turn, map[int]bool) {
	if len(keys) == 0 {
		return turns, nil
	}
	drop := map[int]bool{}
	start := 0
	for i, t := range turns {
		if !t.CostOnly && t.Role != "assistant" {
			if !t.Sidechain {
				start = i + 1
			}
			continue
		}
		if t.AnchorID == "" || !slices.Contains(keys, t.AnchorID) {
			continue
		}
		drop[i] = true
		if t.Sidechain {
			continue
		}
		for j := start; j < i; j++ {
			if u := turns[j]; !u.Sidechain && (u.CostOnly || u.Role == "assistant") {
				drop[j] = true
			}
		}
	}
	if len(drop) == 0 {
		return turns, nil
	}
	out := slices.Clone(turns)
	for i := range drop {
		out[i].CostUSD = 0
		out[i].InTok, out[i].OutTok, out[i].CacheRead, out[i].CacheCreate = 0, 0, 0, 0
	}
	return out, drop
}

// foldTurnRows folds a transcript's event sequence into logical turns. The aggregation
// must match aggregateUsage (session_usage.go) exactly: output tokens add up, while input
// and cache replace, because every event re-reports the whole context. A divergence here
// makes the ledger and get_session_usage disagree, i.e. two screens showing different
// numbers.
//
// With includeTrailing=false, a group that never closed is not returned (a turn still in
// progress).
//
// A CostOnly turn (transcript.Turn.CostOnly) never opens, closes or splits a logical turn. Its
// cost joins the open logical turn on its side, else the next one on its side before the next
// boundary; failing both it becomes an Orphan row at that boundary (or at the end, with
// includeTrailing). A closed segment is final, so where a cost lands never changes later.
func foldTurnRows(turns []transcript.Turn, includeTrailing bool) []usageTurnRow {
	return foldCoveredTurnRows(turns, includeTrailing, nil)
}

// foldCoveredTurnRows is foldTurnRows noting which rows hold the calls at the covered positions.
// The grouping and numbering do not depend on them.
func foldCoveredTurnRows(turns []transcript.Turn, includeTrailing bool, covered map[int]bool) []usageTurnRow {
	var rows []usageTurnRow
	var cur usageTurnRow
	inGroup, sidechain := false, false
	trigger := usagex.TriggerUser
	groups := 0
	var pending [2]usageTurnRow // CostOnly cost waiting for a logical turn, [main, sidechain]
	side := func(sc bool) int {
		if sc {
			return 1
		}
		return 0
	}
	fold := func() {
		if !inGroup {
			return
		}
		groups++
		cur.Idx = groups
		cur.settleRoute()
		rows = append(rows, cur)
		cur, inGroup = usageTurnRow{}, false
	}
	flush := func() {
		for i := range pending {
			if p := pending[i]; p.CostUSD > 0 {
				p.Orphan = true
				p.settleRoute()
				if len(p.segs) > 1 {
					for _, sg := range p.segs[1:] {
						if sg.Connection != p.segs[0].Connection {
							p.Connection = "" // one row holds several connections' cost
						}
					}
				}
				p.segs = nil           // an orphan is one keyed row
				if p.OrphanKey == "" { // no message id: the best stable stand-in there is
					p.OrphanKey = fmt.Sprintf("ts:%s#%d", p.TS, p.LastIdx)
				}
				rows = append(rows, p)
			}
			pending[i] = usageTurnRow{}
		}
	}
	for i, t := range turns {
		if t.UsageKey != "" {
			fold()
			flush()
			rows = append(rows, usageTurnRow{
				Orphan: true, OrphanKey: t.UsageKey, TS: t.TS, Model: t.Model, Trigger: trigger,
				Sidechain: t.Sidechain, LastIdx: t.Idx,
				Route: t.Route, Billing: t.Billing, Connection: t.Connection, routeMixed: t.Route == "",
				Tokens:  usagex.Tokens{In: t.InTok, Out: t.OutTok, CacheRead: t.CacheRead, CacheCreate: t.CacheCreate},
				CostUSD: t.CostUSD,
			})
			continue
		}
		if t.CostOnly {
			if inGroup && cur.Sidechain == t.Sidechain {
				cur.covered = cur.covered || covered[i]
				cur.uncovered = cur.uncovered || !covered[i]
				cur.CostUSD += t.CostUSD
				cur.noteRoute(t.Route, t.Billing, t.Connection)
				cur.pushCall(t, false)
				continue
			}
			p := &pending[side(t.Sidechain)]
			if p.CostUSD == 0 {
				*p = usageTurnRow{Trigger: trigger, Sidechain: t.Sidechain}
			}
			p.CostUSD += t.CostUSD
			p.noteRoute(t.Route, t.Billing, t.Connection)
			p.pushCall(t, false)
			if t.TS != "" {
				p.TS = t.TS
			}
			if t.Model != "" {
				p.Model = t.Model
			}
			p.LastIdx = t.Idx
			if t.AnchorID != "" {
				p.OrphanKey = t.AnchorID
			}
			continue
		}
		if t.Role != "assistant" {
			fold()
			flush()
			if t.Role == "user" && !t.Compact {
				trigger = usageTriggerFromTurnSource(t.Source)
			}
			continue
		}
		if t.Sidechain != sidechain {
			fold() // a subagent reports its own context — never fold across the boundary
			sidechain = t.Sidechain
		}
		if !inGroup {
			cur = usageTurnRow{Trigger: trigger, Sidechain: sidechain}
			inGroup = true
			if p := &pending[side(sidechain)]; p.CostUSD > 0 {
				cur.CostUSD = p.CostUSD
				cur.absorbRoute(*p)
				for _, sg := range p.segs {
					cur.pushSeg(sg)
				}
				*p = usageTurnRow{}
			}
		}
		cur.copied = cur.copied || t.Copied
		cur.original = cur.original || !t.Copied
		cur.covered = cur.covered || covered[i]
		cur.uncovered = cur.uncovered || !covered[i]
		cur.noteRoute(t.Route, t.Billing, t.Connection)
		cur.pushCall(t, true)
		cur.Tokens.Out += t.OutTok
		cur.CostUSD += t.CostUSD
		if t.InTok+t.CacheRead+t.CacheCreate > 0 {
			cur.Tokens.In, cur.Tokens.CacheRead, cur.Tokens.CacheCreate = t.InTok, t.CacheRead, t.CacheCreate
		}
		if t.TS != "" {
			cur.TS = t.TS
		}
		if t.Model != "" {
			cur.Model = t.Model
		}
		cur.LastIdx = t.Idx
		if t.AnchorID != "" {
			cur.IDs = append(cur.IDs, t.AnchorID)
		}
	}
	if includeTrailing {
		fold()
		flush()
	}
	return rows
}

// usageTriggerFromTurnSource maps the injection source (transcript.Turn.Source) onto the
// ledger's trigger vocabulary. The table exists to separate consumption by a turn a person
// typed from one pushed in by the operator, a bridge or the scheduler.
func usageTriggerFromTurnSource(src string) string {
	switch src {
	case sessionx.TurnSourceOperator:
		return usagex.TriggerOperator
	case sessionx.TurnSourceDiscord, sessionx.TurnSourceSlack:
		return usagex.TriggerBridge
	case sessionx.TurnSourceSchedule, sessionx.TurnSourceScheduleManual:
		return usagex.TriggerSchedule
	case sessionx.TurnSourceAutoResume, sessionx.TurnSourceNotice:
		// auto-resume after an abort (docs/log/47 §4-6) is self-repair consumption; the
		// stalled-tree notice is the Agent's own nudge, not a person's turn, in the same way
		return usagex.TriggerRecovery
	}
	return usagex.TriggerUser
}

// MeasuredForKind is the measurement accuracy per kind (docs/log/46 §1-c): the kind's own
// agents.UsageMeasurer, by exact registry key. An alias, an unregistered kind and a kind that
// declares nothing read none, never the exact kind they resemble.
func MeasuredForKind(kind string) string {
	if a, ok := sessionx.RegisteredAgent(kind); ok {
		if u, ok := a.(agents.UsageMeasurer); ok {
			return u.UsageMeasured()
		}
	}
	return usagex.MeasuredNone
}

// foldSessionUsageLocked writes one session's unfolded portion to the ledger and returns
// the number of logical turns folded. includeTrailing=true only when the transcript is
// known not to grow any further (deletion, archiving). Requires usageFoldMu.
func foldSessionUsageLocked(m session.Meta, st *usageFoldState, includeTrailing bool) (int, bool, error) {
	return foldSessionUsageMode(m, st, includeTrailing, false)
}

// foldSessionUsageMode is foldSessionUsageLocked with force: an explicit refresh does not trust
// a live session's remembered miss, so a turn that finished before the press reaches the ledger.
// An archived session cannot grow, so its memo stays trusted and a refresh costs no sweeps.
func foldSessionUsageMode(m session.Meta, st *usageFoldState, includeTrailing, force bool) (int, bool, error) {
	if !sessionx.AgentOf(m.Kind).Caps().CanTranscript {
		return 0, false, nil // shell/ssm have no transcript
	}
	// A kind that remembers "no transcript, no subagent transcripts" lets a settled pass skip
	// both discoveries; deletion / archiving (includeTrailing) always looks.
	if !includeTrailing && !(force && !m.Archived) && sessionx.UsageMissHeld(m) {
		return 0, false, nil
	}
	// The stamp is taken before the parse: a write that lands during it changes the stamp, so
	// it is parsed again next pass instead of being recorded as seen.
	stamp, load := foldUsageSource(m)
	if includeTrailing {
		load = sessionx.UsageSettleSourceOf(m, load)
	}
	skip := stamp != "" && !includeTrailing && st.Sessions[m.Name].Stamp == stamp
	n, seen, empty, changed := 0, false, false, false
	if !skip {
		turns, ok := load()
		if !ok && recordsKeyedCosts(m.Kind) {
			// Its conversation was read with a failure (agents.UsageSourcer): folding what is left
			// would record an answered call again as a cost-only row. The next pass reads again.
			turns = nil
		}
		empty = ok && len(turns) == 0
		// An empty or incomplete read (a file that would not open, a cached parse that could not
		// be brought up to date) is never recorded as seen: the next pass reads again.
		seen = ok && len(turns) > 0
		var err error
		if n, changed, err = foldSessionReading(m, st, turns, ok, includeTrailing); err != nil {
			// What an earlier conversation of the pass did append is saved.
			return n, n > 0, err
		}
	}
	// The subagent sources carry their own stamps (usageAgentMark.Stamp), so this stays cheap
	// for a session whose files have not changed.
	srcs := sessionx.SubagentUsageSources(m)
	sub, subDirty, err := foldSubagentUsage(m, st, srcs)
	if err == nil && empty && stamp == "" && len(srcs) == 0 && n == 0 && !subDirty {
		sessionx.UsageMissNote(m)
	}
	dirty := n > 0 || subDirty || changed
	if err == nil && seen && stamp != "" {
		// A session whose turns are all one open trailing turn has no mark yet; the empty one
		// created here is deliberate (nothing folded, stamp only) and changes no watermark.
		mark := st.Sessions[m.Name]
		if mark.Stamp != stamp {
			mark.Stamp = stamp
			st.Sessions[m.Name] = mark
			dirty = true
		}
	}
	return n + sub, dirty, err
}

// dropGatewayCounted removes the transcript rows of calls the AF route gateway has already
// written to the ledger (ADR 0128 decision 8). The gateway forwards every model call of a route it
// serves and writes one `route.gateway` row per call, with the counts Bedrock returned, including
// calls the harness's transcript does not show (titles, compaction, subagents); the harness's
// transcript records the same calls again (measured: claude on bedrock writes `usage` for every
// turn). So one call is counted once, by the gateway, and the transcript's rows are dropped.
// The watermark still advances past them, so they are never offered again.
//
// A row's route is the one its turn was stamped with; a subagent transcript is not stamped, so its
// rows take the session's selection at their own time.
func dropGatewayCounted(m session.Meta, recs []usagex.Record) []usagex.Record {
	out := recs[:0:0]
	for _, r := range recs {
		route := r.Route
		if route == "" {
			at, _ := time.Parse(time.RFC3339Nano, r.TS)
			if sel, ok := m.RouteAt(at); ok && sel != nil {
				route = sel.Route
			}
		}
		if gatewayCounted(route) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// gatewayCounted reports that the route's calls are written to the ledger by the route gateway.
// The provided Bedrock routes are listed before they carry traffic (ADR 0129 D5: routegw writes
// the forwarded call's row too), so the day they do, their transcript rows are not counted twice.
func gatewayCounted(route string) bool {
	switch route {
	case usagex.RouteBedrock, usagex.RouteBedrockTenant, usagex.RouteBedrockDeployment:
		return true
	}
	return false
}

// foldUsageSource is the seam the tests use to count transcript parses and to write between the
// stamp and the parse.
var foldUsageSource = sessionx.UsageSourceOf

// subagentMarkKey names one subagent transcript's watermark. The session name is in it, so a
// recreated name cannot meet its predecessor's; the id is the agent's own (its path below the
// subagents directory).
func subagentMarkKey(m session.Meta, id string) string { return m.Name + "\x00" + id }

// foldSubagentUsage folds each subagent / Workflow agent transcript on its own, after the
// session's own sequence. Folding them into that sequence would renumber turns already in the
// ledger, so each agent has its own watermark (usageAgentMark) and its own Idx numbering, and
// its rows carry the agent id so the aggregation's dedup keeps one entry per agent, not per row.
// Rows stay Ref = session name and Sidechain, so the per-session figure is the one the budget
// prices (spendOfRows).
//
// A turn is recorded by identity, not by position, and with the totals written for it, so each
// fold writes exactly the difference. Nothing in an agent's file says it is finished, so the
// newest turn is folded as it stands and its growth is added later; the copies of an agent are
// merged by timestamp, so a copy found later can put an older turn first, or fill events into a
// turn already recorded; positions shift, event uuids do not. A turn is matched by any of its
// event ids, so events added anywhere in it do not make it a new turn. The batch is saved
// as Pending before it is appended (see usageAgentMark). An agent with no mark folds from its
// first turn, which is exact for a session that predates this change; an orphan (cost-only) row
// never occurs in a claude subagent file and is not folded here. dirty reports a change to st
// even when no row was written.
func foldSubagentUsage(m session.Meta, st *usageFoldState, srcs []sessionx.SubagentSource) (total int, dirty bool, err error) {
	for _, src := range srcs {
		key := subagentMarkKey(m, src.ID)
		mark, seen := st.Subagents[key]
		if len(mark.Pending) > 0 {
			// An earlier pass saved this batch and did not finish it.
			if err := usagex.AppendRows(mark.Pending); err != nil {
				return total, dirty, err
			}
			mark.Pending = nil
			st.Subagents[key] = mark
			dirty = true
		} else if seen && mark.Stamp == src.Stamp {
			if retireAgentMark(&mark, src) {
				st.Subagents[key] = mark
				dirty = true
			}
			continue // untouched since the last fold
		}
		turns, rerr := src.Turns()
		if rerr != nil {
			// A copy could not be read: what came back may lack the newest turns, and the next
			// pass reads it again. Nothing is written for this agent now.
			log.Printf("usage: fold %s subagent: %v", m.Name, rerr)
			continue
		}
		var next usageAgentMark
		var out []usagex.Record
		if mark.Total != nil {
			next, out = foldRetiredAgent(m, mark, src, turns)
		} else {
			next, out = foldAgentTurns(m, mark, src, turns)
		}
		retireAgentMark(&next, src)
		out = dropGatewayCounted(m, out)
		if len(out) == 0 {
			st.Subagents[key] = next
			dirty = true
			continue
		}
		// Save the batch before it is appended, then append, then drop it from the mark.
		saved := next
		saved.Pending = out
		st.Subagents[key] = saved
		if err := writeUsageFoldState(*st); err != nil {
			st.Subagents[key] = mark
			return total, dirty, err
		}
		if err := usagex.AppendRows(out); err != nil {
			return total, true, err // Pending stays: the next pass replays it
		}
		st.Subagents[key] = next
		total += len(out)
		dirty = true
	}
	return total, dirty, nil
}

// retireAgentMark replaces a quiet agent's per-turn ids with the sum of its turns (Total) and
// reports whether it changed the mark. Quiet is the transcript's newest copy being older than
// usageAgentQuiet; a mark with a batch in flight, or one whose source has no mtime, is left
// alone. The ids exist so a later read can tell which turns it has already written; once the file
// has stopped changing no read comes, and if one does, foldRetiredAgent needs only the sum.
func retireAgentMark(mark *usageAgentMark, src sessionx.SubagentSource) bool {
	if mark.Total != nil || len(mark.Pending) > 0 || len(mark.Turns) == 0 ||
		src.ModTime.IsZero() || time.Since(src.ModTime) < usageAgentQuiet {
		return false
	}
	var sum usageAgentTurn
	for _, t := range mark.Turns {
		sum.add(t)
	}
	mark.Total, mark.Turns = &sum, nil
	return true
}

func (a *usageAgentTurn) add(t usageAgentTurn) {
	a.In += t.In
	a.Out += t.Out
	a.CacheRead += t.CacheRead
	a.CacheCreate += t.CacheCreate
	a.CostUSD += t.CostUSD
}

// foldRetiredAgent folds a change to an agent whose mark was retired: one row carrying the
// difference between the transcript's sum over all turns and Total. Token and cost sums stay
// exact (the ledger adds rows); the row is stamped with the newest turn instead of each turn's own.
// The sum is over the same rows foldAgentTurns would have recorded, so Total never drifts from it.
func foldRetiredAgent(m session.Meta, mark usageAgentMark, src sessionx.SubagentSource, turns []transcript.Turn) (usageAgentMark, []usagex.Record) {
	next := usageAgentMark{Seq: mark.Seq, Total: &usageAgentTurn{}, Stamp: src.Stamp}
	var last usageTurnRow
	for _, r := range foldTurnRows(turns, true) {
		if r.Orphan {
			continue
		}
		next.Total.add(usageAgentTurn{In: r.Tokens.In, Out: r.Tokens.Out, CacheRead: r.Tokens.CacheRead,
			CacheCreate: r.Tokens.CacheCreate, CostUSD: r.CostUSD})
		if last.TS == "" || laterUsageTS(last.TS, r.TS) == r.TS {
			last = r
		}
	}
	// A read that lacks turns already written (a copy gone or unreadable) cannot be told from
	// one that also has new growth: the sum nets the two. Writing it would lose the growth for
	// good, so the mark and its stamp stay as they were and the next pass reads again; the cost is
	// one re-read per pass while the copy is missing.
	was := mark.Total
	t := next.Total
	// Costs are summed in a different order than retireAgentMark's, so equal ones can differ in the
	// last bits; only the claude reader feeds this and its cost is 0.
	costDiff := t.CostUSD - was.CostUSD
	if math.Abs(costDiff) < 1e-9 {
		costDiff = 0
	}
	if t.In < was.In || t.Out < was.Out || t.CacheRead < was.CacheRead || t.CacheCreate < was.CacheCreate || costDiff < 0 {
		log.Printf("usage: fold %s subagent: transcript holds less than was folded; waiting for the missing copy", m.Name)
		held := mark
		held.Pending = nil
		return held, nil
	}
	delta := last
	delta.Tokens = usagex.Tokens{In: t.In - was.In, Out: t.Out - was.Out,
		CacheRead: t.CacheRead - was.CacheRead, CacheCreate: t.CacheCreate - was.CacheCreate}
	delta.CostUSD = costDiff
	if delta.Tokens == (usagex.Tokens{}) && delta.CostUSD == 0 {
		return next, nil
	}
	next.Seq++
	delta.Idx = next.Seq
	return next, []usagex.Record{usageRecordOf(m, delta, usageAgentID(src.ID))}
}

// foldAgentTurns is the per-turn difference of an agent whose mark still holds its event ids.
func foldAgentTurns(m session.Meta, mark usageAgentMark, src sessionx.SubagentSource, turns []transcript.Turn) (usageAgentMark, []usagex.Record) {
	next := usageAgentMark{Seq: mark.Seq, Turns: slices.Clone(mark.Turns), Stamp: src.Stamp}
	at := map[string]int{} // event id hash -> index in next.Turns
	for i, t := range next.Turns {
		for _, h := range t.IDs {
			at[h] = i
		}
	}
	agent := usageAgentID(src.ID)
	var out []usagex.Record
	for _, r := range foldTurnRows(turns, true) {
		if r.Orphan {
			continue
		}
		ids := rowEventIDs(r)
		i, known := -1, false
		for _, h := range ids {
			if j, ok := at[h]; ok {
				i, known = j, true
				break
			}
		}
		var was usageAgentTurn
		if known {
			was = next.Turns[i]
		}
		delta := r
		delta.Tokens.In -= was.In
		delta.Tokens.Out -= was.Out
		delta.Tokens.CacheRead -= was.CacheRead
		delta.Tokens.CacheCreate -= was.CacheCreate
		delta.CostUSD -= was.CostUSD
		if delta.Tokens != (usagex.Tokens{}) || delta.CostUSD != 0 {
			next.Seq++
			delta.Idx = next.Seq
			out = append(out, usageRecordOf(m, delta, agent))
		}
		now := usageAgentTurn{IDs: ids, In: r.Tokens.In, Out: r.Tokens.Out,
			CacheRead: r.Tokens.CacheRead, CacheCreate: r.Tokens.CacheCreate, CostUSD: r.CostUSD}
		if !known {
			i = len(next.Turns)
			next.Turns = append(next.Turns, now)
		} else {
			for _, h := range was.IDs { // keep what the turn has held
				if !slices.Contains(now.IDs, h) {
					now.IDs = append(now.IDs, h)
				}
			}
			next.Turns[i] = now
		}
		for _, h := range now.IDs {
			at[h] = i
		}
	}
	return next, out
}

// rowEventIDs is the short hashes of every event id of a folded turn; a transcript without
// uuids (not claude's own files) falls back to a stand-in from what the row holds.
func rowEventIDs(r usageTurnRow) []string {
	ids := r.IDs
	if len(ids) == 0 {
		ids = []string{fmt.Sprintf("ts:%s#%d", r.TS, r.LastIdx)}
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		h := usageEventHash(id)
		if !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

// usageEventHash is a recorded event id: 128 bits of its SHA-256. The agent's whole set of
// event hashes is one lookup table, so a collision would read another turn as a recorded one and
// subtract its totals; 32 bits collide near 1% at 10,000 events (measured with two real uuids).
func usageEventHash(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:16])
}

// usageAgentID is the id a ledger record carries for a subagent transcript: a hash, so the
// path stays out of the ledger and the indefinite dedup region.
func usageAgentID(id string) string { return usageRefKey("agent\x00" + id) }

// recordsKeyedCosts reports agents.KeyedCostRecorder, by exact registry key.
func recordsKeyedCosts(kind string) bool {
	a, ok := sessionx.RegisteredAgent(kind)
	if !ok {
		return false
	}
	_, keyed := a.(agents.KeyedCostRecorder)
	return keyed
}

// foldSessionUsageWithTurns is the body with the transcript load split off, so idempotency
// can be verified without a real transcript. The count is the number of rows
// appended to the ledger. A reconciliation can update the watermark on its own.
func foldSessionUsageWithTurns(m session.Meta, st *usageFoldState, turns []transcript.Turn, includeTrailing bool) (int, error) {
	return foldTurnsIntoMark(m, st, turns, includeTrailing, "", usagex.AppendRows)
}

// foldTurnsIntoMark is foldSessionUsageWithTurns for the watermark st holds under m.Name. conv,
// when set, is the conversation the slot has left that the turns are of: its rows are keyed by it.
// emit writes the rows; the watermark advances only when it succeeds.
func foldTurnsIntoMark(m session.Meta, st *usageFoldState, turns []transcript.Turn, includeTrailing bool, conv string, emit func([]usagex.Record) error) (int, error) {
	mark := st.Sessions[m.Name]
	var covered map[int]bool
	keyed := recordsKeyedCosts(m.Kind)
	if keyed {
		turns, covered = dropKeyedCosts(turns, mark.OrphanKeys)
	}
	rows := foldCoveredTurnRows(turns, includeTrailing, covered)
	mark = rebaseCappedMark(m, mark, rows)
	_, migratesPositional := sessionx.AgentOf(m.Kind).(agents.PositionalUsageMigrator)
	assigned := migratesPositional && seedStableUsageKeys(m, &mark, turns, rows)
	// Once per watermark: the keys stay, so every later reading covers them again, and moving
	// Groups again would swallow a turn recorded no later than the newest one. A mark with no key
	// yet has nothing from an earlier Agent; keys it gets from here on call for no renumbering.
	if keyed && !mark.KeyedReconciled {
		switch {
		case len(covered) > 0:
			mark = rebaseKeyedMark(mark, rows)
			mark.KeyedReconciled = true
		case len(mark.OrphanKeys) == 0:
			mark.KeyedReconciled = true // saved only along with rows; the same answer until then
		}
	}
	// Nothing from the first turn that can still grow on is recorded (transcript.Turn.Open: a
	// running opencode subagent's newest, the running parent's own newest answer with a subagent
	// turn behind it, or the first subagent turn behind a prompt whose answer does not show yet).
	// What is added later sorts right before it (that answer) or after it, so the rows ahead of it
	// keep their numbers; a row recorded past it would be moved along and appended again, and the
	// late turn skipped. A settle takes everything.
	// The open turn itself stays in: it is what closes the row ahead of it, as a prompt or as the
	// other side's turn, and nothing can come between the two any more. An answer is not recorded
	// by that, because the group it is in is never closed.
	if open := slices.IndexFunc(turns, func(t transcript.Turn) bool { return t.Open }); open >= 0 && !includeTrailing {
		rows = foldCoveredTurnRows(turns[:open+1], false, covered)
	}
	if legacy := mark.PiLegacy; legacy != nil && legacy.Pending {
		rows = slices.DeleteFunc(rows, func(r usageTurnRow) bool {
			return r.Orphan && !usageTSAfter(r.TS, legacy.Through)
		})
	}
	fresh := unfoldedTurnRows(rows, mark)
	if len(fresh) == 0 {
		if assigned || len(covered) > 0 && mark.KeyedReconciled {
			st.Sessions[m.Name] = mark // the renumbering must not run again on a later pass
		}
		// Includes the case where the transcript shrank (archive restore, a manual edit,
		// a flip to a sibling jsonl). Never lower the watermark: lowering it counts the
		// same turns a second time.
		return 0, nil
	}
	groups := 0
	for _, r := range rows {
		if !r.Orphan {
			groups++
		}
	}
	if groups < mark.Groups && !migratesPositional {
		// Flipped to a shorter transcript. A count-only delta stopped here forever.
		log.Printf("usage: fold %s: transcript flipped from %d to %d logical turns (taking the delta by timestamp)",
			m.Name, mark.Groups, groups)
	}
	out := make([]usagex.Record, 0, len(fresh))
	for _, r := range fresh {
		recs := usageRecordsOf(m, r)
		if conv == "" && r.copied && !r.original {
			recs = dropRecordedCopies(recs, mark.Keyed)
		}
		if conv != "" && !r.Orphan {
			for k := range recs {
				recs[k].Key = fmt.Sprintf("%s%s#%d.%d", usageConvKeyPrefix(m, conv), r.TS, r.Idx, k)
			}
		}
		out = append(out, recs...)
	}
	out = dropGatewayCounted(m, out)
	// If the rows could not be written, do not advance the watermark. The same turns come
	// back as a delta on the next pass, so what was missed is always recovered once the
	// write works again (a partially written batch is dropped by the aggregation side's
	// (ref, idx) deduplication — usage_dedup.go). Advancing it means these turns never
	// appear as a delta again and never reach the ledger, since the ledger has no way to
	// pick up what was missed.
	if err := emit(out); err != nil {
		return 0, err
	}
	// The watermark only goes up (a flip to a shorter transcript must not lower it).
	next := usageFoldMark{
		Groups:     max(mark.Groups, groups),
		Uncapped:   true,
		LastTS:     mark.LastTS,
		LastIdx:    mark.LastIdx,
		OrphanKeys: mark.OrphanKeys,

		KeyedReconciled: mark.KeyedReconciled,
		PiLegacy:        mark.PiLegacy,
		Convs:           mark.Convs,
		Keyed:           mark.Keyed,
	}
	for _, r := range fresh {
		if r.Orphan {
			next.OrphanKeys = append(next.OrphanKeys, r.OrphanKey)
		} else {
			next.LastTS, next.LastIdx = laterUsageTS(next.LastTS, r.TS), r.LastIdx
		}
	}
	st.Sessions[m.Name] = next
	return len(out), nil
}

// seedStableUsageKeys accounts for calls the earlier Pi fold wrote with a
// positional index. Compare the charged fields, not a prefix of today's
// transcript, because replay can recover an older record in the middle.
func seedStableUsageKeys(m session.Meta, mark *usageFoldMark, turns []transcript.Turn, rows []usageTurnRow) bool {
	if mark.PiLegacy != nil ||
		!slices.ContainsFunc(turns, func(t transcript.Turn) bool { return t.UsageKey != "" }) {
		return false
	}
	type charge struct {
		ts, model, route, billing, connection string
		input, output, read, write            int
		cost                                  float64
	}
	signature := func(r usagex.Record) charge {
		return charge{r.TS, r.ModelRaw, r.Route, r.Billing, r.Connection,
			r.In, r.Out, r.CacheRead, r.CacheCreate, r.CostUSD}
	}
	seen := make(map[charge]int)
	ref := usageRefKey(m.Name)
	rolled := readUsageRollupState().Folded[ref]
	// The ledger append can survive a crash before the older watermark is saved.
	legacy := make(usageDedupIndex)
	rawCount := 0
	for _, day := range usagex.RawDays() {
		for _, r := range usagex.ReadDay(day) {
			if r.Feature != usagex.FeatureSession || r.Ref != m.Name || r.Kind != m.Kind ||
				r.Agent != "" || r.Key != "" || r.Idx <= 0 || !legacy.accept(r, usageRowTime(r, day)) {
				continue
			}
			seen[signature(r)]++
			rawCount++
		}
	}
	known := make(map[string]bool, len(mark.OrphanKeys))
	for _, key := range mark.OrphanKeys {
		known[key] = true
	}
	matched := 0
	for _, r := range rows {
		if !r.Orphan {
			continue
		}
		key := signature(usageRecordOf(m, r, ""))
		if seen[key] > 0 {
			if !known[r.OrphanKey] {
				mark.OrphanKeys = append(mark.OrphanKeys, r.OrphanKey)
				known[r.OrphanKey] = true
			}
			seen[key]--
			matched++
		}
	}
	raw := legacy[ref]
	pending := matched < max(mark.Groups, rolled.Idx, rawCount) || rolled.TS > raw.TS
	migration := &piUsageMigration{Pending: pending}
	if pending {
		migration.Through = laterUsageTS("", mark.LastTS)
		maxSecond := max(rolled.TS, raw.TS)
		if maxSecond > 0 {
			endOfSecond := time.Unix(maxSecond, int64(time.Second)-1).UTC().Format(time.RFC3339Nano)
			migration.Through = laterUsageTS(migration.Through, endOfSecond)
		}
		log.Printf("usage: fold %s: Pi positional usage needs reconciliation (matched %d, ledger watermark %d, through %q)",
			m.Name, matched, max(mark.Groups, rolled.Idx, rawCount), migration.Through)
	}
	mark.PiLegacy = migration
	mark.KeyedReconciled = true
	return true
}

// rebaseCappedMark renumbers a claude watermark written under the capped reader. That reader
// dropped the oldest turns of a long transcript, so its Groups counted from the first visible
// turn; the uncapped reader numbers from the true first turn, k higher where k turns were
// hidden. Compared as is, the k newest turns would sit past Groups and be folded a second
// time. The transcript line of the last folded turn (LastIdx, an absolute index for claude)
// says how many turns are already behind the watermark in the new numbering. The hidden head
// was never in the ledger and stays out of it: appending it now would carry Idx values that
// collide with rows already written.
func rebaseCappedMark(m session.Meta, mark usageFoldMark, rows []usageTurnRow) usageFoldMark {
	if _, ok := sessionx.AgentOf(m.Kind).(agents.LegacyCappedUsage); !ok || mark.Uncapped || mark.Groups == 0 || mark.LastIdx == 0 {
		return mark
	}
	behind := 0
	for _, r := range rows {
		if !r.Orphan && r.LastIdx <= mark.LastIdx {
			behind++
		}
	}
	mark.Groups = max(mark.Groups, behind)
	return mark
}

// usageRecordsOf is the ledger rows of one folded logical turn of the session's own transcript:
// one row, or one per billing segment when the turn crossed a proven billing boundary. The
// segments share Idx and Call, so the turn is still one call in the aggregation (the representative
// rule of aggregateUsageRows). The first keeps the turn's place in the (ref, idx) sequence; the
// others carry a key of their own, because that sequence would drop a second row at the same idx
// as a replay. The key includes the turn's time so a recycled session name does not collide.
func usageRecordsOf(m session.Meta, r usageTurnRow) []usagex.Record {
	if len(r.segs) < 2 {
		return []usagex.Record{usageRecordOf(m, r, "")}
	}
	out := make([]usagex.Record, 0, len(r.segs))
	for k, sg := range r.segs {
		seg := r
		seg.segs = nil
		seg.Route, seg.Billing, seg.Connection, seg.Tokens, seg.CostUSD = sg.Route, sg.Billing, sg.Connection, sg.Tokens, sg.CostUSD
		if sg.TS != "" {
			seg.TS = sg.TS
		}
		if sg.Model != "" {
			seg.Model = sg.Model
		}
		rec := usageRecordOf(m, seg, "")
		if k > 0 {
			rec.Call = out[0].Call
			rec.Key = fmt.Sprintf("%s:%s:seg:%s#%d.%d", m.Kind, m.Name, r.TS, r.Idx, k)
		} else {
			rec.Call = chatx.RandUUID()
		}
		out = append(out, rec)
	}
	return out
}

// usageRecordOf is the ledger record of one folded row. agent is "" for the session's own
// transcript, else the id of the subagent transcript it came from.
func usageRecordOf(m session.Meta, r usageTurnRow, agent string) usagex.Record {
	origin, originConv := session.OriginOf(m), m.OriginConv
	rec := usagex.Record{
		TS: r.TS, Call: chatx.RandUUID(), Feature: usagex.FeatureSession, Trigger: r.Trigger,
		Origin: origin, OriginConv: originConv, Kind: m.Kind,
		Route: r.Route, Billing: r.Billing, Connection: r.Connection,
		Ref: m.Name, Sidechain: r.Sidechain, Idx: r.Idx, Agent: agent,
		Key: orphanLedgerKey(m, r),
		In:  r.Tokens.In, Out: r.Tokens.Out,
		CacheRead: r.Tokens.CacheRead, CacheCreate: r.Tokens.CacheCreate,
		Spend:    usagex.Spend(r.Tokens.In, r.Tokens.CacheCreate, r.Tokens.Out),
		CostUSD:  r.CostUSD,
		OK:       true,
		Measured: MeasuredForKind(m.Kind),
	}
	if agent == "" && (!r.Orphan || rec.In+rec.CacheRead+rec.CacheCreate > 0) {
		// The row's input is one call's snapshot (replace, not sum; see foldTurnRows), so it
		// is that call's input size. A subagent row is a delta against what was written before,
		// which is not a size, so it stays unknown (priced at the base tier).
		rec.Ctx = r.Tokens.In + r.Tokens.CacheRead + r.Tokens.CacheCreate
	}
	if rec.TS == "" {
		rec.TS = time.Now().UTC().Format(time.RFC3339)
	}
	if !r.routeMixed && !r.connMixed {
		// A turn whose calls disagreed is not a gap: its cleared or split evidence stands.
		stampLaunch(m, &rec)
	}
	if r.Model != "" {
		// The model the transcript reported is the measured value. It is a raw id
		// including the version, so it is kept in model_raw as well.
		rec.Model, rec.ModelRaw, rec.ModelSrc = r.Model, r.Model, usagex.ModelReported
	} else {
		rec.Model, rec.ModelSrc = usagex.ModelFallback(m.Model)
	}
	return rec
}

// stampLaunch fills a session row's gaps from the session's launch record (ADR 0138 D11): every
// turn of a session carries the route it was launched on and the binding of its credential.
// Only gaps, and only where the record proves them:
//   - never for a kind whose calls resolve their own route and credential per call
//     (agents.PerCallRouter: opencode follows the model's provider, lcpp re-resolves its endpoint
//     on every call). A matching route id there does not prove the launch credential served the
//     call, so such a row keeps exactly what its call recorded;
//   - never for a turn whose calls disagreed (the caller skips it): cleared evidence is not a gap;
//   - never for a row stamped before the session's last route switch: the record names the route
//     after the switch;
//   - a row with a route of its own keeps it, and takes the record's binding only when the
//     routes agree.
//
// The routes filled this way have no provider of their own in the price lookup
// (usageRouteProviders; TestLaunchFillsNoPricedRoute), so no estimate moves.
func stampLaunch(m session.Meta, rec *usagex.Record) {
	l := m.LaunchRoute
	if l == nil || l.Route == "" || perCallRoutes(m.Kind) || !afterLastRouteSwitch(m, rec.TS) {
		return
	}
	switch rec.Route {
	case l.Route:
	case "":
		rec.Route = l.Route
	default:
		return
	}
	if rec.Connection == "" {
		rec.Connection = l.Binding
	}
}

// afterLastRouteSwitch reports whether a row stamped at ts ran after the session's last route
// switch (always, with none). An unreadable time is not proof.
func afterLastRouteSwitch(m session.Meta, ts string) bool {
	if len(m.RouteSwitches) == 0 {
		return true
	}
	at, err := time.Parse(time.RFC3339Nano, m.RouteSwitches[len(m.RouteSwitches)-1].At)
	if err != nil {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	return err == nil && !t.Before(at)
}

// perCallRoutes reports a kind whose calls may run on routes other than its launch route.
func perCallRoutes(kind string) bool {
	a, ok := sessionx.RegisteredAgent(kind)
	if !ok {
		return true // unknown: never fill
	}
	_, per := a.(agents.PerCallRouter)
	return per
}

// orphanLedgerKey is a cost-only row's ledger Key ("" for a logical turn). The session name is
// part of it so the stand-in key of a message without an id cannot meet another session's.
func orphanLedgerKey(m session.Meta, r usageTurnRow) string {
	if !r.Orphan {
		return ""
	}
	return m.Kind + ":" + m.Name + ":" + r.OrphanKey
}

// rebaseKeyedMark renumbers a watermark for a reading that shows turns where keyed rows were
// recorded (dropKeyedCosts). The restored turns take numbers ahead of the turns already recorded,
// which would then sit past Groups and be appended again. So Groups is moved up to the newest
// numbered turn that is no newer than LastTS. A restored subagent turn that old is left out with
// them: what the earlier reading recorded cannot be told apart from it, and missing a cost is the
// lesser error than recording one twice. A mark with no numbered turn has nothing to move.
func rebaseKeyedMark(mark usageFoldMark, rows []usageTurnRow) usageFoldMark {
	if mark.Groups == 0 || mark.LastTS == "" {
		return mark
	}
	for _, r := range rows {
		if !r.Orphan && !(r.covered && !r.uncovered) && r.TS != "" && !usageTSAfter(r.TS, mark.LastTS) {
			mark.Groups = max(mark.Groups, r.Idx)
		}
	}
	return mark
}

// unfoldedTurnRows returns the logical turns not yet folded. Deciding by both the count
// and the timestamp is the whole point here (see usageFoldMark):
//
//   - Normal case, the transcript grew by appending: everything whose sequence number is
//     past the watermark, i.e. the trailing delta.
//   - The transcript was swapped: even where sequence numbers overlap, a turn with a
//     timestamp newer than the watermark has not been counted yet, so it is taken. A turn
//     with an older timestamp is not, so another conversation's rerun is not counted.
//     Anything taken twice by mistake is absorbed by the aggregation side's (ref, idx)
//     deduplication.
//
// An Orphan row is taken by its key alone, so a session that moved to another conversation
// (a new conversation, a relaunch that could not resume) still folds the new ones.
//
// A logical turn made only of calls a keyed row already recorded is not taken (dropKeyedCosts).
func unfoldedTurnRows(rows []usageTurnRow, mark usageFoldMark) []usageTurnRow {
	var out []usageTurnRow
	foldedKeys := make(map[string]struct{}, len(mark.OrphanKeys))
	for _, key := range mark.OrphanKeys {
		foldedKeys[key] = struct{}{}
	}
	for _, r := range rows {
		if r.Orphan {
			if _, seen := foldedKeys[r.OrphanKey]; !seen {
				out = append(out, r)
				foldedKeys[r.OrphanKey] = struct{}{}
			}
			continue
		}
		if r.covered && !r.uncovered {
			continue
		}
		if r.Idx > mark.Groups || usageTSAfter(r.TS, mark.LastTS) {
			out = append(out, r)
		}
	}
	return out
}

// usageTSAfter reports whether a is after b. An unparseable timestamp answers "not after":
// treating what cannot be decided as newer piles the same turn up on every transcript read.
func usageTSAfter(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ta, err := time.Parse(time.RFC3339, a)
	if err != nil {
		return false
	}
	tb, err := time.Parse(time.RFC3339, b)
	if err != nil {
		return false
	}
	return ta.After(tb)
}

// laterUsageTS returns the newer of the two timestamps, so the watermark never rewinds.
func laterUsageTS(cur, next string) string {
	if usageTSAfter(next, cur) || cur == "" {
		return next
	}
	return cur
}

// commitSessionUsageFold closes one session's read state -> append rows -> write watermark
// inside a single critical section. Two reasons not to make the whole pass one transaction:
//
//  1. It shrinks the double-counting window to one session. A crash after the rows are
//     appended but before the watermark is written re-appends them on the next pass (the
//     rows and the watermark are separate files and cannot be written atomically). Writing
//     every session's watermark once at the end of the pass meant a crash anywhere in the
//     ~20s pass could duplicate every session folded so far. The window cannot be removed,
//     so the remaining one session's worth is dropped by the aggregation side's (ref, idx)
//     deduplication (usage_dedup.go).
//  2. It never holds the lock for long (see the usageFoldMu note above).
func commitSessionUsageFold(m session.Meta, includeTrailing bool) (int, error) {
	return commitSessionUsageFoldMode(m, includeTrailing, false)
}

func commitSessionUsageFoldMode(m session.Meta, includeTrailing, force bool) (int, error) {
	usageFoldMu.Lock()
	defer usageFoldMu.Unlock()
	st, lease := loadUsageFoldStateLocked()
	n, dirty, err := foldSessionUsageMode(m, st, includeTrailing, force)
	if !dirty {
		if err == nil {
			releaseUsageFoldStateLocked(st, lease)
		}
		return 0, err // st untouched, so there is nothing to rewrite
	}
	if werr := persistUsageFoldStateLocked(st); werr != nil {
		// The rows are already on disk. Silently reporting success here means nobody
		// notices when the next pass appends the same turns again.
		return n, werr
	}
	return n, err // a subagent failure after progress: what was folded is recorded
}

// foldAllSessionUsage folds every session's delta. The first run starts from watermark 0,
// so past session consumption is picked up retroactively and no dedicated backfill path is
// needed. Archived sessions are included: their transcripts are still there and the
// consumption really happened.
func foldAllSessionUsage() int { return foldAllSessions(false) }

func foldAllSessions(force bool) int {
	if !usagex.Enabled() {
		return 0
	}
	defer func() {
		usageFoldMu.Lock()
		dropUsageStateCache()
		usageFoldMu.Unlock()
	}()
	replayPendingUsage()
	n := 0
	for _, m := range session.ListMetas() {
		// Keep folding the rest when one session fails: one broken transcript stopping
		// measurement for the whole fleet is worse. What is missed is never dropped
		// silently, it always goes to the log.
		c, err := commitSessionUsageFoldMode(m, false, force)
		if err != nil {
			log.Printf("usage: fold %s: %v", m.Name, err)
		}
		n += c
	}
	return n
}

// MaybeFoldSessionUsage is the fold-on-read: it runs only when usage is read, at most once
// every 60 seconds.
func MaybeFoldSessionUsage() { startFoldSessionUsage(false) }

// startFoldSessionUsage starts the fold-on-read.
//
// Re-reading every session's transcript measurably takes over ten seconds (~20s for 158
// sessions). The caller (GET /sessions/usage) is already reading the same transcripts and
// is heavy, so the fold runs asynchronously and adds no response latency. The throttle and
// the running flag keep it from starting twice.
//
// force=true skips the 60 second throttle, and only when the user explicitly pressed
// refresh: pressing again right after must not be a no-op, so a turn that finished before
// the press always reaches the ledger in that one run.
//
// The return value declares that a fold is running as of this read, i.e. the value the
// caller is about to read may not include the most recent turns yet. It is the only clue
// that keeps the cost of going asynchronous from being pushed silently onto the user (who
// would otherwise press refresh repeatedly until it is current), so always put it in the
// response (folding in usage_series.go).
func startFoldSessionUsage(force bool) bool {
	if !usagex.Enabled() {
		return false
	}
	// Do not use usageFoldMu to test whether a fold is running. Doing so makes a call that
	// only asks "is it running?" wait for the fold itself to release the lock, which undoes
	// going asynchronous: the Console's usage view fires three /usage/series calls from one
	// screen, and the second and third waited in full.
	if usageFoldRunning.Load() {
		return true
	}
	usageFoldGate.Lock()
	skip := !force && !usageFoldedAt.IsZero() && time.Since(usageFoldedAt) < usageFoldPeriod
	if !skip {
		// Only the caller that wins the CAS runs: another call can have started in the
		// gap between the Load above and here.
		skip = !usageFoldRunning.CompareAndSwap(false, true)
	}
	if !skip {
		usageFoldedAt = time.Now()
	}
	usageFoldGate.Unlock()
	if skip {
		// Skipped by the throttle means nothing is running; losing the CAS means another
		// call is running.
		return usageFoldRunning.Load()
	}
	go func() {
		defer usageFoldRunning.Store(false)
		foldAllSessions(force)
	}()
	return true
}

// FinalizeSessionUsage is the settle (fold-on-delete) called just before the transcript
// disappears. It folds the open trailing turn too: the transcript will not grow any more,
// so there is no double-counting risk. Without it the last turn never reaches the ledger.
func FinalizeSessionUsage(m session.Meta) {
	if !usagex.Enabled() {
		return
	}
	usageFoldMu.Lock()
	defer usageFoldMu.Unlock()
	st, _ := loadUsageFoldStateLocked()
	if _, _, err := foldSessionUsageLocked(m, st, true); err != nil {
		log.Printf("usage: finalize %s: %v", m.Name, err)
	}
	// The ledger has the ref baked in already, so a deleted session's watermark is not
	// kept: keeping it grows state.json monotonically with sessions that no longer exist.
	// One that followed conversations is kept: an archived session is still swept, and reading it
	// from zero would record the keyed rows again, which the (ref, idx) high-water does not drop.
	if len(st.Sessions[m.Name].Convs) == 0 {
		delete(st.Sessions, m.Name)
	}
	maps.DeleteFunc(usageRegistered, func(key string, _ usageConvMark) bool {
		return strings.HasPrefix(key, usageRegisteredKey(m))
	})
	for k := range st.Subagents {
		if strings.HasPrefix(k, m.Name+"\x00") {
			delete(st.Subagents, k)
		}
	}
	if err := persistUsageFoldStateLocked(st); err != nil {
		log.Printf("usage: finalize %s: watermark: %v", m.Name, err)
	}
}
