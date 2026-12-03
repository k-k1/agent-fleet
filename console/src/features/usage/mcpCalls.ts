// MCP tool-call counts as the Control Plane collected them (ADR 0149 decisions 4 and 5): the wire
// of GET /api/usage/me/mcp-calls and GET /api/admin/tenants/{slug}/mcp-calls, and the rows a view
// draws from it. Counts only, never money (ADR 0048 decision 2).
//
// A date the CP never collected is absent from the wire. It is drawn as "not collected", never
// as a day with zero calls: a stopped workspace, an Agent older than the collection or a CP
// outage all look like that, and none of them means nobody called anything.

export interface McpCallServer {
  id: string;
  name: string;
  label?: string;
  google?: boolean;
  /** The per-member daily call limit of a distributed definition (absent: none), and the revision
   * it last changed at, a removal included (absent: never limited, or not distributed). */
  daily_call_limit?: number;
  limit_revision?: number;
}

/** A definition revision the member's Agent reported adopting. */
export interface McpCallAdopted {
  server_id: string;
  revision: number;
  reported_at: string;
}

export interface McpCallCount {
  server_id: string;
  sent: number; // includes assumed
  assumed: number;
  limited: number;
  partial: boolean;
}

export interface McpCallDay {
  day: string;
  closed: boolean;
  partial: boolean;
  collected_at: string;
  counts: McpCallCount[];
}

export interface McpCallMember {
  membership_id: string;
  user_key: string;
  email: string;
  days: McpCallDay[];
  adopted?: McpCallAdopted[];
}

export interface McpCallsResponse {
  tenant: string;
  from: string;
  to: string;
  retention_days: number;
  servers: McpCallServer[];
  members: McpCallMember[];
}

/** One drawn row. `missing`: the CP never collected the date. A collected date without counts is
 * one row with `count` null: no calls on any definition. */
export interface McpCallRow {
  day: string;
  missing: boolean;
  closed: boolean;
  partial: boolean;
  count: McpCallCount | null;
}

const DAY_MS = 86_400_000;

/** `day` (YYYY-MM-DD) moved by `n` days, on the calendar alone. */
export function shiftDay(day: string, n: number): string {
  const t = Date.parse(day + "T00:00:00Z");
  return new Date(t + n * DAY_MS).toISOString().slice(0, 10);
}

/** The dates from `from` to `to`, newest first. */
export function daysDesc(from: string, to: string): string[] {
  const out: string[] = [];
  for (let d = to; d >= from && out.length < 1000; d = shiftDay(d, -1)) out.push(d);
  return out;
}

/** The rows of one member over `days` (newest first): one per definition with counts, a single
 * row for a collected date without any, and a `missing` row for a date never collected. */
export function memberRows(member: McpCallMember | undefined, days: string[]): McpCallRow[] {
  const byDay = new Map((member?.days ?? []).map((d) => [d.day, d]));
  const rows: McpCallRow[] = [];
  for (const day of days) {
    const d = byDay.get(day);
    if (!d) {
      rows.push({ day, missing: true, closed: false, partial: false, count: null });
      continue;
    }
    if (d.counts.length === 0) {
      rows.push({ day, missing: false, closed: d.closed, partial: d.partial, count: null });
      continue;
    }
    for (const c of d.counts) {
      rows.push({ day, missing: false, closed: d.closed, partial: d.partial || c.partial, count: c });
    }
  }
  return rows;
}

/** One member's figures over `days`: sent calls (assumed included), the assumed among them, the
 * calls refused by the limit, and how many dates were partial or never collected. */
export function memberTotals(member: McpCallMember, days: string[]) {
  const inRange = new Set(days);
  const t = { sent: 0, assumed: 0, limited: 0, partialDays: 0, missingDays: 0 };
  const seen = new Set<string>();
  for (const d of member.days) {
    if (!inRange.has(d.day)) continue;
    seen.add(d.day);
    if (d.partial || d.counts.some((c) => c.partial)) t.partialDays++;
    for (const c of d.counts) {
      t.sent += c.sent;
      t.assumed += c.assumed;
      t.limited += c.limited;
    }
  }
  t.missingDays = days.filter((d) => !seen.has(d)).length;
  return t;
}

/** The dates a view asks for. Metering dates are in the deployment's metering zone, which the
 * Console does not know: they run from a day behind UTC's date to a day ahead of it. So the query
 * reaches from `n` days before UTC's today to the day after it, and shownDays picks the `n` dates
 * to draw from what came back. */
export function queryRange(n: number, now = new Date()): { from: string; to: string } {
  const today = now.toISOString().slice(0, 10);
  return { from: shiftDay(today, -n), to: shiftDay(today, 1) };
}

/** The `n` dates drawn, newest first: ending at the newest date collected, but never before the
 * day before UTC's today (the earliest the metering zone's today can be), so a member who has not
 * been collected lately still shows recent days as not collected. */
export function shownDays(n: number, resp: McpCallsResponse | null, now = new Date()): string[] {
  let to = shiftDay(now.toISOString().slice(0, 10), -1);
  for (const m of resp?.members ?? []) for (const d of m.days) if (d.day > to) to = d.day;
  return daysDesc(shiftDay(to, -(n - 1)), to);
}

/** Whether the member has any date collected among `days`: one who has none is not listed, the
 * query reaching a day past each end of what is drawn. */
export function collectedIn(member: McpCallMember, days: string[]): boolean {
  const inRange = new Set(days);
  return member.days.some((d) => inRange.has(d.day));
}

/** The name a definition is shown by; a definition deleted since its counts were collected keeps
 * its id. */
export function serverLabel(servers: McpCallServer[], id: string): { text: string; removed: boolean } {
  const s = servers.find((x) => x.id === id);
  if (!s) return { text: id, removed: true };
  return { text: s.label || s.name || s.id, removed: false };
}

/** The distributed definitions whose current limit the member's Agent has not taken: it reported
 * adopting a revision older than the one the limit last changed at. An Agent that reports no
 * revision for a definition enforces no limit on it, so it is listed while the definition has one,
 * and not once the limit is removed (nothing is in force there to lift). */
export function pendingLimits(member: McpCallMember, servers: McpCallServer[]): McpCallServer[] {
  const adopted = new Map((member.adopted ?? []).map((a) => [a.server_id, a.revision]));
  return servers.filter((s) => {
    const got = adopted.get(s.id);
    if (got === undefined) return (s.daily_call_limit ?? 0) > 0;
    return got < (s.limit_revision ?? 0);
  });
}
