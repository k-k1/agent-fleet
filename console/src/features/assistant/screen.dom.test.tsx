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
  await pass(40_000);
  expect(sent.length).toBe(n + 1);
});

it("tells nothing without a session on screen or a running workspace", async () => {
  useWorkspaceStore.setState({ state: "stopped" });
  await pass(40_000);
  useWorkspaceStore.setState({ state: "running" });
  openAssistantMain();
  await pass(40_000);
  expect(sent).toEqual([]);
});
