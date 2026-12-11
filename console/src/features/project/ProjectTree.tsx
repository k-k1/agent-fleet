import { parseSearchQuery } from "../../lib/searchQuery.ts";
// ProjectTree — the rail's main block: the repositories section (same header band
// as assistant / files), whose body lays repos out directly (no group
// bands). Each base clone is a top-level collapsible node and its worktrees nest
// as child nodes inside it, so a project reads as real hierarchy instead of a
// decorated flat list — and folding the base folds the whole project. The
// section header carries the repo actions (clone / refresh) and the
// session-maintenance actions (tidy / archive).
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { useFold } from "../../lib/useFold.ts";
import { memo, useEffect, useState } from "react";
import { useRetryLoad } from "../../lib/retryLoad.ts";
import { Section } from "../../ui/Section.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { Button, IconButton } from "../../ui/Button.tsx";
import { EmptyState } from "../../ui/EmptyState.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useTenantStore } from "../../core/store/tenant.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { useReposStore, useLaunchTarget, useRepoReveal } from "../repos/store.ts";
import { NewRepoModal } from "../repos/NewRepoModal.tsx";
import { cloneRepo, svnCheckout, initRepo, launchOffer, type ImportResult } from "../repos/clone.ts";
import type { CloneRequest, SvnCheckoutRequest } from "../repos/clone.ts";
import { useRepoRailContext } from "../repos/useRepoRail.ts";
import { useRepoJobsStore } from "../repos/jobs.ts";
import { RepoJobRow } from "../repos/RepoJobRow.tsx";
import { useSessionsStore } from "../sessions/store.ts";
import { useSessionUI } from "../sessions/ui.ts";
import { useSessionActions } from "../sessions/useSessionActions.tsx";
import { refQuery } from "../sessions/refSearch.ts";
import { useLedgerWhile, useRefIndex } from "../sessions/useRefIndex.ts";
import { useShownSchedules } from "..//schedules/store.ts";
import { repoTree, filterRepoTree, countRepoNodes, placeByWorkingCopy, sessionsInFolder, withoutTerminals, withoutUnattended } from "../../lib/project.ts";
import { useActiveWorkingSet, repoInSet, autoAddToActiveWorkingSet } from "../../lib/workingSetsStore.ts";
import { useProjectFilter, repoMatches, sessionMatches } from "./filter.ts";
import { RepoNode } from "./RepoNode.tsx";
import { useRailRoving } from "./useRailRoving.ts";
import { useT } from "../../lib/i18n/index.ts";
import { usePublishedHeight } from "../../lib/usePublishedHeight.ts";
import { ShareListModal } from "../sharing/ShareListModal.tsx";

const SECTION_KEY = "af-section-repos";

export const ProjectTree = memo(function ProjectTree() {
  const tr = useT();
  // Sticky tiers below the filter (repo / worktree headers, file-search groups) offset by this.
  const filterBarRef = usePublishedHeight<HTMLDivElement>("--proj-filter-h");
  const repos = useReposStore((s) => s.repos);
  const refreshRepos = useReposStore((s) => s.refresh);
  const loadState = useReposStore((s) => s.loadState);
  const wsState = useWorkspaceStore((s) => s.state);
  const sessions = useSessionsStore((s) => s.sessions);
  const openArchived = useSessionUI((u) => u.openArchived);
  const openCleanup = useSessionUI((u) => u.openCleanup);
  const toast = useToast();
  const ctx = useRepoRailContext();
  const actions = useSessionActions(); // one instance shared by every node's rows
  const running = ctx.running;
  const tenant = useTenantStore((s) => s.tenant);

  // The section's fold is held here rather than inside Section so a reveal can open it: folded,
  // the section mounts no RepoNode, so the reveal (command palette, the session menu's
  // repository item) would expand nothing and find no row. Same af-section-repos key Section
  // itself would use, so an existing choice carries over.
  const [secStored, setSection] = useFold(SECTION_KEY);
  const secOpen = secStored !== false;
  // Only a reveal made while mounted opens it: the counter is never reset, so comparing with
  // the value at mount keeps an old reveal from unfolding the section on every remount.
  const revealN = useRepoReveal((s) => s.n);
  const [mountRevealN] = useState(revealN);
  useEffect(() => {
    if (revealN !== mountRevealN) setSection(true);
  }, [revealN, mountRevealN]);
  const [showClone, setShowClone] = useState(false);
  const [showShares, setShowShares] = useState(false);
  const jobs = useRepoJobsStore((s) => s.jobs);
  const q = useProjectFilter((f) => f.q);
  const setQ = useProjectFilter((f) => f.setQ);
  const terms = parseSearchQuery(q);
  const refs = useRefIndex();
  const rail = useRailRoving();
  // Issue keys live in the work-item ledger, which nothing has loaded when the work-items
  // section is hidden; only a ticket-shaped query is worth the request.
  useLedgerWhile(terms.some((term) => !!refQuery(term.text)));

  // Right after a WS start the agent is still unreachable and the CP answers GET /api/repos with
  // a plain-text 502. The store's refresh() treats that as a transient failure, keeps repos and
  // returns false, so while running this retries with backoff until the agent is back. A stopped
  // WS returns the same 502; it is not retried (the running edge re-runs this via deps), and the
  // list is NOT cleared: `running` is also false for "unknown" / "starting" / "none" blips that
  // say nothing about the repos, so the empty area below reports the state instead.
  useRetryLoad(
    async (signal) => {
      const settled = await refreshRepos();
      if (signal.aborted) return true;
      if (settled) return true;
      return !running;
    },
    // tenant: a switch between two running workspaces changes nothing else here.
    [refreshRepos, running, tenant],
  );

  // Working sets (docs/log/52): scope to the active set first — a whole project
  // (base + everything nested under it) is in or out by the base's membership.
  const wset = useActiveWorkingSet();
  const shownSchedules = useShownSchedules();
  const placed = placeByWorkingCopy(sessions, repos, wset);
  const scoped = repoTree(repos, sessions, shownSchedules).filter((t) => !wset || repoInSet(wset, t.repo));
  // Filtering: a working copy is visible when it matches itself or hosts a
  // matching session; an ancestor also stays as the anchor of a matching descendant.
  const visible = (r: (typeof repos)[number]) =>
    repoMatches(r, terms) || sessionsInFolder(withoutTerminals(withoutUnattended(placed, shownSchedules)), r.name).some((s) => sessionMatches(s, terms, refs));
  // What stop / delete reach narrows by every session, an auto-run's included, as it always did, by the
  // stored rows: an unattended run placed by its id into a hidden copy must not bring that copy in. It
  // also holds every copy that is shown (visible), as the plan walks the tree that is drawn.
  const reaches = (r: (typeof repos)[number]) =>
    visible(r) || sessionsInFolder(sessions, r.name).some((s) => sessionMatches(s, terms, refs));
  const roots = terms.length ? filterRepoTree(scoped, visible, reaches) : scoped;

  // The Agent-side job is the source of truth for import progress (docs/log/78). This only
  // starts it and awaits the outcome; the "importing" row is rendered from the job list by
  // RepoJobRow above the tree, and the job continues even if the tab is closed.
  const doImport = async (start: () => Promise<ImportResult>, doneKey: "pj.cloned" | "pj.checked_out" | "pj.folder_created") => {
    const res = await start();
    // An import made while a set is selected joins that set (docs/log/52 §1) — otherwise what
    // was just created disappears behind the filter.
    if (res.ok && res.name) autoAddToActiveWorkingSet("repos", res.name);
    // clone-only path: bridge straight into "start working" (launch flow, phase 3) so that
    // cloning and then launching doesn't require hunting for the row's start button.
    const repo = launchOffer(res, useReposStore.getState().repos);
    if (repo) {
      toast(
        <span className="clone-done-toast">
          {tr(doneKey, { name: repo.name })}
          <Button small icon="play" onClick={() => useLaunchTarget.getState().open(repo)}>
            {tr("pj.start_now")}
          </Button>
        </span>,
        { kind: "success", duration: 10000 },
      );
    }
  };

  const doClone = (req: CloneRequest) => doImport(() => cloneRepo(req, toast), "pj.cloned");
  const doSvnCheckout = (req: SvnCheckoutRequest) => doImport(() => svnCheckout(req, toast), "pj.checked_out");
  // A new folder with no import source. It simply skips the job, while the follow-up (set
  // membership, launch right away) takes the same path as a clone.
  const doInit = (name: string) => doImport(() => initRepo(name, toast), "pj.folder_created");

  return (
    <Section
      id="repos"
      open={secOpen}
      onToggle={() => setSection(!secOpen)}
      title={tr("pj.repos")}
      icon="repo"
      count={countRepoNodes(scoped)}
      actions={
        <>
          {/* Icon-only: the labelled button took the width the view's title needs (the title was
              cut to "REPO…"); the label stays as the accessible name and tooltip. */}
          <IconButton
            icon="add"
            label={running ? tr("pj.clone") : tr("pj.clone_ws_stopped")}
            disabled={!running}
            onClick={() => setShowClone((s) => !s)}
          />
          <IconButton icon="refresh" label={tr("pj.refresh")} onClick={() => void refreshRepos()} />
          <IconButton icon="broadcast" label={tr("share.list_title")} onClick={() => setShowShares(true)} />
          <span className="proj-head-sep" aria-hidden="true" />
          <IconButton icon="trash" label={tr("clean.open")} onClick={openCleanup} />
          <IconButton icon="archive" label={tr("pj.open_archive")} onClick={() => openArchived()} />
        </>
      }
    >
      {/* Quick filter: narrows repos + sessions (this tree and the other-sessions section).
          Escape clears. Files are untouched — the tree below is lazy-loaded. */}
      <div ref={filterBarRef} className="proj-filter-bar">
        <div className="proj-filter">
          <Icon name="search" />
          <input {...NO_AUTOFILL}
            value={q}
            onChange={(e) => setQ(e.target.value)}
            onKeyDown={(e) => {
              if (e.nativeEvent.isComposing || e.keyCode === 229) return;
              if (e.key === "Escape") setQ("");
              else if (e.key === "Enter") {
                e.preventDefault();
                rail.focusFirst();
              }
            }}
            placeholder={tr("pj.filter_repos_ph")}
            aria-label={tr("pj.filter_repos_aria")}
            title={tr("common.search_terms")}
          />
          {q && (
            <button type="button" className="proj-filter-clear" title={tr("pj.clear")} onClick={() => setQ("")}>
              <Icon name="close" />
            </button>
          )}
        </div>
        {/* Import jobs ride in the sticky band: progress, the stop button and a failure stay in
            reach however far the list is scrolled, and the headers below pin under them through
            --proj-filter-h. They are not tree items, so they stay out of the role="tree" list. */}
        {jobs.length > 0 && (
          <ul className="sess-list repo-jobs">
            {jobs.map((j) => (
              <RepoJobRow key={j.id} job={j} />
            ))}
          </ul>
        )}
      </div>
      {showClone && (
        <NewRepoModal
          onClose={() => setShowClone(false)}
          onClone={doClone}
          onSvnCheckout={doSvnCheckout}
          onInit={doInit}
          repos={repos}
        />
      )}
      {showShares && <ShareListModal onClose={() => setShowShares(false)} />}
      <ul className="sess-list proj-tree" ref={rail.ref} role="tree" onKeyDown={rail.onKeyDown}>
        {repos.length > 0 && (loadState === "unreachable" || loadState === "failed") && (
          <li className="proj-sub-empty" role="status">
            {tr("pj.repos_stale")}
          </li>
        )}
        {roots.length === 0 && jobs.length === 0 && (
          terms.length ? (
            <li className="proj-sub-empty">{tr("pj.no_match", { q: q.trim() })}</li>
          ) : wset && repos.length > 0 ? (
            // Empty because of the set filter, while repositories do exist: point at the row
            // menu for assigning one. Distinct from a genuine empty state (nothing cloned yet).
            <li className="proj-sub-empty">{tr("wset.no_repos")}</li>
          ) : wsState === "stopped" ? (
            <EmptyState icon="repo" title={tr("pj.ws_stopped")} hint={tr("pj.ws_stopped_hint")} />
          ) : loadState === "loading" ? (
            <EmptyState icon="repo" title={tr("pj.loading_repos")} />
          ) : loadState === "failed" ? (
            // Terminal: the workspace answered, with something that is not a list. Nothing retries
            // this, so it says what to do instead of promising the list comes back.
            <EmptyState icon="repo" title={tr("pj.repos_failed")} hint={tr("pj.repos_failed_hint")} />
          ) : loadState === "unreachable" ? (
            <EmptyState icon="repo" title={tr("pj.repos_unreachable")} hint={running ? tr("pj.repos_unreachable_hint") : undefined} />
          ) : (
            <EmptyState icon="repo" title={tr("pj.no_repos")} hint={tr("pj.no_repos_hint")}>
              {running && (
                <Button small variant="primary" icon="add" onClick={() => setShowClone(true)}>
                  {tr("pj.clone")}
                </Button>
              )}
            </EmptyState>
          )
        )}
        {/* One top-level node per base clone; its worktrees nest inside by spawn
            lineage, recursively (an orphaned worktree is its own root). */}
        {roots.map((t) => (
          <RepoNode key={t.repo.name} node={t} depth={0} ctx={ctx} actions={actions} />
        ))}
      </ul>
    </Section>
  );
});
