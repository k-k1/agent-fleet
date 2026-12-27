// transcript/capabilities — what the surrounding view lets the reader DO.
//
// The same transcript is rendered in two very different situations:
//
//   mirror (MirrorView)        the session's owner, inside their own Workspace. Every
//                              coordinate is theirs to open: files, diffs, pasted images,
//                              plan panes, fork points.
//   shared view (SharedSessionView)
//                              a recipient reading someone else's session through the
//                              control-plane's allowlist DTO (docs/log/59 §3), which strips
//                              cwd / path / filePath and every structured coordinate.
//                              There is nothing local to open and nothing to drive.
//
// Rather than thread a `readOnly` flag (which invites "show the button but disable it"),
// each affordance is an OPTIONAL capability.
//
//   THE RULE: a capability that is absent means the affordance is NOT RENDERED.
//
// Never render a control that cannot work. A recipient must not be shown a fork button
// that 404s or a diff row that opens nothing — an inert control reads as a bug, and a
// disabled one invites a support question. Blocks degrade to a self-contained rendering
// instead (e.g. ToolTrace expands the diff inline when `openDiff` is missing).

import type { ReactNode } from "react";
import type { Group, Part, TurnChange, TurnTtsWiring } from "./types.ts";
import type { TranscriptMarksWiring } from "./useMarks.ts";
import type { TranscriptTranslateWiring } from "../useTranslate.ts";

export interface TranscriptCaps {
  /** Display name of the agent answering (registry name, e.g. "Claude"). */
  agentName: string;
  /**
   * Display name for user-role turns. Absent → "You" (「あなた」), which is right only
   * when the reader IS the person who typed them (the mirror). A recipient is reading
   * somebody else's conversation, so the shared view passes the owner's login id.
   */
  userName?: string;

  // ── Content resolution ────────────────────────────────────────────────────────
  /** Repo the paths in Markdown resolve against, for click-to-open links. */
  repo?: string | null;
  /**
   * Link ticket references (`#956`, `PROJ-123`) to the work item detail modal (#1659). Absent →
   * they stay text: a recipient has neither the owner's tracker connections nor their inbox.
   */
  workItemRefs?: boolean;
  /**
   * Name a session in a notice by its title and link it to its chat. Absent → its name as text: a
   * recipient's session list is not the owner's.
   */
  sessionRefs?: boolean;
  /**
   * Open a loopback URL (`http://localhost:5173/`) in the workspace's preview of that port.
   * Absent → an ordinary external link: a recipient's machine is not the owner's workspace.
   */
  previewLinks?: boolean;
  /**
   * Fetch a pasted image's bytes by transcript name. Absent → no thumbnails
   * (the shared DTO drops attachment paths, and the bytes live in the owner's
   * Workspace, so there is nothing a recipient could fetch).
   */
  loadPastedImage?: (name: string) => Promise<Blob | null>;
  /** Direct <img src> for a shared file, full size. Absent → FileCard shows no picture. */
  fileURL?: (path: string) => string;
  /**
   * The same bytes downscaled for a card-sized <img>. Absent → the card falls back to
   * fileURL, which is correct but pulls the original (a shared render is megabytes to
   * paint 190x240 px). Never used for the lightbox: a card's copy is too small to enlarge.
   */
  thumbURL?: (path: string) => string;
  /**
   * The screen-sized copy the lightbox shows (`displayURL`, ADR 0080 decision 12): for a
   * generated 832x1216 PNG about a ninth of the original's bytes, and warmed by the Agent when
   * the picture is made. Absent → the lightbox enlarges fileURL, the original.
   */
  previewURL?: (path: string) => string;

  // ── Navigation ────────────────────────────────────────────────────────────────
  /** Open a file in its own pane. Absent → UserFileBlock is not rendered. */
  openFile?: (path: string, line?: number, column?: number) => void;
  /**
   * Open an image in the lightbox. `path` is the file's browse-root-relative path when
   * the image IS a file (a shared file card); a pasted image has only its blob URL, and
   * the lightbox offers "open the folder" (ADR 0080 decision 7) exactly when a path came
   * with it — so the affordance follows the thing that has a folder, not a flag.
   */
  openImage?: (url: string, path?: string) => void;
  /** Open an edit's before/after in a diff pane. Absent → ToolTrace expands inline. */
  openDiff?: (p: Part) => void;
  /** Open a plan's full Markdown in a pane. Absent → PlanBlock expands inline. */
  openPlan?: (plan: string) => void;

  // ── Owner-only actions ────────────────────────────────────────────────────────
  /**
   * Session name, used to key per-session UI state (ToDo open/dismissed) and the plan
   * review comments. Absent → that state is not persisted and no comments are shown.
   */
  session?: string;
  /** Send the plan review comments collected in the doc pane. */
  sendPlanComments?: (plan: string) => void;
  /** Sending comments on this plan text rejects the approval dialog that is up (the button says so). */
  planSendRejects?: (plan: string) => boolean;
  /** Why sending is blocked ("" / undefined = allowed). */
  planSendDisabled?: string;
  /** Branch from a past user turn (docs/log/55). Absent → no turn offers it. */
  forkAt?: (turn: Group) => void;
  /**
   * Take a still-queued input back into the input box, or remove it (ADR 0105 decision 5).
   * Absent → queued bubbles have no actions: a Terminal (CLI) session, whose queue lives in
   * the CLI, an Agent that sends no queue ids, and every reader who is not the owner.
   */
  queue?: {
    restore?: (id: string) => void;
    remove: (id: string) => void;
    steer?: (id: string, turnId: string) => void;
    requeue?: (id: string) => void;
  };
  /** Resend one local prompt whose delivery could not be confirmed. */
  resendPrompt?: (id: number) => void;
  resendBlocked?: boolean;
  /**
   * Jump to Settings > Agents (「設定 > エージェント」) after an auth failure. Absent →
   * ErrorBlock shows the agent's own text without a fix-it link: a recipient cannot
   * re-authenticate somebody else's agent, so offering the route would be a dead end.
   */
  onReauth?: () => void;
  /**
   * When the agent's login in force was written (Session.authOkAt, RFC3339). An error block
   * whose turn is OLDER than this has already been re-authenticated, so it drops the fix-it
   * route and says so instead of asking again for something that is done. Absent → every auth
   * failure keeps offering the route (the shared view, an agent that reports no such moment).
   */
  authOkAt?: string;
  /** Karaoke read-aloud wiring (docs/log/24). Absent → no per-turn TTS buttons. */
  tts?: TurnTtsWiring;
  /**
   * Marks drawn over the conversation (docs/log/69 / ADR 0050). Absent → no marks are
   * painted and no selection pill appears. "May read but may not draw" (a read-only share
   * recipient) is carried by the wiring's own `canEdit`: a recipient still needs the marks
   * rendered, so that case cannot be split on the presence of this capability alone.
   */
  marks?: TranscriptMarksWiring;
  /**
   * Per-answer translation (docs/log/97). Absent → no translate button, which is the shared
   * view's case on purpose: a press runs a model in the OWNER's Workspace and spends the
   * owner's tokens, so a recipient reads the answer as it was written.
   */
  translate?: TranscriptTranslateWiring;
  /**
   * A card of the host's own for one tool call, drawn in place of its faint trace and kept out
   * of the "work" fold (the image studio's set_image_draft, ADR 0100 decision 9). `nth` counts
   * the calls of the same tool before this one in the turn. null → the ordinary trace. Absent →
   * every tool is a trace.
   */
  toolCard?: (p: Part, turn: Group, nth: number) => ReactNode | null;
  /**
   * A note of the host's own drawn under one tool call's trace, INSIDE the work fold (the
   * af-aws-exec / af-gcloud-exec runs the call started). `i` is the part's position in
   * turn.parts. Unlike toolCard it is detail, not a result: it folds away with the trace. Absent
   * or null → the bare trace.
   */
  toolNote?: (turn: Group, i: number) => ReactNode | null;
  /**
   * What a CLOSED fold says on its summary line about the host's notes inside it: those under
   * the tool calls at `parts` (positions in turn.parts), plus the turn's workNote when `work`.
   * null or absent → the line says nothing more.
   */
  foldNote?: (turn: Group, parts: number[], work: boolean) => ReactNode | null;
  /**
   * Files a turn changed that its transcript does not name, by the agent's turn id. Absent → no
   * such row; the shared view has none, because its DTO drops every path.
   */
  turnChanges?: ReadonlyMap<string, TurnChange>;
  /** A note alongside the tool groups, inside the work fold when present. */
  workNote?: (turn: Group) => ReactNode | null;

  // ── Display preferences ───────────────────────────────────────────────────────
  /** Show the agent's chain-of-thought expanded (per-kind behaviour setting, default off). */
  expandThinking?: boolean;
  /** Was this plan optimistically rejected locally? Defaults to never. */
  isRejectedPlan?: (plan: string) => boolean;
  /** Heaviest turn's spend, used to scale the per-turn bar. 0 → no bars. */
  maxSpend?: number;
}
