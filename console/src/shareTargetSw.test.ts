// The share-target service worker (public/sw.js) must refuse a share POST that a page on another
// site submitted, and keep accepting the OS share sheet (no referrer, no origin).
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";

type Listener = (e: { request: unknown; respondWith: (p: Promise<unknown>) => void }) => void;

function loadSw(told: string[] = []) {
  const src = readFileSync(resolve(__dirname, "../public/sw.js"), "utf8");
  const listeners: Record<string, Listener> = {};
  const stash: string[] = [];
  const self = {
    location: { origin: "https://console.test" },
    registration: { scope: "https://console.test/" },
    skipWaiting() {},
    clients: { claim() {} },
    addEventListener: (n: string, f: Listener) => (listeners[n] = f),
  };
  class FakeResponse {
    constructor(
      public body: unknown,
      public init?: unknown,
    ) {}
    static redirect(url: string, status: number) {
      return { redirect: url, status };
    }
  }
  const stamps: unknown[] = [];
  const caches = {
    open: async () => ({
      // The page's notes of the generations (src/lib/memberStore.ts).
      keys: async () => told.map((m) => ({ url: `https://console.test/__afshare__/generation/${m}` })),
      put: async (k: string, v: FakeResponse) => {
        stash.push(k);
        stamps.push((v.init as { headers: Record<string, string> }).headers["x-af-generation"]);
      },
    }),
  };
  new Function("self", "Response", "caches", "URL", src)(self, FakeResponse, caches, URL);
  return { listeners, stash, stamps };
}

async function share(headers: Record<string, string>, referrer = "", told?: string[]) {
  const { listeners, stash, stamps } = loadSw(told);
  let answered: Promise<unknown> | undefined;
  const request = {
    method: "POST",
    url: "https://console.test/share-target",
    referrer,
    headers: { get: (k: string) => headers[k] ?? null },
    formData: async () => ({ get: () => "", getAll: () => [] }),
  };
  listeners.fetch({ request, respondWith: (p) => (answered = p) });
  return { res: (await answered) as { redirect: string }, stash, stamps };
}

describe("share-target service worker", () => {
  it("accepts the OS share sheet", async () => {
    const { res, stash } = await share({ "Sec-Fetch-Site": "none" });
    expect(res.redirect).toMatch(/\?share=/);
    expect(stash.length).toBeGreaterThan(0);
  });
  it("stamps what it keeps with the generation the page told it", async () => {
    expect((await share({ "Sec-Fetch-Site": "none" })).stamps).toEqual([""]);
    expect((await share({ "Sec-Fetch-Site": "none" }, "", ["2000.b", "2000.a", "1000.z"])).stamps).toEqual(["2000.b"]);
  });
  it("accepts a same-origin share", async () => {
    const { res } = await share({ Origin: "https://console.test" }, "https://console.test/");
    expect(res.redirect).toMatch(/\?share=/);
  });
  it.each([
    ["cross-site metadata", { "Sec-Fetch-Site": "cross-site" }, ""],
    ["same-site metadata", { "Sec-Fetch-Site": "same-site" }, ""],
    ["foreign origin", { Origin: "https://evil.example.org" }, ""],
    ["foreign referrer", {}, "https://p-3000.console.test/"],
  ])("refuses %s and stashes nothing", async (_n, h, ref) => {
    const { res, stash } = await share(h as Record<string, string>, ref);
    expect(res.redirect).toBe("https://console.test/");
    expect(stash).toHaveLength(0);
  });
});
