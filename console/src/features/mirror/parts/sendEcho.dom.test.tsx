import { expect, it, vi } from "vitest";
import { CHAT_UNCONFIRMED_KEY } from "../../../core/api/client.ts";

it("restores the saved retry after reload while skipping a damaged echo", async () => {
  const store = await import("./sendEcho.ts");
  const key = store.sendEchoKey("session");
  const id = store.nextEchoId();
  const echo = {
    id,
    text: "Check this file",
    sinceIdx: 2,
    requireUserTurn: true,
    attachmentPaths: ["/test/pasted/session/paste-1.txt"],
    resend: { prompt: "Check this file", sending: true },
  };
  try {
    store.updateSendEchoes(key, () => [echo, { id: store.nextEchoId(), text: "Pending", sinceIdx: 2 }]);
    const saved = JSON.parse(sessionStorage.getItem(CHAT_UNCONFIRMED_KEY)!);
    expect(saved).toEqual([[key, [{ ...echo, resend: { prompt: echo.resend.prompt } }]]]);
    saved[0][1].unshift({ id: 99, text: "Damaged", sinceIdx: 2 });
    sessionStorage.setItem(CHAT_UNCONFIRMED_KEY, JSON.stringify(saved));

    vi.resetModules();
    const reloaded = await import("./sendEcho.ts");
    expect(reloaded.getSendEchoes(key)).toEqual([{ ...echo, resend: { prompt: echo.resend.prompt } }]);
    expect(reloaded.nextEchoId()).toBeGreaterThan(id);
    reloaded.updateSendEchoes(key, () => []);
    expect(sessionStorage.getItem(CHAT_UNCONFIRMED_KEY)).toBeNull();
  } finally {
    sessionStorage.removeItem(CHAT_UNCONFIRMED_KEY);
  }
});
