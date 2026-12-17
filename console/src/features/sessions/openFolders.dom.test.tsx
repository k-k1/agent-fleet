// openSessionFolder through the real api() client: the folder read decides whether the Files
// tree is asked to reveal anything. The Agent answers a missing folder with HTTP 404 and an
// error body, which api() resolves rather than rejects — the case a mocked helper cannot show.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const revealed: string[] = [];
const { useFilesStore } = await import("../files/store.ts");
const { setTenant } = await import("../../core/api/client.ts");
const { openSessionFolder, sessionWorkDirRel } = await import("./openFolders.ts");

const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

beforeEach(() => {
  revealed.length = 0;
  useFilesStore.setState({
    revealInFiles: (p: string) => {
      revealed.push(p);
    },
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
  setTenant(null);
});

describe("openSessionFolder", () => {
  it("reveals a folder that lists", async () => {
    vi.stubGlobal("fetch", async () => json(200, { entries: [] }));
    expect(await openSessionFolder(".af-work/sk7f3q9")).toBe(true);
    expect(revealed).toEqual([".af-work/sk7f3q9"]);
  });

  it("reports a missing folder (404 + error body) and reveals nothing", async () => {
    vi.stubGlobal("fetch", async () => json(404, { error: { code: "not_dir", message: "cannot list" } }));
    expect(await openSessionFolder(".af-work/sk7f3q9")).toBe(false);
    expect(revealed).toEqual([]);
  });

  it("reports an unreachable Agent", async () => {
    vi.stubGlobal("fetch", async () => {
      throw new TypeError("network");
    });
    expect(await openSessionFolder(".af-work/sk7f3q9")).toBe(false);
    expect(revealed).toEqual([]);
  });

  it("drops the answer when the tenant changed while the folder was being read", async () => {
    setTenant("a");
    vi.stubGlobal("fetch", async () => {
      setTenant("b");
      return json(200, { entries: [] });
    });
    await openSessionFolder(".af-work/sk7f3q9");
    expect(revealed).toEqual([]);
  });

  it("stays silent about a failure that answers a tenant the reader has left", async () => {
    setTenant("a");
    vi.stubGlobal("fetch", async () => {
      setTenant("b");
      return json(404, { error: { code: "not_dir", message: "cannot list" } });
    });
    expect(await openSessionFolder(".af-work/sk7f3q9")).toBe(true);
    vi.stubGlobal("fetch", async () => {
      setTenant("a");
      throw new TypeError("network");
    });
    expect(await openSessionFolder(".af-work/sk7f3q9")).toBe(true);
    expect(revealed).toEqual([]);
  });

  it("names the work folder under home, or nothing for a name that cannot be one", () => {
    expect(sessionWorkDirRel("sk7f3q9")).toBe(".af-work/sk7f3q9");
    expect(sessionWorkDirRel("a/b")).toBe("");
  });
});
