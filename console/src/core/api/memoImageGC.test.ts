// The agent's clock for the memo image sweep. An answer that is not a clock must read as "none",
// or the Console would sweep with a made-up list age.
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

vi.stubGlobal("localStorage", { getItem: () => null, setItem: () => {}, removeItem: () => {} });
vi.stubGlobal("sessionStorage", { getItem: () => null, setItem: () => {}, removeItem: () => {} });
vi.stubGlobal("document", { baseURI: "http://localhost/" });
let answer: () => Response = () => new Response("{}");
const fetchSpy = vi.fn(async (..._a: unknown[]) => answer());
const win = { fetch: fetchSpy as (...a: unknown[]) => Promise<Response>, addEventListener: () => {}, removeEventListener: () => {} };
vi.stubGlobal("window", win);
vi.stubGlobal("fetch", (...a: unknown[]) => win.fetch(...a));

let client: typeof import("./client.ts");
beforeAll(async () => {
  client = await import("./client.ts");
});
beforeEach(() => fetchSpy.mockClear());

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

describe("memoImageGCClock", () => {
  it("answers the agent's time", async () => {
    answer = () => json({ now: 1234 });
    expect(await client.memoImageGCClock()).toBe(1234);
    expect(String(fetchSpy.mock.calls[0][0])).toContain("api/memos/images/gc");
  });

  it.each([
    // An agent from before the route existed takes "gc" for an image name.
    ["an older agent", () => json({ error: { code: "not_image", message: "not an image" } }, 400)],
    ["a stopped workspace", () => json({ error: { code: "workspace_stopped", message: "stopped" } }, 409)],
    ["a gateway page", () => new Response("<html>bad gateway</html>", { status: 502 })],
    ["an empty answer", () => new Response("", { status: 200 })],
  ])("has no clock from %s", async (_name, make) => {
    answer = make;
    expect(await client.memoImageGCClock().catch(() => null)).toBeNull();
  });
});

describe("memoImageGC", () => {
  it("sends the keep list with the time it was listed at", async () => {
    answer = () => json({ removed: 0 });
    await client.memoImageGC(["paste-1.png"], 1234);
    const init = fetchSpy.mock.calls[0][1] as RequestInit;
    expect(init.method).toBe("POST");
    expect(JSON.parse(String(init.body))).toEqual({ keep: ["paste-1.png"], listedAt: 1234 });
  });
});
