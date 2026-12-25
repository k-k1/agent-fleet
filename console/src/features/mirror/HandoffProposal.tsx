// A session can propose one or more successors' first prompts through the deliberately
// narrow session-side MCP — a single turn may fan a task out into several parallel
// follow-ups. The proposal is editable, but only the user can open the normal launch
// dialog (and therefore select agent/model and create a session).
//
// Each card renders at the point in the conversation where it was proposed (see
// handoffPlacement), NOT as the scroller's last child: a durable card pinned to the
// bottom owns the mirror's landing position forever, and every message sent afterwards
// looks lost behind it (observed in a real incident). That is why the fetch lives in a hook the
// mirror owns — it needs created_at to place each card.
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { api, apiJSON, errText } from "../../core/api/client.ts";
import { Icon } from "../../ui/Icon.tsx";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { useInterval } from "../../lib/useInterval.ts";
import { SESSION_TITLE_MAX, clampSessionTitle } from "../../lib/sessionTitle.ts";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useLaunchSeed, useLaunchTarget, useReposStore } from "../repos/store.ts";
import { handoffLaunchTarget } from "./handoffLaunch.ts";
import { openSpaceLaunch, settleSpace } from "./spaceLaunch.ts";
import { HandoffOfferModal } from "../sharing/HandoffOfferModal.tsx";
import { offerForSession, recipientLabel, useHandoffStore } from "../sharing/handoffStore.ts";
import type { Session } from "../../types/session.ts";

export interface Proposal {
  id: string;
  prompt: string;
  title?: string;
  created_at: number;
  /** Set once a session was really created from this proposal. The proposal is kept
   *  (re-reading a handoff is useful, and discarding it is the user's call), so this
   *  only drives the "launched" badge. */
  launched_at?: number;
}

/** Poll this session's outstanding proposals (oldest first). Separate from the cards so
 *  the mirror can place each one chronologically. Clears on session change — a pane
 *  swaps sessions without remounting the mirror, so stale proposals would otherwise show
 *  for a tick. */
export function useHandoffProposals(session: string): [Proposal[], (ps: Proposal[]) => void] {
  const [proposals, setProposals] = useState<Proposal[]>([]);
  // gen changes with every session swap and on unmount (a swap A -> B -> A is not the same
  // episode as the first A); a read lands only if it started after the last one that did, so a
  // slow initial read cannot overwrite a later poll while answers slower than the period still show.
  const gen = useRef(0);
  const seq = useRef(0);
  const applied = useRef(0);
  const load = async (name: string) => {
    const g = gen.current;
    const n = ++seq.current;
    try {
      const d = await api(`api/sessions/${encodeURIComponent(name)}/handoff-proposal`);
      if (d?.error || g !== gen.current || n < applied.current) return;
      applied.current = n;
      setProposals(Array.isArray(d?.proposals) ? (d.proposals as Proposal[]) : []);
    } catch {
      /* transient polling failure: keep the last visible proposals */
    }
  };
  useEffect(() => {
    gen.current++;
    setProposals([]);
    void load(session);
    return () => {
      gen.current++;
    };
  }, [session]);
  useInterval(() => void load(session), 3000);
  return [proposals, setProposals];
}

/** markHandoffLaunched badges the proposal identified by id once a session really
 *  started from it. Called from the launch dialog's success path — a cancelled dialog
 *  must not badge. */
export async function markHandoffLaunched(session: string, id: string): Promise<void> {
  await apiJSON(`api/sessions/${encodeURIComponent(session)}/handoff-proposal`, "POST", { id, launched: true }).catch(
    () => undefined, // best-effort badge: never let it break the launch it follows
  );
}

/** The card's chrome, without any of the owner's controls: the same box, heading and
 *  "launched" badge for whoever is reading. The shared view (a recipient who can neither
 *  edit nor launch) renders it with only the read-only body — see docs/log/59 §3, "do not
 *  render controls for a capability the reader does not have". */
export function HandoffCard({ intro, launched, children }: { intro: string; launched?: boolean; children: ReactNode }) {
  const tr = useT();
  return (
    <section className="mirror-handoff" aria-label={tr("mirror.handoff_title")}>
      <header className="mirror-handoff-head">
        <span>
          <Icon name="git-branch" /> {tr("mirror.handoff_title")}
        </span>
        {launched ? <span className="mirror-handoff-done">{tr("mirror.handoff_launched")}</span> : null}
      </header>
      <p className="muted">{intro}</p>
      {children}
    </section>
  );
}

/** Title + prompt as read (the owner sees exactly this while not editing). */
export function HandoffBody({ title, prompt }: { title?: string; prompt: string }) {
  const tr = useT();
  return (
    <>
      <strong className="mirror-handoff-session-title">{title || tr("mirror.handoff_title_auto")}</strong>
      <pre className="mirror-handoff-prompt">{prompt}</pre>
    </>
  );
}

export function HandoffProposal({
  session,
  sessionMeta,
  proposal,
  onChange,
}: {
  session: string;
  sessionMeta?: Session | null;
  proposal: Proposal;
  onChange: (p: Proposal | null) => void;
}) {
  const tr = useT();
  const toast = useToast();
  const askConfirm = useConfirm();
  // The withdraw dialog outlives this card: if the proposal or session changes, or the card
  // goes away, while it is open, the answer no longer applies to what is on screen.
  const live = useRef({ session, proposalId: proposal.id, mounted: true });
  live.current.session = session;
  live.current.proposalId = proposal.id;
  useEffect(() => {
    live.current.mounted = true;
    return () => {
      live.current.mounted = false;
    };
  }, []);
  const [draft, setDraft] = useState(proposal.prompt);
  // Clamp to the create API's rule as the title enters the edit field: an old proposal
  // (saved before the 80-character check existed) can neither be saved nor launched as-is,
  // so present it in a shape the reader can fix.
  const [title, setTitle] = useState(clampSessionTitle(proposal.title || ""));
  const [editing, setEditing] = useState(false);
  const [busy, setBusy] = useState(false);
  // The source session's own worktree can't offer "new worktree" itself (LaunchModal's
  // allowWorktree=false for a worktree row — spawning a worktree off a worktree is
  // confusing, see RepoRow.tsx). Offer it here explicitly instead: checked, the launch
  // targets the PARENT working copy with a new worktree branched from this session's
  // current branch, so the handoff lands isolated rather than sharing the source's dir.
  const [newWorktree, setNewWorktree] = useState(false);
  const [offerOpen, setOfferOpen] = useState(false);
  const repos = useReposStore((s) => s.repos);
  // A handoff to a member (docs/log/77) is a per-session fact, not a per-proposal one (at
  // most one outstanding offer per session), so the card states the session's current state.
  const offer = useHandoffStore((st) => offerForSession(st.owned, session));
  // The left pane's sharing section polls this, but refresh once on open so the card is not
  // blank in a layout where that section is not rendered.
  useEffect(() => { void useHandoffStore.getState().refresh(); }, [session]);

  // Follow the server copy while not editing (the poll above refreshes it), so an edit
  // made in another tab shows up — but never clobber what the user is typing here.
  useEffect(() => {
    if (editing) return;
    setDraft(proposal.prompt);
    setTitle(clampSessionTitle(proposal.title || ""));
  }, [proposal, editing]);

  const save = async () => {
    if (!draft.trim() || !title.trim() || busy) return;
    setBusy(true);
    const d = await apiJSON(`api/sessions/${encodeURIComponent(session)}/handoff-proposal`, "POST", {
      id: proposal.id,
      prompt: draft,
      title,
    });
    setBusy(false);
    if (d?.error) {
      toast(tr("mirror.handoff_save_failed", { msg: errText(d.error) }));
      return;
    }
    onChange(d.proposal as Proposal);
    setEditing(false);
  };
  const discard = async () => {
    if (busy) return;
    setBusy(true);
    const d = await apiJSON(
      `api/sessions/${encodeURIComponent(session)}/handoff-proposal?id=${encodeURIComponent(proposal.id)}`,
      "DELETE",
    );
    setBusy(false);
    if (d?.error) {
      toast(tr("mirror.handoff_discard_failed", { msg: errText(d.error) }));
      return;
    }
    onChange(null);
  };
  const launch = async () => {
    // The target is settled BEFORE a pending offer is withdrawn: a launch that cannot start (the
    // working folder is unknown, the space is gone) must not first take the offer away from its
    // recipient. The target working copy is carried WHOLE (handoffLaunch.ts): the dialog reads
    // `vcs` and `unborn` off it to decide whether a worktree may be offered at all.
    const target = handoffLaunchTarget(sessionMeta, repos, newWorktree);
    if ("error" in target) {
      toast(tr(target.error === "no_parent" ? "mirror.handoff_no_parent" : "mirror.handoff_no_dir"), { kind: "error" });
      return;
    }
    // The card (session and proposal) the press belongs to, and whether it is still on screen.
    const asked = { session, proposalId: proposal.id };
    const same = () => {
      const now = live.current;
      return now.mounted && now.session === asked.session && now.proposalId === asked.proposalId;
    };
    // The card is held (busy) while the list is read: sharing it, discarding it or pressing launch
    // again meanwhile would change what this press decides on, and `offer` below stays the one
    // seen at the press, so the conditional withdraw is what settles a recipient who accepted.
    const spaceOk = async () => {
      if (!("space" in target)) return true;
      setBusy(true);
      try {
        return await settleSpace(target.space, same, toast);
      } finally {
        setBusy(false);
      }
    };
    if (!(await spaceOk())) return;
    // Launching while an offer is still pending would run the same work twice. Withdraw
    // conditionally *before* launching and abandon the launch if that race is lost (the
    // recipient already accepted) — ADR 0057 decision 6.
    if (offer?.status === "pending") {
      const ok = await askConfirm({
        title: tr("handoff.withdraw_confirm_title"),
        body: tr("handoff.withdraw_confirm_body", { who: recipientLabel(offer) }),
        confirmLabel: tr("handoff.withdraw_confirm_action"),
        danger: true,
      });
      if (!ok || !same()) return;
      // The question waited for the member: the space may have been removed meanwhile, and the
      // offer must not be withdrawn for a launch that can no longer start.
      if (!(await spaceOk())) return;
      const d = await apiJSON(`api/session-handoff-offers/${encodeURIComponent(offer.id)}`, "DELETE");
      void useHandoffStore.getState().refresh();
      if (d?.error) {
        // A take holds it: say whether the recipient is still starting it or their launch's
        // result is being confirmed, so the sender knows waiting is the way on.
        const take = d.error.code === "handoff_being_taken" ? d.error.takeState : "";
        toast(
          take === "confirming" || take === "unknown"
            ? tr("handoff.withdraw_confirming", { who: recipientLabel(offer) })
            : take === "starting"
              ? tr("handoff.withdraw_starting", { who: recipientLabel(offer) })
              : tr("handoff.withdraw_lost"),
          { kind: "error" },
        );
        return;
      }
    }
    if ("space" in target) {
      useLaunchSeed.getState().set(proposal.prompt, proposal.title, session, proposal.id);
      openSpaceLaunch(target.space);
      return;
    }
    const repo = target.repo;
    // Carry WHICH session/proposal this is, so the dialog's success path can badge it.
    useLaunchSeed.getState().set(proposal.prompt, proposal.title, session, proposal.id);
    useLaunchTarget.getState().open(repo);
  };
  return (
    <HandoffCard
      launched={!!proposal.launched_at}
      intro={proposal.launched_at ? tr("mirror.handoff_intro_launched") : tr("mirror.handoff_intro")}
    >
      {editing ? (
        <>
          <input {...NO_AUTOFILL}
            className="mirror-handoff-title"
            value={title}
            maxLength={SESSION_TITLE_MAX}
            placeholder={tr("mirror.handoff_title_ph")}
            onChange={(e) => setTitle(e.target.value)}
          />
          <textarea {...NO_AUTOFILL} className="mirror-handoff-edit" value={draft} onChange={(e) => setDraft(e.target.value)} spellCheck={false} />
        </>
      ) : (
        <HandoffBody title={proposal.title} prompt={proposal.prompt} />
      )}
      {sessionMeta?.worktree && (
        <label className="mirror-handoff-newwt">
          <input type="checkbox" checked={newWorktree} onChange={(e) => setNewWorktree(e.target.checked)} />
          {tr("mirror.handoff_new_worktree")}
        </label>
      )}
      <div className="mirror-handoff-actions">
        {editing ? (
          <>
            <button type="button" className="ghost xs" disabled={busy || !draft.trim() || !title.trim()} onClick={() => void save()}>
              {tr("common.save")}
            </button>
            <button
              type="button"
              className="ghost xs"
              disabled={busy}
              onClick={() => {
                setDraft(proposal.prompt);
                setTitle(proposal.title || "");
                setEditing(false);
              }}
            >
              {tr("common.cancel")}
            </button>
          </>
        ) : (
          <button type="button" className="ghost xs" disabled={busy} onClick={() => setEditing(true)}>
            <Icon name="edit" /> {tr("chat.plan.edit")}
          </button>
        )}
        <button type="button" className="ghost xs" disabled={busy} onClick={() => void discard()}>
          <Icon name="trash" /> {tr("mirror.handoff_discard")}
        </button>
        <button type="button" className="ghost xs" disabled={busy} onClick={() => setOfferOpen(true)}>
          <Icon name="broadcast" /> {tr("handoff.offer_action")}
        </button>
        <button type="button" className={proposal.launched_at ? "ghost xs" : "primary xs"} disabled={busy} onClick={() => void launch()}>
          <Icon name="run" /> {proposal.launched_at ? tr("mirror.handoff_launch_again") : tr("mirror.handoff_launch")}
        </button>
      </div>
      {offer && <HandoffOfferStatus offer={offer} />}
      {offerOpen && (
        <HandoffOfferModal
          session={session}
          initialTitle={proposal.title}
          initialPrompt={proposal.prompt}
          onClose={() => setOfferOpen(false)}
        />
      )}
    </HandoffCard>
  );
}

/** Status chip for the handoff. Notifications scroll away, so preventing duplicated work is
 *  this line's job (docs/log/77 §77.10). */
function HandoffOfferStatus({ offer }: { offer: ReturnType<typeof offerForSession> }) {
  const tr = useT();
  if (!offer) return null;
  const key =
    offer.status === "pending"
      ? offer.takeState === "confirming" || offer.takeState === "unknown"
        ? "handoff.state_confirming"
        : offer.takeState === "starting"
          ? "handoff.state_starting"
          : "handoff.state_pending"
      : offer.status === "accepted"
        ? "handoff.state_accepted"
        : offer.status === "declined"
          ? "handoff.state_declined"
          : offer.status === "withdrawn"
            ? "handoff.state_withdrawn"
            : "handoff.state_expired";
  return <p className={"mirror-handoff-offer" + (offer.status === "pending" ? " is-pending" : "")}>{tr(key, { who: recipientLabel(offer) })}</p>;
}
