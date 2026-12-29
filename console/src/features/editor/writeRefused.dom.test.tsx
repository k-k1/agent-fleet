// The Control Plane refuses a save because another tab signed in as somebody else, which this tab has
// not learned yet (#7289). The client, the file API and the editor are the real ones.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { t } from "../../lib/i18n/index.ts";
import { revisionOf } from "./buffer.ts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

// The user the shared login cookie belongs to, and the gate's rule (internal/writegate).
let cookieUser = "";
const stored: { as: string; content: string }[] = [];
const server = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
  const named = new Headers(init?.headers).get("X-AF-User");
  if (named && decodeURIComponent(named) !== cookieUser) {
    return new Response(JSON.stringify({ error: { code: "signed_in_as_other", message: "dev text" } }), { status: 403 });
  }
  const { path, content } = JSON.parse(String(init?.body));
  stored.push({ as: cookieUser, content });
  return new Response(JSON.stringify({ path, size: content.length, revision: revisionOf(content) }), { status: 200 });
});
// client.ts binds window.fetch at import time.
window.fetch = server as typeof fetch;
const { setUser } = await import("../../core/api/client.ts");
const { clearDirtyRegistryForTests } = await import("./dirtyRegistry.ts");
const { clearEditorSlotsForTests, useFileEditor } = await import("./useFileEditor.ts");

const initial = { path: "repos/a.txt", content: "base\n", revision: revisionOf("base\n") };
let editor: ReturnType<typeof useFileEditor>;
function Harness() {
  editor = useFileEditor("p1", initial);
  return null;
}
const saved = async () => {
  let ok = false;
  await act(async () => void (ok = await editor.save()));
  return ok;
};

let root: Root;
beforeEach(async () => {
  stored.length = 0;
  cookieUser = "first@example.com";
  setUser("first@example.com");
  root = createRoot(document.createElement("div"));
  await act(async () => root.render(<Harness />));
});
afterEach(async () => {
  await act(async () => {
    clearDirtyRegistryForTests();
    root.unmount();
  });
  clearEditorSlotsForTests();
  setUser("");
});

it("keeps the text on screen, says whose it is, and saves it once that user is back", async () => {
  await act(async () => editor.edit("mine\n"));
  cookieUser = "second@example.com";
  expect(await saved()).toBe(false);
  expect(stored).toEqual([]);
  expect(editor.model).toMatchObject({
    content: "mine\n",
    dirty: true,
    phase: "dirty",
    message: t("err.signed_in_as_other", { user: "first@example.com" }),
  });
  cookieUser = "first@example.com";
  expect(await saved()).toBe(true);
  expect(stored).toEqual([{ as: "first@example.com", content: "mine\n" }]);
});
