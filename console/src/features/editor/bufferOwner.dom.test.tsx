// An unsaved buffer that stays on screen while the signed-in user changes: it is saved only as the
// user it was typed as. The client, the registry and the confirmation dialog are the real ones.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setTenant, setUser } from "../../core/api/client.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { t } from "../../lib/i18n/index.ts";
import type { PutFileResult } from "./api.ts";
import { revisionOf } from "./buffer.ts";
import { DirtyGuardHost } from "./DirtyGuardHost.tsx";
import { clearDirtyRegistryForTests, confirmDirtyNavigation, currentDirtyGuardRequest, registerDirtyEditor } from "./dirtyRegistry.ts";
import { bufferRefusal, clearEditorSlotsForTests, useFileEditor, type FileEditorIO } from "./useFileEditor.ts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const path = "repos/a.txt";
const initial = { path, content: "base\n", revision: revisionOf("base\n") };
const save = vi.fn<FileEditorIO["save"]>();
const load = vi.fn<FileEditorIO["load"]>();
const io: FileEditorIO = { load, save };

let editor: ReturnType<typeof useFileEditor>;
function Harness() {
  editor = useFileEditor("p1", initial, io);
  return null;
}
/** What a whoami answering with another account does. */
const becomes = (user: string) =>
  act(async () => {
    setUser(user);
    useTenantStore.setState((s) => ({ identityRev: s.identityRev + 1 }));
  });
const moves = (tenant: string) =>
  act(async () => {
    setTenant(tenant);
    useTenantStore.setState({ tenant });
  });
const type = (text: string) => act(async () => editor.edit(text));
const saved = async () => {
  let ok = false;
  await act(async () => void (ok = await editor.save()));
  return ok;
};
const click = (key: "editor.guard.save" | "editor.guard.discard") =>
  act(async () => [...document.querySelectorAll<HTMLButtonElement>(".dirty-guard-modal button")].find((b) => b.textContent === t(key))!.click());
const alerts = () => [...document.querySelectorAll(".dirty-guard-modal [role=alert]")].map((p) => p.textContent);
const othersText = t("editor.other_user", { user: "first" });

let root: Root;
let host: HTMLDivElement;
beforeEach(async () => {
  save.mockReset();
  load.mockReset();
  save.mockImplementation(async (p, content): Promise<PutFileResult> => ({ ok: true, path: p, size: content.length, revision: revisionOf(content) }));
  setUser("first");
  setTenant("acme");
  useTenantStore.setState({ tenant: "acme" });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await act(async () => root.render(<><Harness /><DirtyGuardHost /></>));
});
afterEach(async () => {
  await act(async () => {
    clearDirtyRegistryForTests();
    root.unmount();
  });
  clearEditorSlotsForTests();
  host.remove();
  setUser("");
  setTenant("");
  useTenantStore.setState({ tenant: "" });
});

describe("the unsaved text of a user who was replaced", () => {
  it("is not sent, and says whose it is", async () => {
    await type("mine\n");
    await becomes("second");
    expect(await saved()).toBe(false);
    expect(save).not.toHaveBeenCalled();
    expect(editor.model).toMatchObject({ content: "mine\n", dirty: true, phase: "dirty", message: othersText });
  });

  it("stays the first user's when the next one types into it", async () => {
    await type("mine\n");
    await becomes("second");
    await type("mine\nand more\n");
    expect(await saved()).toBe(false);
    expect(save).not.toHaveBeenCalled();
  });

  it("is saved once its user is back", async () => {
    await type("mine\n");
    await becomes("second");
    expect(await saved()).toBe(false);
    await becomes("first");
    expect(await saved()).toBe(true);
    expect(save).toHaveBeenCalledTimes(1);
  });

  it("is refused by the confirmation's Save, which says why, and can be discarded there", async () => {
    await type("mine\n");
    await becomes("second");
    let answer!: Promise<boolean>;
    await act(async () => void (answer = confirmDirtyNavigation("layout")));
    await click("editor.guard.save");
    expect(save).not.toHaveBeenCalled();
    expect(alerts()).toEqual([othersText]);
    await click("editor.guard.discard");
    expect(await answer).toBe(true);
    expect(currentDirtyGuardRequest()).toBeNull();
    expect(editor.model).toMatchObject({ content: "base\n", dirty: false });
  });

  it("does not hide the general reason of another buffer", async () => {
    await type("mine\n");
    registerDirtyEditor({ paneId: "p2", label: "b.txt", isDirty: () => true, save: async () => false, discard: () => false });
    await becomes("second");
    await act(async () => void confirmDirtyNavigation("layout"));
    await click("editor.guard.save");
    expect(alerts()).toEqual([othersText, t("editor.guard.save_failed")]);
  });

  it("is not sent by the resave of a save whose answer was lost", async () => {
    save.mockRejectedValueOnce(new Error("lost"));
    load.mockResolvedValue({ ...initial, size: 5, binary: false, truncated: false, editable: true, editabilityReason: null });
    await type("mine\n");
    expect(await saved()).toBe(false);
    expect(editor.model).toMatchObject({ phase: "save_state_unknown", unknownObservation: { kind: "old_base_live" } });
    await becomes("second");
    let ok = true;
    await act(async () => void (ok = await editor.resaveUnknown()));
    expect(ok).toBe(false);
    expect(save).toHaveBeenCalledTimes(1);
    expect(editor.model).toMatchObject({ content: "mine\n", dirty: true, message: othersText });
  });

  it("does not answer a failed discard with the reason a save was refused", async () => {
    save.mockRejectedValueOnce(new Error("lost"));
    load.mockRejectedValue(new Error("down"));
    await type("mine\n");
    await saved();
    await becomes("second");
    await act(async () => void confirmDirtyNavigation("layout"));
    await click("editor.guard.discard");
    expect(alerts()).toEqual([t("editor.guard.save_failed")]);
  });

  it("leaves the next user's own edit alone once it is discarded", async () => {
    await type("mine\n");
    await becomes("second");
    await act(async () => void (await editor.discard()));
    await type("theirs\n");
    expect(bufferRefusal("p1", path)).toBe("");
    expect(await saved()).toBe(true);
    expect(save.mock.calls[0][1]).toBe("theirs\n");
  });
});

describe("the unsaved text of another workspace", () => {
  it("is not sent to the one switched to", async () => {
    await type("mine\n");
    await moves("other");
    expect(await saved()).toBe(false);
    expect(save).not.toHaveBeenCalled();
    expect(editor.model?.message).toBe(t("editor.other_tenant", { tenant: "acme" }));
  });
});

describe("text typed before the user was known", () => {
  beforeEach(async () => {
    await becomes("");
    await moves("");
    await type("early\n");
  });

  it("is saved as the first user named", async () => {
    await becomes("first");
    await moves("acme");
    expect(await saved()).toBe(true);
  });

  it("is not saved as a later one", async () => {
    await becomes("first");
    await becomes("second");
    expect(await saved()).toBe(false);
    expect(save).not.toHaveBeenCalled();
  });
});
