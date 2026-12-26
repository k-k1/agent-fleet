// The tenant's default machine class (docs/log/70 §70.4.3 / §70.10).
//
// Three things are pinned here:
//   1. A deployment with no classes does not render the surface at all — never a choice with
//      nothing to choose from.
//   2. What is listed is exactly the set the server returned. Re-filtering the full class list
//      here would reimplement super_admin's allow-list in the UI.
//   3. "clear the tenant default" (fall back to the deployment default) is expressed as a PUT
//      of the empty string.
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
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));

import { TenantMachineView } from "./tenantMachine.tsx";

const CLASSES = [
  {
    id: "standard",
    label: "標準（Intel）",
    arch: "x86_64",
    slots: [
      { instance_type: "m7i.large", mem_mib: 8192, vcpu: 2 },
      { instance_type: "m7i.2xlarge", mem_mib: 32768, usable_mem_mib: 30720, vcpu: 8 },
    ],
  },
  {
    id: "arm",
    label: "省コスト（Arm）",
    arch: "arm64",
    slots: [{ instance_type: "m7g.large", mem_mib: 8192, vcpu: 2 }],
  },
];

let root: Root | null = null;
let host: HTMLDivElement | null = null;

async function mount() {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<TenantMachineView slug="acme" />);
  });
  await act(async () => {
    await Promise.resolve();
  });
}

const rows = () =>
  Array.from(document.querySelectorAll(".mrow")).map((r) => ({
    main: r.querySelector(".mrow-main")!.textContent,
    sub: r.querySelector(".mrow-sub")?.textContent ?? "",
    input: r.querySelector<HTMLInputElement>("input")!,
  }));
const save = () => document.querySelector<HTMLButtonElement>(".machine-picker .primary")!;

beforeEach(() => {
  apiJSON.mockResolvedValue({});
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.clearAllMocks();
});

describe("tenant default machine class", () => {
  it("renders nothing at all on a deployment with no classes", async () => {
    api.mockResolvedValue({ tenant: "acme", editable: false, classes: [] });
    await mount();
    expect(document.querySelector(".machine-picker")).toBeNull();
  });

  it("lists the set the server returned as-is and marks the current default", async () => {
    api.mockResolvedValue({
      tenant: "acme",
      slot_class: "arm",
      classes: CLASSES,
      default_slot_class: "standard",
      editable: true,
    });
    await mount();
    expect(rows().map((r) => r.main)).toEqual(["デプロイメントのデフォルト", "標準（Intel）", "省コスト（Arm）"]);
    expect(rows().map((r) => r.input.checked)).toEqual([false, false, true]);
    // One line per row saying what it actually buys you, the default included.
    expect(rows()[0].sub).toContain("標準（Intel）");
    expect(rows()[1].sub).toBe("m7i.large–m7i.2xlarge · 8 GiB–30 GiB · x86_64");
    expect(rows()[2].sub).toBe("m7g.large · 8 GiB · arm64");
    expect(save().disabled).toBe(true);
  });

  it("saves the deployment default as the empty string, clearing the tenant default", async () => {
    api.mockResolvedValue({
      tenant: "acme",
      slot_class: "arm",
      classes: CLASSES,
      default_slot_class: "standard",
      editable: true,
    });
    apiJSON.mockResolvedValue({ tenant: "acme", slot_class: "" });
    await mount();
    await act(async () => rows()[0].input.click());
    // Moving through the radios saves nothing by itself.
    expect(apiJSON).not.toHaveBeenCalled();
    await act(async () => save().click());
    expect(apiJSON).toHaveBeenCalledWith("api/admin/tenants/acme/slot-class", "PUT", { slot_class: "" });
    expect(document.querySelector(".saved-note")).not.toBeNull();
  });

  it.each([
    ["an empty reply", () => Promise.resolve({})],
    ["no answer at all", () => Promise.reject(new TypeError("Failed to fetch"))],
  ])("does not claim a save on %s", async (_name, reply) => {
    api.mockResolvedValue({ slot_class: "arm", classes: CLASSES, default_slot_class: "standard", editable: true });
    apiJSON.mockImplementation(reply);
    await mount();
    await act(async () => rows()[1].input.click());
    await act(async () => save().click());
    expect(document.querySelector(".saved-note")).toBeNull();
    expect(save().disabled).toBe(false);
  });
});
