package sessionx

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudruns"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

// Structured transcript for the Console chat view. Where /output (session_io.go)
// flattens a claude session's assistant text for the MCP drive poll, /messages keeps
// turn boundaries and adds what a readable chat needs: the user's own prompts, each
// turn's timestamp, and — as ordered "parts" — the tool_use activity interleaved
// with the assistant's text, so the Console can faintly show what claude was doing
// (Read/Bash/Edit …) between paragraphs. Both read the same jsonl (cursor = line #).
//
// The shared turn/part model itself lives in internal/transcript (docs/log/23 P1-W5),
// so the claude/codex/opencode parsers are compiler-bound to one output vocabulary.
// The claude jsonl parsing (CollectTurns/CollectTasks and the rest) lives in
// internal/agents/claude (docs/log/23 remaining item 1 Wave F); what stays here are the HTTP
// handlers that do the windowing, the paging and the internal/status pending composition.

// forkPreviewCursor is an out-of-range line cursor handed out while a fork previews its
// source transcript, so the first poll that reads the fork's own (shorter) jsonl trips
// the reset branch and swaps cleanly. Far above any real transcript length.
const forkPreviewCursor = 1 << 30

// jsonlMtime duplicates the helper of the same name in internal/agents/claude. The stat is
// tiny, so the duplication is accepted rather than shared — the generic /messages path uses it
// whatever the agent kind is.
func jsonlMtime(p string) time.Time {
	fi, err := os.Stat(p)
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

// HandleSessionMessages (GET /sessions/{name}/messages?since=<cursor>) returns the
// turns appended since the cursor, plus a new cursor and the live status. claude
// only (its jsonl transcript). cursor is a line index into that transcript.
func HandleSessionMessages(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	meta, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	alive := SessionAlive(meta)
	// heal=true: self-correct a stale waiting/working cache when the pane is back at
	// the ready prompt (rejected permission, abandoned question, killed+resumed).
	state := DriveState(meta, alive, true)
	if !AgentOf(meta.Kind).Caps().CanTranscript {
		httpx.WriteErr(w, http.StatusBadRequest, "unsupported_kind", "messages are available for transcript-capable sessions only")
		return
	}
	// Non-claude transcript agents (codex now, opencode later) don't have claude's
	// <sid>.jsonl; they normalize their native store into transcript.Turns via transcript(),
	// and the generic windower pages over those. claude keeps its own line-cursor path
	// below (battle-tested reset/stub/compaction handling — left untouched).
	if !transcriptTraitsOf(meta.Kind).ownMessagesPath {
		handleGenericMessages(w, r, meta, alive, state)
		return
	}
	since := 0
	if v := r.URL.Query().Get("since"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			since = n
		}
	}
	sid := session.UUID(meta.Dir, name)
	// What the session said before a reset (/clear) stands above what it says now, in one numbering.
	// Whole-transcript figures below are of the current conversation.
	claude.SaveUnsaved(sid)
	lines, jpath, jmatched, hist := claude.ReadHistory(sid, true)
	// A just-forked session's OWN jsonl isn't materialized until claude finishes copying
	// the source conversation (buildProgram runs --fork-session on first launch).
	// Until then, show the source's history (identical up to the fork point) instead of an
	// empty chat. Served as a reset with an out-of-range cursor, so the first poll that
	// sees the fork's own jsonl trips the `since > len(lines)` reset below and swaps to it.
	forkPreview := false
	// A fork that was reset has its own conversations, empty as the current one may be.
	if meta.ForkFrom != "" && !claude.HasConversation(lines) && !claude.HasReset(sid) {
		if srcLines, srcPath, srcMatched := claude.TranscriptPoll(meta.ForkFrom); claude.HasConversation(srcLines) {
			lines, jpath, jmatched = srcLines, srcPath, srcMatched
			forkPreview = true
			hist = claude.History{Lines: srcLines}
		}
	}
	current := lines
	lines = hist.Lines
	// Resolve which window [lo,hi) of lines to return and how the client treats it. cursor
	// is normally the new line count; firstLine (>=0) marks a windowed read whose oldest
	// line the client needs, to page further back. See docs/decisions/0009.
	reset := false
	cursor := len(lines)
	lo, hi := since, len(lines)
	firstLine := -1
	agg := claude.ReadAggregates(jpath, current)
	rewound := hist.Rewound(agg.Rewound, nil)
	// resume: the client appends these turns to the ones it holds and comes back from the cursor.
	// Every other window is one the client pages back from, or takes whole.
	resume := false
	switch {
	case forkPreview && since == forkPreviewCursor:
		// The client's cursor is already parked at the sentinel, i.e. it holds the
		// preview from a prior tick — don't re-send the whole source every poll
		// (status/pending below still refresh). The first poll that sees the fork's
		// own jsonl leaves preview mode and trips the reset case below.
		lo, hi = 0, 0
		cursor = forkPreviewCursor
	case forkPreview:
		// First preview send: the whole source history (content is treated as stable);
		// park the cursor past any real line count so the next non-preview poll resets
		// onto the fork.
		lo, hi = 0, len(lines)
		reset = true
		cursor = forkPreviewCursor
	case len(current) == 0 && alive && since > hist.Base:
		// A live session read as empty — almost always transient: a stub was briefly
		// the newest file, or the log was mid-write during a workflow's heavy
		// concurrent writes. Do NOT blank the chat: hold the client's cursor and turns
		// and send nothing this tick (it recovers on the next read).
		lo, hi = len(lines), len(lines)
		cursor = since
	case since > len(lines):
		// The live log is genuinely shorter than the cursor (compaction / a replaced
		// file). Tell the client to reload from scratch — but hand it a TAIL window,
		// not the whole file (a compacted transcript can still be ~1MiB); firstLine
		// lets it page older history in on scroll, same as the initial open.
		hi = len(lines)
		lo = max(0, hi-clampWindowLimit(r.URL.Query().Get("limit")))
		firstLine = lo
		reset = true
	case since > 0 && r.URL.Query().Get("before") == "" && claude.RewoundSince(rewound, since):
		// A prompt the client already shows was just found rewound: claude took it back on a
		// stop and the prompt written since replaced it. An increment can only append, so the
		// client reloads a tail window, which leaves the dead prompt out.
		hi = len(lines)
		lo = max(0, hi-clampWindowLimit(r.URL.Query().Get("limit")))
		firstLine = lo
		reset = true
	default:
		// Windowed reads (P1): an initial tail window, or a backward page. With neither,
		// this is a live increment (since>0) or a legacy full load (since=0) — both are
		// [since, len), so old clients that send no window params are unchanged.
		limit := clampWindowLimit(r.URL.Query().Get("limit"))
		if bs := r.URL.Query().Get("before"); bs != "" {
			if b, err := strconv.Atoi(bs); err == nil && b > 0 {
				hi = min(b, len(lines))
				lo = max(0, hi-limit)
				firstLine = lo
			}
		} else if r.URL.Query().Get("tail") != "" && since == 0 {
			lo = max(0, len(lines)-limit)
			firstLine = lo
		} else {
			resume = since > 0
		}
	}
	if firstLine >= 0 {
		lo = hist.Widen(lo)
		firstLine = lo
	}
	loaded := hist.Load(lo, hi)
	rewound = hist.Rewound(agg.Rewound, loaded)
	// A load with no window parameters and a fork preview keep the newest turns and page nothing back,
	// so the collector may stop at the text budget instead of parsing the whole file into turns. Every
	// other read needs the turns it leaves out, to say where to read on.
	collect := claude.CollectTurnsHiding
	if !resume && firstLine < 0 {
		collect = claude.CollectTurnsHidingNewest
	}
	turns := collect(lines, lo, hi, rewound)
	hist.StripForkAnchors(turns)
	notesUnderDividers(name, turns)
	// A page of older history, or a fork's preview of its source: the client never asks for these
	// lines again, so nothing can be held back from them for a later poll.
	neverReread := forkPreview || r.URL.Query().Get("before") != ""
	resolveUserFiles(turns)       // SendUserFile paths → browse-root-relative, per each turn's cwd
	tagInjectedTurns(name, turns) // Source=operator/discord/… on injected user turns (docs/log/30 ②, docs/log/37 P2a)
	mt := jsonlMtime(jpath)       // hoisted: also feeds the title-suggestion idle check below
	if uiprefs.AutoTitleSuggest() && meta.Title == "" && meta.SuggestedTitle == "" &&
		!meta.SuggestedTitleDismissed && time.Since(mt) >= titleIdleThreshold && titleGenReady(name, len(current)) {
		// Full-transcript parse — expensive, so only reached once the cheap field/idle/backoff
		// checks above pass; without the idle one, every poll of a working session without a title
		// parsed all of it for nothing. Once Title/SuggestedTitle/Dismissed settle, this line never
		// runs again for this session (see docs/decisions/0009 on why the windowed
		// `turns` above can't be reused here: it's an incremental slice after the first poll).
		maybeSuggestTitle(name, claude.CollectTurns(current, 0, len(current)), time.Since(mt), len(current))
	}
	// Whole-transcript answers for AskUserQuestion/ExitPlanMode/Agent, keyed by tool_use
	// id. claude writes an interaction tool_use at ASK time; its answer can land in a later
	// poll whose window no longer re-emits that turn, so the windowed `turns` above may
	// carry it unanswered. The Console patches the answer onto the already-held turn by qid.
	answers := agg.Answers
	if len(loaded) > 0 {
		answers = maps.Clone(answers)
		if answers == nil {
			answers = map[string]claude.InteractionAnswer{}
		}
		for _, seg := range loaded {
			maps.Copy(answers, claude.ReadAggregates(seg.Path, seg.Lines).Answers)
		}
	}
	// Pending question/plan/permission — built aside (not straight into resp) because the
	// de-duplication below needs to know what was surfaced, and may withdraw it.
	pending := map[string]any{}
	if alive {
		sweepAnsweredPermission(sid, name, func() [][]byte { return current })
	}
	permTok := permissionToken(sid) // taken before the payload is read (surfacePermissionPrompt)
	hookPlan := surfacePendingPayloads(pending, sid, state, agg.Settled)
	if alive {
		surfacePermissionPrompt(pending, sid, permTok)
	}
	// What was on screen when the session was folded away (docs/log/75). Included only when
	// nothing is pending.
	surfaceCarried(pending, sid)
	// A plan call recorded with no plan text gets it from its result, wherever in the file that is,
	// and holds the cursor short of its line until it has one.
	// The hold needs a live session and a poll whose cursor is a line number the client comes back
	// with: not a fork preview (its cursor is a sentinel) and not a backward page.
	// The hook's text stands in for a missing body only on lines never read again. A stopped session
	// has no process left to write a result, and a block filled there would be stripped for the
	// pending card while the turns after it stayed, so a later read would append it out of order.
	var fill claude.HookPlan
	if neverReread {
		fill = hookPlan
	}
	turns, planHold := claude.SettleBodilessPlans(turns, lines, hi, alive && !neverReread, fill)
	// The response budget, applied to the turns as they will be sent. A resumed read keeps the
	// oldest and leaves the cursor at the first turn it could not send, for the next poll. Any other
	// keeps the newest and moves firstLine up, so what it left out is paged in like older history.
	keep := fitTurns(turns, resume, turnWireBudget)
	waiting := resume && keep < len(turns) // turns wait behind a resumed read's cursor
	if !resume && keep < len(turns) {
		turns = turns[len(turns)-keep:]
		if firstLine >= 0 {
			firstLine = turns[0].Idx
		}
	}
	// The pending question/plan above is ALSO in the transcript already (ask-time tool_use),
	// so the same card would render twice. Drop the duplicate and hold the cursor short of
	// its line, so it comes back — decided — once it resolves.
	// While turns wait, nothing is taken out: the cursor will not stay short of a line, so a part
	// stripped here would never come again. The whole window is still what says a payload is stale.
	turns, hold := hidePendingInteraction(turns, pending, hookPlan.Call, answers, neverReread || waiting)
	if planHold >= 0 && (hold < 0 || planHold < hold) {
		hold = planHold
	}
	if waiting {
		cursor = turns[keep].Idx
		turns = turns[:keep]
	}
	// A generate_image call whose result has not landed yet holds the cursor too (ADR 0069).
	// Same reason as a pending interaction: claude writes the tool_use line now and the
	// tool_result ~30 s later on a line that is not a turn of its own, so without the hold the
	// window moves past the call and the card never appears at all.
	//
	// Only when the window reaches the newest line. On a BACKWARD page the result is simply
	// outside the window rather than unwritten, and rewinding the client's cursor to a line it
	// read long ago would re-send the whole tail behind it.
	if hi == len(lines) {
		if gen := claude.PendingGeneratedImageLine(turns); gen >= 0 && (hold < 0 || gen < hold) {
			hold = gen
		}
	}
	// forkPreview's cursor is not a line number but the sentinel that makes the next poll swap
	// onto the fork's own jsonl. Turning it into a line number breaks the swap itself, so that
	// one case is left alone.
	//
	// A generate_image hold at or before since while turns wait would hand out the same page forever,
	// so it gives way: a call still running has nothing like a response's worth of turns after it.
	if !forkPreview && hold >= 0 && hold < cursor && !(waiting && hold <= since) {
		cursor = hold
	}
	resp := map[string]any{
		"name": name, "messages": turns, "cursor": cursor,
		"status": state, "alive": alive, "reset": reset,
		// Diagnostics: which jsonl we're reading, how long it is, when it last changed,
		// and how many <sid>.jsonl matched (>1 means siblings exist — the newest wins).
		// Lets us confirm from real data whether the file is found and growing, vs a
		// message merely queued in the TUI (uncommitted).
		"jsonlPath": jpath, "jsonlLines": len(current),
		"jsonlMtime": mt.Format(time.RFC3339), "jsonlMatches": len(jmatched),
	}
	if meta.SuggestedTitle != "" && !meta.SuggestedTitleDismissed {
		resp["suggestedTitle"] = meta.SuggestedTitle
	}
	if firstLine >= 0 {
		// Windowed response: tell the client the oldest line it now holds and whether
		// there's more history above it to page in (?before=<firstLine>).
		resp["firstLine"] = firstLine
		resp["hasMore"] = firstLine > 0
	}
	// When the Agent put a deleted log back from its backup (one stamp per restore), so the
	// mirror can leave a note at that point of the conversation. See status/restore_notes.go.
	if at := status.ReadRestoreNotes(sid); len(at) > 0 {
		resp["transcriptRestoredAt"] = at
	}
	for k, v := range pending { // pendingQuestions / pendingText / pendingPlan / pendingPermission
		resp[k] = v
	}
	// Current mode label (Plan / Bypass / Default / …), only while alive — read from the
	// status line so it reflects a terminal-side Shift+Tab too. The jsonl mode is a stale
	// per-prompt snapshot with a different vocabulary, so it's not used as a fallback.
	if alive {
		if m := PaneMode(session.KindClaude, session.TmuxName(name)); m != "" {
			resp["mode"] = m
		}
	}
	// Current ToDo list (reconstructed from Task tool calls) so the chat can show progress.
	tasks := agg.Tasks
	// Files this session edited (docs/log/68). Whole-transcript like the ToDo list above —
	// the turns sent alongside are a window, so anything derived from them would
	// undercount. jsonl lines are immutable once written, so all of them are foldable.
	var head []byte
	if len(current) > 0 {
		head = current[0]
	}
	files := sessionFileTouches(name, meta.Dir, jpath, fileAggHead(head), len(current), len(current),
		func(from, to int) []transcript.FileEdit { return claude.CollectFileEdits(current[:to], from) },
	)
	// answers / tasks / files are the three WHOLE-TRANSCRIPT aggregates: recomputed on every poll,
	// identical on nearly all of them, and the bulk of what a poll carries (measured on real
	// transcripts: 21-53 file rows = 5.3-13.3 KiB raw, 0.9-2.6 KiB gzipped). While a turn runs the
	// rest of the body moves each tick, so the Control Plane's conditional GET (etag.go) cannot
	// help — the client instead sends the digest it already holds and an unchanged one is answered
	// with aggSame and none of the three. Written out here rather than from the helper so the wire
	// map still sees every key this route can emit (testdata/wiremap.golden).
	resp["aggSig"] = aggDigest(answers, tasks, files)
	if aggHeldIsCurrent(r, reset, resp["aggSig"].(string)) {
		resp["aggSame"] = true
	} else {
		if len(answers) > 0 {
			resp["answers"] = answers
		}
		if len(tasks) > 0 {
			resp["tasks"] = tasks
		}
		if len(files) > 0 {
			resp["files"] = files
		}
	}
	// Prompts queued into the running turn (typed mid-run, not yet injected) so the
	// mirror can badge them as queued like the terminal does. The queue only exists
	// while a turn runs, so gate on working — this also hides stale leftovers from a
	// run that died with items still queued.
	if alive && state == "working" {
		if len(agg.Queued) > 0 {
			resp["queuedPrompts"] = agg.Queued
		}
	}
	// The reply claude is still writing (#1250): what the MessageDisplay hook has flushed and
	// the transcript does not show yet. See session_livetext.go.
	if wantsLiveReply(r, alive, state) {
		if txt := liveReplyText(sid, current, time.Now(), state == "working"); txt != "" {
			resp["liveText"] = txt
		}
	}
	// Surface terminal-only states (startup resume menu / auto-compaction) the chat
	// can't otherwise see, so the Console can prompt the user or show a compacting badge.
	if alive {
		if ts, prog := sessionTerminalState(name); ts != "" {
			resp["terminalState"] = ts
			if prog != nil {
				resp["compactProgress"] = prog
			}
		}
		// Idle by hook but background work may still be running; surface it so the chat
		// header can say "waiting for input, background work running" (BackgroundWork also
		// names WHAT is running, so the header can say "subagent running" instead). Only
		// computed when not already working (the chip prefers "in progress" then), keeping the
		// scans off the hot path during turns.
		if state == "idle" || state == "" {
			busy, reason := claude.BackgroundWork(name, sid)
			resp["backgroundBusy"] = busy
			resp["backgroundBusyReason"] = reason
			// Which shells, so the mirror can show their age and stop one (#3279).
			if busy {
				if shells := claude.BackgroundShells(name); len(shells) > 0 {
					resp["backgroundShells"] = shells
				}
			}
		}
	}
	// Peer messages queued behind the user's answer (#1031): the mirror says they will follow
	// and lets the member drop one.
	if pp := pendingPeersWire(name); len(pp) > 0 {
		resp["pendingPeers"] = pp
	}
	// af-aws-exec / af-gcloud-exec runs that reported this session (ADR 0126): the Console draws
	// each under the tool call it matches, or between the turns when none does.
	if runs := cloudruns.ForSession(name); len(runs) > 0 {
		resp["cloudRuns"] = runs
	}
	// Live watches (#3947), working or idle: one in-memory engine read, no provider call.
	if ws := watchRowsWire(name); len(ws) > 0 {
		resp["watches"] = ws
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

// genericMessageWindow pages by turn count for readers whose published turns
// stay at the same offsets. The Console treats these cursors opaquely.
func genericMessageWindow(all []transcript.Turn, query url.Values, alive bool) (turns []transcript.Turn, cursor, firstLine int, reset, hasMore bool) {
	total := len(all)
	since := 0
	if v := query.Get("since"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			since = n
		}
	}

	cursor = total
	lo, hi := since, total
	firstLine = -1
	switch {
	case total == 0 && alive && since > 0:
		// Live but momentarily read empty (store mid-write / not yet materialized): hold
		// the client's cursor and turns rather than blanking the chat.
		lo, hi = 0, 0
		cursor = since
	case since > total:
		// The transcript shrank below the cursor (a resumed/replaced session): tell the
		// client to reload — with a tail window (not the whole conversation), like the
		// claude path; firstLine lets it page older history in on scroll.
		hi = total
		lo = max(0, hi-clampWindowLimit(query.Get("limit")))
		firstLine = lo
		reset = true
	default:
		limit := clampWindowLimit(query.Get("limit"))
		if bs := query.Get("before"); bs != "" {
			if b, err := strconv.Atoi(bs); err == nil && b > 0 {
				hi = min(b, total)
				lo = max(0, hi-limit)
				firstLine = lo
			}
		} else if query.Get("tail") != "" && since == 0 {
			lo = max(0, total-limit)
			firstLine = lo
		}
	}
	if lo < 0 {
		lo = 0
	}
	if hi > total {
		hi = total
	}
	turns = []transcript.Turn{}
	if lo < hi {
		turns = all[lo:hi]
		// The same budget as claude's /messages: a resumed read keeps the oldest and the cursor
		// (a turn count) stops there, any other keeps the newest and firstLine moves up to it.
		if since > 0 && firstLine < 0 {
			if n := fitTurns(turns, true, turnWireBudget); n < len(turns) {
				turns = turns[:n]
				cursor = lo + n
			}
		} else {
			turns = capTurnsNewest(turns)
			if firstLine >= 0 {
				firstLine = hi - len(turns)
			}
		}
	}
	// OpenCode (and other store-backed agents) can add parts to an existing
	// assistant message: reasoning/tool parts arrive before the final text, but
	// the message count — our cursor — does not change. Re-send the mutable tail
	// when the client is already caught up so it can replace its prior version.
	// Without this, a pane that stays open keeps the reasoning trace forever and
	// only sees the final answer after reopening (which starts again at since=0).
	if update := genericMutableTail(all, since); update != nil {
		turns = update
	}
	return turns, cursor, firstLine, reset, firstLine > 0
}

// lateAnswers is the answers of the questions that carry an id, by that id.
func lateAnswers(turns []transcript.Turn) map[string]claude.InteractionAnswer {
	out := map[string]claude.InteractionAnswer{}
	for _, t := range turns {
		for _, p := range t.Parts {
			if p.Kind == "question" && p.QID != "" && p.Answer != "" {
				out[p.QID] = claude.InteractionAnswer{Text: p.Answer, Declined: p.Declined}
			}
		}
	}
	return out
}

// openQuestionTurnRuns reports that the turn of a session with an OpenQuestion is still running.
func openQuestionTurnRuns(m session.Meta) bool {
	t := terminalTraits(m.Kind)
	if id, _ := openQuestion(m); id == "" || status.LiveState(session.UUID(m.Dir, m.Name)) != "working" {
		return false
	}
	return t.MissedTurnEnd == nil || !t.MissedTurnEnd(m)
}

// numberingTag tags a cursor with TranscriptData.Numbering: one of another numbering is answered with
// a reload. Below 2^53 with it, so that the Console keeps it exact.
const numberingTag = 1 << 40

// handleGenericMessages windows the normalized transcript of a non-Claude agent.
func handleGenericMessages(w http.ResponseWriter, r *http.Request, meta session.Meta, alive bool, state string) {
	td, _ := AgentOf(meta.Kind).Transcript(meta)
	path := td.Path
	if uiprefs.AutoTitleSuggest() && meta.Title == "" && meta.SuggestedTitle == "" &&
		!meta.SuggestedTitleDismissed && titleGenReady(meta.Name, len(td.Turns)) {
		maybeSuggestTitle(meta.Name, td.Turns, time.Since(jsonlMtime(path)), len(td.Turns))
	}
	// What was said before a reset stands above what is said now. The figures of the whole
	// transcript below are of the current conversation, the last `current` turns.
	current := len(td.Turns)
	if p, ok := AgentOf(meta.Kind).(agents.PastConversations); ok {
		td = p.WithPast(meta, td)
	}
	all := td.Turns
	total := len(all)

	query := r.URL.Query()
	if since, _ := strconv.Atoi(query.Get("since")); since > 0 {
		pos := since % numberingTag
		if since/numberingTag != td.Numbering {
			pos = numberingTag // past the end of any transcript
		}
		query.Set("since", strconv.Itoa(pos))
	}
	window := genericMessageWindow
	if td.StepIndexed {
		window = stepIndexedMessageWindow
	} else if td.MissingPrefix {
		// Keep incremental reads cheap while a parent is unavailable. Once
		// it returns, the tagged cursor exceeds the total and resets the
		// window instead of skipping the first page of inherited messages.
		if since, _ := strconv.Atoi(query.Get("since")); since >= forkPreviewCursor {
			query.Set("since", strconv.Itoa(since-forkPreviewCursor))
		}
	}
	turns, cursor, firstLine, reset, hasMore := window(all, query, alive)
	if td.MissingPrefix && !td.StepIndexed && cursor > 0 {
		cursor += forkPreviewCursor
	}
	if cursor > 0 {
		cursor += td.Numbering * numberingTag
	}
	// userfile parts exist here too (codex imagegen's generated file) — map their
	// paths browse-root-relative so the Console's shared-files panel can open them.
	notesUnderDividers(meta.Name, turns)
	resolveUserFiles(turns)
	tagInjectedTurns(meta.Name, turns) // Source=operator/discord/… on injected user turns (docs/log/30 ②, docs/log/37 P2a)
	resp := map[string]any{
		"name": meta.Name, "messages": turns, "cursor": cursor,
		"status": state, "alive": alive, "reset": reset,
		"jsonlPath": path, "jsonlLines": total,
		"jsonlMtime": jsonlMtime(path).Format(time.RFC3339), "jsonlMatches": 1,
	}
	if meta.SuggestedTitle != "" && !meta.SuggestedTitleDismissed {
		resp["suggestedTitle"] = meta.SuggestedTitle
	}
	if firstLine >= 0 {
		resp["firstLine"] = firstLine
		resp["hasMore"] = hasMore
	}
	if td.StepIndexed {
		resp["stepIndexed"] = true
	}
	if td.MissingPrefix {
		resp["missingPrefix"] = true
	}
	// Current ToDo list (opencode todo table / codex update_plan), so the chat shows the
	// same progress checklist claude gets. Whole-transcript (not windowed), like claude's.
	if len(td.Tasks) > 0 {
		resp["tasks"] = td.Tasks
	}
	// A question that does not hold its turn is answered after its turn was delivered, and the
	// cursor is past it: the Console patches the answer in by the question's id.
	answers := lateAnswers(all)
	if len(answers) > 0 {
		resp["answers"] = answers
	}
	// Files this session edited (docs/log/68), from the same whole parse. The LAST turn is
	// held back from the fold: these agents keep appending parts to an already-counted
	// message (genericMutableTail above), so folding it into the cache would double-count
	// its edits — it is re-folded into a copy on every poll instead.
	if current > 0 {
		all, total := all[total-current:], current
		head := all[0].TS + "|" + all[0].AnchorID + "|" + strconv.Itoa(all[0].Idx)
		stable := total - 1
		if td.StepIndexed {
			// A late row can add edits within a failed turn. An insertion before
			// the previous watermark makes the existing fold restart.
			for i := 0; i < stable; i++ {
				if turnHasError(all[i]) {
					stable = i
					break
				}
			}
		}
		var lastIdx map[string]int
		if len(td.TurnChanges) > 0 {
			lastIdx = lastTurnIdx(all)
		}
		files, turnChanges := sessionFilesWithChanges(meta.Name, meta.Dir, path, head, total, stable,
			func(from, to int) []transcript.FileEdit {
				var out []transcript.FileEdit
				for i := from; i < to; i++ {
					out = append(out, transcript.FileEditsInTurn(all[i])...)
				}
				return out
			}, td.TurnChanges, lastIdx)
		if len(files) > 0 {
			resp["files"] = files
		}
		if len(turnChanges) > 0 {
			sig := aggDigest(td.Tasks, files, turnChanges, answers)
			resp["aggSig"] = sig
			if aggHeldIsCurrent(r, reset, sig) {
				resp["aggSame"] = true
				delete(resp, "tasks")
				delete(resp, "files")
				delete(resp, "answers")
			} else {
				resp["turnChanges"] = turnChanges
			}
		}
	}
	// A currently-awaiting agent question (codex request_user_input / opencode question
	// tool), surfaced interactively like claude's AskUserQuestion — only while the session
	// is live (a stopped session can't be answered).
	if alive && len(td.Pending) > 0 {
		resp["pendingQuestions"] = td.Pending
	}
	// The state says "question", which reads as a turn that is held. The mirror keeps its stop
	// button and progress for one that still runs.
	if alive && state == "question" && openQuestionTurnRuns(meta) {
		resp["turnRunning"] = true
	}
	// A tool approval awaiting allow/deny. It is deliberately a separate key from
	// `pendingPermission`, which is the TUI route's message string and is answered by driving
	// the pane with keystrokes — a managed session has no pane, so a surface that confused the
	// two would render allow/deny buttons that send keys into nothing (ADR 0095 decision 13).
	if alive && td.PendingApproval != nil {
		resp["pendingApproval"] = map[string]any{
			"id":      td.PendingApprovalID,
			"request": td.PendingApproval,
		}
	}
	// The interaction that was awaiting an answer when the session was folded away
	// (docs/log/75 §75.6). It goes out under the same key, and under the same "not while
	// something is pending" rule, as claude's /messages — without this, the carried interaction
	// of a non-claude session that tier 1 folded is written and seen by nobody (the list badge
	// says there is a question, yet opening it offers no way to answer).
	surfaceCarried(resp, session.UUID(meta.Dir, meta.Name))
	// Prompts queued into the running turn (typed mid-run, not yet injected as a user
	// message) so the mirror can badge them as queued — same gate as claude's path: the
	// queue only means anything while a turn runs, and this hides stale leftovers.
	if alive && state == "working" && len(td.Queued) > 0 {
		resp["queuedPrompts"] = td.Queued
	}
	// QueuedItems includes IDs, origins and states even while the driver is waiting
	// on a question (ADR 0105 decisions 3 and 5). A durable queue also survives a stop.
	if (alive || td.DurableQueue) && len(td.QueuedItems) > 0 {
		resp["queuedItems"] = td.QueuedItems
	}
	// What the last stops discarded and the driver keeps for return (decision 4). Not gated on
	// the state: the notice is exactly what a member sees after the turn went idle.
	if len(td.Discards) > 0 {
		resp["discardedInputs"] = td.Discards
	}
	// Compaction in flight (opencode's compaction summary, agents/opencode isCompacting): reuse the chat's claude compacting block (spinner-only — opencode reports no progress percentage).
	if alive && td.Compacting {
		resp["terminalState"] = "compacting"
	}
	// A provider error under retry, or the one that ended the last turn (agents/opencode
	// retry.go): without it the session reads as plain working with an empty answer.
	if alive && td.Retry != nil {
		resp["retry"] = td.Retry
	}
	// Work an earlier turn left running, for the header's "background running" — the same
	// answer the kind's WireLive gives the session list, and under claude's gate: only when
	// not already working.
	if br, ok := AgentOf(meta.Kind).(agents.BackgroundReporter); ok && alive && (state == "idle" || state == "") {
		busy, reason := br.BackgroundWork(meta)
		if state == "idle" {
			busy, reason = withAwaitedTurn(meta, busy, reason)
		}
		resp["backgroundBusy"] = busy
		resp["backgroundBusyReason"] = reason
	}
	// Read the kind's cached context without blocking the transcript poll. A
	// preferred reading can replace an older context from the transcript.
	contextSnapshot := td.Context
	if !alive && contextSnapshot != nil && contextSnapshot.Incomplete {
		contextSnapshot = &transcript.Context{Preferred: true, Unknown: true}
	}
	if cr, ok := AgentOf(meta.Kind).(agents.ContextReporter); ok {
		if live := cr.ContextFill(meta); live != nil {
			contextSnapshot = live
		}
	}
	if contextSnapshot != nil {
		resp["context"] = contextSnapshot
	}
	// codex's startup update menu is terminal-only (no transcript event) and eats
	// keystrokes — and its "Update now" exits the process, killing the tmux session.
	// Surface it so the mirror blocks the composer and offers the skip choices,
	// the same treatment as claude's startup resume menu.
	if ts := transcriptTraitsOf(meta.Kind).terminalState; alive && ts != nil {
		if s := ts(meta.Name); s != "" {
			resp["terminalState"] = s
		}
	}
	// Current mode (plan / normal) so the Console shows the plan indicator and toggle.
	// Read it ONLY from the live terminal — a stopped session isn't "in plan mode", and
	// the rollout's per-turn mode is a stale snapshot (the last turn's), which made a
	// stopped codex report plan mode as on. When not alive, or the composer isn't drawn yet,
	// report no mode (the Console shows the default, normal).
	// managed (docs/log/27 §10.2-5): there is no pane, so the mode is projected from
	// TranscriptData.Mode (the driver setting = what the next turn will use, falling back to
	// the agent of the last turn in the db).
	if alive {
		if meta.DriverKind() == session.DriverManaged {
			switch td.Mode {
			case "plan":
				resp["mode"] = "Plan"
			case "normal":
				resp["mode"] = normalModeLabelOf(meta.Kind)
			}
		} else if pm := PaneMode(meta.Kind, session.TmuxName(meta.Name)); pm != "" {
			// Codex 0.145.0 no longer prints "Plan mode" in the footer. PaneMode still
			// returns Default as the composer-readiness signal; mirror-driven /plan and
			// BTab changes are persisted in meta by rememberCodexTUIMode.
			if transcriptTraitsOf(meta.Kind).planInMeta && pm == "Default" && meta.Mode == "plan" {
				resp["mode"] = "Plan"
			} else {
				resp["mode"] = pm
			}
		}
	}
	// Peer messages queued behind the user's answer (#1031), as on claude's path.
	if pp := pendingPeersWire(meta.Name); len(pp) > 0 {
		resp["pendingPeers"] = pp
	}
	if runs := cloudruns.ForSession(meta.Name); len(runs) > 0 {
		resp["cloudRuns"] = runs
	}
	if ws := watchRowsWire(meta.Name); len(ws) > 0 {
		resp["watches"] = ws
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

// stepIndexedMessageWindow uses source coordinates so a backfilled turn cannot
// shift a page boundary. Live polls also refresh failed turns already held by
// the reader, as their native transcript can catch up after the DB error.
func stepIndexedMessageWindow(all []transcript.Turn, query url.Values, alive bool) (turns []transcript.Turn, cursor, firstLine int, reset, hasMore bool) {
	turns = []transcript.Turn{}
	firstLine = -1
	total := len(all)
	if total > 0 {
		cursor = all[total-1].Idx + 1
	}
	position := func(idx int) int {
		return sort.Search(total, func(i int) bool { return all[i].Idx >= idx })
	}
	since, _ := strconv.Atoi(query.Get("since"))
	since = max(0, since)
	before, _ := strconv.Atoi(query.Get("before"))
	if before <= 0 && total == 0 && alive && since > 0 {
		return turns, since, firstLine, false, false
	}
	reset = before <= 0 && since > cursor
	if before > 0 || reset || (since == 0 && query.Get("tail") != "") {
		lo, hi := stepIndexedPageBounds(all, before, clampWindowLimit(query.Get("limit")))
		page := capTurnsNewest(all[lo:hi])
		if len(page) > 0 && page[0].Idx > all[0].Idx {
			return page, cursor, page[0].Idx, reset, true
		}
		return append(turns, page...), cursor, 0, reset, false
	}

	lo := position(since)
	firstUpdate := max(0, lo-1)
	if from, err := strconv.Atoi(query.Get("from")); err == nil && from >= 0 {
		firstUpdate = position(from)
	}
	for i := firstUpdate; i < lo; i++ {
		t := all[i]
		if (t.Role == "assistant" && (i == lo-1 || turnHasError(t))) ||
			(t.Role == "user" && i+1 < total && all[i+1].Idx == t.Idx+1 && turnHasError(all[i+1])) {
			turns = append(turns, t)
		}
	}
	if since == 0 {
		return append(turns, capTurnsNewest(all[lo:])...), cursor, firstLine, false, false
	}
	// The refreshed turns are copies of turns the reader holds: the newest of them that fit, then as
	// many new ones as the rest of the budget takes, the cursor staying at the first one left out.
	// The first new one is always sent, so the copies get only what it leaves, which may be nothing.
	turns = capTurnsNewest(turns)
	rest := all[lo:]
	if len(rest) > 0 {
		for left := turnWireBudget - turnsWireSize(rest[:1]); len(turns) > 0 && turnsWireSize(turns) > left; {
			turns = turns[1:]
		}
	}
	if n := fitTurns(rest, true, turnWireBudget-turnsWireSize(turns)); n < len(rest) {
		cursor = rest[n].Idx
		rest = rest[:n]
	}
	return append(turns, rest...), cursor, firstLine, false, false
}

// stepIndexedPageBounds is the half-open range of the newest limit turns whose Idx is below
// before (all of them when before <= 0). Idx ascends within all.
func stepIndexedPageBounds(all []transcript.Turn, before, limit int) (lo, hi int) {
	hi = len(all)
	if before > 0 {
		hi = sort.Search(len(all), func(i int) bool { return all[i].Idx >= before })
	}
	return max(0, hi-limit), hi
}

func turnHasError(turn transcript.Turn) bool {
	for _, p := range turn.Parts {
		if p.Kind == "error" {
			return true
		}
	}
	return false
}

// genericMutableTail returns the last assistant turn when a client has consumed
// every turn. The turn's stable index identifies it as a replacement, not an append.
func genericMutableTail(all []transcript.Turn, since int) []transcript.Turn {
	if since != len(all) || len(all) == 0 || all[len(all)-1].Role != "assistant" {
		return nil
	}
	return []transcript.Turn{all[len(all)-1]}
}

// The two bounds of the turns in one /messages response. The text one is what a reader can use at
// once. The wire one is their serialized size, which the text says little about (edits, tool output,
// JSON escaping): a share reads at most 16 MiB of a response (control-plane/session_share.go,
// ownerGET), and half of that is left for everything beside the turns.
const (
	turnTextBudget = 1 << 20
	turnWireBudget = 8 << 20
)

// fitTurns is how many turns, counted from the oldest end or else the newest, one response takes.
// The turn that crosses the text budget is still taken and the one that would cross wire is not, but
// at least one always is: a reader must get past a turn larger than the whole budget.
func fitTurns(turns []transcript.Turn, oldest bool, wire int) int {
	text, size := 0, 0
	for n := range turns {
		i := n
		if !oldest {
			i = len(turns) - 1 - n
		}
		if size += turnsWireSize(turns[i : i+1]); size > wire && n > 0 {
			return n
		}
		if text += len(turns[i].Text); text > turnTextBudget {
			return n + 1
		}
	}
	return len(turns)
}

// turnsWireSize is what the turns take in a response, their separators included.
func turnsWireSize(turns []transcript.Turn) int {
	size := 0
	for i := range turns {
		b, _ := json.Marshal(&turns[i]) // the encoder httpx.WriteJSON uses, HTML escaping and all
		size += len(b) + 1
	}
	return size
}

// capTurnsNewest bounds a returned window to the response budget, keeping the NEWEST turns.
func capTurnsNewest(turns []transcript.Turn) []transcript.Turn {
	return turns[len(turns)-fitTurns(turns, false, turnWireBudget):]
}

// clampWindowLimit parses the window line-limit query param, with sane defaults/bounds.
func clampWindowLimit(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 400
	}
	if n < 50 {
		return 50
	}
	if n > 4000 {
		return 4000
	}
	return n
}

// resolveUserFiles rewrites each SendUserFile part's paths (raw from the transcript —
// absolute or cwd-relative) into browse-root-relative paths the Console can open via
// api/fs/file. Resolution uses the part's own turn cwd (recorded on the jsonl line).
// A path that lands outside the browse root (e.g. a /tmp scratchpad) is left untouched:
// it still shows in the panel, but opening it honestly reports that it cannot be read.
func resolveUserFiles(turns []transcript.Turn) {
	root := browseRoot()
	for ti := range turns {
		cwd := turns[ti].Cwd
		for pi := range turns[ti].Parts {
			p := &turns[ti].Parts[pi]
			if p.Kind != "userfile" {
				continue
			}
			for fi, f := range p.Files {
				p.Files[fi] = toBrowseRel(f, cwd, root)
			}
		}
	}
}

// toBrowseRel maps a SendUserFile path to a browse-root-relative path. A relative path
// is first joined onto the turn's cwd; an absolute path within root becomes root-relative
// (forward-slashed, the form the Console's fs API and FileView expect). Anything that
// can't be placed under root is returned unchanged.
func toBrowseRel(p, cwd, root string) string {
	if !filepath.IsAbs(p) {
		if cwd == "" {
			return p // no cwd to anchor a relative path — leave as-is
		}
		p = filepath.Join(cwd, p)
	}
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return p // outside the browse root — not openable, but still listed
	}
	return filepath.ToSlash(rel)
}

// surfacePendingPayloads adds any currently-pending AskUserQuestion / ExitPlanMode /
// permission to resp, from the status hook's captured payloads. The transcript alone
// can't drive these: it carries the tool_use (written at ASK time — see CollectTurns)
// but nothing that says the modal is still up, and a permission prompt never reaches
// the jsonl at all. The tool_use it DOES carry is the duplicate hidePendingInteraction
// removes.
//
// The transcript IS consulted for one thing first: sweeping a payload whose modal it
// shows is already closed (sweepSettledPending). That sweep lives here, rather than at
// the call site, so surfacing a pending payload and discarding a settled one can never
// drift apart — the leftover payload is only ever a bug when something surfaces it.
func surfacePendingPayloads(resp map[string]any, sid, state string, settled claude.Settled) (hook claude.HookPlan) {
	sweepSettledPending(sid, settled)
	// A captured question/plan payload takes precedence over the "permission" state.
	// AskUserQuestion / ExitPlanMode fire their OWN permission_prompt Notification
	// (state→"permission") between the tool's PreToolUse and PostToolUse, but the
	// terminal is showing that tool's selection / approval UI — NOT a generic tool
	// permission dialog. The Console should show the question or plan card in that case.
	// Its own lifecycle (PostToolUse→working, idle) clears the payload once resolved.
	//
	// Same precedence as status.EffectiveModal, which applies it on the WRITE paths
	// (/plan-respond, the {prompt} guard) and on the state chips (WireLive / DriveState).
	// Display and decision must agree on which modal is up — when only this side applied it,
	// the Console showed a plan card whose Send the Agent refused as "waiting for a permission
	// decision", and next to an AUQ card the state chip alone claimed to be waiting for
	// permission.
	pq, hasQ := status.ReadPendingQuestion(sid)
	pp, planID, hasP := status.ReadPendingPlanCall(sid)
	if state == "permission" && !hasQ && !hasP {
		// A genuine tool-permission prompt (Edit/Bash) with no question/plan behind it:
		// surface the terminal guidance with its details.
		if pm, ok := status.ReadPendingPermission(sid); ok {
			resp["pendingPermission"] = pm
		}
		return hook
	}
	if hasQ {
		resp["pendingQuestions"] = pq
		// The prose the assistant streamed just before the question (accumulated by the
		// MessageDisplay hook). Absent if MessageDisplay hasn't populated it by question
		// time — the pending card then renders without preceding context, as before.
		if txt, ok := status.ReadPendingText(sid); ok {
			if txt = strings.TrimSpace(txt); txt != "" {
				resp["pendingText"] = txt
			}
		}
	}
	if hasP {
		resp["pendingPlan"] = pp
		// The card names the presentation it decides through /plan-respond, so a decision taken
		// for a plan that was replaced meanwhile is refused instead of deciding the new one.
		if planID != "" {
			resp["pendingPlanToken"] = planButtonToken(planID)
		}
		if call, ok := strings.CutPrefix(planID, "call:"); ok {
			hook = claude.HookPlan{Call: call, Text: pp}
		}
	}
	return hook
}

// surfaceCarried adds the CARRIED interaction (docs/log/75 §75.6) — what was on screen when
// the session was folded away, which the resumed CLI no longer knows about.
//
// It goes out under a key of its OWN, separate from pending-*. Sharing a key would leave the
// Console distinguishing "a modal is up now (answer it with keystrokes)" from "it is gone
// (answer it in prose)" by whether the session is alive, and that distinction has never been
// implemented (the pending card still does not look at alive). With a separate key, the code
// that fires keystrokes cannot reach a carried interaction at all.
//
// Nothing carried is surfaced while something is pending: promotion happens only when a session
// is folded away, so the two are normally not both present, but an order such as "resumed right
// after a halt and a new question appeared" can produce both. The modal that is up now is
// always the right one then.
func surfaceCarried(resp map[string]any, sid string) {
	if _, hasQ := resp["pendingQuestions"]; hasQ {
		return
	}
	if _, hasP := resp["pendingPlan"]; hasP {
		return
	}
	if _, hasPerm := resp["pendingPermission"]; hasPerm {
		return
	}
	c, ok := status.ReadCarried(sid)
	if !ok {
		return
	}
	out := map[string]any{"kind": c.Kind, "capturedAt": c.CapturedAt, "reason": c.Reason}
	switch c.Kind {
	case "question":
		out["questions"] = c.Questions
	case "plan":
		out["plan"] = c.Plan
	case "permission":
		out["permission"] = c.Permission
	}
	if c.Text != "" {
		out["text"] = c.Text
	}
	resp["carried"] = out
}

// sweepSettledPending drops a pending question/plan payload whose modal the TRANSCRIPT
// shows is already closed.
//
// WHY: the hooks clear the payload on that tool's own PostToolUse, which does not fire
// when the tool is REJECTED — and the Console's Cancel rejects it (it interrupts the turn,
// measured 2026-08-31). The payload then outlives its modal, and hidePendingInteraction
// cannot save us: it only withdraws a stale payload while the question's line is inside
// the window it is emitting, and that window moves on BY DESIGN — the poll carrying the
// decision releases the held cursor, so the very next poll no longer sees the line and
// surfaces the leftover payload as a fresh, fully interactive card. Answering it does
// nothing (there is no modal left for the keystrokes to land on); cancelling it does
// nothing; it sits there until an unrelated hook (Stop, or the next prompt) happens to
// clear the file. This is what was behind the user report that cancelling an AUQ makes the
// same question come back over and over.
//
// The rule needs no content matching: only one modal of a kind is ever open, so a
// decision recorded AFTER the payload was captured can only be that payload's own. The
// mtime comparison is also what keeps this safe during the ~120ms in which the PreToolUse
// hook has already written the payload but claude has not yet flushed the tool_use line
// (measured 2026-08-31: the hook ran 106ms / 122ms ahead; claude flushes the jsonl late, so
// the order is not guaranteed) — the newest decision is then still the PREVIOUS modal's, which
// predates the file, and a live question is never swept.
func sweepSettledPending(sid string, settled claude.Settled) {
	question, plan := settled.Question, settled.Plan
	if !question.IsZero() {
		if at, ok := status.PendingQuestionAt(sid); ok && at.Before(question) {
			status.RemovePendingQuestion(sid)
			// The prose before the question is only ever shown with the question card;
			// on the normal (answered) path PostToolUse→working drops it in the same
			// breath, so a swept question takes it along too.
			status.RemovePendingText(sid)
		}
	}
	if !plan.IsZero() {
		if at, ok := status.PendingPlanAt(sid); ok && at.Before(plan) {
			status.RemovePendingPlan(sid)
		}
	}
	// ...and the permission payload the question/plan was MASKING goes with it. AUQ /
	// ExitPlanMode fire their own permission_prompt between their Pre- and PostToolUse
	// (measured: state=permission 6 seconds after the question), and surfacePendingPayloads
	// only ever suppressed it because a question/plan payload outranked it. Sweeping that
	// payload without this UNMASKS a permission prompt for a tool that is already decided — the
	// Console then pops an approve/deny dialog right after the user cancelled the question
	// (user report 2026-08-31, a regression immediately after this sweep was added).
	//
	// Same clock rule, and it holds for a GENERIC permission (Edit/Bash) too: a permission
	// prompt blocks the turn, so nothing else can run while it is up — if an interaction
	// was decided AFTER the payload was captured, the turn plainly moved past that prompt.
	// A live one is always the newer of the two and survives.
	decided := latest(question, plan)
	if decided.IsZero() {
		return
	}
	if at, ok := status.PendingPermissionAt(sid); ok && at.Before(decided) {
		status.RemovePendingPermission(sid)
	}
	sweepSettledState(sid, decided)
}

// sweepSettledState drops the STATE that named a modal the transcript proved is gone —
// the other half of the leftover, and the one every non-display reader believes.
//
// WHY: the payloads above are what the Console DRAWS; `session-status` is what the Agent
// DECIDES on. promptBlocker refuses free text in any modal state, so sweeping only the payload
// leaves the composer refused with "waiting for a permission decision: allow or deny from the
// permission card before sending" while there is no card anywhere to decide with — the one
// surface that could unblock it is the one we just (correctly) took away. User report
// 2026-09-04, "after cancelling an AUQ I can no longer send messages": cancel rejects the tool,
// so no PostToolUse rewrites the state (the same reason the payload leaks), and the only other
// writer is the pane self-heal — which needs the pane to sit UNCHANGED for idleSettleWindow
// (45s) and never fires at all while anything keeps repainting it. A dead end, not a delay.
//
// A sweep that drops the pending payload must drop the state with it, or it creates "refused
// with no card to decide on". Display (the payload) and decision (the state) fold away
// together, on the same evidence.
//
// Guards, in the same spirit as above:
//   - Only touch a modal state. working/idle are outside this sweep's remit (they are about the
//     turn, not about a modal).
//   - Only a state written before the decision. A modal opened AFTER the decision is real.
//   - Never touch it while any payload remains. The live permission prompt the rule above keeps
//     ("a permission newer than the decision is real") needs the state to keep refusing, or
//     free text is swallowed by its menu.
//
// Removing it (letting it read as idle) is the safe direction: a turn that was in fact still
// running is put back to working in one step by the next poll's reverse-heal (pane.Busy →
// working, agent.go). Writing working instead pins a turn that ended in a cancel to "in
// progress", and then the Workspace never stops.
func sweepSettledState(sid string, decided time.Time) {
	st, ok := status.Read(sid)
	if !ok || !status.ModalState(st.State) {
		return
	}
	if at, ok := status.StateAt(sid); !ok || !at.Before(decided) {
		return
	}
	if _, ok := status.ReadPendingQuestion(sid); ok {
		return
	}
	if _, ok := status.ReadPendingPlan(sid); ok {
		return
	}
	if _, ok := status.ReadPendingPermission(sid); ok {
		return
	}
	status.Remove(sid)
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// hidePendingInteraction removes the transcript part that DUPLICATES a still-pending
// AskUserQuestion / ExitPlanMode payload, and reports the line index the cursor must be
// held at (-1 = nothing hidden).
//
// WHY: claude writes an interaction's tool_use at ASK time, so while the modal is up the
// very same question/plan exists twice in one response — as a part of the newest turn,
// and as the pending payload surfacePendingPayloads surfaces for the actionable card the
// Console renders at the bottom. The mirror drew both (measured 2026-08-19), and the inline
// copy additionally badged it as decided, because "it reached the transcript" used to mean
// "it was already answered". One decision must be shown once, in one place: the pending
// card, which is the only one that can be acted on.
//
// WHY hold the cursor instead of just dropping the part: the client only ever asks for
// lines AFTER its cursor, so a line dropped from the response it advances past is gone
// from that client's history for good (until a full reload). Holding the cursor short of
// that line leaves it unconsumed — the poll after the decision delivers it again, this
// time with its tool_result, and the Console renders it as the decided card. Turns are
// merged by idx (mergeTurns), so re-delivery replaces rather than duplicates.
//
// A plan is matched by the call id when the hook's record names one (planCall): a plan presented
// again with the same Markdown would otherwise let an older, answered card withdraw the pending one
// whenever the newer call is not in the window. Without an id, and for questions, matching is by
// CONTENT. The LAST match wins — only the newest presentation can be the pending one. A match, or a
// named call, that is already ANSWERED means the payload is stale (a hook missed its clear), and then
// it's the ghost card that goes, never the history.
//
// Nothing is removed from lines the client never asks for again (neverReread: a backward page, a
// fork preview): a part stripped there is lost until a reload, while a duplicate is only a duplicate.
func hidePendingInteraction(turns []transcript.Turn, pending map[string]any, planCall string, answers map[string]claude.InteractionAnswer, neverReread bool) ([]transcript.Turn, int) {
	hold := -1
	if plan, _ := pending["pendingPlan"].(string); strings.TrimSpace(plan) != "" {
		match := func(p transcript.Part) bool {
			return p.Kind == "plan" && strings.TrimSpace(p.Plan) == strings.TrimSpace(plan)
		}
		if planCall != "" {
			match = func(p transcript.Part) bool { return p.Kind == "plan" && p.QID == planCall }
		}
		drop := func() { delete(pending, "pendingPlan"); delete(pending, "pendingPlanToken") }
		if _, answered := answers[planCall]; answered {
			drop() // decided, wherever its line is
		} else {
			turns, hold, _ = hideDuplicatePart(turns, hold, answers, neverReread, match, drop)
		}
	}
	if raw, _ := pending["pendingQuestions"].(json.RawMessage); len(raw) > 0 {
		// The payload is the tool_input.questions array — the exact JSON parseQuestions
		// reads into the part, so the parsed forms compare equal when they are the same ask.
		var want []transcript.Question
		if json.Unmarshal(raw, &want) == nil && len(want) > 0 {
			var hidden bool
			turns, hold, hidden = hideDuplicatePart(turns, hold, answers, neverReread,
				func(p transcript.Part) bool {
					return p.Kind == "question" && reflect.DeepEqual(p.Questions, want)
				},
				func() { delete(pending, "pendingQuestions"); delete(pending, "pendingText") })
			if hidden {
				// pendingText is the prose the assistant streamed just before the question.
				// It exists because that prose was believed to reach the transcript only
				// after the answer — but the question's tool_use is here, and claude writes
				// the prose message BEFORE it (measured: the assistant message on
				// its own line comes first), so the transcript already shows it. Sending
				// it again would print the same paragraphs twice, inline and in the card.
				delete(pending, "pendingText")
			}
		}
	}
	return turns, hold
}

// hideDuplicatePart is one pass of hidePendingInteraction: find the last part `match`
// accepts, and either strip it (still unanswered — the pending card owns it; keep leaves it in
// place) or, when it already has an answer, withdraw the stale pending payload via dropPending. Returns the
// turns, the lowest line index the cursor must not pass yet, and whether a part was
// actually stripped.
func hideDuplicatePart(turns []transcript.Turn, hold int, answers map[string]claude.InteractionAnswer, keep bool, match func(transcript.Part) bool, dropPending func()) ([]transcript.Turn, int, bool) {
	ti, pi := -1, -1
	for i := range turns {
		for j, p := range turns[i].Parts {
			if match(p) {
				ti, pi = i, j
			}
		}
	}
	if ti < 0 {
		return turns, hold, false // outside this window (a backward page) — nothing to hide here
	}
	if qid := turns[ti].Parts[pi].QID; qid != "" {
		if _, answered := answers[qid]; answered {
			dropPending()
			return turns, hold, false
		}
	}
	if keep {
		return turns, hold, false
	}
	parts := make([]transcript.Part, 0, len(turns[ti].Parts)-1)
	parts = append(parts, turns[ti].Parts[:pi]...)
	parts = append(parts, turns[ti].Parts[pi+1:]...)
	idx := turns[ti].Idx
	if len(parts) == 0 {
		// The tool_use was the whole message (the common shape): drop the turn, or the
		// Console renders an empty bubble where the card used to be.
		turns = append(turns[:ti:ti], turns[ti+1:]...)
	} else {
		t := turns[ti]
		t.Parts = parts
		turns = append(turns[:ti:ti], append([]transcript.Turn{t}, turns[ti+1:]...)...)
	}
	if hold < 0 || idx < hold {
		hold = idx
	}
	return turns, hold, true
}
