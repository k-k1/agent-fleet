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
const { recordUsageReading, useUsageReadings } = await import("../../../app/wsbar/usageReadings.ts");
const { agoText } = await import("../../../app/wsbar/usageCommon.tsx");
const { useTenantStore } = await import("../../../core/store/tenant.ts");
const { apiJSON } = await import("../../../core/api/client.ts");
const { MODELS_RETRY_MS } = await import("../../../lib/agentModels.ts");
// The model lists' retries outlive the page that asked, and would count as the next test's requests.
MODELS_RETRY_MS.length = 0;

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
const nameOf = (li: Element) => li.firstChild?.textContent;
const runsOn = (kind: string) => [...page("agents").querySelectorAll(`tr[data-agent="${kind}"] [data-usable] li`)].map(nameOf);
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
  // Another member: forgets the last logins seen too, or the next test's would count as a change.
  useTenantStore.setState((s) => ({ identityRev: s.identityRev + 1 }));
  useUsageReadings.setState({ tenant: "", byKind: {} });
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
    expect(runsOn("claude")).toEqual([t("cred.card_anthropic_key")]);
  });

  it("does not call a login ready before the connections are in", async () => {
    conns = { error: { code: "http_502" } };
    await mount();
    expect(rows("claude").map((r) => r[1] ?? "")).toEqual(["", t("agentpage.state_none")]);
    // Codex has no usable route: its login may have expired as well as never been there.
    expect(rows("codex").map((r) => r[1] ?? "")).toEqual(["", t("agentpage.state_none")]);
    expect(page("claude").querySelector(".agent-page-name .agent-state")?.textContent ?? "").toBe("");
    expect(runsOn("claude")).toEqual([]);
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

  const map = () => page("agents").querySelector<HTMLElement>('[data-testid="agent-map"]');
  const side = (of: "agent" | "provider") => [...map()!.querySelectorAll<HTMLElement>(`[data-map-${of}]`)].map((b) => b.dataset[of === "agent" ? "mapAgent" : "mapProvider"]);
  const lines = (): Record<string, string[]> =>
    Object.fromEntries([...map()!.querySelectorAll<SVGPathElement>("[data-link]")].map((p) => [p.dataset.link!, [...p.classList].filter((c) => /--(own|idle|unknown)$/.test(c)).map((c) => c.split("--")[1])]));
  const legend = () => [...map()!.querySelectorAll(".agent-map-key li")].map((li) => li.textContent!.trim());
  const show = (key: "agentpage.map_shared" | "agentpage.map_all") => act(() => button(map()!, t(key)).click());
  const SHARED = [
    { ...CLAUDE, usableRoutes: ["anthropic-subscription", "anthropic-api"] },
    CODEX,
    { kind: "opencode", routes: ["opencode-zen", "openai-api", "anthropic-api"], usableRoutes: ["anthropic-api"] },
    { kind: "copilot", fixedRoutes: ["copilot-login"], usableRoutes: ["copilot-login"] },
  ];

  it("draws the providers several agents can use first, and all of them on request", async () => {
    kinds = catalogOf(SHARED);
    conns = { claude: { connected: true }, codex: {}, opencode: {}, copilot: { connected: true } };
    await mount();
    expect(side("agent")).toEqual(["codex", "opencode", "claude"]);
    expect(side("provider")).toEqual(["openai-api", "anthropic-api"]);
    // Codex keeps its own copy of the key, and neither can use one now.
    expect(lines()).toEqual({
      "codex openai-api": ["own", "idle"],
      "opencode openai-api": ["idle"],
      "opencode anthropic-api": [],
      "claude anthropic-api": [],
    });
    expect(legend()).toEqual([t("agentpage.payer_metered"), t("agentpage.own"), t("agentpage.map_idle")]);
    show("agentpage.map_all");
    expect(button(map()!, t("agentpage.map_all")).getAttribute("aria-pressed")).toBe("true");
    expect(side("provider")).toEqual(expect.arrayContaining(["chatgpt-subscription", "opencode-zen", "anthropic-subscription", "copilot-login"]));
    expect(lines()).toMatchObject({ "claude anthropic-subscription": ["own"], "copilot copilot-login": [] });
  });

  it("opens the agent from a name on the left, the shared provider or the sign-in's agent from one on the right", async () => {
    kinds = catalogOf(SHARED);
    conns = { claude: { connected: true }, codex: {}, opencode: {}, copilot: {} };
    await mount();
    show("agentpage.map_all");
    const opened = (sel: string) => {
      act(() => map()!.querySelector<HTMLButtonElement>(sel)!.click());
      return useSettingsUI.getState().settingsSection;
    };
    expect(opened('[data-map-agent="opencode"]')).toBe("opencode");
    expect(opened('[data-map-provider="openai-api"]')).toBe("openai");
    expect(opened('[data-map-provider="anthropic-subscription"]')).toBe("claude");
  });

  it("leads to Codex from an OpenAI key only Codex may use, and offers no choice with nothing shared", async () => {
    kinds = catalogOf([CODEX]);
    conns = { codex: {} };
    await mount();
    expect(map()!.querySelector(".choice-seg")).toBeNull();
    expect(side("provider")).toEqual(["chatgpt-subscription", "openai-api"]);
    act(() => map()!.querySelector<HTMLButtonElement>('[data-map-provider="openai-api"]')!.click());
    expect(useSettingsUI.getState().settingsSection).toBe("codex");
  });

  it("names nothing the catalogue leaves out, in the diagram or in the table", async () => {
    await mount();
    expect(side("agent")).toEqual(["codex", "claude"]);
    expect(page("agents").textContent).not.toMatch(/Bedrock|Gemini|Cursor|OpenCode/i);
  });

  it("says in the table all that the diagram shows by colour and line", async () => {
    kinds = catalogOf(SHARED);
    conns = { claude: { connected: true }, codex: { connected: true, expired: true }, opencode: {}, copilot: { connected: true } };
    await mount();
    show("agentpage.map_all");
    const drawn = lines();
    const rowsOf = (kind: string) => [...page("agents").querySelectorAll(`tr[data-agent="${kind}"] .agent-runs-on li`)];
    const told = ["claude", "codex", "opencode", "copilot"].flatMap((k) => rowsOf(k).map((li) => [k, li] as const));
    expect(told).toHaveLength(Object.keys(drawn).length);
    for (const [link, marks] of Object.entries(drawn)) {
      const [kind, route] = link.split(" ");
      const name = map()!.querySelector(`[data-map-provider="${route}"]`)!.textContent;
      const li = rowsOf(kind).find((x) => nameOf(x) === name)!;
      expect(li.textContent!.includes(t("agentpage.own")), link).toBe(marks.includes("own"));
      expect(!!li.closest("details"), link).toBe(marks.includes("idle"));
    }
    expect(page("agents").querySelector('tr[data-agent="codex"] [data-col="runs-on"]')!.textContent).toContain(t("agentpage.runs_on_none"));
  });

  it("puts an expired login first, with the way to sign in again", async () => {
    conns = { claude: { connected: true }, codex: { connected: true, expired: true } };
    await mount();
    const needs = [...page("agents").querySelectorAll<HTMLElement>("[data-attention]")];
    expect(needs.map((li) => li.dataset.attention)).toEqual(["codex"]);
    act(() => needs[0].querySelector("button")!.click());
    expect(useSettingsUI.getState().settingsSection).toBe("codex");
  });

  it("does not draw a login as unusable while the connections cannot be read", async () => {
    conns = { error: { code: "http_502" } };
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"], shouldAdvanceTime: true });
    try {
      await mount();
      // Nothing is drawn while the answer may still come.
      expect(map()).toBeNull();
      await act(() => vi.advanceTimersByTimeAsync(3000));
    } finally {
      vi.useRealTimers();
    }
    expect(lines()).toMatchObject({ "claude anthropic-subscription": ["own", "unknown"], "claude anthropic-api": ["idle"] });
    expect(legend()).toContain(t("agentpage.state_unknown"));
    expect(page("agents").querySelector('tr[data-agent="claude"] [data-col="runs-on"]')!.textContent).not.toContain(t("agentpage.runs_on_none"));
  });

  it("lights the lines of the name pointed at or focused", async () => {
    await mount();
    const dim = () => [...map()!.querySelectorAll<SVGPathElement>(".agent-map-line--dim")].map((p) => p.dataset.link!.split(" ")[0]);
    act(() => map()!.querySelector<HTMLButtonElement>('[data-map-agent="claude"]')!.focus());
    expect(new Set(dim())).toEqual(new Set(["codex"]));
    act(() => (document.activeElement as HTMLElement).blur());
    expect(dim()).toEqual([]);
  });

  describe("what is left", () => {
    const left = (kind: string) => page("agents").querySelector(`tr[data-agent="${kind}"] [data-col="left"]`)!.textContent;
    const soon = () => new Date(Date.now() + 3600_000).toISOString();
    // Read once the connections are known: a reading from before them has to name its account to stay.
    const read = (r: object) => act(() => recordUsageReading(useTenantStore.getState().tenant, "claude", r));

    it("is the limit that runs out first, and nothing for an agent without a reading", async () => {
      await mount();
      read({ ok: true, authed: true, fiveHour: { pct: 38, resetsAt: soon() }, sevenDay: { pct: 91, resetsAt: soon() } });
      expect(left("claude")).toContain(t("agentpage.left", { label: t("wsbar.usage.claude.week"), pct: 9 }));
      expect(left("codex")).toBe("—");
    });

    it("says when the figure was read, and keeps that up while no newer one comes", async () => {
      vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
      try {
        const units = [{ unit: "7d", usedPct: 40, observedAt: new Date(Date.now() - 7200_000).toISOString() }];
        await mount();
        read({ ok: true, authed: true, ageSec: 3, sevenDay: { pct: 40, resetsAt: new Date(Date.now() + 90 * 3600_000).toISOString() }, limits: { kinds: { claude: { units } } } });
        const figure = t("agentpage.left", { label: t("wsbar.usage.claude.week"), pct: 60 });
        expect(left("claude")).toBe(figure + t("wsbar.usage.fetched", { ago: agoText(7200) }));
        read({ ok: false, authed: true }); // a failed read replaces nothing
        act(() => void vi.advanceTimersByTime(3600_000));
        expect(left("claude")).toBe(figure + t("wsbar.usage.fetched", { ago: agoText(10800) }));
      } finally {
        vi.useRealTimers();
      }
    });

    it("dates the figure by its own window, not by the one read last", async () => {
      const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString();
      const units = [{ unit: "5h", usedPct: 20, observedAt: ago(0) }, { unit: "7d", usedPct: 80.4, observedAt: ago(90) }];
      const windows = { fiveHour: { pct: 20, resetsAt: soon() }, sevenDay: { pct: 80, resetsAt: soon() } };
      const figure = t("agentpage.left", { label: t("wsbar.usage.claude.week"), pct: 20 });
      await mount();
      read({ ok: true, authed: true, ageSec: 3, ...windows, limits: { kinds: { claude: { units } } } });
      expect(left("claude")).toBe(figure + t("wsbar.usage.fetched", { ago: agoText(5400) }));
      // The envelope holds another figure than the one shown, or there is none: no time is claimed.
      read({ ok: true, authed: true, ageSec: 3, ...windows, limits: { kinds: { claude: { units: [units[0], { ...units[1], usedPct: 85 }] } } } });
      expect(left("claude")).toBe(figure + t("agentpage.left_undated"));
      read({ ok: true, authed: true, ageSec: 3, ...windows });
      expect(left("claude")).toBe(figure + t("agentpage.left_undated"));
    });

    it("takes the age of the read where that is the time of the figure", async () => {
      kinds = catalogOf([{ kind: "copilot", fixedRoutes: ["copilot-login"], usableRoutes: ["copilot-login"] }]);
      conns = { copilot: { connected: true } };
      await mount();
      act(() => recordUsageReading(useTenantStore.getState().tenant, "copilot", { ok: true, authed: true, ageSec: 7200, quotas: [{ id: "premium_interactions", remainingPct: 41 }] }));
      expect(left("copilot")).toContain(t("wsbar.usage.fetched", { ago: agoText(7200) }));
    });

    // Claude Code's own age is the last redraw, which repeats figures it read hours before.
    it.each([undefined, 3])("says so when one window has no time of its own, with an age of %s for the reading", async (ageSec) => {
      await mount();
      read({ ok: true, authed: true, ageSec, sevenDay: { pct: 40, resetsAt: soon() } });
      expect(left("claude")).toBe(t("agentpage.left", { label: t("wsbar.usage.claude.week"), pct: 60 }) + t("agentpage.left_undated"));
    });

    it("leaves out a window whose figure is a guess", async () => {
      await mount();
      read({ ok: true, authed: true, fiveHour: { pct: 0, resetsAt: soon(), stale: true }, sevenDay: { pct: 40, resetsAt: soon() } });
      expect(left("claude")).toContain(t("agentpage.left", { label: t("wsbar.usage.claude.week"), pct: 60 }));
    });

    it("is not given when it was read for another account than the one signed in", async () => {
      conns = { claude: { connected: true, email: "a@example.com" }, codex: {} };
      await mount();
      read({ ok: true, authed: true, user: "A@example.com", fiveHour: { pct: 38, resetsAt: soon() } });
      expect(left("claude")).toContain("62");
      read({ ok: true, authed: true, user: "b@example.com", fiveHour: { pct: 38, resetsAt: soon() } });
      expect(left("claude")).toBe("—");
    });

    it("is not given for a window the Agent does not count to the present login", async () => {
      await mount();
      const windows = { fiveHour: { pct: 20, resetsAt: soon() }, sevenDay: { pct: 80, resetsAt: soon() } };
      const counted = (units: object[]) => read({ ok: true, authed: true, ...windows, limits: { kinds: { claude: { epoch: "b", units } } } });
      counted([]);
      expect(left("claude")).toBe("—");
      counted([{ unit: "5h", usedPct: 20, observedAt: new Date().toISOString() }]);
      expect(left("claude")).toContain(t("agentpage.left", { label: t("wsbar.usage.claude.five"), pct: 80 }));
    });

    it("compares GitHub Copilot's account with the GitHub connection's", async () => {
      kinds = catalogOf([{ kind: "copilot", fixedRoutes: ["copilot-login"], usableRoutes: ["copilot-login"] }]);
      conns = { copilot: { connected: true }, github: { connected: true, username: "octo-a" } };
      const quotas = [{ id: "premium_interactions", remainingPct: 41 }];
      const readAs = (user: string) => recordUsageReading(useTenantStore.getState().tenant, "copilot", { ok: true, authed: true, ageSec: 5, user, quotas });
      await mount();
      act(() => readAs("octo-a"));
      expect(left("copilot")).toContain("41");
      act(() => readAs("octo-b"));
      expect(left("copilot")).toBe("—");
    });

    it("is not given for a login that has expired", async () => {
      conns = { claude: { connected: true, expired: true }, codex: {} };
      await mount();
      read({ ok: true, authed: true, fiveHour: { pct: 38, resetsAt: soon() } });
      expect(left("claude")).toBe("—");
    });
  });
});
