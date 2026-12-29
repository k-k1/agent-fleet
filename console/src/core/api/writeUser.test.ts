// Every write names the user this page is open as (#7289), so that the Control Plane can refuse it
// once another tab signed in as somebody else; the refusal is told to the member with that name.
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

// client.ts binds window.fetch and reads document.baseURI at import time, so stub first.
vi.stubGlobal("localStorage", { getItem: () => null, setItem: () => {}, removeItem: () => {} });
vi.stubGlobal("sessionStorage", { getItem: () => null, setItem: () => {}, removeItem: () => {} });
vi.stubGlobal("document", { baseURI: "http://localhost/fleet/" });
let answer = () => new Response("{}", { status: 200 });
const fetchSpy = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) => answer());
const win = { fetch: fetchSpy as typeof fetch, addEventListener: () => {}, removeEventListener: () => {} };
vi.stubGlobal("window", win);
// As in a browser, the bare `fetch` is window.fetch, which the client wraps.
vi.stubGlobal("fetch", (...a: Parameters<typeof fetch>) => win.fetch(...a));

let client: typeof import("./client.ts");
let refused: typeof import("../auth/writeRefused.ts");
let i18n: typeof import("../../lib/i18n/index.ts");

beforeAll(async () => {
  client = await import("./client.ts");
  refused = await import("../auth/writeRefused.ts");
  i18n = await import("../../lib/i18n/index.ts");
});
beforeEach(() => {
  fetchSpy.mockClear();
  answer = () => new Response("{}", { status: 200 });
  client.setUser("a.b+c@example.com");
  client.setTenant("acme");
});

const named = () => new Headers(fetchSpy.mock.calls.at(-1)?.[1]?.headers).get("X-AF-User");
const refuse = (code = "signed_in_as_other") => () => new Response(JSON.stringify({ error: { code, message: "dev text" } }), { status: 403 });

describe("the user a request names", () => {
  it.each(["POST", "PUT", "PATCH", "DELETE", "put"])("is this page's user on %s, next to the tenant", async (method) => {
    await fetch(client.rel("api/x"), { method });
    expect(named()).toBe("a.b%2Bc%40example.com");
    expect(new Headers(fetchSpy.mock.calls[0][1]?.headers).get("X-AF-Tenant")).toBe("acme");
  });

  it("rides on every helper that writes", async () => {
    const writes: (() => Promise<unknown>)[] = [
      () => client.apiJSON("api/x", "POST", {}),
      () => client.apiJSONStatus("api/x", "POST", {}),
      () => client.apiHeld("api/x", "POST", {}),
      () => client.raw("api/x", { method: "DELETE" }),
      () => client.rawJSON("api/x", "PUT", {}),
      () => client.memoCreate({ kind: "text", repo: "app", body: "x" }, "t1"),
      () => client.memoPasteImage(new File(["x"], "a.png")),
    ];
    for (const write of writes) {
      fetchSpy.mockClear();
      await write();
      expect(named(), write.toString()).toBe("a.b%2Bc%40example.com");
    }
  });

  it("is read off a Request object too", async () => {
    await fetch(new Request("http://localhost/fleet/api/x", { method: "POST" }));
    expect(named()).toBe("a.b%2Bc%40example.com");
  });

  it("is not sent on a read, with no user known, or to another origin", async () => {
    await client.api("api/x");
    expect(named()).toBeNull();
    await fetch("https://elsewhere.example/api/x", { method: "POST" });
    expect(named()).toBeNull();
    client.setUser("");
    await client.apiJSON("api/x", "POST", {});
    expect(named()).toBeNull();
  });

  it("can be any address, a non-ASCII one included", async () => {
    client.setUser("山@example.com");
    await client.apiJSON("api/x", "POST", {});
    expect(decodeURIComponent(named()!)).toBe("山@example.com");
  });

  it("stays the one a caller pinned", async () => {
    await client.memoCreate({ kind: "text", repo: "app", body: "x" }, "t1", "first@example.com");
    expect(named()).toBe("first%40example.com");
    await client.memoPasteImage(new File(["x"], "a.png"), { user: "first@example.com" });
    expect(named()).toBe("first%40example.com");
  });
});

describe("a write refused because another user signed in", () => {
  it("is told with the user it was made as, and still reaches its caller", async () => {
    const seen: string[] = [];
    const stop = refused.subscribeWriteRefused((u) => seen.push(u));
    answer = refuse();
    const res = await client.apiJSON("api/x", "POST", {});
    stop();
    expect(seen).toEqual(["a.b+c@example.com"]);
    expect(res.error).toMatchObject({ code: "signed_in_as_other", status: 403 });
    // The tab may learn of the new user before the caller shows the answer.
    client.setUser("second@example.com");
    const text = i18n.t("err.signed_in_as_other", { user: "a.b+c@example.com" });
    expect(client.errText(res.error)).toBe(text);
    expect(client.errDetail(res.error)).toBe(text);
  });

  it("is not confused with another 403, a 403 that is no JSON, or a read's", async () => {
    const seen: string[] = [];
    const stop = refused.subscribeWriteRefused((u) => seen.push(u));
    answer = refuse("forbidden");
    await client.apiJSON("api/x", "POST", {});
    answer = () => new Response("<html>", { status: 403 });
    expect((await client.apiJSON("api/x", "POST", {})).error.code).toBe("http_403");
    answer = refuse();
    await client.api("api/x");
    stop();
    expect(seen).toEqual([]);
  });

  it("does not hold back the status of a 403 whose body never ends", async () => {
    vi.useFakeTimers();
    try {
      answer = () => new Response(new ReadableStream(), { status: 403 });
      const res = client.raw("api/x", { method: "DELETE" });
      await vi.advanceTimersByTimeAsync(2000);
      expect((await res).status).toBe(403);
    } finally {
      vi.useRealTimers();
    }
  });
});
