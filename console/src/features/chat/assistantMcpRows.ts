import type { McpServer } from "../settings/mcp/mcpWire.ts";

// Grafana, CloudWatch and AWS can each hold several connections (#5778). The registry then lists
// one server per connection (`grafana:<conn id>`) and none under the tool's own id, while the
// tool's own id still means every connection of it (mcpreg.SelectIntegrations): the SRE
// Assistant holds `grafana`, and so may a member's assistant. So for such a tool the picker adds
// an "every connection" row with the bare id ahead of the tool's connections.
//
// A pick of one connection outlives changes to the list. With that connection left alone the
// registry lists the tool under its own id again, and SelectIntegrations still attaches the pick
// to it alone. Shown as the tool's single row, ticking that row again would save the bare id and
// widen the pick to every connection added later, so an assistant that came with such a pick
// keeps the two rows apart: "every connection" (the bare id) and the connection itself. Until
// the connection list has answered, that tool's row cannot be drawn either way and is held.
// A pick whose connection the list no longer holds attaches nothing and is listed apart, so it
// can be cleared.

const OPS_TOOL_NAMES: Record<string, string> = { grafana: "Grafana", cloudwatch: "CloudWatch", aws: "AWS" };

export type McpPickRow =
  /** one: a tool's only connection, picked by itself (its id is `<tool>:<conn id>`).
   *  pending: the connection list has not answered and the assistant holds a pick of this tool. */
  | { kind: "server"; server: McpServer; tool?: string; one?: boolean; pending?: boolean }
  | { kind: "all"; tool: string; name: string }
  | { kind: "gone"; id: string; name: string };

/** Each ops tool's connection ids, from GET /connections (a tool is absent when its list is
 *  unknown); null while the request is out. */
export type OpsConnIds = Record<string, string[]> | null;

const opsPicks = (ids: string[], tool: string) => ids.filter((x) => x.startsWith(tool + ":"));

/** The tool a builtin server of one connection belongs to, or undefined. */
export function opsToolOf(s: McpServer): string | undefined {
  if (s.origin !== "builtin") return undefined;
  const [tool, conn] = s.id.split(":", 2);
  return conn && OPS_TOOL_NAMES[tool] ? tool : undefined;
}

/** The rows for servers. initial is what the assistant held when the form opened: it decides
 *  which tools keep their single connection apart, so unticking that row does not remove it. */
export function mcpPickRows(servers: McpServer[], picked: string[], conns: OpsConnIds, initial: string[]): McpPickRow[] {
  const rows: McpPickRow[] = [];
  const grouped = new Set<string>();
  for (const s of servers) {
    const tool = opsToolOf(s);
    if (tool && !grouped.has(tool)) {
      grouped.add(tool);
      rows.push({ kind: "all", tool, name: OPS_TOOL_NAMES[tool] });
    }
    const bare = s.origin === "builtin" && OPS_TOOL_NAMES[s.id] ? s.id : undefined;
    if (bare && opsPicks(initial, bare).length > 0) {
      if (!conns) {
        rows.push({ kind: "server", server: s, pending: true });
        continue;
      }
      const only = conns[bare]?.length === 1 ? `${bare}:${conns[bare][0]}` : undefined;
      if (only && initial.includes(only)) {
        rows.push({ kind: "all", tool: bare, name: OPS_TOOL_NAMES[bare] });
        rows.push({ kind: "server", server: { ...s, id: only }, tool: bare, one: true });
        continue;
      }
    }
    rows.push({ kind: "server", server: s, tool });
  }
  // Gone only when the tool's own list answered and lacks the connection: a registry that did
  // not answer says nothing about it.
  for (const id of picked) {
    const [tool, conn] = id.split(":", 2);
    const list = conn && OPS_TOOL_NAMES[tool] ? conns?.[tool] : undefined;
    if (list && !list.includes(conn)) rows.push({ kind: "gone", id, name: OPS_TOOL_NAMES[tool] });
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
