// transcript/model — the pure transcript pipeline, with no React and no I/O.
//
// Raw turns (GET …/messages) become renderable blocks in three steps:
//
//   coalesceUserActions  recover `!` shell runs and `/` commands from the system-tagged
//                        user turns claude logs them as, before isNoise drops them
//   groupTurns           fold consecutive same-role turns into blocks, dropping noise
//   foldParts            coalesce runs of tool traces inside a block
//
// Both the mirror (owner) and the shared-session view (recipient) run exactly this
// pipeline, so the two reads of a conversation can never drift apart. Everything here is
// a pure function of its input — which is also why it is the part that carries tests
// (model.test.ts) rather than the components.

import type { FoldItem, Group, Part, Turn } from "./types.ts";
import { carryEnd, endOf } from "../turnTime.ts";
import { BODY_PART, MARKABLE_KINDS, markRootKey, turnKey } from "./marks.ts";

// System-injected user lines that aren't real prompts: slash-command echoes, the
// bash tool's stdin/stdout, task-notification frames, memory captures. We hide them
// so the chat reads as the actual conversation. Matched at the start of the text.
export const SYS_PREFIXES = [
  "<task-notification>",
  "<bash-input>",
  "<bash-stdout>",
  "<bash-stderr>",
  "<local-command",
  "<command-message>",
  "<command-name>",
  "<command-args>",
  "<user-memory-input>",
  "<system-reminder>",
  // Auto-logged when the user interrupts a tool (e.g. rejecting an ExitPlanMode plan) —
  // a system record, not something the user typed, so keep it out of the mirror.
  "[Request interrupted by user",
];

export function isNoise(t: Turn): boolean {
  if (t.role !== "user") return false;
  const s = (t.text || "").replace(/^\s+/, "");
  return SYS_PREFIXES.some((p) => s.startsWith(p));
}

// peerSenderOf reads the sending session's name back out of the envelope the Agent
// prepends to a peer message (session_peer.go peerEnvelope). Parsing display text is
// normally a smell, but the name genuinely lives nowhere else on this side: peer turns
// are ordinary injected user turns whose only extra is the "peer" source tag. Returns
// null for anything that doesn't match, and the badge then degrades to the unnamed one.
// The envelope carries `intent=` / `reply=` after the name (docs/log/58 §58.14), so the name
// match must tolerate further words before the "]" — pinning it to "]" is exactly how this
// silently degraded to the unnamed badge when the envelope grew.
const PEER_ENVELOPE_RE = /^\[agent-fleet:peer from=([A-Za-z0-9][A-Za-z0-9_-]*)(?: [^\]]*)?\]/;
export function peerSenderOf(text: string): string | null {
  return PEER_ENVELOPE_RE.exec(text)?.[1] ?? null;
}

// peerIntentOf reads the message kind out of the same envelope. It is what tells a reader
// why a message got no reply (answer / notice are terminal by protocol), so the mirror
// shows it as a chip next to the sender. Unknown/absent → null, and the chip disappears
// rather than guessing.
const PEER_INTENT_RE = /^\[agent-fleet:peer [^\]]*\bintent=([a-z]+)/;
export type PeerIntent = "request" | "question" | "answer" | "notice";
const PEER_INTENTS: readonly string[] = ["request", "question", "answer", "notice"];
export function peerIntentOf(text: string): PeerIntent | null {
  const m = PEER_INTENT_RE.exec(text)?.[1];
  return m && PEER_INTENTS.includes(m) ? (m as PeerIntent) : null;
}

// noticeKindOf reads the notice kind out of the leading `[agent-fleet:notice kind=… …]` envelope
// (stalled_tree.go, notice.go, pr_feedback.go, …). Every notice turn carries the same origin tag, so
// the kind lives only in this text. Anchored at the start and confined to the bracket (no "]"
// inside), so a body that merely quotes an envelope is never read. Anything else — no kind, an
// unknown kind, no envelope — is "other": the badge then says plainly "Notice" instead of guessing.
const NOTICE_ENVELOPE_RE = /^\[agent-fleet:notice ([^\]]{0,400})\]/;
const NOTICE_KINDS = ["stalled-tree", "watch", "pr-feedback", "background-done", "limit-resume", "af-mcp-missing"] as const;
export type NoticeKind = (typeof NOTICE_KINDS)[number] | "shared-copy" | "other";
// The shared-copy notice has an envelope of its own (shared_copy_notice.go).
const SHARED_COPY_RE = /^\[agent-fleet:shared-working-copy id=[^\]\s]+\]/;
export function noticeKindOf(text: string): { kind: NoticeKind } {
  const head = NOTICE_ENVELOPE_RE.exec(text)?.[1] ?? "";
  const kind = /(?:^|\s)kind=([a-z-]+)(?=\s|$)/.exec(head)?.[1];
  const known = NOTICE_KINDS.find((k) => k === kind);
  if (known) return { kind: known };
  return { kind: SHARED_COPY_RE.test(text) ? "shared-copy" : "other" };
}

// spawnParentOf reads the parent session's name out of the envelope the Agent prepends to the
// launch task of a session another SESSION started (session_spawn.go SpawnEnvelope, ADR 0073).
//
// Same reasoning as peerSenderOf, at the one moment it matters most: this is the FIRST turn of
// the session, so a reader has no history to judge it against, and a session-spawned create
// carries no report_to — without the envelope and the "spawn" source tag the launch task reads
// as something the user typed. Reading the envelope as well as the tag also covers the turn
// being fetched before the injection record was written.
const SPAWN_ENVELOPE_RE = /^\[agent-fleet:spawn from=([A-Za-z0-9][A-Za-z0-9_-]*)\]/;
export function spawnParentOf(text: string): string | null {
  return SPAWN_ENVELOPE_RE.exec(text)?.[1] ?? null;
}

// mcpViaOf reads the connection's name out of the envelope the Agent prepends to a prompt that
// arrived over /mcp (session_mcp.go mcpEnvelope, #2542): a hosted assistant or PAT client, not the
// member. Same two-source reasoning as peerSenderOf — the "mcp" source tag comes from a separate
// store that can be missing, and the envelope is always there. The value is the Agent's sanitised
// token (no spaces or brackets), so the match is everything up to the next space or "]".
const MCP_ENVELOPE_RE = /^\[agent-fleet:mcp via=([^\s\]]+)/;
export function mcpViaOf(text: string): string | null {
  return MCP_ENVELOPE_RE.exec(text)?.[1] ?? null;
}

// splitSessionEnvelope separates the envelope line AF prepends to a message from another session
// (peer or spawn) or from an MCP client from the message itself. The body is what a reader may want translated; the
// envelope is machine-facing — its keys are parsed back by peerSenderOf / peerIntentOf — and must
// reach the screen untouched, so it is never sent to the translator. A text with no envelope (a
// claude-native cross-session message, docs/log/58 §58.16) is all body.
const SESSION_ENVELOPE_RE = /^\[agent-fleet:(?:peer|spawn|mcp) [^\]]*\][ \t]*(?:\r?\n)*/;
export function splitSessionEnvelope(text: string): { head: string; body: string } {
  const m = SESSION_ENVELOPE_RE.exec(text);
  if (!m) return { head: "", body: text };
  return { head: m[0].trimEnd(), body: text.slice(m[0].length) };
}

// splitProjectBlock separates the text a project put in front of a session's first task from the
// task (ADR 0158 decision 5). The Agent composes it and keeps the two marks out of everything the
// member wrote, so the first closing mark on a line of its own ends the block
// (workspace/agent/internal/projectx/block.go). Text without a whole block is all task.
// The envelope of a child of the coordinator stays in front of the task: it is not the project's.
// Only for a turn the Agent marked (Turn.project): the marks alone can be a quote.
const PROJECT_OPEN = "[agent-fleet:project id=";
const PROJECT_CLOSE = "\n[/agent-fleet:project]";
const SPAWN_LINE_RE = /^\[agent-fleet:spawn from=[^\]\s]+\]\r?\n/;
export function splitProjectBlock(text: string): { block: string; task: string } {
  const whole = text.trimStart();
  const head = SPAWN_LINE_RE.exec(whole)?.[0] ?? "";
  const s = whole.slice(head.length);
  const end = s.startsWith(PROJECT_OPEN) ? s.indexOf(PROJECT_CLOSE) : -1;
  if (end < 0) return { block: "", task: text };
  return { block: s.slice(s.indexOf("\n") + 1, end).trim(), task: head + s.slice(end + PROJECT_CLOSE.length).trim() };
}

// STUDIO_SIGNAL_PREFIX opens the one line the image studio appends to a message it sends
// (ADR 0100 decision 5): "[studio v4 · draft changed · 2 new results → get_image_studio]". It is
// addressed to the agent, so the transcript drops it before anything reads the turn — render,
// copy and fork-at all start from groupTurns' output. Always the LAST line, and never starting
// with "<", which isNoise would read as a system line and hide the member's whole message. The Go
// copy is StudioSignalPrefix (workspace/agent/internal/imagegen/studio_signal.go), and a Go test
// holds the two equal.
export const STUDIO_SIGNAL_PREFIX = "[studio ";
// Both ends are matched, so a member's own "[studio lighting reference]" last line is kept.
export const STUDIO_SIGNAL_SUFFIX = "→ get_image_studio]";

// withStudioSignal puts the signal after a message as its LAST line — the only place
// stripStudioSignal looks. An empty signal leaves the message alone.
export function withStudioSignal(prompt: string, signal: string): string {
  return signal ? `${prompt.replace(/[ \t\r\n]+$/, "")}\n\n${signal}` : prompt;
}

// stripStudioSignal removes that line from the end of a message, with the blank space before
// it. Only the last line is looked at: the same words anywhere else are the member's own.
export function stripStudioSignal(text: string): string {
  const body = text.replace(/[ \t\r\n]+$/, "");
  const i = body.lastIndexOf("\n");
  const last = body.slice(i + 1);
  if (!last.replace(/^[ \t]+/, "").startsWith(STUDIO_SIGNAL_PREFIX) || !last.endsWith(STUDIO_SIGNAL_SUFFIX)) return text;
  return i < 0 ? "" : body.slice(0, i).replace(/[ \t\r\n]+$/, "");
}

// withoutStudioSignal is stripStudioSignal over a user turn's text and its text parts. A part
// that was nothing but the signal is dropped, so a turn that was only the signal has no parts
// left and groupTurns skips it like any empty turn.
function withoutStudioSignal(t: Turn): Turn {
  if (t.role !== "user") return t;
  const text = stripStudioSignal(t.text || "");
  let parts = t.parts;
  if (Array.isArray(t.parts)) {
    let changed = false;
    const next: Part[] = [];
    for (const p of t.parts) {
      if (p.kind === "text" && typeof p.text === "string") {
        const stripped = stripStudioSignal(p.text);
        if (stripped !== p.text) {
          changed = true;
          if (stripped) next.push({ ...p, text: stripped });
          continue;
        }
      }
      next.push(p);
    }
    if (changed) parts = next;
  }
  if (text === (t.text || "") && parts === t.parts) return t;
  return { ...t, text, parts };
}

// A `!`-run shell command is logged by Claude as a user turn `<bash-input>cmd</bash-input>`,
// its result as the next user turn `<bash-stdout>…</bash-stdout><bash-stderr>…</bash-stderr>`.
// These are hidden by isNoise; parseBashInput/parseBashOutput recover the command + result
// so coalesceUserActions can surface them as a terminal block instead of dropping them.
const BASH_IN_RE = /^\s*<bash-input>([\s\S]*?)<\/bash-input>\s*$/;
export function parseBashInput(t: Turn): string | null {
  if (t.role !== "user") return null;
  const m = (t.text || "").match(BASH_IN_RE);
  return m ? m[1].trim() : null;
}
export function parseBashOutput(t: Turn): { stdout: string; stderr: string } | null {
  if (t.role !== "user") return null;
  const s = (t.text || "").replace(/^\s+/, "");
  if (!s.startsWith("<bash-stdout>")) return null;
  const out = s.match(/<bash-stdout>([\s\S]*?)<\/bash-stdout>/);
  const err = s.match(/<bash-stderr>([\s\S]*?)<\/bash-stderr>/);
  return { stdout: out ? out[1] : "", stderr: err ? err[1] : "" };
}

// A `/`-run slash command or skill is logged as a user turn
// `<command-name>/foo</command-name><command-message>…</command-message><command-args>…</command-args>`.
// It's hidden by isNoise; parseCommand recovers the name + args so it can surface as a chip.
// Tag order varies: built-ins log <command-name> first, but skill invocations (measured on
// 2.1.215, a scheduled /scout) log <command-message> FIRST. Requiring name-first made those turns
// unparseable → isNoise dropped them entirely → no user-turn boundary, so every fire's
// reply merged into one assistant block anchored at the last visible turn (footer stuck
// at the old date). Accept either tag at the start and take the name wherever it sits.
export function parseCommand(t: Turn): { name: string; args: string } | null {
  if (t.role !== "user") return null;
  const s = (t.text || "").replace(/^\s+/, "");
  if (!s.startsWith("<command-name>") && !s.startsWith("<command-message>")) return null;
  const name = s.match(/<command-name>([\s\S]*?)<\/command-name>/);
  if (!name || !name[1].trim()) return null;
  const args = s.match(/<command-args>([\s\S]*?)<\/command-args>/);
  // The image studio's signal is appended to a slash command too (composerSend), and it lands
  // inside the args, where withoutStudioSignal does not look.
  return { name: name[1].trim(), args: args ? stripStudioSignal(args[1]).trim() : "" };
}

// composerHistory is what ↑/↓ and reverse-i-search walk in the composer: the prompts the user
// typed, oldest first, consecutive repeats folded. Everything else that the CLI logs as a user
// turn is left out, because recalling it would put words the user never wrote back into their
// composer:
//   * a turn with a source tag — the operator, a chat bridge, a schedule, auto-resume, another
//     session (session_injections.go); "" is the only value that means the user's own input;
//   * a peer/spawn/mcp envelope with no tag yet (fetched before the injection record, or claude's
//     own cross-session channel before the parser named it);
//   * compaction summaries, sidechain (subagent) turns and isNoise's system lines.
// A slash command / skill run is kept in its re-typeable "/name args" form, and the image
// studio's trailing signal line is dropped because the studio appended it, not the user.
// The Agent tags a turn by matching its exact text against what was injected into the session,
// so once the operator or a schedule has sent e.g. "/compact", the user's own identical prompt is
// tagged too and drops out here. Accepted: the user loses one recall of words they can see were
// also sent for them, never gets someone else's words back.
export function composerHistory(turns: Turn[]): string[] {
  const out: string[] = [];
  for (const t of turns) {
    if (t.role !== "user" || t.source || t.compact || t.sidechain) continue;
    // An mcp envelope is never the member's words, even when its body opens with "/".
    if (mcpViaOf(t.text || "") !== null) continue;
    const slash = parseCommand(t);
    let s = "";
    if (slash) s = slash.name + (slash.args ? " " + slash.args : "");
    else if (t.text && !isNoise(t)) {
      const text = t.text.trim();
      if (peerSenderOf(text) === null && spawnParentOf(text) === null) s = stripStudioSignal(text).trim();
    }
    if (s && out[out.length - 1] !== s) out.push(s);
  }
  return out;
}

// mergeTurns folds a freshly fetched batch into the turns a view already holds, keyed by
// `idx` — the turn's ABSOLUTE position in the transcript (claude: the jsonl line number;
// store-backed agents: the turn index), which the Agent keeps stable across every window,
// increment and backward page.
//
// Appending blindly is wrong, and both failure modes have been seen in the shared view:
//   * store-backed agents (opencode/codex) re-send the CURRENT assistant turn each poll
//     while its parts are still growing — its idx does not change, so a plain append
//     stacks the same answer over and over;
//   * a re-poll straight after a page load, or a backward page that ends where the held
//     window begins, overlaps by a turn or two.
// Replacing by idx makes a poll idempotent; sorting by idx then keeps history in
// transcript order no matter which direction the batches arrived from (live increments
// append, "load earlier messages" (「以前の会話を読み込む」) prepends). Turns from an Agent old
// enough not to send idx are left in arrival order — nothing to key on, and that is the
// pre-existing behaviour.
export function mergeTurns<T extends Turn>(held: T[], incoming: T[]): T[] {
  if (!incoming.length) return held;
  const byIdx = new Map<number, number>();
  for (let i = 0; i < held.length; i++) {
    if (typeof held[i].idx === "number") byIdx.set(held[i].idx as number, i);
  }
  let next = held;
  for (const turn of incoming) {
    const at = typeof turn.idx === "number" ? byIdx.get(turn.idx) : undefined;
    if (at === undefined) {
      if (next === held) next = [...held];
      next.push(turn);
      if (typeof turn.idx === "number") byIdx.set(turn.idx, next.length - 1);
    } else if (JSON.stringify(next[at]) !== JSON.stringify(turn)) {
      if (next === held) next = [...held];
      next[at] = turn;
    }
  }
  if (next !== held && next.every((t) => typeof t.idx === "number")) {
    next.sort((a, b) => (a.idx as number) - (b.idx as number));
  }
  return next;
}

// coalesceUserActions surfaces user actions that Claude logs as system-tagged user turns and
// isNoise would otherwise drop: a `!` shell command (`<bash-input>` + the paired `<bash-stdout>`
// result turn) becomes a kind="bash" terminal block; a `/` slash command / skill invocation
// (`<command-name>`) becomes a kind="cmd" chip. groupTurns keeps each as its own standalone
// block. Untouched turns pass through; an orphan bash-output turn stays and is dropped by isNoise.
export function coalesceUserActions(turns: Turn[]): Turn[] {
  const out: Turn[] = [];
  for (let i = 0; i < turns.length; i++) {
    const shell = parseBashInput(turns[i]);
    if (shell !== null) {
      const paired = i + 1 < turns.length ? parseBashOutput(turns[i + 1]) : null;
      if (paired) i++; // consume the result turn
      out.push({
        ...turns[i - (paired ? 1 : 0)],
        bash: true,
        text: "$ " + shell, // plain form used for copy
        parts: [{ kind: "bash", text: shell, output: paired?.stdout || "", stderr: paired?.stderr || "" }],
      });
      continue;
    }
    const slash = parseCommand(turns[i]);
    if (slash) {
      out.push({
        ...turns[i],
        cmd: true,
        text: slash.name + (slash.args ? " " + slash.args : ""), // plain form used for copy
        parts: [{ kind: "cmd", text: slash.name, info: slash.args }],
      });
      continue;
    }
    out.push(turns[i]);
  }
  return out;
}

// partsOf returns a turn's ordered parts, synthesizing a single text part for turns
// from an older Agent that predates the parts field (backward compatible).
export function partsOf(t: Turn): Part[] {
  if (Array.isArray(t.parts) && t.parts.length) return t.parts;
  return t.text ? [{ kind: "text", text: t.text }] : [];
}

// originsOf builds the mark root key of every part, keyed to the SOURCE TURN rather than
// to the block it is about to be folded into (docs/log/69 §69.3). "" for a part that cannot
// carry a mark: no stable turn key (a pending echo), or a kind whose text does not survive
// the shared DTO verbatim — a mark there would ship a coordinate the DTO deliberately
// dropped (docs/log/69 §69.4).
function originsOf(t: Turn, parts: Part[]): string[] {
  const key = turnKey(t);
  return parts.map((p, i) => (key && MARKABLE_KINDS.has(p.kind || "") ? markRootKey(key, i) : ""));
}

// fromSession says whether a user row or block came from another session. The source tag
// alone is not enough: a queued bubble on the claude TUI route and a pending echo carry none,
// and there the envelope is the only mark.
function fromSession(t: { source?: string; text?: string }): boolean {
  if (t.source === "peer" || t.source === "spawn" || t.source === "mcp") return true;
  const text = t.text || "";
  return peerSenderOf(text) !== null || spawnParentOf(text) !== null || mcpViaOf(text) !== null;
}

// groupTurns folds consecutive same-role turns into one block (concatenating their
// ordered parts, and their text for copy) and drops noise. A block breaks on a role
// OR sidechain change so a subagent's turns stay separate from the main thread. It
// keeps the FIRST turn's idx/timestamp/branch/cwd, and for tokens sums output while
// taking the last event's input/cache as the context size.
// Timestamps are kept at BOTH ends: ts (first) orders the block, endTs (last) is what
// the footer shows. claude/codex write one turn as many rows — thinking, each tool call,
// then the answer — so the first row is the moment the model started, minutes or a day
// before the text being read. The footer must not claim that as the reply's time.
//
// `breaks` are instants (ms epoch) a block must not span: a row stamped before one and the
// next stamped at or after it start separate blocks, even for the same role. The mirror passes
// the times the Agent restored the log from backup, so a note placed at that time has the
// restored history before it and the continuation after it, not one merged assistant block.
export function groupTurns(turns: Turn[], breaks: number[] = []): Group[] {
  const out: Group[] = [];
  let lastMs = NaN; // timestamp of the newest row folded into the last block
  for (const raw of turns) {
    const t = withoutStudioSignal(raw);
    // A child agent's raw prompt, reasoning, chatter and tool log are implementation
    // detail. The parent Agent/Task/spawn_agent call is rendered as one delegation card
    // instead, keeping the main conversation readable without hiding that delegation
    // happened.
    if (isNoise(t) || t.sidechain) continue;
    const parts = partsOf(t);
    if (!parts.length) continue;
    const last = out[out.length - 1];
    const ms = t.ts ? Date.parse(t.ts) : NaN;
    const crossesBreak = breaks.some((b) => lastMs < b && b <= ms);
    if (Number.isFinite(ms)) lastMs = ms;
    // A compaction summary, a `!` bash-command block, and a `/` command chip are each
    // standalone — never merged into an adjacent turn (nor a normal turn into them).
    if (
      last &&
      !crossesBreak &&
      last.role === t.role &&
      last.sidechain === !!t.sidechain &&
      !last.compact &&
      !t.compact &&
      !last.reset &&
      !t.reset &&
      !last.bash &&
      !t.bash &&
      !last.cmd &&
      !t.cmd &&
      // A checkpoint can omit the prompt that separates a saved failed turn from its neighbor.
      !(t.role === "assistant" && (last.parts.some(isAgyExecutorFailure) || parts.some(isAgyExecutorFailure))) &&
      // A queue entry is its own bubble: its actions act on one id, and folding two entries
      // would put one entry's buttons on another's text.
      !last.queueId &&
      !t.queueId &&
      !last.resend &&
      !t.resend &&
      // An automated notice or a message from another session needs its own bubble.
      // Folding it into the member's prompt would share the badge, copy text and fork target.
      // A notice envelope can be typed by the member, so use the source tag for notices, and the
      // data the Agent recorded for one that arrives as a schedule's prompt (limit-resume).
      !last.notice &&
      !t.notice &&
      !last.project &&
      !t.project &&
      !(t.role === "user" && (last.source === "notice" || t.source === "notice" || fromSession(last) || fromSession(t)))
    ) {
      last.parts.push(...parts);
      last.origins.push(...originsOf(t, parts));
      last.partTs?.push(...parts.map(() => t.ts));
      last.folded++;
      if (t.anchorId && !last.anchors?.includes(t.anchorId)) last.anchors = [...(last.anchors || []), t.anchorId];
      if (typeof t.idx === "number") last.endIdx = t.idx; // the block's last row (useStableBlockIds)
      if (typeof t.idx === "number" && !t.pending && !t.queued) last.lastRow = t.idx;
      // Once two or more rows are folded, the block's text is a string that depends on how
      // many rows the window held, so an occurrence-number anchor cannot live there
      // (docs/log/69 §69.3.2).
      last.bodyRoot = "";
      carryEnd(last, t); // the block's end follows the last row folded in
      if (t.pending) last.pending = true;
      if (t.queued) last.queued = true;
      if (t.source) last.source = t.source; // operator origin survives a same-role merge
      if (t.peerFrom) last.peerFrom = t.peerFrom; // …and so does the sender behind a peer origin
      if (t.text) last.text += (last.text ? "\n\n" : "") + t.text;
      if (!last.model && t.model) last.model = t.model;
      if (!last.effort && t.effort) last.effort = t.effort;
      if (t.ctxWindow) last.ctxWindow = t.ctxWindow;
      last.outTok += t.outTok || 0;
      if (t.inTok || t.cacheRead || t.cacheCreate) {
        last.inTok = t.inTok || 0;
        last.cacheRead = t.cacheRead || 0;
        last.cacheCreate = t.cacheCreate || 0;
      }
    } else {
      out.push({
        role: t.role,
        sidechain: !!t.sidechain,
        compact: !!t.compact,
        reset: !!t.reset,
        resetGone: !!t.resetGone,
        note: t.note,
        bash: !!t.bash,
        cmd: !!t.cmd,
        parts: [...parts],
        text: t.text || "",
        model: t.model || "",
        effort: t.effort || "",
        ctxWindow: t.ctxWindow || 0,
        branch: t.branch || "",
        cwd: t.cwd || "",
        inTok: t.inTok || 0,
        outTok: t.outTok || 0,
        cacheRead: t.cacheRead || 0,
        cacheCreate: t.cacheCreate || 0,
        ts: t.ts,
        endTs: endOf(t) || undefined,
        idx: t.idx,
        endIdx: t.idx,
        lastRow: t.pending || t.queued ? undefined : t.idx,
        firstIdx: t.idx,
        anchorId: t.anchorId,
        anchors: t.anchorId ? [t.anchorId] : undefined,
        origins: originsOf(t, parts),
        partTs: parts.map(() => t.ts),
        bodyRoot: turnKey(t) ? markRootKey(turnKey(t), BODY_PART) : "",
        folded: 1,
        pending: !!t.pending,
        resend: t.resend,
        queued: !!t.queued,
        queueId: t.queueId,
        queueActionable: !!t.queueActionable,
        queueRestorable: !!t.queueRestorable,
        queueSteerTurnId: t.queueSteerTurnId,
        queueSteerState: t.queueSteerState,
        queueReason: t.queueReason,
        source: t.source,
        peerFrom: t.peerFrom,
        notice: t.notice,
        project: t.project,
      });
    }
  }
  return out;
}

export function isAgyExecutorFailure(part: Pick<Part, "kind" | "cause">): boolean {
  return part.kind === "error" && part.cause === "agy_executor_failure";
}

// latestContext returns the newest assistant turn's prompt breakdown (reused-cache,
// newly-cached, fresh) — the current context fill — or null if no usage is recorded
// yet (e.g. an Agent that predates the usage field, before a Stop/Start).
export function latestContext(groups: Group[]) {
  for (let i = groups.length - 1; i >= 0; i--) {
    const g = groups[i];
    if (g.role === "user") continue;
    if (g.inTok + g.cacheRead + g.cacheCreate > 0) {
      return { read: g.cacheRead, create: g.cacheCreate, fresh: g.inTok, model: g.model, window: g.ctxWindow };
    }
  }
  return null;
}

// spendOf is a turn's newly-consumed tokens (uncached input + cache creation + output).
export function spendOf(g: Group): number {
  return g.inTok + g.cacheCreate + g.outTok;
}

// ctxSizeOf is a turn's total prompt size (reused-cache + newly-cached + fresh input) —
// i.e. how much context that turn carried. 0 for turns with no recorded usage.
export function ctxSizeOf(g: Group): number {
  return g.cacheRead + g.cacheCreate + g.inTok;
}

// ctxSizeBefore / ctxSizeAfter bracket a compaction: the prompt size of the nearest
// assistant turn with usage before the compact block (the context that had piled up and
// triggered compaction) and after it (the compacted context). Return 0 when no such turn
// exists yet — before the post-compaction turn lands, or a resume with no prior turn —
// so CompactBlock can hide the effect line until both numbers are real.
export function ctxSizeBefore(groups: Group[], i: number): number {
  for (let j = i - 1; j >= 0; j--) {
    if (groups[j].role === "assistant" && ctxSizeOf(groups[j]) > 0) return ctxSizeOf(groups[j]);
  }
  return 0;
}
export function ctxSizeAfter(groups: Group[], i: number): number {
  for (let j = i + 1; j < groups.length; j++) {
    if (groups[j].role === "assistant" && ctxSizeOf(groups[j]) > 0) return ctxSizeOf(groups[j]);
  }
  return 0;
}

// foldParts walks a block's ordered parts and coalesces each maximal run of
// consecutive tool traces into one { kind:"toolrun", tools:[{p,i}] } item; every
// other part passes through as { kind:"part", p, i }. A run of length 1 still
// becomes a toolrun (ToolRun renders it inline), so callers only branch two ways.
export function foldParts(parts: Part[]): FoldItem[] {
  const items: FoldItem[] = [];
  let run: { kind: "toolrun"; tools: { p: Part; i: number }[] } | null = null;
  parts.forEach((p, i) => {
    if (p.kind === "tool") {
      if (!run) {
        run = { kind: "toolrun", tools: [] };
        items.push(run);
      }
      run.tools.push({ p, i });
    } else {
      run = null;
      items.push({ kind: "part", p, i });
    }
  });
  return items;
}
