// Pure ordered-part helpers for the session mirror. The UI and tests use this instead of
// inferring the final-answer boundary from rendered DOM or poll timing.

export interface MirrorPartLike {
  kind: string;
  text?: string;
}

export interface WorkSplit {
  at: number; // first part of the final-answer section
  tools: number;
  responses: number;
}

export interface PromptBoundaryLike {
  role: string;
  queued?: boolean;
  pending?: boolean;
  compact?: boolean;
  reset?: boolean;
}

// The user turn just before the work to explore begins. A just-sent optimistic echo (pending)
// also bounds the current work, but a queued prompt that has not run yet does not.
export function latestWorkPromptIndex(groups: PromptBoundaryLike[]): number {
  for (let i = groups.length - 1; i >= 0; i--) {
    if (groups[i].role === "user" && !groups[i].queued) return i;
  }
  return -1;
}

// The same boundary, but counting only prompts that have LANDED in the transcript — neither a
// queued prompt nor a just-sent optimistic echo.
//
// The distinction matters for deciding which reply is the live one. Type a follow-up while the
// agent is working and the echo appends after the still-streaming reply, so the pending-inclusive
// boundary declares that reply history — it folds mid-stream, and the fold is one-way. The echo is
// re-badged `queued` a poll or two later (only once the agent reports its queue), but by then the
// damage is latched. A landed prompt cannot move back like that: the reply after it is finished by
// definition, because the agent had to answer before the next prompt could run.
export function landedWorkPromptIndex(groups: PromptBoundaryLike[]): number {
  for (let i = groups.length - 1; i >= 0; i--) {
    if (groups[i].role === "user" && !groups[i].queued && !groups[i].pending) return i;
  }
  return -1;
}

// liveExchangeFrom: the index of the first group belonging to the LIVE exchange — the reply the
// agent is working on now (or finished last), as opposed to the history above it.
//
// Normally that is simply the group after the last landed prompt. But the mirror holds a WINDOW of
// the transcript, and the window need not contain a landed prompt at all: one instruction can run
// for hundreds of jsonl lines (claude's tool results are not displayable turns, so a long
// autonomous stretch is pure assistant rows), and the only prompt in view can be a just-sent echo
// or a queued one, neither of which has started. -1 means "the prompt that started this is not on
// screen" — NOT "all of this is live", which is what a bare `i > lastUser` says, and which hands
// every block above the newest one the treatment meant for the one reply the reader is watching
// stream: never folding while the session works, and folding OPEN when it finally does.
//
// (When the window is pure assistant rows this is a no-op — groupTurns folds them into ONE block,
// which is the newest and therefore live either way. It bites when a block is followed only by
// prompts that have not run.)
export function liveExchangeFrom(groups: PromptBoundaryLike[]): number {
  const last = landedWorkPromptIndex(groups);
  return last >= 0 ? last + 1 : Math.max(0, groups.length - 1);
}

// awaitingReply: the newest user prompt has no assistant reply after it yet — the mirror
// is still waiting for the answer to the latest turn. Used to hold the "working" indicator
// across the gap between a session reading idle and its reply actually landing in the
// transcript (the reply is the first non-user group after the last user group). Returns
// false when there's no prompt at all (a fresh or history-only view has nothing pending).
//
// A compaction summary is recorded as a user row but is neither a prompt nor a reply, so it
// is skipped on both sides: after an idle compaction it is the newest group and must not hold
// the indicator for a reply that never comes, and a compaction that lands between a prompt and
// its answer must not hide that answer.
export function awaitingReply(groups: PromptBoundaryLike[]): boolean {
  let u = -1;
  for (let i = groups.length - 1; i >= 0; i--) {
    // A prompt above a reset divider is of a conversation that ended: no reply is coming.
    if (groups[i].reset) break;
    if (groups[i].role === "user" && !groups[i].compact) { u = i; break; }
  }
  if (u < 0) return false;
  let r = u + 1;
  while (r < groups.length && groups[r].compact) r++;
  const reply = groups[r];
  return !(reply && reply.role !== "user");
}

export function confirmedWorkEnd(parts: MirrorPartLike[]): number {
  let boundary = -1;
  for (let i = 0; i < parts.length; i++) {
    if (parts[i].kind === "tool" || parts[i].kind === "question" || parts[i].kind === "plan") boundary = i;
  }
  return boundary + 1;
}

const isToolLike = (p: MirrorPartLike): boolean =>
  p.kind === "tool" || p.kind === "question" || p.kind === "plan";
const isText = (p: MirrorPartLike): boolean => p.kind === "text" && !!p.text?.trim();
const textLen = (p: MirrorPartLike): number => (isText(p) ? p.text!.trim().length : 0);

// Split only when a real final text exists after the last work boundary. Questions and
// plans are tool interactions represented by dedicated part kinds; userfile is deliberately
// not a boundary — a shared file is a deliverable, and moving the boundary past one would fold
// it away. Staying visible is not this function's doing either: a card BEFORE the boundary is
// inside the folded region, so TranscriptTurn hoists those out of the disclosure.
//
// The naive boundary is "after the last tool", but a post-answer housekeeping action — the
// agent gives its real answer, then writes a memory note (a Write/Edit tool) and adds a short
// sign-off — pushes the boundary past the real answer, folding it away and leaving only the
// sign-off as the "final answer" (both on screen and for TTS). So: take the last-tool
// boundary, then move it onto the LEFTMOST text before it that is longer than ALL the text that
// follows it — that text is the dominant/real answer and what trails it is housekeeping, which
// stays in the visible/read final answer. A tail at least as long as anything before it is the
// genuine answer, so the boundary stays put and a normal "narrate → tool → answer" turn folds
// exactly as before.
//
// "All the text that follows", not just the tail after the last tool: a long autonomous turn
// (narrate → tool → narrate → … → one short closing line) has an early narration line longer
// than that closing line, and comparing against the tail alone unfolded every narration after
// it — a dozen visible parts, which then overflowed the translate request's part cap.
// Every candidate is tested, not only the longest one: a long opening narration that fails the
// test must not hide a later real answer that passes it ([narration, tool, answer, wrap-up tool,
// note] would otherwise fold the answer and leave only the note).
export function workSplit(parts: MirrorPartLike[]): WorkSplit | null {
  let at = confirmedWorkEnd(parts);
  if (at === 0) return null;
  const tailLen = textOfParts(parts.slice(at)).length;
  if (tailLen === 0) return null; // no final answer yet (turn still working / tools only)

  // after[i] = textOfParts(parts.slice(i + 1)).length, built right to left so a turn with
  // hundreds of tool calls does not re-join its text once per candidate on every render.
  const after = new Array<number>(at).fill(0);
  let sum = 0;
  let count = 0;
  for (let i = parts.length - 1; i >= 0; i--) {
    if (i < at) after[i] = count ? sum + 2 * (count - 1) : 0;
    if (isText(parts[i])) {
      sum += textLen(parts[i]);
      count++;
    }
  }
  for (let i = 0; i < at; i++) {
    if (isText(parts[i]) && textLen(parts[i]) > after[i]) {
      at = i;
      break;
    }
  }
  if (at === 0) return null; // the real answer is the whole turn — nothing to fold

  const work = parts.slice(0, at);
  const tools = work.filter(isToolLike).length;
  if (!tools) return null;
  return { at, tools, responses: work.filter(isText).length };
}

export function textOfParts(parts: MirrorPartLike[]): string {
  return parts
    .filter((p) => p.kind === "text" && !!p.text?.trim())
    .map((p) => p.text!.trim())
    .join("\n\n");
}
