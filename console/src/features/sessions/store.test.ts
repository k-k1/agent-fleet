// The session list store's "resume never dies" contract. Every route to resuming a stopped
// session depends on that row being in the list, so blanking the list on a transient fetch
// failure takes the resume button with it (it happened in the 502 window right after a
// container restart). That a failed resume POST is not swallowed is pinned here too.
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

// The store imports the api client (which binds window.fetch and reads document.baseURI), so
// stub the globals before importing it (the same style as workspace.test.ts).
const values = new Map<string, string>();
vi.stubGlobal("localStorage", {
  getItem: (key: string) => values.get(key) ?? null,
  setItem: (key: string, value: string) => values.set(key, value),
  removeItem: (key: string) => values.delete(key),
});
vi.stubGlobal("document", { baseURI: "http://localhost/", hidden: false });
const fetchMock = vi.fn<() => Promise<Response>>();
vi.stubGlobal("window", { fetch: fetchMock });
vi.stubGlobal("fetch", fetchMock);

const toastMock = vi.fn();
const dismissMock = vi.fn();
vi.mock("../../ui/toast.ts", () => ({
  toast: (...a: unknown[]) => toastMock(...a),
  dismissToast: (...a: unknown[]) => dismissMock(...a),
}));

let useSessionsStore: typeof import("./store.ts")["useSessionsStore"];
let events: typeof import("../../core/push/events.ts");
let foldScopeKey: typeof import("../../lib/foldStore.ts")["foldScopeKey"];
let setFoldScope: typeof import("../../lib/foldStore.ts")["setFoldScope"];
let tMaybe: typeof import("../../lib/i18n/index.ts")["tMaybe"];
beforeAll(async () => {
  ({ useSessionsStore } = await import("./store.ts"));
  events = await import("../../core/push/events.ts");
  ({ foldScopeKey, setFoldScope } = await import("../../lib/foldStore.ts"));
  ({ tMaybe } = await import("../../lib/i18n/index.ts"));
});

const jsonResponse = (body: unknown) =>
  new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });

const row = (name: string, alive: boolean) => ({ name, kind: "shell", alive, resumable: true });

describe("sessions store", () => {
  beforeEach(() => {
    fetchMock.mockReset();
    toastMock.mockReset();
    useSessionsStore.setState({ sessions: [] });
  });

  it("does not let a refresh already in flight undo an applied work item link", async () => {
    useSessionsStore.setState({ sessions: [row("slinkrace", true)] as never });
    let answer!: (r: Response) => void;
    fetchMock.mockReturnValueOnce(new Promise<Response>((resolve) => (answer = resolve)));
    const inFlight = useSessionsStore.getState().refresh();
    const links = [{ provider: "jira", key: "PROJ-1", role: "working" as const }];
    useSessionsStore.getState().setLinks("slinkrace", links);
    answer(jsonResponse({ sessions: [row("slinkrace", true)] }));
    await inFlight;
    expect(useSessionsStore.getState().sessions[0].links).toEqual(links);
  });

  // The space delete dialog tells "read again" from "delete again" by this answer.
  it("says whether a list at least as new as the call is in the store", async () => {
    const reread = () => useSessionsStore.getState().reread();
    fetchMock.mockResolvedValueOnce(jsonResponse({ sessions: [row("sfresh01", true)] }));
    expect(await reread()).toBe(true);
    fetchMock.mockRejectedValueOnce(new Error("network"));
    expect(await reread()).toBe(false);
    fetchMock.mockResolvedValueOnce(new Response("agent unreachable", { status: 502 }));
    expect(await reread()).toBe(false);
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ error: { code: "forbidden" } }), { status: 403 }),
    );
    expect(await reread()).toBe(false);

    // Overtaken by a later read that brought a list: the store is newer than the call.
    let answer!: (r: Response) => void;
    fetchMock.mockReturnValueOnce(new Promise<Response>((resolve) => (answer = resolve)));
    const overtaken = reread();
    fetchMock.mockResolvedValueOnce(jsonResponse({ sessions: [row("sfresh02", true)] }));
    expect(await reread()).toBe(true);
    answer(jsonResponse({ sessions: [row("sfresh01", true)] }));
    expect(await overtaken).toBe(true);

    // Overtaken only by a local write: nothing was read, so the call brought nothing.
    fetchMock.mockReturnValueOnce(new Promise<Response>((resolve) => (answer = resolve)));
    const linked = reread();
    useSessionsStore.getState().setLinks("sfresh02", []);
    answer(jsonResponse({ sessions: [row("sfresh02", true)] }));
    expect(await linked).toBe(false);
  });

  // api() resolves all of these without an `error`, and none of them brought a list.
  it.each([
    ["an empty 200", 200, ""],
    ["a 403 with no error in its body", 403, "{}"],
    ["a 502 with no error in its body", 502, '{"message":"down"}'],
    ["a null list", 200, '{"sessions":null}'],
  ])("answers false for %s", async (_what, status, body) => {
    fetchMock.mockResolvedValueOnce(new Response(body, { status }));
    expect(await useSessionsStore.getState().reread()).toBe(false);
  });

  describe("reread() overtaken before its own answer", () => {
    const deferred = () => {
      let answer!: (r: Response) => void;
      let fail!: (e: Error) => void;
      fetchMock.mockReturnValueOnce(
        new Promise<Response>((resolve, reject) => {
          answer = resolve;
          fail = reject;
        }),
      );
      return { call: useSessionsStore.getState().reread(), answer, fail };
    };
    const bring = async (name: string) => {
      fetchMock.mockResolvedValueOnce(jsonResponse({ sessions: [row(name, true)] }));
      await useSessionsStore.getState().reread();
    };
    const refused = () => new Response(JSON.stringify({ error: { code: "forbidden" } }), { status: 403 });

    it.each([
      ["a 502", (c: ReturnType<typeof deferred>) => c.answer(new Response("down", { status: 502 }))],
      ["a network error", (c: ReturnType<typeof deferred>) => c.fail(new Error("network"))],
    ])("answers true when a later read brought a list before %s", async (_what, end) => {
      const early = deferred();
      await bring("sover01");
      end(early);
      expect(await early.call).toBe(true);
    });

    it("answers false when a later refusal emptied the list it was overtaken by", async () => {
      const early = deferred();
      await bring("sover02");
      fetchMock.mockResolvedValueOnce(refused());
      await useSessionsStore.getState().reread();
      early.answer(jsonResponse({ sessions: [row("sover02", true)] }));
      expect(await early.call).toBe(false);
    });

    it("answers by whether a pushed list reached the store", async () => {
      // A frame without a sessions array moves the stamp and applies nothing (core/push/wire.ts).
      const stamps = vi.spyOn(events, "pushStamp");
      try {
        stamps.mockReturnValueOnce(0).mockReturnValueOnce(1);
        const bare = deferred();
        bare.answer(jsonResponse({ sessions: [row("sover03", true)] }));
        expect(await bare.call).toBe(false);

        stamps.mockReturnValueOnce(1).mockReturnValueOnce(2);
        const framed = deferred();
        useSessionsStore.getState().applyList([row("sover04", true)] as never);
        framed.answer(jsonResponse({ sessions: [row("sover03", true)] }));
        expect(await framed.call).toBe(true);
      } finally {
        stamps.mockRestore();
      }
    });
  });

  it("publishes the rows together with whose they are", () => {
    const seen: (string | null)[] = [];
    const off = useSessionsStore.subscribe((st, was) => void (st.sessions !== was.sessions && seen.push(st.owner)));
    useSessionsStore.getState().applyList([row("sowner1", true)] as never, "a");
    useSessionsStore.getState().applyList([row("sowner2", true)] as never, "b");
    off();
    expect(seen).toEqual(["a", "b"]);
    useSessionsStore.setState({ owner: null });
  });

  it("keeps the last known list when a refresh fails", async () => {
    fetchMock.mockResolvedValueOnce(jsonResponse({ sessions: [row("ssko6g5", false)] }));
    await useSessionsStore.getState().refresh();
    expect(useSessionsStore.getState().sessions).toHaveLength(1);

    // The 502 window while the agent comes up. Blanking here removed the row, and
    // with it the only path back into a stopped session.
    fetchMock.mockRejectedValueOnce(new Error("502"));
    await useSessionsStore.getState().refresh();
    expect(useSessionsStore.getState().sessions.map((s) => s.name)).toEqual(["ssko6g5"]);
  });

  // The gap the case above did not cover: a REJECTED fetch is only half of "a refresh
  // failed". When the server answers, api() resolves an error body instead of throwing, so
  // the catch never runs and `d.sessions || []` published an empty list. Both shapes the CP
  // really produces are pinned here — the plain-text 502 it writes while the agent is
  // unreachable, and the JSON 500 it writes when its own store is unwell.
  // Each case seeds a DISTINCT name: applyList only publishes on a changed serialization and
  // that comparison is module state, so reusing one name would make the seeding refresh a
  // no-op and the case would fail before it reached what it is testing.
  it.each([
    ["plain-text 502 from the agent proxy", "sproxy52", () => new Response("workspace agent unreachable", { status: 502 })],
    [
      "JSON 500 from the control plane",
      "sinternal5",
      () =>
        new Response(JSON.stringify({ error: { code: "internal" } }), {
          status: 500,
          headers: { "Content-Type": "application/json" },
        }),
    ],
  ])("keeps the last known list on a %s", async (_label, name, res) => {
    fetchMock.mockResolvedValueOnce(jsonResponse({ sessions: [row(name, false)] }));
    await useSessionsStore.getState().refresh();
    expect(useSessionsStore.getState().sessions).toHaveLength(1);

    fetchMock.mockResolvedValueOnce(res());
    await useSessionsStore.getState().refresh();
    expect(useSessionsStore.getState().sessions.map((s) => s.name)).toEqual([name]);
  });

  // The Active view keeps its folds inert while the list on screen belongs to another scope.
  it("stamps a list with the fold scope its request went out under, even when it lands after a switch", async () => {
    setFoldScope({ user: "u", tenant: "t1" });
    let release!: (r: Response) => void;
    fetchMock.mockReturnValueOnce(new Promise<Response>((res) => (release = res)));
    const asked = foldScopeKey();
    const pending = useSessionsStore.getState().refresh();
    setFoldScope({ tenant: "t2" });
    release(jsonResponse({ sessions: [row("sowner1", false)] }));
    await pending;
    expect(useSessionsStore.getState().owner).toBe(asked);
    expect(useSessionsStore.getState().owner).not.toBe(foldScopeKey());
    // The same rows answered for the new scope: the owner moves although the list is unchanged.
    const rows = useSessionsStore.getState().sessions;
    fetchMock.mockResolvedValueOnce(jsonResponse({ sessions: [row("sowner1", false)] }));
    await useSessionsStore.getState().refresh();
    expect(useSessionsStore.getState().owner).toBe(foldScopeKey());
    expect(useSessionsStore.getState().sessions).toBe(rows);
  });

  it("does not let an older fetch that resolves late put its list over a newer one", async () => {
    let releaseA!: (r: Response) => void;
    fetchMock.mockReturnValueOnce(new Promise<Response>((res) => (releaseA = res))); // A: sent while the workspace ran
    fetchMock.mockResolvedValueOnce(jsonResponse({ sessions: [row("s1", false)] })); // B: sent after the stop
    const a = useSessionsStore.getState().refresh();
    await useSessionsStore.getState().refresh(); // B resolves first
    expect(useSessionsStore.getState().sessions.map((s) => s.alive)).toEqual([false]);
    releaseA(jsonResponse({ sessions: [row("s1", true)] }));
    await a;
    expect(useSessionsStore.getState().sessions.map((s) => s.alive)).toEqual([false]);
  });

  it("names the user in the reason when another one signed in", async () => {
    fetchMock.mockImplementation(async () => new Response(JSON.stringify({ error: { code: "signed_in_as_other", message: "x" } }), { status: 403 }));
    const { setUser } = await import("../../core/api/client.ts");
    setUser("first");
    try {
      await expect(useSessionsStore.getState().start("ssko6g5")).resolves.toBe(false);
    } finally {
      setUser("");
    }
    expect(toastMock.mock.calls[0][0]).toBe(tMaybe("err.signed_in_as_other", { user: "first" }));
  });

  it("reports a failed resume instead of swallowing it", async () => {
    fetchMock
      .mockRejectedValueOnce(new Error("502")) // POST …/start
      .mockResolvedValueOnce(jsonResponse({ sessions: [row("ssko6g5", false)] })); // trailing refresh

    await expect(useSessionsStore.getState().start("ssko6g5")).resolves.toBe(false);
    expect(toastMock).toHaveBeenCalledTimes(1);
    expect(toastMock.mock.calls[0][1]).toMatchObject({ kind: "error" });
  });

  // api() resolves an HTTP error instead of throwing, so a refused start used to read as a
  // success: the pane attached to a session nobody started. codex answers 409 codex_releasing
  // while it still holds a just-stopped conversation, and that reason must reach the user.
  it("reports a refused resume with the server's reason", async () => {
    fetchMock
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ error: { code: "codex_releasing", message: "still held" } }), {
          status: 409,
          headers: { "Content-Type": "application/json" },
        }),
      )
      .mockResolvedValueOnce(jsonResponse({ sessions: [row("ssko6g5", false)] }));

    await expect(useSessionsStore.getState().start("ssko6g5")).resolves.toBe(false);
    expect(toastMock).toHaveBeenCalledTimes(1);
    expect(toastMock.mock.calls[0][0]).toBe(tMaybe("err.codex_releasing"));
    expect(toastMock.mock.calls[0][1]).toMatchObject({ kind: "error" });
  });

  it("words a failed log restore from the catalogue and keeps the cause", async () => {
    fetchMock
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({ error: { code: "transcript_restore_failed", message: "could not restore: disk full" } }),
          { status: 409, headers: { "Content-Type": "application/json" } },
        ),
      )
      .mockResolvedValueOnce(jsonResponse({ sessions: [row("ssko6g5", false)] }));

    await expect(useSessionsStore.getState().start("ssko6g5")).resolves.toBe(false);
    const shown = String(toastMock.mock.calls[0][0]);
    expect(shown).toContain(tMaybe("err.transcript_restore_failed") as string);
    expect(shown).toContain("disk full");
  });

  it("keeps the server's message for an uncatalogued refusal", async () => {
    fetchMock
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ error: { code: "start_failed", message: "tmux: no server" } }), {
          status: 500,
          headers: { "Content-Type": "application/json" },
        }),
      )
      .mockResolvedValueOnce(jsonResponse({ sessions: [row("ssko6g5", false)] }));

    await expect(useSessionsStore.getState().start("ssko6g5")).resolves.toBe(false);
    expect(String(toastMock.mock.calls[0][0])).toContain("tmux: no server");
  });

  // claude deletes transcripts older than cleanupPeriodDays; a session whose log is gone must not
  // quietly start a blank conversation. The agent refuses with 409 transcript_lost, and the
  // toast's button is the explicit way to start fresh (?fresh=1).
  // The toast outlives a tenant switch and names the session by slug only, so it is bound to the
  // (user, tenant) it was raised for: a late 409 shows nothing in another workspace, and the
  // button of a toast left behind does nothing there. Back in the original one it works again.
  it("binds the lost-log toast to the tenant that raised it", async () => {
    const lost = () =>
      new Response(JSON.stringify({ error: { code: "transcript_lost", message: "x" } }), {
        status: 409,
        headers: { "Content-Type": "application/json" },
      });
    const { setTenant } = await import("../../core/api/client.ts");

    // A late answer: the request left for alpha, the user is in beta when it lands.
    setTenant("alpha");
    let release!: () => void;
    fetchMock.mockImplementationOnce(() => new Promise((r) => (release = () => r(lost()))));
    fetchMock.mockResolvedValue(jsonResponse({ sessions: [] }));
    const pending = useSessionsStore.getState().start("ssko6g5");
    setTenant("beta");
    release();
    await pending;
    expect(toastMock).not.toHaveBeenCalled();

    // A toast raised in alpha, its button pressed in beta: no request at all.
    setTenant("alpha");
    fetchMock.mockReset();
    fetchMock.mockResolvedValueOnce(lost()).mockResolvedValue(jsonResponse({ sessions: [] }));
    await useSessionsStore.getState().start("ssko6g5");
    const body = toastMock.mock.calls[0][0] as { props: { children: { props: { onClick: () => void } }[] } };
    setTenant("beta");
    const before = fetchMock.mock.calls.length;
    body.props.children[1].props.onClick();
    await Promise.resolve();
    expect(fetchMock.mock.calls.length).toBe(before);

    // Back in alpha the same button works.
    setTenant("alpha");
    body.props.children[1].props.onClick();
    await vi.waitFor(() => expect(String((fetchMock.mock.calls[before] as unknown[])[0])).toContain("/start?fresh=1"));
    setTenant("");
  });

  it("offers a fresh start when the conversation log was deleted", async () => {
    fetchMock
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ error: { code: "transcript_lost", message: "log deleted" } }), {
          status: 409,
          headers: { "Content-Type": "application/json" },
        }),
      )
      .mockResolvedValueOnce(jsonResponse({ sessions: [row("ssko6g5", false)] }));

    await expect(useSessionsStore.getState().start("ssko6g5")).resolves.toBe(false);
    expect(toastMock).toHaveBeenCalledTimes(1);
    expect(toastMock.mock.calls[0][1]).toMatchObject({ kind: "error", duration: 0 });

    fetchMock
      .mockResolvedValueOnce(jsonResponse({ ok: true }))
      .mockResolvedValueOnce(jsonResponse({ sessions: [row("ssko6g5", true)] }));
    const toastBody = toastMock.mock.calls[0][0] as { props: { children: { props: { onClick: () => void } }[] } };
    toastBody.props.children[1].props.onClick();
    await vi.waitFor(() => expect(fetchMock.mock.calls.length).toBeGreaterThanOrEqual(4));
    expect(String((fetchMock.mock.calls[2] as unknown[])[0])).toContain("/start?fresh=1");
  });

  // The accepted POST is authoritative (docs/log/85): the row has to say "stopping after
  // this turn" straight away, or the only feedback for an arm set from the ⋯ menu is a toast
  // that disappears, and the arm the session set on the user's word stays invisible until the
  // next poll lands.
  it("shows a stop-after-turn arm before the next list poll", () => {
    useSessionsStore.setState({ sessions: [{ ...row("ssko6g5", true), kind: "shell" as const }] });
    useSessionsStore.getState().setStopAfterTurn("ssko6g5", "2026-09-07T10:00:00Z");
    expect(useSessionsStore.getState().sessions[0].stopAfterTurnAt).toBe("2026-09-07T10:00:00Z");

    useSessionsStore.getState().setStopAfterTurn("ssko6g5", "");
    expect(useSessionsStore.getState().sessions[0].stopAfterTurnAt).toBe("");
  });

  it("reports a successful resume", async () => {
    fetchMock
      .mockResolvedValueOnce(jsonResponse({ ok: true })) // POST …/start
      .mockResolvedValueOnce(jsonResponse({ sessions: [row("ssko6g5", true)] }));

    await expect(useSessionsStore.getState().start("ssko6g5")).resolves.toBe(true);
    expect(toastMock).not.toHaveBeenCalled();
  });
});
