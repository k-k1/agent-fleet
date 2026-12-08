// SessionsOverview — every running session as a card in a grid that reflows with the pane's
// width (ADR 0078). A pane view like the others: it renders a ViewHead, takes the tabbed
// grid's header actions, and reads the session store the rail already keeps fresh (SSE /
// 4-second polling), so watching the fleet here costs no extra request.
//
// The cards are grouped by REPOSITORY (one heading per project, every working copy of it
// included) and, inside a group, laid out family by family — overview.ts, pure and tested.
// The other grouping is by LANE (ADR 0143 decision 8): work-item cards under the lane derived
// for each, from the same session list plus the work item inbox (laneView.ts).
// The view's own choices (grouping, stopped rows, folds, the lane view's project) live in the pane's CONTENT, not in
// React state: a tab switch unmounts this component, and a toggle that snapped back on every
// switch would read as broken.
import { useEffect, useMemo } from "react";
import type { ReactNode } from "react";
import { ViewHead } from "../../ui/ViewHead.tsx";
import { EmptyState } from "../../ui/EmptyState.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { Button } from "../../ui/Button.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { useIsMobile } from "../../lib/device.ts";
import { useRetryLoad } from "../../lib/retryLoad.ts";
import { useActiveWorkingSet } from "../../lib/workingSetsStore.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { sessionPanes } from "../../layout/badges.ts";
import { useReposStore } from "../repos/store.ts";
import { useSessionListIsCurrent, useSessionsStore } from "../sessions/store.ts";
import { useSessionActions } from "../sessions/useSessionActions.tsx";
import { useNotificationStore } from "../notifications/store.ts";
import { waitingAtFromNotifications } from "../sessions/order.ts";
import { observedWaitingAt } from "../sessions/waiting.ts";
import { startWorkItemPolling, useWorkItemStore } from "../workitems/store.ts";
import { SessionCard } from "./SessionCard.tsx";
import { WorkCard } from "./WorkCard.tsx";
import { TODO_CAP, laneBoard, projectLabel, sameProject } from "./laneView.ts";
import type { LaneEntry } from "./laneView.ts";
import type { Lane } from "./board.ts";
import { NO_REPO_GROUP, overviewGroups } from "./overview.ts";
import "./overview.css";

interface SessionsOverviewProps {
  paneId: string;
  showStopped: boolean;
  /** The family folds, by parent session name. On the pane's CONTENT for the same reason
   *  `showStopped` is: a tab switch unmounts this view. */
  collapsed: string[];
  /** Grouped by lane instead of by repository. */
  byLane?: boolean;
  /** Lane view: the collapsed lanes, To do past its cap, and the one project drawn. */
  foldedLanes?: string[];
  allTodo?: boolean;
  laneProject?: string;
  headerActions?: ReactNode;
}

const NO_LANES: string[] = [];

export function SessionsOverview({
  paneId,
  showStopped,
  collapsed,
  byLane = false,
  foldedLanes = NO_LANES,
  allTodo = false,
  laneProject = "",
  headerActions,
}: SessionsOverviewProps) {
  const tr = useT();
  const sessions = useSessionsStore((s) => s.sessions);
  const running = useWorkspaceStore((s) => s.state) === "running";
  const wset = useActiveWorkingSet();
  const layout = useLayoutStore((s) => s.layout);
  const setPaneTarget = useLayoutStore((s) => s.setPaneTarget);
  const actions = useSessionActions();
  // Asked once for the whole grid, not per card: the same phone breakpoint layout/ops itself
  // uses to decide that "open in a new pane" means stacking two half-height panes. On a phone
  // that is not what a tap should do, so a plain tap opens in place (ADR 0078 decision 3).
  const beside = !useIsMobile();

  // The headings are built from the working copies (decision 9), so this view loads them
  // itself instead of hoping the rail did: a popped-out tab has no rail at all, and a grid
  // that mounted while the agent was still booting would otherwise keep every session under
  // its raw folder name until the rail's 60-second poll. Transient 502s retry with backoff
  // (the rail's own rule); a stopped workspace settles without clearing the store — emptying
  // it is the rail's business, not ours.
  const repos = useReposStore((st) => st.repos);
  const refreshRepos = useReposStore((st) => st.refresh);
  useRetryLoad(
    async (signal) => {
      const settled = await refreshRepos();
      return signal.aborted || settled || !running;
    },
    [refreshRepos, running],
  );
  // "Waiting since" for the cards. Two ledgers, exactly as the command palette composes them
  // (order.ts): the server's notifications survive a reload and reach another device, this
  // tab's observations fill the gaps notifications leave. Neither is used for ORDERING here —
  // that is what ADR 0078 decision 6 forbids; a card that only shows the number stays put.
  const notifications = useNotificationStore((st) => st.items);
  const fromNotifications = waitingAtFromNotifications(notifications);
  const waitingAt = (name: string) => Math.max(fromNotifications[name] || 0, observedWaitingAt(name));

  const collapsedKey = collapsed.join("\u0000");
  const collapsedSet = useMemo(
    () => new Set(collapsedKey ? collapsedKey.split("\u0000") : []),
    [collapsedKey],
  );
  // The inbox is loaded here for the same reason the repositories are: the rail that normally
  // keeps it fresh is not there in a popped-out tab.
  // identityRev: a sign-in as another member drops the inbox too, so it is read again.
  const tenant = useTenantStore((s) => s.tenant);
  const identityRev = useTenantStore((s) => s.identityRev);
  const items = useWorkItemStore((s) => s.payload?.items);
  const inboxFailed = useWorkItemStore((s) => !!s.loadErr);
  const inboxLoaded = useWorkItemStore((s) => s.loaded);
  const sessionsLoaded = useSessionsStore((s) => s.loaded);
  // No lane until both sources answered: without the sessions a ticket someone works on reads To do,
  // with a Start button. A list left over from before a tenant switch is not an answer.
  const listCurrent = useSessionListIsCurrent();
  const ready = sessionsLoaded && listCurrent && (inboxLoaded || inboxFailed);
  useEffect(() => (byLane ? startWorkItemPolling() : undefined), [byLane, tenant, identityRev]);

  const loading = byLane && !ready;
  const board = byLane && ready ? laneBoard(sessions, items ?? [], { set: wset, repos, showStopped, project: laneProject }) : null;
  const lanes = board?.lanes ?? [];
  // The chosen project stays a choice after its last card is gone, so it can be seen and cleared.
  const chosen = board?.projects.find((p) => sameProject(p.id, laneProject));
  const projects =
    laneProject && !chosen ? [...(board?.projects ?? []), { id: laneProject, label: projectLabel(laneProject) }] : (board?.projects ?? []);
  const groups = byLane ? [] : overviewGroups(sessions, repos, wset, showStopped, collapsedSet);
  const alive = groups.reduce((n, g) => n + g.alive, 0);
  const cards = lanes.reduce((n, l) => n + l.entries.length, 0);
  const empty = byLane ? cards === 0 : groups.length === 0;
  const sPanes = sessionPanes(layout);

  const setContent = (next: {
    showStopped?: boolean;
    collapsed?: string[];
    byLane?: boolean;
    foldedLanes?: string[];
    allTodo?: boolean;
    laneProject?: string;
  }) => {
    const c = { showStopped, collapsed, byLane, foldedLanes, allTodo, laneProject, ...next };
    setPaneTarget(paneId, {
      content: {
        kind: "sessions",
        showStopped: c.showStopped,
        collapsed: c.collapsed,
        ...(c.byLane ? { byLane: true } : {}),
        ...(c.foldedLanes.length ? { foldedLanes: c.foldedLanes } : {}),
        ...(c.allTodo ? { allTodo: true } : {}),
        ...(c.laneProject ? { laneProject: c.laneProject } : {}),
      },
    });
  };
  const toggleLane = (lane: Lane) =>
    setContent({ foldedLanes: foldedLanes.includes(lane) ? foldedLanes.filter((x) => x !== lane) : [...foldedLanes, lane] });
  const toggleStopped = () => setContent({ showStopped: !showStopped });
  const toggleFold = (name: string) =>
    setContent({ collapsed: collapsed.includes(name) ? collapsed.filter((x) => x !== name) : [...collapsed, name] });
  // The fleet graph is the other view of this same surface (ADR 0096 decision 10): a swap
  // in place by default, a new pane on Ctrl/⌘/middle — the modifier rule the cards follow.
  const openGraph = (e: { preventDefault(): void; ctrlKey: boolean; metaKey: boolean; button?: number }) => {
    e.preventDefault();
    const target = { content: { kind: "fleetgraph" as const, showArchived: true, collapsed } };
    if (e.ctrlKey || e.metaKey || e.button === 1) useLayoutStore.getState().openTargetInNew(target);
    else setPaneTarget(paneId, target);
  };

  const laneCard = (entry: LaneEntry) => {
    // A session with no work item is drawn as the session card it is.
    const [s] = entry.card.sessions;
    return entry.card.type === "session" ? (
      <SessionCard s={s} opens={sPanes.get(s.name) || []} beside={beside} running={running} waitingAt={waitingAt(s.name)} actions={actions} />
    ) : (
      <WorkCard entry={entry} items={items ?? []} beside={beside} running={running} actions={actions} />
    );
  };

  return (
    <div className="ovw">
      <ViewHead
        actions={
          <>
            <button
              type="button"
              className={"ui-btn ui-btn-ghost ovw-toggle" + (byLane ? " ovw-toggle--on" : "")}
              aria-pressed={byLane}
              title={tr("ovw.by_lane_hint")}
              onClick={() => setContent({ byLane: !byLane })}
            >
              <Icon name="project" /> <span className="ovw-lbl">{tr("ovw.by_lane")}</span>
            </button>
            {board && (
              <select
                className="ovw-project-pick"
                aria-label={tr("ovw.board.project")}
                title={tr("ovw.board.project_hint")}
                value={chosen?.id ?? laneProject}
                onChange={(e) => setContent({ laneProject: e.target.value })}
              >
                <option value="">{tr("ovw.board.project_all")}</option>
                {projects.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.label}
                  </option>
                ))}
              </select>
            )}
            <button
              type="button"
              className={"ui-btn ui-btn-ghost ovw-toggle" + (showStopped ? " ovw-toggle--on" : "")}
              aria-pressed={showStopped}
              title={tr("ovw.show_stopped_hint")}
              onClick={toggleStopped}
            >
              <Icon name={showStopped ? "eye" : "eye-closed"} /> <span className="ovw-lbl">{tr("ovw.show_stopped")}</span>
            </button>
            {/* The way over to the fleet graph. Both panes carry each other's button because
                the rail's layout map — the only other place either one is offered — hides
                itself while there is a single pane. */}
            <button
              type="button"
              className="ui-btn ui-btn-ghost ovw-switch"
              title={tr("ovw.switch_to_fleetgraph_hint")}
              onClick={openGraph}
              onAuxClick={openGraph}
            >
              <Icon name="graph" /> <span className="ovw-lbl">{tr("ovw.switch_to_fleetgraph")}</span>
            </button>
            {headerActions}
          </>
        }
      >
        <span className="view-title">
          <Icon name="dashboard" /> {tr("pane.kind.sessions")}
        </span>
        <span className="ovw-count" title={tr(byLane ? "ovw.board.count_hint" : "ovw.count_hint")}>
          {loading ? "" : byLane ? tr("ovw.board.count", { n: cards }) : tr("ovw.count_alive", { n: alive })}
        </span>
      </ViewHead>
      {byLane && inboxFailed && (
        <div className="ovw-note" role="status">
          <Icon name="warning" /> {tr("wi.load_failed")}
        </div>
      )}
      {loading ? (
        <EmptyState icon="project" title={tr("common.loading")} />
      ) : empty ? (
        byLane ? (
          laneProject ? (
            <EmptyState
              icon="project"
              title={tr("ovw.board.empty_in_project", { project: chosen?.label ?? projectLabel(laneProject) })}
              hint={tr("ovw.board.empty_in_project_hint")}
            />
          ) : (
            <EmptyState icon="project" title={tr("ovw.board.empty")} hint={tr("ovw.board.empty_hint")} />
          )
        ) : (
          <EmptyState
            icon="dashboard"
            title={wset ? tr("ovw.empty_in_set", { set: wset.name }) : tr("ovw.empty")}
            hint={showStopped ? undefined : tr("ovw.empty_hint")}
          />
        )
      ) : (
        <div className="ovw-body">
          {byLane && (
            // One grid for every lane, headings included: a card that changes lane only moves
            // among its siblings. Under a section per lane it would remount, and take an open
            // session menu along. For the same reason a collapsed or capped card is hidden, not
            // unmounted.
            <div className="ovw-grid ovw-lanes">
              {lanes.flatMap((l) => {
                const folded = foldedLanes.includes(l.lane);
                const capped = l.lane === "todo" && l.entries.length > TODO_CAP;
                return [
                  <h3 className="ovw-gtitle ovw-lane" key={`lane:${l.lane}`}>
                    <button type="button" className="ovw-lanebtn" aria-expanded={!folded} onClick={() => toggleLane(l.lane)}>
                      <Icon name={folded ? "chevron-right" : "chevron-down"} />
                      <span className="ovw-gname">{tr(`ovw.board.lane.${l.lane}`)}</span>
                      <span className="ovw-gcount">{l.entries.length}</span>
                    </button>
                  </h3>,
                  ...l.entries.map((entry, i) => (
                    <div className="ovw-slot" key={entry.card.id} hidden={folded || (capped && !allTodo && i >= TODO_CAP)}>
                      {laneCard(entry)}
                    </div>
                  )),
                  ...(capped && !folded
                    ? [
                        <div className="ovw-more" key={`more:${l.lane}`}>
                          <Button small aria-expanded={allTodo} onClick={() => setContent({ allTodo: !allTodo })}>
                            {allTodo
                              ? tr("ovw.board.show_less", { n: l.entries.length - TODO_CAP })
                              : tr("ovw.board.show_more", { n: l.entries.length - TODO_CAP })}
                          </Button>
                        </div>,
                      ]
                    : []),
                ];
              })}
            </div>
          )}
          {groups.map((g) => (
            <section className="ovw-group" key={g.key || "~"}>
              {/* One heading per repository. It stays even when there is only one group: the
                  count belongs to the project, and a heading that appears once a second
                  project starts would move every card down. */}
              <h3 className="ovw-gtitle" title={g.hint || undefined}>
                <Icon name="repo" />
                <span className="ovw-gname">{g.key === NO_REPO_GROUP ? tr("pj.other_sessions") : g.label}</span>
                <span className="ovw-gcount">{tr("ovw.group_count", { alive: g.alive, n: g.total })}</span>
              </h3>
              <div className="ovw-grid" role="list">
                {g.sessions.map((s) => (
                  <SessionCard
                    key={s.name}
                    s={s}
                    opens={sPanes.get(s.name) || []}
                    beside={beside}
                    running={running}
                    waitingAt={waitingAt(s.name)}
                    actions={actions}
                    fold={g.fold.get(s.name)}
                    onFold={g.fold.get(s.name)?.hasChildren ? () => toggleFold(s.name) : undefined}
                  />
                ))}
              </div>
            </section>
          ))}
        </div>
      )}
    </div>
  );
}
