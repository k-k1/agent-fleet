import { useEffect, useRef, useState } from "react";
import { Button } from "../../ui/Button.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { useDismiss } from "../../lib/useDismiss.ts";
import { TOAST_ICONS, useToast } from "../../ui/ToastProvider.tsx";
import { setSetting, useSettings } from "../../lib/settings.ts";
import { useToastLog, type ToastLogItem } from "../../lib/toastLog.ts";
import { markPressed, openNotificationTarget, replayNotification, useNotificationStore, unseenByGroup, type FleetNotification } from "./store.ts";
import { NOTIFICATION_GROUPS, notificationGroup, notificationProject, type NotificationGroup } from "./group.ts";
import { useOpenSignal } from "../../core/store/uiOpen.ts";
import { relTime } from "../../lib/intl.ts";
import { useT, type MsgKey } from "../../lib/i18n/index.ts";
import { notificationKindLabel, notificationRowSubtitle } from "./wording.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { useSessionUI } from "../sessions/ui.ts";
type Filter = "all" | NotificationGroup;
const GROUP_LABEL: Record<NotificationGroup, MsgKey> = {
  sessions: "noti.group_sessions", project: "noti.group_project", assistant: "noti.group_assistant",
};
const FILTERS: [Filter, MsgKey][] = [["all", "noti.group_all"], ...NOTIFICATION_GROUPS.map((g): [Filter, MsgKey] => [g, GROUP_LABEL[g]])];

// Relative time for a notification; delegated to the shared implementation (lib/intl).
const relative = (at: string): string => relTime(at);

export function NotificationCenter() {
  const tr = useT();
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);
  const toast = useToast();
  const s = useSettings();
  const store = useNotificationStore();
  const { items, unseenCount, maxSeq } = store;
  const [filter, setFilter] = useState<Filter>("all");
  const logItems = useToastLog((st) => st.items);
  useDismiss(ref, open, () => setOpen(false));
  const focused = useRef(false);
  // Keyboard selection: once the center opens, focus the first row and let ↑/↓ (Home/End)
  // rove between rows; Enter activates the focused notification natively (each row is a
  // button — Ctrl/⌘+Enter opens it in a new pane, handled in FleetRow). Escape closes via
  // useDismiss. Log rows are made focusable so they're reachable in the sweep too.
  useEffect(() => {
    if (!open) {
      focused.current = false;
      return;
    }
    const list = ref.current?.querySelector<HTMLElement>(".notification-list");
    if (!list) return;
    const rowsOf = () => Array.from(list.querySelectorAll<HTMLElement>(".notification-item"));
    for (const el of rowsOf()) if (el.tagName !== "BUTTON") el.tabIndex = 0;
    // Focus the first row on open. After that only a lost focus (its row went away) is put back:
    // a filter button keeps it, and a reader keeps their row when a new one arrives.
    const raf = requestAnimationFrame(() => {
      const first = rowsOf()[0];
      if (!first) return;
      if (!focused.current ? !list.contains(document.activeElement) : document.activeElement === document.body) first.focus();
      focused.current = true;
    });
    const onKey = (e: KeyboardEvent) => {
      const l = rowsOf();
      if (!l.length) return;
      const i = l.indexOf(document.activeElement as HTMLElement);
      if (e.key === "ArrowDown") {
        e.preventDefault();
        l[i < 0 ? 0 : (i + 1) % l.length].focus();
      } else if (e.key === "ArrowUp") {
        e.preventDefault();
        l[i < 0 ? l.length - 1 : (i - 1 + l.length) % l.length].focus();
      } else if (e.key === "Home") {
        e.preventDefault();
        l[0].focus();
      } else if (e.key === "End") {
        e.preventDefault();
        l[l.length - 1].focus();
      }
    };
    list.addEventListener("keydown", onKey);
    return () => {
      cancelAnimationFrame(raf);
      list.removeEventListener("keydown", onKey);
    };
  }, [open, filter, items.length, logItems.length]);
  // Badge counts both unseen server notifications and unseen local toast-log entries.
  const unseen = unseenCount + logItems.reduce((n, i) => (i.seen ? n : n + 1), 0);
  const byGroup = unseenByGroup(store);
  // Under a filter, what "mark all as read" would mark: the rows shown.
  const shownIds = items.filter((n) => !n.seen && notificationGroup(n) === filter).map((n) => n.id);
  // Opening the center is NOT an acknowledgement. The same unseen flag now draws the
  // per-session dots (rail rows, background pane tabs, folded nodes), so clearing everything
  // on a glance at the bell would wipe the dot of every session the user never opened —
  // which is the one thing those dots exist to survive. Acknowledging is explicit:
  // activating a row (which navigates to it), showing the session in a pane, or this button.
  const show = () => setOpen((v) => !v);
  const markAllSeen = () => {
    // Under a filter, only what the filter shows: marking what is hidden would be a surprise.
    if (filter !== "all") {
      // By id: exactly the rows on screen, whatever the Control Plane's version.
      void useNotificationStore.getState().markSeen(undefined, shownIds);
      return;
    }
    if (maxSeq) void useNotificationStore.getState().markSeen(maxSeq);
    useToastLog.getState().markAllSeen();
  };
  // Keyboard: Ctrl/⌘+K g n toggles the center just like clicking the bell.
  useOpenSignal("notifications", show);
  const activate = async (n: FleetNotification, split: boolean) => {
    const r = await openNotificationTarget(n, split);
    // "not in the list" is about a session, so it must not appear when the conversation was the
    // thing that vanished — openNotificationTarget already toasted that reason — nor when the
    // notification never targeted a session at all (noDestination; arch-residue is one), nor
    // for a handoff that is no longer pending (handoffClosed, also already toasted).
    if (!r.opened && !r.noDestination && !r.handoffClosed && r.missingConversation === undefined) toast(tr("noti.session_not_in_list"), { kind: "warn" });
    if (r.opened) setOpen(false);
    markPressed(n);
  };
  // Merge server (fleet) notifications with the local toast log into one time-ordered list.
  // The toast log is this browser's own and belongs to no group, so only "all" has it.
  const rows = [
    ...items.filter((n) => filter === "all" || notificationGroup(n) === filter)
      .map((n) => ({ src: "fleet" as const, at: new Date(n.createdAt).getTime(), n })),
    ...(filter === "all" ? logItems : []).map((l) => ({ src: "log" as const, at: new Date(l.createdAt).getTime(), l })),
  ].sort((a, b) => b.at - a.at);
  return <div className="notification-wrap" ref={ref}>
    <Button data-launch-delivery-focus className="gear notification-btn" title={tr("noti.notifications")} aria-label={tr("noti.notifications")} aria-expanded={open} onClick={show}>
      <Icon name="bell" />{unseen > 0 && <span className="notification-badge">{unseen > 9 ? "9+" : unseen}</span>}
    </Button>
    {open && <section className="notification-panel" role="dialog" aria-label={tr("noti.center")}>
      <header>
        <div className="notification-titles"><strong>{tr("noti.notifications")}</strong><span>{tr("noti.past_7_days")}</span></div>
        <div className="notification-head-actions">
          <Button className={"notification-mute" + (s.ttsSessionNotify ? " notification-mute--on" : "")}
            title={s.ttsSessionNotify ? tr("noti.tts_on") : tr("noti.tts_off")}
            aria-label={tr("noti.tts_aria")} aria-pressed={s.ttsSessionNotify}
            onClick={() => setSetting("ttsSessionNotify", !s.ttsSessionNotify)}>
            <Icon name={s.ttsSessionNotify ? "unmute" : "mute"} /><span>{tr("noti.tts_label")}</span>
          </Button>
          {/* Icon-only: the panel is 380px wide and the voice toggle beside it already
              carries a word. Disabled rather than hidden, so the control does not appear
              and vanish as notifications arrive. */}
          <Button className="notification-readall" disabled={filter === "all" ? unseen === 0 : shownIds.length === 0}
            title={tr("noti.mark_all_read")} aria-label={tr("noti.mark_all_read")}
            onClick={markAllSeen}>
            <Icon name="check-all" />
          </Button>
        </div>
      </header>
      <div className="notification-filter" role="group" aria-label={tr("noti.filter")}>
        {FILTERS.map(([f, label]) => {
          const n = f === "all" ? unseen : byGroup[f];
          return <Button key={f} className="notification-filter-btn"
            aria-pressed={filter === f} onClick={() => setFilter(f)}
            aria-label={n > 0 ? `${tr(label)}, ${tr("noti.filter_unread", { n })}` : undefined}>
            <span>{tr(label)}</span>
            {n > 0 && <span className="notification-filter-count">{n > 99 ? "99+" : n}</span>}
          </Button>;
        })}
      </div>
      {"Notification" in window && Notification.permission === "default" &&
        <Button className="notification-permission" onClick={() => void Notification.requestPermission()}>{tr("noti.allow_desktop")}</Button>}
      <div className="notification-list">
        {rows.length === 0 ? <p className="notification-empty">{tr("noti.empty")}</p> : rows.map((row) =>
          row.src === "log"
            ? <LogRow key={"l:" + row.l.id} l={row.l} />
            : <FleetRow key={"f:" + row.n.id} n={row.n} onActivate={(n, split) => void activate(n, split)} />)}
      </div>
    </section>}
  </div>;
}

// Unread marker (leading dot). Reserved column keeps read/unread rows aligned; role=img so
// the unread state is announced, aria-hidden when read.
function Dot({ seen }: { seen: boolean }) {
  const tr = useT();
  return seen
    ? <span className="notification-dot" aria-hidden="true" />
    : <span className="notification-dot" role="img" aria-label={tr("noti.unread")} />;
}

function FleetRow({ n, onActivate }: { n: FleetNotification; onActivate: (n: FleetNotification, split: boolean) => void }) {
  const tr = useT();
  // A budget stop's one action (#1054): raise the cap and resume. Offered only while the session
  // is still stopped by it — once resumed or raised elsewhere, the button would do nothing new.
  const budgetSession = useSessionsStore((st) =>
    n.kind === "spend-budget" && n.target.type === "session" ? st.sessions.find((x) => x.name === n.target.id) : undefined);
  const openBudget = useSessionUI((u) => u.openBudget);
  const canRaise = !!budgetSession && !budgetSession.alive && !!budgetSession.spendCapHitAt;
  const watchWakeFailed = n.kind === "watch-wake-failed";
  return <div className={"notification-row" + (n.seen ? "" : " unread")}>
    <Dot seen={n.seen} />
    <Button className={"notification-item" + (watchWakeFailed ? " notification-item--watch-wake" : "")}
      onClick={(e) => onActivate(n, e.ctrlKey || e.metaKey)}
      // Enter opens in the active pane; Ctrl/⌘+Enter in a new pane. Handled here (not left
      // to the native click) so the modifier is honored consistently across browsers.
      onKeyDown={(e) => { if (e.key === "Enter") { e.preventDefault(); onActivate(n, e.ctrlKey || e.metaKey); } }}
      onMouseDown={(e) => e.button === 1 && e.preventDefault()}
      onAuxClick={(e) => { if (e.button === 1) { e.preventDefault(); onActivate(n, true); } }}>
      <Icon name={n.kind === "answer-ready" ? "check"
        : watchWakeFailed || n.kind.startsWith("schedule-") ? "watch"
          : n.kind.startsWith("handoff-") ? "git-branch" // same glyph as the handoff badge in the sharing rail
          : n.kind === "pr-merged" ? "git-merge"
          : n.kind.startsWith("pr-") ? "git-pull-request"
            : ["usage-reset", "rate-limit-reached", "rate-limit-resumed", "spend-budget"].includes(n.kind) ? "pulse" : "comment-discussion"} />
      <span><b>{notificationKindLabel(n.kind, n.payload)}</b><small>{notificationProject(n) && <span className="notification-project">{notificationProject(n)} · </span>}{notificationRowSubtitle(n)} · {relative(n.createdAt)}</small></span>
    </Button>
    {canRaise && <Button className="notification-action" small onClick={() => budgetSession && openBudget(budgetSession)}>{tr("noti.budget_action")}</Button>}
    <Button className="notification-replay" title={tr("noti.replay")} aria-label={tr("noti.replay")} onClick={() => replayNotification(n)}><Icon name="unmute" /></Button>
  </div>;
}

// A persisted toast (error / destructive-action result). Informational only — no navigation
// or TTS replay; the × removes it from the local log.
function LogRow({ l }: { l: ToastLogItem }) {
  const tr = useT();
  return <div className={"notification-row" + (l.seen ? "" : " unread")}>
    <Dot seen={l.seen} />
    <div className={"notification-item notification-log k-" + l.kind}>
      <Icon name={TOAST_ICONS[l.kind]} />
      <span><b>{l.message}</b><small>{relative(l.createdAt)}</small></span>
    </div>
    <Button className="notification-dismiss" title={tr("noti.dismiss")} aria-label={tr("noti.dismiss")} onClick={() => useToastLog.getState().remove(l.id)}><Icon name="close" /></Button>
  </div>;
}
