// A layout change that waits for the unsaved-editor confirmation is a plan made from one layout for
// one member. The confirmation and its dialog are the real ones: what changes while it is open, and
// what the dialog itself does to the focus when it closes, is the point.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { setTenant, setUser } from "../core/api/client.ts";
import { DirtyGuardHost } from "../features/editor/DirtyGuardHost.tsx";
import { clearDirtyRegistryForTests, currentDirtyGuardRequest, registerDirtyEditor } from "../features/editor/dirtyRegistry.ts";
import { t } from "../lib/i18n/index.ts";
import { LKEY_NEW } from "./migrate.ts";
import { allPanes, freshLayout, openActive } from "./ops.ts";
import { useLayoutStore } from "./store.ts";
import type { Layout, OpenTarget } from "./types.ts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const file = (filePath: string): OpenTarget => ({ content: { kind: "file", filePath } }) as OpenTarget;
const store = () => useLayoutStore.getState();
const files = (l: Layout = store().layout) =>
  allPanes(l).flatMap((p) => (p.content.kind === "file" ? [p.content.filePath] : []));
/** What a reload of this tab would read back for that member. */
const stored = (user: string, tenant: string) => {
  const raw = sessionStorage.getItem(LKEY_NEW(user, tenant, "split"));
  return raw ? files(JSON.parse(raw) as Layout) : null;
};
/** Lets the debounced write of the layout run. */
const written = () => act(async () => new Promise((r) => setTimeout(r, 300)));

let root: Root;
let host: HTMLDivElement;

const press = (key: "editor.guard.discard" | "editor.cancel") =>
  act(async () => {
    const label = t(key);
    const b = [...document.querySelectorAll<HTMLButtonElement>(".dirty-guard-modal button")].find((x) => x.textContent === label);
    expect(b).toBeDefined();
    b!.click();
  });

beforeEach(async () => {
  sessionStorage.clear();
  localStorage.clear();
  setTenant("acme");
  setUser("first");
  useLayoutStore.setState({ layout: freshLayout(), owner: null, hydrated: true });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await act(async () => root.render(<DirtyGuardHost />));
  // The pane on screen holds an unsaved editor.
  store().openTarget(file("unsaved.txt"));
  let dirty = true;
  const paneId = allPanes(store().layout).find((p) => p.content.kind === "file")!.id;
  registerDirtyEditor({ paneId, label: "unsaved.txt", isDirty: () => dirty, save: async () => true, discard: () => void (dirty = false) });
});
afterEach(async () => {
  await act(async () => {
    clearDirtyRegistryForTests();
    root.unmount();
  });
  host.remove();
  setUser("");
  setTenant("");
});

const ask = async (change: () => void) => {
  await act(async () => change());
  expect(currentDirtyGuardRequest()).not.toBeNull();
  expect(files()).toEqual(["unsaved.txt"]);
};

describe("a layout change that waits for the unsaved-editor confirmation", () => {
  it("is applied when nothing else changed", async () => {
    await ask(() => store().openTarget(file("wanted.txt")));
    await press("editor.guard.discard");
    expect(files()).toEqual(["wanted.txt"]);
    await written();
    expect(stored("first", "acme")).toEqual(["wanted.txt"]);
  });

  it("does not overwrite a layout that became another one meanwhile", async () => {
    await ask(() => store().openTarget(file("wanted.txt")));
    await act(async () => store().openTargetInNew(file("newer.txt")));
    const newer = store().layout;
    expect(files(newer)).toEqual(["unsaved.txt", "newer.txt"]);
    await press("editor.guard.discard");
    expect(store().layout).toBe(newer);
    await written();
    expect(stored("first", "acme")).toEqual(["unsaved.txt", "newer.txt"]);
  });

  for (const [who, change, user, tenant] of [
    ["user", () => setUser("second"), "second", "acme"],
    ["tenant", () => setTenant("other"), "first", "other"],
  ] as const) {
    it(`is not applied or stored under another ${who}, though the layout is the same`, async () => {
      await written(); // the opening of the unsaved file, under the first owner
      await ask(() => store().openTarget(file("wanted.txt")));
      const before = store().layout;
      change();
      await press("editor.guard.discard");
      expect(store().layout).toBe(before);
      await written();
      expect(stored(user, tenant)).toBeNull();
    });
  }

  it("answers false to an action whose user changed", async () => {
    let done: Promise<boolean>;
    await ask(() => void (done = store().commitAction(openActive(store().layout, file("wanted.txt")))));
    setUser("second");
    await press("editor.guard.discard");
    expect(await done!).toBe(false);
    expect(files()).toEqual(["unsaved.txt"]);
  });

  it("puts the browser entry back when a history restore was answered under another user", async () => {
    const before = store().layout;
    const older = openActive(before, file("older.txt"));
    history.replaceState({ __af: true, layout: older }, ""); // where Back has already moved to
    await ask(() => store().setFromHistory(older));
    setUser("second");
    await press("editor.guard.discard");
    expect(store().layout).toBe(before);
    expect(files((history.state as { layout: Layout }).layout)).toEqual(["unsaved.txt"]);
  });
});
