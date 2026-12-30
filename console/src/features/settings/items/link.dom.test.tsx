import { beforeEach, describe, expect, it } from "vitest";
import { MEMORY_SECTION, MEMORY_VIEWS } from "../memory/MemoryTab.tsx";
import { SNAPSHOTS_SECTION, SNAPSHOT_VIEWS } from "../memory/MemorySnapshotsTab.tsx";
import { useSettingsUI } from "../store.ts";
import { SETTINGS_ITEMS } from "./index.ts";
import { openSettingsItem, parseSettingsLink, settingsItemOf } from "./link.ts";

const VIEWS: Record<string, readonly string[]> = { [MEMORY_SECTION]: MEMORY_VIEWS, [SNAPSHOTS_SECTION]: SNAPSHOT_VIEWS };

beforeEach(() => useSettingsUI.getState().closeSettings());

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

describe("parseSettingsLink", () => {
  it("takes its own parameter and leaves the rest", () => {
    expect(parseSettingsLink("?tenant=a&settings=display.theme&mcp_oauth=ok")).toEqual({ id: "display.theme", rest: "?tenant=a&mcp_oauth=ok" });
    expect(parseSettingsLink("?settings=display.theme")).toEqual({ id: "display.theme", rest: "" });
    expect(parseSettingsLink("?tenant=a")).toBeNull();
  });
});
