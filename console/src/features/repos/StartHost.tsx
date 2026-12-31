// StartHost — app-level host for the Start hub (launch flow Ph2). Watches the
// sessions store's startTick (WS bar start button / onboarding) and owns the hand-off
// from the hub to the per-repo start-work dialog (existing copy picked, or a
// clone-and-continue), so both stages share the LaunchModal + useStartWork pair
// the repo rows already use. The launch target lives in a store (useLaunchTarget)
// so the clone-only toast's "start from here" (Ph3) can land here without the hub.
import { useCallback, useEffect, useRef, useState } from "react";
import { agentOf } from "../../agents/registry.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { useRepoRailContext } from "./useRepoRail.ts";
import { useStartWork, type HandoffTake } from "./useStartWork.ts";
import { StartModal } from "./StartModal.tsx";
import { SsmLoginModal } from "../sessions/SsmLoginModal.tsx";
import { openSessionTerminal } from "../sessions/open.ts";
import { ProjectsModal } from "../projects/ProjectsModal.tsx";
import { ProjectChoice } from "../projects/ProjectChoice.tsx";
import { branchItemOf } from "./branchRule.ts";
import { LaunchModal } from "./LaunchModal.tsx";
import { useLaunchTarget, useLaunchSeed, useSpaceHandoff } from "./store.ts";
import { markHandoffLaunched } from "../mirror/HandoffProposal.tsx";
import { launchFromHandoffOffer } from "../sharing/acceptHandoff.ts";
import { useToast } from "../../ui/ToastProvider.tsx";
import { holdScope, identityScope, useScopeSwitches, useTenantStore } from "../../core/store/tenant.ts";
import { recordWorkItemLaunch } from "../workitems/launch.ts";
import { workItemLaunchBranch } from "../workitems/read.ts";
import { isForgeProvider } from "../workitems/pageUrl.ts";
import { stashStoredDraft, toastDraftStash } from "../memo/launchStash.ts";
import { draftHasContent, useHubDraft, type HubDraft } from "./hubDraft.ts";

export function StartHost() {
  const startTick = useSessionsStore((s) => s.startTick);
  const [show, setShow] = useState(false);
  // The repo-less (home) start-work dialog, stacked on the hub like a picked repo's.
  const [home, setHome] = useState(false);
  const [projects, setProjects] = useState(false);
  const launch = useLaunchTarget((s) => s.target);
  // Which opening of the repository dialog this render belongs to (see LaunchTargetStore.id).
  const launchId = useLaunchTarget((s) => s.id);
  // The project chosen in that opening of the dialog.
  const [choice, setChoice] = useState({ at: 0, id: "" });
  const chosenProject = choice.at === launchId ? choice.id : "";
  const chooseProject = useCallback((id: string) => setChoice({ at: launchId, id }), [launchId]);
  const launchExisting = useLaunchTarget((s) => s.existingBranch);
  const launchInPlace = useLaunchTarget((s) => s.inPlace);
  const launchKind = useLaunchTarget((s) => s.initialKind);
  const openLaunch = useLaunchTarget((s) => s.open);
  const clearLaunch = useLaunchTarget((s) => s.clear);
  // First-prompt seed (memo send modal -> launch a new session). Read once into the
  // LaunchModal below; cleared when the whole launch stack closes.
  const seedPrompt = useLaunchSeed((s) => s.prompt);
  const seedTitle = useLaunchSeed((s) => s.title);
  const seedAttachments = useLaunchSeed((s) => s.attachments);
  const seedHandoff = useLaunchSeed((s) => s.handoffSession);
  const seedHandoffId = useLaunchSeed((s) => s.handoffId);
  const seedOfferId = useLaunchSeed((s) => s.handoffOfferId);
  // A handoff from a member's space (its own store: nothing that reads the launch seed can take it).
  const spaceHandoff = useSpaceHandoff((s) => s.offerId);
  const spaceHandoffPrompt = useSpaceHandoff((s) => s.prompt);
  const spaceHandoffTitle = useSpaceHandoff((s) => s.title);
  // A launch that came from a work item (docs/log/80). The ledger is written only AFTER the
  // launch succeeded.
  const seedWorkItem = useLaunchSeed((s) => s.workItem);
  const clearSeed = useLaunchSeed((s) => s.clear);
  // A tenant or account switch drops a space handoff at once: it names an offer of the previous
  // scope, and its launch would send that id to the new one. Here, not in the inbox button, so the
  // pop-out shell (which mounts this host without the button) gets it too.
  const scope = useTenantStore(identityScope);
  const scopeRef = useRef(scope);
  useEffect(() => {
    if (scopeRef.current === scope) return;
    scopeRef.current = scope;
    useSpaceHandoff.getState().clear();
  }, [scope]);
  // The hub's one draft (ADR 0142 decision 5). Every opening starts it from the seed, so a memo
  // being sent or restored is the text the hub opens with.
  const draft = useHubDraft();
  // A repository picked in the hub with something in the draft takes the draft into its dialog;
  // with nothing in it, the dialog shows that repository's own stored draft as before.
  const [carry, setCarry] = useState(false);
  // A pick waiting for a memo restore to set the repository's draft aside: the hub takes no other
  // way out meanwhile, or the late save would open that dialog over a launch already under way.
  const [pickPending, setPickPending] = useState(false);
  // A memo whose files did not all come back is not finished by a launch: deleting it would lose
  // the ones that never reached the session.
  // The seed is the one the launch was sent with (taken when it started), never the one a newer
  // opening has put in the store since.
  const finishSeed = (sent: { onLaunched: ((name: string) => void) | null }, name: string, incomplete?: unknown) => {
    if (draft.missing === 0 && !incomplete) sent.onLaunched?.(name);
  };
  // What a launch below writes after its create (the proposal's badge, the work item's ledger row,
  // the seed's onLaunched, which deletes a restored memo) is skipped once its holdScope() check says
  // the member switched tenant or account: the API client would send it to the scope switched to.
  // It is not sent to the launch's own scope either, because after an account switch it cannot be
  // and the seed's callback names no scope. That scope is left as if the launch had not reported:
  // the memo stays queued, the proposal and the item unmarked.

  // The last start request looked at, however it was answered.
  const lastTickRef = useRef(startTick);
  // The opening the hub shows now (the tick of the request that restarted it): a form rendered
  // for an earlier one is stale, and its late success must touch neither the newer opening's
  // draft, screen nor seed. A request the hub did not act on (a handoff dialog kept the screen)
  // is no opening, so it makes nothing stale. `opened` is what a render captures; the ref is
  // what is true now.
  //
  // The space, title and agent the opening was seeded with, and its stage, are taken in the
  // same update as its tick. Read live from the seed, they changed a render before the tick did,
  // and the form mounted once for the new seed under the old opening and again under the new one.
  const [opening, setOpening] = useState({ tick: startTick, formId: 0, space: "", kind: "", title: "", stage: null as "ssm" | "space" | null, scope });
  // The seed this opening took belongs to the scope it was taken in: a tenant or account switch
  // clears the seed without a start request, and the hub must not stay locked to a space of the
  // previous tenant.
  const sameScope = opening.scope === scope;
  const { tick: opened } = opening;
  // A switch away drops the seed for good: switching back must not bring the old place back, so
  // the snapshot is emptied rather than only hidden.
  useEffect(() => {
    setOpening((o) => (o.scope === scope ? o : { ...o, space: "", kind: "", title: "", stage: null, scope }));
  }, [scope]);
  const seedSpace = sameScope ? opening.space : "";
  const openingTitle = sameScope ? opening.title : "";
  const startStage = sameScope ? opening.stage : null;
  const openedRef = useRef(opened);
  // A tenant or account switch makes the hub's work stale the same way: the hub stays open for the
  // new scope, and a late answer from the previous one must not close or empty it.
  const switches = useScopeSwitches((s) => s.n);
  const isCurrent = () => openedRef.current === opened && useScopeSwitches.getState().n === switches;
  // The SSO handshakes of SSM sessions created in the hub. Held here and not in the hub: a
  // space-seeded opening unlocks the hub, which can then be closed with the older create still
  // out, or connected again. `close` is the onClose of the opening the session was created in,
  // which does nothing once a newer one has the hub. Shown only in the scope it was created in: in
  // another one it would poll, and delete on cancel, a session name that means something else there.
  const refreshSessions = useSessionsStore((s) => s.refresh);
  const [ssmLogins, setSsmLogins] = useState<{ run: number; chain: number; name: string; close: () => void }[]>([]);
  // One at a time, in the order the creates answered: the one shown is never replaced mid sign-in,
  // and the next shows when it ends. A chain is one dialog whose contents change, so the next does
  // not jump above a dialog opened over the one before it.
  const chains = useRef(0);
  const login = ssmLogins.find((l) => l.run === switches) ?? null;
  // Dialogs stack in mount order, so a hub opened while a login shows alone would cover it: the
  // hub waits for the chain to end. Not mounted again above it, which would restart its poll.
  const [hubWaitsFor, setHubWaitsFor] = useState<number | null>(null);
  const hubWaits = !!login && hubWaitsFor === login.chain;
  const onSsmStarted = (name: string, close: () => void) => {
    const run = useScopeSwitches.getState().n;
    const fresh = ++chains.current; // used only when this one starts a chain
    setSsmLogins((cur) => {
      const live = cur.filter((l) => l.run === run);
      return [...live, { run, chain: live[0]?.chain ?? fresh, name, close }];
    });
  };
  // Only this one: a cancel answers after its session's delete, when another login can be showing.
  const endLogin = () => {
    setSsmLogins((cur) => cur.filter((l) => l !== login));
    login?.close();
  };
  // The draft as this opening of the hub hands it to its forms. A form keeps the object it was
  // rendered with, so a launch that answers after a newer opening restarted the draft finds the
  // opening it belonged to gone, and leaves what the newer one holds alone.
  const openingDraft: HubDraft = {
    ...draft,
    clearAfterLaunch: () => {
      if (!isCurrent()) return;
      draft.setPrompt("");
      draft.attach.clear();
    },
  };
  // The repository dialog opening that last took the hub's draft. Two dialogs opened one over the
  // other share it, so a launch that answers after a newer dialog took it clears nothing: the text
  // and files there are the newer dialog's. A dialog that carries no draft leaves the owner as it
  // was, and the launch that did carry it still empties what it sent.
  const draftOwner = useRef(0);
  useEffect(() => {
    if (launch && show && carry) draftOwner.current = launchId;
  }, [launch, show, carry, launchId]);
  const dialogDraft: HubDraft = {
    ...openingDraft,
    clearAfterLaunch: () => {
      if (draftOwner.current !== launchId) return;
      openingDraft.clearAfterLaunch?.();
    },
  };
  useEffect(() => {
    if (startTick !== lastTickRef.current) {
      lastTickRef.current = startTick;
      // A handoff from a member's space has a launch of its own, holding the offer. The hub would
      // copy its text into a draft that a repository launch could then send under the same offer
      // (a workspace that finished starting opens the hub by itself), so the dedicated launch
      // keeps the screen and the hub does not open over it.
      if (useSpaceHandoff.getState().offerId) return;
      openedRef.current = startTick;
      const seed = useLaunchSeed.getState();
      const stage = useSessionsStore.getState().startStage;
      // The form starts over for a space-seeded opening and for the one after it. A tick is never
      // reused, so work still out from an earlier form cannot pass for this one's.
      setOpening((o) => ({ tick: startTick, formId: seed.space || o.space ? startTick : o.formId, space: seed.space, kind: seed.spaceKind, title: seed.title, stage, scope }));
      clearLaunch();
      setHome(false);
      setProjects(false);
      setCarry(false);
      draft.reset({ prompt: seed.prompt, attachments: seed.attachments });
      if (!show) setHubWaitsFor(login?.chain ?? null);
      setShow(true);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- draft.reset is a fresh closure each render
  }, [startTick, clearLaunch]);

  const sameLaunch = () => useLaunchTarget.getState().id === launchId;
  const toast = useToast();
  // Hub picks that restore a memo await a draft save before opening (onPickRepo below).
  // picking stops a second click from saving twice; hubGen tells a save that finished
  // after the hub closed not to reopen it.
  const picking = useRef(false);
  const hubGen = useRef(0);
  const ctx = useRepoRailContext(); // connection-gated kinds, like the repo rows
  const startWork = useStartWork({ policyInline: true });
  // Coding agents only (runsInDir) — shell/ssm have their own rows in the hub.
  // Not caps.chat: agy is terminal-only (no chat mirror) but still launches here.
  const agentKinds = ctx.launchKinds.filter((k) => agentOf(k).caps.runsInDir);

  // The per-repo stage STACKS on the hub instead of replacing it: swapping
  // modals in one commit trips useBackClose — the outgoing modal's cleanup
  // history.back() lands AFTER the incoming modal pushed its guard entry and
  // immediately closes it. Stacked, dismissing the top stage (back to the hub / Esc /
  // ✕ / browser back) peels back to the hub; only a successful launch closes
  // the whole stack. Via the clone-toast (hub closed) there is nothing to peel
  // to, so the back-to-hub action is offered only while the hub is open.
  return (
    <>
      {show && !hubWaits && (
        <StartModal
          // A space-seeded opening starts the contents over, also in a hub already open: the form
          // reads its space and title only when it mounts. Never a key on the dialog itself: mounted
          // again it would come up over an SSM login or a dialog stacked on it. A stage starts
          // nothing over: a clone or an SSM connection still running needs its form to finish.
          formId={opening.formId}
          onSsmStarted={onSsmStarted}
          startStage={startStage}
          opening={opened}
          isCurrent={isCurrent}
          kinds={agentKinds}
          access={ctx.access}
          claudeExpired={ctx.claudeExpired}
          settling={ctx.connsSettling}
          draft={openingDraft}
          onLaunchSpace={async (o) => {
            // The seed this launch carries, taken now: a hub opened for another seed while the
            // create is in flight must not have that seed finished by this launch's result.
            const sent = useLaunchSeed.getState();
            const inScope = holdScope();
            // dir "" with a space: the Agent makes ~/spaces/<folder> and starts the session there.
            const r = await startWork({ dir: "", repo: "" }, o);
            if (r.ok && inScope()) {
              // Seeded by a handoff proposal (from a session in a space): badge it as launched now
              // that a session really exists, as the repository dialog's success path does.
              if (sent.handoffSession && sent.handoffId) void markHandoffLaunched(sent.handoffSession, sent.handoffId);
              // A memo that seeded the draft is done with once its text reached a session.
              if (draft.missing === 0 && !r.incomplete) sent.onLaunched?.(r.name || "");
            }
            return r;
          }}
          seedSpace={seedSpace}
          seedKind={seedSpace ? opening.kind : undefined}
          seedTitle={openingTitle}
          onClose={() => {
            // A hub since replaced by a newer opening (this instance's launch finished late) must
            // not close the new one or drop its seed.
            if (!isCurrent()) return;
            hubGen.current++;
            setShow(false);
            clearSeed();
          }}
          pickPending={pickPending}
          onPickHome={() => setHome(true)}
          onPickProjects={() => setProjects(true)}
          onPickRepo={async (r, fromRepoSection) => {
            // A memo being restored (#3289) outranks the picked repo's stored draft: set that
            // draft aside first, and open nothing when it could not be saved.
            const { memoId, prompt, attachments } = useLaunchSeed.getState();
            // Only a repository picked in its own section takes the draft: Other's draft is the
            // home launch's, and a folder cloned or created there must not receive it.
            const take = fromRepoSection && draftHasContent(draft);
            setCarry(take);
            // A dialog that does not take the draft shows the repository's own stored draft and
            // restores nothing, so there is nothing to set aside.
            if (!memoId || !take) return openLaunch(r);
            if (picking.current) return; // one save at a time; a second click would save it twice
            picking.current = true;
            setPickPending(true);
            const gen = hubGen.current;
            const s = await stashStoredDraft(r.name, { body: prompt, attachments }).finally(() => {
              picking.current = false;
              setPickPending(false);
            });
            // An emptied draft is said even when the hub has moved on: a tenant switch clears the
            // seed, which the guard below reads as the hub being done with this pick.
            const emptied = !s.ok && s.reason === "moved" && !!s.cleared;
            if (emptied) toastDraftStash(s, toast);
            // The hub was closed or opened anew (or another memo seeded) while saving: do not
            // reopen anything.
            if (!isCurrent() || gen !== hubGen.current || useLaunchSeed.getState().memoId !== memoId) return;
            if (!emptied) toastDraftStash(s, toast);
            if (s.ok) openLaunch(r);
          }}
        />
      )}
      {/* The SSO handshake, stacked on the hub rather than swapped in: a hub mounted again when the
          login goes would come up over a dialog opened on top of the login meanwhile. */}
      {login && (
        <SsmLoginModal
          key={login.chain}
          name={login.name}
          onReady={(n) => {
            void refreshSessions();
            openSessionTerminal(n);
            endLogin();
          }}
          onCancel={endLogin}
        />
      )}
      {show && projects && (
        <ProjectsModal
          onClose={() => setProjects(false)}
          onLaunched={() => {
            // A hub opened over this one meanwhile: the projects showing now are its own.
            if (openedRef.current !== opened) return;
            setProjects(false);
            if (!isCurrent()) return;
            setShow(false);
            clearSeed();
          }}
        />
      )}
      {show && home && (
        <LaunchModal
          home
          repo=""
          kinds={agentKinds}
          access={ctx.access}
          claudeExpired={ctx.claudeExpired}
          settling={ctx.connsSettling}
          allowWorktree={false}
          shared={openingDraft}
          onClose={() => {
            if (openedRef.current === opened) setHome(false);
          }}
          onBack={() => setHome(false)}
          onLaunch={async (o) => {
            const sent = useLaunchSeed.getState();
            const inScope = holdScope();
            // dir "" = the home directory, no working copy; useStartWork skips the repo-scoped
            // bookkeeping and adds the new session to the active working set.
            const r = await startWork({ dir: "", repo: "" }, o);
            if (r.ok) {
              if (inScope()) finishSeed(sent, r.name || "", r.incomplete);
              // A hub opened over this one, or left to a new scope, is not this launch's to close;
              // onClose still takes this dialog off a hub left to a new scope.
              if (!isCurrent()) return r;
              setHome(false);
              setShow(false); // launched — drop the hub underneath too
              clearSeed();
            }
            return r;
          }}
        />
      )}
      {/* A handoff from another member's space: no repository to open it in, so the launch is a
          dialog of its own that starts in a new space of the recipient's (never home). The offer
          is taken around the launch exactly as for a repository. It stays mounted when another dialog
          opens over it (a clone toast's repository dialog): unmounting would drop what the member
          has typed into it. */}
      {spaceHandoff && (
        <LaunchModal
          newSpace
          repo=""
          kinds={agentKinds}
          access={ctx.access}
          claudeExpired={ctx.claudeExpired}
          settling={ctx.connsSettling}
          allowWorktree={false}
          initialPrompt={spaceHandoffPrompt || undefined}
          initialTitle={spaceHandoffTitle || undefined}
          onClose={() => useSpaceHandoff.getState().clear()}
          onLaunch={async (o) => {
            // seedless: another launch's seed (a memo or inbox request the hub holds, a work item, a
            // proposal's lineage) must not decide this create's route or body.
            const run = (take?: HandoffTake) => startWork({ dir: "", repo: "", seedless: true }, o, take);
            const r = await launchFromHandoffOffer(spaceHandoff, run, toast);
            if (r.ok) useSpaceHandoff.getState().clear();
            return r;
          }}
        />
      )}
      {launch && (
        <LaunchModal
          repo={launch.name}
          openingId={launchId}
          branch={launch.branch}
          path={launch.path}
          kinds={agentKinds}
          access={ctx.access}
          claudeExpired={ctx.claudeExpired}
          settling={ctx.connsSettling}
          // Stacked over a space handoff's dialog: while the create is out, Escape and back must
          // not fall to it, or its close drops what was typed there.
          holdKeys={!!spaceHandoff}
          allowWorktree={!launch.worktree && launch.vcs !== "svn" && !launch.unborn}
          isSvn={launch.vcs === "svn"}
          isUnborn={!!launch.unborn}
          // From the hub the seed is already in the hub's draft (and may have been edited or
          // emptied there), so only a launch opened without the hub reads it.
          shared={show && carry ? dialogDraft : undefined}
          initialPrompt={!show && seedPrompt ? seedPrompt : undefined}
          initialAttachments={!show && seedAttachments.length ? seedAttachments : undefined}
          initialTitle={seedTitle || undefined}
          // Only for a proposal of the member's own session, and only when this dialog holds it.
          notice={
            seedHandoff && seedHandoffId && (!show || carry) ? (
              <ProjectChoice key={launchId} repo={launch} value={chosenProject} onChange={chooseProject} />
            ) : undefined
          }
          initialNewBranch={seedWorkItem?.branch || undefined}
          // A launch with a base of its own (a review of another repository's branch) keeps it and
          // its name: the resolver answers with the base new work starts from.
          workItem={seedWorkItem && !launchExisting && !seedWorkItem.base ? branchItemOf(seedWorkItem) : undefined}
          initialBase={seedWorkItem?.base || undefined}
          initialWorktree={launchInPlace ? false : undefined}
          initialExistingBranch={launchExisting || undefined}
          initialKind={launchKind || undefined}
          // Closed over the hub, it goes back to the hub like Back: the seed stays with the hub's
          // draft, so a launch from there still finishes the memo it holds.
          onClose={() => {
            if (openedRef.current !== opened || !sameLaunch()) return;
            clearLaunch();
            if (!show) clearSeed();
          }}
          onBack={show ? clearLaunch : undefined}
          onLaunch={async (o) => {
            const sent = useLaunchSeed.getState();
            const inScope = holdScope();
            // Over the hub without its draft, the seed (a memo) never reached this session.
            // A forge review's branch, or the head it starts a new one at, is taken from origin, which
            // the working copy was matched by. Anything else picked in the dialog is looked up as usual.
            const reviewAt = o.useExisting ? launchExisting : seedWorkItem?.base;
            const fromOrigin = !!seedWorkItem && isForgeProvider(seedWorkItem.provider) && !!reviewAt && o.base === reviewAt;
            const project = chosenProject && sent.handoffId && !seedOfferId && (!show || carry) ? { id: chosenProject, folder: launch.name } : undefined;
            const run = (take?: HandoffTake) => startWork({ dir: launch.path || "", repo: launch.name, seedless: show && !carry, project }, { ...o, fromOrigin }, take);
            // A handoff received from another member (docs/log/77) is taken BEFORE the session
            // is created and given back if the launch fails, so a just-withdrawn offer is never
            // launched (#2020).
            const r = seedOfferId ? await launchFromHandoffOffer(seedOfferId, run, toast) : await run();
            if (r.ok) {
              if (inScope()) {
                // Seeded by a handoff proposal: badge it as launched now that a session
                // really exists. The proposal itself stays — discarding is the user's call.
                if (seedHandoff && seedHandoffId) void markHandoffLaunched(seedHandoff, seedHandoffId);
                // The work-item ledger (docs/log/80 §80.8). Same reason: this is the only point
                // where a session is known to exist, so it is where the next person can be shown
                // that the item has been started.
                if (seedWorkItem && r.name) {
                  void recordWorkItemLaunch(seedWorkItem, r.name, launch.name, workItemLaunchBranch(o, launch.branch || ""));
                }
                // Over the hub the memo is finished only by a launch that took the hub's draft (the
                // seed is in it); without the hub the dialog was seeded directly, as before.
                if (!show) { if (!r.incomplete) sent.onLaunched?.(r.name || ""); }
                else if (carry) finishSeed(sent, r.name || "", r.incomplete);
              }
              // A newer hub keeps its screen and seed; so does another repository dialog opened
              // over this one while it was out, and the hub under this one after a scope switch.
              if (openedRef.current !== opened || !sameLaunch()) return r;
              if (show && !isCurrent()) return r;
              setShow(false); // launched — drop the hub underneath too
              clearSeed();
            }
            return r;
          }}
        />
      )}
    </>
  );
}
