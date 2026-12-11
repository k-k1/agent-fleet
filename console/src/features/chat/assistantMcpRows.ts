import type { McpServer } from "../settings/mcp/mcpWire.ts";

// Grafana, CloudWatch, AWS and Zabbix can each hold several connections (#5778, #6132). The registry then lists
// one server per connection (`grafana:<conn id>`) and none under the tool's own id, while the
// tool's own id still means every connection of it (mcpreg.SelectIntegrations): the SRE
// Assistant holds `grafana`, and so may a member's assistant. So for such a tool the picker adds
// an "every connection" row with the bare id ahead of the tool's connections.
//
// A pick of one connection (`<tool>:<conn id>`) outlives changes to the list, and the registry
// and the connection list are two requests that may each see another state. So every such pick
// the assistant held when the form opened keeps a row of its own whenever the registry lists no
// server under that id, whatever either request answered: ticking it again gives back the same
// pick, and no row of the tool's bare id stands for it (with the pick's connection left alone,
// the registry lists the tool under its bare id again, and saving that id would widen the pick
// to every connection added later). A bare row beside such a pick is shown as "every
// connection". A pick is called gone only when the connection list answered for its tool and
// lacks it.

const OPS_TOOL_NAMES: Record<string, string> = { grafana: "Grafana", cloudwatch: "CloudWatch", aws: "AWS", zabbix: "Zabbix" };

export type McpPickRow =
  | { kind: "server"; server: McpServer; tool?: string }
  | { kind: "all"; tool: string; name: string }
  /** A pick of one connection the registry lists no server for. */
  | { kind: "one"; id: string; tool: string; name: string }
  | { kind: "gone"; id: string; name: string };

/** One connection as GET /connections lists it. */
export type OpsConnRef = { id: string; label?: string };
/** Each ops tool's connections, from GET /connections (a tool is absent when its list is
 *  unknown); null while the request is out or after it failed. */
export type OpsConns = Record<string, OpsConnRef[]> | null;

const opsPick = (id: string): { tool: string; conn: string } | undefined => {
  const [tool, conn] = id.split(":", 2);
  return conn && OPS_TOOL_NAMES[tool] ? { tool, conn } : undefined;
};

/** The tool a builtin server of one connection belongs to, or undefined. */
export function opsToolOf(s: McpServer): string | undefined {
  if (s.origin !== "builtin") return undefined;
  const p = opsPick(s.id);
  return p?.tool;
}

const isGone = (conns: OpsConns, tool: string, conn: string): boolean => {
  const list = conns?.[tool];
  return !!list && !list.some((c) => c.id === conn);
};

/** The rows for servers. initial is what the assistant held when the form opened: its picks of
 *  one connection keep their rows, so unticking one does not take the row away. */
export function mcpPickRows(servers: McpServer[], picked: string[], conns: OpsConns, initial: string[]): McpPickRow[] {
  const listed = new Set(servers.map((s) => s.id));
  // Picks of one connection the registry has no server for, by tool.
  const loose = new Map<string, string[]>();
  for (const id of initial) {
    const p = opsPick(id);
    if (!p || listed.has(id) || isGone(conns, p.tool, p.conn)) continue;
    loose.set(p.tool, [...(loose.get(p.tool) ?? []), id]);
  }
  const oneRow = (tool: string, id: string): McpPickRow => {
    const conn = id.slice(tool.length + 1);
    const label = conns?.[tool]?.find((c) => c.id === conn)?.label;
    return { kind: "one", id, tool, name: label ? `${tool}-${label}` : id };
  };

  const rows: McpPickRow[] = [];
  const grouped = new Set<string>();
  for (const s of servers) {
    const tool = opsToolOf(s);
    if (tool && !grouped.has(tool)) {
      grouped.add(tool);
      rows.push({ kind: "all", tool, name: OPS_TOOL_NAMES[tool] });
    }
    const bare = s.origin === "builtin" && OPS_TOOL_NAMES[s.id] ? s.id : undefined;
    if (bare && loose.has(bare)) {
      grouped.add(bare);
      rows.push({ kind: "all", tool: bare, name: OPS_TOOL_NAMES[bare] });
      continue;
    }
    rows.push({ kind: "server", server: s, tool });
  }
  // Each tool's loose picks go after its other rows, or at the end when the registry lists none
  // of it (it did not answer, or the tool is no longer connected there).
  for (const [tool, ids] of loose) {
    let at = rows.length;
    for (let i = rows.length - 1; i >= 0; i--) {
      const r = rows[i];
      if ((r.kind === "all" && r.tool === tool) || (r.kind === "server" && r.tool === tool) || (r.kind === "one" && r.tool === tool)) {
        at = i + 1;
        break;
      }
    }
    rows.splice(at, 0, ...ids.map((id) => oneRow(tool, id)));
  }
  for (const id of picked) {
    const p = opsPick(id);
    if (p && !listed.has(id) && isGone(conns, p.tool, p.conn)) rows.push({ kind: "gone", id, name: OPS_TOOL_NAMES[p.tool] });
  }
  return rows;
}

/** Toggles id in the picked list. Picking a tool's every-connection row drops the single
 *  connections of that tool it now covers. */
export function togglePick(ids: string[], id: string): string[] {
  if (ids.includes(id)) return ids.filter((x) => x !== id);
  if (OPS_TOOL_NAMES[id]) return [...ids.filter((x) => !x.startsWith(id + ":")), id];
  return [...ids, id];
}
