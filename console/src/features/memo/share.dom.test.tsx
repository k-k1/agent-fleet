// A share sheet's payload and the logout it may straddle (public/sw.js stamps when it was handed over).
import { afterEach, describe, expect, it, vi } from "vitest";
import { SIGNED_OUT_KEY } from "../../lib/keptStorageKeys.ts";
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
    };
    vi.stubGlobal("caches", { open: async () => cache, delete: async () => true });
    const key = `${location.origin}/__afshare__/1/data`;
    localStorage.setItem(SIGNED_OUT_KEY, "2000.x");
    const share = async (at?: number) => {
      entries.set(key, new Response(JSON.stringify({ text: "shared", names: [], at })));
      history.replaceState(null, "", "/?share=1");
      return consumeShare();
    };
    expect(await share(1000)).toBeNull();
    expect(entries.size).toBe(0);
    expect(await share()).toBeNull();
    expect((await share(3000))?.text).toBe("shared");
  });
});
