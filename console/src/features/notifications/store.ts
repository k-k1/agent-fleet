import { teamsPostUrl } from "./teamsLink.ts";
import { create } from "zustand";
import { api, apiJSON, chatGet, isTransientErr } from "../../core/api/client.ts";
import { pushHealthy } from "../../core/push/events.ts";
import { foldScopeKey } from "../../lib/foldStore.ts";
import { getSettings, subscribe as subscribeSettings } from "../../lib/settings.ts";
import { toast } from "../../ui/toast.ts";
import { t as tr } from "../../lib/i18n/index.ts";
import { visibleActivePane, visiblePanes } from "../../layout/ops.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { announce, sessionVoiceOpts } from "../chat/tts.ts";
import { currentSessions, useSessionsStore } from "../sessions/store.ts";
import { MOBILE_QUERY, mobileMatches } from "../../lib/device.ts";
import { shownSession } from "../sessions/shown.ts";
import type { Session } from "../../types/session.ts";
import { agentOf } from "../../agents/registry.ts";
import { openSessionChat, openSessionChatSplit, openSessionTerminal, openSessionTerminalSplit } from "../sessions/open.ts";
import { openChat } from "../chat/open.ts";
import { openAssistantMain } from "../assistant/open.ts";
import { openRepoScm } from "../scm/open.ts";
import { openSharedSession } from "../sharing/open.ts";
import { useSharedReveal } from "../sharing/store.ts";
import { receivedOfferState } from "../sharing/handoffStore.ts";
import { useSchedulesStore } from "../schedules/store.ts";
import { useSettingsUI } from "../settings/store.ts";
import { openMemoryView } from "../memory/open.ts";
import { useLeftRail } from "../../core/store/leftRail.ts";
import { useMemoryStore } from "../memory/store.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { assistantMessageOf, destinationShown, opensConversation, unseenConversationEventIDs, unseenSessionEventIDs } from "./read.ts";
import { isMemoQueueKind, notificationWording } from "./wording.ts";
import { notificationGroup, notificationProject, type NotificationGroup } from "./group.ts";
import { useMemoStore } from "../memo/store.ts";
import { cellGroup, notificationEffectOn, notificationRow } from "./effects.ts";
import { notifyCell } from "./prefs.ts";
import { useAwsLoginStore } from "../awslogin/store.ts";
import { useGcpLoginStore } from "../gcplogin/store.ts";

export type NotificationSourceState = "unknown" | "ready" | "offline" | "unsupported";
export interface FleetNotification {
  seq: number;
  id: string;
  kind: "answer-ready" | "question" | "plan-approval" | "permission-request" | "session-report" | "chat-auto-paused" | "chat-context-pressure" | "chat-context-overflow" | "usage-reset" | string;
  target: { type: string; id: string; kind?: string };
  displayName: string;
  payload: Record<string, unknown>;
  createdAt: string;
  seen: boolean;
  /** Who started the target; all absent for the member's own, and from an older Control Plane. */
  originRoot?: string;
  originChild?: boolean;
  originProject?: string;
}

interface NotificationState {
  items: FleetNotification[];
  maxSeq: number;
  unseenCount: number;
  /** The unseen rows of the two groups apart from sessions, over every row the CP keeps; absent from
   *  an older one. */
  unseenProject?: number;
  unseenAssistant?: number;
  sourceState: NotificationSourceState;
  initialized: boolean;
  reset(): void;
  /** Adopt one GET /api/notifications-shaped payload (poll result or pushed
   * api/events frame) and deliver the rows newer than the last seen maxSeq. */
  applyPayload(d: { error?: unknown; items?: FleetNotification[]; maxSeq?: number; unseenCount?: number; unseenProject?: number; unseenAssistant?: number; sourceState?: NotificationSourceState }): void;
  refresh(): Promise<void>;
  markSeen(throughSeq?: number, eventIds?: string[]): Promise<void>;
  /** Marks one group's rows as seen, and no other's. */
  markGroupSeen(group: NotificationGroup): Promise<void>;
}

let generation = 0;
let requestSeq = 0;
let appliedSeq = 0;

export function replayNotification(n: FleetNotification): void {
  const text = notificationWording(n);
  const voice = n.target.type === "session" ? sessionVoiceOpts(n.target.id) : undefined;
  announce(text.speech, n.displayName || text.body, voice, n.target.type === "session" ? n.target.id : "", "manual");
}

/** A press marks what it opens. The Assistant's view does that itself, once the message is on screen: it
 *  can fail to load, and the workspace can be stopped. */
export function markPressed(n: FleetNotification): void {
  if (n.kind !== "assistant-message") void useNotificationStore.getState().markSeen(undefined, [n.id]);
}

async function deliver(n: FleetNotification): Promise<void> {
  if (n.seen) return;
  // Narrower on purpose than the read marking below (which covers every visible pane):
  // suppression here costs the user an OS notification. A browser tab in the background shows
  // nothing, so it suppresses nothing: this is the only channel left there.
  // Suppressed only where its destination is: a report is not on screen just because its
  // session is (that pane does not acknowledge it either), and is when its conversation is.
  const { layout } = useLayoutStore.getState();
  if (!document.hidden && destinationShown(n, visibleActivePane(layout, mobileMatches()), currentSessions(), layout)) {
    return;
  }
  // Each effect is its own cell of the notification table (prefs.ts). A row whose unread dot is
  // off is marked read by wireNotificationReadOnVisibleSessions, not here.
  const text = notificationWording(n);
  const s = getSettings();
  const row = notificationRow(n);
  if (notifyCell(s, row, "os", cellGroup(n)) && "Notification" in window && Notification.permission === "granted") {
    try {
      const project = notificationProject(n);
      const osn = new Notification(project ? `${project} · ${text.title}` : text.title, { body: text.body, tag: n.id });
      osn.onclick = () => {
        window.focus();
        void openNotificationTarget(n, false);
        markPressed(n);
        osn.close();
      };
    } catch {}
  }
  if (!notifyCell(s, row, "voice", cellGroup(n))) return;
  // The two read-aloud masters differ on purpose: a usage reset has always spoken whenever
  // read-aloud is on, every other row only under the session voice notification switch.
  if (row === "usage-reset") {
    if (s.ttsEnabled) announce(text.speech, text.body, undefined, "", "usage-notification");
  } else if (s.ttsSessionNotify) {
    // The voice is looked up from target.id as one of our own session names, so a notification
    // aimed at a shared session (a handoff) must not take it: looking up a voice by someone
    // else's session id would apply unrelated settings.
    const mine = n.target.type === "session";
    announce(text.speech, n.displayName, mine ? sessionVoiceOpts(n.target.id) : undefined, mine ? n.target.id : "", "session-notification");
  }
}

// NotificationOpenResult reports not only whether the target opened, but also that the target
// conversation is gone. A notification lives 7 days in the Control Plane while the conversation
// can disappear (the user deleted it, or a test wrote a ghost notification into the real HOME),
// so clicking would dead-end in a red "conversation not found" pane that says neither whether it
// was deleted or broken, nor which conversation it was. missingConversation is set only in that
// case (its value is the conversation name, empty when untitled) and the caller states the
// reason.
export interface NotificationOpenResult {
  opened: boolean;
  missingConversation?: string;
  // noDestination marks a notification that never had somewhere to go, as opposed to one whose
  // destination could not be found. The two look identical from opened=false and must not: the
  // caller's warning for the second ("that session is not in the current list") is a sentence
  // about sessions, and showing it for the first tells the reader to look for something that
  // was never involved.
  noDestination?: boolean;
  // handoffClosed marks a handoff offer that is no longer pending. The reason has already been
  // toasted, so the caller must not add the session warning on top.
  handoffClosed?: boolean;
}

// conversationReachable folds a chatGet result into "may this conversation be opened as is".
// A failed fetch does not mean the conversation is gone: the 5xx the CP returns while the WS is
// starting, and a rejection from a dropped connection (which the caller turns into null), both
// leave the conversation alive — ChatView retries and opens it, so deciding "gone" here would
// divert the user to a session instead. Only a 4xx (chat_conversation_not_found) proves it.
export function conversationReachable(res: unknown): boolean {
  if (!res) return true; // a throw (dropped connection) is no proof of permanent absence
  if (typeof (res as { id?: string }).id === "string" && (res as { id?: string }).id) return true;
  return isTransientErr(res);
}

/** Only chat_conversation_not_found says the conversation no longer exists — not any 404: the
 *  CP answers 404 for a workspace or membership it cannot resolve too. */
export function conversationProvenGone(res: unknown): boolean {
  const err = (res as { error?: { code?: string } } | null | undefined)?.error;
  return !!err && typeof err === "object" && err.code === "chat_conversation_not_found";
}

export async function openNotificationTarget(n: FleetNotification, split: boolean): Promise<NotificationOpenResult> {
  if (opensConversation(n) && typeof n.payload.conversation_id === "string") {
    const convID = n.payload.conversation_id;
    // The fetch is only used to confirm permanent absence. A 5xx while the WS starts, or a
    // dropped connection (throw), is left to ChatView's retry and the conversation is opened
    // anyway — judging "gone" here would divert anyone who clicked during the boot window.
    const conv = await chatGet(convID).catch(() => null);
    if (conversationReachable(conv)) {
      openChat(convID);
      return { opened: true };
    }
    // The conversation really is gone. For session-report the reporting session (target.id) may
    // still exist, so fall back to it; the other kinds have no destination but the conversation.
    // The reason is stated here because a click on an OS notification takes the same path, and
    // leaving it to each UI layer would leave one of them silent.
    const title = typeof n.payload.conversationTitle === "string" ? n.payload.conversationTitle : "";
    const label = title || tr("noti.conversation_untitled");
    const r = n.kind === "session-report" ? await openNotificationSession(n, split) : { opened: false };
    toast(tr(r.opened ? "noti.conversation_gone_session" : "noti.conversation_gone", { title: label }), { kind: "warn" });
    return { ...r, missingConversation: title };
  }
  // A submodule notice belongs to a working copy, not a session (it is filed before any
  // session exists). Its answer to "what now?" is the Source Control view, which lists the
  // submodules and whether they are fetched.
  if (n.kind === "submodule-sync" && typeof n.payload.repo === "string" && n.payload.repo) {
    openRepoScm(n.payload.repo);
    return { opened: true };
  }
  // af-aws-exec's login request (ADR 0102): its destination is the login modal. Only the id is
  // read; the modal shows what the Agent lists for it, and nothing for an id it does not list.
  if (n.kind === "aws-login-required" && typeof n.payload.requestId === "string" && n.payload.requestId) {
    const aws = useAwsLoginStore.getState();
    void aws.refresh();
    aws.open(n.payload.requestId);
    return { opened: true };
  }
  // af-gcloud-exec's login request (ADR 0107 decision 3): the same as AWS's. Only the id is
  // read, and the modal it opens shows no sign-in link or code field until its own press.
  if (n.kind === "gcp-login-required" && typeof n.payload.requestId === "string" && n.payload.requestId) {
    const gcp = useGcpLoginStore.getState();
    void gcp.refresh();
    gcp.open(n.payload.requestId);
    return { opened: true };
  }
  // The SSO expiry warning (#1029): its destination is the profile's login modal. Only the
  // profile name is read, and the modal opens only if the Agent lists that profile as expiring.
  if (n.kind === "aws-sso-expiring" && typeof n.payload.profile === "string" && n.payload.profile) {
    void useAwsLoginStore.getState().openProfile(n.payload.profile);
    return { opened: true };
  }
  if (n.kind === "assistant-message") {
    openAssistantMain(assistantMessageOf(n));
    return { opened: true };
  }
  // A Teams post that may or may not have arrived (ADR 0154): the channel or chat is where to look.
  if (n.kind === "teams-post-unknown") {
    const url = teamsPostUrl(n.payload);
    if (!url) return { opened: false, noDestination: true };
    window.open(url, "_blank", "noopener,noreferrer");
    return { opened: true };
  }
  // The Teams sign-in ended while a channel was watched: the card in Settings signs in again.
  if (n.kind === "teams-signin-ended") {
    useSettingsUI.getState().openSettings("teams");
    return { opened: true };
  }
  // A handoff received from another member (docs/log/77). Its destination is the shared view,
  // where the pending offer's banner accepts it, not one of our own sessions, so it must not
  // fall through to the session resolution below. An offer that is no longer pending has no
  // destination (§77.10): after an unshare the shared view only says "no access", and in every
  // other closed state the inbox has dropped the row too, so the click says so instead of
  // opening a view with nothing to accept. The caller marks it read either way. When the inbox
  // cannot be read the shared view is opened as before, since it re-checks for itself.
  if (n.kind === "handoff-offer" && typeof n.payload.catalogId === "string" && n.payload.catalogId) {
    const offerId = typeof n.payload.offerId === "string" ? n.payload.offerId : "";
    const state = offerId ? await receivedOfferState(offerId) : "unknown";
    if (state === "closed") {
      toast(tr("noti.handoff_closed"), { kind: "warn" });
      return { opened: false, handoffClosed: true };
    }
    // Unshared or archived while the recipient's launch still holds it (#2058): the shared view
    // has nothing to accept, and the give-back lives in the inbox.
    if (state === "recovery") {
      toast(tr("noti.handoff_recovery", { inbox: tr("inbox.handoffs") }), { kind: "warn" });
      return { opened: false, handoffClosed: true };
    }
    useSharedReveal.getState().reveal(n.payload.catalogId);
    openSharedSession(n.payload.catalogId, split);
    return { opened: true };
  }
  // A failed or skipped scheduled run (docs/log/38). The destination is the schedule row in the
  // left rail and specifically its run history, the only place that answers "why didn't it run".
  // A failed firing has no session at all, so this must not fall through to the session
  // resolution below, which would end in an unrelated "session not in the list" warning.
  if (n.target.type === "schedule" && n.target.id) {
    useSchedulesStore.getState().revealSchedule(n.target.id);
    return { opened: true };
  }
  // An auto-run notification (ADR 0137): the destination is the category, and for the kinds that ask
  // "what happened to that run" its run history. The target is read for its type and id only.
  if (isMemoQueueKind(n.kind) && n.target.type === "memo-queue" && n.target.id) {
    useMemoStore.getState().revealCategory(n.target.id, n.kind !== "memo-queue-paused");
    return { opened: true };
  }
  // An admin notice about a member (#2427): open that member's detail in tenant settings.
  if ((n.kind === "member-home-full" || n.kind === "member-boot-install" || n.kind === "member-agent-silent") && typeof n.payload.tenantSlug === "string" && n.payload.tenantSlug) {
    useSettingsUI.getState().openTenantSettings("members", { slug: n.payload.tenantSlug, userKey: n.target.id });
    return { opened: true };
  }
  // An admin notice that a catalog version the tenant's definitions are pinned to is gone (ADR 0150,
  // #6081 part 5b): open that tenant's MCP servers, where the pinned rows show it and offer adopting
  // a newer version.
  if (n.kind === "mcp-catalog-version-deleted" && typeof n.payload.tenantSlug === "string" && n.payload.tenantSlug) {
    useSettingsUI.getState().openTenantSettings("mcp", { slug: n.payload.tenantSlug });
    return { opened: true };
  }
  // An admin notice that the client secret of an integration app expires (#6966): open that app's
  // card, which says what to do and links to the steps.
  if (n.kind === "oauth-secret-expiry" && typeof n.payload.tenantSlug === "string" && n.payload.tenantSlug) {
    useSettingsUI.getState().openTenantSettings("git-oauth", { slug: n.payload.tenantSlug, app: n.target.id });
    return { opened: true };
  }
  // The same about the client secret of one of the tenant's sign-in methods (#7002).
  if (n.kind === "signin-secret-expiry" && typeof n.payload.tenantSlug === "string" && n.payload.tenantSlug) {
    useSettingsUI.getState().openTenantSettings("signin", { slug: n.payload.tenantSlug, app: n.target.id });
    return { opened: true };
  }
  // A notification of the retired memory review (ADR 0130 decision 2) leads to the change list.
  if (n.kind === "memory-review") {
    openMemoryView("changes");
    return { opened: true };
  }
  // The memory consolidator's daily notice (ADR 0130 decision 7) shows the left pane's Memory view,
  // where its suggestions are listed, and opens the first one waiting (ADR 0141 decision 8); with
  // none known yet, the Proposals tab. Opening is all it does: a notification never approves or
  // rejects anything.
  if (n.kind === "memory-consolidation") {
    useLeftRail.getState().showView("memory");
    // The notice can arrive before the next poll: read the proposals now, so the one opened, the
    // list and the activity bar's count are the ones the notice is about.
    // Only while the workspace runs: a stopped one has no Agent to answer, and a refusal would
    // be kept as the proposals' error.
    if (useWorkspaceStore.getState().state === "running") await useMemoryStore.getState().loadProposals();
    const first = (useMemoryStore.getState().proposals ?? []).find((p) => p.status === "pending");
    openMemoryView("proposals", first ? { proposalId: first.id } : {});
    return { opened: true };
  }
  // Anything left whose target is not a session has nowhere to go, and must not fall through:
  // openNotificationSession would answer a bare opened=false and the center would warn "that
  // session is not in the current list" — about a notification that never had one. The case
  // that reached a member is arch-residue (target.type "workspace"): the CP deliberately sends
  // a non-session target with id and kind empty, so the type is the only thing to read. Its
  // content is the row itself (wording.ts), which is why not opening anything is correct here
  // and only the false alarm was wrong.
  if (n.target.type !== "session") return { opened: false, noDestination: true };
  return openNotificationSession(n, split);
}

// openNotificationSession opens the notification's target session. It is both the default
// resolution when none of the per-kind destinations above applied, and the fallback for a report
// whose target conversation is gone (the reporting session usually still exists).
async function openNotificationSession(n: FleetNotification, split: boolean): Promise<NotificationOpenResult> {
  if (n.target.type !== "session" || !n.target.id) return { opened: false };
  let session = useSessionsStore.getState().sessions.find((s) => s.name === n.target.id);
  if (!session) {
    await useSessionsStore.getState().refresh();
    session = useSessionsStore.getState().sessions.find((s) => s.name === n.target.id);
  }
  if (!session) return { opened: false };
  const caps = agentOf(session.kind).caps;
  if (session.alive) {
    (caps.chat ? (split ? openSessionChatSplit : openSessionChat) : split ? openSessionTerminalSplit : openSessionTerminal)(session.name);
    return { opened: true };
  }
  if (caps.transcript) {
    (split ? openSessionChatSplit : openSessionChat)(session.name);
    return { opened: true };
  }
  return { opened: false };
}

// The fold scope (user, tenant) the delivery baseline (`maxSeq`) was taken under. The push stream
// follows a scope change at once, so the new scope's first list can land before the App effect
// resets this store; compared against another scope's maxSeq it would raise its old unread rows
// as new. A list under a different scope is a first list again: shown, never delivered.
let baselineScope = "";

// seenState marks the rows `matches` names and lowers the counts by them; a group `cleared` names has
// no unseen row left, loaded or not.
function seenState(s: NotificationState, matches: (n: FleetNotification) => boolean, cleared?: (g: NotificationGroup) => boolean) {
  const count = (g: NotificationGroup, total: number) => {
    if (cleared?.(g)) return 0;
    return Math.max(0, total - s.items.filter((n) => !n.seen && matches(n) && notificationGroup(n) === g).length);
  };
  const { project, assistant, sessions } = unseenByGroup(s);
  const next = { sessions: count("sessions", sessions), project: count("project", project), assistant: count("assistant", assistant) };
  return {
    items: s.items.map((n) => (matches(n) ? { ...n, seen: true } : n)),
    unseenCount: next.sessions + next.project + next.assistant,
    ...(s.unseenProject === undefined ? {} : { unseenProject: next.project, unseenAssistant: next.assistant }),
  };
}

/** The unseen rows of each group. An older CP counts none apart: its loaded rows are counted. */
export function unseenByGroup(s: Pick<NotificationState, "items" | "unseenCount" | "unseenProject" | "unseenAssistant">): Record<NotificationGroup, number> {
  const loaded = (g: NotificationGroup) => s.items.filter((n) => !n.seen && notificationGroup(n) === g).length;
  const project = s.unseenProject ?? loaded("project");
  const assistant = s.unseenAssistant ?? loaded("assistant");
  return { project, assistant, sessions: Math.max(0, s.unseenCount - project - assistant) };
}

export const useNotificationStore = create<NotificationState>((set, get) => ({
  items: [], maxSeq: 0, unseenCount: 0, sourceState: "unknown", initialized: false,
  reset: () => {
    generation++;
    baselineScope = "";
    set({ items: [], maxSeq: 0, unseenCount: 0, unseenProject: undefined, unseenAssistant: undefined, sourceState: "unknown", initialized: false });
  },
  applyPayload(d) {
    if (d.error) return;
    const items: FleetNotification[] = d.items || [];
    const previous = get().maxSeq;
    const scope = foldScopeKey();
    const initialized = get().initialized && baselineScope === scope;
    baselineScope = scope;
    set({ items, maxSeq: d.maxSeq || 0, unseenCount: d.unseenCount || 0, unseenProject: d.unseenProject, unseenAssistant: d.unseenAssistant, sourceState: d.sourceState || "offline", initialized: true });
    if (initialized) {
      for (const n of items.filter((x) => x.seq > previous).sort((a, b) => a.seq - b.seq)) void deliver(n);
    }
  },
  async refresh() {
    try {
      const ownGeneration = generation;
      const ownRequest = ++requestSeq;
      // The answer is the list of the scope the request went out under. Landing after a switch
      // and before the reset, it would otherwise be taken as the new scope's baseline.
      const scope = foldScopeKey();
      const d = await api("api/notifications");
      if (ownGeneration !== generation || ownRequest < appliedSeq || scope !== foldScopeKey()) return;
      appliedSeq = ownRequest;
      get().applyPayload(d);
    } catch {}
  },
  async markSeen(throughSeq, eventIds) {
    let result;
    try {
      result = await apiJSON("api/notifications/seen", "POST", { throughSeq, eventIds });
    } catch {
      return;
    }
    if (result.error) return;
    const ids = new Set(eventIds || []);
    set((s) => {
      const matches = (n: FleetNotification) => !!(throughSeq && n.seq <= throughSeq) || ids.has(n.id);
      // A throughSeq at the newest loaded row clears every older server row too.
      // Event-id marks only decrement the rows actually acknowledged.
      return seenState(s, matches, !!throughSeq && throughSeq >= s.maxSeq ? () => true : undefined);
    });
  },
  async markGroupSeen(group) {
    const s = get();
    const inGroup = (n: FleetNotification) => notificationGroup(n) === group;
    // An older CP would ignore `group` and mark everything, so it is sent the loaded rows' ids.
    if (s.unseenProject === undefined) {
      await s.markSeen(undefined, s.items.filter((n) => !n.seen && inGroup(n)).map((n) => n.id));
      return;
    }
    const throughSeq = s.maxSeq;
    let result;
    try {
      result = await apiJSON("api/notifications/seen", "POST", { throughSeq, group });
    } catch {
      return;
    }
    if (result.error) return;
    set((now) => seenState(now, (n) => n.seq <= throughSeq && inGroup(n), throughSeq >= now.maxSeq ? (g) => g === group : undefined));
  },
}));

// Showing a notification's DESTINATION is an explicit acknowledgement of it — and showing
// means every VISIBLE pane, not only the focused one. For most events that is their session;
// a report's is the operator conversation it was posted to (opensConversation), so the
// reporting session on screen does not clear it: that shows none of the report, and clearing
// it there loses it both from the rail and from the jump to the next session that needs you. visiblePanes is the selected view
// of each cell on screen: a session sitting in a second pane, or on
// the selected tab of another cell, is being looked at, and leaving its unread dot up would
// mark as "not looked at" something the user can see. The dot on a pane tab is what makes
// this matter — under the old active-pane-only rule every unfocused pane wore one.
// Watch both sides: layout changes catch navigation/history and tab selection, notification
// changes catch an event that arrives while its session is already on screen.
// A background browser tab shows nothing; what came meanwhile is acknowledged when it is back.
export function wireNotificationReadOnVisibleSessions(): () => void {
  const onScreen = () => (document.hidden ? [] : visiblePanes(useLayoutStore.getState().layout, mobileMatches()));
  const pending = new Set<string>();
  const sync = () => {
    const items = useNotificationStore.getState().items;
    const sessions = currentSessions();
    const { layout } = useLayoutStore.getState();
    // The same session can occupy two panes, so dedupe before posting the acknowledgement.
    const ids = [...new Set([
      ...onScreen().flatMap((p) => [
        ...unseenSessionEventIDs(items, shownSession(p, sessions, layout)),
        ...(p.content.kind === "chat" ? unseenConversationEventIDs(items, p.content.conversationId || "") : []),
      ]),
      // A row whose unread cell is off is acknowledged on arrival, so it raises no dot and no
      // count. Here rather than in deliver(): deliver sees only rows newer than the first load,
      // and runs before the session list may have arrived to say which sessions are children.
      ...unreadMutedIDs(items),
    ])].filter((id) => !pending.has(id));
    checkGoneReports(items, sessions);
    if (!ids.length) return;
    ids.forEach((id) => pending.add(id));
    void useNotificationStore.getState().markSeen(undefined, ids).finally(() => {
      ids.forEach((id) => pending.delete(id));
    });
  };
  // A report on screen only through its session is left for its conversation — unless that
  // conversation is gone, when nothing could ever show it again and the session on screen is
  // the last place it can be acknowledged (what the session-pane rule did before). This runs
  // with no click behind it, so only chat_conversation_not_found proves "gone" (a 401/403/429,
  // or a 404 about something else, is not a deleted conversation). A transient failure (5xx
  // while the WS starts, a dropped connection) is asked again after RETRY_MS — sync runs on
  // every layout change, and a divider drag must not turn into a burst of requests; any other
  // answer again after REPROBE_MS, so a conversation deleted after an earlier probe found it
  // alive is still noticed.
  const REPROBE_MS = 5 * 60_000;
  const RETRY_MS = 30_000;
  const probedAt = new Map<string, number>();
  const inflight = new Set<string>();
  const checkGoneReports = (items: FleetNotification[], sessions: Session[]) => {
    const { layout } = useLayoutStore.getState();
    const panes = onScreen();
    const now = Date.now();
    for (const n of items) {
      if (n.seen || inflight.has(n.id) || now - (probedAt.get(n.id) ?? -Infinity) < REPROBE_MS) continue;
      if (!opensConversation(n) || n.target.type !== "session") continue;
      if (!panes.some((p) => shownSession(p, sessions, layout) === n.target.id)) continue;
      inflight.add(n.id);
      void chatGet(String(n.payload.conversation_id))
        .catch(() => null)
        .then((conv) => {
          inflight.delete(n.id);
          if (!conv || isTransientErr(conv)) {
            // Due again RETRY_MS from now: probedAt + REPROBE_MS lands there.
            probedAt.set(n.id, Date.now() - REPROBE_MS + RETRY_MS);
            return;
          }
          probedAt.set(n.id, Date.now());
          if (conversationProvenGone(conv)) void useNotificationStore.getState().markSeen(undefined, [n.id]);
        });
    }
  };
  const unLayout = useLayoutStore.subscribe(sync);
  const unSessions = useSessionsStore.subscribe((state, previous) => {
    if (state.sessions !== previous.sessions || state.owner !== previous.owner) sync();
  });
  const unSettings = subscribeSettings(sync);
  const unNotifications = useNotificationStore.subscribe((state, previous) => {
    if (state.items !== previous.items) sync();
  });
  const phone = window.matchMedia(MOBILE_QUERY); // crossing it shows or hides columns
  phone.addEventListener("change", sync);
  document.addEventListener("visibilitychange", sync);
  sync();
  return () => {
    phone.removeEventListener("change", sync);
    document.removeEventListener("visibilitychange", sync);
    unLayout();
    unSessions();
    unSettings();
    unNotifications();
  };
}

const unreadMutedIDs = (items: FleetNotification[]): string[] =>
  items.filter((n) => !n.seen && !notificationEffectOn(n, "unread")).map((n) => n.id);

// applyPushedNotifications adopts a pushed api/events frame. Bumping the
// request/applied counters marks any in-flight poll as stale so its (older)
// response gets discarded on arrival — the same ordering guard refresh() uses.
export function applyPushedNotifications(d: Parameters<NotificationState["applyPayload"]>[0]): void {
  appliedSeq = ++requestSeq;
  useNotificationStore.getState().applyPayload(d);
}

// Poll fallback: skipped while the push channel covers this stream (api/events).
// While hidden the push channel disconnects and this poll resumes at its slow
// 15s cadence — preserving today's hidden-tab OS-notification delivery.
export function startNotificationPolling(): () => void {
  let stopped = false;
  let timer = 0;
  const load = async () => {
    if (!pushHealthy()) await useNotificationStore.getState().refresh();
    if (!stopped) timer = window.setTimeout(load, document.hidden ? 15000 : 5000);
  };
  void load();
  return () => { stopped = true; window.clearTimeout(timer); };
}
