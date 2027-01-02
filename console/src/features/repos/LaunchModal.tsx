// LaunchModal (start work) — the repo row's primary launch action: agent + model
// (kinds with caps.model) + optional first prompt (typed or from a template), and WHERE —
// a new isolated worktree (default; unnamed = a server-minted provisional branch
// temp/<slug> in a wip-<slug> folder) or in-place on the current checkout.
// Port of the old components/LaunchModal.
//
// Layout (ADR 0142 decision 7): what -> where -> details, rather than 11 fields of equal rank —
//   1. what to do (the first prompt and its attachments), always visible;
//   2. where (worktree / base / branch / working directory) and 3. details (agent, model,
//      execution method, effort, start mode, permissions, session name) as "one summary line +
//      expand". The home variant keeps the same order with a fixed note for the place.
// repoLast remembers the defaults per repository and they are right most of the time, so for
// the folded tiers being able to CHECK them is enough. The summary must always show the
// values the launch will actually use, so nothing is ever launched from a setting the fold
// hid.
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import type { KeyboardEvent, ClipboardEvent, DragEvent, MutableRefObject, ReactNode } from "react";
import { Modal } from "../../ui/Modal.tsx";
import { Button } from "../../ui/Button.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { FieldLabel } from "../../ui/FieldLabel.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { Trans } from "../../lib/i18n/Trans.tsx";
import { MEMBER_DEFAULT_AGENTS, agentOf, nonPlanModeLabel } from "../../agents/registry.ts";
import { useKindCatalogVersion } from "../../agents/kindCatalog.ts";
import { defaultRouteUsable, emptyRouteOk, exhaustedRoutes, routeUsable, unaffordableMin, usedUpKinds, type LiveKinds, type ProvidedRouteAccess } from "../../agents/launchAccess.ts";
import { bedrockConnection, bedrockModelOk, regionOk, rememberBedrockModel, rememberedBedrockModel, routeModelFilter, useModelRouteProfiles } from "./bedrockProfiles.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { useSettingsUI } from "../settings/store.ts";
import { OwnSettingsLine } from "../settings/credentials/MemberLines.tsx";
import { UsedUpKindHints } from "./UsedUpKindHints.tsx";
import { policyRefusalKey, type PolicyRefusal } from "./launchPolicy.ts";
import { kindDisplayName } from "../../lib/sessionkind.ts";
import { readRepoLast, resolveEffortChoice, resolveEffortOverride, resolveModel, resolveStartMode, resolveSubdir } from "../../lib/repoLast.ts";
import { DEFAULT_MODEL, agentLaunchDefault, useSettings, useUIPrefsLoading } from "../../lib/settings.ts";
import { refreshUIPrefsChecked } from "../../lib/settings/sync.ts";
import { useEffectiveDefaults, useUIStateStore } from "../../core/store/uiState.ts";
import { defaultKind, ownLaunch, ownLaunchProblem, tenantBudget, tenantDriver, tenantModel, tenantModelLayers, tenantSkipPerm } from "./tenantLaunchDefaults.ts";
import { usd } from "../settings/tenant/providedRoutes.ts";
import { fmtDateTime } from "../../lib/intl.ts";
import { parseCap } from "../sessions/spendBudget.ts";
import { requiresConcreteModel, useAutoConcreteModel, useModelCatalogSettled, useRouteModelOptions } from "../../lib/agentModels.ts";
import { EffortPicker } from "../../ui/ModelPicker.tsx";
import { RunModelRow, RunWithStrip, isTierAlias, shortModelLabel } from "./RunWithStrip.tsx";
import { rememberRecentModel } from "../../lib/recentModels.ts";
import { CopilotFreePlanHint } from "./CopilotFreePlanHint.tsx";
import { readLaunchOpen, writeLaunchOpen } from "./launchPrefs.ts";
import type { LaunchSectionKey } from "./launchPrefs.ts";
import { claimLaunchDraft, launchAttachKey, launchDraftStillClaimed, useLaunchPrompt } from "./launchDraft.ts";
import { makeAttachment, useAttachDraft } from "../../lib/attachDraft.ts";
import { AttachChips } from "../mirror/parts/AttachChips.tsx";
import { ImageLightbox } from "../viewer/ImageLightbox.tsx";
import { useBackClose } from "../../lib/backClose.ts";
import { repoPromptTemplates, repoSkills } from "./api.ts";
import type { PromptTemplateGroup } from "./api.ts";
import { api, getTenant } from "../../core/api/client.ts";
import { BranchList } from "./BranchList.tsx";
import { SubdirPicker } from "./SubdirPicker.tsx";
import type { Branch, ListedBranch } from "./BranchList.tsx";
import { sanitizeSeg } from "./reponame.ts";
import { SESSION_TITLE_MAX, clampSessionTitle } from "../../lib/sessionTitle.ts";
import { coarsePointer } from "../../lib/device.ts";
import { useLaunchBranchName } from "./useLaunchBranchName.ts";
import { GitflowInitModal } from "./GitflowInitModal.tsx";
import { useSkillPicker } from "../mirror/parts/useSkillPicker.ts";
import { SkillButton, SkillList } from "../mirror/parts/SkillList.tsx";
import { PromptTemplateButton, PromptTemplatePopover } from "./PromptTemplatePicker.tsx";
import { bitbucketPending, warningText } from "./branchRule.ts";
import type { BranchItem } from "./branchRule.ts";
import { ClaudeExpiredHint, claudeExpiredShows } from "./ClaudeExpiredHint.tsx";
import { CodexSavedDefaultHint } from "./CodexSavedDefaultHint.tsx";
import { fetchMemoAttachments, stashLaunchDraft } from "../memo/launchStash.ts";
import type { MemoAttachment } from "../../types/memo.ts";
import type { SharedDraft } from "./hubDraft.ts";
import { SpacePlacePicker } from "../spaces/SpacePlacePicker.tsx";
import { useSpaceGone } from "../spaces/useSpaceGone.ts";
import { runningInSpace } from "../spaces/running.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { displayName } from "../../lib/sessionview.ts";

// spacex.NameMaxRunes on the Agent, which refuses a longer name (bad_space). maxLength counts
// UTF-16 units, never fewer than the runes, so a name it lets through is never refused.
const SPACE_NAME_MAX = 100;

// LaunchOpts: agent + optional first prompt, plus WHERE to run. For a worktree,
// base is the start point and newBranch the branch to create ("" => the server
// mints a provisional temp/<slug> the user renames later).
export interface LaunchOpts {
  kind: string;
  // driver (docs/log/27 P2/P3): "managed" (shared runtime, paneless; the default for kinds
  // that support it) | "" (tui, the older path). Always "" for a kind with no managedDriver.
  driver: string;
  model: string;
  effort: string;
  /** The Codex picker value to remember, including "" for Use setting. */
  effortChoice?: string;
  /** Explicit model route id (ADR 0128), or "" / undefined for the kind's own default, which
   *  sends nothing. Only kinds that declare routes offer one. */
  route?: string;
  /** The selection's connection reference, sent with the route only when the route needs one
   *  (bedrock: `<profile id>@<region>`). */
  routeConnection?: string;
  startMode: "normal" | "plan";
  /** Whether to launch with permission prompts skipped (docs/log/76). undefined = follow the
   *  default (nothing is sent to the server). Selectable only for kinds with
   *  caps.permissionChoice. */
  skipPermissions?: boolean;
  prompt: string;
	/** Optional user-visible session name, supplied by a handoff proposal or edited here. */
  title: string;
  // Staged attachments (any file type) awaiting upload. Held as raw Files (not yet uploaded)
  // because no session exists at compose time — the caller uploads them once the session is
  // minted and embeds the saved paths into the first prompt (claude Read-tool flow).
  images: File[];
  worktree: boolean;
  /** Folder INSIDE the working copy to start the agent in, slash-relative
   * ("" = the working copy root). For a worktree launch it is resolved inside the
   * freshly created worktree, not the parent. */
  subdir: string;
  base: string;
  newBranch: string;
  useExisting?: boolean; // check out the existing branch instead of creating one
  /** base is a merge / pull request's source taken from origin, whatever other ref has its name: the
   * branch to check out (useExisting), or the head ref the new branch starts at. */
  fromOrigin?: boolean;
  /** The session's spend budget in USD (#1054). undefined = the user's default, which the Agent
   *  applies; 0 = none. Only for kinds with a transcript to price. */
  spendCapUsd?: number;
  /** Launch in a space instead of a directory (ADR 0142): `name` for a new one ("" = unnamed),
   *  `folder` for an existing one. Only the Start hub's space section sends it. `allow_busy` is
   *  the member's explicit "start here anyway" next to a running agent (#5230). */
  space?: { name?: string; folder?: string; allow_busy?: boolean };
}

// LaunchResult: close on ok, else stay open and offer a fix for a name collision.
// "in_use" is not a naming problem but a git one — the branch is checked out in
// another working copy — so it carries that copy's folder instead of a fix button.
export interface LaunchResult {
  ok: boolean;
  /** The credential policy refused the launch (ADR 0138 D11, D12): the dialog stays open and
   *  says what to do, in its own words rather than the Agent's message. */
  policy?: PolicyRefusal;
  conflict?: "local" | "remote" | "in_use";
  worktree?: string;
  /** Name of the session that was created (only when ok). Accepting a handoff (docs/log/77)
   *  needs it to tell the offering side which session took the work. */
  name?: string;
  /** The session exists (ok), but part of the draft did not reach it: files whose upload failed
   *  and/or a first prompt the Agent refused. Callers keep a memo used to seed the launch.
   *  `saved` reports a memo fallback, and `held` transfers the draft to the created session’s retry form. */
  incomplete?: { files: string[]; prompt: boolean; saved: boolean; held?: boolean };
  /** The space the launch named does not exist (any more). The form keeps refusing that pick
   *  until another place is chosen, whatever the list says: the list is re-read meanwhile and
   *  can be slow or fail. */
  spaceGone?: boolean;
  /** The create was refused because the Assistant's draft has lapsed. */
  draftLapsed?: boolean;
  /** Of a drafted launch: the session exists (`name`) and its first prompt was not sent (`unsent`),
   *  or is not known to have arrived (`pending`): it can still be refused, as once the draft lapses. */
  unsent?: boolean;
  pending?: boolean;
  /** The Agent refused the space because an agent is running there (409 space_busy): the form
   *  asks whether to start in a new space or here anyway. */
  spaceBusy?: { session: string; display?: string };
  /** A launch from a handoff offer whose create got no definite answer: the session may exist,
   *  so the offer's take is kept for the next press to reconcile (acceptHandoff.ts). */
  unknown?: boolean;
}

/** What the launch dialog knows of the credential policy: the member catalogue (memberCatalog.ts). */
export interface LaunchAccess {
  /** The live, policy-filtered kinds; null while there is no fresh, confirmed answer. */
  kinds: LiveKinds | null;
  /** No harness has a route the policy allows. */
  noRoute: boolean;
  /** The policy restricts routes (MemberCatalog.restricted). */
  restricted?: boolean;
  /** The member's own switches turned off every harness the policy allows. */
  allOff: boolean;
  /** Asks the Agent again (after the reset, or a launch the policy refused). */
  refresh?: () => void | Promise<void>;
}

interface LaunchModalProps {
  repo: string;
  branch?: string;
  path?: string;
  kinds: string[]; // available agent kinds (shell/ssm already excluded)
  /** The credential policy as the member sees it: which routes each kind may take, and the one
   *  line to show when nothing can be launched. Fails closed: with no catalogue, nothing launches. */
  access: LaunchAccess;
  /** Open on this kind when it is offered (a quick launch that needs a route choice). */
  initialKind?: string;
  /** The workspace's Claude login has expired (RepoRailContext.claudeExpired): a notice under
   * the agent picker while claude is the picked kind, not a gate. */
  claudeExpired?: boolean;
  /** The connection check hasn't settled — kinds is empty because we don't know yet,
   * not because nothing is available. Shows a checking note and blocks launching. */
  settling?: boolean;
  /** Offer the "new worktree" location (default). False for a worktree row — it's
   * already an isolated checkout, so only in-place launch is offered; new worktrees
   * are created from the base clone. */
  allowWorktree?: boolean;
  /** The working copy is an SVN checkout (docs/log/41): it has no worktree concept, so
   * the in-place location note drops the worktree wording. */
  isSvn?: boolean;
  /** The git repository has no commit yet (`POST /api/repos/init`, or a clone of an
   * empty remote). `git worktree add` cannot resolve HEAD there, so the caller drops
   * allowWorktree and this explains WHY — otherwise the choice just silently vanishes
   * for one repo and the user reads it as a bug. */
  isUnborn?: boolean;
  /** A repo-less launch in the home directory (the Start hub's "Launch an agent at home"):
   * `repo` is "" and the location tier is a fixed note instead of worktree / branch / subdir
   * pickers. Never combined with a worktree: the launch always sends worktree=false, subdir="". */
  home?: boolean;
  /** A repo-less launch in a new space of the member's own, as a dialog of its own (a handoff
   *  from a member's space has no repository to start in). The hub's space section is
   *  `SpaceLaunchForm`; this keeps the dialog's prompt box and sends `space: { name: "" }`. */
  newSpace?: boolean;
  /** Keep Escape and Back here while a create is out, instead of letting them reach the dialog
   *  this one is stacked on. A new-space dialog always does. */
  holdKeys?: boolean;
  /** A launch of a project's coordinator (ADR 0158): repo-less like `home`, with which it is passed,
   *  in a folder the Agent keeps, with the execution method given by the kind and a first task.
   *  `blocked`: `notice` says what has to be done first. */
  coordinator?: { title: string; place: string; driverOf: (kind: string) => string; opens?: (kind: string) => boolean; blocked?: boolean };
  /** What the opener has to say about this launch, above the form. */
  notice?: ReactNode;
  /** The prompt was drafted by the Assistant from a source (ADR 0159 decision 7). It takes no files
   *  and cannot be set aside as a memo: both would send the text later without the draft's name,
   *  which is what the Agent checks the draft by. */
  fromDraft?: boolean;
  /** Nothing can be started as it stands, and `notice` says why. What was typed stays. */
  launchBlocked?: boolean;
  onClose: () => void;
  /** Present when opened from the Start hub: the back action returns to it. */
  onBack?: () => void;
  /** Seed for the first-prompt field (docs/log/21 UI overhaul): the memo send modal launches a
   * new session with the composed memo text prefilled here. */
  initialPrompt?: string;
  /** Stored memo attachments to stage as chips (#3289: start from a memo). Their bytes are
   *  fetched on open and they launch exactly like files pasted here. */
  initialAttachments?: MemoAttachment[];
	/** Optional initial session title, e.g. proposed by a predecessor session. */
  initialTitle?: string;
  /** Open straight into existing-branch mode with this branch picked — the SCM view's
   * "start work on this branch" actions land here. */
  initialExistingBranch?: string;
  /** Suggested NEW branch name, prefilled into the branch field: the Console's own
   * branchForItem for a work-item launch, kept when the Agent has no branch-name resolver.
   * Only a suggestion — clearing the field falls back to the server-minted temp/<slug>. */
  initialNewBranch?: string;
  /** Start point prefilled into the base field, in place of the working copy's current branch. */
  initialBase?: string;
  /** The work item this launch came from. The Agent's resolver then names the branch and
   * picks the base (ADR 0103 decision 8), replacing initialNewBranch and the base unless the
   * person has already edited them. */
  workItem?: BranchItem;
  /** Pre-answer the location choice. Omitted = the usual default (a new worktree wherever
   * one is offered). false = directly in this copy, for a caller that already asked — the work
   * item flow picks the working copy first (docs/log/80 §80.8), and re-defaulting to
   * "new worktree" here would silently undo that answer. */
  initialWorktree?: boolean;
  /** Which opening of the dialog this is. Another opening, even of the same repository, is a form
   *  of its own: a launch still out from the earlier one cannot then hold or release the new one. */
  openingId?: number;
  /** The Start hub's draft (ADR 0142 decision 5), edited here in place of this repository's own
   *  stored draft, so going back to the hub keeps what was written in either. */
  shared?: SharedDraft;
  onLaunch: (opts: LaunchOpts) => Promise<LaunchResult>;
}

interface LaunchSectionProps {
  label: string;
  /** What this section will actually do, shown while it is collapsed. */
  summary: string;
  /** The summary reports something the launch can't proceed with (no branch picked). */
  warn?: boolean;
  open: boolean;
  onToggle: () => void;
  children: ReactNode;
}

// A collapsed settings block: header row (label + resolved summary + change) and, when
// open, the real controls. Body is unmounted while collapsed — every piece of state
// it edits lives in LaunchModal, so nothing is lost by folding it away.
function LaunchSection({ label, summary, warn = false, open, onToggle, children }: LaunchSectionProps) {
  const tr = useT();
  return (
    <section className={"launch-sec" + (open ? " launch-sec--open" : "")}>
      <button type="button" className="launch-sec-head" aria-expanded={open} onClick={onToggle}>
        <Icon name={open ? "chevron-down" : "chevron-right"} className="launch-sec-chev" />
        <span className="launch-sec-label">{label}</span>
        <span className={"launch-sec-sum" + (warn ? " launch-sec-sum--warn" : "")}>{open ? "" : summary}</span>
        <span className="launch-sec-edit">{tr(open ? "launch.sec_done" : "launch.sec_edit")}</span>
      </button>
      {open && <div className="launch-sec-body">{children}</div>}
    </section>
  );
}

export function LaunchModal(props: LaunchModalProps) {
  const { repo, onClose, workItem } = props;
  const tr = useT();
  // The form is remounted for each target (working copy, work item, preselected branch or
  // location, an agent kind handed over by a quick launch, or another opening of the dialog):
  // every field, draft and resolved branch name belongs to the target it was opened for. The Modal
  // around it is not — remounting it in the same commit costs its back-button guard (see StartHost).
  const target = [props.home ? "home" : "", props.newSpace ? "space" : "", repo, workItem?.provider ?? "", workItem?.key ?? "", props.initialExistingBranch ?? "", String(props.initialWorktree ?? ""), props.initialKind ?? "", String(props.openingId ?? "")].join("\u0000");
  // Held here because the Modal's close lock needs it; the form below sets it. It belongs to the
  // form that set it: a launch still out from a form since replaced by another target must neither
  // lock the new form nor, when it answers, unlock it.
  const [busyOf, setBusyOf] = useState({ target: "", on: false });
  const busy = busyOf.on && busyOf.target === target;
  // Only the form that holds the lock releases it: a replaced form's launch that fails late must
  // not unlock the form that replaced it.
  const setBusy = useCallback((on: boolean) => setBusyOf((cur) => (on ? { target, on } : cur.target === target ? { target, on } : cur)), [target]);
  return (
    <Modal
      title={
        <>
          <Icon name="play" /> {props.coordinator ? props.coordinator.title : props.home ? tr("launch.title_home") : props.newSpace ? tr("launch.title_new_space") : tr("launch.title", { repo })}
        </>
      }
      onClose={onClose}
      lockClose={busy}
      // Stacked on the hub or the inbox: while the create is out, Escape and back must not fall to
      // what is underneath (a hub's close would clear the dialog and its outcome with it).
      holdKeys={!!props.newSpace || !!props.holdKeys}
    >
      <LaunchForm key={target} {...props} busy={busy} setBusy={setBusy} />
    </Modal>
  );
}

interface FormExtras {
  busy: boolean;
  setBusy: (v: boolean) => void;
  /** The Start hub's space section (ADR 0142 decisions 7 and 8): rendered inside the hub rather
   *  than as a dialog of its own, with no prompt box (the hub's composer holds the draft), the
   *  place as a "new space" chip instead of a working copy, and agent and model folded into
   *  Details with the rest. */
  space?: boolean;
  /** The launch cannot run here yet (an Agent that does not support spaces, or not asked yet). */
  launchBlocked?: boolean;
  /** Set to this form's launch, guarded like its button, for a composer outside the form. */
  submitRef?: MutableRefObject<(() => void) | null>;
  /** The existing space (its folder) the space form opens on; "" or absent starts a new one. */
  initialSpaceFolder?: string;
  /** The place is the one the launch continues (a handoff or review from a session in that
   *  space): it cannot be swapped for another space or a new one, even once that space is gone.
   *  The text, the handoff lineage and the completion callbacks were written for that place, and a
   *  launch elsewhere would finish them (badge the proposal, discard the carried plan) for work
   *  that did not continue it. */
  spaceLocked?: boolean;
}

/** What the Start hub hands to the space form. */
export interface SpaceLaunchProps extends FormExtras {
  kinds: string[];
  access: LaunchAccess;
  claudeExpired?: boolean;
  settling?: boolean;
  shared: SharedDraft;
  onClose: () => void;
  onLaunch: (opts: LaunchOpts) => Promise<LaunchResult>;
  /** A title proposed by the session this launch continues (a handoff's). */
  initialTitle?: string;
  initialKind?: string;
}

/** SpaceLaunchForm is the launch form in its space form, for the Start hub. */
export function SpaceLaunchForm(props: SpaceLaunchProps) {
  return <LaunchForm repo="" allowWorktree={false} {...props} space />;
}

// Below this width of the button's own container the launch button swaps its place phrase
// ("in a new space", "in a worktree") for a short form, so the agent and model it names keep the
// room; the full sentence stays in the tooltip. It follows the container, not the viewport: a
// narrow pane at a wide viewport is just as cramped. A width of 0 means "not laid out" (jsdom, a
// hidden tab) and keeps the full label.
const NARROW_LAUNCH_PX = 520;
function useNarrowLaunchLabel(): [(el: HTMLButtonElement | null) => void, boolean] {
  const [el, setEl] = useState<HTMLButtonElement | null>(null);
  const [narrow, setNarrow] = useState(false);
  // A layout effect so the first measurement lands before paint: a form opened in a narrow pane
  // never shows the long label for a frame.
  useLayoutEffect(() => {
    const parent = el?.parentElement;
    if (!parent) return;
    const measure = () => {
      const w = parent.clientWidth;
      setNarrow(w > 0 && w <= NARROW_LAUNCH_PX);
    };
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(parent);
    return () => ro.disconnect();
  }, [el]);
  return [setEl, narrow];
}

function LaunchForm({ repo, branch, path, kinds: offeredKinds, access, initialKind: wantKind, claudeExpired = false, settling = false, allowWorktree = true, isSvn = false, isUnborn = false, home = false, newSpace = false, coordinator, notice, onClose, onBack, initialPrompt, initialAttachments, initialTitle, initialExistingBranch, initialNewBranch, initialBase, workItem, initialWorktree, shared, onLaunch, fromDraft = false, busy, setBusy, space = false, launchBlocked = false, submitRef, initialSpaceFolder, spaceLocked = false }: LaunchModalProps & FormExtras) {
  const settings = useSettings();
  // Neither home nor a space has a working copy: no templates file, skills, subdir or worktree.
  const repoLess = home || space || newSpace;
  // A launch that starts in a new space, whether from the hub's section or as this dialog.
  const spaceLaunch = space || newSpace;
  // Without a confirmed catalogue nothing is offered, whatever the caller listed.
  const kinds = useMemo(() => (access.kinds ? offeredKinds : []), [access.kinds, offeredKinds]);
  const last = readRepoLast(repo);
  // Default to the last agent used in this repo when still available, else the first.
  // Tenant launch defaults (ADR 0114 P3) only prefill: the last-known CP answer, from the Console's
  // cache while the workspace is stopped or the CP unreachable. They rank below this repo's last
  // choice and the member's own Settings › Agents values, and the Agent's ui-prefs are never written.
  const eff = useEffectiveDefaults();
  const uiState = useUIStateStore((st) => st.state);
  // The member's own override (a CP-held key; never the Agent's ui-prefs). Saved from this dialog.
  const patchOwn = useUIStateStore((st) => st.patch);
  const ownDefault = !!uiState.launch && Object.values(uiState.launch).some((v) => v !== "" && v !== null);
  const pickKind = () =>
    wantKind && kinds.includes(wantKind)
      ? wantKind
      : last.kind && kinds.includes(last.kind)
        ? last.kind
        : defaultKind(eff, kinds) || kinds[0] || "claude";
  const initialKind = pickKind();
  const initialDefault = agentLaunchDefault(settings, initialKind);
  // undefined from the tenant layer = no opinion, so the member's Settings value stays; "" from the
  // member's own saved block is their explicit "the CLI's default".
  const modelDefault = (k: string, settingsModel: string) => tenantModel(uiState, k, settings) ?? settingsModel;
  const [kind, setKind] = useState(initialKind);
  // Fields the member changed by hand. A late answer (the CP's, or the kinds list) may re-seed any
  // field NOT in here; an edited one is never touched, even if it was edited back to its old value.
  const dirty = useRef(new Set<string>());
  // A model, effort, start mode or route belongs to the kind it was picked for, so editing one also
  // pins the kind: a late answer must not move the dialog to another agent under it.
  const KIND_BOUND = ["model", "effort", "startMode", "route"];
  const mark = (f: string) => {
    dirty.current.add(f);
    if (KIND_BOUND.includes(f)) dirty.current.add("kind");
  };
  // Applies kind k's seeds to every field the member has not edited. `fresh` = a kind change, which
  // also re-resolves what belongs to the kind (effort, start mode, route).
  const seedFields = (k: string, fresh: boolean) => {
    const d = agentLaunchDefault(settings, k);
    const own = dirty.current;
    if (!own.has("model")) setModel(resolveModel(k, repo, modelDefault(k, d.model)));
    if (fresh && !own.has("effort")) setEffort(resolveEffortChoice(k, repoLess ? "" : repo, d.effort));
    if (fresh && !own.has("startMode")) setStartMode(resolveStartMode(k, repo, d.startMode));
    if (!own.has("perm")) setSkipPerm(tenantSkipPerm(uiState, k, settings));
    if (fresh && !own.has("route")) setRoute("");
    if (!own.has("driver")) setDriverPick(spaceLaunch ? null : tenantDriver(uiState, k));
    if (!own.has("budget")) setBudget(tenantBudget(uiState, k, settings));
  };
  // The member picked kind k: that is their choice, and what depended on the old kind starts over.
  const pickKindByHand = (k: string) => {
    // Clicking the agent already selected changes nothing: re-seeding would drop the preselected
    // default route (and anything else picked for this kind) back to its blank state, and pinning
    // the kind would stop a late kinds list from moving the dialog to the member's usual agent.
    if (k === kind) return;
    mark("kind");
    for (const f of ["perm", "driver", ...KIND_BOUND]) dirty.current.delete(f);
    setKind(k);
    seedFields(k, true);
  };
  // The kinds that were offered at some point while this dialog was open: a held kind that drops
  // out because its route was used up is kept (below), a fallback that never was one is not.
  const everOffered = useRef(new Set<string>());
  for (const k of kinds) everOffered.current.add(k);
  // Same async-kinds hazard as StartModal: mounting while the connection check is still
  // in flight seeds the "claude" fallback above, which would stick even if claude is
  // unavailable. Re-seed once the real list lands and the held kind isn't in it.
  useEffect(() => {
    if (!kinds.length || kinds.includes(kind)) return;
    // Moving to another harness here would pick another payer for the member: the dialog stays,
    // blocked, until they change the harness or the route themselves.
    if (pickedExhausted && everOffered.current.has(kind)) return;
    // The held kind cannot launch: what was picked for it goes, but a budget or permission the
    // member set is valid for any kind and stays.
    for (const f of ["kind", "driver", ...KIND_BOUND]) dirty.current.delete(f);
    const k = pickKind();
    setKind(k);
    seedFields(k, true);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [kinds, kind, settings, repo]);
  const tr = useT();
  // Shared per-kind priority chain (repoLast.ts resolveModel); re-resolved on a kind
  // switch so a claude tier never leaks into a codex/opencode launch (and vice versa).
  const [model, setModel] = useState(() => resolveModel(initialKind, repo, modelDefault(initialKind, initialDefault.model)));
  const [effort, setEffort] = useState(() => resolveEffortChoice(initialKind, repoLess ? "" : repo, initialDefault.effort));
  const [startMode, setStartMode] = useState(() => resolveStartMode(initialKind, repo, initialDefault.startMode));
  // Permission prompts (docs/log/76). undefined = this dialog never touched the choice, in
  // which case no value is sent and the Agent's per-kind default applies (so changing the
  // setting later still takes effect). Only once touched is it sent, as an override for this
  // session alone.
  const [skipPerm, setSkipPerm] = useState<boolean | undefined>(() => tenantSkipPerm(uiState, initialKind, settings));
  // The explicit model route (ADR 0128). "" = the kind's default resolution, which is what a
  // launch has always used and sends no field. Reset on a kind switch: a route belongs to one kind.
  const [route, setRoute] = useState("");
  // The bedrock route's profile and region override ("" = the profile's own region).
  const [bedrockProfile, setBedrockProfile] = useState("");
  const [bedrockRegion, setBedrockRegion] = useState("");
  // The Bedrock model id typed per profile in this dialog; a profile not typed for yet shows the id
  // last launched with it on this browser.
  const [bedrockModels, setBedrockModels] = useState<Record<string, string>>({});
  const [providedModels, setProvidedModels] = useState<Record<string, string>>({});
  // Driver (docs/log/27 P2/P3): a kind that supports managed defaults to managed (§9.2).
  // CLI (TUI) is an explicit user choice — it costs one TUI process' memory per session.
  // null = untouched: the driver follows the kind's default, which can change under an open dialog
  // when the kind catalog lands after it. Only a click on the toggle pins a value.
  useKindCatalogVersion();
  // A space launches managed wherever the harness has a managed driver (ADR 0142 decision 8), so
  // the tenant's and the member's driver default is not applied there; Details can still change it.
  const [driverPick, setDriverPick] = useState<string | null>(() => (spaceLaunch ? null : tenantDriver(uiState, initialKind)));
  // A managed-only kind has no Terminal choice, whatever a default or the catalog said earlier.
  const driver = coordinator ? coordinator.driverOf(kind) : agentOf(kind).managedDriver && agentOf(kind).terminalDriver === false ? "managed" : (driverPick ?? (agentOf(kind).managedDriver ? "managed" : ""));
  // The Agent writes this launch's first prompt, so there is no box for one, and what the home
  // launch's draft holds is neither sent nor cleared.
  const noPrompt = !!coordinator?.opens?.(kind);
  // The CP's answer, or the kinds list, can arrive after the dialog opened: fill in only what the
  // member has not edited by hand.
  const mounted = useRef(false);
  const lateKey = JSON.stringify([uiState.defaults, uiState.launch, uiState.effective, kinds]);
  useEffect(() => {
    if (!mounted.current) {
      mounted.current = true;
      return;
    }
    let k = kind;
    if (!dirty.current.has("kind") && !(pickedExhausted && everOffered.current.has(kind))) {
      const want = pickKind();
      if (want !== kind && kinds.includes(want)) {
        k = want;
        setKind(want);
      }
    }
    seedFields(k, k !== kind);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [lateKey]);
  // The first prompt is written back to localStorage per repository (launchDraft). It survives
  // closing the dialog and is dropped only once a launch succeeded. initialPrompt (the seed
  // from a handoff, a memo send or a work item) outranks the draft.
  const ownPrompt = useLaunchPrompt(repo, initialPrompt);
  // This opening's claim on the repository's stored draft (see launchDraft.ts): a launch that
  // succeeds after another opening of the same repository took it must not delete that draft.
  // A form editing the hub's draft leaves the stored one alone, so it takes no claim.
  const draftClaim = useRef(0);
  const ownsStoredDraft = !shared;
  useLayoutEffect(() => {
    if (repo && ownsStoredDraft) draftClaim.current = claimLaunchDraft(repo);
  }, [repo, ownsStoredDraft]);
  // The hub's draft replaces this repository's own one when the hub carried it here. The stored
  // one is left as it is, and comes back the next time this dialog opens without the hub's.
  const [prompt, setPrompt, clearPromptDraft] = shared ? [shared.prompt, shared.setPrompt, () => shared.setPrompt("")] : ownPrompt;
  // The initial value is not necessarily typed by a person (handoff proposal, work item,
  // member handoff), and maxLength only constrains typing, so an injected value is clamped to
  // the create API's rule here — otherwise it stays editable yet the launch alone fails with
  // bad_title.
  const [title, setTitle] = useState(() => clampSessionTitle(initialTitle ?? ""));
  // Empty = the user's default budget (Settings › Agents), resolved by the Agent.
  const [budget, setBudget] = useState(() => tenantBudget(uiState, initialKind, settings));
  // Attachments awaiting the launch: the raw File (+ an object URL when it is an image).
  // Any file type, as in the mirror composer. Uploaded only after the session is minted (in
  // onStartWork), then referenced in the first prompt. Agents without the imagePaste cap
  // (shell/ssm) make attaching a no-op. Persisted per repo like the prompt above
  // (lib/attachDraft): closing the dialog to go look at a branch and coming back must not
  // cost the screenshot that was pasted in.
  const ownAttach = useAttachDraft(launchAttachKey(repo));
  const attach = shared ? shared.attach : ownAttach;
  const images = attach.items;
  const textRef = useRef<HTMLTextAreaElement>(null);
  const fileRef = useRef<HTMLInputElement>(null); // hidden + picker (the phone path)
  // WHERE: default to an isolated worktree — a branch switch can't corrupt other
  // sessions when each task has its own dir. From a worktree row (allowWorktree
  // false) there's no worktree choice: launch in place.
  const [worktree, setWorktree] = useState(repoLess ? false : (initialWorktree ?? allowWorktree));
  // Working directory: "" = the working copy root (the usual case). Seeded from what
  // this repo was last launched in, since a monorepo user keeps returning to the same
  // package — the field shows the value, so a remembered folder is never silent.
  const [subdir, setSubdir] = useState(() => resolveSubdir(repo));
  const [base, setBase] = useState(initialBase || branch || "");
  // "" => the server mints temp/<slug>. A launch that came from a work item (docs/log/80)
  // prefills the resolver's name, e.g. feature/45-empty-list, as a suggestion — clearing it
  // restores the usual behaviour.
  const [branchName, setBranchName] = useState(initialNewBranch || "");
  const naming = useLaunchBranchName({ repo, item: workItem, name: branchName, setName: setBranchName, setBase,
    // Only a launch with a start point of its own comes with a name no resolver replaces.
    proposed: initialBase ? initialNewBranch : undefined,
  });
  const [gitflowOpen, setGitflowOpen] = useState(false);
  const [conflict, setConflict] = useState<"local" | "remote" | "in_use" | null>(null);
  const [conflictWt, setConflictWt] = useState(""); // for "in_use": the copy holding it
  const [conflictBranch, setConflictBranch] = useState(""); // the branch name the refused launch sent
  // Branch: create a new one (the default), or use a branch that already exists. The latter
  // only checks that branch out into the worktree and creates nothing new (no -b).
  const [branchMode, setBranchMode] = useState<"new" | "existing">(initialExistingBranch ? "existing" : "new");
  const [existingBranch, setExistingBranch] = useState(initialExistingBranch || "");
  const [branches, setBranches] = useState<Branch[] | null>(null);
  // Naming: an explicit entry wins as-is (branch == folder); otherwise the server
  // mints a throwaway temp/<slug> in a wip-<slug> folder. The prompt text never
  // feeds the name — deriving words from it produced odd names on mixed-language
  // prompts, so provisional naming is always the slug.
  const explicit = branchName.trim();
  const newBranch = explicit; // "" → server picks temp/<slug>
  const existingMode = worktree && branchMode === "existing";
  // A name collision leaves one way to launch: the panel's retry, which checks that branch out.
  // Not once the name has changed: an answer can land after that, about the old name.
  // Nor for a launch with a start point of its own (a review's head): a branch that only has the
  // name is other work, so the name has to change.
  const ownBase = !!initialBase && base.trim() === initialBase;
  const retryExisting = worktree && !existingMode && !ownBase && (conflict === "local" || conflict === "remote") && conflictBranch === newBranch;
  // Folding (launchPrefs): reopen in whatever state this device left it in. Arriving from the
  // SCM view's "work on this branch" always opens the location section — not seeing which
  // branch was picked is unsettling.
  const [placeOpen, setPlaceOpen] = useState(() => !!initialExistingBranch || readLaunchOpen("place"));
  const [detailsOpen, setDetailsOpen] = useState(() => readLaunchOpen("details"));
  // A new space's display name; "" lets the Agent name the folder alone.
  const [spaceName, setSpaceName] = useState("");
  // The existing space the launch runs in (its folder); "" starts a new one.
  const [spaceFolder, setSpaceFolder] = useState(initialSpaceFolder ?? "");
  // The picked space was removed since the list was read: the launch stops until another place is
  // chosen, and the draft stays as it is.
  // A pick the Agent itself refused as unknown stays refused until a place is picked again: the
  // member's own pick, the same folder included, is the one signal that it may exist now (a space
  // restored from the trash), and the next launch asks the Agent once more.
  const [refusedFolder, setRefusedFolder] = useState("");
  const spaceGone = useSpaceGone(space ? spaceFolder : "") || (!!spaceFolder && spaceFolder === refusedFolder);
  // A launch aimed at a space an agent is running in waits for the member's answer (#5230): a new
  // space (the default) or here anyway. Tied to the folder it was asked for, so another pick drops it.
  const [busyAsk, setBusyAsk] = useState<{ folder: string; who: string } | null>(null);
  const busyAskRef = useRef<HTMLDivElement>(null);
  const asking = !!busyAsk && busyAsk.folder === spaceFolder && !spaceGone;
  const toggleSection = (key: LaunchSectionKey, open: boolean, set: (v: boolean) => void) => {
    set(!open);
    writeLaunchOpen(key, !open);
  };
  // The worktree folder is named after whichever branch it will end up on.
  const folderSeg = existingMode ? existingBranch : explicit;
  const folder = worktree && folderSeg ? `${repo}@${sanitizeSeg(folderSeg)}` : "";

  // Branch list for existing-branch mode, fetched from the PARENT copy (the worktree is
  // spun off it). Loaded on first entry into the mode and kept — re-picking is common
  // while composing a prompt, and the list is small. Rows already checked out in
  // another worktree arrive flagged (worktree_path) and BranchList disables them:
  // git allows a branch in one working copy at a time, so they are not valid targets.
  useEffect(() => {
    if (!existingMode || branches !== null) return;
    let alive = true;
    api(`api/repos/${encodeURIComponent(repo)}/branches`)
      .then((d) => alive && setBranches(d?.branches || []))
      .catch(() => alive && setBranches([]));
    return () => {
      alive = false;
    };
  }, [existingMode, branches, repo]);
  // The branch the launch opened on may not be in the clone yet (a review of a branch nobody has
  // fetched). Without a row for it the list marks nothing, and the review reads as if it would run
  // on one of the listed branches. It stays listed after another row is picked, so it can be re-picked.
  // An empty list is a failed read (a repository has its own branch at least), which says nothing
  // about what the clone holds.
  const listedBranches = useMemo<ListedBranch[] | null>(
    () =>
      !branches?.length || !initialExistingBranch || branches.some((b) => b.name === initialExistingBranch)
        ? branches
        : [{ name: initialExistingBranch, unfetched: true }, ...branches],
    [branches, initialExistingBranch],
  );

  // The repository's template sources, fetched once; history and personal templates are ui-prefs.
  const [srvGroups, setSrvGroups] = useState<PromptTemplateGroup[]>([]);
  useEffect(() => {
    // A home or space launch has no repository to read a template file from; the user's own
    // templates and nothing else are offered.
    if (repoLess) return;
    let alive = true;
    repoPromptTemplates(repo)
      .then((d) => alive && setSrvGroups(d.groups || []))
      .catch(() => {}); // no templates dir / offline → empty picker
    return () => {
      alive = false;
    };
  }, [repo, repoLess]);

  const hasModel = agentOf(kind).caps.model || requiresConcreteModel(kind);
  const driverManaged = driver === "managed";
  const hasEffort = agentOf(kind).caps.effort && (driverManaged || agentOf(kind).caps.tuiEffort);
  // planMode is the cap for the chat plan toggle — cursor/copilot/kiro have planMode:false but
  // tuiStartMode:true (they can start in plan mode), so the start-mode choice is offered when
  // either cap is present.
  const hasStartMode =
    (agentOf(kind).caps.planMode || agentOf(kind).caps.tuiStartMode) &&
    (driverManaged || agentOf(kind).caps.tuiStartMode);
  const canPasteImage = !fromDraft && agentOf(kind).caps.imagePaste;
  // Only for kinds whose pending approvals can be answered from the Console (the counterpart
  // of Caps.PermissionChoice on the Go side).
  const hasPermChoice = agentOf(kind).caps.permissionChoice;
  // The routes the policy allows the kind to select (the live catalogue, ADR 0138 D10a), under
  // either execution method: a Managed opencode session on a route runs on a server of its own
  // (#4004), and claude, which has no Managed, never gets here with one. A forbidden route is not
  // listed at all; an allowed one whose credential is not held is listed but cannot be chosen.
  // bedrock is offered only when the member has a profile marked as a model route: without one
  // the Agent would refuse the launch, and an option that can only fail is not offered.
  const identity = useTenantStore((st) => `${st.tenant}|${st.identityRev}`);
  const live = access.kinds?.get(kind);
  const allowedRoutes = live?.routes ?? [];
  const modelRouteProfiles = useModelRouteProfiles(allowedRoutes.includes("bedrock"), identity);
  const routeOptions = allowedRoutes.filter((r) => r !== "bedrock" || (modelRouteProfiles?.length ?? 0) > 0);
  // Whether the kind may launch with no route chosen ("Default"): not claude when its
  // subscription login is not allowed or not signed in. The member then picks one; nothing is
  // picked for them (D11b).
  const emptyOk = emptyRouteOk(kind, live);
  // The member's saved default route (Settings › Agents) is preselected when it can be used now.
  // One that cannot is never swapped for another route: the dialog says so and waits for a choice.
  const savedRoute = settings.agentLaunchDefaults[kind]?.route;
  // A Bedrock default names `<profile id>@<region>`: usable while that profile is still marked.
  const bedrockParts = (conn = "") => {
    const at = conn.lastIndexOf("@");
    return at < 0 ? { id: conn, region: "" } : { id: conn.slice(0, at), region: conn.slice(at + 1) };
  };
  const savedProfileGone =
    savedRoute?.route === "bedrock" && modelRouteProfiles !== null && !modelRouteProfiles.some((p) => p.id === bedrockParts(savedRoute.connection).id);
  // Saved defaults are still on their way: a launch now would run on no route chosen by the
  // member, and the late default could not undo it. Not for a route the member already picked, nor
  // when the server cannot be read (loading ends once the automatic retries are used up).
  const prefsLoading = useUIPrefsLoading() && !savedRoute && !dirty.current.has("route");
  const savedUnusable = !!savedRoute && !!live && (!defaultRouteUsable(live, savedRoute) || savedProfileGone);
  const seedRoute = (k: string) => {
    const sv = settings.agentLaunchDefaults[k]?.route;
    const lk = access.kinds?.get(k);
    if (!sv || !(lk?.routes ?? []).includes(sv.route) || !defaultRouteUsable(lk, sv)) {
      setRoute("");
      return;
    }
    if (sv.route === "bedrock") {
      const { id, region } = bedrockParts(sv.connection);
      if (!modelRouteProfiles?.some((x) => x.id === id)) {
        // Profiles not read yet (this runs again when they are), or the profile is gone.
        setRoute("");
        return;
      }
      // The saved reference is sent as it was saved, region included.
      setBedrockProfile(id);
      setBedrockRegion(region);
    }
    setRoute(sv.route);
  };
  const profileIds = modelRouteProfiles ? modelRouteProfiles.map((p) => p.id) : null;
  const routeSeedKey = JSON.stringify([kind, savedRoute ?? null, live?.routes ?? null, live?.usableRoutes ?? null, profileIds]);
  useEffect(() => {
    if (!dirty.current.has("route")) seedRoute(kind);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- re-seeded when what it reads changes
  }, [routeSeedKey]);
  const bedrockPick = modelRouteProfiles?.find((p) => p.id === bedrockProfile) ?? modelRouteProfiles?.[0];
  // Provided routes whose budget is used up: listed disabled, never chosen.
  const exhausted = exhaustedRoutes(live).filter((p) => !routeOptions.includes(p.route));
  // The route the launch sends: one the dialog offers and whose credential is held, else none.
  const chosenRoute = routeOptions.includes(route) && routeUsable(live, route) ? route : "";
  // The member's pick when it is used up, else their used-up saved default while no route would be
  // sent: the launch waits for them to name one rather than falling back to another payer unasked.
  // Only a route the launch really sends releases it (a pick whose key has gone does not): with
  // none, the Agent fills the saved one back in under a restriction (sessionx applyDefaultRoute)
  // and refuses, so "Default" is not offered over a used-up saved default either.
  const savedUsedUp = exhausted.find((p) => p.route === savedRoute?.route);
  const pickedExhausted = exhausted.find((p) => p.route === route) ?? (chosenRoute ? undefined : savedUsedUp);
  // Under a restriction the Agent fills the saved default in for a launch with no route and
  // refuses the create when it cannot be used (sessionx applyDefaultRoute), so "Default" is not
  // offered over such a default and the launch waits for a named route.
  const defaultRefused = !!access.restricted && savedUnusable;
  const emptyOffered = emptyOk && !defaultRefused;
  // ... and with no route left to name, only changing the saved default helps.
  const noRouteToName = defaultRefused && !routeOptions.some((r) => routeUsable(live, r));
  // A kind that cannot launch without a route has none chosen yet.
  const routeMissing = !emptyOffered && !chosenRoute;
  // An API-key or Bedrock launch does not run on the OAuth login, so its expiry is not this launch's problem.
  const claudeLoginGone = claudeExpiredShows(kind, claudeExpired && !pickedExhausted && chosenRoute !== "anthropic-api" && chosenRoute !== "bedrock" && chosenRoute !== "bedrock-deployment");
  const someNoKey = routeOptions.some((r) => !routeUsable(live, r));
  // A kind without route models of its own (claude) runs on bedrock on the one Bedrock id typed
  // beside the region (#3587); one with them (opencode: amazon-bedrock/…) picks one in the model
  // picker instead.
  const onBedrock = chosenRoute === "bedrock" && !!bedrockPick && !agentOf(kind).routeModelPrefix?.bedrock;
  const bedrockModel = bedrockPick ? (bedrockModels[bedrockPick.id] ?? rememberedBedrockModel(bedrockPick.id)) : "";
  const bedrockModelBad = onBedrock && !bedrockModelOk(bedrockModel.trim());
  // A provided route takes only the models on its source's list, so it is picked from that list and
  // never from the kind's own picker. The one remembered from the last launch, else the first.
  // A model whose smallest reservation is above what is left is listed but not chosen, whether it
  // was picked here or remembered; with none affordable there is no model at all.
  const provided = live?.providedRoutes?.find((p) => p.route === chosenRoute && !p.exhausted);
  const providedPick = provided ? (providedModels[provided.route] ?? rememberedBedrockModel(provided.route)) : "";
  const affordable = provided?.models.filter((id) => unaffordableMin(provided, id) === undefined) ?? [];
  const providedModel = affordable.includes(providedPick) ? providedPick : (affordable[0] ?? "");
  const noneAffordable = !!provided?.models.length && !affordable.length;
  const resetAt = (p: ProvidedRouteAccess) => fmtDateTime(new Date(p.reset));
  // The route runs on a model chosen here, not on the kind's picker.
  const ownModel = onBedrock || !!provided;
  const routeModel = provided ? providedModel : bedrockModel.trim();
  const bedrockBlocked = (chosenRoute === "bedrock" && !regionOk(bedrockRegion)) || bedrockModelBad || (!!provided && !providedModel);
  const catalogRoute = agentOf(kind).routeScopedModels ? chosenRoute : "";
  const { options: modelOptions, connection: catalogConnection } = useRouteModelOptions(kind, undefined, catalogRoute);
  const catalogSettled = useModelCatalogSettled(kind, catalogRoute);
  const savedCatalogConnection = catalogRoute && savedRoute?.route === catalogRoute && !dirty.current.has("route")
    ? savedRoute.connection : undefined;
  const oldCatalogConnection = !!(savedCatalogConnection && catalogConnection && savedCatalogConnection !== catalogConnection);
  const [chooseCatalogConnection, setChooseCatalogConnection] = useState(false);
  useEffect(() => {
    if (!oldCatalogConnection) return;
    // A late default refresh must not preselect the stale binding again.
    dirty.current.add("route");
    setRoute("");
    setModel("");
    setEffort("");
    setChooseCatalogConnection(true);
  }, [oldCatalogConnection]);
  const listedOnRoute = modelOptions?.some(([id]) => id === model);
  // The models the chosen route can run (opencode on bedrock: its amazon-bedrock models only). A
  // model the route cannot run is dropped when the route changes, and such a route does not
  // launch until one of its own is picked: the Agent would refuse the kind's default.
  const modelFilter = useMemo(() => routeModelFilter(kind, chosenRoute), [kind, chosenRoute]);
  const routeModelBlocked = (!!modelFilter && !!chosenRoute && !modelFilter(model)) || (!!catalogRoute && !listedOnRoute);
  // Set when the model was dropped because the route cannot run it; shown under the strip.
  const [modelNotice, setModelNotice] = useState("");
  useEffect(() => {
    if (model && ((modelFilter && !modelFilter(model)) || (catalogRoute && catalogSettled && !listedOnRoute))) {
      setModelNotice(model);
      setModel("");
      setEffort("");
    }
  }, [modelFilter, model, catalogRoute, catalogSettled, listedOnRoute]);
  // A remembered model can be missing from what the picker offers now (removed on another device,
  // or the id a Bedrock launch typed in this repository). Resolve it to the agent's default instead
  // of leaving a selection no button shows; the strip says what was dropped. Held back until what
  // the answer depends on has settled — the synced registered models (a model another device just
  // registered is still valid) and a saved Bedrock default's profiles (its id is not a tier
  // candidate). A live catalog is not checked here: its picker keeps a stored id in the list.
  // The re-read is a full pull (hydrate merges around an unsaved local edit), asked again whenever
  // the agent becomes one with a registered-model row. A failed read counts as answered: the
  // launch must not wait for a server that cannot be reached, and the list in hand is all there is.
  const fixedTier = hasModel && !agentOf(kind).caps.liveModels;
  // Each time the agent becomes one of those starts a new read (`epoch`), and an answer only counts
  // for its own epoch: a read that finished for an earlier selection never vouches for this one.
  const [epoch, setEpoch] = useState(0);
  const [wasFixed, setWasFixed] = useState(fixedTier);
  if (fixedTier !== wasFixed) {
    setWasFixed(fixedTier);
    if (fixedTier) setEpoch((e) => e + 1);
  }
  const [rereadEpoch, setRereadEpoch] = useState(-1);
  const prefsReread = rereadEpoch === epoch;
  useEffect(() => {
    if (!fixedTier) return;
    let alive = true;
    void (async () => {
      // A pending save skips the read (it could return the value from before that save), and an
      // overtaken or failed one confirms nothing: wait and ask again a few times, then go on with
      // what is in hand.
      for (let i = 0; i < 8 && alive; i++) {
        // true = read; null = skipped for a pending save; false = failed or overtaken by another
        // read (the window's own on focus). Only a read that landed confirms the list.
        const r = await refreshUIPrefsChecked().catch(() => false);
        if (r === true) break;
        await new Promise((res) => setTimeout(res, 400));
      }
      if (alive) setRereadEpoch(epoch);
    })();
    return () => {
      alive = false;
    };
  }, [epoch, fixedTier]);
  // Pending until the profiles are in AND the route state has taken the default (the render between
  // the two would otherwise see a Bedrock id with no Bedrock route).
  // Under a restriction a launch with no route runs on the saved default, so "Default" picked by
  // hand waits too until the profiles say whether that one is still there.
  const bedrockDefaultPending =
    savedRoute?.route === "bedrock" &&
    allowedRoutes.includes("bedrock") &&
    ((!dirty.current.has("route") && (modelRouteProfiles === null || (!savedUnusable && route !== "bedrock"))) ||
      (!!access.restricted && !chosenRoute && modelRouteProfiles === null));
  // The same wait for any other saved default: the effect that seeds it has not applied yet, so a
  // render committed in between (the catalogue just arrived) shows an enabled button with an empty
  // route, and a submit landing there would send no route at all. Held on the same facts the seed
  // reads (route allowed and usable, not edited by hand), so it ends when the seed runs and never
  // waits on a default the seed will not apply.
  const defaultRoutePending =
    !!savedRoute &&
    savedRoute.route !== "bedrock" &&
    !dirty.current.has("route") &&
    !savedUnusable &&
    allowedRoutes.includes(savedRoute.route) &&
    route !== savedRoute.route;
  const modelUnoffered = fixedTier && !ownModel && !!model && !!modelOptions && !modelOptions.some(([v]) => v === model);
  // Nothing may launch on a choice that is still waiting to be verified.
  const choiceSettling = (modelUnoffered && !prefsReread) || bedrockDefaultPending || defaultRoutePending;
  useEffect(() => {
    if (!modelUnoffered || !modelOptions || !prefsReread || bedrockDefaultPending) return;
    // The usual chain, each step checked against what is offered now: this repository's own entry
    // is the unusable one; then the member's / team's default, the Settings default, the agent's
    // own, and last the first choice.
    const offered = (id: string | undefined): id is string => !!id && modelOptions.some(([v]) => v === id);
    const next = [...tenantModelLayers(uiState, kind, settings), agentLaunchDefault(settings, kind).model, DEFAULT_MODEL].find(offered) ?? modelOptions[0]?.[0] ?? "";
    setModelNotice(model);
    setModel(next);
    setEffort("");
    // eslint-disable-next-line react-hooks/exhaustive-deps -- re-checked when the offered list or the model changes
  }, [kind, model, modelOptions, modelUnoffered, prefsReread, bedrockDefaultPending]);
  const defaults = agentLaunchDefault(settings, kind);
  const skipPermEffective = skipPerm ?? defaults.skipPermissions;
  const effortUsesSettings = agentOf(kind).launchEffortUsesSettings;
  const effortSettingLabel = effortUsesSettings
    ? defaults.effort
      ? tr("launch.effort_use_setting", { effort: defaults.effort })
      : tr("launch.effort_use_unspecified")
    : undefined;
  // lcpp has no CLI-picked own default (requiresConcreteModel — docs/log/109): once the live
  // catalog settles, auto-pick its first entry rather than leaving the picker on an empty
  // selection nothing can launch with.
  useAutoConcreteModel(
    kind,
    model,
    (next) => {
      setModel(next);
      setEffort("");
    },
    modelFilter,
    catalogRoute,
  );

  // Summaries for the folded sections — one line that says what will happen without opening
  // them. Location is what git will actually do (create a new working copy, or run in this
  // one), so it is always spelled out, default or not.
  const baseName = base.trim() || branch || "";
  const placeSummary = !worktree
    ? tr("launch.sum.direct", { branch: branch || tr("launch.wc") })
    : existingMode
      ? existingBranch
        ? tr("launch.sum.wt_existing", { branch: existingBranch })
        : tr("launch.sum.wt_existing_none")
      : explicit
        ? tr("launch.sum.wt_named", { branch: explicit, base: baseName || tr("launch.base_default") })
        : tr("launch.sum.wt_auto", { base: baseName || tr("launch.base_default") });
  // The section is folded by default, so a branch-rule warning inside it is named on the summary.
  const placeWarned = worktree && !existingMode && naming.warnings.length > 0;
  // Details names every choice it holds (agent and model live in the strip), so the folded row is
  // never blank; the budget and the name appear only once set.
  const hasBudget = agentOf(kind).caps.transcript;
  // "Use as my default": the CP refuses an agent outside its list, a malformed model and a budget over
  // its cap, so those are explained here rather than failing after the press.
  const [ownBusy, setOwnBusy] = useState(false);
  const [ownState, setOwnState] = useState<"" | "saved" | "failed">("");
  const saveOwn = async (block: ReturnType<typeof ownLaunch>) => {
    setOwnBusy(true);
    setOwnState("");
    const ok = await patchOwn({ launch: block });
    setOwnBusy(false);
    setOwnState(ok ? "saved" : "failed");
  };
  const budgetCap = parseCap(budget);
  const budgetInvalid = hasBudget && Number.isNaN(budgetCap);
  // An unparsable amount stays NaN so it blocks saving, instead of being saved as "unset".
  const ownBudget = hasBudget && budget.trim() ? budgetCap : null;
  const ownProblem = ownLaunchProblem(kind, MEMBER_DEFAULT_AGENTS, model, ownBudget);
  const ownBlock = ownLaunch({
    agent: kind,
    model,
    driver: agentOf(kind).managedDriver ? (driver === "managed" ? "managed" : "terminal") : "",
    permission_mode: hasPermChoice ? (skipPermEffective ? "skip" : "ask") : "",
    budget_usd: ownBudget,
  });
  const advParts = [
    agentOf(kind).managedDriver ? tr(driverManaged ? "launch.sum.driver_managed" : "launch.sum.driver_terminal") : "",
    hasEffort
      ? tr("launch.sum.effort", { v: effort || effortSettingLabel || tr("launch.sum.effort_default") })
      : "",
    hasStartMode ? tr(startMode === "plan" ? "launch.sum.start_plan" : "launch.sum.start_normal") : "",
    hasPermChoice ? tr(skipPermEffective ? "launch.sum.permissions_skip" : "launch.sum.permissions_on") : "",
    title.trim() ? tr("launch.sum.title", { name: title.trim() }) : "",
    hasBudget && budget.trim() && !budgetInvalid
      ? budgetCap > 0
        ? tr("launch.sum.budget", { v: "$" + budgetCap.toFixed(2) })
        : tr("launch.sum.budget_none")
      : "",
  ].filter(Boolean);

  // Initial focus goes to the first-prompt box, but never on a touch device: focus opens the
  // soft keyboard and hides most of the modal (a Console-wide convention keyed off
  // lib/device.ts coarsePointer). The autoFocus attribute is avoided for the same reason — it
  // makes the browser scroll the target into view, pushing what sits above it off screen.
  // preventScroll keeps the top visible and still lets typing start at once.
  useEffect(() => {
    // Let the modal's focus trap capture the opener before the prompt takes focus.
    if (!coarsePointer()) queueMicrotask(() => textRef.current?.focus({ preventScroll: true }));
  }, []);

  // Switching to an agent without attachment support drops any staged files (they'd have
  // nowhere to go) — including the persisted draft. Runs only on that transition.
  // The hub's draft is not this form's to drop: its files stay staged and are not sent.
  useEffect(() => {
    if (!canPasteImage && !shared) attach.clear();
  }, [canPasteImage]);

  // Stage File(s) as pending attachments (raw File + a preview URL for images). Actual upload
  // waits for the session (onStartWork). Shared by clipboard paste, drop and the + picker.
  const addFiles = (files: File[]) => {
    if (!canPasteImage || !files.length || busy) return;
    attach.add(files.map((f) => makeAttachment(f)));
  };

  // Paste file(s) into the prompt. Text pastes fall through to the default.
  // NOTE: mobile soft keyboards (e.g. Gboard) can't commit an image into a plain
  // <textarea {...NO_AUTOFILL}> — they refuse it ("paste not supported here"). The + picker beside the
  // label is the phone path; it funnels into the same addFiles as this handler.
  const onPaste = (e: ClipboardEvent<HTMLTextAreaElement>) => {
    if (!canPasteImage) return;
    const items = e.clipboardData?.items;
    if (!items) return;
    const files: File[] = [];
    for (let i = 0; i < items.length; i++) {
      const it = items[i];
      if (it.kind === "file") {
        const f = it.getAsFile();
        if (f) files.push(f);
      }
    }
    if (!files.length) return; // ordinary text paste — let it happen
    e.preventDefault();
    addFiles(files);
  };

  // Drop file(s) onto the prompt field. Anything else (dragged text) keeps the textarea's
  // default drop.
  const dropsFiles = (e: DragEvent) => canPasteImage && !!e.dataTransfer?.types.includes("Files");
  const onDragOver = (e: DragEvent) => {
    if (dropsFiles(e)) e.preventDefault();
  };
  const onDrop = (e: DragEvent) => {
    if (!dropsFiles(e)) return;
    e.preventDefault();
    addFiles(Array.from(e.dataTransfer.files || []));
  };

  const removeFile = (i: number) => {
    if (!busy) attach.remove(i);
  };

  // Seeded from a memo: bring its files back as chips. No once-only ref: under StrictMode the
  // first run is cancelled by its cleanup, and a ref would stop the second from adding them.
  // Launch and save wait for it (seedLoading): either one before the files arrived would go
  // out without them, and a launch would then delete the memo that still had them.
  const [seedMissing, setSeedMissing] = useState(0);
  const [seedOwnLoading, setSeedLoading] = useState(() => !!initialAttachments?.length && canPasteImage);
  const seedLoading = seedOwnLoading || !!shared?.loading;
  useEffect(() => {
    if (!initialAttachments?.length || !canPasteImage) return;
    let alive = true;
    setSeedLoading(true);
    void fetchMemoAttachments(initialAttachments).then((files) => {
      if (!alive) return;
      attach.add(files.map((f) => makeAttachment(f)));
      setSeedMissing(initialAttachments.length - files.length);
      setSeedLoading(false);
    });
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- once per mount: the form is keyed per target
  }, []);

  // "Save to memo" (#3289): set this draft aside in the memo queue and empty the box for the
  // next task. The dialog stays open, and the outcome is said right above the box it emptied,
  // where the person is looking.
  const [stash, setStash] = useState<"" | "busy" | "done" | "failed" | "too_large" | "moved">("");
  // While it saves, the whole form is busy (no typing, attaching, launching or closing):
  // what was saved is what gets cleared, so an edit made meanwhile would be lost with it.
  const canStash = !fromDraft && !busy && !seedLoading && (!!prompt.trim() || images.length > 0);
  const stashDraft = async () => {
    if (!canStash) return;
    // A switch whose storage write failed moves the API client without the screen: nothing is
    // sent to a queue the screen does not show, and the box is left as it is. Until the store is
    // resolved and named it holds whatever storage said at load, so it proves nothing.
    const owner = getTenant();
    const screen = useTenantStore.getState();
    if (screen.resolved && screen.tenant && screen.tenant !== owner) {
      setStash("moved");
      return;
    }
    setBusy(true);
    setStash("busy");
    // Every staged file, whatever the agent: the memo keeps the draft whole, and the box is
    // emptied after it (a shared draft keeps files the agent picked here cannot take).
    const files = images.flatMap((x) => (x.file ? [x.file] : []));
    const r = await stashLaunchDraft(repo, prompt.trim(), files, owner);
    setBusy(false);
    if (!r.ok) {
      setStash(r.reason);
      return;
    }
    // setPrompt(""), not clearPromptDraft(): the latter stops the write-back for good, and the
    // next prompt typed here has to be kept as a draft like any other.
    setPrompt("");
    attach.clear();
    setSeedMissing(0);
    setStash("done");
    // After the re-render that ends the busy state (measured in headless Chromium: focusing in
    // the same tick left the focus off the box).
    requestAnimationFrame(() => {
      if (!coarsePointer()) textRef.current?.focus();
    });
  };
  // The staged image shown enlarged, if any. Esc and Back peel it before the dialog: both
  // are layered stacks, and this layer joins after the Modal's.
  const [zoom, setZoom] = useState<string | null>(null);
  useBackClose(zoom ? () => setZoom(null) : undefined, !!zoom);

  // {{repo}}/{{branch}}/{{path}} auto-embed from this repo's row context.
  const expand = (body: string) =>
    body.replaceAll("{{repo}}", repo).replaceAll("{{branch}}", branch || "").replaceAll("{{path}}", path || "");

  // The repository's own template file. Its .claude commands and skills are left to the skill
  // picker (PromptTemplatePicker.tsx says why); history and personal templates come from ui-prefs.
  const fileItems = useMemo(() => srvGroups.filter((g) => g.source === "file").flatMap((g) => g.items), [srvGroups]);
  const [tmplOpen, setTmplOpen] = useState(false);
  const tmplBtnRef = useRef<HTMLButtonElement>(null);

  // Never discards typed text silently: the picker asks first when the prompt holds any, and
  // "cursor" puts the template at the caret on a line of its own.
  //
  // On a fine pointer the text goes in as a native edit (execCommand "insertText" over the range
  // it replaces), so Ctrl/⌘+Z takes an insert or a "replace all" back; assigning the controlled
  // value instead leaves the browser's undo history unable to restore the typed text. The input
  // event it fires updates the state through onChange. A touch device keeps the plain state write:
  // the native edit needs focus, which would pop the keyboard (and phones offer no Ctrl+Z).
  const insertTemplate = (text: string, how: "replace" | "cursor") => {
    const el = textRef.current;
    let from = 0;
    let to = prompt.length;
    let ins = text;
    let caret = text.length;
    if (how === "cursor") {
      from = to = Math.min(el?.selectionEnd ?? prompt.length, prompt.length);
      const before = prompt.slice(0, from);
      const after = prompt.slice(from);
      const lead = before && !before.endsWith("\n") ? "\n" : "";
      ins = lead + text + (after && !after.startsWith("\n") ? "\n" : "");
      caret = from + lead.length + text.length;
    }
    const next = prompt.slice(0, from) + ins + prompt.slice(to);
    if (el && !coarsePointer()) {
      el.focus();
      el.setSelectionRange(from, to);
      let native = false;
      try {
        native = typeof document.execCommand === "function" && document.execCommand("insertText", false, ins);
      } catch {
        native = false;
      }
      if (native && el.value === next) {
        el.setSelectionRange(caret, caret);
        return;
      }
    }
    setPrompt(next);
    // The caret lands right after the template on every device; only the focus is desktop-only.
    requestAnimationFrame(() => {
      const box = textRef.current;
      if (!box) return;
      box.setSelectionRange(caret, caret);
      if (!coarsePointer()) box.focus();
    });
  };

  // The mirror's skill picker over the first prompt. No session exists yet, so the list is
  // what this kind would see in this working copy (and subdir); a worktree launch is answered
  // from this copy's tree, as the worktree is only created by the launch.
  const skillPicker = useSkillPicker({
    source: { key: [repo, kind, subdir].join("\u0000"), load: () => repoSkills(repo, kind, subdir) },
    agent: agentOf(kind),
    managed: driverManaged && !!agentOf(kind).managedDriver,
    draft: prompt,
    setDraft: setPrompt,
    setHistIdx: () => {},
    inputRef: textRef,
    // No working copy to read skills from, so a home launch offers none (and no slash list).
    composerLocked: busy || repoLess,
  });

  // start fires the launch. `resolveCollision` is the conflict panel's re-run: the
  // typed name turned out to exist, so check THAT branch out instead of creating it.
  // Existing-branch mode arrives here already resolved, with a branch picked from the list.
  // `place` is the answer to the busy-space question: "new" starts in a new space instead, "here"
  // sends the explicit opt-in. Without one, a pick an agent is running in asks first.
  const start = async (resolveCollision: boolean, place?: "new" | "here") => {
    // Checked here, not only on the button: the send key and the collision retry come in this way.
    // The same gate as the button: the send key and the collision retry come in this way too.
    if (busy || seedLoading || filesStuck || launchBlocked || spaceGone || !canLaunch) return;
    // A continuation never moves to a new space, whatever answers the busy question: its text,
    // lineage and completion callbacks were written for the space it continues.
    if (place === "new" && spaceLocked) return;
    const folder = place === "new" ? "" : spaceFolder;
    // While the question is up only an answer launches: the start button and the send key would
    // otherwise re-send to the same space before the re-read session list says it is busy.
    if (space && folder && !place && busyAsk?.folder === folder) {
      busyAskRef.current?.querySelector<HTMLButtonElement>("button")?.focus();
      return;
    }
    if (space && folder && !place) {
      const running = runningInSpace(useSessionsStore.getState().sessions, folder);
      if (running) {
        setBusyAsk({ folder, who: displayName(running) });
        return;
      }
    }
    setBusyAsk(null);
    if (place === "new") setSpaceFolder("");
    setBusy(true);
    setConflict(null);
    setPolicyErr(null);
    setLaunchUnknown(false);
    const useExisting = existingMode || resolveCollision;
    const wtBase = existingMode ? existingBranch : resolveCollision ? newBranch : base.trim();
    // A create that got no answer at all (the connection dropped) throws: the form must come back
    // with the draft, or the dialog (and the Start hub around a space launch) stays locked.
    let noAnswer = false;
    const sentFolder = folder;
    const r: LaunchResult = await onLaunch({
      kind,
      driver: agentOf(kind).managedDriver ? driver : "",
      // The bedrock route runs on the one Bedrock id typed here, never on the picker's alias: Claude
      // Code would map an alias to an id of its own choosing and walk a fallback ladder on a denial.
      model: ownModel ? routeModel : hasModel ? model : "",
      effort: hasEffort ? resolveEffortOverride(kind, effort, defaults.effort) : "",
      effortChoice: effortUsesSettings && hasEffort ? effort : undefined,
      route: chosenRoute || undefined,
      routeConnection: chosenRoute === "bedrock" && bedrockPick ? bedrockConnection(bedrockPick.id, bedrockRegion) : savedCatalogConnection || catalogConnection || undefined,
      startMode: hasStartMode ? startMode : "normal",
      skipPermissions: hasPermChoice ? skipPerm : undefined,
      prompt: noPrompt ? "" : prompt.trim(),
      title: title.trim(),
      images: canPasteImage && !noPrompt ? images.flatMap((x) => (x.file ? [x.file] : [])) : [],
      worktree,
      subdir: repoLess ? "" : subdir,
      base: worktree ? wtBase : "",
      newBranch: worktree && !useExisting ? newBranch : "",
      useExisting,
      spendCapUsd: hasBudget && budget.trim() && !budgetInvalid ? budgetCap : undefined,
      // An existing space is named by its folder alone; the Agent refuses a name with one.
      space: spaceLaunch ? (folder ? { folder, ...(place === "here" ? { allow_busy: true } : {}) } : { name: spaceName.trim() }) : undefined,
    }).catch(() => {
      noAnswer = true;
      return { ok: false };
    });
    if (r?.ok) {
      if (onBedrock && bedrockPick) rememberBedrockModel(bedrockPick.id, bedrockModel.trim());
      else if (provided) rememberBedrockModel(provided.route, providedModel);
      // Only a registered full id of an agent whose row shows recents: a tier alias would push the
      // registered ones out of the three slots, and a live catalog never reads the list.
      else if (hasModel && !agentOf(kind).caps.liveModels && !isTierAlias(model)) rememberRecentModel(kind, model);
      // Clear this form once delivery succeeds or recovery moves to a memo or retry form.
      // An unsuccessful launch leaves the fields here for the next attempt.
      if (!r.incomplete || r.incomplete.saved || r.incomplete.held) {
        if (shared?.clearAfterLaunch) shared.clearAfterLaunch();
        else if (!noPrompt && (!repo || launchDraftStillClaimed(repo, draftClaim.current))) {
          clearPromptDraft();
          attach.clear();
        }
      }
      // onClose leaves a hub that a newer opening took over on screen: it must not stay locked.
      setBusy(false);
      onClose();
      return;
    }
    setBusy(false);
    if (r?.spaceGone && sentFolder) setRefusedFolder(sentFolder);
    // The list this form read was stale: ask the same question with the Agent's answer.
    if (r?.spaceBusy && sentFolder) {
      // The Agent's display name is the current one; the list may predate a rename. An older
      // Agent sends none, and the list stands in.
      const known = useSessionsStore.getState().sessions.find((s) => s.name === r.spaceBusy!.session);
      setBusyAsk({ folder: sentFolder, who: r.spaceBusy.display || (known ? displayName(known) : r.spaceBusy.session) });
    }
    if (noAnswer) setLaunchUnknown(true);
    // The policy refused it: what the dialog offers may be out of date, so ask the Agent again.
    if (r?.policy) {
      setPolicyErr(r.policy);
      void access.refresh?.();
    }
    setConflict(r?.conflict ?? null);
    setConflictWt(r?.worktree || "");
    setConflictBranch(newBranch);
    // The conflict panel and its fix button live inside the location section — a collapsed one
    // would swallow the only explanation for why the launch didn't happen.
    if (r?.conflict) setPlaceOpen(true);
    // The picked branch was taken between listing it and launching — drop the cached
    // list so a reopen of the picker shows who holds it now.
    if (r?.conflict === "in_use") setBranches(null);
  };
  const submit = () => void start(false);
  // The launch button names what it will run with: "Start with Claude Code · Opus".
  const modelShown = ownModel
    ? routeModel
    : hasModel
      ? model
        ? shortModelLabel(modelOptions?.find(([v]) => v === model)?.[1] ?? model)
        : requiresConcreteModel(kind)
          ? ""
          : tr("launch.strip.model_default")
      : "";
  const [launchBtnRef, narrowLabel] = useNarrowLaunchLabel();
  const runWith = kinds.length ? [kindDisplayName(kind), modelShown].filter(Boolean).join(" · ") : "";
  // The tooltip always carries the full sentence, whichever label the button shows.
  const fullLabel = runWith
    ? tr(spaceLaunch ? (spaceFolder ? "start.space_launch_existing_with" : "start.space_launch_with") : worktree ? "launch.start_worktree_with" : "launch.start_with", { what: runWith })
    : undefined;
  const [policyErr, setPolicyErr] = useState<PolicyRefusal | null>(null);
  const [launchUnknown, setLaunchUnknown] = useState(false);
  // Files the picked agent cannot take: launching would drop them from the draft unsent, so the
  // launch waits until they are removed or an agent that takes them is picked. Only a shared
  // draft can hold them; a dialog's own draft drops them on the switch.
  const filesStuck = !noPrompt && !canPasteImage && images.length > 0;
  // Existing-branch mode is only launchable once a branch is picked.
  // A kind that requires a concrete model (lcpp) with none resolved yet — the catalog is
  // still loading, or came back empty — must not launch with an empty model (docs/log/109).
  const modelPending = hasModel && requiresConcreteModel(kind) && !model;
  const canLaunch = !(coordinator && (coordinator.blocked || (!noPrompt && !prompt.trim() && !images.length))) && kinds.includes(kind) && !!access.kinds && !routeMissing && !pickedExhausted && (!existingMode || !!existingBranch) && !modelPending && !budgetInvalid && !seedLoading && !bedrockBlocked && !routeModelBlocked && !oldCatalogConnection && !prefsLoading && !choiceSettling && !launchBlocked && !filesStuck && !spaceGone;
  // Updated in the commit that changes the gate, not after it: a composer's send key pressed
  // between that commit and a passive effect would otherwise run the previous render's closure,
  // whose gate was still open.
  useLayoutEffect(() => {
    if (submitRef) submitRef.current = () => canLaunch && submit();
  });

  // Follow the shared composer send-key setting: Ctrl/⌘+Enter (default), or
  // Enter with Shift+Enter reserved for a newline.
  const onKey = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (skillPicker.handleKeyDown(e)) return; // an open skill list takes ↑↓/Enter/Tab/Esc
    if (e.key !== "Enter" || e.nativeEvent.isComposing) return;
    const mod = e.metaKey || e.ctrlKey;
    const submitWithKey = settings.mirrorSend !== "enter" ? mod : !e.shiftKey && !mod;
    if (submitWithKey) {
      e.preventDefault();
      submit();
    }
  };

  const unknownNote = (
    <div className="ui-field-hint ui-field-hint--warn" role="alert">
      {tr("launch.result_unknown")}
    </div>
  );
  // The blocks of the form, laid out below for a dialog or for the hub's space section.
  // The "run with" strip (ADR 0142 decision 7, dated note): agent and route on line 1, the model on
  // line 2, so what a launch will run with stands under the prompt rather than inside Details.
  // Everything that stops a launch for one of these choices is explained here, never behind a fold.
  const routeProblem = prefsLoading || choiceSettling || savedUnusable || routeMissing || !!pickedExhausted || bedrockBlocked || routeModelBlocked || oldCatalogConnection;
  // What blocks the launch on the current choice, most basic first; "" when nothing does. A saved
  // default route that cannot be used is not one of them: the member may pick another route.
  const blockingKey =
    oldCatalogConnection || (chooseCatalogConnection && agentOf(kind).routeScopedModels && !chosenRoute)
      ? "launch.route_connection_changed"
      : prefsLoading || choiceSettling
      ? "launch.route_loading"
      : pickedExhausted
        ? "launch.route_used_up"
      : routeMissing
        ? noRouteToName
          ? "launch.route_default_change"
          : "launch.route_required_hint"
        : !(bedrockBlocked || routeModelBlocked)
          ? ""
          : chosenRoute === "bedrock" && !regionOk(bedrockRegion)
            ? "launch.bedrock_region_invalid"
            : bedrockModelBad
              ? "launch.bedrock_model_invalid"
              : noneAffordable
                ? "launch.provided_none_affordable"
                : "launch.bedrock_model_needed";
  // What the route chip says is wrong: the saved default's warning first, then what blocks. A
  // used-up route says when it resets, the saved default's too.
  const blockingText = (key: string) =>
    pickedExhausted && key === "launch.route_used_up" ? tr(key as never, { reset: resetAt(pickedExhausted) }) : tr(key as never);
  const routeWhy =
    prefsLoading || choiceSettling
      ? tr("launch.route_loading")
      : pickedExhausted
        ? // With no route left to name, the reset time alone would not say what to do meanwhile.
          tr("launch.route_used_up", { reset: resetAt(pickedExhausted) }) + (noRouteToName ? ` ${tr("launch.route_default_change")}` : "")
        : savedUnusable
          ? tr(noRouteToName ? "launch.route_default_change" : "launch.route_default_unusable")
          : blockingText(blockingKey || "launch.bedrock_model_needed");
  // Why the collision retry is disabled, when it is the strip's choices that stop the launch; other
  // blockers (a bad budget, …) have their own place and no hint here.
  const retryWhy = !canLaunch && !!kinds.length && blockingKey ? blockingText(blockingKey) : null;
  const routeLabel = chosenRoute || pickedExhausted ? tr(("cred.route." + (chosenRoute || pickedExhausted!.route)) as never) : emptyOffered ? tr("launch.route_default_short") : tr("launch.route_choose");
  const routeStrip =
    (routeOptions.length > 0 || routeMissing || exhausted.length > 0) && !!kinds.length
      ? {
          label: routeLabel,
          custom: !!chosenRoute,
          problem: routeProblem,
          panel: (
            <div className="ui-field">
              <FieldLabel as="span" info={tr("launch.route_hint")}>{tr("launch.field.route")}</FieldLabel>
              <select
                value={pickedExhausted?.route ?? chosenRoute}
                aria-invalid={routeMissing || !!pickedExhausted || undefined}
                onChange={(e) => {
                  mark("route");
                  setRoute(e.target.value);
                  setPolicyErr(null);
                  setChooseCatalogConnection(false);
                  // What was dropped for the old route no longer applies; a new drop sets it again.
                  setModelNotice("");
                }}
              >
                {emptyOffered ? (
                  !savedUsedUp && <option value="">{tr("launch.route_default")}</option>
                ) : (
                  <option value="" disabled>
                    {tr("launch.route_choose")}
                  </option>
                )}
                {routeOptions.map((r) => {
                  const held = routeUsable(live, r);
                  return (
                    <option key={r} value={r} disabled={!held}>
                      {tr(("cred.route." + r) as never)}
                      {held ? "" : ` — ${tr("launch.route_no_key")}`}
                    </option>
                  );
                })}
                {exhausted.map((p) => (
                  <option key={p.route} value={p.route} disabled>
                    {tr(("cred.route." + p.route) as never)} — {tr("launch.route_used_up_short", { reset: resetAt(p) })}
                  </option>
                ))}
              </select>
              {someNoKey && (
                <span className="ui-field-hint launch-route-nokey">
                  {tr("launch.route_no_key_hint")}{" "}
                  <button type="button" className="linklike" onClick={() => useSettingsUI.getState().openSettings("credentials", { target: kind })}>
                    {tr("agents.runs_on_link")}
                  </button>
                </span>
              )}
            </div>
          ),
        }
      : null;
  // A harness whose only way to run was a used-up route is not offered at all; say why, or it
  // disappears from the dialog with no explanation. The held kind already says so under its route.
  const goneUsedUp = usedUpKinds(access.kinds).filter(
    (u) => !kinds.includes(u.kind) && !(u.kind === kind && pickedExhausted && kinds.length),
  );
  const noAgentsNote = !settling && access.kinds && access.allOff ? (
    <OwnSettingsLine hidden line="launch.all_off_line" onReset={() => access.refresh?.()} />
  ) : !settling && access.kinds && !access.noRoute && goneUsedUp.length ? null : (
    // Above: with a used-up route to name, "authenticate one" would give the wrong reason.
    <div className="muted launch-noagents" data-testid="launch-noagents">
      {tr(settling ? "launch.agents_checking" : !access.kinds ? "launch.policy.policy_unconfirmed" : access.noRoute ? "launch.no_route_line" : "launch.agents_none")}
    </div>
  );
  const stripBelow = (
    <>
      <UsedUpKindHints usedUp={goneUsedUp} />
      {policyErr && (
        <div className="ui-field-hint ui-field-hint--warn launch-policy-err" role="alert">
          {tr(policyRefusalKey(policyErr))}
        </div>
      )}
      {chosenRoute === "bedrock" && bedrockPick && (
        <div className="ui-field">
          <FieldLabel as="span" info={tr("launch.bedrock_hint")}>{tr("launch.field.bedrock_profile")}</FieldLabel>
          <select value={bedrockPick.id} onChange={(e) => setBedrockProfile(e.target.value)}>
            {modelRouteProfiles!.map((p) => (
              <option key={p.id} value={p.id}>
                {p.region ? `${p.label} (${p.region})` : p.label}
              </option>
            ))}
          </select>
          <input {...NO_AUTOFILL}
            type="text"
            value={bedrockRegion}
            placeholder={bedrockPick.region || tr("launch.bedrock_region_placeholder")}
            aria-label={tr("launch.field.bedrock_region")}
            aria-invalid={!regionOk(bedrockRegion) || undefined}
            onChange={(e) => setBedrockRegion(e.target.value)}
          />
          {!regionOk(bedrockRegion) && <span className="ui-field-hint ui-field-hint--warn" role="alert">{tr("launch.bedrock_region_invalid")}</span>}
        </div>
      )}
      {provided && (
        <div className="ui-field">
          <FieldLabel as="span" info={tr("launch.provided_model_hint")}>{tr("launch.field.bedrock_model")}</FieldLabel>
          <select
            value={providedModel}
            aria-label={tr("launch.field.bedrock_model")}
            aria-invalid={noneAffordable || undefined}
            onChange={(e) => setProvidedModels((m) => ({ ...m, [provided.route]: e.target.value }))}
          >
            {noneAffordable && (
              <option value="" disabled>
                {tr("launch.provided_no_model")}
              </option>
            )}
            {provided.models.map((id) => {
              const min = unaffordableMin(provided, id);
              return (
                <option key={id} value={id} disabled={min !== undefined}>
                  {id}
                  {min === undefined ? "" : ` — ${tr("launch.provided_model_needs", { amount: usd(min) })}`}
                </option>
              );
            })}
          </select>
          <span className="ui-field-hint launch-provided-budget">
            {tr("launch.provided_remaining", { amount: usd(provided.remainingMicro), reset: resetAt(provided) })}
          </span>
        </div>
      )}
      {onBedrock && (
        <div className="ui-field">
          <FieldLabel as="span" info={tr("launch.bedrock_model_hint")}>{tr("launch.field.bedrock_model")}</FieldLabel>
          <input
            type="text"
            value={bedrockModel}
            placeholder="us.anthropic.claude-opus-4-6-v1" // model-id-lint:allow an example of the id form; it chooses no model
            aria-label={tr("launch.field.bedrock_model")}
            aria-invalid={(bedrockModelBad && bedrockModel.trim() !== "") || undefined}
            spellCheck={false}
            autoCapitalize="off"
            {...NO_AUTOFILL}
            onChange={(e) => {
              const v = e.target.value;
              setBedrockModels((m) => ({ ...m, [bedrockPick!.id]: v }));
            }}
          />
          {bedrockModelBad && bedrockModel.trim() !== "" && <span className="ui-field-hint ui-field-hint--warn" role="alert">{tr("launch.bedrock_model_invalid")}</span>}
        </div>
      )}
      {modelPending && !!kinds.length && !(catalogSettled && !(modelOptions ?? []).some(([v]) => v)) && (
        <span className="ui-field-hint ui-field-hint--warn run-strip-why" role="status">
          {tr("launch.strip.model_required")}
        </span>
      )}
      {modelNotice && (
        <span className="ui-field-hint run-strip-notice" role="status">
          {tr("launch.strip.model_fallback", { model: modelNotice })}
        </span>
      )}
      <ClaudeExpiredHint kind={kind} expired={claudeLoginGone} />
      {agentOf(kind).savedLaunchDefaults && hasModel && !ownModel && !(existingMode && !existingBranch) && (
        <CodexSavedDefaultHint
          kind={kind}
          model={model}
          effort={hasEffort ? resolveEffortOverride(kind, effort, defaults.effort) : ""}
          at={
            spaceLaunch
              ? spaceFolder
                ? { space: spaceFolder }
                : { newSpace: true }
              : home
                ? {}
                : {
                    repo,
                    subdir,
                    worktree: worktree
                      ? { ref: existingMode ? existingBranch : retryExisting ? newBranch : base.trim(), existing: existingMode || retryExisting, branch: newBranch }
                      : undefined,
                  }
          }
        />
      )}
    </>
  );
  const agentBlock = (
    <RunWithStrip
      kinds={kinds}
      kind={kind}
      onPickKind={(k) => {
        // A model picked by hand belongs to the agent it was picked for; say it was dropped.
        const dropped = k !== kind && dirty.current.has("model") ? model : "";
        pickKindByHand(k);
        setModelNotice(dropped);
      }}
      noAgents={noAgentsNote}
      route={routeStrip}
      why={routeProblem && !!kinds.length ? routeWhy : null}
      below={stripBelow}
      disabled={busy}
      model={
        hasModel && !ownModel && kinds.length > 0 ? (
          <RunModelRow
            kind={kind}
            model={model}
            filter={modelFilter}
            catalogRoute={catalogRoute}
            onChange={(next) => {
              mark("model");
              setModel(next);
              setEffort("");
              setModelNotice("");
            }}
          />
        ) : null
      }
    />
  );
  const promptBlock = (
    <>
        {/* First prompt (optional), the first thing in the dialog. Initial focus is applied by the
            useEffect above (preventScroll instead of the autoFocus attribute, and never on a
            touch device). */}
        <div className="ui-field launch-prompt-field">
          {skillPicker.listVisible && (
            <SkillList
              popRef={skillPicker.popRef}
              selRef={skillPicker.selRef}
              passive={skillPicker.passive}
              skills={skillPicker.skills}
              items={skillPicker.items}
              more={skillPicker.more}
              trigger={skillPicker.trigger}
              sel={skillPicker.sel}
              query={skillPicker.query}
              onHover={skillPicker.setSel}
              onPick={skillPicker.pick}
              onMore={skillPicker.unfold}
            />
          )}
          <FieldLabel
            as="span"
            rowClassName="launch-prompt-label"
            info={(coordinator ? "" : tr("launch.first_prompt_empty") + " ") + tr("launch.first_prompt_note") + (canPasteImage ? " " + tr("launch.attach_note") : "")}
            trailing={
            <span className="launch-prompt-tools">
              {/* + attach: the paste-less path. Mobile keyboards can't paste images into
                  a <textarea {...NO_AUTOFILL}>, so a phone can only attach through this picker. Any file
                  type, like the mirror composer's picker. */}
              {canPasteImage && (
                <>
                  <input
                    ref={fileRef}
                    type="file"
                    multiple
                    hidden
                    onChange={(e) => {
                      const files = Array.from(e.target.files || []);
                      e.target.value = ""; // allow re-picking the same file
                      addFiles(files);
                    }}
                  />
                  <button
                    type="button"
                    className="ghost launch-attach-btn"
                    title={tr("launch.attach_file")}
                    onClick={() => fileRef.current?.click()}
                  >
                    <Icon name="add" />
                  </button>
                </>
              )}
              {!fromDraft && (
                <button
                  type="button"
                  className="ghost launch-stash-btn"
                  title={tr("launch.stash_to_memo_hint")}
                  aria-label={tr("launch.stash_to_memo")}
                  disabled={!canStash}
                  onClick={() => void stashDraft()}
                >
                  <Icon name={stash === "busy" ? "loading" : "save"} spin={stash === "busy"} />
                  <span className="launch-stash-label">{tr("launch.stash_to_memo")}</span>
                </button>
              )}
              <PromptTemplateButton btnRef={tmplBtnRef} open={tmplOpen} disabled={busy} onToggle={() => setTmplOpen((o) => !o)} />
              {skillPicker.canSkills && !repoLess && (
                <SkillButton
                  btnRef={skillPicker.btnRef}
                  open={skillPicker.listVisible}
                  disabled={busy}
                  trigger={skillPicker.trigger}
                  onToggle={skillPicker.toggleFromButton}
                />
              )}
            </span>
            }
          >
            {tr(coordinator ? "launch.first_task" : "launch.first_prompt")}
          </FieldLabel>
          {/* In the flow, between the label row and the box: the dialog body scrolls, and an
              absolutely placed panel this tall was cut off at its bottom edge. */}
          {tmplOpen && (
            <PromptTemplatePopover
              repo={repo}
              fileItems={fileItems}
              expand={expand}
              hasText={!!prompt.trim()}
              btnRef={tmplBtnRef}
              onInsert={insertTemplate}
              onClose={() => setTmplOpen(false)}
            />
          )}
          {stash && stash !== "busy" && (
            <div className={"launch-stash-note" + (stash === "done" ? "" : " launch-stash-note--warn")} role="status">
              {tr(`launch.stash_${stash}`)}
            </div>
          )}
          {seedMissing + (shared?.missing ?? 0) > 0 && (
            <div className="launch-stash-note launch-stash-note--warn" role="status">
              {tr("launch.memo_attach_missing", { count: seedMissing + (shared?.missing ?? 0) })}
            </div>
          )}
          <AttachChips attachments={images} pasting={seedLoading} onRemove={removeFile} onOpen={setZoom} />
          {/* Rendered inside the Modal's panel (the portal keeps the React tree), so a click on
              the lightbox's backdrop stops at the panel instead of also closing the dialog. */}
          {zoom &&
            createPortal(<ImageLightbox src={zoom} className="over-modal" onClose={() => setZoom(null)} />, document.body)}
          <textarea {...NO_AUTOFILL}
            ref={textRef}
            value={prompt}
            readOnly={busy}
            onChange={(e) => {
              setPrompt(e.target.value);
              skillPicker.trackTyping(e.target.value, e.target.selectionStart ?? e.target.value.length);
            }}
            onSelect={(e) => skillPicker.trackCaret(e.currentTarget.value, e.currentTarget.selectionStart ?? 0)}
            onKeyDown={onKey}
            onPaste={onPaste}
            onDragOver={onDragOver}
            onDrop={onDrop}
            rows={4}
            placeholder={tr(coordinator ? "launch.first_task_ph" : "launch.first_prompt_ph")}
          />
          {!space && agentBlock}
          {filesStuck && <span className="ui-field-hint ui-field-hint--warn" role="status">{tr("launch.attach_not_taken")}</span>}
        </div>

    </>
  );
  const locationBlock = (
    <>
        {/* Location: an isolated worktree (the default) or directly in this copy. A worktree
            row has no choice (it launches inside that worktree), so it is a one-line note
            rather than a collapsible section. */}
        {newSpace ? (
          <div className="ui-field">
            <span className="ui-field-label">{tr("launch.field.location")}</span>
            <span className="ui-field-hint">
              <Trans k="start.space_note" components={[<code />]} />
            </span>
          </div>
        ) : home ? (
          <div className="ui-field">
            <span className="ui-field-label">{tr("launch.field.location")}</span>
            <span className="ui-field-hint">
              {coordinator ? coordinator.place : <Trans k="start.home_note" components={[<code />]} />}
            </span>
          </div>
        ) : !allowWorktree ? (
          <>
            <div className="ui-field">
              <span className="ui-field-label">{tr("launch.field.location")}</span>
              <span className="ui-field-hint">
                {isSvn ? (
                  tr("launch.svn_direct_note")
                ) : isUnborn ? (
                  tr("launch.unborn_direct_note")
                ) : (
                  <Trans k="launch.worktree_direct_note" vars={{ branch: branch || tr("launch.current_wc") }} components={[<code />]} />
                )}
              </span>
            </div>
            {/* Working directory: narrow the launch to a folder under the repository (the
                default is its root). */}
            <div className="ui-field">
              <FieldLabel as="span" info={tr("launch.subdir_hint")}>{tr("launch.field.subdir")}</FieldLabel>
              <SubdirPicker repo={repo} value={subdir} onChange={setSubdir} />
            </div>
          </>
        ) : (
        <LaunchSection
          label={tr("launch.field.location")}
          summary={placeWarned ? placeSummary + " · " + tr("launch.sum.branch_warn") : placeSummary}
          warn={(existingMode && !existingBranch) || placeWarned}
          open={placeOpen}
          onToggle={() => toggleSection("place", placeOpen, setPlaceOpen)}
        >
            <div className="ui-field">
            <div className="ui-seg launch-seg">
              <button type="button" className={"seg-btn" + (worktree ? " seg-btn--active" : "")} onClick={() => setWorktree(true)}>
                <Icon name="repo-forked" /> {tr("launch.new_worktree")}
                <span className="seg-sub">{tr("launch.new_worktree_sub")}</span>
              </button>
              <button type="button" className={"seg-btn" + (!worktree ? " seg-btn--active" : "")} onClick={() => setWorktree(false)}>
                <Icon name="repo" /> {tr("launch.direct_here")}
                <span className="seg-sub">{tr("launch.direct_here_sub", { branch: branch || tr("launch.wc") })}</span>
              </button>
            </div>
            {/* Working directory: narrow the launch to a folder under the repository (the
                default is its root). For a worktree launch it is the same relative path inside
                the newly created worktree. */}
            <div className="ui-field">
              <FieldLabel as="span" info={worktree ? tr("launch.subdir_wt_hint") : tr("launch.subdir_hint")}>{tr("launch.field.subdir")}</FieldLabel>
              <SubdirPicker repo={repo} value={subdir} onChange={setSubdir} />
            </div>
            {worktree && (
              <>
                {/* Branch: create a new one, or use an existing branch as it is. */}
                <div className="ui-field">
                  <span className="ui-field-label">{tr("launch.field.branch")}</span>
                  <div className="ui-seg launch-seg">
                    <button
                      type="button"
                      className={"seg-btn" + (branchMode === "new" ? " seg-btn--active" : "")}
                      onClick={() => {
                        setBranchMode("new");
                        setConflict(null);
                      }}
                    >
                      <Icon name="git-branch" /> {tr("launch.branch_new")}
                      <span className="seg-sub">{tr("launch.branch_new_sub")}</span>
                    </button>
                    <button
                      type="button"
                      className={"seg-btn" + (branchMode === "existing" ? " seg-btn--active" : "")}
                      onClick={() => {
                        setBranchMode("existing");
                        setConflict(null);
                      }}
                    >
                      <Icon name="git-commit" /> {tr("launch.branch_existing")}
                      <span className="seg-sub">{tr("launch.branch_existing_sub")}</span>
                    </button>
                  </div>
                </div>
                {branchMode === "new" ? (
                  <>
                    <div className="ui-field">
                      <FieldLabel htmlFor="launch-base-branch" info={tr("launch.base_origin_note")}>{tr("launch.base_branch")}</FieldLabel>
                      <input {...NO_AUTOFILL}
                        id="launch-base-branch"
                        value={base}
                        onChange={(e) => {
                          naming.touchBase();
                          setBase(e.target.value);
                        }}
                        placeholder={branch || tr("launch.base_default")}
                      />
                      {/* The base point is aligned to origin's tip (the Agent's
                          fastForwardNewWorktreeToOrigin); the note behind ⓘ says so. */}
                      {/* A base the rules picked says which rule, so develop is never a surprise. */}
                      {naming.baseSource && (
                        <span className="ui-field-hint launch-base-source">
                          {tr("launch.base_source")} <code>{naming.baseSource}</code>
                        </span>
                      )}
                    </div>
                    <label className="ui-field">
                      <span className="ui-field-label">{tr("launch.branch_name")}</span>
                      <input {...NO_AUTOFILL}
                        value={branchName}
                        onChange={(e) => {
                          naming.touchName();
                          setBranchName(e.target.value);
                          setConflict(null);
                        }}
                        placeholder={tr("launch.branch_ph")}
                      />
                      {naming.provisional && <span className="ui-field-hint launch-branch-provisional">{tr("launch.branch_provisional")}</span>}
                    </label>
                    {/* Advisory only (decision 8): nothing here stops the launch. */}
                    {naming.warnings.length > 0 && (
                      <ul className="launch-branch-warns" role="status">
                        {naming.warnings.map((w) => (
                          <li key={w.code + w.message} title={w.message}>
                            <Icon name="warning" /> {warningText(w)}
                          </li>
                        ))}
                      </ul>
                    )}
                    {/* Offered, never done by itself (decision 9): origin has develop and the
                        repository declares nothing, so the base is still the current branch. */}
                    {naming.resolved?.gitflow === "suggest" && (
                      <div className="launch-gitflow-suggest">
                        <span className="ui-field-hint">{tr("launch.gitflow_suggest")}</span>
                        <Button small icon="git-branch" onClick={() => setGitflowOpen(true)}>
                          {tr("launch.gitflow_open")}
                        </Button>
                      </div>
                    )}
                    {bitbucketPending(naming.resolved?.sources) && (
                      <div>
                        <Button small icon={naming.rereading ? "loading" : "refresh"} disabled={naming.rereading} onClick={naming.reread}>
                          {tr("launch.branch_reread")}
                        </Button>
                      </div>
                    )}
                  </>
                ) : (
                  <div className="ui-field">
                    <span className="ui-field-label">{tr("launch.pick_branch")}</span>
                    <BranchList
                      branches={listedBranches}
                      selected={existingBranch}
                      onPick={(name) => {
                        setExistingBranch(name);
                        setConflict(null);
                      }}
                    />
                  </div>
                )}
                <span className="ui-field-hint">
                  {folder ? (
                    <Trans k="launch.wc_created_note" vars={{ folder }} components={[<code />]} />
                  ) : existingMode ? (
                    tr("launch.branch_pick_note")
                  ) : (
                    tr("launch.branch_empty_note")
                  )}
                </span>
                {conflict && (
                  <div className="launch-conflict">
                    {conflict === "in_use" ? (
                      // Not a naming clash: git holds a branch in one working copy at a
                      // time, so the only way forward is that copy (or another branch).
                      <span>
                        <Trans
                          k="launch.branch_in_use"
                          vars={{ branch: existingMode ? existingBranch : newBranch, folder: conflictWt }}
                          components={[<code />, <code />]}
                        />
                      </span>
                    ) : ownBase ? (
                      <span>
                        <Trans k="launch.branch_name_taken" vars={{ branch: newBranch }} components={[<code />]} />
                      </span>
                    ) : conflict === "local" ? (
                      <span>
                        <Trans k="launch.local_branch_exists" vars={{ branch: newBranch }} components={[<code />]} />
                      </span>
                    ) : (
                      <span>
                        <Trans k="launch.remote_branch_exists" vars={{ branch: newBranch }} components={[<code />]} />
                      </span>
                    )}
                    {/* Both collisions resolve the same way — check the existing branch
                        out instead of forking a divergent one. A LOCAL clash used to
                        dead-end here even though the worktree path handles it fine. */}
                    {(conflict === "local" || conflict === "remote") && !ownBase && (
                      <>
                        {/* The same gate as the start button: start() ignores the click while the
                            launch is blocked, so the button must not look usable. The strip says
                            why when the block is on its choices. */}
                        <Button
                          small
                          icon="git-branch"
                          disabled={busy || !canLaunch}
                          title={retryWhy ?? undefined}
                          onClick={() => void start(true)}
                        >
                          {tr("launch.work_existing_branch")}
                        </Button>
                        {retryWhy && <span className="ui-field-hint">{retryWhy}</span>}
                      </>
                    )}
                  </div>
                )}
              </>
            )}
            </div>
        </LaunchSection>
        )}

    </>
  );
  const advBody = (
    <>
          {/* Driver (docs/log/27 P2/P3): shown only for kinds that support managed. The default
              is managed (shared runtime, paneless, low memory). CLI (TUI) is an explicit memory
              trade-off (one TUI process per session) for people who need terminal access.
              terminalDriver === false (lcpp, ADR 0093 決定 2) additionally means there is no
              Terminal (CLI) choice to offer at all — driver stays "managed" unconditionally,
              set once at mount/kind-change (see setDriver above), so skipping the toggle here
              cannot leave a stale "" driver behind. */}
          {!coordinator && agentOf(kind).managedDriver && agentOf(kind).terminalDriver !== false && (
            <div className="ui-field">
              <span className="ui-field-label">{tr("launch.field.driver")}</span>
              <div className="ui-seg launch-seg">
                <button
                  type="button"
                  className={"seg-btn" + (driver === "managed" ? " seg-btn--active" : "")}
                  onClick={() => {
                    mark("driver");
                    setDriverPick("managed");
                  }}
                >
                  <Icon name="server-process" /> {tr("launch.driver_managed")}
                  <span className="seg-sub">{tr("launch.driver_managed_sub")}</span>
                </button>
                <button
                  type="button"
                  className={"seg-btn" + (driver !== "managed" ? " seg-btn--active" : "")}
                  onClick={() => {
                    mark("driver");
                    setDriverPick("");
                  }}
                >
                  <Icon name="terminal" /> {tr("launch.driver_terminal")}
                  <span className="seg-sub">
                    {tr("launch.tui_note", { cost: tr("common.approx", { v: agentOf(kind).tuiMemoryCost }) })}
                  </span>
                </button>
              </div>
            </div>
          )}

          {(hasEffort || hasStartMode || hasPermChoice) && (
            <div className="ui-field-row">
              {hasEffort && (
                <div className="ui-field">
                  <FieldLabel as="span" info={tr(effortUsesSettings ? "launch.field.effort_setting_hint" : "launch.field.effort_hint")}>{tr("launch.field.effort")}</FieldLabel>
                  <EffortPicker kind={kind} model={model} effort={effort} emptyLabel={effortSettingLabel} onChange={(v) => {
                    mark("effort");
                    setEffort(v);
                  }} />
                </div>
              )}
              {hasStartMode && (
                <div className="ui-field">
                  <FieldLabel as="span" info={tr("launch.plan_hint")}>{tr("launch.field.start_mode")}</FieldLabel>
                  <select value={startMode} onChange={(e) => {
                    mark("startMode");
                    setStartMode(e.target.value === "plan" ? "plan" : "normal");
                  }}>
                    <option value="normal">{nonPlanModeLabel(kind, skipPermEffective) || tr("launch.mode_normal")}</option>
                    <option value="plan">Plan</option>
                  </select>
                </div>
              )}
              {hasPermChoice && (
                <div className="ui-field">
                  <FieldLabel as="span" info={tr("launch.perm_hint")}>{tr("launch.field.permissions")}</FieldLabel>
                  <select
                    value={skipPermEffective ? "skip" : "ask"}
                    onChange={(e) => {
                      mark("perm");
                      setSkipPerm(e.target.value === "skip");
                    }}
                  >
                    <option value="skip">{tr("launch.perm_skip")}</option>
                    <option value="ask">{tr("launch.perm_ask")}</option>
                  </select>
                </div>
              )}
            </div>
          )}

          <div className="ui-field">
            <FieldLabel as="span" info={tr("launch.title_empty")}>{tr("launch.field.title")}</FieldLabel>
            <input {...NO_AUTOFILL}
              value={title}
              maxLength={SESSION_TITLE_MAX}
              onChange={(e) => setTitle(e.target.value)}
              placeholder={tr("launch.title_ph")}
            />
          </div>
          {hasBudget && (
            <div className="ui-field">
              <FieldLabel as="span" info={tr("launch.budget_hint")}>{tr("launch.field.budget")}</FieldLabel>
              <input {...NO_AUTOFILL}
                value={budget}
                inputMode="decimal"
                onChange={(e) => {
                  mark("budget");
                  setBudget(e.target.value);
                }}
                aria-invalid={budgetInvalid || undefined}
                placeholder={
                  settings.sessionSpendCapUsd > 0
                    ? tr("launch.budget_ph_default", { v: "$" + settings.sessionSpendCapUsd })
                    : tr("launch.budget_ph_none")
                }
              />
              {budgetInvalid && (
                <span className="ui-field-hint ui-field-hint--warn" role="alert">
                  {tr("sess.budget_invalid")}
                </span>
              )}
            </div>
          )}
          {/* A coordinator's execution method is not the member's choice, so not a default to keep. */}
          {!coordinator && <div className="ui-field launch-own-default">
            <FieldLabel
              as="span"
              plain
              info={tr("launch.own_default_hint")}
              trailing={
                <>
                  {ownDefault && (
                    <Button variant="ghost" disabled={ownBusy} onClick={() => void saveOwn(ownLaunch({}))}>
                      {tr("launch.own_default_clear")}
                    </Button>
                  )}
                  {ownState === "saved" && <span className="saved-note">{tr("launch.own_default_saved")}</span>}
                </>
              }
            >
              <Button variant="ghost" disabled={ownBusy || !!ownProblem} onClick={() => void saveOwn(ownBlock)}>
                {tr("launch.own_default_save")}
              </Button>
            </FieldLabel>
            {ownState === "failed" && (
              <span className="ui-field-hint ui-field-hint--warn" role="alert">
                {tr("launch.own_default_failed")}
              </span>
            )}
            {ownProblem && <span className="ui-field-hint ui-field-hint--warn">{tr(("launch.own_default_no_" + ownProblem) as never)}</span>}
          </div>}
    </>
  );

  // Details (ADR 0142 decision 7): what is left after the strip took agent, route and model.
  const detailsParts = advParts;
  // Only an invalid budget is left in here that stops the launch (agent, route and model, with
  // everything that can block on them, are in the strip): never leave it behind the fold.
  const detailsForced = budgetInvalid;
  const detailsShown = detailsOpen || detailsForced;
  const detailsSection = (
    <LaunchSection
      label={tr("start.details")}
      summary={detailsParts.join(" · ")}
      warn={detailsForced}
      open={detailsShown}
      onToggle={() => toggleSection("details", detailsOpen, setDetailsOpen)}
    >
      {advBody}
    </LaunchSection>
  );
  // The Free-plan note does not stop the launch, but every turn of that session would fail, so it
  // sits under Details, in view whether the fold is open or not. One instance, never inside the
  // fold: the body unmounts when folded, and a remounted note starts from no usage reading, which
  // a failed re-read never fills, so the warning would be lost.
  const detailsNotes = <CopilotFreePlanHint kind={kind} model={model} />;

  if (space) {
    return (
      <div className="start-space-form">
        {agentBlock}
        <div className="ui-field">
          <FieldLabel
            as="span"
            info={
              spaceFolder ? (
                <Trans k="start.space_note_existing" vars={{ folder: spaceFolder }} components={[<code />]} />
              ) : (
                <Trans k="start.space_note" components={[<code />]} />
              )
            }
          >
            {tr("start.place")}
          </FieldLabel>
          <div className="start-place">
            <SpacePlacePicker
              folder={spaceFolder}
              onChange={(f) => {
                // Picking the same space again keeps the question; another place drops it.
                if (f !== spaceFolder) setBusyAsk(null);
                setRefusedFolder("");
                setSpaceFolder(f);
              }}
              disabled={busy || spaceLocked}
              gone={spaceGone}
            />
            {!spaceFolder && (
              <input {...NO_AUTOFILL}
                type="text"
                value={spaceName}
                maxLength={SPACE_NAME_MAX}
                readOnly={busy}
                aria-label={tr("start.space_name_label")}
                placeholder={tr("start.space_name_ph")}
                onChange={(e) => setSpaceName(e.target.value)}
              />
            )}
          </div>
          {spaceGone && (
            <span className="ui-field-hint ui-field-hint--warn" role="status">
              {tr(spaceLocked ? "start.space_gone_locked" : "start.space_gone")}
            </span>
          )}
          {asking && (
            <div className="start-space-busy" role="alert" ref={busyAskRef}>
              <span className="ui-field-hint ui-field-hint--warn">{tr("start.space_busy", { who: busyAsk.who })}</span>
              <div className="start-space-busy-actions">
                {!spaceLocked && (
                  <Button variant="primary" autoFocus disabled={busy} onClick={() => void start(false, "new")}>
                    {tr("start.space_busy_new")}
                  </Button>
                )}
                <Button variant={spaceLocked ? "primary" : "default"} autoFocus={spaceLocked} disabled={busy} onClick={() => void start(false, "here")}>
                  {tr("start.space_busy_here")}
                </Button>
              </div>
            </div>
          )}
        </div>
        {filesStuck && <span className="ui-field-hint ui-field-hint--warn" role="status">{tr("launch.attach_not_taken")}</span>}
        {detailsSection}
        {detailsNotes}
        {launchUnknown && unknownNote}
        <div className="start-space-actions">
          <Button ref={launchBtnRef} variant="primary" className="launch-go" icon="play" title={fullLabel} onClick={submit} disabled={busy || !canLaunch || asking}>
            {busy
              ? tr("launch.launching")
              : runWith
                ? tr(narrowLabel ? "launch.start_short" : spaceFolder ? "start.space_launch_existing_with" : "start.space_launch_with", { what: runWith })
                : tr(spaceFolder ? "start.space_launch_existing" : "start.space_launch")}
          </Button>
        </div>
      </div>
    );
  }

  return (
    <>
      {/* What -> where -> details (ADR 0142 decision 7). */}
      <div className="ui-modal-body">
        {notice}
        {!noPrompt && promptBlock}
        {locationBlock}
        {detailsSection}
        {detailsNotes}
        {launchUnknown && unknownNote}
      </div>


      <footer className="ui-modal-foot launch-foot">
        {onBack && (
          <Button variant="ghost" className="launch-back" icon="arrow-left" onClick={onBack} disabled={busy}>
            {tr("launch.back_to_hub")}
          </Button>
        )}
        <Button variant="ghost" onClick={onClose} disabled={busy}>
          {tr("common.cancel")}
        </Button>
        <Button ref={launchBtnRef} variant="primary" className="launch-go" title={fullLabel} onClick={submit} disabled={busy || !canLaunch}>
          {busy && stash !== "busy"
            ? tr("launch.launching")
            : runWith
              ? worktree || spaceLaunch
                ? narrowLabel
                  ? tr("launch.start_short", { what: runWith })
                  : fullLabel
                : tr("launch.start_with", { what: runWith })
              : worktree
                ? tr("launch.start_worktree")
                : tr("launch.launch")}
        </Button>
      </footer>
      {gitflowOpen && <GitflowInitModal repo={repo} onClose={() => setGitflowOpen(false)} onSaved={naming.resolveAgain} />}
    </>
  );
}
