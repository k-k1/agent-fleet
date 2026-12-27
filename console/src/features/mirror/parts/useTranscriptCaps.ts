import { useMemo, useRef } from "react";
import { raw, displayURL, downloadURL } from "../../../core/api/client.ts";
import { agentOf } from "../../../agents/registry.ts";
import type { Session } from "../../../types/session.ts";
import { sessionRepo } from "../../../lib/project.ts";
import { expandThinking, type Settings } from "../../../lib/settings.ts";
import { sendRejects } from "../planDecision.ts";
// Used by the failure block's re-auth link to open Settings > Agents (ErrorBlock).
import { useSettingsUI } from "../../settings/store.ts";
import { previewEdge } from "../../viewer/previewEdge.ts";
import type { TranscriptCaps } from "../transcript/capabilities.ts";
import type { Group } from "../transcript/types.ts";
import type { useMarksController } from "../transcript/useMarks.ts";
import type { useTranslate } from "../useTranslate.ts";
import type { MirrorActions } from "./useMirrorActions.ts";
import type { MirrorState } from "./useMirrorState.ts";
import type { useMirrorTts } from "./useMirrorTts.tsx";
import type { usePlanActions } from "./usePlanActions.ts";

const q = encodeURIComponent;

/** useTranscriptCaps builds what the mirror's transcript may do (TranscriptCaps), memoized. */
/** The working copy a session's ticket links resolve against: none for a session in a space or
 *  home, whatever its row's `repo` says. The pending cards read the same. */
export const ticketRepoOf = (meta: Session | null | undefined): string | null => (meta && sessionRepo(meta)) || null;

export function useTranscriptCaps({
  session,
  sessionMeta,
  settings,
  managed,
  readOnly,
  agentName,
  st,
  actions,
  plan,
  openForkAt,
  canForkAt,
  tts,
  marks,
  translate,
  toolCard,
  toolNote,
  workNote,
  foldNote,
  turnChanges,
  maxSpend,
}: {
  session: string;
  sessionMeta?: Session | null;
  settings: Settings;
  managed: boolean;
  readOnly: boolean;
  agentName: string;
  st: MirrorState;
  actions: MirrorActions;
  plan: ReturnType<typeof usePlanActions>;
  openForkAt: (turn: Group) => void;
  canForkAt: boolean;
  tts: ReturnType<typeof useMirrorTts>;
  marks: ReturnType<typeof useMarksController>;
  translate: ReturnType<typeof useTranslate>;
  toolCard?: TranscriptCaps["toolCard"];
  toolNote?: TranscriptCaps["toolNote"];
  workNote?: TranscriptCaps["workNote"];
  foldNote?: TranscriptCaps["foldNote"];
  turnChanges?: TranscriptCaps["turnChanges"];
  maxSpend: number;
}) {
  const { setLightbox, rejectedPlansRef, rejectedGen } = st;
  const { takeQueued, steerQueuedReport, requeueDeclinedReport, resendPrompt, resendBlocked } = actions;
  const { openFile, openDiff, openPlan, sendPlanComments, planSendBlocked } = plan;
  const thinkingOpen = expandThinking(settings, sessionMeta?.kind);
  // Everything the transcript CALLS. These close over this render's state, so they cannot be
  // memoized — but a block only ever invokes them from a click, so they are routed through a ref
  // and `caps` below keeps its identity without any block ever holding a stale handler.
  const actsRef = useRef<TranscriptCaps>(null as unknown as TranscriptCaps);
  actsRef.current = {
    agentName,
    loadPastedImage: (name) =>
      raw(`api/sessions/${q(session)}/pasted/${encodeURIComponent(name)}`).then((r) => (r.ok ? r.blob() : null)),
    fileURL: downloadURL,
    // 512 is twice the card's 240 px cap, so it still looks right on a HiDPI screen.
    thumbURL: (p: string) => downloadURL(p, 512),
    // Read at the click, so the step follows the window as it is when somebody enlarges.
    previewURL: (p: string) => displayURL(p, previewEdge()),
    openFile,
    openImage: (url, path) => setLightbox({ src: url, path }),
    openDiff,
    openPlan,
    sendPlanComments: (plan: string) => void sendPlanComments(plan),
    planSendRejects: (plan: string) => sendRejects(st.pendingPlan, plan),
    forkAt: openForkAt,
    // The card of the agent whose login failed: the session's own kind, not Claude by default.
    onReauth: () => useSettingsUI.getState().openSettings("credentials", { target: sessionMeta?.kind || undefined }),
    isRejectedPlan: (p: string) => rejectedPlansRef.current.has(p.trim()),
    queue: {
      restore: (id) => void takeQueued(id, true),
      remove: (id) => void takeQueued(id, false),
      steer: (id, turnId) => void steerQueuedReport(id, turnId),
      requeue: (id) => void requeueDeclinedReport(id),
    },
    resendPrompt: (id) => void resendPrompt(id),
  };

  // What this reader may DO with the transcript. The mirror is the session's owner inside
  // its own Workspace, so it supplies every capability — the shared-session view supplies
  // almost none and the same blocks quietly drop those affordances (transcript/capabilities.ts).
  //
  // Memoized because every turn holds this object: a fresh one per render would re-render the
  // whole conversation on every keystroke in the composer, whatever TranscriptTurn does. So what
  // a block READS while rendering is a dependency here, and what it CALLS goes through actsRef.
  const metaRepo = ticketRepoOf(sessionMeta);
  const canSteerQueue = !resendBlocked && st.status === "working";
  const canRemoveQueue = managed && (!readOnly || agentOf(sessionMeta?.kind).caps.canRemoveStoppedQueue);
  const caps: TranscriptCaps = useMemo(
    (): TranscriptCaps => ({
      agentName,
      repo: metaRepo,
      workItemRefs: true,
      sessionRefs: true,
      previewLinks: true,
      loadPastedImage: (name) => actsRef.current.loadPastedImage!(name),
      fileURL: (p) => actsRef.current.fileURL!(p),
      thumbURL: (p) => actsRef.current.thumbURL!(p),
      previewURL: (p) => actsRef.current.previewURL!(p),
      openFile: (p, line, column) => actsRef.current.openFile!(p, line, column),
      openImage: (url, path) => actsRef.current.openImage!(url, path),
      openDiff: (p) => actsRef.current.openDiff!(p),
      openPlan: (plan) => actsRef.current.openPlan!(plan),
      session,
      sendPlanComments: (plan) => actsRef.current.sendPlanComments!(plan),
      planSendRejects: (plan) => actsRef.current.planSendRejects!(plan),
      planSendDisabled: planSendBlocked,
      // Presence is what decides whether the affordance renders at all, so it stays reactive;
      // only the call behind it is routed.
      forkAt: canForkAt ? (turn) => actsRef.current.forkAt!(turn) : undefined,
      onReauth: () => actsRef.current.onReauth!(),
      // Lets an auth error block see that the login was renewed after the turn it killed, so it
      // reports that instead of asking for a re-authentication that has already happened. Polled
      // with the rest of the meta, so the card flips on its own once the user comes back from
      // Settings > Agents — no reload, and it survives one (docs/log/47 §4-11).
      authOkAt: sessionMeta?.authOkAt,
      tts: tts.wiring,
      expandThinking: thinkingOpen,
      // Read while a turn renders, so its backing set cannot change silently: every write goes
      // through markRejected, which bumps rejectedGen below.
      isRejectedPlan: (p) => actsRef.current.isRejectedPlan!(p),
      maxSpend,
      marks,
      // Read while a turn renders (which button, whose translation), so the wiring is a
      // dependency: it only changes identity on a press or the one fetch per open, which is
      // also the only time the conversation has to repaint for it.
      translate,
      // Read while a turn renders; the host hands a new one exactly when what it draws changed.
      toolCard,
      // Likewise: a new one exactly when a run lands or a call it could belong to does.
      toolNote,
      workNote,
      foldNote,
      // Likewise: a new one only when a turn's comparison lands.
      turnChanges,
      // Only the owner of a Managed session can edit its queue; a Terminal (CLI) session's
      // queue lives in the CLI (ADR 0105 decision 6).
      queue:
        canRemoveQueue
          ? {
              restore: readOnly ? undefined : (id) => actsRef.current.queue!.restore!(id),
              remove: (id) => actsRef.current.queue!.remove(id),
              requeue: readOnly ? undefined : (id) => actsRef.current.queue!.requeue!(id),
              steer: !readOnly && canSteerQueue
                ? (id, turnId) => actsRef.current.queue!.steer!(id, turnId)
                : undefined,
            }
          : undefined,
      resendPrompt: readOnly ? undefined : (id) => actsRef.current.resendPrompt!(id),
      resendBlocked,
    }),
    [
      rejectedGen,
      st.pendingPlan, // read through planSendRejects while a turn renders
      agentName,
      metaRepo,
      sessionMeta?.authOkAt,
      session,
      planSendBlocked,
      canForkAt,
      tts.wiring,
      thinkingOpen,
      maxSpend,
      marks,
      translate,
      toolCard,
      toolNote,
      workNote,
      foldNote,
      turnChanges,
      canRemoveQueue,
      readOnly,
      resendBlocked,
      canSteerQueue,
    ],
  );
  return caps;
}
