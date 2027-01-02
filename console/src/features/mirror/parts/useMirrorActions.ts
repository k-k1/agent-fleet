import { useEffect, useRef } from "react";
import { useSendQueueStore } from "../sendQueue/store.ts";
import {
  apiJSON,
  errText,
  sessionTurn,
  sessionInterrupt,
  sessionRemoveQueued,
  sessionSteerQueuedReport,
  sessionRequeueDeclinedReport,
  sessionDropPendingPeer,
  sessionStopBackgroundShell,
  sessionEndWatch,
  sessionDismissDiscard,
  sessionCancelInteraction,
  isMemberOrigin,
  sessionRespond,
  sessionApprove,
} from "../../../core/api/client.ts";
import { deliveryUnconfirmed } from "../../../core/api/sendOutcome.ts";
import { agentOf } from "../../../agents/registry.ts";
import type { BackgroundShell, SessionWatch, Discard, InteractionAnswer, QueueItem, TurnResult } from "../../../core/api/client.ts";
import type { Attachment } from "../../../lib/attachDraft.ts";
import { toastSendFailure } from "../../../lib/authExpiredToast.tsx";
import { splitAttachmentTail } from "../../../lib/pastedImages.ts";
import { t as tr, tCount } from "../../../lib/i18n/index.ts";
import { subscribeLaunchSeed, takeLaunchSeed } from "../../../lib/launchSeed.ts";
import type { useToast } from "../../../ui/ToastProvider.tsx";
import { echoLanded, newMessageID, withoutDiscarded, withoutRemoved, withoutStoppedEcho } from "../pendingEcho.ts";
import { closeStep, restoreStep } from "../stopQueue.ts";
import { terminalScreenUp } from "../terminalScreen.ts";
import { getSendEchoes, holdRefused, nextEchoId, sweptDiscards, takeRefused, useRefused, type SendEcho } from "./sendEcho.ts";
import { isNoise } from "../transcript/model.ts";
import type { MirrorState } from "./useMirrorState.ts";
import type { useMirrorScroll } from "./useMirrorScroll.ts";

const q = encodeURIComponent;

/**
 * useMirrorActions is everything the mirror sends to its session: prompts, modal keystrokes,
 * structured answers and approvals, stops, and the queue / discard / waiting-peer edits. Each
 * self-guards against a stopped Workspace (wsDown) and reports its own failures.
 */
export function useMirrorActions({
  session,
  kind,
  running,
  managed,
  allowResend,
  toast,
  st,
  scroll,
}: {
  session: string;
  /** The session's agent kind: names the agent in an auth_expired refusal. */
  kind?: string;
  running: boolean;
  managed: boolean;
  allowResend: boolean;
  toast: ReturnType<typeof useToast>;
  st: MirrorState;
  scroll: ReturnType<typeof useMirrorScroll>;
}) {
  const {
    turns, stateSession, echoKey, applyEchoes, setStatus, setFinalizing, finalizingRef, wasWorkingRef, discards,
    discardNotices, setDiscardNotices, setPendingPeers, setBgShells, setBgStopping, setWatches, setWatchEnding, queueOpsRef, queuedCount, draft, setDraft, sending,
    setSending, sendingRef, attach, attachments, setHistIdx, statusRef, lastPayloadRef, tickRef, inputRef,
  } = st;

  // What the view shows NOW, for code that resumes after an await: the closure it resumes in
  // holds the session, draft and attachments of the render that started it.
  const liveRef = useRef({ session, echoKey, draft, attachCount: attachments.length });
  liveRef.current = { session, echoKey, draft, attachCount: attachments.length };
  // A closed view keeps its last liveRef, and writing to its composer goes nowhere.
  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  // Low-level: submit one prompt as a semantic turn op — start when idle, steer when a
  // turn is already running (docs/log/27 §4). The Agent adapts it per driver: tui = the same
  // tmux typing as before (sessionTurn falls back to /input against an old Agent),
  // managed = the turn/start and turn/steer RPCs (P2). The result carries the rejection
  // reason so the caller can drop its optimistic echo AND tell the user why.
  // Only managed sessions pass attachments; the driver turns them into API attachments
  // (docs/log/27 §10.2-3).
  const postInput = (text: string, op: "start" | "steer", attachments?: string[], clientMessageID?: string): Promise<TurnResult> =>
    sessionTurn(session, op, text, attachments, { clientMessageID });

  // wsDown: the workspace isn't running, so nothing can receive an agent-bound action —
  // it would just 502, and helpers that optimistically flip the UI to "working" would leave
  // that spinner stuck (the poll is frozen while stopped). Every send helper funnels through
  // here: the live composer is already hidden while stopped (MirrorView's !running branch), but
  // the pending permission/question/plan cards and the stop button render OUTSIDE that branch,
  // so each must self-guard. Returns true (and toasts once) when the action must be dropped.
  const wsDown = (): boolean => {
    if (running) return false;
    toast(tr("mirror.ws_stopped"), { kind: "error" });
    return true;
  };

  // Low-level: send named keys with NO "working" status and NO quick re-poll — used by
  // the plan-mode toggle, which isn't a turn. (The quick re-poll of sendKeys/sendPrompt
  // would fire before the mode actually changed and momentarily revert the optimistic
  // indicator; the regular poll picks up the real mode via paneMode.)
  const postKeys = async (keys: string[]) => {
    if (wsDown()) return; // plan-mode toggle / codex update-menu skip: no agent to key while stopped
    try {
      await apiJSON(`api/sessions/${q(session)}/input`, "POST", { keys });
    } catch {
      /* next poll reconciles */
    }
  };

  // Newest real (jsonl-backed) turn idx currently held, or -1. Used to anchor an
  // optimistic echo so it only reconciles against a turn that arrives after the send.
  const newestIdx = (): number => {
    for (let i = turns.length - 1; i >= 0; i--) {
      if (turns[i].idx !== undefined) return turns[i].idx as number;
    }
    return -1;
  };

  // The same turn operation is used for fresh prompts and explicit retries. Set the lock
  // before the first await so two clicks in one render cannot both send.
  const submitPrompt = async (prompt: string, paths: string[] | undefined, messageID: string | undefined): Promise<TurnResult> => {
    sendingRef.current = true;
    setSending(true);
    const previousStatus = statusRef.current;
    const previousPoll = lastPayloadRef.current;
    const op = previousStatus === "working" ? "steer" : "start";
    statusRef.current = "working";
    setStatus("working");
    scroll.armFollow();
    try {
      const result = await postInput(prompt, op, paths, messageID);
      // An immediate retry must not steer based on our optimistic status after a failed start.
      if (!result.ok && liveRef.current.echoKey === echoKey && lastPayloadRef.current === previousPoll) {
        statusRef.current = previousStatus;
        setStatus(previousStatus);
      }
      return result;
    } finally {
      sendingRef.current = false;
      setSending(false);
      setTimeout(() => tickRef.current?.(), 250);
    }
  };

  const refused = useRefused(echoKey);
  useEffect(() => {
    if (!refused) return;
    for (const r of takeRefused(echoKey)) {
      // Ahead of what was typed since, so neither is lost.
      setDraft((d) => (d && r.draft ? `${r.draft}\n${d}` : d || r.draft));
      attach.revive(r.staged);
    }
  }, [refused, echoKey, setDraft, attach]);

  // A composer send clears the draft before submitting. Keep an uncertain send on the
  // conversation instead of reviving the draft or sending it again from the pre-send queue.
  // Plan feedback has a separate delivery contract and supplies no composer payload.
  const sendPrompt = async (
    text: string,
    paths?: string[],
    composer?: { wire: string; draft?: string; staged?: Attachment[] },
  ): Promise<"sent" | "unconfirmed" | "refused" | "handed-over"> => {
    const trimmed = text.trim();
    if ((!trimmed && !paths?.length) || sendingRef.current || wsDown() || terminalScreenUp(st.termState)) return "refused";

    const id = nextEchoId();
    const echo: SendEcho = {
      id, text: trimmed, sinceIdx: newestIdx(), attachmentPaths: paths, at: Date.now(), messageID: newMessageID(),
      cleansInvisible: agentOf(kind).caps.cleansInvisibleInput,
      requireUserTurn: !!composer,
    };
    applyEchoes((p) => [...p, echo]);
    const prompt = composer?.wire || trimmed;
    const res = await submitPrompt(prompt, paths, echo.messageID);
    if (res.ok) {
      if (composer) applyEchoes((p) => p.map((e) => e.id === id ? { ...e, requireUserTurn: false } : e));
      return "sent";
    }
    if (composer && (res.transportLost || deliveryUnconfirmed(res.code))) {
      applyEchoes((p) => p.map((e) => e.id === id ? { ...e, resend: { prompt } } : e));
      return "unconfirmed";
    }
    applyEchoes((p) => p.filter((e) => e.id !== id));
    toastSendFailure(toast, res, tr("mirror.send_failed"), kind);
    // Held queue items have no draft to restore, and a response can arrive after a pane switch.
    // A composer send cleared its draft and files: with this view gone they wait for the next one.
    if (composer?.draft !== undefined && (!mountedRef.current || liveRef.current.echoKey !== echoKey)) {
      holdRefused(echoKey, { draft: composer.draft, staged: composer.staged ?? [] });
      return "handed-over";
    }
    if ((!composer || composer.draft !== undefined) && liveRef.current.echoKey === echoKey) {
      setDraft((d) => d || composer?.draft || trimmed);
    }
    return "refused";
  };

  const resendBlocked = !allowResend || stateSession !== session || !running || !st.loaded || !st.alive ||
    st.composerLocked || sending || terminalScreenUp(st.termState);
  const resendPrompt = async (id: number) => {
    if (resendBlocked || sendingRef.current) return;
    const echo = getSendEchoes(echoKey).find((e) => e.id === id);
    if (!echo?.resend || echo.resend.sending || echoLanded(echo, turns, isNoise)) return;
    const { prompt } = echo.resend;
    applyEchoes((p) => p.map((e) => e.id === id ? { ...e, resend: { prompt, sending: true } } : e));
    const res = await submitPrompt(prompt, echo.attachmentPaths, echo.messageID);
    // The input was removed or discarded elsewhere, so no turn will ever settle its bubble. It
    // goes back to the composer. While that is taken, shows another session or is closed, the
    // bubble stays, being the only copy of the text, and the next press tries again.
    const withdrawn = !res.ok && res.code === "input_withdrawn";
    if (withdrawn) {
      const now = liveRef.current;
      if (mountedRef.current && now.echoKey === echoKey) {
        if (now.draft.trim() || now.attachCount > 0) toast(tr("mirror.resend_withdrawn_busy"), { kind: "error" });
        else {
          applyEchoes((p) => p.filter((e) => e.id !== id));
          setHistIdx(null);
          intoComposer(echo.text, echo.attachmentPaths);
          toast(tr("mirror.resend_withdrawn"), { kind: "info", persist: true });
          return;
        }
      }
    }
    applyEchoes((p) => p.map((e) => e.id !== id ? e : {
      ...e,
      at: Date.now(),
      resyncedAt: undefined,
      resend: res.ok ? undefined : { prompt },
    }));
    // A refusal only settles this retry. The first attempt can still turn up in the transcript.
    if (!withdrawn && !res.ok && !res.transportLost && !deliveryUnconfirmed(res.code)) {
      toastSendFailure(toast, res, tr("mirror.send_failed"), kind);
    }
  };

  // Launch seed: a session started from "start work" carries a first prompt. The mirror no
  // longer SENDS it — the Agent does, from the create call's initial_prompt (or /input
  // {when_ready} when attachments made the text final only after create; useStartWork.ts).
  // That matters because this view is mounted only while its tab is the selected one:
  // typing it from here meant a session launched into a background tab sat idle until the
  // user came back to it, and then looked as if opening the tab is what sent the message.
  //
  // What is left here is display: show the sent text as an optimistic echo so the chat
  // isn't empty for the seconds between launch and the first turn reaching the transcript.
  // It is dropped by the normal reconciliation once that turn lands.
  //
  // sinceIdx is -1 on purpose. An echo's anchor exists to keep it from matching a turn
  // that predates the send, but this one can only ever match the first turn of a brand-new
  // session — while an anchor taken from newestIdx() would strand it forever whenever the
  // turn is ALREADY in the transcript (delivery won the race, or the pane was opened
  // later). stateSession likewise: on the commit where the `session` prop changes this
  // component still holds the PREVIOUS session's state (useTranscriptPoll's reset is a layout effect,
  // so it lands one render later), and appending an echo there would both anchor it against
  // a foreign transcript and copy the old session's pending echoes into the new one's stash.
  const seededRef = useRef(false);
  useEffect(() => {
    seededRef.current = false; // new session → allow its own seed
  }, [session]);
  useEffect(() => {
    if (stateSession !== session) return;
    const consume = () => {
      if (seededRef.current) return;
      const seed = takeLaunchSeed(session);
      if (!seed) return;
      seededRef.current = true;
      const echoId = nextEchoId();
      applyEchoes((p) => [...p, { id: echoId, text: seed.trim(), sinceIdx: -1, launch: true, at: Date.now() }]);
    };
    consume();
    return subscribeLaunchSeed(session, consume);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [session, stateSession]);

  // driveInput posts one modal-driving body ({keys} or {seq}) and — this is the point —
  // does NOT swallow a rejection. api() resolves non-2xx as a value ({error:{code}}), so
  // a `try/await/catch {}` here would never run its catch: a 400 (bad_key, view-nav
  // guard, rate-limit modal) left the card sitting there with no keystroke delivered and
  // no message — pressing the button appeared to do nothing. Answering is the one place where silence is
  // indistinguishable from success, so failures speak — same treatment as sendRespond's
  // managed path. The optimistic 'working' is rolled back too, or the chip claims a turn
  // that never started until the next poll.
  // The boolean says whether the keystrokes actually went out — the question card restores
  // the draft it cleared when they did not (PendingQuestions.fire).
  const driveInput = async (body: { keys?: string[]; seq?: Array<{ k?: string; t?: string }> }): Promise<boolean> => {
    if (sending) return false;
    if (wsDown()) return false; // WS stopped: no agent to receive the keys
    const prev = statusRef.current;
    setSending(true);
    statusRef.current = "working";
    setStatus("working");
    const res = await apiJSON(`api/sessions/${q(session)}/input`, "POST", body).catch(() => null);
    const ok = !!res && !res.error;
    if (!ok) {
      statusRef.current = prev;
      setStatus(prev);
      toastSendFailure(toast, { code: res?.error?.code, message: res?.error ? errText(res.error) : "" }, tr("mirror.answer_send_failed"), kind);
    }
    setSending(false);
    setTimeout(() => tickRef.current?.(), 400);
    return ok;
  };

  // sendKeys drives the AskUserQuestion modal via named keys (Down/Space/Enter), the
  // only way to answer multi-select / multi-question forms (free text can't).
  const sendKeys = async (keys: string[]): Promise<boolean> => {
    if (!keys || !keys.length) return false;
    return await driveInput({ keys });
  };

  // sendSeq drives the modal with an ORDERED mix of named keys and literal text — the
  // path for answering a question via its "Type something" free-text row (move down to
  // it, type, Enter). Built by PendingQuestions.submit for multi-question / multi-select
  // forms where free text and option navigation are interleaved.
  const sendSeq = async (seq: Array<{ k?: string; t?: string }>): Promise<boolean> => {
    if (!seq || !seq.length) return false;
    return await driveInput({ seq });
  };

  // takeBackStopped puts a prompt the stop took back out of claude's input box into this
  // composer, the place the member would look for it. Its echo goes too: the run it was sent for
  // is over. The composer is judged as it is when the answer arrives (liveRef): text typed or a
  // file attached while the stop was in flight makes it busy, and a busy composer is not
  // overwritten. The prompt is still one ↑ away in the history, because the transcript keeps its
  // user line.
  const takeBackStopped = (text: string, echoIdsAtStop: ReadonlySet<number>) => {
    applyEchoes((p) => withoutStoppedEcho(p, text, echoIdsAtStop));
    const now = liveRef.current;
    if (now.draft.trim() || now.attachCount > 0) {
      toast(tr("mirror.stop_restored_busy"), { kind: "info", persist: true });
      return;
    }
    setHistIdx(null);
    // The stop took up to a second: what was typed meanwhile wins over the stopped prompt.
    intoComposer(text, undefined, true);
  };

  // sendInterrupt stops the running turn — the equivalent of turn/interrupt, which under tui
  // becomes Escape (opencode's sub-agent detail-view special case is handled server-side in
  // /turn). The next poll resyncs the real state, so no optimistic state change is needed.
  //
  // It neither checks nor sets `sending`: a stop must stay pressable while an earlier stop is
  // still in flight, because on a Managed session that is exactly when the second stop — the
  // one that ends what the queue started — is needed (ADR 0105 decision 2). discardQueue is the
  // menu's "stop and discard the queue" (decision 3), which only a Managed session offers.
  const sendInterrupt = async (discardQueue = false) => {
    if (wsDown()) return false; // WS stopped: no live turn to interrupt (also plan-reject / question-cancel)
    // A stop must not be followed by the held follow-ups firing the moment the turn ends.
    useSendQueueStore.getState().pauseIfHolding(session);
    // An explicit stop (also plan-reject / question-cancel) means the user does NOT expect
    // a reply to render, so disarm the idle→reply bridge — otherwise the spinner would
    // linger over an interrupted, reply-less turn until the grace lapsed.
    wasWorkingRef.current = false;
    finalizingRef.current = false;
    setFinalizing(false);
    const stopSession = session;
    const echoIdsAtStop = new Set(getSendEchoes(echoKey).map((e) => e.id));
    const res = await sessionInterrupt(session, discardQueue && managed);
    // The pane may show another session by now; the stopped prompt is A's, not B's draft. It
    // stays one ↑ away in A's history.
    if (res.ok && res.restored && liveRef.current.session === stopSession) takeBackStopped(res.restored, echoIdsAtStop);
    if (!res.ok) toast(res.message || tr("mirror.stop_failed"));
    // A first stop lets the queue go on, which looks like the stop did nothing unless said.
    else if (managed && res.stop === "first" && queuedCount > 0) toast(tr("mirror.stop_first_continues"), { kind: "info", persist: true });
    setTimeout(() => tickRef.current?.(), 400);
    return res.ok; // the plan review needs to know the modal was really closed
  };

  // cancelQuestion declines a Managed session's pending question (see the QuestionCard's
  // onCancel). Failures speak, as in sendRespond: silence would leave the card looking dead.
  const cancelQuestion = async (id: string) => {
    if (wsDown()) return;
    const res = await sessionCancelInteraction(session, id);
    if (!res.ok) toastSendFailure(toast, res, tr("mirror.answer_send_failed"), kind);
    setTimeout(() => tickRef.current?.(), 400);
  };

  // An echo whose input a discard threw away never lands, so it is swept when the discard is
  // first seen (withoutDiscarded / sweptDiscards). Waits for stateSession: on the commit where
  // `session` changes, `discards` still belongs to the session being left.
  useEffect(() => {
    if (stateSession !== session || !discards.length) return;
    let swept = sweptDiscards.get(session);
    if (!swept) sweptDiscards.set(session, (swept = new Set()));
    const fresh = discards.filter((d) => !swept!.has(d.id));
    if (!fresh.length) return;
    for (const d of fresh) swept.add(d.id);
    const items = fresh.flatMap((d) => d.items);
    applyEchoes((p) => withoutDiscarded(p, items));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [discards, session, stateSession]);

  // The input box is taken: putting queued or discarded text there would overwrite it.
  const draftBusy = !!draft.trim() || attachments.length > 0;

  // intoDraft puts a queued or discarded input back into the composer. It is never sent from
  // here: sending it again is the member's own act, and a new send gets a new message id —
  // the old entry's id is never reused, or a driver that records ids at accept time would
  // drop the resend as a duplicate (decision 5).
  const intoDraft = (item: QueueItem) => {
    setHistIdx(null);
    intoComposer(item.text, item.attachments);
  };

  // A prompt that was sent with its attachment paths written into the text (the launch dialog,
  // a Terminal send) comes back as words and chips, not as the instruction and paths.
  const intoComposer = (text: string, paths: string[] | undefined, keep = false) => {
    const tail = splitAttachmentTail(text);
    const all = [...(paths || []), ...tail.paths];
    setDraft((d) => (keep && d.trim() ? d : tail.text));
    if (all.length) {
      attach.revive(
        all.map((p): Attachment => ({ id: "", name: p.split("/").pop() || p, type: "", image: false, path: p, url: "" })),
      );
    }
    inputRef.current?.focus();
  };

  // takeQueued removes one still-queued entry (decision 5) and, for "back to input", puts it
  // into the composer — only once the removal succeeded, so the text is never both queued and
  // in the draft. already_started is the normal loss of a race with the pump, not an error.
  const takeQueued = async (id: string, restore: boolean) => {
    if (wsDown()) return;
    if (restore && draftBusy) {
      toast(tr("mirror.queued_restore_busy"), { kind: "error" });
      return;
    }
    if (queueOpsRef.current.has(id)) return;
    queueOpsRef.current.add(id);
    const res = await sessionRemoveQueued(session, id);
    queueOpsRef.current.delete(id);
    if (res.ok) {
      const gone = res.removed;
      if (gone) {
        // The optimistic echo of this input would otherwise wait forever for a turn that will
        // never come.
        applyEchoes((p) => withoutRemoved(p, gone));
        // The bubble offers "back to input" on member input only; this keeps a stale bubble
        // from putting a peer's envelope into the draft all the same (decision 4).
        if (restore && isMemberOrigin(gone.origin)) intoDraft(gone);
      }
    } else if (res.code === "already_started") toast(tr("mirror.queued_already_started"), { kind: "error" });
    else if (res.code === "not_queued") toast(tr("mirror.queued_gone"), { kind: "error" });
    else toastSendFailure(toast, res, tr("mirror.send_failed"), kind);
    setTimeout(() => tickRef.current?.(), 250);
  };

  const steerQueuedReport = async (id: string, turnId: string) => {
    if (resendBlocked || wsDown() || queueOpsRef.current.has(id)) return;
    queueOpsRef.current.add(id);
    try {
      const res = await sessionSteerQueuedReport(session, id, turnId);
      if (res.accepted === true) toast(tr("mirror.queued_steer_accepted"), { kind: "success" });
      else if (res.accepted === false) toast(tr("mirror.queued_steer_refused"), { kind: "error" });
      else if (res.code === "queued_report_declined") toast(tr("mirror.queued_steer_parked"), { kind: "error" });
      else if (res.transportLost || deliveryUnconfirmed(res.code) || res.ok) toast(tr("mirror.queued_steer_unconfirmed"), { kind: "error" });
      else if (res.code === "not_queued") toast(tr("mirror.queued_gone"), { kind: "error" });
      else if (res.code === "already_started") toast(tr("mirror.queued_steer_started"), { kind: "warn", persist: true });
      else toastSendFailure(toast, res, tr("mirror.send_failed"), kind);
    } finally {
      queueOpsRef.current.delete(id);
      void tickRef.current?.();
    }
  };

  const requeueDeclinedReport = async (id: string) => {
    if (wsDown() || queueOpsRef.current.has(id)) return;
    queueOpsRef.current.add(id);
    try {
      const res = await sessionRequeueDeclinedReport(session, id);
      if (res.ok) toast(tr("mirror.queued_report_requeued"), { kind: "success" });
      else if (res.code === "not_queued") toast(tr("mirror.queued_gone"), { kind: "error" });
      else if (res.code === "already_started") toast(tr("mirror.queued_already_started"), { kind: "error" });
      else if (res.code === "queued_report_requeue_failed") toast(tr("mirror.queued_report_requeue_failed"));
      else toastSendFailure(toast, res, tr("mirror.send_failed"), kind);
    } finally {
      queueOpsRef.current.delete(id);
      void tickRef.current?.();
    }
  };

  // Drops one waiting peer message (#1031). Hidden at once; the next poll confirms.
  const dropPendingPeer = async (id: string) => {
    if (wsDown()) return;
    setPendingPeers((p) => p.filter((x) => x.id !== id));
    const res = await sessionDropPendingPeer(session, id);
    if (!res.ok) toast(res.code === "not_pending" ? tr("mirror.peer_pending_gone") : res.message || tr("mirror.send_failed"), { kind: "error" });
    setTimeout(() => tickRef.current?.(), 250);
  };

  // Stops one background shell (#3279). The row stays, marked stopping, until the next poll
  // stops listing it: the Agent answers after SIGTERM (or the SIGKILL that follows its grace).
  const stopBackgroundShell = async (sh: BackgroundShell) => {
    if (wsDown()) return;
    setBgStopping((p) => new Set(p).add(sh.pid));
    const res = await sessionStopBackgroundShell(session, sh);
    setBgStopping((p) => {
      const n = new Set(p);
      n.delete(sh.pid);
      return n;
    });
    if (res.ok || res.code === "gone") {
      setBgShells((list) => list.filter((x) => x.pid !== sh.pid || x.start !== sh.start));
      if (!res.ok) toast(tr("mirror.bg_shell_gone"), { kind: "info" });
      else if (res.leftover) toast(tCount("mirror.bg_shell_leftover", res.leftover), { kind: "warn", persist: true });
    } else toast(res.message || tr("mirror.send_failed"));
    setTimeout(() => tickRef.current?.(), 250);
  };

  // Ends one watch (#3947). A watch that is already gone counts as ended: the member wanted it
  // gone and it is, so the row leaves and the toast only says why nothing was ended just now.
  const endWatch = async (w: SessionWatch) => {
    if (wsDown()) return;
    setWatchEnding((p) => new Set(p).add(w.id));
    const res = await sessionEndWatch(session, w.id);
    setWatchEnding((p) => {
      const n = new Set(p);
      n.delete(w.id);
      return n;
    });
    if (res.ok || res.code === "not_found") {
      setWatches((list) => list.filter((x) => x.id !== w.id));
      if (!res.ok) toast(tr("mirror.watch_gone"), { kind: "info" });
    } else toast(res.message || tr("mirror.send_failed"));
    setTimeout(() => tickRef.current?.(), 250);
  };

  // The discard notice's two actions (decision 4). Restoring the last member entry and a close
  // both tell the driver to drop the discard, so other tabs stop offering it; a failure there only
  // leaves it offered elsewhere, and nothing is ever sent twice, so it is not reported.
  const restoreDiscard = (d: Discard) => {
    if (draftBusy) {
      toast(tr("mirror.discarded_restore_busy"), { kind: "error" });
      return;
    }
    const step = restoreStep(discardNotices, d);
    if (!step.item) return;
    setDiscardNotices(step.next);
    if (step.dismiss) void sessionDismissDiscard(session, d.id);
    intoDraft(step.item);
  };
  const closeDiscard = (id: string) => {
    const step = closeStep(discardNotices, id);
    setDiscardNotices(step.next);
    if (step.dismiss) void sessionDismissDiscard(session, id);
  };

  // sendApproval answers a MANAGED session's pending tool approval. It mirrors sendRespond,
  // including the rollback: a rejection must leave the card alive rather than clear it, because
  // the tool is still blocked and the member would have no way back to it.
  const sendApproval = async (id: string, allow: boolean): Promise<boolean> => {
    if (sending) return false;
    if (wsDown()) return false;
    setSending(true);
    const prev = statusRef.current;
    statusRef.current = "working";
    setStatus("working");
    const res = await sessionApprove(session, id, allow).catch((): TurnResult => ({ ok: false }));
    if (!res.ok) {
      statusRef.current = prev;
      setStatus(prev);
      toastSendFailure(toast, res, tr("mirror.answer_send_failed"), kind);
    }
    setSending(false);
    setTimeout(() => tickRef.current?.(), 400);
    return res.ok;
  };

  // sendRespond answers a pending question by interaction id — a structured answer
  // (docs/log/27 §5): a MANAGED session's, or a Terminal one whose question carries an id
  // (opencode 2 on the shared serve). Any other tui question is answered by navigating the TUI
  // modal with sendKeys/sendSeq; the server rejects /respond for those.
  const sendRespond = async (id: string, answers: InteractionAnswer[]): Promise<boolean> => {
    if (sending) return false;
    if (wsDown()) return false; // WS stopped: the managed session's structured answer can't be delivered
    setSending(true);
    const prev = statusRef.current;
    statusRef.current = "working";
    setStatus("working");
    const res = await sessionRespond(session, id, answers).catch((): TurnResult => ({ ok: false }));
    if (!res.ok) {
      // Never swallow a rejection (unknown id, driver not implemented, connection lost):
      // roll the status back, keep the question card alive and show the reason if there is
      // one. The next poll resyncs the real state.
      statusRef.current = prev;
      setStatus(prev);
      toastSendFailure(toast, res, tr("mirror.answer_send_failed"), kind);
    }
    setSending(false);
    setTimeout(() => tickRef.current?.(), 400);
    return res.ok;
  };

  return {
    postInput, wsDown, postKeys, newestIdx, sendPrompt, resendPrompt, resendBlocked, driveInput, sendKeys, sendSeq, sendInterrupt,
    cancelQuestion, draftBusy, intoDraft, takeQueued, steerQueuedReport, requeueDeclinedReport, dropPendingPeer, stopBackgroundShell, endWatch, restoreDiscard, closeDiscard,
    sendApproval, sendRespond,
  };
}

export type MirrorActions = ReturnType<typeof useMirrorActions>;
