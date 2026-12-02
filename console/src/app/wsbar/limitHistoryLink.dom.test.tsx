// The usage chips' link to Settings > Subscription usage (ADR 0148 decision 4): charted
// kinds get it, naming their own agent as the target, copilot does not.
import { describe, it, expect, afterEach, beforeEach } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { LimitHistoryLink } from "./usageCommon.tsx";
import { useSettingsUI } from "../../features/settings/store.ts";

let root: Root | null = null;
let host: HTMLDivElement | null = null;

async function mount(kind: string, onNavigate = () => {}) {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<LimitHistoryLink kind={kind} onNavigate={onNavigate} />);
  });
}

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  useSettingsUI.setState({ settingsOpen: false, settingsSection: "display", settingsTarget: null });
});
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
});

describe("LimitHistoryLink", () => {
  it.each(["claude", "codex", "muse", "agy"])("opens the subscription usage section for %s with its own target", async (kind) => {
    let closed = 0;
    await mount(kind, () => closed++);
    await act(async () => {
      (document.querySelector("button") as HTMLButtonElement).click();
    });
    const s = useSettingsUI.getState();
    expect(s.settingsOpen).toBe(true);
    expect(s.settingsSection).toBe("subscription");
    expect(s.settingsTarget).toBe("limit-history:" + kind);
    expect(closed).toBe(1);
  });

  it("is absent for a kind the history does not chart", async () => {
    await mount("copilot");
    expect(document.querySelector("button")).toBeNull();
  });
});
