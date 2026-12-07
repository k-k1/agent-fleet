import { describe, expect, it } from "vitest";
import { mcpPickRows, rowPicked, togglePick, type McpPickRow } from "./assistantMcpRows.ts";
import type { McpServer } from "../settings/mcp/mcpWire.ts";

const srv = (id: string, origin: McpServer["origin"] = "builtin"): McpServer =>
  ({ id, name: id.replace(":", "-"), origin, transport: "stdio", enabled: true, targets: { assistant: true, session: false }, editable: false, ready: true }) as McpServer;
const keyOf = (r: McpPickRow) => (r.kind === "all" ? `all:${r.tool}` : r.kind === "gone" ? `gone:${r.id}` : r.server.id);

describe("mcpPickRows", () => {
  it("puts an every-connection row ahead of a tool's connections", () => {
    const rows = mcpPickRows([srv("pagerduty"), srv("grafana:default"), srv("grafana:0a1b2c3d"), srv("cloudwatch"), srv("mine", "user")], [], null);
    expect(rows.map(keyOf)).toEqual(["pagerduty", "all:grafana", "grafana:default", "grafana:0a1b2c3d", "cloudwatch", "mine"]);
  });

  it("leaves a server that is not a builtin alone", () => {
    expect(mcpPickRows([srv("grafana:x", "user")], [], null).map((r) => r.kind)).toEqual(["server"]);
  });

  // Two Grafana connections, stg picked alone, then prod disconnected: the registry lists stg as
  // `grafana` again and still attaches the pick to it, so the row shows it picked and clears it.
  it("shows a pick of a tool's only connection on the tool's row", () => {
    const picked = ["grafana:0a1b2c3d"];
    const rows = mcpPickRows([srv("grafana")], picked, { grafana: ["0a1b2c3d"] });
    expect(rows.map(keyOf)).toEqual(["grafana"]);
    const row = rows[0] as Extract<McpPickRow, { kind: "server" }>;
    expect(rowPicked(row, picked)).toBe(true);
    expect(togglePick(picked, row.server.id, row.aliases)).toEqual([]);
  });

  it("lists a pick whose connection is gone, so it can be cleared", () => {
    const rows = mcpPickRows([srv("grafana")], ["grafana:dead0001", "mine"], { grafana: ["0a1b2c3d"] });
    expect(rows.map(keyOf)).toEqual(["grafana", "gone:grafana:dead0001"]);
    // Without the connection list a pick cannot be told gone.
    expect(mcpPickRows([srv("grafana")], ["grafana:dead0001"], null).map(keyOf)).toEqual(["grafana"]);
  });
});

describe("togglePick", () => {
  it("drops a tool's single connections when every connection is picked", () => {
    expect(togglePick(["pagerduty", "grafana:default", "cloudwatch:abc"], "grafana")).toEqual(["pagerduty", "cloudwatch:abc", "grafana"]);
    expect(togglePick(["grafana"], "grafana")).toEqual([]);
    expect(togglePick([], "grafana:default")).toEqual(["grafana:default"]);
  });
});
