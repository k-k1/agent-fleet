// The tenant-wide switch for the Assistant's MCP sources (ADR 0159 decision 7). Pinned here: it
// starts off, each choice PUTs {enabled}, and a refused save leaves the shown state alone.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
const apiJSON = vi.fn();
vi.mock("../../../core/api/client.ts", () => ({
  api: (...args: unknown[]) => api(...args),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
  errText: (e: { message?: string }) => e?.message || "",
  rel: (p: string) => p,
}));
const toast = vi.fn();
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));

import { TenantAssistantSourcesView } from "./tenantAssistantSources.tsx";

let root: Root | null = null;
let host: HTMLDivElement | null = null;

async function mount() {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<TenantAssistantSourcesView slug="acme" />);
  });
  await act(async () => {
    await Promise.resolve();
  });
}

const radio = (i: number) => document.querySelectorAll<HTMLButtonElement>(".seg .seg-btn")[i];

beforeEach(() => {
  api.mockResolvedValue({ tenant: "acme", enabled: false });
  apiJSON.mockResolvedValue({ tenant: "acme", enabled: true });
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.clearAllMocks();
});

describe("tenant assistant sources switch", () => {
  it("shows the stored state and PUTs the other choice", async () => {
    await mount();
    expect(api).toHaveBeenCalledWith("api/admin/tenants/acme/assistant-sources");
    expect(radio(1).getAttribute("aria-checked")).toBe("true");
    await act(async () => {
      radio(0).click();
    });
    expect(apiJSON).toHaveBeenCalledWith("api/admin/tenants/acme/assistant-sources", "PUT", { enabled: true });
    expect(radio(0).getAttribute("aria-checked")).toBe("true");
  });

  it("takes the requested value when the PUT answers a JSON null", async () => {
    apiJSON.mockResolvedValue(null);
    await mount();
    await act(async () => {
      radio(0).click();
    });
    expect(toast).not.toHaveBeenCalled();
    expect(radio(0).getAttribute("aria-checked")).toBe("true");
  });

  it("keeps the shown state and toasts when the server refuses", async () => {
    apiJSON.mockResolvedValue({ error: { message: "forbidden" } });
    await mount();
    await act(async () => {
      radio(0).click();
    });
    expect(toast).toHaveBeenCalledWith("forbidden");
    expect(radio(1).getAttribute("aria-checked")).toBe("true");
  });

  it("says so when the setting cannot be read, and offers no control", async () => {
    api.mockResolvedValue({ error: { message: "x" } });
    await mount();
    expect(document.querySelectorAll(".seg .seg-btn").length).toBe(0);
    expect(document.querySelector(".admin-hint.admin-hint--warn")).not.toBeNull();
  });
});
