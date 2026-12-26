// Pins the view that sets the workspace size (memory / CPU / disk)
// (docs/log/63 §63.5, ADR 0044 decisions 1 and 2). Two things only:
//   1. A save sends all three axes. The API writes the whole quota row, so any axis the UI
//      omits drops to 0 — an implementation leaving out disk_gb silently erases a disk that
//      was set through MCP or the API. Splitting the form into "size" and "session limit"
//      (ADR 0045's addendum) made that the live risk: two visual groups, still one request.
//   2. The named sizes (S/M/L, ...) are a shortcut that fills the three inputs, not a storage
//      format. If pressing one does not land as numbers in the fields, the size carries state
//      of its own.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
const apiJSON = vi.fn();
vi.mock("../../../core/api/client.ts", () => ({
  api: (...args: unknown[]) => api(...args),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
  rawJSON: () => Promise.resolve(new Response("")),
  errText: (e: { message?: string }) => e?.message || "",
  rel: (p: string) => p,
  // MemberView reads the deployment's home operations from the tenant store's whoami, and
  // that store reads these at import.
  getTenant: () => "",
  getUser: () => "",
  setTenant: () => {},
  setUser: () => {},
  isTransientErr: () => false,
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));

import { MemberView } from "./tenantMemberDetail.tsx";
import { useTenantStore } from "../../../core/store/tenant.ts";
import { setLocale, t } from "../../../lib/i18n/index.ts";

const MEMBER = {
  user_key: "a-x-com",
  email: "a@x.com",
  role: "member",
  max_sessions: 2,
  memo_run_limit: 0,
  memo_run_limit_default: 7,
  memo_run_limit_effective: 7,
  mem_limit: 4 * 1024 * 1024 * 1024,
  cpu_limit: 1024,
  disk_gb: 40,
  status: "active",
};

let root: Root | null = null;
let host: HTMLDivElement | null = null;

async function mount(
  member: typeof MEMBER & { state?: string; has_workspace?: boolean; slot_class?: string; slot_class_effective?: string; slot_class_default?: string } = MEMBER,
  onRemoved = () => {},
) {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <MemberView
        slug="acme"
        member={member}
        isSuper={false}
        onChanged={() => {}}
        onRemoved={onRemoved}
      />,
    );
  });
  await act(async () => {
    await Promise.resolve();
  });
}

const buttonWith = (text: string) =>
  Array.from(document.querySelectorAll<HTMLButtonElement>("button")).find(
    (b) => (b.textContent || "").trim() === text,
  );

const openEditor = async () => {
  const open = document.querySelector<HTMLButtonElement>(".ws-size .ws-size-edit");
  await act(async () => open!.click());
};

const numbers = () =>
  Array.from(document.querySelectorAll<HTMLInputElement>(".limit-edit input[type=number]")).map(
    (i) => i.value,
  );

beforeEach(() => {
  api.mockReset();
  apiJSON.mockReset();
  api.mockResolvedValue({ running: false, sessions: [] });
  apiJSON.mockResolvedValue({ user_key: "a-x-com", destroyed: "a-x-com", deleted: "a-x-com" });
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
});

describe("member limit editing", () => {
  it("sends all three axes on save, since an omitted axis drops to 0", async () => {
    await mount();
    await openEditor();
    // Current values in the order the two groups put them: memory (MB) / CPU (units) /
    // disk (GB), then the session limit and the inherited auto-run limit.
    expect(numbers()).toEqual(["4096", "1024", "40", "2", "0"]);

    const save = buttonWith("保存");
    await act(async () => save!.click());

    const [path, method, body] = apiJSON.mock.calls.find((c) => c[0] === "api/admin/user-limits")!;
    expect([path, method]).toEqual(["api/admin/user-limits", "PUT"]);
    expect(body).toMatchObject({
      user_key: "a-x-com",
      tenant_slug: "acme",
      max_sessions: 2,
      mem_limit: 4 * 1024 * 1024 * 1024,
      cpu_limit: 1024,
      disk_gb: 40,
    });
  });

  it("named sizes only fill the three inputs and carry no state of their own", async () => {
    await mount();
    await openEditor();

    const xl = buttonWith("XL");
    await act(async () => xl!.click());
    // XL = 4 vCPU / 16 GiB / 80 GB, a combination Fargate actually accepts.
    expect(numbers()).toEqual(["16384", "4096", "80", "2", "0"]);

    const save = buttonWith("保存");
    await act(async () => save!.click());
    const [, , body] = apiJSON.mock.calls.find((c) => c[0] === "api/admin/user-limits")!;
    expect(body).toMatchObject({ mem_limit: 16384 * 1048576, cpu_limit: 4096, disk_gb: 80 });
  });

  it("clears an auto-run override with 0, the same convention as the session limit, and shows the override as a chip", async () => {
    await mount({ ...MEMBER, memo_run_limit: 5, memo_run_limit_effective: 5 });
    // Summary: a chip for the override, no loose sentence.
    const chip = host!.querySelector<HTMLElement>(".ws-size-now .mr-lim[title]");
    expect(chip?.textContent).toBe("実行≤5");
    expect(host?.textContent).not.toContain("自動実行の上限 5 件");
    await openEditor();
    const input = host!.querySelector<HTMLInputElement>("#md-memo-run-limit")!;
    expect(input.min).toBe("0");
    expect(input.value).toBe("5");
    expect(host?.textContent).toContain("0 = テナントのデフォルト値（7 件）");
    apiJSON.mockResolvedValue({ user_key: "a-x-com", memo_run_limit: 0, memo_run_limit_effective: 7 });
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "0");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => buttonWith("保存")!.click());

    const [, , body] = apiJSON.mock.calls.find((c) => c[0] === "api/admin/user-limits")!;
    expect(body).toMatchObject({ memo_run_limit: 0, max_sessions: 2 });
    // Inheriting says nothing in the summary.
    expect(host!.querySelector(".ws-size-now .mr-lim[title]")).toBeNull();
  });

  it("an override alone is a size: the chip replaces the \"all deployment defaults\" line, and clearing it brings the line back", async () => {
    const bare = { ...MEMBER, max_sessions: 0, mem_limit: 0, cpu_limit: 0, disk_gb: 0 };
    const setValue = async (input: HTMLInputElement, v: string) =>
      act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, v);
        input.dispatchEvent(new Event("input", { bubbles: true }));
      });
    const save = async (override: number, effective: number) => {
      apiJSON.mockResolvedValue({ user_key: "a-x-com", memo_run_limit: override, memo_run_limit_effective: effective });
      await act(async () => buttonWith("保存")!.click());
      return apiJSON.mock.calls.filter((c) => c[0] === "api/admin/user-limits").at(-1)![2];
    };
    await mount(bare);
    expect(host?.textContent).toContain("すべてデプロイメントのデフォルト");
    await openEditor();
    await setValue(host!.querySelector<HTMLInputElement>("#md-memo-run-limit")!, "3");
    expect(await save(3, 3)).toMatchObject({ memo_run_limit: 3 });
    expect(host!.querySelector(".ws-size-now .mr-lim[title]")?.textContent).toBe("実行≤3");
    expect(host?.textContent).not.toContain("すべてデプロイメントのデフォルト");
    await openEditor();
    const input = host!.querySelector<HTMLInputElement>("#md-memo-run-limit")!;
    expect(input.value).toBe("3");
    await setValue(input, "0");
    expect(await save(0, 7)).toMatchObject({ memo_run_limit: 0 });
    expect(host!.querySelector(".ws-size-now .mr-lim[title]")).toBeNull();
    expect(host?.textContent).toContain("すべてデプロイメントのデフォルト");
  });

  it("names the tenant default as of the save, not the one read when the page opened", async () => {
    // Another admin moved the tenant default from 7 (MEMBER's) to 8 while the page was open.
    await mount({ ...MEMBER, memo_run_limit: 5, memo_run_limit_effective: 5 });
    await openEditor();
    const input = host!.querySelector<HTMLInputElement>("#md-memo-run-limit")!;
    apiJSON.mockResolvedValue({ user_key: "a-x-com", memo_run_limit: 0, memo_run_limit_effective: 8 });
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "0");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => buttonWith("保存")!.click());
    await openEditor();
    expect(host?.textContent).toContain("0 = テナントのデフォルト値（8 件）");
    expect(host?.textContent).not.toContain("（7 件）");
    // A later save with an override says nothing about the default: the 8 stays known.
    const again = host!.querySelector<HTMLInputElement>("#md-memo-run-limit")!;
    apiJSON.mockResolvedValue({ user_key: "a-x-com", memo_run_limit: 3, memo_run_limit_effective: 3 });
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(again, "3");
      again.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => buttonWith("保存")!.click());
    await openEditor();
    expect(host?.textContent).toContain("0 = テナントのデフォルト値（8 件）");
    expect(host?.textContent).not.toContain("（7 件）");
  });

  it("states no override for a member on the tenant default, and rejects values above 10", async () => {
    await mount(MEMBER);
    expect(host!.querySelector(".ws-size-now .mr-lim[title]")).toBeNull();
    await openEditor();
    const input = host!.querySelector<HTMLInputElement>("#md-memo-run-limit")!;
    expect(input.value).toBe("0");
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "11");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => buttonWith("保存")!.click());
    expect(apiJSON.mock.calls.find((c) => c[0] === "api/admin/user-limits")).toBeUndefined();
  });

  // A member's 0 falls back to the tenant's max sessions (sessionQuotaExceeded), so labelling
  // it "unlimited" told an admin the opposite of what saving it does.
  const ZERO_COPY = {
    en: { label: "Max sessions", unit: "0 = tenant's limit", hint: "0 uses the tenant's max sessions.", wrong: "unlimited" },
    ja: { label: "最大セッション数", unit: "0 = テナントの上限", hint: "0 を指定すると、テナント全体の最大セッション数に従います。", wrong: "無制限" },
  } as const;
  for (const loc of ["en", "ja"] as const) {
    it(`says a session limit of 0 takes the tenant's limit, not unlimited (${loc})`, async () => {
      setLocale(loc);
      try {
        const c = ZERO_COPY[loc];
        await mount();
        await openEditor();
        const field = Array.from(document.querySelectorAll(".limit-edit .admin-fld")).find((l) =>
          (l.textContent || "").includes(c.label),
        )!;
        expect(field.querySelector(".af-unit")!.textContent).toBe(c.unit);
        const text = document.querySelector(".limit-edit")!.textContent || "";
        expect(text).toContain(c.hint);
        expect(text).not.toContain(c.wrong);
      } finally {
        setLocale("ja");
      }
    });
  }
});

// Cleanup runs in three stages (docs/log/61 §61.18): remove the member, discard the workspace,
// delete the row. One stage is on screen at a time (both Destroy and Delete only when an older CP
// omits has_workspace); showing all three leaves the
// operator unable to tell which one is possible now without pressing it.
describe("cleanup of a removed member", () => {
  it("offers only remove while the member is still present", async () => {
    await mount();
    expect(buttonWith("メンバーを外す")).toBeTruthy();
    expect(buttonWith("ワークスペースを破棄")).toBeFalsy();
    expect(buttonWith("メンバーを完全に削除")).toBeFalsy();
  });

  it("offers only discard just after removal, while the workspace still exists", async () => {
    await mount({ ...MEMBER, status: "removed", state: "stopped", has_workspace: true });
    expect(buttonWith("ワークスペースを破棄")).toBeTruthy();
    // Home and the cloud resources are still alive; deleting the row would leave nothing
    // pointing at them.
    expect(buttonWith("メンバーを完全に削除")).toBeFalsy();
  });

  it("offers discard, not deletion, when the runtime says none but the row survives (#1888)", async () => {
    await mount({ ...MEMBER, status: "removed", state: "none", has_workspace: true });
    expect(buttonWith("ワークスペースを破棄")).toBeTruthy();
    expect(buttonWith("メンバーを完全に削除")).toBeFalsy();
  });

  it("closes the detail after a successful discard so the next open reflects the row", async () => {
    const onRemoved = vi.fn();
    await mount({ ...MEMBER, status: "removed", state: "none", has_workspace: true }, onRemoved);
    await act(async () => buttonWith("ワークスペースを破棄")!.click());
    const confirm = Array.from(document.querySelectorAll<HTMLButtonElement>("button")).filter((b) =>
      (b.textContent || "").includes("破棄"),
    ).pop()!;
    await act(async () => confirm.click());
    expect(apiJSON.mock.calls.some((c) => c[0] === "api/admin/workspaces" && c[1] === "DELETE")).toBe(true);
    expect(onRemoved).toHaveBeenCalled();
  });

  it("offers both when an older CP omits has_workspace", async () => {
    await mount({ ...MEMBER, status: "removed", state: "none" });
    expect(buttonWith("ワークスペースを破棄")).toBeTruthy();
    expect(buttonWith("メンバーを完全に削除")).toBeTruthy();
  });

  it("offers permanent deletion only once the row is gone (has_workspace=false), and sends DELETE", async () => {
    const onRemoved = vi.fn();
    await mount({ ...MEMBER, status: "removed", state: "none", has_workspace: false }, onRemoved);
    expect(buttonWith("ワークスペースを破棄")).toBeFalsy();

    await act(async () => buttonWith("メンバーを完全に削除")!.click());
    const confirm = buttonWith("完全に削除する");
    expect(confirm).toBeTruthy();
    await act(async () => confirm!.click());

    const call = apiJSON.mock.calls.find((c) => String(c[0]).includes("/members/"))!;
    expect(call[0]).toBe("api/admin/tenants/acme/members/a-x-com");
    expect(call[1]).toBe("DELETE");
    expect(onRemoved).toHaveBeenCalled();
  });
});

// The EC2 slot pool (ADR 0045 decision 21). Two things: no input that has no effect is shown,
// and hiding one must not drop a stored value to 0. Fixing only the first would erase a
// cpu_limit set for another runtime the moment the CPU field is hidden.
const SIZING_EC2 = {
  runtime: "ecs-ec2",
  cpu_effective: false,
  mem_meaning: "slot",
  disk_meaning: "home",
  disk_default_gb: 50,
  disk_grow_only: true,
  slots: [
    { instance_type: "m7i.large", mem_mib: 8192, vcpu: 2 },
    { instance_type: "m7i.xlarge", mem_mib: 16384, vcpu: 4 },
    { instance_type: "m7i.2xlarge", mem_mib: 32768, vcpu: 8 },
  ],
};

describe("member limit editing (ecs-ec2)", () => {
  beforeEach(() => {
    api.mockImplementation((p: string) =>
      p === "api/admin/workspace-sizing"
        ? Promise.resolve(SIZING_EC2)
        : Promise.resolve({ running: false, sessions: [] }),
    );
  });

  it("hides the CPU field but still sends the stored cpu_limit back on save", async () => {
    await mount();
    await openEditor();
    // Memory (MB), disk (GB), max sessions, and the inherited auto-run limit.
    expect(numbers()).toEqual(["4096", "40", "2", "0"]);

    const save = buttonWith("保存");
    await act(async () => save!.click());
    const [, , body] = apiJSON.mock.calls.find((c) => c[0] === "api/admin/user-limits")!;
    expect(body).toMatchObject({ mem_limit: 4096 * 1048576, cpu_limit: 1024, disk_gb: 40 });
  });

  it("presets are the ladder itself and move only the memory axis", async () => {
    await mount();
    await openEditor();
    const chips = Array.from(document.querySelectorAll<HTMLButtonElement>(".le-presets .chip")).map(
      (b) => (b.textContent || "").trim(),
    );
    expect(chips).toEqual(["8 GiB", "16 GiB", "32 GiB"]);

    await act(async () => buttonWith("16 GiB")!.click());
    expect(numbers()).toEqual(["16384", "40", "2", "0"]);
  });

  it("states the instance actually landed on, not a cap, in the memory field", async () => {
    await mount();
    await openEditor();
    const units = Array.from(document.querySelectorAll(".limit-edit .af-unit")).map((e) =>
      (e.textContent || "").trim(),
    );
    // 4096 MB lands on an m7i.large, and the whole 8 GiB is usable.
    expect(units).toContain("→ m7i.large（2 vCPU / 8 GiB・専有）");
    // The disk is stated to be the persistent home, not the work disk — and, since this
    // runtime can grow one, as something that GROWS rather than as write-once.
    expect(units.some((u) => u.includes("増やすと今ある home がそのまま拡張されます"))).toBe(true);
    expect(units.some((u) => u.includes("作業ディスクは停止すると消えます"))).toBe(false);
  });
});

// The machine class (docs/log/70 §70.10). Three things:
//   1. A deployment with a single class shows no picker (never ask a question with one answer).
//   2. Changing the class redraws the memory chips from that class's ladder and recomputes the
//      instance landed on: the same MB figure lands on a different instance in another class.
//   3. The warning about rebuilding home appears only when the CPU architecture changes.
const SIZING_CLASSES = {
  ...SIZING_EC2,
  default_slot_class: "standard",
  slot_classes: [
    {
      id: "standard",
      label: "標準（Intel）",
      arch: "x86_64",
      slots: [
        { instance_type: "m7i.large", mem_mib: 8192, vcpu: 2 },
        { instance_type: "m7i.xlarge", mem_mib: 16384, vcpu: 4 },
      ],
    },
    {
      id: "arm",
      label: "省コスト（Arm）",
      arch: "arm64",
      slots: [
        { instance_type: "m7g.large", mem_mib: 8192, vcpu: 2 },
        { instance_type: "m7g.xlarge", mem_mib: 16384, vcpu: 4 },
      ],
    },
    {
      id: "big",
      label: "大きい（Intel）",
      arch: "x86_64",
      slots: [{ instance_type: "m7i.2xlarge", mem_mib: 32768, vcpu: 8 }],
    },
  ],
};

describe("member machine class", () => {
  const useSizing = (s: unknown) =>
    api.mockImplementation((p: string) =>
      p === "api/admin/workspace-sizing" ? Promise.resolve(s) : Promise.resolve({ running: false, sessions: [] }),
    );

  it("shows no picker at all on a deployment with only one class", async () => {
    useSizing(SIZING_EC2);
    await mount();
    await openEditor();
    expect(buttonWith("テナントのデフォルト")).toBeUndefined();
  });

  it("switches the memory ladder and the instance landed on to the chosen class", async () => {
    useSizing(SIZING_CLASSES);
    await mount();
    await openEditor();

    // The ladder of the default class (the tenant default, standard).
    const chips = () =>
      Array.from(document.querySelectorAll<HTMLButtonElement>(".limit-edit .le-presets")).at(-1)!;
    expect(Array.from(chips().querySelectorAll(".chip")).map((b) => (b.textContent || "").trim())).toEqual([
      "8 GiB",
      "16 GiB",
    ]);
    let units = Array.from(document.querySelectorAll(".limit-edit .af-unit")).map((e) => (e.textContent || "").trim());
    expect(units).toContain("→ m7i.large（2 vCPU / 8 GiB・専有）");

    await act(async () => buttonWith("省コスト（Arm）")!.click());
    // The same 4096 MB lands on an m7g.large in the arm class.
    units = Array.from(document.querySelectorAll(".limit-edit .af-unit")).map((e) => (e.textContent || "").trim());
    expect(units).toContain("→ m7g.large（2 vCPU / 8 GiB・専有）");

    // Moving to a class with a different number of steps swaps the chip row too.
    await act(async () => buttonWith("大きい（Intel）")!.click());
    expect(Array.from(chips().querySelectorAll(".chip")).map((b) => (b.textContent || "").trim())).toEqual(["32 GiB"]);
  });

  it("sends slot_class on save", async () => {
    useSizing(SIZING_CLASSES);
    await mount();
    await openEditor();
    await act(async () => buttonWith("省コスト（Arm）")!.click());
    await act(async () => buttonWith("保存")!.click());
    const [, , body] = apiJSON.mock.calls.find((c) => c[0] === "api/admin/user-limits")!;
    expect(body).toMatchObject({ slot_class: "arm" });
  });

  // Home is rebuilt only when the architecture changes. Warning on a class change within the
  // same architecture reads as "something breaks every time" and stops being heeded on the one
  // occasion something really does break.
  it("warns only when the CPU architecture changes", async () => {
    useSizing(SIZING_CLASSES);
    await mount();
    await openEditor();
    const warned = () => !!document.querySelector(".limit-edit .admin-hint.admin-hint--warn");
    expect(warned()).toBe(false);

    await act(async () => buttonWith("大きい（Intel）")!.click()); // x86_64 → x86_64
    expect(warned()).toBe(false);

    await act(async () => buttonWith("省コスト（Arm）")!.click()); // x86_64 → arm64
    expect(warned()).toBe(true);
  });

  // A member with no stored class follows the TENANT default, not the deployment default: the
  // baseline of the warning and the ladder shown for "tenant default" are the effective class.
  it("takes the baseline from the effective class when none is stored", async () => {
    useSizing(SIZING_CLASSES);
    const follower = { ...MEMBER, slot_class: "", slot_class_effective: "arm", slot_class_default: "arm" };
    await mount(follower);
    await openEditor();
    const warned = () => !!document.querySelector(".limit-edit .admin-hint.admin-hint--warn");
    const units = () => Array.from(document.querySelectorAll(".limit-edit .af-unit")).map((e) => (e.textContent || "").trim());
    expect(units()).toContain("→ m7g.large（2 vCPU / 8 GiB・専有）");
    expect(warned()).toBe(false);

    await act(async () => buttonWith("省コスト（Arm）")!.click()); // arm64 → arm64
    expect(warned()).toBe(false);

    await act(async () => buttonWith("標準（Intel）")!.click()); // arm64 → x86_64
    expect(warned()).toBe(true);
  });

  // "" means the TENANT default whatever is stored, so its target comes from the CP.
  it("draws and warns about the tenant default when a different class is stored", async () => {
    useSizing(SIZING_CLASSES);
    await mount({ ...MEMBER, slot_class: "standard", slot_class_effective: "standard", slot_class_default: "arm" });
    await openEditor();
    const warned = () => !!document.querySelector(".limit-edit .admin-hint.admin-hint--warn");
    const units = () => Array.from(document.querySelectorAll(".limit-edit .af-unit")).map((e) => (e.textContent || "").trim());
    expect(warned()).toBe(false);
    await act(async () => buttonWith("テナントのデフォルト")!.click()); // x86_64 → arm64
    expect(units()).toContain("→ m7g.large（2 vCPU / 8 GiB・専有）");
    expect(warned()).toBe(true);
  });

  it("does not warn when the stored class is already the tenant default's", async () => {
    useSizing(SIZING_CLASSES);
    await mount({ ...MEMBER, slot_class: "arm", slot_class_effective: "arm", slot_class_default: "arm" });
    await openEditor();
    await act(async () => buttonWith("テナントのデフォルト")!.click()); // arm64 → arm64
    expect(!!document.querySelector(".limit-edit .admin-hint.admin-hint--warn")).toBe(false);
  });

  // A stored id the deployment no longer offers is substituted by the CP; the editor must show
  // the box the member really gets, not the one the dead id would map to.
  it("draws an unchanged stored class from the effective one", async () => {
    useSizing(SIZING_CLASSES);
    await mount({ ...MEMBER, slot_class: "retired", slot_class_effective: "arm", slot_class_default: "arm" });
    await openEditor();
    const units = Array.from(document.querySelectorAll(".limit-edit .af-unit")).map((e) => (e.textContent || "").trim());
    expect(units).toContain("→ m7g.large（2 vCPU / 8 GiB・専有）");
  });
});

// `member` is a snapshot taken when its row was clicked — the parent never refreshes it
// (onChanged reloads the tenant list, not the selection). Re-seeding the editor from that prop
// after a save shows the values from before the save, which on the machine chips reads as "the
// setting did not save" while it very much did. Measured on a live deployment
// (docs/log/70 §70.14.6).
describe("saved values survive reopening the editor", () => {
  beforeEach(() => {
    api.mockImplementation((p: string) =>
      p === "api/admin/workspace-sizing" ? Promise.resolve(SIZING_CLASSES) : Promise.resolve({ running: false, sessions: [] }),
    );
    apiJSON.mockImplementation((p: string, _m?: string, b?: Record<string, unknown>) =>
      p === "api/admin/user-limits" ? Promise.resolve({ user_key: "a-x-com", slot_class: b?.slot_class }) : Promise.resolve({}),
    );
  });

  it("shows the saved machine class and numbers when reopened after a save", async () => {
    await mount();
    await openEditor();
    await act(async () => buttonWith("省コスト（Arm）")!.click());
    // Numbers are moved through the chips: assigning .value directly on a controlled input
    // does not update React's value tracker, so it is not picked up as a change.
    await act(async () => buttonWith("16 GiB")!.click());
    await act(async () => buttonWith("保存")!.click());

    // Reopen. The member prop is still stale, which is where implementations diverge.
    await openEditor();
    expect(buttonWith("省コスト（Arm）")!.className).toContain("chip--on");
    expect(buttonWith("テナントのデフォルト")!.className).not.toContain("chip--on");
    expect(numbers()[0]).toBe("16384");
  });

  it("stops showing the architecture-change warning right after a save", async () => {
    await mount();
    await openEditor();
    await act(async () => buttonWith("省コスト（Arm）")!.click());
    expect(!!document.querySelector(".limit-edit .admin-hint.admin-hint--warn")).toBe(true);
    await act(async () => buttonWith("保存")!.click());
    await openEditor();
    // It is already arm, so on reopening there is nothing that would change.
    expect(!!document.querySelector(".limit-edit .admin-hint.admin-hint--warn")).toBe(false);
  });
});

// The resource tiles (docs/log/63 §63.9). On an ECS setup the measurements come from the Agent,
// which is what recovers from all three tiles reading "–" because the host cgroup is unreadable.
// What is pinned: an axis that cannot be measured is never drawn as 0, and the denominator of
// the percentage.
describe("workspace resource tiles", () => {
  const tiles = () =>
    Array.from(document.querySelectorAll<HTMLElement>(".res-tiles .res-tile")).map((t) => ({
      value: t.querySelector(".rt-value")?.textContent ?? "",
      sub: t.querySelector(".rt-sub")?.textContent ?? "",
    }));

  const withStats = (stats: Record<string, unknown>) =>
    api.mockImplementation((p: string) =>
      p.endsWith("/stats") ? Promise.resolve(stats) : Promise.resolve({ sessions: [] }),
    );

  it("draws the measured memory, CPU and disk values", async () => {
    withStats({
      running: true,
      mem_used: 2 * 1024 ** 3,
      mem_max: 8 * 1024 ** 3,
      cpu_pct: 42,
      disk_used: 20 * 1024 ** 3,
      disk_total: 40 * 1024 ** 3,
    });
    await mount();
    const [mem, cpu, disk] = tiles();
    expect(mem.value).toBe("2.00G");
    expect(mem.sub).toContain("8.00G");
    expect(cpu.value).toBe("42%");
    expect(disk.value).toBe("20.0G");
    // The denominator is the measured capacity; the point of docs/log/63 §63.9 is to remove
    // "running, yet still showing –".
    expect(disk.sub).toContain("/ 40.0G");
    expect(disk.sub).toContain("50%");
  });

  // For the denominator the measured value (disk_total) wins over the configured one
  // (disk_quota): ecs-ec2 applies disk_gb only at creation, so a number edited afterwards makes
  // the configured value a lie.
  it("prefers the measured capacity over the configured limit", async () => {
    withStats({
      running: true,
      disk_used: 30 * 1024 ** 3,
      disk_total: 60 * 1024 ** 3,
      disk_quota: 40 * 1024 ** 3,
    });
    await mount();
    expect(tiles()[2].sub).toContain("/ 60.0G");
  });

  // Setups without a measurement (docker: du plus a display-only quota) keep the configured
  // value as the denominator.
  it("falls back to the configured limit as the denominator without a measurement", async () => {
    withStats({ running: true, disk_used: 10 * 1024 ** 3, disk_quota: 40 * 1024 ** 3 });
    await mount();
    expect(tiles()[2].sub).toContain("/ 40.0G");
    expect(tiles()[2].sub).toContain("25%");
  });

  // An axis that could not be measured stays "–"; writing 0 hides the fact that nothing was
  // measured.
  it("leaves an unmeasured axis as – rather than 0", async () => {
    withStats({ running: true, mem_used: 1024 ** 3 });
    await mount();
    const [, cpu, disk] = tiles();
    expect(cpu.value).toBe("–");
    expect(disk.value).toBe("–");
  });
});

// The member detail's lower half is arranged by CONSEQUENCE (ADR 0045's addendum). What is
// pinned is the boundary, because it is the whole point: the editor and force-stop are
// things an admin does often and can take back, and the four below the rule are not.
describe("member detail information architecture", () => {
  const inDangerZone = (text: string) =>
    Array.from(document.querySelectorAll<HTMLButtonElement>(".danger-zone button")).some(
      (b) => (b.textContent || "").trim() === text,
    );

  it("keeps the size editor out of the operations panel entirely", async () => {
    await mount();
    // It opens from the size card, which sits above cost/uptime rather than at the bottom.
    expect(document.querySelector(".ws-size .ws-size-edit")).toBeTruthy();
    await openEditor();
    expect(document.querySelector(".ws-size .limit-edit")).toBeTruthy();
    expect(document.querySelector(".danger-zone .limit-edit")).toBeFalsy();
  });

  // Force-stop keeps the work: the home survives and the member starts it again. Painting
  // it the same red as wiping a home is what teaches people to read past the red.
  it("does not treat force-stop as destructive", async () => {
    await mount();
    expect(inDangerZone("ワークスペースを強制停止")).toBe(false);
    const stop = buttonWith("ワークスペースを強制停止");
    expect(stop!.className).not.toContain("danger-btn");
  });

  it("puts cleaning a home and removing a member below the rule", async () => {
    // Clean home is offered only where the runtime can reach the home.
    useTenantStore.setState({ whoami: { home_erase: true } });
    await mount();
    expect(inDangerZone("ホームのクリーンアップ")).toBe(true);
    expect(inDangerZone("メンバーを外す")).toBe(true);
  });

  // One request, still, after the split into two groups: the endpoint writes the whole
  // quota row, so a session limit posted separately would erase the three size axes.
  it("saves the size and the session limit in one request", async () => {
    await mount();
    await openEditor();
    await act(async () => buttonWith("保存")!.click());
    const calls = apiJSON.mock.calls.filter((c) => c[0] === "api/admin/user-limits");
    expect(calls).toHaveLength(1);
    expect(calls[0][2]).toMatchObject({ max_sessions: 2, mem_limit: 4 * 1024 ** 3, disk_gb: 40 });
  });
});

// What the save DID to the home that already exists (`home_resize`). The disk field is the
// only one on this form that reaches a resource outside the database, and two of the five
// outcomes mean "stored, but your disk did not change" — silence there is exactly what
// makes an admin believe it grew.
describe("home resize outcome", () => {
  const saveWith = async (home_resize: unknown) => {
    apiJSON.mockImplementation((p: string) =>
      p === "api/admin/user-limits" ? Promise.resolve({ user_key: "a-x-com", home_resize }) : Promise.resolve({}),
    );
    await mount();
    await openEditor();
    await act(async () => buttonWith("保存")!.click());
  };
  const note = () => document.querySelector(".ws-size .admin-hint")?.textContent ?? "";

  it("reports a growing volume", async () => {
    await saveWith({ outcome: "growing", from_gib: 50, to_gib: 100 });
    expect(note()).toContain("50");
    expect(note()).toContain("100");
    expect(document.querySelector(".ws-size .admin-hint")!.className).toContain("admin-hint--ok");
  });

  // EBS cannot shrink. The number is stored and the disk is untouched, which is the one
  // outcome most likely to be read as "done" if it were not said.
  it("warns that a smaller number left the existing home alone", async () => {
    await saveWith({ outcome: "shrink", from_gib: 100, to_gib: 50 });
    expect(document.querySelector(".ws-size .admin-hint")!.className).toContain("admin-hint--warn");
    expect(note()).toContain("100");
  });

  it("says the size applies at creation when there is no home yet", async () => {
    await saveWith({ outcome: "no_home", to_gib: 80 });
    expect(note()).toContain("80");
  });

  it("carries AWS's refusal, since only its text tells the two refusals apart", async () => {
    await saveWith({ outcome: "failed", detail: "VolumeModificationRateExceeded" });
    expect(note()).toContain("VolumeModificationRateExceeded");
  });

  // Saving this form for any other reason lands on `same` every time, so it must be silent
  // rather than report a non-event on every save.
  it("says nothing when the volume is already that size", async () => {
    await saveWith({ outcome: "same", from_gib: 50, to_gib: 50 });
    expect(document.querySelector(".ws-size .admin-hint")).toBeFalsy();
  });

  // Every other runtime omits the field: there is no persistent home to grow, and a
  // sentence about one would be a claim about a disk that does not exist.
  it("says nothing at all on a runtime with no home to grow", async () => {
    await saveWith(undefined);
    expect(document.querySelector(".ws-size .admin-hint")).toBeFalsy();
  });
});

// The session-limit explanation sits behind the ⓘ of its own field (docs/CONVENTIONS.md §13);
// the "0 = tenant's limit" unit stays beside the input.

// Elements outside `panel` whose text still carries the explanation: a copy left behind as a
// caption or hint next to the field. Ancestors of the panel contain it by construction.
function looseCopies(root: ParentNode, panel: HTMLElement, text: string): Element[] {
  return Array.from(root.querySelectorAll("*")).filter(
    (el) => !el.contains(panel) && !panel.contains(el) && (el.textContent || "").includes(text),
  );
}
describe("member session limit field explanation", () => {
  beforeEach(() => setLocale("ja"));

  it("pairs the max-sessions input with its own ⓘ and opens and closes it", async () => {
    await mount();
    await openEditor();
    const input = host!.querySelector<HTMLInputElement>("#md-max-sessions")!;
    expect(input).toBeTruthy();
    expect(input.labels?.length).toBe(1);
    expect(input.labels![0].textContent).toBe(t("admin.max_sessions_label"));
    const row = input.closest(".admin-fld")!;
    const btn = row.querySelector<HTMLButtonElement>("button.ui-field-info")!;
    const panel = document.getElementById(btn.getAttribute("aria-controls")!)!;
    expect(row.contains(panel)).toBe(true);
    expect(panel.textContent).toBe(t("admin.max_sessions_hint"));
    expect(panel.hidden).toBe(true);
    // The label targets the input, so clicking it leaves the explanation closed.
    await act(async () => input.labels![0].click());
    expect(panel.hidden).toBe(true);
    await act(async () => btn.click());
    expect(panel.hidden).toBe(false);
    await act(async () => btn.click());
    expect(panel.hidden).toBe(true);
  });

  it("keeps the 0 = tenant limit unit next to the input and no loose copy of the explanation", async () => {
    await mount();
    await openEditor();
    const row = host!.querySelector("#md-max-sessions")!.closest(".admin-fld")!;
    expect(row.querySelector(".af-unit")!.textContent).toBe(t("admin.max_sessions_zero"));
    const panel = document.getElementById(
      row.querySelector("button.ui-field-info")!.getAttribute("aria-controls")!,
    )!;
    expect(looseCopies(host!.querySelector(".limit-edit")!, panel, t("admin.max_sessions_hint"))).toEqual([]);
  });
});
