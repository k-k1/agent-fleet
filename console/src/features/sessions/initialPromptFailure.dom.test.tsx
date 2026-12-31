// A first instruction the Agent gave up on must tell the member why, once, on the list update
// that carries the change; and nothing else may.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";

const toastMock = vi.fn();
vi.mock("../../ui/toast.ts", () => ({
  toast: (...a: unknown[]) => toastMock(...a),
  dismissToast: (...a: unknown[]) => dismissMock(...a),
}));

let scopeUser = "u";
let scopeTenant = "a";
vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  getUser: () => scopeUser,
  getTenant: () => scopeTenant,
}));
const dismissMock = vi.fn();

const { noteInitialPromptFailures, resetInitialPromptFailuresForTest } = await import("./initialPromptFailure.ts");
const { setLocale } = await import("../../lib/i18n/index.ts");
import type { Session } from "../../types/session.ts";

const s = (
  state: Session["initialPromptState"],
  reason?: string,
  name = "child-1",
  kind = "claude",
  detail?: string,
): Session =>
  ({ name, kind, alive: true, initialPromptState: state, initialPromptReason: reason, initialPromptDetail: detail }) as Session;

let root: Root | null = null;
let host: HTMLDivElement;

beforeEach(() => {
  toastMock.mockClear();
  dismissMock.mockClear();
  scopeUser = "u";
  scopeTenant = "a";
  resetInitialPromptFailuresForTest();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root?.unmount());
  host.remove();
});

describe("noteInitialPromptFailures", () => {
  it("names the refused session's agent and opens its card for a codex refusal, claude unchanged", async () => {
    const { useSettingsUI } = await import("../settings/store.ts");
    noteInitialPromptFailures([s("pending", undefined, "cx", "codex"), s("pending", undefined, "cl")]);
    noteInitialPromptFailures([s("failed", "auth_expired", "cx", "codex"), s("failed", "auth_expired", "cl")]);
    expect(toastMock).toHaveBeenCalledTimes(2);
    const [cx, cl] = toastMock.mock.calls.map((c) => c[0] as ReactNode);
    await act(async () => root!.render(<>{cx}</>));
    expect(host.textContent).toContain("Codex");
    expect(host.textContent).not.toContain("Claude");
    await act(async () => host.querySelector("button")!.click());
    expect(useSettingsUI.getState().settingsTarget).toBe("codex");
    await act(async () => root!.render(<>{cl}</>));
    expect(host.textContent).toContain("Claude");
  });

  it("says that an earlier attempt may have arrived, with or without a known reason", async () => {
    const { t } = await import("../../lib/i18n/index.ts");
    const repeated = (name: string, reason?: string) => ({ ...s("failed", reason, name), projectPrompt: { id: "pp_1", mayHaveArrived: true } }) as Session;
    noteInitialPromptFailures([]);
    noteInitialPromptFailures([repeated("one"), repeated("two", "auth_expired"), s("failed", undefined, "three")]);
    const said = [];
    for (const c of toastMock.mock.calls) {
      await act(async () => root!.render(<>{c[0] as ReactNode}</>));
      said.push(host.textContent!.includes(t("start.initial_prompt_maybe")));
    }
    expect(said).toEqual([true, true, false]);
  });

  it("revises the toast when a list says only that an earlier attempt may have arrived", () => {
    const row = (mayHaveArrived?: boolean) => ({ ...s("failed"), projectPrompt: { id: "pp_1", mayHaveArrived } }) as Session;
    noteInitialPromptFailures([s("pending")]);
    noteInitialPromptFailures([row()]);
    noteInitialPromptFailures([row(true)]);
    noteInitialPromptFailures([row(true)]);
    expect(toastMock).toHaveBeenCalledTimes(2);
    const keys = toastMock.mock.calls.map((c) => (c[1] as { key?: string }).key);
    expect(keys[0]).toBeTruthy();
    expect(keys[1]).toBe(keys[0]); // in place of the first
  });

  it("toasts the reason, sticky, when a pending prompt settles failed with auth_expired", async () => {
    noteInitialPromptFailures([s("pending")]);
    expect(toastMock).not.toHaveBeenCalled();
    noteInitialPromptFailures([s("failed", "auth_expired")]);
    expect(toastMock).toHaveBeenCalledTimes(1);
    const [node, opts] = toastMock.mock.calls[0] as [ReactNode, { duration?: number }];
    expect(opts.duration).toBe(0);
    await act(async () => root!.render(<>{node}</>));
    expect(host.textContent).toContain("child-1");
    expect(host.textContent).toContain("期限切れ");
    // The same failed list arriving again (the 4s poll) must not toast twice.
    noteInitialPromptFailures([s("failed", "auth_expired")]);
    expect(toastMock).toHaveBeenCalledTimes(1);
  });

  it("toasts a create whose FIRST list already says failed, with no pending in between", () => {
    noteInitialPromptFailures([{ name: "other", kind: "shell", alive: true } as Session]); // the opening snapshot
    noteInitialPromptFailures([{ name: "other", kind: "shell", alive: true } as Session, s("failed", "auth_expired")]);
    expect(toastMock).toHaveBeenCalledTimes(1);
  });

  it("toasts the first session of an empty workspace that arrives already failed", () => {
    noteInitialPromptFailures([]); // a successful empty list is the opening snapshot
    noteInitialPromptFailures([]);
    noteInitialPromptFailures([s("failed", "auth_expired")]);
    expect(toastMock).toHaveBeenCalledTimes(1);
  });

  it("does not read the sessions of a full list as new after a stray empty list", () => {
    noteInitialPromptFailures([s("failed", "auth_expired")]); // opening snapshot
    noteInitialPromptFailures([]);
    noteInitialPromptFailures([s("failed", "auth_expired")]);
    expect(toastMock).not.toHaveBeenCalled();
  });

  it("stays quiet for failures in the opening snapshot and for a delivery", () => {
    noteInitialPromptFailures([s("failed", "auth_expired"), s("failed", "no_pane", "np"), s("failed", undefined, "gen")]); // e.g. after a reload
    noteInitialPromptFailures([s("failed", "auth_expired"), s("failed", "no_pane", "np"), s("failed", undefined, "gen")]);
    expect(toastMock).not.toHaveBeenCalled();
    noteInitialPromptFailures([s("delivered", undefined, "c"), s("failed", "auth_expired")]);
    expect(toastMock).not.toHaveBeenCalled();
  });

  it("toasts a new no-pane failure once, sticky, with its own text and no internal words", async () => {
    noteInitialPromptFailures([s("pending", undefined, "np")]);
    noteInitialPromptFailures([s("failed", "no_pane", "np")]);
    noteInitialPromptFailures([s("failed", "no_pane", "np")]);
    expect(toastMock).toHaveBeenCalledTimes(1);
    const [node, opts] = toastMock.mock.calls[0] as [ReactNode, { duration?: number; key?: string }];
    expect(opts.duration).toBe(0);
    expect(opts.key).toContain("np");
    expect(String(node)).toContain("np");
    expect(String(node)).toContain("時間内に使える状態になりませんでした");
    expect(String(node)).not.toMatch(/pane|tmux|when_ready|ペイン/i);
  });

  it("toasts a Copilot sign-in failure with its own text", () => {
    noteInitialPromptFailures([s("pending", undefined, "cp")]);
    noteInitialPromptFailures([s("failed", "copilot_sign_in", "cp")]);
    expect(toastMock).toHaveBeenCalledTimes(1);
    const [node] = toastMock.mock.calls[0] as [ReactNode];
    expect(String(node)).toContain("cp");
    expect(String(node)).toContain("Copilot がサインインできていない");
  });

  it("does not ask to send again a first prompt left in the terminal's input box", () => {
    noteInitialPromptFailures([s("pending", undefined, "box")]);
    noteInitialPromptFailures([s("failed", "prompt_left_in_box", "box")]);
    expect(toastMock).toHaveBeenCalledTimes(1);
    const [node] = toastMock.mock.calls[0] as [ReactNode];
    expect(String(node)).toContain("入力欄に残っている可能性があります");
    expect(String(node)).not.toContain("もう一度指示を送ってください");
  });

  // A running session does not recover when the connection does, so submitting in the terminal
  // fails again: the remedy is to keep a copy of the text and restart the session.
  it.each([
    {
      locale: "ja",
      reason: ["モデル一覧を取得できない", "入力欄に残っている可能性があります"],
      remedy: ["コピーして控えて", "停止して再開", "会話を確認"],
      never: /送信するか|消してください|もう一度指示を送ってください/,
    },
    {
      locale: "en",
      reason: ["cannot load its models", "may still be in the terminal's input box"],
      remedy: ["copy any text there", "stop and resume the session", "Check the conversation"],
      never: /submit or clear/i,
    },
  ])("tells a failed model load to copy the left text and restart the session ($locale)", ({ locale, reason, remedy, never }) => {
    setLocale(locale);
    try {
      noteInitialPromptFailures([s("pending", undefined, "box")]);
      noteInitialPromptFailures([s("failed", "prompt_left_in_box", "box", "copilot", "model_load_failed")]);
      expect(toastMock).toHaveBeenCalledTimes(1);
      const text = String(toastMock.mock.calls[0][0]);
      for (const part of [...reason, ...remedy]) expect(text).toContain(part);
      expect(text).not.toMatch(never);
    } finally {
      setLocale("ja");
    }
  });

  it("keeps the reason's own line for a detail it does not know, inherited property names included", () => {
    // Names an object's inherited properties carry: a plain lookup would answer them.
    const details = ["from_the_future", "constructor", "__proto__", "toString"];
    noteInitialPromptFailures(details.map((_, i) => s("pending", undefined, `box${i}`)));
    noteInitialPromptFailures(details.map((d, i) => s("failed", "prompt_left_in_box", `box${i}`, "copilot", d)));
    expect(toastMock).toHaveBeenCalledTimes(details.length);
    for (const c of toastMock.mock.calls) {
      const text = String(c[0]);
      expect(text).toContain("入力欄に残っている可能性があります");
      expect(text).not.toContain("もう一度指示を送ってください");
      expect(text).not.toContain("モデル一覧を取得できない");
    }
  });

  it("keeps another reason's line when the detail is the model-load one", () => {
    noteInitialPromptFailures([s("pending", undefined, "cp")]);
    noteInitialPromptFailures([s("failed", "copilot_sign_in", "cp", "copilot", "model_load_failed")]);
    expect(toastMock).toHaveBeenCalledTimes(1);
    const text = String(toastMock.mock.calls[0][0]);
    expect(text).toContain("サインインできていない");
    expect(text).not.toContain("入力欄に残っている可能性があります");
  });

  it("does not take a reason's own table row for an inherited property name", () => {
    noteInitialPromptFailures([s("pending", undefined, "a")]);
    noteInitialPromptFailures([s("failed", "constructor", "a")]);
    expect(toastMock).toHaveBeenCalledTimes(1);
    expect(String(toastMock.mock.calls[0][0])).toContain("もう一度指示を送ってください");
  });

  it("toasts a failure with an unknown or missing reason with the generic text", () => {
    noteInitialPromptFailures([s("pending", undefined, "a"), s("pending", undefined, "b")]);
    noteInitialPromptFailures([s("failed", "from_the_future", "a"), s("failed", undefined, "b")]);
    expect(toastMock).toHaveBeenCalledTimes(2);
    for (const c of toastMock.mock.calls) {
      expect(String(c[0])).toContain("もう一度指示を送ってください");
      expect(String(c[0])).not.toContain("使える状態");
    }
  });

  it("toasts again when a resend fails again after leaving failed", () => {
    noteInitialPromptFailures([s("pending", undefined, "np")]);
    noteInitialPromptFailures([s("failed", "no_pane", "np")]);
    noteInitialPromptFailures([s("pending", undefined, "np")]);
    noteInitialPromptFailures([s("failed", "no_pane", "np")]);
    expect(toastMock).toHaveBeenCalledTimes(2);
  });

  it("withdraws a no-pane toast on a scope change", () => {
    noteInitialPromptFailures([s("pending", undefined, "np")]);
    noteInitialPromptFailures([s("failed", "no_pane", "np")]);
    const key = (toastMock.mock.calls[0][1] as { key: string }).key;
    scopeTenant = "b";
    noteInitialPromptFailures([s("failed", "no_pane", "np")]);
    expect(toastMock).toHaveBeenCalledTimes(1);
    expect(dismissMock).toHaveBeenCalledWith(key);
  });

  it("does not carry observations across a tenant switch, and withdraws the old sticky toast", () => {
    noteInitialPromptFailures([s("pending")]);
    noteInitialPromptFailures([s("failed", "auth_expired")]);
    expect(toastMock).toHaveBeenCalledTimes(1);
    const keyA = (toastMock.mock.calls[0][1] as { key: string }).key;
    scopeTenant = "b";
    // Workspace B already holds a same-named failed session: the opening snapshot, so old news.
    noteInitialPromptFailures([s("failed", "auth_expired")]);
    expect(toastMock).toHaveBeenCalledTimes(1);
    expect(dismissMock).toHaveBeenCalledWith(keyA);
  });

  it("keys two sessions of one scope apart, and the same name in two scopes apart", () => {
    noteInitialPromptFailures([s("pending"), s("pending", undefined, "child-2")]);
    noteInitialPromptFailures([s("failed", "auth_expired"), s("failed", "auth_expired", "child-2")]);
    const keys = toastMock.mock.calls.map((c) => (c[1] as { key: string }).key);
    expect(new Set(keys).size).toBe(2);
    scopeTenant = "b";
    noteInitialPromptFailures([s("pending")]);
    noteInitialPromptFailures([s("failed", "auth_expired")]);
    const keyB = (toastMock.mock.calls[2][1] as { key: string }).key;
    expect(keys).not.toContain(keyB);
  });
});
