import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { setTenant, setUser } from "../../core/api/client.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { useMySharesStore } from "./store.ts";

let replies: ((ids: string[]) => void)[];
let account: string;
const shown = () => useMySharesStore.getState().shares.map((s) => s.id);
const json = (body: unknown) => Promise.resolve(new Response(JSON.stringify(body)));

beforeEach(() => {
  replies = [];
  account = "a@x.com";
  setTenant("a");
  setUser(account);
  useTenantStore.setState({ tenant: "a", whoami: { email: account } as never });
  vi.stubGlobal("fetch", (input: RequestInfo | URL) => {
    const url = String(input);
    if (url.includes("api/whoami")) return json({ email: account });
    if (url.includes("api/tenants")) return json({ tenants: [{ slug: "a" }, { slug: "b" }] });
    return new Promise<Response>((resolve) =>
      replies.push((ids) => resolve(new Response(JSON.stringify({ shares: ids.map((id) => ({ id })) })))),
    );
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
  setTenant(null);
  setUser(null);
});

const readOnce = async () => {
  const first = useMySharesStore.getState().refresh();
  replies[0]!(["of-a"]);
  await first;
  expect(shown()).toEqual(["of-a"]);
};

it("drops the list when a reconnect signs in as another account, and reads that account's", async () => {
  await readOnce();
  account = "b@x.com";
  await useTenantStore.getState().refreshWhoami();
  expect(shown()).toEqual([]); // no poll has run
  expect(replies).toHaveLength(2);
  replies[1]!(["of-b"]);
  await vi.waitFor(() => expect(shown()).toEqual(["of-b"]));
});

it("drops the list at a workspace switch, and reads that workspace's", async () => {
  await readOnce();
  await useTenantStore.getState().select("b");
  expect(shown()).toEqual([]);
  expect(replies).toHaveLength(2);
  replies[1]!(["of-b"]);
  await vi.waitFor(() => expect(shown()).toEqual(["of-b"]));
});

it("reads nothing at a switch before anybody asked for the list", async () => {
  vi.resetModules();
  const fresh = await import("../../core/store/tenant.ts");
  await import("./store.ts");
  await fresh.useTenantStore.getState().select("b");
  expect(replies).toHaveLength(0);
});
