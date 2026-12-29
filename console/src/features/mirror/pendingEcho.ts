import { samePastedPrompt, samePromptIgnoringInvisible } from "../../lib/pastedImages.ts";
import { isAgyExecutorFailure, stripStudioSignal } from "./transcript/model.ts";

export interface PendingEcho {
  text: string;
  sinceIdx: number;
  // Managed drivers send these as native API attachments, so the echoed text does
  // not contain their paths. The Codex rollout does contain the paths in its image
  // marker, which gives us a more reliable reconciliation key than a line index.
  attachmentPaths?: string[];
  /** Send time (ms) — the clock echoNeedsResync measures the stuck window against. */
  at?: number;
  /** When a stuck echo already forced a full transcript re-read (ms); one shot. */
  resyncedAt?: number;
  /** The launch seed's display echo (launchSeed.ts). What reaches the transcript is not
   * guaranteed to be the text the Console sent: the Agent may add lines (self-report hint,
   * spawn envelope), the CLI may strip characters (claude 2.1.282 removes invisible ones),
   * and a delivery retry once doubled it. A brand-new session's first user turn IS the
   * launch prompt whatever its text, so this echo lands on any real user turn. */
  launch?: boolean;
  /** The CLI removes invisible characters from the prompt before logging it (claude), so the
   * echo also matches a copy without them (samePromptIgnoringInvisible). */
  cleansInvisible?: boolean;
  /** While delivery is uncertain, an unrelated assistant error cannot settle the prompt. */
  requireUserTurn?: boolean;
  /** The original wire prompt, kept even when a retry is refused. */
  resend?: { prompt: string; sending?: boolean };
  /** The clientMessageID this input was sent under. A Managed queue entry and discard carry it
   *  back as their id, and a retry sends it again so the Agent can tell it from a new input. */
  messageID?: string;
}

// The "msg" prefix is opencode's own id shape: an Agent that still rewrites other ids leaves these
// alone, so the id comes back as sent.
const CONSOLE_MESSAGE_ID = "msg_console_";
export const newMessageID = (): string =>
  CONSOLE_MESSAGE_ID + Date.now().toString(36) + "_" + Math.random().toString(36).slice(2, 10);
/** Whether a queue entry id is one a Console minted. Such an entry belongs to the one echo with
 *  that id; its text cannot say which, since two inputs may differ only in their files. */
export const isConsoleMessageID = (id: string): boolean => id.startsWith(CONSOLE_MESSAGE_ID);

// sameEchoText reports whether text is this echo's prompt as the CLI logs or hands it back.
function sameEchoText(e: PendingEcho, text: string): boolean {
  return e.cleansInvisible ? samePromptIgnoringInvisible(text, e.text) : samePastedPrompt(text, e.text);
}

// How long an echo may sit at "Pending" on an IDLE session before we suspect our own
// copy of the transcript is incomplete rather than the send being slow.
export const ECHO_RESYNC_MS = 20000;

// echoNeedsResync reports whether a still-pending echo should trigger one full re-read
// of the transcript (cursor → 0, i.e. the initial tail window again).
//
// Reconciliation matches an echo against the turns the Console HOLDS, so a turn that
// never reached us can strand its echo forever — as when the Agent handed out a cursor
// past a half-written transcript line (see readJSONLLines) and the client, which only
// ever asks for lines after its cursor, could not ask for that turn again. A re-read is
// cheap (one windowed fetch), fixes the hole, and then the echo lands on its own; the
// one-shot flag keeps a genuinely undelivered prompt from re-reading every poll.
export function echoNeedsResync(e: PendingEcho, nowMs: number): boolean {
  if (!e.at || e.resyncedAt) return false;
  return nowMs - e.at >= ECHO_RESYNC_MS;
}

interface TranscriptTurn {
  role: string;
  source?: string;
  text?: string;
  idx?: number;
  parts?: { kind: string; cause?: string }[];
}

// The cause claude's errors.go puts on a warning the CLI logged instead of a turn (a mistyped
// slash command). Twin of CauseCLIWarning there.
const CLI_WARNING_CAUSE = "cli_warning";

// errorResolves reports whether a turn's error parts explain what happened to this echo: opencode's
// provider failure or codex's synthetic turn-rejection turn (errors.go / managedEnrich) resolve any
// echo. A CLI warning resolves only a slash-command echo: a plain prompt sent alongside the
// mistyped command is still on its way, and dropping its bubble would read as lost.
function errorResolves(t: TranscriptTurn, slash: boolean): boolean {
  // Antigravity's saved executor error belongs to its own already-delivered prompt.
  // The corresponding user turn can settle the echo when it reaches the transcript.
  return !!t.parts?.some((p) => p.kind === "error" && !isAgyExecutorFailure(p) && (slash || p.cause !== CLI_WARNING_CAUSE));
}

// A `/`-run slash command / skill invocation is never logged as the raw "/foo …" the
// user typed: claude records it as a `<command-name>/foo</command-name>…` user turn
// (hidden by isNoise, surfaced as a chip). So its optimistic echo can't reconcile by
// text and would sit at "Pending" forever. slashName pulls the command name out of the
// echo's first line; commandTurnName pulls it out of a transcript turn — matching the
// two (past the send anchor) lets the echo land. The leading "/" is part of the name in
// both forms, so "/" alone (length ≤ 1) is not a command.
function slashName(text: string): string | null {
  const first = (text || "").replace(/^\s+/, "").split("\n", 1)[0].trim();
  if (!first.startsWith("/")) return null;
  const name = first.split(/\s+/, 1)[0];
  return name.length > 1 ? name : null;
}
// Pi logs "/skill:name args" as the skill file's text followed by the args (pi agent-session.js
// _expandSkillCommand), so only the block's name can reconcile that echo.
const PI_SKILL_RE = /^<skill name="([^"]+)" location="[^"]*">\n[\s\S]*?\n<\/skill>(?:\n\n|\s*$)/;

function commandTurnName(text: string): string | null {
  const s = (text || "").replace(/^\s+/, "");
  const skill = PI_SKILL_RE.exec(s);
  if (skill) return "/skill:" + skill[1];
  // Tag order varies by command type/CLI build: built-ins log <command-name> first,
  // skills (measured on 2.1.215) log <command-message> first. Require a command tag at the
  // start (so prose merely quoting the tag can't match), then take the name wherever
  // it sits.
  if (!s.startsWith("<command-name>") && !s.startsWith("<command-message>")) return null;
  const m = s.match(/<command-name>([\s\S]*?)<\/command-name>/);
  return m && m[1].trim() ? m[1].trim() : null;
}

// echoLanded reports whether an optimistic echo's real user turn has appeared in the
// transcript. Usually the transcript line index is sufficient. For a managed native
// attachment, however, Codex can materialize the image marker in a different rollout
// item from the text, which makes that positional check miss even though the actual
// prompt is already visible. The saved attachment path is unique per upload, so use it
// as a non-positional confirmation in that case. A slash-command echo lands against its
// parsed <command-name> turn (see slashName/commandTurnName) since its text never matches.
export function echoLanded(e: PendingEcho, turns: TranscriptTurn[], isNoise: (t: TranscriptTurn) => boolean): boolean {
  const echoCmd = slashName(e.text);
  return turns.some((t) => {
    if (t.role !== "user") {
      // A turn rejected before codex ever creates one (e.g. a usage-limit-exhausted
      // send) never gets its own echoed user turn — not even the prompt is recorded —
      // so the text/attachment match below can never fire and the echo would sit at
      // "Pending" forever. Any error turn landing after the send explains what happened
      // to it, so treat it as the resolution too (driver.go's managedEnrich / opencode's
      // errors.go both emit kind="error" for exactly this; claude's errors.go does the same for
      // the warning it logs instead of a turn when a slash command is mistyped).
      return !e.requireUserTurn && t.idx !== undefined && t.idx > e.sinceIdx && errorResolves(t, !!echoCmd);
    }
    if (e.requireUserTurn && t.source && t.source !== "member") return false;
    // Slash-command / skill echo: reconcile against the parsed <command-name> turn
    // logged after the send. isNoise hides that turn and its text never equals the typed
    // "/foo", so the text match below can never catch it.
    if (echoCmd && t.idx !== undefined && t.idx > e.sinceIdx && commandTurnName(t.text || "") === echoCmd) return true;
    if (e.launch && !isNoise(t)) return true;
    // The image studio's signal line rides on the wire only (composerSend): the echo holds the
    // member's words, so the turn is compared without it, or the echo never lands.
    if (isNoise(t) || !sameEchoText(e, stripStudioSignal(t.text || ""))) return false;
    const pathsMatch = !!e.attachmentPaths?.length && e.attachmentPaths.every((path) => (t.text || "").includes(path));
    // An attachment-only turn has no caption to distinguish it from another upload.
    if (e.requireUserTurn && !e.text && e.attachmentPaths?.length) return pathsMatch;
    if (t.idx !== undefined && t.idx > e.sinceIdx) return true;
    return pathsMatch;
  });
}

// pickEcho returns the index (taken in the given order) of the eligible echo that text belongs to,
// or -1. An exact match wins over one only sameEchoText accepts after dropping invisible characters,
// so of two pending prompts that differ only that way, the one the text really is goes, not
// whichever comes first.
function pickEcho<E extends PendingEcho>(order: number[], echoes: E[], text: string, eligible: (e: E) => boolean): number {
  const exact = order.find((i) => eligible(echoes[i]) && samePastedPrompt(text, echoes[i].text));
  if (exact !== undefined) return exact;
  return order.find((i) => eligible(echoes[i]) && sameEchoText(echoes[i], text)) ?? -1;
}

// withoutDiscarded drops the echoes whose input a discard threw away (ADR 0105 decision 4, any
// reason). Such an input never becomes a transcript turn, so its echo would sit at "Pending"
// for good. An entry under a Console's id drops exactly that echo, an unconfirmed one included,
// since the discard proves it arrived. Any other entry is matched by text, one echo per
// discarded text; the discarded text is what went on the wire, so the studio signal is stripped
// like echoLanded does before comparing.
export function withoutDiscarded<E extends PendingEcho>(echoes: E[], items: { id: string; text: string }[]): E[] {
  if (!items.length || !echoes.length) return echoes;
  const out = [...echoes];
  for (const item of items) {
    const bare = stripStudioSignal(item.text);
    // A text alone cannot identify an unconfirmed send.
    const i = isConsoleMessageID(item.id)
      ? out.findIndex((e) => e.messageID === item.id)
      : pickEcho(out.map((_, j) => j), out, bare, (e) => !e.launch && !e.resend);
    if (i >= 0) out.splice(i, 1);
  }
  return out.length === echoes.length ? echoes : out;
}

// withoutRemoved drops the echo of a queue entry the member took out.
export function withoutRemoved<E extends PendingEcho>(echoes: E[], item: { id: string; text: string }): E[] {
  const text = item.text.trim();
  const i = isConsoleMessageID(item.id)
    ? echoes.findIndex((e) => e.messageID === item.id)
    : echoes.findIndex((e) => !e.resend && e.text.trim() === text);
  return i < 0 ? echoes : [...echoes.slice(0, i), ...echoes.slice(i + 1)];
}

// withoutStoppedEcho drops the echo of a prompt a stop took back out of the CLI's input box
// (issue #3290): the newest echo of that text among those that existed when the stop was
// pressed. An echo created while the stop was in flight belongs to a new send, even with the
// same text, and stays; so does everything when the stopped one has already landed.
export function withoutStoppedEcho<E extends PendingEcho & { id: number }>(
  echoes: E[],
  text: string,
  idsAtStop: ReadonlySet<number>,
): E[] {
  const newestFirst = echoes.map((_, j) => echoes.length - 1 - j);
  const i = pickEcho(newestFirst, echoes, text, (e) => idsAtStop.has(e.id) && !e.launch);
  return i < 0 ? echoes : [...echoes.slice(0, i), ...echoes.slice(i + 1)];
}
