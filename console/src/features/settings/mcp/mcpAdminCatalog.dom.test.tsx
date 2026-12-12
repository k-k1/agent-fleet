// The tenant administrator's MCP catalog (ADR 0150 decisions 5 and 6): a pinned definition shows
// where it came from, the daily check's notes, the issuer a member reported as a hint, and the
// confirmation of a new authorization server, which repeats its request with the token a 409
// mcp_catalog_confirm gave; a catalog entry is distributed the same way, and a newer version
// adopted into the pinned definition.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const calls: { method: string; path: string; body?: unknown }[] = [];
let servers: unknown[] = [];
let routes: Record<string, (body: unknown) => unknown> = {};
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: async (path: string) => {
    calls.push({ method: "GET", path });
    if (path.startsWith("api/admin/mcp-servers?")) return { tenant: "sales", servers };
    if (path === "api/mcp-catalog") return { enabled: true, policy: "official", policyIsDefault: true };
    const f = routes["GET " + path];
    return f ? f(undefined) : {};
  },
  apiJSON: async (path: string, method: string, body?: unknown) => {
    calls.push({ method, path, body });
    const f = routes[method + " " + path];
    return f ? f(body) : {};
  },
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));

const { McpAdminView } = await import("./mcpAdmin.tsx");
const { setLocale } = await import("../../../lib/i18n/index.ts");

const OLD = "https://auth.example.com/old";
const NEW = "https://auth.example.com/new";
const ref = { registry: "https://registry.modelcontextprotocol.io", name: "com.example/mcp", version: "1.0.0", remoteIndex: 0, url: "https://mcp.example.com/mcp", issuer: OLD, pinGen: 1 };
const pinned = {
  id: "def-1", name: "example-mcp", label: "Example", transport: "http", url: ref.url, enabled: true, auth: "oauth",
  targets: { assistant: true, session: true }, revision: 3, catalog_ref: ref,
};
const STATUS = "api/admin/tenants/sales/mcp-catalog/status";
const ISSUER = "api/admin/tenants/sales/mcp-servers/def-1/catalog-issuer";
const DISTRIBUTE = "api/admin/tenants/sales/mcp-catalog/distribute";

let root: Root, host: HTMLDivElement;
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  routes = {};
  servers = [pinned];
  setLocale("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setLocale("ja");
});

const settle = async () => {
  for (let i = 0; i < 4; i++) await act(async () => {});
};
async function mount() {
  await act(async () => root.render(<McpAdminView tenants={[{ slug: "sales", name: "Sales" } as never]} />));
  await settle();
}
const text = () => document.body.textContent || "";
const button = (label: string) =>
  Array.from(document.body.querySelectorAll("button")).find((b) => (b.textContent || "").trim() === label) as HTMLButtonElement | undefined;
const click = async (b: HTMLElement | null | undefined) => {
  expect(b).toBeTruthy();
  await act(async () => b!.dispatchEvent(new MouseEvent("click", { bubbles: true })));
  await settle();
};
const submit = async () => {
  const form = document.body.querySelector("form.mcp-catalog-add") as HTMLFormElement;
  expect(form).toBeTruthy();
  await act(async () => form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
  await settle();
};
const sent = (path: string) => calls.filter((c) => c.method === "POST" && c.path === path).map((c) => c.body);
const confirm409 = (extra: object) => ({
  error: { code: "mcp_catalog_confirm", message: "confirm" },
  confirm: { badge: "third-party", reason: "third-party;issuer-moved:auth.example.com,ab>auth.example.com,cd", token: "tok-1" },
  ...extra,
});

describe("a pinned tenant definition", () => {
  it("shows its entry, the daily check and the reported issuer as a hint", async () => {
    servers = [{ ...pinned, catalog_issuer_pending: NEW }];
    routes["GET " + STATUS] = () => ({
      refs: [{ id: "def-1", name: ref.name, version: "1.0.0", remoteIndex: 0, state: "checked", status: "deleted", statusMessage: "withdrawn",
        newer: { version: "1.1.0", status: "active", change: "none" } }],
    });
    await mount();
    expect(text()).toContain("Catalog");
    expect(text()).toContain("From the catalog: com.example/mcp 1.0.0");
    expect(document.body.querySelector('[data-note="deleted"]')?.textContent).toContain("withdrawn");
    expect(document.body.querySelector('[data-note="issuer-pending"]')?.textContent).toContain(NEW);
    expect(text()).toContain("It was not verified and decides nothing");
    expect(button("Adopt 1.1.0")).toBeTruthy();
    expect(calls.some((c) => c.path === STATUS)).toBe(true);
  });

  it("says a version the tenants' pool does not hold is not checked", async () => {
    routes["GET " + STATUS] = () => ({ refs: [{ id: "def-1", name: ref.name, version: "1.0.0", remoteIndex: 0, state: "untracked" }] });
    await mount();
    expect(document.body.querySelector('[data-note="untracked"]')?.textContent).toContain("bounded number of versions across all tenants");
  });

  it("confirms the issuer its own test selects, with the token the 409 gave", async () => {
    servers = [{ ...pinned, catalog_issuer_pending: NEW }];
    let n = 0;
    routes["POST " + ISSUER] = () =>
      ++n === 1
        ? confirm409({ target: { ...ref, version: "1.0.0", issuer: NEW }, pinned: ref, issuerCheck: { comparison: "same-host", observedIssuer: "https://auth.example.com/…", observedAt: "2026-12-01T00:00:00Z" } })
        : { server: { id: "def-1", name: "example-mcp", revision: 4, url: ref.url, catalogRef: { ...ref, issuer: NEW } } };
    await mount();
    await click(button("Confirm a new authorization server"));
    const input = document.body.querySelector('input[type="url"]') as HTMLInputElement;
    expect(input.value).toBe(NEW);
    await submit();
    const panel = document.body.querySelector('[data-testid="mcp-catalog-confirm"]');
    expect(panel?.textContent).toContain(OLD);
    expect(panel?.textContent).toContain(NEW);
    expect(panel?.querySelector('[data-reason="issuer-moved"]')).toBeTruthy();
    expect(panel?.querySelector('[data-issuer-check="same-host"]')).toBeTruthy();
    await submit();
    expect(sent(ISSUER)).toEqual([{ issuer: NEW }, { issuer: NEW, confirm: "tok-1" }]);
    expect(document.body.querySelector('[data-testid="mcp-catalog-confirm"]')).toBeNull();
    expect(calls.filter((c) => c.path.startsWith("api/admin/mcp-servers?")).length).toBeGreaterThan(1);
  });

  it("offers the confirmation with nothing pending, and shows a stale test as a refusal", async () => {
    routes["POST " + ISSUER] = () => ({ error: { code: "mcp_catalog_issuer_stale", message: "stale" } });
    await mount();
    await click(button("Confirm a new authorization server"));
    const input = document.body.querySelector('input[type="url"]') as HTMLInputElement;
    expect(input.value).toBe("");
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, NEW);
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await submit();
    expect(sent(ISSUER)).toEqual([{ issuer: NEW }]);
    expect(text()).toContain("Your connection test selected another authorization server");
    expect(document.body.querySelector('[data-testid="mcp-catalog-confirm"]')).toBeNull();
  });

  it("offers no issuer confirmation for a definition pinned to no OAuth", async () => {
    servers = [{ ...pinned, auth: undefined, catalog_ref: { ...ref, issuer: undefined, noOAuth: true } }];
    await mount();
    expect(button("Confirm a new authorization server")).toBeUndefined();
  });

  it("adopts a newer version in place, keeping the definition's own fields", async () => {
    routes["GET " + STATUS] = () => ({
      refs: [{ id: "def-1", name: ref.name, version: "1.0.0", remoteIndex: 0, state: "checked", newer: { version: "1.1.0", status: "active", change: "url" } }],
    });
    let n = 0;
    routes["POST " + DISTRIBUTE] = () =>
      ++n === 1 ? confirm409({ target: { ...ref, version: "1.1.0" } }) : { server: { id: "def-1", name: "example-mcp", revision: 4, url: ref.url, catalogRef: ref }, adopted: true };
    await mount();
    await click(button("Adopt 1.1.0"));
    expect(document.body.querySelector('input[aria-label="ID"]')).toBeNull();
    await submit();
    await submit();
    expect(sent(DISTRIBUTE)).toEqual([
      { name: ref.name, version: "1.1.0", remoteIndex: 0, adoptId: "def-1" },
      { name: ref.name, version: "1.1.0", remoteIndex: 0, adoptId: "def-1", confirm: "tok-1" },
    ]);
  });
});

describe("the pinned row's form", () => {
  it("keeps the URL as distributed and says why", async () => {
    await mount();
    await click(button("Edit"));
    const url = document.body.querySelector('input[placeholder="https://"]') as HTMLInputElement;
    expect(url.readOnly).toBe(true);
    expect(document.body.querySelector('[data-testid="adm-mcp-pinned-hint"]')).toBeTruthy();
    expect((document.body.querySelector("fieldset.adm-mcp-auth") as HTMLFieldSetElement).disabled).toBe(true);
  });
});

describe("distributing from the catalog", () => {
  it("offers any remote the Registry still offers, and distributes with the placement chosen", async () => {
    servers = [];
    routes["GET api/mcp-catalog/search?q=example"] = () => ({
      query: "example", policy: "official", fetchedAt: "", truncated: false, hiddenCount: 0,
      entries: [
        { name: "com.example/mcp", version: "2.0.0", title: "Example", status: "active", official: true, remotes: [
          { index: 0, url: "https://mcp.example.com/mcp", badge: { kind: "warning" }, hidden: false, addable: false, notAddable: "warning", hasVariables: false },
          { index: 1, url: "https://mcp.example.com/{tenant}", badge: { kind: "official" }, hidden: false, addable: false, notAddable: "variables", hasVariables: true },
        ] },
      ],
    });
    routes["POST " + DISTRIBUTE] = () => ({ server: { id: "n1", name: "example-mcp", revision: 1, url: "https://mcp.example.com/mcp", catalogRef: ref }, egress: [] });
    await mount();
    await click(button("Add from the MCP catalog"));
    expect(document.body.querySelector('[data-testid="mcp-catalog-policy"]')).toBeNull();
    const q = document.body.querySelector('input[type="search"]') as HTMLInputElement;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(q, "example");
      q.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => (q.form as HTMLFormElement).dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    await settle();
    const remotes = document.body.querySelectorAll(".mcp-catalog-remote");
    expect(remotes).toHaveLength(2);
    expect(Array.from(remotes[0].querySelectorAll("button")).map((b) => b.textContent)).toEqual(["Distribute"]);
    expect(remotes[1].querySelector("button")).toBeNull();
    await click(remotes[0].querySelector("button"));
    const session = Array.from(document.body.querySelectorAll<HTMLInputElement>('fieldset.mcp-catalog-targets input[type="checkbox"]'))[1];
    await click(session);
    await submit();
    expect(sent(DISTRIBUTE)).toEqual([
      { name: "com.example/mcp", version: "2.0.0", remoteIndex: 0, defName: "example-mcp", label: "Example", targets: { assistant: true, session: false } },
    ]);
  });
});
