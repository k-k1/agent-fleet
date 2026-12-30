// The Agents page draws the entries the settings list makes from each agent's capabilities, and no
// others. The source scan cannot tell: `agents.${kind}.effort` matches whichever agent has one.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const api = vi.fn();
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: (...args: unknown[]) => api(...args),
  apiJSON: () => Promise.resolve({}),
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => () => Promise.resolve(true) }));
vi.mock("../../../core/store/workspace.ts", () => ({
  useWorkspaceStore: (sel: (s: { state: string; start: () => void }) => unknown) => sel({ state: "running", start: () => {} }),
  wsStartBusy: () => false,
}));

const { AgentsTab } = await import("./AgentsTab.tsx");
const { AGENT_ITEMS, CARD_KINDS } = await import("../items/agents.ts");

let root: Root | null = null;
let host: HTMLDivElement | null = null;
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
});

it("draws each agent's entries and nothing the list does not name", async () => {
  // A route each, a CLI that is not installed yet, and every optional field: nothing holds a row back.
  const kinds = CARD_KINDS.map((kind) => ({ kind, routes: ["anthropic-api"], usableRoutes: ["anthropic-api"] }));
  const all = { state: "idle", installed: false, idleCompaction: true, autoCompactAuto: true, grok_rtk: true, rtk_available: true };
  api.mockImplementation((path: string) => Promise.resolve(path === "api/agents/kinds" ? { kinds, access: { policyConfirmed: true } } : all));
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await act(async () => root!.render(<AgentsTab />));
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
  // The rows sit behind each card's disclosure.
  await act(async () => host!.querySelectorAll<HTMLElement>('[aria-expanded="false"]').forEach((b) => b.click()));

  const drawn = [...host!.querySelectorAll("[data-settings-item]")].map((e) => e.getAttribute("data-settings-item")!);
  const listed = AGENT_ITEMS.map((i) => i.id);
  expect(drawn.filter((id) => !listed.includes(id))).toEqual([]);
  expect(listed.filter((id) => !drawn.includes(id))).toEqual([]);
});
