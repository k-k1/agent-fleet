// Connecting Slack / Discord reports a sent test notification only for a reply that carries the
// saved connection. api() hands a JSON null body on as is, and turns an empty 2xx body into {}:
// neither says anything was saved, so connect stays available and the status is read again.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ConfirmProvider } from "../../../ui/ConfirmProvider.tsx";
import { answerConfirm } from "../../../test/confirmDialog.ts";

const putSlackConn = vi.fn();
const getConnections = vi.fn();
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
vi.mock("../connect/connectApi.ts", () => ({ getConnections: () => getConnections() }));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));

const { SlackCard } = await import("./SlackCard.tsx");
const { DiscordCard } = await import("./DiscordCard.tsx");
const { t } = await import("../../../lib/i18n/index.ts");
const { useConnections, resetConnectionsCache } = await import("../parts/useConnections.ts");

const g = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
g.IS_REACT_ACT_ENVIRONMENT = true;

let root: Root | null = null;
let host: HTMLDivElement | null = null;
const reload = vi.fn();

const cases = [
  { name: "SlackCard", kind: "slack" as const, Card: SlackCard, put: putSlackConn, sent: "ops.sl_test_sent" as const },
  { name: "DiscordCard", kind: "discord" as const, Card: DiscordCard, put: putDiscordConn, sent: "ops.dc_test_sent" as const },
];

const button = (text: string) => Array.from(host!.querySelectorAll("button")).find((b) => b.textContent?.trim() === text);
const click = async (b: HTMLButtonElement) => {
  await act(async () => b.click());
  await act(async () => {
    await Promise.resolve();
  });
};

// The shared reload as another card on the tab would start it.
let sharedReload: () => void;

/** The card fed from the shared snapshot, as ChatTab does. */
function Tab({ kind, Card }: { kind: "slack" | "discord"; Card: typeof SlackCard }) {
  const { conns, reload: read } = useConnections();
  sharedReload = read;
  return (
    <Card
      st={conns?.[kind]}
      reload={() => {
        reload();
        read();
      }}
    />
  );
}

/** Verifies a token, so that the channel picker (one channel, preselected) and connect show. */
async function verify(Card: typeof SlackCard, kind: "slack" | "discord") {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  // The connected card asks for confirmation on disconnect, hence the provider.
  await act(async () =>
    root!.render(
      <ConfirmProvider>
        <Tab kind={kind} Card={Card} />
      </ConfirmProvider>,
    ),
  );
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
  getConnections.mockReset();
  getConnections.mockResolvedValue({});
  resetConnectionsCache();
  // Disconnect sends its DELETE through fetch.
  vi.stubGlobal("fetch", () => Promise.resolve(new Response("{}")));
  toast.mockReset();
  reload.mockReset();
});
afterEach(async () => {
  if (root) await act(async () => root!.unmount());
  host?.remove();
  root = host = null;
  vi.unstubAllGlobals();
});

describe.each(cases)("$name connect", ({ kind, Card, put, sent }) => {
  it.each([null, {}])("claims nothing and reads the status before connect can be pressed again when the reply is %j", async (reply) => {
    put.mockResolvedValue(reply);
    let answer!: (v: unknown) => void;
    getConnections.mockReturnValue(new Promise((resolve) => (answer = resolve)));
    await verify(Card, kind);
    await click(button(t("conn.connect"))!);
    expect(toast.mock.calls).toEqual([[t("conn.connect_unconfirmed"), { kind: "error" }]]);
    expect(button(t("conn.connect"))?.disabled).toBe(true);
    await act(async () => answer({ [kind]: { connected: false } }));
    expect(button(t("conn.connect"))?.disabled).toBe(false);
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it.each([
    ["an error", () => Promise.resolve({ error: { code: "http_502" } })],
    ["a null body", () => Promise.resolve(null)],
    ["a rejection", () => Promise.reject(new TypeError("Failed to fetch"))],
  ])("keeps connect available when the status read gets %s", async (_, read) => {
    put.mockResolvedValue(null);
    // Once: the reload that follows must succeed, or its retry timers outlive the test.
    getConnections.mockImplementationOnce(read);
    await verify(Card, kind);
    await click(button(t("conn.connect"))!);
    expect(button(t("conn.connect"))?.disabled).toBe(false);
  });

  // The verified token must not outlive a connection the re-read shows: a later disconnect
  // would otherwise offer to reconnect with it.
  it("drops the verified token when the read shows the connection", async () => {
    put.mockResolvedValue(null);
    getConnections.mockResolvedValue({ [kind]: { connected: true, mode: "channel" } });
    await verify(Card, kind);
    await click(button(t("conn.connect"))!);
    expect(button(t("conn.connect"))).toBeUndefined();
    expect(host!.querySelector('input[type="password"]')).toBeNull();
  });

  // Another card's reload supersedes a shared read that is still out, so the card must not
  // depend on one: its own answer ends the form although nothing has reached the shared snapshot.
  it("ends the form on its own read when a shared reload started while it was out", async () => {
    put.mockResolvedValue(null);
    let answer!: (v: unknown) => void;
    getConnections.mockReturnValueOnce(new Promise((resolve) => (answer = resolve))).mockReturnValue(new Promise(() => {}));
    await verify(Card, kind);
    await click(button(t("conn.connect"))!);
    await act(async () => sharedReload());
    await act(async () => answer({ [kind]: { connected: true, mode: "channel" } }));
    expect(button(t("conn.connect"))).toBeUndefined();
    expect(put).toHaveBeenCalledTimes(1);
  });

  // A connection saved late shows on a later read; a disconnect then must ask for the token.
  it("drops the verified token when a later read shows the connection", async () => {
    put.mockResolvedValue(null);
    getConnections.mockResolvedValueOnce({}).mockResolvedValueOnce({ [kind]: { connected: true, mode: "channel" } });
    await verify(Card, kind);
    await click(button(t("conn.connect"))!);
    expect(button(t("conn.connect"))).toBeUndefined();
    getConnections.mockResolvedValue({ [kind]: { connected: false } });
    await click(host!.querySelector<HTMLButtonElement>("button.conn-disconnect")!);
    await answerConfirm(true);
    expect(host!.querySelector('input[type="password"]')).not.toBeNull();
    expect(button(t("conn.connect"))).toBeUndefined();
  });

  it("follows later reads, so a settings edit does not undo a destination changed elsewhere", async () => {
    put.mockResolvedValueOnce(null).mockResolvedValue({ connected: true, mode: "channel", channelId: "C-b" });
    getConnections
      .mockResolvedValueOnce({ [kind]: { connected: true, mode: "channel", channelId: "C-a" } })
      .mockResolvedValue({ [kind]: { connected: true, mode: "channel", channelId: "C-b" } });
    await verify(Card, kind);
    await click(button(t("conn.connect"))!);
    await click(host!.querySelector<HTMLButtonElement>("button.ps-disclosure")!);
    const ons = Array.from(host!.querySelectorAll("button")).filter((b) => b.textContent?.trim() === t("common.on"));
    await click(ons[ons.length - 1]); // the full-text row
    expect(put.mock.calls.at(-1)![0]).toMatchObject({ channelId: "C-b", fullText: true });
  });

  it("reports the test notification for a saved connection", async () => {
    put.mockResolvedValue({ connected: true, mode: "channel", test: "sent" });
    await verify(Card, kind);
    await click(button(t("conn.connect"))!);
    expect(toast.mock.calls).toEqual([[t(sent), { kind: "success" }]]);
    expect(button(t("conn.connect"))).toBeUndefined();
  });
});
