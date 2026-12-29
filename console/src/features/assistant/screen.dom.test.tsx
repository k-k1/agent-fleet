import { afterEach, beforeEach, expect, it, vi } from "vitest";

const sent: string[] = [];
vi.stubGlobal("fetch", vi.fn(async (url: RequestInfo | URL, init?: RequestInit) => {
  if (String(url).includes("api/assistant/screen")) sent.push(String(init?.body));
  return new Response(null, { status: 204 });
}));
const { wireAssistantScreen } = await import("./screen.ts");
const { useLayoutStore } = await import("../../layout/store.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { openAssistantMain } = await import("./open.ts");

let stop: () => void;
beforeEach(() => {
  vi.useFakeTimers();
  sent.length = 0;
  useWorkspaceStore.setState({ state: "running" });
  useLayoutStore.getState().openTarget({ session: "s1", content: { kind: "terminal" } } as never);
  stop = wireAssistantScreen();
});
afterEach(() => {
  stop();
  vi.useRealTimers();
});
const pass = (ms: number) => vi.advanceTimersByTimeAsync(ms);

it("tells the sessions on screen while somebody is there", async () => {
  await pass(40_000);
  expect(sent).toEqual([JSON.stringify({ sessions: ["s1"] })]);
  await pass(6 * 60_000);
  const n = sent.length;
  await pass(5 * 60_000);
  expect(sent.length).toBe(n); // a tab that was left open
  window.dispatchEvent(new Event("pointerdown"));
  expect(sent.length).toBe(n + 1);
  await pass(40_000);
  expect(sent.length).toBe(n + 2);
});

it("tells nothing without a session on screen or a running workspace", async () => {
  useWorkspaceStore.setState({ state: "stopped" });
  await pass(40_000);
  openAssistantMain();
  useWorkspaceStore.setState({ state: "running" });
  await pass(40_000);
  expect(sent).toEqual([]);
});

it("tells a session at once when it comes on screen, and once", async () => {
  await pass(40_000);
  sent.length = 0;
  useLayoutStore.getState().openTarget({ session: "s2", content: { kind: "terminal" } } as never);
  useLayoutStore.setState({});
  await pass(1000);
  expect(sent).toEqual([JSON.stringify({ sessions: ["s2"] })]);
  await pass(60_000);
  sent.length = 0;
  await pass(1000);
  Object.defineProperty(document, "hidden", { configurable: true, value: true });
  await pass(80_000);
  expect(sent).toEqual([]);
  delete (document as { hidden?: boolean }).hidden;
  document.dispatchEvent(new Event("visibilitychange"));
  expect(sent).toHaveLength(1);
});
