// A share sheet's payload and the logout it may straddle (public/sw.js stamps when it was handed over).
import { afterEach, describe, expect, it, vi } from "vitest";
import { SIGNED_OUT_PREFIX } from "../../lib/keptStorageKeys.ts";
import { consumeShare } from "./share.ts";

afterEach(() => {
  vi.unstubAllGlobals();
  localStorage.clear();
});

describe("a share handed over before the logout", () => {
  it("is not given to the next sign-in, also when the worker stored it afterwards", async () => {
    const entries = new Map<string, Response>();
    const cache = {
      match: async (k: string) => entries.get(k),
      delete: async (k: string) => entries.delete(k),
      keys: async () => [...entries.keys()].map((url) => ({ url })),
    };
    vi.stubGlobal("caches", { open: async () => cache });
    const key = `${location.origin}/__afshare__/1/data`;
    const share = async (of: string) => {
      entries.set(key, new Response(JSON.stringify({ text: "shared", names: [] }), { headers: { "x-af-generation": of } }));
      history.replaceState(null, "", "/?share=1");
      return consumeShare();
    };
    expect((await share(""))?.text).toBe("shared");
    localStorage.setItem(`${SIGNED_OUT_PREFIX}2000.x`, "1");
    expect(await share("1000.x")).toBeNull();
    expect(entries.has(key)).toBe(false);
    expect((await share("2000.x"))?.text).toBe("shared");
    // No mark could be stored: what the page told the worker still counts.
    localStorage.clear();
    entries.set(`${location.origin}/__afshare__/generation/3000.x`, new Response(""));
    expect(await share("2000.x")).toBeNull();
  });
});
