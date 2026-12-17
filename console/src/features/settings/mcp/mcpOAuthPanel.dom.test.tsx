// The OAuth row (ADR 0119 P2): the four states, Sign in from the row and from the
// connection-test report, the client-id entry, the DCR retry, Disconnect with a confirm, the
// Authentication selector, and the return from the authorization server.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";

const calls: { path: string; method: string; body?: any }[] = [];
let replies: Record<string, (body: any) => any> = {};
const confirmAnswer = { value: true };
const toasts: string[] = [];
// The kind each toast was raised with (undefined = the provider's default, an error), parallel to `toasts`.
const toastKinds: (string | undefined)[] = [];
// Chronological log of window.open and API calls, to assert what happens inside the click.
const order: string[] = [];

vi.mock("../../../core/api/client.ts", async () => {
  const actual = await vi.importActual<any>("../../../core/api/client.ts");
  const route = async (path: string, method: string, body?: any) => {
    calls.push({ path, method, body });
    order.push(method + " " + path);
    const key = method + " " + path;
    const f = replies[key];
    if (!f) throw new Error("unexpected call " + key);
    return f(body);
  };
  return {
    ...actual,
    api: (path: string) => route(path, "GET"),
    apiJSON: (path: string, method: string, body?: unknown) => route(path, method, body),
  };
});
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => async () => confirmAnswer.value }));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => (m: string, o?: { kind?: string }) => void (toasts.push(m), toastKinds.push(o?.kind)) }));

import { OAuthPanel, useOAuthFlow } from "./mcpOAuthPanel.tsx";
import { ServerRow, ProbeView } from "./mcpServerRow.tsx";
import { ServerForm } from "./mcpServerForm.tsx";
import { McpAdminForm } from "./mcpAdmin.tsx";
import { McpOAuthReturn } from "./McpOAuthReturn.tsx";
import { emptyForm, emptyTenantForm, bodyOf, bodyOfTenant } from "./mcpWire.ts";
import { EXCHANGE_RECHECK_MS } from "./mcpOAuth.ts";
import type { Form, McpServer, ProbeResult, TenantForm } from "./mcpWire.ts";
import { useSettingsUI } from "../store.ts";
import { setLocale } from "../../../lib/i18n/index.ts";

let root: Root | null = null;
let host: HTMLDivElement | null = null;
const assign = vi.fn();
// The blank tab window.open hands back; the authorization URL is set on it after the start call.
let tab: { closed: boolean; close: ReturnType<typeof vi.fn>; location: { href: string }; opener: unknown };
let openTab: ReturnType<typeof vi.fn>;

beforeEach(() => {
  calls.length = 0;
  replies = {};
  toasts.length = toastKinds.length = 0;
  confirmAnswer.value = true;
  assign.mockReset();
  tab = { closed: false, close: vi.fn(), location: { href: "" }, opener: {} };
  order.length = 0;
  openTab = vi.fn(() => {
    order.push("open");
    return tab;
  });
  vi.stubGlobal("open", openTab);
  sessionStorage.clear();
  vi.stubGlobal("location", { ...window.location, assign, search: "", pathname: "/", hash: "" });
});
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = host = null;
  vi.unstubAllGlobals();
  setLocale("ja");
});

const server = (over: Partial<McpServer> = {}): McpServer => ({
  id: "mcp-1", name: "hosted", origin: "user", transport: "http", url: "https://m.example.com/mcp",
  auth: "oauth", enabled: true, targets: { assistant: true, session: true }, editable: true, ready: true, ...over,
});

async function mount(node: React.ReactNode, locale: "en" | "ja" = "en") {
  setLocale(locale);
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => root!.render(node));
  await act(async () => {});
}
const text = () => host!.textContent || "";
const button = (label: string) =>
  Array.from(host!.querySelectorAll("button")).find((b) => (b.textContent || "").trim() === label) as HTMLButtonElement | undefined;
const click = async (b: HTMLElement | undefined | null) => {
  expect(b).toBeTruthy();
  await act(async () => b!.dispatchEvent(new MouseEvent("click", { bubbles: true })));
  await act(async () => {});
};
const setStatus = (status: any) => (replies["GET api/mcp-servers/mcp-1/oauth"] = () => ({ serverId: "mcp-1", ...status }));
const row = (extra: Partial<React.ComponentProps<typeof ServerRow>> = {}) => (
  <ServerRow
    s={server()} egress={null} onProposed={() => {}} onEdit={() => {}} onTest={() => {}}
    onToggle={() => {}} onDelete={() => {}} onEnterSecrets={() => {}} {...extra}
  />
);

describe("row states", () => {
  it("not signed in: offers Sign in", async () => {
    setStatus({ state: "not_signed_in" });
    await mount(row());
    expect(host!.querySelector('[data-testid="mcp-oauth-panel"]')!.getAttribute("data-state")).toBe("not_signed_in");
    expect(text()).toContain("Not signed in");
    expect(button("Sign in")).toBeTruthy();
    expect(button("Disconnect")).toBeUndefined();
  });

  it("connected: expiry, scopes, issuer, registration path, Disconnect", async () => {
    setStatus({
      state: "connected", issuer: "https://as.example.com", registration: "cimd",
      scopes: ["mcp:read", "offline_access"], expiresAt: 1893456000,
    });
    await mount(row());
    expect(text()).toContain("Connected");
    expect(text()).toContain("Access token valid until");
    expect(text()).toContain("mcp:read offline_access");
    expect(text()).toContain("https://as.example.com");
    expect(host!.querySelector('[data-testid="mcp-oauth-registration"]')!.textContent).toContain("client ID metadata document (CIMD)");
    expect(button("Disconnect")).toBeTruthy();
    expect(button("Sign in")).toBeUndefined(); // "Connected" next to "Sign in" reads as not signed in
  });

  it("connected: Sign in again starts a new consent without disconnecting, as the secondary action", async () => {
    setStatus({ state: "connected" });
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () => ({
      authorize_url: "https://as.example.com/authorize?x=1", issuer: "https://as.example.com", registration: "dcr",
    });
    await mount(row());
    expect(button("Sign in")).toBeUndefined();
    expect(button("Sign in again")!.className).toContain("ghost");
    await click(button("Sign in again"));
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);
    expect(calls.find((c) => c.path.endsWith("/oauth/start"))!.body).toEqual({});
    expect(tab.location.href).toContain("https://as.example.com/authorize");
  });

  it("connected: a long scope list collapses to a closed disclosure with the count", async () => {
    const scopes = Array.from({ length: 40 }, (_, i) => `api-${i}.read`);
    setStatus({ state: "connected", scopes });
    await mount(row());
    const list = host!.querySelector<HTMLDetailsElement>('[data-testid="mcp-scope-list"]')!;
    expect(list).toBeTruthy();
    expect(list.open).toBe(false);
    expect(list.querySelector("summary")!.textContent).toBe("Scopes (40)");
    // One scope per row, sorted as strings.
    const items = Array.from(list.querySelectorAll("li")).map((li) => li.textContent);
    expect(items).toHaveLength(40);
    expect(items).toEqual([...scopes].sort());
  });

  it("connected: repeated scopes keep their rows, so the rows equal the count in the summary", async () => {
    // 13 entries, one distinct scope: still the disclosure with 13 rows.
    setStatus({ state: "connected", scopes: Array.from({ length: 13 }, () => "dup.read") });
    await mount(row());
    const list = host!.querySelector<HTMLDetailsElement>('[data-testid="mcp-scope-list"]')!;
    expect(list.querySelector("summary")!.textContent).toBe("Scopes (13)");
    expect(list.querySelectorAll("li")).toHaveLength(13);
  });

  it("connected: public probe metadata offers no second sign-in", async () => {
    setStatus({ state: "connected", sharedWith: ["Drive"] });
    await mount(row({ probe: {
      ok: true, toolCount: 1, elapsedMs: 5,
      oauth: { required: true, selected: "https://as.example.com" },
    } }));
    const report = host!.querySelector('[data-testid="mcp-oauth-probe"]');
    expect(report?.textContent).toContain("OAuth metadata found");
    expect(report?.querySelector("button")).toBeNull();
    expect(button("Disconnect")).toBeTruthy();
    expect(button("Sign in")).toBeUndefined();
  });

  it("connected: a short scope list stays inline", async () => {
    setStatus({ state: "connected", scopes: Array.from({ length: 12 }, (_, i) => `s${i}`) });
    await mount(row());
    expect(host!.querySelector('[data-testid="mcp-scope-list"]')).toBeNull();
    expect(text()).toContain("Scopes: s0 s1");
  });

  it("names a pre-registered and a dynamically registered client", async () => {
    setStatus({ state: "connected", registration: "preregistered" });
    await mount(row());
    expect(text()).toContain("a client ID you entered");
    act(() => root!.unmount());
    host!.remove();
    setStatus({ state: "connected", registration: "dcr" });
    await mount(row());
    expect(text()).toContain("dynamic registration (DCR)");
  });

  it("says what sessions get in each state, and no longer that the relay is missing", async () => {
    const want: Record<string, string> = {
      not_signed_in: "once you sign in",
      connected: "through a relay in your workspace",
      sign_in_again: "do not get this server until you sign in again",
      needs_more_permission: "through a relay in your workspace",
    };
    for (const [state, phrase] of Object.entries(want)) {
      setStatus({ state });
      await mount(row());
      const note = host!.querySelector('[data-testid="mcp-oauth-relay-note"]')!.textContent!;
      expect(note).toContain(phrase);
      expect(note).not.toContain("ships");
      act(() => root!.unmount());
      host!.remove();
    }
  });

  it("words the connected row by target: kept but unused when neither target is on", async () => {
    for (const state of ["connected", "needs_more_permission"]) {
      setStatus({ state });
      await mount(row({ s: server({ targets: { assistant: false, session: false } }) }));
      const note = host!.querySelector('[data-testid="mcp-oauth-relay-note"]')!.textContent!;
      expect(note).toContain("Sign-in is kept");
      expect(note).toContain("once you enable a target");
      expect(note).not.toContain("through a relay");
      act(() => root!.unmount());
      host!.remove();
    }
    setStatus({ state: "connected" });
    await mount(row({ s: server({ targets: { assistant: false, session: true } }) }));
    expect(host!.querySelector('[data-testid="mcp-oauth-relay-note"]')!.textContent).toContain("through a relay");
    act(() => root!.unmount());
    host!.remove();
    setStatus({ state: "connected" });
    await mount(row({ s: server({ targets: { assistant: false, session: false } }) }), "ja");
    expect(host!.querySelector('[data-testid="mcp-oauth-relay-note"]')!.textContent).toContain("対象を有効にすると");
  });

  it("sign in again", async () => {
    setStatus({ state: "sign_in_again" });
    await mount(row());
    expect(text()).toContain("can no longer be renewed");
    expect(button("Sign in again")).toBeTruthy();
    expect(button("Disconnect")).toBeTruthy();
  });

  it("needs more permission, naming the scope", async () => {
    setStatus({ state: "needs_more_permission", stepUpScope: "mcp:write", scopes: ["mcp:read"] });
    await mount(row());
    expect(text()).toContain("More permission needed");
    expect(text()).toContain("mcp:write");
  });

  it("needs more permission: re-authorize asks for the challenged scope on top of the granted ones", async () => {
    setStatus({ state: "needs_more_permission", stepUpScope: "mcp:write", scopes: ["mcp:read", "offline_access"] });
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () => ({
      authorize_url: "https://as.example.com/authorize?x=1", issuer: "https://as.example.com", registration: "dcr",
    });
    await mount(row());
    await click(button("Approve the extra permission"));
    const start = calls.find((c) => c.path.endsWith("/oauth/start"))!;
    expect(start.body.scope).toBe("mcp:read offline_access mcp:write");
    expect(tab.location.href).toContain("https://as.example.com/authorize");
  });

  it("needs more permission after a set change says so, and that the server may be held back", async () => {
    setStatus({ state: "needs_more_permission", setChange: true, stepUpScope: "s:new", scopes: ["s:a"], sharedWith: ["Drive", "Docs"] });
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () => ({
      authorize_url: "https://as.example.com/authorize?x=1", issuer: "https://as.example.com", registration: "tenant",
    });
    await mount(row());
    expect(host!.querySelector('[data-testid="mcp-oauth-set-change"]')!.textContent).toContain("The administrator changed what this sign-in covers");
    expect(text()).not.toContain("The server asked for a permission");
    expect(host!.querySelector('[data-testid="mcp-oauth-relay-note"]')!.textContent).toContain("held back");
    expect(host!.querySelector('[data-testid="mcp-oauth-shared"]')!.textContent).toContain("shares one sign-in with Drive, Docs");
    await click(button("Approve the extra permission"));
    expect(calls.find((c) => c.path.endsWith("/oauth/start"))!.body.scope).toBe("s:a s:new");
  });

  it("names the servers a connected shared sign-in covers, in Japanese too", async () => {
    setStatus({ state: "connected", sharedWith: ["Drive"] });
    await mount(row(), "ja");
    expect(host!.querySelector('[data-testid="mcp-oauth-shared"]')!.textContent).toContain("Drive とサインインを共有");
    act(() => root!.unmount());
    host!.remove();
    setStatus({ state: "connected" });
    await mount(row());
    expect(host!.querySelector('[data-testid="mcp-oauth-shared"]')).toBeNull();
  });

  it("needs more permission has one sign-in button: the Agent adds the challenged scope to a plain start too", async () => {
    setStatus({ state: "needs_more_permission", stepUpScope: "mcp:write", scopes: ["mcp:read"] });
    await mount(row());
    expect(button("Sign in again")).toBeUndefined();
    expect(button("Sign in")).toBeUndefined();
    expect(button("Approve the extra permission")).toBeTruthy();
    expect(button("Disconnect")).toBeTruthy();
  });

  it("the DCR retry on a needs-more-permission row obeys the same scope check", async () => {
    const start = () => calls.some((c) => c.path.endsWith("/oauth/start"));
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () => ({ authorize_url: "https://as.example.com/a", issuer: "https://as.example.com" });
    // Refused union with an unfinished CIMD sign-in: the retry must not start anything.
    setStatus({ state: "needs_more_permission", stepUpScope: "b".repeat(600), scopes: ["a".repeat(600)], pendingRegistration: "cimd" });
    await mount(row());
    await click(button("Retry with dynamic registration"));
    expect(start()).toBe(false);
    act(() => root!.unmount());
    host!.remove();
    // A valid union: the retry carries the registration and the checked scope.
    setStatus({ state: "needs_more_permission", stepUpScope: "mcp:write", scopes: ["mcp:read"], pendingRegistration: "cimd" });
    await mount(row());
    await click(button("Retry with dynamic registration"));
    expect(calls.find((c) => c.path.endsWith("/oauth/start"))!.body).toEqual({ registration: "dcr", scope: "mcp:read mcp:write" });
  });

  it("a union the Agent would refuse is not sent: the reason is shown and the button is off", async () => {
    setStatus({ state: "needs_more_permission", stepUpScope: "b".repeat(600), scopes: ["a".repeat(600)] });
    await mount(row());
    expect(host!.querySelector('[data-testid="mcp-oauth-stepup-refused"]')!.textContent).toContain("too long");
    expect(button("Approve the extra permission")!.disabled).toBe(true);
    await click(button("Approve the extra permission"));
    expect(calls.some((c) => c.path.endsWith("/oauth/start"))).toBe(false);
    act(() => root!.unmount());
    host!.remove();
    await mount(row(), "ja");
    expect(text()).toContain("長すぎて");
  });

  it("renders in Japanese", async () => {
    setStatus({ state: "sign_in_again" });
    await mount(row(), "ja");
    expect(text()).toContain("再サインインが必要");
    expect(button("もう一度サインイン")).toBeTruthy();
  });

  it("renders the step-up button in Japanese", async () => {
    setStatus({ state: "needs_more_permission", stepUpScope: "mcp:write" });
    await mount(row(), "ja");
    expect(button("追加の権限を許可する")).toBeTruthy();
  });

  it("shows nothing for a server that is not OAuth, and asks the Agent nothing", async () => {
    await mount(row({ s: server({ auth: undefined }) }));
    expect(host!.querySelector('[data-testid="mcp-oauth-panel"]')).toBeNull();
    expect(calls).toHaveLength(0);
  });

  it("a failed status read is said, not hidden as 'not signed in' silently", async () => {
    replies["GET api/mcp-servers/mcp-1/oauth"] = () => ({ error: { code: "mcp_not_found" } });
    await mount(row());
    expect(text()).toContain("Could not read the sign-in status");
  });
});

describe("Sign in", () => {
  it("starts through the control plane and navigates to the authorization URL", async () => {
    setStatus({ state: "not_signed_in" });
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () => ({
      authorize_url: "https://as.example.com/authorize?state=s", issuer: "https://as.example.com", registration: "cimd",
    });
    await mount(row());
    await click(button("Sign in"));
    expect(calls.find((c) => c.method === "POST")!.body).toEqual({});
    expect(tab.location.href).toBe("https://as.example.com/authorize?state=s");
    expect(assign).not.toHaveBeenCalled();
  });

  it("never navigates to a non-http(s) address", async () => {
    setStatus({ state: "not_signed_in" });
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () => ({ authorize_url: "javascript:alert(1)", issuer: "x" });
    await mount(row());
    await click(button("Sign in"));
    expect(assign).not.toHaveBeenCalled();
    expect(toasts.join(" ")).toContain("Could not start the sign-in");
    expect(toastKinds).toEqual([undefined]); // a real failure keeps the default (error) kind
  });

  it("says why a start was refused", async () => {
    setStatus({ state: "not_signed_in" });
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () => ({ error: { code: "oauth_discovery_failed", message: "x" } });
    await mount(row());
    await click(button("Sign in"));
    expect(toasts.join(" ")).toContain("OAuth metadata could not be used");
    expect(assign).not.toHaveBeenCalled();
  });

  it("shows the Agent's reason when the server's scope is refused (bad_request is generic)", async () => {
    setStatus({ state: "not_signed_in" });
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () => ({
      error: { code: "bad_request", message: "the scope the server advertises is not valid (too long or outside the RFC 6749 scope charset)" },
    });
    await mount(row());
    await click(button("Sign in"));
    expect(toasts.join(" ")).toContain("the scope the server advertises is not valid");
    expect(assign).not.toHaveBeenCalled();
  });

  it("asks for a client id on 409, saves it, then retries", async () => {
    setStatus({ state: "not_signed_in" });
    let starts = 0;
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () =>
      ++starts === 1
        ? { error: { code: "client_id_needed", message: "m", issuer: "https://as.example.com" } }
        : { authorize_url: "https://as.example.com/authorize?x=1", issuer: "https://as.example.com", registration: "preregistered" };
    replies["PUT api/mcp-servers/mcp-1/oauth/client"] = () => ({});
    await mount(row());
    await click(button("Sign in"));
    expect(host!.querySelector('[data-testid="mcp-oauth-client"]')).not.toBeNull();
    expect(text()).toContain("https://as.example.com");
    const [idIn, secretIn] = Array.from(host!.querySelectorAll('[data-testid="mcp-oauth-client"] input')) as HTMLInputElement[];
    expect(button("Save and sign in")!.disabled).toBe(true); // no id yet
    const set = (el: HTMLInputElement, v: string) => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setter.call(el, v);
      el.dispatchEvent(new Event("input", { bubbles: true }));
    };
    await act(async () => set(idIn, "my-client"));
    await act(async () => set(secretIn, "s3cret"));
    await click(button("Save and sign in"));
    const put = calls.find((c) => c.method === "PUT")!;
    expect(put.body).toEqual({ issuer: "https://as.example.com", clientId: "my-client", clientSecret: "s3cret" });
    expect(starts).toBe(2);
    expect(tab.location.href).toBe("https://as.example.com/authorize?x=1");
  });

  it("omits an empty secret", async () => {
    setStatus({ state: "not_signed_in" });
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () => ({ error: { code: "client_id_needed", issuer: "https://as.example.com" } });
    replies["PUT api/mcp-servers/mcp-1/oauth/client"] = () => ({});
    await mount(row());
    await click(button("Sign in"));
    const idIn = host!.querySelector('[data-testid="mcp-oauth-client"] input') as HTMLInputElement;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setter.call(idIn, "c1");
      idIn.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await click(button("Save and sign in"));
    expect(calls.find((c) => c.method === "PUT")!.body).toEqual({ issuer: "https://as.example.com", clientId: "c1" });
  });
});

describe("DCR retry", () => {
  it("is offered while a CIMD sign-in is unfinished, and retries with dynamic registration", async () => {
    setStatus({ state: "not_signed_in", pendingRegistration: "cimd" });
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () => ({
      authorize_url: "https://as.example.com/a", issuer: "https://as.example.com", registration: "dcr",
    });
    await mount(row());
    await click(button("Retry with dynamic registration"));
    expect(calls.find((c) => c.method === "POST")!.body).toEqual({ registration: "dcr" });
    expect(tab.location.href).toBe("https://as.example.com/a");
  });

  it("is offered after a failed CIMD return for this server only", async () => {
    setStatus({ state: "not_signed_in" });
    await mount(row({ failedReturn: { ok: false, server: "mcp-1", reason: "failed", registration: "cimd" } }));
    expect(button("Retry with dynamic registration")).toBeTruthy();
    act(() => root!.unmount());
    host!.remove();
    await mount(row({ failedReturn: { ok: false, server: "mcp-other", reason: "failed", registration: "cimd" } }));
    expect(button("Retry with dynamic registration")).toBeUndefined();
  });

  it("does not wait for the status read", async () => {
    replies["GET api/mcp-servers/mcp-1/oauth"] = () => new Promise(() => {}); // never answers
    await mount(row({ failedReturn: { ok: false, server: "mcp-1", reason: "failed", registration: "cimd" } }));
    expect(button("Retry with dynamic registration")!.disabled).toBe(false);
  });

  it("is offered on a connected server after its same-tab CIMD re-sign-in failed, and only then", async () => {
    setStatus({ state: "connected", connectedAt: 100 });
    await mount(row({ failedReturn: { ok: false, server: "mcp-1", reason: "token_exchange_failed", registration: "cimd" } }));
    expect(button("Retry with dynamic registration")).toBeTruthy();
    act(() => root!.unmount());
    host!.remove();
    await mount(row({ failedReturn: { ok: false, server: "mcp-other", reason: "failed", registration: "cimd" } }));
    expect(button("Retry with dynamic registration")).toBeUndefined();
    act(() => root!.unmount());
    host!.remove();
    await mount(row());
    expect(button("Retry with dynamic registration")).toBeUndefined();
  });

  it("is offered while a re-sign-in of a connected server is unfinished, not after a DCR failure", async () => {
    setStatus({ state: "connected", pendingRegistration: "cimd" });
    await mount(row());
    expect(button("Retry with dynamic registration")).toBeTruthy();
    act(() => root!.unmount());
    host!.remove();
    setStatus({ state: "not_signed_in" });
    await mount(row({ failedReturn: { ok: false, server: "mcp-1", reason: "failed", registration: "dcr" } }));
    expect(button("Retry with dynamic registration")).toBeUndefined();
  });
});

describe("Disconnect", () => {
  it("confirms, then disconnects and re-reads the status", async () => {
    setStatus({ state: "connected" });
    replies["DELETE api/mcp-servers/mcp-1/oauth"] = () => ({ serverId: "mcp-1", hadGrant: true, revoked: true });
    await mount(row());
    await click(button("Disconnect"));
    expect(calls.filter((c) => c.method === "DELETE")).toHaveLength(1);
    expect(toasts.join(" ")).toContain("Disconnected from hosted");
    expect(toastKinds).toEqual(["success"]);
  });

  it("does nothing when the confirm is declined", async () => {
    setStatus({ state: "connected" });
    confirmAnswer.value = false;
    await mount(row());
    await click(button("Disconnect"));
    expect(calls.filter((c) => c.method === "DELETE")).toHaveLength(0);
  });
});

describe("connection-test report", () => {
  const oauthProbe: ProbeResult = {
    ok: false, toolCount: 0, elapsedMs: 1,
    oauth: { required: true, selected: "https://as.example.com", servers: [{ issuer: "https://as.example.com", valid: true, registration: ["cimd"], s256: true, issParam: false }] },
  };

  it("has a Sign in button on an OAuth row, which starts the same flow", async () => {
    setStatus({ state: "not_signed_in" });
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () => ({ authorize_url: "https://as.example.com/a", issuer: "i" });
    await mount(row({ probe: oauthProbe }));
    const inReport = host!.querySelector(".mcp-probe.info")!;
    const b = Array.from(inReport.querySelectorAll("button")).find((x) => x.textContent === "Sign in")!;
    await click(b);
    expect(tab.location.href).toBe("https://as.example.com/a");
  });

  it("explains how to get there when the server is not saved as OAuth", async () => {
    await mount(<ProbeView probe={oauthProbe} />);
    expect(host!.querySelector(".mcp-probe.info button")).toBeNull();
    expect(text()).toContain("Choose OAuth under Authentication");
  });
});

describe("Authentication selector", () => {
  const mountForm = async (f: Form) => {
    function Host() {
      const [form, setForm] = useState<Form | null>(f);
      (globalThis as any).__form = form;
      return form ? (
        <ServerForm form={form} setForm={setForm} onSave={async () => true} onTest={async () => {}} egress={null} onProposed={() => {}} submitLabel="save" />
      ) : null;
    }
    await mount(<Host />);
  };

  it("offers OAuth to a member, with no token or header fields", async () => {
    await mountForm({ ...emptyForm(), name: "hosted", url: "https://m.example.com/mcp" });
    await click(button("OAuth"));
    expect(host!.querySelector('[data-testid="mcp-auth-oauth-note"]')).not.toBeNull();
    expect(host!.querySelector('input[type="password"]')).toBeNull();
    const form = (globalThis as any).__form as Form;
    expect(form.auth).toBe("oauth");
    expect(bodyOf(form).auth).toBe("oauth");
    expect(bodyOf(form).headers).toEqual({});
  });

  it("offers OAuth in the tenant distribution form, which then distributes no credential", async () => {
    const saved: TenantForm[] = [];
    function Harness() {
      const [form, setForm] = useState<TenantForm | null>({ ...emptyTenantForm(), name: "t", url: "https://m.example.com/mcp", userSecret: true });
      return form ? (
        <McpAdminForm form={form} setForm={setForm} busy={false} onSave={async (f) => void saved.push(f)} egress={null} onProposed={() => {}} />
      ) : null;
    }
    await mount(<Harness />);
    expect(text()).toContain("Each member enters the credential");
    await click(button("OAuth"));
    expect(text()).not.toContain("Each member enters the credential");
    expect(text()).toContain("Each member signs in with their own account");
    await click(button("Distribute"));
    expect(saved).toHaveLength(1);
    const body = bodyOfTenant(saved[0], "sales");
    expect(body).toMatchObject({ auth: "oauth", headers: {}, user_secret: false });
  });

  it("offers Sign in on a tenant-distributed OAuth row", async () => {
    setStatus({ state: "not_signed_in" });
    await mount(row({ s: server({ origin: "tenant", editable: false }) }));
    expect(button("Sign in")).toBeTruthy();
  });
});

describe("return from the authorization server", () => {
  // The old in-place behaviour is the same-tab fallback's: the marker says this tab started it.
  const setLocation = (search: string, sameTab = true) => {
    if (sameTab) sessionStorage.setItem("af.mcp_oauth.same_tab", "1");
    vi.stubGlobal("location", { ...window.location, assign, search, pathname: "/", hash: "" });
  };

  it("on success: says so, opens Settings on MCP, strips the query", async () => {
    setLocation("?mcp_oauth=ok&server=mcp-1&registration=cimd&keep=1");
    const replace = vi.spyOn(window.history, "replaceState");
    const open = vi.spyOn(useSettingsUI.getState(), "openSettings").mockImplementation(() => {});
    await mount(<McpOAuthReturn booted />);
    expect(toasts).toEqual(["Signed in."]); // the registry is unreadable here: the generic sentence
    expect(toastKinds).toEqual(["success"]);
    expect(replace.mock.calls[0][2]).toBe("/?keep=1");
    expect(open).toHaveBeenCalledWith("mcp");
    replace.mockRestore();
    open.mockRestore();
  });

  describe("naming the server", () => {
    const known = (servers: Partial<McpServer>[] = [server({ label: "My hosted" })], st: object = { state: "connected" }) => {
      replies["GET api/mcp-servers"] = () => ({ servers });
      replies["GET api/mcp-servers/mcp-1/oauth"] = () => ({ serverId: "mcp-1", ...st });
    };

    it("same tab: a success names the server from the Console's own list, as a success toast", async () => {
      setLocation("?mcp_oauth=ok&server=mcp-1");
      known();
      const open = vi.spyOn(useSettingsUI.getState(), "openSettings").mockImplementation(() => {});
      await mount(<McpOAuthReturn booted />);
      expect(toasts).toEqual(["Signed in to My hosted."]);
      expect(toastKinds).toEqual(["success"]);
      open.mockRestore();
    });

    it("same tab: a shared sign-in is named by its group", async () => {
      setLocation("?mcp_oauth=ok&server=mcp-1");
      known(undefined, { state: "connected", sharedWith: ["Drive"], groupLabel: "Google Workspace" });
      const open = vi.spyOn(useSettingsUI.getState(), "openSettings").mockImplementation(() => {});
      await mount(<McpOAuthReturn booted />);
      expect(toasts).toEqual(["Signed in to Google Workspace."]);
      open.mockRestore();
    });

    it("same tab: a failure names the server and stays an error, and the received reason is not shown", async () => {
      setLocation("?mcp_oauth=failed&server=mcp-1&reason=" + encodeURIComponent("EVIL"));
      known();
      const open = vi.spyOn(useSettingsUI.getState(), "openSettings").mockImplementation(() => {});
      await mount(<McpOAuthReturn booted />);
      expect(toasts).toHaveLength(1);
      expect(toasts[0]).toMatch(/^Sign-in to My hosted did not finish: /);
      expect(toasts[0]).not.toContain("EVIL");
      expect(toastKinds).toEqual(["error"]);
      open.mockRestore();
    });

    it("same tab: a status that cannot be read still names the server by its own label", async () => {
      setLocation("?mcp_oauth=ok&server=mcp-1");
      known();
      replies["GET api/mcp-servers/mcp-1/oauth"] = () => ({ error: { code: "internal" } });
      const open = vi.spyOn(useSettingsUI.getState(), "openSettings").mockImplementation(() => {});
      await mount(<McpOAuthReturn booted />);
      expect(toasts).toEqual(["Signed in to My hosted."]);
      open.mockRestore();
    });

    it("same tab: nothing is asked of an unreachable workspace, and the failure toast is not held back", async () => {
      setLocation("?mcp_oauth=failed&server=mcp-1&reason=workspace_unreachable");
      const open = vi.spyOn(useSettingsUI.getState(), "openSettings").mockImplementation(() => {});
      await mount(<McpOAuthReturn booted />);
      expect(calls).toHaveLength(0);
      expect(toasts).toHaveLength(1);
      expect(toasts[0]).not.toContain("hosted");
      open.mockRestore();
    });

    it("same tab: no toast is raised once the component is gone", async () => {
      setLocation("?mcp_oauth=ok&server=mcp-1");
      let release!: () => void;
      const gate = new Promise<void>((r) => (release = r));
      replies["GET api/mcp-servers"] = async () => {
        await gate;
        return { servers: [server({ label: "My hosted" })] };
      };
      replies["GET api/mcp-servers/mcp-1/oauth"] = () => ({ serverId: "mcp-1", state: "connected" });
      const open = vi.spyOn(useSettingsUI.getState(), "openSettings").mockImplementation(() => {});
      await mount(<McpOAuthReturn booted />);
      act(() => root!.unmount());
      await act(async () => release());
      expect(toasts).toHaveLength(0);
      open.mockRestore();
    });

    it("same tab: an id the registry does not hold keeps the generic sentence", async () => {
      setLocation("?mcp_oauth=ok&server=mcp-1");
      known([server({ id: "other", label: "Other" })]);
      const open = vi.spyOn(useSettingsUI.getState(), "openSettings").mockImplementation(() => {});
      await mount(<McpOAuthReturn booted />);
      expect(toasts).toEqual(["Signed in."]);
      open.mockRestore();
    });
  });

  it("on failure: shows our own text for the reason, never the received one", async () => {
    setLocation("?mcp_oauth=failed&server=mcp-1&reason=" + encodeURIComponent("<b>EVIL</b> https://evil.example.com"));
    const open = vi.spyOn(useSettingsUI.getState(), "openSettings").mockImplementation(() => {});
    await mount(<McpOAuthReturn booted />);
    expect(toasts).toHaveLength(1);
    expect(toasts[0]).toContain("Sign-in did not finish");
    expect(toasts[0]).not.toContain("EVIL");
    open.mockRestore();
  });

  it("maps a known reason to its words", async () => {
    setLocation("?mcp_oauth=failed&reason=iss_mismatch");
    const open = vi.spyOn(useSettingsUI.getState(), "openSettings").mockImplementation(() => {});
    await mount(<McpOAuthReturn booted />);
    expect(toasts[0]).toContain("different authorization server");
    open.mockRestore();
  });

  it("does not announce a success that names no server", async () => {
    setLocation("?mcp_oauth=ok");
    const open = vi.spyOn(useSettingsUI.getState(), "openSettings").mockImplementation(() => {});
    await mount(<McpOAuthReturn booted />);
    expect(toasts).toHaveLength(0);
    expect(open).not.toHaveBeenCalled();
    open.mockRestore();
  });

  it("does nothing before boot, or on an ordinary URL", async () => {
    setLocation("?mcp_oauth=ok&server=mcp-1");
    await mount(<McpOAuthReturn booted={false} />);
    expect(toasts).toHaveLength(0);
    act(() => root!.unmount());
    host!.remove();
    setLocation("?x=1");
    await mount(<McpOAuthReturn booted />);
    expect(toasts).toHaveLength(0);
  });
});

// --- #2568: new tab, no wait for the status, unfinished sign-in ---------------------------------

// An in-memory BroadcastChannel bus: every instance of the same name hears the others.
class FakeChannel {
  static all: FakeChannel[] = [];
  onmessage: ((e: { data: unknown }) => void) | null = null;
  constructor(public name: string) {
    FakeChannel.all.push(this);
  }
  postMessage(data: unknown) {
    for (const c of FakeChannel.all) if (c !== this && c.name === this.name) c.onmessage?.({ data });
  }
  close() {
    FakeChannel.all = FakeChannel.all.filter((c) => c !== this);
  }
}
const startReply = (url = "https://as.example.com/authorize?state=s") =>
  (replies["POST api/mcp-servers/mcp-1/oauth/start"] = () => ({ authorize_url: url, issuer: "https://as.example.com" }));

describe("new-tab sign-in", () => {
  it("opens the blank tab inside the click, cuts its opener, and points it at the URL afterwards", async () => {
    setStatus({ state: "not_signed_in" });
    startReply();
    await mount(row());
    await click(button("Sign in"));
    expect(openTab).toHaveBeenCalledTimes(1);
    expect(openTab.mock.calls[0][0]).toBe("about:blank"); // not the AS URL: that is not known yet
    expect(toastKinds).toEqual(["info"]); // a notice, not a failure
    expect(tab.opener).toBeNull();
    expect(tab.location.href).toBe("https://as.example.com/authorize?state=s");
    expect(assign).not.toHaveBeenCalled();
    expect(sessionStorage.getItem("af.mcp_oauth.same_tab")).toBeNull();
  });

  it("closes the blank tab when the start fails or the URL is unusable", async () => {
    setStatus({ state: "not_signed_in" });
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () => ({ error: { code: "oauth_discovery_failed" } });
    await mount(row());
    await click(button("Sign in"));
    expect(tab.close).toHaveBeenCalled();
    expect(tab.location.href).toBe("");
  });

  it("closes the blank tab when a client id is needed", async () => {
    setStatus({ state: "not_signed_in" });
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () => ({
      error: { code: "client_id_needed", issuer: "https://as.example.com" },
    });
    await mount(row());
    await click(button("Sign in"));
    expect(tab.close).toHaveBeenCalled();
    expect(host!.querySelector('[data-testid="mcp-oauth-client"]')).toBeTruthy();
  });

  it("popup blocked: says so and falls back to this tab, leaving the same-tab marker", async () => {
    openTab.mockReturnValue(null);
    setStatus({ state: "not_signed_in" });
    startReply();
    await mount(row());
    await click(button("Sign in"));
    expect(toasts.join(" ")).toContain("blocked the new tab");
    expect(toastKinds).toEqual(["warn"]);
    expect(assign).toHaveBeenCalledWith("https://as.example.com/authorize?state=s");
    expect(sessionStorage.getItem("af.mcp_oauth.same_tab")).toBe("1");
  });

  it("a second click while the start is in flight starts nothing more", async () => {
    setStatus({ state: "not_signed_in" });
    let release!: () => void;
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () =>
      new Promise((res) => (release = () => res({ authorize_url: "https://as.example.com/a", issuer: "x" })));
    await mount(row());
    const b = button("Sign in")!;
    await act(async () => {
      b.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      b.dispatchEvent(new MouseEvent("click", { bubbles: true })); // same tick: React has not re-rendered
    });
    await act(async () => release());
    expect(calls.filter((c) => c.method === "POST")).toHaveLength(1);
    expect(openTab).toHaveBeenCalledTimes(1);
  });

  it("does not navigate a tab the member already closed", async () => {
    setStatus({ state: "not_signed_in" });
    startReply();
    tab.closed = true;
    await mount(row());
    await click(button("Sign in"));
    expect(tab.location.href).toBe("");
    expect(assign).not.toHaveBeenCalled();
  });

  it("opens the tab in the click itself, while the start call is still unanswered", async () => {
    setStatus({ state: "not_signed_in" });
    let release!: () => void;
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () =>
      new Promise((res) => (release = () => res({ authorize_url: "https://as.example.com/a", issuer: "x" })));
    await mount(row());
    order.length = 0;
    await act(async () => void button("Sign in")!.dispatchEvent(new MouseEvent("click", { bubbles: true })));
    expect(order).toEqual(["open", "POST api/mcp-servers/mcp-1/oauth/start"]); // open first, nothing awaited yet
    expect(tab.location.href).toBe("");
    await act(async () => release());
    expect(tab.location.href).toBe("https://as.example.com/a");
    expect(openTab).toHaveBeenCalledTimes(1);
  });

  it("Save and sign in opens its tab in the click, before the save, and never a second one", async () => {
    setStatus({ state: "not_signed_in" });
    let n = 0;
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () =>
      n++ === 0 ? { error: { code: "client_id_needed", issuer: "https://as.example.com" } } : { authorize_url: "https://as.example.com/b", issuer: "x" };
    let releaseSave!: () => void;
    replies["PUT api/mcp-servers/mcp-1/oauth/client"] = () => new Promise((res) => (releaseSave = () => res({})));
    await mount(row());
    await click(button("Sign in"));
    const input = host!.querySelector('input[aria-label="Client ID"]') as HTMLInputElement;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "cid");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    order.length = 0;
    await act(async () => void button("Save and sign in")!.dispatchEvent(new MouseEvent("click", { bubbles: true })));
    expect(order).toEqual(["open", "PUT api/mcp-servers/mcp-1/oauth/client"]); // the save is still pending
    await act(async () => releaseSave());
    await act(async () => {});
    expect(order).toEqual(["open", "PUT api/mcp-servers/mcp-1/oauth/client", "POST api/mcp-servers/mcp-1/oauth/start"]);
    expect(tab.location.href).toBe("https://as.example.com/b");
  });
});

describe("cross-tab completion", () => {
  beforeEach(() => {
    FakeChannel.all = [];
    vi.stubGlobal("BroadcastChannel", FakeChannel);
  });

  const announce = (msg: unknown) => new FakeChannel("af-mcp-oauth").postMessage(msg);

  // Presses Sign in so this tab is the one awaiting a completion.
  const waiting = async (registration = "cimd") => {
    setStatus({ state: "not_signed_in" });
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () => ({
      authorize_url: "https://as.example.com/a", issuer: "https://as.example.com", registration,
    });
    await mount(row());
    await click(button("Sign in"));
    toasts.length = toastKinds.length = 0;
  };
  const reads = () => calls.filter((c) => c.method === "GET").length;

  it("says 'Signed in' once the status read agrees, for the sign-in started here", async () => {
    await waiting();
    setStatus({ state: "connected", registration: "cimd" });
    await act(async () => announce({ server: "mcp-1", outcome: "ok" }));
    await act(async () => {});
    expect(host!.querySelector('[data-testid="mcp-oauth-panel"]')!.getAttribute("data-state")).toBe("connected");
    expect(toasts).toEqual(["Signed in to hosted."]);
    expect(toastKinds).toEqual(["success"]);
  });

  it("ignores a notice when no sign-in was started from this tab", async () => {
    setStatus({ state: "not_signed_in" });
    await mount(row());
    const before = reads();
    await act(async () => announce({ server: "mcp-1", outcome: "ok" }));
    await act(async () => {});
    expect(reads()).toBe(before);
    expect(toasts).toHaveLength(0);
  });

  it("a made-up ok does not claim success, nor stop the wait", async () => {
    await waiting();
    await act(async () => announce({ server: "mcp-1", outcome: "ok" })); // status stays not_signed_in
    await act(async () => {});
    expect(toasts).toHaveLength(0);
    expect(host!.querySelector('[data-testid="mcp-oauth-panel"]')!.getAttribute("data-state")).toBe("not_signed_in");
    const n = reads();
    await act(async () => void window.dispatchEvent(new Event("focus")));
    expect(reads()).toBeGreaterThan(n); // still waiting: the real completion is still found on focus
  });

  describe("a re-sign-in begun from a connected server", () => {
    const again = async () => {
      setStatus({ state: "connected", connectedAt: 100, grantGeneration: "first", registration: "cimd" });
      replies["POST api/mcp-servers/mcp-1/oauth/start"] = () => ({
        authorize_url: "https://as.example.com/a", issuer: "https://as.example.com", registration: "cimd",
      });
      await mount(row());
      await click(button("Sign in again"));
      toasts.length = toastKinds.length = 0;
      setStatus({ state: "connected", connectedAt: 100, grantGeneration: "first", pendingRegistration: "cimd" });
    };

    it("waits for the new grant and says Signed in even when it has the same timestamp", async () => {
      await again();
      await act(async () => void window.dispatchEvent(new Event("focus")));
      await act(async () => {});
      setStatus({ state: "connected", connectedAt: 100, grantGeneration: "second" });
      await act(async () => announce({ server: "mcp-1", outcome: "ok" }));
      await act(async () => {});
      expect(toasts).toEqual(["Signed in to hosted."]);
      expect(toastKinds).toEqual(["success"]);
    });

    it("a made-up ok while the old grant is still there claims nothing", async () => {
      await again();
      await act(async () => announce({ server: "mcp-1", outcome: "ok" }));
      await act(async () => {});
      expect(toasts).toHaveLength(0);
    });

    it("a real failure is said even though the old grant still reads connected, and the CIMD retry is offered", async () => {
      await again();
      setStatus({ state: "connected", connectedAt: 100, grantGeneration: "first" }); // the old grant stays after the callback
      await act(async () => announce({ server: "mcp-1", outcome: "token_exchange_failed" }));
      await act(async () => {});
      expect(toasts[0]).toContain("refused the code");
      expect(button("Retry with dynamic registration")).toBeTruthy();
    });

    it("an ok notice does not claim success while the grant is still the old one, even with nothing pending", async () => {
      await again();
      setStatus({ state: "connected", connectedAt: 100, grantGeneration: "first" });
      await act(async () => announce({ server: "mcp-1", outcome: "ok" }));
      await act(async () => {});
      expect(toasts).toHaveLength(0);
    });

    it("an old grant without a connectedAt is told apart from the new one", async () => {
      setStatus({ state: "connected", registration: "cimd" }); // no connectedAt
      replies["POST api/mcp-servers/mcp-1/oauth/start"] = () => ({
        authorize_url: "https://as.example.com/a", issuer: "https://as.example.com", registration: "cimd",
      });
      await mount(row());
      await click(button("Sign in again"));
      toasts.length = toastKinds.length = 0;
      setStatus({ state: "connected", registration: "cimd" }); // the attempt failed and was consumed; the old grant stays
      await act(async () => announce({ server: "mcp-1", outcome: "ok" }));
      await act(async () => {});
      expect(toasts).toHaveLength(0); // a made-up ok is not a new grant
      await act(async () => announce({ server: "mcp-1", outcome: "token_exchange_failed" }));
      await act(async () => {});
      expect(toasts[0]).toContain("refused the code");
      expect(button("Retry with dynamic registration")).toBeTruthy();
      toasts.length = toastKinds.length = 0;
      await click(button("Sign in again")); // the failure ended that wait; this is a new start from the same old grant
      toasts.length = toastKinds.length = 0;
      setStatus({ state: "connected", connectedAt: 200 }); // and its real success
      await act(async () => announce({ server: "mcp-1", outcome: "ok" }));
      await act(async () => {});
      expect(toasts).toEqual(["Signed in to hosted."]);
      expect(toastKinds).toEqual(["success"]);
    });

    it("a failure notice while the new grant is being exchanged says nothing; the new grant is announced", async () => {
      await again();
      setStatus({ state: "connected", connectedAt: 100, grantGeneration: "first", exchanging: true });
      await act(async () => announce({ server: "mcp-1", outcome: "iss_mismatch" }));
      await act(async () => {});
      expect(toasts).toHaveLength(0);
      setStatus({ state: "connected", connectedAt: 100, grantGeneration: "second" });
      await act(async () => announce({ server: "mcp-1", outcome: "ok" }));
      await act(async () => {});
      expect(toasts).toEqual(["Signed in to hosted."]);
      expect(toastKinds).toEqual(["success"]);
    });

    it("a made-up failure while the attempt is still held says nothing", async () => {
      await again();
      await act(async () => announce({ server: "mcp-1", outcome: "iss_mismatch" }));
      await act(async () => {});
      expect(toasts).toHaveLength(0);
    });
  });

  it("repeated notices say it once", async () => {
    await waiting();
    setStatus({ state: "connected" });
    for (let i = 0; i < 3; i++) await act(async () => announce({ server: "mcp-1", outcome: "ok" }));
    await act(async () => {});
    expect(toasts).toEqual(["Signed in to hosted."]);
    expect(toastKinds).toEqual(["success"]);
  });

  it("ignores another server's completion, and malformed payloads", async () => {
    await waiting();
    const before = reads();
    await act(async () => announce({ server: "mcp-other", outcome: "ok" }));
    await act(async () => announce({ server: "mcp-1", outcome: "<script>" }));
    await act(async () => announce("mcp-1"));
    expect(reads()).toBe(before);
    expect(toasts).toHaveLength(0);
  });

  it("a failed outcome shows our own text for the code", async () => {
    await waiting();
    await act(async () => announce({ server: "mcp-1", outcome: "iss_mismatch" }));
    await act(async () => {});
    expect(toasts[0]).toContain("different authorization server");
  });

  it("a made-up failure while the sign-in is still pending neither says so nor stops the wait", async () => {
    await waiting("cimd");
    setStatus({ state: "not_signed_in", pendingRegistration: "cimd" }); // the real attempt is still running
    await act(async () => announce({ server: "mcp-1", outcome: "iss_mismatch" }));
    await act(async () => {});
    expect(toasts).toHaveLength(0);
    setStatus({ state: "connected", registration: "cimd" });
    await act(async () => void window.dispatchEvent(new Event("focus"))); // the focus re-read still runs
    await act(async () => {});
    expect(host!.querySelector('[data-testid="mcp-oauth-panel"]')!.getAttribute("data-state")).toBe("connected");
  });

  it("the real success notice still lands after a made-up failure", async () => {
    await waiting("cimd");
    setStatus({ state: "not_signed_in", pendingRegistration: "cimd" });
    await act(async () => announce({ server: "mcp-1", outcome: "state_expired" }));
    await act(async () => {});
    setStatus({ state: "connected" });
    await act(async () => announce({ server: "mcp-1", outcome: "ok" }));
    await act(async () => {});
    expect(toasts).toEqual(["Signed in to hosted."]);
    expect(toastKinds).toEqual(["success"]);
  });

  it("a failure notice during the token exchange does not end the wait; the success that follows is said", async () => {
    await waiting("cimd");
    // The callback took the pending record and is exchanging the code (#6016).
    setStatus({ state: "not_signed_in", exchanging: true });
    await act(async () => announce({ server: "mcp-1", outcome: "state_expired" }));
    await act(async () => {});
    expect(toasts).toHaveLength(0);
    expect(button("Retry with dynamic registration")).toBeFalsy();
    setStatus({ state: "connected", registration: "cimd" });
    await act(async () => announce({ server: "mcp-1", outcome: "ok" }));
    await act(async () => {});
    expect(toasts).toEqual(["Signed in to hosted."]);
    expect(toastKinds).toEqual(["success"]);
  });

  it("a refused exchange is still said once it is over, with the DCR retry for a CIMD sign-in", async () => {
    await waiting("cimd");
    setStatus({ state: "not_signed_in", exchanging: true });
    await act(async () => announce({ server: "mcp-1", outcome: "token_exchange_failed" }));
    await act(async () => {});
    expect(toasts).toHaveLength(0);
    setStatus({ state: "not_signed_in" }); // the exchange was refused
    await act(async () => announce({ server: "mcp-1", outcome: "token_exchange_failed" }));
    await act(async () => {});
    expect(toasts).toHaveLength(1);
    expect(toasts[0]).toContain("refused the code");
    expect(toastKinds).toEqual(["error"]);
    expect(button("Retry with dynamic registration")).toBeTruthy();
  });

  it("an ok that arrives while a failure notice is still being read is checked after it", async () => {
    await waiting("cimd");
    // The failure notice's read is answered "exchanging", but only after the real ok arrived.
    let answer!: () => void;
    replies["GET api/mcp-servers/mcp-1/oauth"] = () =>
      new Promise((r) => (answer = () => r({ serverId: "mcp-1", state: "not_signed_in", exchanging: true })));
    await act(async () => announce({ server: "mcp-1", outcome: "state_expired" }));
    setStatus({ state: "connected", registration: "cimd" });
    await act(async () => announce({ server: "mcp-1", outcome: "ok" }));
    await act(async () => answer());
    await act(async () => {});
    await act(async () => {});
    expect(toasts).toEqual(["Signed in to hosted."]);
    expect(toastKinds).toEqual(["success"]);
  });

  it("a failure notice read after the exchange stored the grant says Signed in, once", async () => {
    await waiting("cimd");
    setStatus({ state: "connected", registration: "cimd" });
    await act(async () => announce({ server: "mcp-1", outcome: "state_expired" }));
    await act(async () => {});
    expect(toasts).toEqual(["Signed in to hosted."]);
    expect(toastKinds).toEqual(["success"]);
    await act(async () => announce({ server: "mcp-1", outcome: "ok" })); // the real notice
    await act(async () => {});
    expect(toasts).toEqual(["Signed in to hosted."]);
  });

  it("a failure notice met during the exchange is decided once the exchange is over, with no notice after it", async () => {
    await waiting("cimd");
    vi.useFakeTimers();
    try {
      // The Control Plane gave up on the callback while the Agent was still exchanging the code.
      setStatus({ state: "not_signed_in", exchanging: true });
      await act(async () => announce({ server: "mcp-1", outcome: "workspace_unreachable" }));
      await act(async () => {});
      expect(toasts).toHaveLength(0);
      await act(async () => vi.advanceTimersByTimeAsync(EXCHANGE_RECHECK_MS));
      expect(toasts).toHaveLength(0); // still exchanging: read again later
      setStatus({ state: "not_signed_in" }); // and it was refused
      await act(async () => vi.advanceTimersByTimeAsync(EXCHANGE_RECHECK_MS));
      await act(async () => {});
      expect(toasts).toHaveLength(1);
      expect(toastKinds).toEqual(["error"]);
      expect(button("Retry with dynamic registration")).toBeTruthy();
    } finally {
      vi.useRealTimers();
    }
  });

  it("a focus re-read that finds the new grant after a stray failure notice says Signed in, once", async () => {
    await waiting("cimd");
    vi.useFakeTimers();
    try {
      setStatus({ state: "not_signed_in", exchanging: true });
      await act(async () => announce({ server: "mcp-1", outcome: "state_expired" }));
      await act(async () => {});
      expect(toasts).toHaveLength(0);
      setStatus({ state: "connected", registration: "cimd" }); // the member comes back before the real ok
      await act(async () => void window.dispatchEvent(new Event("focus")));
      await act(async () => {});
      expect(toasts).toEqual(["Signed in to hosted."]);
      await act(async () => announce({ server: "mcp-1", outcome: "ok" }));
      await act(async () => vi.advanceTimersByTimeAsync(EXCHANGE_RECHECK_MS * 2));
      expect(toasts).toEqual(["Signed in to hosted."]);
      expect(toastKinds).toEqual(["success"]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("a read again that a focus re-read supersedes still decides the failure", async () => {
    await waiting("cimd");
    vi.useFakeTimers();
    try {
      setStatus({ state: "not_signed_in", exchanging: true });
      await act(async () => announce({ server: "mcp-1", outcome: "workspace_unreachable" }));
      await act(async () => {});
      // The read again is held; the member focuses the tab meanwhile, and that read is the newer one.
      let answer!: () => void;
      replies["GET api/mcp-servers/mcp-1/oauth"] = () => {
        setStatus({ state: "not_signed_in" }); // the exchange was refused
        return new Promise((r) => (answer = () => r({ serverId: "mcp-1", state: "not_signed_in", exchanging: true })));
      };
      await act(async () => vi.advanceTimersByTimeAsync(EXCHANGE_RECHECK_MS));
      await act(async () => void window.dispatchEvent(new Event("focus")));
      await act(async () => answer());
      await act(async () => {});
      expect(toasts).toHaveLength(0);
      await act(async () => vi.advanceTimersByTimeAsync(EXCHANGE_RECHECK_MS));
      await act(async () => {});
      expect(toasts).toHaveLength(1);
      expect(toastKinds).toEqual(["error"]);
      expect(button("Retry with dynamic registration")).toBeTruthy();
    } finally {
      vi.useRealTimers();
    }
  });

  it("an earlier sign-in's late read does not end the next sign-in's wait", async () => {
    await waiting("cimd");
    vi.useFakeTimers();
    try {
      setStatus({ state: "not_signed_in", exchanging: true });
      await act(async () => announce({ server: "mcp-1", outcome: "workspace_unreachable" }));
      await act(async () => {});
      // The first sign-in's read again is held, answering "failed"; a second sign-in starts meanwhile.
      let answer!: () => void;
      replies["GET api/mcp-servers/mcp-1/oauth"] = () => {
        setStatus({ state: "not_signed_in", pendingRegistration: "cimd" });
        return new Promise((r) => (answer = () => r({ serverId: "mcp-1", state: "not_signed_in" })));
      };
      await act(async () => vi.advanceTimersByTimeAsync(EXCHANGE_RECHECK_MS));
      await click(button("Sign in"));
      toasts.length = toastKinds.length = 0;
      await act(async () => answer());
      await act(async () => {});
      expect(toasts).toHaveLength(0);
      setStatus({ state: "connected", registration: "cimd" });
      await act(async () => announce({ server: "mcp-1", outcome: "ok" }));
      await act(async () => {});
      expect(toasts).toEqual(["Signed in to hosted."]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("an earlier sign-in's late read that sees its grant does not end the next sign-in's wait", async () => {
    await waiting("cimd");
    vi.useFakeTimers();
    try {
      setStatus({ state: "not_signed_in", exchanging: true });
      await act(async () => announce({ server: "mcp-1", outcome: "state_expired" }));
      await act(async () => {});
      // A succeeded; its read again sees the grant but is held, and B starts meanwhile.
      let answer!: () => void;
      replies["GET api/mcp-servers/mcp-1/oauth"] = () => {
        setStatus({ state: "connected", grantGeneration: "B", pendingRegistration: "cimd" });
        return new Promise((r) => (answer = () => r({ serverId: "mcp-1", state: "connected", grantGeneration: "A" })));
      };
      await act(async () => vi.advanceTimersByTimeAsync(EXCHANGE_RECHECK_MS));
      await click(button("Sign in"));
      toasts.length = toastKinds.length = 0;
      await act(async () => answer());
      await act(async () => {});
      expect(toasts).toHaveLength(0); // A's grant is not B's end
      setStatus({ state: "connected", grantGeneration: "B" });
      await act(async () => announce({ server: "mcp-1", outcome: "ok" }));
      await act(async () => {});
      expect(toasts).toEqual(["Signed in to hosted."]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("the next sign-in's notice queued behind an earlier sign-in's read is still checked", async () => {
    await waiting("cimd");
    vi.useFakeTimers();
    try {
      setStatus({ state: "not_signed_in", exchanging: true });
      await act(async () => announce({ server: "mcp-1", outcome: "workspace_unreachable" }));
      await act(async () => {});
      let answer!: () => void;
      replies["GET api/mcp-servers/mcp-1/oauth"] = () => {
        setStatus({ state: "not_signed_in", pendingRegistration: "cimd" });
        return new Promise((r) => (answer = () => r({ serverId: "mcp-1", state: "not_signed_in" })));
      };
      await act(async () => vi.advanceTimersByTimeAsync(EXCHANGE_RECHECK_MS)); // A's read again is held
      await click(button("Sign in")); // B
      toasts.length = toastKinds.length = 0;
      setStatus({ state: "connected", registration: "cimd" });
      await act(async () => announce({ server: "mcp-1", outcome: "ok" })); // B's ok, while A's read is out
      await act(async () => answer());
      await act(async () => {});
      await act(async () => {});
      expect(toasts).toEqual(["Signed in to hosted."]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("a failure notice whose status read fails in transport is decided by the next read", async () => {
    await waiting("cimd");
    vi.useFakeTimers();
    try {
      replies["GET api/mcp-servers/mcp-1/oauth"] = () => {
        setStatus({ state: "not_signed_in" });
        throw new Error("connection reset");
      };
      await act(async () => announce({ server: "mcp-1", outcome: "authorization_denied" }));
      await act(async () => {});
      expect(toasts).toHaveLength(0);
      await act(async () => vi.advanceTimersByTimeAsync(EXCHANGE_RECHECK_MS));
      await act(async () => {});
      expect(toasts).toHaveLength(1);
      expect(toastKinds).toEqual(["error"]);
      expect(button("Retry with dynamic registration")).toBeTruthy();
    } finally {
      vi.useRealTimers();
    }
  });

  it("a read that ends the wait after the row is gone says nothing", async () => {
    await waiting("cimd");
    let answer!: () => void;
    replies["GET api/mcp-servers/mcp-1/oauth"] = () =>
      new Promise((r) => (answer = () => r({ serverId: "mcp-1", state: "connected", registration: "cimd" })));
    await act(async () => void window.dispatchEvent(new Event("focus")));
    act(() => root!.unmount());
    root = null;
    await act(async () => answer());
    await act(async () => {});
    expect(toasts).toHaveLength(0);
  });

  it("a confirmed failure names the server and stays an error toast", async () => {
    await waiting("cimd");
    setStatus({ state: "not_signed_in" });
    await act(async () => announce({ server: "mcp-1", outcome: "iss_mismatch" }));
    await act(async () => {});
    expect(toasts).toHaveLength(1);
    expect(toasts[0]).toMatch(/^Sign-in to hosted did not finish: /);
    expect(toastKinds).toEqual(["error"]);
  });

  it("names the servers a shared sign-in covers", async () => {
    await waiting();
    setStatus({ state: "connected", sharedWith: ["Drive", "Gmail"] });
    await act(async () => announce({ server: "mcp-1", outcome: "ok" }));
    await act(async () => {});
    expect(toasts).toEqual(["Signed in to hosted, Drive, Gmail."]);
    expect(toastKinds).toEqual(["success"]);
  });

  it("names a shared sign-in by the tenant's name for it when there is one", async () => {
    await waiting();
    setStatus({ state: "connected", sharedWith: ["Drive", "Gmail"], groupLabel: "Google Workspace" });
    await act(async () => announce({ server: "mcp-1", outcome: "ok" }));
    await act(async () => {});
    expect(toasts).toEqual(["Signed in to Google Workspace."]);
  });

  it("a failure notice is not confirmed while the status cannot be read", async () => {
    await waiting("cimd");
    replies["GET api/mcp-servers/mcp-1/oauth"] = () => ({ error: { code: "internal" } });
    await act(async () => announce({ server: "mcp-1", outcome: "iss_mismatch" }));
    await act(async () => {});
    expect(toasts).toHaveLength(0);
  });

  it("a CIMD sign-in that failed in the other tab keeps the DCR retry, though nothing is pending any more", async () => {
    await waiting("cimd");
    setStatus({ state: "not_signed_in" }); // the callback consumed the pending record
    await act(async () => announce({ server: "mcp-1", outcome: "token_exchange_failed" }));
    await act(async () => {});
    expect(button("Retry with dynamic registration")).toBeTruthy();
    // Styled like Sign in, not the text-like ghost button.
    expect(button("Retry with dynamic registration")!.className).toContain("primary");
  });

  it("a failure of a DCR sign-in offers no DCR retry", async () => {
    await waiting("dcr");
    await act(async () => announce({ server: "mcp-1", outcome: "token_exchange_failed" }));
    await act(async () => {});
    expect(button("Retry with dynamic registration")).toBeUndefined();
  });

  it("re-reads on focus only while a sign-in started here is waiting", async () => {
    setStatus({ state: "not_signed_in" });
    startReply();
    await mount(row());
    const reads = () => calls.filter((c) => c.method === "GET").length;
    let n = reads();
    await act(async () => void window.dispatchEvent(new Event("focus")));
    expect(reads()).toBe(n); // nothing started here
    await click(button("Sign in"));
    n = reads();
    await act(async () => void window.dispatchEvent(new Event("focus")));
    await act(async () => void document.dispatchEvent(new Event("visibilitychange")));
    expect(reads()).toBeGreaterThan(n);
  });

  it("works through the storage event when there is no BroadcastChannel", async () => {
    vi.stubGlobal("BroadcastChannel", undefined);
    await waiting();
    setStatus({ state: "connected" });
    await act(async () =>
      void window.dispatchEvent(
        new StorageEvent("storage", { key: "af.mcp_oauth.done", newValue: JSON.stringify({ server: "mcp-1", outcome: "ok" }) }),
      ),
    );
    await act(async () => {});
    expect(host!.querySelector('[data-testid="mcp-oauth-panel"]')!.getAttribute("data-state")).toBe("connected");
  });
});

describe("return tab", () => {
  beforeEach(() => {
    FakeChannel.all = [];
    vi.stubGlobal("BroadcastChannel", FakeChannel);
  });
  const at = (search: string) =>
    vi.stubGlobal("location", { ...window.location, assign, search, pathname: "/", hash: "" });

  it("shows the outcome, says the tab can be closed, announces only server id and outcome code", async () => {
    const heard: unknown[] = [];
    const listener = new FakeChannel("af-mcp-oauth");
    listener.onmessage = (e) => heard.push(e.data);
    const open = vi.spyOn(useSettingsUI.getState(), "openSettings").mockImplementation(() => {});
    at("?mcp_oauth=ok&server=mcp-1&registration=cimd&code=SECRET&state=SECRET");
    await mount(<McpOAuthReturn booted />);
    expect(host!.querySelector('[data-testid="mcp-oauth-return"]')!.textContent).toContain("Signed in.");
    expect(text()).toContain("You can close this tab");
    expect(heard).toEqual([{ server: "mcp-1", outcome: "ok" }]);
    expect(JSON.stringify(heard)).not.toContain("SECRET");
    expect(open).not.toHaveBeenCalled(); // no navigation, no Settings takeover
    expect(assign).not.toHaveBeenCalled();
    open.mockRestore();
  });

  it("names the server once the Console can resolve it", async () => {
    replies["GET api/mcp-servers"] = () => ({ servers: [server({ label: "My hosted" })] });
    replies["GET api/mcp-servers/mcp-1/oauth"] = () => ({ serverId: "mcp-1", state: "connected" });
    at("?mcp_oauth=ok&server=mcp-1");
    await mount(<McpOAuthReturn booted />);
    expect(host!.querySelector('[data-testid="mcp-oauth-return"]')!.textContent).toContain("Signed in to My hosted.");
    expect(toasts).toHaveLength(0); // the card says it; no toast on the return tab
  });

  it("a failure names the server too, and never shows the received reason", async () => {
    replies["GET api/mcp-servers"] = () => ({ servers: [server({ label: "My hosted" })] });
    replies["GET api/mcp-servers/mcp-1/oauth"] = () => ({ serverId: "mcp-1", state: "not_signed_in" });
    at("?mcp_oauth=failed&server=mcp-1&reason=" + encodeURIComponent("https://evil.example.com"));
    await mount(<McpOAuthReturn booted />);
    expect(text()).toContain("Sign-in to My hosted did not finish");
    expect(text()).not.toContain("evil");
  });

  it("a failure shows our own words, announces the code, and never the received reason", async () => {
    const heard: unknown[] = [];
    const listener = new FakeChannel("af-mcp-oauth");
    listener.onmessage = (e) => heard.push(e.data);
    at("?mcp_oauth=failed&server=mcp-1&reason=" + encodeURIComponent("https://evil.example.com"));
    await mount(<McpOAuthReturn booted />);
    expect(text()).toContain("Sign-in did not finish");
    expect(text()).not.toContain("evil");
    expect(heard).toEqual([{ server: "mcp-1", outcome: "failed" }]);
  });

  it("announces nothing for a return that names no valid server", async () => {
    const heard: unknown[] = [];
    const listener = new FakeChannel("af-mcp-oauth");
    listener.onmessage = (e) => heard.push(e.data);
    at("?mcp_oauth=failed&server=" + encodeURIComponent("../x"));
    await mount(<McpOAuthReturn booted />);
    expect(heard).toEqual([]);
  });

  it("'Open the Console in this tab' dismisses it and opens Settings on MCP", async () => {
    const open = vi.spyOn(useSettingsUI.getState(), "openSettings").mockImplementation(() => {});
    at("?mcp_oauth=ok&server=mcp-1");
    await mount(<McpOAuthReturn booted />);
    await click(button("Open the Console in this tab"));
    expect(host!.querySelector('[data-testid="mcp-oauth-return"]')).toBeNull();
    expect(open).toHaveBeenCalledWith("mcp");
    open.mockRestore();
  });

  it("'Close this tab' calls window.close() only on click and shows no hint when the tab went away", async () => {
    vi.useFakeTimers();
    const close = vi.fn();
    vi.stubGlobal("close", close);
    at("?mcp_oauth=ok&server=mcp-1");
    await mount(<McpOAuthReturn booted />);
    expect(close).not.toHaveBeenCalled(); // never on mount
    // Rendered outside the settings modal, so the modal-scoped button rules do not reach it: the
    // shared Button (global .ui-btn rules) is what makes primary and secondary look different.
    expect(button("Close this tab")!.className).toContain("ui-btn-primary");
    expect(button("Open the Console in this tab")!.className).toContain("ui-btn-ghost");
    vi.stubGlobal("closed", true);
    await click(button("Close this tab"));
    await act(async () => void vi.advanceTimersByTime(1000));
    expect(close).toHaveBeenCalledTimes(1);
    expect(host!.querySelector('[data-testid="mcp-oauth-return-close-failed"]')).toBeNull();
    vi.useRealTimers();
  });

  it("when the browser refuses to close the tab, hints and keeps 'Open the Console in this tab' working", async () => {
    vi.useFakeTimers();
    const close = vi.fn();
    vi.stubGlobal("close", close);
    vi.stubGlobal("closed", false);
    const open = vi.spyOn(useSettingsUI.getState(), "openSettings").mockImplementation(() => {});
    at("?mcp_oauth=ok&server=mcp-1");
    await mount(<McpOAuthReturn booted />);
    await click(button("Close this tab"));
    expect(host!.querySelector('[data-testid="mcp-oauth-return-close-failed"]')).toBeNull(); // not before the grace period
    await act(async () => void vi.advanceTimersByTime(1000));
    expect(host!.querySelector('[data-testid="mcp-oauth-return-close-failed"]')!.textContent).toContain("could not be closed");
    await click(button("Open the Console in this tab"));
    expect(open).toHaveBeenCalledWith("mcp");
    expect(host!.querySelector('[data-testid="mcp-oauth-return"]')).toBeNull();
    open.mockRestore();
    vi.useRealTimers();
  });
});

describe("Sign in with the status read pending or failed", () => {
  it("is enabled while the status read has not answered", async () => {
    replies["GET api/mcp-servers/mcp-1/oauth"] = () => new Promise(() => {});
    await mount(row());
    expect(button("Sign in")!.disabled).toBe(false);
  });

  it("stays usable after a failed read, which offers a Reload that re-reads", async () => {
    replies["GET api/mcp-servers/mcp-1/oauth"] = () => ({ error: { code: "mcp_not_found" } });
    startReply();
    await mount(row());
    expect(text()).toContain("Could not read the sign-in status");
    expect(button("Sign in")!.disabled).toBe(false);
    setStatus({ state: "connected" });
    await click(button("Reload"));
    expect(host!.querySelector('[data-testid="mcp-oauth-status-error"]')).toBeNull();
    expect(host!.querySelector('[data-testid="mcp-oauth-panel"]')!.getAttribute("data-state")).toBe("connected");
  });

  it("a Sign in pressed before the status arrives still starts a sign-in", async () => {
    replies["GET api/mcp-servers/mcp-1/oauth"] = () => new Promise(() => {});
    startReply();
    await mount(row());
    await click(button("Sign in"));
    expect(tab.location.href).toBe("https://as.example.com/authorize?state=s");
  });
});

describe("unfinished sign-in note", () => {
  it("shows for a pending registration: try again, DCR, and the operator's trusted host", async () => {
    setStatus({ state: "not_signed_in", pendingRegistration: "cimd" });
    await mount(row());
    const note = host!.querySelector('[data-testid="mcp-oauth-unfinished"]')!;
    expect(note.textContent).toContain("never finished");
    expect(note.textContent).toContain("Press Sign in to try again");
    expect(note.textContent).toContain("trust this deployment's host");
    expect(note.textContent).toContain("trusted client hosts");
    expect(button("Retry with dynamic registration")).toBeTruthy();
  });

  it("offers no DCR retry for a pending registration that was not CIMD", async () => {
    setStatus({ state: "not_signed_in", pendingRegistration: "dcr" });
    await mount(row());
    expect(host!.querySelector('[data-testid="mcp-oauth-unfinished"]')).toBeTruthy();
    expect(button("Retry with dynamic registration")).toBeUndefined();
  });

  it("is absent with nothing pending, and when connected", async () => {
    setStatus({ state: "not_signed_in" });
    await mount(row());
    expect(host!.querySelector('[data-testid="mcp-oauth-unfinished"]')).toBeNull();
    act(() => root!.unmount());
    host!.remove();
    setStatus({ state: "connected" });
    await mount(row());
    expect(host!.querySelector('[data-testid="mcp-oauth-unfinished"]')).toBeNull();
    act(() => root!.unmount());
    host!.remove();
    setStatus({ state: "connected", pendingRegistration: "cimd" }); // a re-sign-in the Agent still holds
    await mount(row());
    expect(host!.querySelector('[data-testid="mcp-oauth-unfinished"]')).toBeTruthy();
  });

  it("reads naturally in Japanese", async () => {
    setStatus({ state: "not_signed_in", pendingRegistration: "cimd" });
    await mount(row(), "ja");
    expect(text()).toContain("最後まで終わっていません");
    expect(text()).toContain("信頼するクライアントのホスト");
  });
});

// Keep the imports used even if a test is trimmed.
void OAuthPanel;
void useOAuthFlow;
