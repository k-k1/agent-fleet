// SchedulesSection (docs/log/38 P5) — the left-rail view of operator-authored scheduled
// executions. Membership-scoped and Control-Plane persisted (like the memo queue), so it
// shows in both running and stopped workspace states and refetches on mount / tenant
// switch + slow-polls while mounted. Read + manage only: toggle enabled, run-now, view run
// history, delete. Creating/editing a schedule stays in the operator conversation because
// it needs the NL→cron translation the operator LLM does.
//
// Row interaction (docs/log/38): clicking a row opens its run history inline; the ⋯ menu (also
// on right-click) holds the manage actions — pause/resume, run-now, delete. Each history
// row shows the outcome (succeeded/failed/skipped), whether it was a manual run-now or a scheduled
// fire, and opens the session that fire drove.
import { createPortal } from "react-dom";
import { useGuardedPoll, type ReadTicket } from "../../lib/readGuard.ts";
import { memo, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { Section } from "../../ui/Section.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { useDismiss } from "../../lib/useDismiss.ts";
import { useCloseOnAnchorScroll } from "../../lib/useCloseOnAnchorScroll.ts";
import { useMenuRoving } from "../../lib/useMenuRoving.ts";
import { placeFixed } from "../../lib/placeFixed.ts";
import { t, useT } from "../../lib/i18n/index.ts";
import { fmtDateTime } from "../../lib/intl.ts";
import { errText } from "../../core/api/client.ts";
import { useFold } from "../../lib/useFold.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { useWorkspaceStore, wsRunning } from "../../core/store/workspace.ts";
import { agentOf } from "../../agents/registry.ts";
import { openSessionChat, openSessionTerminal, openSessionFromList } from "../sessions/open.ts";
import { SessionRefLink } from "../sessions/SessionRefLink.tsx";
import { useShelfRead } from "../sessions/useShelf.ts";
import { ScheduledRunList, ScheduledSessions, useScheduledRuns } from "./ScheduledSessions.tsx";
import { groupRunsBySchedule, type ScheduledRun } from "./scheduledSessions.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { openChat } from "../chat/open.ts";
import { chatList } from "../chat/api.ts";
import { useChatStore, ensureConvs } from "../chat/store.ts";
import { sessionFolder } from "../../lib/project.ts";
import { useSettings } from "../../lib/settings.ts";
import { useSchedulesStore } from "./store.ts";
import { TargetStateBadge } from "./TargetStateBadge.tsx";
import { useTargetStates } from "./useTargetStates.ts";
import { useRetarget } from "./useRetarget.ts";
import {
  findConv,
  isWarnState,
  latestRunBlockedReason,
  latestRunInfo,
  type LatestRunInfo,
  missingPolicy,
  openBlockedReason,
  retargetOffer,
  type RetargetOffer,
  scheduleTarget,
  type ScheduleTarget,
  type TargetState,
} from "./target.ts";
import {
  useActiveWorkingSet,
  workingSetList,
  toggleWorkingSetMember,
  scheduleInSet,
  repoAtTarget,
} from "../../lib/workingSetsStore.ts";
import type { WorkingSet, ScheduleSetContext } from "../../lib/workingSetsStore.ts";
import { useReposStore } from "../repos/store.ts";
import {
  scheduleList,
  scheduleRuns,
  schedulePause,
  scheduleResume,
  scheduleRunNow,
  scheduleDelete,
} from "./api.ts";
import { ScheduleDetailModal } from "./ScheduleDetailModal.tsx";
import {
  type ScheduleDTO,
  type ScheduleRun,
  readScheduleList,
  scheduleTitle,
  specSummary,
  statusTone,
  statusIcon,
  runStatusLabelKey,
  isManualRun,
  nextRunText,
  sortSchedules,
  failedScheduleKeys,
} from "./read.ts";
import { teamsRunLine } from "./teams.ts";

const POLL_MS = 15000;
// Key of the open detail modal's own target in the target map (it is judged from the copy the modal shows).
const DETAIL_KEY = "\u0000detail";
const runKey = (id: string) => "\u0000run:" + id;
// How long a run that names a schedule waits for the first schedule list before it is shown in the group.
const FIRST_READ_WAIT_MS = 5000;
// Deliberately the same key Section persists to on its own (ui/Section.tsx storeKey), so that
// making it controlled still carries the user's open/closed choice over.
const SECTION_KEY = "af-section-schedules";

// Compact local timestamp for last_run / fired_at (RFC3339 UTC → the viewer's locale).
// next_run shows through nextRunText (the schedule's own zone, or the member's own choice).
function shortLocal(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return fmtDateTime(d, { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" });
}

// Open the session a fire drove. new-mode sessions take the schedule's agent kind, so a
// chat-capable kind opens the mirror and a terminal kind opens the terminal pane.
// An assistant fire (docs/log/38 session_mode=assistant) records the CONVERSATION slug
// ("a"+6 chars) instead of a session name — resolve it via the chat list and open the
// assistant chat pane.
function openRunSession(agentKind: string | undefined, name: string): void {
  if (isConvSlug(name)) {
    void chatList()
      .then((r) => {
        const conv = (r.conversations || []).find((c) => c.slug === name);
        if (conv) openChat(conv.id);
      })
      .catch(() => {});
    return;
  }
  (agentOf(agentKind || "claude").caps.chat ? openSessionChat : openSessionTerminal)(name);
}

/** An assistant fire records a conversation slug where the others record a session name. */
const isConvSlug = (name: string) => /^a[a-z2-7]{6}$/.test(name);

/** The sessions of the listed runs that are off the live list: on the shelf, or still being looked
 * up there. Nothing is claimed while the shelf cannot answer (a stopped workspace, the session list
 * not read yet, a failed read). */
function useArchivedRunSessions(runs: ScheduleRun[] | undefined, tenant: string): { archived: ReadonlySet<string>; checking: ReadonlySet<string> } {
  const sessions = useSessionsStore((s) => s.sessions);
  const loaded = useSessionsStore((s) => s.loaded);
  const running = wsRunning(useWorkspaceStore((s) => s.state));
  const missing = useMemo(() => {
    if (!loaded) return [];
    const live = new Set(sessions.map((x) => x.name));
    return [...new Set((runs ?? []).map((r) => r.session ?? "").filter((n) => n && !isConvSlug(n) && !live.has(n)))];
  }, [runs, sessions, loaded]);
  const shelf = useShelfRead(missing, running, tenant);
  return useMemo(() => {
    const shelved = new Set((shelf.sessions ?? []).map((x) => x.name));
    return { archived: new Set(missing.filter((n) => shelved.has(n))), checking: new Set(shelf.pending ? missing : []) };
  }, [shelf.sessions, shelf.pending, missing]);
}

interface ScheduleRowProps {
  tenant: string;
  s: ScheduleDTO;
  rowBusy: boolean;
  /** The row got a 409 on an approve or edit and its refreshed copy has not arrived: its details stay
   * shut and it cannot be retargeted. */
  detailHeld: boolean;
  runsOpen: boolean;
  runs: ScheduleRun[] | undefined;
  /** Sessions this schedule started (and the ones they spawned), newest first. */
  sessionRuns: ScheduledRun[];
  endedOpen: boolean;
  onEndedOpenChange: (open: boolean) => void;
  /** Working sets (docs/log/52): the defined sets + the derivation context, for the
   * ⋯ menu's membership toggles. */
  wsets: WorkingSet[];
  wctx: ScheduleSetContext;
  /** What the next run acts on, and its state. */
  target: ScheduleTarget | null;
  targetState: TargetState;
  /** Why "Open target session" cannot open anything (null = it can). */
  openBlocked: string | null;
  onOpenTarget: (s: ScheduleDTO) => void;
  /** The handed-over target's successor the schedule can be pointed at, and the action. */
  retarget: RetargetOffer | null;
  onRetarget: (s: ScheduleDTO, to: string) => void;
  /** The ⋯ menu opened: a new-mode schedule reads its latest run now. */
  onMenuOpen: (s: ScheduleDTO) => void;
  onMenuClose: (s: ScheduleDTO) => void;
  /** This tenant's schedule list has arrived (a row left from the previous tenant is not acted on). */
  listReady: boolean;
  onToggleRuns: (s: ScheduleDTO) => void;
  onDetail: (s: ScheduleDTO) => void;
  onPause: (s: ScheduleDTO) => void;
  onRunNow: (s: ScheduleDTO) => void;
  onDelete: (s: ScheduleDTO) => void;
}

function ScheduleRow({ tenant, s, rowBusy, detailHeld, runsOpen, runs, sessionRuns, endedOpen, onEndedOpenChange, wsets, wctx, target, targetState, openBlocked, onOpenTarget, retarget, onRetarget, onMenuOpen, onMenuClose, listReady, onToggleRuns, onDetail, onPause, onRunNow, onDelete }: ScheduleRowProps) {
  const tr = useT();
  const paused = !s.enabled;
  const tone = statusTone(s.last_status);

  // ⋯ menu (also opened by right-click on the row), positioned like SessionRow's menu.
  const menuWrapRef = useRef<HTMLDivElement>(null);
  const menuElRef = useRef<HTMLDivElement>(null);
  const menuBtnRef = useRef<HTMLButtonElement>(null);
  const [menuOpen, setMenuOpen] = useState(false);
  useDismiss([menuWrapRef, menuElRef], menuOpen, () => setMenuOpen(false));
  useMenuRoving(menuElRef, menuOpen);
  useCloseOnAnchorScroll(menuWrapRef, menuOpen, () => setMenuOpen(false));
  useLayoutEffect(() => {
    const el = menuElRef.current;
    const anchor = menuBtnRef.current;
    if (!menuOpen || !el || !anchor) return;
    const a = anchor.getBoundingClientRect();
    placeFixed(el, a.right - el.offsetWidth, a.bottom + 2, menuBtnRef.current?.closest<HTMLElement>(".app-rail"));
  });

  const warnTarget = isWarnState(targetState);
  const shelved = useArchivedRunSessions(runsOpen ? runs : undefined, tenant);
  // While the menu is open the history is (re)read whenever the schedule's last run moves, so a run
  // that fires under an open menu is never answered with the history from before it.
  useEffect(() => {
    if (!menuOpen) return;
    onMenuOpen(s);
    return () => onMenuClose(s);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [menuOpen, s.last_run, s.session_mode, listReady]);

  const runAction = (fn: (s: ScheduleDTO) => void) => {
    setMenuOpen(false);
    fn(s);
  };

  return (
    <div className={"sched-row" + (paused ? " sched-paused" : "")} data-sched-id={s.id}>
      {/* Clicking the row body toggles the run history; the ⋯ menu holds the actions. */}
      <div
        className="sched-main"
        role="button"
        tabIndex={0}
        aria-expanded={runsOpen}
        onClick={() => onToggleRuns(s)}
        onKeyDown={(e) => {
          // Keys from the ⋯ menu (a portal, still inside this element for React) are the menu's own.
          if (e.target !== e.currentTarget) return;
          if (e.key === "Enter" || e.key === " ") {
            e.preventDefault();
            onToggleRuns(s);
          }
        }}
        onContextMenu={(e) => {
          e.preventDefault();
          setMenuOpen(true);
        }}
      >
        <span className={"sched-dot sched-tone-" + tone} title={s.last_status || tr("sched.never_run")}>
          <Icon name={statusIcon(s.last_status)} />
        </span>
        <div className="sched-info">
          <div className="sched-name" title={scheduleTitle(s)}>
            {scheduleTitle(s)}
            {s.approval_pending && <span className="ui-badge ui-badge-warn sched-badge">{tr("sched.held_tag")}</span>}
            {paused && <span className="ui-badge sched-badge">{tr("sched.paused_tag")}</span>}
          </div>
          <div className="sched-sub">
            <code className="sched-spec">{specSummary(s)}</code>
            {s.agent_kind && <span className="sched-kind">{s.agent_kind}</span>}
          </div>
          {warnTarget && (
            <div className="sched-target-state">
              <TargetStateBadge
                state={targetState}
                target={target}
                policy={missingPolicy(s)}
                retarget={retarget ? { offer: retarget, busy: rowBusy || detailHeld || !listReady, onClick: () => onRetarget(s, retarget.to) } : undefined}
                link={(name) => (
                  // A link inside a row that toggles its history: its clicks and keys stay with it.
                  <span onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
                    <SessionRefLink name={name} className="sched-target-link" />
                  </span>
                )}
              />
            </div>
          )}
          <div className="sched-times">
            {!paused && !s.approval_pending && s.next_run_local && (
              <span className="sched-next" title={`${tr("sched.next_run")}: ${s.next_run_local}`}>
                <Icon name="arrow-small-right" /> {nextRunText(s)}
              </span>
            )}
            {s.last_run && (
              <span className="sched-last" title={tr("sched.last_run")}>
                <Icon name="history" /> {shortLocal(s.last_run)}
              </span>
            )}
          </div>
        </div>
        {/* A held schedule never runs until approved: the review opens the details the member approves. */}
        {s.approval_pending && (
          <button
            type="button"
            className="sched-approve-btn"
            disabled={rowBusy || detailHeld}
            onClick={(e) => {
              e.stopPropagation();
              onDetail(s);
            }}
            onKeyDown={(e) => e.stopPropagation()}

          >
            {tr("sched.review_approve")}
          </button>
        )}
        {/* Chevron hints the row expands; the ⋯ menu carries the manage actions. */}
        <Icon name={runsOpen ? "chevron-down" : "chevron-right"} className="sched-caret" />
        <div className="sched-menu-wrap" ref={menuWrapRef} onClick={(e) => e.stopPropagation()}>
          <button
            type="button"
            className="sched-menu-btn"
            title={tr("sched.menu")}
            aria-label={tr("sched.menu")}
            ref={menuBtnRef}
            onClick={() => setMenuOpen((v) => !v)}
          >
            <Icon name="ellipsis" />
          </button>
          {menuOpen &&
            createPortal(
              <div className="ui-menu sched-menu" ref={menuElRef} onMouseDown={(e) => e.stopPropagation()}>
                <button type="button" className="ui-menu-item" disabled={detailHeld} onClick={() => runAction(onDetail)}>
                  <Icon name="edit" /> {tr("sched.detail")}
                </button>
                <button
                  type="button"
                  className="ui-menu-item"
                  disabled={!!openBlocked}
                  title={openBlocked ?? undefined}
                  onClick={() => runAction(onOpenTarget)}
                >
                  <Icon name="link-external" /> {tr("sched.target_open")}
                </button>
                <button type="button" className="ui-menu-item" disabled={rowBusy} onClick={() => runAction(onPause)}>
                  <Icon name={paused ? "debug-start" : "debug-pause"} /> {paused ? tr("sched.resume") : tr("sched.pause")}
                </button>
                <button
                  type="button"
                  className="ui-menu-item"
                  disabled={rowBusy || paused || !!s.approval_pending}
                  onClick={() => runAction(onRunNow)}
                >
                  <Icon name="play" /> {tr("sched.run_now")}
                </button>
                {/* Working sets (docs/log/52): direct-assignment toggles. A membership
                    DERIVED from the schedule's repo / owner conversation / reuse
                    target shows checked-but-disabled — it moves with that entity,
                    not with this toggle. */}
                {wsets.length > 0 && (
                  <>
                    <div className="ui-menu-sep" role="separator" />
                    <div className="ui-menu-caption">{tr("wset.menu_caption")}</div>
                    {wsets.map((w) => {
                      const direct = w.schedules.includes(s.id);
                      const derived = !direct && scheduleInSet(w, s, wctx);
                      return (
                        <button
                          key={w.id}
                          type="button"
                          className="ui-menu-item"
                          disabled={derived}
                          title={derived ? tr("wset.derived_hint") : undefined}
                          onClick={() => {
                            setMenuOpen(false);
                            toggleWorkingSetMember(w.id, "schedules", s.id);
                          }}
                        >
                          <Icon name="check" className={direct || derived ? "wset-check" : "wset-check wset-check--off"} /> {w.name}
                        </button>
                      );
                    })}
                    <div className="ui-menu-sep" role="separator" />
                  </>
                )}
                <button type="button" className="ui-menu-item danger" disabled={rowBusy} onClick={() => runAction(onDelete)}>
                  <Icon name="trash" /> {tr("common.delete")}
                </button>
              </div>,
              document.body,
            )}
        </div>
      </div>

      {runsOpen && (
        <div className="sched-runs">
          {runs === undefined ? (
            <div className="sched-runs-empty">
              <Icon name="loading" spin /> {tr("sched.loading")}
            </div>
          ) : runs.length === 0 ? (
            <div className="sched-runs-empty">{tr("sched.no_runs")}</div>
          ) : (
            runs.map((run, i) => {
              const manual = isManualRun(run.trigger);
              const archived = !!run.session && shelved.archived.has(run.session);
              const openable = !!run.session && !archived && !shelved.checking.has(run.session);
              const teams = teamsRunLine(run.teams);
              return (
                <div
                  key={i}
                  className={"sched-run" + (openable ? " openable" : "")}
                  role={openable ? "button" : undefined}
                  tabIndex={openable ? 0 : undefined}
                  title={openable ? tr("sched.open_session", { name: run.session as string }) : archived ? tr("sched.run_archived_hint") : run.detail || run.status}
                  onClick={openable ? () => openRunSession(s.agent_kind, run.session as string) : undefined}
                  onKeyDown={
                    openable
                      ? (e) => {
                          if (e.key === "Enter" || e.key === " ") {
                            e.preventDefault();
                            openRunSession(s.agent_kind, run.session as string);
                          }
                        }
                      : undefined
                  }
                >
                  <span className={"sched-dot sched-tone-" + statusTone(run.status)}>
                    <Icon name={statusIcon(run.status)} />
                  </span>
                  <span className="sched-run-time">{shortLocal(run.fired_at)}</span>
                  <span className={"sched-run-label sched-tone-" + statusTone(run.status)} title={run.detail || run.status}>
                    {tr(runStatusLabelKey(run.status))}
                  </span>
                  <span className={"sched-run-trigger" + (manual ? " manual" : "")}>
                    {manual ? tr("sched.trigger_manual") : tr("sched.trigger_scheduled")}
                  </span>
                  {teams && (
                    <span className={"sched-run-label sched-tone-" + teams.tone} title={teams.why ? tr(teams.why) : undefined}>
                      {tr(teams.key)}
                      {teams.why && ": " + tr(teams.why)}
                    </span>
                  )}
                  {archived && (
                    <span className="sched-run-label sched-tone-muted">
                      <Icon name="archive" /> {tr("sched.run_archived")}
                    </span>
                  )}
                  {openable && <Icon name="link-external" className="sched-run-open" />}
                </div>
              );
            })
          )}
        </div>
      )}
      {sessionRuns.length > 0 && (
        <div className="sched-sess-under" data-sched-sessions-of={s.id}>
          <ScheduledRunList runs={sessionRuns} endedOpen={endedOpen} onEndedOpenChange={onEndedOpenChange} />
        </div>
      )}
    </div>
  );
}

// Rendered inside the Section body: its unmount is the real "body went away" signal. `mounted`
// is false from that unmount on, so a layout effect of the parent that runs in the same commit
// (child cleanups run first) can tell the body is already gone.
function BodyMark({ mounted, onUnmount }: { mounted: { current: boolean }; onUnmount: () => void }) {
  useLayoutEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      onUnmount();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  return null;
}

export const SchedulesSection = memo(function SchedulesSection() {
  const tenant = useTenantStore((s) => s.tenant);
  const toast = useToast();
  const askConfirm = useConfirm();
  const tr = useT();

  const [items, setItems] = useState<ScheduleDTO[]>([]);
  const [loaded, setLoaded] = useState(false);
  // Whose list `items` is. `loaded` stays true across a tenant switch while the rows on screen
  // are still the previous tenant's, and those must not be published as this tenant's failures.
  const [loadedFor, setLoadedFor] = useState<string | null>(null);
  // The same, for handlers that answer after the render they were made in.
  const listTenant = useRef<string | null>(null);
  // Why the fetch failed ("" = it succeeded). Kept so an empty list and a failure do not
  // look the same.
  const [loadErr, setLoadErr] = useState("");
  // Has this visit to the tenant's first read settled (answered, failed, or taken longer than
  // FIRST_READ_WAIT_MS so a list that never answers cannot hide the sessions already fetched)?
  // One flag reset on every tenant change, so nothing from an earlier visit (an expiry, an error,
  // a list that did load) can end the wait of this one.
  const [firstReadDone, setFirstReadDone] = useState(false);
  // Generation counter (an effect dep) so the retry button re-runs load.
  const [reloadTick, setReloadTick] = useState(0);
  const [busy, setBusy] = useState<Record<string, boolean>>({});
  const [openRuns, setOpenRuns] = useState<string | null>(null);
  const [runs, setRuns] = useState<Record<string, ScheduleRun[]>>({});
  const [detail, setDetail] = useState<ScheduleDTO | null>(null);
  useLayoutEffect(() => {
    setDetail(null);
  }, [tenant]);
  // The rows whose approve or edit answered 409: the copy on screen is the rejected generation, so
  // opening or retargeting it again would only earn a second 409. Held from the 409 until a list read
  // begun after it lands (the guard's "hold" lane), so no stale copy can reopen the
  // details. A Set because a second row can be refused while the first one's re-read is still out.
  const [staleIds, setStaleIds] = useState<ReadonlySet<string>>(() => new Set());
  // The section owns its open state (a controlled Section) because a reveal from a
  // notification has to open it. The key is the one Section persists to itself, so an
  // existing open/closed choice still applies.
  const [sectionStored, setSectionOpen] = useFold(SECTION_KEY);
  const sectionOpen = sectionStored !== false;
  const reveal = useSchedulesStore((s) => s.reveal);
  const setFailed = useSchedulesStore((s) => s.setFailed);
  const clearFailed = useSchedulesStore((s) => s.clearFailed);
  const serRef = useRef("");
  // Working sets (docs/log/52): a CP-persisted schedule DERIVES its membership — from repo /
  // owner_conv (the conversation it was created in) / reuse_target (conversation slug or
  // session name). What cannot be derived is assigned directly from the row menu
  // (set.schedules).
  const wset = useActiveWorkingSet();
  const wsets = workingSetList(useSettings());
  const sessions = useSessionsStore((s) => s.sessions);
  const convs = useChatStore((s) => s.convs);
  const repos = useReposStore((s) => s.repos);
  // Resolving slug→id (the reuse_target of an assistant fire) needs the conversation list, so
  // load it once even when AssistantSection is not mounted. Not needed without working sets.
  useEffect(() => {
    if (wsets.length) void ensureConvs();
  }, [wsets.length]);
  const wctx = useMemo<ScheduleSetContext>(
    () => ({
      convIdBySlug: (slug) => (convs ?? []).find((c) => c.slug === slug)?.id,
      folderOfSession: (name) => {
        const x = sessions.find((ss) => ss.name === name);
        return x ? sessionFolder(x) : undefined;
      },
      repoOfFolder: (folder, target) => repoAtTarget(repos, folder, target),
    }),
    [convs, sessions, repos],
  );

  // Refetch on mount / tenant switch / retry, and poll while mounted (CP is pull-only —
  // no push). A failed fetch keeps the rows already on screen and surfaces the reason: it
  // must never read as "there are no schedules" (readScheduleList).
  //
  // The guard drops a read started under an older tenant (or before a retry) and a read older
  // than one that already landed, while answers slower than the period still show. The list and
  // the banner are separate lanes: a failed tick must not stop the switch's own first read,
  // started just before it, from replacing the previous tenant's rows (#4815).
  //
  // `extra` is a read started beside the poll's own: its failure does not end the wait for this
  // tenant's first read, which is still out and settles the wait itself.
  const load = (tk: ReadTicket, extra = false) =>
    scheduleList()
      .then((res) => {
        if (!tk.current()) return;
        const { items: arr, error } = readScheduleList(res);
        if (!arr) {
          if (tk.land("status")) setLoadErr(errText(error) || t("sched.load_failed"));
          if (!extra) setFirstReadDone(true);
          return;
        }
        if (tk.land("status")) setLoadErr("");
        if (tk.land("list")) {
          if (tk.land("hold")) setStaleIds((cur) => (cur.size ? new Set() : cur));
          const ser = JSON.stringify(arr);
          if (ser !== serRef.current) {
            serRef.current = ser;
            setItems(arr);
          }
          setLoaded(true);
          setLoadedFor(tenant);
          listTenant.current = tenant;
        }
        setFirstReadDone(true);
      })
      .catch(() => {
        // Thrown = the network dropped (api() resolves CP errors instead).
        if (!tk.current()) return;
        if (tk.land("status")) setLoadErr(t("sched.load_failed"));
        if (!extra) setFirstReadDone(true);
      });
  const guard = useGuardedPoll((tk) => void load(tk), POLL_MS, [tenant, reloadTick]);
  // After a row action's answer (applied, or refused with a 409): a list read begun before it may
  // still carry the old row, so drop those and read again at once. The new read is what makes
  // dropping safe: one of the dropped reads may be the one a 409 started, and its row stays held
  // until a list lands. While the rows on screen are still another tenant's (A -> B -> A) nothing is
  // dropped: the read that replaces them must land, and the new one lands after it. Nothing is done
  // once the member has moved to another tenant: the answer is not about its list.
  // `refused` is the row a 409 was about: held until a read begun from here on lands the list.
  const rereadList = (refused?: string) => {
    if (useTenantStore.getState().tenant !== tenant) return;
    if (refused !== undefined) {
      guard.claim("hold");
      setStaleIds((cur) => new Set(cur).add(refused));
    }
    if (listTenant.current === tenant) guard.claim("list");
    const tk = guard.begin();
    if (tk.current()) void load(tk, true); // not once the section has unmounted
  };

  const sorted = useMemo(() => sortSchedules(items), [items]);
  // A row asked for by name (a notification, the Assistant) is listed even outside the active working
  // set, or the request would lead nowhere. Choosing a set again ends that,
  // and so does another tenant: the scroll it still owes would come at an unrelated moment.
  const [asked, setAsked] = useState<string | null>(null);
  const askedScroll = useRef<string | null>(null);
  const askedScope = JSON.stringify([tenant, wset?.id]);
  const askedIn = useRef(askedScope);
  if (askedIn.current !== askedScope) {
    askedIn.current = askedScope;
    askedScroll.current = null;
    if (asked) setAsked(null);
  }
  const scoped = useMemo(
    () => (wset ? sorted.filter((s) => s.id === asked || scheduleInSet(wset, s, wctx)) : sorted),
    [sorted, wset, wctx, asked],
  );
  const scheduledRuns = useScheduledRuns();
  // Runs go under the row of the schedule that started them; the rows listed are the ones shown.
  // Until this tenant's first read has settled the list of schedules is unknown, so a run that
  // names a schedule is held back rather than shown in the group and then moved under its row
  // (which would drop an open fold or the focus). A failed first read ends the wait.
  // Layout effect so the flag is cleared before paint: leaving a tenant and coming back is a new
  // first read.
  useLayoutEffect(() => {
    const id = setTimeout(() => setFirstReadDone(true), FIRST_READ_WAIT_MS);
    return () => {
      clearTimeout(id);
      setFirstReadDone(false);
    };
  }, [tenant]);
  const firstReadPending = !firstReadDone;
  const grouped = useMemo(() => {
    const g = groupRunsBySchedule(scheduledRuns, new Set(scoped.map((s) => s.id)));
    return firstReadPending ? { ...g, rest: g.rest.filter((r) => !r.scheduleId) } : g;
  }, [scheduledRuns, scoped, firstReadPending]);
  // "Finished N" fold state per group ("" = the unscheduled group, else a schedule id), owned here
  // so a finished run the member opened in the unscheduled group stays open when a late schedule
  // list moves it under its schedule row (a fresh list instance would start closed).
  const [endedOpen, setEndedOpen] = useState<Record<string, boolean>>({});
  const setEnded = (key: string, v: boolean) => setEndedOpen((m) => (!!m[key] === v ? m : { ...m, [key]: v }));
  // Section unmounts its body when closed, but never under SoloSection, so the section's own
  // open flag cannot tell: BodyMark's unmount resets every fold.
  const prevRestEnded = useRef<Map<string, string>>(new Map());
  const bodyMounted = useRef(false);
  useLayoutEffect(() => {
    const prev = prevRestEnded.current;
    const next = new Map<string, string>();
    for (const r of grouped.rest) if (!r.live) next.set(r.root.name, "");
    prevRestEnded.current = next;
    // A fold's state lives as long as its group does (the list unmounts when it has no runs at
    // all); one kept past that would open a later, unrelated fold.
    const keep = new Set<string>();
    if (grouped.rest.length) keep.add("");
    for (const [id, list] of grouped.bySchedule) if (list.length) keep.add(id);
    // No carry once the body is gone: `endedOpen` here is the previous render's, and a carry
    // queued after BodyMark's reset in the same commit would bring a fold back open on reopen.
    const carry = new Set<string>();
    if (bodyMounted.current && endedOpen[""]) {
      for (const [id, list] of grouped.bySchedule) {
        if (list.some((r) => !r.live && prev.get(r.root.name) === "")) carry.add(id);
      }
    }
    setEndedOpen((m) => {
      const out: Record<string, boolean> = {};
      for (const k of Object.keys(m)) if (m[k] && keep.has(k)) out[k] = true;
      for (const id of carry) out[id] = true;
      const same = Object.keys(out).length === Object.keys(m).filter((k) => m[k]).length && Object.keys(out).every((k) => m[k]);
      return same ? m : out;
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [grouped]);
  const running = wsRunning(useWorkspaceStore((st) => st.state));
  // The latest run of each new-mode schedule, read when its row menu opens, with the tenant it was
  // read for: an answer that lands after a tenant switch is dropped, and one left from another
  // tenant is not shown.
  const [latestRuns, setLatestRuns] = useState<Record<string, { tenant: string; lastRun: string; info: LatestRunInfo }>>({});
  // The row whose menu is open: only its latest run's session is looked up on the shelf, so a closed
  // menu costs no archive reads.
  const [menuFor, setMenuFor] = useState<string | null>(null);
  // Generation of the tenant, and the order of the reads of each row: an answer is applied only when
  // nothing newer was asked for that row and the tenant is still the one it was asked under (an
  // A -> B -> A switch is a new generation, though the tenant's name is the same again).
  const tenantGen = useRef(0);
  useLayoutEffect(() => {
    tenantGen.current++;
    setLatestRuns({});
    setMenuFor(null);
  }, [tenant]);
  const readSeq = useRef<Record<string, number>>({});
  const loadLatestRun = async (x: ScheduleDTO) => {
    setMenuFor(x.id);
    // Not before this tenant's own list is in: a row left over from the previous tenant must not
    // start a read under the new one.
    if (x.session_mode !== "new" || !x.last_run || loadedFor !== tenant) return;
    const tn = tenant;
    const gen = tenantGen.current;
    const lastRun = x.last_run;
    const seq = (readSeq.current[x.id] = (readSeq.current[x.id] ?? 0) + 1);
    setLatestRuns((m) => ({ ...m, [x.id]: { tenant: tn, lastRun, info: { state: "loading" } } }));
    let info: LatestRunInfo;
    try {
      info = latestRunInfo(await scheduleRuns(x.id));
    } catch {
      info = { state: "error" };
    }
    if (tenantGen.current !== gen || readSeq.current[x.id] !== seq) return;
    setLatestRuns((m) => ({ ...m, [x.id]: { tenant: tn, lastRun, info } }));
  };
  // The history read for the run the row shows now, or nothing: one read for an earlier last_run
  // is not an answer about this one.
  const latestInfoOf = (x: ScheduleDTO): LatestRunInfo | undefined => {
    const e = latestRuns[x.id];
    return e && e.tenant === tenant && e.lastRun === x.last_run ? e.info : undefined;
  };
  // What each row acts on at its next fire, and whether that target can still run. The open detail
  // modal is judged from its own copy of the schedule (it is a snapshot; the row may have moved on).
  // A new-mode schedule has no target of its own: its latest run's session (read when its menu is
  // opened, below) is judged under the key runKey(id).
  const targets = useMemo(() => {
    const m = new Map<string, ScheduleTarget | null>();
    for (const x of scoped) {
      m.set(x.id, scheduleTarget(x));
      const info = x.session_mode === "new" && x.id === menuFor ? latestInfoOf(x) : undefined;
      if (info?.state === "session") m.set(runKey(x.id), { name: info.session, conv: false });
    }
    if (detail) m.set(DETAIL_KEY, scheduleTarget(detail));
    return m;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [scoped, detail, latestRuns, tenant, menuFor]);
  const targetStates = useTargetStates(targets, tenant, loadedFor === tenant);
  const stateOf = (key: string): TargetState => targetStates.get(key) ?? { kind: "unknown" };
  // An assistant target is a conversation: whether it still exists comes from the conversation list,
  // asked for again at each poll until it has arrived (a failed read or a tenant reset empties it).
  const needsConvs = useMemo(() => [...targets.values()].some((x) => x?.conv), [targets]);
  useEffect(() => {
    if (!needsConvs || !running) return;
    void ensureConvs();
    const id = setInterval(() => void ensureConvs(), POLL_MS);
    return () => clearInterval(id);
  }, [needsConvs, tenant, running]);
  const openBlockedOf = (x: ScheduleDTO): string | null => {
    if (x.session_mode === "new") {
      if (!x.last_run) return t("sched.target_none");
      const info = latestInfoOf(x);
      const name = info?.state === "session" ? info.session : "";
      return latestRunBlockedReason(info, stateOf(runKey(x.id)), sessions.find((ss) => ss.name === name), running);
    }
    const tg = targets.get(x.id) ?? null;
    const session = tg && !tg.conv ? sessions.find((ss) => ss.name === tg.name) : undefined;
    return openBlockedReason(tg, stateOf(x.id), session, running, missingPolicy(x));
  };
  const activeCount = useMemo(() => scoped.filter((s) => s.enabled).length, [scoped]);
  // From the rows the active working set lists, not from everything loaded: opening the view
  // acknowledges what it publishes, and a failure the view does not show must stay unread.
  // Nothing is published until this tenant's list has arrived: an empty list that merely has
  // not loaded would prune every acknowledged failure.
  useEffect(() => {
    if (loadedFor !== tenant) clearFailed();
    else setFailed(failedScheduleKeys(scoped), failedScheduleKeys(sorted));
  }, [scoped, sorted, loadedFor, tenant, setFailed, clearFailed]);
  useEffect(() => clearFailed, [clearFailed]);
  // The Sessions view lists the worktree children of the schedules flagged here (sessionAutoKind).
  // Published from the whole loaded list, not the working-set scope: the set narrows rows, not meaning.
  const setShownIds = useSchedulesStore((s) => s.setShownIds);
  useEffect(() => {
    setShownIds(loadedFor === tenant ? sorted.filter((x) => x.show_in_sessions === true).map((x) => x.id) : []);
  }, [sorted, loadedFor, tenant, setShownIds]);
  useEffect(() => () => setShownIds([]), [setShownIds]);

  const setRowBusy = (id: string, v: boolean) => setBusy((b) => ({ ...b, [id]: v }));

  // Apply a returned DTO to local state so the row updates without waiting for the poll.
  const applyDTO = (dto: ScheduleDTO | { error?: unknown }) => {
    if (dto && typeof dto === "object" && "id" in dto) {
      const s = dto as ScheduleDTO;
      setItems((cur) => cur.map((x) => (x.id === s.id ? s : x)));
      serRef.current = ""; // force the next poll to re-apply (order may have changed)
      rereadList();
      return true;
    }
    return false;
  };

  const doToggle = async (s: ScheduleDTO) => {
    if (busy[s.id]) return;
    setRowBusy(s.id, true);
    try {
      const res = s.enabled ? await schedulePause(s.id) : await scheduleResume(s.id);
      if (!applyDTO(res)) {
        toast(t("sched.action_failed"), { kind: "warn" });
        return;
      }
      toast(s.enabled ? t("sched.paused") : t("sched.resumed"), { kind: "success" });
    } catch {
      toast(t("sched.action_failed"), { kind: "warn" });
    } finally {
      setRowBusy(s.id, false);
    }
  };

  // The CP refused a write made from the copy on screen: hold the row and read the list again.
  const markStale = (id: string) => rereadList(id);

  const retargetTo = useRetarget();
  const doRetarget = async (s: ScheduleDTO, to: string) => {
    if (busy[s.id]) return;
    setRowBusy(s.id, true);
    try {
      const dto = await retargetTo(s, to, () => markStale(s.id));
      if (dto) applyDTO(dto);
    } finally {
      setRowBusy(s.id, false);
    }
  };

  const doRunNow = async (s: ScheduleDTO) => {
    if (busy[s.id]) return;
    setRowBusy(s.id, true);
    try {
      const res = await scheduleRunNow(s.id);
      if (!applyDTO(res)) {
        toast(t("sched.action_failed"), { kind: "warn" });
        return;
      }
      const warning = (res as ScheduleDTO).warning;
      if (warning) toast(warning, { kind: "warn", duration: 8000 });
      else toast(t("sched.run_now_queued"), { kind: "success" });
    } catch {
      toast(t("sched.action_failed"), { kind: "warn" });
    } finally {
      setRowBusy(s.id, false);
    }
  };

  const doDelete = async (s: ScheduleDTO) => {
    if (busy[s.id]) return;
    // The same ConfirmDialog as every other destructive action; never the blocking native
    // confirm().
    const ok = await askConfirm({
      title: t("sched.delete_title"),
      body: t("sched.delete_confirm", { name: scheduleTitle(s) }),
      confirmLabel: t("common.delete"),
      danger: true,
    });
    if (!ok) return;
    setRowBusy(s.id, true);
    try {
      const r = await scheduleDelete(s.id);
      if (!r.ok) {
        toast(t("common.delete_failed"), { kind: "warn" });
        return;
      }
      setItems((cur) => cur.filter((x) => x.id !== s.id));
      serRef.current = ""; // the next list is applied even if it equals the last one
      rereadList();
      if (openRuns === s.id) setOpenRuns(null);
      toast(t("sched.deleted"), { kind: "success" });
    } catch {
      toast(t("common.delete_failed"), { kind: "warn" });
    } finally {
      setRowBusy(s.id, false);
    }
  };

  const loadRuns = async (id: string) => {
    setOpenRuns(id);
    try {
      const res = await scheduleRuns(id);
      const list = res && typeof res === "object" && "runs" in res ? (res as { runs: ScheduleRun[] }).runs : [];
      setRuns((r) => ({ ...r, [id]: Array.isArray(list) ? list : [] }));
    } catch {
      setRuns((r) => ({ ...r, [id]: [] }));
    }
  };

  // The target is looked up when the item is used, not when the menu was drawn: the list may have
  // moved on.
  const openSessionNamed = (name: string) => {
    const x = useSessionsStore.getState().sessions.find((ss) => ss.name === name);
    if (!x || !openSessionFromList(x, false, wsRunning(useWorkspaceStore.getState().state))) {
      toast(t("sched.reuse_unavailable", { name }), { kind: "warn" });
    }
  };
  const openTarget = (x: ScheduleDTO) => {
    if (x.session_mode === "new") {
      // The menu read the history when it opened; the item is only enabled once that found a session.
      const info = latestInfoOf(x);
      if (info?.state === "session") openSessionNamed(info.session);
      return;
    }
    const tg = scheduleTarget(x);
    if (!tg) return;
    if (tg.conv) {
      const c = findConv(useChatStore.getState().convs, tg.name);
      if (c) openChat(c.id);
      else toast(t("sched.reuse_unavailable", { name: tg.name }), { kind: "warn" });
      return;
    }
    openSessionNamed(tg.name);
  };

  const toggleRuns = async (s: ScheduleDTO) => {
    if (openRuns === s.id) {
      setOpenRuns(null);
      return;
    }
    await loadRuns(s.id);
  };

  // Arriving from the notification centre to find out why a run did not happen
  // (docs/log/38). The destination is the run history, not the row itself — the reason for
  // the failure is written nowhere else — and the section is usually collapsed, so open it
  // too. Like FilesSection, a controlled Section plus our own persistence, so the user's
  // open/closed choice (af-section-schedules) carries over.
  useEffect(() => {
    const id = reveal.id;
    if (!id) return;
    setSectionOpen(true);
    setAsked(id);
    askedScroll.current = id;
    void loadRuns(id);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [reveal.n]);
  // The row exists once the section is open and the list has loaded, which can be some renders later.
  useEffect(() => {
    const id = askedScroll.current;
    if (!id || !sectionOpen || !scoped.some((s) => s.id === id)) return;
    const frame = requestAnimationFrame(() => {
      if (askedScroll.current !== id) return; // the scope changed, and its cleanup is still to come
      askedScroll.current = null;
      document.querySelector(`[data-sched-id="${CSS.escape(id)}"]`)?.scrollIntoView({ block: "nearest" });
    });
    return () => cancelAnimationFrame(frame); // this effect asks again if the scroll is still owed
  }, [reveal.n, sectionOpen, scoped, askedScope]);

  return (
    <Section
      title={tr("sched.title")}
      icon="calendar"
      count={activeCount}
      open={sectionOpen}
      onToggle={() => setSectionOpen(!sectionOpen)}
    >
      <BodyMark mounted={bodyMounted} onUnmount={() => setEndedOpen({})} />
      {/* A failed fetch is shown as its own state, not as "empty" (the rows on screen stay). */}
      {loadErr && (
        <div className="sched-load-err" role="status" title={loadErr}>
          <Icon name="warning" />
          <span className="sched-load-err-msg">{tr("sched.load_failed")}</span>
          <button type="button" className="sched-retry" onClick={() => setReloadTick((n) => n + 1)}>
            {tr("sched.retry")}
          </button>
        </div>
      )}
      {!loadErr && loaded && items.length === 0 ? (
        <div className="pane-empty">{tr("sched.empty")}</div>
      ) : !loadErr && loaded && scoped.length === 0 ? (
        // Empty only because the working set filtered it (schedules do exist) — kept
        // distinct from genuinely empty.
        <div className="pane-empty">{tr("wset.no_schedules")}</div>
      ) : (
        <div className="sched-list">
          {scoped.map((s) => (
            <ScheduleRow
              key={s.id}
              tenant={tenant}
              s={s}
              rowBusy={!!busy[s.id]}
              detailHeld={loadedFor !== tenant || staleIds.has(s.id)}
              runsOpen={openRuns === s.id}
              runs={openRuns === s.id ? runs[s.id] : undefined}
              sessionRuns={grouped.bySchedule.get(s.id) ?? []}
              endedOpen={!!endedOpen[s.id]}
              onEndedOpenChange={(v) => setEnded(s.id, v)}
              wsets={wsets}
              wctx={wctx}
              target={targets.get(s.id) ?? null}
              targetState={stateOf(s.id)}
              openBlocked={openBlockedOf(s)}
              onOpenTarget={openTarget}
              retarget={retargetOffer(s, stateOf(s.id), sessions, running)}
              onRetarget={(x, to) => void doRetarget(x, to)}
              onMenuOpen={(x) => void loadLatestRun(x)}
              onMenuClose={(x) => setMenuFor((cur) => (cur === x.id ? null : cur))}
              listReady={loadedFor === tenant}
              onToggleRuns={(x) => void toggleRuns(x)}
              // A form parked behind an opened session keeps the copy it was seeded from: swapped for
              // the row's newer one, its untouched fields would read as edits and undo that change.
              // A copy per opening, so that onClose below can tell two forms of one row apart.
              onDetail={(x) => setDetail((cur) => (cur?.id === x.id ? cur : { ...x }))}
              onPause={(x) => void doToggle(x)}
              onRunNow={(x) => void doRunNow(x)}
              onDelete={(x) => void doDelete(x)}
            />
          ))}
        </div>
      )}
      <ScheduledSessions runs={grouped.rest} endedOpen={!!endedOpen[""]} onEndedOpenChange={(v) => setEnded("", v)} />
      {detail && (
        <ScheduleDetailModal
          // Opening another schedule must seed its own form, even if the previous editor was parked.
          key={detail.id}
          s={detail}
          // Only this form: a write answered late must not close the one opened since.
          onClose={() => setDetail((cur) => (cur === detail ? null : cur))}
          scheduleTarget={targets.get(DETAIL_KEY) ?? null}
          targetState={stateOf(DETAIL_KEY)}
          retarget={retargetOffer(detail, stateOf(DETAIL_KEY), sessions, running)}
          onRetarget={(to, onStale) => retargetTo(detail, to, onStale)}
          onStale={() => markStale(detail.id)}
          onSaved={(dto) => {
            applyDTO(dto);
            setDetail((cur) => (cur === detail ? null : cur));
          }}
        />
      )}
    </Section>
  );
});
