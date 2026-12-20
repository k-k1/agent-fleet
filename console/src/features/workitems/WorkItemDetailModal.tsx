// Work item detail (docs/log/80 §80.8 / §80.20).
//
// The single panel a rail row opens. The row lost its "start" button because forty-one identical
// buttons down the right edge make the rail look like a surface where pressing does something
// (§80.20); the row is information again and the controls live here.
//
// For an issue it shows the fields the CP holds (key/title/state/url/assignee/labels/repo/updated)
// and nothing else. For a PULL REQUEST it also reads the pull request live when it opens
// (§80.24): draft, conflicts, reviews and CI decide whether to pick a review up, and all four
// change between two rail refreshes, so a cached copy of them would be worse than none.
//
// It still does NOT show the body. The CP is not allowed to hold ticket bodies (ADR 0061
// decision 2) and the live read does not fetch one either — it is read inside the session by
// `gh` or the MCP (§80.9). The fields the rail rows also hold (title, state, labels, CI,
// mergeability) are written into the CP's cache by the relay, and the rail re-reads that cache
// (#5501), so the rail and the panel do not disagree; the rest is not stored.
//
// Choosing where to launch (repository, new worktree vs. existing working copy) is folded in here.
// A ticket does not know where its work happens: a GitHub item names a repository but
// not which local copy, and a Jira issue names neither.
//
// Why this is not the start hub: that hub deliberately lists BASE clones only
// ("worktrees are task copies, launched from their tree rows"), and continuing a ticket
// in the worktree it already has is the normal second visit. It is also why this is not
// left to the launch dialog's location section, which offers a new worktree or this copy
// directly but cannot point at a DIFFERENT existing copy.
//
// The answer is handed to the existing LaunchModal (via useLaunchTarget) rather than
// re-implementing any of it — agent, model, prompt, branch and worktree creation all
// stay in one place.
//
// A pull request's start button is a REVIEW button, not a generic launcher: a new worktree
// checks the PR's own head branch out (useLaunchTarget's existingBranch, the same mechanism
// the SCM view's "work on this branch" uses) instead of cutting a fresh branch from it, and
// the seeded prompt says so and asks for a review, not an implementation plan. This only
// fires when the live read actually resolved a head branch; an existing copy the user picked
// by hand is left on whatever branch it already has (§80.24.4).
//
// A GitHub or Bitbucket pull request gets a Merge button for a connection with confirmed merge
// permissions (ADR 0061). Its footer slot stays reserved while the live read determines the gate.
import { useEffect, useId, useMemo, useState, type ReactNode } from "react";
import { Modal } from "../../ui/Modal.tsx";
import { Button } from "../../ui/Button.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { ConfirmDialog } from "../../ui/ConfirmDialog.tsx";
import { t, useT } from "../../lib/i18n/index.ts";
import { errText } from "../../core/api/client.ts";
import type { Repo } from "../repos/store.ts";
import { workItemDetail, workItemMerge } from "./api.ts";
import { useWorkItemStore } from "./store.ts";
import { pushHealthy } from "../../core/push/events.ts";
import { LabelBadge } from "./LabelBadge.tsx";
import { AddToAutoRunDialog } from "../memo/AddToAutoRunDialog.tsx";
import type { ResolvedSessionRef } from "./sessionRefs.ts";
import { linkPRState } from "../sessions/sessionLinks.ts";

const CLOSE_SOURCE_KEY = "af.merge-close-source";

/** The last confirmed "Close source branch" choice of this browser, or null when none is stored. */
function loadCloseSource(): boolean | null {
  try {
    const v = localStorage.getItem(CLOSE_SOURCE_KEY);
    return v === "true" ? true : v === "false" ? false : null;
  } catch {
    return null; // private mode: the preference is auxiliary, fall back to the PR's own flag
  }
}

function saveCloseSource(v: boolean) {
  try {
    localStorage.setItem(CLOSE_SOURCE_KEY, String(v));
  } catch {
    // storage unavailable or full: the merge itself must not be affected
  }
}
import {
  BITBUCKET_MERGE_BLOCKER_LABELS,
  canComment,
  canReadLive,
  checksText,
  keepChecksOverPartial,
  detailStateLabel,
  checksTone,
  fullLocal,
  mergeGate,
  checksPending,
  CHECKS_RECHECK_DELAYS_MS,
  mergePending,
  MERGE_PROVIDERS,
  MERGE_RECHECK_DELAYS_MS,
  PROVIDER_NAMES,
  readMergeResult,
  readWorkItemDetail,
  relTime,
  repoMapProject,
  repoMapScope,
  reportSessions,
  reviewCounts,
  stateBadge,
  stateLabel,
  stateTone,
  workItemIcon,
  type LaunchRepoSource,
  type WorkItem,
  type WorkItemDetail,
  type WorkItemSessionRef,
  HAND_LINK_ROLES,
  type HandLinkRole,
  type LinkChoice,
} from "./read.ts";
import { forgePageBase, isForgeProvider, reposOfForgeItem, workItemKeyId, workItemPageURL } from "./pageUrl.ts";
import { JiraWorkTypeIcon } from "./JiraWorkTypeIcon.tsx";
import { WorkItemStateIcon } from "./WorkItemStateIcon.tsx";

/** Sentinel for "create a new working copy (worktree)" — not a folder name, so it cannot
 * collide with one. */
export const NEW_WORKTREE = " new-worktree";

/** The start controls, as a section or as a fold. `<details>` and not a button of our own: it
 * keeps the open/closed state, the keyboard behaviour and the disclosure triangle the browser
 * already gives, and a folded section still contains real, focusable controls. */
function StartSection({ fold, title, children }: { fold: boolean; title: string; children: ReactNode }) {
  if (!fold) {
    return (
      <section className="wi-dstart">
        <h4>{title}</h4>
        {children}
      </section>
    );
  }
  return (
    <details className="wi-dstart wi-dfold">
      <summary>{title}</summary>
      {children}
    </details>
  );
}

/** Bring the rail up to the CP's cache after a live read of a pull request, or of any GitLab or
 * Gitea / Forgejo item. The CP has just
 * written the read into the cache, unless a later one was already there, so the cache, not this
 * answer, is what the rail must show. While the push stream is healthy it carries the change on
 * its next tick and nothing is done here: a REST read racing the stream could land after a newer
 * frame and put an older snapshot back, which the stream (changes only) would never correct.
 * Without the stream, the rail re-reads the cache once, as its fallback poll would. */
function syncRail(d: WorkItemDetail) {
  if (d.provider === "jira" || (d.kind !== "pr" && !isForgeProvider(d.provider)) || pushHealthy()) return;
  void useWorkItemStore.getState().refresh();
}

/** Read the pull request again, live, when the panel opens (docs/log/80 §80.24).
 *
 * Only pull requests, and only on a human opening the panel — this spends provider calls, which
 * is exactly why the rail's own refresh stays on a five-minute timer. Each answer also refreshes
 * the rail rows of the pull request (#5501).
 *
 * A stopped Workspace answers 409 and is NOT started for a panel (ADR 0061 decision 1). That is
 * the feature working as designed, not a failure, so it is told apart from a real error: the
 * panel keeps the cached row and says which of the two happened. */
/** Whether a forge item's live page is under another base URL than the page it was linked with
 * (forgePageBase). Either page unknown says nothing. */
function forgeMoved(provider: string, key: string, linked: string, live: string): boolean {
  if (!isForgeProvider(provider) || !linked || !live) return false;
  const was = forgePageBase(provider, key, linked);
  const now = forgePageBase(provider, key, live);
  return !!was && !!now && was !== now;
}

/** Whether a forge item's live page is a valid page of its key under the very base it was
 * linked with. Linking needs this, not just the absence of forgeMoved: an answer whose page is
 * missing or not the key's says nothing about which server answered. */
function forgeSameServer(provider: string, key: string, linked: string, live: string): boolean {
  const was = forgePageBase(provider, key, linked);
  return !!was && was === forgePageBase(provider, key, live);
}

function useLiveDetail(item: WorkItem, reference: boolean) {
  const [detail, setDetail] = useState<WorkItemDetail | null>(null);
  const [err, setErr] = useState("");
  const [stopped, setStopped] = useState(false);
  const [busy, setBusy] = useState(false);
  const [attempt, setAttempt] = useState(0);
  // Automatic re-reads made while GitHub is still computing mergeability (-1 = one requested by
  // hand, sent at once; a manual re-check then gets the whole budget again).
  const [polls, setPolls] = useState(0);
  const { provider, key, kind } = item;
  // Read when the answer arrives, not a dependency: a page filled in later must not re-read.
  const itemUrl = item.url;
  // Why a forge's answer is not this item's, "" when it is. An answer for another item than the one
  // asked for is no answer for this one, and an item linked under one base URL and read under another
  // is another server's item with the same key: the host's connection was replaced.
  const notThisItem = (got: WorkItemDetail): string => {
    if (!isForgeProvider(provider)) return "";
    const name = PROVIDER_NAMES[provider] || provider;
    if (got.provider !== provider || workItemKeyId(provider, got.key) !== workItemKeyId(provider, key)) return t("wi.detail_live_failed_ref", { name });
    return forgeMoved(provider, key, itemUrl, got.url) ? t("wi.detail_forge_moved", { name }) : "";
  };
  useEffect(() => {
    setPolls(0);
    if (!canReadLive({ provider, kind }, reference)) return;
    // The panel can be re-pointed at another row while a read is in flight (or closed under it).
    // Without this guard the late answer would paint the previous pull request's numbers onto
    // the one now on screen.
    let current = true;
    setBusy(true);
    setErr("");
    setStopped(false);
    setDetail(null);
    // A stand-in's kind is a guess, so it is sent empty and the Agent resolves it (#1697).
    void workItemDetail({ provider, key, kind: reference ? "" : kind })
      .then((res) => {
        if (!current) return;
        const got = readWorkItemDetail(res);
        const other = got.detail ? notThisItem(got.detail) : "";
        if (other) {
          setErr(other);
          return;
        }
        if (got.detail) {
          setDetail(got.detail);
          syncRail(got.detail);
          return;
        }
        const code = got.error && typeof got.error === "object" ? got.error.code : "";
        if (code === "workspace_stopped" || code === "agent_outdated") {
          setStopped(true);
          return;
        }
        setErr(errText(got.error) || " ");
      })
      .catch((e: unknown) => {
        // A rejected request (network down, unreadable body) never reaches the error branch above;
        // without this the panel would stay in its loading state with no way to retry.
        if (current) setErr((e instanceof Error ? e.message : String(e)) || " ");
      })
      .finally(() => {
        if (current) setBusy(false);
      });
    return () => {
      current = false;
    };
  }, [provider, key, kind, reference, attempt]);

  // Re-read while GitHub has not decided whether the pull request can merge, or while its checks
  // run. Unlike the read above it keeps `detail` on screen and swaps it only for an answer:
  // blanking it would flash every row back to skeletons once per poll. A failed poll keeps what
  // is shown and counts against the budget, so a provider outage cannot keep it polling. The two
  // reasons share one counter, so a pull request that is undecided and then running checks
  // still stays within the longer of the two budgets.
  const mergeUndecided = mergePending(detail);
  const checksRunning = checksPending(detail);
  const delays = mergeUndecided ? MERGE_RECHECK_DELAYS_MS : CHECKS_RECHECK_DELAYS_MS;
  const pending = mergeUndecided || checksRunning;
  // A hidden tab pauses the schedule (an open panel on an idle tab would keep spending provider
  // calls); coming back restarts the current step with the budget that is left.
  const [visible, setVisible] = useState(() => typeof document === "undefined" || document.visibilityState !== "hidden");
  useEffect(() => {
    const on = () => setVisible(document.visibilityState !== "hidden");
    document.addEventListener("visibilitychange", on);
    return () => document.removeEventListener("visibilitychange", on);
  }, []);
  useEffect(() => {
    if (!pending || !visible || polls >= delays.length) return;
    let current = true;
    const timer = setTimeout(
      () => {
        // The answer and the budget it spends are applied in one synchronous block, so one
        // render sees both. Spending it in a later `finally` lets a render in between (the answer
        // flips merge/checks, so `delays` changes) run the cleanup first, and a poll that
        // never counts would repeat without bound.
        const finish = (detail: WorkItemDetail | null) => {
          if (!current) return;
          setPolls((n) => n + 1);
          const other = detail ? notThisItem(detail) : "";
          if (other) {
            setDetail(null);
            setErr(other);
            return;
          }
          if (detail) setDetail((prev) => keepChecksOverPartial(prev, detail));
          if (detail) syncRail(detail);
        };
        void workItemDetail({ provider, key, kind: reference ? "" : kind }).then(
          (res) => finish(readWorkItemDetail(res).detail),
          () => finish(null),
        );
      },
      polls < 0 ? 0 : delays[polls],
    );
    return () => {
      current = false;
      clearTimeout(timer);
    };
    // `attempt` too: a fresh read (after a merge attempt) must cancel a poll in flight. Its own
    // setDetail(null) does not reliably do it — batched with a fast answer that is again
    // "unknown", `pending` never changes, and the old poll would land on top of the newer read.
  }, [pending, visible, delays, polls, provider, key, kind, reference, attempt]);

  return {
    detail,
    err,
    stopped,
    busy,
    retry: () => setAttempt((n) => n + 1),
    /** GitHub is still computing mergeability and another automatic read is coming. */
    rechecking: mergeUndecided && polls < MERGE_RECHECK_DELAYS_MS.length,
    /** Still undecided after the whole budget: the panel offers `recheck` by hand. */
    recheckSpent: mergeUndecided && polls >= MERGE_RECHECK_DELAYS_MS.length,
    /** Checks are running and another automatic read is coming. */
    checksPolling: !mergeUndecided && checksRunning && polls < CHECKS_RECHECK_DELAYS_MS.length,
    /** Checks still running after the whole budget: `recheck` by hand. */
    checksSpent: !mergeUndecided && checksRunning && polls >= CHECKS_RECHECK_DELAYS_MS.length,
    recheck: () => setPolls(-1),
  };
}

/** A fact row whose value the live read has not brought back yet. It keeps the row's height so
 * the answer fills it in place; hidden from assistive tech, which gets the status line instead. */
function SpacerRow() {
  return (
    <>
      <dt aria-hidden="true">&nbsp;</dt>
      <dd aria-hidden="true">&nbsp;</dd>
    </>
  );
}

function PendingRow({ label }: { label: string }) {
  return (
    <>
      <dt aria-hidden="true">{label}</dt>
      <dd aria-hidden="true">
        <span className="wi-dskel" />
      </dd>
    </>
  );
}

/** What the confirm dialog shows and sends: a snapshot taken when it opened. The live read is
 * re-run after a merge attempt and blanks `detail` while it runs, so the dialog must not read the
 * panel's current state — and it must send the SHA that was on screen when it opened. */
interface MergeDialog {
  key: string;
  title: string;
  base: string;
  head: string;
  sha: string;
  methods: string[];
  method: string;
  /** Bitbucket only: the checkbox. null = no such option is offered. */
  closeSource: boolean | null;
  /** GitLab and Gitea / Forgejo only: the page the panel showed, "" otherwise. */
  url: string;
}

const MERGE_METHOD_LABEL = {
  merge: "wi.merge_method_merge",
  squash: "wi.merge_method_squash",
  rebase: "wi.merge_method_rebase",
  merge_commit: "wi.merge_method_merge",
  fast_forward: "wi.merge_method_fast_forward",
  squash_fast_forward: "wi.merge_method_squash_fast_forward",
  rebase_fast_forward: "wi.merge_method_rebase_fast_forward",
  rebase_merge: "wi.merge_method_rebase_merge",
} as const;


interface Props {
  item: WorkItem;
  /** The item is not in the inbox cache: it came from a ticket link in the mirror (#1659) and
   * `item` is a stand-in with only the key, the provider and a tracker URL. The panel says so
   * rather than drawing empty fields, and still offers the launch, which needs nothing more. */
  reference?: boolean;
  repos: Repo[];
  /** Working copy resolved by resolveLaunchRepo ("" = none: the user has to choose). */
  defaultRepo: string;
  /** Where defaultRepo came from; "project" makes the panel say it was remembered. */
  defaultSource?: LaunchRepoSource;
  /** Records the base repository a Jira project's tickets launch in (scope = repoMapScope).
   * Absent: no "remember" box. */
  onRemember?(scope: string, repo: string): void;
  /** Forgets the remembered repository of a project: launching the remembered pre-selection
   * unchanged with the "remember" box unticked. */
  onForget?(scope: string): void;
  /** Ledger rows for this item — shows a second person on the same ticket before they launch. */
  started: WorkItemSessionRef[];
  onClose(): void;
  /** target = the working copy to launch in; inPlace = the user picked an existing copy
   * (so the launch dialog must not re-default to "new worktree"). reviewBranch = the pull
   * request's head branch, when the live read resolved one — the caller checks it out in a
   * fresh worktree instead of cutting a new branch from it ("" = nothing to check out, or
   * not a pull request: the usual new-branch flow applies). headRef = where that new branch
   * starts instead, when the pull request's source branch is in another repository. */
  onPick(target: Repo, inPlace: boolean, reviewBranch: string, resolved: WorkItem, headRef: string): void;
  /** Called when there is no working copy at all: defer to the start hub, which has the clone
   * path. */
  onStartHub(resolved: WorkItem): void;
  /** What each started slug is now: its display name, and whether it is live, archived or gone
   * (#1108). */
  sessionRef(name: string): ResolvedSessionRef;
  onOpenSession(name: string): void;
  /** `resolved` is the item as the launch would get it. */
  onReport(resolved: WorkItem): void;
  /** Drops a session's link to this item (#3166); resolves to an error text, "" on success.
   * Absent: no Remove buttons. */
  onUnlink?(sessionName: string): Promise<string>;
  /** The listed sessions a link can be added from (#6060). */
  linkChoices?: LinkChoice[];
  /** Links a session to this item; resolves to an error text, "" on success. `resolved` is the
   * item as the launch would get it. Absent: no link button. */
  onLink?(sessionName: string, role: HandLinkRole, resolved: WorkItem): Promise<string>;
}

export function WorkItemDetailModal({
  item,
  reference = false,
  repos: allRepos,
  defaultRepo,
  defaultSource = "",
  onRemember,
  onForget,
  started,
  onClose,
  onPick,
  onStartHub,
  sessionRef,
  onOpenSession,
  onReport,
  onUnlink,
  linkChoices = [],
  onLink,
}: Props) {
  const tr = useT();
  const live = useLiveDetail(item, reference);
  // A pull request's panel is a place to decide whether to pick the review up, so the live read
  // leads and the cached row is the fallback — never the other way round.
  const view = live.detail || item;
  // The tracker page to link. The live read answers with the key it was asked for and the page
  // GitHub now serves, so a transferred or renamed repository's answer is not that key's page; the
  // cached row's own page still is, and GitHub redirects it.
  const pageUrl = view.url || workItemPageURL(item.provider, item.key, item.url);
  // A GitHub number names an issue or a pull request alike, and a stand-in cannot tell which —
  // until the live read has answered, after which the answer decides the kind (and with it the
  // review launch flow), exactly as for a cached row.
  // Gitea numbers its issues and pull requests from one sequence too.
  const kindKnown = !reference || (item.provider !== "github" && item.provider !== "gitea") || !!live.detail;
  const forge = isForgeProvider(item.provider);
  // GitLab calls its pull requests merge requests.
  const gitlab = item.provider === "gitlab";
  const prKindKey = gitlab ? "wi.kind_mr" : "wi.kind_pr";
  // True from the first render, before the effect has raised `live.busy`, so that no frame draws
  // the layout the answer is about to replace.
  const reading = canReadLive(item, reference) && !live.detail && !live.err && !live.stopped;
  // Reference of unknown kind: either layout would be wrong for half of the answers and swap
  // wholesale, so neither is drawn until the read has decided (or failed).
  const neutral = reading && !kindKnown;
  const isPR = live.detail && reference ? live.detail.kind === "pr" : item.kind === "pr";
  const shownPR = isPR;
  // The tracker's own issue type, shown as-is. The live read leads once it has answered; the row's
  // type covers the wait and an older Agent whose detail carries none. A pull request never shows one.
  const issueType = shownPR ? "" : live.detail?.type || item.type || "";
  const providerName = PROVIDER_NAMES[item.provider] || item.provider;
  // A GitLab or Gitea / Forgejo item is started in a working copy of its own repository alone. With
  // none, nothing is offered: the start hub would lead to any repository.
  const repos = useMemo(() => (forge ? reposOfForgeItem(item, allRepos) : allRepos), [forge, item, allRepos]);
  const bases = useMemo(() => repos.filter((r) => !r.worktree), [repos]);
  const canStart = !forge || bases.length > 0;
  // A queue belongs to a base clone. Keep the page that was matched to those clones even
  // when the live read could not confirm the item's current server.
  const memoPage = forge ? workItemPageURL(item.provider, item.key, item.url) : pageUrl;
  // Default repository as resolved by the caller (resolveLaunchRepo). A worktree as the default
  // resolves to its parent; where to launch is chosen on the row below. Nothing resolved stays
  // unselected: falling back to the first repository looked like a decision and sent sessions to
  // the wrong repository.
  const initialBase = useMemo(() => {
    const hit = repos.find((r) => r.name === defaultRepo);
    if (hit) return hit.worktree ? hit.parent || "" : hit.name;
    return "";
  }, [repos, defaultRepo]);
  const [base, setBase] = useState(initialBase);
  const [where, setWhere] = useState<string>(NEW_WORKTREE);
  // The repository list and the synced memory can land after the panel opened. An empty base is
  // always untouched (the placeholder cannot be chosen back), so only that one follows; a choice
  // the user made is never replaced.
  useEffect(() => {
    if (!base && initialBase) setBase(initialBase);
  }, [base, initialBase]);
  const scope = onRemember ? repoMapScope(item) : "";
  const [remember, setRemember] = useState(true);

  const baseRepo = repos.find((r) => r.name === base);
  // That base's worktrees in creation order. An SVN working copy has no worktree concept.
  const worktrees = useMemo(
    () => repos.filter((r) => r.worktree && r.parent === base).sort((a, b) => (a.createdAt || "").localeCompare(b.createdAt || "")),
    [repos, base],
  );
  // `git worktree add` cannot resolve HEAD in a working copy with no commit yet (unborn).
  const canWorktree = !!baseRepo && baseRepo.vcs !== "svn" && !baseRepo.unborn;
  // A base that cannot take a worktree launches in place (go()), so show that rather than a
  // select with no matching option and the new-worktree hint.
  const shownWhere = where === NEW_WORKTREE && baseRepo && !canWorktree ? base : where;

  const rel = relTime(view.updatedAt);
  const d = live.detail;
  // What the headline says about a failed read, and the server's own reason under it. In the panel,
  // not in a tooltip: a touch screen has no hover. An answer that is only the headline says it once.
  const liveFailedText = reference ? tr("wi.detail_live_failed_ref", { name: providerName }) : tr("wi.detail_live_failed");
  const liveReason = live.err.trim() === liveFailedText ? "" : live.err.trim();

  const mergeInfoId = useId();
  const [mergeDlg, setMergeDlg] = useState<MergeDialog | null>(null);
  // "Add to auto-run" (ADR 0137 §4): a pointer to this item in a category of notes. The address
  // is the live read's when it has answered, the row's otherwise.
  const [addRun, setAddRun] = useState(false);
  // Removing a session's link (#3166). removed hides the row at once: the session list that
  // feeds `started` only drops it on its next poll.
  const [unlinkDlg, setUnlinkDlg] = useState<WorkItemSessionRef | null>(null);
  const [unlinkBusy, setUnlinkBusy] = useState(false);
  const [unlinkErr, setUnlinkErr] = useState("");
  const [removed, setRemoved] = useState<ReadonlySet<string>>(new Set());
  // Once the list has dropped a removed session, forget it: linked again later, it shows again.
  useEffect(() => {
    setRemoved((prev) => {
      const still = [...prev].filter((name) => started.some((s) => s.sessionName === name));
      return still.length === prev.size ? prev : new Set(still);
    });
  }, [started]);
  const shownStarted = started.filter((s) => !removed.has(s.sessionName));
  const confirmUnlink = async () => {
    if (!unlinkDlg || !onUnlink || unlinkBusy) return;
    setUnlinkBusy(true);
    setUnlinkErr("");
    const err = await onUnlink(unlinkDlg.sessionName);
    setUnlinkBusy(false);
    if (err) {
      setUnlinkErr(err);
      return;
    }
    const name = unlinkDlg.sessionName;
    setRemoved((prev) => new Set(prev).add(name));
    setUnlinkDlg(null);
  };
  // Adding a link by hand (#6060). A session whose link was just removed here is offered again,
  // although the list still says it holds the item.
  const [linkDlg, setLinkDlg] = useState<{ name: string; role: HandLinkRole } | null>(null);
  const [linkBusy, setLinkBusy] = useState(false);
  const [linkErr, setLinkErr] = useState("");
  const linkable = linkChoices.filter((c) => !c.linked || removed.has(c.name));
  const linkTarget = linkDlg ? linkable.find((c) => c.name === linkDlg.name) : undefined;
  // A reference of unknown kind has only a guessed address, and a pull request linked under an
  // issue's address is never read as one.
  // A forge item is linked only once a live read has answered with a page of its key under the
  // base it was linked with (forgeSameServer): the Agent links a forge key to whatever its
  // connection serves now, which after the host's connection was replaced is another server's
  // item, and a disconnected forge refuses the link anyway.
  const forgeRead = forge && !!live.detail && forgeSameServer(item.provider, item.key, item.url, live.detail.url);
  const canLink = !!onLink && kindKnown && linkable.length > 0 && (!forge || forgeRead);
  // A comment on a forge item goes to the server this read answered for, with a token that read
  // was told may comment.
  const mayComment = forge ? forgeRead && !!live.detail?.canComment : canComment(item);
  // A merge goes to that server too.
  const gate = mergeGate(forge && !forgeRead ? null : d);
  const [mergeBusy, setMergeBusy] = useState(false);
  const [mergeErr, setMergeErr] = useState("");
  // The outcome of the last attempt, kept in the footer next to the button: the dialog is gone
  // by then, and the panel re-reads and redraws everything else.
  const [mergeNote, setMergeNote] = useState<{ text: string; bad: boolean } | null>(null);

  const openMerge = () => {
    if (!d || !gate.enabled) return;
    setMergeErr("");
    setMergeNote(null);
    setMergeDlg({
      key: item.key,
      title: d.title || item.title,
      base: d.baseBranch,
      head: d.headBranch,
      sha: d.headSha,
      methods: d.mergeMethods,
      method: d.defaultMergeMethod || d.mergeMethods[0] || "",
      closeSource: d.provider === "bitbucket" ? (loadCloseSource() ?? d.closeSourceBranch) : null,
      url: forge ? d.url : "",
    });
  };
  const confirmMerge = async () => {
    if (!mergeDlg || mergeBusy) return;
    setMergeBusy(true);
    setMergeErr("");
    if (mergeDlg.closeSource !== null) saveCloseSource(mergeDlg.closeSource);
    let result = readMergeResult(null);
    try {
      result = readMergeResult(
        await workItemMerge({
          provider: item.provider,
          key: mergeDlg.key,
          sha: mergeDlg.sha,
          method: mergeDlg.method,
          ...(mergeDlg.closeSource === null ? {} : { closeSourceBranch: mergeDlg.closeSource }),
          ...(mergeDlg.url ? { url: mergeDlg.url, base: mergeDlg.base } : {}),
        }),
      );
    } catch (e) {
      // A rejected request cannot say whether GitHub saw it, so the read below is what settles it.
      result = { ok: false, code: forge ? "merge_unknown" : "", message: e instanceof Error ? e.message : String(e) };
    }
    setMergeBusy(false);
    // Every outcome re-reads the pull request: success must show "Merged", a refusal must show
    // why, and a request that died in transit may have merged anyway.
    live.retry();
    if (result.ok) {
      setMergeDlg(null);
      setMergeNote({ text: tr("wi.merge_done"), bad: false });
    } else if (result.code === "merge_pending") {
      setMergeDlg(null);
      setMergeNote({ text: tr("wi.merge_pending", { name: providerName }), bad: false });
    } else if (result.code === "merge_unknown") {
      // Another attempt starts from what the read above shows, not from this dialog.
      setMergeDlg(null);
      setMergeNote({ text: tr("wi.merge_unknown", { name: providerName }), bad: true });
    } else if (result.code === "head_changed") {
      setMergeDlg(null);
      setMergeNote({ text: tr(gitlab ? "wi.merge_head_changed_mr" : "wi.merge_head_changed"), bad: true });
    } else {
      setMergeErr(tr("wi.merge_failed", { message: result.message || "?" }));
    }
  };

  // Only a fresh worktree checks the head branch out — an existing copy the user picked by
  // hand keeps whatever branch it is already on (§80.24.4: never launch off a value the user
  // cannot see). "" when the live read never resolved one (stopped, failed, or not a PR).
  // A merged or closed pull request's branch is usually deleted, and checking it out would fail. A
  // forge keeps the head of one, and its answer counts only from the server the item is on (forgeRead).
  const open = isPR && (forge ? forgeRead : d?.state !== "done") ? d : null;
  const headRef = open?.headRef || "";
  // A fork's branch name says nothing here: a local branch of that name is another one.
  const reviewBranch = headRef ? "" : open?.headBranch || "";
  // A forge review in a new worktree needs the commits the read names: without them the launch would
  // start on the working copy's own branch.
  const branchUnread = forge && isPR && !headRef && !reviewBranch;
  // What the launch is seeded from: a stand-in carries only the key, so once the live read has
  // resolved it the resolved fields go with it (kind, title, url, ...).
  const launchItem: WorkItem =
    reference && d
      ? { ...item, kind: d.kind, title: d.title || item.title, state: d.state, url: d.url || item.url, assignee: d.assignee,
          type: d.type || item.type || "", labels: d.labels, labelColors: d.labelColors, repo: d.repo || item.repo, updatedAt: d.updatedAt }
      : item;
  const confirmLink = async () => {
    if (!linkDlg || !linkTarget || !onLink || linkBusy || !canLink) return;
    setLinkBusy(true);
    setLinkErr("");
    const { name, role } = linkDlg;
    // The live read's title and address where it has answered, a cached row's included.
    const err = await onLink(name, role, { ...launchItem, title: view.title || item.title, url: view.url || item.url });
    setLinkBusy(false);
    if (err) {
      setLinkErr(err);
      return;
    }
    setRemoved((prev) => new Set([...prev].filter((n) => n !== name)));
    setLinkDlg(null);
  };
  // A stand-in's own state is unread, so the dot and the State row come from the live answer.
  const stateText = d ? detailStateLabel(d) : view.state ? stateLabel(view.state) : "";
  const titleTone = d || view.state ? stateTone(view) : "muted";
  const badge = stateBadge(item, d);

  // If the review branch already has a working copy, default straight to it. Left at "new
  // worktree" (the initial default), "start" would try to check the branch out a second time —
  // git refuses (one working copy per branch) and the failure would only surface after a round
  // trip through the Agent. Only overrides the untouched default, never a choice the user made.
  // A review at a head ref gets no such default: nothing recorded says that a copy on a branch named
  // mr-N was made from it, and the new branch takes another name.
  const reviewCopy = (reviewBranch && worktrees.find((r) => r.branch === reviewBranch)?.name) || "";
  useEffect(() => {
    if (reviewCopy) setWhere((w) => (w === NEW_WORKTREE ? reviewCopy : w));
  }, [reviewCopy]);

  const go = () => {
    // With no working copy yet there is nothing to choose here, so hand over to the start hub,
    // which guides from a clone (the caller has already seeded the prompt).
    if (bases.length === 0) {
      onStartHub(launchItem);
      return;
    }
    if (!baseRepo) return;
    const remembered = defaultSource === "project" && base === initialBase;
    if (scope && remember && !remembered) onRemember?.(scope, baseRepo.name);
    else if (scope && !remember && remembered) onForget?.(scope);
    if (where === NEW_WORKTREE && canWorktree) {
      onPick(baseRepo, false, reviewBranch, launchItem, headRef);
      return;
    }
    const chosen = repos.find((r) => r.name === where) || baseRepo;
    onPick(chosen, true, reviewBranch, launchItem, headRef);
  };

  // Keep an unavailable Git verdict distinct from a definite conflict-free result.
  const mergeText = (pr: WorkItemDetail): string =>
    pr.merged
      ? tr("wi.detail_merge_merged")
      : pr.draft
        ? tr("wi.detail_merge_draft")
        : pr.mergeable === "clean"
          ? tr("wi.detail_merge_clean")
          : pr.mergeable === "conflict"
            ? tr("wi.detail_merge_conflict")
            : tr("wi.detail_merge_unknown");


  const reviewSummary = (pr: WorkItemDetail): string => {
    const c = reviewCounts(pr.reviews);
    return tr("wi.detail_reviews_sum", { ok: c.approved, ng: c.changes, waiting: c.pending });
  };

  const bitbucketMergeInfo = d?.provider === "bitbucket" && d.kind === "pr" && d.state === "open" && !d.draft && !d.merged && (
    d.mergeBlockers.length > 0 || d.mergeableState === "blocked" || d.mergeableState === "unknown" || d.mergeableState === ""
  );

  // Keep the footer slot reserved until the live read determines whether the button is available.
  const mergeSlot: { button: "none" | "hold" | "enabled" | "disabled"; note: { text: string; bad: boolean } | null } = (() => {
    if (mergeNote) return { button: gate.show ? (gate.enabled ? "enabled" : "disabled") : "hold", note: mergeNote };
    if (!MERGE_PROVIDERS.includes(item.provider) || !isPR || neutral) return { button: "none", note: null };
    if (gate.show) {
      // While the panel is re-reading by itself, "try again in a moment" would ask the user to do
      // what is already happening.
      const why = gate.whyKey === "wi.merge_why_unknown" && live.rechecking ? "wi.merge_why_checking" : gate.whyKey;
      const text = why ? tr(why, { name: providerName }) + (gate.whyMayBeStale ? ` ${tr("wi.detail_checks_kept")}` : "") : "";
      return { button: gate.enabled ? "enabled" : "disabled", note: why && !bitbucketMergeInfo ? { text, bad: false } : null };
    }
    if (live.stopped) return { button: "disabled", note: { text: tr("wi.merge_why_stopped", { name: providerName }), bad: false } };
    if (live.err) return { button: "disabled", note: { text: tr("wi.merge_why_unread"), bad: false } };
    return { button: "hold", note: null };
  })();

  return (
    // The heading never shortens the key. The rail row drops the repo and shows just `#312`,
    // but only the full key says which of 41 rows was opened (`#312` can exist in three
    // repositories at once).
    // The heading word is the kind itself (issue / pull request), so that a third name for this
    // thing never reaches the UI — the rail and the settings tab both use one term.
    <Modal
      title={
        kindKnown
          ? tr("wi.detail_title", { kind: tr(shownPR ? prKindKey : "wi.kind_issue"), key: item.key })
          : item.key
      }
      onClose={onClose}
      className="wi-dmodal"
    >
      {/* Content must sit in ui-modal-body / ui-modal-foot. ui-modal itself has no padding (the
          heading and footer carry their own), so a child placed directly in it sticks to the
          frame. */}
      <div className="ui-modal-body">
        <div className="wi-dhead">
          {item.provider === "jira" ? <JiraWorkTypeIcon type={issueType} /> : (
            <span className={`wi-dot tone-${titleTone}`} title={stateText || undefined}>
              <WorkItemStateIcon name={kindKnown ? workItemIcon(view) : "link"} />
            </span>
          )}
          {/* Never ellipsised here: this is the panel people open to read what the rail row cut
              to one line, so it wraps and shows the title in full. */}
          <h3 className="wi-dtitle">{view.title || item.key}</h3>
        </div>
        {/* The state is the first thing people look for, so it is a filled pill under the title
            rather than one more row in the facts list below. */}
        {stateText && (
          <div className="wi-dstatebar">
            {/* Out of the facts list the value would be read with no name; this restores it. */}
            <span className="wi-vh">{tr("wi.detail_state")}</span>
            <span className={`wi-dstate tone-${badge.tone}`}>
              <WorkItemStateIcon name={badge.icon} />
              <span>{stateText}</span>
            </span>
          </div>
        )}

        {/* A stand-in has nothing the CP holds: it is not in any saved query's results. Fetching
            it here would be a new single-item read (ADR 0061 decision 20.1), so the panel says
            where to read it instead. */}
        {reference && !live.detail && !reading && (
          <p className="wi-dref" role="status">
            <Icon name="info" />
            <span>{tr("wi.detail_ref_note", { name: providerName })}</span>
          </p>
        )}

        {/* Always say which of the two this is. A panel that silently shows a five-minute-old
            row looks exactly like one showing the live pull request, and the difference is the
            whole point of the live read (§80.24). */}
        {canReadLive(item, reference) && (
          <p className={"wi-dlive" + (live.err ? " wi-dlive--bad" : "")} role="status">
            <Icon
              name={reading ? "sync" : live.err ? "warning" : live.stopped ? "debug-pause" : "check"}
              spin={reading}
            />
            <span>
              {reading
                ? tr("wi.detail_live_loading")
                : live.err
                  ? liveFailedText
                  : live.stopped
                    ? reference ? tr("wi.detail_live_stopped_ref", { name: providerName }) : tr("wi.detail_live_stopped")
                    : reference || forge ? tr("wi.detail_live_fresh_ref", { name: providerName }) : tr("wi.detail_live_fresh")}
              {/* The space keeps the two sentences apart when read aloud or copied. */}
              {!reading && liveReason && " "}
              {!reading && liveReason && <span className="wi-dlive-why">{liveReason}</span>}
            </span>
            {!reading && (live.err || live.stopped) && (
              <button type="button" className="linklike" onClick={live.retry}>
                {tr("wi.detail_live_retry")}
              </button>
            )}
          </p>
        )}

        {/* Exactly the fields the CP holds. A row with no value is not drawn; a column of
            em-dashes only adds things to read. */}
        <dl className="wi-dfacts" aria-busy={reading || undefined}>
          {/* The state itself is the pill above; only its placeholder lives here while reading. */}
          {!stateText && neutral && <PendingRow label={tr("wi.detail_state")} />}
          {neutral && <PendingRow label={tr("wi.detail_kind")} />}
          {kindKnown && (
            <>
              <dt>{tr("wi.detail_kind")}</dt>
              <dd>{shownPR ? tr(prKindKey) : issueType || tr("wi.kind_issue")}</dd>
            </>
          )}
          <dt>{tr("wi.detail_provider")}</dt>
          <dd>
            <span className="wi-dprov">{item.provider}</span>
          </dd>
          {d?.author ? (
            <>
              <dt>{tr("wi.detail_author")}</dt>
              <dd>@{d.author}</dd>
            </>
          ) : (
            reading && <PendingRow label={tr("wi.detail_author")} />
          )}
          {view.assignee && (
            <>
              <dt>{tr(d && d.assignees.length > 1 ? "wi.detail_assignees" : "wi.detail_assignee")}</dt>
              <dd>{(d && d.assignees.length > 0 ? d.assignees : [view.assignee]).map((a) => `@${a}`).join(", ")}</dd>
            </>
          )}
          {view.repo && (
            <>
              <dt>{tr("wi.detail_repo")}</dt>
              <dd>{view.repo}</dd>
            </>
          )}
          {/* From here down: only what the live read brought back. These are the fields that
              decide whether to pick a review up, and every one of them can change between two
              rail refreshes — which is why none of them is cached (§80.24). */}
          {/* While reading, the rows a pull request will have are reserved (an issue has none of
              them). A neutral reference reserves them too: it may turn out to be one. */}
          {reading && (neutral || shownPR) && (
            <>
              <PendingRow label={tr("wi.detail_branches")} />
              <PendingRow label={tr("wi.detail_merge")} />
              <PendingRow label={tr("wi.detail_diff")} />
              <PendingRow label={tr("wi.detail_checks")} />
            </>
          )}
          {d && (d.baseBranch || d.headBranch) && (
            <>
              <dt>{tr("wi.detail_branches")}</dt>
              <dd className="wi-dbranches">
                <code>{d.baseBranch}</code>
                <Icon name="arrow-left" />
                <code>{d.headBranch}</code>
              </dd>
            </>
          )}
          {d && d.kind === "pr" && (
            <>
              <dt>{tr("wi.detail_merge")}</dt>
              <dd className={"wi-dmerge" + (d.mergeable === "conflict" && !d.merged ? " tone-bad" : "")}>
                {/* A status region that stays mounted, so "checking" turning into the answer is
                    announced: the footer's note disappears at that moment and cannot say it. */}
                <span role="status">
                  {live.rechecking ? (
                    <>
                      <Icon name="sync" spin />
                      {tr("wi.detail_merge_checking", { name: providerName })}
                    </>
                  ) : (
                    mergeText(d)
                  )}
                </span>
                {live.recheckSpent && (
                  <button type="button" className="linklike" onClick={live.recheck}>
                    {tr("wi.detail_merge_recheck")}
                  </button>
                )}
              </dd>
            </>
          )}
          {d && !(d.changedFiles > 0 || d.additions > 0 || d.deletions > 0) && d.kind === "pr" && <SpacerRow />}
          {d && (d.changedFiles > 0 || d.additions > 0 || d.deletions > 0) && (
            <>
              <dt>{tr("wi.detail_diff")}</dt>
              <dd className="wi-ddiff">
                <span className="wi-dadd">+{d.additions}</span>
                <span className="wi-ddel">−{d.deletions}</span>
                <span className="wi-dfiles">{tr("wi.detail_diff_files", { n: d.changedFiles })}</span>
              </dd>
            </>
          )}
          {d && d.reviews.length > 0 && (
            <>
              <dt>{tr("wi.detail_reviews")}</dt>
              <dd className="wi-dreviews" title={reviewSummary(d)}>
                {d.reviews.map((r) => (
                  <span className={`wi-dreview ${r.state}`} key={`${r.state}:${r.name}`}>
                    <Icon name={r.state === "approved" ? "check" : r.state === "changes_requested" ? "request-changes" : "clock"} />
                    {r.name}
                  </span>
                ))}
              </dd>
            </>
          )}
          {d && d.checks.total === 0 && d.kind === "pr" && !(d.provider === "github" && d.checksPartial) && <SpacerRow />}
          {/* A partial GitHub read that found no check at all is not "no CI": say it could not tell. */}
          {d && d.checks.total === 0 && d.kind === "pr" && d.provider === "github" && d.checksPartial && (
            <>
              <dt>{tr("wi.detail_checks")}</dt>
              <dd className="tone-muted">{tr("wi.detail_checks_kept")}</dd>
            </>
          )}
          {d && d.checks.total > 0 && (
            <>
              <dt>{tr("wi.detail_checks")}</dt>
              <dd className={`tone-${checksTone(d.checks)}`}>
                {live.checksPolling && <Icon name="sync" spin />}
                {checksText(d.checks)}
                {d.checksPartial && ` ${tr("wi.detail_checks_kept")}`}
                {live.checksSpent && (
                  <button type="button" className="linklike" onClick={live.recheck}>
                    {tr("wi.detail_merge_recheck")}
                  </button>
                )}
              </dd>
            </>
          )}
          {d && d.comments > 0 && (
            <>
              <dt>{tr("wi.detail_comments")}</dt>
              <dd>{d.comments}</dd>
            </>
          )}
          {view.labels.length > 0 && (
            <>
              <dt>{tr("wi.detail_labels")}</dt>
              <dd className="wi-dlabels">
                {view.labels.map((l) => (
                  <LabelBadge key={l} name={l} color={view.labelColors[l] || item.labelColors[l]} />
                ))}
              </dd>
            </>
          )}
          {view.updatedAt && (
            <>
              <dt>{tr("wi.detail_updated")}</dt>
              <dd title={fullLocal(view.updatedAt)}>
                {rel ? tr("wi.detail_updated_rel", { at: fullLocal(view.updatedAt), rel }) : fullLocal(view.updatedAt)}
              </dd>
            </>
          )}
        </dl>

        {bitbucketMergeInfo && (
          <section className="wi-dmergeinfo" aria-labelledby={`${mergeInfoId}-heading`}>
            <h4 id={`${mergeInfoId}-heading`}>{tr(d.mergeBlockers.length > 0 ? "wi.bb_merge_blockers" : "wi.bb_merge_checks")}</h4>
            {d.mergeBlockers.length > 0 ? (
              <ul id={mergeInfoId}>
                {d.mergeBlockers.map(({ key, kind, name, message }) => (
                  <li key={key}>
                    {name ? <bdi>{name}</bdi> : tr(BITBUCKET_MERGE_BLOCKER_LABELS[kind])}
                    {message && <p><bdi>{message}</bdi></p>}
                  </li>
                ))}
              </ul>
            ) : (
              <p id={mergeInfoId}>{tr(d.mergeableState === "blocked" ? "wi.bb_merge_blocked" : "wi.bb_merge_unavailable")}</p>
            )}
          </section>
        )}

        {/* The body is not shown here, so where to go and read it always is (same reason as
            §80.9). A pull request carries the same link as the footer's main button, so it is
            not repeated here. */}
        {!neutral && !isPR && canStart && pageUrl && (
          <a className="wi-dlink" href={pageUrl} target="_blank" rel="noreferrer noopener">
            <Icon name="link-external" />
            {tr("wi.open_external")}
          </a>
        )}

        {/* Already started. This is the ledger's main payoff: it stops a second person picking
            up the same ticket before they launch (docs/log/80 §80.8). */}
        {(shownStarted.length > 0 || canLink) && (
          <section className="wi-dstarted">
            {shownStarted.length > 0 && <h4>{tr("wi.detail_started")}</h4>}
            {shownStarted.length > 0 && (
            <ul>
              {/* The display name leads and the slug follows, since the slug is what other
                  surfaces (the ledger, peer messages) name it by. An archived one says so here,
                  before the click that offers to bring it back (#1108). */}
              {shownStarted.map((s) => {
                const ref = sessionRef(s.sessionName);
                const prState = linkPRState(s);
                // Only a link can be removed here (its id is "link:…"; a ledger row's is not): a
                // launch is the record of who started the ticket, and so is the launch item.
                const removable = !!onUnlink && !!s.id?.startsWith("link:") && s.role !== "started";
                return (
                  <li key={s.id} className="wi-dsrow">
                    <button
                      type="button"
                      className={`wi-dsession is-${ref.state}`}
                      title={ref.state === "archived" ? tr("wi.session_archived_hint") : undefined}
                      onClick={() => onOpenSession(s.sessionName)}
                    >
                      <Icon name={ref.state === "archived" ? "archive" : "circle-filled"} />
                      <span className="wi-dname">{ref.title || s.sessionName}</span>
                      {ref.title ? <span className="wi-dslug">{s.sessionName}</span> : null}
                      {s.branch ? <span className="wi-dbranch">{s.branch}</span> : null}
                      {s.role && <span className="wi-dtag">{tr(`wi.link_role.${s.role}`)}</span>}
                      {prState && <span className="wi-dtag">{tr(`srow.pr_state.${prState}`)}</span>}
                      {ref.state === "archived" && <span className="wi-dtag">{tr("wi.session_archived")}</span>}
                      {ref.state === "gone" && <span className="wi-dtag">{tr("wi.session_deleted")}</span>}
                    </button>
                    {removable && (
                      <button
                        type="button"
                        className="wi-dunlink"
                        title={tr("wi.unlink_hint")}
                        onClick={() => {
                          setUnlinkErr("");
                          setUnlinkDlg(s);
                        }}
                      >
                        {tr("wi.unlink")}
                      </button>
                    )}
                  </li>
                );
              })}
            </ul>
            )}
            {canLink && (
              <Button
                variant="ghost"
                className="wi-dlinkadd"
                onClick={() => {
                  setLinkErr("");
                  setLinkDlg({ name: "", role: "working" });
                }}
              >
                <Icon name="link" />
                {tr("wi.link_add")}
              </Button>
            )}
            {/* Reporting back. Pressing this posts nothing: it opens a modal for reading the
                draft, and posting is a separate step inside it (ADR 0061 decision 6). */}
            {mayComment && reportSessions(shownStarted, launchItem).length > 0 && (
              <Button variant="ghost" onClick={() => onReport(launchItem)}>
                <Icon name="comment" />
                {tr("wi.report_title")}
              </Button>
            )}
          </section>
        )}

        {/* Starting a session is the panel's main act for an issue and a second-order one for a
            pull request (docs/log/80 §80.24). A PR is usually opened to look — is it green, does
            it conflict, who has approved it — and reviewing it locally is the less common half,
            so it folds away rather than disappearing: a review still needs a working copy, and
            the started ledger under it is what stops two people picking up the same review. */}
        {!canStart ? null : neutral ? (
          // Holds the room the start section will take (the issue layout's, which is the taller
          // one), without committing to its heading, its controls or the PR's folded form.
          <div className="wi-dstart wi-dstart-pending" aria-hidden="true">
            <span className="wi-dskel wi-dskel-head" />
            <span className="wi-dskel wi-dskel-field" />
            <span className="wi-dskel wi-dskel-field" />
          </div>
        ) : (
        <StartSection fold={isPR} title={tr(isPR ? (gitlab ? "wi.detail_start_head_mr" : "wi.detail_start_head_pr") : "wi.detail_start_head")}>
          {bases.length === 0 ? (
            <p className="wi-shint">{tr("wi.start_no_repos")}</p>
          ) : (
            <>
              <label className="wi-sfield">
                <span>{tr("wi.start_repo")}</span>
                <select
                  value={base}
                  onChange={(e) => {
                    setBase(e.target.value);
                    setWhere(NEW_WORKTREE); // changing the repository re-opens the where choice
                  }}
                >
                  {!baseRepo && (
                    <option value={base} disabled>
                      {tr("wi.start_repo_choose")}
                    </option>
                  )}
                  {bases.map((r) => (
                    <option key={r.name} value={r.name}>
                      {r.name}
                    </option>
                  ))}
                </select>
              </label>
              {defaultSource === "project" && baseRepo && base === initialBase && (
                <p className="wi-shint">{tr("wi.start_repo_remembered", { project: repoMapProject(repoMapScope(item)) })}</p>
              )}
              {scope && (
                <label className="wi-sremember">
                  <input type="checkbox" checked={remember} onChange={(e) => setRemember(e.target.checked)} />
                  {tr("wi.start_repo_remember", { project: repoMapProject(scope) })}
                </label>
              )}
              <label className="wi-sfield">
                <span>{tr("wi.start_where")}</span>
                <select value={shownWhere} disabled={!baseRepo} onChange={(e) => setWhere(e.target.value)}>
                  {/* With no repository chosen yet the field is inert and shows the usual default. */}
                  {(canWorktree || !baseRepo) && <option value={NEW_WORKTREE}>{tr("wi.start_new_worktree")}</option>}
                  {baseRepo && <option value={base}>{tr("wi.start_in_base", { repo: base })}</option>}
                  {worktrees.map((r) => (
                    <option key={r.name} value={r.name}>
                      {r.branch ? tr("wi.start_in_worktree", { branch: r.branch }) : r.name}
                    </option>
                  ))}
                </select>
              </label>
              <p className="wi-shint">
                {shownWhere === NEW_WORKTREE
                  ? branchUnread
                    ? tr("wi.start_new_worktree_hint_unread", { name: providerName })
                    : tr(isPR ? (headRef ? "wi.start_new_worktree_hint_fork" : gitlab ? "wi.start_new_worktree_hint_mr" : "wi.start_new_worktree_hint_pr") : "wi.start_new_worktree_hint")
                  : tr("wi.start_existing_hint")}
              </p>
            </>
          )}
          {/* Folded away, the footer's main button is the external link, so the start button has
              to live next to the choices it acts on. */}
          {isPR && (
            <Button onClick={go} disabled={(bases.length > 0 && !baseRepo) || (branchUnread && shownWhere === NEW_WORKTREE)}>
              {tr("wi.start_review")}
            </Button>
          )}
        </StartSection>
        )}
      </div>
      <footer className="ui-modal-foot wi-dfoot">
        {mergeSlot.note && (
          <span
            id="wi-dmerge-why"
            className={"wi-dmergewhy" + (mergeSlot.note.bad ? " wi-dmergewhy--bad" : "")}
            title={mergeSlot.note.text}
            role="status"
          >
            {mergeSlot.note.text}
          </span>
        )}
        {canStart && (!forge || !!memoPage) && (
          <Button variant="ghost" disabled={neutral} onClick={() => setAddRun(true)}>
            <Icon name="add" />
            {tr("memo.addrun_action")}
          </Button>
        )}
        <Button variant="ghost" onClick={onClose}>
          {tr("common.cancel")}
        </Button>
        {mergeSlot.button === "hold" && (
          // Takes the room Merge will (or would) occupy, so the answer to the live read never
          // moves Cancel and the main button. Invisible and inert: nothing to press or announce.
          <Button className="wi-dmergehold" disabled aria-hidden="true" tabIndex={-1}>
            <Icon name="git-merge" />
            {tr("wi.merge")}
          </Button>
        )}
        {(mergeSlot.button === "enabled" || mergeSlot.button === "disabled") && (
          <Button
            onClick={openMerge}
            disabled={mergeSlot.button === "disabled" || !!mergeDlg}
            aria-describedby={mergeSlot.note ? "wi-dmerge-why" : bitbucketMergeInfo ? mergeInfoId : undefined}
          >
            <Icon name="git-merge" />
            {tr("wi.merge")}
          </Button>
        )}
        {neutral ? (
          // No label: "Start" and "Open in GitHub" are both wrong for half of the answers.
          <Button disabled>{tr("common.loading")}</Button>
        ) : isPR || !canStart ? (
          // The main act for a pull request is going and reading it where it lives, and so it is
          // for a forge's issue that has no working copy to start a session in. af holds no
          // diff, no review thread and no comment text, so anything more here would be a worse
          // copy of the provider's own page (§80.1). No URL: what arrived was not its page.
          pageUrl ? (
            <a className="ui-btn ui-btn-primary wi-dopen" href={pageUrl} target="_blank" rel="noreferrer noopener">
              <Icon name="link-external" />
              {tr("wi.open_provider", { name: providerName })}
            </a>
          ) : (
            <Button disabled>{tr("wi.open_provider", { name: providerName })}</Button>
          )
        ) : (
          <Button onClick={go} disabled={bases.length > 0 && !baseRepo}>
            {tr("wi.start")}
          </Button>
        )}
      </footer>
      {addRun && canStart && (!forge || !!memoPage) && (
        <AddToAutoRunDialog
          reference={{ provider: item.provider, key: item.key, url: memoPage }}
          repos={repos}
          defaultRepo={defaultRepo}
          onClose={() => setAddRun(false)}
        />
      )}
      {mergeDlg && (
        <ConfirmDialog
          title={tr(gitlab ? "wi.merge_title_mr" : "wi.merge_title")}
          confirmLabel={tr("wi.merge_confirm")}
          danger={false}
          busy={mergeBusy}
          onConfirm={() => void confirmMerge()}
          onCancel={() => setMergeDlg(null)}
        >
          <p className="wi-mname">{tr("wi.merge_pr", { key: mergeDlg.key, title: mergeDlg.title })}</p>
          <dl className="wi-dfacts">
            <dt>{tr("wi.merge_branches")}</dt>
            <dd className="wi-dbranches">
              <code>{mergeDlg.base}</code>
              <Icon name="arrow-left" />
              <code>{mergeDlg.head}</code>
            </dd>
            <dt>{tr("wi.merge_method")}</dt>
            <dd>
              {mergeDlg.methods.length > 1 ? (
                <select
                  value={mergeDlg.method}
                  disabled={mergeBusy}
                  onChange={(e) => setMergeDlg({ ...mergeDlg, method: e.target.value })}
                >
                  {mergeDlg.methods.map((m) => (
                    <option key={m} value={m}>
                      {tr(MERGE_METHOD_LABEL[m as keyof typeof MERGE_METHOD_LABEL] ?? "wi.merge_method_merge")}
                    </option>
                  ))}
                </select>
              ) : (
                tr(MERGE_METHOD_LABEL[mergeDlg.method as keyof typeof MERGE_METHOD_LABEL] ?? "wi.merge_method_merge")
              )}
            </dd>
          </dl>
          {mergeDlg.closeSource !== null && (
            <label className="wi-mclose">
              <input
                type="checkbox"
                checked={mergeDlg.closeSource}
                disabled={mergeBusy}
                onChange={(e) => setMergeDlg({ ...mergeDlg, closeSource: e.target.checked })}
              />
              {tr("wi.merge_close_source")}
            </label>
          )}
          <p className="wi-shint">
            {mergeDlg.closeSource === null
              ? tr(gitlab ? "wi.merge_note_mr" : "wi.merge_note", { name: providerName, sha: mergeDlg.sha.slice(0, 7) })
              : tr("wi.merge_note_bitbucket", { sha: mergeDlg.sha.slice(0, 7) })}
          </p>
          {mergeErr && (
            <p className="wi-merr" role="alert">
              {mergeErr}
            </p>
          )}
        </ConfirmDialog>
      )}
      {linkDlg && (
        <ConfirmDialog
          title={tr("wi.link_title")}
          confirmLabel={tr("wi.link_confirm")}
          danger={false}
          busy={linkBusy}
          confirmDisabled={!linkTarget || !onLink}
          onConfirm={() => void confirmLink()}
          onCancel={() => setLinkDlg(null)}
        >
          <p>{tr("wi.link_body", { key: item.key })}</p>
          <div className="wi-linkfields">
            <label className="wi-sfield">
              <span>{tr("wi.link_session")}</span>
              <select
                data-autofocus
                value={linkTarget ? linkDlg.name : ""}
                disabled={linkBusy}
                onChange={(e) => setLinkDlg({ ...linkDlg, name: e.target.value })}
              >
                <option value="" disabled>
                  {tr("wi.link_session_choose")}
                </option>
                {[true, false].map((alive) => {
                  const group = linkable.filter((c) => c.alive === alive);
                  return group.length === 0 ? null : (
                    <optgroup key={String(alive)} label={tr(alive ? "wi.link_group_running" : "wi.link_group_stopped")}>
                      {group.map((c) => (
                        <option key={c.name} value={c.name}>
                          {c.label === c.name ? c.name : `${c.label} (${c.name})`}
                        </option>
                      ))}
                    </optgroup>
                  );
                })}
              </select>
            </label>
            <label className="wi-sfield">
              <span>{tr("wi.link_as")}</span>
              <select
                value={linkDlg.role}
                disabled={linkBusy}
                onChange={(e) => setLinkDlg({ ...linkDlg, role: e.target.value as HandLinkRole })}
              >
                {HAND_LINK_ROLES.map((r) => (
                  <option key={r} value={r}>
                    {tr(`wi.link_role.${r}`)}
                  </option>
                ))}
              </select>
            </label>
          </div>
          {/* Working on a pull request is not only a label: the Agent sends such a session the
              PR's feedback when that setting is on. */}
          {isPR && linkDlg.role === "working" && <p className="wi-shint">{tr("wi.link_pr_feedback")}</p>}
          {linkErr && (
            <p className="wi-merr" role="alert">
              {linkErr}
            </p>
          )}
        </ConfirmDialog>
      )}
      {unlinkDlg && (
        <ConfirmDialog
          title={tr("wi.unlink_title")}
          confirmLabel={tr("wi.unlink_confirm")}
          danger
          busy={unlinkBusy}
          onConfirm={() => void confirmUnlink()}
          onCancel={() => setUnlinkDlg(null)}
        >
          <p>
            {tr("wi.unlink_body", {
              session: sessionRef(unlinkDlg.sessionName).title || unlinkDlg.sessionName,
              key: unlinkDlg.itemKey,
            })}
          </p>
          {unlinkErr && (
            <p className="wi-merr" role="alert">
              {unlinkErr}
            </p>
          )}
        </ConfirmDialog>
      )}
    </Modal>
  );
}
