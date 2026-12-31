import { t, type MsgKey } from "../../lib/i18n/index.ts";
import { phaseKey } from "../../lib/bootPhase.ts";
import { teamsReasonKey, teamsSuspendedKey } from "../schedules/teams.ts";
import { DATETIME_FULL, fmtDateTime } from "../../lib/intl.ts";

// Row headings for the notification center. Every kind wording() handles must appear here too: a
// missing kind renders the raw identifier (`handoff-offer`) in the row instead of a translation,
// and the types cannot catch the omission. wording.test.ts therefore scrapes the kinds out of
// *this file's source* and checks them against the table.
export const NOTIFICATION_KIND_LABELS: Record<string, MsgKey> = {
  "answer-ready": "noti.kind_answer_ready",
  question: "noti.kind_question",
  "plan-approval": "noti.kind_plan_approval",
  "permission-request": "noti.kind_permission_request",
  "usage-reset": "noti.kind_usage_reset",
  "session-report": "noti.kind_session_report",
  "chat-auto-paused": "noti.kind_chat_auto_paused",
  "chat-context-pressure": "noti.kind_chat_context_pressure",
  "chat-context-overflow": "noti.kind_chat_context_overflow",
  "rate-limit-reached": "noti.kind_rate_limit_reached",
  "rate-limit-resumed": "noti.kind_rate_limit_resumed",
  "submodule-sync": "noti.kind_submodule_sync",
  "schedule-failed": "noti.kind_schedule_failed",
  "schedule-skipped": "noti.kind_schedule_skipped",
  "schedule-result": "noti.kind_schedule_result",
  "teams-schedule-posted": "noti.kind_teams_schedule_posted",
  "teams-schedule-problem": "noti.kind_teams_schedule_problem",
  "watch-wake-failed": "notif.watch_wake_failed.title",
  "carried-interaction": "noti.kind_carried_interaction",
  "stop-after-turn": "noti.kind_stop_after_turn",
  "spend-budget": "noti.kind_spend_budget",
  "route-stopped": "noti.kind_route_stopped",
  "handoff-offer": "noti.kind_handoff_offer",
  "handoff-accepted": "noti.kind_handoff_accepted",
  "handoff-expired": "noti.kind_handoff_expired",
  "handoff-late-session": "noti.kind_handoff_late_session",
  "member-home-full": "noti.kind_member_home_full",
  "member-boot-install": "noti.kind_member_boot_install",
  "member-agent-silent": "noti.kind_member_agent_silent",
  "arch-residue": "noti.kind_arch_residue",
  "assistant-message": "noti.kind_assistant_message",
  "memory-sync": "noti.kind_memory_sync",
  "memory-review": "noti.kind_memory_review",
  "memory-consolidation": "noti.kind_memory_consolidation",
  "start-deadline": "noti.kind_start_deadline",
  "agent-silent-stop": "noti.kind_agent_silent_stop",
  "image-refresh": "noti.kind_image_refresh",
  "oauth-secret-expiry": "noti.kind_oauth_secret_expiry",
  "signin-secret-expiry": "noti.kind_signin_secret_expiry",
  "mcp-catalog-version-deleted": "noti.kind_mcp_catalog_version_deleted",
  "aws-login-required": "noti.kind_aws_login_required",
  "aws-sso-expiring": "noti.kind_aws_sso_expiring",
  "aws-use-confirm": "noti.kind_aws_use_confirm",
  "mcp-elicitation": "noti.kind_mcp_elicitation",
  "teams-post-unknown": "noti.kind_teams_post_unknown",
  "teams-signin-ended": "noti.kind_teams_signin_ended",
  "gcp-login-required": "noti.kind_gcp_login_required",
  "terminal-notification": "noti.kind_terminal_notification",
  "pr-ready": "noti.kind_pr_ready",
  "pr-merged": "noti.kind_pr_merged",
  "pr-closed": "noti.kind_pr_closed",
  "pr-feedback": "noti.kind_pr_feedback",
  "pr-conflict": "noti.kind_pr_conflict",
  "memo-delivery-overdue": "noti.kind_memo_delivery_overdue",
  "turn-failed": "noti.kind_turn_failed",
  "memo-queue-paused": "noti.kind_memo_queue_paused",
  "memo-queue-waiting": "noti.kind_memo_queue_waiting",
  "memo-queue-blocked": "noti.kind_memo_queue_blocked",
  "memo-queue-pr-stale": "noti.kind_memo_queue_pr_stale",
  "memo-delivery-unconfirmed": "noti.kind_memo_delivery_unconfirmed",
};

/**
 * Translated row heading; only an unknown kind (new CP with an old Console) falls back to the raw identifier.
 * payload words a GitLab request as a merge request, as notificationWording does.
 */
export function notificationKindLabel(kind: string, payload: Record<string, unknown> = {}): string {
  if (isMergeRequest(payload)) {
    if (kind === "pr-merged") return t("noti.kind_mr_merged");
    if (kind === "pr-closed") return t("noti.kind_mr_closed");
    if (kind === "pr-feedback") return t("noti.kind_mr_feedback");
  }
  const key = NOTIFICATION_KIND_LABELS[kind];
  return key ? t(key) : kind;
}

// notificationRowSubtitle is the subtitle of a notification-center row. It defaults to
// displayName (for most kinds, the session's display name), but a session report's destination is
// a conversation, so it shows "who -> which conversation". Without the conversation name the row
// does not say which conversation the report was for, and clicking is the only way to find out.
export function notificationRowSubtitle(n: NotificationWordingInput): string {
  const conv = typeof n.payload.conversationTitle === "string" ? n.payload.conversationTitle : "";
  if (isMemoQueueKind(n.kind)) return memoQueueLabel(n.displayName);
  if (n.kind === "session-report" && conv) return `${n.displayName} → ${conv}`;
  if (n.kind === "watch-wake-failed") return notificationWording(n).body;
  // arch-residue has no session, so displayName is empty and the default would leave the row
  // showing nothing but a timestamp — which is what a member saw. Clicking it opens nothing by
  // design (below), so the list of what has to be reinstalled has to be ON the row or it is
  // nowhere.
  if (n.kind === "arch-residue" || n.kind === "assistant-message" || n.kind === "start-deadline" || n.kind === "agent-silent-stop" || n.kind === "image-refresh" || n.kind === "member-home-full" || n.kind === "member-boot-install" || n.kind === "member-agent-silent" || n.kind === "mcp-catalog-version-deleted" || n.kind === "oauth-secret-expiry" || n.kind === "signin-secret-expiry" || n.kind === "memory-sync" || n.kind === "teams-signin-ended" || n.kind === "memory-review" || n.kind === "memory-consolidation") return notificationWording(n).body;
  // The message is the point of a terminal notification; the kind label alone says nothing.
  if (n.kind === "terminal-notification") {
    const text = terminalNotificationText(n.payload);
    return text ? `${n.displayName} — ${text}` : n.displayName;
  }
  // Which PR: a session can have opened several, and the row would not say which one this is.
  if (isPRKind(n.kind)) {
    const pr = prKeyOf(n.payload);
    return pr ? `${n.displayName} — ${pr}` : n.displayName;
  }
  return n.displayName;
}

// The auto-run kinds (ADR 0137): target type memo-queue, target id the category, display name the
// repository and category as "repo/category" ("/category" for the common bucket).
export const isMemoQueueKind = (kind: string) =>
  kind === "memo-delivery-overdue" ||
  kind === "memo-queue-paused" ||
  kind === "memo-queue-waiting" ||
  kind === "memo-queue-blocked" ||
  kind === "memo-queue-pr-stale" ||
  kind === "memo-delivery-unconfirmed";

const memoQueueLabel = (displayName: string) => displayName.replace(/^\/+/, "");

const isPRKind = (kind: string) =>
  kind === "pr-ready" || kind === "pr-merged" || kind === "pr-closed" || kind === "pr-feedback" || kind === "pr-conflict";

// prWordingOf picks the notif.pr_* family for a PR kind. pr-feedback says which feedback from a
// fixed set; anything else in the payload reads as CI, the more common one.
function prWordingOf(kind: string, payload: Record<string, unknown>): "ready" | "merged" | "closed" | "ci" | "review" | "conflict" {
  switch (kind) {
    case "pr-ready":
      return "ready";
    case "pr-merged":
      return "merged";
    case "pr-conflict":
      return "conflict";
    case "pr-feedback":
      return payload.what === "review" ? "review" : "ci";
  }
  return "closed";
}

// isMergeRequest is whether a PR payload is GitLab's: its page and its number (!7) say merge request.
const isMergeRequest = (payload: Record<string, unknown>) => payload.provider === "gitlab";

// prKeyOf is the PR as the Agent keys it ("owner/repo#7"), "" when the payload has none.
function prKeyOf(payload: Record<string, unknown>): string {
  return typeof payload.key === "string" ? payload.key : "";
}

// agentSilentStopBody words why the Control Plane stopped a workspace whose Agent went silent
// (control-plane/agent_silent_stop.go); the same text is the notification body and the admin chip.
export function agentSilentStopBody(minutes: unknown): string {
  return t("notif.agent_silent_stop.body", { minutes: typeof minutes === "number" && minutes > 0 ? minutes : "?" });
}

// startDeadlineBody words why the start deadline stopped a launch: the limit, then the last
// boot phase. The tenant admin's member view (#1384) reads the same record the member's
// notification carries, so both go through here and cannot word one stop two ways.
export function startDeadlineBody(limitMinutes: unknown, rawPhase: unknown): string {
  const minutes = Number(limitMinutes) || 0;
  const raw = typeof rawPhase === "string" ? rawPhase.trim() : "";
  const key = raw ? phaseKey(raw) : "wsstart.generic";
  const phase = key === "wsstart.generic" ? raw : `${t(key)} — ${raw}`;
  const limit = minutes > 0 ? t("notif.start_deadline.body_limit", { minutes }) : t("notif.start_deadline.body_generic");
  return phase ? t("notif.start_deadline.body_phase", { limit, phase }) : limit;
}

// Notification wording is deliberately browser-state free: the center, desktop
// delivery, TTS replay, and node tests must all resolve the same localized text.
export interface NotificationWordingInput {
  kind: string;
  displayName: string;
  payload: Record<string, unknown>;
}

// scheduleFailureReason turns the ledger's short status token into something a reader can
// act on. The soft skips have a fixed set of causes, each with its own next step; a hard
// failure carries the actual message after "error:" and that text IS the answer to "why
// didn't it run", so it is passed through rather than flattened to a generic sentence.
function scheduleFailureReason(status: string): string {
  switch (status) {
    case "skipped_quota":
      return t("notif.schedule.reason_quota");
    case "skipped_rate_limited":
      return t("notif.schedule.reason_rate_limited");
    case "skipped_membership_inactive":
      return t("notif.schedule.reason_membership");
    case "skipped_target_missing":
      return t("notif.schedule.reason_target_missing");
    case "skipped_target_archived":
      return t("notif.schedule.reason_target_archived");
    case "skipped_project_paused":
      return t("notif.schedule.reason_project_paused");
    case "skipped_overlap":
      return t("notif.schedule.reason_overlap");
  }
  // error:gate:… is the gate check failing (internal/schedsrv/gate.go); not_delivered is its one fixed token.
  if (status === "error:gate:not_delivered") return t("notif.schedule.reason_gate_not_delivered");
  if (status.startsWith("error:gate:")) return t("notif.schedule.reason_gate", { detail: status.slice("error:gate:".length).trim() });
  return status.startsWith("error:") ? status.slice("error:".length).trim() : "";
}

// terminalNotificationText joins what the session's program put in its OSC 9 / 99 / 777
// sequence. The Agent has already stripped control characters and bounded the length.
function terminalNotificationText(payload: Record<string, unknown>): string {
  const title = typeof payload.title === "string" ? payload.title : "";
  const body = typeof payload.body === "string" ? payload.body : "";
  return [title, body].filter(Boolean).join(" — ");
}

export function notificationWording(n: NotificationWordingInput): { title: string; body: string; speech: string } {
  const name = n.displayName || t("notif.default_name");
  if (isMemoQueueKind(n.kind)) {
    // Words for a category, not a session: the name is the category, and the click opens it.
    const label = memoQueueLabel(n.displayName) || t("memo.uncategorized");
    const which =
      n.kind === "memo-delivery-overdue"
        ? "overdue"
        : n.kind === "memo-queue-paused"
          ? "paused"
          : n.kind === "memo-queue-waiting"
            ? "waiting"
            : n.kind === "memo-queue-blocked"
              ? "blocked"
              : n.kind === "memo-queue-pr-stale"
                ? "pr_stale"
                : "unconfirmed";
    return {
      title: t(`notif.memo_${which}.title`),
      body: t(`notif.memo_${which}.body`, { name: label }),
      speech: t(`notif.memo_${which}.speech`, { name: label }),
    };
  }
  if (n.kind === "turn-failed") return { title: t("notif.turn_failed.title"), body: name, speech: t("notif.turn_failed.speech", { name }) };
  if (n.kind === "answer-ready") return { title: t("notif.answer_ready.title"), body: name, speech: t("notif.answer_ready.speech", { name }) };
  if (n.kind === "question") return { title: t("notif.question.title"), body: name, speech: t("notif.question.speech", { name }) };
  if (n.kind === "plan-approval") return { title: t("notif.plan_approval.title"), body: name, speech: t("notif.plan_approval.speech", { name }) };
  if (n.kind === "permission-request") return { title: t("notif.permission_request.title"), body: name, speech: t("notif.permission_request.speech", { name }) };
  if (n.kind === "session-report") {
    // A session reported back to its operator conversation (docs/log/30); the body names
    // the reporting session, the click target is the conversation.
    return { title: t("notif.session_report.title"), body: name, speech: t("notif.session_report.speech", { name }) };
  }
  if (n.kind === "chat-auto-paused") {
    // The operator's unattended auto-turn budget ran out and the loop paused (docs/log/30).
    // The body names the conversation; clicking opens it so the user can reply to resume.
    const title = String(n.payload.conversationTitle || name);
    return { title: t("notif.chat_auto_paused.title"), body: title, speech: t("notif.chat_auto_paused.speech") };
  }
  if (n.kind === "chat-context-pressure") {
    // A conversation crossed the context-fill threshold (chat_usage.go) — matters even
    // when it happened on an unattended auto turn; clicking opens the conversation.
    const title = String(n.payload.conversationTitle || name);
    return { title: t("notif.chat_ctx_pressure.title"), body: title, speech: t("notif.chat_ctx_pressure.speech") };
  }
  if (n.kind === "chat-context-overflow") {
    // A turn failed on context overflow and couldn't be auto-healed (chat_recover.go);
    // clicking opens the conversation so the user can compact or start fresh.
    const title = String(n.payload.conversationTitle || name);
    return { title: t("notif.chat_ctx_overflow.title"), body: title, speech: t("notif.chat_ctx_overflow.speech") };
  }
  if (n.kind === "submodule-sync") {
    // A working copy was launched with submodules that are not checked out — the fetch is
    // still running, or it failed (git_submodule.go). Naming the paths matters: the session
    // sees empty directories and git reports nothing wrong.
    const repo = String(n.payload.repo || name);
    if (n.payload.state === "ready") {
      return { title: t("notif.submodules_ready.title"), body: repo, speech: t("notif.submodules_ready.speech", { repo }) };
    }
    const paths = Array.isArray(n.payload.paths) ? n.payload.paths.map(String).join(", ") : "";
    return {
      title: t("notif.submodules_incomplete.title"),
      body: t("notif.submodules_incomplete.body", { repo, paths }),
      speech: t("notif.submodules_incomplete.speech", { repo }),
    };
  }
  if (n.kind === "carried-interaction") {
    // A session was folded away while still holding an interaction waiting for an answer
    // (docs/log/75). Folding is harmless in itself (the interaction is carried over, not lost),
    // but the user does not know that: the list badge is only visible to someone with the Console
    // open, and the original question notification only said "please answer". So this says the
    // interaction is still pending, and where it can be answered.
    const kindText =
      n.payload.interaction === "plan"
        ? t("notif.carried.plan")
        : n.payload.interaction === "permission"
          ? t("notif.carried.permission")
          : t("notif.carried.question");
    return {
      title: t("notif.carried.title", { what: kindText }),
      body: t("notif.carried.body", { name }),
      speech: t("notif.carried.speech", { name, what: kindText }),
    };
  }
  if (n.kind === "stop-after-turn") {
    // The session folded itself away at the end of its turn, because it was asked to
    // (docs/log/85). Whoever asked is by definition not watching — that is the point of
    // asking — so the message has to carry both that it happened and that nothing was lost.
    return {
      title: t("notif.stop_after_turn.title"),
      body: t("notif.stop_after_turn.body", { name }),
      speech: t("notif.stop_after_turn.speech", { name }),
    };
  }
  if (n.kind === "spend-budget") {
    // The budget stopped the session (#1054): after its turn, or mid-turn past the hard limit.
    // The spend is an estimate, so the message says "about", and it names the one way on.
    const cap = typeof n.payload.capUsd === "number" ? "$" + n.payload.capUsd.toFixed(2) : "";
    const midTurn = n.payload.midTurn === true;
    return {
      title: midTurn ? t("notif.spend_budget.title_mid_turn") : t("notif.spend_budget.title"),
      body: t("notif.spend_budget.body", { name, cap }),
      speech: t("notif.spend_budget.speech", { name }),
    };
  }
  if (n.kind === "route-stopped") {
    // The Agent stopped a session whose explicit model route no longer holds (ADR 0128): its CLI
    // settings now override the route's credential or endpoint. The reason names the file.
    const reason = typeof n.payload.reason === "string" ? n.payload.reason : "";
    return {
      title: t("notif.route_stopped.title"),
      body: t("notif.route_stopped.body", { name, reason }),
      speech: t("notif.route_stopped.speech", { name }),
    };
  }
  if (n.kind === "handoff-offer") {
    // A handoff arrived from another member (docs/log/77); the body is the handoff's display name
    // and clicking goes to the shared view.
    return { title: t("notif.handoff_offer.title"), body: name, speech: t("notif.handoff_offer.speech") };
  }
  if (n.kind === "handoff-accepted") {
    return { title: t("notif.handoff_accepted.title"), body: name, speech: t("notif.handoff_accepted.speech") };
  }
  if (n.kind === "handoff-expired") {
    // It expired without being accepted. No reason is asked for, but the fact that it is now left
    // hanging has to be reported.
    return { title: t("notif.handoff_expired.title"), body: name, speech: t("notif.handoff_expired.speech") };
  }
  if (n.kind === "handoff-late-session") {
    // The recipient's Agent reported a session under a launch they had given back (#2058). The
    // offer was left as it was, so whether the work now runs twice is theirs to check.
    const session = typeof n.payload.sessionName === "string" ? n.payload.sessionName : "";
    return {
      title: t("notif.handoff_late_session.title"),
      body: t("notif.handoff_late_session.body", { title: name, session }),
      speech: t("notif.handoff_late_session.speech"),
    };
  }
  if (n.kind === "schedule-failed" || n.kind === "schedule-skipped") {
    // A scheduled run did not happen (docs/log/38). Without this branch, schedule-* fell through
    // to the usage-reset wording at the end of the function, so the center, the OS notification
    // and the narration all announced a usage-limit reset: the notification arrived, but about a
    // different event. Falling through to the last branch is the structure itself, so every new
    // kind must be added here as well.
    const label = String(n.payload.spec_label || name);
    const reason = scheduleFailureReason(String(n.payload.status || ""));
    const title = n.kind === "schedule-failed" ? t("notif.schedule_failed.title") : t("notif.schedule_skipped.title");
    const speech =
      n.kind === "schedule-failed"
        ? t("notif.schedule_failed.speech", { name: label })
        : t("notif.schedule_skipped.speech", { name: label });
    return { title, body: reason ? t("notif.schedule.body_reason", { name: label, reason }) : label, speech };
  }
  if (n.kind === "teams-schedule-posted") {
    // The same label as the other schedule-* kinds; where it was posted is in the run history.
    return { title: t("notif.teams_schedule_posted.title"), body: name, speech: t("notif.teams_schedule_posted.speech", { name }) };
  }
  if (n.kind === "teams-schedule-problem") {
    const unknown = n.payload.state === "unknown";
    const why = teamsReasonKey(n.payload.reason);
    const parts = [
      unknown ? t("notif.teams_schedule_problem.unknown") : t("notif.teams_schedule_problem.failed"),
      why ? t(why) : "",
      typeof n.payload.suspended === "string" ? t(teamsSuspendedKey(n.payload.suspended)) : "",
    ];
    return {
      title: t("notif.teams_schedule_problem.title"),
      body: [name, ...parts.filter(Boolean)].join(" — "),
      speech: t("notif.teams_schedule_problem.speech", { name }),
    };
  }
  if (n.kind === "watch-wake-failed") {
    const title = t("notif.watch_wake_failed.title");
    const parts: string[] = [];
    if (typeof n.payload.at === "string" && n.payload.at) {
      parts.push(t("notif.watch_wake_failed.at", { at: fmtDateTime(n.payload.at, DATETIME_FULL) }));
    }
    if (n.payload.reason === "quota") parts.push(t("notif.watch_wake_failed.quota"));
    if (n.payload.reason === "workspace_busy") parts.push(t("notif.watch_wake_failed.busy"));
    parts.push(t("notif.watch_wake_failed.next_start"));
    return { title, body: parts.join(" "), speech: title };
  }
  if (n.kind === "schedule-result") {
    // A scheduled run's result, raised because its schedule named the notification center, or
    // because it failed, or because a chosen chat connection could not take it (#1560). The
    // body is the answer's opening (a failure carries none), plus the connections it missed.
    const label = String(n.payload.spec_label || name);
    const reason = String(n.payload.report_reason || "");
    const failed = reason !== "" || (n.payload.report_kind !== undefined && n.payload.report_kind !== "answer-ready");
    const excerpt = typeof n.payload.excerpt === "string" ? n.payload.excerpt : "";
    const missed = Array.isArray(n.payload.undelivered) ? n.payload.undelivered.map(String).join(", ") : "";
    const detail = failed ? reason || String(n.payload.report_kind || "") : excerpt;
    let body = detail ? t("notif.schedule.body_reason", { name: label, reason: detail }) : label;
    if (missed) body += " " + t("notif.schedule_result.undelivered", { targets: missed });
    return failed
      ? { title: t("notif.schedule_result.failed_title"), body, speech: t("notif.schedule_result.failed_speech", { name: label }) }
      : { title: t("notif.schedule_result.title"), body, speech: t("notif.schedule_result.speech", { name: label }) };
  }
  if (n.kind === "rate-limit-reached") {
    return {
      title: t("notif.rate_limit_reached.title"),
      body: t("notif.rate_limit_reached.body", { name }),
      speech: t("notif.rate_limit_reached.speech", { name }),
    };
  }
  if (n.kind === "rate-limit-resumed") {
    return {
      title: t("notif.rate_limit_resumed.title"),
      body: t("notif.rate_limit_resumed.body", { name }),
      speech: t("notif.rate_limit_resumed.speech", { name }),
    };
  }
  if (n.kind === "aws-login-required") {
    // Fixed text only: the payload is written by whoever filed the request, so nothing from it
    // is shown. The profile, account and role are in the toast and the modal, from the Agent.
    return { title: t("notif.aws_login.title"), body: t("notif.aws_login.body"), speech: t("notif.aws_login.speech") };
  }
  if (n.kind === "gcp-login-required") {
    // Fixed text, as for AWS: the profile and project come from the Agent's list, never the payload.
    return { title: t("notif.gcp_login.title"), body: t("notif.gcp_login.body"), speech: t("notif.gcp_login.speech") };
  }
  if (n.kind === "aws-use-confirm") {
    // Fixed text: the profile and the session come from the Agent's list, never the payload.
    return { title: t("notif.aws_confirm.title"), body: t("notif.aws_confirm.body"), speech: t("notif.aws_confirm.speech") };
  }
  if (n.kind === "mcp-elicitation") {
    // Fixed text: the server, the tool and the session come from the Agent's list, never the payload.
    return {
      title: t("notif.mcp_elicitation.title"),
      body: t("notif.mcp_elicitation.body"),
      speech: t("notif.mcp_elicitation.speech"),
    };
  }
  if (n.kind === "teams-post-unknown") {
    // Fixed text: any agent can write a notification, so nothing of the payload is shown.
    return { title: t("notif.teams_post_unknown.title"), body: t("notif.teams_post_unknown.body"), speech: t("notif.teams_post_unknown.speech") };
  }
  if (n.kind === "teams-signin-ended") {
    return { title: t("notif.teams_signin_ended.title"), body: t("notif.teams_signin_ended.body"), speech: t("notif.teams_signin_ended.speech") };
  }
  if (n.kind === "aws-sso-expiring") {
    // Fixed text for the same reason: the profile, account and role come from the Agent's list.
    return { title: t("notif.aws_expiring.title"), body: t("notif.aws_expiring.body"), speech: t("notif.aws_expiring.speech") };
  }
  if (isPRKind(n.kind)) {
    // The PR of the session's branch became ready to merge, or was merged or closed (#3131); its
    // CI failed or a review came in while its session could not be told, or it has a merge
    // conflict (#3129). The spoken form names the session, not the PR key, which reads badly aloud.
    const which = prWordingOf(n.kind, n.payload);
    const pr = prKeyOf(n.payload);
    if (isMergeRequest(n.payload)) {
      return {
        title: t(`notif.mr_${which}.title`),
        body: pr ? `${name} — ${pr}` : name,
        speech: t(`notif.mr_${which}.speech`, { name }),
      };
    }
    return {
      title: t(`notif.pr_${which}.title`),
      body: pr ? `${name} — ${pr}` : name,
      speech: t(`notif.pr_${which}.speech`, { name }),
    };
  }
  if (n.kind === "terminal-notification") {
    // A program in the session asked its terminal to raise a desktop notification (OSC 9 / 99 /
    // 777). Its text is arbitrary program output, so the spoken form names the session and reads
    // only the start of it.
    const text = terminalNotificationText(n.payload);
    return {
      title: t("notif.terminal.title", { name }),
      body: text || name,
      speech: text ? t("notif.terminal.speech", { name, text: text.slice(0, 80) }) : t("notif.terminal.speech_bare", { name }),
    };
  }
  if (n.kind === "memory-review") {
    // Left by the retired background review (ADR 0117, removed by ADR 0130 decision 2); nothing
    // raises it now, but stored ones keep rendering. The subject is the workspace and the counts are
    // all the payload carries.
    const num = (v: unknown) => (typeof v === "number" && Number.isFinite(v) ? v : 0);
    const queued = num(n.payload.queued);
    const pending = num(n.payload.pending) || queued;
    return {
      title: t("notif.memory_review.title", { n: pending }),
      body: t("notif.memory_review.body", { queued, pending }),
      speech: t("notif.memory_review.speech"),
    };
  }
  if (n.kind === "memory-consolidation") {
    // The daily "suggestions are waiting" notice of the memory consolidator (ADR 0130 decision 7).
    // The payload is a count and nothing else — never a memory name or text — and the row only
    // opens Settings > Agent memory > Suggestions; deciding happens there.
    const pending = typeof n.payload.pending === "number" && Number.isFinite(n.payload.pending) ? n.payload.pending : 0;
    return {
      title: t("notif.memory_consolidation.title", { n: pending }),
      body: t("notif.memory_consolidation.body"),
      speech: t("notif.memory_consolidation.speech"),
    };
  }
  if (n.kind === "memory-sync") {
    // The Agent memory switch carried claude's native memory across by itself (#1972) and the run
    // left files the member has to look at. The subject is the workspace, so the counts are the
    // whole message; the files are listed on Settings > Agent memory > Settings, never in the payload.
    const num = (v: unknown) => (typeof v === "number" && Number.isFinite(v) ? v : 0);
    const params = { n: num(n.payload.leftovers), conflicts: num(n.payload.conflicts), secrets: num(n.payload.secrets) };
    const body = t("notif.memory_sync.body", params);
    if (n.payload.run === "write_back") {
      return { title: t("notif.memory_sync.write_back.title"), body, speech: t("notif.memory_sync.write_back.speech") };
    }
    if (n.payload.run === "catch_up") {
      return { title: t("notif.memory_sync.catch_up.title"), body, speech: t("notif.memory_sync.catch_up.speech") };
    }
    return { title: t("notif.memory_sync.import.title"), body, speech: t("notif.memory_sync.import.speech") };
  }
  if (n.kind === "assistant-message") {
    // The text stays in the main conversation, which the row opens.
    return { title: t("notif.assistant_message.title"), body: t("notif.assistant_message.body"), speech: t("notif.assistant_message.speech") };
  }
  if (n.kind === "arch-residue") {
    // The CPU architecture changed and some artefacts could not be restored automatically
    // (docs/decisions/0068). The subject is the workspace, not a session, so clicking leads
    // nowhere: the row's whole job is to name *what* is left, with enough detail for the reader
    // to fix it from a terminal.
    const repos = Array.isArray(n.payload.repos) ? (n.payload.repos as unknown[]).map(String) : [];
    const bins = Array.isArray(n.payload.bins) ? (n.payload.bins as unknown[]).map(String) : [];
    // Reinstalls af-arch-repair gave up retrying, as "<pip|uv|npm>:<package and version>".
    const pkgs = Array.isArray(n.payload.pkgs) ? (n.payload.pkgs as unknown[]).map(String) : [];
    // The pass after the change never finished, so what it would have found is unknown; the
    // member is given the command to run.
    const scan = typeof n.payload.scan === "string" && n.payload.scan ? [t("notif.arch_residue.scan_incomplete", { cmd: n.payload.scan })] : [];
    const items = [...repos, ...bins, ...pkgs, ...scan];
    const body = items.length ? items.join(", ") : t("notif.arch_residue.body_generic");
    return { title: t("notif.arch_residue.title"), body, speech: t("notif.arch_residue.speech") };
  }
  // Admin notices about a member (#2427). displayName is the member's, so it is the {name}; the
  // click opens that member's detail in tenant settings (store.ts), never a session.
  if (n.kind === "member-home-full") {
    const gib = (v: unknown) => (typeof v === "number" && Number.isFinite(v) ? `${(v / 1024 ** 3).toFixed(1)} GiB` : "?");
    return {
      title: t("notif.member_home_full.title", { name }),
      body: t("notif.member_home_full.body", { name, used: gib(n.payload.used), total: gib(n.payload.total) }),
      speech: t("notif.member_home_full.speech", { name }),
    };
  }
  if (n.kind === "member-boot-install") {
    const tools = Array.isArray(n.payload.tools) ? n.payload.tools.filter((x) => typeof x === "string").join(", ") : "";
    return {
      title: t("notif.member_boot_install.title", { name }),
      body: t("notif.member_boot_install.body", { name, tools }),
      speech: t("notif.member_boot_install.speech", { name }),
    };
  }
  // The Agent of a running workspace stopped answering (CP dead-man check, #2518).
  if (n.kind === "member-agent-silent") {
    return {
      title: t("notif.member_agent_silent.title", { name }),
      body: t("notif.member_agent_silent.body", { name }),
      speech: t("notif.member_agent_silent.speech", { name }),
    };
  }
  // An admin notice (ADR 0150, #6081 part 5b): the daily check found a catalog version that the
  // tenant's definitions are pinned to deleted from the Registry, or gone ("missing"). The payload
  // names up to 20 of those definitions and counts them all. It opens the tenant's MCP servers
  // (store.ts).
  if (n.kind === "mcp-catalog-version-deleted") {
    const entry = `${typeof n.payload.name === "string" ? n.payload.name : "?"} ${typeof n.payload.version === "string" ? n.payload.version : ""}`.trim();
    const servers = Array.isArray(n.payload.servers)
      ? n.payload.servers
          .map((s: unknown) => {
            const o = (s ?? {}) as { name?: unknown; label?: unknown };
            return typeof o.label === "string" && o.label ? o.label : typeof o.name === "string" ? o.name : "";
          })
          .filter((s: string) => s)
      : [];
    const count = typeof n.payload.serverCount === "number" ? n.payload.serverCount : servers.length;
    const more = count > servers.length ? t("notif.mcp_catalog_version_deleted.more", { n: count - servers.length }) : "";
    const missing = n.payload.status === "missing";
    return {
      title: t(missing ? "notif.mcp_catalog_version_deleted.title_missing" : "notif.mcp_catalog_version_deleted.title", { entry }),
      body: t("notif.mcp_catalog_version_deleted.body", { entry, servers: servers.join(", ") + more }),
      speech: t("notif.mcp_catalog_version_deleted.speech"),
    };
  }
  // An admin notice (#6966): the client secret of the tenant's integration app expires soon, its day
  // has passed, or the provider refused it as expired. Whichever it is, members are or will be cut off.
  // The same for one of the tenant's own sign-in methods (#7002).
  if (n.kind === "oauth-secret-expiry" || n.kind === "signin-secret-expiry") {
    const kind = n.kind === "signin-secret-expiry" ? "signin_secret_expiry" : "oauth_secret_expiry";
    const state = n.payload.state === "expired" || n.payload.state === "refused" ? n.payload.state : "soon";
    const date = typeof n.payload.expiresOn === "string" ? n.payload.expiresOn : "";
    return {
      title: t(`notif.${kind}.title_${state}`, { name, date }),
      body: t(`notif.${kind}.body_${state}`, { name, date }),
      speech: t(`notif.${kind}.speech_${state}`, { name }),
    };
  }
  // The Control Plane restarted an idle workspace onto a new image on the member's opt-in
  // (control-plane/image_refresh.go); "failed" means the start did not come up and the
  // workspace was left stopped.
  if (n.kind === "image-refresh") {
    const failed = n.payload.outcome === "failed";
    const at = typeof n.payload.at === "string" ? new Date(n.payload.at).toLocaleString() : "";
    const hash = typeof n.payload.image === "string" ? n.payload.image : "";
    const ref = typeof n.payload.ref === "string" ? n.payload.ref : "";
    const image = ref ? `${ref} (${hash})` : hash;
    return {
      title: t(failed ? "notif.image_refresh.title_failed" : "notif.image_refresh.title"),
      body: t(failed ? "notif.image_refresh.body_failed" : "notif.image_refresh.body", { image, at }),
      speech: t(failed ? "notif.image_refresh.speech_failed" : "notif.image_refresh.speech"),
    };
  }
  if (n.kind === "agent-silent-stop") {
    return {
      title: t("notif.agent_silent_stop.title"),
      body: agentSilentStopBody(n.payload.silentMinutes),
      speech: t("notif.agent_silent_stop.speech"),
    };
  }
  if (n.kind === "start-deadline") {
    // The Control Plane stopped a launch that stayed "starting" past its deadline
    // (control-plane/start_deadline.go). The member saw only starting -> stopped, and the phase
    // that named the cause (on ecs-ec2, why ECS cannot place the task) was cleared by the stop,
    // so the phase is carried here. A phase the starting dialog knows is worded the way it
    // words it, with the raw text kept beside it: for "blocked:" that raw ECS sentence is the
    // actual cause. An unknown phase is shown as is. Clicking opens nothing: the workspace is
    // the subject.
    return {
      title: t("notif.start_deadline.title"),
      body: startDeadlineBody(n.payload.limitMinutes, n.payload.phase),
      speech: t("notif.start_deadline.speech"),
    };
  }
  if (n.kind === "usage-reset") {
    return usageResetWording(n);
  }
  // A kind this Console does not know (a newer Control Plane, or a kind whose wording has not
  // landed yet): never borrow another kind's text. The identifier and the name say what arrived.
  return {
    title: t("notif.unknown.title"),
    body: n.displayName ? t("notif.unknown.body", { kind: n.kind, name: n.displayName }) : t("notif.unknown.body_bare", { kind: n.kind }),
    speech: t("notif.unknown.speech"),
  };
}

function usageResetWording(n: NotificationWordingInput): { title: string; body: string; speech: string } {
  const rawSource = String(n.payload.source || n.displayName || "AI");
  const source = rawSource === "claude" ? "Claude" : rawSource === "codex" ? "Codex" : rawSource;
  const win = n.payload.windowKey === "5h" ? t("notif.window.5h") : t("notif.window.week");
  return { title: t("notif.usage_reset.title", { source }), body: t("notif.usage_reset.body", { window: win }), speech: t("notif.usage_reset.speech", { source, window: win }) };
}
