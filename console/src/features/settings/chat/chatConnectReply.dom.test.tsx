// Connecting Slack / Discord reports a sent test notification only for a reply that carries the
// saved connection. api() hands a JSON null body on as is, and turns an empty 2xx body into {}:
// neither says anything was saved, so connect stays available and the status is read again.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ConfirmProvider } from "../../../ui/ConfirmProvider.tsx";

const putSlackConn = vi.fn();
const putDiscordConn = vi.fn();
const toast = vi.fn();
vi.mock("./chatApi.ts", () => ({
  inspectSlack: () => Promise.resolve({ botName: "bot", teamName: "team" }),
  listSlackChannels: () => Promise.resolve({ channels: [{ id: "C-general", name: "general" }] }),
  putSlackConn: (...a: unknown[]) => putSlackConn(...a),
  inspectDiscord: () => Promise.resolve({ botName: "bot", inviteUrl: "https://example.invalid/invite" }),
  listDiscordGuilds: () => Promise.resolve({ guilds: [{ name: "g", channels: [{ id: "C-general", name: "general" }] }] }),
  putDiscordConn: (...a: unknown[]) => putDiscordConn(...a),
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));

const { SlackCard } = await import("./SlackCard.tsx");
const { DiscordCard } = await import("./DiscordCard.tsx");
const { t } = await import("../../../lib/i18n/index.ts");

const g = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
g.IS_REACT_ACT_ENVIRONMENT = true;

let root: Root | null = null;
let host: HTMLDivElement | null = null;
const reload = vi.fn();

const cases = [
  { name: "SlackCard", Card: SlackCard, put: putSlackConn, sent: "ops.sl_test_sent" as const },
  { name: "DiscordCard", Card: DiscordCard, put: putDiscordConn, sent: "ops.dc_test_sent" as const },
];

const button = (text: string) => Array.from(host!.querySelectorAll("button")).find((b) => b.textContent?.trim() === text);
const click = async (b: HTMLButtonElement) => {
  await act(async () => b.click());
  await act(async () => {
    await Promise.resolve();
  });
};

// The connected card asks for confirmation on disconnect, hence the provider.
const render = (Card: typeof SlackCard, st: Parameters<typeof SlackCard>[0]["st"]) =>
  act(async () =>
    root!.render(
      <ConfirmProvider>
        <Card st={st} reload={reload} />
      </ConfirmProvider>,
    ),
  );

/** Verifies a token, so that the channel picker (one channel, preselected) and connect show. */
async function verify(Card: typeof SlackCard) {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await render(Card, undefined);
  const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  for (const input of Array.from(host.querySelectorAll<HTMLInputElement>('input[type="password"]'))) {
    await act(async () => {
      setValue.call(input, "token");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
  }
  const verifyButton = Array.from(host.querySelectorAll("button")).find((b) => !b.disabled && !b.className.includes("linklike"))!;
  await click(verifyButton);
}

beforeEach(() => {
  putSlackConn.mockReset();
  putDiscordConn.mockReset();
  toast.mockReset();
  reload.mockReset();
});
afterEach(async () => {
  if (root) await act(async () => root!.unmount());
  host?.remove();
  root = host = null;
});

describe.each(cases)("$name connect", ({ Card, put, sent }) => {
  it.each([null, {}])("claims nothing and keeps connect available when the reply is %j", async (reply) => {
    put.mockResolvedValue(reply);
    await verify(Card);
    await click(button(t("conn.connect"))!);
    expect(toast.mock.calls).toEqual([[t("conn.connect_unconfirmed"), { kind: "error" }]]);
    expect(button(t("conn.connect"))?.disabled).toBe(false);
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("drops the verified token once a re-read shows the connection, so a disconnect asks for it again", async () => {
    put.mockResolvedValue(null);
    await verify(Card);
    await click(button(t("conn.connect"))!);
    await render(Card, { connected: true, mode: "channel" } as never);
    expect(button(t("conn.connect"))).toBeUndefined();
    await render(Card, { connected: false } as never);
    expect(button(t("conn.connect"))).toBeUndefined();
    expect(host!.querySelector('input[type="password"]')).not.toBeNull();
  });

  it("reports the test notification for a saved connection", async () => {
    put.mockResolvedValue({ connected: true, mode: "channel", test: "sent" });
    await verify(Card);
    await click(button(t("conn.connect"))!);
    expect(toast.mock.calls).toEqual([[t(sent), { kind: "success" }]]);
    expect(button(t("conn.connect"))).toBeUndefined();
  });
});
