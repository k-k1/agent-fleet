import type { ReactNode } from "react";
import type { Session } from "../../../types/session.ts";
import { ticketRepoOf } from "./useTranscriptCaps.ts";
import { agentOf } from "../../../agents/registry.ts";
import { toastSendFailure } from "../../../lib/authExpiredToast.tsx";
import type { useToast } from "../../../ui/ToastProvider.tsx";
import { CarriedBlock } from "../CarriedBlock.tsx";
import { answersByRespond } from "../questionKeys.ts";
import { stopRowVisible } from "../stopQueue.ts";
import type { useTranslate } from "../useTranslate.ts";
import { terminalScreenUp } from "../terminalScreen.ts";
import { ApprovalCard, LiveReplyCard, PlanPendingCard, PermissionCard, QuestionCard, TypingRow } from "./pendingCards.tsx";
import type { MirrorActions } from "./useMirrorActions.ts";
import type { MirrorState } from "./useMirrorState.ts";
import type { usePlanActions } from "./usePlanActions.ts";

// Disables every control inside while a terminal screen is up. Always mounted, so a card keeps
// its state, and laid out as if it were not there (pending.css). No <legend> in it: a fieldset
// does not disable what its legend holds.
function Held({ on, children }: { on: boolean; children: ReactNode }) {
  return <fieldset className="mirror-held" disabled={on}>{children}</fieldset>;
}

/**
 * MirrorPendingCards draws what waits on the member below the transcript, inside the scroll
 * box: the carried interaction, the pending plan / approval / permission / question card, the
 * reply being written and the typing row with its stop button.
 *
 * While a screen of the CLI's own is on the pane (terminalScreen.ts) the cards and the stop
 * button stay drawn but send nothing: their keys would answer that screen.
 */
export function MirrorPendingCards({
  session,
  sessionMeta,
  managed,
  agentName,
  toast,
  translate,
  st,
  actions,
  plan,
  questionInline,
  onOpenTerminal,
}: {
  session: string;
  sessionMeta?: Session | null;
  managed: boolean;
  agentName: string;
  toast: ReturnType<typeof useToast>;
  translate: ReturnType<typeof useTranslate>;
  st: MirrorState;
  actions: MirrorActions;
  plan: ReturnType<typeof usePlanActions>;
  // The question's own transcript part was hidden in favour of this card, so the prose before
  // it is already drawn inline: drop pendingText rather than print it twice.
  questionInline?: boolean;
  onOpenTerminal: () => void;
}) {
  const {
    turnBusy, queuedCount, pending, liveMode, liveText, pendingPlan, pendingPerm, pendingApproval,
    carried, setCarried, sending, alive,
  } = st;
  const pendingText = questionInline ? "" : st.pendingText;
  const { sendKeys, sendSeq, sendInterrupt, cancelQuestion, sendApproval, sendRespond } = actions;
  const { openPlan, decidePlan, openFile, planSendBlocked, sendPlanComments, reviewPlanElsewhere, reviewCarriedPlan, reviewPlanAgain, reviewCarriedPlanAgain, rereview, reviewAuto, rereviewing } = plan;
  const byId = answersByRespond(managed, pending);
  // A kind answered only by id (opencode) gets no Cancel on a card without one: the Terminal Cancel
  // is an Escape, a key into a modal whose keys are unmeasured (registry questionByIdOnly).
  const keysAllowed = !agentOf(sessionMeta?.kind).caps.questionByIdOnly;
  const metaRepo = ticketRepoOf(sessionMeta);
  const screenUp = alive && terminalScreenUp(st.termState);
  return (
    <>
      <Held on={screenUp}>
        {carried && (
          // Carried interaction (docs/log/75). Unlike the pending card this sends no keys at
          // all: there is no modal left to aim at, and the Agent delivers the answer as prose
          // after resuming.
          <CarriedBlock
            carried={carried}
            session={session}
            agentName={agentName}
            repo={metaRepo}
            onOpenFile={openFile}
            onOpenPlan={openPlan}
            onReviewPlan={reviewCarriedPlan}
            onReviewPlanAgain={reviewCarriedPlanAgain}
            reviewAgainName={rereview?.label}
            busy={rereviewing}
            onError={(m, code) => toastSendFailure(toast, { message: m, code }, m, sessionMeta?.kind)}
            onDone={() => setCarried(null)}
            translate={translate}
            sessionAlive={alive}
          />
        )}
        {pendingPlan && (
          <PlanPendingCard
            agentName={agentName}
            plan={pendingPlan}
            session={session}
            sending={sending || rereviewing}
            sendDisabled={planSendBlocked}
            onOpen={() => openPlan(pendingPlan)}
            onSendComments={() => void sendPlanComments(pendingPlan)}
            // Both go through /plan-respond, which names the presentation they decide
            // (usePlanActions.decidePlan): Enter takes the default (approving) row, and reject is
            // Escape, never a row picked by position (planDecision.ts).
            onApprove={() => void decidePlan(pendingPlan, "approve")}
            onReject={() => void decidePlan(pendingPlan, "reject")}
            onReview={() => void reviewPlanElsewhere(pendingPlan)}
            onReviewAgain={() => void reviewPlanAgain(pendingPlan)}
            reviewAgainName={rereview?.label}
            reviewAuto={reviewAuto ?? undefined}
          />
        )}
        {pendingApproval && !pending && !pendingPlan && (
          <ApprovalCard
            agentName={agentName}
            approval={pendingApproval}
            sending={sending}
            onAllow={() => void sendApproval(pendingApproval.id, true)}
            onDeny={() => void sendApproval(pendingApproval.id, false)}
          />
        )}
      </Held>
      {/* Outside Held: its only button opens the terminal, where the screen is answered. */}
      {!managed && pendingPerm && !pendingApproval && !pending && !pendingPlan && (
        <PermissionCard agentName={agentName} message={pendingPerm} onOpenTerminal={onOpenTerminal} />
      )}
      <Held on={screenUp}>
        {pending && pending.length > 0 && (
          <QuestionCard
            agentName={agentName}
            session={session}
            questions={pending}
            pendingText={pendingText}
            repo={metaRepo}
            sending={sending}
            answerMode={sessionMeta?.kind === "claude" ? "claude" : "menu"}
            menuKeys={keysAllowed}
            multiPage={sessionMeta?.kind === "codex"}
            writeIn={sessionMeta?.kind === "agy"}
            onOpenFile={openFile}
            onSubmitKeys={sendKeys}
            onSubmitSeq={sendSeq}
            onRespond={
              // A managed session is pinned to the semantic route whether or not an id is
              // present: falling back to keys/seq would drive a tmux pane that does not
              // exist. A question missing its id (a transitional or resyncing case up to P2)
              // is rejected server-side with bad_interaction, and sendRespond toasts that.
              // A Terminal (CLI) question with an id (opencode 2 on the shared serve) takes the
              // same route; the Agent answers through the form API and the TUI follows.
              byId ? (answers) => sendRespond(pending[0]?.id || "", answers) : undefined
            }
            // By id: decline the question through /respond, which every driver answers with the
            // runtime's own rejection (codex alone turns it into a stop, ADR 0105 decision 7). A
            // stop here would be a second stop inside an episode and discard the queue. Terminal
            // (CLI) without an id: the card's Cancel is the Esc, and none where keys are not allowed.
            onCancel={
              byId
                ? () => void cancelQuestion(pending[0]?.id || "")
                : keysAllowed
                  ? () => void sendInterrupt()
                  : undefined
            }
            translate={translate}
          />
        )}
      </Held>
      {liveText && !pending && !pendingPlan && !pendingPerm && !pendingApproval && (
        // Above the typing row: that row keeps the stop button and says the turn is still
        // running; this is what the turn has written so far. Not gated on busy: the text is
        // held past the turn's end until its transcript row lands (liveHold.ts), and a turn
        // that used tools is not busy by then.
        <LiveReplyCard
          agentName={agentName}
          text={liveText}
          repo={metaRepo}
          onOpenFile={openFile}
          mode={liveMode === "typewriter" ? "typewriter" : "lines"}
        />
      )}
      <Held on={screenUp}>
        {stopRowVisible({ managed, busy: turnBusy, queued: queuedCount > 0, question: !!pending, approval: !!pendingApproval }) && (
          <TypingRow
            session={session}
            agentName={agentName}
            typing={turnBusy && !pending}
            managed={managed}
            queuedCount={queuedCount}
            onStop={() => void sendInterrupt()}
            onDiscard={() => void sendInterrupt(true)}
          />
        )}
      </Held>
    </>
  );
}
