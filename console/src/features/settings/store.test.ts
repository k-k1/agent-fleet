import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

// store.ts (and its import chain: layout store, api client) reads localStorage at
// module load, so stub it before importing — same pattern as repoLast.test.ts.
const values = new Map<string, string>();
vi.stubGlobal("localStorage", {
  getItem: (k: string) => values.get(k) ?? null,
  setItem: (k: string, v: string) => values.set(k, v),
  removeItem: (k: string) => values.delete(k),
});
vi.stubGlobal("window", {
  matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
  fetch: vi.fn(async () => new Response()),
  addEventListener() {},
  removeEventListener() {},
});

let store: typeof import("./store.ts");
beforeAll(async () => {
  store = await import("./store.ts");
});
beforeEach(() => values.clear());

describe("settings modal — last-opened section persistence", () => {
  it("first-ever open (nothing stored) defaults to 表示 (display)", () => {
    store.useSettingsUI.getState().openSettings();
    expect(store.useSettingsUI.getState().settingsSection).toBe("display");
  });

  it("restores the last-opened section on a plain open", () => {
    store.rememberSettingsSection("github");
    store.useSettingsUI.getState().openSettings();
    expect(store.useSettingsUI.getState().settingsSection).toBe("github");
  });

  it("an explicit requested section wins over the remembered one (deep-link)", () => {
    store.rememberSettingsSection("github");
    store.useSettingsUI.getState().openSettings("awsprofiles");
    expect(store.useSettingsUI.getState().settingsSection).toBe("awsprofiles");
  });

  it("keeps the legacy connections→agents alias", () => {
    store.useSettingsUI.getState().openSettings("connections");
    expect(store.useSettingsUI.getState().settingsSection).toBe("agents");
  });

  it("rememberSettingsSection writes the section to localStorage", () => {
    store.rememberSettingsSection("tokens");
    expect(values.get("af-settings-section")).toBe("tokens");
  });
});

describe("settings modal — section:view requests", () => {
  it("splits memory:changes into the section and the view", () => {
    store.useSettingsUI.getState().openSettings("memory:changes");
    expect(store.useSettingsUI.getState().settingsSection).toBe("memory");
    expect(store.useSettingsUI.getState().settingsView).toBe("changes");
  });

  it("a plain section request carries no view, and closing drops a pending one", () => {
    store.useSettingsUI.getState().openSettings("memory:changes");
    store.useSettingsUI.getState().openSettings("memory");
    expect(store.useSettingsUI.getState().settingsView).toBeNull();
    store.useSettingsUI.getState().openSettings("memorysnapshots:targets");
    store.useSettingsUI.getState().closeSettings();
    expect(store.useSettingsUI.getState().settingsView).toBeNull();
  });

  it("remembers the view per section, independently", () => {
    store.rememberSectionView("memory", "settings");
    store.rememberSectionView("memorysnapshots", "targets");
    expect(store.lastSectionView("memory")).toBe("settings");
    expect(store.lastSectionView("memorysnapshots")).toBe("targets");
    expect(store.lastSectionView("github")).toBe("");
  });

  it("reads a corrupt stored value as nothing remembered", () => {
    values.set("af-settings-views", "{not json");
    expect(store.lastSectionView("memory")).toBe("");
    store.rememberSectionView("memory", "changes");
    expect(store.lastSectionView("memory")).toBe("changes");
  });
});

describe("tenant settings — last-opened section persistence (#1100)", () => {
  it("first-ever open (nothing stored) defaults to sign-in", () => {
    store.useSettingsUI.getState().openTenantSettings();
    expect(store.useSettingsUI.getState().tenantSection).toBe("signin");
  });

  it("restores the last-opened section on a plain open", () => {
    store.rememberTenantSection("members");
    store.useSettingsUI.getState().openTenantSettings();
    expect(store.useSettingsUI.getState().tenantSection).toBe("members");
  });

  it("an explicit requested section wins over the remembered one (deep-link)", () => {
    store.rememberTenantSection("members");
    store.useSettingsUI.getState().openTenantSettings("rules");
    expect(store.useSettingsUI.getState().tenantSection).toBe("rules");
  });

  it("remembers the picked tenant", () => {
    expect(store.lastTenantSlug()).toBe("");
    store.rememberTenantSlug("acme");
    expect(store.lastTenantSlug()).toBe("acme");
  });
});

describe("the deployment's pages — where they were left (#1100)", () => {
  it("defaults to the tenant list with nothing stored", () => {
    expect(store.lastAdminPlace()).toEqual({ root: "tenants", scope: null, scopeSection: "limits" });
  });

  it("round-trips root, open tenant and the section inside it", () => {
    store.rememberAdminPlace({ root: "egress", scope: "acme", scopeSection: "members" });
    expect(store.lastAdminPlace()).toEqual({ root: "egress", scope: "acme", scopeSection: "members" });
  });

  it("falls back to the defaults for a corrupt or partial value", () => {
    values.set("af-admin-place", "{not json");
    expect(store.lastAdminPlace()).toEqual({ root: "tenants", scope: null, scopeSection: "limits" });
    values.set("af-admin-place", JSON.stringify({ scope: 3, root: "" }));
    expect(store.lastAdminPlace()).toEqual({ root: "tenants", scope: null, scopeSection: "limits" });
  });
});

describe("settings modal — scroll target", () => {
  it("carries the requested target, and a plain open or a close drops it", () => {
    const ui = store.useSettingsUI;
    ui.getState().openSettings("claude", { target: "claude" });
    expect(ui.getState().settingsTarget).toBe("claude");
    ui.getState().openSettings("agents");
    expect(ui.getState().settingsTarget).toBeNull();
    ui.getState().openSettings("codex", { target: "codex" });
    ui.getState().closeSettings();
    expect(ui.getState().settingsTarget).toBeNull();
  });

  it("leads the pages that held every agent's card to the page of the agent asked for", () => {
    const at = (section: string, target?: string) => {
      store.useSettingsUI.getState().openSettings(section, target ? { target } : undefined);
      const { settingsSection, settingsTarget } = store.useSettingsUI.getState();
      return [settingsSection, settingsTarget];
    };
    // Its card on Agents held the behaviour; its card on the page "credentials", the sign-in.
    expect(at("agents", "codex")).toEqual(["codex", "behavior"]);
    expect(at("credentials", "codex")).toEqual(["codex", "codex"]);
    // What several agents can use has a page too, and only opencode reads the other keys.
    for (const id of ["anthropic", "openai", "google", "amazon-bedrock", "af-engine"]) expect(at("credentials", id)).toEqual([id, id]);
    expect(at("credentials", "provider-keys")).toEqual(["opencode", "provider-keys"]);
    // The page "credentials" itself is gone; a request that names nothing known opens the list of agents.
    expect(at("credentials")).toEqual(["agents", null]);
    expect(at("credentials", "shell")).toEqual(["agents", null]);
    expect(at("agents")).toEqual(["agents", null]);
    expect(at("connections")).toEqual(["agents", null]);
  });
});

describe("settings screen — closing it to show something else", () => {
  const ui = () => store.useSettingsUI.getState();

  it("does what follows only once the screen may close", async () => {
    const go = vi.fn(() => expect(ui().settingsOpen).toBe(false));
    ui().openSettings("display");
    let answer = (_leave: boolean) => {};
    const off = store.guardSettingsLeave(() => new Promise<boolean>((resolve) => (answer = resolve)));
    ui().closeSettingsThen(go);
    expect(go).not.toHaveBeenCalled();
    answer(false);
    await Promise.resolve();
    expect([go.mock.calls.length, ui().settingsOpen]).toEqual([0, true]);
    ui().closeSettingsThen(go);
    answer(true);
    await Promise.resolve();
    expect([go.mock.calls.length, ui().settingsOpen]).toEqual([1, false]);
    off();
    // Closed already, or nothing to lose: in the same tick.
    ui().closeSettingsThen(go);
    expect(go).toHaveBeenCalledTimes(2);
  });

  // A statement after closeSettings() runs even when the member stays on the page.
  it("closeSettings() is called by the screen alone; everything else gives what follows to closeSettingsThen", () => {
    const src = fileURLToPath(new URL("../..", import.meta.url));
    const files = (readdirSync(src, { recursive: true }) as string[]).filter((f) => /\.tsx?$/.test(f) && !/\.test\.tsx?$/.test(f));
    const callers = files.filter((f) => /\bcloseSettings\(\)(?! \{|:)/.test(readFileSync(join(src, f), "utf8").replace(/\/\/.*|\/\*[\s\S]*?\*\//g, "")));
    expect(callers).toEqual([join("features", "settings", "SettingsScreen.tsx")]);
  });
});
