// The idle compaction row mirrors Claude Code's own default (absent = on), so it must not be drawn
// from a settings answer that lacks the field: an older Agent would make it read "off" while the
// CLI keeps compacting.
import { describe, it, expect, afterEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: vi.fn(() => Promise.resolve({})),
  apiJSON: vi.fn(() => Promise.resolve({})),
  raw: vi.fn(() => Promise.resolve(new Response("{}"))),
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => vi.fn() }));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({
  useConfirm: () => () => Promise.resolve(true),
}));

const { ClaudeBehavior } = await import("./AgentBehaviors.tsx");
const { t: tr } = await import("../../../lib/i18n/index.ts");

let root: Root | null = null;
let host: HTMLDivElement | null = null;

async function mount(claude: Record<string, unknown>, updateClaude: (patch: unknown) => void = () => {}) {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <ClaudeBehavior claude={claude} updateClaude={updateClaude} />,
    );
  });
  await act(async () => {
    host!.querySelector<HTMLButtonElement>("button.ps-disclosure")!.click();
  });
}

// The OnOff buttons of the row whose label is the idle compaction label, or null.
function idleRow(): HTMLButtonElement[] | null {
  const label = tr("agents.idle_compaction");
  const rows = Array.from(host!.querySelectorAll<HTMLElement>(".ps-body *")).filter(
    (el) => el.children.length > 0 && el.textContent?.startsWith(label) && el.querySelector(".choice-seg"),
  );
  if (rows.length === 0) return null;
  const row = rows[rows.length - 1];
  return Array.from(row.querySelectorAll<HTMLButtonElement>(".choice-seg button"));
}

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
});

const base = { remoteControlAtStartup: false, agentPushNotifEnabled: false, rtk_enabled: false, rtk_available: true };

describe("ClaudeBehavior idle compaction", () => {
  it("shows the current state and sends the toggle", async () => {
    const update = vi.fn();
    await mount({ ...base, idleCompaction: true }, update);
    const btns = idleRow();
    expect(btns).not.toBeNull();
    const [on, off] = btns!;
    expect(on.classList.contains("seg-btn--active")).toBe(true);
    expect(off.classList.contains("seg-btn--active")).toBe(false);
    await act(async () => off.click());
    expect(update).toHaveBeenCalledWith({ idleCompaction: false });
  });

  it("reflects off", async () => {
    await mount({ ...base, idleCompaction: false });
    const [on, off] = idleRow()!;
    expect(on.classList.contains("seg-btn--active")).toBe(false);
    expect(off.classList.contains("seg-btn--active")).toBe(true);
  });

  it("hides the row when the Agent does not report the field", async () => {
    await mount(base);
    expect(idleRow()).toBeNull();
    expect(host!.textContent).not.toContain(tr("agents.note_claude_idle_compaction"));
  });
});

describe("ClaudeBehavior remote control under the deployment opt-out", () => {
  it("says Remote Control cannot start when the deployment kept the telemetry gates", async () => {
    await mount({ ...base, telemetryGatesKept: true });
    expect(host!.textContent).toContain(tr("agents.note_claude_remote_control_blocked"));
  });

  it("stays quiet on a default deployment and on an Agent that omits the field", async () => {
    await mount({ ...base, telemetryGatesKept: false });
    expect(host!.textContent).not.toContain(tr("agents.note_claude_remote_control_blocked"));
    act(() => root?.unmount());
    host?.remove();
    await mount(base);
    expect(host!.textContent).not.toContain(tr("agents.note_claude_remote_control_blocked"));
  });
});

// The OnOff buttons of the auto-compact window row, or null.
function windowRow(): HTMLButtonElement[] | null {
  const label = tr("agents.auto_compact_window");
  const rows = Array.from(host!.querySelectorAll<HTMLElement>(".ps-body *")).filter(
    (el) => el.children.length > 0 && el.textContent?.startsWith(label) && el.querySelector(".choice-seg"),
  );
  if (rows.length === 0) return null;
  return Array.from(rows[rows.length - 1].querySelectorAll<HTMLButtonElement>(".choice-seg button"));
}

describe("ClaudeBehavior auto-compact window", () => {
  it("shows the current state and sends the toggle", async () => {
    const update = vi.fn();
    await mount({ ...base, autoCompactAuto: true }, update);
    const [on, off] = windowRow()!;
    expect(on.classList.contains("seg-btn--active")).toBe(true);
    await act(async () => off.click());
    expect(update).toHaveBeenCalledWith({ autoCompactAuto: false });
  });

  it("reflects off", async () => {
    await mount({ ...base, autoCompactAuto: false });
    const [on, off] = windowRow()!;
    expect(on.classList.contains("seg-btn--active")).toBe(false);
    expect(off.classList.contains("seg-btn--active")).toBe(true);
  });

  it("hides the row when the Agent does not report the field", async () => {
    await mount(base);
    expect(windowRow()).toBeNull();
    expect(host!.textContent).not.toContain(tr("agents.note_claude_auto_compact_window"));
  });
});
