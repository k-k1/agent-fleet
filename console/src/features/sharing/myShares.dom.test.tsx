import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { setTenant } from "../../core/api/client.ts";
import { useMySharesStore } from "./store.ts";

type Reply = { ok: (ids: string[]) => void; fail: () => void };
let replies: Reply[];
const refresh = () => useMySharesStore.getState().refresh();
const shown = () => useMySharesStore.getState().shares.map((s) => s.id);

beforeEach(() => {
  replies = [];
  setTenant("a");
  vi.stubGlobal(
    "fetch",
    () =>
      new Promise((resolve, reject) =>
        replies.push({
          ok: (ids) => resolve(new Response(JSON.stringify({ shares: ids.map((id) => ({ id })) }))),
          fail: () => reject(new TypeError("network")),
        }),
      ),
  );
});
afterEach(() => {
  vi.unstubAllGlobals();
  setTenant(null);
});

it("does not let a read that began earlier replace a newer one", async () => {
  const old = refresh();
  const newer = refresh();
  replies[1]!.ok(["s1"]);
  expect(await newer).toBe(true);
  replies[0]!.ok([]);
  expect(await old).toBe(true); // what is shown is newer than what it asked for
  expect(shown()).toEqual(["s1"]);
});

it("keeps the list on a failed read, but not the one of another workspace", async () => {
  const first = refresh();
  replies[0]!.ok(["s1"]);
  await first;
  const failed = refresh();
  replies[1]!.fail();
  expect(await failed).toBe(false);
  expect(shown()).toEqual(["s1"]);

  const late = refresh();
  setTenant("b");
  const other = refresh();
  expect(shown()).toEqual([]); // before any answer
  replies[3]!.fail();
  expect(await other).toBe(false);
  expect(shown()).toEqual([]);
  replies[2]!.ok(["s1"]); // asked in the workspace that was left
  expect(await late).toBe(false);
  expect(shown()).toEqual([]);
});

it("takes a late answer after a switch away and back, since nothing newer is shown", async () => {
  const older = refresh();
  const newer = refresh();
  replies[1]!.ok(["s1", "s2"]);
  await newer;
  setTenant("b");
  const other = refresh();
  replies[2]!.fail();
  await other;
  setTenant("a");
  const back = refresh();
  replies[0]!.ok(["s1"]);
  expect(await older).toBe(true);
  expect(shown()).toEqual(["s1"]);
  replies[3]!.fail();
  expect(await back).toBe(false);
});

it("answers true for a failed read when a newer one is already shown", async () => {
  const older = refresh();
  const newer = refresh();
  replies[1]!.ok(["s1"]);
  await newer;
  replies[0]!.fail();
  expect(await older).toBe(true);
});

it("does not put a late answer among another workspace's shares after a switch away and back", async () => {
  const late = refresh();
  setTenant("b");
  const other = refresh();
  replies[1]!.ok(["b1"]);
  await other;
  setTenant("a"); // and nothing has read the list since
  replies[0]!.ok(["s1"]);
  expect(await late).toBe(false);
  expect(shown()).toEqual(["b1"]);
  const back = refresh();
  expect(shown()).toEqual([]);
  replies[2]!.ok(["s1"]);
  expect(await back).toBe(true);
  expect(shown()).toEqual(["s1"]);
});
