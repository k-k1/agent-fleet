// The rail of the Agents scope (ADR 0162 decisions 4 and 6): a page for each agent the live catalogue
// has, those in use first, each with its state in words. Nothing there names an agent the policy
// forbids (ADR 0138 D10a), and with no catalogue none is named at all.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let answers: Record<string, unknown> = {};
const asked: string[] = [];
vi.mock("../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../core/api/client.ts")>()),
  api: (path: string) => {
    asked.push(path);
    return Promise.resolve(answers[path] ?? {});
  },
  apiJSON: () => Promise.resolve({}),
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => () => Promise.resolve(true) }));
let wsState = "running";
vi.mock("../../core/store/workspace.ts", async (importActual) => {
  const actual = await importActual<typeof import("../../core/store/workspace.ts")>();
  const state = () => ({ ...actual.useWorkspaceStore.getState(), state: wsState, start: async () => {} });
  const store = (sel: (s: ReturnType<typeof state>) => unknown) => sel(state());
  return { ...actual, useWorkspaceStore: Object.assign(store, actual.useWorkspaceStore, { getState: state }) };
});

const { SettingsScreen } = await import("./SettingsScreen.tsx");
const { useSettingsUI } = await import("./store.ts");
const { openSettingsItem } = await import("./items/link.ts");
const { resetConnectionsCache } = await import("./parts/useConnections.ts");
const { t } = await import("../../lib/i18n/index.ts");

const KINDS = [
  { kind: "claude", routes: ["anthropic-subscription"], usableRoutes: ["anthropic-subscription"] },
  { kind: "codex", fixedRoutes: ["chatgpt-subscription"], usableRoutes: [] },
  { kind: "copilot", fixedRoutes: ["copilot-login"], usableRoutes: ["copilot-login"] },
];

let root: Root | null = null;
let host: HTMLDivElement | null = null;
const settle = (ms = 5) => act(async () => void (await new Promise((r) => setTimeout(r, ms))));
async function open(section: string | null) {
  if (section) act(() => useSettingsUI.getState().openSettings(section));
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await act(async () => root!.render(<SettingsScreen />));
  await settle();
}
const page = () => document.querySelector<HTMLElement>(".settings-rail-item--active")?.dataset.section;
const crumb = () => document.querySelector(".settings-current")?.textContent;
/** Heading, then page and state of each item. */
const rail = () =>
  [...document.querySelectorAll(".settings-rail-group")].map((g) => [
    g.querySelector(".settings-rail-head")?.textContent ?? "",
    ...[...g.querySelectorAll<HTMLElement>(".settings-rail-item")].map((i) => [i.dataset.section, i.querySelector(".agent-state")?.textContent ?? ""].join(" ").trim()),
  ]);

beforeEach(() => {
  localStorage.clear();
  wsState = "running";
  asked.length = 0;
  resetConnectionsCache();
  answers = {
    "api/agents/kinds": { kinds: KINDS, access: { policyConfirmed: true, someOffByOwnSettings: true, offByOwnSettings: ["kiro"] } },
    "api/connections": { claude: { connected: true }, codex: {}, copilot: { connected: true, expired: true } },
  };
});
afterEach(() => {
  act(() => root?.unmount());
  act(() => useSettingsUI.getState().closeSettings());
  host?.remove();
  root = host = null;
});

describe("the rail of the Agents scope", () => {
  it("lists the agents in use, then the others, each with its state", async () => {
    await open("agents");
    expect(rail()).toEqual([
      ["", "agents"],
      [t("set.group_agents_used"), `claude ${t("agentpage.state_usable")}`, `copilot ${t("agentpage.state_attention")}`],
      [t("set.group_agents_other"), `codex ${t("agentpage.state_none")}`, `kiro ${t("common.off")}`],
      [t("set.group_shared"), "credentials"],
    ]);
  });

  it("opens an agent's page, whose settings are in no other agent's", async () => {
    await open("agents");
    await act(async () => document.querySelector<HTMLElement>('.settings-rail-item[data-section="codex"]')!.click());
    await settle();
    expect(page()).toBe("codex");
    expect([...document.querySelectorAll<HTMLElement>("[data-agent-page]")].map((e) => e.dataset.agentPage)).toEqual(["codex"]);
  });

  it("goes to the connection status from the page of an agent that is not offered", async () => {
    await open("muse");
    expect(page()).toBe("agents");
    expect(rail().flat().join(" ")).not.toContain("muse");
  });

  it("names no agent while the catalogue is not known, the one asked for included", async () => {
    wsState = "stopped";
    await open("codex");
    expect(rail()).toEqual([["", "agents"], [t("set.group_shared"), "credentials"]]);
    expect(document.body.textContent).not.toContain("Codex");
    expect(crumb()).toBe(t("set.scope_agents"));
    expect(asked).not.toContain("api/agents/kinds");
  });

  it("does not name the agent of the page last open until the policy is known to allow it", async () => {
    let answer: (v: unknown) => void = () => {};
    const { kinds, access } = answers["api/agents/kinds"] as { kinds: typeof KINDS; access: object };
    answers["api/agents/kinds"] = new Promise((r) => (answer = r));
    await open("claude");
    expect(document.body.textContent).not.toContain("Claude");
    await act(async () => answer({ kinds: kinds.filter((k) => k.kind !== "claude"), access }));
    await settle();
    expect(page()).toBe("agents");
    expect(document.body.textContent).not.toContain("Claude");
  });

  it("names a forbidden agent in no heading or rail item for a link to one of its settings", async () => {
    act(() => openSettingsItem("agents.muse.model"));
    await open(null);
    expect(useSettingsUI.getState().settingsItem).toBeTruthy();
    expect(document.querySelector(".settings-content")!.textContent).not.toContain("Muse");
    expect(rail().flat().join(" ")).not.toContain("muse");
    expect(crumb()).toBe(t("set.scope_agents"));
  });

  it("says that the connections could not be read, and calls no agent unconnected meanwhile", async () => {
    answers["api/connections"] = { error: { code: "http_502" } };
    await open("agents");
    expect(rail().slice(1, 3)).toEqual([
      [t("set.group_agents_used"), `claude ${t("agentpage.state_usable")}`, `copilot ${t("agentpage.state_usable")}`],
      [t("set.group_agents_other"), "codex", `kiro ${t("common.off")}`],
    ]);
    const content = document.querySelector<HTMLElement>(".settings-content")!;
    expect(content.textContent).toContain(t("cred.checking"));
    await settle(2600); // GET /connections is asked twice more, 1.2 s apart
    expect(content.textContent).toContain(t("conn.check_failed_note"));
    answers["api/connections"] = { codex: { connected: true, expired: true } };
    await act(async () => [...content.querySelectorAll("button")].find((b) => b.textContent === t("conn.retry"))!.click());
    await settle();
    expect(rail()[1]).toContain(`codex ${t("agentpage.state_attention")}`);
    expect(content.textContent).not.toContain(t("conn.check_failed_note"));
  });

  it("asks the Agent for nothing while another scope is shown", async () => {
    await open("display");
    expect(asked).not.toContain("api/agents/kinds");
    expect(asked).not.toContain("api/connections");
  });
});
