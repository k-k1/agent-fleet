// The tenant's Workspace SSH switch. Pinned: it is off until an administrator turns it on, the
// panel is absent where the deployment does not serve SSH, a save PUTs {enabled}, and turning it
// off asks first because it revokes every device of the tenant.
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
const confirm = vi.fn();
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => confirm }));

import { TenantSSHView } from "./tenantSSH.tsx";
import { t } from "../../../lib/i18n/index.ts";

let root: Root | null = null;
let host: HTMLDivElement | null = null;

async function mount() {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<TenantSSHView slug="acme" />);
  });
  await act(async () => {
    await Promise.resolve();
  });
}

const check = () => document.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
const save = () => document.querySelector<HTMLButtonElement>("button.primary")!;

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  api.mockResolvedValue({ enabled: false, served: true });
  apiJSON.mockResolvedValue({ enabled: true, served: true });
  confirm.mockResolvedValue(true);
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.clearAllMocks();
});

describe("tenant Workspace SSH switch", () => {
  it("starts off, and turning it on PUTs {enabled:true} without asking", async () => {
    await mount();
    expect(api).toHaveBeenCalledWith("api/admin/tenants/acme/ssh");
    expect(check().checked).toBe(false);
    expect(save().disabled).toBe(true);
    await act(async () => check().click());
    await act(async () => save().click());
    expect(confirm).not.toHaveBeenCalled();
    expect(apiJSON).toHaveBeenCalledWith("api/admin/tenants/acme/ssh", "PUT", { enabled: true });
    expect(toast).toHaveBeenCalledWith(t("admin.saved"), { kind: "success" });
  });

  it("asks before turning it off, and does nothing when the answer is no", async () => {
    api.mockResolvedValue({ enabled: true, served: true });
    apiJSON.mockResolvedValue({ enabled: false, served: true });
    await mount();
    expect(check().checked).toBe(true);
    await act(async () => check().click());
    confirm.mockResolvedValueOnce(false);
    await act(async () => save().click());
    expect(confirm).toHaveBeenCalledTimes(1);
    expect(confirm.mock.calls[0][0]).toMatchObject({ title: t("tenant.ssh_disable_title"), danger: true });
    expect(apiJSON).not.toHaveBeenCalled();
    await act(async () => save().click());
    expect(apiJSON).toHaveBeenCalledWith("api/admin/tenants/acme/ssh", "PUT", { enabled: false });
  });

  it("is absent where the deployment does not serve SSH", async () => {
    api.mockResolvedValue({ enabled: false, served: false });
    await mount();
    expect(document.querySelector('input[type="checkbox"]')).toBeNull();
    expect(document.querySelector('[role="alert"]')).toBeNull();
  });

  it("keeps the panel and lets the administrator retry when the save answers a JSON null", async () => {
    await mount();
    apiJSON.mockResolvedValueOnce(null);
    await act(async () => check().click());
    await act(async () => save().click());
    expect(toast).toHaveBeenCalledWith(t("tenant.ssh_save_failed"));
    expect(check()).not.toBeNull();
    expect(check().checked).toBe(true);
    expect(save().disabled).toBe(false);
    await act(async () => save().click());
    expect(apiJSON).toHaveBeenCalledTimes(2);
    expect(toast).toHaveBeenLastCalledWith(t("admin.saved"), { kind: "success" });
  });

  it("reports a failed load when the read answers a JSON null", async () => {
    api.mockResolvedValue(null);
    await mount();
    expect(document.querySelector('[role="alert"]')).not.toBeNull();
  });
});
