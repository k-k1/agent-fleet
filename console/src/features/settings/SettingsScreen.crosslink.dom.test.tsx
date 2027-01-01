// The direction lines at the top of the pages of the MCP servers and the MCP tokens link to each other.
// The link calls openSettings(), whose follow-effect only fires when the requested section
// CHANGES in the store — so after the member moved with the rail, the store must already say
// where they are, or the link back to the section they started on does nothing.
import { describe, it, expect, afterEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

// One entry each, so that both pages are in the list.
const LISTS: Record<string, unknown> = {
  "api/mcp-servers": { servers: [{ id: "docs", name: "docs", origin: "user", transport: "http", url: "https://example.com", enabled: true, ready: true }] },
  "api/pat": { tokens: [{ id: "1", name: "ci" }] },
};
vi.mock("../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../core/api/client.ts")>()),
  api: (path: string) => Promise.resolve(LISTS[path] ?? {}),
  apiJSON: () => Promise.resolve({}),
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => async () => true }));
vi.mock("../../core/store/workspace.ts", async (importActual) => {
  const actual = await importActual<typeof import("../../core/store/workspace.ts")>();
  actual.useWorkspaceStore.setState({ state: "running" });
  return actual;
});

const { SettingsScreen } = await import("./SettingsScreen.tsx");
const { useSettingsUI } = await import("./store.ts");

let root: Root | null = null;
let host: HTMLDivElement | null = null;

async function open(section: string) {
  act(() => useSettingsUI.getState().openSettings(section));
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => root!.render(<SettingsScreen />));
}
const active = () => document.querySelector<HTMLElement>(".settings-rail-item.settings-rail-item--active")?.dataset.section;
const railItem = (section: string) => document.querySelector<HTMLElement>(`.settings-rail-item[data-section=${section}]`)!;
const note = () => document.querySelector<HTMLElement>("[data-testid=direction-note]")!;
const layout = () => document.querySelector(".settings-layout")!;

afterEach(() => {
  act(() => root?.unmount());
  act(() => useSettingsUI.getState().closeSettings());
  host?.remove();
  root = host = null;
});

describe.each([
  ["mcp", "tokens"],
  ["tokens", "mcp"],
] as const)("cross-link between %s and %s", (start, other) => {
  it("returns to the starting page after the rail moved to the other one", async () => {
    await open(start);
    expect(active()).toBe(start);
    // Rail → the other page, then its direction link → back to the start.
    await act(async () => railItem(other).click());
    expect(active()).toBe(other);
    await act(async () => note().querySelector("button")!.click());
    expect(active()).toBe(start);
    expect(useSettingsUI.getState().settingsSection).toBe(start);
    // On a phone the jump drills in, so mobile back (entered=false) still returns to the list.
    expect(layout().classList.contains("entered")).toBe(true);
    expect(other).not.toBe(start);
  });
});
