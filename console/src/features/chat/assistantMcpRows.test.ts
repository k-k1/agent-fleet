import { describe, expect, it } from "vitest";
import { mcpPickRows, togglePick } from "./assistantMcpRows.ts";
import type { McpServer } from "../settings/mcp/mcpWire.ts";

const srv = (id: string, origin: McpServer["origin"] = "builtin"): McpServer =>
  ({ id, name: id.replace(":", "-"), origin, transport: "stdio", enabled: true, targets: { assistant: true, session: false }, editable: false, ready: true }) as McpServer;

describe("mcpPickRows", () => {
  it("puts an every-connection row ahead of a tool's connections", () => {
    const rows = mcpPickRows([srv("pagerduty"), srv("grafana:default"), srv("grafana:0a1b2c3d"), srv("cloudwatch"), srv("mine", "user")]);
    expect(rows.map((r) => (r.kind === "all" ? `all:${r.tool}` : r.server.id))).toEqual([
      "pagerduty",
      "all:grafana",
      "grafana:default",
      "grafana:0a1b2c3d",
      "cloudwatch",
      "mine",
    ]);
  });

  it("leaves a server that is not a builtin alone", () => {
    expect(mcpPickRows([srv("grafana:x", "user")]).map((r) => r.kind)).toEqual(["server"]);
  });
});

describe("togglePick", () => {
  it("drops a tool's single connections when every connection is picked", () => {
    expect(togglePick(["pagerduty", "grafana:default", "cloudwatch:abc"], "grafana")).toEqual(["pagerduty", "cloudwatch:abc", "grafana"]);
    expect(togglePick(["grafana"], "grafana")).toEqual([]);
    expect(togglePick([], "grafana:default")).toEqual(["grafana:default"]);
  });
});
