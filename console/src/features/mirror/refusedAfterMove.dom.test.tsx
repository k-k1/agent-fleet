// A send that is refused after the conversation moved to another view (a coordinator opened in its
// project's pane) gives the text and the files to the view that shows the session now.
import "fake-indexeddb/auto";
import { IDBFactory } from "fake-indexeddb";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

import { MirrorView } from "./MirrorView.tsx";
import { ToastProvider } from "../../ui/ToastProvider.tsx";
import { ConfirmProvider } from "../../ui/ConfirmProvider.tsx";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { resetAttachDraftDB, writeAttachDraft } from "../../lib/attachDraft.ts";
import type { Session } from "../../types/session.ts";

const SESSION = "moved-session";
let root: Root | null = null;
let host: HTMLDivElement;
let refuse: () => void = () => {};

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

async function until(cond: () => boolean, what: string) {
  for (let i = 0; i < 50; i++) {
    if (cond()) return;
    await act(async () => void (await new Promise((r) => setTimeout(r, 5))));
  }
  throw new Error("timed out waiting for " + what);
}

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  globalThis.indexedDB = new IDBFactory();
  resetAttachDraftDB();
  useWorkspaceStore.setState({ state: "running" });
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    const url = String(input);
    if (url.includes(`/sessions/${SESSION}/turn`)) {
      await new Promise<void>((r) => (refuse = r));
      return json({ error: { code: "busy", message: "busy" } }, 409);
    }
    if (url.includes(`/sessions/${SESSION}/messages`)) return json({ cursor: 1, alive: true, status: "idle", messages: [] });
    return json({});
  });
});

afterEach(async () => {
  await act(async () => root?.unmount());
  host.remove();
  root = null;
  vi.unstubAllGlobals();
});

async function mount() {
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  const meta = { name: SESSION, kind: "claude", alive: true } as unknown as Session;
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <MirrorView paneId="p1" session={SESSION} sessionMeta={meta} active mirror onToggleMirror={() => {}} />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
}

const box = () => host.querySelector<HTMLTextAreaElement>("textarea.mirror-input")!;
const chips = () => host.textContent!.includes("paste-1.log");

it("hands a refused send's text and files to the next view of the session", async () => {
  localStorage.setItem("af.mirror-draft." + SESSION, "ship it");
  await writeAttachDraft("af.mirror-attach." + SESSION, [{ name: "paste-1.log", type: "text/plain", image: false, path: "/p/paste-1.log" }]);
  await mount();
  await until(() => chips() && !!box() && !box().disabled, "the composer");
  await act(async () => {
    box().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
  });
  await until(() => box().value === "", "the send");
  await act(async () => root!.unmount());
  host.remove();
  await mount();
  await until(() => !!box(), "the new composer");
  expect(box().value).toBe("");
  await act(async () => refuse());
  await until(() => box().value === "ship it" && chips(), "the draft and the file");
});
