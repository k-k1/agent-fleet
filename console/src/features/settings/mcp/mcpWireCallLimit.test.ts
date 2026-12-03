// The per-member daily call limit of a tenant-distributed OAuth server (ADR 0149 decision 5). The
// control plane refuses a limit outside 1..1,000,000,000 and a limit on any other server, so the
// form must not offer to save one either.
import { describe, expect, it } from "vitest";
import { bodyOfTenant, emptyTenantForm, MAX_DAILY_CALL_LIMIT, tenantCallLimit, tenantFormOf, tenantFormValid } from "./mcpWire.ts";

const base = { ...emptyTenantForm(), name: "gmail", url: "https://gmailmcp.googleapis.com/mcp/v1", auth: "oauth" as const };
const row = {
  id: "t1", name: "gmail", transport: "http" as const, url: base.url, enabled: true,
  targets: { assistant: true, session: true }, auth: "oauth" as const,
};

describe("tenant daily call limit", () => {
  it("sends the typed limit, and 0 for an empty field", () => {
    expect(bodyOfTenant({ ...base, dailyCallLimit: " 250 " }, "sales").daily_call_limit).toBe(250);
    expect(bodyOfTenant({ ...base, dailyCallLimit: "" }, "sales").daily_call_limit).toBe(0);
    expect(tenantFormValid({ ...base, dailyCallLimit: "250" })).toBe(true);
    expect(tenantFormValid({ ...base, dailyCallLimit: "" })).toBe(true);
  });

  it("refuses what the control plane refuses", () => {
    for (const typed of ["0", "-1", "1.5", "1e3", "abc", String(MAX_DAILY_CALL_LIMIT + 1)]) {
      expect([typed, tenantCallLimit({ ...base, dailyCallLimit: typed })]).toEqual([typed, undefined]);
      expect([typed, tenantFormValid({ ...base, dailyCallLimit: typed })]).toEqual([typed, false]);
    }
    expect(tenantCallLimit({ ...base, dailyCallLimit: String(MAX_DAILY_CALL_LIMIT) })).toBe(MAX_DAILY_CALL_LIMIT);
  });

  it("never sends a limit for a server that is not OAuth", () => {
    for (const auth of ["none", "bearer", "headers"] as const) {
      const f = { ...base, auth, token: "t", headers: [{ k: "X-Key", v: "v" }], dailyCallLimit: "abc" };
      expect("daily_call_limit" in bodyOfTenant(f, "sales")).toBe(false);
      expect(tenantCallLimit(f)).toBe(0);
    }
  });

  it("reads a stored limit back, and none as empty", () => {
    const f = tenantFormOf({ ...row, daily_call_limit: 40, revision: 3 });
    expect(f.dailyCallLimit).toBe("40");
    expect(bodyOfTenant(f, "sales").daily_call_limit).toBe(40);
    expect(tenantFormOf(row).dailyCallLimit).toBe("");
    expect(tenantFormOf({ ...row, auth: undefined, daily_call_limit: 40 }).dailyCallLimit).toBe("");
  });
});
