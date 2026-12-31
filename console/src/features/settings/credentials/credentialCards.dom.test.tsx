// The credential cards of Settings > Agents: each agent's sign-in is on its page and what several can
// use on the page of its provider (ADR 0162 decisions 4 and 5). A card is drawn only for an entry GET
// /connections sent: a kind the policy forbids, or the member switched off, has none (ADR 0138 D10a).
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
const { apiJSON } = vi.hoisted(() => ({ apiJSON: vi.fn() }));
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: (...args: unknown[]) => api(...args),
  apiJSON,
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => () => Promise.resolve(true) }));
vi.mock("../../../lib/settings.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../lib/settings.ts")>()),
  waitPrefsSaved: () => Promise.resolve(true),
}));
vi.mock("../../../core/store/workspace.ts", () => ({
  useWorkspaceStore: (sel: (s: { state: string; start: () => void }) => unknown) => sel({ state: "running", start: () => {} }),
  wsStartBusy: () => false,
}));

const { AllAgentPages } = await import("../../../test/agentPages.tsx");
const { CARD_ROUTES } = await import("./cardTables.ts");
const { resetConnectionsCache } = await import("../parts/useConnections.ts");
const { CATALOG_REFRESH_MS } = await import("./memberCatalog.ts");
const { t } = await import("../../../lib/i18n/index.ts");

let root: Root | null = null;
let host: HTMLDivElement | null = null;

const ALL_KINDS = ["claude", "codex", "opencode", "agy", "copilot", "cursor", "kiro", "muse", "lcpp"];
/** The live catalogue: the kinds the policy allows and the member has not switched off. */
const catalogOf = (kinds: (string | Record<string, unknown>)[], access: Record<string, unknown> = {}) => ({
  // A bare name is a kind with every route its card stores a credential for allowed.
  kinds: kinds.map((k) => (typeof k === "string" ? { kind: k, fixedRoutes: CARD_ROUTES[k] } : k)),
  access: { policyConfirmed: true, ...access },
});
let kindsAnswer: unknown = catalogOf(ALL_KINDS);
function answer(conns: Record<string, unknown>, kinds: unknown = kindsAnswer) {
  kindsAnswer = kinds;
  api.mockImplementation((path: string) =>
    Promise.resolve(path === "api/connections" ? conns : path === "api/agents/kinds" ? kindsAnswer : {}),
  );
}
async function mount() {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<AllAgentPages />);
  });
  await act(async () => {
    await new Promise((r) => setTimeout(r, 0));
  });
}
// The harness cards (a GET /connections entry each); the provider-key and read-only cards are
// checked on their own (allCards).
const allCards = () => Array.from(host!.querySelectorAll<HTMLElement>(".p-card")).map((c) => c.dataset.settingsTarget);
const cards = () => allCards().filter((id) => ALL_KINDS.includes(id ?? ""));
const cardsOn = (page: string) =>
  Array.from(host!.querySelectorAll<HTMLElement>(`[data-page="${page}"] .p-card`)).map((c) => c.dataset.settingsTarget);
/** The agents a shared provider's page lists. */
const agentsOf = (id: string) => Array.from(host!.querySelectorAll(`[data-page="${id}"] .provider-agents li`)).map((li) => li.textContent);

beforeEach(() => {
  resetConnectionsCache();
  apiJSON.mockResolvedValue({});
  kindsAnswer = catalogOf(ALL_KINDS);
});
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  api.mockReset();
  apiJSON.mockReset();
  resetConnectionsCache();
});

describe("the pages of the agents and the shared providers", () => {
  it("draws each agent's sign-in on its page, and what several can use on its provider's", async () => {
    answer(Object.fromEntries(ALL_KINDS.map((k) => [k, { connected: false }])));
    await mount();
    for (const k of ALL_KINDS.filter((x) => x !== "opencode")) expect(cardsOn(k)).toEqual([k]);
    expect(cardsOn("opencode")).toEqual(["opencode", "provider-keys"]);
    for (const id of ["anthropic", "openai", "google"]) expect(cardsOn(id)).toEqual([id]);
    // No agent may run on Bedrock or the engine here.
    for (const id of ["amazon-bedrock", "af-engine", "agents"]) expect(cardsOn(id)).toEqual([]);
  });

  it("draws no card for a kind the Agent sent no entry for", async () => {
    // The policy forbids claude (and the member switched agy off): neither has an entry.
    answer({ codex: { connected: true }, opencode: {}, lcpp: { connected: false }, github: { connected: true } });
    await mount();
    expect(cards()).toEqual(["codex", "opencode", "lcpp"]);
    // opencode takes every provider key, so their cards stay; Claude's sign-in does not.
    for (const id of ["anthropic", "openai", "google"]) expect(cardsOn(id)).toEqual([id]);
    expect(allCards()).not.toContain("claude");
  });

  it.each([
    "manual", "clipboard", "wrong flow", "unrelated clipboard", "clipboard denied",
    "invalid escape", "raw semicolon", "over byte limit", "Agent rejects callback",
  ])(
    "completes Pi sign-in from the browser redirect (%s)",
    async (inputMethod) => {
      let connected = false;
      const signIn = "https://auth.openai.com/api/accounts/authorize?state=fixture-state";
      const redirect = "http://127.0.0.1:1455/auth/callback?code=fixture-code&state=fixture-state&client_id=fixture-client";
      const readText = vi.fn(async () => {
        if (inputMethod === "clipboard denied") throw new Error("clipboard unavailable");
        if (inputMethod === "unrelated clipboard") return "some other text";
        if (inputMethod === "invalid escape") return redirect + "&extra=%XY";
        if (inputMethod === "raw semicolon") return redirect + "&extra=a;b";
        if (inputMethod === "over byte limit") return redirect + "&extra=" + "é".repeat(4200);
        return inputMethod === "wrong flow" ? redirect.replace("fixture-state", "another-state") : redirect;
      });
      const clipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard");
      Object.defineProperty(navigator, "clipboard", {
        configurable: true,
        value: inputMethod === "manual" ? undefined : { readText },
      });
      try {
        api.mockImplementation((path: string) => Promise.resolve({
          "api/connections": {},
          "api/agents/kinds": catalogOf([{ kind: "pi", routes: ["chatgpt-subscription"] }]),
          "api/connections/pi": { supported: true, connected },
          "api/connections/pi/start": { url: signIn, flow_id: "fixture-flow" },
        }[path] ?? {}));
        apiJSON.mockImplementation(async () => {
          connected = true;
          return { connected };
        });
        if (inputMethod === "Agent rejects callback") {
          apiJSON.mockResolvedValueOnce({ error: { code: "bad_callback" } });
        }
        await mount();

        const card = host!.querySelector("[data-settings-target=pi]")!;
        expect(card).toBeTruthy();
        const click = async (key: Parameters<typeof t>[0]) => {
          const button = Array.from(card.querySelectorAll("button")).find((b) => b.textContent === t(key));
          expect(button).toBeTruthy();
          await act(async () => button!.click());
        };
        await click("conn.connect");
        expect(card.querySelector("a")?.href).toBe(signIn);
        const field = card.querySelector("input")!;
        expect(field.type).toBe("password");
        expect(readText).not.toHaveBeenCalled();

        if (inputMethod === "manual") {
          expect(card.textContent).not.toContain(t("conn.pi_chatgpt_clipboard_complete"));
        } else {
          await click("conn.pi_chatgpt_clipboard_complete");
          expect(readText).toHaveBeenCalledTimes(1);
        }
        if (inputMethod !== "clipboard") {
          expect(apiJSON).toHaveBeenCalledTimes(inputMethod === "Agent rejects callback" ? 1 : 0);
          expect(field.value).toBe("");
          if (inputMethod !== "manual") expect(document.activeElement).toBe(field);
          await act(async () => {
            Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, redirect);
            field.dispatchEvent(new Event("input", { bubbles: true }));
          });
          await click("agents.complete");
        }
        expect(apiJSON).toHaveBeenCalledTimes(inputMethod === "Agent rejects callback" ? 2 : 1);
        expect(apiJSON).toHaveBeenLastCalledWith("api/connections/pi/complete", "POST", { flow_id: "fixture-flow", code: redirect });
        expect(card.querySelector("input")).toBeNull();
        expect(card.textContent).toContain(t("conn.connected"));
      } finally {
        if (clipboard) Object.defineProperty(navigator, "clipboard", clipboard);
        else Reflect.deleteProperty(navigator, "clipboard");
      }
    },
  );

  it.each([
    ["the tenant bans the sign-in route", catalogOf([{ kind: "pi", routes: ["gemini-api"] }], { restricted: true })],
    ["the member turns Pi off", catalogOf([], { someOffByOwnSettings: true })],
  ])("clears Pi sign-in status when %s", async (_reason, blocked) => {
    vi.useFakeTimers();
    try {
      const allowed = catalogOf([{ kind: "pi", routes: ["chatgpt-subscription", "gemini-api"] }]);
      kindsAnswer = allowed;
      const status = vi.fn(() => ({ supported: true, connected: true }));
      api.mockImplementation(async (path: string) => {
        if (path === "api/agents/kinds") return kindsAnswer;
        if (path === "api/connections/pi") return status();
        return {};
      });
      host = document.createElement("div");
      document.body.appendChild(host);
      root = createRoot(host);
      await act(async () => root!.render(<AllAgentPages />));
      expect(allCards()).toContain("pi");
      expect(status).toHaveBeenCalledTimes(1);

      kindsAnswer = blocked;
      await act(async () => { await vi.advanceTimersByTimeAsync(CATALOG_REFRESH_MS); });
      expect(allCards()).not.toContain("pi");
      expect(status).toHaveBeenCalledTimes(1);

      kindsAnswer = allowed;
      status.mockReturnValue({ supported: false, connected: false });
      await act(async () => { await vi.advanceTimersByTimeAsync(CATALOG_REFRESH_MS); });
      expect(status).toHaveBeenCalledTimes(2);
      expect(allCards()).not.toContain("pi");
    } finally {
      vi.useRealTimers();
    }
  });

  it("never draws a card for the GitHub connection itself", async () => {
    answer({ github: { connected: true }, copilot: { connected: true } });
    await mount();
    expect(cards()).toEqual(["copilot"]);
  });

  // The catalogue applies every member switch, llama.cpp's own one too, which GET /connections
  // still reports.
  it("draws no card for a kind the catalogue leaves out, even when /connections names it", async () => {
    answer({ claude: {}, lcpp: { connected: true } }, catalogOf(["claude"], { someOffByOwnSettings: true }));
    await mount();
    expect(cards()).toEqual(["claude"]);
  });

  it("brings a switched-off kind's card back after Reset my settings has been saved", async () => {
    const { getSettings, setSettings } = await import("../../../lib/settings.ts");
    setSettings({ lcppEnabled: false, agentEnabled: { codex: false } });
    answer({ claude: {}, codex: {}, lcpp: { connected: true } }, catalogOf(["claude"], { someOffByOwnSettings: true }));
    await mount();
    expect(cards()).toEqual(["claude"]);
    // The Agent reads the saved switches: its next answers include both kinds again.
    answer({ claude: {}, codex: {}, lcpp: { connected: true } }, catalogOf(["claude", "codex", "lcpp"]));
    const reset = Array.from(host!.querySelectorAll<HTMLButtonElement>("button")).find(
      (b) => b.textContent === t("cred.own_settings_reset"),
    )!;
    await act(async () => reset.click());
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(getSettings().lcppEnabled).toBe(true);
    expect(getSettings().agentEnabled).toEqual({});
    expect(cards()).toEqual(["claude", "codex", "lcpp"]);
    expect(host!.textContent).not.toContain(t("cred.own_settings_line"));
  });

  it("draws no card while the catalogue is unavailable", async () => {
    answer({ claude: {}, codex: {} }, { error: { code: "http_502" } });
    await mount();
    expect(cards()).toEqual([]);
  });

  // The shared /connections snapshot outlives the page: one taken before a policy tightened must
  // not be shown again when the fresh fetch cannot be read.
  it("does not show an earlier snapshot when this page's own fetch fails", async () => {
    vi.useFakeTimers();
    try {
      answer({ claude: {}, codex: {} });
      host = document.createElement("div");
      document.body.appendChild(host);
      root = createRoot(host);
      await act(async () => root!.render(<AllAgentPages />));
      await act(async () => { await vi.advanceTimersByTimeAsync(10); });
      expect(cards()).toEqual(["claude", "codex"]);
      act(() => root?.unmount());
      host?.remove();
      // Tightened since: the catalogue now leaves codex out, and /connections cannot be read.
      kindsAnswer = catalogOf(["claude"]);
      api.mockImplementation((path: string) =>
        Promise.resolve(path === "api/connections" ? { error: { code: "http_502" } } : path === "api/agents/kinds" ? kindsAnswer : {}),
      );
      host = document.createElement("div");
      document.body.appendChild(host);
      root = createRoot(host);
      await act(async () => root!.render(<AllAgentPages />));
      await act(async () => { await vi.advanceTimersByTimeAsync(10); });
      expect(cards()).toEqual([]); // the old snapshot is not drawn while the fetch is out
      for (let i = 0; i < 4; i++) await act(async () => { await vi.advanceTimersByTimeAsync(1300); });
      expect(cards()).toEqual([]);
      expect(host!.textContent).toContain("Retry");
    } finally {
      vi.useRealTimers();
    }
  });
});

// opencode's card offers only the choices, presets and sign-in on routes the policy allows (D10a).
describe("opencode card under a partial policy", () => {
  const presetLabels = () =>
    Array.from(host!.querySelectorAll<HTMLOptionElement>('[data-settings-target="opencode"] select option')).map((o) => o.textContent);
  const usageChoices = () =>
    Array.from(host!.querySelectorAll<HTMLElement>("[data-route]")).map((b) => b.dataset.route);

  it("offers only the Anthropic key, on its own card, when only anthropic-api is allowed", async () => {
    const { setSettings } = await import("../../../lib/settings.ts");
    setSettings({ opencodeCatalog: "own" });
    answer(
      { opencode: { envs: ["ANTHROPIC_API_KEY", "OPENAI_API_KEY"] }, provider_keys: { envs: ["ANTHROPIC_API_KEY", "OPENAI_API_KEY"] } },
      catalogOf([{ kind: "opencode", fixedRoutes: ["anthropic-api"] }]),
    );
    await mount();
    expect(usageChoices()).toEqual(["own"]);
    expect(allCards()).toEqual(["opencode", "anthropic"]);
    // A stored key whose route is forbidden is not listed.
    expect(host!.textContent).toContain("ANTHROPIC_API_KEY");
    expect(host!.textContent).not.toContain("OPENAI_API_KEY");
    // The opencode card offers no provider key any more.
    expect(presetLabels()).toEqual([]);
  });

  it("offers no account sign-in or Zen when only the Go subscription is allowed", async () => {
    const { setSettings } = await import("../../../lib/settings.ts");
    setSettings({ opencodeCatalog: "go" });
    answer({ opencode: { envs: [] } }, catalogOf([{ kind: "opencode", fixedRoutes: ["opencode-go"] }]));
    await mount();
    expect(usageChoices()).toEqual(["go"]);
    expect(host!.textContent).not.toContain(t("agents.oc_account_connect"));
    expect(presetLabels()).toEqual([t("agents.oc_preset_opencode")]);
  });

  it("offers everything under no restriction", async () => {
    const { setSettings } = await import("../../../lib/settings.ts");
    setSettings({ opencodeCatalog: "go" });
    answer(
      { opencode: { envs: [] } },
      catalogOf([{ kind: "opencode", fixedRoutes: ["anthropic-api", "custom-api", "gemini-api", "openai-api", "openrouter-api", "opencode-account", "opencode-go", "opencode-zen", "sakana-api"] }]),
    );
    await mount();
    expect(usageChoices()).toEqual(["own", "free", "go", "zen"]);
    // The opencode.ai key alone: provider keys are on their providers' cards.
    expect(presetLabels()).toEqual([t("agents.oc_preset_opencode")]);
    expect(host!.querySelector('[data-settings-target="opencode"] input[type="password"]')).not.toBeNull();
    expect(allCards()).toEqual(["opencode", "provider-keys", "anthropic", "openai", "google"]);
    expect(host!.textContent).toContain(t("agents.oc_account_connect"));
  });
});

// Every card is judged by the route each of its controls stores a credential for (D10a).
describe("credential cards under a mixed policy", () => {
  const optionTitles = () => Array.from(host!.querySelectorAll<HTMLElement>(".p-opt-t")).map((e) => e.textContent || "");

  it("draws no Claude card when only the Anthropic API key is allowed", async () => {
    answer({ claude: { connected: true, email: "c@example.com" }, opencode: {} }, catalogOf([
      { kind: "claude", routes: ["anthropic-api"] },
      { kind: "opencode", fixedRoutes: ["anthropic-api"] },
    ]));
    await mount();
    expect(allCards()).toEqual(["opencode", "anthropic"]);
    expect(host!.textContent).not.toContain("c@example.com");
  });

  it("offers codex's API key but not its subscription when only openai-api is allowed", async () => {
    answer({ codex: { connected: false } }, catalogOf([{ kind: "codex", fixedRoutes: ["openai-api"] }]));
    await mount();
    expect(optionTitles()).toEqual([t("agents.codex_connect_key")]);
    expect(host!.textContent).toContain(t("cred.codex_desc_key_only"));
    expect(host!.textContent).not.toContain("ChatGPT");
  });

  it("does not show a stored ChatGPT sign-in whose route is forbidden", async () => {
    answer(
      { codex: { connected: true, method: "chatgpt", email: "sub@example.com", plan: "plus" } },
      catalogOf([{ kind: "codex", fixedRoutes: ["openai-api"] }]),
    );
    await mount();
    expect(host!.textContent).not.toContain("sub@example.com");
    expect(optionTitles()).toEqual([t("agents.codex_connect_key")]);
  });

  it("offers muse's API key only when the sign-in route is forbidden", async () => {
    answer({ muse: { supported: true, connected: false } }, catalogOf([{ kind: "muse", fixedRoutes: ["meta-api"] }]));
    await mount();
    expect(optionTitles()).toEqual([t("agents.muse_use_key")]);
  });

  it("unrestricted: offers both of codex's and muse's ways in", async () => {
    answer({ codex: { connected: false }, muse: { supported: true, connected: false } });
    await mount();
    const titles = optionTitles();
    expect(titles.some((x) => x.startsWith(t("agents.codex_connect_sub")))).toBe(true);
    expect(titles).toContain(t("agents.codex_connect_key"));
    expect(titles.some((x) => x.startsWith(t("agents.muse_connect")))).toBe(true);
    expect(titles).toContain(t("agents.muse_use_key"));
  });
});

describe("opencode under an account-only policy", () => {
  it("switches on to Zen on the account, describes only the account, and starts its sign-in", async () => {
    const { getSettings, setSettings } = await import("../../../lib/settings.ts");
    setSettings({ opencodeCatalog: "off" });
    answer({ opencode: { envs: [] } }, catalogOf([{ kind: "opencode", fixedRoutes: ["opencode-account"] }]));
    await mount();
    const on = Array.from(host!.querySelectorAll<HTMLButtonElement>('[data-settings-target="opencode"] .seg-btn')).find((b) => b.textContent === t("agents.oc_enabled_on"))!;
    await act(async () => on.click());
    expect(getSettings().opencodeCatalog).toBe("zen");
    // Zen is the only choice: Go needs the Go key, and free runs on no credential at all.
    const choices = Array.from(host!.querySelectorAll<HTMLElement>("[data-route]"));
    expect(choices.map((b) => b.dataset.route)).toEqual(["zen"]);
    expect(choices[0].textContent).toContain(t("cred.oc_usage_note_zen_account"));
    expect(host!.textContent).toContain(t("cred.oc_account_desc_only"));
    expect(host!.textContent).not.toContain(t("agents.oc_usage_note_go"));
    // No key preset is offered: none of their routes is allowed.
    expect(host!.querySelector(".p-card select")).toBeNull();
    // The sign-in is the account flow itself.
    api.mockClear();
    const signIn = Array.from(host!.querySelectorAll<HTMLButtonElement>("button.p-opt")).find((b) =>
      b.textContent?.includes(t("agents.oc_account_connect")),
    )!;
    await act(async () => signIn.click());
    expect(api).toHaveBeenCalledWith("api/connections/opencode/oauth/start", { method: "POST" });
  });
});

describe("the catalogue's freshness", () => {
  it("draws no card from an Agent that does not prove its catalogue filtered", async () => {
    answer({ claude: {}, codex: {} }, { kinds: ALL_KINDS.map((kind) => ({ kind, fixedRoutes: CARD_ROUTES[kind] })) });
    await mount();
    expect(cards()).toEqual([]);
  });

  it("draws no card while the Agent cannot confirm the policy", async () => {
    answer({ claude: {}, codex: {} }, { kinds: ALL_KINDS.map((kind) => ({ kind, fixedRoutes: CARD_ROUTES[kind] })), access: { policyConfirmed: false } });
    await mount();
    expect(cards()).toEqual([]);
  });

  it("draws the cards once the policy is confirmed, unrestricted", async () => {
    answer({ claude: {}, codex: {} }, { kinds: ALL_KINDS.map((kind) => ({ kind, fixedRoutes: CARD_ROUTES[kind] })), access: { policyConfirmed: true } });
    await mount();
    expect(cards()).toEqual(["claude", "codex"]);
  });

  it("drops a card on the next refresh after the policy tightens, with the page left open", async () => {
    vi.useFakeTimers();
    try {
      answer({ claude: {}, codex: {} });
      host = document.createElement("div");
      document.body.appendChild(host);
      root = createRoot(host);
      await act(async () => root!.render(<AllAgentPages />));
      await act(async () => { await vi.advanceTimersByTimeAsync(10); });
      expect(cards()).toEqual(["claude", "codex"]);
      kindsAnswer = catalogOf(["claude"]);
      await act(async () => { await vi.advanceTimersByTimeAsync(CATALOG_REFRESH_MS); });
      expect(cards()).toEqual(["claude"]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("forgets the previous member's catalogue on a member switch, and asks again", async () => {
    const { useTenantStore } = await import("../../../core/store/tenant.ts");
    answer({ claude: {}, codex: {} });
    await mount();
    expect(cards()).toEqual(["claude", "codex"]);
    let release: (v: unknown) => void = () => {};
    api.mockImplementation((path: string) =>
      path === "api/agents/kinds" ? new Promise((r) => (release = r)) : Promise.resolve(path === "api/connections" ? { claude: {}, codex: {} } : {}),
    );
    await act(async () => useTenantStore.setState((s) => ({ identityRev: s.identityRev + 1 })));
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    expect(cards()).toEqual([]);
    await act(async () => release(catalogOf(["codex"])));
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    expect(cards()).toEqual(["codex"]);
  });
});

// An approved self-hosted host makes the member's llama.cpp endpoint addable before one is stored
// (ADR 0138 §2): the catalogue says so with addableRoutes, which names no host.
describe("the member's llama.cpp endpoint under approved hosts", () => {
  const lcppKind = { kind: "lcpp", fixedRoutes: ["member-llamacpp"] };

  it("offers the entry with no endpoint stored, then shows it once stored on an approved host", async () => {
    answer({ lcpp: { connected: false } }, catalogOf([], { addableRoutes: ["member-llamacpp"] }));
    await mount();
    expect(cards()).toEqual(["lcpp"]);
    expect(host!.querySelector(".p-card input.cinput")).not.toBeNull();
    // Stored on the approved host: lcpp is listed with the route, and its endpoint is shown.
    answer({ lcpp: { connected: true, url: "http://llm.corp.example:8081", reachable: true } }, catalogOf([lcppKind]));
    resetConnectionsCache();
    act(() => root?.unmount());
    host?.remove();
    await mount();
    expect(cards()).toEqual(["lcpp"]);
    expect(host!.textContent).toContain("http://llm.corp.example:8081");
  });

  it("shows the endpoint as connected right after it is stored on an approved host, on the same page", async () => {
    const { apiJSON } = await import("../../../core/api/client.ts");
    answer({ lcpp: { connected: false } }, catalogOf([], { addableRoutes: ["member-llamacpp"] }));
    await mount();
    // The Agent's answers once the endpoint is stored on the approved host.
    (apiJSON as unknown as ReturnType<typeof vi.fn>).mockImplementation((path: string) => {
      if (path === "api/connections/lcpp") {
        answer({ lcpp: { connected: true, url: "http://llm.corp.example:8081", reachable: true } }, catalogOf([lcppKind]));
      }
      return Promise.resolve({});
    });
    const [url] = Array.from(host!.querySelectorAll<HTMLInputElement>(".p-card input.cinput"));
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(url, "http://llm.corp.example:8081");
      url.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const connect = Array.from(host!.querySelectorAll<HTMLButtonElement>(".p-card button")).find((b) => b.textContent === t("conn.connect"))!;
    await act(async () => connect.click());
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(host!.textContent).toContain("http://llm.corp.example:8081");
    expect(host!.querySelector(".p-card input.cinput")).toBeNull();
    (apiJSON as unknown as ReturnType<typeof vi.fn>).mockImplementation(() => Promise.resolve({}));
  });

  it("does not show an endpoint stored on a host the policy does not approve, and offers the entry", async () => {
    answer(
      { lcpp: { connected: true, url: "http://other.example:8081", reachable: true } },
      catalogOf([], { addableRoutes: ["member-llamacpp"] }),
    );
    await mount();
    expect(cards()).toEqual(["lcpp"]);
    expect(host!.textContent).not.toContain("other.example");
    expect(host!.querySelector(".p-card input.cinput")).not.toBeNull();
  });

  it("reports a refused entry on a host that is not approved", async () => {
    const { apiJSON } = await import("../../../core/api/client.ts");
    (apiJSON as unknown as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      error: { code: "route_forbidden", message: "the credential policy does not allow member-llamacpp, so this credential cannot be added" },
    });
    answer({ lcpp: { connected: false } }, catalogOf([], { addableRoutes: ["member-llamacpp"] }));
    await mount();
    const [url] = Array.from(host!.querySelectorAll<HTMLInputElement>(".p-card input.cinput"));
    await act(async () => {
      const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      set.call(url, "http://other.example:8081");
      url.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const connect = Array.from(host!.querySelectorAll<HTMLButtonElement>(".p-card button")).find((b) => b.textContent === t("conn.connect"))!;
    await act(async () => connect.click());
    expect(apiJSON).toHaveBeenCalledWith("api/connections/lcpp", "PUT", expect.objectContaining({ url: "http://other.example:8081" }));
    // Still offered, and nothing reads as connected.
    expect(host!.textContent).not.toContain(t("conn.connected"));
  });

  it("offers no entry without an approved host", async () => {
    answer({ lcpp: { connected: false } }, catalogOf([]));
    await mount();
    expect(cards()).toEqual([]);
  });
});

// P5b (ADR 0138 D16): provider keys under the provider paid, "Usable by" (D6), and the read-only
// Bedrock and engine cards.
describe("provider-key cards", () => {
  it("keeps the Anthropic key card for claude when opencode is switched off, and stores the key on the same slot", async () => {
    const { apiJSON } = await import("../../../core/api/client.ts");
    answer(
      { claude: {}, provider_keys: { envs: ["ANTHROPIC_API_KEY"] } },
      catalogOf([{ kind: "claude", routes: ["anthropic-api", "anthropic-subscription"] }], { someOffByOwnSettings: true }),
    );
    await mount();
    expect(allCards()).toEqual(["claude", "anthropic"]);
    const card = host!.querySelector<HTMLElement>('[data-settings-target="anthropic"]')!;
    expect(card.textContent).toContain("ANTHROPIC_API_KEY");
    expect(agentsOf("anthropic")).toEqual(["Claude Code"]);
    const input = card.querySelector<HTMLInputElement>('input[type="password"]')!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "sk-ant-new");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const connect = Array.from(card.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent === t("conn.connect"))!;
    await act(async () => connect.click());
    expect(apiJSON).toHaveBeenCalledWith("api/connections/opencode", "PUT", { env: "ANTHROPIC_API_KEY", key: "sk-ant-new" });
  });

  it("says who can use each credential", async () => {
    answer({ claude: {}, codex: {}, opencode: {}, provider_keys: { envs: [] } }, catalogOf([
      { kind: "claude", routes: ["anthropic-api", "anthropic-subscription"] },
      { kind: "codex", fixedRoutes: ["chatgpt-subscription", "openai-api"] },
      { kind: "opencode", fixedRoutes: ["anthropic-api", "openai-api", "opencode-zen"] },
    ]));
    await mount();
    const note = (id: string) => host!.querySelector(`[data-settings-target="${id}"] .cred-usable`)?.textContent;
    expect(note("claude")).toBe(t("cred.only_cli", { name: "Claude Code" }));
    expect(note("codex")).toBe(t("cred.only_copy", { name: "Codex" }));
    // A shared provider's page lists them beside the card instead.
    expect([note("anthropic"), agentsOf("anthropic")]).toEqual([undefined, ["Claude Code", "OpenCode"]]);
    expect([note("openai"), agentsOf("openai")]).toEqual([undefined, ["OpenCode"]]);
    expect(note("opencode")).toBe(t("cred.usable_by", { names: "OpenCode" }));
    // No harness may run on Gemini, so its card is not drawn at all.
    expect(allCards()).not.toContain("google");
  });

  it("files a custom key under other providers, never under a known provider's name", async () => {
    answer({ opencode: {}, provider_keys: { envs: ["MY_LLM_KEY", "ANTHROPIC_API_KEY"] } }, catalogOf([
      { kind: "opencode", fixedRoutes: ["anthropic-api", "custom-api"] },
    ]));
    await mount();
    const other = host!.querySelector<HTMLElement>('[data-settings-target="provider-keys"]')!;
    expect(other.textContent).toContain("MY_LLM_KEY");
    expect(other.textContent).not.toContain("ANTHROPIC_API_KEY");
    const [envInput, keyInput] = Array.from(other.querySelectorAll<HTMLInputElement>("input.cinput"));
    const type = async (el: HTMLInputElement, v: string) =>
      act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, v);
        el.dispatchEvent(new Event("input", { bubbles: true }));
      });
    await type(envInput, "ANTHROPIC_API_KEY");
    await type(keyInput, "x");
    const connect = Array.from(other.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent === t("conn.connect"))!;
    expect(connect.disabled).toBe(true);
    await type(envInput, "my_other_key");
    expect(connect.disabled).toBe(false);
  });

  it("tells that opencode picks up a changed key after its restart", async () => {
    answer({ opencode: { restart_required: true }, provider_keys: { envs: ["OPENAI_API_KEY"] } }, catalogOf([
      { kind: "opencode", fixedRoutes: ["openai-api"] },
    ]));
    await mount();
    expect(host!.querySelector('[data-settings-target="openai"]')!.textContent).toContain(t("cred.key_restart_pending"));
  });
});

// The pill on opencode's "own" route (#6010): its keys are on the provider cards, so the page hands
// the card the ones the policy lets opencode use. The Agent's own `connected` counts a hidden key too.
describe("opencode card on the own route", () => {
  // The card must be drawn, or a "disconnected" answer could be "no card" in disguise.
  const pillOn = () => {
    const pill = host!.querySelector('[data-settings-target="opencode"] .p-status');
    expect(pill).toBeTruthy();
    return pill!.classList.contains("p-status--on");
  };
  beforeEach(async () => {
    const { setSettings } = await import("../../../lib/settings.ts");
    setSettings({ opencodeCatalog: "own" });
  });
  afterEach(async () => {
    const { setSettings, settingsDefaults } = await import("../../../lib/settings.ts");
    setSettings(settingsDefaults());
    const { useEnginesStore } = await import("../../engines/store.ts");
    useEnginesStore.setState({ rows: null });
  });

  it("reads connected with a direct key the policy allows, listed on its own card", async () => {
    answer(
      { opencode: { connected: true, usage: "own", envs: [] }, provider_keys: { envs: ["ANTHROPIC_API_KEY"] } },
      catalogOf([{ kind: "opencode", fixedRoutes: ["anthropic-api", "opencode-zen"] }]),
    );
    await mount();
    expect(host!.querySelector('[data-settings-target="anthropic"]')!.textContent).toContain("ANTHROPIC_API_KEY");
    expect(pillOn()).toBe(true);
  });

  it("does not read connected for a stored key the policy hides, though the Agent counts it", async () => {
    answer(
      { opencode: { connected: true, usage: "own", envs: [] }, provider_keys: { envs: ["ANTHROPIC_API_KEY"] } },
      catalogOf([{ kind: "opencode", fixedRoutes: ["openai-api", "opencode-zen"] }]),
    );
    await mount();
    expect(allCards()).not.toContain("anthropic");
    expect(pillOn()).toBe(false);
  });

  it("reads connected on a fleet engine the policy lets opencode run on, and not otherwise", async () => {
    const { useEnginesStore } = await import("../../engines/store.ts");
    useEnginesStore.setState({ rows: [{ key: "llm", api: "chat", state: "running", warm: true }] });
    answer(
      { opencode: { connected: true, usage: "own", envs: [] }, provider_keys: { envs: [] } },
      catalogOf([{ kind: "opencode", fixedRoutes: ["af-engine-llm", "opencode-zen"] }]),
    );
    await mount();
    expect(pillOn()).toBe(true);
    act(() => root?.unmount());
    host?.remove();
    answer(
      { opencode: { connected: true, usage: "own", envs: [] }, provider_keys: { envs: [] } },
      catalogOf([{ kind: "opencode", fixedRoutes: ["opencode-zen"] }]),
    );
    await mount();
    expect(pillOn()).toBe(false);
  });

  it("does not read connected on a key only another harness may use, though its card is drawn", async () => {
    answer(
      { claude: {}, opencode: { connected: true, usage: "own", envs: [] }, provider_keys: { envs: ["ANTHROPIC_API_KEY"] } },
      catalogOf([
        { kind: "claude", routes: ["anthropic-api", "anthropic-subscription"] },
        { kind: "opencode", fixedRoutes: ["opencode-zen"] },
      ]),
    );
    await mount();
    expect(allCards()).toContain("anthropic");
    expect(pillOn()).toBe(false);
  });

  it("counts a custom key only while opencode may run on custom-api", async () => {
    const conns = { opencode: { connected: true, usage: "own", envs: [] }, provider_keys: { envs: ["MY_LLM_KEY"] } };
    answer(conns, catalogOf([{ kind: "opencode", fixedRoutes: ["custom-api", "opencode-zen"] }]));
    await mount();
    expect(pillOn()).toBe(true);
    act(() => root?.unmount());
    host?.remove();
    resetConnectionsCache();
    answer(conns, catalogOf([{ kind: "opencode", fixedRoutes: ["opencode-zen"] }]));
    await mount();
    expect(pillOn()).toBe(false);
  });

  it("ignores an engine row that is not a chat engine", async () => {
    const { useEnginesStore } = await import("../../engines/store.ts");
    useEnginesStore.setState({ rows: [{ key: "img", api: "images", state: "running" }] });
    answer(
      { opencode: { connected: true, usage: "own", envs: [] }, provider_keys: { envs: [] } },
      catalogOf([{ kind: "opencode", fixedRoutes: ["af-engine-llm", "opencode-zen"] }]),
    );
    await mount();
    expect(pillOn()).toBe(false);
  });

  it("asks for the engines when none have been read, and reads connected from the answer", async () => {
    const conns = { opencode: { connected: true, usage: "own", envs: [] }, provider_keys: { envs: [] } };
    answer(conns, catalogOf([{ kind: "opencode", fixedRoutes: ["af-engine-llm", "opencode-zen"] }]));
    const base = api.getMockImplementation()!;
    api.mockImplementation((path: string, ...rest: unknown[]) =>
      path === "api/engines/status"
        ? Promise.resolve({ engines: [{ key: "llm", api: "chat", state: "running", warm: true }] })
        : base(path, ...rest),
    );
    await mount();
    expect(api).toHaveBeenCalledWith("api/engines/status");
    expect(pillOn()).toBe(true);
  });
});

describe("read-only cards", () => {
  const withExtra = (extra: Record<string, unknown>) => {
    const base = api.getMockImplementation()!;
    api.mockImplementation((path: string, ...rest: unknown[]) => (path in extra ? Promise.resolve(extra[path]) : base(path, ...rest)));
  };

  it("lists the AWS profiles marked as a model route when a harness may run on Bedrock", async () => {
    answer({ claude: {} }, catalogOf([{ kind: "claude", routes: ["bedrock", "anthropic-subscription"] }]));
    withExtra({
      "api/ssm/profiles": [
        { id: "work", label: "Work", region: "us-east-1", modelRoute: true },
        { id: "other", label: "Other", region: "eu-west-1" },
      ],
    });
    await mount();
    const card = host!.querySelector<HTMLElement>('[data-settings-target="amazon-bedrock"]')!;
    expect(card.textContent).toContain("Work");
    expect(card.textContent).not.toContain("Other");
    expect(agentsOf("amazon-bedrock")).toEqual(["Claude Code"]);
    expect(card.querySelector("input")).toBeNull(); // read-only
  });

  it("draws no Bedrock card when no harness may run on Bedrock", async () => {
    answer({ claude: {} }, catalogOf([{ kind: "claude", routes: ["anthropic-subscription"] }]));
    withExtra({ "api/ssm/profiles": [{ id: "work", label: "Work", region: "us-east-1", modelRoute: true }] });
    await mount();
    expect(allCards()).not.toContain("amazon-bedrock");
  });

  it("shows the deployment's engine when a harness may run on it", async () => {
    const { useEnginesStore } = await import("../../engines/store.ts");
    useEnginesStore.setState({ rows: [{ key: "llm", api: "chat", state: "running", warm: true }] });
    answer({ lcpp: { connected: false } }, catalogOf([{ kind: "lcpp", fixedRoutes: ["af-engine-llm"] }]));
    await mount();
    const card = host!.querySelector<HTMLElement>('[data-settings-target="af-engine"]')!;
    expect(card.textContent).toContain("llm");
    expect(agentsOf("af-engine")).toEqual(["llama.cpp"]);
    useEnginesStore.setState({ rows: null });
  });
});

describe("Bedrock profiles across a member switch", () => {
  it("never shows the previous member's profiles while the new member's answer is out", async () => {
    const { useTenantStore } = await import("../../../core/store/tenant.ts");
    const bedrockCatalog = catalogOf([{ kind: "claude", routes: ["bedrock", "anthropic-subscription"] }]);
    let profiles: unknown = [{ id: "alice", label: "Alice profile", region: "us-east-1", modelRoute: true }];
    let hold: ((v: unknown) => void) | null = null;
    api.mockImplementation((path: string) => {
      if (path === "api/ssm/profiles") return hold ? new Promise((r) => (hold = r)) : Promise.resolve(profiles);
      return Promise.resolve(path === "api/connections" ? { claude: {} } : path === "api/agents/kinds" ? bedrockCatalog : {});
    });
    await mount();
    expect(host!.textContent).toContain("Alice profile");
    // Bob's profiles request is held.
    hold = () => {};
    profiles = [{ id: "bob", label: "Bob profile", region: "eu-west-1", modelRoute: true }];
    await act(async () => useTenantStore.setState((s) => ({ identityRev: s.identityRev + 1 })));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(host!.textContent).not.toContain("Alice profile");
    // Bob's answer lands: his profile is shown.
    await act(async () => hold!(profiles));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(host!.textContent).toContain("Bob profile");
    expect(host!.textContent).not.toContain("Alice profile");
  });
});
