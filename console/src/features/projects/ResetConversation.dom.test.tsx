// The button asks the Agent first, then the member, offers a note, and says what came of it.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const toast = vi.fn();
const reset = vi.fn();
vi.mock("../../ui/toast.ts", async (orig) => ({ ...((await orig()) as object), toast: (...a: unknown[]) => toast(...a) }));
vi.mock("./api.ts", () => ({ resetConversation: (...a: unknown[]) => reset(...a) }));

const { ResetConversationButton } = await import("./ResetConversation.tsx");
const { useSessionsStore } = await import("../sessions/store.ts");
const { t } = await import("../../lib/i18n/index.ts");

let root: Root | null = null;
let host: HTMLDivElement | null = null;

beforeEach(() => {
  vi.resetAllMocks();
  vi.useFakeTimers();
  useSessionsStore.setState({ refresh: vi.fn() });
});
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = host = null;
  vi.useRealTimers();
});

const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');
const button = (name: string) => Array.from(document.querySelectorAll("button")).find((b) => b.textContent === name) ?? null;
const textbox = () => document.querySelector("textarea")!;

const answer = (over: object) => ({ session: "s", outcome: "ready", conversation: "c1", handoverNote: { state: "none" }, ...over });
const press = async (name: string) => {
  const el = button(name);
  if (!el) throw new Error(`no button ${name}`);
  await act(async () => el.click());
};
const open = async () => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() => root!.render(<ResetConversationButton session="s" />));
  await press(t("pjx.reset"));
};
// React follows the value through the element's own setter.
const type = (value: string) =>
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(textbox(), value);
    textbox().dispatchEvent(new Event("input", { bubbles: true }));
  });

describe("reset conversation", () => {
  it("says what waits, and resets without a note", async () => {
    reset.mockResolvedValueOnce(answer({ queued: 2 })).mockResolvedValueOnce(answer({ outcome: "done" }));
    await open();
    expect(dialog()!.textContent).toContain(t("pjx.reset_queued", { n: 2 }));
    await press(t("pjx.reset_without_note"));
    expect(reset.mock.calls).toEqual([["s", true], ["s", false, { conversation: "c1", note: undefined }]]);
    expect(toast).toHaveBeenCalledWith(t("pjx.reset_done"), { kind: "success" });
    expect(dialog()).toBeNull();
  });

  it("waits for the note while the session is busy, and sends the member's edit of it", async () => {
    reset
      .mockResolvedValueOnce(answer({}))
      .mockResolvedValueOnce(answer({ handoverNote: { state: "writing" } }))
      .mockResolvedValueOnce(answer({ outcome: "refused", reason: "busy", handoverNote: { state: "writing" } }))
      .mockResolvedValueOnce(answer({ handoverNote: { state: "ready", text: "the note", stale: true } }))
      .mockResolvedValueOnce(answer({ handoverNote: { state: "ready", text: "the note", stale: true } }))
      .mockResolvedValueOnce(answer({ outcome: "done" }));
    await open();
    await press(t("pjx.note_write"));
    expect(button(t("pjx.reset_without_note"))).toBeNull();
    await act(() => vi.advanceTimersByTimeAsync(2000));
    await act(() => vi.advanceTimersByTimeAsync(2000));
    expect(textbox().value).toBe("the note");
    expect(dialog()!.textContent).toContain(t("pjx.note_stale"));
    type("the note, edited");
    await press(t("pjx.reset_with_note"));
    expect(reset.mock.calls[1]).toEqual(["s", false, { write: true, conversation: "c1" }]);
    expect(reset.mock.calls[5]).toEqual(["s", false, { conversation: "c1", note: "the note, edited" }]);
  });

  it("offers the note written before, and asks for no second one by itself", async () => {
    reset.mockResolvedValue(answer({ handoverNote: { state: "ready", text: "kept" } }));
    await open();
    expect(textbox().value).toBe("kept");
    await act(() => vi.advanceTimersByTimeAsync(5000));
    await press(t("common.cancel"));
    expect(reset.mock.calls).toEqual([["s", true], ["s", true]]);
  });

  it("says why a request for a note was refused", async () => {
    reset
      .mockResolvedValueOnce(answer({}))
      .mockResolvedValue(answer({ outcome: "refused", reason: "changed", handoverNote: { state: "none" } }));
    await open();
    await press(t("pjx.note_write"));
    expect(toast).toHaveBeenCalledWith(t("pjx.reset_changed"), { kind: "error" });
  });

  it("says when the note shown goes out of date", async () => {
    reset
      .mockResolvedValueOnce(answer({ handoverNote: { state: "ready", text: "kept" } }))
      .mockResolvedValue(answer({ handoverNote: { state: "ready", text: "kept", stale: true } }));
    await open();
    await act(() => vi.advanceTimersByTimeAsync(5000));
    expect(dialog()!.textContent).toContain(t("pjx.note_stale"));
  });

  it("does not carry an edit to another conversation, and sends nothing when what was shown changed", async () => {
    reset
      .mockResolvedValueOnce(answer({ handoverNote: { state: "ready", text: "old" } }))
      .mockResolvedValue(answer({ conversation: "c2", handoverNote: { state: "ready", text: "new" } }));
    await open();
    type("old, edited");
    await press(t("pjx.reset_with_note"));
    expect(textbox().value).toBe("new");
    expect(reset.mock.calls).toEqual([["s", true], ["s", true]]);
  });

  it("says that no note came and offers the reset without one", async () => {
    reset.mockResolvedValue(answer({ handoverNote: { state: "failed", reason: "no_note" } }));
    await open();
    expect(dialog()!.textContent).toContain(t("pjx.note_none_written"));
    expect(button(t("pjx.reset_without_note"))!.disabled).toBe(false);
  });

  it.each([
    [{ outcome: "refused", reason: "draft" }, "pjx.reset_draft"],
    [{ outcome: "refused", reason: "outdated" }, "pjx.reset_outdated"],
    [{ outcome: "refused", reason: "something_new" }, "pjx.reset_not_ready"],
    [{ outcome: "unsupported" }, "pjx.reset_unsupported"],
    [{ outcome: "unconfirmed" }, "pjx.reset_unconfirmed"],
    [{ error: "unclear" }, "pjx.reset_unconfirmed"],
  ] as const)("says %j without a dialog", async (res, key) => {
    reset.mockResolvedValue(answer({ handoverNote: undefined, ...res }));
    await open();
    expect(dialog()).toBeNull();
    expect(toast).toHaveBeenCalledWith(t(key), { kind: "error" });
  });
});
