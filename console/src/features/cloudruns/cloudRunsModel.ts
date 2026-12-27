import { t as tr, type MsgKey } from "../../lib/i18n/index.ts";
import type { Group, Part, Turn } from "../mirror/transcript/types.ts";

/** One af-aws-exec or af-gcloud-exec run, as the Agent's run spool holds it (ADR 0126 decision 1).
 *  It names the identity the command ran as and never the command's arguments, except the SSM
 *  target (`target`), the one argument an SSM row may carry. An af-aws-exec run that started has
 *  no end: the wrapper becomes the command, so nothing sees how it ended; only a refused run has
 *  `endedAt` and `refused`. af-gcloud-exec supervises its command, so its rows also get `exit`. */
export interface CloudRun {
  id: string;
  provider: string;
  session?: string;
  startedAt: string;
  codexExecId?: string;
  endedAt?: string;
  profile?: string;
  account?: string;
  role?: string;
  region?: string;
  source?: string;
  program?: string;
  service?: string;
  operation?: string;
  /** Let through by an approval that did not come through the Control Plane (ADR 0126). */
  approvedOutsideConsole?: boolean;
  refused?: string;
  /** The shared sign-in the profile logs in through. */
  signIn?: string;
  /** The SSM target of a session start. */
  target?: string;
  /** The identity is what Settings names for an SSM pane, not what STS confirmed, and the row has
   *  no exit status (the pane resolves its credentials in its own shell). Not an af-aws-exec run. */
  identityFromSettings?: boolean;
  /** The command's exit status, when its wrapper saw it end (af-gcloud-exec). */
  exit?: number;
  /** A Google Cloud run's project, the account its token was minted for, and the service
   *  account it impersonates. */
  project?: string;
  principal?: string;
  impersonates?: string;
}

/** sameRuns keeps the previous array when the rows did not change: it feeds the block memo in
 *  MirrorView, and a fresh array every poll would rebuild every block. The whole row is compared:
 *  a run is written in steps (begin, the resolved identity, the end), and a key of a few fields
 *  misses a step that sets only others (a Google Cloud run's project and account). */
export function sameRuns(prev: CloudRun[], next: CloudRun[]): CloudRun[] {
  return JSON.stringify(prev) === JSON.stringify(next) ? prev : next;
}

/** parseCloudRuns keeps the well-formed rows of a `cloudRuns` or `runs` payload. */
export function parseCloudRuns(v: unknown): CloudRun[] {
  if (!Array.isArray(v)) return [];
  return v.filter(
    (r): r is CloudRun =>
      !!r && typeof r === "object" && typeof (r as CloudRun).id === "string" && typeof (r as CloudRun).startedAt === "string",
  );
}

const REFUSED: Record<string, MsgKey> = {
  login_required: "cloudruns.refused_login_required",
  usage: "cloudruns.refused_usage",
  refused: "cloudruns.refused_refused",
  confirm_required: "cloudruns.refused_confirm",
};

/** The parts of a run's line, in order; empty parts are left out. `brief` leaves out the identity
 *  (profile, account and role or project and account, region): a group whose runs all share one
 *  names it once on its head, and repeating it on every line is the noise the group removes. */
export function cloudRunParts(r: CloudRun, brief = false, showStarted = false): string[] {
  const who = r.provider === "gcp" ? gcpWho(r) : [r.account, r.role].filter(Boolean).join(" / ");
  const cmd = [r.program, r.service, r.operation].filter(Boolean).join(" ");
  const end = r.refused
    ? tr(REFUSED[r.refused] ?? "cloudruns.refused_refused")
    : typeof r.exit === "number"
      ? tr("cloudruns.exit", { code: r.exit })
      : showStarted ? tr("cloudruns.started") : "";
  return [
    brief ? "" : r.profile ?? "",
    brief ? "" : who,
    brief ? "" : r.region ?? "",
    r.source ? tr("cloudruns.via", { source: r.source }) : "",
    r.signIn ? tr("cloudruns.sign_in", { name: r.signIn }) : "",
    cmd,
    r.target ? tr("cloudruns.target", { target: r.target }) : "",
    r.identityFromSettings ? tr("cloudruns.from_settings") : "",
    r.approvedOutsideConsole ? tr("cloudruns.outside_console") : "",
    end,
  ].filter(Boolean);
}

function gcpWho(r: CloudRun): string {
  const as = r.impersonates ? tr("cloudruns.impersonates", { sa: r.impersonates, by: r.principal ?? "" }) : r.principal ?? "";
  return [r.project, as].filter(Boolean).join(" / ");
}

/** providerLabel is the provider's name as a reader knows it ("AWS", "Google Cloud"). */
export function providerLabel(provider: string): string {
  return provider === "gcp" ? "Google Cloud" : provider ? provider.toUpperCase() : "Cloud";
}

/** The WS bar's brand icon of a provider, so a run reads as the same cloud as the bar's badge. */
export function providerIcon(provider: string): string {
  return provider === "aws" ? "brand:aws" : provider === "gcp" ? "brand:gcp" : "cloud";
}

/** failedRun: the wrapper refused the run, or the command it supervised exited non-zero. */
export const failedRun = (r: CloudRun) => !!r.refused || (typeof r.exit === "number" && r.exit !== 0);

/** identityKey groups runs that ran as the same identity, so a summary names it once. */
function identityKey(r: CloudRun): string {
  return [r.provider, r.profile, r.account, r.role, r.project, r.principal, r.impersonates, r.region].join("\x1f");
}

/** The summary line of several runs: one identity once with the count, or the profiles of
 *  several. Failures are counted apart, so a refused run is never hidden inside the count. */
export function cloudRunSummary(runs: CloudRun[]): { text: string; failed: number; providers: string[]; oneIdentity: boolean } {
  const providers = [...new Set(runs.map((r) => r.provider))];
  const failed = runs.filter(failedRun).length;
  const ids = new Set(runs.map(identityKey));
  let text: string;
  if (ids.size === 1) {
    const r = runs[0];
    const who = r.provider === "gcp" ? gcpWho(r) : [r.account, r.role].filter(Boolean).join(" / ");
    text = [r.profile ?? "", who, r.region ?? ""].filter(Boolean).join(" · ");
  } else {
    const profiles = [...new Set(runs.map((r) => r.profile || "?"))];
    text = profiles.join(", ");
  }
  return { text, failed, providers, oneIdentity: ids.size === 1 };
}

// ── Placement on tool calls ──────────────────────────────────────────────────────────────

// Shell tools of the kinds the mirror draws. A run started by a script is attributed to the
// shell call that ran the script, so only a shell call may take a run it does not name.
const SHELL_TOOL = /^(bash|shell|exec_command|local_shell|run_shell_command|run_in_terminal|execute_command|terminal)$/i;

// The wrapper as a command word: at the start, or after a space, a path, a quote or a shell
// operator, and followed by a space, a quote, an operator or the end. `my-af-aws-exec` is another
// program, and `af-aws-exec()` defines a function rather than running one, so "(" never follows.
const WRAPPER: Record<string, RegExp> = {
  aws: /(?:^|[\s/'"`;&|(])af-aws-exec(?:[\s'"`;&|)<>]|$)/,
  gcp: /(?:^|[\s/'"`;&|(])af-gcloud-exec(?:[\s'"`;&|)<>]|$)/,
};
// Only match a single static invocation of the wrapper. A command separator can
// introduce another run, and "--" hands the remaining arguments to the child.
const AWS_OPTION_VALUE = String.raw`(?:[^\s'"\\$\x60;&|()<>#*?\[\]{}~]+|'[^'\r\n]*'|"[^"\\$\x60\r\n]*")`;
const AWS_OPTION = String.raw`[ \t]+(?:--(?:profile|region|account)(?:=|[ \t]+)${AWS_OPTION_VALUE}|--(?:login|no-login|keep-aws-config|quiet)|-q)`;
// Tilde expansion keeps the path in one shell word. Parameter expansion can split it.
const AWS_WRAPPER = String.raw`(?:"(?:[^"\\$\x60\r\n]*/)?af-aws-exec"|'(?:[^'\r\n]*/)?af-aws-exec'|(?:[^\s'"\\$\x60;&|()<>#*?\[\]{}]+/)?af-aws-exec)`;
const AWS_PROBE = new RegExp(
  String.raw`^(?:sudo[ \t]+)?${AWS_WRAPPER}(?:${AWS_OPTION})*[ \t]+(?:--list|-h|--help|--version)(?:${AWS_OPTION})*$`,
);

const commandOf = (p: Part) => p.command || p.info || "";

function escapeRe(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** namesRun says whether a call's command visibly runs this provider's wrapper with this
 *  run's profile. Best effort: a label cut at 80 characters may hide the profile. */
function namesRun(text: string, r: CloudRun): boolean {
  const w = WRAPPER[r.provider];
  if (!w || !w.test(text)) return false;
  if (!r.profile) return true;
  return new RegExp("--profile(?:=|\\s+)['\"]?" + escapeRe(r.profile) + "(?:['\"\\s]|$)").test(text);
}

/** toolKey addresses one part of one block: the block's stable idx and the part's position. */
export const toolKey = (groupIdx: number, partIdx: number) => groupIdx + ":" + partIdx;

export interface RunPlacement {
  /** Runs drawn on a tool call, keyed by toolKey. */
  onTool: Map<string, CloudRun[]>;
  /** AWS runs in a turn with an opaque launch, keyed by the block's stable idx. */
  inWork: Map<number, CloudRun[]>;
  /** Runs without a tool or work trace: drawn between the turns. */
  loose: CloudRun[];
}

/** Only surface the runtime command trace when it supplies an AWS run's launch. The
 * ordinary cell trace already displays the model's call and carries its output. */
export function hideUnlinkedCodexCommands(turns: Turn[], runs: CloudRun[]): Turn[] {
  const ids = new Set<string>();
  for (const r of runs) {
    if (r.provider === "aws" && r.codexExecId) ids.add(r.codexExecId);
  }
  return turns.filter((turn) => {
    const id = turn.parts?.[0]?.codexExecId;
    return !id || ids.has(id);
  });
}

/** A Codex runtime command row: when it arrived, and where it is in the transcript. */
export interface CodexLaunch {
  ms: number;
  row: number;
}

/** Read before hideUnlinkedCodexCommands: a row it hides still says that a nested command ran,
 *  which stops takeEarlier. */
export function codexLaunches(turns: Turn[]): CodexLaunch[] {
  return turns.flatMap((turn) => {
    const ms = turn.parts?.[0]?.codexExecId && turn.ts ? Date.parse(turn.ts) : NaN;
    // A row without a number counts as the newest one: guessing less is the safe side.
    return Number.isFinite(ms) ? [{ ms, row: turn.idx ?? Infinity }] : [];
  });
}

function appendRun<K>(placement: Map<K, CloudRun[]>, key: K, run: CloudRun) {
  const list = placement.get(key);
  if (list) list.push(run);
  else placement.set(key, [run]);
}

/** The calls of one block that can take a run, as positions in its parts (-1: none). */
interface Candidates {
  /** The latest call whose command names the wrapper and the run's profile. */
  named: number;
  /** The latest shell call. */
  shell: number;
  /** The latest Codex cell whose nested commands the transcript does not show (AWS only). */
  opaque: number;
}

/** `earlier` marks a block of an earlier turn, where only a tool that runs commands takes a
 *  run: a search for the wrapper's name, or a print-only cell, started nothing. */
function candidates(g: Group, r: CloudRun, at: number, earlier: boolean): Candidates {
  const c: Candidates = { named: -1, shell: -1, opaque: -1 };
  g.parts.forEach((p, i) => {
    if (p.kind !== "tool" || p.codexExecId) return;
    const ts = g.partTs?.[i];
    const ms = ts ? Date.parse(ts) : NaN;
    if (!Number.isFinite(ms) || ms > at) return;
    const cmd = commandOf(p);
    if (earlier && !SHELL_TOOL.test(p.tool || "") && p.tool !== "Monitor") return;
    if (r.provider === "aws") {
      if (p.noShell) return;
      if (p.tool === "exec") {
        c.opaque = i;
        return;
      }
      if (AWS_PROBE.test(cmd.trim())) return;
    }
    const isShell = SHELL_TOOL.test(p.tool || "");
    if ((c.opaque < 0 || isShell) && namesRun(cmd, r)) c.named = i;
    if (isShell) c.shell = i;
  });
  return c;
}

/** takeRun puts a run on one of the block's calls, or in its work trace after an opaque launch.
 *  False: nothing in the block can take it. */
function takeRun(placement: RunPlacement, g: Group, r: CloudRun, at: number, earlier = false): boolean {
  const idx = g.idx as number;
  const c = candidates(g, r, at, earlier);
  if (c.opaque >= 0 && c.named <= c.opaque) {
    appendRun(placement.inWork, idx, r);
    return true;
  }
  const i = c.named >= 0 ? c.named : c.shell;
  if (i < 0) return false;
  appendRun(placement.onTool, toolKey(idx, i), r);
  return true;
}

/** Whether the block did something by the run's start that may have launched it without being a
 *  candidate: a subagent, or a Codex command candidates() does not judge. */
function mayHaveLaunched(g: Group, at: number): boolean {
  return g.parts.some((p, i) => {
    const ts = g.partTs?.[i];
    if (!ts || !(Date.parse(ts) <= at)) return false;
    return p.kind === "delegation" || (p.kind === "tool" && (!!p.codexExecId || (p.tool === "exec" && !p.noShell)));
  });
}

/** takeEarlier looks back from block `b`, which had no candidate, for the call of an earlier
 *  turn's background command. It stops at anything that may have launched the run another way
 *  (a subagent, a Codex cell or command, the member's own `!` command): that turn's calls, and
 *  older ones, are then a worse guess than no call. No command text overrides this, because a
 *  label that mentions the wrapper is not proof that the call ran it. `launches` are the
 *  codexLaunches; one after the block before the taking one stops it too. */
function takeEarlier(placement: RunPlacement, blocks: { g: Group }[], b: number, r: CloudRun, at: number, launches: CodexLaunch[]): boolean {
  for (let i = b; i >= 0; i--) {
    const g = blocks[i].g;
    // The member's own `!` command: from here on the run may well be its.
    if (g.bash) return false;
    if (g.role !== "assistant") continue;
    if (mayHaveLaunched(g, at)) return false;
    // A hidden row is in no block, so it counts from the block before this one. Row numbers say
    // which side of that block it is: its time can equal the prompt's to the millisecond.
    const after = blocks[i - 1]?.g.lastRow ?? -1;
    if (launches.some((l) => l.row > after && l.ms <= at)) return false;
    if (i < b && typeof g.idx === "number" && g.partTs && takeRun(placement, g, r, at, true)) return true;
  }
  return false;
}

/**
 * placeRuns attributes each run to the tool call that made it. The candidates are the calls of
 * the assistant block the run started in (no member prompt between the call and the run), made
 * at or before the run's start. Among them, the latest call whose command names the wrapper and
 * the run's profile wins: a loop or a long command can start several runs after later calls.
 * Without one, the latest shell call takes it (a script that runs the wrapper itself). A run that
 * starts after an opaque launch can still appear in that block's work trace.
 * When that block has no candidate, or the run started after a member prompt, a background
 * command from an earlier turn launched it: the nearest earlier block with a candidate takes it
 * by the same rules (takeEarlier). Otherwise it would hang under the latest reply.
 * Not before its own call could be missing: while `turnRunning`, or after a prompt with no reply
 * yet, the walk waits for a reply row newer than the run (a poll can carry the run first, with a
 * status read before the turn began, and some kinds write a turn's row only as it goes).
 * An unresolved Codex exec may have launched the AWS run. Require a later explicit match
 * in that case, since timing alone cannot establish which call ran the wrapper.
 * That opaque-cell rule is AWS only, to preserve the existing Google Cloud placement.
 */
export function placeRuns(groups: Group[], runs: CloudRun[], turnRunning = false, launches: CodexLaunch[] = []): RunPlacement {
  const placement: RunPlacement = { onTool: new Map(), inWork: new Map(), loose: [] };
  const { onTool, inWork, loose } = placement;
  if (!runs.length) return placement;
  const blocks = groups.map((g) => ({ g, start: g.ts ? Date.parse(g.ts) : NaN }));
  let newestReply = -Infinity;
  for (const { g } of blocks) {
    if (g.role !== "assistant") continue;
    for (const ts of g.partTs ?? []) newestReply = Math.max(newestReply, (ts && Date.parse(ts)) || -Infinity);
  }
  const codexTools = new Map<string, string | null>();
  for (const { g } of blocks) {
    const idx = g.idx;
    if (g.role !== "assistant" || typeof idx !== "number") continue;
    g.parts.forEach((p, i) => {
      if (p.kind === "tool" && p.codexExecId) {
        codexTools.set(p.codexExecId, codexTools.has(p.codexExecId) ? null : toolKey(idx, i));
      }
    });
  }
  for (const r of runs) {
    const at = Date.parse(r.startedAt);
    // An SSM pane's start is the member's press, not a command any call ran (ADR 0126 decision 3).
    if (r.identityFromSettings || Number.isNaN(at)) {
      loose.push(r);
      continue;
    }
    const execId = r.provider === "aws" ? r.codexExecId : undefined;
    // A nested command's completion may appear after the run started or even in
    // a later block. Its ID is independent of the ordering of exec and wait.
    const exactTool = execId ? codexTools.get(execId) : undefined;
    if (exactTool) {
      appendRun(onTool, exactTool, r);
      continue;
    }
    // The newest block started at or before the run: the run happened in it, or after it. A block
    // without a time (a just-sent echo, a queued bubble) is skipped: it has not reached the
    // transcript, so the agent has not run that prompt and no run can come from it.
    let b = -1;
    for (let i = 0; i < blocks.length; i++) {
      if (Number.isFinite(blocks[i].start) && blocks[i].start <= at) b = i;
    }
    const g = b >= 0 ? blocks[b].g : undefined;
    if (!g) {
      loose.push(r);
      continue;
    }
    if (g.role !== "user") {
      if (typeof g.idx !== "number" || !g.partTs) {
        loose.push(r);
        continue;
      }
      if (execId) {
        appendRun(inWork, g.idx, r);
        continue;
      }
      if (takeRun(placement, g, r, at)) continue;
    }
    // A Codex run that names its command waits for that command's row instead.
    const waiting = !!execId || (!(newestReply > at) && (turnRunning || g.role === "user"));
    if (waiting || !takeEarlier(placement, blocks, b, r, at, launches)) loose.push(r);
  }
  return placement;
}

/** The runs a closed fold hides: those on the calls at `parts` of one block, and the block's
 *  work-trace runs when the fold holds the work trace. In start order. */
export function foldedRuns(placement: RunPlacement, groupIdx: number, parts: number[], work: boolean): CloudRun[] {
  const runs = parts.flatMap((i) => placement.onTool.get(toolKey(groupIdx, i)) ?? []);
  if (work) runs.push(...(placement.inWork.get(groupIdx) ?? []));
  return runs.sort((a, b) => Date.parse(a.startedAt) - Date.parse(b.startedAt));
}
