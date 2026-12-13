// The featured list (ADR 0150 decision 4) in the Console: the admin card shows the held list, the
// publication and its change set, applies the reviewed publication over the reviewed list, reads
// again after a refusal, takes a list in and switches the automatic apply; a member sees the held
// list above the catalog search, rendered by the catalog's own rows.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const calls: { path: string; method: string; body?: unknown }[] = [];
let replies: Record<string, (body: unknown) => unknown> = {};

vi.mock("../../../core/api/client.ts", async () => {
  const actual = await vi.importActual<typeof import("../../../core/api/client.ts")>("../../../core/api/client.ts");
  const route = async (path: string, method: string, body?: unknown) => {
    calls.push({ path, method, body });
    const f = replies[method + " " + path];
    if (!f) throw new Error("unexpected call " + method + " " + path);
    return f(body);
  };
  return { ...actual, api: (path: string) => route(path, "GET"), apiJSON: (path: string, method: string, body?: unknown) => route(path, method, body) };
});
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));

const { FeaturedCard } = await import("./mcpFeaturedAdmin.tsx");
const { McpCatalog } = await import("./McpCatalog.tsx");
const { setLocale } = await import("../../../lib/i18n/index.ts");

const BASE = "api/admin/tenants/sales/mcp-catalog-featured";
const remote = (name: string, version: string, extra: object = {}) => ({
  name, version, title: name, remoteIndex: 0, url: `https://${name}.example/mcp`, tier: "first-party", listedBy: {}, ...extra,
});
const heldView = (extra: object = {}) => ({
  tenant: "sales", served: true, autoApply: false, pending: false,
  held: { digest: "d-old", generatedAt: "2026-12-01T00:00:00Z", specVersion: "1", prominenceList: "x", appliedAt: "2026-12-02T00:00:00Z", appliedBy: "admin-1", remotes: [remote("a", "1")] },
  publication: { digest: "d-old", generatedAt: "2026-12-01T00:00:00Z", fetchedAt: "2026-12-01T01:00:00Z" },
  fetch: { attemptAt: "2026-12-01T01:00:00Z" },
  ...extra,
});
const pendingView = (extra: object = {}) =>
  heldView({
    pending: true,
    publication: { digest: "d-new", generatedAt: "2026-12-10T00:00:00Z", fetchedAt: "2026-12-10T01:00:00Z" },
    changes: {
      added: [remote("b", "2")],
      removed: [remote("c", "1")],
      changed: [
        {
          before: remote("a", "1", { relativeTo: { name: "Acme" } }),
          after: remote("a", "1", { tier: "warning", relativeTo: { domain: "acme-mcp.example" }, readAt: "2026-12-09T12:00:00Z" }),
          tier: true,
          relativeTo: true,
          urlMayHaveChanged: true,
        },
      ],
    },
    ...extra,
  });

let root: Root, host: HTMLDivElement;
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  replies = {};
  setLocale("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  vi.useRealTimers();
  host.remove();
  setLocale("ja");
});
const settle = async () => {
  for (let i = 0; i < 4; i++) await act(async () => {});
};
const text = () => document.body.textContent || "";
const button = (label: string) =>
  Array.from(document.body.querySelectorAll("button")).find((b) => (b.textContent || "").trim() === label) as HTMLButtonElement | undefined;
const click = async (b: HTMLElement | null | undefined) => {
  expect(b).toBeTruthy();
  await act(async () => b!.dispatchEvent(new MouseEvent("click", { bubbles: true })));
  await settle();
};
const sent = (method: string, path: string) => calls.filter((c) => c.method === method && c.path === path).map((c) => c.body);
const card = async () => {
  await act(async () => root.render(<FeaturedCard slug="sales" />));
  await settle();
};

describe("the admin's featured card", () => {
  it("shows the change set and applies the reviewed publication over the reviewed list", async () => {
    replies["GET " + BASE] = () => pendingView();
    replies["POST " + BASE + "/apply"] = () => heldView({ held: { ...heldView().held, digest: "d-new" }, publication: pendingView().publication });
    await card();
    const ch = document.querySelector('[data-testid="mcp-featured-changes"]');
    expect(ch?.querySelector('[data-section="added"]')?.textContent).toContain("b");
    expect(ch?.querySelector('[data-section="removed"]')?.textContent).toContain("c");
    const kinds = Array.from(ch!.querySelectorAll('[data-section="changed"] [data-kind]')).map((e) => e.getAttribute("data-kind"));
    expect(kinds).toEqual(["url_maybe", "tier", "relative"]);
    // Who it is judged against, both sides named; when mcporigin read it, apart from the dates.
    expect(ch!.querySelector('[data-kind="relative"]')?.textContent).toBe("Judged against Acme → acme-mcp.example");
    const changedLine = ch!.querySelector('[data-section="changed"] > li')!;
    expect(changedLine.querySelector("[data-relative]")?.textContent).toContain("acme-mcp.example");
    expect(changedLine.querySelector("[data-read-at]")?.getAttribute("data-read-at")).toBe("2026-12-09T12:00:00Z");
    expect(ch!.querySelector('[data-section="added"] [data-read-at]')?.textContent).toContain("not read by mcporigin");
    const apply = button("Apply this list")!;
    await act(async () => {
      apply.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      apply.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    await settle();
    expect(sent("POST", BASE + "/apply")).toEqual([{ publication: "d-new", base: "d-old" }]);
    expect(text()).toContain("Applied. Members see the new list.");
    expect(document.querySelector('[data-testid="mcp-featured-changes"]')).toBeNull();
  });

  it("applies the first list over none, and keeps the automatic apply off until one is held", async () => {
    replies["GET " + BASE] = () => ({ ...pendingView(), held: null, changes: { added: [remote("a", "1")], removed: null, changed: null } });
    replies["POST " + BASE + "/apply"] = () => heldView();
    await card();
    expect(text()).toContain("Review the list before members see it");
    const auto = document.querySelector('.mcp-featured-acts input[type="checkbox"]') as HTMLInputElement;
    expect(auto.disabled).toBe(true);
    await click(button("Apply this list"));
    expect(sent("POST", BASE + "/apply")).toEqual([{ publication: "d-new", base: "" }]);
    expect((document.querySelector('.mcp-featured-acts input[type="checkbox"]') as HTMLInputElement).disabled).toBe(false);
  });

  it("says a refused apply and reads the view again", async () => {
    let n = 0;
    replies["GET " + BASE] = () => (++n === 1 ? pendingView() : heldView({ pending: true, publication: { digest: "d-newer", generatedAt: "2026-12-11T00:00:00Z", fetchedAt: "" }, changes: { added: [remote("z", "9")], removed: null, changed: null } }));
    replies["POST " + BASE + "/apply"] = () => ({ error: { code: "mcp_catalog_featured_moved", message: "moved" } });
    await card();
    await click(button("Apply this list"));
    expect(text()).toContain("changed after you reviewed it");
    expect(document.querySelector('[data-section="added"]')?.textContent).toContain("z");
    await click(button("Apply this list"));
    expect(sent("POST", BASE + "/apply")[1]).toEqual({ publication: "d-newer", base: "d-old" });
  });

  it("distinguishes a fresh copy and a cooldown from the outcomes of a fetch", async () => {
    replies["GET " + BASE] = () => heldView();
    const retryAt = new Date(Date.now() + 7.5 * 60_000).toISOString();
    const outcomes: [object, string, boolean][] = [
      [heldView({ takeIn: "fetched" }), "Fetched.", true],
      [heldView({ takeIn: "failed", fetch: { attemptAt: "2026-12-11T00:00:00Z", error: "http-503" } }), "The fetch failed", false],
      [heldView({ takeIn: "fresh" }), "The current copy was confirmed within the past hour.", true],
      [heldView({ takeIn: "wait", nextTakeInAt: retryAt }), "Try again in about 8 min.", true],
      [heldView(), "No fetch started.", true],
    ];
    await card();
    for (const [reply, said, ok] of outcomes) {
      replies["POST " + BASE + "/fetch"] = () => reply;
      await click(button("Check for a newer list now"));
      const st = document.querySelector('[role="status"]')!;
      expect(st.textContent).toContain(said);
      expect(st.className).toBe(ok ? "muted" : "form-err");
    }
  });

  it("polls a first fetch until the publication arrives, then stops", async () => {
    vi.useFakeTimers();
    const fetching = heldView({ held: null, publication: null, fetch: null, fetching: true });
    let response = fetching;
    replies["GET " + BASE] = () => response;
    await card();
    expect(text()).toContain("Fetching…");
    expect(document.querySelector(".codicon-loading")).toBeTruthy();
    expect(button("Check for a newer list now")?.disabled).toBe(true);

    await act(async () => vi.advanceTimersByTimeAsync(3000));
    expect(sent("GET", BASE)).toHaveLength(2);
    expect(text()).toContain("Fetching…");
    response = pendingView({ fetching: true });
    await act(async () => vi.advanceTimersByTimeAsync(3000));
    expect(text()).toContain("Fetching…");
    response = pendingView();
    await act(async () => vi.advanceTimersByTimeAsync(3000));
    expect(text()).not.toContain("Fetching…");
    expect(text()).toContain("Fetched. The latest publication is shown above.");
    expect(document.querySelector('[data-testid="mcp-featured-changes"]')).not.toBeNull();
    expect(button("Check for a newer list now")?.disabled).toBe(false);
    await act(async () => vi.advanceTimersByTimeAsync(9000));
    expect(sent("GET", BASE)).toHaveLength(4);
  });

  it("shows progress for a take-in request and follows an in-progress reply to failure", async () => {
    vi.useFakeTimers();
    replies["GET " + BASE] = () => heldView({ held: null, publication: null, fetch: null });
    let finish!: (reply: unknown) => void;
    replies["POST " + BASE + "/fetch"] = () => new Promise((resolve) => { finish = resolve; });
    await card();
    await click(button("Check for a newer list now"));
    expect(text()).toContain("Fetching…");
    await act(async () => finish(heldView({ held: null, publication: null, fetch: null, takeIn: "fetching", fetching: true })));
    expect(text()).toContain("Fetching…");

    replies["GET " + BASE] = () => ({ error: { message: "temporarily unavailable" } });
    await act(async () => vi.advanceTimersByTimeAsync(3000));
    expect(text()).toContain("Could not read the featured list");
    expect(text()).toContain("Fetching…");
    replies["GET " + BASE] = () => heldView({
      held: null, publication: null, fetch: { attemptAt: "2026-12-11T00:00:00Z", error: "unverified" },
    });
    await act(async () => vi.advanceTimersByTimeAsync(3000));
    expect(text()).not.toContain("Fetching…");
    expect(text()).not.toContain("Could not read the featured list");
    expect(text()).toContain("The fetch failed");
    expect(text()).toContain("No publication available to apply.");
    expect(document.querySelector("[data-fetch-error]")?.getAttribute("data-fetch-error")).toBe("unverified");
  });

  it("keeps polling without letting a stale read undo an automatic apply change", async () => {
    vi.useFakeTimers();
    replies["GET " + BASE] = () => heldView({ fetching: true });
    await card();

    let finish!: (reply: unknown) => void;
    replies["GET " + BASE] = () => new Promise((resolve) => { finish = resolve; });
    await act(async () => vi.advanceTimersByTimeAsync(3000));
    const auto = document.querySelector('.mcp-featured-acts input[type="checkbox"]') as HTMLInputElement;
    replies["PUT " + BASE + "/auto"] = () => heldView({ autoApply: true, fetching: true });
    await click(auto);
    await act(async () => finish(heldView({ fetching: true })));
    expect(auto.checked).toBe(true);

    replies["GET " + BASE] = () => heldView({ autoApply: true, fetch: { attemptAt: "2026-12-11T00:00:00Z" } });
    await act(async () => vi.advanceTimersByTimeAsync(3000));
    expect(sent("GET", BASE)).toHaveLength(3);
    expect(text()).not.toContain("Fetching…");
    expect(auto.checked).toBe(true);
  });

  it("words the outcomes with the catalog off: members see nothing until it is on", async () => {
    replies["GET " + BASE] = () => ({ ...pendingView(), served: false });
    replies["POST " + BASE + "/apply"] = () => heldView({ served: false, held: { ...heldView().held, digest: "d-new" }, publication: pendingView().publication });
    replies["PUT " + BASE + "/auto"] = () => heldView({ served: false, autoApply: true });
    await card();
    await click(button("Apply this list"));
    expect(text()).toContain("members see the list only once it is turned on");
    expect(text()).not.toContain("Members see the new list");
    await click(document.querySelector('.mcp-featured-acts input[type="checkbox"]') as HTMLElement);
    expect(text()).toContain("nothing is fetched or applied automatically until it is turned on. You can still apply a list fetched earlier.");
    // The applied list is counted as remotes and not called what members see.
    expect(document.querySelector('[data-testid="mcp-featured-held"]')?.textContent).toMatch(/^1 remotes/);
    expect(document.querySelector(".mcp-featured-facts dt")?.textContent).toBe("Applied list");
  });

  it("takes a list in, switches the automatic apply, and says a failed fetch", async () => {
    replies["GET " + BASE] = () => heldView({ fetch: { attemptAt: "2026-12-11T00:00:00Z", error: "http-503" } });
    replies["POST " + BASE + "/fetch"] = () => heldView({ takeIn: "fetched" });
    replies["PUT " + BASE + "/auto"] = (b) => heldView({ autoApply: (b as { auto: boolean }).auto });
    await card();
    expect(document.querySelector("[data-fetch-error]")?.getAttribute("data-fetch-error")).toBe("http-503");
    await click(button("Check for a newer list now"));
    expect(sent("POST", BASE + "/fetch")).toHaveLength(1);
    await click(document.querySelector('.mcp-featured-acts input[type="checkbox"]') as HTMLElement);
    expect(sent("PUT", BASE + "/auto")).toEqual([{ auto: true }]);
    expect((document.querySelector('.mcp-featured-acts input[type="checkbox"]') as HTMLInputElement).checked).toBe(true);
  });

  it("offers no take-in with the catalog off, and says so", async () => {
    replies["GET " + BASE] = () => heldView({ served: false });
    await card();
    expect(text()).toContain("The catalog is turned off on this deployment");
    expect(button("Check for a newer list now")?.disabled).toBe(true);
  });
});

describe("the featured list's own switch", () => {
  it("says the featured list alone is off, refuses the take-in, and words apply and auto-apply for it", async () => {
    replies["GET " + BASE] = () => ({ ...pendingView(), served: false, featuredOff: true });
    replies["POST " + BASE + "/apply"] = () => heldView({ served: false, featuredOff: true, held: { ...heldView().held, digest: "d-new" }, publication: pendingView().publication });
    replies["PUT " + BASE + "/auto"] = () => heldView({ served: false, featuredOff: true, autoApply: true });
    await card();
    const note = document.querySelector('[data-testid="mcp-featured-off"]');
    expect(note?.getAttribute("data-off")).toBe("featured");
    expect(note?.textContent).toContain("The featured list is turned off on this deployment");
    expect(note?.textContent).toContain("The rest of the catalog works as usual");
    expect(button("Check for a newer list now")?.disabled).toBe(true);
    await click(button("Apply this list"));
    expect(text()).toContain("The featured list is turned off on this deployment, so members see it only once it is turned on.");
    await click(document.querySelector('.mcp-featured-acts input[type="checkbox"]') as HTMLElement);
    expect(text()).toContain("The featured list is turned off on this deployment, so nothing is fetched or applied automatically until it is turned on. You can still apply a list fetched earlier.");
    expect(text()).not.toContain("The catalog is turned off");
  });

  it("names the catalog when the catalog itself is off", async () => {
    replies["GET " + BASE] = () => heldView({ served: false });
    await card();
    expect(document.querySelector('[data-testid="mcp-featured-off"]')?.getAttribute("data-off")).toBe("catalog");
  });

  it("shows members no featured list, and keeps the search, when the featured list is off", async () => {
    replies["GET api/mcp-catalog/featured"] = () => ({ error: { code: "mcp_catalog_featured_off", message: "off" } });
    const info = { enabled: true, policy: "official", policyIsDefault: false } as const;
    await act(async () => root.render(<McpCatalog info={info as never} servers={[]} onAdded={() => {}} onClose={() => {}} />));
    await settle();
    expect(document.querySelector('[data-testid="mcp-featured"]')).toBeNull();
    expect(document.querySelector('form input')).toBeTruthy();
  });
});

describe("the member's featured list", () => {
  const info = { enabled: true, policy: "official", policyIsDefault: false } as const;
  const okRemote = { index: 0, url: "https://a.example/mcp", badge: { kind: "official", organisation: "A" }, hidden: false, addable: true, hasVariables: false };
  it("shows the held list above the search, with the catalog's rows and add", async () => {
    replies["GET api/mcp-catalog/featured"] = () => ({
      policy: "official", policyIsDefault: false, held: true, generatedAt: "2026-12-01T00:00:00Z", leftOut: 2, unmatched: 1,
      items: [
        {
          name: "a", version: "1", remoteIndex: 0, title: "Alpha", status: "deprecated", official: true, remote: okRemote,
          listed: { tier: "first-party", relativeTo: { name: "Alpha Inc" }, publishedAt: "2026-12-01T00:00:00Z", readAt: "2026-11-30T00:00:00Z" },
        },
        { name: "b", version: "2", remoteIndex: 0, title: "Beta", unavailable: true },
        { name: "c", version: "3", remoteIndex: 0, title: "Gamma", overBound: true },
      ],
    });
    await act(async () => root.render(<McpCatalog info={info as never} servers={[]} onAdded={() => {}} onClose={() => {}} />));
    await settle();
    const f = document.querySelector('[data-testid="mcp-featured"]')!;
    expect(f).toBeTruthy();
    expect(f.querySelector('[data-entry="a"] .mcp-catalog-remote button')?.textContent).toMatch(/^Add/);
    expect(f.querySelector('[data-entry="b"]')?.textContent).toContain("Could not be read from the MCP Registry now");
    expect(f.querySelector('[data-entry="c"]')?.textContent).toContain("cannot be checked against the listing or added from here");
    expect(f.querySelector('[data-entry="c"]')?.textContent).not.toMatch(/by its URL/);
    expect(f.querySelector('[data-testid="mcp-featured-left-out"]')?.textContent).toContain("2 listed remotes");
    expect(f.querySelector('[data-testid="mcp-featured-unmatched"]')?.textContent).toContain("1 listed remotes are not shown");
    // The listing is dated, apart from the badge, which is the current one.
    const listed = f.querySelector('[data-featured="a@1#0"] [data-listed]');
    expect(listed?.getAttribute("data-listed")).toBe("first-party");
    expect(listed?.textContent).toContain("mcporigin listed it as Run by the brand (Alpha Inc)");
    expect(listed?.textContent).toContain("the badge shows its status now");
  });

  it("renders every remote of one version, each its own item", async () => {
    const second = { ...okRemote, index: 2, url: "https://a.example/alt" };
    replies["GET api/mcp-catalog/featured"] = () => ({
      policy: "official", policyIsDefault: false, held: true, generatedAt: "2026-12-01T00:00:00Z", leftOut: 0,
      items: [
        { name: "a", version: "1", remoteIndex: 0, title: "Alpha", status: "active", official: true, remote: okRemote },
        { name: "a", version: "1", remoteIndex: 2, title: "Alpha", status: "active", official: true, remote: second },
        { name: "a", version: "1", remoteIndex: 3, title: "Alpha", unavailable: true },
        { name: "a", version: "1", remoteIndex: 4, title: "Alpha", unavailable: true },
      ],
    });
    const errs = vi.spyOn(console, "error").mockImplementation(() => {});
    await act(async () => root.render(<McpCatalog info={info as never} servers={[]} onAdded={() => {}} onClose={() => {}} />));
    await settle();
    const keys = Array.from(document.querySelectorAll("[data-featured]")).map((e) => e.getAttribute("data-featured"));
    expect(keys).toEqual(["a@1#0", "a@1#2", "a@1#3", "a@1#4"]);
    expect(Array.from(document.querySelectorAll('[data-testid="mcp-featured"] .mcp-catalog-url')).map((e) => e.textContent)).toEqual([
      "https://a.example/mcp",
      "https://a.example/alt",
    ]);
    expect(errs.mock.calls.filter((c) => String(c[0]).includes("same key"))).toEqual([]);
    errs.mockRestore();
  });

  it("shows nothing when the tenant holds no list", async () => {
    replies["GET api/mcp-catalog/featured"] = () => ({ policy: "official", policyIsDefault: true, held: false, items: [], leftOut: 0 });
    await act(async () => root.render(<McpCatalog info={info as never} servers={[]} onAdded={() => {}} onClose={() => {}} />));
    await settle();
    expect(document.querySelector('[data-testid="mcp-featured"]')).toBeNull();
  });
});
