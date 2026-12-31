// The version zone at the bottom of the account menu (docs/log/35 §35.6.1 /
// version_info.go). Three things are pinned here:
//   1. On a deployment where code ships as an image (ECS), the zone answers not only
//      "which version" but "which image". The CP and the workspace are built from one
//      ImageTag by convention, but either can be rolled back alone, so they get separate
//      rows; `:dev` is mutable, so a digest rides along. That layout must come out as is.
//   2. Elsewhere the CP omits the image keys entirely, so those rows must disappear (an
//      empty "image" row would report something that points at nothing) — but the release
//      version row stays on every runtime that reports one.
//   3. Nothing is fetched until the menu is opened. The lazy fetch exists so no start-up
//      request is added for every tab and every user, so calls while closed must be 0.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
vi.mock("../core/api/client.ts", () => ({
  api: (...args: unknown[]) => api(...args),
  apiJSON: () => Promise.resolve({}),
  rawJSON: () => Promise.resolve(new Response("")),
  errText: (e: { message?: string }) => e?.message || "",
  rel: (p: string) => p,
  clearLocalState: () => {},
  getTenant: () => "",
  setTenant: () => {},
  getUser: () => "",
  setUser: () => {},
  isTransientErr: () => false,
}));
// The notification center subscribes on its own; stub it out so only the version rows
// are under test.
vi.mock("../features/notifications/NotificationCenter.tsx", () => ({
  NotificationCenter: () => null,
}));
// The inbox button (ADR 0111) is its own feature with its own tests; here it would only need
// a ToastProvider and an inbox API.
vi.mock("../features/inbox/InboxButton.tsx", () => ({ InboxButton: () => null }));
// The native self-update row does not exist off native (the CP registers no route = null).
// A test that needs the native row sets `hostUpdateStatus`.
let hostUpdateStatus: unknown = null;
vi.mock("../features/settings/hostUpdate.ts", () => ({ useHostUpdate: () => hostUpdateStatus }));

import { TopBar } from "./TopBar.tsx";
import { useSettingsUI } from "../features/settings/store.ts";
import { useBrandStore } from "../lib/brand.ts";
import { resetDeploymentVersionCache } from "../features/settings/deploymentVersion.ts";

const ECS_PAYLOAD = {
  version: "9.9.9",
  runtime: "ecs-ec2",
  image: { repo: "af-control-plane", tag: "9.9.9", digest: "sha256:cafe123456789" },
  workspace_image: { repo: "af-workspace", tag: "9.9.9" },
};

let root: Root | null = null;
let host: HTMLDivElement | null = null;

async function mount() {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<TopBar toggleNav={() => {}} toggleLeft={() => {}} toggleLeftMode={() => {}} />);
  });
  await settle();
}

async function settle() {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
}

async function openMenu() {
  const btn = host!.querySelector<HTMLButtonElement>(".acct-btn")!;
  await act(async () => {
    btn.click();
  });
  await settle();
}

const text = () => host?.textContent || "";
const versionRows = () => Array.from(host!.querySelectorAll(".acct-build")).map((n) => n.textContent || "");

beforeEach(() => {
  api.mockReset();
  hostUpdateStatus = null;
  resetDeploymentVersionCache();
  // The brand store is module-global: leave it set and the next test mounts a top bar
  // that still thinks it is on a labelled deployment.
  useBrandStore.setState({ label: "", color: "#149ba7", name: "Agent Fleet", ink: "#000" });
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
});

describe("the account menu's ways into the settings", () => {
  it.each([
    ["Settings", "display"],
    ["Reports", "usage"],
  ])("%s opens the screen, and the focus has a place to return to", async (label, section) => {
    localStorage.clear();
    api.mockResolvedValue({});
    useSettingsUI.setState({ settingsOpen: false });
    await mount();
    await openMenu();
    const item = [...host!.querySelectorAll<HTMLButtonElement>(".acct-item")].find((b) => b.textContent!.trim() === label)!;
    item.focus();
    await act(async () => item.click());
    const { settingsOpen, settingsSection } = useSettingsUI.getState();
    expect([settingsOpen, settingsSection]).toEqual([true, section]);
    // The item is gone with the menu.
    expect(document.activeElement).toBe(host!.querySelector(".acct-btn"));
  });
});

describe("TopBar version zone", () => {
  it("does not fetch /api/version until the menu is opened", async () => {
    api.mockResolvedValue(ECS_PAYLOAD);
    await mount();
    // The engine indicator (ADR 0084) fetches its own status on mount regardless of the
    // menu — it is a topbar pill, not something tucked behind a click — so this asserts the
    // version zone specifically stays lazy rather than that `api()` was never called at all.
    expect(api).not.toHaveBeenCalledWith("api/version");

    await openMenu();
    expect(api).toHaveBeenCalledWith("api/version");
  });

  it("lists version, CP image, workspace image and build on ECS", async () => {
    api.mockResolvedValue(ECS_PAYLOAD);
    await mount();
    await openMenu();

    const rows = versionRows();
    expect(rows.some((r) => r.includes("9.9.9"))).toBe(true);
    // A tag alone does not identify the artifact, so the digest prefix rides along.
    expect(rows.some((r) => r.includes("af-control-plane:9.9.9") && r.includes("cafe123"))).toBe(true);
    expect(rows.some((r) => r.includes("af-workspace:9.9.9"))).toBe(true);
    // The digest is shown cut to 7 chars; the full value lives in the tooltip.
    expect(text()).not.toContain("cafe123456789");
    expect(host!.querySelector(".acct-build[title='sha256:cafe123456789']")).not.toBeNull();
  });

  it("shows no image rows on a deployment without images", async () => {
    api.mockResolvedValue({ version: "9.9.9", runtime: "local" });
    await mount();
    await openMenu();

    expect(text()).not.toContain("af-workspace");
    expect(text()).not.toContain("af-control-plane");
    // The build stamp (the frontend bundle) is always shown, so it stays.
    expect(versionRows().length).toBeGreaterThan(0);
  });

  // compose / ec2-single: the CP reports a version but no images. The release version must
  // still be on screen — an operator who just upgraded reads it off this menu.
  it("shows the release version on a deployment without images", async () => {
    api.mockResolvedValue({ version: "9.9.9", runtime: "local" });
    await mount();
    await openMenu();

    expect(versionRows().filter((r) => r.includes("9.9.9"))).toHaveLength(1);
  });

  it("shows no version row when the CP reports none", async () => {
    api.mockResolvedValue({ error: "http_404" });
    await mount();
    await openMenu();

    expect(versionRows().some((r) => r.includes("9.9.9"))).toBe(false);
    expect(versionRows().some((r) => r.startsWith("Server"))).toBe(false);
  });

  // Native already prints "Agent Fleet v<current>" (the host-update zone): the same CP
  // version, so the server row must not repeat it. When an update is staged that line gives
  // way to the CTA and the running version is worth a row again.
  it("does not repeat the version beside the native host row", async () => {
    hostUpdateStatus = { current: "9.9.9", installed: "9.9.9", restartRequired: false };
    api.mockResolvedValue({ version: "9.9.9", runtime: "native" });
    await mount();
    await openMenu();

    expect(versionRows().filter((r) => r.includes("9.9.9"))).toHaveLength(1);
  });

  // The host-update status is fetched on its own and may be slow or fail (the route is native
  // only): until it is known, the server row is the only version on screen.
  it("shows the version on native while the host-update status is unknown", async () => {
    hostUpdateStatus = null;
    api.mockResolvedValue({ version: "9.9.9", runtime: "native" });
    await mount();
    await openMenu();

    expect(versionRows().filter((r) => r.includes("9.9.9"))).toHaveLength(1);
  });

  it("shows the running version beside the native update CTA", async () => {
    hostUpdateStatus = { current: "9.9.9", installed: "9.9.10", restartRequired: true };
    api.mockResolvedValue({ version: "9.9.9", runtime: "native" });
    await mount();
    await openMenu();

    expect(versionRows().filter((r) => r.includes("9.9.9"))).toHaveLength(1);
  });

  it("copies version, images and build as one block", async () => {
    api.mockResolvedValue(ECS_PAYLOAD);
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    await mount();
    await openMenu();

    const copy = host!.querySelector<HTMLButtonElement>(".acct-ver-copy")!;
    await act(async () => {
      copy.click();
    });
    await settle();

    const written = writeText.mock.calls[0][0] as string;
    expect(written).toContain("Agent Fleet 9.9.9 (ecs-ec2)");
    expect(written).toContain("control-plane: af-control-plane:9.9.9 (cafe123)");
    expect(written).toContain("workspace: af-workspace:9.9.9");
    expect(written).toContain("console: ");
  });

  // The two-line brand on a phone (topbar.css). The class is what selects that layout, and
  // it must appear ONLY with a label: without one the wordmark fits on a single line, and
  // stacking it there would change the bar for every unbranded deployment. The heights the
  // layout has to hit are CSS, measured in a browser — jsdom can only pin the switch.
  it("stacks the brand only when the deployment has a label", async () => {
    api.mockResolvedValue({ version: "9.9.9", runtime: "local" });
    await mount();
    expect(host!.querySelector(".brand")!.className).toBe("brand");
    expect(host!.querySelector(".brand-env")).toBeNull();

    await act(async () => {
      useBrandStore.setState({ label: "staging", color: "#e07a1f", name: "[staging] Agent Fleet", ink: "#000" });
    });
    expect(host!.querySelector(".brand")!.className).toContain("brand-stacked");
    expect(host!.querySelector(".brand-env")!.textContent).toBe("staging");
    // The wordmark is its own element so topbar.css can keep it on one line under the chip.
    expect(host!.querySelector(".brand-name")).not.toBeNull();
  });

  // Two things topbar.css relies on above the phone breakpoint. The space inside .brand-sub is
  // where a narrow wordmark may break. The account item comes last, so when the buttons wrap
  // it is on the last row and its menu, anchored to the button, covers no other row.
  it("keeps the markup the wrapped bar relies on", async () => {
    api.mockResolvedValue({ version: "9.9.9", runtime: "local" });
    await mount();
    expect(host!.querySelector(".brand-sub")!.textContent).toBe(" Console");
    expect(host!.querySelector(".brand-name")!.textContent).toBe("Agent Fleet Console");
    expect(host!.querySelector(".topbar-right")!.lastElementChild!.matches(".acct:not(.appr)")).toBe(true);
  });
});
