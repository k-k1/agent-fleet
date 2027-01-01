// The page of one agent and the connection status (ADR 0162 decisions 4 and 6). An agent is drawn only
// as far as the live catalogue (GET /agents/kinds) lists it: nothing names one the policy forbids or a
// provider it leaves out (ADR 0138 D10a), and one the member switched off keeps its switch.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

// The implementation is what mockReset goes back to: a retry of the connections can fire after its test.
const api = vi.fn((_path: string): Promise<unknown> => Promise.resolve({}));
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: (path: string) => api(path),
  apiJSON: vi.fn(async () => ({})),
}));
const toast = vi.fn();
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => () => Promise.resolve(true) }));
vi.mock("../../../lib/settings.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../lib/settings.ts")>()),
  waitPrefsSaved: () => Promise.resolve(true),
}));
let wsState = "running";
vi.mock("../../../core/store/workspace.ts", () => ({
  useWorkspaceStore: (sel: (s: { state: string; start: () => void }) => unknown) => sel({ state: wsState, start: () => {} }),
  wsStartBusy: () => false,
}));

const { AllAgentPages } = await import("../../../test/agentPages.tsx");
const { useSettingsUI } = await import("../store.ts");
const { resetConnectionsCache } = await import("../parts/useConnections.ts");
const { getSettings, setSettings, settingsDefaults } = await import("../../../lib/settings.ts");
const { t } = await import("../../../lib/i18n/index.ts");
const { apiJSON } = await import("../../../core/api/client.ts");

type Kind = Record<string, unknown> & { kind: string };
const catalogOf = (kinds: Kind[], access: Record<string, unknown> = {}) => ({ kinds, access: { policyConfirmed: true, ...access } });
const CLAUDE = { kind: "claude", routes: ["anthropic-subscription", "anthropic-api"], usableRoutes: ["anthropic-subscription"] };
const CODEX = { kind: "codex", fixedRoutes: ["chatgpt-subscription", "openai-api"], usableRoutes: [] };

let kinds: unknown;
let conns: unknown;
let root: Root | null = null;
let host: HTMLDivElement | null = null;
const settle = () => act(async () => { await new Promise((r) => setTimeout(r, 0)); });
async function mount() {
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await act(async () => root!.render(<AllAgentPages />));
  await settle();
}
const page = (key: string) => host!.querySelector<HTMLElement>(`[data-page="${key}"]`)!;
const shown = () => [...host!.querySelectorAll<HTMLElement>("[data-agent-page]")].map((e) => e.dataset.agentPage);
const headings = (key: string) => [...page(key).querySelectorAll(".agent-page > .ds-group > .ds-title")].map((h) => h.textContent);
const rows = (key: string) =>
  [...page(key).querySelectorAll<HTMLElement>(".agent-providers li")].map((li) => [li.dataset.providerRoute, li.querySelector(".agent-state")?.textContent, li.querySelector("button")?.textContent]);
const overview = () => [...page("agents").querySelectorAll<HTMLElement>("tbody tr")].map((tr) => [tr.dataset.agent, tr.querySelector(".agent-state")?.textContent]);
const button = (el: ParentNode, text: string) => [...el.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === text)!;

beforeEach(() => {
  wsState = "running";
  kinds = catalogOf([CLAUDE, CODEX]);
  conns = { claude: { connected: true }, codex: { connected: false } };
  resetConnectionsCache();
  api.mockImplementation((path: string) => Promise.resolve(path === "api/agents/kinds" ? kinds : path === "api/connections" ? conns : {}));
});
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = host = null;
  api.mockReset();
  toast.mockReset();
  useSettingsUI.setState({ settingsTarget: null, settingsSection: "display" });
  setSettings(settingsDefaults());
  resetConnectionsCache();
});

describe("an agent's page", () => {
  it("holds its switch, its sign-in, its providers and its behaviour", async () => {
    await mount();
    expect(shown()).toEqual(["claude", "codex"]);
    expect(page("claude").querySelector('[data-settings-item="agents.claude.enabled"]')).not.toBeNull();
    expect(headings("claude")).toEqual([t("agentpage.sign_in"), t("agentpage.providers"), t("agents.behavior")]);
    expect(page("claude").querySelector(".agent-behavior .ps-row")?.getAttribute("data-settings-item")).toBe("agents.claude.route");
  });

  it("is empty for an agent the catalogue leaves out, and names it nowhere", async () => {
    await mount();
    expect(page("kiro").querySelector(".agent-switch, .p-card, .ds-group")).toBeNull();
    expect(overview().map(([k]) => k)).toEqual(["claude", "codex"]);
  });

  it("lists the providers with their state, and leads to the page of a shared one", async () => {
    await mount();
    expect(rows("claude")).toEqual([
      ["anthropic-subscription", t("agentpage.state_usable"), undefined],
      ["anthropic-api", t("agentpage.state_none"), t("agentpage.open", { name: t("cred.card_anthropic_key") })],
    ]);
    const asked = vi.spyOn(useSettingsUI.getState(), "openSettings");
    act(() => button(page("claude").querySelector(".agent-providers")!, t("agentpage.open", { name: t("cred.card_anthropic_key") })).click());
    expect(asked).toHaveBeenCalledWith("anthropic");
    asked.mockRestore();
  });

  it("lists a single provider too, with who is paid and its state", async () => {
    kinds = catalogOf([{ kind: "copilot", fixedRoutes: ["copilot-login"], usableRoutes: ["copilot-login"] }]);
    conns = { copilot: { connected: true } };
    await mount();
    expect(headings("copilot").slice(0, 2)).toEqual([t("agentpage.sign_in"), t("agentpage.providers")]);
    expect(rows("copilot")).toEqual([["copilot-login", t("agentpage.state_usable"), undefined]]);
    expect(page("copilot").querySelector(".agent-payer")?.textContent).toBe(t("agentpage.payer_subscription"));
  });

  it("does not lead from Codex's own copy of an OpenAI key to the shared key", async () => {
    kinds = catalogOf([CODEX, { kind: "opencode", fixedRoutes: ["openai-api", "opencode-zen"], usableRoutes: [] }]);
    conns = { codex: {}, opencode: {} };
    await mount();
    expect(rows("codex").map(([r, , open]) => [r, open])).toEqual([["chatgpt-subscription", undefined], ["openai-api", undefined]]);
    expect(rows("opencode").find(([r]) => r === "openai-api")?.[2]).toBe(t("agentpage.open", { name: t("cred.card_openai_key") }));
  });

  it("asks for attention to an expired login the Agent still counts as usable", async () => {
    kinds = catalogOf([{ ...CLAUDE, usableRoutes: ["anthropic-subscription", "anthropic-api"] }]);
    conns = { claude: { connected: true, expired: true } };
    await mount();
    expect(rows("claude").map((r) => r.slice(0, 2))).toEqual([
      ["anthropic-subscription", t("agentpage.state_attention")],
      ["anthropic-api", t("agentpage.state_usable")],
    ]);
    expect(overview()).toEqual([["claude", t("agentpage.state_attention")]]);
    const runsOn = page("agents").querySelector('tr[data-agent="claude"] td:last-child')!.textContent;
    expect(runsOn).toBe(t("cred.route.anthropic-api"));
  });

  it("does not call a login ready before the connections are in", async () => {
    conns = { error: { code: "http_502" } };
    await mount();
    expect(rows("claude").map((r) => r[1] ?? "")).toEqual(["", t("agentpage.state_none")]);
    // Codex has no usable route: its login may have expired as well as never been there.
    expect(rows("codex").map((r) => r[1] ?? "")).toEqual(["", t("agentpage.state_none")]);
    expect(page("claude").querySelector(".agent-page-name .agent-state")?.textContent ?? "").toBe("");
    expect(page("agents").querySelector('tr[data-agent="claude"] td:last-child')!.textContent).toBe("");
  });

  it("takes the Agent's word for Pi's login, which the connections do not hold", async () => {
    kinds = catalogOf([{ kind: "pi", routes: ["chatgpt-subscription"], usableRoutes: ["chatgpt-subscription"] }]);
    conns = { error: { code: "http_502" } };
    await mount();
    expect(rows("pi").map((r) => r[1])).toEqual([t("agentpage.state_usable")]);
    expect(overview()).toEqual([["pi", t("agentpage.state_usable")]]);
  });

  it("gives no state of a provider the Agent could not tell in time", async () => {
    kinds = catalogOf([{ ...CLAUDE, usableRoutes: undefined }]);
    await mount();
    expect(rows("claude").map(([, state]) => state)).toEqual([undefined, undefined]);
  });

  it("says a budget is used up instead of that nothing is connected", async () => {
    const spent = { route: "bedrock-deployment", models: [], remainingMicro: 0, reset: "2027-01-01T00:00:00Z", exhausted: true };
    kinds = catalogOf([{ kind: "claude", usableRoutes: [], providedRoutes: [spent] }]);
    conns = {};
    await mount();
    expect(rows("claude")).toEqual([["bedrock-deployment", t("agentpage.state_used_up"), undefined]]);
    expect(page("claude").querySelector(".launch-used-up-kind")?.textContent).toContain("Claude Code");
    expect(overview()).toEqual([["claude", t("agentpage.state_used_up")]]);
  });

  it("says that Cursor and Grok Build sign in separately, only while both may be used", async () => {
    const [cursor, grok] = ["cursor", "grok"].map((kind) => ({ kind, fixedRoutes: ["cursor-login"], usableRoutes: [] }));
    kinds = catalogOf([cursor, grok]);
    conns = { cursor: {}, grok: {} };
    await mount();
    expect(page("cursor").textContent).toContain(t("agentpage.same_account", { other: "Grok Build" }));
    expect(page("grok").textContent).toContain(t("agentpage.same_account", { other: "Cursor" }));
    kinds = catalogOf([cursor]);
    act(() => root!.unmount());
    host!.remove();
    await mount();
    expect(page("cursor").textContent).not.toContain("Grok");
  });

  it("switches the agent off and on through agentEnabled, and keeps the page for the switch", async () => {
    await mount();
    kinds = catalogOf([CLAUDE], { offByOwnSettings: ["codex"], someOffByOwnSettings: true });
    await act(async () => button(page("codex").querySelector(".agent-switch")!, t("common.off")).click());
    await settle();
    expect(getSettings().agentEnabled).toEqual({ codex: false });
    expect(shown()).toEqual(["claude"]);
    expect(page("codex").querySelector(".ds-group")).toBeNull();
    expect(overview()).toEqual([["claude", t("agentpage.state_usable")], ["codex", t("common.off")]]);

    kinds = catalogOf([CLAUDE, CODEX]);
    await act(async () => button(page("codex").querySelector(".agent-switch")!, t("common.on")).click());
    await settle();
    expect(getSettings().agentEnabled).toEqual({});
    expect(shown()).toEqual(["claude", "codex"]);
  });

  it("turns llama.cpp off by its own preference", async () => {
    kinds = catalogOf([{ kind: "lcpp", fixedRoutes: ["member-llamacpp"], usableRoutes: [] }]);
    conns = { lcpp: { connected: false } };
    setSettings({ lcppEnabled: true });
    await mount();
    await act(async () => button(page("lcpp").querySelector(".agent-switch")!, t("agents.lcpp_enabled_off")).click());
    expect(getSettings()).toMatchObject({ lcppEnabled: false, agentEnabled: {} });
  });

  it("shows Pi only while the catalogue offers it a route", async () => {
    kinds = catalogOf([{ kind: "pi", routes: ["gemini-api"], usableRoutes: ["gemini-api"] }]);
    conns = {};
    await mount();
    const select = page("pi").querySelector<HTMLSelectElement>("select.ds-select")!;
    expect([...select.options].map((o) => o.value)).toEqual(["", "gemini-api|"]);
    kinds = catalogOf([{ kind: "pi" }]);
    act(() => root!.unmount());
    host!.remove();
    await mount();
    expect(shown()).toEqual([]);
  });

  it("reads and saves the settings its own CLI keeps, and says when a change was not saved", async () => {
    api.mockImplementation((path: string) =>
      Promise.resolve(
        path === "api/agents/kinds" ? kinds : path === "api/connections" ? conns : path === "api/codex/settings" ? { rate_limit_model_nudge: true } : {},
      ),
    );
    kinds = catalogOf([CODEX]);
    await mount();
    expect(api.mock.calls.map(([p]) => p)).not.toContain("api/claude/settings");
    const row = () => page("codex").querySelector('[data-settings-item="agents.codex.model-nudge"]')!;
    vi.mocked(apiJSON).mockResolvedValueOnce({ error: { code: "http_502" } });
    await act(async () => button(row(), t("common.off")).click());
    expect(toast).toHaveBeenCalledTimes(1);
    expect(row().querySelector(".seg-btn--active")?.textContent).toBe(t("common.on"));
  });

  it("names no agent while the catalogue cannot be read, or does not prove it is filtered", async () => {
    for (const answer of [{ error: { code: "http_502" } }, { kinds: [CLAUDE, CODEX] }]) {
      kinds = answer;
      await mount();
      expect(shown()).toEqual([]);
      expect(host!.querySelector(".p-card, .agent-switch, .agent-overview")).toBeNull();
      expect(button(page("agents"), t("conn.retry"))).toBeTruthy();
      act(() => root!.unmount());
      host!.remove();
    }
    await mount();
  });

  it("asks for nothing while the workspace is stopped, and offers to start it", async () => {
    wsState = "stopped";
    await mount();
    expect(shown()).toEqual([]);
    expect(api).not.toHaveBeenCalled();
    expect(button(page("claude"), t("ops.start_ws"))).toBeTruthy();
  });

  it("scrolls to the behaviour a link to the former Agents page asked for", async () => {
    const scrolled: (string | undefined)[] = [];
    Element.prototype.scrollIntoView = function (this: HTMLElement) {
      scrolled.push(this.dataset.settingsTarget);
    };
    kinds = catalogOf([CODEX]);
    useSettingsUI.getState().openSettings("agents", { target: "codex" });
    expect(useSettingsUI.getState().settingsSection).toBe("codex");
    await mount();
    expect(scrolled).toEqual(["behavior"]);
  });
});

describe("the connection status", () => {
  it("opens an agent's page from its name", async () => {
    await mount();
    act(() => button(page("agents"), "Codex").click());
    expect(useSettingsUI.getState().settingsSection).toBe("codex");
  });

  it("says in words what each agent can do now", async () => {
    conns = { claude: { connected: true, expired: true }, codex: { connected: false } };
    await mount();
    expect(overview()).toEqual([["claude", t("agentpage.state_attention")], ["codex", t("agentpage.state_none")]]);
  });

  it("offers the reset for switched-off agents, also from an Agent that does not name them", async () => {
    setSettings({ agentEnabled: { codex: false } });
    kinds = catalogOf([CLAUDE], { someOffByOwnSettings: true });
    await mount();
    expect(overview().map(([k]) => k)).toEqual(["claude"]);
    kinds = catalogOf([CLAUDE, CODEX]);
    await act(async () => button(page("agents"), t("cred.own_settings_reset")).click());
    await settle();
    expect(getSettings().agentEnabled).toEqual({});
    expect(overview().map(([k]) => k)).toEqual(["claude", "codex"]);
  });
});
