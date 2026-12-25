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
  afterEach(() => {
    vi.useRealTimers();
    localStorage.clear();
  });
  /** Each add's answer is held until the test gives it, in any order. */
  const held = () => {
    const answers: ((token: string) => void)[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(
      () => new Promise<Response>((res) => answers.push((t) => res(new Response(JSON.stringify({ id: "d", releaseToken: t }), { status: 201 })))),
    );
    return answers;
  };
  const clock = (ms: number) => vi.setSystemTime(ms);
  /** Sends an add at `ms`; the returned function answers it at `at` and waits for the store. */
  const send = async (answers: ((token: string) => void)[], ms: number, s = sub) => {
    clock(ms);
    const p = addPushDevice(s);
    await vi.waitFor(() => expect(answers.length).toBeGreaterThan(0));
    const answer = answers.shift()!;
    return async (at: number, token: string) => {
      clock(at);
      answer(token);
      await p;
    };
  };
  const stored = () => snapshotReleaseBinding()?.token ?? null;

  it.each(["the older answer last", "the newer answer last"])("keeps no token when the two answers differ, %s", async (order) => {
    vi.useFakeTimers({ toFake: ["Date"] });
    const answers = held();
    const older = await send(answers, 1_000);
    const newer = await send(answers, 2_000);
    if (order === "the older answer last") {
      await newer(3_000, "tokNew");
      await older(4_000, "tokOld");
    } else {
      await older(3_000, "tokOld");
      await newer(4_000, "tokNew");
    }
    expect(stored()).toBeNull();
  });

  it("keeps the token when the overlapping answers agree", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    const answers = held();
    const older = await send(answers, 1_000);
    const newer = await send(answers, 2_000);
    await newer(3_000, "tok");
    await older(4_000, "tok");
    expect(stored()).toBe("tok");
  });

  it("lets no third overlapping answer bring a token back", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    const answers = held();
    const first = await send(answers, 1_000);
    const second = await send(answers, 2_000);
    const third = await send(answers, 3_000);
    await third(4_000, "tok3");
    await second(5_000, "tok2");
    await first(6_000, "tok1");
    expect(stored()).toBeNull();
  });

  it("stores the token of an add sent after the overlap ended", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    const answers = held();
    const older = await send(answers, 1_000);
    const newer = await send(answers, 2_000);
    await newer(3_000, "tokNew");
    await older(4_000, "tokOld");
    const later = await send(answers, 5_000);
    await later(6_000, "tokLater");
    expect(stored()).toBe("tokLater");
  });

  it("does not read a stamp ahead of a clock set back as an overlap", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    const answers = held();
    const before = await send(answers, 100_000);
    await before(100_100, "tokBefore");
    const after = await send(answers, 1_000);
    await after(1_100, "tokAfter");
    expect(stored()).toBe("tokAfter");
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
