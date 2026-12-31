// transcript/TranscriptTurn — one conversation block.
//
// A header (who + model + origin badges), the body (user prompt as text, assistant reply
// as Markdown with folded tool traces), and a footer (time + token usage + copy).
// Subagent (sidechain) turns get a distinct label and tint.
//
// Named TranscriptTurn rather than Turn: `Turn` is the raw-transcript interface in
// types.ts, and the two only coexisted before because a value and a type can share a
// name inside one file. Split across modules that overlap would be a trap.

import { Fragment, memo, useEffect, useReducer, useRef, type ReactNode, useState } from "react";
import { Icon } from "../../../ui/Icon.tsx";
import FileIcon from "../../../ui/FileIcon.tsx";
import { fmtTok } from "../../../lib/fmttok.ts";
import { prettyModel } from "../../../lib/modelName.ts";
import { t as tr, useT } from "../../../lib/i18n/index.ts";
import { splitCommandArgs, splitPastedImages } from "../../../lib/pastedImages.ts";
import { MarkdownView } from "../../viewer/MarkdownView.tsx";
import { FoldedUserText } from "./FoldedUserText.tsx";
import { NoticeCard, noticeLines } from "./NoticeCard.tsx";
import { textOfParts, workSplit, type WorkSplit } from "../mirrorParts.ts";
import { looksForeign, translatableTexts, turnTranslateKey } from "../translate.ts";
import { authResolved, footTime } from "../turnTime.ts";
import { canBranchFrom } from "../forkAt.ts";
import { foldParts, mcpViaOf, noticeKindOf, peerIntentOf, peerSenderOf, spawnParentOf, spendOf, splitProjectBlock, splitSessionEnvelope } from "./model.ts";
import { paintTurnMarks } from "./markPaint.ts";
import { chipPart, comparedFiles, turnFiles } from "./turnFiles.ts";
import { ComparedFiles } from "./ComparedFiles.tsx";
import type { Group, Part } from "./types.ts";
import type { TranscriptCaps } from "./capabilities.ts";
import {
  BashBlock,
  CmdChip,
  CopyButton,
  DelegationCard,
  ErrorBlock,
  PastedThumb,
  PlanBlock,
  QuestionBlock,
  ThinkingBlock,
  ToolRun,
  TurnSpendBar,
  TurnTtsButtons,
  UserFileBlock,
  WorkDisclosure,
  formatTS,
} from "./blocks.tsx";

const NOTICE_LABEL = {
  "stalled-tree": "mirror.from_notice",
  watch: "mirror.from_notice_watch",
  "pr-feedback": "mirror.from_notice_pr_feedback",
  "background-done": "mirror.from_notice_background",
  "limit-resume": "mirror.from_auto_resume",
  "af-mcp-missing": "mirror.from_notice_af_missing",
  "shared-copy": "mirror.from_notice_shared_copy",
  other: "mirror.from_notice_other",
} as const;
const NOTICE_TITLE = {
  "stalled-tree": "mirror.from_notice_title",
  watch: "mirror.from_notice_watch_title",
  "pr-feedback": "mirror.from_notice_pr_feedback_title",
  "background-done": "mirror.from_notice_other_title",
  "limit-resume": "mirror.from_notice_other_title",
  "af-mcp-missing": "mirror.from_notice_other_title",
  "shared-copy": "mirror.from_notice_other_title",
  other: "mirror.from_notice_other_title",
} as const;

function TranscriptTurnImpl({
  turn,
  caps,
  foldWork,
  defaultWorkOpen,
  settled = foldWork,
  autoTranslate = false,
  changedTurns,
}: {
  turn: Group;
  caps: TranscriptCaps;
  foldWork: boolean;
  defaultWorkOpen: boolean;
  /** The turn's own run is over — `foldWork` without the background work that keeps a live
   *  exchange unfolded (TranscriptView turnWorking). What translation waits for. */
  settled?: boolean;
  autoTranslate?: boolean;
  /** Turn ids whose caps.turnChanges entry this block shows (changedTurnsByBlock). */
  changedTurns?: string;
}) {
  // This component is memoised on its props, so a region format / time zone change (which alters
  // no prop) would leave every existing turn's time stale. useT also subscribes to that revision.
  useT();
  const isUser = turn.role === "user";
  const agentName = caps.agentName;
  const who = isUser ? caps.userName || tr("chat.you") : turn.sidechain ? tr("mirror.subagent") : agentName;
  const ctxTok = turn.inTok + turn.cacheRead + turn.cacheCreate;
  const spend = spendOf(turn);
  const maxSpend = caps.maxSpend || 0;
  const bodyEl = useRef<HTMLDivElement>(null); // body DOM for karaoke read-aloud (turnTts) and marks
  // Marks are painted after MarkdownView has written its innerHTML: a child's effect runs first,
  // so the body already exists by the time this effect runs (same idiom as DocView's plan
  // comments).
  const painted = useRef("");
  const marks = caps.marks;
  useEffect(() => {
    if (!bodyEl.current || !marks) return;
    painted.current = paintTurnMarks(bodyEl.current, marks.byRoot, marks.authorSlot, painted.current);
  });
  // Whether the work trace is folded, and whether it is open. Per-turn state, but held in a ref
  // together with the turn it belongs to: the mirror is not remounted when its pane switches
  // session (only the props change), and transcript idx restarts at 0 per session, so the
  // component at a given position ends up holding a different conversation's turn. When the id
  // changes, the previous turn's state is discarded.
  //
  // folded is one-way. foldWork comes from a live polled value (the session's working flag) and
  // flaps freely — a momentary idle reading mid-stream, or working going true before an
  // operator / scheduled / peer prompt reaches the transcript. Following each flap would swing
  // the work trace open and shut, jumping the body's height under a reader. A turn that has
  // folded once never re-opens itself; the content is still one click on the summary away.
  //
  // open is decided ONLY by defaultWorkOpen at the moment the turn first folds — i.e. by whether
  // the reader was following the tail then. Losing or regaining the tail afterwards changes
  // nothing; only the reader's own click does.
  //
  // The boundary itself is latched the same way. workSplit only splits when a real final text
  // follows the last tool, so it returns null again the moment one more tool arrives after the
  // answer — and with no split the work trace is rendered INLINE, i.e. at full height with no
  // disclosure at all. On a folded turn that is still running, tool-last and text-last polls
  // alternate, so the trace blew open and shut once a poll, remounting the whole subtree (every
  // MarkdownView re-parses) each way. Measured by mirror-scroll's `working` scenario: a reader
  // parked on the final answer is thrown off that turn entirely, 3/3. Once a turn has a work
  // boundary it keeps it — only a NEWER computed split replaces it, nothing makes it disappear.
  const work = useRef({ id: "", folded: false, open: false, defaulted: false, split: null as WorkSplit | null });
  const [, redrawWork] = useReducer((n: number) => n + 1, 0);
  const workId = (caps.session || "") + "#" + turn.idx;
  if (work.current.id !== workId)
    work.current = { id: workId, folded: false, open: false, defaulted: false, split: null };
  if (foldWork) work.current.folded = true;
  // A remembered boundary indexes a PREFIX of the parts, and parts normally only append, so its
  // tool/response counts stay true. A store-backed agent can replace its live turn wholesale
  // though; if the array came back shorter, the boundary is meaningless and is dropped.
  if (work.current.split && work.current.split.at > turn.parts.length) work.current.split = null;
  if (!isUser && work.current.folded) {
    const fresh = workSplit(turn.parts);
    if (fresh) work.current.split = fresh;
  }
  const split = !isUser && work.current.folded ? work.current.split : null;
  if (split && !work.current.defaulted) {
    work.current.defaulted = true;
    work.current.open = defaultWorkOpen;
  }
  const workOpen = work.current.open;
  const edited = isUser ? [] : turnFiles(turn.parts);
  const changed = changedTurns ? changedTurns.split(" ").flatMap((id) => caps.turnChanges?.get(id) ?? []) : [];
  // Peer origin (docs/log/58 / ADR 0041): ANOTHER SESSION typed into this one. Neither the
  // user nor the operator sent it, and this badge is its ONLY visualisation — the
  // sender's name exists nowhere else on this side except the server-built envelope
  // prefix, so read it back from the text.
  //
  // An envelope alone is enough to count as peer, even without the origin tag (source). The tag
  // comes from a separate store the server writes at injection time, and it goes missing in two
  // ways (docs/log/58 §58.15): a turn fetched before that record was written stays tagless
  // forever (incremental polling never refetches a turn it already holds), and on a long-lived
  // session the record is pushed out past its cap. The envelope is always prepended to the body
  // by the server (callers never build it), so as evidence for display it ranks with the tag —
  // and it is the only trace left when the tag is gone.
  //
  // Some arrivals have no envelope: claude's own cross-session channel (docs/log/58 §58.16) does
  // not go through AF. There the Agent recovers the sender from the transcript's `origin.name`
  // and puts it in `peerFrom`, so read the envelope first and fall back to that.
  const peerFrom = isUser ? (peerSenderOf(turn.text ?? "") ?? turn.peerFrom ?? null) : null;
  const fromPeer = isUser && (turn.source === "peer" || !!peerFrom);
  const peerIntent = fromPeer ? peerIntentOf(turn.text ?? "") : null;
  // Spawn origin (ADR 0073): this session's launch task came from ANOTHER SESSION's
  // create_session. Read the envelope first, like peer, so the badge survives a missing tag.
  const spawnParent = isUser ? spawnParentOf(turn.text ?? "") : null;
  const fromSpawn = isUser && (turn.source === "spawn" || !!spawnParent);
  // MCP origin (#2542): a hosted assistant or PAT client sent this through send_to_session.
  // Envelope first, like peer, so the badge survives a missing source tag.
  const mcpVia = isUser ? mcpViaOf(turn.text ?? "") : null;
  const fromMcp = isUser && (turn.source === "mcp" || !!mcpVia);
  // Copy and translate both follow what the reader can actually see. A folded turn hides its
  // work-process text (the intermediate replies between tool calls, e.g. "途中応答31件"), and
  // neither the clipboard nor a translation request should reach past that fold: the reader
  // never asked to copy or translate text they cannot see, and a long tool trace's intermediate
  // replies can alone push a short final answer over the per-request part/byte caps
  // (translateMaxParts / translateMaxPartBytes in session_translate.go), failing translation
  // for an answer that on its own would be well under them.
  const visibleParts = split ? turn.parts.slice(split.at) : turn.parts;
  // Per-answer translation (docs/log/97). The key is derived from the prose itself rather than
  // from turn.idx, which shifts when an older page is prepended — with an index key the reader's
  // translation would jump to a different answer.
  //
  // A user turn is the reader's own words and is never offered — except a message another
  // session sent (peer, spawn): that one is written in whatever language the sending agent
  // drifted into, exactly like an answer. Only its body is sent; the envelope stays verbatim.
  const fromSession = fromPeer || fromSpawn || fromMcp;
  // The project's text is shown apart, so it is not part of what is translated.
  const project = isUser && turn.project ? splitProjectBlock(turn.text || "") : { block: "", task: turn.text || "" };
  const envelope = fromSession && !turn.bash && !turn.cmd ? splitSessionEnvelope(project.task) : null;
  const tx = isUser ? (envelope?.body.trim() ? caps.translate : undefined) : caps.translate;
  // A reply that is over while background work keeps its trace unfolded is translated from its
  // final answer — the slice that will stay visible once it folds — rather than from the whole
  // inline trace: that keeps the key (and so the translation on screen) the same across the
  // fold, and keeps the intermediate replies out of the request as §97.9 requires.
  const txSplit = split ?? (!isUser && settled ? workSplit(turn.parts) : null);
  const txParts = txSplit ? turn.parts.slice(txSplit.at) : turn.parts;
  const txTexts = !tx ? [] : envelope ? [envelope.body] : translatableTexts({ parts: txParts });
  const txKey = tx ? turnTranslateKey(txTexts) : "";
  const txShown = !!txKey && !!tx?.shown(txKey);
  const translatedOf = (p: Part): string | undefined =>
    txShown && p.kind === "text" && p.text ? tx?.get(p.text) : undefined;
  // The one condition that decides both whether the button is offered and whether it is pressed
  // for the reader. Written once on purpose: the automatic press exists to be the reader's press,
  // and a second expression of "is there anything to translate here" is how §97.9's
  // translate_too_long happened — the request was built from a different slice of the turn than
  // the one the reader was looking at.
  const txOffered =
    !!tx &&
    !!txKey &&
    !turn.pending &&
    // A user turn is whole the moment it lands; only an answer can still be streaming.
    (isUser || settled) &&
    (txShown || !!tx.get(txTexts[0]) || looksForeign(txTexts.join("\n\n"), tx.lang));
  // The press the reader did not make (docs/log/97 §97.12). `settled` — already part of the
  // condition above — is false exactly while the live exchange is streaming, so "the turn just
  // finished" needs no clock and no completion event of its own, and a turn still being appended
  // to is never sent. Which turns are eligible at all is the caller's answer (autoTranslate):
  // only those that landed while this reader was watching. Firing at most once per turn is
  // useTranslate's (autoPress), because it outlives this component.
  const txAuto = !!tx?.auto && autoTranslate && txOffered && !txShown;
  const txArgs = useRef<{ key: string; texts: string[] }>({ key: "", texts: [] });
  txArgs.current = { key: txKey, texts: txTexts };
  useEffect(() => {
    if (!txAuto) return;
    tx?.autoPress(txArgs.current.key, txArgs.current.texts);
  }, [txAuto, txKey, tx]);
  // Copy follows what the reader is looking at: with the translation on screen, handing them
  // back the English they could not read would be a surprise.
  const copyParts = visibleParts;
  // A session message shown translated: the envelope as it was, then the translated body.
  const envelopeTx = envelope && txShown ? tx?.get(envelope.body) : undefined;
  // Copying takes the project's text along only while it is open.
  const [projectOpen, setProjectOpen] = useState(false);
  const userText = envelopeTx !== undefined ? (envelope!.head ? envelope!.head + "\n\n" : "") + envelopeTx : project.task;
  const copyText = isUser
    ? project.block && projectOpen ? turn.text || "" : userText
    : txShown
    ? textOfParts(copyParts.map((p) => ({ ...p, text: translatedOf(p) ?? p.text })))
    : split
      ? textOfParts(copyParts)
      : turn.text;
  // Shared files produced BEFORE the boundary, hoisted out of the fold (see the render below).
  // Indices are the ones foldParts would hand out for the folded slice, so a lifted card keeps
  // the key it had inside the disclosure.
  const liftedFiles = split
    ? turn.parts.slice(0, split.at).flatMap((p, i) => (p.kind === "userfile" ? [{ p, i }] : []))
    : [];
  // The host's own cards for tool calls (caps.toolCard), by position in turn.parts. Like a shared
  // file they are a result the reader came for, so they are lifted out of the work fold too.
  const toolCards = new Map<number, ReactNode>();
  if (!isUser && caps.toolCard) {
    const nth: Record<string, number> = {};
    turn.parts.forEach((p, i) => {
      if (p.kind !== "tool") return;
      const name = p.tool || "";
      const n = nth[name] ?? 0;
      nth[name] = n + 1;
      const card = caps.toolCard!(p, turn, n);
      if (card != null) toolCards.set(i, card);
    });
  }
  const liftedCards = split ? [...toolCards].filter(([i]) => i < split.at) : [];
  // A carded call draws no note, so the fold does not count it.
  const workFoldNote = split
    ? caps.foldNote?.(
        turn,
        turn.parts.slice(0, split.at).flatMap((p, i) => (p.kind === "tool" && !toolCards.has(i) ? [i] : [])),
        true,
      )
    : null;
  // A run of tool traces with the carded calls taken out: each card stands on its own, and the
  // traces between two cards stay one foldable run.
  const renderToolRun = (tools: { p: Part; i: number }[], base: number, liftCards: boolean) => {
    const noteOf = caps.toolNote ? (i: number) => caps.toolNote!(turn, base + i) : undefined;
    const foldNoteOf = (run: { i: number }[]) => caps.foldNote?.(turn, run.map((t) => base + t.i), false);
    if (!toolCards.size)
      return <ToolRun key={"tr" + (base + tools[0].i)} tools={tools} onOpenDiff={caps.openDiff} noteOf={noteOf} foldNote={foldNoteOf(tools)} />;
    const out: ReactNode[] = [];
    let run: { p: Part; i: number }[] = [];
    const flush = () => {
      if (run.length)
        out.push(<ToolRun key={"tr" + (base + run[0].i)} tools={run} onOpenDiff={caps.openDiff} noteOf={noteOf} foldNote={foldNoteOf(run)} />);
      run = [];
    };
    for (const t of tools) {
      const card = toolCards.get(base + t.i);
      if (card === undefined) {
        run.push(t);
        continue;
      }
      flush();
      if (!liftCards) out.push(<Fragment key={"tc" + (base + t.i)}>{card}</Fragment>);
    }
    flush();
    return out;
  };
  // What the member attached to a prompt (split off by splitPastedImages): thumbnails for
  // images, a name chip for anything else.
  const renderAttachments = (images: string[], files: string[]) => (
    <>
      {images.length > 0 && caps.loadPastedImage && (
        <div className="mt-imgs">
          {images.map((nm) => (
            <PastedThumb key={nm} name={nm} load={caps.loadPastedImage!} onOpen={caps.openImage} />
          ))}
        </div>
      )}
      {files.length > 0 && (
        // Non-image attachments (drag & drop, or the + button): a name chip — the
        // file itself lives under the session's pasted dir for the agent to read.
        <div className="mt-attach-files">
          {files.map((nm) => (
            <span className="mt-attach-file" key={nm} title={nm}>
              <FileIcon name={nm} />
              <span className="mt-attach-file-name">{nm}</span>
            </span>
          ))}
        </div>
      )}
    </>
  );
  const renderUserFile = (p: Part, key: number) =>
    // Files the agent shared via SendUserFile, and the picture cards af's generate_image
    // synthesizes from its result — a panel; a card opens in a pane, an image card enlarges
    // in the lightbox instead. With no way to open one (shared view), the panel is not
    // rendered at all.
    caps.openFile ? (
      <UserFileBlock
        key={key}
        files={p.files}
        caption={p.caption}
        onOpen={caps.openFile}
        fileURL={caps.fileURL}
        thumbURL={caps.thumbURL}
        previewURL={caps.previewURL}
        onZoom={caps.openImage}
      />
    ) : null;
  // liftFiles: render this slice WITHOUT its shared-file panels, because the caller re-renders
  // them outside the fold. The parts array itself is never filtered — foldParts' index is what
  // keys every block and addresses turn.origins, so dropping a part would shift both.
  //
  // base is where `parts` starts inside turn.parts, because a work split hands this function a
  // SLICE and foldParts numbers from 0 within it. turn.origins is indexed by the position in the
  // whole turn (model.ts originsOf), so without the offset the final answer of any tool-using
  // turn took the FIRST part's mark root — normally a tool's, i.e. "" — and lost its anchor:
  // no selection pill on the one paragraph readers most want to mark (measured in
  // TranslateTurn.dom.test.tsx before the fix).
  const renderAssistantParts = (parts: Part[], liftFiles = false, base = 0) =>
    foldParts(parts).map((item) =>
      // Consecutive tool traces collapse into one foldable row (Edit/Write bursts
      // between paragraphs). A lone tool renders inline (ToolRun handles length 1).
      item.kind === "toolrun" ? (
        renderToolRun(item.tools, base, liftFiles)
      ) : item.p.kind === "question" ? (
        // A question from the transcript is history, never clickable. "Answered" is claimed
        // only when the answer is actually here: claude writes the tool_use at ASK time,
        // so a part CAN arrive still open (the Agent hides the one whose card is pending,
        // but a shared/exported transcript has no such card to defer to). Badging it
        // answered with nothing to show was the old, hardcoded lie.
        <QuestionBlock
          key={base + item.i}
          questions={item.p.questions}
          answered={!!item.p.answer}
          answer={item.p.answer}
          declined={item.p.declined}
          translate={caps.translate}
          autoTranslate={autoTranslate && settled}
        />
      ) : item.p.kind === "plan" ? (
        // A historical plan — show the outcome, open in a pane when this view can (the
        // shared view has no pane to open, so PlanBlock omits it). Same rule as the
        // question above: "decided" only once the tool_result (or the optimistic reject mark)
        // says so, not merely because the plan reached the transcript.
        <PlanBlock
          key={base + item.i}
          plan={item.p.plan}
          session={caps.session}
          answered={!!item.p.answer}
          outcome={item.p.answer}
          errored={item.p.errored}
          forceRejected={caps.isRejectedPlan ? caps.isRejectedPlan(item.p.plan || "") : false}
          onOpen={caps.openPlan && item.p.plan?.trim() ? () => caps.openPlan!(item.p.plan || "") : undefined}
          onSendComments={
            caps.sendPlanComments && item.p.plan?.trim() ? () => caps.sendPlanComments!(item.p.plan || "") : undefined
          }
          sendDisabled={caps.planSendDisabled}
          sendRejects={!!caps.planSendRejects?.(item.p.plan || "")}
          previewLinks={caps.previewLinks}
        />
      ) : item.p.kind === "userfile" ? (
        liftFiles ? null : renderUserFile(item.p, base + item.i)
      ) : item.p.kind === "thinking" ? (
        // The agent's chain-of-thought (claude thinking / codex / opencode reasoning),
        // collapsed unless this agent's behaviour setting asks for it expanded.
        <ThinkingBlock
          key={base + item.i}
          text={item.p.text}
          defaultOpen={!!caps.expandThinking}
          baseDir={turn.cwd}
          repo={caps.repo}
          onOpenFile={caps.openFile}
          onOpenImage={caps.openImage}
          workItemRefs={caps.workItemRefs}
          previewLinks={caps.previewLinks}
        />
      ) : item.p.kind === "delegation" ? (
        <DelegationCard key={base + item.i} p={item.p} agentName={agentName} />
      ) : item.p.kind === "error" ? (
        // The turn failed instead of answering (the agent's own error record, e.g.
        // auth/quota/rate-limit) — never fold it away.
        <ErrorBlock
          key={base + item.i}
          info={item.p.info}
          text={item.p.text}
          cause={item.p.cause}
          agentName={agentName}
          onReauth={caps.onReauth}
          resolved={authResolved(caps.authOkAt, turn.endTs || turn.ts)}
        />
      ) : (
        (() => {
          // A translation shown in place of the prose (docs/log/97). It replaces the source
          // handed to the SAME renderer, so the Markdown, the path links and the code blocks
          // behave exactly as they do on the original — a second rendering path for translated
          // text would be a second set of Markdown bugs.
          const translated = translatedOf(item.p);
          return (
            <MarkdownView
              key={base + item.i}
              source={translated ?? item.p.text}
              baseDir={turn.cwd}
              repo={caps.repo}
              onOpenFile={caps.openFile}
              onOpenImage={caps.openImage}
              workItemRefs={caps.workItemRefs}
          previewLinks={caps.previewLinks}
              // Marks are counted within this one part (docs/log/69 §69.3). The root comes from
              // the source turn rather than the block, so it points at the same place even when
              // a recipient's tail window differs.
              //
              // A mark anchors by QUOTED TEXT, so it cannot land on a translation: painting it
              // there would underline whatever happened to match, on a sentence nobody marked.
              // Marks stay with the original, which is one click away.
              markRoot={caps.marks && !translated ? turn.origins[base + item.i] : undefined}
              markKind={item.p.kind}
            />
          );
        })()
      ),
    );
  const fromOperator = isUser && turn.source === "operator";
  // Schedule origin (docs/log/38): the prompt was fired by scheduled execution — either a
  // timed fire ("schedule") or a run-now ("schedule-manual") — badged so schedule-driven
  // turns are never mistaken for typed or operator input, and timed and manual reads apart.
  const fromSchedule = isUser && (turn.source === "schedule" || turn.source === "schedule-manual");
  const scheduleManual = isUser && turn.source === "schedule-manual";
  // Automatic resume (docs/log/47 §4-6): the agent itself re-sent "continue" (「続けて」) after
  // the turn was cut off. Nobody typed it and no operator sent it, so it needs its own badge — an
  // unattributed 「続けて」 in the transcript is the most confusing kind of injected turn.
  const fromAutoResume = isUser && turn.source === "auto-resume";
  // Memo auto-run (ADR 0137): the Agent stamps the first turn of a session a category's auto-run
  // (or its "Run now") started with source "queue". Nobody typed it, so it gets its own badge.
  const fromQueue = isUser && turn.source === "queue";
  // Stalled-tree notice: the agent's automated check to a parent whose children are all idle.
  // Badged by the envelope's kind: watch and PR-feedback notices share the origin tag.
  const fromNotice = isUser && turn.source === "notice";
  const notice = fromNotice ? noticeKindOf(turn.text ?? "") : null;
  // Chat-bridge origin (docs/log/37 P2a): a reply the user sent from Discord/Slack, injected
  // into the session — badged distinctly from self-typed input, like operator turns.
  const chatProvider = isUser
    ? turn.source === "discord"
      ? "Discord"
      : turn.source === "slack"
        ? "Slack"
        : null
    : null;
  return (
    <div
      className={
        "mirror-turn " +
        (isUser ? "user" : "assistant") +
        (turn.sidechain ? " sidechain" : "") +
        (fromOperator ? " from-operator" : "") +
        (fromSchedule ? " from-schedule" : "") +
        (fromQueue ? " from-schedule" : "") +
        (fromAutoResume || fromNotice ? " from-schedule" : "") +
        (fromPeer || fromMcp ? " from-peer" : "") +
        (chatProvider ? " from-chat" : "")
      }
      data-turn-idx={turn.idx}
      data-turn-first={turn.firstIdx}
      data-turn-last={turn.endIdx}
    >
      <div className="mirror-turn-head">
        <span className="mt-who">{who}</span>
        {fromOperator && (
          // This user turn was injected by the fleet operator (docs/log/30 ②), not typed by
          // the user — badge it so the two are never confused.
          <span className="mt-op" title={tr("mirror.from_operator_title")}>
            <Icon name="broadcast" /> {tr("mirror.from_operator")}
          </span>
        )}
        {fromSchedule && (
          // Fired by scheduled execution (docs/log/38) — timed vs run-now.
          <span
            className="mt-op mt-sched"
            title={tr(scheduleManual ? "mirror.from_schedule_manual_title" : "mirror.from_schedule_title")}
          >
            <Icon name={scheduleManual ? "play" : "clock"} />{" "}
            {tr(scheduleManual ? "mirror.from_schedule_manual" : "mirror.from_schedule")}
          </span>
        )}
        {fromQueue && (
          <span className="mt-op mt-sched" title={tr("mirror.from_queue_title")}>
            <Icon name="checklist" /> {tr("mirror.from_queue")}
          </span>
        )}
        {fromAutoResume && (
          // Re-sent by the agent after a cut-off (docs/log/47 §4-6) — self-repair, not an instruction.
          <span className="mt-op mt-sched" title={tr("mirror.from_auto_resume_title")}>
            <Icon name="sync" /> {tr("mirror.from_auto_resume")}
          </span>
        )}
        {fromNotice && (
          <span
            className="mt-op mt-sched"
            title={tr(NOTICE_TITLE[notice!.kind])}
          >
            <Icon name="clock" /> {tr(NOTICE_LABEL[notice!.kind])}
          </span>
        )}
        {fromPeer && (
          // Sent by another session (docs/log/58) — not the user, not the operator.
          <span className="mt-op mt-peer" title={tr("mirror.from_peer_title")}>
            <Icon name="arrow-swap" />{" "}
            {peerFrom ? tr("mirror.from_peer_named", { name: peerFrom }) : tr("mirror.from_peer")}
          </span>
        )}
        {fromMcp && (
          // Sent through /mcp by a hosted assistant or PAT client (#2542) — not the user.
          <span className="mt-op mt-peer" title={tr("mirror.from_mcp_title")}>
            <Icon name="plug" /> {mcpVia ? tr("mirror.from_mcp_named", { name: mcpVia }) : tr("mirror.from_mcp")}
          </span>
        )}
        {fromSpawn && (
          // The launch task of a session another session started (ADR 0073). Its own badge
          // rather than the peer one: a peer message interrupts a session that already had a
          // user, while this IS the session's reason for existing.
          <span className="mt-op mt-peer" title={spawnParent ? tr("mirror.from_spawn_title_named", { name: spawnParent }) : tr("mirror.from_spawn_title")}
          >
            <Icon name="rocket" />{" "}
            {spawnParent ? tr("mirror.from_spawn_named", { name: spawnParent }) : tr("mirror.from_spawn")}
          </span>
        )}
        {peerIntent && (
          // The message kind (docs/log/58 §58.14). Worth its own chip because it is the reason
          // a message did or did not get an answer — answer / notice are terminal.
          <span className="mt-op mt-peer mt-peer-kind" title={tr(`mirror.peer_intent_title.${peerIntent}`)}>
            {tr(`mirror.peer_intent.${peerIntent}`)}
          </span>
        )}
        {chatProvider && (
          // Sent from a chat bridge (docs/log/37 P2a) — a phone reply, not typed at the console.
          <span className="mt-op mt-chat" title={tr("mirror.from_chat_title")}>
            <Icon name="comment-discussion" /> {tr("mirror.from_chat", { provider: chatProvider })}
          </span>
        )}
        {turn.resend ? (
          <span className="mt-pending mt-unconfirmed" role="status">
            <Icon name="warning" /> {tr("mirror.delivery_unconfirmed")}
          </span>
        ) : turn.queued ? (
          <>
            {turn.queueReason === "cancellation_pending" ? (
              <span className="mt-pending" role="status">
                <Icon name="warning" /> {tr("mirror.queued_cancel_pending")}
              </span>
            ) : turn.queueSteerState === "unconfirmed" ? (
              <span className="mt-pending mt-unconfirmed" title={tr(turn.queueReason === "delivery_unconfirmed" ? "mirror.delivery_unconfirmed_hint" : "mirror.queued_steer_unconfirmed")} role="status">
                <Icon name="warning" /> {tr("mirror.delivery_unconfirmed")}
              </span>
            ) : turn.queueSteerState === "declined" ? (
              <span className="mt-pending" title={tr(turn.queueReason === "prompt_declined" ? "mirror.queued_prompt_declined" : "mirror.queued_steer_parked")} role="status">
                <Icon name="warning" /> {tr(turn.queueReason === "prompt_declined" ? "mirror.queued_prompt_declined" : "mirror.queued_report_declined")}
              </span>
            ) : turn.queueSteerState === "steering" ? (
              <span className="mt-pending" role="status">
                <Icon name="loading" spin /> {tr("mirror.queued_steer_sending")}
              </span>
            ) : (
              <span className="mt-pending mt-queued" title={tr("mirror.queued_title")}>
                <Icon name="history" /> {tr("mirror.queued")}
              </span>
            )}
            {isUser && turn.queueId && turn.queueActionable && caps.queue && (
              <span className="mt-queue-acts">
                {turn.queueSteerState === "declined" && !turn.queueReason && caps.queue.requeue && (
                  <button
                    type="button"
                    className="ghost mt-queue-act mt-queue-requeue"
                    onClick={() => caps.queue!.requeue!(turn.queueId!)}
                  >
                    {tr("mirror.queued_report_requeue")}
                  </button>
                )}
                {turn.queueSteerTurnId && caps.queue.steer && (
                  <button
                    type="button"
                    className="ghost mt-queue-act mt-queue-steer"
                    onClick={() => caps.queue!.steer!(turn.queueId!, turn.queueSteerTurnId!)}
                  >
                    {tr("mirror.queued_steer")}
                  </button>
                )}
                {turn.queueRestorable && caps.queue.restore && (
                  <button
                    type="button"
                    className="ghost mt-queue-act mt-queue-restore"
                    title={tr("mirror.queued_restore_title")}
                    onClick={() => caps.queue!.restore!(turn.queueId!)}
                  >
                    <Icon name="edit" /> {tr("mirror.queued_restore")}
                  </button>
                )}
                <button
                  type="button"
                  className="ghost mt-queue-act mt-queue-remove"
                  title={tr(turn.queueReason === "cancellation_pending" ? "mirror.queued_remove_retry" : "mirror.queued_remove_title")}
                  onClick={() => caps.queue!.remove(turn.queueId!)}
                >
                  <Icon name="close" /> {tr(turn.queueReason === "cancellation_pending" ? "mirror.queued_remove_retry" : "mirror.queued_remove")}
                </button>
              </span>
            )}
          </>
        ) : (
          turn.pending && (
            <span className="mt-pending" title={tr("mirror.pending_title")}>
              <Icon name="loading" spin /> {tr("mirror.pending")}
            </span>
          )
        )}
        {!isUser && turn.model && <span className="mt-model">{prettyModel(turn.model)}</span>}
        {!isUser && turn.effort && (
          <span className="mt-effort" title={tr("mirror.effort_hint")}>
            {turn.effort}
          </span>
        )}
      </div>
      <div className="mirror-turn-body" ref={bodyEl}>
        {turn.resend && (
          <div className="mt-resend">
            <span>{tr("mirror.delivery_unconfirmed_hint")}</span>
            {caps.resendPrompt && (
              <button
                type="button"
                className="ghost"
                disabled={caps.resendBlocked || turn.resend.sending}
                onClick={() => caps.resendPrompt!(turn.resend!.id)}
              >
                {tr("mirror.resend_prompt")}
              </button>
            )}
          </div>
        )}
        {isUser && turn.bash ? (
          // A `!`-run shell command (coalesceUserActions): render each as a terminal block
          // with the command line and its collapsed output, rather than hiding it as noise.
          turn.parts.map((p, i) => (
            <BashBlock key={i} command={p.text} stdout={p.output} stderr={p.stderr} />
          ))
        ) : isUser && turn.cmd ? (
          // A `/`-run slash command / skill invocation: a compact chip marking the action.
          // Args sent with an attachment end with the machine-facing Read instruction and paths;
          // split them off so the chip shows the user's words only.
          turn.parts.map((p, i) => {
            const { text, images, files } = splitCommandArgs(p.info || "");
            return (
              <Fragment key={i}>
                <CmdChip name={p.text} args={text} />
                {renderAttachments(images, files)}
              </Fragment>
            );
          })
        ) : isUser ? (
          (() => {
            // Split off any pasted-image references so the bubble shows the user's words
            // plus clickable thumbnails, not the machine-facing paths.
            const { text, images, files } = splitPastedImages(userText);
            const body = text && (
              <MarkdownView
                source={text}
                breaks
                baseDir={turn.cwd}
                repo={caps.repo}
                onOpenFile={caps.openFile}
                onOpenImage={caps.openImage}
                workItemRefs={caps.workItemRefs}
                previewLinks={caps.previewLinks}
                // A user bubble renders the block's text rather than its parts, so the root
                // is empty on a block that folded two or more turns (see groupTurns).
                markRoot={caps.marks ? turn.bodyRoot : undefined}
                markKind=""
              />
            );
            // An Agent notice whose data this Console can word is a card with the text one click
            // away. Any other notice (an older Agent or record, an unknown kind) is its text.
            const lines = turn.notice ? noticeLines(turn.notice) : [];
            if (lines.length > 0)
              return (
                <NoticeCard key={workId} lines={lines} sessionRefs={caps.sessionRefs}>
                  {body}
                </NoticeCard>
              );
            return (
              <>
                {project.block && (
                  <details className="mt-project" open={projectOpen} onToggle={(e) => setProjectOpen(e.currentTarget.open)}>
                    <summary>{tr("mirror.project_block")}</summary>
                    <div className="mt-project-text">{project.block}</div>
                  </details>
                )}
                {body && <FoldedUserText key={workId}>{body}</FoldedUserText>}
                {renderAttachments(images, files)}
              </>
            );
          })()
        ) : split ? (
          <>
            <WorkDisclosure
              tools={split.tools}
              responses={split.responses}
              foldNote={workFoldNote}
              open={workOpen}
              onToggle={() => {
                work.current.open = !work.current.open;
                redrawWork();
              }}
            >
              {renderAssistantParts(turn.parts.slice(0, split.at), true)}
              {caps.workNote?.(turn)}
            </WorkDisclosure>
            {/* Shared files the work produced, hoisted out of the closed disclosure and kept in
                order just above the final answer. A shared file is a DELIVERABLE, and the
                boundary sits after the LAST tool — so a picture with any tool after it (a second
                generate_image call, or the agent simply opening the image it just made) would be
                folded away, in a summary that counts only tools and interim texts. Same reason
                the edited-file chips below report the turn's writes without unfolding it. */}
            {liftedFiles.map(({ p, i }) => renderUserFile(p, i))}
            {liftedCards.map(([i, card]) => (
              <Fragment key={"tc" + i}>{card}</Fragment>
            ))}
            {renderAssistantParts(turn.parts.slice(split.at), false, split.at)}
          </>
        ) : (
          <>
            {renderAssistantParts(turn.parts)}
            {caps.workNote?.(turn)}
          </>
        )}
      </div>
      {/* Files this reply edited, as chips — the answer to "which one did it just change"
          without expanding a folded ToolRun and reading tool traces. Only where a diff
          can actually be opened: the shared view has no pane, and its DTO drops the path
          anyway (transcript/capabilities.ts — absent capability, no affordance). */}
      {!isUser && caps.openDiff && edited.length > 0 && (
        <div className="mirror-turn-files">
          <Icon name="edit" className="mtf-mark" />
          {edited.map((f) => (
            <button
              type="button"
              key={f.file}
              className={"mtf-chip" + (f.verb === "delete" ? " mtf-deleted" : "")}
              title={f.file}
              disabled={f.edits.length === 0}
              onClick={() => caps.openDiff!(chipPart(f))}
            >
              <FileIcon name={f.name} />
              <span className="mtf-name">{f.name}</span>
            </button>
          ))}
        </div>
      )}
      {!isUser && caps.openFile && changed.length > 0 && (
        <ComparedFiles
          key={workId}
          files={comparedFiles(changed, edited, turn.cwd)}
          partial={changed.some((c) => c.partial)}
          onOpen={caps.openFile}
        />
      )}
      <div className="mirror-turn-foot">
        {/* The block's END: when this reply landed, not when the agent started working on
            it (turnTime.ts). The start stays reachable as a tooltip on a spanning turn. */}
        {footTime(turn) && (
          <span
            className="mt-time muted"
            title={
              turn.ts && turn.endTs && turn.endTs !== turn.ts
                ? tr("mirror.time_span_hint", { start: formatTS(turn.ts), end: formatTS(turn.endTs) })
                : undefined
            }
          >
            {formatTS(footTime(turn))}
          </span>
        )}
        {turn.outTok > 0 && (
          <span className="mt-tok muted" title={tr("mirror.token_hint")}>
            ↑{fmtTok(ctxTok)} ↓{fmtTok(turn.outTok)}
          </span>
        )}
        {!isUser && spend > 0 && maxSpend > 0 && (
          <TurnSpendBar fresh={turn.inTok} create={turn.cacheCreate} out={turn.outTok} max={maxSpend} />
        )}
        {!isUser && caps.tts && <TurnTtsButtons turn={turn} tts={caps.tts} body={bodyEl} />}
        {/* Branch from this prompt (docs/log/55). canBranchFrom holds the rule (landed user
            turn with an anchor): a block without one can't be pointed at, and offering it
            would fork the whole conversation instead of the point the user clicked. */}
        {caps.forkAt && canBranchFrom(turn) && (
          <button
            type="button"
            className="ghost xs mt-fork"
            title={tr("mirror.fork_at_title")}
            onClick={() => caps.forkAt!(turn)}
          >
            <Icon name="repo-forked" /> {tr("mirror.fork_at")}
          </button>
        )}
        {/* Read this answer in my language (docs/log/97). Offered only when there is something
            to gain: the turn has prose, it is not still streaming (settled is false exactly for
            the live exchange while its turn runs), and either the prose does not look like
            the reader's language or a translation is already held — flipping back and forth must
            stay possible once it exists. Pressing to show a held translation costs nothing.
            The condition itself is txOffered, above: the automatic press is this same press. */}
        {txOffered && tx && (
          <button
            type="button"
            className={"ghost xs mt-translate" + (txShown ? " mt-translate--on" : "")}
            title={tr(txShown ? "mirror.translate_off_title" : "mirror.translate_title")}
            disabled={tx.busy(txKey)}
            onClick={() => tx.toggle(txKey, txTexts)}
          >
            <Icon name={tx.busy(txKey) ? "loading" : "globe"} spin={tx.busy(txKey)} />{" "}
            {tr(txShown ? "mirror.translate_off" : "mirror.translate")}
          </button>
        )}
        {tx && txKey && tx.error(txKey) && (
          <span className="mt-translate-err" title={tx.error(txKey)}>
            {tx.error(txKey)}
          </span>
        )}
        <CopyButton text={copyText} />
      </div>
    </div>
  );
}

/**
 * A block re-renders only when its own inputs move. Rendering one is not cheap — Markdown, the
 * tool trace, highlighting — and the mirror re-renders for reasons that have nothing to do with
 * the conversation: a keystroke in the composer, a poll that changed nothing, a scroll flag. The
 * default (shallow) comparison is enough BECAUSE the caller keeps the props stable: in MirrorView
 * `turn` comes from a memoized groupTurns and `caps` from a memoized capability object whose
 * handlers are routed through a ref. Hand either one a fresh object per render and this quietly
 * does nothing — which is still the case in SharedSessionView, whose caps is rebuilt each render.
 */
export const TranscriptTurn = memo(TranscriptTurnImpl);
