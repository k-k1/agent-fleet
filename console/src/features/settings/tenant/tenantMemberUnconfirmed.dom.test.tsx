// The member detail's actions claim nothing for a reply that does not carry the field the CP's
// success reply carries. api() hands a JSON null body on as is, and turns an empty 2xx body into
// {}: neither says the action was done, so the dialog stays and the member detail with it.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
const apiJSON = vi.fn();
const toast = vi.fn();
const onChanged = vi.fn();
const onRemoved = vi.fn();

vi.mock("../../../core/api/client.ts", () => ({
  api: (...args: unknown[]) => api(...args),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
  rawJSON: () => Promise.resolve(new Response("")),
  errText: (e: { message?: string; code?: string }) => e?.message || e?.code || "",
  rel: (p: string) => p,
}));
vi.mock("../../../core/store/tenant.ts", () => ({
  useTenantStore: (sel: (s: { whoami: { home_erase: boolean } }) => unknown) => sel({ whoami: { home_erase: true } }),
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));

import { MemberView } from "./tenantMemberDetail.tsx";
import { t } from "../../../lib/i18n/index.ts";

const ACTIVE = { user_key: "a-x-com", email: "a@x.com", role: "member", max_sessions: 2, status: "active", state: "running" };
const REMOVED = { ...ACTIVE, status: "removed", state: "stopped" };

let root: Root | null = null;
let host: HTMLDivElement | null = null;

async function mount(member: typeof ACTIVE) {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<MemberView slug="acme" member={member} isSuper onChanged={onChanged} onRemoved={onRemoved} />);
  });
  await act(async () => {
    await Promise.resolve();
  });
}

const button = (text: string) =>
  Array.from(document.querySelectorAll<HTMLButtonElement>("button")).find((b) => (b.textContent || "").trim() === text);
const click = async (text: string) => {
  await act(async () => button(text)!.click());
  await act(async () => {
    await Promise.resolve();
  });
};

beforeEach(() => {
  api.mockReset();
  apiJSON.mockReset();
  toast.mockReset();
  onChanged.mockReset();
  onRemoved.mockReset();
  api.mockResolvedValue({ running: true, sessions: [] });
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
});

const actions = [
  {
    name: "force-stop",
    member: ACTIVE,
    open: "admin.force_stop_ws",
    confirm: "admin.stop_confirm",
    saved: { stopped: "a-x-com" },
    unconfirmed: "admin.stop_ws_unconfirmed",
    removes: false,
  },
  {
    name: "clean home",
    member: ACTIVE,
    open: "admin.clean_home",
    confirm: "admin.clean_confirm",
    saved: { cleaned: "a-x-com" },
    unconfirmed: "admin.clean_home_unconfirmed",
    removes: false,
  },
  {
    name: "remove member",
    member: ACTIVE,
    open: "admin.remove_member",
    confirm: "admin.remove_confirm",
    saved: { removed: "a-x-com" },
    unconfirmed: "admin.remove_member_unconfirmed",
    removes: true,
  },
  {
    name: "destroy workspace",
    member: REMOVED,
    open: "admin.destroy_ws",
    confirm: "admin.destroy_confirm",
    saved: { destroyed: "a-x-com" },
    unconfirmed: "admin.destroy_unconfirmed",
    removes: true,
  },
  {
    name: "delete member for good",
    member: REMOVED,
    open: "admin.delete_member_row",
    confirm: "admin.delete_member_row_confirm",
    saved: { deleted: "a-x-com" },
    unconfirmed: "admin.delete_member_row_unconfirmed",
    removes: true,
  },
  {
    name: "grant tenant admin",
    member: ACTIVE,
    open: "admin.make_admin",
    confirm: "admin.grant_confirm",
    saved: { role: "tenant_admin" },
    unconfirmed: "admin.role_unconfirmed",
    removes: false,
  },
] as const;

describe.each(actions)("member detail: $name", ({ member, open, confirm, saved, unconfirmed, removes }) => {
  it.each([null, {}])("keeps the dialog and reports the outcome as unconfirmed when the reply is %j", async (reply) => {
    apiJSON.mockResolvedValue(reply);
    await mount(member);
    await click(t(open));
    await click(t(confirm));
    expect(apiJSON).toHaveBeenCalledTimes(1);
    expect(toast.mock.calls).toEqual([[t(unconfirmed), { kind: "error" }]]);
    expect(button(t(confirm))).toBeDefined();
    expect(onRemoved).not.toHaveBeenCalled();
    // Read again, in case it did happen.
    expect(onChanged).toHaveBeenCalledTimes(1);
  });

  it("closes the dialog for a confirmed reply", async () => {
    apiJSON.mockResolvedValue(saved);
    await mount(member);
    await click(t(open));
    await click(t(confirm));
    expect(toast).not.toHaveBeenCalled();
    expect(button(t(confirm))).toBeUndefined();
    expect(onRemoved).toHaveBeenCalledTimes(removes ? 1 : 0);
  });
});

describe("member detail: size and limits", () => {
  it.each([null, {}])("keeps the editor open with nothing saved when the reply is %j", async (reply) => {
    apiJSON.mockResolvedValue(reply);
    await mount(ACTIVE);
    await click(t("admin.ws_size_change"));
    const input = document.querySelector<HTMLInputElement>("#md-max-sessions")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "5");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await click(t("common.save"));
    expect(toast.mock.calls).toEqual([[t("admin.ws_size_unconfirmed"), { kind: "error" }]]);
    expect(document.querySelector<HTMLInputElement>("#md-max-sessions")!.value).toBe("5");
    // The summary still shows the stored cap, not the typed one.
    expect(document.querySelector(".ws-size-now")!.textContent).not.toContain("s≤5");
    expect(onChanged).toHaveBeenCalledTimes(1);
  });
});

describe("member detail: role", () => {
  it("keeps the current role when the reply does not confirm a revoke", async () => {
    apiJSON.mockResolvedValue(null);
    await mount({ ...ACTIVE, role: "tenant_admin" });
    await click(t("admin.revoke_admin"));
    expect(toast.mock.calls).toEqual([[t("admin.role_unconfirmed"), { kind: "error" }]]);
    expect(button(t("admin.revoke_admin"))).toBeDefined();
  });

  it("says so when the CP refuses a grant, and keeps the dialog", async () => {
    apiJSON.mockResolvedValue({ error: { code: "forbidden", message: "super admin only" } });
    await mount(ACTIVE);
    await click(t("admin.make_admin"));
    await click(t("admin.grant_confirm"));
    expect(toast.mock.calls).toEqual([["super admin only"]]);
    expect(button(t("admin.grant_confirm"))).toBeDefined();
  });
});
