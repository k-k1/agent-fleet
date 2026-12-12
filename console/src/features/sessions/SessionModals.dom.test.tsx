// The session menu's own dialogs, hosted app-wide (useSessionUI): each opens for its session and
// workspace, starts afresh for another session, and closes only by its own dismiss.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, useEffect } from "react";
import { createRoot, type Root } from "react-dom/client";

const mounts: string[] = [];
vi.mock("./SsmLoginModal.tsx", () => ({
  SsmLoginModal: ({ name }: { name: string }) => {
    useEffect(() => void mounts.push(name), []);
    return <div className="ssm-stub">{name}</div>;
  },
}));
vi.mock("../sharing/ShareCreateModal.tsx", () => ({
  ShareCreateModal: ({ initialTarget }: { initialTarget: string }) => <div className="share-stub">{initialTarget}</div>,
}));

const { SessionModals } = await import("./SessionModals.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { MENU_DIALOGS, useSessionUI } = await import("./ui.ts");
const { spacesOwner } = await import("../spaces/store.ts");

let root: Root;
let host: HTMLDivElement;
beforeEach(async () => {
  mounts.length = 0;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => root.render(<ToastProvider><SessionModals /></ToastProvider>));
});
afterEach(() => {
  act(() => {
    for (const which of MENU_DIALOGS) useSessionUI.getState().dismiss(which);
  });
  act(() => root.unmount());
  host.remove();
});

const text = (sel: string) => document.querySelector(sel)?.textContent ?? null;

describe("SessionModals — the session menu's dialogs", () => {
  it("draws a duplicate's login, and starts another session's afresh", async () => {
    await act(async () => useSessionUI.getState().openSsmLogin("dup-a", spacesOwner()));
    expect(text(".ssm-stub")).toBe("dup-a");
    await act(async () => useSessionUI.getState().openSsmLogin("dup-b", spacesOwner()));
    expect(text(".ssm-stub")).toBe("dup-b");
    expect(mounts).toEqual(["dup-a", "dup-b"]);
  });

  it("does not draw a login made in another workspace, and drops it", async () => {
    await act(async () => useSessionUI.getState().openSsmLogin("dup-a", "other-tenant\nother-member"));
    expect(document.querySelector(".ssm-stub")).toBeNull();
    expect(useSessionUI.getState().ssmLogin).toBeNull();
  });

  it("is not closed by close(), which the other session dialogs use", async () => {
    await act(async () => useSessionUI.getState().openShare("s1"));
    await act(async () => useSessionUI.getState().close());
    expect(text(".share-stub")).toBe("session:s1");
    await act(async () => useSessionUI.getState().dismiss("share"));
    expect(document.querySelector(".share-stub")).toBeNull();
  });
});
