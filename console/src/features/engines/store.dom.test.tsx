// Whose engines the store holds: they are the tenant's, so they go with it (ADR 0084 decision 5).
import { beforeEach, describe, expect, it, vi } from "vitest";

const status = vi.fn<() => Promise<unknown>>();
vi.mock("./api.ts", () => ({ engineStatus: () => status() }));

const { useEnginesStore } = await import("./store.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");

const CHAT = { engines: [{ key: "llm", api: "chat" }] };
const keys = () => useEnginesStore.getState().rows?.map((r) => r.key);
const settle = () => new Promise((r) => setTimeout(r, 0));

beforeEach(async () => {
  status.mockResolvedValue(CHAT);
  useTenantStore.setState({ tenant: "a" });
  await useEnginesStore.getState().refresh();
});

describe("the engines store", () => {
  it("keeps its rows when a refresh fails", async () => {
    status.mockRejectedValue(new Error("down"));
    await useEnginesStore.getState().refresh();
    expect(keys()).toEqual(["llm"]);
  });

  it.each([
    ["tenant", () => useTenantStore.setState({ tenant: "b" })],
    ["member", () => useTenantStore.setState((s) => ({ identityRev: s.identityRev + 1 }))],
  ])("drops them with the %s, and holds none when the next answer fails", async (_what, change) => {
    status.mockRejectedValue(new Error("down"));
    change();
    await settle();
    expect(keys()).toBeUndefined();
  });

  it("ignores an answer that is older than a pushed frame or a later answer", async () => {
    const outs: ((v: unknown) => void)[] = [];
    status.mockImplementation(() => new Promise((r) => outs.push(r)));
    const [first, second, third] = [0, 1, 2].map(() => useEnginesStore.getState().refresh());
    outs[1]({ engines: [{ key: "second", api: "chat" }] });
    await second;
    outs[0](CHAT);
    await first;
    expect(keys()).toEqual(["second"]);
    useEnginesStore.getState().applyPush({ engines: [] });
    outs[2](CHAT);
    await third;
    expect(keys()).toEqual([]);
  });

  it("asks again for the new tenant, and ignores an answer still out for the old one", async () => {
    let late!: (v: unknown) => void;
    status.mockReturnValueOnce(new Promise((r) => (late = r)));
    const old = useEnginesStore.getState().refresh();
    status.mockResolvedValue({ engines: [] });
    useTenantStore.setState({ tenant: "b" });
    await settle();
    late(CHAT);
    await old;
    expect(keys()).toEqual([]);
  });
});
