// The MCP catalog in the Console (ADR 0150): the search with its badges and the "show all" toggle,
// the add and its refusals, the notices on a definition added from the catalog, the confirmation a
// sign-in asks for when the issuer changed, and the tenant admin's policy card.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const calls: { path: string; method: string; body?: any }[] = [];
let replies: Record<string, (body: any, path: string) => any> = {};
const confirms: { title?: string; body?: unknown; danger?: boolean }[] = [];
const confirmAnswer = { value: true };
const toasts: { m: string; kind?: string }[] = [];

vi.mock("../../../core/api/client.ts", async () => {
  const actual = await vi.importActual<any>("../../../core/api/client.ts");
  const route = async (path: string, method: string, body?: any) => {
    calls.push({ path, method, body });
    const bare = path.split("?")[0];
    const f = replies[method + " " + path] ?? replies[method + " " + bare];
    if (!f) throw new Error("unexpected call " + method + " " + path);
    return f(body, path);
  };
  return {
    ...actual,
    api: (path: string) => route(path, "GET"),
    apiJSON: (path: string, method: string, body?: unknown) => route(path, method, body),
  };
});
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({
  useConfirm: () => async (o: { title?: string; body?: unknown; danger?: boolean }) => {
    confirms.push(o);
    return confirmAnswer.value;
  },
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => (m: string, o?: { kind?: string }) => void toasts.push({ m, kind: o?.kind }) }));

const { McpCatalog } = await import("./McpCatalog.tsx");
const { ServerRow } = await import("./mcpServerRow.tsx");
const { CatalogPolicyCard } = await import("./mcpCatalogPolicy.tsx");
const { setLocale } = await import("../../../lib/i18n/index.ts");
import type { McpServer } from "./mcpWire.ts";
import type { CatalogInfo, CatalogRefStatus, CatalogRemote, CatalogSearch } from "./mcpCatalogWire.ts";

let root: Root | null = null;
let host: HTMLDivElement | null = null;
let tab: { closed: boolean; close: ReturnType<typeof vi.fn>; location: { href: string }; opener: unknown };

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  // The catalog also reads the tenant's featured list; none is held unless a test says so.
  replies = { "GET api/mcp-catalog/featured": () => ({ policy: "official", policyIsDefault: true, held: false, items: [], leftOut: 0 }) };
  confirms.length = 0;
  confirmAnswer.value = true;
  toasts.length = 0;
  tab = { closed: false, close: vi.fn(), location: { href: "" }, opener: {} };
  vi.stubGlobal("open", vi.fn(() => tab));
});
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = host = null;
  vi.unstubAllGlobals();
  setLocale("ja");
});

async function mount(node: React.ReactNode, locale: "en" | "ja" = "en") {
  setLocale(locale);
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => root!.render(node));
  await act(async () => {});
}
const text = () => document.body.textContent || "";
const button = (label: string) =>
  Array.from(document.body.querySelectorAll("button")).find((b) => (b.textContent || "").trim() === label) as HTMLButtonElement | undefined;
const click = async (b: HTMLElement | undefined | null) => {
  expect(b).toBeTruthy();
  await act(async () => b!.dispatchEvent(new MouseEvent("click", { bubbles: true })));
  await act(async () => {});
};
const type = async (el: HTMLInputElement, value: string) => {
  const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  await act(async () => {
    set.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
};
const submit = async (form: HTMLFormElement) => {
  await act(async () => form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
  await act(async () => {});
};

const judged = { verdictAt: "2026-12-08T10:37:36Z", readAt: "2026-12-07T09:00:00Z", originUrl: "https://mcporigin.dev/server/?name=com.notion%2Fmcp" };
const rem = (index: number, over: Partial<CatalogRemote>): CatalogRemote => ({
  index, url: `https://r${index}.example/mcp`, hasVariables: false, badge: { kind: "official" }, hidden: false, addable: true, ...over,
});
const search: CatalogSearch = {
  query: "notion", policy: "official", policyIsDefault: true, fetchedAt: "2026-12-10T00:00:00Z", truncated: false, hiddenCount: 2,
  entries: [
    {
      name: "com.notion/mcp", version: "1.0.0", title: "Notion", status: "active", official: true,
      remotes: [rem(0, { url: "https://mcp.notion.com/mcp", badge: { kind: "official", organisation: "notion", organisationName: "Notion" }, issuerHost: "mcp.notion.com", ...judged })],
    },
    {
      name: "com.insightfulpipe/notion", version: "2", status: "active", official: true,
      remotes: [
        rem(0, {
          badge: { kind: "third-party", brand: { match: "term", organisation: "Notion" }, operatorDomain: "insightfulmcp.com", reasons: ["claims Notion"] },
          addable: false, notAddable: "policy", ...judged,
        }),
      ],
    },
    {
      name: "io.example/look", version: "1", status: "active", official: true,
      remotes: [
        rem(0, {
          badge: { kind: "warning", warningFacts: [{ fact: "lookalike", domain: "n0tion.example", organisation: "Notion", match: "term" }] },
          addable: false, notAddable: "warning", ...judged,
        }),
        rem(1, { badge: { kind: "operator-not-confirmed", unconfirmedBy: "github-namespace" }, hidden: true, addable: false, notAddable: "policy" }),
      ],
    },
    {
      name: "io.example/unjudged", version: "1", status: "active", official: true,
      remotes: [rem(0, { badge: { kind: "not-judged" }, hidden: true, addable: false, notAddable: "policy" })],
    },
  ],
};
const info: CatalogInfo = { enabled: true, policy: "official", policyIsDefault: true };

async function searchFor(q = "notion") {
  replies["GET api/mcp-catalog/search"] = () => search;
  const onAdded = vi.fn();
  await mount(<McpCatalog info={info} servers={[]} onAdded={onAdded} onClose={() => {}} />);
  await type(document.querySelector<HTMLInputElement>('input[type="search"]')!, q);
  await submit(document.querySelector<HTMLFormElement>("form.mcp-catalog-search")!);
  return onAdded;
}
const entryEl = (name: string) => document.querySelector(`[data-entry="${name}"]`);

describe("the catalog search", () => {
  it("sends the query encoded, and shows the tenant's policy, saying it is the default", async () => {
    await searchFor("notion & co");
    expect(calls.filter((c) => c.path.startsWith("api/mcp-catalog/search"))[0].path).toBe("api/mcp-catalog/search?q=notion%20%26%20co");
    expect(document.querySelector('[data-testid="mcp-catalog-policy"]')!.textContent).toContain("Official only");
    expect(document.querySelector('[data-testid="mcp-catalog-policy"]')!.textContent).toContain("the default");
  });

  it("keeps Operator not confirmed and Not judged behind show all, with their count", async () => {
    await searchFor();
    expect(entryEl("io.example/unjudged")).toBeNull();
    expect(entryEl("io.example/look")!.querySelector('[data-remote="1"]')).toBeNull();
    expect(text()).toContain("2 remotes whose operator is not confirmed");
    await click(button("Show all (+2)"));
    expect(entryEl("io.example/unjudged")).not.toBeNull();
    expect(entryEl("io.example/look")!.querySelector('[data-remote="1"]')).not.toBeNull();
    expect(button("Show confirmed only")!.getAttribute("aria-pressed")).toBe("true");
  });

  it("words each badge with what it names, its two times and the link to mcporigin", async () => {
    await searchFor();
    await click(button("Show all (+2)"));
    const official = entryEl("com.notion/mcp")!.textContent!;
    expect(official).toContain("Official: Notion");
    expect(official).toContain("Verdict published");
    expect(official).toContain("Remote read");
    expect(official).toContain("Signs in at mcp.notion.com");
    expect(entryEl("com.notion/mcp")!.querySelector('a[href^="https://mcporigin.dev/server/"]')).not.toBeNull();
    expect(entryEl("com.insightfulpipe/notion")!.textContent).toContain("for Notion, run by insightfulmcp.com");
    expect(entryEl("com.insightfulpipe/notion")!.textContent).toContain("claims Notion");
    expect(entryEl("io.example/look")!.textContent).toContain("n0tion.example imitates Notion");
    expect(entryEl("io.example/look")!.textContent).toContain("mcporigin's reason: github-namespace");
    const unjudged = entryEl("io.example/unjudged")!;
    expect(unjudged.textContent).toContain("Not judged");
    expect(unjudged.textContent).not.toContain("Verdict published");
    expect(unjudged.querySelector("a")).toBeNull();
  });

  it("offers an add only where the remote is addable, and says why elsewhere, naming the policy's level", async () => {
    await searchFor();
    expect(entryEl("com.notion/mcp")!.querySelector("button")!.textContent).toBe("Add…");
    expect(entryEl("com.insightfulpipe/notion")!.querySelector("button")).toBeNull();
    expect(entryEl("com.insightfulpipe/notion")!.textContent).toContain("This organisation allows: Official only.");
    expect(entryEl("io.example/look")!.textContent).toContain("cannot be added from the catalog by a member");
  });

  it("links to mcporigin only, never to a page the field names elsewhere", async () => {
    search.entries[0].remotes[0].originUrl = "https://evil.example/server";
    try {
      await searchFor();
      expect(entryEl("com.notion/mcp")!.querySelector("a")).toBeNull();
    } finally {
      search.entries[0].remotes[0].originUrl = judged.originUrl;
    }
  });

  it("names the policy the results were judged by, not the one the tab opened with", async () => {
    replies["GET api/mcp-catalog/search"] = () => ({ ...search, policy: "not-warning", policyIsDefault: undefined });
    await mount(<McpCatalog info={info} servers={[]} onAdded={() => {}} onClose={() => {}} />);
    expect(document.querySelector('[data-testid="mcp-catalog-policy"]')!.textContent).toContain("the default");
    await type(document.querySelector<HTMLInputElement>('input[type="search"]')!, "notion");
    await submit(document.querySelector<HTMLFormElement>("form.mcp-catalog-search")!);
    const line = document.querySelector('[data-testid="mcp-catalog-policy"]')!.textContent!;
    expect(line).toContain("Anything not marked Warning");
    // The answer did not say the level is the default, so the earlier read's note is not carried on.
    expect(line).not.toContain("the default");
    expect(entryEl("com.insightfulpipe/notion")!.textContent).not.toContain("Official only");
  });

  it("links mcporigin over https at its own origin only", async () => {
    for (const bad of ["https://mcporigin.dev:8443/server/", "blob:https://mcporigin.dev/0f0e", "http://mcporigin.dev/server/", "https://mcporigin.dev.evil.example/server/"]) {
      search.entries[0].remotes[0].originUrl = bad;
      try {
        await searchFor();
        expect(entryEl("com.notion/mcp")!.querySelector("a"), bad).toBeNull();
      } finally {
        search.entries[0].remotes[0].originUrl = judged.originUrl;
        act(() => root?.unmount());
        host?.remove();
        root = host = null;
      }
    }
  });

  it("shows the publisher's website as text, and links mcporigin's own origin only", async () => {
    search.entries[0].websiteUrl = "https://notion.example/home";
    search.entries[0].remotes[0].originUrl = "https://mcporigin.dev:8443/server/?name=x";
    try {
      await searchFor();
      const e = entryEl("com.notion/mcp")!;
      expect(e.querySelector("a")).toBeNull();
      expect(e.querySelector("[data-website]")!.textContent).toBe("Website, as the Registry lists it: https://notion.example/home");
    } finally {
      delete search.entries[0].websiteUrl;
      search.entries[0].remotes[0].originUrl = judged.originUrl;
    }
  });

  it("says the catalog is off or busy in the error's words", async () => {
    replies["GET api/mcp-catalog/search"] = () => ({ error: { code: "mcp_catalog_busy", status: 503 } });
    await mount(<McpCatalog info={info} servers={[]} onAdded={() => {}} onClose={() => {}} />);
    await type(document.querySelector<HTMLInputElement>('input[type="search"]')!, "notion");
    await submit(document.querySelector<HTMLFormElement>("form.mcp-catalog-search")!);
    expect(document.querySelector('[role="alert"]')!.textContent).toContain("The MCP catalog is busy");
  });
});

describe("the add", () => {
  const openAdd = async () => {
    const onAdded = await searchFor();
    await click(entryEl("com.notion/mcp")!.querySelector("button"));
    return onAdded;
  };

  it("sends the entry's name, version and index with the definition's name, never a URL", async () => {
    replies["POST api/mcp-catalog/add"] = () => ({ server: { id: "mcp-1" }, probe: { ok: true, toolCount: 3 }, badge: { kind: "official" }, egress: [] });
    const onAdded = await openAdd();
    expect((document.querySelector<HTMLInputElement>('input[aria-label="ID"]')!).value).toBe("notion-mcp");
    await submit(document.querySelector<HTMLFormElement>("form.mcp-catalog-add")!);
    expect(calls.find((c) => c.path === "api/mcp-catalog/add")!.body).toEqual({
      name: "com.notion/mcp", version: "1.0.0", remoteIndex: 0, defName: "notion-mcp", label: "Notion",
    });
    expect(onAdded).toHaveBeenCalledTimes(1);
    expect(toasts.map((t) => t.m)).toContain("Notion was added.");
  });

  it("says which hosts it asked access for, and which it could not", async () => {
    replies["POST api/mcp-catalog/add"] = () => ({
      server: { id: "mcp-1" }, probe: { ok: true, toolCount: 1 }, badge: { kind: "official" },
      egress: [{ host: "mcp.notion.com", state: "proposed" }, { host: "api.notion.com", state: "active" }, { host: "x.example", state: "capped" }],
    });
    await openAdd();
    await submit(document.querySelector<HTMLFormElement>("form.mcp-catalog-add")!);
    const msgs = toasts.map((t) => t.m).join("\n");
    expect(msgs).toContain("Requested access from your Workspace to mcp.notion.com.");
    expect(msgs).not.toContain("api.notion.com");
    expect(msgs).toContain("x.example was not requested");
  });

  it("shows a refusal in its own words with the connection test it ran, and stores nothing", async () => {
    replies["POST api/mcp-catalog/add"] = () => ({
      error: { code: "catalog_issuer_mismatch", status: 409, probe: { ok: false, toolCount: 0, error: "HTTP 401", code: "http_status", params: { status: "401" } } },
    });
    const onAdded = await openAdd();
    await submit(document.querySelector<HTMLFormElement>("form.mcp-catalog-add")!);
    const alert = document.querySelector(".mcp-catalog-refusal")!;
    expect(alert.textContent).toContain("signs in at a different host");
    expect(alert.querySelector(".mcp-probe, [class*='probe']")).not.toBeNull();
    expect(onAdded).not.toHaveBeenCalled();
  });

  it("never shows a header value the member typed, even when the answer repeats it", async () => {
    search.entries[0].remotes[0].headers = [{ name: "X-Api-Key", isRequired: true, isSecret: true }];
    replies["POST api/mcp-catalog/add"] = () => ({
      error: {
        code: "catalog_probe_inconclusive", message: "refused sekret-123", status: 409,
        probe: { ok: false, toolCount: 0, elapsedMs: 1, error: "bad key sekret-123", detail: "echo: sekret-123", tools: ["t-sekret-123"] },
      },
    });
    try {
      await openAdd();
      await type(document.querySelector<HTMLInputElement>('input[aria-label="X-Api-Key"]')!, "sekret-123");
      await submit(document.querySelector<HTMLFormElement>("form.mcp-catalog-add")!);
      const alert = document.querySelector(".mcp-catalog-refusal")!;
      expect(alert.textContent).toContain("***");
      // The typed value stays in its own (password) field only.
      expect(text()).not.toContain("sekret-123");
    } finally {
      delete search.entries[0].remotes[0].headers;
    }
  });

  it("takes header names an object would inherit as names like any other", async () => {
    search.entries[0].remotes[0].headers = [
      { name: "constructor", isRequired: true, isSecret: false },
      { name: "toString", isRequired: false, isSecret: false },
    ];
    try {
      await openAdd();
      await submit(document.querySelector<HTMLFormElement>("form.mcp-catalog-add")!);
      expect(text()).toContain("Enter constructor.");
      expect(calls.some((c) => c.path === "api/mcp-catalog/add")).toBe(false);
      await type(document.querySelector<HTMLInputElement>('input[aria-label="constructor"]')!, "c1");
      replies["POST api/mcp-catalog/add"] = () => ({ server: { id: "mcp-1" }, badge: { kind: "official" }, egress: [] });
      await submit(document.querySelector<HTMLFormElement>("form.mcp-catalog-add")!);
      expect(calls.find((c) => c.path === "api/mcp-catalog/add")!.body.headers).toEqual({ constructor: "c1" });
    } finally {
      delete search.entries[0].remotes[0].headers;
    }
  });

  it("asks for a required header before sending anything", async () => {
    search.entries[0].remotes[0].headers = [{ name: "X-Api-Key", isRequired: true, isSecret: true }];
    try {
      await openAdd();
      expect(document.querySelector<HTMLInputElement>('input[aria-label="X-Api-Key"]')!.type).toBe("password");
      await submit(document.querySelector<HTMLFormElement>("form.mcp-catalog-add")!);
      expect(text()).toContain("Enter X-Api-Key.");
      expect(calls.some((c) => c.path === "api/mcp-catalog/add")).toBe(false);
      await type(document.querySelector<HTMLInputElement>('input[aria-label="X-Api-Key"]')!, "k1");
      replies["POST api/mcp-catalog/add"] = () => ({ server: { id: "mcp-1" }, badge: { kind: "official" }, egress: [] });
      await submit(document.querySelector<HTMLFormElement>("form.mcp-catalog-add")!);
      expect(calls.find((c) => c.path === "api/mcp-catalog/add")!.body.headers).toEqual({ "X-Api-Key": "k1" });
    } finally {
      delete search.entries[0].remotes[0].headers;
    }
  });
});

const ref = { registry: "https://registry.modelcontextprotocol.io", name: "com.notion/mcp", version: "1.0.0", remoteIndex: 0, url: "https://mcp.notion.com/mcp", issuer: "https://mcp.notion.com" };
const server = (over: Partial<McpServer> = {}): McpServer => ({
  id: "mcp-1", name: "notion-mcp", label: "Notion", origin: "user", transport: "http", url: "https://mcp.notion.com/mcp",
  auth: "oauth", enabled: true, targets: { assistant: false, session: true }, editable: true, ready: true, catalogRef: ref, ...over,
});
const row = (s: McpServer, catalog?: CatalogRefStatus) => (
  <ServerRow s={s} catalog={catalog} egress={null} onProposed={() => {}} onEdit={() => {}} onTest={() => {}} onToggle={() => {}} onDelete={() => {}} onEnterSecrets={() => {}} />
);

describe("a definition added from the catalog", () => {
  beforeEach(() => {
    replies["GET api/mcp-servers/mcp-1/oauth"] = () => ({ serverId: "mcp-1", state: "not_signed_in" });
  });

  it("says where it came from, its badge now, and the check's notices", async () => {
    await mount(
      row(server(), {
        id: "mcp-1", name: ref.name, version: ref.version, remoteIndex: 0, state: "checked", status: "deleted", statusMessage: "withdrawn by the publisher",
        badge: { kind: "warning" }, issuer: "different-host", newer: { version: "2.0.0", status: "active", change: "host", remote: { index: 0, url: "https://x", badge: { kind: "official", organisationName: "Notion" } } },
      }),
    );
    const box = document.querySelector('[data-testid="mcp-catalog-row"]')!;
    expect(box.textContent).toContain("From the catalog: com.notion/mcp 1.0.0");
    expect(box.querySelector('[data-badge="warning"]')).not.toBeNull();
    expect(box.querySelector('[data-note="deleted"]')!.textContent).toContain("The Registry says: withdrawn by the publisher");
    expect(box.querySelector('[data-note="issuer-differs"]')).not.toBeNull();
    const newer = box.querySelector('[data-note="newer"]')!.textContent!;
    expect(newer).toContain("Version 2.0.0 is available.");
    expect(newer).toContain("It moves to another host.");
    expect(newer).toContain("Official: Notion");
  });

  it("says a stale check is not current, in Japanese too", async () => {
    await mount(row(server(), { id: "mcp-1", name: ref.name, version: ref.version, remoteIndex: 0, state: "checked", status: "active", stale: true, checkedAt: "2026-12-01T00:00:00Z" }), "ja");
    expect(document.querySelector('[data-note="stale"]')!.textContent).toContain("から確認できていません");
  });

  it("shows nothing of the catalog on a definition without a reference", async () => {
    await mount(row(server({ catalogRef: undefined })));
    expect(document.querySelector('[data-testid="mcp-catalog-row"]')).toBeNull();
  });
});

describe("a sign-in whose issuer changed", () => {
  beforeEach(() => {
    replies["GET api/mcp-servers/mcp-1/oauth"] = () => ({ serverId: "mcp-1", state: "not_signed_in" });
  });
  let starts = 0;
  // The verdict for the remote the definition was added from: same registry, same URL.
  const verdictFor = (over: Partial<CatalogRemote>) => ({ ...rem(0, { url: ref.url, ...judged, ...over }), registry: ref.registry, status: "active" });
  const renderBody = async () => {
    const body = document.createElement("div");
    const r2 = createRoot(body);
    await act(async () => r2.render(confirms[0].body as React.ReactElement));
    const out = { text: body.textContent || "", note: body.querySelector("[data-issuer-note]")?.getAttribute("data-issuer-note"), badge: !!body.querySelector("[data-badge]") };
    act(() => r2.unmount());
    return out;
  };
  const stopThenStart = () => {
    starts = 0;
    replies["POST api/mcp-servers/mcp-1/oauth/start"] = () =>
      ++starts === 1
        ? { error: { code: "catalog_issuer_changed", issuer: "https://login.other.example", status: 409 } }
        : { authorize_url: "https://login.other.example/authorize?x=1", issuer: "https://login.other.example" };
  };

  it("shows the new issuer with mcporigin's verdict now, records it once confirmed, and signs in", async () => {
    stopThenStart();
    replies["GET api/mcp-catalog/verdict"] = () => verdictFor({ badge: { kind: "warning", reasons: ["the issuer moved"] }, issuerHost: "login.other.example" });
    replies["POST api/mcp-servers/catalog-issuer"] = () => ({ ...server(), catalogRef: { ...ref, issuer: "https://login.other.example" } });
    await mount(row(server()));
    await click(button("Sign in"));
    expect(calls.find((c) => c.path.startsWith("api/mcp-catalog/verdict"))!.path).toBe("api/mcp-catalog/verdict?name=com.notion%2Fmcp&version=1.0.0&index=0");
    expect(confirms).toHaveLength(1);
    // A Warning is shown, not refused: confirming an issuer is not an add.
    expect(confirms[0].danger).toBe(true);
    const body = await renderBody();
    expect(body.text).toContain("now signs in at https://login.other.example");
    expect(body.text).toContain("the issuer moved");
    expect(body.note).toBe("same");
    expect(body.text).toContain("mcporigin also observed it signing in at login.other.example.");
    expect(calls.find((c) => c.path === "api/mcp-servers/catalog-issuer")!.body).toEqual({ id: "mcp-1", issuer: "https://login.other.example" });
    expect(starts).toBe(2);
    const order = calls.map((c) => c.method + " " + c.path.split("?")[0]).filter((p) => !p.endsWith("/oauth"));
    expect(order).toEqual([
      "POST api/mcp-servers/mcp-1/oauth/start",
      "GET api/mcp-catalog/verdict",
      "POST api/mcp-servers/catalog-issuer",
      "POST api/mcp-servers/mcp-1/oauth/start",
    ]);
    // The retry is the sign-in itself: the tab opened by the click goes to the new issuer.
    expect(tab.location.href).toBe("https://login.other.example/authorize?x=1");
  });

  it("is not alarming for an Official verdict that observed the same host", async () => {
    stopThenStart();
    confirmAnswer.value = false;
    replies["GET api/mcp-catalog/verdict"] = () => verdictFor({ badge: { kind: "official", organisationName: "Notion" }, issuerHost: "login.other.example" });
    await mount(row(server()));
    await click(button("Sign in"));
    expect(confirms[0].danger).toBe(false);
  });

  it("states it when mcporigin observed another sign-in host, without its own issuer line", async () => {
    stopThenStart();
    confirmAnswer.value = false;
    replies["GET api/mcp-catalog/verdict"] = () => verdictFor({ badge: { kind: "official", organisationName: "Notion" }, issuerHost: "mcp.notion.com" });
    await mount(row(server()));
    await click(button("Sign in"));
    expect(confirms[0].danger).toBe(true);
    const body = await renderBody();
    expect(body.note).toBe("other");
    expect(body.text).toContain("mcporigin observed it signing in at mcp.notion.com, not at login.other.example.");
    expect(body.text).not.toContain("Signs in at");
  });

  it("shows no verdict read for another registry or another remote at the same place", async () => {
    for (const other of [{ registry: "https://registry.other.example" }, { url: "https://elsewhere.example/mcp" }]) {
      stopThenStart();
      confirms.length = 0;
      confirmAnswer.value = false;
      replies["GET api/mcp-catalog/verdict"] = () => ({ ...verdictFor({ badge: { kind: "official", organisationName: "Notion" }, issuerHost: "login.other.example" }), ...other });
      await mount(row(server()));
      await click(button("Sign in"));
      expect(confirms[0].danger).toBe(true);
      const body = await renderBody();
      expect(body.note).toBe("other-target");
      expect(body.badge).toBe(false);
      expect(body.text).not.toContain("Official");
      act(() => root?.unmount());
      host?.remove();
    }
  });

  it("records nothing and signs in nowhere when the member declines", async () => {
    stopThenStart();
    confirmAnswer.value = false;
    replies["GET api/mcp-catalog/verdict"] = () => verdictFor({});
    await mount(row(server()));
    await click(button("Sign in"));
    expect(calls.some((c) => c.path === "api/mcp-servers/catalog-issuer")).toBe(false);
    expect(starts).toBe(1);
    expect(tab.close).toHaveBeenCalled();
  });

  it("still asks when mcporigin cannot be read, saying so", async () => {
    stopThenStart();
    confirmAnswer.value = false;
    replies["GET api/mcp-catalog/verdict"] = () => ({ error: { code: "mcp_catalog_origin_unavailable", status: 503 } });
    await mount(row(server()));
    await click(button("Sign in"));
    expect(confirms).toHaveLength(1);
    expect(confirms[0].danger).toBe(true);
    const body = await renderBody();
    expect(body.note).toBe("unread");
    expect(body.text).toContain("mcporigin's verdict could not be read");
  });
});

describe("the tenant's catalog policy", () => {
  it("shows the default and that the deployment has the catalog off, and stores a level", async () => {
    replies["GET api/admin/tenants/acme/mcp-catalog-policy"] = () => ({ tenant: "acme", policy: "official", isDefault: true, served: false });
    replies["PUT api/admin/tenants/acme/mcp-catalog-policy"] = (b) => ({ tenant: "acme", policy: b.policy, isDefault: false, served: false });
    await mount(<CatalogPolicyCard slug="acme" />);
    const card = document.querySelector('[data-testid="mcp-catalog-policy-card"]')!;
    expect(card.textContent).toContain("Not chosen yet: Official only applies.");
    expect(card.textContent).toContain("turned off on this deployment");
    expect(card.textContent).toContain("not a boundary");
    await click(button("Official and the publisher's own domain"));
    expect(calls.find((c) => c.method === "PUT")!.body).toEqual({ policy: "own-domain" });
    expect(card.textContent).not.toContain("Not chosen yet");
    expect(card.querySelector(".seg-btn--active")!.textContent).toBe("Official and the publisher's own domain");
    expect(card.querySelector('[role="status"]')!.textContent).toBe("Saved the catalog policy.");
  });

  it("lets an admin choose the default level by name", async () => {
    replies["GET api/admin/tenants/acme/mcp-catalog-policy"] = () => ({ tenant: "acme", policy: "official", isDefault: true, served: true });
    replies["PUT api/admin/tenants/acme/mcp-catalog-policy"] = (b) => ({ tenant: "acme", policy: b.policy, isDefault: false, served: true });
    await mount(<CatalogPolicyCard slug="acme" />);
    await click(button("Official only"));
    expect(calls.find((c) => c.method === "PUT")!.body).toEqual({ policy: "official" });
    await click(button("Official only"));
    expect(calls.filter((c) => c.method === "PUT")).toHaveLength(1);
  });
});
