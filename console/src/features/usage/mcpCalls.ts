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

/** The range a view shows, `n` dates ending today. Metering dates run in the deployment's metering
 * zone, up to a day ahead of UTC, so the query reaches one day past UTC's today and the shown range
 * ends at the later of UTC's today and the newest date the answer holds. */
export function queryRange(n: number, now = new Date()): { from: string; to: string } {
  const today = now.toISOString().slice(0, 10);
  return { from: shiftDay(today, -(n - 1)), to: shiftDay(today, 1) };
}

export function shownDays(n: number, resp: McpCallsResponse | null, now = new Date()): string[] {
  const today = now.toISOString().slice(0, 10);
  let to = today;
  for (const m of resp?.members ?? []) for (const d of m.days) if (d.day > to) to = d.day;
  return daysDesc(shiftDay(to, -(n - 1)), to);
}

/** The name a definition is shown by; a definition deleted since its counts were collected keeps
 * its id. */
export function serverLabel(servers: McpCallServer[], id: string): { text: string; removed: boolean } {
  const s = servers.find((x) => x.id === id);
  if (!s) return { text: id, removed: true };
  return { text: s.label || s.name || s.id, removed: false };
}
