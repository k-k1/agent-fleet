package claude

// Building claude's launch command, and locating the jsonl the resume decision rests on.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// envOr is a copy of the identically named helper in package main (too small to be worth
// sharing).
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// nativePeerSettings closes claude's own cross-session channel (ListAgents / SendMessage over
// the UDS `/tmp/cc-socks/<pid>.sock`) for AF sessions (docs/log/58 §58.17 / ADR 0041
// decision 1). Passed to `--settings` as a JSON string.
//
// Why a setting and not env: the effective block used to be the Dockerfile's
// `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC` and `DISABLE_TELEMETRY` (measured up to 2.1.226).
// On 2.1.251 traffic gets through with both set — confirmed on a real process — and in that
// gap an inbound message that never passed through AF actually arrived (docs/log/58 §58.16).
// Env cannot be relied on, so the channel is closed explicitly as a setting.
//
// There are two entries because they close opposite DIRECTIONS; one alone does not seal it:
//   - `permissions.deny` (sending side): the two tools DISAPPEAR from the list. They are not
//     called and refused — the model never sees them at all (measured). While visible, the
//     model reaches for a channel with no envelope, no instruction ledger, no rate limit and
//     no delivery guarantee, which is how a misdelivery and an invisible inbound message
//     actually happened.
//   - `crossSessionInbound:"refuse"` (receiving side): stops inbound messages from a claude AF
//     did NOT start (one the user launched by hand). That is the only hole the sending-side
//     deny leaves open.
//
// Why the receiving side alone is not enough (measured): even a refused send returns
// `success:true` to the tool on the spot, and the refusal receipts arrive minutes later, when
// the SENDER next reaches a turn boundary (two of them, 7m03s and 9m49s later, landing in the
// same second). Nothing vanishes silently, but it LOOKS successful at the time, so the sender
// proceeds as if it had arrived and tells the user the message was passed on. Hence deny —
// never showing the tools in the first place — is the primary block, and refuse is a backstop.
//
// `crossSessionInbound` does NOT take effect in `--managed-settings` (measured on 2.1.251).
// `permissions.deny` does, which invites the reading that the policy layer covers both; it
// does not. `--settings` (the flagSettings layer) works for both, so both live here as one.
//
// `--settings` does not REPLACE the existing settings (it only layers on top). The PreToolUse
// hook in the settings.json AF manages (the RTK rewrite) was confirmed to still fire with this
// flag present — get that wrong and every session's hooks and Remote Control settings vanish
// silently.
const nativePeerSettings = `{"permissions":{"deny":["ListAgents","SendMessage"]},"crossSessionInbound":"refuse"}`

// The two image variables that gate claude's feature-flag evaluation. Each one alone is enough
// to switch it off, so both have to be gone for MCP skills to work (docs/log/139; the matrix
// for cross-session messaging, which is gated the same way, is docs/log/58 §58.12). With
// nonessentialTrafficEnv set, Remote Control also refuses to start (measured on 2.1.293:
// `--remote-control` creates no session and only logs a [WARN] line, so the failure is silent).
// DISABLE_ERROR_REPORTING and DISABLE_AUTOUPDATER are never touched.
const (
	nonessentialTrafficEnv = "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"
	disableTelemetryEnv    = "DISABLE_TELEMETRY"
)

// KeepTelemetryGatesEnv is the deployment-level opt-out, set by the Control Plane from its own
// AF_WS_CLAUDE_KEEP_TELEMETRY_GATES=1. Exactly "1" keeps both gate variables set for claude, which
// turns MCP skills and Remote Control off in claude.
const KeepTelemetryGatesEnv = "AF_CLAUDE_KEEP_TELEMETRY_GATES"

// TelemetryGatesKept reports whether this deployment opted out of unsetting the gate variables.
func TelemetryGatesKept() bool { return os.Getenv(KeepTelemetryGatesEnv) == "1" }

// launchCommand prefixes cmd so the claude process is exec'd without the two gate variables in
// its inherited environment, or, when the deployment kept them, with both set to 1. The variables are presence-based, so
// they are removed rather than set to 0 or empty; `tmux new-session -e` can only add variables,
// hence `env -u` in the pane program. The unset is per claude process: the image ENV stays, so
// every other agent kind sees the variables exactly as before. This does not reach claude's own
// settings.json `env` blocks (user, project, local, managed): claude writes those entries into its
// environment after start, so a copy there re-disables feature flags and has to be removed from
// where it is set. The cross-session channel does not depend on these variables
// (nativePeerSettings is passed on every launch).
func launchCommand(cmd string) string {
	if TelemetryGatesKept() {
		// Set them explicitly rather than rely on the inherited environment: a native workspace
		// without a rootfs builds its process env without the image's ENV, so "leave it alone"
		// would not keep them there and the Console's "Remote Control does not start" would be false.
		return "env " + nonessentialTrafficEnv + "=1 " + disableTelemetryEnv + "=1 " + cmd
	}
	return "env -u " + nonessentialTrafficEnv + " -u " + disableTelemetryEnv + " " + cmd
}

// nativePeerSettingsNoAutoMemory is nativePeerSettings plus claude's own auto-memory switched off
// (`autoMemoryEnabled:false`: claude neither loads MEMORY.md nor writes memory files). It is one
// JSON object, not a second `--settings`, so no flag-merging behaviour is relied on.
//
// Why: while AF memory is on (ADR 0108 decision 6 step 2) claude would otherwise load its own
// ~25 KB index and AF's `memory_index` both at start, and keep growing a second store that AF's
// scan, revision check and attribution never see. Why a launch setting and not settings.json or
// env: the flag layer beats the user's own `autoMemoryEnabled:true`, switching AF memory off
// needs no cleanup (the next launch simply omits it), and `CLAUDE_CODE_DISABLE_AUTO_MEMORY=0`
// would force auto-memory back on.
const nativePeerSettingsNoAutoMemory = `{"permissions":{"deny":["ListAgents","SendMessage"]},"crossSessionInbound":"refuse","autoMemoryEnabled":false}`

// AutoMemoryOff reports whether a launch should switch claude's auto-memory off. Package main
// wires it to the Agent memory switch (importing ui-prefs here would be an import cycle). Unset
// means "leave claude's memory alone".
var AutoMemoryOff func() bool

// LimitResumeMode reads the Agent preference at process launch.
var LimitResumeMode func() string

// launchSettings is the `--settings` JSON for a real session.
func launchSettings() string {
	if AutoMemoryOff != nil && AutoMemoryOff() {
		return nativePeerSettingsNoAutoMemory
	}
	return nativePeerSettings
}

// ChatAutoMemorySettings is the `--settings` JSON the headless assistant chat adds to its
// `claude -p` call, or "" when it adds none. It answers "" exactly when launchSettings would not
// switch auto-memory off, and returns the same constant otherwise. The chat passes
// `--setting-sources ""`, which keeps the user's own settings out but is not an off switch for
// auto-memory: that key is only read from a settings source, and the flag layer is the one source
// that survives an empty list.
func ChatAutoMemorySettings() string {
	if AutoMemoryOff != nil && AutoMemoryOff() {
		return nativePeerSettingsNoAutoMemory
	}
	return ""
}

// buildProgram returns the shell command tmux should run for a session.
// AGENT_SESSION_CMD overrides claude entirely (e.g. "bash") for plumbing tests.
// Otherwise it resumes when a session jsonl already exists, else starts new.
// label, when non-empty, becomes claude's --name (display name shown in the
// Remote Control picker and terminal title), e.g. "[AF] agent-fleet @0627-2115".
// bypass=false means the permission prompt is NOT skipped (the user's choice per docs/log/76,
// or a plan launch).
func buildProgram(sid, model, effort, mode, label, forkFrom string, bypass bool) string {
	return buildProgramPinned(nil, sid, model, effort, mode, label, forkFrom, bypass, false, "", false)
}

// buildProgramPinned is buildProgram with a route's pin (routeSettingsPin) merged into the one
// `--settings` object; nil adds nothing, so a launch without a route is byte-for-byte unchanged.
// pointFork marks the first launch of a fork at a message: its transcript already exists by now
// (MaterializeForkAt), so it takes the resume branch but is still a fresh start for the mode.
// coordinator is the session's name when it was started as a project's coordinator, "" otherwise: it
// adds that role's hooks. repository is a project's repository session, which gets the block back
// after a compaction too.
func buildProgramPinned(pin []string, sid, model, effort, mode, label, forkFrom string, bypass bool, pointFork bool, coordinator string, repository bool, limitMode ...string) string {
	if override := os.Getenv("AGENT_SESSION_CMD"); override != "" {
		return override
	}
	flags := envOr("AGENT_CLAUDE_FLAGS", "--dangerously-skip-permissions")
	explicitMode := hasPermissionModeFlag(flags)
	if !bypass {
		// --dangerously-skip-permissions forces bypass mode, which is exactly what we
		// are not doing here. Keep bypass available to the IN-SESSION mode cycle
		// (shift+tab) via --allow-…: the flag grants nothing by itself, it only keeps
		// the choice reachable, so a user who hits a wall can lift the gate themselves
		// without relaunching. Plan additionally starts deterministically in Plan
		// through Claude's native permission-mode flag.
		// Replace whole flags (whitespace-delimited tokens): a plain substring replace would
		// corrupt an existing --allow-… into --allow-allow-….
		flags = strings.TrimSpace(strings.ReplaceAll(" "+flags+" ",
			" --dangerously-skip-permissions ", " --allow-dangerously-skip-permissions "))
	}
	// Appended after AGENT_CLAUDE_FLAGS so it cannot be overridden: closing the channel is
	// the point, so no environment variable is left that would disable it.
	settings := pinnedSettings(launchSettings(), pin)
	if coordinator != "" || repository {
		live := LiveSID(sid)
		emptied := live != sid && len(rawJSONLPathsIn(live, session.CWDForUUID(sid))) == 0
		settings = withProjectHooks(settings, coordinator, emptied)
	}
	if len(limitMode) > 0 {
		var doc map[string]json.RawMessage
		if json.Unmarshal([]byte(settings), &doc) == nil {
			doc["autoContinueAtUsageLimit"] = json.RawMessage("false")
			if limitMode[0] == "native" {
				doc["autoContinueAtUsageLimit"] = json.RawMessage("true")
			}
			if encoded, err := json.Marshal(doc); err == nil {
				settings = string(encoded)
			}
		}
	}
	flags += " --settings " + session.ShellQuote(settings)
	if mode == "plan" {
		flags += " --permission-mode plan"
	}
	if model != "" {
		flags += " --model " + session.ShellQuote(model)
	}
	if effort != "" {
		flags += " --effort " + session.ShellQuote(effort)
	}
	if label != "" {
		flags += " --name " + session.ShellQuote(label)
	}
	// Prompts on must start in manual (ask) mode whatever the CLI's own default is: 2.1.330 came
	// up in auto mode, which refuses every command a PreToolUse hook rewrites. Not added on a
	// resume (below), so a mode the member cycled to with shift+tab is not undone; an explicit
	// --permission-mode in AGENT_CLAUDE_FLAGS wins.
	freshFlags := flags
	if !bypass && mode != "plan" && !explicitMode {
		freshFlags += " --permission-mode default"
	}
	// sid / forkFrom are embedded in the shell command too, so quote them like any other
	// flag value.
	// Resume the id claude is actually writing under, not necessarily our own: when
	// claude restarted itself it dropped --session-id and moved to an id of its own
	// (sid.go). Resuming our slot sid there dies with "No conversation found" and the
	// user silently loses the conversation on every restart.
	resume := LiveSID(sid)
	if len(rawJSONLPathsIn(resume, session.CWDForUUID(sid))) > 0 {
		// Already materialized (normal session, or a fork after its first launch):
		// resume our own jsonl. ForkFrom is intentionally ignored here so a restart
		// never re-copies the source.
		resumeFlags := flags
		if pointFork {
			resumeFlags = freshFlags
		}
		return launchCommand(fmt.Sprintf("claude --resume %s %s", session.ShellQuote(resume), resumeFlags))
	}
	if resume != sid {
		// The ledger's current conversation has no log yet: start it under its id. Falling back to
		// the slot's own would bring back the conversation that was left, and --resume would fail.
		return launchCommand(fmt.Sprintf("claude --session-id %s %s", session.ShellQuote(resume), freshFlags))
	}
	if forkFrom != "" {
		// First launch of a fork: copy the source conversation into OUR sid via the
		// official --fork-session, pinning the new id with --session-id so it lands
		// exactly on our deterministic jsonl (verified: --session-id sets the fork's
		// id). The source jsonl is left untouched.
		return launchCommand(fmt.Sprintf("claude --resume %s --fork-session --session-id %s %s",
			session.ShellQuote(forkFrom), session.ShellQuote(sid), freshFlags))
	}
	return launchCommand(fmt.Sprintf("claude --session-id %s %s", session.ShellQuote(sid), freshFlags))
}

// rawJSONLPaths returns the conversation log file(s) claude stores UNDER THAT EXACT
// id, at ConfigDir()/projects/<project>/<id>.jsonl (CLAUDE_CONFIG_DIR when set,
// P3-5 stage 2) — NOT a hardcoded ~/.claude. Takes the id at face value.
func rawJSONLPaths(id string) []string { return rawJSONLPathsIn(id, "") }

// rawJSONLPathsIn is rawJSONLPaths with the session's cwd, when the caller can supply it.
// The cwd names the project directory claude put the log in (project_dir.go), so the search
// behind the memo becomes one Lstat instead of a sweep of every project directory — and the
// memo's own re-search after memoTTL becomes that cheap too, which is what makes the TTL
// affordable.
//
// Deriving is only ever an optimisation: a miss (wrong guess, unknown cwd, a session claude
// resumed somewhere else) falls through to the same Glob as before. When the guess hits, the
// answer is the log under the session's OWN cwd, which is the one claude is appending to.
func rawJSONLPathsIn(id, cwd string) []string {
	// Memoized: the `projects/*` sweep is the agent's hottest file-system operation and
	// CLAUDE_CONFIG_DIR is on EFS. See jsonl_memo.go for the measurement and the invariants.
	return jsonlMemo.lookup(ConfigDir()+"\x00"+id, func() []string {
		if p := guessProjectPath(cwd, id+".jsonl"); p != "" {
			return []string{p}
		}
		return sweepProjects(ConfigDir(), "projects", "*", id+".jsonl")
	})
}

// jsonlPaths returns the conversation log file(s) for OUR slot sid, following the
// claude-sid ledger when claude restarted itself onto an id of its own (sid.go).
// Everything transcript-shaped goes through here — the mirror, usage, context fill,
// abort detection, background-work detection, the Remote Control URL — so they all
// follow the drift.
func jsonlPaths(sid string) []string {
	// session.CWDForUUID is a hint and "" is an ordinary answer; rawJSONLPathsIn then
	// searches exactly as it always did.
	return rawJSONLPathsIn(LiveSID(sid), session.CWDForUUID(sid))
}

// SessionJSONLExists reports whether a conversation log for sid is on disk. When
// it exists buildProgram uses --resume (of LiveSID(sid)); otherwise --session-id
// starts new. A wrong answer here makes claude exit ("Session ID is already in use").
func SessionJSONLExists(sid string) bool { return len(jsonlPaths(sid)) > 0 }

// TranscriptSnapshot records the current byte size of each conversation log file for
// sid — the baseline UserTurnAppendedSince compares against. A file that does not
// exist yet simply has no entry (the create path: the log materializes with the first
// turn). Never nil, so callers can distinguish "no baseline support" (nil) from "no
// log yet" (empty map).
func TranscriptSnapshot(sid string) map[string]int64 {
	snap := map[string]int64{}
	for _, p := range jsonlPaths(sid) {
		if fi, err := os.Stat(p); err == nil {
			snap[p] = fi.Size()
		}
	}
	return snap
}

func observeSubmit(sid, prompt string) func() bool {
	base, typed := TranscriptSnapshot(sid), ShapePrompt(prompt)
	return func() bool { return PromptSubmittedSince(sid, base, typed) }
}

// PromptSubmittedSince looks for the submitted text in a new main-conversation user row.
// A queue record only proves acceptance into Claude's in-memory queue, which can be lost.
func PromptSubmittedSince(sid string, snap map[string]int64, prompt string) bool {
	prompt = submittedPromptText(prompt)
	if prompt == "" {
		return false
	}
	var slash string
	if strings.HasPrefix(prompt, "/") {
		slash = prompt
		if i := strings.IndexAny(prompt, " \t\n"); i >= 0 {
			slash = prompt[:i] + " " + strings.TrimSpace(prompt[i:])
		}
	}
	for _, p := range jsonlPaths(sid) {
		for line := range bytes.SplitSeq(appendedSince(p, snap[p]), []byte("\n")) {
			var row forkLine
			if json.Unmarshal(line, &row) != nil || row.Type != "user" || row.Message.Role != "user" ||
				row.IsMeta || row.IsSidechain || row.IsCompactSummary || !isUserPrompt(row.Message.Content) {
				continue
			}
			raw := contentText(row.Message.Content)
			if strings.HasPrefix(raw, "<task-notification>") {
				continue
			}
			text := submittedPromptText(unwrapPasted(raw))
			if text == prompt || slash != "" && CommandSlashForm(text) == slash {
				return true
			}
		}
	}
	return false
}

// Claude strips these zero-width characters at submit. Keep the comparison restricted
// to text transformations the CLI makes, so a different user turn cannot confirm a send.
var submitTextReplacer = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u200b", "", "\ufeff", "")

func submittedPromptText(s string) string {
	return strings.TrimSpace(submitTextReplacer.Replace(s))
}

// UserTurnAppendedSince reports whether a `"type":"user"` line landed in sid's log
// AFTER snap was taken. claude persists a submitted prompt as a user line within well
// under a second of a real submit, so this — not tmux send-keys exiting 0, which only
// proves keystrokes reached the pane — is the ground truth that a typed prompt became
// a turn (delivery verification, docs/log/38). Appends are whole lines, so seeking to the
// recorded EOF never splits the type token.
func UserTurnAppendedSince(sid string, snap map[string]int64) bool {
	for _, p := range jsonlPaths(sid) {
		if bytes.Contains(appendedSince(p, snap[p]), []byte(`"type":"user"`)) {
			return true
		}
	}
	return false
}

// PromptState is how far a typed prompt got, as far as claude's transcript can say.
type PromptState int

const (
	// PromptAbsent: nothing of the prompt has been written yet.
	PromptAbsent PromptState = iota
	// PromptQueued: typed while the previous turn was still running, claude holds the prompt
	// in its in-memory queue (a `queue-operation` line carrying the prompt) and replays it
	// when the turn ends. Received, but not started: killing the pane loses it, and a
	// resume restores nothing (docs/log/133 §3).
	PromptQueued
	// PromptStarted: a turn began for the prompt.
	PromptStarted
)

// PromptStateSince classifies what the log gained AFTER snap for the typed prompt. A user
// line is the primary evidence of a started turn (UserTurnAppendedSince). The one other
// shape a real submit takes is the queued one above; no user line follows it for minutes,
// so keying delivery on the user line alone would call it unconfirmed and the self-heal
// would type the whole thing a SECOND time.
//
// The queued half is matched by the prompt's own text rather than the record type, because
// queue-operation also carries claude's internal task-notification enqueues (a background
// agent finishing) — those must not pass for our prompt.
//
// Once our enqueue is seen, "started" needs a later user line carrying the prompt's text:
// a running turn appends user lines of its own (tool results), and those must not turn a
// held prompt into a started one.
//
// The lines claude writes on its own never count, whatever text they carry (claudeOwnLine): an
// isMeta line, or the <task-notification> a resumed session replays for a background task that
// ended while it was stopped, in its enqueue as in its user line. Counting any user line let
// that replay pass for a peer message that never arrived (#2741), and a notification quoting an
// earlier peer envelope carries the same head as the new one. They are set aside before any text
// match, for the enqueue, the started line and the unknown-format fallback alike. A user line
// that does not carry the prompt's head still counts when it is shaped like a typed prompt,
// because a slash command with arguments is stored rewritten
// (<command-name>/x</command-name><command-args>…) and a miss there would retype it.
func PromptStateSince(sid string, snap map[string]int64, prompt string) PromptState {
	needle := jsonNeedle(prompt)
	state := PromptAbsent
	for _, p := range jsonlPaths(sid) {
		appended := appendedSince(p, snap[p])
		if len(appended) == 0 {
			continue
		}
		var lines [][]byte
		for _, l := range bytes.Split(appended, []byte("\n")) {
			if len(bytes.TrimSpace(l)) > 0 && !claudeOwnLine(l) {
				lines = append(lines, l)
			}
		}
		queuedAt := -1
		if needle != nil {
			for i, l := range lines {
				if bytes.Contains(l, []byte(`"type":"queue-operation"`)) && bytes.Contains(l, needle) {
					queuedAt = i
					break
				}
			}
		}
		if queuedAt < 0 {
			for _, l := range lines {
				if promptShapedUserLine(l) || needle != nil && userLineCarries(l, needle) {
					return PromptStarted
				}
			}
			// The needle in a line that is neither queue-operation nor user (a format this
			// code has not met) keeps the old reading: received, and queued is the
			// conservative answer.
			for _, l := range lines {
				if needle != nil && !bytes.Contains(l, []byte(`"type":"user"`)) && bytes.Contains(l, needle) {
					state = PromptQueued
				}
			}
			continue
		}
		state = PromptQueued
		for _, l := range lines[queuedAt+1:] {
			if userLineCarries(l, needle) {
				return PromptStarted
			}
		}
	}
	return state
}

// claudeOwnLine reports whether l is a line claude wrote on its own rather than for something
// typed into the composer: a user line marked isMeta, sidechain or compact summary, or any
// record whose text is a <task-notification> (its enqueue, its user line). Decided on the
// record's own text, not a substring of the raw line, so a typed prompt that merely mentions
// the tag still counts as typed.
func claudeOwnLine(l []byte) bool {
	if !bytes.Contains(l, []byte(`"user"`)) && !bytes.Contains(l, []byte("task-notification")) {
		return false
	}
	var rec struct {
		Type             string          `json:"type"`
		IsMeta           bool            `json:"isMeta"`
		IsSidechain      bool            `json:"isSidechain"`
		IsCompactSummary bool            `json:"isCompactSummary"`
		Content          json.RawMessage `json:"content"`
		Message          struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(l, &rec) != nil {
		return false
	}
	if rec.Type == "user" && (rec.IsMeta || rec.IsSidechain || rec.IsCompactSummary) {
		return true
	}
	text := contentText(rec.Message.Content)
	if text == "" {
		text = contentText(rec.Content)
	}
	return strings.HasPrefix(text, "<task-notification>")
}

// promptShapedUserLine reports whether l is a user line something typed into the composer
// could have produced: no tool_result block, and not a line claude wrote itself.
func promptShapedUserLine(l []byte) bool {
	if !bytes.Contains(l, []byte(`"user"`)) || claudeOwnLine(l) {
		return false
	}
	var fl forkLine
	if json.Unmarshal(l, &fl) != nil || fl.Type != "user" {
		return false
	}
	return isUserPrompt(fl.Message.Content)
}

// appendedSince returns the bytes written to p after off (capped). Appends are whole
// lines, so seeking to the recorded EOF never splits a token.
func appendedSince(p string, off int64) []byte {
	fi, err := os.Stat(p)
	if err != nil || fi.Size() <= off {
		return nil
	}
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(f, 4<<20))
	return b
}

// jsonNeedle renders the head of a prompt the way it appears INSIDE a jsonl record, so a
// substring search over raw file bytes works: json.Marshal applies the same escaping
// claude's writer does, and the head is short enough to survive the record wrapping the
// prompt in a preamble. nil when there is nothing usable to match on.
func jsonNeedle(prompt string) []byte {
	head := strings.TrimSpace(strings.SplitN(prompt, "\n", 2)[0])
	if r := []rune(head); len(r) > 24 {
		head = string(r[:24])
	}
	if len([]rune(head)) < 4 {
		return nil // too short to be distinctive — do not match on it
	}
	b, err := json.Marshal(head)
	if err != nil || len(b) < 3 {
		return nil
	}
	return b[1 : len(b)-1] // strip the surrounding quotes
}

// userLineCarries reports whether l is a user record whose own text (message.content as a
// string, or its text blocks) holds the prompt. tool_result blocks are skipped: a running
// turn's grep/cat output can echo the same words, and that is not our prompt starting.
func userLineCarries(l, needle []byte) bool {
	if !bytes.Contains(l, []byte(`"type":"user"`)) || !bytes.Contains(l, needle) {
		return false
	}
	var plain string
	if json.Unmarshal(append(append([]byte{'"'}, needle...), '"'), &plain) != nil {
		return false
	}
	var rec struct {
		Type    string `json:"type"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(l, &rec) != nil || rec.Type != "user" {
		return false
	}
	var text string
	if json.Unmarshal(rec.Message.Content, &text) == nil {
		return strings.Contains(text, plain)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(rec.Message.Content, &blocks) != nil {
		return false
	}
	for _, b := range blocks {
		if b.Type == "text" && strings.Contains(b.Text, plain) {
			return true
		}
	}
	return false
}

// JSONLResumable reports whether sid's log holds an actual conversation (a user or
// assistant turn) — not just bookkeeping lines (Remote Control "bridge-session",
// a lone summary, …). claude --resume fails ("No conversation found") on a stub
// log even though the file exists, so we gate resume on real content.
func JSONLResumable(sid string) bool { return resumablePaths(jsonlPaths(sid)) }

// resumableAt is JSONLResumable for the log stored under exactly id, with no LiveSID
// fall-back to the slot.
func resumableAt(id, cwd string) bool { return resumablePaths(rawJSONLPathsIn(id, cwd)) }

func resumablePaths(paths []string) bool {
	for _, p := range paths {
		if fileHasTurn(p) {
			return true
		}
	}
	return false
}

// resumableBlock is how much of a log fileHasTurn reads at a time.
const resumableBlock = 64 << 10

// fileHasTurn stops at the first turn. The session list asks this about every session it can fork
// from, and the first turn is near the start of a log that can be over 100 MB (#7430).
func fileHasTurn(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	user, assistant := []byte(`"type":"user"`), []byte(`"type":"assistant"`)
	overlap := len(assistant) - 1 // a marker can lie across two blocks
	buf := make([]byte, overlap+resumableBlock)
	kept := 0
	for {
		n, err := f.Read(buf[kept:])
		b := buf[:kept+n]
		if bytes.Contains(b, user) || bytes.Contains(b, assistant) {
			return true
		}
		if err != nil {
			return false
		}
		kept = copy(buf, b[max(0, len(b)-overlap):])
	}
}

// valueFlags are the claude options that take exactly one separate value, so the word after one
// is that value and never a flag, whatever it spells. Variadic options (--add-dir,
// --allowedTools, ...) and options whose value is optional (--resume, -r) are left out: claude stops them at the next dash-led word.
var valueFlags = map[string]bool{
	"--name": true, "-n": true, "--model": true, "--effort": true, "--fallback-model": true,
	"--session-id": true, "--append-system-prompt": true,
	"--system-prompt": true, "--settings": true, "--agent": true, "--agents": true,
	"--output-format": true, "--input-format": true, "--setting-sources": true,
	"--permission-prompt-tool": true, "--max-turns": true, "--max-budget-usd": true,
	"--debug-file": true, "--plugin-dir": true,
	"--system-prompt-file": true, "--append-system-prompt-file": true,
	"--plugin-url": true, "--json-schema": true, "--permission-prompts": true,
	"--autocompact": true, "--environment": true, "--system-prompt-snapshot": true,
	"--remote-control-session-name-prefix": true,
}

// hasPermissionModeFlag reports whether the launch flags already choose a permission mode, as
// `--permission-mode X` or `--permission-mode=X`. shellSplit reads the quoting the shell would, and
// the value of a single-value option (valueFlags) is skipped, so neither a quoted --name holding
// the text nor `--name --permission-mode` counts. An unterminated quote yields nil: no explicit mode.
func hasPermissionModeFlag(flags string) bool {
	toks := shellSplit(flags)
	for i := 0; i < len(toks); i++ {
		tok := toks[i]
		if tok == "--permission-mode" || strings.HasPrefix(tok, "--permission-mode=") {
			return true
		}
		if valueFlags[tok] {
			i++
		}
	}
	return false
}
