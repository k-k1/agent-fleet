// The page of a provider several agents can use (ADR 0162 decision 5): its card and the agents that can
// use it, which cannot be chosen here until ADR 0138 D3 ("Use for") is enforced.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let answers: Record<string, unknown> = {};
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: (path: string) => Promise.resolve(answers[path] ?? {}),
  apiJSON: () => Promise.resolve({}),
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => () => Promise.resolve(true) }));
vi.mock("../../../core/store/workspace.ts", () => ({
  useWorkspaceStore: (sel: (s: { state: string; start: () => void }) => unknown) => sel({ state: "running", start: () => {} }),
  wsStartBusy: () => false,
}));

const { ProviderPage } = await import("./ProviderPage.tsx");
const { useAgentAccess } = await import("../agents/agentAccess.ts");
const { useSettingsUI } = await import("../store.ts");
const { resetConnectionsCache } = await import("../parts/useConnections.ts");
const { useEnginesStore } = await import("../../engines/store.ts");
const { useTenantStore } = await import("../../../core/store/tenant.ts");
const { t } = await import("../../../lib/i18n/index.ts");
type Id = Parameters<typeof ProviderPage>[0]["id"];

let root: Root | null = null;
let host: HTMLDivElement;
function Page({ id }: { id: Id }) {
  return <ProviderPage id={id} access={useAgentAccess(true)} />;
}
async function mount(id: Id, kinds: object[], conns: object = {}) {
  answers = { "api/agents/kinds": { kinds, access: { policyConfirmed: true } }, "api/connections": conns, "api/ssm/profiles": [] };
  root = createRoot(host);
  await act(async () => root!.render(<Page id={id} />));
  await act(async () => void (await new Promise((r) => setTimeout(r, 0))));
}
const text = () => host.textContent ?? "";
const state = () => host.querySelector(".agent-page-name .agent-state")?.textContent;
const listed = () => [...host.querySelectorAll<HTMLButtonElement>(".provider-agents button")];

beforeEach(() => {
  resetConnectionsCache();
  host = document.body.appendChild(document.createElement("div"));
});
afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
  resetConnectionsCache();
});

const OPENCODE = { kind: "opencode", fixedRoutes: ["openai-api", "gemini-api", "bedrock"], usableRoutes: [] };
const PI = { kind: "pi", routes: ["openai-api"], usableRoutes: [] };

describe("a shared provider's page", () => {
  it("has the key, who is paid and the agents that can use it", async () => {
    await mount("openai", [OPENCODE, PI], { opencode: {}, provider_keys: { envs: ["OPENAI_API_KEY"] } });
    expect(host.querySelector("h3")!.textContent).toBe(t("cred.card_openai_key") + t("conn.connected"));
    expect(host.querySelector(".agent-payer")!.textContent).toBe(t("agentpage.payer_metered"));
    expect(host.querySelector('.p-card[data-settings-item="credentials.openai"]')!.textContent).toContain("OPENAI_API_KEY");
    expect(listed().map((b) => b.textContent)).toEqual(["OpenCode", "Pi"]);
  });

  it.each([
    ["neither entry that names the keys", { claude: {} }, undefined],
    ["an older Agent's list on OpenCode's entry", { opencode: { envs: ["OPENAI_API_KEY"] } }, "conn.connected"],
    ["an empty list", { provider_keys: { envs: [] } }, "agentpage.state_none"],
  ] as const)("reads the state of a key from %s", async (_what, conns, expected) => {
    await mount("openai", [PI], conns);
    expect(state()).toBe(expected && t(expected));
    // The card says the same.
    expect(!!host.querySelector(".p-card .p-status")).toBe(!!expected);
    expect(text().includes(t("conn.disconnected"))).toBe(expected === "agentpage.state_none");
  });

  it("does not say that there is no engine when a tenant switch leaves that unread", async () => {
    act(() => useEnginesStore.setState({ rows: [{ key: "llm", api: "chat" }] }));
    await mount("af-engine", [{ kind: "lcpp", fixedRoutes: ["af-engine-llm"] }]);
    expect(state()).toBe(t("agentpage.state_usable"));
    answers["api/engines/status"] = { error: { code: "http_502" } };
    await act(async () => useTenantStore.setState({ tenant: "other" }));
    await act(async () => void (await new Promise((r) => setTimeout(r, 0))));
    expect(state()).toBeUndefined();
    expect(host.querySelector(".p-card")!.textContent).toContain(t("cred.engine_unknown"));
    act(() => useEnginesStore.getState().applyPush({ engines: [] }));
    expect(state()).toBe(t("agentpage.state_none"));
    expect(host.querySelector(".p-card")!.textContent).toContain(t("cred.engine_none"));
  });

  it("offers no way to choose the agents, only to open their pages", async () => {
    await mount("openai", [OPENCODE, PI], { opencode: {} });
    expect(state()).toBe(t("agentpage.state_none"));
    expect(host.querySelector('[role="switch"], [type="checkbox"], [aria-pressed], .seg-btn')).toBeNull();
    expect(text()).toContain(t("provpage.agents_note"));
    act(() => listed()[1].click());
    expect(useSettingsUI.getState().settingsSection).toBe("pi");
  });

  it("says that Codex keeps its own key only while the policy allows Codex one", async () => {
    await mount("openai", [OPENCODE, { kind: "codex", fixedRoutes: ["openai-api"] }]);
    expect(text()).toContain(t("provpage.codex_apart"));
    expect(listed().map((b) => b.textContent)).toEqual(["OpenCode"]);
    act(() => root!.unmount());
    await mount("openai", [OPENCODE, { kind: "codex", fixedRoutes: ["chatgpt-subscription"] }]);
    expect(text()).not.toContain("Codex");
  });

  it("does not name Antigravity on the Gemini key's page when the policy forbids it", async () => {
    await mount("google", [OPENCODE]);
    expect(listed()).toHaveLength(1);
    expect(text()).not.toContain("Antigravity");
    act(() => root!.unmount());
    await mount("google", [OPENCODE, { kind: "agy", fixedRoutes: ["agy-login"] }]);
    expect(text()).toContain(t("provpage.agy_apart"));
  });

  it("names neither the provider nor an agent when no agent may use it", async () => {
    await mount("anthropic", [OPENCODE]);
    expect(text()).toBe("");
  });

  it("lists the agents while the connections cannot be read, and claims no state", async () => {
    await mount("anthropic", [{ kind: "claude", routes: ["anthropic-api"] }], { error: { code: "http_502" } });
    expect(listed().map((b) => b.textContent)).toEqual(["Claude Code"]);
    expect(state()).toBeUndefined();
    expect(host.querySelector(".p-card")).toBeNull();
    expect(text()).toContain(t("cred.checking"));
  });
});
