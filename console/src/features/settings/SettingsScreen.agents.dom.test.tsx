// The rail of the Agents scope (ADR 0162 decisions 4 and 6): a page for each agent the live catalogue
// has, those in use first, and for each provider several can use (decision 5), each with its state in
// words. Nothing there names an agent or a provider the policy forbids (ADR 0138 D10a), and with no catalogue none is named at all.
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
const { useEnginesStore } = await import("../engines/store.ts");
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
    ]);
  });

  // Codex and Copilot run on logins of their own, so nothing above is shared.
  const SHARED = [
    { kind: "claude", routes: ["anthropic-api", "bedrock"], usableRoutes: ["bedrock"] },
    { kind: "opencode", routes: ["bedrock"], fixedRoutes: ["openai-api", "af-engine-llm"], usableRoutes: [] },
  ];
  const shared = () => rail().find(([head]) => head === t("set.group_shared"))?.slice(1);

  it("lists the providers several agents can use that the policy allows, each with its state", async () => {
    (answers["api/agents/kinds"] as { kinds: unknown }).kinds = SHARED;
    answers["api/connections"] = { claude: {}, opencode: {}, provider_keys: { envs: ["OPENAI_API_KEY"] } };
    act(() => useEnginesStore.setState({ rows: [{ key: "llm", api: "chat", state: "stopped" }] }));
    await open("agents");
    expect(shared()).toEqual([
      `anthropic ${t("agentpage.state_none")}`,
      `openai ${t("conn.connected")}`,
      `amazon-bedrock ${t("agentpage.state_usable")}`,
      `af-engine ${t("agentpage.state_usable")}`,
    ]);
    expect(document.body.textContent).not.toContain(t("cred.card_gemini_key"));
    act(() => useEnginesStore.setState({ rows: [] }));
    expect(shared()!.at(-1)).toBe(`af-engine ${t("agentpage.state_none")}`);
  });

  it("claims no state of a provider before it is known", async () => {
    (answers["api/agents/kinds"] as { kinds: unknown }).kinds = [{ kind: "claude", routes: ["anthropic-api", "bedrock"] }, { kind: "lcpp", fixedRoutes: ["af-engine-llm"] }];
    answers["api/connections"] = { error: { code: "http_502" } };
    act(() => useEnginesStore.setState({ rows: null }));
    await open("agents");
    expect(shared()).toEqual(["anthropic", "amazon-bedrock", "af-engine"]);
  });

  it("opens the page of the provider an old link to the credentials names", async () => {
    (answers["api/agents/kinds"] as { kinds: unknown }).kinds = SHARED;
    act(() => useSettingsUI.getState().openSettings("credentials", { target: "openai" }));
    await open(null);
    expect([page(), crumb()]).toEqual(["openai", t("cred.card_openai_key")]);
    expect([...document.querySelectorAll<HTMLElement>("[data-provider-page]")].map((e) => e.dataset.providerPage)).toEqual(["openai"]);
  });

  it("goes to the connection status from a provider the policy forbids, and does not name it", async () => {
    await open("google");
    expect(page()).toBe("agents");
    expect(document.body.textContent).not.toContain(t("cred.card_gemini_key"));
  });

  it("opens where the page of every credential was left on the connection status", async () => {
    localStorage.setItem("af-settings-section", "credentials");
    act(() => useSettingsUI.getState().openSettings());
    await open(null);
    expect(page()).toBe("agents");
  });

  it("says that a former link to the credentials is unknown, on the connection status", async () => {
    act(() => openSettingsItem("credentials.gone"));
    await open(null);
    expect(page()).toBe("agents");
    expect(document.querySelector(".settings-link-miss")?.textContent).toBe(t("set.link_unknown"));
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
    expect(rail()).toEqual([["", "agents"]]);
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

  it("names no shared provider while the catalogue is not known, the one asked for included", async () => {
    wsState = "stopped";
    await open("anthropic");
    expect(document.querySelector(".settings-content")!.textContent).toContain(t("provpage.ws_required"));
    expect(document.body.textContent).not.toContain("Anthropic");
    expect(crumb()).toBe(t("set.scope_agents"));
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
      [t("set.group_agents_used"), "claude", "copilot"],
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
