// The user changes inside one tenant while an unsaved-editor confirmation is open. The confirmation
// and its dialog are the real ones: a second confirmation is refused while the first is open, which
// is what used to drop the reload for good.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { setTenant, setUser } from "../core/api/client.ts";
import { useTenantStore } from "../core/store/tenant.ts";
import { DirtyGuardHost } from "../features/editor/DirtyGuardHost.tsx";
import { clearDirtyRegistryForTests, currentDirtyGuardRequest, registerDirtyEditor } from "../features/editor/dirtyRegistry.ts";
import { LKEY_NEW } from "../layout/migrate.ts";
import { allPanes, freshLayout, openActive } from "../layout/ops.ts";
import { useLayoutStore } from "../layout/store.ts";
import type { Layout, OpenTarget } from "../layout/types.ts";
import { t } from "../lib/i18n/index.ts";
import { reloadLayoutForIdentity } from "./identityLayoutReload.ts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const file = (filePath: string): OpenTarget => ({ content: { kind: "file", filePath } }) as OpenTarget;
const store = () => useLayoutStore.getState();
const files = (l: Layout = store().layout) =>
  allPanes(l).flatMap((p) => (p.content.kind === "file" ? [p.content.filePath] : []));
const stored = (user: string) => files(JSON.parse(sessionStorage.getItem(LKEY_NEW(user, "acme", "split"))!) as Layout);
/** Past the debounced write of the layout, and the wait for the open confirmation. */
const settled = () => act(async () => new Promise((r) => setTimeout(r, 300)));
const press = async (key: "editor.guard.discard" | "editor.cancel") => {
  await act(async () => {
    const b = [...document.querySelectorAll<HTMLButtonElement>(".dirty-guard-modal button")].find((x) => x.textContent === t(key));
    expect(b).toBeDefined();
    b!.click();
  });
  await settled();
};

let loads: string[];
/** What a whoami answering with another account does, and then App's effect. */
const becomes = (user: string) =>
  act(async () => {
    setUser(user);
    useTenantStore.setState((s) => ({ identityRev: s.identityRev + 1 }));
    reloadLayoutForIdentity(() => {
      loads.push(user);
      store().loadMode("acme", "split");
    });
  });

let root: Root;
let host: HTMLDivElement;

beforeEach(async () => {
  sessionStorage.clear();
  localStorage.clear();
  loads = [];
  setTenant("acme");
  useTenantStore.setState({ tenant: "acme" });
  for (const user of ["second", "third"])
    sessionStorage.setItem(LKEY_NEW(user, "acme", "split"), JSON.stringify(openActive(freshLayout(), file(`${user}.txt`))));
  setUser("first");
  store().loadMode("acme", "split");
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await act(async () => root.render(<DirtyGuardHost />));
  store().openTarget(file("unsaved.txt"));
  await settled();
});
afterEach(async () => {
  await act(async () => {
    clearDirtyRegistryForTests();
    root.unmount();
  });
  host.remove();
  setUser("");
  setTenant("");
  useTenantStore.setState({ tenant: "" });
});

/** The pane on screen holds an unsaved editor. */
const edit = () => {
  let dirty = true;
  const paneId = allPanes(store().layout).find((p) => p.content.kind === "file")!.id;
  registerDirtyEditor({ paneId, label: "unsaved.txt", isDirty: () => dirty, save: async () => true, discard: () => void (dirty = false) });
};
const openConfirmation = async () => {
  await act(async () => store().openTarget(file("wanted.txt")));
  expect(currentDirtyGuardRequest()).not.toBeNull();
};

describe("the layout of a user who took over", () => {
  it("is loaded at once when nothing is unsaved", async () => {
    await becomes("second");
    expect(files()).toEqual(["second.txt"]);
  });

  it("is loaded once the open confirmation is answered", async () => {
    edit();
    await openConfirmation();
    await becomes("second");
    await settled();
    expect(files()).toEqual(["unsaved.txt"]);
    expect(stored("second")).toEqual(["second.txt"]);

    await press("editor.guard.discard");
    expect(currentDirtyGuardRequest()).toBeNull();
    expect(files()).toEqual(["second.txt"]);
    expect(stored("second")).toEqual(["second.txt"]);
    expect(stored("first")).toEqual(["unsaved.txt"]);
  });

  it("is asked for again when the open confirmation is cancelled", async () => {
    edit();
    await openConfirmation();
    const first = currentDirtyGuardRequest()!.id;
    await becomes("second");
    await press("editor.cancel");
    expect(currentDirtyGuardRequest()).not.toBeNull();
    expect(currentDirtyGuardRequest()!.id).not.toBe(first);
    await press("editor.guard.discard");
    expect(files()).toEqual(["second.txt"]);
  });

  it("stays as stored when the reload itself is cancelled", async () => {
    edit();
    await becomes("second");
    await press("editor.cancel");
    expect(currentDirtyGuardRequest()).toBeNull();
    expect(files()).toEqual(["unsaved.txt"]);
    await act(async () => store().openTargetInNew(file("more.txt")));
    await settled();
    expect(files()).toEqual(["unsaved.txt", "more.txt"]);
    expect(stored("second")).toEqual(["second.txt"]);
    expect(stored("first")).toEqual(["unsaved.txt"]);
  });

  it("is only the last one's when the user changes twice", async () => {
    edit();
    await openConfirmation();
    await becomes("second");
    await becomes("third");
    await press("editor.guard.discard");
    expect(loads).toEqual(["third"]);
    expect(files()).toEqual(["third.txt"]);
    expect(stored("second")).toEqual(["second.txt"]);
  });

  it("is asked for once, not once per change of user", async () => {
    edit();
    await openConfirmation();
    await becomes("second");
    await becomes("third");
    await press("editor.cancel");
    await press("editor.cancel");
    expect(currentDirtyGuardRequest()).toBeNull();
    expect(files()).toEqual(["unsaved.txt"]);
  });

  it("is only the last one's when the user changes during the reload's own confirmation", async () => {
    edit();
    await becomes("second");
    expect(currentDirtyGuardRequest()).not.toBeNull();
    await becomes("third");
    await press("editor.guard.discard");
    expect(loads).toEqual(["third"]);
    expect(files()).toEqual(["third.txt"]);
  });

  it("is left to the tenant's own load when the tenant changes while it waits", async () => {
    edit();
    await openConfirmation();
    await becomes("second");
    setTenant("other");
    useTenantStore.setState({ tenant: "other" });
    await press("editor.guard.discard");
    expect(loads).toEqual([]);
  });
});
