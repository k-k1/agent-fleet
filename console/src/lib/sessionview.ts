// Presentation helpers for a session object, shared by the left-pane Sessions
// list and the terminal pane header so both render a session identically: a
// display name, and a status chip (codicon + label + color class). Per-kind
// nuances come from the agent registry (fixedAliveChip / namedByLabel) instead of
// inline `kind === "shell"` checks.
import { agentOf } from "../agents/registry.ts";
import type { StateInfo } from "../agents/registry.ts";
import type { Session } from "../types/session.ts";
import { t, tCount } from "./i18n/index.ts";
import type { MsgKey } from "./i18n/index.ts";
import { zonedParts } from "./intl.ts";

// backgroundBusyKey maps the agent's reason (claude.BGReason*) to the chip's wording.
// Unknown / absent → the generic line: the reason only refines the label, so a value we
// don't recognise must never cost the user the badge itself. "process" has no entry
// because a run_in_background worker IS what the generic wording already describes.
const BG_REASON_KEYS: Record<string, MsgKey> = {
  subagent: "state.idle_bg_subagent",
  shell: "state.idle_bg_shell",
};
const backgroundBusyKey = (reason: string | undefined): MsgKey =>
  (reason && BG_REASON_KEYS[reason]) || "state.idle_bg";

// stamp formats a timestamp as MMDD-HHMM (matching the agent's claude --name), so
// shell rows show a launch time consistent with claude rows.
export const stamp = (iso: string | undefined): string => {
  const z = zonedParts(iso ?? "");
  if (!z) return "";
  const p = (n: number) => String(n).padStart(2, "0");
  return `${p(z.month)}${p(z.day)}-${p(z.hour)}${p(z.minute)}`;
};

// LABEL_TAG_RE matches the leading tag the Agent puts on a label
// (workspace/agent/internal/session/label.go): both the old `[AF] ` and the newer
// `[AF:<name>] ` that carries the session name. The label is baked into meta at creation
// time, so across an upgrade both shapes are on screen at once — stripping only one would
// leave the tag on older sessions' rows.
export const LABEL_TAG_RE = /^\[AF(?::[A-Za-z0-9][A-Za-z0-9_-]*)?\]\s*/;

// stripLabelTag removes that tag for display; a label without one travels unchanged.
export const stripLabelTag = (label: string): string => label.replace(LABEL_TAG_RE, "").trim();

// displayName: the user-supplied title when set (any kind); else a claude session's
// --name minus the "[AF:<name>] " tag; else "{repo} @MMDD-HHMM", with the directory's own name
// standing in for a space or home session, which records no repo. The kind is shown by the
// badge, so no [AF]/[SH] prefix is needed. namedByLabel is false only for shell.
export const displayName = (s: Session): string => {
  if (s.title) return s.title;
  if (agentOf(s.kind).caps.namedByLabel && s.label) return stripLabelTag(s.label);
  const dirName = (s.dir || s.path || "").split("/").filter(Boolean).pop();
  return `${s.repo || dirName || s.name} @${stamp(s.createdAt)}`;
};

// What stateInfo actually reads. Structural on purpose: Session satisfies it, and so
// does the recipient-side SharedSession (docs/log/59) — a shared row must show the same
// working / idle / question chip as the owner's own rail, from the same code, or the two
// sides drift apart in exactly the way that makes a shared list untrustworthy.
export interface SessionState {
  kind?: string;
  alive?: boolean;
  state?: string;
  resumable?: boolean;
  backgroundBusy?: boolean;
  /** What is running: "process" | "subagent" | "shell". Unknown/unset falls back to the generic wording. */
  backgroundBusyReason?: string;
  exitReason?: string;
  exitCode?: number;
  exitSignal?: number;
  rateLimitResumeAt?: string;
  /** The interaction that was still awaiting an answer when the session was stopped (docs/log/75). Only set on stopped rows. */
  carried?: string;
  /** The last handoff this session proposed has not been launched. Live and stopped rows alike. */
  handoffPending?: boolean;
  /** The Agent settled the session to idle because the input of its last turn never reached the CLI. */
  inputNotDelivered?: boolean;
  /**
   * Live watches the session is waiting on, as counted by the mirror header from its own
   * subscription list. Session rows never carry it; they carry `wakers` instead.
   */
  watchCount?: number;
  /**
   * What would start the session again, from the Agent's row (absent when it holds nothing, and
   * when `wakersUnknown`). `listed` is the size of the member's watch list; stateInfo uses only
   * that, and only when `watchCount` is not given. `watches` / `timers` count built-in
   * subscriptions and notices in delivery too, so they are not the number to print.
   */
  wakers?: { watches: number; timers: number; listed?: number };
  wakersUnknown?: boolean;
}

// handoffChip is the "…, and a handoff is waiting to be launched" chip, in the two run states
// where the session itself is not going to move again on its own. The full wording names both
// halves ("waiting for input · handoff pending") because that is what the tooltip and the pane
// head have room for; `short` is what the rail row shows next to the icon.
const handoffChip = (idle: boolean): StateInfo => ({
  cls: idle ? "on handoff" : "off handoff",
  icon: "git-branch",
  text: idle ? t("state.idle_handoff") : t("state.stopped_handoff"),
  short: t("state.handoff_short"),
});

// An older Agent can confirm a stopped window limit by reporting a future booking alone.
export function usageLimitState(
  s: Pick<Session, "alive" | "state" | "rateLimitResumeAt" | "stoppedLimit">,
  state = s.state,
  now = Date.now(),
): "limited" | "spend_limit" | undefined {
  if (state === "limited" || state === "spend_limit") return state;
  if (s.alive || (state && state !== "stopped")) return undefined;
  return s.stoppedLimit ?? (Date.parse(s.rateLimitResumeAt ?? "") > now ? "limited" : undefined);
}

// resumeClock renders a reserved resume instant for the rate-limited chip: "19:50",
// or "08/20 07:15" when it is not today (a weekly window can land days out, and a bare
// time would then read as "in a few minutes"). "" for absent/unparsable input — the
// chip then says only that the session is waiting, which is still true.
export const resumeClock = (iso: string | undefined, now: Date = new Date()): string => {
  const z = zonedParts(iso ?? "");
  if (!z) return "";
  const n = zonedParts(now);
  const p = (v: number) => String(v).padStart(2, "0");
  const hm = `${p(z.hour)}:${p(z.minute)}`;
  const sameDay = !!n && n.year === z.year && n.month === z.month && n.day === z.day;
  return sameDay ? hm : `${p(z.month)}/${p(z.day)} ${hm}`;
};

// exitLabel describes why a stopped session's agent process died, when the pane
// recorder caught an abnormal end. Returns null for a clean quit or a deliberate stop
// (no reason recorded) — those keep the plain stopped chip.
export const exitLabel = (s: SessionState): { text: string; hint: string } | null => {
  switch (s.exitReason) {
    case "oom":
      return {
        text: t("exit.oom.text"),
        hint: t("exit.oom.hint", { code: s.exitCode ?? 137 }),
      };
    case "killed":
      return {
        text: t("exit.killed.text"),
        hint: t("exit.killed.hint", { signal: s.exitSignal ?? 9 }),
      };
    case "crashed":
      return {
        text: t("exit.crashed.text"),
        hint: s.exitSignal
          ? t("exit.crashed.hint_signal", { signal: s.exitSignal })
          : t("exit.crashed.hint_code", { code: s.exitCode ?? "?" }),
      };
    default:
      return null;
  }
};

// stateClass turns a stateInfo `cls` ("off question", "on handoff", …) into the class list of a
// chip of block `block`: every state token becomes `<block>--<token>` ("session-state
// session-state--off session-state--question"). A bare `.off` / `.question` is a name many
// feature stylesheets reuse, so each block owns its own modifiers.
export const stateClass = (block: string, cls: string): string =>
  [block, ...cls.split(" ").filter(Boolean).map((c) => `${block}--${c}`)].join(" ");

// stateInfo maps a session to its status chip (codicon + label + color class).
export const stateInfo = (s: SessionState): StateInfo => {
  if (!s.alive) {
    // A stopped claude whose working dir was deleted can't be resumed (archive only).
    if (s.resumable === false) return { cls: "off dead", icon: "circle-slash", text: t("state.folder_missing") };
    // An abnormal end (crash / OOM) gets a warning chip so the row stands out from a
    // clean stopped row; the reason detail rides the row tooltip.
    const ex = exitLabel(s);
    if (ex) return { cls: "off warn", icon: "warning", text: ex.text };
    // An interaction was still awaiting an answer when the session was stopped
    // (docs/log/75). Saying only "stopped" makes a row holding an unanswered question
    // indistinguishable from one that was merely put away — and since a session waiting on a
    // human can be stopped too (docs/log/75 P2), without this the question is, from the
    // user's side, silently lost. It takes the question colours (the attention side) but
    // keeps `off`, so "not running right now" still reads.
    switch (s.carried) {
      case "question":
        return { cls: "off question", icon: "question", text: t("state.stopped_question") };
      case "plan":
        return { cls: "off question", icon: "checklist", text: t("state.stopped_plan") };
      case "permission":
        return { cls: "off question", icon: "shield", text: t("state.stopped_permission") };
    }
    // The usage-limit auto-resume is booked with the scheduler and outlives the stop, so the
    // agent keeps sending its instant on a stopped row (state stays "stopped": this is not a
    // limited/busy state). Without this the row read as plain "Stopped" with no hint that a
    // resume is coming. A past instant says nothing, hence the remainingShort guard.
    if (remainingShort(s.rateLimitResumeAt)) {
      const at = resumeClock(s.rateLimitResumeAt);
      if (at) return { cls: "off resume", icon: "watch", text: t("state.stopped_auto_resume", { at }), short: at };
    }
    // A handoff the session proposed and nobody launched. Ranked below a carried interaction —
    // an unanswered question is someone waiting on a reply, a handoff is work that can be
    // started whenever — but above the plain stopped chip, which is what makes a session look
    // finished when its next step has not been started.
    if (s.handoffPending) return handoffChip(false);
    return { cls: "off", icon: "debug-pause", text: t("state.stopped") };
  }
  // shell has no working/idle state model — alive means it's running.
  if (agentOf(s.kind).caps.fixedAliveChip) return { cls: "on", icon: "pulse", text: t("state.running") };
  // claude (hooks), opencode (plugin) and codex (injected hooks) all report
  // working/idle. opencode (a running question tool in its store) and codex (an
  // unanswered request_user_input in the rollout tail) also derive "question".
  // An empty state = idle.
  switch (s.state) {
    case "compacting":
      return { cls: "working", icon: "loading", spin: true, text: t("state.compacting") };
    case "working":
      return { cls: "working", icon: "loading", spin: true, text: t("state.working") };
    case "question":
      return { cls: "question", icon: "question", text: t("state.question") };
    case "plan":
      return { cls: "question", icon: "checklist", text: t("state.plan") };
    case "permission":
      return { cls: "question", icon: "shield", text: t("state.permission") };
    // The CLI parked the pane on a menu only a human keypress clears (claude's usage-limit
    // menu). Grouped with the question colours because it is an attention state: the turn
    // is over and nothing moves until someone acts in the pane. Deliberately NOT "idle" —
    // the backend refuses prompt injection here, since typed text would land on the menu.
    case "blocked":
      return { cls: "question", icon: "debug-disconnect", text: t("state.blocked") };
    // The turn was cut off by a usage limit and the session is simply waiting for the
    // window to reset (claude: the menu is already auto-dismissed, or the limit never
    // showed one; codex managed: usageLimitExceeded). Deliberately NOT "idle" — it looked
    // exactly like a finished turn, so nothing on screen said why the session stopped or
    // when it moves again (docs/log/47 §4-9). Separate from "blocked" because nobody has to
    // act: rateLimitResumeAt is when the reserved auto-resume fires. It keeps the question
    // colours (so the row is readable at a glance as "not running") but adds "limited",
    // which drops the bold weight — it must not shout as loudly as an unanswered question.
    case "limited": {
      const at = resumeClock(s.rateLimitResumeAt);
      return {
        cls: "question limited",
        icon: "watch",
        text: at ? t("state.rate_limited_at", { at }) : t("state.rate_limited"),
      };
    }
    // The usage limit that WAITING never clears: the org's monthly spend limit / an
    // exhausted credit balance (agent: agents.StateSpendLimit, docs/log/47 §4-10). It arrives
    // as the same 429 as the time windows above, so only the wording tells them apart —
    // and showing the rate-limited wording here would park the user on a reset that never
    // comes. The
    // next move is a billing one (raise the limit / add credits), so it takes the loud
    // question colours like blocked / auth rather than the calmer limited tint.
    case "spend_limit":
      return { cls: "question", icon: "credit-card", text: t("state.spend_limit") };
    // The workspace's claude login expired (agent: agents.StateAuth). Separate from
    // "blocked" because the next move is the opposite one: a usage limit lifts on its
    // own, an expired login never does — it needs re-authentication now. NOT "idle" for the same
    // reason as blocked, only worse: the pane looks like it is waiting for input, but a
    // prompt sent here is accepted and no turn ever starts (the backend now refuses it).
    case "auth":
      return { cls: "question", icon: "key", text: t("state.auth_expired") };
    default:
      // Idle by hook, but background work is still running: show it's not actually done
      // (spinner + the background-running label alongside idle). When the agent could name
      // WHAT is running, say that instead — "subagent running" tells the user their Task
      // is still writing, where the generic line leaves them guessing whether anything
      // is happening at all. An unknown reason (older agent, a value we don't map) falls
      // back to the generic text rather than showing nothing.
      if (s.backgroundBusy)
        return { cls: "bg", icon: "loading", spin: true, text: t(backgroundBusyKey(s.backgroundBusyReason)) };
      // Idle only because the input never reached the CLI (inputNotDelivered): not a finished
      // turn, and the composer may still hold the prompt. Ranked above the handoff and watch
      // chips because the next move is the member's (resend or open the terminal), and below
      // backgroundBusy, which is a fact about work that really is running. The Agent clears the
      // flag on a resend or the next turn, so the chip needs no state of its own.
      if (s.inputNotDelivered)
        return { cls: "question undelivered", icon: "warning", text: t("state.input_not_delivered"), short: t("state.input_not_delivered_short") };
      // Idle, and the turn left a handoff proposal behind that nobody has launched. Ranked
      // BELOW backgroundBusy on purpose: background work still finishes on its own and the
      // handoff chip takes its place as soon as it does, whereas a session showing the plain
      // idle chip is one the user has no reason to open again.
      if (s.handoffPending) return handoffChip(true);
      // Idle with live watches: the session is not finished, it is waiting for an event the
      // user cannot otherwise see from the header. Ranked below backgroundBusy (a running
      // command is the more urgent fact and keeps its own chip) and below a pending handoff
      // (an action the user has to take); 0 / absent keeps the plain idle chip.
      //
      // N is the member's watch list size (timers included), so the row, the card and the mirror
      // header print the same number. The row's `wakers.listed` carries it; watches + timers is
      // never a stand-in because it also counts built-ins and notices in delivery, which the list
      // leaves out. An Agent that does not send `listed` gives the plain idle chip rather than a
      // wrong count. The mirror's live count wins over the row's when both are given.
      const watches = s.watchCount ?? s.wakers?.listed ?? 0;
      if (watches > 0) return { cls: "on", icon: "eye", text: tCount("state.idle_watches", watches) };
      return { cls: "on", icon: "check", text: t("state.idle") };
  }
};

// needsAttention is "this session waits for a person": stateInfo gives it the question colour and
// not `limited`, which needs nobody. Read off stateInfo so the work-item board and the session
// list cannot name one session differently (ADR 0143 decision 2).
export const needsAttention = (s: SessionState): boolean => {
  const cls = stateInfo(s).cls.split(" ");
  return cls.includes("question") && !cls.includes("limited");
};

// Folds the remaining time until a future instant into "1h20m" / "12m". Past, empty and
// unparsable values all give "".
//
// That "" is a requirement: the keep-awake pin's badge (docs/log/75) has to disappear once
// the pin expires — leaving it up lets users assume they are still protected. The same
// applies to the admin screen's scheduled stop: a negative remaining time says nothing (the
// next sweep either stops the session or records why it did not).
export const remainingShort = (until: string | undefined, now: Date = new Date()): string => {
  const t = new Date(until ?? "");
  if (isNaN(t.getTime())) return "";
  const ms = t.getTime() - now.getTime();
  if (ms <= 0) return "";
  const mins = Math.ceil(ms / 60000);
  if (mins < 60) return `${mins}m`;
  const h = Math.floor(mins / 60);
  const m = mins % 60;
  return m ? `${h}h${m}m` : `${h}h`;
};

// Elapsed time since `since`, in the same compact form as remainingShort ("45m", "21h", "2d3h").
// "" for an unparseable instant; a time in the future (clock skew) reads as "0m".
export const elapsedShort = (since: string | undefined, now: Date = new Date()): string => {
  const t = new Date(since ?? "");
  if (isNaN(t.getTime())) return "";
  const mins = Math.max(0, Math.floor((now.getTime() - t.getTime()) / 60000));
  if (mins < 60) return `${mins}m`;
  const h = Math.floor(mins / 60);
  if (h < 48) return `${h}h`;
  const d = Math.floor(h / 24);
  const rh = h % 24;
  return rh ? `${d}d${rh}h` : `${d}d`;
};

// How long a single pin holds. The Agent caps it at 24h; extending means pressing again
// (docs/log/75).
export const KEEP_AWAKE_HOURS = 4;
