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
const { checkKept, sendFirstPrompt, setFirstPromptFiles, useFirstPrompts } = await import("./firstPrompt.ts");
const { readAttachDraft, settleAttachDraft, writeAttachDraft } = await import("../../lib/attachDraft.ts");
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
  useSessionsStore.setState({ refresh: async () => true, sessions: [] } as never);
  useFirstPrompts.setState({ sending: {}, unkept: {} });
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

  it("names the coordinator that took the role meanwhile, and replaces it only when told to", async () => {
    const other = { name: "s2", title: "Second", kind: "claude", projectId: "prj_1", coordinator: true };
    useSessionsStore.setState({ sessions: [other] } as never);
    const mine = { projectPrompt: { id: "pp_1", replaces: "s0" }, initialPromptState: "failed" };
    await show(mine);
    expect(band()!.textContent).toContain(t("pjx.first_other", { name: "Second" }));
    await press(t("pjx.first_replace"));
    expect(sent()).toEqual([]);
    await press(t("pjx.first_replace")); // in the question
    expect(sent()).toEqual([{ session: "s1", prompt: "pp_1", again: true, mayDuplicate: false, replaces: "s2" }]);
    // The one of the launch, one of another project, and a prompt that takes no role ask nothing.
    for (const [row, prompt] of [[{ ...other, name: "s0" }, mine.projectPrompt], [{ ...other, projectId: "prj_2" }, mine.projectPrompt], [other, { id: "pp_1" }]]) {
      useSessionsStore.setState({ sessions: [row] } as never);
      await show({ ...mine, projectPrompt: prompt });
      expect(band()!.textContent).toContain(t("pjx.first_again"));
      expect(band()!.textContent).not.toContain(t("pjx.first_replace"));
    }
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

  it("asks also when a later delivery was refused", async () => {
    await show({ projectPrompt: { id: "pp_1", mayHaveArrived: true }, initialPromptState: "failed" });
    expect(band()!.textContent).toContain(t("pjx.first_unknown"));
    await press(t("pjx.first_again"));
    expect(sent()).toEqual([]);
    await press(t("pjx.first_again"));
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

  describe("when the first send fails", () => {
    const key = "af.project-prompt.pp_1";
    const png = (text: string) => new File([text], "image.png", { type: "image/png" });
    const send = (file: File, current = () => true) => sendFirstPrompt("s1", "pp_1", [{ file, path: "" }], { toast: vi.fn() as never, current });
    const shown = async () => {
      await show({ projectPrompt: { id: "pp_1", waiting: true } });
      return band()!.textContent!.includes(t("pjx.first_not_kept"));
    };

    it("ends only once the files are kept", async () => {
      apiJSONStatus.mockResolvedValue({ status: 409, res: { error: { code: "project_prompt_busy", message: "" } } });
      let land!: (b: ArrayBuffer) => void;
      const file = Object.assign(png("x"), { arrayBuffer: () => new Promise<ArrayBuffer>((r) => (land = r)) });
      let ended = false;
      const done = send(file).then((ok) => ((ended = true), ok));
      await vi.waitFor(() => expect(apiJSONStatus).toHaveBeenCalled());
      await new Promise((r) => setTimeout(r, 20));
      expect(ended).toBe(false);
      land(new Uint8Array([1]).buffer);
      expect(await done).toBe(false);
      expect((await readAttachDraft(key)).map((r) => r.path)).toEqual(["/up/a.png"]);
      expect(await shown()).toBe(false);
    });

    it("says in the session that only this page has them, also after a change of workspace", async () => {
      const file = Object.assign(png("x"), { arrayBuffer: () => Promise.reject(new Error("gone")) });
      expect(await send(file, () => false)).toBe(false);
      expect(await shown()).toBe(true);
      await press(t("pjx.first_clear"));
      expect(band()!.textContent).not.toContain(t("pjx.first_not_kept"));
    });

    it("says so when another tab has put its own file there", async () => {
      const other = async (item: { path: string; file: File }) => {
        await settleAttachDraft(key);
        await writeAttachDraft(key, [{ name: "image.png", type: "image/png", image: true, ...item }]);
      };
      // Uploaded, and replaced while the delivery is out.
      pasteImage.mockReset().mockResolvedValue({ status: 200, path: "/up/a.png" });
      apiJSONStatus.mockImplementation(async () => {
        await other({ path: "/up/b.png", file: png("a") });
        return { status: 409, res: { error: { code: "project_prompt_busy", message: "" } } };
      });
      expect(await send(png("a"))).toBe(false);
      expect(await shown()).toBe(true);
    });

    it("keeps the warning when an older check ends after it", async () => {
      let reads = 0;
      let release!: () => void;
      const a = () => new TextEncoder().encode("a").buffer as ArrayBuffer;
      // Read by the store, then by the check of that write, which is held, then by the last check.
      const file = Object.assign(png("a"), {
        arrayBuffer: () => (++reads === 2 ? new Promise<ArrayBuffer>((r) => (release = () => r(a()))) : Promise.resolve(a())),
      });
      setFirstPromptFiles("pp_1", [{ file, path: "" }]);
      await vi.waitFor(() => expect(reads).toBe(2));
      await writeAttachDraft(key, [{ name: "image.png", type: "image/png", image: true, path: "", file: png("b") }]);
      // As at the end of a send.
      await checkKept("pp_1");
      expect(await shown()).toBe(true);
      await act(async () => {
        release();
        await new Promise((r) => setTimeout(r, 20));
      });
      expect(band()!.textContent).toContain(t("pjx.first_not_kept"));
    });

    it("tells two pasted pictures of one name and size apart", async () => {
      // The file of this page is read differently than what was stored: as after another tab's write.
      const reads = ["b", "a"];
      const file = Object.assign(png("a"), { arrayBuffer: async () => new TextEncoder().encode(reads.shift() ?? "a").buffer });
      pasteImage.mockRejectedValue(new Error("down"));
      expect(await send(file)).toBe(false);
      expect(await shown()).toBe(true);
    });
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
