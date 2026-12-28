// Schedules Console endpoints (docs/log/38 P5). Member-scoped face of the CP schedule API —
// read + manage only; create/edit stay on the operator MCP because a schedule is authored
// from natural language the operator translates to a cron spec (routes.go registerSchedule
// Routes). The tenant header rides every request via the global fetch wrapper (client.ts),
// so callers pass nothing extra.
import { api, apiJSON, raw } from "../../core/api/client.ts";
import type { ScheduleDTO, ScheduleEditable, ScheduleRun } from "./read.ts";
import type { TeamsPermissionInput } from "./teams.ts";

const q = (id: string) => encodeURIComponent(id);

export function scheduleList(): Promise<ScheduleDTO[] | { error?: unknown }> {
  return api("api/schedules");
}

// PATCH the structured, no-NL-needed fields (label/prompt/spec/tz/wake/agent/model). The
// detail/edit modal sends only the changed fields; the CP leaves omitted fields unchanged
// and recomputes next_run when the timing (spec_kind/spec/tz) changed. (P5.2)
//
// `generation` is the version the member was looking at when they decided. The CP refuses (409
// schedule_changed) when the row has changed since, so a form or confirmation left open never
// overwrites another tab's change: pass the snapshot's own, never one read again at the write.
export function scheduleUpdate(id: string, generation: number, patch: ScheduleEditable): Promise<ScheduleDTO | { error?: unknown }> {
  return apiJSON(`api/schedules/${q(id)}`, "PATCH", { ...patch, generation });
}

export function scheduleRuns(id: string): Promise<{ schedule_id: string; runs: ScheduleRun[] } | { error?: unknown }> {
  return api(`api/schedules/${q(id)}/runs`);
}

// Approve the version of a held schedule the member is looking at. The CP refuses (409
// schedule_changed) when the row has changed since, so an edit that landed after the member opened
// it is never approved unseen.
export function scheduleApprove(id: string, generation: number): Promise<ScheduleDTO | { error?: unknown }> {
  return apiJSON(`api/schedules/${q(id)}/approve`, "POST", { generation });
}

export function schedulePause(id: string): Promise<ScheduleDTO | { error?: unknown }> {
  return apiJSON(`api/schedules/${q(id)}/pause`, "POST");
}

export function scheduleResume(id: string): Promise<ScheduleDTO | { error?: unknown }> {
  return apiJSON(`api/schedules/${q(id)}/resume`, "POST");
}

export function scheduleRunNow(id: string): Promise<ScheduleDTO | { error?: unknown }> {
  return apiJSON(`api/schedules/${q(id)}/run-now`, "POST");
}

// DELETE returns 200 {deleted:true}; use raw so the caller can check r.ok (the idiom the
// other delete endpoints use — memoDelete/chatDelete).
export function scheduleDelete(id: string): Promise<Response> {
  return raw(`api/schedules/${q(id)}`, { method: "DELETE" });
}

// The permission to post to Teams without a card (ADR 0154 decision 8); teams.ts reads the answers.
export function teamsPermission(id: string): Promise<unknown> {
  return api(`api/schedules/${q(id)}/teams-permission`);
}

export function teamsPermissionGive(id: string, input: TeamsPermissionInput): Promise<unknown> {
  return apiJSON(`api/schedules/${q(id)}/teams-permission`, "PUT", input);
}

export function teamsPermissionStop(id: string): Promise<unknown> {
  return apiJSON(`api/schedules/${q(id)}/teams-permission`, "DELETE");
}

// Where a Teams link leads and as whom a post would go there, asked of the member's own workspace.
export function teamsDestination(at: { link: string } | { team: string; channel: string; message: string }): Promise<unknown> {
  return api(`api/connections/teams/destination?${new URLSearchParams(at)}`);
}
