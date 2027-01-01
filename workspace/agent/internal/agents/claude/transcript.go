package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// Reading and parsing the claude jsonl transcript (docs/log/23 remaining item 1, Wave F).
// The HTTP handlers for /messages and /output — windowing, paging, and composing
// internal/status' pending state — live in package main's session_transcript.go /
// session_io.go and call the exported functions here. The shared turn/part model is
// internal/transcript.

// jsonlByMtime returns sid's conversation logs newest-first. claude can leave more
// than one <sid>.jsonl under projects/* (a cwd change, a CLAUDE_CONFIG_DIR switch,
// or a stale log from an earlier run all produce siblings under different project
// dirs). glob order is lexical, so paths[0] can be an OLD file that never grows —
// the chat then freezes on stale content. The live log is the most recently written
// one, so we sort by mtime and read that.
func jsonlByMtime(sid string) []string {
	return byMtime(jsonlPaths(sid))
}

// byMtime sorts a session's logs, newest first.
func byMtime(paths []string) []string {
	paths = slices.Clone(paths) // shared with the memo
	sort.SliceStable(paths, func(i, j int) bool {
		return jsonlMtime(paths[i]).After(jsonlMtime(paths[j]))
	})
	return paths
}

// jsonlMtime duplicates the same-named helper in package main. The duplication is deliberate:
// it is a one-line stat, and main needs its own for the generic /messages path.
func jsonlMtime(p string) time.Time {
	fi, err := os.Stat(p)
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

// TranscriptWrittenSince reports whether any of sid's logs was written at or after t. It costs a
// stat, so a poll can rule out a new record before reading the log.
func TranscriptWrittenSince(sid string, t time.Time) bool {
	paths := jsonlByMtime(sid)
	return len(paths) > 0 && !jsonlMtime(paths[0]).Before(t)
}

// TranscriptRead reads the session's live jsonl as raw lines — one JSON event per
// line, the line count being the cursor — and returns the chosen path plus every
// matching path (for the /messages diagnostics).
//
// It prefers the NEWEST log that actually holds a conversation. A session commonly
// has sibling <sid>.jsonl files: the real transcript, plus stubs (a Remote Control
// "bridge-session", a lone summary) that can carry a NEWER mtime — while a workflow
// runs, a bridge stub may be touched more recently than the main log. Reading a stub
// would show an empty chat, so we skip stubs and fall back to the newest file only
// when none has real turns yet.
func TranscriptRead(sid string) (lines [][]byte, path string, matched []string) {
	matched = jsonlByMtime(sid)
	lines, path, _ = readConversation(matched, false)
	return lines, path, matched
}

// readConversation is TranscriptRead's choice over an mtime-ordered list. A failed read can
// fall back to another sibling. Callers that require complete evidence must check readOK.
func readConversation(matched []string, requireComplete bool) (lines [][]byte, path string, readOK bool) {
	return readConversationWith(matched, func(p string) ([][]byte, error) { return readJSONLLinesErr(p, requireComplete) })
}

func readConversationWith(matched []string, read func(string) ([][]byte, error)) (lines [][]byte, path string, readOK bool) {
	if len(matched) == 0 {
		return nil, "", true
	}
	readOK = true
	var fallback [][]byte
	fallbackPath := matched[0]
	for i, p := range matched {
		ls, err := read(p)
		if err != nil {
			readOK = false
		}
		if i == 0 {
			fallback = ls
		}
		if HasConversation(ls) {
			return ls, p, readOK
		}
	}
	return fallback, fallbackPath, readOK
}

// SubagentTurns parses one subagent or Workflow-agent transcript for usage — every copy of one
// agent, a group from SubagentUsageLogs — every turn marked Sidechain. Claude writes these
// beside the session's own transcript and never into it, so a usage figure read from
// TranscriptRead alone leaves out everything the session delegated.
//
// Copies are merged line by line: a line is kept once by its uuid and the rest are put in time
// order before the turns are collected, so a response found in two copies is counted once (the
// requestId dedup runs over the merged lines) while a call only one copy holds still counts.
// Neither copy is assumed to be the complete one: a newer mtime proves nothing about that.
//
// Unlike CollectTurns it has no 1 MiB cap: the cap keeps the newest turns, so a long agent's
// oldest calls would drop out and its spend would fall as it grew. A read error is returned,
// not read as an empty agent, so a caller that caches the result does not keep a hole. When
// only some copies fail, the turns of the readable ones come back with the error: a partial
// figure the caller may use but must not cache.
func SubagentTurns(paths []string) ([]transcript.Turn, error) {
	var copies [][][]byte
	var readErr error
	for _, p := range paths {
		ls, err := readJSONLLinesErr(p, false)
		if err != nil {
			// One unreadable copy must not hide the others, the running one among them.
			readErr = errors.Join(readErr, err)
			continue
		}
		copies = append(copies, ls)
	}
	if len(copies) == 0 {
		return nil, readErr
	}
	lines := copies[0]
	if len(copies) > 1 {
		lines = mergeCopies(copies)
	}
	turns := collectTurns(lines, 0, len(lines), false, false, false, nil)
	for i := range turns {
		turns[i].Sidechain = true // an agent's context is its own, never the session's fill
	}
	return turns, readErr
}

// mergeCopies joins copies of one transcript: a line whose uuid an earlier line had is dropped,
// and the rest are stable-sorted by timestamp. A line with no parseable timestamp takes the
// previous line's in its own copy, so it stays where its copy put it: sorted as the zero time it
// would jump to the front and merge the two turns it separated.
func mergeCopies(copies [][][]byte) [][]byte {
	type keyed struct {
		line []byte
		at   time.Time
	}
	seen := map[string]bool{}
	var out []keyed
	for _, lines := range copies {
		var last time.Time
		for _, ln := range lines {
			var ev struct {
				UUID      string `json:"uuid"`
				Timestamp string `json:"timestamp"`
			}
			_ = json.Unmarshal(ln, &ev)
			if at, err := time.Parse(time.RFC3339Nano, ev.Timestamp); err == nil {
				last = at
			}
			if ev.UUID != "" {
				if seen[ev.UUID] {
					continue
				}
				seen[ev.UUID] = true
			}
			out = append(out, keyed{ln, last})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].at.Before(out[j].at) })
	merged := make([][]byte, len(out))
	for i, k := range out {
		merged[i] = k.line
	}
	return merged
}

// SubagentUsageLogs is SubagentLogs grouped by agent. subagentBases can name the subagents
// directory under more than one project directory, and an agent found in two of them is one
// agent: pricing each copy would charge its spend twice. SubagentTurns merges a group.
func SubagentUsageLogs(sid string) [][]string {
	var out [][]string
	at := map[string]int{}
	for _, p := range SubagentLogs(sid) {
		rel := subagentRel(p)
		if i, ok := at[rel]; ok {
			out[i] = append(out[i], p)
			continue
		}
		at[rel] = len(out)
		out = append(out, []string{p})
	}
	return out
}

// subagentRel is an agent transcript's path below its subagents directory, which names the
// agent (agent ids are random per agent).
func subagentRel(p string) string {
	if i := strings.LastIndex(p, string(filepath.Separator)+"subagents"+string(filepath.Separator)); i >= 0 {
		return p[i:]
	}
	return p
}

// lastLineWhere returns the LAST line of p that ok accepts, scanning backwards. It reads the
// tail window first and widens only while no line in it is accepted, so the polled callers
// (freshness / abort detection) do not re-read a multi-MB transcript every tick just to look
// at its end. A line can be offered to ok more than once.
func lastLineWhere(p string, ok func([]byte) bool) ([]byte, bool) {
	f, err := os.Open(p)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, false
	}
	return lastLineIn(f, fi.Size(), ok)
}

func lastLineIn(f io.ReadSeeker, size int64, ok func([]byte) bool) ([]byte, bool) {
	// Four times wider each step: when nothing matches, all the steps together read about a third
	// more than the file, and a match a little beyond the first window does not cost all of it.
	for w := int64(transcriptTailWindow); ; w *= 4 {
		lines, read := windowLines(f, size, w)
		if !read {
			return nil, false
		}
		for i := len(lines) - 1; i >= 0; i-- {
			if ok(lines[i]) {
				return lines[i], true
			}
		}
		if w >= size {
			return nil, false
		}
	}
}

// windowLines returns the lines of f's last w bytes, dropping the half-line the window
// cut off at its start (a window that begins mid-record would otherwise yield a fragment
// no parser can read). ok is false when the file could not be read at all, which the
// callers distinguish from "the window held nothing they wanted".
//
// Separate from lastLineWhere because a caller that must never widen to the whole file
// (lastsay.go — it runs per session on the 4 s list poll) needs exactly this one window,
// and two copies of the seek/split/drop-the-fragment rule would drift.
func windowLines(f io.ReadSeeker, size, w int64) ([][]byte, bool) {
	off := size - w
	truncated := off > 0
	if off < 0 {
		off = 0
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, false
	}
	buf, err := io.ReadAll(f)
	if err != nil {
		return nil, false
	}
	lines := bytes.Split(buf, []byte("\n"))
	if truncated && len(lines) > 0 {
		lines = lines[1:]
	}
	return lines, true
}

// readJSONLLines reads a jsonl file into its non-empty raw lines, dropping a trailing
// line that is still being written.
//
// claude appends the transcript in 4 KiB chunks (measured 2026-08-03: a live log's size
// advanced 4096 bytes at a time), so a read can land INSIDE a line longer than that and
// see it half-written. Counting that fragment as a line is not a cosmetic parse failure:
// /messages hands the client `len(lines)` as its cursor, the parser drops the unreadable
// fragment, and every later window starts AFTER it — so that turn is never delivered
// again and silently vanishes from the mirror (a lost user prompt then also leaves its
// optimistic echo stuck at Pending (mirror.pending) forever). A complete line always ends
// in "\n", so cut anything past the last one and let the next poll read the line once it is
// whole.
func readJSONLLines(p string) [][]byte {
	lines, _ := readJSONLLinesErr(p, false)
	return lines
}

// readJSONLLinesErr is readJSONLLines for a caller that must tell a read error from an empty file.
// The lines point into one block of the size of the file: a caller that keeps one must clone it.
func readJSONLLinesErr(p string, requireComplete bool) ([][]byte, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	i := bytes.LastIndexByte(b, '\n')
	if requireComplete && i != len(b)-1 {
		return nil, io.ErrUnexpectedEOF
	}
	if i < 0 {
		return nil, nil // nothing but a partially-written first line
	}
	out := appendLines(nil, b[:i+1])
	if requireComplete {
		for _, line := range out {
			if !json.Valid(line) {
				return nil, errors.New("invalid transcript record")
			}
		}
	}
	return out, nil
}

// HasConversation reports whether the lines include a real user/assistant turn
// (not just bookkeeping) — the per-file form of JSONLResumable, so we can skip stubs.
func HasConversation(lines [][]byte) bool {
	for _, ln := range lines {
		if bytesContains(ln, `"type":"user"`) || bytesContains(ln, `"type":"assistant"`) {
			return true
		}
	}
	return false
}

// TranscriptLines is the lines-only view (the /output MCP poll doesn't need the
// source path); both share the newest-file selection above.
func TranscriptLines(sid string) [][]byte {
	lines, _, _ := TranscriptRead(sid)
	return lines
}

// TranscriptLinesChecked requires complete JSON records in the live conversation. If a
// candidate is unreadable or has an unfinished line, a missing result cannot prove that a
// tool is still pending.
func TranscriptLinesChecked(sid string) ([][]byte, bool) {
	lines, _, ok := readConversation(jsonlByMtime(sid), true)
	if !ok {
		return nil, false
	}
	return lines, true
}

// AssistantText extracts the concatenated text blocks from an assistant event
// line (skips user/tool/bookkeeping lines).
func AssistantText(line []byte) string {
	var ev struct {
		Type    string `json:"type"`
		Message struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.Type != "assistant" {
		return ""
	}
	var sb strings.Builder
	for _, c := range ev.Message.Content {
		if c.Type == "text" {
			sb.WriteString(c.Text)
		}
	}
	return sb.String()
}

// The helpers below tell whether the reply claude is streaming (the MessageDisplay text the
// mirror shows while it is written, #1250) has reached the transcript yet. They compare text,
// because MessageDisplay's message_id is a display id that no transcript row carries.

// liveScan bounds how far back the text lookups below read. They run on the mirror's poll
// while a turn streams, and a long run of tool calls should not turn every poll into a walk
// over the whole transcript.
const liveScan = 400

// memoryTag matches the memory citation tags claude strips from what it DISPLAYS but keeps in
// the transcript: <cc-memory filenames="…"> and its other spellings (measured in the 2.1.284
// bundle). Without stripping them the stored text never matches the displayed stream. claude
// allows up to 1024 characters after the name; RE2 caps a repeat at 1000, hence the split.
var memoryTag = regexp.MustCompile(`</?(?:cc-memory|cc_memory|ccmemory|CC-MEMORY|CC_MEMORY|CCMEMORY)(?:[\s/][^>]{0,1000}[^>]{0,23})?>`)

// DisplayedText is stored assistant text as claude displays it.
func DisplayedText(s string) string { return memoryTag.ReplaceAllString(s, "") }

// liveRow is the part of a transcript row the live-reply helpers read.
type liveRow struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Message   struct {
		Content json.RawMessage `json:"content"` // a string for a typed prompt, blocks otherwise
	} `json:"message"`
}

type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func parseLiveRow(line []byte) (liveRow, bool) {
	var r liveRow
	return r, json.Unmarshal(line, &r) == nil
}

// text is an assistant row's text blocks, joined.
func (r liveRow) text() string {
	if r.Type != "assistant" {
		return ""
	}
	var blocks []contentBlock
	if json.Unmarshal(r.Message.Content, &blocks) != nil {
		return ""
	}
	var sb strings.Builder
	for _, b := range blocks {
		if b.Type == "text" {
			sb.WriteString(b.Text)
		}
	}
	return sb.String()
}

// PendingAssistantText is the text, as displayed, of the assistant rows after the newest user
// row: the message claude is writing now, as far as its rows have landed. Its tool results can
// only come after it ends, so no row of an earlier message is after that user row.
func PendingAssistantText(lines [][]byte) string {
	var parts []string
	for i := len(lines) - 1; i >= max(0, len(lines)-liveScan); i-- {
		r, ok := parseLiveRow(lines[i])
		if !ok {
			continue
		}
		if r.Type == "user" {
			break
		}
		if t := r.text(); t != "" {
			parts = append(parts, t)
		}
	}
	slices.Reverse(parts)
	return DisplayedText(strings.Join(parts, ""))
}

// MessageTextFrom is the text, as displayed, of the assistant message that started at start: the
// text rows between the user row it answers and the next user row. The user row it answers is
// the newest one written before start — the prompt, or the previous message's tool results —
// and the next one is its own tool results. An earlier message of the turn is before that
// boundary however alike its text is. ok is false when no user row with a readable timestamp
// before start is within reach.
//
// start comes from the Agent's own clock (when the hook appended a flush), the row timestamps
// from claude's. They are the same machine's clock, and the boundary row is written before the
// message is even requested, so the gap between them is the model's latency at the least.
func MessageTextFrom(lines [][]byte, start time.Time) (string, bool) {
	from := -1
	for i := len(lines) - 1; i >= max(0, len(lines)-liveScan); i-- {
		if !bytes.Contains(lines[i], []byte(`"type":"user"`)) {
			continue
		}
		r, ok := parseLiveRow(lines[i])
		if !ok || r.Type != "user" {
			continue
		}
		if at, err := time.Parse(time.RFC3339Nano, r.Timestamp); err == nil && !at.After(start) {
			from = i
			break
		}
	}
	if from < 0 {
		return "", false
	}
	var parts []string
	for _, line := range lines[from+1:] {
		r, ok := parseLiveRow(line)
		if !ok {
			continue
		}
		if r.Type == "user" {
			break
		}
		if t := r.text(); t != "" {
			parts = append(parts, t)
		}
	}
	return DisplayedText(strings.Join(parts, "")), true
}

// CollectTurns builds the displayable turns from lines[lo:hi] (a window into the
// transcript — the whole file, a tail window, a backward page, or a live increment; see
// docs/decisions/0009). It resolves each answered AskUserQuestion/ExitPlanMode's chosen
// answer from its tool_result for display (the currently-pending one is surfaced
// separately). Each turn keeps its ABSOLUTE line index as idx (stable across windows, so
// React keys and ordering hold when pages are prepended). Capped at 1 MiB of newest text.
//
// NOTE: window-local answer resolution is only complete when the window holds BOTH the
// question's tool_use AND its tool_result. That is NOT guaranteed: claude writes an
// AskUserQuestion/ExitPlanMode/Agent tool_use at ASK time and its tool_result lands later
// (an answer can be minutes and — live — many polls away), so a live increment or a page
// boundary can split them, leaving the question turn here with an empty Answer. The
// Console reconciles that from the whole-transcript CollectInteractionAnswers map, which
// the /messages handler sends alongside these turns and patches on by qid.
func CollectTurns(lines [][]byte, lo, hi int) []transcript.Turn {
	return collectTurns(lines, lo, hi, false, true, false, RewoundPrompts(lines))
}

// CollectTurnsHiding is the collector of /messages: it takes the RewoundPrompts(lines) the caller
// already holds, and leaves a body-less plan block open for SettleBodilessPlans. It has no cap: the
// handler bounds the response once the turns have their final content, and it needs the turns it
// leaves out to say where to read on.
func CollectTurnsHiding(lines [][]byte, lo, hi int, rewound map[int]int) []transcript.Turn {
	return collectTurns(lines, lo, hi, false, false, true, rewound)
}

// CollectTurnsHidingNewest is CollectTurnsHiding under the 1 MiB cap, for a /messages read that
// never asks for the older turns: it stops there instead of parsing every line.
func CollectTurnsHidingNewest(lines [][]byte, lo, hi int, rewound map[int]int) []transcript.Turn {
	return collectTurns(lines, lo, hi, false, true, true, rewound)
}

// CollectTurnsUncapped is CollectTurns without the 1 MiB cap on a window: every line of
// [lo,hi) is read, so a caller that reports lo as the window's first line never skips a line
// between it and the turns it returns. For a caller that slims the turns itself.
func CollectTurnsUncapped(lines [][]byte, lo, hi int, rewound map[int]int) []transcript.Turn {
	return collectTurns(lines, lo, hi, false, false, false, rewound)
}

// CollectAllTurns is CollectTurns over the whole file for an export (#2183): no 1 MiB cap,
// which would silently drop the oldest turns, and every tool call carries its result as
// Output. The mirror never shows ordinary tool results, so only this path pays for them.
func CollectAllTurns(lines [][]byte) []transcript.Turn {
	return collectTurns(lines, 0, len(lines), true, false, false, RewoundPrompts(lines))
}

// CollectUsageTurns is the turn list for token accounting (budget, get_session_usage, the
// ledger fold): the whole file, no 1 MiB cap, because the cap keeps only the newest turns and
// a long session would silently lose its oldest spend. Accounting reads only roles, usage
// fields, timestamps and ids, so no tool result is resolved and the text and parts of every
// turn are dropped as it is parsed, which keeps a huge transcript from being held as text.
// The one part kept is a cliWarning's, which IsCLIWarning needs to tell it from a response.
func CollectUsageTurns(lines [][]byte) []transcript.Turn {
	turns := []transcript.Turn{}
	// Same one-usage-record-per-requestId rule as collectTurns: the newest row of a response
	// keeps the numbers, so the walk is newest→oldest here too.
	seenReq := map[string]bool{}
	for i := len(lines) - 1; i >= 0; i-- {
		t, ok := parseTurn(lines[i], i)
		if !ok {
			continue
		}
		if t.ReqID != "" {
			if seenReq[t.ReqID] {
				t.InTok, t.OutTok, t.CacheRead, t.CacheCreate = 0, 0, 0, 0
			}
			seenReq[t.ReqID] = true
		}
		if !IsCLIWarning(t) {
			t.Parts = nil
		}
		t.Text = ""
		turns = append(turns, t)
	}
	slices.Reverse(turns)
	return turns
}

// all attaches every tool call's result as Output; capped stops at 1 MiB of text, newest kept.
// The prompts in rewound (RewoundPrompts) are left out.
//
// keepOpenPlans leaves a plan block that has neither a body nor a result as it is, for a caller that
// settles it against the whole transcript (SettleBodilessPlans). Every other caller shows it as the
// ExitPlanMode tool line it used to be: a block with nothing to show is worse than no block.
func collectTurns(lines [][]byte, lo, hi int, all, capped, keepOpenPlans bool, rewound map[int]int) []transcript.Turn {
	if lo < 0 {
		lo = 0
	}
	if hi > len(lines) {
		hi = len(lines)
	}
	// Best-effort window-local resolution: fills the Answer when the tool_result is in the
	// same window. When it isn't (an ask/answer split across increments or a page boundary),
	// the Answer stays empty here and the Console patches it from CollectInteractionAnswers.
	answers := collectAnswers(lines[lo:hi])
	turns := []transcript.Turn{}
	budget := 0
	// One API response = one usage record, repeated by claude on every row it wrote
	// (transcript.Turn.ReqID). Output tokens are SUMMED across a turn's rows downstream, so
	// only the first row of a response the walk meets — the newest, the one that was already
	// the sole usage carrier while thinking rows were dropped — keeps its numbers.
	seenReq := map[string]bool{}
	// Walk newest→oldest so the 1 MiB cap keeps the LATEST turns (the old oldest-first cap
	// could drop the newest of a huge transcript); reverse to chronological before return.
	for i := hi - 1; i >= lo; i-- {
		if _, gone := rewound[i]; gone {
			continue
		}
		t, ok := parseTurn(lines[i], i) // i is the absolute line index (stable across windows)
		if !ok {
			continue // tool results, summaries, bridge/meta bookkeeping
		}
		if t.ReqID != "" {
			if seenReq[t.ReqID] {
				t.InTok, t.OutTok, t.CacheRead, t.CacheCreate = 0, 0, 0, 0
			}
			seenReq[t.ReqID] = true
		}
		// Picture cards to splice in AFTER the walk: inserting mid-loop would shift the
		// indices the loop is iterating over.
		var gen []transcript.PendingImage
		for pi := range t.Parts {
			if (t.Parts[pi].Kind == "question" || t.Parts[pi].Kind == "plan") && t.Parts[pi].QID != "" {
				a := answers[t.Parts[pi].QID]
				t.Parts[pi].Answer = a.Text
				if t.Parts[pi].Kind == "plan" {
					t.Parts[pi].Answer = planAnswerHead(a.Text) // drop the plan body the approval result repeats in full
					t.Parts[pi].Errored = a.Errored
					if t.Parts[pi].Plan == "" {
						t.Parts[pi].Plan = a.plan
					}
					if t.Parts[pi].Plan == "" && t.Parts[pi].Answer == "" && !keepOpenPlans {
						t.Parts[pi] = bodilessPlanTrace(t.Parts[pi].QID)
					}
				}
				if t.Parts[pi].Kind == "question" {
					t.Parts[pi].Declined = a.Declined
				}
			}
			// A generated image becomes a picture card right after the tool trace that made
			// it (ADR 0069). The result may not be in this window yet — claude writes the
			// tool_use immediately and the tool_result ~30 s later — in which case nothing is
			// appended here and the /messages handler holds the cursor short of this line so
			// the turn comes back once the file exists.
			if all && t.Parts[pi].Kind == "tool" && t.Parts[pi].Output == "" && t.Parts[pi].CallID != "" {
				t.Parts[pi].Output = transcript.CapOutput(answers[t.Parts[pi].CallID].Text)
			}
			if t.Parts[pi].Kind == "tool" && t.Parts[pi].QID != "" {
				if result := answers[t.Parts[pi].QID].Text; result != "" {
					// The call is SETTLED, whether or not it produced a file. Dropping the id
					// is what releases the cursor hold below: a refusal has no picture coming,
					// and holding for one would re-send the same turn on every poll forever.
					t.Parts[pi].QID = ""
					if img, ok := transcript.GeneratedImagePart(t.Parts[pi].Tool, result); ok {
						gen = append(gen, transcript.PendingImage{At: pi, Part: img})
					}
				}
			}
			if t.Parts[pi].Kind == "delegation" && t.Parts[pi].QID != "" {
				if result := answers[t.Parts[pi].QID].Text; result != "" {
					t.Parts[pi].Output = transcript.CapOutput(result)
					// Only foreground delegations retain QID; their tool_result is final.
					t.Parts[pi].Status = "completed"
				}
			}
		}
		t.Parts = transcript.SplicePendingImages(t.Parts, gen)
		turns = append(turns, t)
		if budget += len(t.Text); capped && budget > 1<<20 { // cap a single response at 1 MiB (newest kept)
			break
		}
	}
	for l, r := 0, len(turns)-1; l < r; l, r = l+1, r-1 {
		turns[l], turns[r] = turns[r], turns[l]
	}
	return turns
}

// PendingGeneratedImageLine reports the LOWEST line index holding a generate_image tool call
// that is still UNSETTLED — its tool_result had not been written when this window was parsed,
// so there is neither a picture nor a refusal yet. A call that came back empty-handed keeps no
// id (CollectTurns clears it), so a failure is never waited on.
//
// The /messages handler holds the cursor short of it, exactly as it does for a pending
// question, so the turn is re-sent once the result exists. Without that hold the card would
// never appear: claude writes the tool_use line at call time and the tool_result ~30 s later,
// on a line that is a tool-result-only user message and therefore not a turn of its own, so
// nothing would ever bring the earlier turn back. -1 means nothing is waiting.
func PendingGeneratedImageLine(turns []transcript.Turn) int {
	hold := -1
	for _, t := range turns {
		for _, p := range t.Parts {
			if p.Kind != "tool" || p.QID == "" || !mcpreg.IsAFToolName(p.Tool, transcript.GenerateImageTool) {
				continue
			}
			if hold < 0 || t.Idx < hold {
				hold = t.Idx
			}
		}
	}
	return hold
}

// lineOrigin is claude's own `origin` object: who this line came from, when it did not
// come from the keyboard. `kind:"peer"` marks a line another session wrote into this one over
// claude's OWN cross-session channel (ListAgents / SendMessage, `/tmp/cc-socks/<pid>.sock`) —
// docs/log/58 §58.16.
//
// That route is not AF's `send_to_peer_session`: it passes through neither the envelope nor the
// instruction ledger. AF's design decision was to block it, but on claude 2.1.251 it punches
// through the env blocking and is in fact open (measured). Blocked or not, the job here is to
// SHOW whatever arrives while it is open — otherwise "the agent acted on an instruction neither
// the user nor the operator sent" happens in silence.
type lineOrigin struct {
	Kind string `json:"kind"` // "peer" | "human" | ""
	Name string `json:"name"` // the sender's claude --name (i.e. the AF label)
	Body string `json:"body"` // exactly what the sender wrote, without the wrapper
}

// peer reports whether this line was written by another session.
func (o lineOrigin) peer() bool { return o.Kind == "peer" }

// text is the body to display. `body` wins because the line itself is wrapped in delivery
// packaging — `Another Claude session sent a message:\n<cross-session-message …>` — and there is
// no point making a human read that. On a version that carries no body, show the packaging too:
// far better than showing nothing.
func (o lineOrigin) text(fallback string) string {
	if b := strings.TrimSpace(o.Body); b != "" {
		return b
	}
	return strings.TrimSpace(fallback)
}

// sender is the name shown on the peer badge. `origin.name` is the sender's `--name`, i.e. the
// AF label, so when a session name can be read back out of it that is what goes on the badge —
// the only identifier the user can match against the list or the rail. When it cannot be read
// back (a claude started elsewhere, an old label), strip the tag off the label and show the rest.
// On "" the Console falls back to its own "another session" wording.
func (o lineOrigin) sender() string {
	if n := session.LabelSessionName(o.Name); n != "" {
		return n
	}
	return session.StripLabel(o.Name)
}

// parseTurn builds a transcript.Turn from a transcript line. ok is false for lines that
// carry nothing displayable: tool_result-only user turns, summaries, the Remote
// Control bridge-session line, and meta entries (isMeta) — except a peer message, which
// claude records as isMeta and which is the one meta line a human must see.
func parseTurn(line []byte, idx int) (transcript.Turn, bool) {
	var ev struct {
		Type      string `json:"type"`
		Timestamp string `json:"timestamp"`
		// UUID is the line's own id in claude's uuid/parentUuid DAG. It is the fork
		// anchor (docs/log/55): claude's own --fork-session rewrites only sessionId and
		// leaves uuid/parentUuid untouched (measured), so a message keeps the same uuid
		// across branches — it is a durable handle, unlike the line index.
		UUID             string `json:"uuid"`
		IsMeta           bool   `json:"isMeta"`
		IsSidechain      bool   `json:"isSidechain"`
		IsCompactSummary bool   `json:"isCompactSummary"`
		GitBranch        string `json:"gitBranch"`
		Cwd              string `json:"cwd"`
		// The API response this row belongs to. claude writes one response as several rows
		// (thinking, text, each tool_use) and repeats the response's FINAL usage on every
		// one of them, so CollectTurns keeps the usage on one row per requestId — see
		// transcript.Turn.ReqID.
		RequestID string `json:"requestId"`
		// The three fields of a synthesized API-error record (errors.go). abort.go reads the
		// same fields for its abort decision, but it asks "did the turn die", while this asks
		// "how is it rendered" — different questions, so each keeps its own reader.
		IsAPIError     bool   `json:"isApiErrorMessage"`
		APIErrorStatus int    `json:"apiErrorStatus"`
		Error          string `json:"error"`
		// A type:"system" record's kind and severity, and its bare-string body (cliWarning).
		Subtype       string `json:"subtype"`
		Level         string `json:"level"`
		SystemContent string `json:"content"`
		Attachment    struct {
			Type   string     `json:"type"`
			Prompt string     `json:"prompt"`
			Origin lineOrigin `json:"origin"`
		} `json:"attachment"`
		// Origin sits on the user line itself when the CLI injected it on someone
		// else's behalf — claude's own cross-session channel is the only producer
		// seen so far. See lineOrigin.
		Origin  lineOrigin `json:"origin"`
		Message struct {
			Model   string          `json:"model"`
			Content json.RawMessage `json:"content"`
			Usage   struct {
				InputTokens              int `json:"input_tokens"`
				OutputTokens             int `json:"output_tokens"`
				CacheReadInputTokens     int `json:"cache_read_input_tokens"`
				CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			} `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return transcript.Turn{}, false
	}
	// An incoming message from another session over claude's own cross-session channel. This is
	// the shape it takes when the receiver is IDLE: `type:"user"` + `isMeta:true` +
	// `origin.kind:"peer"`. It must be caught BEFORE the isMeta gate — placed after it, the line
	// below drops it. That was the real cause of "sent but never arrived": the CLI had it and
	// only the mirror threw it away (docs/log/58 §58.16).
	//
	// No AnchorID, for the same reason as queued_command below plus isMeta: forkat.go's cutIndex
	// explicitly refuses isMeta lines, so handing it a uuid offers a "fork from here" affordance
	// that always ends in 400.
	peerTurn := func(o lineOrigin, txt string) (transcript.Turn, bool) {
		if txt == "" {
			return transcript.Turn{}, false
		}
		return transcript.Turn{
			Role: "user", Parts: []transcript.Part{{Kind: "text", Text: txt}}, Text: txt,
			Source: transcript.SourcePeer, PeerFrom: o.sender(),
			Idx: idx, TS: ev.Timestamp, Sidechain: ev.IsSidechain, Branch: ev.GitBranch, Cwd: ev.Cwd,
		}, true
	}
	if ev.Type == "user" && ev.Origin.peer() {
		return peerTurn(ev.Origin, ev.Origin.text(promptText(ev.Message.Content)))
	}
	if ev.IsMeta {
		return transcript.Turn{}, false
	}
	// A prompt sent INTO a running turn (steering) is never logged as a user line —
	// claude (≥2.1.207 observed) records only an attachment/queued_command event when it
	// injects the queued text. Surface it as the user turn it is, or the mirror never
	// shows mid-run prompts.
	//
	// Origin distinguishes WHO queued it. A human interruption and a peer message that arrived
	// while the receiver was BUSY (the same queued_command, carrying `origin.kind:"peer"`) meet
	// here. Only the first was let through, so a message sent to a busy session vanished from the
	// screen entirely — a worked example of "never seen it" not meaning "cannot happen"
	// (docs/log/58 §58.16).
	if ev.Type == "attachment" {
		a := ev.Attachment
		txt := a.Origin.text(unwrapPasted(a.Prompt))
		if a.Type != "queued_command" || txt == "" ||
			(a.Origin.Kind != "" && a.Origin.Kind != "human" && !a.Origin.peer()) {
			return transcript.Turn{}, false
		}
		if a.Origin.peer() {
			return peerTurn(a.Origin, txt)
		}
		// No AnchorID (docs/log/55). This line is type:"attachment", and the fork-point check
		// (forkat.go's cutIndex) accepts only type:"user" lines, so handing it a uuid offers a
		// "fork from here" affordance that always ends in 400 ("cannot fork from an agent's
		// message"). An interruption is injected mid-turn, between a tool_use and its
		// tool_result, so a fork cutting just before it cannot exist in the first place — not
		// offering the affordance is the right answer.
		return transcript.Turn{
			Role: "user", Parts: []transcript.Part{{Kind: "text", Text: txt}}, Text: txt,
			Idx: idx, TS: ev.Timestamp, Sidechain: ev.IsSidechain, Branch: ev.GitBranch, Cwd: ev.Cwd,
		}, true
	}
	if ev.Type == "system" {
		w, ok := cliWarningOf(ev.Subtype, ev.Level, ev.SystemContent)
		if !ok {
			return transcript.Turn{}, false
		}
		// No AnchorID: forkat.go's cutIndex accepts only type:"user" lines.
		return transcript.Turn{
			Role: "assistant", Parts: []transcript.Part{w.part()}, Text: w.summary(),
			Idx: idx, TS: ev.Timestamp, Sidechain: ev.IsSidechain, Branch: ev.GitBranch, Cwd: ev.Cwd,
		}, true
	}
	if ev.Type != "user" && ev.Type != "assistant" {
		return transcript.Turn{}, false
	}
	var parts []transcript.Part
	var text string
	if ev.Type == "assistant" && ev.IsAPIError {
		// A failed turn is not an answer. As a text part it would render in the same bubble as a
		// normal answer, so it becomes a dedicated error part (errors.go). Text stays the flat
		// `[error] …` form the other agents use — copy, get_session_output and the chat bridge
		// all read that.
		e := apiError{msg: contentText(ev.Message.Content), kind: ev.Error, status: ev.APIErrorStatus}
		parts, text = []transcript.Part{e.part()}, e.summary()
	} else if ev.Type == "assistant" {
		parts, text = assistantParts(ev.Message.Content)
	} else if t := promptText(ev.Message.Content); t != "" {
		parts, text = []transcript.Part{{Kind: "text", Text: t}}, t
	}
	if len(parts) == 0 {
		return transcript.Turn{}, false
	}
	t := transcript.Turn{
		Role: ev.Type, Parts: parts, Text: text, Idx: idx, TS: ev.Timestamp,
		Sidechain: ev.IsSidechain, Branch: ev.GitBranch, Cwd: ev.Cwd,
		Compact: ev.IsCompactSummary, AnchorID: ev.UUID,
	}
	if ev.Type == "assistant" {
		u := ev.Message.Usage
		// Route and Billing stay empty on purpose (ADR 0128 decision 8). The line carries only
		// token counts and service_tier, which is a rate class and says nothing about who pays;
		// no field says whether the login was OAuth or an API key, or whether the call drew on
		// usage credits. The only other evidence is the current credentials file and
		// environment (authexpiry.go envToken), which the member may have switched since the call
		// and which a /login inside the pane changes under a running process — so a snapshot at
		// launch is not evidence either. Unresolved until the transcript carries a per-call signal.
		t.Model = ev.Message.Model
		t.ReqID = ev.RequestID
		t.InTok, t.OutTok = u.InputTokens, u.OutputTokens
		t.CacheRead, t.CacheCreate = u.CacheReadInputTokens, u.CacheCreationInputTokens
	}
	return t, true
}

// assistantParts walks an assistant message's content blocks in order, emitting a
// text part per text block, a thinking part per thinking block and a tool part per
// tool_use (other block types are skipped).
// It also returns the concatenated text (for copy). content is normally an array of
// blocks; a bare-string form is handled as a single text part.
func assistantParts(raw json.RawMessage) (parts []transcript.Part, text string) {
	if len(raw) == 0 {
		return nil, ""
	}
	if raw[0] != '[' {
		if s := contentText(raw); s != "" {
			return []transcript.Part{{Kind: "text", Text: s}}, s
		}
		return nil, ""
	}
	var blocks []struct {
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		Thinking string          `json:"thinking"`
		Name     string          `json:"name"`
		ID       string          `json:"id"`
		Input    json.RawMessage `json:"input"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return nil, ""
	}
	var sb strings.Builder
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if strings.TrimSpace(b.Text) == "" {
				continue
			}
			parts = append(parts, transcript.Part{Kind: "text", Text: b.Text})
			if sb.Len() > 0 {
				sb.WriteString("\n")
			}
			sb.WriteString(b.Text)
		case "thinking":
			// The summarized chain-of-thought claude prints in the terminal between tool
			// runs. On a long autonomous stretch it is the ONLY prose the agent writes, so
			// dropping it left the mirror showing tool traces alone while the terminal
			// narrated what was happening. Rendered as a collapsible thinking block, like
			// codex/opencode reasoning; it is not part of the answer, so it stays out of the
			// turn's Text (copy/TTS/translation/title all read that).
			//
			// Blocks with an empty body (a signature-only block, which claude writes
			// alongside the summarized one) carry nothing to read — skip them, or the turn
			// grows an empty disclosure.
			if strings.TrimSpace(b.Thinking) == "" {
				continue
			}
			parts = append(parts, transcript.Part{Kind: "thinking", Text: b.Thinking})
		case "tool_use":
			// Agent (Task in older Claude releases) delegates work to a sidechain.
			// Surface the delegation itself as a compact card; the child's raw
			// isSidechain turns are hidden by the Console's normal timeline.
			if b.Name == "Agent" || b.Name == "Task" {
				var in struct {
					Description     string `json:"description"`
					Prompt          string `json:"prompt"`
					SubagentType    string `json:"subagent_type"`
					Model           string `json:"model"`
					RunInBackground bool   `json:"run_in_background"`
				}
				if json.Unmarshal(b.Input, &in) == nil && (in.Description != "" || in.Prompt != "") {
					qid := b.ID
					if in.RunInBackground {
						// Claude returns a launch acknowledgement immediately, not the final
						// report. Do not mislabel that acknowledgement as completion.
						qid = ""
					}
					parts = append(parts, transcript.Part{
						Kind: "delegation", Tool: b.Name, Info: strings.TrimSpace(in.Description),
						Prompt: strings.TrimSpace(in.Prompt), AgentType: in.SubagentType,
						Model: in.Model, Status: "requested", QID: qid,
					})
					continue
				}
			}
			// AskUserQuestion becomes an answerable question block, not a faint trace.
			if b.Name == "AskUserQuestion" {
				if qs := parseQuestions(b.Input); len(qs) > 0 {
					parts = append(parts, transcript.Part{Kind: "question", Tool: b.Name, Questions: qs, QID: b.ID})
					continue
				}
			}
			// ExitPlanMode carries the plan Markdown — a plan block, openable in a pane.
			//
			// An input without the plan (the Write that makes the plan file shared this turn) still
			// is a plan block: collectTurns fills the body from the call's result, and a call
			// still undecided is settled against the whole file (SettleBodilessPlans).
			if b.Name == "ExitPlanMode" {
				var pin struct {
					Plan string `json:"plan"`
				}
				if json.Unmarshal(b.Input, &pin) == nil && (pin.Plan != "" || b.ID != "") {
					parts = append(parts, transcript.Part{Kind: "plan", Tool: b.Name, Plan: pin.Plan, QID: b.ID})
					continue
				}
			}
			// SendUserFile surfaces one or more files the agent wants shown — a file
			// panel, each entry openable in its own pane. Paths (raw here — absolute or
			// cwd-relative) are resolved to browse-root-relative by the HTTP handler,
			// which knows the browse root and the turn's cwd.
			if b.Name == "SendUserFile" {
				var fin struct {
					Files   []string `json:"files"`
					Caption string   `json:"caption"`
				}
				if json.Unmarshal(b.Input, &fin) == nil {
					var files []string
					for _, f := range fin.Files {
						if f = strings.TrimSpace(f); f != "" {
							files = append(files, f)
						}
					}
					if len(files) > 0 {
						parts = append(parts, transcript.Part{Kind: "userfile", Tool: b.Name, Files: files, Caption: strings.TrimSpace(fin.Caption)})
						continue
					}
				}
			}
			part := transcript.Part{Kind: "tool", Tool: b.Name, Info: toolInfo(b.Name, b.Input), CallID: b.ID}
			part.Command = bashCommand(b.Name, b.Input, part.Info)
			if f, es := toolEdits(b.Name, b.Input); len(es) > 0 {
				part.File, part.Edits = f, es
			}
			// af's generate_image (ADR 0069) produced a file, but the path is in the tool
			// RESULT, which lands on a later line. Keep the tool_use id so CollectTurns can
			// pair them up and append the picture as a userfile part.
			if mcpreg.IsAFToolName(b.Name, transcript.GenerateImageTool) {
				part.QID = b.ID
			}
			parts = append(parts, part)
		}
	}
	return parts, strings.TrimSpace(sb.String())
}

// InteractionAnswer is one interaction tool's resolved tool_result: the text (a picked
// label, free text, or a delegation's capped output) plus whether it was a DECLINE —
// claude's own "The user doesn't want to proceed… wants to clarify these questions" /
// "(No answer provided)" rejection boilerplate (an Escape/interrupt out of the
// AskUserQuestion modal, e.g. docs/build/92 §92.1.3's preview free-text bug) — rather than a
// genuine answer. Declined is only ever set for kind=question: ExitPlanMode already has
// its own text-heuristic outcome classification (planDecision.ts isRejected), and a
// delegation's tool_result is its output, not an answer to decline.
type InteractionAnswer struct {
	Text     string `json:"text"`
	Declined bool   `json:"declined,omitempty"`
	// Errored is the result's is_error, read for plan calls (see transcript.Part.Errored);
	// CollectInteractionAnswers sets it for those alone.
	Errored bool `json:"errored,omitempty"`
	// plan is the plan body the result record carries beside its content (toolUseResult.plan),
	// set only by the window-local collectAnswers. It stays out of the wire form: the whole-file
	// map is sent on every poll and a plan runs to tens of kilobytes.
	plan string
	// EditedPlan is the body of a plan the user edited in the dialog, set only by
	// CollectInteractionAnswers and only for a call recorded without a plan. A card of such a call
	// can be holding the hook's unedited text (SettleBodilessPlans), and the client patches it with
	// this. Edits are rare, so it does not bring the whole-file map's plan bodies back.
	EditedPlan string `json:"editedPlan,omitempty"`
}

// isDeclinedAnswer recognizes claude's AskUserQuestion decline boilerplate, surfaced as
// an is_error tool_result. Matched on content (not is_error alone) because other tools
// also return is_error for unrelated reasons.
//
// TWO wordings, and which one you get depends on HOW the modal was left (measured 2026-08-31):
//   - "(No answer provided)" — the "wants to clarify" template, per question. Leaving the
//     modal itself ("Chat about this").
//   - "The tool use was rejected" — the generic tool-rejection template, which is what the
//     Console's Cancel produces (it interrupts the turn, so claude reports the tool as
//     rejected rather than the question as unanswered).
//
// Only the first was matched until now, so a question cancelled from the Console badged
// Answered (mirror.answered) and printed that English boilerplate where the user's answer goes.
func isDeclinedAnswer(text string, isErr bool) bool {
	return isErr && (strings.Contains(text, "(No answer provided)") ||
		strings.Contains(text, "The tool use was rejected"))
}

// collectAnswers maps each tool_use id to the text of its tool_result — used to show
// which option an answered AskUserQuestion resolved to. Best-effort: the answer text
// is whatever text the tool_result carried (a selected label, or a free-text reply).
func collectAnswers(lines [][]byte) map[string]InteractionAnswer {
	out := map[string]InteractionAnswer{}
	for _, ln := range lines {
		var ev struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(ln, &ev) != nil || len(ev.Message.Content) == 0 || ev.Message.Content[0] != '[' {
			continue
		}
		var blocks []struct {
			Type      string          `json:"type"`
			ToolUseID string          `json:"tool_use_id"`
			IsError   bool            `json:"is_error"`
			Content   json.RawMessage `json:"content"`
		}
		if json.Unmarshal(ev.Message.Content, &blocks) != nil {
			continue
		}
		results := 0
		for _, b := range blocks {
			if b.Type == "tool_result" {
				results++
			}
		}
		recordPlan := recordResultPlan(ln, results)
		for _, b := range blocks {
			if b.Type == "tool_result" && b.ToolUseID != "" {
				t := contentText(b.Content)
				plan := resultPlan(recordPlan, t)
				if t != "" {
					out[b.ToolUseID] = InteractionAnswer{Text: t, Declined: isDeclinedAnswer(t, b.IsError), Errored: b.IsError, plan: plan}
				} else if plan != "" {
					out[b.ToolUseID] = InteractionAnswer{plan: plan}
				}
			}
		}
	}
	return out
}

// turnEndedAt reports whether the transcript line is the end of a turn: the final response of
// claude's own thread (stop_reason end_turn) or a synthetic API error. A claude that returned to its
// prompt with a plan dialog's result unwritten is not waiting for a decision any more.
func turnEndedAt(ln []byte) bool {
	if !bytes.Contains(ln, []byte(`"end_turn"`)) && !bytes.Contains(ln, []byte(`"isApiErrorMessage"`)) {
		return false
	}
	var r abortRecord
	if json.Unmarshal(ln, &r) != nil || r.Type != "assistant" || r.IsSidechain {
		return false
	}
	return r.IsAPIError || r.Message.StopReason == "end_turn"
}

// recordResultPlan is the record's structured plan. toolUseResult belongs to the record, not to one
// of its results, so it is read only when the record has a single result to give it to.
func recordResultPlan(ln []byte, results int) string {
	if results != 1 {
		return ""
	}
	return toolUseResultPlan(ln)
}

// resultPlan is the plan body one result carries: the record's structured one, or else the copy the
// approval text repeats under its header. "" for neither.
func resultPlan(recordPlan, text string) string {
	if recordPlan != "" {
		return recordPlan
	}
	return planBodyFromResult(text)
}

// planBodyFromResult is the plan Markdown an approval result carries under its header (the text
// planAnswerHead cuts off), "" when it carries none.
func planBodyFromResult(s string) string {
	if m := planBodyMarker.FindStringIndex(s); m != nil {
		return strings.TrimSpace(s[m[1]:])
	}
	return ""
}

// bodilessPlanTrace is the tool line an ExitPlanMode call is shown as when it has no plan block to
// be: the call is not decided and no plan text is known.
func bodilessPlanTrace(id string) transcript.Part {
	return transcript.Part{Kind: "tool", Tool: "ExitPlanMode", Info: toolInfo("ExitPlanMode", json.RawMessage(`{}`)), CallID: id}
}

// HookPlan is the plan the ExitPlanMode hook recorded as waiting for a decision: the call it names
// and the Markdown it was given. The zero value is "none", or a record that names no call.
type HookPlan struct {
	Call, Text string
}

// SettleBodilessPlans finishes what collectTurns left open for the plan blocks whose call was
// recorded with no plan (CollectTurnsHiding): it reads lines, the whole transcript, where the window
// held neither the result nor, on a backward page, anything after the call.
//
//   - a result with a plan: the block gets its body and its verdict;
//   - a result without one: the block stays, with its verdict alone;
//   - no result, with the cursor able to stay (canHold: a live session, a poll that consumes its
//     cursor) in a window that reaches the newest line, and the call still open (PlanCall, and no
//     turn ended after it): the block is taken out, since the pending card is the one to show,
//     the turns after it are held back with it so the card comes back in its own place, and hold is
//     the line the cursor must stay at, so the turn returns with its result. Without the hold a poll
//     that ends before the decision moves past the call and the later one starts at the result line;
//   - no result where the cursor cannot stay, the call still open in the same sense and named by
//     hook: the block with the hook's text and no verdict. Its QID is what lets a later result reach
//     it, which a tool line has no way to do. hook is for lines the client never asks for again (a
//     backward page, a fork preview), where nothing strips the block;
//   - no result otherwise (a stopped session, no hook text, a call the conversation went on past or
//     a turn ended after): the ExitPlanMode tool line it used to be.
//
// It reads nothing when no block needs it.
func SettleBodilessPlans(turns []transcript.Turn, lines [][]byte, hi int, canHold bool, hook HookPlan) ([]transcript.Turn, int) {
	need := func(p transcript.Part) bool { return p.Kind == "plan" && p.Plan == "" && p.QID != "" }
	found := false
	for _, t := range turns {
		for _, p := range t.Parts {
			found = found || need(p)
		}
	}
	if !found {
		return turns, -1
	}
	answers := collectAnswers(lines)
	// Which unresolved calls are still open: one pass over the transcript for all of them.
	type openCall struct {
		PlanCall
		ended bool // a final response or a terminal error came after the call: its dialog is gone
	}
	var calls []*openCall
	holdable := canHold && hi == len(lines)
	seen := map[string]bool{}
	for _, t := range turns {
		for _, p := range t.Parts {
			a := answers[p.QID]
			if !need(p) || a.plan != "" || a.Text != "" || seen[p.QID] || !holdable && p.QID != hook.Call {
				continue
			}
			seen[p.QID] = true
			calls = append(calls, &openCall{PlanCall: PlanCall{ID: p.QID}})
		}
	}
	if len(calls) > 0 {
		// Each line is parsed once, however many calls are open.
		for _, ln := range lines {
			ended := turnEndedAt(ln)
			rec, ok := parsePlanRecord(ln)
			for _, c := range calls {
				if ok {
					c.apply(rec)
				}
				c.ended = c.ended || c.seen && ended
			}
		}
	}
	open := func(id string) bool {
		for _, c := range calls {
			if c.ID == id {
				return c.seen && !c.Closed && !c.ended
			}
		}
		return false
	}
	hold := -1
	out := make([]transcript.Turn, 0, len(turns))
	for _, t := range turns {
		parts := make([]transcript.Part, 0, len(t.Parts))
		withheld := false
		for _, p := range t.Parts {
			if !need(p) {
				parts = append(parts, p)
				continue
			}
			a := answers[p.QID]
			switch {
			case a.plan != "":
				p.Plan = a.plan
				p.Answer, p.Errored = planAnswerHead(a.Text), a.Errored
			case a.Text != "":
				p.Answer, p.Errored = planAnswerHead(a.Text), a.Errored
			case holdable && open(p.QID):
				withheld = true
				if hold < 0 || t.Idx < hold {
					hold = t.Idx
				}
				continue
			case p.QID == hook.Call && hook.Text != "" && open(p.QID):
				p.Plan = hook.Text
			default:
				p = bodilessPlanTrace(p.QID)
			}
			parts = append(parts, p)
		}
		if withheld && len(parts) == 0 {
			continue // the call was the whole message: no empty bubble where the card will come
		}
		t.Parts = parts
		out = append(out, t)
	}
	if hold >= 0 {
		// The client puts a turn it did not hold at the end, so the held one would come back after
		// the ones that followed it: send nothing past it until it is whole.
		kept := out[:0]
		for _, t := range out {
			if t.Idx <= hold {
				kept = append(kept, t)
			}
		}
		out = kept
	}
	return out, hold
}

// toolUseResultPlan is the plan body in a result record's top-level toolUseResult, "" when the
// record has none. claude records an ExitPlanMode call's input before the plan file exists when
// the Write and the call share a turn (2.1.351), so the call says {} and only this field, written
// when the call returns, holds the plan. A rejection's toolUseResult is not an object, which is
// why every parse failure reads as "none".
func toolUseResultPlan(ln []byte) string {
	if !bytes.Contains(ln, []byte(`"toolUseResult"`)) {
		return ""
	}
	var ev struct {
		ToolUseResult json.RawMessage `json:"toolUseResult"`
	}
	if json.Unmarshal(ln, &ev) != nil || len(ev.ToolUseResult) == 0 || ev.ToolUseResult[0] != '{' {
		return ""
	}
	var res struct {
		Plan string `json:"plan"`
	}
	if json.Unmarshal(ev.ToolUseResult, &res) != nil || strings.TrimSpace(res.Plan) == "" {
		return ""
	}
	return res.Plan
}

// CollectInteractionAnswers maps the tool_use id of each INTERACTION tool
// (AskUserQuestion, ExitPlanMode, and foreground Agent/Task delegations) to the text of
// its tool_result, scanning the WHOLE transcript (like CollectTasks/CollectQueued).
//
// CollectTurns resolves answers only within the emitted window, which breaks for these
// tools specifically: claude writes their tool_use at ASK time and the tool_result lands
// later — in a live increment or backward page that no longer re-emits the question/plan/
// delegation turn (the Console's append-only merge then keeps it forever unanswered). The
// Console patches the answer onto the already-held turn by qid using this map. Only these
// tools are included (not every tool_result) so the payload stays small — a Bash/Read
// round-trip resolves within its own turn and never needs a late patch. Delegation outputs
// are capped like CollectTurns; question/plan answers are small and kept whole. A plan call whose
// result has no text is listed with an empty one: hidePendingInteraction reads presence as "the
// dialog is closed", and the Console skips an empty text.
func CollectInteractionAnswers(lines [][]byte) map[string]InteractionAnswer {
	f := newAnswersFold()
	for _, ln := range lines {
		f.add(ln)
	}
	return f.out
}

// answersFold is CollectInteractionAnswers one line at a time.
type answersFold struct {
	interactive map[string]bool // qid the Console may need to patch later
	delegation  map[string]bool // subset whose value is a (capped) delegation output
	question    map[string]bool // subset that can be Declined (AskUserQuestion only)
	plan        map[string]bool // subset whose result embeds the approved plan body
	bodiless    map[string]bool // subset of plan recorded with no plan in its input
	out         map[string]InteractionAnswer
}

func newAnswersFold() *answersFold {
	return &answersFold{interactive: map[string]bool{}, delegation: map[string]bool{}, question: map[string]bool{},
		plan: map[string]bool{}, bodiless: map[string]bool{}, out: map[string]InteractionAnswer{}}
}

func (f *answersFold) add(ln []byte) {
	var ev struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(ln, &ev) != nil || len(ev.Message.Content) == 0 || ev.Message.Content[0] != '[' {
		return
	}
	var blocks []struct {
		Type      string          `json:"type"`
		Name      string          `json:"name"`
		ID        string          `json:"id"`
		ToolUseID string          `json:"tool_use_id"`
		IsError   bool            `json:"is_error"`
		Input     json.RawMessage `json:"input"`
		Content   json.RawMessage `json:"content"`
	}
	if json.Unmarshal(ev.Message.Content, &blocks) != nil {
		return
	}
	results := 0
	for _, b := range blocks {
		if b.Type == "tool_result" {
			results++
		}
	}
	// tool_use precedes its tool_result in the transcript, so a single in-order pass
	// registers the interaction qid before its answer line is reached.
	for _, b := range blocks {
		switch b.Type {
		case "tool_use":
			switch b.Name {
			case "AskUserQuestion", "ExitPlanMode":
				if b.ID != "" {
					f.interactive[b.ID] = true
					if b.Name == "AskUserQuestion" {
						f.question[b.ID] = true
					} else {
						f.plan[b.ID] = true
						var in struct {
							Plan string `json:"plan"`
						}
						if json.Unmarshal(b.Input, &in) != nil || in.Plan == "" {
							f.bodiless[b.ID] = true
						}
					}
				}
			case "Agent", "Task":
				// Only foreground delegations get a final tool_result (a background one
				// returns just a launch ack); mirror assistantParts' QID gating.
				var in struct {
					RunInBackground bool `json:"run_in_background"`
				}
				if b.ID != "" && json.Unmarshal(b.Input, &in) == nil && !in.RunInBackground {
					f.interactive[b.ID] = true
					f.delegation[b.ID] = true
				}
			}
		case "tool_result":
			if b.ToolUseID != "" && f.interactive[b.ToolUseID] {
				if t := contentText(b.Content); t != "" {
					if f.delegation[b.ToolUseID] {
						t = transcript.CapOutput(t)
					}
					edited := ""
					if f.plan[b.ToolUseID] {
						notePlanVerdict(b.ToolUseID, t, b.IsError) // drift canary (plan_verdict.go)
						if f.bodiless[b.ToolUseID] && planWasEdited(t) {
							edited = resultPlan(recordResultPlan(ln, results), t)
						}
						t = planAnswerHead(t) // drop the plan body the approval result repeats in full
					}
					f.out[b.ToolUseID] = InteractionAnswer{
						Text:       t,
						Declined:   f.question[b.ToolUseID] && isDeclinedAnswer(t, b.IsError),
						Errored:    f.plan[b.ToolUseID] && b.IsError,
						EditedPlan: edited,
					}
				} else if f.plan[b.ToolUseID] {
					f.out[b.ToolUseID] = InteractionAnswer{}
				}
			}
		}
	}
}

// SettledAt reports WHEN the most recent AskUserQuestion / ExitPlanMode DECISION landed
// in the transcript — the instant that modal closed, whether it was answered, rejected or
// interrupted (all three write a tool_result). Zero when the transcript holds no decided
// one of that kind.
//
// Whole-transcript, like CollectInteractionAnswers, and for the same reason: the caller
// (sweepSettledPending) must be able to tell that a modal is gone even when its line left
// the emitted window long ago — that is exactly the case the windowed de-duplication
// cannot see.
func SettledAt(lines [][]byte) Settled {
	f := newSettledFold()
	for _, ln := range lines {
		f.add(ln)
	}
	return f.at
}

// Settled is when the last decision of each kind landed; zero for none.
type Settled struct{ Question, Plan time.Time }

// settledFold is SettledAt one line at a time.
type settledFold struct {
	qids, pids map[string]bool
	at         Settled
}

func newSettledFold() *settledFold {
	return &settledFold{qids: map[string]bool{}, pids: map[string]bool{}}
}

func (f *settledFold) add(ln []byte) {
	// Cheap prefilter: only an interaction tool_use line or a tool_result line can
	// move either watermark, and this runs over the whole transcript on every poll.
	asks := bytes.Contains(ln, []byte(`"AskUserQuestion"`)) || bytes.Contains(ln, []byte(`"ExitPlanMode"`))
	if !asks && !bytes.Contains(ln, []byte(`"tool_result"`)) {
		return
	}
	var ev struct {
		Timestamp string `json:"timestamp"`
		Message   struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(ln, &ev) != nil || len(ev.Message.Content) == 0 || ev.Message.Content[0] != '[' {
		return
	}
	var blocks []struct {
		Type      string `json:"type"`
		Name      string `json:"name"`
		ID        string `json:"id"`
		ToolUseID string `json:"tool_use_id"`
	}
	if json.Unmarshal(ev.Message.Content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		switch b.Type {
		case "tool_use":
			if b.ID == "" {
				continue
			}
			switch b.Name {
			case "AskUserQuestion":
				f.qids[b.ID] = true
			case "ExitPlanMode":
				f.pids[b.ID] = true
			}
		case "tool_result":
			if !f.qids[b.ToolUseID] && !f.pids[b.ToolUseID] {
				continue
			}
			ts, err := time.Parse(time.RFC3339, ev.Timestamp)
			if err != nil {
				continue // no usable clock on this line: leave the watermark alone
			}
			if f.qids[b.ToolUseID] && ts.After(f.at.Question) {
				f.at.Question = ts
			}
			if f.pids[b.ToolUseID] && ts.After(f.at.Plan) {
				f.at.Plan = ts
			}
		}
	}
}

// ToolResultWindow reports whether the transcript holds a result and the time interval
// [at, before) described by its timestamp. A result closes the call even if the timestamp is
// missing or invalid. Both times are zero in that case.
func ToolResultWindow(lines [][]byte, toolUseID string) (at, before time.Time, found bool) {
	if toolUseID == "" {
		return time.Time{}, time.Time{}, false
	}
	want := []byte(toolUseID)
	for _, ln := range lines {
		// Cheap prefilter: this runs over the whole transcript on every poll with a payload.
		if !bytes.Contains(ln, want) || !bytes.Contains(ln, []byte(`"tool_result"`)) {
			continue
		}
		var ev struct {
			Type      string          `json:"type"`
			Timestamp json.RawMessage `json:"timestamp"`
			Message   struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(ln, &ev) != nil || ev.Type != "user" || len(ev.Message.Content) == 0 || ev.Message.Content[0] != '[' {
			continue
		}
		var blocks []struct {
			Type      string `json:"type"`
			ToolUseID string `json:"tool_use_id"`
		}
		if json.Unmarshal(ev.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type != "tool_result" || b.ToolUseID != toolUseID {
				continue
			}
			var stamp string
			if json.Unmarshal(ev.Timestamp, &stamp) != nil {
				return time.Time{}, time.Time{}, true
			}
			at, before := transcriptTimeWindow(stamp)
			return at, before, true
		}
	}
	return time.Time{}, time.Time{}, false
}

// safetyDenial is how claude words the result of a call its own safety check denied.
const safetyDenial = "Permission for this command was denied"

// ToolResultSince looks for a call's result written after t, from the end of the log: it stops at
// the first record from well before t, so a poll does not walk the whole conversation. denied says
// claude's safety check refused the call, which means the call had a permission prompt of its own.
func ToolResultSince(lines [][]byte, toolUseID string, t time.Time) (denied, found bool) {
	if toolUseID == "" {
		return false, false
	}
	// Records of one moment are not written in the exact order of their stamps.
	floor := t.Add(-time.Minute)
	for _, ln := range slices.Backward(lines) {
		var ev struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
			Message   struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(ln, &ev) != nil {
			continue
		}
		at, err := time.Parse(time.RFC3339, ev.Timestamp)
		if err != nil {
			continue
		}
		if at.Before(floor) {
			return false, false
		}
		if ev.Type != "user" || !at.After(t) {
			continue
		}
		var blocks []struct {
			Type      string          `json:"type"`
			ToolUseID string          `json:"tool_use_id"`
			IsError   bool            `json:"is_error"`
			Content   json.RawMessage `json:"content"`
		}
		if json.Unmarshal(ev.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type == "tool_result" && b.ToolUseID == toolUseID {
				var text string
				return b.IsError && json.Unmarshal(b.Content, &text) == nil && strings.HasPrefix(text, safetyDenial), true
			}
		}
	}
	return false, false
}

func transcriptTimeWindow(stamp string) (at, before time.Time) {
	at, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return time.Time{}, time.Time{}
	}
	// A timestamp cannot order events within its final printed unit.
	precision := time.Second
	if fraction := strings.IndexAny(stamp, ".,"); fraction >= 0 {
		for i := fraction + 1; i < len(stamp) && precision > time.Nanosecond; i++ {
			if stamp[i] < '0' || stamp[i] > '9' {
				break
			}
			precision /= 10
		}
	}
	return at, at.Add(precision)
}

// PlanCall is what a conversation shows of the ExitPlanMode call ID. Add takes its lines in order.
//
// While a plan's dialog is up claude adds neither another plan nor a prompt to the conversation, so
// either one after the call closes it: a claude that ended with the dialog open never wrote a result.
// A prompt is a record promptShapedUserLine accepts; the call's own tool_result closes it as well.
type PlanCall struct {
	ID     string
	Latest string // the id of the last such call, "" without one
	Closed bool   // the call has a result, or the conversation went on after it
	seen   bool

	progressBefore  time.Time
	untimedProgress bool
}

func (c *PlanCall) Add(ln []byte) {
	if rec, ok := parsePlanRecord(ln); ok {
		c.apply(rec)
	}
}

// planRecord is what one transcript line says to a PlanCall. It is apart from apply so that a caller
// following several calls parses the line once.
type planRecord struct {
	prompt bool      // a record something typed into the composer could have written
	before time.Time // the upper end of the record's timestamp, zero without a readable one
	blocks []planBlock
	typ    string
}

type planBlock struct {
	Type      string `json:"type"`
	Name      string `json:"name"`
	ID        string `json:"id"`
	ToolUseID string `json:"tool_use_id"`
}

// parsePlanRecord reads ln for a PlanCall, ok=false when it has nothing to say to one.
func parsePlanRecord(ln []byte) (planRecord, bool) {
	if !bytes.Contains(ln, []byte(`"user"`)) && !bytes.Contains(ln, []byte(`"ExitPlanMode"`)) {
		return planRecord{}, false
	}
	var ev struct {
		Type        string          `json:"type"`
		IsSidechain bool            `json:"isSidechain"`
		Timestamp   json.RawMessage `json:"timestamp"`
		Message     struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(ln, &ev) != nil || ev.IsSidechain || len(ev.Message.Content) == 0 {
		return planRecord{}, false
	}
	rec := planRecord{typ: ev.Type}
	// A prompt is what something typed into the composer could have written. A record claude writes
	// itself (isMeta, a task notification) can land while the dialog is up and proves nothing: it
	// neither closes the call nor stands for a prompt that could have replaced the hook's.
	rec.prompt = ev.Type == "user" && promptShapedUserLine(ln)
	if json.Unmarshal(ev.Message.Content, &rec.blocks) != nil {
		rec.blocks = nil // a prompt's content is a plain string
	}
	// Only a prompt or a plan call reads the time, and most lines are neither.
	if rec.prompt || slices.ContainsFunc(rec.blocks, rec.isPlanCall) {
		var stamp string
		_ = json.Unmarshal(ev.Timestamp, &stamp)
		_, rec.before = transcriptTimeWindow(stamp)
	}
	return rec, true
}

func (r planRecord) isPlanCall(b planBlock) bool {
	return r.typ == "assistant" && b.Type == "tool_use" && b.Name == "ExitPlanMode"
}

func (c *PlanCall) apply(rec planRecord) {
	if rec.prompt {
		c.noteProgress(rec.before)
		c.Closed = c.Closed || c.seen
	}
	for _, b := range rec.blocks {
		switch {
		case rec.isPlanCall(b):
			c.Latest = b.ID
			c.Closed = c.Closed || c.seen && b.ID != c.ID
			c.seen = c.seen || b.ID == c.ID
			c.noteProgress(rec.before)
		case rec.typ == "user" && b.Type == "tool_result":
			c.Closed = c.Closed || b.ToolUseID == c.ID
		}
	}
}

func (c *PlanCall) noteProgress(before time.Time) {
	c.untimedProgress = c.untimedProgress || before.IsZero()
	if before.After(c.progressBefore) {
		c.progressBefore = before
	}
}

// PlanCallState reads what the session's files prove of the ExitPlanMode call id: closed, when any
// of them shows that; open, when all were read whole and it is the last such call of the live
// conversation or the current hook supplies a call claude has yet to write. Both false: no proof.
func PlanCallState(sid, id string) (open, closed bool) {
	if id == "" {
		return false, false
	}
	hookAt, haveHookTime := status.PendingPlanAt(sid)
	paths, whole := everyJSONL(sid)
	live, latest := false, ""
	seen, progressed := false, false
	for _, p := range paths {
		c := PlanCall{ID: id}
		conversation, read := c.addFile(p)
		if c.Closed {
			return false, true
		}
		whole = whole && read
		seen = seen || c.seen
		progressed = progressed || c.untimedProgress || c.progressBefore.After(hookAt)
		if !live && conversation {
			live, latest = true, c.Latest
		}
	}
	if !whole || !live {
		return false, false
	}
	if seen {
		return latest == id, false
	}
	// Some claude runs hold the tool_use back until the dialog closes. The current hook
	// can supply its ID, provided no intervening prompt or plan could have replaced it.
	return haveHookTime && !progressed && status.PendingPlanID(sid) == "call:"+id, false
}

// What PlanCallState reads of one file, and of one line in it, which is held in memory. The read goes
// on after its caller gave up on it, so it must not be able to exhaust the Agent's memory.
var (
	planCallFileMax int64 = 1 << 30
	planCallLineMax       = 32 << 20
)

// addFile adds the file's lines one at a time. whole=false: not all of it was read, or a record in it
// is broken or unfinished.
func (c *PlanCall) addFile(p string) (conversation, whole bool) {
	f, err := os.Open(p)
	if err != nil {
		return false, false
	}
	defer f.Close()
	limited := &io.LimitedReader{R: f, N: planCallFileMax}
	r := bufio.NewReaderSize(limited, 64<<10)
	whole = true
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) > planCallLineMax {
			return conversation, false
		}
		line = append(line, part...)
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case err != nil: // the end, inside a line unless nothing is left of one
			return conversation, whole && errors.Is(err, io.EOF) && len(line) == 0 && limited.N > 0
		}
		if len(bytes.TrimSpace(line)) > 0 {
			whole = whole && json.Valid(line)
			conversation = conversation || HasConversation([][]byte{line})
			c.Add(line)
		}
		line = line[:0]
	}
}

// everyJSONL lists the session's transcripts in every project directory, newest first, under its own
// id and the one claude restarted itself onto. jsonlPaths stops at the first place it finds one,
// which is no proof that another has no answer. whole=false: something could not be looked at.
//
// One directory read and a stat per project, on a disk where that is a network round trip
// (jsonl_memo.go): for a key press, never for a poll.
func everyJSONL(sid string) (paths []string, whole bool) {
	root := filepath.Join(ConfigDir(), "projects")
	dirs, err := os.ReadDir(root)
	if err != nil {
		return nil, false
	}
	whole = true
	at := map[string]time.Time{}
	ids := []string{sid}
	if live := sids.Read(sid); live != "" && live != sid {
		ids = append(ids, live)
	}
	for _, d := range dirs {
		for _, id := range ids {
			p := filepath.Join(root, d.Name(), id+".jsonl")
			fi, err := os.Stat(p)
			switch {
			case err == nil:
				paths, at[p] = append(paths, p), fi.ModTime()
			case !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR):
				whole = false
			}
		}
	}
	sort.SliceStable(paths, func(i, j int) bool { return at[paths[i]].After(at[paths[j]]) })
	return paths, whole
}

// CollectFileEdits extracts every edit-family tool call from lines[from:] — the raw
// material for the session's changed-files list (docs/log/68). `from` lets the caller fold
// only the lines it hasn't seen: the jsonl is append-only, so the answer for a prefix
// never changes, and re-running the line differ over a whole transcript on every poll
// would not be affordable.
//
// Whole-transcript by design (like CollectTasks): the turns the Console holds are a tail
// window, so anything derived from them would undercount and then grow as the reader
// scrolls up.
func CollectFileEdits(lines [][]byte, from int) []transcript.FileEdit {
	if from < 0 {
		from = 0
	}
	var out []transcript.FileEdit
	for i := from; i < len(lines); i++ {
		ln := lines[i]
		// Cheap prefilter: every edit-family input carries one of these keys, so the
		// full scan stays a byte search on the overwhelming majority of lines.
		if !bytesContains(ln, `"file_path"`) && !bytesContains(ln, `"notebook_path"`) {
			continue
		}
		var ev struct {
			Type        string `json:"type"`
			Timestamp   string `json:"timestamp"`
			IsSidechain bool   `json:"isSidechain"`
			Cwd         string `json:"cwd"`
			Message     struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(ln, &ev) != nil || ev.Type != "assistant" {
			continue
		}
		if len(ev.Message.Content) == 0 || ev.Message.Content[0] != '[' {
			continue
		}
		var blocks []struct {
			Type  string          `json:"type"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		}
		if json.Unmarshal(ev.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type != "tool_use" {
				continue
			}
			file, edits := toolEdits(b.Name, b.Input)
			if file == "" {
				continue
			}
			added, removed := transcript.EditStat(edits)
			out = append(out, transcript.FileEdit{
				Path: file, Cwd: ev.Cwd, Verb: transcript.EditVerb("", edits),
				Added: added, Removed: removed,
				Idx: i, TS: ev.Timestamp, Sidechain: ev.IsSidechain,
			})
		}
	}
	return out
}

// CollectTasks reconstructs the current ToDo list from the transcript. TaskCreate adds
// a task (single, or a batch via tasks[]) with a sequential id matching claude's
// "Task #N" numbering; TaskUpdate merges status/subject/activeForm onto an existing id.
// TaskStop (a background-agent stop, a hash id in a different space) and TaskList/TaskGet
// (reads) don't change the list and are ignored. Returns tasks in creation order.
func CollectTasks(lines [][]byte) []transcript.Task {
	f := newTasksFold()
	for _, ln := range lines {
		f.add(ln)
	}
	return f.list()
}

// tasksFold is CollectTasks one line at a time.
type tasksFold struct {
	order []string
	byID  map[string]*transcript.Task
	next  int
}

func newTasksFold() *tasksFold { return &tasksFold{byID: map[string]*transcript.Task{}, next: 1} }

func (f *tasksFold) list() []transcript.Task {
	out := make([]transcript.Task, 0, len(f.order))
	for _, id := range f.order {
		if it, ok := f.byID[id]; ok {
			out = append(out, *it)
		}
	}
	return out
}

func (f *tasksFold) add(ln []byte) {
	// Cheap prefilter so this stays a light full-scan (kept whole-transcript for an
	// accurate ToDo list even when turns are windowed — see docs/decisions/0009).
	if !bytesContains(ln, "TaskCreate") && !bytesContains(ln, "TaskUpdate") {
		return
	}
	var ev struct {
		Type    string `json:"type"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(ln, &ev) != nil || ev.Type != "assistant" {
		return
	}
	if len(ev.Message.Content) == 0 || ev.Message.Content[0] != '[' {
		return
	}
	var blocks []struct {
		Type  string          `json:"type"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(ev.Message.Content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		if b.Type != "tool_use" {
			continue
		}
		switch b.Name {
		case "TaskCreate":
			for _, tc := range parseTaskCreate(b.Input) {
				id := strconv.Itoa(f.next)
				f.next++
				tc.ID = id
				if tc.Status == "" {
					tc.Status = "pending"
				}
				cp := tc
				f.byID[id] = &cp
				f.order = append(f.order, id)
			}
		case "TaskUpdate":
			applyTaskUpdate(f.byID, b.Input)
		}
	}
}

// CollectQueued reconstructs the prompts currently sitting in claude's mid-run queue
// (typed while a turn runs, not yet injected) from the transcript's queue-operation
// events: "enqueue" adds the content, any other content-carrying op (remove — the only
// one observed) drops its first match, and a content-less op clears the queue. A real
// (non-meta, non-tool_result) user prompt line also clears it: a fresh human turn can
// only start once the previous run's queue was consumed or discarded, so anything still
// tracked at that point is a stale leftover (e.g. a run killed mid-queue), not a live
// queue. Returns queued prompts in enqueue order; the caller gates on run state.
func CollectQueued(lines [][]byte) []string {
	var f queuedFold
	for _, ln := range lines {
		f.add(ln)
	}
	return f.queue
}

// queuedFold is CollectQueued one line at a time.
type queuedFold struct{ queue []string }

func (f *queuedFold) add(ln []byte) {
	if bytesContains(ln, `"queue-operation"`) {
		var ev struct {
			Type      string `json:"type"`
			Operation string `json:"operation"`
			Content   string `json:"content"`
		}
		if json.Unmarshal(ln, &ev) != nil || ev.Type != "queue-operation" {
			return
		}
		ev.Content = unwrapPasted(ev.Content)
		switch {
		case ev.Operation == "enqueue" && ev.Content != "":
			f.queue = append(f.queue, ev.Content)
		case ev.Content != "":
			for i, q := range f.queue {
				if q == ev.Content {
					f.queue = append(f.queue[:i], f.queue[i+1:]...)
					break
				}
			}
		default:
			f.queue = nil
		}
		return
	}
	// Cheap prefilter for the clearing rule; parseTurn does the real classification
	// (drops meta lines and tool_result-only turns).
	if len(f.queue) > 0 && bytesContains(ln, `"type":"user"`) && !bytesContains(ln, `"tool_result"`) {
		if t, ok := parseTurn(ln, 0); ok && t.Role == "user" {
			f.queue = nil
		}
	}
}

// parseTaskCreate returns the tasks one TaskCreate call adds — normally one (the subject
// is on the input itself), or several when it carries a tasks[] batch.
func parseTaskCreate(input json.RawMessage) []transcript.Task {
	var in struct {
		Subject    string `json:"subject"`
		ActiveForm string `json:"activeForm"`
		Tasks      []struct {
			Subject    string `json:"subject"`
			ActiveForm string `json:"activeForm"`
		} `json:"tasks"`
	}
	if json.Unmarshal(input, &in) != nil {
		return nil
	}
	if len(in.Tasks) > 0 {
		out := make([]transcript.Task, 0, len(in.Tasks))
		for _, t := range in.Tasks {
			if t.Subject != "" {
				out = append(out, transcript.Task{Subject: t.Subject, Active: t.ActiveForm})
			}
		}
		return out
	}
	if in.Subject == "" {
		return nil
	}
	return []transcript.Task{{Subject: in.Subject, Active: in.ActiveForm}}
}

// applyTaskUpdate merges a TaskUpdate's non-empty fields onto the referenced task.
func applyTaskUpdate(m map[string]*transcript.Task, input json.RawMessage) {
	var in struct {
		TaskID     string `json:"taskId"`
		Status     string `json:"status"`
		Subject    string `json:"subject"`
		ActiveForm string `json:"activeForm"`
	}
	if json.Unmarshal(input, &in) != nil || in.TaskID == "" {
		return
	}
	it, ok := m[in.TaskID]
	if !ok {
		return
	}
	if in.Status != "" {
		it.Status = in.Status
	}
	if in.Subject != "" {
		it.Subject = in.Subject
	}
	if in.ActiveForm != "" {
		it.Active = in.ActiveForm
	}
}

// bytesContains is strings.Contains for a []byte without allocating a string.
func bytesContains(b []byte, sub string) bool {
	return strings.Contains(string(b), sub)
}

// parseQuestions pulls the AskUserQuestion tool input into transcript.Questions. Returns
// nil when the input doesn't carry a questions array (falls back to a tool trace).
func parseQuestions(input json.RawMessage) []transcript.Question {
	if len(input) == 0 {
		return nil
	}
	var in struct {
		Questions []transcript.Question `json:"questions"`
	}
	if json.Unmarshal(input, &in) != nil {
		return nil
	}
	return in.Questions
}

// bashCommand is a Bash call's whole command when its one-line label (info) is not all of it,
// and "" otherwise.
func bashCommand(name string, input json.RawMessage, info string) string {
	if name != "Bash" || len(input) == 0 {
		return ""
	}
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	cmd := transcript.CapOutput(in.Command)
	if cmd == "" || cmd == info {
		return ""
	}
	return cmd
}

// toolInfo renders a short, single-line summary of a tool_use's input — the piece a
// human would recognize (the command, the file, the pattern). Best-effort; unknown
// tools fall back to the first recognizable string field.
func toolInfo(name string, input json.RawMessage) string {
	if len(input) == 0 {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(input, &m) != nil {
		return ""
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := m[k].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}
	var s string
	switch name {
	case "Bash":
		s = pick("command")
	case "Read", "Write", "Edit", "NotebookEdit":
		s = pick("file_path", "notebook_path", "path")
	case "Grep", "Glob":
		s = pick("pattern")
	case "Task":
		s = pick("description")
	case "WebFetch":
		s = pick("url")
	case "WebSearch":
		s = pick("query")
	default:
		s = pick("file_path", "path", "command", "pattern", "query", "description", "url")
	}
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i] // first line only
	}
	if r := []rune(s); len(r) > 80 {
		s = string(r[:80]) + "…"
	}
	return s
}

// toolEdits extracts the before/after content of an edit-family tool so the Console can
// render a diff pane. Returns the target file and one entry per edit; non-edit tools
// (or malformed input) return nil, so the tool part stays a plain trace.
func toolEdits(name string, input json.RawMessage) (string, []transcript.Edit) {
	if len(input) == 0 {
		return "", nil
	}
	switch name {
	case "Edit":
		var in struct {
			FilePath  string `json:"file_path"`
			OldString string `json:"old_string"`
			NewString string `json:"new_string"`
		}
		if json.Unmarshal(input, &in) != nil || in.FilePath == "" {
			return "", nil
		}
		return in.FilePath, []transcript.Edit{{Old: transcript.CapEdit(in.OldString), New: transcript.CapEdit(in.NewString)}}
	case "Write":
		var in struct {
			FilePath string `json:"file_path"`
			Content  string `json:"content"`
		}
		if json.Unmarshal(input, &in) != nil || in.FilePath == "" {
			return "", nil
		}
		return in.FilePath, []transcript.Edit{{Old: "", New: transcript.CapEdit(in.Content)}}
	case "MultiEdit":
		var in struct {
			FilePath string `json:"file_path"`
			Edits    []struct {
				OldString string `json:"old_string"`
				NewString string `json:"new_string"`
			} `json:"edits"`
		}
		if json.Unmarshal(input, &in) != nil || in.FilePath == "" {
			return "", nil
		}
		var es []transcript.Edit
		for _, e := range in.Edits {
			es = append(es, transcript.Edit{Old: transcript.CapEdit(e.OldString), New: transcript.CapEdit(e.NewString)})
		}
		return in.FilePath, es
	case "NotebookEdit":
		var in struct {
			NotebookPath string `json:"notebook_path"`
			NewSource    string `json:"new_source"`
		}
		if json.Unmarshal(input, &in) != nil || in.NotebookPath == "" {
			return "", nil
		}
		return in.NotebookPath, []transcript.Edit{{Old: "", New: transcript.CapEdit(in.NewSource)}}
	}
	return "", nil
}

// contentText pulls the human text out of a message's content, which claude encodes
// either as a plain string (simple user turns) or an array of typed blocks. Only
// text blocks count; tool_use / tool_result / thinking / image blocks are skipped,
// so a turn that is purely a tool round-trip yields "".
func contentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '"' { // plain-string content
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return strings.TrimSpace(s)
		}
		return ""
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var sb strings.Builder
	for _, b := range blocks {
		if b.Type == "text" {
			sb.WriteString(b.Text)
		}
	}
	return strings.TrimSpace(sb.String())
}
