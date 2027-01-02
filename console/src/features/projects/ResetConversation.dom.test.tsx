// The button asks the Agent first, then the member, and says what came of it.
import { beforeEach, describe, expect, it, vi } from "vitest";

const askConfirm = vi.fn();
const toast = vi.fn();
const reset = vi.fn();
vi.mock("../../ui/confirmBridge.ts", () => ({ askConfirm: (o: unknown) => askConfirm(o), registerConfirm: () => {} }));
vi.mock("../../ui/toast.ts", async (orig) => ({ ...((await orig()) as object), toast: (...a: unknown[]) => toast(...a) }));
vi.mock("./api.ts", () => ({ resetConversation: (...a: unknown[]) => reset(...a) }));

const { resetFlow } = await import("./ResetConversation.tsx");
const { useSessionsStore } = await import("../sessions/store.ts");
const { t } = await import("../../lib/i18n/index.ts");

beforeEach(() => {
  vi.resetAllMocks();
  useSessionsStore.setState({ refresh: vi.fn() });
});

const answer = (over: object) => ({ session: "s", outcome: "ready", ...over });

describe("resetFlow", () => {
  it("asks, says what waits, and resets once confirmed", async () => {
    reset.mockResolvedValueOnce(answer({ queued: 2, conversation: "c1" })).mockResolvedValueOnce(answer({ outcome: "done" }));
    askConfirm.mockResolvedValue(true);
    await resetFlow("s");
    expect(askConfirm.mock.calls[0][0].body).toBe(`${t("pjx.reset_body")} ${t("pjx.reset_queued", { n: 2 })}`);
    expect(reset.mock.calls).toEqual([["s", true], ["s", false, "c1"]]);
    expect(toast).toHaveBeenCalledWith(t("pjx.reset_done"), { kind: "success" });
  });

  it("changes nothing when the member declines", async () => {
    reset.mockResolvedValue(answer({}));
    askConfirm.mockResolvedValue(false);
    await resetFlow("s");
    expect(reset.mock.calls).toEqual([["s", true]]);
  });

  it.each([
    [{ outcome: "refused", reason: "draft" }, "pjx.reset_draft"],
    [{ outcome: "refused", reason: "outdated" }, "pjx.reset_outdated"],
    [{ outcome: "refused", reason: "something_new" }, "pjx.reset_not_ready"],
    [{ outcome: "unsupported" }, "pjx.reset_unsupported"],
    [{ outcome: "unconfirmed" }, "pjx.reset_unconfirmed"],
    [{ error: "unclear" }, "pjx.reset_unconfirmed"],
  ] as const)("says %j without asking", async (res, key) => {
    reset.mockResolvedValue(answer(res));
    await resetFlow("s");
    expect(askConfirm).not.toHaveBeenCalled();
    expect(toast).toHaveBeenCalledWith(t(key), { kind: "error" });
  });
});
