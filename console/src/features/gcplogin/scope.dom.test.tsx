// An answer belongs to the user and tenant it was asked under, also when their names are the same
// again (a switch away and back) or only the user changed.
import { afterEach, expect, it, vi } from "vitest";

let answer!: (r: Response) => void;
vi.stubGlobal("fetch", () => new Promise<Response>((r) => (answer = r)));
const { setTenant, setUser } = await import("../../core/api/client.ts");
const { useGcpLoginStore: store } = await import("./store.ts");

afterEach(() => store.getState().reset());

const body = { requests: [{ id: "r1", profile: "dev" }], profiles: [{ name: "dev", state: "none" }] };
const ask = async (read: () => Promise<unknown>, leave: () => void) => {
  setTenant("a");
  setUser("me");
  const p = read();
  leave();
  answer(new Response(JSON.stringify(body), { status: 200 }));
  await p;
};
const leaves: [string, () => void][] = [
  ["another user", () => setUser("other")],
  ["a switch away and back", () => (setTenant("b"), setTenant("a"))],
];

it("takes the answer of the same stay", async () => {
  await ask(() => store.getState().refresh(), () => {});
  expect(store.getState().requests.map((r) => r.id)).toEqual(["r1"]);
});

it.each(leaves)("drops a late list after %s", async (_name, leave) => {
  await ask(() => store.getState().refresh(), leave);
  await ask(() => store.getState().refreshProfiles(), leave);
  expect(store.getState().requests).toEqual([]);
  expect(store.getState().profiles).toBeNull();
});
