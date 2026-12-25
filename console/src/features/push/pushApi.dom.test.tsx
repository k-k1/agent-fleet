import { afterEach, describe, expect, it, vi } from "vitest";
import { addPushDevice, postViewing, probePushKey, releasePushEndpoint, snapshotReleaseBinding } from "./pushApi.ts";

const reply = (status: number, body: unknown) => vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(JSON.stringify(body), { status }));
afterEach(() => vi.restoreAllMocks());

describe("probePushKey", () => {
  it("returns the key", async () => {
    reply(200, { publicKey: "k" });
    expect(await probePushKey()).toBe("k");
  });
  it("reads the CP's own push_unavailable as not configured", async () => {
    reply(503, { error: { code: "push_unavailable", message: "x" } });
    expect(await probePushKey()).toBeNull();
  });
  it("treats a bare gateway 503 as transient, not as not configured", async () => {
    reply(503, "Service unavailable");
    await expect(probePushKey()).rejects.toThrow();
  });
  it("treats a network failure as transient", async () => {
    vi.spyOn(globalThis, "fetch").mockRejectedValue(new TypeError("offline"));
    await expect(probePushKey()).rejects.toThrow();
  });
});

describe("release token", () => {
  const sub = { endpoint: "https://push.example/e", keys: { p256dh: "p", auth: "a" } } as PushSubscriptionJSON;
  const bodyOf = (spy: ReturnType<typeof vi.spyOn>, call: number) => JSON.parse(String((spy.mock.calls[call][1] as RequestInit).body));
  afterEach(() => localStorage.clear());
  it("sends the token the add answered with, and nothing before one exists", async () => {
    const spy = reply(200, {});
    await releasePushEndpoint(sub);
    expect(bodyOf(spy, 0).releaseToken).toBeUndefined();
    spy.mockResolvedValueOnce(new Response(JSON.stringify({ id: "d", releaseToken: "tok1" }), { status: 201 }));
    expect(await addPushDevice(sub)).toEqual({ id: "d", binding: { endpoint: sub.endpoint, token: "tok1" } });
    await releasePushEndpoint(sub);
    expect(bodyOf(spy, 2).releaseToken).toBe("tok1");
  });
  it("drops the old binding when the new one cannot be stored", async () => {
    const spy = reply(200, { id: "d", releaseToken: "tokA" });
    await addPushDevice(sub);
    const real = Storage.prototype.setItem;
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("quota");
    });
    spy.mockResolvedValue(new Response(JSON.stringify({ id: "d", releaseToken: "tokB" }), { status: 201 }));
    const added = await addPushDevice({ ...sub, endpoint: "https://push.example/new" });
    expect(added.binding).toEqual({ endpoint: "https://push.example/new", token: "tokB" }); // the answer's, stored or not
    expect(snapshotReleaseBinding()).toBeNull();
    Storage.prototype.setItem = real;
  });
  it("bounds the add, so an answer cannot arrive long after the tabs stopped waiting for it", async () => {
    const timeout = vi.spyOn(AbortSignal, "timeout");
    const spy = reply(200, { id: "d" });
    await addPushDevice(sub);
    expect(timeout).toHaveBeenCalledWith(20_000);
    expect((spy.mock.calls[0]![1] as RequestInit).signal).toBe(timeout.mock.results[0]!.value);
  });
  it("stores nothing for an attempt the caller no longer wants, and still answers its binding", async () => {
    const spy = reply(200, { id: "d", releaseToken: "other-tabs" });
    await addPushDevice(sub);
    spy.mockResolvedValue(new Response(JSON.stringify({ id: "d", releaseToken: "late" }), { status: 201 }));
    const added = await addPushDevice(sub, () => false);
    expect(added.binding).toEqual({ endpoint: sub.endpoint, token: "late" });
    expect(snapshotReleaseBinding()?.token).toBe("other-tabs");
  });
  it("does not send a token issued for another subscription, and uses a binding taken earlier", async () => {
    const spy = reply(200, { id: "d", releaseToken: "tokA" });
    await addPushDevice(sub);
    await releasePushEndpoint({ ...sub, endpoint: "https://push.example/other" });
    expect(bodyOf(spy, 1).releaseToken).toBeUndefined();
    // Another registration replaced the stored token after the release was decided on.
    const taken = snapshotReleaseBinding();
    spy.mockResolvedValue(new Response(JSON.stringify({ id: "d", releaseToken: "tokB" }), { status: 201 }));
    await addPushDevice(sub);
    spy.mockResolvedValue(new Response("{}", { status: 200 }));
    await releasePushEndpoint(sub, undefined, taken);
    expect(bodyOf(spy, 3).releaseToken).toBe("tokA");
  });
});

// Two tabs can be in the add at once when the cross-tab lock was not waited out.
describe("release token of overlapping adds", () => {
  const sub = { endpoint: "https://push.example/e", keys: { p256dh: "p", auth: "a" } } as PushSubscriptionJSON;
  const other = { ...sub, endpoint: "https://push.example/other" } as PushSubscriptionJSON;
  afterEach(() => localStorage.clear());
  /** Sends an add whose answer is held; the returned function answers it ("" = no token) and waits for the store. */
  const sender = () => {
    const answers: ((token: string) => void)[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(
      () => new Promise<Response>((res) => answers.push((t) => res(new Response(JSON.stringify({ id: "d", releaseToken: t }), { status: 201 })))),
    );
    return async (s = sub) => {
      const p = addPushDevice(s);
      await vi.waitFor(() => expect(answers.length).toBe(1));
      const answer = answers.pop()!;
      return async (token: string) => {
        answer(token);
        await p;
      };
    };
  };
  const stored = () => snapshotReleaseBinding()?.token || null;

  it.each(["older", "newer"])("keeps no token when the two answers differ, the %s one answering last", async (last) => {
    const send = sender();
    const older = await send();
    const newer = await send();
    const [first, second] = last === "older" ? [newer, older] : [older, newer];
    await first("tok1");
    await second("tok2");
    expect(snapshotReleaseBinding()).toEqual({ endpoint: sub.endpoint, token: "" });
  });

  it("names no subscription when the two answers are for different ones", async () => {
    const send = sender();
    const older = await send();
    const newer = await send(other);
    await newer("tok");
    await older("tok");
    expect(snapshotReleaseBinding()).toBeNull();
  });

  it("keeps the token when the overlapping answers agree", async () => {
    const send = sender();
    const older = await send();
    const newer = await send();
    await newer("tok");
    await older("tok");
    expect(stored()).toBe("tok");
  });

  it("counts a rewrite of the token that was already stored as another answer", async () => {
    const send = sender();
    await (await send())("tok");
    const older = await send();
    const newer = await send();
    await newer("tok");
    await older("tokOther");
    expect(stored()).toBeNull();
  });

  it.each(["tok1", ""])("lets no further overlapping answer bring a token back (one answering %j)", async (third) => {
    const send = sender();
    const a = await send();
    const b = await send();
    const c = await send();
    const d = await send();
    await d("tok4");
    await c("tok3");
    await b(third);
    await a("tok1");
    expect(stored()).toBeNull();
  });

  it("counts a second drop of the token as another answer too", async () => {
    const send = sender();
    const a = await send();
    const b = await send();
    const c = await send();
    await c("tok3");
    await b("tok2");
    // d is sent over the emptied entry and overlaps with a, which empties it again.
    const d = await send();
    await a("tok1");
    await d("tok4");
    expect(stored()).toBeNull();
  });

  it("stores the token of an add sent after the overlap ended", async () => {
    const send = sender();
    const older = await send();
    const newer = await send();
    await newer("tokNew");
    await older("tokOld");
    await (await send())("tokLater");
    expect(stored()).toBe("tokLater");
  });

  it("reads and replaces an entry an older Console wrote", async () => {
    localStorage.setItem("af-push-release-token", JSON.stringify({ endpoint: sub.endpoint, token: "old" }));
    expect(snapshotReleaseBinding()).toEqual({ endpoint: sub.endpoint, token: "old" });
    await (await sender()())("new");
    expect(stored()).toBe("new");
  });
});

describe("postViewing", () => {
  it("sends seq only when given", async () => {
    const spy = reply(200, {});
    await postViewing("d", "s");
    await postViewing("d", "s", "t", 7);
    expect(JSON.parse(String((spy.mock.calls[0][1] as RequestInit).body)).seq).toBeUndefined();
    expect(JSON.parse(String((spy.mock.calls[1][1] as RequestInit).body)).seq).toBe(7);
  });
});
