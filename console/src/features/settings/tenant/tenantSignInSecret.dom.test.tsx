// The expiry date of a sign-in method's client secret (#7002): which day is shown, which is sent and
// for which secret, what the row says, and that a notice opens the row.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const { api, apiJSON, toast } = vi.hoisted(() => ({ api: vi.fn(), apiJSON: vi.fn(), toast: vi.fn() }));
vi.mock("../../../core/api/client.ts", () => ({
  api: (...args: unknown[]) => api(...args),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
  errText: (e: { code?: string }) => e?.code || "",
  rel: (p: string) => p,
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));

import { t } from "../../../lib/i18n/index.ts";
import { useSettingsUI } from "../store.ts";
import { SignInMethodRegister, TenantSignInMethods } from "./tenantSignInMethods.tsx";

const ENTRA = {
  id: "idp1",
  name: "entra",
  tenant_slug: "acme",
  provider_id: "t:acme:entra",
  kind: "oidc",
  issuer: "https://login.microsoftonline.com/guid/v2.0",
  client_id: "cid",
  trust: "issuer",
  allowed_domains: "@acme.co.jp",
  status: "active",
  usable: true,
  has_secret: true,
  secret_rev: "rev-1",
};

let root: Root | null = null;
let host: HTMLDivElement;

const serve = (...rows: object[]) =>
  api.mockImplementation((path: string) => Promise.resolve({ providers: path === "api/admin/providers" ? [] : rows }));

async function mount(node: React.ReactNode = <TenantSignInMethods slug="acme" isSuper={false} tenant={null} />) {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => root!.render(node));
}

const button = (label: string) => [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === label)!;
const click = (label: string) => act(async () => button(label).click());
const dateField = () => host.querySelector<HTMLInputElement>('input[type="date"]');
const secretField = () => host.querySelector<HTMLInputElement>('input[type="password"]')!;
const type = (el: HTMLInputElement, value: string) =>
  act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
const sent = () => apiJSON.mock.calls.at(-1)![2] as Record<string, unknown>;

beforeEach(() => {
  api.mockReset();
  apiJSON.mockReset();
  toast.mockReset();
});
afterEach(() => {
  act(() => root?.unmount());
  host.remove();
  act(() => useSettingsUI.getState().closeTenantSettings());
});

describe("the expiry date on a sign-in method's form", () => {
  it("is sent only when touched, and names the secret it is for", async () => {
    serve({ ...ENTRA, secret_expires_on: "2027-06-01" });
    await mount();
    await click(t("mcp.edit"));
    expect(dateField()!.value).toBe("2027-06-01");
    apiJSON.mockResolvedValue({ ...ENTRA, secret_expires_on: "2027-06-01" });
    await click(t("common.save"));
    expect(sent()).not.toHaveProperty("secret_expires_on");
    expect(sent()).not.toHaveProperty("secret_rev");

    await click(t("mcp.edit"));
    await type(dateField()!, "2027-07-01");
    apiJSON.mockResolvedValue({ ...ENTRA, secret_expires_on: "2027-07-01" });
    await click(t("common.save"));
    expect(sent()).toMatchObject({ secret_expires_on: "2027-07-01", secret_rev: "rev-1", client_secret: "" });
    expect(toast).not.toHaveBeenCalled();
  });

  it("starts empty for a new secret and does not outlive one taken back", async () => {
    serve({ ...ENTRA, secret_expires_on: "2027-06-01" });
    await mount();
    await click(t("mcp.edit"));
    await type(secretField(), "new");
    expect(dateField()!.value).toBe("");
    expect(host.textContent).toContain(t("tenant.git_oauth_secret_expires_new"));
    await type(dateField()!, "2029-01-01");
    await type(secretField(), "");
    expect(dateField()!.value).toBe("2027-06-01");
    await type(secretField(), "newer");
    expect(dateField()!.value).toBe("");
    await type(dateField()!, "2029-02-01");
    apiJSON.mockResolvedValue({ ...ENTRA, secret_expires_on: "2029-02-01" });
    await click(t("common.save"));
    expect(sent()).toMatchObject({ secret_expires_on: "2029-02-01", client_secret: "newer" });
    expect(sent()).not.toHaveProperty("secret_rev");
  });

  it("is not asked for a GitHub organization", async () => {
    serve({ ...ENTRA, kind: "github", issuer: "https://github.com", allowed_orgs: "acme" });
    await mount();
    await click(t("mcp.edit"));
    expect(dateField()).toBeNull();
    apiJSON.mockResolvedValue({});
    await click(t("common.save"));
    expect(sent()).not.toHaveProperty("secret_expires_on");
  });

  it("is dropped when the method becomes a GitHub organization", async () => {
    serve(ENTRA);
    await mount();
    await click(t("mcp.edit"));
    await type(dateField()!, "2027-07-01");
    const kind = [...host.querySelectorAll("select")].find((s) => s.querySelector('option[value="github"]'))!;
    await act(async () => {
      kind.value = "github";
      kind.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await type([...host.querySelectorAll("input")].find((i) => i.placeholder.includes("acme") && i.value === "")!, "acme");
    apiJSON.mockResolvedValue({ id: "idp1", name: "entra", kind: "github" });
    await click(t("common.save"));
    expect(sent()).toMatchObject({ kind: "github" });
    expect(sent()).not.toHaveProperty("secret_expires_on");
    expect(toast).not.toHaveBeenCalled();
  });

  it("shows the day of the secret stored now when another one replaced it, and keeps the rest", async () => {
    serve({ ...ENTRA, secret_expires_on: "2027-06-01" });
    await mount();
    await click(t("mcp.edit"));
    await type(dateField()!, "2027-07-01");
    const name = host.querySelector<HTMLInputElement>('input[placeholder="entra"]')!;
    await type(name, "entra2");
    serve({ ...ENTRA, secret_expires_on: "2029-06-01", secret_rev: "rev-2" });
    apiJSON.mockResolvedValue({ error: { code: "secret_changed", message: "changed" } });
    await click(t("common.save"));
    expect(toast).toHaveBeenCalledWith("secret_changed");
    expect(dateField()!.value).toBe("2029-06-01");
    expect(host.querySelector<HTMLInputElement>('input[placeholder="entra"]')!.value).toBe("entra2");
    await type(dateField()!, "2029-07-01");
    await click(t("common.save"));
    expect(sent()).toMatchObject({ secret_expires_on: "2029-07-01", secret_rev: "rev-2" });
  });

  it("says so when the control plane did not store the day, and refuses a half-typed one", async () => {
    serve(ENTRA);
    await mount();
    await click(t("mcp.edit"));
    Object.defineProperty(dateField()!, "validity", { configurable: true, value: { badInput: true } });
    await click(t("common.save"));
    expect(apiJSON).not.toHaveBeenCalled();
    expect(toast).toHaveBeenCalledWith(t("err.bad_secret_expires_on"), { kind: "warn" });
    Object.defineProperty(dateField()!, "validity", { configurable: true, value: { badInput: false } });
    await type(dateField()!, "2027-07-01");
    apiJSON.mockResolvedValue({ id: "idp1", name: "entra" });
    await click(t("common.save"));
    expect(toast).toHaveBeenCalledWith(t("tenant.git_oauth_secret_expires_not_saved"), { kind: "warn" });
  });

  it("says so when an older control plane did not clear the day either", async () => {
    serve({ ...ENTRA, secret_expires_on: "2027-06-01" });
    await mount();
    for (const [answer, warned] of [
      [{ ...ENTRA }, false],
      [{ id: "idp1", name: "entra" }, true],
    ] as const) {
      toast.mockReset();
      await click(t("mcp.edit"));
      await type(dateField()!, "");
      apiJSON.mockResolvedValue(answer);
      await click(t("common.save"));
      expect(sent()).toMatchObject({ secret_expires_on: "", secret_rev: "rev-1" });
      expect(toast.mock.calls.length > 0).toBe(warned);
    }
  });
});

describe("a sign-in method's row", () => {
  it.each(["soon", "expired", "refused"] as const)("marks a secret that is %s and links to the steps", async (state) => {
    serve({ ...ENTRA, secret_expires_on: "2027-01-10", secret_state: state });
    const want = t(`admin.idp_secret_${state}`, { date: "2027-01-10" });
    await mount();
    const note = host.querySelector(".adm-mcp-row .admin-hint--warn")!;
    expect(note.textContent).toContain(want);
    expect(note.querySelector("a")!.href).toContain("admin/access/signin-methods");
    // The deployment administrator's list too: the tenant's own may be locked out.
    act(() => root!.unmount());
    host.remove();
    await mount(<SignInMethodRegister />);
    expect(host.querySelector(".admin-hint--warn")!.textContent).toContain(want);
  });

  it("asks for the missing day only where secrets expire and the control plane knows of it", async () => {
    const unknown = t("tenant.git_oauth_secret_expires_unknown");
    const { secret_rev: _, ...older } = ENTRA;
    for (const [row, said] of [
      [ENTRA, true],
      [{ ...ENTRA, issuer: "https://contoso.ciamlogin.com/guid/v2.0" }, true],
      [{ ...ENTRA, secret_expires_on: "2029-01-01" }, false],
      [{ ...ENTRA, issuer: "https://acme.okta.com" }, false],
      [{ ...ENTRA, issuer: "https://login.microsoftonline.com.example.net/x" }, false],
      [older, false],
    ] as const) {
      serve(row);
      await mount();
      expect(host.textContent!.includes(unknown), JSON.stringify(row)).toBe(said);
      act(() => root!.unmount());
      host.remove();
    }
  });
});

describe("a notice about a sign-in method", () => {
  it("reads the rows again and brings the method's row into view", async () => {
    serve(ENTRA);
    await mount();
    expect(host.querySelector(".admin-hint--warn")).toBeNull();
    serve({ ...ENTRA, secret_expires_on: "2027-01-10", secret_state: "expired" });
    const into = vi.fn();
    Element.prototype.scrollIntoView = into;
    await act(async () => useSettingsUI.getState().openTenantSettings("signin", { slug: "other", app: "idp1" }));
    expect(into).not.toHaveBeenCalled();
    await act(async () => useSettingsUI.getState().openTenantSettings("signin", { slug: "acme", app: "idp1" }));
    expect(into.mock.contexts).toEqual([host.querySelector('[data-settings-target="idp1"]')]);
    expect(host.querySelector(".admin-hint--warn")).not.toBeNull();
    expect(useSettingsUI.getState().tenantAppTarget).toBeNull();
  });

  it("tries again when the rows cannot be read, and keeps those shown", async () => {
    vi.useFakeTimers();
    try {
      serve(ENTRA);
      await mount();
      const into = vi.fn();
      Element.prototype.scrollIntoView = into;
      const row = () => host.querySelector('[data-settings-target="idp1"]');
      api.mockRejectedValue(new Error("network"));
      await act(async () => useSettingsUI.getState().openTenantSettings("signin", { slug: "acme", app: "idp1" }));
      api.mockResolvedValue({ error: { code: "internal", message: "x" } });
      await act(async () => vi.advanceTimersByTimeAsync(2_000));
      expect(row()).not.toBeNull();
      expect(into).not.toHaveBeenCalled();
      expect(useSettingsUI.getState().tenantAppTarget).not.toBeNull();
      serve(ENTRA);
      await act(async () => vi.advanceTimersByTimeAsync(4_000));
      expect(into.mock.contexts).toEqual([row()]);
      expect(useSettingsUI.getState().tenantAppTarget).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });
});
