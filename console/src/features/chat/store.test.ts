import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

// The store imports the api client, which binds window.fetch, reads localStorage and
// resolves URLs against document.baseURI at module load — stub all three before importing.
const values = new Map<string, string>();
vi.stubGlobal("localStorage", {
  getItem: (key: string) => values.get(key) ?? null,
  setItem: (key: string, value: string) => values.set(key, value),
  removeItem: (key: string) => values.delete(key),
});
vi.stubGlobal("document", { baseURI: "http://localhost/" });
const fetchMock = vi.fn<() => Promise<Response>>();
vi.stubGlobal("window", { fetch: fetchMock });
vi.stubGlobal("fetch", fetchMock);

let setTenant: typeof import("../../core/api/client.ts")["setTenant"];
let setUser: typeof import("../../core/api/client.ts")["setUser"];
let getFoldScopeRev: typeof import("../../lib/foldStore.ts")["getFoldScopeRev"];
const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200 });

let useChatStore: typeof import("./store.ts")["useChatStore"];
let ensureConvs: typeof import("./store.ts")["ensureConvs"];

beforeAll(async () => {
  ({ useChatStore, ensureConvs } = await import("./store.ts"));
  ({ setTenant, setUser } = await import("../../core/api/client.ts"));
  ({ getFoldScopeRev } = await import("../../lib/foldStore.ts"));
});

const meta = (id: string) => ({ id, title: id }) as never;

describe("chat store across a change of user or tenant", () => {
  beforeEach(() => {
    fetchMock.mockReset();
    useChatStore.getState().reset();
  });

  const held = () => {
    const { convs, titles, busy, live, snapshots } = useChatStore.getState();
    return { convs, titles, busy, live, snapshots };
  };
  const nothing = { convs: null, titles: {}, busy: {}, live: {}, snapshots: {} };
  const turn = { text: "Said to the first", steps: [] };
  const done = { id: "a1", updated_at: 2, messages: [] } as never;

  it.each([
    ["tenant", () => setTenant("beta")],
    ["user", () => setUser("second")],
  ])("forgets everything at once when the %s changes", (_what, change) => {
    setTenant("alpha");
    setUser("first");
    const scope = getFoldScopeRev();
    const s = useChatStore.getState();
    s.setConvs([meta("a1")]);
    s.setConvTitle("a1", "x");
    s.markBusy("a1", true, scope);
    s.setLive("a1", turn, scope);
    s.publishSnapshot(done, scope);
    expect(held()).toEqual({ convs: [meta("a1")], titles: { a1: "x" }, busy: { a1: true }, live: { a1: turn }, snapshots: { a1: done } });
    change();
    expect(held()).toEqual(nothing);
  });

  it("drops what a turn writes once the scope it began under is gone, even if the same user is back", () => {
    setUser("first");
    const scope = getFoldScopeRev();
    const s = useChatStore.getState();
    const write = () => {
      s.markBusy("a1", true, scope);
      s.setLive("a1", turn, scope);
      s.publishSnapshot(done, scope);
    };
    setUser("second");
    write();
    expect(held()).toEqual(nothing);
    setUser("first");
    write();
    expect(held()).toEqual(nothing);
  });

  it("does not let the end of an old turn end the one running now", () => {
    setUser("first");
    const old = getFoldScopeRev();
    setUser("second");
    const s = useChatStore.getState();
    s.markBusy("a1", true, getFoldScopeRev());
    s.setLive("a1", turn, getFoldScopeRev());
    s.clearLive("a1", old);
    s.markBusy("a1", false, old);
    expect([held().busy, held().live]).toEqual([{ a1: true }, { a1: turn }]);
  });

  it("ensureConvs drops a list that lands after the switch", async () => {
    setTenant("alpha");
    let answer!: (r: Response) => void;
    fetchMock.mockReturnValueOnce(new Promise<Response>((res) => (answer = res)));
    const pending = ensureConvs();
    setTenant("beta");
    answer(json({ conversations: [meta("alpha-chat")] }));
    await pending;
    expect(useChatStore.getState().convs).toBeNull();
  });

  it("ensureConvs drops a list that lands after another user came", async () => {
    setUser("first");
    let answer!: (r: Response) => void;
    fetchMock.mockReturnValueOnce(new Promise<Response>((res) => (answer = res)));
    const pending = ensureConvs();
    setUser("second");
    answer(json({ conversations: [meta("of-the-first")] }));
    await pending;
    expect(useChatStore.getState().convs).toBeNull();
  });

  it("ensureConvs after a change asks again instead of riding the old request", async () => {
    setTenant("alpha");
    fetchMock.mockReturnValueOnce(new Promise<Response>(() => {})); // never answers
    void ensureConvs();
    setTenant("beta");
    fetchMock.mockResolvedValueOnce(json({ conversations: [meta("beta-chat")] }));
    await ensureConvs();
    expect(useChatStore.getState().convs).toEqual([meta("beta-chat")]);
  });
});

describe("ensureConvs and error answers", () => {
  beforeEach(() => {
    fetchMock.mockReset();
    useChatStore.getState().reset();
    setTenant("alpha");
  });

  it("a 4xx error body is a failed read: the list stays unloaded and the next call asks again", async () => {
    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({ error: { code: "rate_limited" } }), { status: 429 }));
    await ensureConvs();
    expect(useChatStore.getState().convs).toBeNull();
    fetchMock.mockResolvedValueOnce(json({ conversations: [meta("a1")] }));
    await ensureConvs();
    expect(useChatStore.getState().convs).toEqual([meta("a1")]);
  });

  it("an empty 200 body ({}) is a failed read too: only a conversations array counts", async () => {
    fetchMock.mockResolvedValueOnce(new Response("", { status: 200 }));
    await ensureConvs();
    expect(useChatStore.getState().convs).toBeNull();
    fetchMock.mockResolvedValueOnce(json({}));
    await ensureConvs();
    expect(useChatStore.getState().convs).toBeNull();
    fetchMock.mockResolvedValueOnce(json({ conversations: { not: "a list" } }));
    await ensureConvs();
    expect(useChatStore.getState().convs).toBeNull();
  });

  it("a real empty answer still confirms an empty list", async () => {
    fetchMock.mockResolvedValueOnce(json({ conversations: [] }));
    await ensureConvs();
    expect(useChatStore.getState().convs).toEqual([]);
  });
});
