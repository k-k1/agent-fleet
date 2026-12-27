// A notice about an integration app's client secret (#6966) scrolls to that app's card in the real
// tenant dialog: with the personal settings open, with another tenant's cards on screen, and with
// the card itself on screen but read before what the notice is about.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, useRef } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
vi.mock("../../core/api/client.ts", () => ({
  api: (...args: unknown[]) => api(...args),
  apiJSON: () => Promise.resolve({}),
  raw: () => Promise.resolve(new Response("")),
  rawJSON: () => Promise.resolve(new Response("")),
  errText: (e: { message?: string }) => e?.message || "",
  rel: (p: string) => p,
  getTenant: () => "",
  getUser: () => "",
  setTenant: () => {},
  setUser: () => {},
  isTransientErr: () => false,
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));

import { TenantDialog } from "./TenantDialog.tsx";
import { useSettingsTarget } from "./parts/useSettingsTarget.ts";
import { ConfirmProvider } from "../../ui/ConfirmProvider.tsx";
import { useSettingsUI } from "./store.ts";
import { t } from "../../lib/i18n/index.ts";

const tenant = (slug: string) => ({ slug, name: slug, allowed_providers: "", auto_join_domains: "", allowed_domains: "" });
const card = (slug: string, state?: string) => ({
  provider: "teams", client_id: `app-of-${slug}`, directory_id: "d", has_secret: true, needs_secret: true,
  secret_can_expire: true, secret_expires_on: "2027-01-10", secret_state: state,
});

// The personal settings' Agents section, as far as this is concerned: it takes any settingsTarget.
function PersonalSettings() {
  const ref = useRef<HTMLDivElement>(null);
  useSettingsTarget(ref, true);
  return <div ref={ref} />;
}

let root: Root | null = null;
let host: HTMLDivElement | null = null;
let state: string | undefined;
let failing: "" | "cannot be read" | "comes from an older control plane" | "does not answer" = "";
const scrolled: string[] = [];

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};
const open = async (slug: string) => {
  await act(async () => useSettingsUI.getState().openTenantSettings("git-oauth", { slug, app: "teams" }));
  await flush();
};
const mount = async () => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => root!.render(<ConfirmProvider><PersonalSettings /><TenantDialog /></ConfirmProvider>));
  await flush();
};

beforeEach(() => {
  localStorage.clear();
  state = undefined;
  failing = "";
  scrolled.length = 0;
  Element.prototype.scrollIntoView = function (this: Element) {
    // The dialog keeps its chosen rail item in sight too; only the cards are counted here.
    if (this.classList.contains("settings-rail-item")) return;
    const id = this.querySelector<HTMLInputElement>('input[type="text"]')?.value ?? "";
    scrolled.push(id + (this.querySelector(".admin-hint--warn a") ? " marked" : ""));
  };
  api.mockReset();
  api.mockImplementation((path: string, opts?: RequestInit) => {
    if (path === "api/admin/tenants") return Promise.resolve({ tenants: [tenant("acme"), tenant("beta")], super_admin: false });
    const m = /^api\/admin\/tenants\/([^/]+)\/git-oauth$/.exec(path);
    if (m && failing === "cannot be read") return Promise.resolve({ error: { code: "unavailable", status: 503 } });
    if (m && failing === "comes from an older control plane")
      return Promise.resolve({ providers: [{ ...card(m[1]), secret_can_expire: undefined, secret_expires_on: undefined }] });
    if (m && failing === "does not answer")
      return new Promise((_, no) => opts?.signal?.addEventListener("abort", () => no(new Error("aborted"))));
    if (m) return Promise.resolve({ providers: [card(m[1], state)] });
    return Promise.resolve({});
  });
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  useSettingsUI.getState().closeTenantSettings();
});

describe("TenantDialog opened from a client secret notice", () => {
  it("scrolls to the card, which the personal settings leave alone", async () => {
    useSettingsUI.getState().openTenantSettings("git-oauth", { slug: "beta", app: "teams" });
    await mount();
    expect(scrolled).toEqual(["app-of-beta"]);
    expect(useSettingsUI.getState().tenantAppTarget).toBeNull();
  });

  it("goes to the other tenant's card, not the one on screen", async () => {
    await mount();
    await open("acme");
    scrolled.length = 0;
    await open("beta");
    expect(scrolled).toEqual(["app-of-beta"]);
  });

  it("reads the list again for a card already on screen", async () => {
    await mount();
    await open("acme");
    state = "refused";
    scrolled.length = 0;
    await open("acme");
    expect(scrolled).toEqual(["app-of-acme marked"]);
  });

  it("keeps the date being edited while an older control plane answers a notice", async () => {
    await mount();
    await open("acme");
    const field = () => document.querySelector<HTMLInputElement>('input[type="date"]');
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field(), "2027-06-30");
      field()!.dispatchEvent(new Event("input", { bubbles: true }));
    });
    scrolled.length = 0;
    vi.useFakeTimers();
    try {
      failing = "comes from an older control plane";
      await open("acme");
      expect(field()?.value).toBe("2027-06-30");
      failing = "";
      await act(async () => { await vi.advanceTimersByTimeAsync(2_000); });
      await flush();
      expect(field()?.value).toBe("2027-06-30");
      expect(scrolled).toEqual(["app-of-acme"]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("shows an older control plane's cards when there are none yet", async () => {
    const answer = api.getMockImplementation()!;
    let reads = 0;
    api.mockImplementation((path: string, opts?: RequestInit) => {
      if (path.endsWith("/git-oauth")) failing = ++reads === 1 ? "cannot be read" : "comes from an older control plane";
      return answer(path, opts);
    });
    useSettingsUI.getState().openTenantSettings("git-oauth", { slug: "acme", app: "teams" });
    await mount();
    expect(document.querySelector('[data-settings-target="teams"]')).not.toBeNull();
    expect(useSettingsUI.getState().tenantAppTarget).not.toBeNull();
  });

  // Both of the mount's reads can answer before the first one is drawn.
  it("turns an older control plane's list down before the cards are drawn", async () => {
    const answer = api.getMockImplementation()!;
    let reads = 0;
    api.mockImplementation((path: string, opts?: RequestInit) => {
      if (path.endsWith("/git-oauth")) failing = ++reads === 1 ? "" : "comes from an older control plane";
      return answer(path, opts);
    });
    useSettingsUI.getState().openTenantSettings("git-oauth", { slug: "acme", app: "teams" });
    await mount();
    expect(reads).toBe(2);
    expect(document.querySelector('input[type="date"]')).not.toBeNull();
  });

  // A turned-down list must not count as shown, or what was asked for before it is thrown away.
  it("shows a read begun before the list it turned down", async () => {
    await mount();
    await open("acme");
    let release: (() => void) | undefined;
    api.mockImplementationOnce(
      () => new Promise((ok) => { release = () => ok({ providers: [{ ...card("acme"), client_id: "replaced" }] }); }),
    );
    const remove = [...document.querySelectorAll("button")].find((b) => b.textContent === t("tenant.git_oauth_remove"))!;
    await act(async () => remove.click());
    await flush();
    expect(release).toBeDefined();
    failing = "comes from an older control plane";
    await open("acme");
    await act(async () => release!());
    await flush();
    expect(document.querySelector<HTMLInputElement>('[data-settings-target="teams"] input[type="text"]')?.value).toBe("replaced");
  });

  it.each([
    ["cannot be read", 2_000],
    ["comes from an older control plane", 2_000],
    ["does not answer", 17_000],
  ] as const)("tries again when the list %s", async (how, wait) => {
    await mount();
    await open("acme");
    state = "refused";
    scrolled.length = 0;
    vi.useFakeTimers();
    try {
      failing = how;
      await open("acme");
      expect(scrolled).toEqual([]);
      expect(useSettingsUI.getState().tenantAppTarget).not.toBeNull();
      failing = "";
      await act(async () => { await vi.advanceTimersByTimeAsync(wait); });
      await flush();
      expect(scrolled).toEqual(["app-of-acme marked"]);
    } finally {
      vi.useRealTimers();
    }
  });
});
