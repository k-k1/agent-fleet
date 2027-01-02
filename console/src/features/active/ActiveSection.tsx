// ActiveSection — the Active view of the left pane (ADR 0145): the sessions that are running,
// or that still need the member, as cards under the repository or space they work in.
//
// It reads the stores the Sessions view already keeps fresh and asks for nothing itself: the
// view is mounted whether or not anyone opens it, so a request made here would be paid by
// every member. The one piece of state it owns is the parents the member opened (store.ts). The grouping, the scope and the fold are active.ts;
// the card is the sessions overview's, in its rail form, so a state or a gauge never reads
// differently here than in the overview pane.
import { memo, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { CSSProperties } from "react";
import { Section } from "../../ui/Section.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { tCount, useLocale, useT } from "../../lib/i18n/index.ts";
import { useActiveWorkingSet } from "../../lib/workingSetsStore.ts";
import { useReposStore } from "../repos/store.ts";
import { useRepoRailContext } from "../repos/useRepoRail.ts";
import { useQuickLaunch } from "../repos/useQuickLaunch.ts";
import { usedUpKinds } from "../../agents/launchAccess.ts";
import { agentOf } from "../../agents/registry.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { activePane } from "../../layout/ops.ts";
import { paneCount, sessionPanes } from "../../layout/badges.ts";
import { useSessionListIsCurrent, useSessionsStore } from "../sessions/store.ts";
import { useSessionActions } from "../sessions/useSessionActions.tsx";
import { useNotificationStore } from "../notifications/store.ts";
import { waitingAtFromNotifications } from "../sessions/order.ts";
import { observedWaitingAt } from "../sessions/waiting.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { useQueueSettings } from "../memo/queueSettingsCache.ts";
import { useShownSchedules } from "../schedules/store.ts";
import { spacesFor, spacesOwner, useSpacesStore } from "../spaces/store.ts";
import { SessionCard } from "../overview/SessionCard.tsx";
import { queueLabel } from "../memo/queueLabel.ts";
import { useViewShown } from "../../lib/viewShown.ts";
import { IconButton } from "../../ui/Button.tsx";
import { isPaused } from "../projects/api.ts";
import { openProjectFromRail } from "../projects/open.ts";
import { useLeftProjects } from "../projects/useLeftProjects.ts";
import { foldScopeKey } from "../../lib/foldStore.ts";
import { AUTORUN_GROUP, activeGroups, activeLaunchCopies, isUnattendedKind, runsMovedInto, visibleRuns } from "./active.ts";
import type { ActiveGroup } from "./active.ts";
import { ActiveRepoLaunch } from "./ActiveRepoLaunch.tsx";
import { ActiveSpaceLaunch } from "./ActiveSpaceLaunch.tsx";
import { useActiveHeadingMenu } from "./ActiveHeadingMenu.tsx";
import { useActiveExpanded, useActiveFoldedGroups, useActiveOpenedGroups } from "./store.ts";
import "../overview/overview.css";

// Deeper generations stop indenting: at the pane's width a fourth step would leave the title no room.
const MAX_INDENT = 3;

const GROUP_ICON: Record<ActiveGroup["kind"], string> = { project: "project", repo: "repo", space: "folder", other: "terminal-tmux", autorun: "play", schedule: "calendar" };

/** The clock the 24-hour window is read against. The list can stay byte-identical for hours (a
 *  stopped workspace, or a push that is skipped when nothing changed), so the window has to move
 *  on its own: a minute tick, and a read when the tab comes back from hidden (timers are throttled
 *  there). */
function useNow(everyMs: number): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const tick = () => setNow(Date.now());
    const t = setInterval(tick, everyMs);
    const onVisible = () => {
      if (!document.hidden) tick();
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      clearInterval(t);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [everyMs]);
  return now;
}

export const ActiveSection = memo(function ActiveSection() {
  const tr = useT();
  const sessions = useSessionsStore((s) => s.sessions);
  const repos = useReposStore((s) => s.repos);
  // An empty list that never loaded is "unknown", not "no repositories".
  const reposLoaded = useReposStore((s) => s.loaded);
  // The names the Sessions view's Spaces section keeps asked for (useSpaceNames); until its
  // answer arrives the folders stand in.
  const owner = spacesOwner();
  const spaces = useSpacesStore((s) => spacesFor(s, owner));
  const wset = useActiveWorkingSet();
  const shownSchedules = useShownSchedules();
  const tenant = useTenantStore((s) => s.tenant);
  const identity = useTenantStore((s) => s.identityRev);
  const { queues, known: queuesKnown } = useQueueSettings((tenant ?? "") + "\u0000" + identity);
  const currentQueues = useMemo(() => queuesKnown
    ? new Set(queues.map((q) => `${AUTORUN_GROUP}:${q.categoryId}`)) : null, [queues, queuesKnown]);
  // The app-level StartHost owns connection and catalogue reads for the launch dialog.
  const running = useWorkspaceStore((s) => s.state) === "running";
  // The kinds the ▼ menu offers and the quick launch, both shared with the Repositories rows.
  const rail = useRepoRailContext();
  const quickLaunch = useQuickLaunch(rail.access);
  const hasAgents = rail.launchKinds.some((k) => agentOf(k).caps.runsInDir);
  const usedUp = usedUpKinds(rail.access.kinds);
  const layout = useLayoutStore((s) => s.layout);
  const sPanes = useMemo(() => (paneCount(layout) > 1 ? sessionPanes(layout) : null), [layout]);
  const current = activePane(layout);
  // The project's pane shows its coordinator; the session it keeps as a binding is not on screen.
  const shownProject = current?.content.kind === "project" ? current.content.projectId : "";
  const activeSession = shownProject ? null : (current?.session ?? null);
  const actions = useSessionActions();
  const [expanded, toggleStored] = useActiveExpanded();
  const [foldedGroups, toggleGroupStored] = useActiveFoldedGroups();
  const { opened: openedGroups, toggle: toggleOpenedStored, reconcileMoved } = useActiveOpenedGroups();
  // Right after a tenant or member switch the rows are still the previous scope's, and the
  // stores above already read the new one: a fold pressed on such a row would write its name
  // into the new scope (and, at the cap, push out that scope's oldest opened parent). The
  // controls stay as they are and do nothing until the list for this scope has arrived.
  const listCurrent = useSessionListIsCurrent();
  const toggle = (name: string) => listCurrent && toggleStored(name);
  const toggleGroup = (key: string) => listCurrent && toggleGroupStored(key);
  const foldedSet = useMemo(() => new Set(foldedGroups), [foldedGroups]);
  const openedSet = useMemo(() => new Set(openedGroups), [openedGroups]);
  const toggleOpened = (key: string) => listCurrent && toggleOpenedStored(key);
  // Ordinary groups start open and store the folded ones; unattended groups start folded and store the opened ones.
  const isFolded = (g: ActiveGroup) => (isUnattendedKind(g.kind) ? !openedSet.has(g.key) : foldedSet.has(g.key));
  const groupName = (g: ActiveGroup) => {
    if (g.kind === "other") return tr("pj.other_sessions");
    if (g.kind === "schedule") return tr("sched.title");
    if (g.kind !== "autorun") return g.label;
    // Known queues read as the Auto-run view names them; every other run is "Other runs" there too.
    return queueLabel({ repo: g.hint, category: g.label }) || (g.key === AUTORUN_GROUP ? tr("autorun.other") : tr("memo.autorun"));
  };
  // Headings and checkout choices are sorted with the locale's collation.
  const locale = useLocale();
  const launchCopies = useMemo(() => activeLaunchCopies(repos), [repos, locale]);

  const { projects, labels: projectNames } = useLeftProjects();
  const now = useNow(60_000);
  const expandedSet = useMemo(() => new Set(expanded), [expanded]);
  const groups = useMemo(
    () => activeGroups(sessions, repos, spaces, wset, expandedSet, shownSchedules, reposLoaded, now, queues, projectNames),
    // `locale` is not named in the body: compareText reads it.
    [sessions, repos, spaces, wset, expandedSet, shownSchedules, reposLoaded, now, queues, projectNames, locale],
  );
  // A queue list that loads or changes re-files runs between "Other runs" and their queue's own
  // heading, and the two fold separately: open the heading a run on screen moved into, unless the
  // member folded it. The rail keeps this view mounted behind the others, where nothing is on
  // screen: what it last showed is compared when it comes back.
  const shown = useViewShown();
  const seenRuns = useRef({ scope: "", at: new Map<string, string>() });
  // A layout effect: the run must not be painted as gone for a frame.
  useLayoutEffect(() => {
    if (!shown) return;
    const scope = foldScopeKey();
    const before = seenRuns.current;
    // Rows of another tenant or member are neither compared nor kept, and the new one's list can
    // arrive in the very commit that switches.
    seenRuns.current = { scope, at: listCurrent ? visibleRuns(groups, openedSet) : new Map() };
    if (!listCurrent) return;
    const keys = before.scope === scope ? runsMovedInto(before.at, groups) : [];
    if (keys.length > 0 || currentQueues !== null) reconcileMoved(keys, currentQueues);
  }, [groups, openedSet, listCurrent, shown, currentQueues]);
  // The unattended groups are left out of the section's count: it says how many sessions of
  // the member's own are running, and a queue's runs would bury it.
  const alive = groups.reduce((n, g) => n + (isUnattendedKind(g.kind) ? 0 : g.alive), 0);
  // A repository heading's menu archives its linked worktrees' stopped sessions, so it needs a
  // running workspace. A space's copies its path, which a stopped one can still answer.
  const headingMenu = useActiveHeadingMenu({
    usable: (kind, key) => listCurrent && (kind === "space" || (kind === "repo" && running)) && groups.some((g) => g.key === key),
    space: (folder) => spaces.find((x) => x.folder === folder),
    running,
  });

  // "Waiting since", composed as the overview composes it. Shown, never ordered by.
  const notifications = useNotificationStore((st) => st.items);
  const fromNotifications = useMemo(() => waitingAtFromNotifications(notifications), [notifications]);
  const waitingAt = (name: string) => Math.max(fromNotifications[name] || 0, observedWaitingAt(name));

  return (
    <>
    <Section id="active" title={tr("rail.view.active")} icon="pulse" count={alive}>
      {groups.length === 0 ? (
        <div className="section-empty">{!running ? tr("active.empty_stopped") : wset ? tr("active.empty_in_set", { set: wset.name }) : tr("active.empty")}</div>
      ) : (
        <div className="act-list">
          {groups.map((g) => {
            const paused = g.kind === "project" && isPaused(projects.find((p) => p.id === g.hint));
            return (
            <section className="act-group" key={g.key} data-active-group={g.key}>
              {/* The full queue heading is available when its text is truncated. */}
              <div className={"ovw-gtitle act-gtitle" + (g.kind === "project" || g.kind === "repo" || g.kind === "space" ? " act-gtitle--launch" : "")} {...headingMenu.bind(g)}>
                <h3 className="act-gheading" title={(g.kind === "autorun" || g.kind === "project" ? groupName(g) : g.hint) || undefined}>
                  <button type="button" className="act-gfold" aria-expanded={!isFolded(g)}
                    aria-label={[groupName(g), paused ? tr("pjx.paused_chip") : "", tr("ovw.group_count", { alive: g.alive, n: g.total }), g.waiting > 0 ? tCount("active.group_waiting_hint", g.waiting) : ""].filter(Boolean).join(", ")}
                    onClick={() => (isUnattendedKind(g.kind) ? toggleOpened(g.key) : toggleGroup(g.key))}>
                    <Icon name={isFolded(g) ? "chevron-right" : "chevron-down"} />
                    <Icon name={GROUP_ICON[g.kind]} />
                    {/* No box of its own except on a heading with Launch (overview.css). */}
                    <span className="act-glabel">
                      <span className="ovw-gname">{groupName(g)}</span>
                      <span className="ovw-gcount">{tr("ovw.group_count", { alive: g.alive, n: g.total })}</span>
                      {paused && <span className="ui-badge pjx-paused">{tr("pjx.paused_chip")}</span>}
                    </span>
                    {g.waiting > 0 && (
                      <span className="act-gwait" title={tCount("active.group_waiting_hint", g.waiting)}>
                        <Icon name="question" />
                        {g.waiting}
                      </span>
                    )}
                  </button>
                </h3>
                {g.kind === "project" && <IconButton icon="go-to-file" label={tr("pjx.open_pane", { name: g.label })} onClick={(e) => openProjectFromRail(g.hint, e.detail === 0)} />}
                {g.kind === "repo" && <ActiveRepoLaunch label={g.hint} copies={launchCopies.get(g.key) ?? []} running={running} kinds={rail.launchKinds} hasAgents={hasAgents} usedUp={usedUp} quickLaunch={quickLaunch} />}
                {g.kind === "space" && <ActiveSpaceLaunch key={owner} folder={g.hint} label={g.label} space={spaces.find((x) => x.folder === g.hint)} stale={!listCurrent} owner={owner} running={running} launchKinds={rail.launchKinds} access={rail.access} quickLaunch={quickLaunch} />}
              </div>
              {!isFolded(g) && (
              <div className="act-cards" role="list">
                {g.sessions.map((s) => {
                  const fold = g.fold.get(s.name);
                  return (
                    // The wrapper carries the indent: the card's own inline style is the lineage colour.
                    <div key={s.name} className="act-item" role="listitem" style={{ "--act-depth": Math.min(g.depth.get(s.name) || 0, MAX_INDENT) } as CSSProperties}>
                    <SessionCard
                      s={s}
                      rail
                      selected={activeSession === s.name || (!!shownProject && !!s.coordinator && s.projectId === shownProject)}
                      opens={sPanes?.get(s.name) || []}
                      beside={false}
                      running={running}
                      readOnly={!running}
                      waitingAt={waitingAt(s.name)}
                      actions={actions}
                      fold={fold}
                      hiddenWaiting={g.hiddenWaiting.get(s.name)}
                      onFold={fold?.hasChildren ? () => toggle(s.name) : undefined}
                      // The project heading does not say where a worker runs; the coordinator runs in no repository.
                      showPlace={g.kind === "project" && !s.coordinator}
                    />
                    </div>
                  );
                })}
                {g.older > 0 && (
                  <div className="act-older" role="listitem">
                    {tCount("active.older_stopped", g.older)}
                  </div>
                )}
              </div>
              )}
            </section>
            );
          })}
        </div>
      )}
      {headingMenu.element}
    </Section>
    </>
  );
});
