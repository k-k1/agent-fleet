// transcript/types — the wire + view shapes of one conversation transcript.
//
// These are shared by every consumer of the transcript rendering layer: the mirror
// (features/mirror/MirrorView.tsx, the session's owner) and the shared-session view
// (features/sharing/SharedSessionView.tsx, a recipient reading someone else's session
// through the control-plane's allowlist DTO). Keep them free of owner-only concepts —
// anything that only makes sense while you can *drive* the session belongs in the
// caller, not here.

export interface QuestionOption {
  label: string;
  description?: string;
  // A mockup / snippet attached to this option so the choices can be compared before one
  // is picked (claude's AskUserQuestion `preview`). Rendered verbatim — see optionPreview.
  preview?: string;
}

export interface Question {
  id?: string; // managed: id of the Interaction to answer (docs/log/27 §5); empty when tui-sourced
  header?: string;
  question?: string;
  multiSelect?: boolean;
  options?: QuestionOption[];
}

// One ToDo task, reconstructed server-side from the transcript's Task tool calls.
export interface TaskItem {
  id: string;
  subject: string;
  activeForm?: string;
  status: string; // "pending" | "in_progress" | "completed"
}

// One ordered part of a turn (Markdown text, a tool trace, a question, or a plan).
export interface Part {
  kind: string;
  text?: string;
  tool?: string;
  info?: string;
  // kind=error: a machine-readable axis for why it failed ("auth" = re-authentication fixes it,
  // "" = no route to offer). Never derive that route by matching on `info`: it is the agent's own
  // error name and changes between versions. The classification belongs to the agent side (each
  // errors.go); this field is the only thing to read here.
  cause?: string;
  output?: string;
  prompt?: string; // kind=delegation: full instruction sent to the child
  agentType?: string; // kind=delegation: Explore/general-purpose/task name
  status?: string; // kind=delegation: requested/running/completed/failed
  model?: string; // kind=delegation: explicitly selected child model
  file?: string;
  edits?: any[];
  // verb qualifies `file` for the changed-files list (docs/log/68): "add" | "edit" | "delete".
  // Only a parser that KNOWS sends it (codex reads it out of the patch header); absent
  // means "derive it from the edits", never "deleted".
  verb?: string;
  questions?: Question[];
  answer?: string;
  // declined marks kind=question only: the answer text is claude's own decline
  // boilerplate (an Escape out of the AskUserQuestion modal — e.g. the preview
  // free-text bug, docs/build/92 §92.1.3), not a genuine pick — QuestionBlock must not render
  // it as an answered card.
  declined?: boolean;
  // errored marks kind=plan only: the ExitPlanMode result was is_error (a rejection, or claude
  // refusing the call), so planOutcome never reads it as approved.
  errored?: boolean;
  plan?: string;
  qid?: string; // kind=question/plan/delegation: tool_use id, to patch a late answer (see patchAnswers)
  files?: string[]; // kind=userfile: SendUserFile paths (browse-root-relative)
  caption?: string; // kind=userfile: optional caption
  stderr?: string; // kind=bash: the ! command's stderr (output field holds stdout)
  // kind=tool: a shell tool's whole command, sent only when `info` (its first line, cut) is not
  // all of it.
  command?: string;
  codexExecId?: string;
  noShell?: boolean;
}

/** What an Agent notice says, as data (the Agent's transcript.Notice). The card words it in the
 *  member's language; the turn's text is what the model was given. Text and URLs in it can come
 *  from a provider: render them as text, and link a URL only through safeWatchUrl. */
export interface Notice {
  kind: string;
  sessions?: string[]; // names of the sessions it is about; kind watch: the child that asked for the watch
  minutes?: number;
  detail?: string;
  events?: NoticeEvent[];
}

export interface NoticeEvent {
  source: string;
  type: string; // the watch event type ("pr.checks.failed")
  ref?: string;
  name?: string; // the provider's name for the subject, instead of ref; absent in a shared view
  url?: string;
  count?: number;
  result?: string; // how it ended, in the source's own words ("passed", "cancelled")
  at?: string; // when a timer was due
  items?: NoticeItem[];
  more?: number; // further items the text left out as well
}

export interface NoticeItem {
  role?: string; // what it is to the event ("job", "mention"); absent when it needs no word
  text: string;
  url?: string;
  state?: string; // the provider's own word for its state ("major_outage")
  at?: string;
}

export interface Turn {
  role: string;
  text?: string;
  ts?: string;
  // endTs: when an assistant turn finished, sent only by agents that record a whole turn
  // as ONE row (opencode, copilot) — for them ts alone is the turn's START. Agents that
  // write a turn as many rows (claude, codex) omit it; groupTurns derives the end from the
  // last row it folds in. See workspace/agent/internal/transcript/transcript.go.
  endTs?: string;
  idx?: number;
  // anchorId: the AGENT's own id for this turn (claude uuid / codex turn id / opencode
  // msg_…), opaque here — it is handed straight back to POST /fork {"at"} to branch from
  // this point (docs/log/55). Absent for kinds that don't emit one, and for local echoes.
  anchorId?: string;
  pending?: boolean; // optimistic local echo of a just-sent prompt, not yet in the jsonl
  resend?: { id: number; sending?: boolean }; // identifies the local echo whose delivery is unconfirmed
  queued?: boolean; // sitting in claude's mid-run queue (enqueued, awaiting injection)
  // queueId: the queue entry's id when the Agent sent `queuedItems` (ADR 0105 decision 5), and
  // queueActionable whether that entry can still be taken back or removed (state "queued").
  queueId?: string;
  queueActionable?: boolean;
  // queueRestorable: it may also go back into the input box — the member's own input only
  // (decision 4). Anything else can be removed but never put in the draft, where a send would
  // pass a peer's envelope off as the member's words.
  queueRestorable?: boolean;
  queueSteerTurnId?: string;
  queueSteerState?: "steering" | "unconfirmed" | "declined";
  queueReason?: string;
  source?: string; // user turn origin: "operator" = fleet-operator injected (docs/log/30 ②), else own input
  // peerFrom: the SESSION that sent a source==="peer" turn, when the Agent could name it.
  // Empty for AF's own peer sends, whose envelope already names the sender in the body; it is
  // filled only for arrivals without an envelope, i.e. claude's own cross-session channel
  // (docs/log/58 §58.16).
  peerFrom?: string;
  notice?: Notice; // what an Agent notice says; absent from an older Agent or record
  project?: boolean; // the Agent put a project's text in front of this turn (ADR 0158)
  parts?: Part[];
  sidechain?: boolean;
  compact?: boolean;
  /** The divider where one conversation of the session ended and the next began. */
  reset?: boolean;
  /** With reset: the conversation above the divider can no longer be read. */
  resetGone?: boolean;
  /** With reset: the handover note the next conversation was given. */
  note?: string;
  bash?: boolean; // a `!`-run shell command block (coalesceUserActions), rendered as a terminal block
  cmd?: boolean; // a `/`-run slash command / skill invocation, rendered as a compact chip
  model?: string;
  effort?: string;
  ctxWindow?: number;
  branch?: string;
  cwd?: string;
  inTok?: number;
  outTok?: number;
  cacheRead?: number;
  cacheCreate?: number;
}

/**
 * What one of the agent's turns left changed in the working copy without its transcript naming
 * it (the Agent's `turnChanges`). Found by comparing the copy at the two ends of the turn, so an
 * edit something else made there meanwhile can be among them: say so wherever it is shown.
 */
export interface TurnChange {
  turn: string; // Turn.anchorId
  files?: Array<{ path: string; verb: string }>; // path: browse-root relative
  partial?: boolean; // files may be missing
}

export interface Group {
  role: string;
  sidechain: boolean;
  compact: boolean;
  /** The divider where one conversation of the session ended and the next began. */
  reset: boolean;
  /** With reset: the conversation above the divider can no longer be read. */
  resetGone?: boolean;
  /** With reset: the handover note the next conversation was given. */
  note?: string;
  bash: boolean; // a `!` shell-command block — render as a terminal block, never merged
  cmd: boolean; // a `/` slash-command / skill chip — standalone, never merged
  parts: Part[];
  text: string;
  model: string;
  effort: string;
  ctxWindow: number;
  branch: string;
  cwd: string;
  inTok: number;
  outTok: number;
  cacheRead: number;
  cacheCreate: number;
  ts?: string; // the block's START (first folded turn) — ordering key, see chronoInsertIndex
  endTs?: string; // the block's END (last folded turn) — what the footer shows
  // The block's identity: normally the first folded turn's idx, but see useStableBlockIds — a
  // backward page can prepend OLDER ROWS OF THIS SAME BLOCK, and then the first row's idx is a
  // different number for content the reader is looking at. It is the React key and the
  // data-turn-idx every scroll anchor points at, so it has to survive that.
  idx?: number;
  // The LAST folded turn's idx. Only useStableBlockIds reads it: a block is "the same block" as
  // one from the previous render when their row ranges overlap, and the first row alone cannot
  // say that.
  endIdx?: number;
  // The last folded turn that is a row of the jsonl — not an optimistic echo (1e9+) or a queued
  // prompt (2e9+), which fold into a landed prompt's block. "Has the file stepped back?"
  // (useStableBlockIds, TranscriptView's watch boundary) must see the real rows of such a block;
  // skipping the block whole would read a sent follow-up as the file shrinking.
  lastRow?: number;
  // The FIRST folded turn's idx as grouped, never re-stamped: `idx` above keeps the block's name
  // while a backward page extends it at the front, so only this and endIdx say which rows it
  // covers (rendered as data-turn-first / data-turn-last for a jump to a row inside the block).
  firstIdx?: number;
  // The FIRST folded turn's anchor — branching "from this block" means branching before
  // everything it shows, so a merged block must not adopt a later turn's anchor.
  anchorId?: string;
  // The distinct anchors of every folded turn, in order.
  anchors?: string[];
  // origins[i] is the mark root key of parts[i] (docs/log/69 §69.3): "<stable key of the source
  // turn>#<part number within that turn>". It is a PARALLEL array rather than a field on Part
  // because partsOf() hands back `t.parts` BY REFERENCE — writing to a part here would corrupt
  // the held turn state. "" = this part cannot carry a mark (pending echo, no anchor, no text).
  origins: string[];
  // partTs[i] is the timestamp of the row parts[i] came from, parallel for the same reason as
  // origins. A block's own ts is its first row's, so this is the only way to tell WHEN inside a
  // long turn a tool call happened (the mirror places af-aws-exec runs on their calls by it).
  // Optional: groups built elsewhere (tests, the shared view) may leave it out.
  partTs?: Array<string | undefined>;
  // bodyRoot is the mark root for a user block's own text (the bubble renders `text`, not
  // its parts). Empty when the block folded MORE THAN ONE turn: `text` is then a
  // concatenation whose composition depends on the tail window, so an occurrence count
  // taken here would not mean the same thing on the other side of a share.
  bodyRoot: string;
  // folded counts the turns merged into this block (1 = nothing was merged).
  folded: number;
  pending?: boolean; // holds an optimistic local echo awaiting its real transcript turn
  resend?: Turn["resend"];
  queued?: boolean; // holds a prompt claude reports queued for the running turn
  queueId?: string; // the one queue entry this block shows (Turn.queueId); never folded
  queueActionable?: boolean;
  queueRestorable?: boolean;
  queueSteerTurnId?: string;
  queueSteerState?: Turn["queueSteerState"];
  queueReason?: string;
  source?: string; // user group origin: "operator" = fleet-operator injected (docs/log/30 ②)
  peerFrom?: string; // sender of a source==="peer" group when the Agent named it (Turn.peerFrom)
  notice?: Notice; // Turn.notice; a block with one is never folded with another turn
  project?: boolean; // Turn.project; never folded with another turn either
}

// foldParts output: a run of tool traces, or a single passthrough part.
export type FoldItem =
  | { kind: "toolrun"; tools: { p: Part; i: number }[] }
  | { kind: "part"; p: Part; i: number };

// Wiring for karaoke read-aloud (turnTts, docs/log/24). Carries the turn currently being read
// (its transcript idx) and the controls down to each turn's footer through TranscriptView. The
// highlight itself is done by turnTts on the DOM (classList); React only switches the buttons.
export interface TurnTtsWiring {
  reading: { idx: number; paused: boolean } | null;
  start: (idx: number, body: HTMLElement) => void;
  pause: () => void;
  resume: () => void;
  stop: () => void;
}

/** A tool approval awaiting allow/deny on a managed session (`pendingApproval` in the
 *  /messages response).
 *
 *  Distinct from `pendingPermission`, which is the TUI route's message string and is answered
 *  by driving the pane with keystrokes. A managed session has no pane, so the two are never
 *  interchangeable: this one is answered by interaction id through /respond. */
export interface PendingApproval {
  id: string;
  request: {
    /** Always present: the command for a shell approval, the tool name otherwise. */
    summary: string;
    tool?: string;
    command?: string;
    /** Parsed argv per pipeline stage, in order. */
    stages?: string[][];
    /** The runtime's own marking of a dangerous write. */
    protectedWrite?: boolean;
    /** A runtime-side judge escalated this rather than deciding it — the runtime was unsure. */
    judgeEscalated?: boolean;
  };
}

/** isPendingApproval narrows an untyped poll payload. The card renders `summary` unconditionally,
 *  so a payload without one would show an empty approval — refusing it here is what keeps the
 *  member from being asked to allow a blank line. */
export function isPendingApproval(v: unknown): v is PendingApproval {
  if (!v || typeof v !== "object") return false;
  const o = v as { id?: unknown; request?: { summary?: unknown } };
  return typeof o.id === "string" && !!o.id && typeof o.request?.summary === "string" && !!o.request.summary;
}
