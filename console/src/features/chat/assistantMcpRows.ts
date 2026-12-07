import type { McpServer } from "../settings/mcp/mcpWire.ts";

// Grafana, CloudWatch and AWS can each hold several connections (#5778). The registry then lists
// one server per connection (`grafana:<conn id>`) and none under the tool's own id, while the
// tool's own id still means every connection of it (mcpreg.SelectIntegrations): the SRE
// Assistant holds `grafana`, and so may a member's assistant. So for such a tool the picker adds
// an "every connection" row with the bare id ahead of the tool's connections.
//
// A pick of one connection outlives changes to the list. With that connection left alone, the
// registry lists the tool under its own id again, and SelectIntegrations still attaches the pick
// to it, so that row shows it as picked. A pick whose connection is gone attaches nothing and is
// listed apart, so it can be cleared.

const OPS_TOOL_NAMES: Record<string, string> = { grafana: "Grafana", cloudwatch: "CloudWatch", aws: "AWS" };

export type McpPickRow =
  /** aliases: picked ids this row also stands for (`grafana:<id>` of a tool's only connection). */
  | { kind: "server"; server: McpServer; tool?: string; aliases: string[] }
  | { kind: "all"; tool: string; name: string }
  | { kind: "gone"; id: string; name: string };

/** Each ops tool's connection ids, from GET /connections; null while unknown. */
export type OpsConnIds = Record<string, string[]> | null;

/** The tool a builtin server of one connection belongs to, or undefined. */
export function opsToolOf(s: McpServer): string | undefined {
  if (s.origin !== "builtin") return undefined;
  const [tool, conn] = s.id.split(":", 2);
  return conn && OPS_TOOL_NAMES[tool] ? tool : undefined;
}

export function mcpPickRows(servers: McpServer[], picked: string[], conns: OpsConnIds): McpPickRow[] {
  const rows: McpPickRow[] = [];
  const grouped = new Set<string>();
  const known = new Set<string>();
  for (const s of servers) {
    const tool = opsToolOf(s);
    if (tool && !grouped.has(tool)) {
      grouped.add(tool);
      rows.push({ kind: "all", tool, name: OPS_TOOL_NAMES[tool] });
      known.add(tool);
    }
    const only = s.origin === "builtin" && OPS_TOOL_NAMES[s.id] && conns?.[s.id]?.length === 1 ? conns[s.id] : [];
    const aliases = only.map((c) => `${s.id}:${c}`);
    rows.push({ kind: "server", server: s, tool, aliases });
    known.add(s.id);
    aliases.forEach((a) => known.add(a));
  }
  // Without the connection list, a pick that is an alias cannot be told from a gone one.
  if (conns) {
    for (const id of picked) {
      const [tool, conn] = id.split(":", 2);
      if (conn && OPS_TOOL_NAMES[tool] && !known.has(id)) rows.push({ kind: "gone", id, name: OPS_TOOL_NAMES[tool] });
    }
  }
  return rows;
}

/** Whether a server row is picked, by its own id or an alias. */
export const rowPicked = (row: Extract<McpPickRow, { kind: "server" }>, picked: string[]): boolean =>
  picked.includes(row.server.id) || row.aliases.some((a) => picked.includes(a));

/** Toggles id in the picked list. Unpicking clears the aliases too; picking a tool's
 *  every-connection row drops the single connections of that tool it now covers. */
export function togglePick(ids: string[], id: string, aliases: string[] = []): string[] {
  if (ids.includes(id) || aliases.some((a) => ids.includes(a))) return ids.filter((x) => x !== id && !aliases.includes(x));
  if (OPS_TOOL_NAMES[id]) return [...ids.filter((x) => !x.startsWith(id + ":")), id];
  return [...ids, id];
}
