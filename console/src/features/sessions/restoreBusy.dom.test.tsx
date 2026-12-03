// A restore the Agent refuses with 503 restore_busy (the session's lifecycle gate was held) must
// say so, from each place that restores: the archive shelf and a work item's session link. The
// api client is the only thing swapped out.
import { afterEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
const raw = vi.fn();
vi.mock("../../core/api/client.ts", async (orig) => {
  const real = (await orig()) as Record<string, unknown>;
  return { ...real, api: (...a: unknown[]) => api(...a), raw: (...a: unknown[]) => raw(...a) };
});

const { ArchivedModal } = await import("./ArchivedModal.tsx");
const { useOpenWorkItemSession } = await import("../workitems/WorkItemModalHost.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { useSessionsStore } = await import("./store.ts");
const { t } = await import("../../lib/i18n/index.ts");

let root: Root | null = null;

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  document.body.innerHTML = "";
  api.mockReset();
  raw.mockReset();
  useSessionsStore.setState({ sessions: [] });
});

const busy = () =>
  new Response(JSON.stringify({ error: { code: "restore_busy", message: "session busy" } }), {
    status: 503,
    headers: { "content-type": "application/json" },
  });

const mount = async (ui: React.ReactNode) => {
  const host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>{ui}</ConfirmProvider>
      </ToastProvider>,
    );
  });
};

const toasts = () => [...document.querySelectorAll(".ui-toast-msg")].map((e) => e.textContent ?? "");

describe("restore_busy", () => {
  it("is shown by the archive shelf's single restore", async () => {
    api.mockResolvedValue({ sessions: [{ name: "old", kind: "claude", title: "old" }] });
    raw.mockResolvedValue(busy());
    await mount(<ArchivedModal />);
    const btn = [...document.querySelectorAll("button")].find((b) => b.textContent === t("arch.restore"))!;
    await act(async () => {
      btn.click();
    });
    expect(toasts()).toEqual([t("err.restore_busy")]);
  });

  it("is shown when a work item's archived session is restored", async () => {
    api.mockResolvedValue({ sessions: [{ name: "old", kind: "claude", title: "old" }] });
    raw.mockResolvedValue(busy());
    let open!: (n: string) => Promise<void>;
    const Probe = () => {
      open = useOpenWorkItemSession();
      return null;
    };
    await mount(<Probe />);
    let p!: Promise<void>;
    await act(async () => {
      p = open("old");
    });
    await act(async () => {
      const ok = [...document.querySelectorAll(".ui-confirm-actions button")].find((b) => b.textContent === t("arch.restore"));
      (ok as HTMLElement).click();
      await p;
    });
    expect(toasts()).toEqual([t("err.restore_busy")]);
  });

  it("keeps the generic line for a body errDetail cannot render", async () => {
    api.mockResolvedValue({ sessions: [{ name: "old", kind: "claude", title: "old" }] });
    raw.mockResolvedValue(new Response(JSON.stringify({ error: { message: 42 } }), { status: 502 }));
    await mount(<ArchivedModal />);
    const btn = [...document.querySelectorAll("button")].find((b) => b.textContent === t("arch.restore"))!;
    await act(async () => {
      btn.click();
    });
    expect(toasts()).toEqual([t("arch.restore_failed")]);
  });

  it("keeps the generic line for an answer without a code", async () => {
    api.mockResolvedValue({ sessions: [{ name: "old", kind: "claude", title: "old" }] });
    raw.mockResolvedValue(new Response("bad gateway", { status: 502 }));
    await mount(<ArchivedModal />);
    const btn = [...document.querySelectorAll("button")].find((b) => b.textContent === t("arch.restore"))!;
    await act(async () => {
      btn.click();
    });
    expect(toasts()).toContain(t("arch.restore_failed"));
  });
});
