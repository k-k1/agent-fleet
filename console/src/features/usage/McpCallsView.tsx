// MCP tool-call counts (ADR 0149 decision 5): a member's own, and a tenant administrator's view of
// every member. Both read what the Control Plane collected from each member's Agent: the tenant
// definitions only, by day and definition, with each day's closure and coverage.
//
// Counts, never money (ADR 0048 decision 2). For Google's servers the view links Google's own cost
// estimator and billing usage instead, and says why the two numbers differ: af counts the tool
// calls it sent, Google bills successful requests, and one tool call can be several requests.
import { useEffect, useState } from "react";
import { api } from "../../core/api/client.ts";
import { useT } from "../../lib/i18n/index.ts";
import { collectedIn, memberRows, memberTotals, pendingLimits, queryRange, serverLabel, shownDays } from "./mcpCalls.ts";
import type { McpCallMember, McpCallsResponse, McpCallServer } from "./mcpCalls.ts";
import "./uptime.css";

const RANGES = [7, 30, 90] as const;

// Google's guides to the Cloud console's cost estimator and project billing usage for Workspace
// APIs and MCP servers. The guides rather than console deep links: the console paths are not
// documented as stable, the guides are.
export const GOOGLE_COST_ESTIMATOR = "https://developers.google.com/workspace/guides/quota-cost-estimator";
export const GOOGLE_BILLING_USAGE = "https://developers.google.com/workspace/guides/quota-project-billing-usage";

export function MyMcpCallsView() {
  return <McpCallsView endpoint="api/usage/me/mcp-calls" />;
}

export function TenantMcpCallsView({ slug }: { slug: string }) {
  return <McpCallsView endpoint={`api/admin/tenants/${encodeURIComponent(slug)}/mcp-calls`} roll />;
}

/** `roll`: the tenant view, one collapsible block per member. */
export function McpCallsView({ endpoint, roll }: { endpoint: string; roll?: boolean }) {
  const tr = useT();
  const [n, setN] = useState<number>(30);
  const [resp, setResp] = useState<McpCallsResponse | null>(null);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    let alive = true;
    setResp(null);
    setFailed(false);
    const q = new URLSearchParams(queryRange(n));
    api(`${endpoint}?${q}`)
      .then((d) => {
        if (!alive) return;
        if (!d || d.error) setFailed(true);
        else setResp({ ...d, servers: d.servers ?? [], members: d.members ?? [] });
      })
      .catch(() => alive && setFailed(true));
    return () => {
      alive = false;
    };
  }, [endpoint, n]);

  const days = shownDays(n, resp);
  const members = (resp?.members ?? []).filter((m) => collectedIn(m, days));
  let body;
  if (failed) body = <p className="form-err">{tr("usage.mcp_calls.load_error")}</p>;
  else if (resp === null) body = <p className="muted">{tr("common.loading")}</p>;
  else if (members.length === 0) body = <p className="muted">{tr(roll ? "usage.mcp_calls.empty_tenant" : "usage.mcp_calls.empty_me")}</p>;
  else if (roll) {
    body = members.map((m) => <MemberBlock key={m.membership_id} member={m} servers={resp.servers} days={days} open={members.length === 1} />);
  } else {
    body = <DayTable member={members[0]} servers={resp.servers} days={days} />;
  }

  return (
    <section className="admin-panel mcp-calls" data-testid="mcp-calls">
      <h4>{tr("usage.mcp_calls.title")}</h4>
      <p className="muted">{tr(roll ? "usage.mcp_calls.intro_tenant" : "usage.mcp_calls.intro_me")}</p>
      <p className="muted">{tr("usage.mcp_calls.legend")}</p>
      <label className="mcp-calls-range">
        {tr("usage.range_label")}{" "}
        <select value={n} onChange={(e) => setN(Number(e.target.value))}>
          {RANGES.map((r) => (
            <option key={r} value={r}>
              {tr("usage.mcp_calls.range_days", { n: r })}
            </option>
          ))}
        </select>
      </label>
      {/* The range drawn is worked out from what was collected (the metering zone is not known
          here), so it is named rather than left to "last N days". */}
      {resp && days.length > 0 && (
        <span className="muted mcp-calls-shown"> {tr("usage.mcp_calls.shown_range", { from: days[days.length - 1], to: days[0] })}</span>
      )}
      {body}
      {resp?.servers.some((s) => s.google) && <GoogleBillingNote />}
    </section>
  );
}

function MemberBlock({ member, servers, days, open }: { member: McpCallMember; servers: McpCallServer[]; days: string[]; open: boolean }) {
  const tr = useT();
  const t = memberTotals(member, days);
  const pending = pendingLimits(member, servers);
  return (
    <details className="mcp-calls-member" open={open}>
      <summary>
        <span className="mono" title={member.email}>
          {member.email || member.user_key || tr("admin.unknown")}
        </span>{" "}
        <span className="muted">
          {tr("usage.mcp_calls.member_summary", { sent: t.sent, assumed: t.assumed, limited: t.limited, partial: t.partialDays, missing: t.missingDays })}
        </span>
      </summary>
      {pending.length > 0 && (
        <p className="muted mcp-calls-pending" data-testid="mcp-calls-pending">
          {tr("usage.mcp_calls.limit_pending", { servers: pending.map((s) => s.label || s.name || s.id).join(", ") })}
        </p>
      )}
      <DayTable member={member} servers={servers} days={days} />
    </details>
  );
}

function DayTable({ member, servers, days }: { member: McpCallMember | undefined; servers: McpCallServer[]; days: string[] }) {
  const tr = useT();
  const rows = memberRows(member, days);
  return (
    <div className="uh-roll-scroll">
      <table className="uh-table" data-testid="mcp-calls-table">
        <thead>
          <tr>
            <th>{tr("usage.mcp_calls.col_day")}</th>
            <th>{tr("usage.mcp_calls.col_server")}</th>
            <th>{tr("usage.mcp_calls.col_sent")}</th>
            <th>{tr("usage.mcp_calls.col_assumed")}</th>
            <th>{tr("usage.mcp_calls.col_limited")}</th>
            <th>{tr("usage.mcp_calls.col_closure")}</th>
            <th>{tr("usage.mcp_calls.col_coverage")}</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => {
            const key = `${r.day}|${r.count?.server_id ?? ""}`;
            if (r.missing) {
              return (
                <tr key={key} className="uh-unmeasured" data-missing="">
                  <td className="mono">{r.day}</td>
                  <td colSpan={6} className="muted">
                    {tr("usage.mcp_calls.not_collected")}
                  </td>
                </tr>
              );
            }
            const name = r.count ? serverLabel(servers, r.count.server_id) : null;
            return (
              <tr key={key}>
                <td className="mono">{r.day}</td>
                <td>
                  {name === null ? (
                    <span className="muted">{tr("usage.mcp_calls.no_calls")}</span>
                  ) : name.removed ? (
                    <span className="muted" title={name.text}>
                      {tr("usage.mcp_calls.removed_server")} <span className="mono">{name.text}</span>
                    </span>
                  ) : (
                    name.text
                  )}
                </td>
                <td className="mono">{r.count?.sent ?? 0}</td>
                <td className="mono">{r.count?.assumed ?? 0}</td>
                <td className="mono">{r.count?.limited ?? 0}</td>
                <td>{tr(r.closed ? "usage.mcp_calls.closed" : "usage.mcp_calls.open")}</td>
                <td className={r.partial ? "mcp-calls-partial" : undefined}>
                  {tr(r.partial ? "usage.mcp_calls.partial" : "usage.mcp_calls.complete")}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

function GoogleBillingNote() {
  const tr = useT();
  return (
    <div className="af-note mcp-calls-google" data-testid="mcp-calls-google">
      <p>{tr("usage.mcp_calls.google_note")}</p>
      <p>
        <a href={GOOGLE_COST_ESTIMATOR} target="_blank" rel="noopener noreferrer">
          {tr("usage.mcp_calls.google_estimator")}
        </a>
        {" · "}
        <a href={GOOGLE_BILLING_USAGE} target="_blank" rel="noopener noreferrer">
          {tr("usage.mcp_calls.google_billing")}
        </a>
      </p>
    </div>
  );
}
