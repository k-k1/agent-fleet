// A rejected propose request (network cut) shows a failure in the form, gives the button back and
// does not report the request as made; a refusal body behaves the same.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setLocale } from "../../../lib/i18n/index.ts";

const apiJSON = vi.fn();
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: async () => ({}),
  apiJSON: (...a: unknown[]) => apiJSON(...a),
}));
import { EgressNote } from "./EgressNote.tsx";

let host: HTMLDivElement, root: Root;
const onProposed = vi.fn();
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  vi.clearAllMocks();
  setLocale("en");
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(() => { act(() => root.unmount()); host.remove(); setLocale("ja"); });

async function openForm() {
  const check = { configured: true, mode: "enforce", enforce: true, hosts: { "mcp.example.com": { host: "mcp.example.com", allowed: false, proposed: false } } };
  await act(async () => { root.render(<EgressNote url="https://mcp.example.com/mcp" check={check as never} onProposed={onProposed} />); });
  const ask = host.querySelector<HTMLButtonElement>(".egress-mcp-note button")!;
  await act(async () => ask.click());
}
const send = () => host.querySelector<HTMLButtonElement>(".egress-mcp-ask button")!;

describe("EgressNote propose", () => {
  it("shows the failure, re-enables the button and does not call onProposed when the request rejects", async () => {
    let reject!: (e: Error) => void;
    apiJSON.mockReturnValueOnce(new Promise((_, r) => (reject = r)));
    await openForm();
    await act(async () => send().click());
    expect(send().disabled).toBe(true);
    await act(async () => reject(new Error("network down")));
    expect(host.textContent).toContain("network down");
    expect(send().disabled).toBe(false);
    expect(onProposed).not.toHaveBeenCalled();
  });
  it("calls onProposed after a success", async () => {
    apiJSON.mockResolvedValueOnce({});
    await openForm();
    await act(async () => send().click());
    expect(onProposed).toHaveBeenCalledTimes(1);
  });
});

// A tenant-distributed definition on a member's list (#5555): its host is the tenant
// administrator's to get allowed, so the member hears only that it cannot connect.
describe("EgressNote on a distributed definition", () => {
  const checkFor = (enforce: boolean, proposed = false) => ({
    configured: true, mode: enforce ? "enforce" : "log-only", enforce,
    hosts: { "mcp.example.com": { host: "mcp.example.com", allowed: false, proposed } },
  });
  const show = async (check: unknown, distributed: boolean) => {
    await act(async () => { root.render(<EgressNote url="https://mcp.example.com/mcp" check={check as never} onProposed={onProposed} distributed={distributed} />); });
  };
  it("says nothing while the host is log-only or already requested", async () => {
    for (const check of [checkFor(false), checkFor(false, true)]) {
      await show(check, true);
      expect(host.textContent).toBe("");
    }
  });
  it("says it cannot connect when blocked, requested or not, with no request button", async () => {
    for (const check of [checkFor(true), checkFor(true, true)]) {
      await show(check, true);
      expect(host.textContent).toContain("Ask your tenant administrator");
      expect(host.querySelector("button")).toBeNull();
    }
  });
  it("keeps the warning and the request for a member's own definition", async () => {
    await show(checkFor(false), false);
    expect(host.textContent).toContain("mcp.example.com");
    expect(host.querySelector("button")).not.toBeNull();
  });
});
