import { beforeEach, describe, expect, it } from "vitest";
import { MEMORY_SECTION, MEMORY_VIEWS } from "../memory/MemoryTab.tsx";
import { SNAPSHOTS_SECTION, SNAPSHOT_VIEWS } from "../memory/MemorySnapshotsTab.tsx";
import { useSettingsUI } from "../store.ts";
import { SETTINGS_ITEMS } from "./index.ts";
import { DEPLOYMENT_ITEMS, DEPLOYMENT_SECTIONS } from "./deployment.ts";
import { openSettingsItem, orgItemOf, orgPageId, settingsItemOf } from "./link.ts";
import { parseSettingsLink } from "./linkUrl.ts";
import { TENANT_ITEMS, TENANT_SECTIONS } from "./tenant.ts";

const VIEWS: Record<string, readonly string[]> = { [MEMORY_SECTION]: MEMORY_VIEWS, [SNAPSHOTS_SECTION]: SNAPSHOT_VIEWS };

beforeEach(() => {
  localStorage.clear();
  useSettingsUI.getState().closeSettings();
  useSettingsUI.getState().closeAdmin();
});

describe("the settings list, for links", () => {
  it("names a view its page has, for every item on a page with views", () => {
    // memorysnapshots.now is above the views.
    const wrong = SETTINGS_ITEMS.filter((i) => (VIEWS[i.section] ? !VIEWS[i.section].includes(i.view ?? "") : i.view !== undefined));
    expect(wrong.map((i) => i.id)).toEqual(["memorysnapshots.now"]);
  });

  it("names what an item depends on by an item of the same page, without a loop", () => {
    for (const i of SETTINGS_ITEMS) {
      const seen = new Set([i.id]);
      for (let n = i.needs; n; n = settingsItemOf(n)?.needs) {
        expect(settingsItemOf(n)?.section, `${i.id} needs ${n}`).toBe(i.section);
        expect(seen.has(n), `${i.id} depends on itself`).toBe(false);
        seen.add(n);
      }
    }
  });
});

describe("openSettingsItem", () => {
  const state = () => useSettingsUI.getState();

  it("opens the item's page and view and asks for the item", () => {
    openSettingsItem("memorysnapshots.transfer");
    expect(state()).toMatchObject({ settingsOpen: true, settingsSection: "memorysnapshots", settingsView: "transfer", settingsItem: { id: "memorysnapshots.transfer" } });
  });

  it("opens the page an unknown id names", () => {
    openSettingsItem("agents.codex.gone");
    expect(state()).toMatchObject({ settingsOpen: true, settingsSection: "agents", settingsItem: { id: "agents.codex.gone" } });
  });

  it("opens Settings for an id that names no page", () => {
    openSettingsItem("nonsense");
    expect(state()).toMatchObject({ settingsOpen: true, settingsItem: { id: "nonsense" } });
  });

  it("is dropped by a later open that asks for no item", () => {
    openSettingsItem("display.theme");
    state().openSettings("chat");
    expect(state().settingsItem).toBeNull();
  });
});

describe("openSettingsItem for tenant settings and Admin", () => {
  const state = () => useSettingsUI.getState();
  const open = () => ({ screen: state().settingsOpen && state().settingsArea, admin: state().adminOpen });

  it("opens each item in the place that draws it, on its page and view", () => {
    for (const i of [...TENANT_ITEMS, ...DEPLOYMENT_ITEMS]) {
      openSettingsItem(i.id, "sales");
      const admin = i.scope === "deployment" || !!i.adminOnly;
      expect(open(), i.id).toEqual({ screen: !admin && "tenant", admin });
      expect(state().orgItem, i.id).toEqual({
        id: i.id, scope: i.scope, dialog: admin ? "admin" : "tenant", section: i.section, view: i.view, slug: i.scope === "tenant" ? "sales" : "",
      });
      state().closeSettings();
      state().closeAdmin();
      expect(state().orgItem).toBeNull();
    }
  });

  it("knows each page by an address that no item has", () => {
    const items = new Set([...TENANT_ITEMS, ...DEPLOYMENT_ITEMS].map((i) => i.id));
    for (const [scope, sections] of [["tenant", TENANT_SECTIONS], ["deployment", DEPLOYMENT_SECTIONS]] as const) {
      for (const s of sections) {
        const id = orgPageId(scope, s.key);
        expect(items.has(id), id).toBe(false);
        expect(orgItemOf(id), id).toMatchObject({ scope, section: s.key, page: true });
        // The dialog compares what it is given, so it has to be the same one each time.
        expect(orgItemOf(id)).toBe(orgItemOf(id));
      }
    }
  });

  it("opens the page an unknown id names, and the last one for an id that names none", () => {
    openSettingsItem("tenant.mcp.gone");
    expect(state()).toMatchObject({ settingsArea: "tenant", tenantSection: "mcp", orgItem: { section: "mcp", slug: "" } });
    openSettingsItem("deployment.nonsense");
    expect(state()).toMatchObject({ adminOpen: true, orgItem: { section: "" } });
  });

  it("is dropped by a later open of the same place, and by no other", () => {
    openSettingsItem("tenant.mcp.servers");
    state().openAdmin();
    expect(state().orgItem?.id).toBe("tenant.mcp.servers");
    state().closeAdmin();
    state().openSettings("chat");
    expect(state().orgItem).toBeNull();
    openSettingsItem("tenant.mcp.servers");
    state().openTenantSettings("signin");
    expect(state().orgItem).toBeNull();
    openSettingsItem("deployment.tts.engine");
    state().openTenantSettings("signin");
    state().openSettings("chat");
    expect(state().orgItem?.id).toBe("deployment.tts.engine");
    state().openAdmin();
    expect(state().orgItem).toBeNull();
  });
});

describe("parseSettingsLink", () => {
  it("takes its own parameter and leaves the rest", () => {
    expect(parseSettingsLink("?tenant=a&settings=display.theme&mcp_oauth=ok")).toEqual({ id: "display.theme", tenant: "", rest: "?tenant=a&mcp_oauth=ok" });
    expect(parseSettingsLink("?settings=display.theme")).toEqual({ id: "display.theme", tenant: "", rest: "" });
    expect(parseSettingsLink("?tenant=a")).toBeNull();
  });

  it("takes the tenant with an item of a tenant, and only then", () => {
    expect(parseSettingsLink("?tenant=a&settings=tenant.mcp.servers&x=1")).toEqual({ id: "tenant.mcp.servers", tenant: "a", rest: "?x=1" });
    expect(parseSettingsLink("?settings=tenant.mcp.servers")).toEqual({ id: "tenant.mcp.servers", tenant: "", rest: "" });
    expect(parseSettingsLink("?tenant=a&settings=deployment.tts.engine")).toEqual({ id: "deployment.tts.engine", tenant: "", rest: "?tenant=a" });
  });
});
