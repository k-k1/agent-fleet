import "fake-indexeddb/auto";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Session } from "../../types/session.ts";

const apiJSONStatus = vi.fn();
const pasteImage = vi.fn();
vi.mock("../../core/api/client.ts", async (orig) => ({
  ...((await orig()) as object),
  apiJSONStatus: (...a: unknown[]) => apiJSONStatus(...a),
  pasteImage: (...a: unknown[]) => pasteImage(...a),
}));
const { FirstPromptBand } = await import("./FirstPromptBand.tsx");
const { setFirstPromptFiles, useFirstPrompts } = await import("./firstPrompt.ts");
const { settleAttachDraft } = await import("../../lib/attachDraft.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { t } = await import("../../lib/i18n/index.ts");

let root: Root;
let host: HTMLDivElement;
const base = { name: "s1", kind: "codex", driver: "managed", alive: true, projectId: "prj_1", state: "idle" };
const show = (over: object) =>
  act(async () =>
    root.render(
      <ToastProvider>
        <ConfirmProvider>
          <FirstPromptBand session={{ ...base, ...over } as unknown as Session} />
        </ConfirmProvider>
      </ToastProvider>,
    ),
  );
const band = () => document.querySelector(".pjx-band");
const press = (label: string) => act(async () => [...document.querySelectorAll("button")].filter((b) => b.textContent === label).at(-1)!.click());
const sent = () => apiJSONStatus.mock.calls.map((c) => c[2]);

beforeEach(() => {
  apiJSONStatus.mockReset().mockResolvedValue({ status: 200, res: { session: "s1", state: "unknown" } });
  pasteImage.mockReset().mockResolvedValue({ status: 200, path: "/up/a.png" });
  useSessionsStore.setState({ refresh: async () => true } as never);
  useFirstPrompts.setState({ sending: {} });
  setFirstPromptFiles("pp_1", []);
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});

describe("the first task of a session started from a project", () => {
  it("is offered only while it has not arrived", async () => {
    await show({});
    expect(band()).toBeNull();
    await show({ projectPrompt: { id: "pp_1" }, initialPromptState: "pending" });
    expect(band()).toBeNull();
    await show({ projectPrompt: { id: "pp_1" }, initialPromptState: "unknown", state: "working" });
    expect(band()).toBeNull();
    await show({ projectPrompt: { id: "pp_1" }, initialPromptState: "failed" });
    expect(band()!.textContent).toContain(t("pjx.first_failed"));
  });

  it("is sent with the files kept from the launch", async () => {
    setFirstPromptFiles("pp_1", [{ file: new File(["x"], "a.png"), path: "" }]);
    await show({ projectPrompt: { id: "pp_1", waiting: true } });
    expect(band()!.textContent).toContain("a.png");
    await press(t("pjx.first_send"));
    expect(sent()).toEqual([{ session: "s1", prompt: "pp_1", files: ["/up/a.png"] }]);
  });

  it("is not sent without a file that could not be uploaded", async () => {
    pasteImage.mockRejectedValue(new Error("down"));
    setFirstPromptFiles("pp_1", [{ file: new File(["x"], "a.png"), path: "" }]);
    await show({ projectPrompt: { id: "pp_1", waiting: true } });
    await press(t("pjx.first_send"));
    expect(sent()).toEqual([]);
    expect(band()!.textContent).toContain("a.png");
    // Offered again once the files are kept.
    await act(async () => vi.waitFor(() => expect(useFirstPrompts.getState().sending.pp_1).toBe(false)));
  });

  it("asks before a second copy when the first may have arrived", async () => {
    await show({ projectPrompt: { id: "pp_1" }, initialPromptState: "unknown" });
    await press(t("pjx.first_again"));
    expect(sent()).toEqual([]);
    expect(document.body.textContent).toContain(t("pjx.first_again_body"));
    await press(t("pjx.first_again")); // the dialog's
    expect(sent()).toEqual([{ session: "s1", prompt: "pp_1", again: true, mayDuplicate: true }]);
  });

  it("does not claim consent to a second copy when the first is shown as failed", async () => {
    await show({ projectPrompt: { id: "pp_1" }, initialPromptState: "failed" });
    await press(t("pjx.first_again"));
    expect(sent()).toEqual([{ session: "s1", prompt: "pp_1", again: true, mayDuplicate: false }]);
  });

  it("has the files of the launch again after a reload, a pasted one and an uploaded one", async () => {
    setFirstPromptFiles("pp_1", [
      { file: new File(["pixels"], "shot.png", { type: "image/png" }), path: "" },
      { file: new File(["x"], "notes.txt", { type: "text/plain" }), path: "/up/notes.txt" },
    ]);
    await settleAttachDraft("af.project-prompt.pp_1");
    useFirstPrompts.setState({ files: {} }); // a new page
    await show({ projectPrompt: { id: "pp_1", waiting: true } });
    await act(async () => vi.waitFor(() => expect(band()!.textContent).toContain("shot.png, notes.txt")));
    await press(t("pjx.first_send"));
    expect(await (pasteImage.mock.calls[0][1] as File).text()).toBe("pixels");
    expect(pasteImage).toHaveBeenCalledOnce();
    expect(sent()).toEqual([{ session: "s1", prompt: "pp_1", files: ["/up/a.png", "/up/notes.txt"] }]);

    // Sent, so nothing is kept.
    await settleAttachDraft("af.project-prompt.pp_1");
    useFirstPrompts.setState({ files: {} });
    await show({ projectPrompt: { id: "pp_1", waiting: true }, title: "again" });
    await act(async () => vi.waitFor(() => expect(useFirstPrompts.getState().files.pp_1).toEqual([])));
  });

  it("asks before it sends without the files of the launch", async () => {
    await show({ projectPrompt: { id: "pp_1", waiting: true } });
    await press(t("pjx.first_send"));
    expect(sent()).toEqual([]);
    expect(document.body.textContent).toContain(t("pjx.first_nofiles_body"));
    await press(t("pjx.first_nofiles"));
    expect(sent()).toEqual([{ session: "s1", prompt: "pp_1", files: [] }]);
  });
});
