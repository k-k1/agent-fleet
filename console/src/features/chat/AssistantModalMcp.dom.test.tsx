// The assistant form's MCP picker with several connections of one ops tool (#5778): the
// every-connection row covers the tool's single rows and saves the bare id alone, and a pick of
// one connection stays visible (and can be cleared) once that connection is the tool's only one.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

let servers: unknown[] = [];
let conns: Record<string, unknown> = {};
let connsGate: Promise<void> = Promise.resolve();
const srv = (id: string, label: string) => ({
  id, name: id.replace(":", "-"), label, origin: "builtin", transport: "stdio", enabled: true, ready: true, editable: false,
  targets: { assistant: true, session: false },
});

vi.mock("../../core/api/client.ts", async (orig) => ({
  ...(await orig<Record<string, unknown>>()),
  api: async (path: string) => {
    if (path.includes("agents/kinds")) return { kinds: [{ kind: "claude", chat: true }], access: { policyConfirmed: true } };
    if (path === "api/mcp-servers") return { servers };
    if (path === "api/connections") return connsGate.then(() => conns);
    return { error: { code: "unrouted" } };
  },
}));

const { AssistantModal } = await import("./AssistantModal.tsx");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");

let root: Root;
let host: HTMLDivElement;
let saved: { integrations?: string[] } | null = null;

const render = async (integrations: string[]) => {
  const initial = { id: "a1", name: "A", agent: "claude", tools: "none", integrations };
  await act(async () =>
    root.render(<AssistantModal initial={initial as never} onClose={() => {}} onSave={async (i) => void (saved = i)} />),
  );
  for (let i = 0; i < 6; i++) await act(async () => await Promise.resolve());
};
const row = (text: string) =>
  [...document.querySelectorAll<HTMLLabelElement>(".assistant-mcp-opt")].find((l) => l.textContent?.includes(text));
const box = (text: string) => row(text)!.querySelector<HTMLInputElement>("input")!;
const save = async () => {
  await act(async () => document.querySelector<HTMLButtonElement>("button[type=submit]")!.click());
  await act(async () => {});
};

beforeEach(() => {
  saved = null;
  connsGate = Promise.resolve();
  useWorkspaceStore.setState({ state: "running" } as never);
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("AssistantModal ops connections", () => {
  it("covers a tool's connections with its every-connection row and saves the bare id alone", async () => {
    servers = [srv("grafana:default", "Grafana (prod)"), srv("grafana:0a1b2c3d", "Grafana (stg)")];
    conns = { grafana: { connections: [{ id: "default" }, { id: "0a1b2c3d" }] } };
    await render(["grafana:0a1b2c3d"]);
    expect(box("Grafana (stg)").checked).toBe(true);
    await act(async () => box("Grafana:").click());
    expect(box("Grafana (prod)").checked && box("Grafana (prod)").disabled).toBe(true);
    expect(box("Grafana (stg)").disabled).toBe(true);
    await save();
    expect(saved?.integrations).toEqual(["grafana"]);
  });

  it("keeps a pick of the connection left alone apart from every connection", async () => {
    servers = [srv("grafana", "Grafana")];
    conns = { grafana: { connections: [{ id: "0a1b2c3d" }] } };
    await render(["grafana:0a1b2c3d", "grafana:dead0001"]);
    const one = () => [...document.querySelectorAll<HTMLLabelElement>(".assistant-mcp-opt")].find((l) => /this connection only|この接続だけ/i.test(l.textContent ?? ""))!.querySelector("input")!;
    expect(one().checked).toBe(true);
    expect(box("Grafana:").checked).toBe(false);
    const gone = [...document.querySelectorAll<HTMLLabelElement>(".assistant-mcp-opt")].filter((l) => /removed|削除された/.test(l.textContent ?? ""));
    expect(gone).toHaveLength(1);
    await act(async () => gone[0].querySelector("input")!.click());
    // Unticked and ticked again: the same single pick, not every connection.
    await act(async () => one().click());
    await act(async () => one().click());
    await save();
    expect(saved?.integrations).toEqual(["grafana:0a1b2c3d"]);
  });

  it("keeps and clears a single pick without the connection list", async () => {
    servers = [srv("grafana", "Grafana")];
    connsGate = Promise.reject(new TypeError("Failed to fetch"));
    connsGate.catch(() => {});
    await render(["grafana:0a1b2c3d"]);
    const one = row("grafana:0a1b2c3d")!.querySelector("input")!;
    expect(one.checked && !one.disabled).toBe(true);
    expect(box("Grafana:").checked).toBe(false);
    await act(async () => one.click());
    await save();
    expect(saved?.integrations).toEqual([]);
  });
});
