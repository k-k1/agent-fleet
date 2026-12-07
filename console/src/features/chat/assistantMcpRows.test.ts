import { describe, expect, it } from "vitest";
import { mcpPickRows, togglePick, type McpPickRow, type OpsConns } from "./assistantMcpRows.ts";
import type { McpServer } from "../settings/mcp/mcpWire.ts";

const srv = (id: string, origin: McpServer["origin"] = "builtin"): McpServer =>
  ({ id, name: id.replace(":", "-"), origin, transport: "stdio", enabled: true, targets: { assistant: true, session: false }, editable: false, ready: true }) as McpServer;
const keyOf = (r: McpPickRow) =>
  r.kind === "all" ? `all:${r.tool}` : r.kind === "gone" ? `gone:${r.id}` : r.kind === "one" ? `one:${r.id}` : r.server.id;
const grafana = (...ids: string[]): OpsConns => ({ grafana: ids.map((id) => ({ id, label: id === "0a1b2c3d" ? "stg" : "prod" })) });

describe("mcpPickRows", () => {
  it("puts an every-connection row ahead of a tool's connections", () => {
    const rows = mcpPickRows([srv("pagerduty"), srv("grafana:default"), srv("grafana:0a1b2c3d"), srv("cloudwatch"), srv("mine", "user")], [], null, []);
    expect(rows.map(keyOf)).toEqual(["pagerduty", "all:grafana", "grafana:default", "grafana:0a1b2c3d", "cloudwatch", "mine"]);
  });

  it("leaves a server that is not a builtin alone", () => {
    expect(mcpPickRows([srv("grafana:x", "user")], [], null, []).map((r) => r.kind)).toEqual(["server"]);
  });

  it("keeps the single row of a tool the assistant picked whole", () => {
    expect(mcpPickRows([srv("grafana")], ["grafana"], grafana("0a1b2c3d"), ["grafana"]).map(keyOf)).toEqual(["grafana"]);
  });

  // Two Grafana connections, stg picked alone, then prod disconnected: the registry lists stg as
  // `grafana` again and still attaches the pick to it alone.
  it("keeps a pick of a tool's only connection apart from every connection", () => {
    const initial = ["grafana:0a1b2c3d"];
    const rows = mcpPickRows([srv("grafana")], initial, grafana("0a1b2c3d"), initial);
    expect(rows.map(keyOf)).toEqual(["all:grafana", "one:grafana:0a1b2c3d"]);
    expect(rows[1]).toMatchObject({ name: "grafana-stg" });
    // Unticking and ticking that row again gives back the same pick, not the bare id.
    const off = togglePick(initial, "grafana:0a1b2c3d");
    expect(mcpPickRows([srv("grafana")], off, grafana("0a1b2c3d"), initial).map(keyOf)).toEqual(["all:grafana", "one:grafana:0a1b2c3d"]);
    expect(togglePick(off, "grafana:0a1b2c3d")).toEqual(initial);
  });

  it("does not wait for the connection list, nor need it to answer", () => {
    expect(mcpPickRows([srv("grafana")], ["grafana:0a1b2c3d"], null, ["grafana:0a1b2c3d"]).map(keyOf)).toEqual(["all:grafana", "one:grafana:0a1b2c3d"]);
    // The registry did not answer either: the pick stays listed, to keep or clear.
    expect(mcpPickRows([], ["grafana:0a1b2c3d"], null, ["grafana:0a1b2c3d"]).map(keyOf)).toEqual(["one:grafana:0a1b2c3d"]);
  });

  // The two requests saw different states.
  it("keeps the pick single when the registry still lists one connection and the list two", () => {
    const initial = ["grafana:0a1b2c3d"];
    const rows = mcpPickRows([srv("grafana")], initial, grafana("0a1b2c3d", "default"), initial);
    expect(rows.map(keyOf)).toEqual(["all:grafana", "one:grafana:0a1b2c3d"]);
  });

  it("lists a pick once when the registry still has a connection the list lost", () => {
    const initial = ["grafana:default"];
    const rows = mcpPickRows([srv("grafana:default"), srv("grafana:0a1b2c3d")], initial, grafana("0a1b2c3d"), initial);
    expect(rows.map(keyOf)).toEqual(["all:grafana", "grafana:default", "grafana:0a1b2c3d"]);
  });

  it("lists a pick as gone only when the tool's own list answered and lacks it", () => {
    const rows = mcpPickRows([srv("grafana")], ["grafana:dead0001", "mine"], grafana("0a1b2c3d"), ["grafana:dead0001", "mine"]);
    expect(rows.map(keyOf)).toEqual(["grafana", "gone:grafana:dead0001"]);
    // The registry did not answer: a connection the list holds is not gone.
    expect(mcpPickRows([], ["grafana:0a1b2c3d"], grafana("0a1b2c3d"), ["grafana:0a1b2c3d"]).map(keyOf)).toEqual(["one:grafana:0a1b2c3d"]);
    // The tool's list is unknown: nothing is called gone.
    expect(mcpPickRows([srv("grafana")], ["grafana:dead0001"], {}, ["grafana:dead0001"]).map(keyOf)).toEqual(["all:grafana", "one:grafana:dead0001"]);
  });
});

describe("togglePick", () => {
  it("drops a tool's single connections when every connection is picked", () => {
    expect(togglePick(["pagerduty", "grafana:default", "cloudwatch:abc"], "grafana")).toEqual(["pagerduty", "cloudwatch:abc", "grafana"]);
    expect(togglePick(["grafana"], "grafana")).toEqual([]);
    expect(togglePick([], "grafana:default")).toEqual(["grafana:default"]);
  });
});
