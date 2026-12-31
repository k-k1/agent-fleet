// On a phone the section content is display:none until the layout is `entered`, and a scroll to
// an element inside it does nothing. A request carrying a scroll target must therefore open
// straight into its section, while a plain open keeps starting at the list.
import { describe, it, expect, afterEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

vi.mock("../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../core/api/client.ts")>()),
  api: () => Promise.resolve({}),
  apiJSON: () => Promise.resolve({}),
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("./agents/AgentPage.tsx", () => ({ AgentPage: ({ kind }: { kind: string }) => <div data-testid={"page-" + kind} /> }));

const { SettingsScreen } = await import("./SettingsScreen.tsx");
const { useSettingsUI } = await import("./store.ts");

let root: Root | null = null;
let host: HTMLDivElement | null = null;

async function open(target?: string) {
  act(() => useSettingsUI.getState().openSettings("agents", target ? { target } : undefined));
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => root!.render(<SettingsScreen />));
}
const layout = () => document.querySelector(".settings-layout");

afterEach(() => {
  act(() => root?.unmount());
  act(() => useSettingsUI.getState().closeSettings());
  host?.remove();
  root = host = null;
});

describe("SettingsScreen target open", () => {
  it("enters the page of the agent directly when a target is requested", async () => {
    await open("claude");
    expect(layout()!.classList.contains("entered")).toBe(true);
    expect(document.querySelector("[data-testid=page-claude]")).not.toBeNull();
  });

  it("a plain open still starts at the list", async () => {
    await open();
    expect(layout()!.classList.contains("entered")).toBe(false);
  });
});
