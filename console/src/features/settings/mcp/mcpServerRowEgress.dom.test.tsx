// The egress warning on a member's list (#5555): a tenant-distributed row says nothing while the
// host still works, and a member's own row keeps the warning and the request.
import { afterEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => async () => true }));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));

import { ServerRow } from "./mcpServerRow.tsx";
import type { McpServer } from "./mcpWire.ts";
import { setLocale } from "../../../lib/i18n/index.ts";

let root: Root | null = null;
let host: HTMLDivElement | null = null;
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
});

const logOnly = {
  configured: true, mode: "log-only", enforce: false,
  hosts: { "mcp.example.com": { host: "mcp.example.com", allowed: false, proposed: false } },
};

async function mount(origin: string) {
  act(() => root?.unmount());
  host?.remove();
  setLocale("en");
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  const s = {
    id: "x", name: "x", origin, transport: "http", url: "https://mcp.example.com/mcp",
    enabled: true, targets: { assistant: true, session: true }, editable: origin === "user", ready: true,
  } as McpServer;
  await act(async () =>
    root!.render(
      <ServerRow
        s={s} egress={logOnly as never} onProposed={() => {}} onEdit={() => {}} onTest={() => {}}
        onToggle={() => {}} onDelete={() => {}} onEnterSecrets={() => {}}
      />,
    ),
  );
}

describe("egress warning by origin", () => {
  it("a tenant row shows no log-only warning", async () => {
    await mount("tenant");
    expect(host!.querySelector(".egress-mcp-note")).toBeNull();
  });
  it("a member's own row keeps it", async () => {
    await mount("user");
    expect(host!.querySelector(".egress-mcp-note")).not.toBeNull();
  });
});
