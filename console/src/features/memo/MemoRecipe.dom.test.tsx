// A run recipe a note of an auto-run category carries (ADR 0137 addendum, #4845): the row and the
// approval card badge it, the edit view sets, keeps or clears it (sent only when changed), and the
// held reason `recipe_invalid` has its own words.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Memo, MemoCategory } from "../../types/memo.ts";
import { setFormatPrefs } from "../../lib/intl.ts";

let servedMemos: Memo[] = [];
let servedCats: MemoCategory[] = [];
const memoUpdate = vi.fn(async (_id: string, _patch: unknown): Promise<Record<string, unknown>> => ({}));
vi.mock("./api.ts", () => ({
  memoList: async () => servedMemos,
  memoCategoryList: async () => servedCats,
  memoCreate: async () => ({}),
  memoUpdate: (id: string, patch: unknown) => memoUpdate(id, patch),
  memoDelete: async () => ({ ok: true }),
  memoCategoryCreate: async () => ({}),
  memoCategoryUpdate: async () => ({}),
  memoCategoryDelete: async () => ({ ok: true }),
  memoPasteImage: async () => ({ status: 500 }),
  memoImageGC: async () => ({}),
  memoImageGCClock: async () => 1,
  memoQueueList: async () => (queuesFail ? { error: { code: "boom" } } : { tenantEnabled: true, queues: memoQueues }),
  memoRelease: async () => ({}),
  memoQueueResume: async () => ({}),
}));
let liveKinds: Record<string, unknown>[] = [];
let restricted = false;
let connectionsAnswer: unknown = {};
let profilesAnswer: unknown = {};
let memoQueues: Record<string, unknown>[] = [];
let queuesFail = false;
vi.mock("../../core/api/client.ts", async (orig) => ({
  ...(await orig<typeof import("../../core/api/client.ts")>()),
  api: async (url: string) =>
    url.includes("agents/kinds") ? { kinds: liveKinds, access: { policyConfirmed: true, restricted } } : url === "api/connections" ? connectionsAnswer : url === "api/ssm/profiles" ? profilesAnswer : {},
}));
vi.mock("./share.ts", () => ({ consumeShare: async () => null, registerShareSW: () => {} }));

const { MemoQueueSection } = await import("./MemoQueueSection.tsx");
const { getSettings, setSettings } = await import("../../lib/settings.ts");

const saveDefaultRoute = (route?: string, connection?: string) => setSettings({ agentLaunchDefaults: { ...getSettings().agentLaunchDefaults, claude: { ...getSettings().agentLaunchDefaults.claude, route: route ? { route, ...(connection ? { connection } : {}) } : undefined } } });
const { MemoReleaseCard } = await import("./MemoReleaseCard.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { t } = await import("../../lib/i18n/index.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { useQueueSettingsCache } = await import("./queueSettingsCache.ts");

let root: Root | null = null;
let host: HTMLDivElement;


const aMemo = (over: Partial<Memo>): Memo => ({
  id: "m1",
  repo: "",
  category: "inbox",
  kind: "text",
  body: "my note",
  refPath: "",
  position: 0,
  createdAt: "2026-09-09T00:00:00Z",
  sentAt: "",
  ...over,
});
const queueCat: MemoCategory = { id: "c1", repo: "", name: "inbox", position: 0, createdAt: "", queue: true };

const settle = async () => {
  for (let i = 0; i < 5; i++) await act(async () => void (await new Promise((r) => setTimeout(r, 0))));
};
async function renderSection() {
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <MemoQueueSection />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
  await settle();
}
const click = async (el: Element) => {
  await act(async () => void el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true })));
  await settle();
};
const rowOf = (text: string) => [...document.querySelectorAll<HTMLElement>(".memo-row")].find((r) => r.textContent?.includes(text))!;
const btn = (r: HTMLElement, label: string) => [...r.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === label)!;
const openEditor = async (text: string) => {
  for (let i = 0; i < 2 && !document.querySelector(".memo-row.editing"); i++) await click(rowOf(text).querySelector<HTMLElement>(".memo-body")!);
};
const editRow = () => document.querySelector<HTMLElement>(".memo-row.editing")!;
const recipeInputs = () => editRow().querySelectorAll<HTMLInputElement>(".memo-edit-recipe-row input");
// React tracks an input's value, so a change goes through the native setter.
const typeInto = async (el: HTMLInputElement, value: string) => {
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await settle();
};

beforeEach(() => {
  localStorage.clear();
  setFormatPrefs("en-US", "Asia/Tokyo");
  servedMemos = [];
  servedCats = [queueCat];
  memoUpdate.mockClear();
  memoUpdate.mockResolvedValue({});
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root?.unmount());
  host.remove();
  setFormatPrefs("auto", "auto");
});


beforeEach(() => {
  localStorage.clear();
  servedMemos = [];
  servedCats = [queueCat];
  memoUpdate.mockClear();
  memoUpdate.mockResolvedValue({});
  liveKinds = [];
  restricted = false;
  memoQueues = [{ categoryId: "c1", agentKind: "claude", enabled: true }];
  saveDefaultRoute(undefined);
  useWorkspaceStore.setState({ state: "running" } as never);
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root?.unmount());
  host.remove();
});

describe("a note with its own run recipe", () => {
  it("badges the row only when it overrides the category", async () => {
    servedMemos = [
      aMemo({ id: "a", body: "own job", state: "pending", agentKind: "codex", model: "gpt-x", effort: "high" }),
      aMemo({ id: "b", body: "plain job", state: "pending", position: 1 }),
    ];
    await renderSection();
    expect(rowOf("own job").querySelector("[data-recipe-badge]")?.textContent).toBe("codex · gpt-x · high");
    expect(rowOf("plain job").querySelector("[data-recipe-badge]")).toBeNull();
  });

  it("sets the fields the member changed, and sends nothing for an untouched row", async () => {
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending", agentKind: "codex", model: "gpt-x" })];
    await renderSection();
    await openEditor("own job");
    await click(btn(editRow(), t("memo.save")));
    expect(memoUpdate).toHaveBeenLastCalledWith("a", { body: "own job", category: "inbox" });

    await openEditor("own job");
    const [model, effort] = recipeInputs();
    await typeInto(model, "");
    await typeInto(effort, "high");
    await click(btn(editRow(), t("memo.save")));
    expect(memoUpdate).toHaveBeenLastCalledWith("a", { body: "own job", category: "inbox", model: "", effort: "high" });
  });

  it("keeps the recipe it began with as the baseline when a refresh brings another device's change", async () => {
    const { useMemoStore } = await import("./store.ts");
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending" })];
    await renderSection();
    await openEditor("own job");
    // Another device sets a model while this edit is open; the list is read again.
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending", model: "theirs" })];
    await act(async () => useMemoStore.getState().bump());
    await settle();
    await click(btn(editRow(), t("memo.save")));
    // A text-only save must not clear what the other device set.
    expect(memoUpdate).toHaveBeenLastCalledWith("a", { body: "own job", category: "inbox" });
  });

  it("does not drop a recipe being typed when the refresh brings a new text", async () => {
    const { useMemoStore } = await import("./store.ts");
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending" })];
    await renderSection();
    await openEditor("own job");
    await typeInto(recipeInputs()[0], "gpt-typed");
    servedMemos = [aMemo({ id: "a", body: "own job edited elsewhere", state: "pending" })];
    await act(async () => useMemoStore.getState().bump());
    await settle();
    expect(recipeInputs()[0].value).toBe("gpt-typed");
  });

  it("sends no recipe when the note is moved out of the auto-run categories, and says so", async () => {
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending" })];
    await renderSection();
    await openEditor("own job");
    await typeInto(recipeInputs()[0], "gpt-typed");
    await typeInto(editRow().querySelector<HTMLInputElement>(".memo-edit-cat")!, "plain");
    expect(editRow().textContent).toContain(t("memo.recipe_dropped"));
    await click(btn(editRow(), t("memo.save")));
    expect(memoUpdate).toHaveBeenLastCalledWith("a", { body: "own job", category: "plain" });
  });

  it("says why a used-up provided route took an agent off, unless the recipe is being dropped", async () => {
    restricted = true;
    saveDefaultRoute("bedrock-deployment");
    liveKinds = [
      {
        kind: "claude",
        routes: [],
        usableRoutes: [],
        providedRoutes: [{ route: "bedrock-deployment", models: [], remainingMicro: 0, reset: "2027-01-01T00:00:00Z", exhausted: true }],
      },
    ];
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending" })];
    await renderSection();
    await openEditor("own job");
    const hint = () => editRow().querySelector(".launch-used-up-kind")?.textContent ?? null;
    expect(hint()).toContain("Claude Code");
    await typeInto(editRow().querySelector<HTMLInputElement>(".memo-edit-cat")!, "plain");
    expect(hint()).toBeNull();
  });

  it("waits for the category's settings before naming a used-up route", async () => {
    const { queueScope } = await import("./queueSettingsCache.ts");
    restricted = true;
    saveDefaultRoute("bedrock-deployment");
    liveKinds = [{ kind: "claude", routes: [], usableRoutes: [], providedRoutes: [{ route: "bedrock-deployment", models: [], remainingMicro: 0, reset: "2027-01-01T00:00:00Z", exhausted: true }] }];
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending" })];
    await renderSection();
    await openEditor("own job");
    expect(editRow().querySelector(".launch-used-up-kind")).not.toBeNull();
    // An approval whose answer was lost: the category may carry a route the row on screen lacks.
    await act(async () => useQueueSettingsCache.getState().markUnsure(queueScope(), "c1"));
    expect(editRow().querySelector(".launch-used-up-kind")).toBeNull();
  });

  it("still names a used-up route the note itself carries while the category's settings are in doubt", async () => {
    const { queueScope } = await import("./queueSettingsCache.ts");
    restricted = true;
    liveKinds = [{ kind: "claude", routes: [], usableRoutes: [], providedRoutes: [{ route: "bedrock-deployment", models: [], remainingMicro: 0, reset: "2027-01-01T00:00:00Z", exhausted: true }] }];
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending", route: "bedrock-deployment" })];
    await renderSection();
    await openEditor("own job");
    expect(editRow().querySelector(".launch-used-up-kind")).not.toBeNull();
    await act(async () => useQueueSettingsCache.getState().markUnsure(queueScope(), "c1"));
    expect(editRow().querySelector(".launch-used-up-kind")).not.toBeNull();
    // Moved out of every auto-run category, the recipe is dropped and so is the hint.
    await typeInto(editRow().querySelector<HTMLInputElement>(".memo-edit-cat")!, "plain");
    expect(editRow().textContent).toContain(t("memo.recipe_dropped"));
    expect(editRow().querySelector(".launch-used-up-kind")).toBeNull();
  });

  it("waits for the category's settings before naming a gone connection", async () => {
    const { queueScope } = await import("./queueSettingsCache.ts");
    restricted = true;
    saveDefaultRoute("member-llamacpp", "old");
    connectionsAnswer = { lcpp: { connected: true, binding: "new" } };
    liveKinds = [{ kind: "claude", fixedRoutes: ["member-llamacpp"], usableRoutes: ["member-llamacpp"] }, { kind: "agy" }];
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending" })];
    await renderSection();
    await openEditor("own job");
    expect(editRow().querySelector(".launch-saved-default-gone")).not.toBeNull();
    await act(async () => useQueueSettingsCache.getState().markUnsure(queueScope(), "c1"));
    expect(editRow().querySelector(".launch-saved-default-gone")).toBeNull();
  });

  it("leaves out an agent whose saved llama.cpp binding was replaced, and says why", async () => {
    restricted = true;
    saveDefaultRoute("member-llamacpp", "old");
    connectionsAnswer = { lcpp: { connected: true, binding: "new" } };
    liveKinds = [{ kind: "claude", fixedRoutes: ["member-llamacpp"], usableRoutes: ["member-llamacpp"] }, { kind: "agy" }];
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending" })];
    await renderSection();
    await openEditor("own job");
    const options = [...editRow().querySelectorAll("option")].map((o) => o.value);
    expect(options).not.toContain("claude");
    expect(editRow().querySelector(".launch-saved-default-gone")?.textContent).toContain("Claude Code");
  });

  it("keeps an agent whose run carries the category's own route", async () => {
    restricted = true;
    liveKinds = [{ kind: "claude", routes: ["bedrock-deployment"], usableRoutes: ["bedrock-deployment"] }, { kind: "agy" }];
    memoQueues = [{ categoryId: "c1", agentKind: "claude", route: "bedrock-deployment", enabled: true }];
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending" })];
    await renderSection();
    await openEditor("own job");
    const options = () => [...editRow().querySelectorAll<HTMLOptionElement>(".memo-edit-recipe select option")].map((o) => o.value);
    expect(options()).toContain("claude");
  });

  it("judges a note being moved by the new category's route, not the old one's", async () => {
    restricted = true;
    liveKinds = [{ kind: "claude", routes: ["bedrock-deployment"], usableRoutes: ["bedrock-deployment"] }, { kind: "agy" }];
    servedCats = [queueCat, { ...queueCat, id: "c2", name: "routed", position: 1 }];
    memoQueues = [
      { categoryId: "c1", agentKind: "agy", enabled: true },
      { categoryId: "c2", agentKind: "claude", route: "bedrock-deployment", enabled: true },
    ];
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending" })];
    await renderSection();
    await openEditor("own job");
    const options = () => [...editRow().querySelectorAll<HTMLOptionElement>(".memo-edit-recipe select option")].map((o) => o.value);
    expect(options()).not.toContain("claude");
    await typeInto(editRow().querySelector<HTMLInputElement>(".memo-edit-cat")!, "routed");
    expect(options()).toContain("claude");
  });

  it("names the typed category's agent in the category-setting choice", async () => {
    liveKinds = [{ kind: "claude" }, { kind: "agy" }];
    servedCats = [queueCat, { ...queueCat, id: "c2", name: "other", position: 1 }];
    memoQueues = [
      { categoryId: "c1", agentKind: "claude", enabled: true },
      { categoryId: "c2", agentKind: "agy", enabled: true },
    ];
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending" })];
    await renderSection();
    await openEditor("own job");
    const label = () => editRow().querySelector<HTMLOptionElement>(".memo-edit-recipe select option")!.textContent;
    const category = () => editRow().querySelector<HTMLInputElement>(".memo-edit-cat")!;
    expect(label()).toBe(t("memo.recipe_default_with", { value: "claude" }));
    await typeInto(category(), "other");
    expect(label()).toBe(t("memo.recipe_default_with", { value: "agy" }));
    await typeInto(category(), "plain");
    expect(label()).toBe(t("memo.recipe_default"));
  });

  it("offers no agent a run cannot start without naming a route", async () => {
    restricted = true;
    liveKinds = [{ kind: "claude", routes: ["bedrock-deployment"], usableRoutes: ["bedrock-deployment"] }, { kind: "agy" }];
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending" })];
    await renderSection();
    await openEditor("own job");
    const options = () => [...editRow().querySelectorAll<HTMLOptionElement>(".memo-edit-recipe select option")].map((o) => o.value);
    expect(options()).toContain("agy");
    expect(options()).not.toContain("claude");
  });

  const misfit = () => editRow().querySelector(".memo-recipe-model-misfit")?.textContent ?? null;
  const providedClaude = { kind: "claude", routes: ["bedrock-deployment"], usableRoutes: ["bedrock-deployment"], providedRoutes: [{ route: "bedrock-deployment", models: ["anthropic.a"], remainingMicro: 1, reset: "2027-01-01T00:00:00Z", reservations: [{ model: "anthropic.a", minMicro: 500 }] }] };

  it("flags a model of the note the saved Bedrock default cannot run", async () => {
    restricted = true;
    saveDefaultRoute("bedrock-deployment");
    liveKinds = [providedClaude];
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending" })];
    await renderSection();
    await openEditor("own job");
    // An empty model runs the category's, which its own settings dialog judges.
    expect(misfit()).toBeNull();
    await typeInto(recipeInputs()[0], "opus");
    expect(misfit()).toBe(t("memo.q_model_saved_default", { agent: "claude" }));
    // Listed, though this month's budget cannot pay a call of it: the run is later.
    await typeInto(recipeInputs()[0], "anthropic.a");
    expect(misfit()).toBeNull();
    await typeInto(recipeInputs()[0], "opus");
    // The note's own agent stays known out of the auto-run categories, but its recipe is dropped.
    const agent = editRow().querySelector<HTMLSelectElement>(".memo-edit-recipe select")!;
    await act(async () => {
      agent.value = "claude";
      agent.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(misfit()).not.toBeNull();
    await typeInto(editRow().querySelector<HTMLInputElement>(".memo-edit-cat")!, "plain");
    expect(misfit()).toBeNull();
  });

  it("leaves a gone default to its own hint rather than asking for a model", async () => {
    restricted = true;
    saveDefaultRoute("bedrock", "gone@us-east-1");
    profilesAnswer = [{ id: "other", modelRoute: true }];
    liveKinds = [{ kind: "claude", routes: ["bedrock"], usableRoutes: ["bedrock"] }, { kind: "agy" }];
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending", agentKind: "claude", model: "opus" })];
    await renderSection();
    await openEditor("own job");
    expect(editRow().querySelector(".launch-saved-default-gone")).not.toBeNull();
    expect(misfit()).toBeNull();
  });

  it("says the connection is gone, not to enter a model, when the last profile is unmarked", async () => {
    restricted = true;
    saveDefaultRoute("bedrock", "gone@us-east-1");
    profilesAnswer = [];
    liveKinds = [{ kind: "claude", routes: ["bedrock"], usableRoutes: [] }, { kind: "agy" }];
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending", agentKind: "claude", model: "opus" })];
    await renderSection();
    await openEditor("own job");
    expect(editRow().querySelector(".launch-saved-default-gone")?.textContent).toContain("Claude Code");
    expect(misfit()).toBeNull();
  });

  it("flags a typed Bedrock id the Agent would refuse though it carries the prefix", async () => {
    restricted = true;
    const was = getSettings().agentLaunchDefaults;
    setSettings({ agentLaunchDefaults: { ...was, opencode: { ...was.opencode, route: { route: "bedrock", connection: "p1@us-east-1" } } } });
    profilesAnswer = [{ id: "p1", modelRoute: true }];
    liveKinds = [{ kind: "opencode", routes: ["bedrock"], usableRoutes: ["bedrock"] }];
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending", agentKind: "opencode", model: "amazon-bedrock/-typo" })];
    await renderSection();
    await openEditor("own job");
    expect(misfit()).toBe(t("memo.q_model_saved_default", { agent: "opencode" }));
    await typeInto(recipeInputs()[0], "amazon-bedrock/anthropic.claude-v1:0#high");
    expect(misfit()).toBeNull();
    setSettings({ agentLaunchDefaults: was });
  });

  it("flags nothing while the queue settings are unread, since the category may carry a route", async () => {
    restricted = true;
    saveDefaultRoute("bedrock-deployment");
    liveKinds = [providedClaude];
    queuesFail = true;
    useQueueSettingsCache.getState().reset();
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending", agentKind: "claude", model: "opus" })];
    await renderSection();
    await openEditor("own job");
    expect(editRow().querySelector(".memo-edit-recipe")).not.toBeNull();
    expect(misfit()).toBeNull();
    queuesFail = false;
  });

  it("flags nothing while the category's own settings are in doubt, and judges again once read", async () => {
    const { queueScope } = await import("./queueSettingsCache.ts");
    restricted = true;
    saveDefaultRoute("bedrock-deployment");
    liveKinds = [providedClaude];
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending", model: "opus" })];
    await renderSection();
    await openEditor("own job");
    expect(misfit()).not.toBeNull();
    // An approval whose answer was lost: the row on screen may predate a route it wrote.
    await act(async () => useQueueSettingsCache.getState().markUnsure(queueScope(), "c1"));
    expect(misfit()).toBeNull();
    memoQueues = [{ categoryId: "c1", agentKind: "claude", route: "bedrock-deployment", enabled: true }];
    const ticket = useQueueSettingsCache.getState().begin();
    const { readMemoQueues } = await import("./queues.ts");
    await act(async () => useQueueSettingsCache.getState().publish(queueScope(), ticket, readMemoQueues({ tenantEnabled: true, queues: memoQueues })!));
    await settle();
    expect(misfit()).toBeNull();
    const back = useQueueSettingsCache.getState().begin();
    await act(async () => useQueueSettingsCache.getState().publish(queueScope(), back, readMemoQueues({ tenantEnabled: true, queues: [{ categoryId: "c1", agentKind: "claude", enabled: true }] })!));
    expect(misfit()).not.toBeNull();
  });

  it("flags nothing for a queue category whose settings row has not arrived", async () => {
    restricted = true;
    saveDefaultRoute("bedrock-deployment");
    liveKinds = [providedClaude];
    // "other" is listed as a queue, while the settings read still knows c1 alone.
    servedCats = [queueCat, { ...queueCat, id: "c2", name: "other", position: 1 }];
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending", agentKind: "claude", model: "opus" })];
    await renderSection();
    await openEditor("own job");
    expect(misfit()).not.toBeNull();
    await typeInto(editRow().querySelector<HTMLInputElement>(".memo-edit-cat")!, "other");
    expect(editRow().textContent).not.toContain(t("memo.recipe_dropped"));
    expect(misfit()).toBeNull();
  });

  it("flags an empty model when the note names another agent, which takes none of the category's", async () => {
    restricted = true;
    saveDefaultRoute("bedrock-deployment");
    liveKinds = [providedClaude, { kind: "agy" }];
    memoQueues = [{ categoryId: "c1", agentKind: "agy", model: "anthropic.a", enabled: true }];
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending", agentKind: "claude" })];
    await renderSection();
    await openEditor("own job");
    expect(misfit()).toBe(t("memo.q_model_saved_default", { agent: "claude" }));
  });

  it("flags no model on a run that names its own route, or without a restriction", async () => {
    restricted = true;
    saveDefaultRoute("bedrock-deployment");
    liveKinds = [providedClaude];
    memoQueues = [{ categoryId: "c1", agentKind: "claude", route: "bedrock-deployment", enabled: true }];
    servedMemos = [aMemo({ id: "a", body: "own job", state: "pending", model: "opus" })];
    await renderSection();
    await openEditor("own job");
    expect(misfit()).toBeNull();
    act(() => root?.unmount());
    root = createRoot(host);
    restricted = false;
    memoQueues = [{ categoryId: "c1", agentKind: "claude", enabled: true }];
    await renderSection();
    await openEditor("own job");
    expect(misfit()).toBeNull();
  });

  it("offers no recipe row on a note outside an auto-run category", async () => {
    servedCats = [{ ...queueCat, queue: false }];
    servedMemos = [aMemo({ id: "a", body: "plain note" })];
    await renderSection();
    await openEditor("plain note");
    expect(editRow().querySelector(".memo-edit-recipe")).toBeNull();
  });

  it("words recipe_invalid as the recipe, not as a failed prerequisite", async () => {
    servedMemos = [aMemo({ id: "a", body: "bad job", state: "held", agentKind: "codex", heldReason: { after: "", reason: "recipe_invalid" } })];
    await renderSection();
    const row = rowOf("bad job");
    expect(row.textContent).toContain(t("memo.held_recipe_invalid"));
    expect(row.querySelector(".memo-after-held")?.textContent).not.toContain(t("memo.after_r_failed"));
  });

  it("words create_refused with the Agent's reason on the row and the approval card (#6335)", async () => {
    const heldReason = { after: "", reason: "create_refused", code: "bad_model", message: "unknown model opus for codex" };
    const why = t("memo.held_create_refused", { why: "bad_model: unknown model opus for codex" });
    servedMemos = [aMemo({ id: "a", body: "refused job", state: "held", model: "opus", heldReason })];
    await renderSection();
    const row = rowOf("refused job");
    expect(row.querySelector(".memo-after-held")?.textContent).toBe(why);
    const m = aMemo({ id: "b", body: "refused job", state: "held", provenance: "workspace", producer: "s1", model: "opus", heldReason });
    await act(async () => {
      root!.render(
        <ToastProvider>
          <MemoReleaseCard card={{ key: "k", provenance: "workspace", producer: "s1", items: [m] } as never} busy={false} changedIds={new Set()} edited={new Set()} awaiting={new Set()} onRelease={() => {}} onConfirm={() => {}} />
        </ToastProvider>,
      );
    });
    expect(document.body.textContent).toContain(why);
  });

  it("shows the recipe on the approval card, with the held reason", async () => {
    const m = aMemo({ id: "a", body: "bad job", state: "held", provenance: "workspace", producer: "s1", agentKind: "codex", model: "gpt-x", heldReason: { after: "", reason: "recipe_invalid" } });
    await act(async () => {
      root!.render(
        <ToastProvider>
          <MemoReleaseCard card={{ key: "k", provenance: "workspace", producer: "s1", items: [m] } as never} busy={false} changedIds={new Set()} edited={new Set()} awaiting={new Set()} onRelease={() => {}} onConfirm={() => {}} />
        </ToastProvider>,
      );
    });
    expect(document.querySelector(".memo-release-recipe")?.textContent).toBe("codex · gpt-x");
    expect(document.body.textContent).toContain(t("memo.held_recipe_invalid"));
  });
});
