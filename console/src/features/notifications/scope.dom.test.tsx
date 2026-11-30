// The delivery baseline (maxSeq) belongs to the fold scope it was taken under. The push stream is
// re-opened as soon as the scope changes, so the new tenant's first list can reach applyPayload
// before the App effect resets the store; it must not be read against the previous tenant's
// maxSeq, or its old unread rows would be raised as new OS notifications.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const raised: string[] = [];
class FakeNotification {
  static permission = "granted";
  onclick: (() => void) | null = null;
  constructor(_title: string, opts: { tag: string }) {
    raised.push(opts.tag);
  }
  close() {}
}

let answer: () => Promise<unknown> = async () => ({});
vi.mock("../../core/api/client.ts", async (orig) => ({ ...(await orig<typeof import("../../core/api/client.ts")>()), api: () => answer() }));

const { useNotificationStore } = await import("./store.ts");
const { setFoldScope } = await import("../../lib/foldStore.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
type FleetNotification = import("./store.ts").FleetNotification;

const note = (seq: number): FleetNotification => ({
  seq, id: "n" + seq, kind: "session-report", target: { type: "session", id: "worker" },
  displayName: "worker", payload: { conversation_id: "conv-" + seq }, createdAt: "2026-09-27T10:00:00Z", seen: false,
});

beforeEach(() => {
  raised.length = 0;
  vi.stubGlobal("Notification", FakeNotification);
  useSessionsStore.setState({ sessions: [{ name: "worker", kind: "claude", alive: true }] });
  setFoldScope({ user: "u", tenant: "a" });
  useNotificationStore.getState().reset();
});
afterEach(() => vi.unstubAllGlobals());

describe("notification delivery baseline", () => {
  it("raises a row newer than the last list of the same scope", () => {
    useNotificationStore.getState().applyPayload({ items: [], maxSeq: 1, sourceState: "ready" });
    useNotificationStore.getState().applyPayload({ items: [note(2)], maxSeq: 2, sourceState: "ready" });
    expect(raised).toEqual(["n2"]);
  });

  it("treats the first list of another tenant or member as a first list: shown, never raised", () => {
    useNotificationStore.getState().applyPayload({ items: [], maxSeq: 1, sourceState: "ready" });
    // Tenant b already holds unread rows numbered past a's baseline.
    setFoldScope({ tenant: "b" });
    useNotificationStore.getState().applyPayload({ items: [note(5), note(6)], maxSeq: 6, sourceState: "ready" });
    expect(raised).toEqual([]);
    expect(useNotificationStore.getState().items).toHaveLength(2);
    // After that, b's own new rows are raised as usual.
    useNotificationStore.getState().applyPayload({ items: [note(5), note(6), note(7)], maxSeq: 7, sourceState: "ready" });
    expect(raised).toEqual(["n7"]);
    setFoldScope({ user: "u2" });
    useNotificationStore.getState().applyPayload({ items: [note(8)], maxSeq: 8, sourceState: "ready" });
    expect(raised).toEqual(["n7"]);
  });

  it("drops a read that was sent under the previous scope and lands after the switch", async () => {
    useNotificationStore.getState().applyPayload({ items: [], maxSeq: 1, sourceState: "ready" });
    let land!: (v: unknown) => void;
    answer = () => new Promise((r) => (land = r));
    const pending = useNotificationStore.getState().refresh();
    setFoldScope({ tenant: "b" });
    // a's answer arrives before b's first frame and before the reset.
    land({ items: [], maxSeq: 1, sourceState: "ready" });
    await pending;
    // b's first list holds unread rows past that number: still silent, and only a new row is raised.
    useNotificationStore.getState().applyPayload({ items: [note(5), note(6)], maxSeq: 6, sourceState: "ready" });
    expect(raised).toEqual([]);
    useNotificationStore.getState().applyPayload({ items: [note(5), note(6), note(7)], maxSeq: 7, sourceState: "ready" });
    expect(raised).toEqual(["n7"]);
  });
});
