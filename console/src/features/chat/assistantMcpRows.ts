import type { McpServer } from "../settings/mcp/mcpWire.ts";

// Grafana, CloudWatch and AWS can each hold several connections (#5778). The registry then lists
// one server per connection (`grafana:<conn id>`) and none under the tool's own id, while the
// tool's own id still means every connection of it (mcpreg.SelectIntegrations): the SRE
// Assistant holds `grafana`, and so may a member's assistant. So for such a tool the picker adds
// an "every connection" row with the bare id ahead of the tool's connections.

const OPS_TOOL_NAMES: Record<string, string> = { grafana: "Grafana", cloudwatch: "CloudWatch", aws: "AWS" };

export type McpPickRow =
  | { kind: "server"; server: McpServer; tool?: string }
  | { kind: "all"; tool: string; name: string };

/** The tool a builtin server of one connection belongs to, or undefined. */
export function opsToolOf(s: McpServer): string | undefined {
  if (s.origin !== "builtin") return undefined;
  const [tool, conn] = s.id.split(":", 2);
  return conn && OPS_TOOL_NAMES[tool] ? tool : undefined;
}

export function mcpPickRows(servers: McpServer[]): McpPickRow[] {
  const rows: McpPickRow[] = [];
  const grouped = new Set<string>();
  for (const s of servers) {
    const tool = opsToolOf(s);
    if (tool && !grouped.has(tool)) {
      grouped.add(tool);
      rows.push({ kind: "all", tool, name: OPS_TOOL_NAMES[tool] });
    }
    rows.push({ kind: "server", server: s, tool });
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
