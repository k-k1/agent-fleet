// Showing a session acknowledges its pending notifications. The scope used to be the ACTIVE
// pane alone, which was invisible while the only consumer was a badge count — and wrong the
// moment a dot appeared on every pane tab: a session on the selected tab of an unfocused cell
// is on screen, so wearing "nobody has looked at this" is a lie the user cannot clear without
// clicking into a pane they are already reading.
//
// The boundary is the SELECTED view of each cell on screen (visiblePanes), not every view: a tab sitting in
// the background is exactly the case the dot is for.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Cell, Layout, View } from "../../layout/types.ts";

const apiJSON = vi.fn(async (..._args: unknown[]) => ({}));
const chatGet = vi.fn(async (_id: string): Promise<unknown> => ({ id: "alive" }));
vi.mock("../../core/api/client.ts", async (orig) => ({
  ...(await orig<Record<string, unknown>>()),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
  chatGet: (id: string) => chatGet(id),
}));

const { useNotificationStore, wireNotificationReadOnVisibleSessions } = await import("./store.ts");
const { useLayoutStore } = await import("../../layout/store.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { foldScopeKey } = await import("../../lib/foldStore.ts");
const { setSetting } = await import("../../lib/settings.ts");
type FleetNotification = import("./store.ts").FleetNotification;

const view = (id: string, session: string): View => ({ id, session, content: { kind: "terminal", chat: false }, wrap: null });
const cell = (id: string, views: View[], selected = views[0]?.id || null): Cell => ({ id, views, selectedViewId: selected });
const layout = (cells: Cell[]): Layout => ({
  version: 3, mode: "tabs", cols: [{ id: "c0", rowRatio: 0.5, cells }], colRatios: [1], activeCellId: cells[0].id,
});

const event = (id: string, session: string): FleetNotification => ({
  seq: Number(id.replace(/\D/g, "")), id, kind: "answer-ready", target: { type: "session", id: session },
  displayName: session, payload: {}, createdAt: "2026-09-22T00:00:00Z", seen: false,
});

/** Event ids posted to the CP as acknowledged, flattened across calls. */
const acked = (): string[] =>
  apiJSON.mock.calls
    .filter((c) => c[0] === "api/notifications/seen")
    .flatMap((c) => ((c[2] as { eventIds?: string[] })?.eventIds ?? []));

let stop: (() => void) | null = null;

beforeEach(() => {
  apiJSON.mockClear();
  useNotificationStore.setState({ items: [], maxSeq: 0, unseenCount: 0 });
});

afterEach(() => {
  stop?.();
  stop = null;
});

describe("which sessions count as looked at", () => {
  it("acknowledges every visible pane, not just the focused one", async () => {
    useNotificationStore.setState({ items: [event("e1", "focused"), event("e2", "beside")] });
    useLayoutStore.setState({
      layout: layout([cell("g1", [view("p1", "focused")]), cell("g2", [view("p2", "beside")])]),
    });
    stop = wireNotificationReadOnVisibleSessions();
    await Promise.resolve();
    expect(acked().sort()).toEqual(["e1", "e2"]);
  });

  it("leaves a background tab unread — that is the dot's whole job", async () => {
    useNotificationStore.setState({ items: [event("e1", "front"), event("e2", "behind")] });
    useLayoutStore.setState({
      layout: layout([cell("g1", [view("p1", "front"), view("p2", "behind")], "p1")]),
    });
    stop = wireNotificationReadOnVisibleSessions();
    await Promise.resolve();
    expect(acked()).toEqual(["e1"]);
  });

  it("leaves what is in a column that a phone hides", async () => {
    vi.stubGlobal("matchMedia", () => ({ matches: true, addEventListener: () => {}, removeEventListener: () => {} }));
    useNotificationStore.setState({ items: [event("e1", "first"), event("e2", "hidden")] });
    const one = layout([cell("g1", [view("p1", "first")])]);
    useLayoutStore.setState({ layout: { ...one, colRatios: [0.5, 0.5], cols: [...one.cols, { id: "c1", rowRatio: 0.5, cells: [cell("g2", [view("p2", "hidden")])] }] } });
    stop = wireNotificationReadOnVisibleSessions();
    await Promise.resolve();
    expect(acked()).toEqual(["e1"]);
    vi.unstubAllGlobals();
  });

  it("waits for a background browser tab to be shown", async () => {
    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
    useNotificationStore.setState({ items: [event("e1", "s")] });
    useLayoutStore.setState({ layout: layout([cell("g1", [view("p1", "s")])]) });
    stop = wireNotificationReadOnVisibleSessions();
    await Promise.resolve();
    expect(acked()).toEqual([]);
    hidden.mockReturnValue(false);
    document.dispatchEvent(new Event("visibilitychange"));
    await Promise.resolve();
    expect(acked()).toEqual(["e1"]);
    hidden.mockRestore();
  });

  it("acknowledges for a project's pane once the list is this member's", async () => {
    const rows = [{ name: "lead", kind: "claude" as const, alive: true, coordinator: true, projectId: "prj_1" }];
    useSessionsStore.setState({ sessions: rows, owner: "before" });
    useNotificationStore.setState({ items: [event("e1", "lead")] });
    useLayoutStore.setState({ layout: layout([cell("g1", [{ id: "p1", session: null, content: { kind: "project", projectId: "prj_1" }, wrap: null }])]) });
    stop = wireNotificationReadOnVisibleSessions();
    await Promise.resolve();
    expect(acked()).toEqual([]);
    useSessionsStore.setState({ owner: foldScopeKey() }); // the same rows
    await Promise.resolve();
    expect(acked()).toEqual(["e1"]);
    useSessionsStore.setState({ sessions: [], owner: null });
  });

  it("posts one acknowledgement for a session open in two panes", async () => {
    useNotificationStore.setState({ items: [event("e1", "twice")] });
    useLayoutStore.setState({
      layout: layout([cell("g1", [view("p1", "twice")]), cell("g2", [view("p2", "twice")])]),
    });
    stop = wireNotificationReadOnVisibleSessions();
    await Promise.resolve();
    expect(acked()).toEqual(["e1"]);
  });

  it("catches a notification that arrives while its session is already on screen", async () => {
    useLayoutStore.setState({ layout: layout([cell("g1", [view("p1", "open")])]) });
    stop = wireNotificationReadOnVisibleSessions();
    await Promise.resolve();
    expect(acked()).toEqual([]);
    useNotificationStore.setState({ items: [event("e9", "open")] });
    await Promise.resolve();
    expect(acked()).toEqual(["e9"]);
  });
});

// A session bound to an image studio opens in the studio pane, which embeds its mirror but
// carries only the studio id. It is on screen all the same, so it is acknowledged — otherwise its
// dot never clears and the jump to the next session that needs you keeps landing on it (#1057).
describe("a session shown through its image studio", () => {
  it("is acknowledged once the studio pane is on screen", async () => {
    useSessionsStore.setState({ sessions: [{ name: "painter", kind: "claude", alive: true, studio: "st-1" }] });
    useNotificationStore.setState({ items: [event("e1", "painter")] });
    const studio: View = { id: "p1", session: null, content: { kind: "imagegen", studioId: "st-1" }, wrap: null };
    useLayoutStore.setState({ layout: layout([cell("g1", [studio])]) });
    stop = wireNotificationReadOnVisibleSessions();
    await Promise.resolve();
    expect(acked()).toEqual(["e1"]);
  });

  it("does not acknowledge the session whose pane the studio replaced", async () => {
    useSessionsStore.setState({ sessions: [{ name: "painter", kind: "claude", alive: true, studio: "st-1" }] });
    useNotificationStore.setState({ items: [event("e1", "painter"), event("e2", "before")] });
    // Opening the studio over a session pane keeps that pane's terminal binding.
    const studio: View = { id: "p1", session: "before", content: { kind: "imagegen", studioId: "st-1" }, wrap: null };
    useLayoutStore.setState({ layout: layout([cell("g1", [studio])]) });
    stop = wireNotificationReadOnVisibleSessions();
    await Promise.resolve();
    expect(acked()).toEqual(["e1"]);
  });
});

// A report's destination is the operator conversation it was posted to. Showing the reporting
// session shows none of it, so that must not clear it (#1057 review): the conversation does.
describe("a session report", () => {
  const report = (id: string, session: string, conversation: string): FleetNotification => ({
    ...event(id, session), kind: "session-report", payload: { conversation_id: conversation },
  });
  const chat = (id: string, conversationId: string): View => ({ id, session: null, content: { kind: "chat", conversationId, draftAssistantId: null }, wrap: null });

  it("stays unread while only the reporting session is on screen", async () => {
    useNotificationStore.setState({ items: [report("e1", "worker", "conv-1"), event("e2", "worker")] });
    useLayoutStore.setState({ layout: layout([cell("g1", [view("p1", "worker")])]) });
    stop = wireNotificationReadOnVisibleSessions();
    await Promise.resolve();
    expect(acked()).toEqual(["e2"]);
  });

  it("is acknowledged through its session once its conversation is proven gone — chat_conversation_not_found only", async () => {
    const answers: Record<string, unknown> = {
      gone: { error: { code: "chat_conversation_not_found", status: 404 } },
      flaky: { error: { code: "http_502" } },
      denied: { error: { code: "forbidden", status: 403 } },
      elsewhere: { error: { code: "not_found", status: 404 } },
    };
    chatGet.mockImplementation(async (id: string) => answers[id] ?? { id });
    const items = [report("e1", "worker", "gone"), report("e2", "worker", "flaky"), report("e3", "worker", "alive"), report("e4", "worker", "denied"), report("e5", "worker", "elsewhere")];
    useNotificationStore.setState({ items });
    useLayoutStore.setState({ layout: layout([cell("g1", [view("p1", "worker")])]) });
    stop = wireNotificationReadOnVisibleSessions();
    await vi.waitFor(() => expect(acked()).toEqual(["e1"]));
    // The 502 proved nothing: asked again, but not on the very next sync — only after the
    // retry delay — and this time it is gone.
    answers.flaky = { error: { code: "chat_conversation_not_found", status: 404 } };
    useNotificationStore.setState({ items: [...items] });
    await Promise.resolve();
    expect(chatGet.mock.calls.filter((c) => c[0] === "flaky")).toHaveLength(1);
    const now = Date.now();
    const clock = vi.spyOn(Date, "now").mockReturnValue(now + 31_000);
    useNotificationStore.setState({ items: [...items] });
    await vi.waitFor(() => expect(acked().sort()).toEqual(["e1", "e2"]));
    clock.mockRestore();
    // The alive and the 403 ones were answered conclusively: not asked again this soon.
    const asked = chatGet.mock.calls.map((c) => c[0]);
    expect(asked.filter((id) => id === "alive")).toHaveLength(1);
    expect(asked.filter((id) => id === "denied")).toHaveLength(1);
    expect(asked.filter((id) => id === "elsewhere")).toHaveLength(1);
    chatGet.mockReset();
    chatGet.mockImplementation(async () => ({ id: "alive" }));
  });

  it("is acknowledged when its conversation is on screen, and only its own", async () => {
    useNotificationStore.setState({ items: [report("e1", "worker", "conv-1"), report("e2", "worker", "conv-2"), event("e3", "worker")] });
    useLayoutStore.setState({ layout: layout([cell("g1", [chat("p1", "conv-1")])]) });
    stop = wireNotificationReadOnVisibleSessions();
    await Promise.resolve();
    expect(acked()).toEqual(["e1"]);
  });
});

// childIdleNotify off: a spawned child's idle is acknowledged on arrival, wherever it is, so
// it raises no dot — its question, and any other session's idle, still wait to be looked at.
describe("a muted child's idle", () => {
  const question = (id: string, session: string): FleetNotification => ({ ...event(id, session), kind: "question" });

  beforeEach(() => {
    useLayoutStore.setState({ layout: layout([cell("g1", [view("p1", "elsewhere")])]) });
    useSessionsStore.setState({
      sessions: [
        { name: "child", kind: "claude", alive: true, origin: "session", originSession: "parent" },
        { name: "parent", kind: "claude", alive: true, origin: "user" },
      ],
    });
  });

  afterEach(() => setSetting("childIdleNotify", true));

  it("is acknowledged off screen when the setting is off", async () => {
    setSetting("childIdleNotify", false);
    useNotificationStore.setState({ items: [event("e1", "child"), question("e2", "child"), event("e3", "parent")] });
    stop = wireNotificationReadOnVisibleSessions();
    await Promise.resolve();
    expect(acked()).toEqual(["e1"]);
  });

  it("keeps its dot while the setting is on", async () => {
    setSetting("childIdleNotify", true);
    useNotificationStore.setState({ items: [event("e1", "child")] });
    stop = wireNotificationReadOnVisibleSessions();
    await Promise.resolve();
    expect(acked()).toEqual([]);
  });

  it("is caught once the session list says it is a child", async () => {
    setSetting("childIdleNotify", false);
    useSessionsStore.setState({ sessions: [] });
    useNotificationStore.setState({ items: [event("e1", "child")] });
    stop = wireNotificationReadOnVisibleSessions();
    await Promise.resolve();
    expect(acked()).toEqual([]);
    useSessionsStore.setState({ sessions: [{ name: "child", kind: "claude", alive: true, origin: "session" }] });
    await Promise.resolve();
    expect(acked()).toEqual(["e1"]);
  });
});
