// The notice that an integration app's client secret expires (#6966) opens the tenant's integration
// OAuth apps on that app's card, where the state and the link to the steps are.
import { describe, expect, it } from "vitest";
import { useSettingsUI } from "../settings/store.ts";
import { openNotificationTarget, type FleetNotification } from "./store.ts";

const notice = (payload: Record<string, unknown>): FleetNotification => ({
  seq: 1, id: "e1", kind: "oauth-secret-expiry", target: { type: "oauth-app", id: "teams" }, displayName: "Microsoft Teams",
  payload, createdAt: "2026-12-01T00:00:00Z", seen: false,
});

describe("clicking a client secret notice", () => {
  it("opens that tenant's integration apps on the app's card", async () => {
    useSettingsUI.getState().closeSettings();
    const r = await openNotificationTarget(notice({ tenantSlug: "sales", provider: "teams", state: "soon", expiresOn: "2027-01-10" }), false);
    expect(r.opened).toBe(true);
    const st = useSettingsUI.getState();
    expect([st.settingsOpen, st.settingsArea]).toEqual([true, "tenant"]);
    expect(st.tenantSection).toBe("git-oauth");
    expect(st.tenantSlugTarget).toEqual({ slug: "sales" });
    expect(st.tenantAppTarget).toEqual({ slug: "sales", provider: "teams" });
    st.closeSettings();
    expect(useSettingsUI.getState().tenantAppTarget).toBeNull();
  });

  it("about a sign-in method opens the tenant's sign-in methods on its row", async () => {
    const n = { ...notice({ tenantSlug: "sales", state: "soon" }), kind: "signin-secret-expiry", target: { type: "signin-method", id: "idp1" } };
    expect((await openNotificationTarget(n, false)).opened).toBe(true);
    const st = useSettingsUI.getState();
    expect(st.tenantSection).toBe("signin");
    expect(st.tenantSlugTarget).toEqual({ slug: "sales" });
    expect(st.tenantAppTarget).toEqual({ slug: "sales", provider: "idp1" });
    st.closeSettings();
  });

  it("without a tenant has nowhere to go", async () => {
    const r = await openNotificationTarget(notice({}), false);
    expect(r.opened).toBe(false);
    expect(useSettingsUI.getState().settingsOpen).toBe(false);
  });
});
