// The MCP catalog's deleted-version notice (ADR 0150, #6081 part 5b) opens the tenant's MCP servers,
// where the pinned rows show the deletion and offer adopting a newer version.
import { describe, expect, it } from "vitest";
import { useSettingsUI } from "../settings/store.ts";
import { openNotificationTarget, type FleetNotification } from "./store.ts";

const notice = (payload: Record<string, unknown>): FleetNotification => ({
  seq: 1, id: "e1", kind: "mcp-catalog-version-deleted", target: { type: "mcp-catalog-version", id: "v1" }, displayName: "",
  payload, createdAt: "2026-12-01T00:00:00Z", seen: false,
});

describe("clicking a deleted catalog version notice", () => {
  it("opens that tenant's MCP section, with no member", async () => {
    useSettingsUI.getState().closeSettings();
    const r = await openNotificationTarget(notice({ tenantSlug: "sales", name: "com.example/mcp", version: "1.0.0" }), false);
    expect(r.opened).toBe(true);
    const st = useSettingsUI.getState();
    expect([st.settingsOpen, st.settingsArea]).toEqual([true, "tenant"]);
    expect(st.tenantSection).toBe("mcp");
    expect(st.tenantSlugTarget).toEqual({ slug: "sales" });
    expect(st.tenantMemberTarget).toBeNull();
    st.closeSettings();
    expect(useSettingsUI.getState().tenantSlugTarget).toBeNull();
  });

  it("without a tenant has nowhere to go", async () => {
    useSettingsUI.getState().closeSettings();
    const r = await openNotificationTarget(notice({ name: "com.example/mcp" }), false);
    expect(r.opened).toBe(false);
    expect(useSettingsUI.getState().settingsOpen).toBe(false);
  });
});
