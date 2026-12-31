// The scopes of the settings screen (ADR 0162): who is offered which, that every link still lands on
// its page, and that input not saved is asked about on every way off the page that holds it.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { answerConfirm, confirmDialog } from "../../test/confirmDialog.ts";

vi.setConfig({ testTimeout: 30_000 });

let costAvailable: boolean | undefined = true;
/** Held back while set, as an answer that is still out. */
let costHeld: Promise<void> | null = null;
const answer = (path: string) =>
  ({
    "api/cost/profile": { available: costAvailable },
    "api/ssh/devices": { devices: [] },
    "api/env/ws-settings": { previewDomain: "p.example.test", previewPorts: [] },
  })[path] ?? {};
vi.mock("../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../core/api/client.ts")>()),
  api: async (path: string) => {
    if (path === "api/cost/profile") await costHeld;
    return answer(path);
  },
  apiJSON: () => Promise.resolve({}),
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../limits/LimitBoardView.tsx", () => ({ LimitBoardView: () => null }));

const { GROUPS, SettingsScreen } = await import("./SettingsScreen.tsx");
const { useSettingsUI: ui } = await import("./store.ts");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { useTenantStore } = await import("../../core/store/tenant.ts");

let root: Root | null = null;
let host: HTMLDivElement | null = null;
const App = () => (ui((s) => s.settingsOpen) ? <SettingsScreen /> : null);

/** Mounts the screen the way App does: only while it is open. */
async function open(section?: string, role: "member" | "tenant_admin" | "super_admin" = "member") {
  useTenantStore.setState({ whoami: { home_wipe: true } as never, superAdmin: role === "super_admin", tenants: [{ slug: "acme", name: "Acme", role: role === "tenant_admin" ? "tenant_admin" : "member" }] as never });
  act(() => ui.getState().openSettings(section));
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await act(async () =>
    root!.render(
      <ConfirmProvider>
        <App />
      </ConfirmProvider>,
    ),
  );
}
const q = (sel: string) => document.querySelector<HTMLElement>(sel);
const all = (sel: string, attr: string) => [...document.querySelectorAll(sel)].map((e) => e.getAttribute(attr));
const scopes = () => all(".settings-scope", "data-scope");
const scope = () => q('.settings-scope[aria-current="true"]')?.dataset.scope;
const page = () => q(".settings-rail-item--active")?.dataset.section;
const pages = () => all(".settings-rail-item", "data-section");
const entered = () => q(".settings-layout")!.classList.contains("entered");
const click = (sel: string) => act(async () => q(sel)!.click());
const pickScope = (k: string) => click(`[data-scope="${k}"]`);
const pick = (k: string) => click(`.settings-rail-item[data-section="${k}"]`);
const nameField = () => q('.settings-content [data-settings-item="tokens.issue"] input') as HTMLInputElement;
/** A layer that closes steps back in the history, and the step arrives in a later task. */
const traversed = () => act(async () => void (await new Promise((r) => setTimeout(r, 20))));
const pressBack = async () => {
  await act(async () => history.back());
  await traversed();
};
async function type(field: HTMLInputElement, text: string) {
  const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  await act(async () => {
    set.call(field, text);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  localStorage.clear();
  costAvailable = true;
  // jsdom drops one of two steps back asked for in the same task (the question and the screen closing
  // together), and backClose.ts then waits for it. With no layer up, an extra popstate only ends that.
  for (let i = 0; i < 2; i++) window.dispatchEvent(new PopStateEvent("popstate"));
});
afterEach(async () => {
  act(() => root?.unmount());
  act(() => {
    ui.getState().closeSettings();
    ui.getState().closeTenantSettings();
    ui.getState().closeAdmin();
  });
  await traversed();
  host?.remove();
  root = host = null;
});

describe("the scopes", () => {
  it.each([
    ["member", ["me", "agents", "connections", "reports"]],
    ["tenant_admin", ["me", "agents", "connections", "tenant", "reports"]],
    ["super_admin", ["me", "agents", "connections", "tenant", "deployment", "reports"]],
  ] as const)("shows a %s the ones the role allows", async (role, expected) => {
    await open("display", role);
    expect(scopes()).toEqual(expected);
  });

  it("follows from the page, whatever asked for it", async () => {
    await open("display");
    expect(scope()).toBe("me");
    for (const g of GROUPS) {
      for (const [key] of g.items) {
        await act(async () => ui.getState().openSettings(key));
        expect([page(), scope()]).toEqual([key, g.scope]);
      }
    }
  });

  it("opens the page last open in the scope, and its first one before that", async () => {
    await open("display");
    await pickScope("connections");
    expect(page()).toBe("git");
    await pick("mcp");
    await pickScope("me");
    expect(page()).toBe("display");
    await pickScope("connections");
    expect(page()).toBe("mcp");
    expect(ui.getState().settingsSection).toBe("mcp");
  });

  it("does not open a page that is no longer offered", async () => {
    localStorage.setItem("af-settings-scopes", JSON.stringify({ reports: "cost" }));
    costAvailable = false;
    await open("display");
    await pickScope("reports");
    expect(page()).toBe("usage");
    expect(pages()).not.toContain("cost");
  });

  const kept = () => JSON.parse(localStorage.getItem("af-settings-scopes")!) as Record<string, string>;
  // undefined: an answer that cannot be read.
  it.each([
    [true, "cost"],
    [false, "usage"],
    [undefined, "usage"],
  ])("waits for the answer on whether the page last open is offered (%s)", async (available, shows) => {
    localStorage.setItem("af-settings-scopes", JSON.stringify({ reports: "cost" }));
    let answered = () => {};
    costHeld = new Promise((resolve) => (answered = resolve));
    costAvailable = available;
    await open("display");
    await pickScope("reports");
    await act(async () => answered());
    expect([page(), scope()]).toEqual([shows, "reports"]);
    expect(kept().reports).toBe("cost");
    await pick("uptime");
    expect(kept().reports).toBe("uptime");
  });

  const wipe = (home_wipe: boolean | null) =>
    act(async () => useTenantStore.setState({ whoami: home_wipe === null ? null : ({ home_wipe } as never) }));
  it.each([
    ["before the scope is chosen", true],
    ["after it", false],
  ])("shows the first page for one that is missing, and keeps it as the last one (known %s)", async (_when, before) => {
    localStorage.setItem("af-settings-scopes", JSON.stringify({ me: "danger" }));
    await open("mcp");
    await wipe(before ? false : null);
    await pickScope("me");
    await wipe(false);
    expect([page(), scope(), kept().me]).toEqual(["display", "me", "danger"]);
    // The page is back with its answer, and the one shown for it can be chosen as itself.
    await wipe(true);
    expect(page()).toBe("danger");
    await wipe(false);
    await pick("display");
    expect(kept().me).toBe("display");
  });

  it("keeps the page a link asks for, also when it was being shown for a missing one", async () => {
    costAvailable = false;
    await open("cost");
    expect([page(), kept().reports]).toEqual(["usage", "cost"]);
    await act(async () => ui.getState().openSettings("credentials", { item: "credentials.anthropic" }));
    await act(async () => ui.getState().openSettings("usage"));
    expect([page(), kept().reports]).toEqual(["usage", "usage"]);
  });

  it("stays on the list of a phone, and a page enters", async () => {
    await open("display");
    expect(entered()).toBe(false);
    await pickScope("reports");
    expect(entered()).toBe(false);
    await pick("uptime");
    expect(entered()).toBe(true);
  });

  it("opens tenant settings and Admin on top, and stays where it is", async () => {
    await open("keys", "super_admin");
    await pickScope("tenant");
    expect(ui.getState().tenantOpen).toBe(true);
    await pickScope("deployment");
    expect(ui.getState().adminOpen).toBe(true);
    expect([ui.getState().settingsOpen, page(), scope()]).toEqual([true, "keys", "me"]);
  });

  it("opens the reports at the one last open", async () => {
    await open("display");
    await act(async () => ui.getState().openReports());
    expect([page(), scope()]).toEqual(["usage", "reports"]);
    await pick("uptime");
    await pickScope("me");
    await act(async () => ui.getState().openReports());
    expect(page()).toBe("uptime");
  });
});

describe("input that is not saved", () => {
  const typed = async () => {
    await open("tokens");
    await type(nameField(), "laptop");
  };

  const ways: [string, () => Promise<unknown>, string | null][] = [
    ["another page", () => pick("mcp"), "mcp"],
    ["another scope", () => pickScope("reports"), "usage"],
    ["a link", () => act(async () => ui.getState().openSettings("keys")), "keys"],
    ["Back to work", () => click(".settings-leave"), null],
    ["Escape", () => act(async () => void document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }))), null],
    ["browser Back", () => pressBack(), null],
  ];
  it.each(ways)("is asked about before leaving by %s", async (_name, leave, to) => {
    await typed();
    await leave();
    expect(confirmDialog()).not.toBeNull();
    expect(page()).toBe("tokens");
    await answerConfirm(false);
    await traversed();
    expect([page(), nameField().value, ui.getState().settingsOpen]).toEqual(["tokens", "laptop", true]);

    await leave();
    await answerConfirm(true);
    expect(confirmDialog()).toBeNull();
    if (to) expect(page()).toBe(to);
    else expect(q(".settings-screen")).toBeNull();
  });

  it.each(ways)("is not asked about by %s when there is none", async (_name, leave, to) => {
    await typed();
    await type(nameField(), "");
    await leave();
    expect(confirmDialog()).toBeNull();
    if (to) expect(page()).toBe(to);
    else expect(q(".settings-screen")).toBeNull();
  });

  // Without its entry the next Back would leave the Console.
  it("gets the history entry back that a Back took while it was asked about", async () => {
    await typed();
    const push = vi.spyOn(history, "pushState");
    await pressBack();
    // The screen's own, then the question's.
    expect(push).toHaveBeenCalledTimes(2);
    push.mockRestore();
    await answerConfirm(false);
  });

  it("is kept by what does not leave the page", async () => {
    await typed();
    await act(async () => ui.getState().openSettings("tokens"));
    expect(confirmDialog()).toBeNull();
    await pickScope("connections");
    expect(confirmDialog()).toBeNull();
    // The way back to the list on a phone only hides the page.
    await pick("tokens");
    await click(".settings-crumb button");
    expect(confirmDialog()).toBeNull();
    expect(entered()).toBe(false);
    expect(nameField().value).toBe("laptop");
  });
});
