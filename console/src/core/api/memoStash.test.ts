// The two request options a Start working draft's stash relies on (#6516): its memo goes to the
// tenant its files were uploaded to, and its release can leave keepalive off (the browser refuses
// a keepalive body past 64 KiB before sending it) and be given up after a timeout.
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

// client.ts binds window.fetch and reads document.baseURI at import time, so stub first.
vi.stubGlobal("localStorage", { getItem: () => null, setItem: () => {}, removeItem: () => {} });
vi.stubGlobal("sessionStorage", { getItem: () => null, setItem: () => {}, removeItem: () => {} });
vi.stubGlobal("document", { baseURI: "http://localhost/" });
vi.stubGlobal("window", { fetch: vi.fn(), addEventListener: () => {}, removeEventListener: () => {} });
const fetchSpy = vi.fn(async (_url: string, _init?: RequestInit) => new Response('{"id":"m1"}', { status: 201 }));
vi.stubGlobal("fetch", fetchSpy);

let client: typeof import("./client.ts");

beforeAll(async () => {
  client = await import("./client.ts");
});
beforeEach(() => fetchSpy.mockClear());

const sent = () => {
  const [url, init] = fetchSpy.mock.calls[0];
  return { url, init: init ?? {}, headers: new Headers(init?.headers) };
};

describe("memoCreate", () => {
  it("names the tenant it was given, and none otherwise", async () => {
    await client.memoCreate({ kind: "text", repo: "app", body: "x" }, "t1");
    expect(sent().headers.get("X-AF-Tenant")).toBe("t1");
    fetchSpy.mockClear();
    await client.memoCreate({ kind: "text", repo: "app", body: "x" });
    expect(sent().headers.has("X-AF-Tenant")).toBe(false);
  });
});

describe("memoImageHold", () => {
  it("is keepalive unless asked not to be, and passes the signal on", async () => {
    await client.memoImageHold(["paste-1.png"], "t1", true);
    expect(sent().init.keepalive).toBe(true);
    fetchSpy.mockClear();
    const ctl = new AbortController();
    await client.memoImageHold(["paste-1.png"], "t1", true, { keepalive: false, signal: ctl.signal });
    const { url, init, headers } = sent();
    expect(url).toMatch(/api\/memos\/images\/hold$/);
    expect(init.keepalive).toBe(false);
    expect(init.signal).toBe(ctl.signal);
    expect(headers.get("X-AF-Tenant")).toBe("t1");
    expect(JSON.parse(String(init.body))).toEqual({ names: ["paste-1.png"], release: true });
  });
});
