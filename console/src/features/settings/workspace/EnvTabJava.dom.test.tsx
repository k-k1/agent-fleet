// The Java row of the toolchains tab. What matters is that selecting a version never
// leaves the member with nothing happening:
//   1. the install button appears only for a major that is not installed yet
//   2. the button POSTs /env/jdk-install, polls to completion, then refetches the list
//   3. the option itself reads as "not installed" (finding out after selecting is too late)
//   4. an installed major shows its exact version, and offers an update only when the
//      agent says a newer patch exists
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
const apiJSON = vi.fn();
vi.mock("../../../core/api/client.ts", () => ({
  api: (...args: unknown[]) => api(...args),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
  getTenant: () => "default",
  errText: (e: { message?: string }) => e?.message || "",
  isTransientErr: () => false,
  raw: () => Promise.resolve(new Response("")),
}));
vi.mock("../../../core/store/workspace.ts", () => ({
  useWorkspaceStore: (sel: (s: unknown) => unknown) => sel({ state: "running", start: () => {} }),
  wsStartBusy: () => false,
}));
vi.mock("../../sessions/store.ts", () => ({
  useSessionsStore: (sel: (s: unknown) => unknown) => sel({ sessions: [] }),
}));
const toast = vi.fn();
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => async () => true }));
vi.mock("../hostUpdate.ts", () => ({ useHostUpdate: () => null }));

import { EnvTab } from "./EnvTab.tsx";

const toolchains = (installed: string[], java: string, versions: Record<string, string> = {}) => ({
  node: "system",
  java,
  go: "system",
  timezone: "Asia/Tokyo",
  java_available: ["8", "17", "21"],
  java_installed: installed,
  java_versions: versions,
  node_options: ["system", "22"],
  go_options: ["system"],
  tz_options: ["Asia/Tokyo"],
});

let root: Root | null = null;
let host: HTMLDivElement | null = null;

async function mount() {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<EnvTab />);
  });
  await act(async () => {
    await Promise.resolve();
  });
}

beforeEach(() => {
  api.mockReset();
  apiJSON.mockReset();
  toast.mockReset();
  localStorage.clear();
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
});

const javaBtn = () => document.querySelector<HTMLButtonElement>(".env-java-pick button");

describe("EnvTab Java row", () => {
  it("shows no button when the selected major is already installed", async () => {
    api.mockImplementation((path: string) =>
      Promise.resolve(path === "api/env/toolchains" ? toolchains(["21"], "21") : {}),
    );
    await mount();
    expect(javaBtn()).toBeNull();
  });

  it("shows the install button and its note for a major that is not installed", async () => {
    api.mockImplementation((path: string) =>
      Promise.resolve(path === "api/env/toolchains" ? toolchains(["21"], "17") : {}),
    );
    await mount();
    expect(javaBtn()).not.toBeNull();
    // The option itself has to read as "not installed".
    const opts = Array.from(document.querySelectorAll<HTMLOptionElement>(".env-java-pick option"));
    const absent = opts.find((o) => o.value === "17")!;
    const present = opts.find((o) => o.value === "21")!;
    expect(absent.textContent).not.toBe(present.textContent);
    expect(present.textContent).toBe("Temurin 21");
  });

  it("names each vendor in the options and installs the selected Corretto by its id", async () => {
    api.mockImplementation((path: string) =>
      Promise.resolve(
        path === "api/env/toolchains"
          ? {
              ...toolchains(["21", "corretto-21"], "corretto-17"),
              java_available: ["17", "corretto-17", "21", "corretto-21"],
            }
          : {},
      ),
    );
    apiJSON.mockResolvedValue({ state: "done", major: "corretto-17" });
    await mount();
    const opts = Array.from(document.querySelectorAll<HTMLOptionElement>(".env-java-pick option"));
    expect(opts.find((o) => o.value === "21")!.textContent).toBe("Temurin 21");
    expect(opts.find((o) => o.value === "corretto-21")!.textContent).toBe("Corretto 21");
    expect(opts.find((o) => o.value === "corretto-17")!.textContent).toContain("Corretto 17");
    const notes = Array.from(document.querySelectorAll(".ds-note"), (n) => n.textContent);
    expect(notes.some((t) => t?.includes("Corretto 17"))).toBe(true);
    await act(async () => {
      javaBtn()!.click();
    });
    expect(apiJSON).toHaveBeenCalledWith("api/env/jdk-install", "POST", { major: "corretto-17" });
  });

  it("starts the install on click, refetches the toolchains and drops the button", async () => {
    let installed = ["21"];
    api.mockImplementation((path: string) =>
      Promise.resolve(path === "api/env/toolchains" ? toolchains(installed, "17") : {}),
    );
    // The path where done comes back immediately (already present); polling itself is the
    // same usePolling as kiro.
    apiJSON.mockImplementation(async () => {
      installed = ["17", "21"];
      return { state: "done", major: "17", java_installed: installed };
    });
    await mount();

    await act(async () => {
      javaBtn()!.click();
    });
    expect(apiJSON).toHaveBeenCalledWith("api/env/jdk-install", "POST", { major: "17" });
    await act(async () => {
      await Promise.resolve();
    });
    // After the refetch 17 is installed, so the button goes away.
    expect(javaBtn()).toBeNull();
  });

  it("disables the button while installing, so nobody can start a second download", async () => {
    api.mockImplementation((path: string) =>
      Promise.resolve(path === "api/env/toolchains" ? toolchains(["21"], "17") : { state: "installing" }),
    );
    apiJSON.mockResolvedValue({ state: "installing", major: "17" });
    await mount();

    await act(async () => {
      javaBtn()!.click();
    });
    const btn = javaBtn()!;
    expect(btn.disabled).toBe(true);
    expect(btn.textContent).toBe("インストール中…");
    // The select is locked too: switching major mid-install would make it unreadable which
    // one is being installed.
    expect(document.querySelector<HTMLSelectElement>(".env-java-pick select")!.disabled).toBe(true);
  });

  it("shows the resolved version and offers an update when a newer patch exists", async () => {
    let versions: Record<string, string> = { "21": "21.0.11+10" };
    api.mockImplementation((path: string) => {
      if (path === "api/env/toolchains") return Promise.resolve(toolchains(["21"], "21", versions));
      if (path === "api/env/jdk-latest?major=21") {
        const cur = versions["21"];
        return Promise.resolve({
          major: "21",
          current: cur,
          latest: "21.0.13+9",
          update_available: cur !== "21.0.13+9",
        });
      }
      return Promise.resolve({});
    });
    apiJSON.mockImplementation(async () => {
      versions = { "21": "21.0.13+9" };
      return { state: "done", major: "21", java_installed: ["21"], java_versions: versions };
    });
    await mount();
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.querySelector(".env-java-version")!.textContent).toBe("21.0.11+10");
    expect(javaBtn()!.textContent).toBe("21.0.13+9 に更新");

    await act(async () => {
      javaBtn()!.click();
    });
    expect(apiJSON).toHaveBeenCalledWith("api/env/jdk-install", "POST", { major: "21" });
    await act(async () => {
      await Promise.resolve();
    });
    await act(async () => {
      await Promise.resolve();
    });
    // After the refetch the resolved version is the new one and there is nothing to update.
    expect(document.querySelector(".env-java-version")!.textContent).toBe("21.0.13+9");
    expect(javaBtn()).toBeNull();
  });

  it("offers no update when the agent says the JDK is current or the lookup fails", async () => {
    for (const latest of [
      () => Promise.resolve({ major: "21", current: "21.0.13+9", latest: "21.0.13+9", update_available: false }),
      () => Promise.reject(new Error("jdk_latest_unavailable")),
    ]) {
      api.mockImplementation((path: string) => {
        if (path === "api/env/toolchains") return Promise.resolve(toolchains(["21"], "21", { "21": "21.0.13+9" }));
        if (path.startsWith("api/env/jdk-latest")) return latest();
        return Promise.resolve({});
      });
      await mount();
      await act(async () => {
        await Promise.resolve();
      });
      expect(document.querySelector(".env-java-version")!.textContent).toBe("21.0.13+9");
      expect(javaBtn()).toBeNull();
      act(() => root?.unmount());
      host?.remove();
    }
  });

  // A later lookup that says "current" (or fails) must take an earlier "newer patch"
  // away, e.g. after a restart brought the JDK up to date with the same version shown.
  it("drops an earlier update offer when a later lookup says current or fails", async () => {
    let answer: () => Promise<unknown> = () =>
      Promise.resolve({ major: "21", current: "21.0.11+10", latest: "21.0.13+9", update_available: true });
    let wsState = "running";
    const store = await import("../../../core/store/workspace.ts");
    const spy = vi.spyOn(store, "useWorkspaceStore").mockImplementation(((sel: (s: unknown) => unknown) =>
      sel({ state: wsState, start: () => {} })) as typeof store.useWorkspaceStore);
    api.mockImplementation((path: string) => {
      if (path === "api/env/toolchains") return Promise.resolve(toolchains(["21"], "21", { "21": "21.0.11+10" }));
      if (path.startsWith("api/env/jdk-latest")) return answer();
      return Promise.resolve({});
    });
    await mount();
    await act(async () => {
      await Promise.resolve();
    });
    expect(javaBtn()!.textContent).toBe("21.0.13+9 に更新");

    for (const next of [
      () => Promise.resolve({ major: "21", current: "21.0.11+10", latest: "21.0.11+10", update_available: false }),
      () => Promise.reject(new Error("jdk_latest_unavailable")),
    ]) {
      answer = next;
      // A stop/start cycle makes the row ask again.
      wsState = "stopped";
      await act(async () => {
        root!.render(<EnvTab />);
      });
      wsState = "running";
      await act(async () => {
        root!.render(<EnvTab />);
      });
      await act(async () => {
        await Promise.resolve();
      });
      expect(javaBtn()).toBeNull();
      // Bring the offer back for the next case.
      answer = () =>
        Promise.resolve({ major: "21", current: "21.0.11+10", latest: "21.0.13+9", update_available: true });
      wsState = "stopped";
      await act(async () => {
        root!.render(<EnvTab />);
      });
      wsState = "running";
      await act(async () => {
        root!.render(<EnvTab />);
      });
      await act(async () => {
        await Promise.resolve();
      });
      expect(javaBtn()!.textContent).toBe("21.0.13+9 に更新");
    }
    spy.mockRestore();
  });

  it("does not take another major's install for its own, running, finished or failed", async () => {
    api.mockImplementation((path: string) => {
      if (path === "api/env/toolchains") return Promise.resolve(toolchains(["21"], "21", { "21": "21.0.11+10" }));
      if (path.startsWith("api/env/jdk-latest"))
        return Promise.resolve({ major: "21", current: "21.0.11+10", latest: "21.0.13+9", update_available: true });
      return Promise.resolve({ state: "installing", major: "17" });
    });
    for (const [state, error] of [
      ["installing", ""],
      ["done", ""],
      ["error", "download failed"],
    ]) {
      apiJSON.mockReset();
      toast.mockReset();
      apiJSON.mockResolvedValue({ state, major: "17", error });
      await mount();
      await act(async () => {
        await Promise.resolve();
      });
      await act(async () => {
        javaBtn()!.click();
      });
      expect(apiJSON).toHaveBeenCalledWith("api/env/jdk-install", "POST", { major: "21" });
      expect(toast).toHaveBeenCalledWith(expect.stringContaining("Temurin 17"), { kind: "error" });
      // Not stuck in "installing": the member can press it again.
      const btn = javaBtn()!;
      expect(btn.disabled).toBe(false);
      expect(btn.textContent).toBe("21.0.13+9 に更新");
      act(() => root?.unmount());
      host?.remove();
    }
  });

  // The installer's own failure arrives as state "error" with a string, not an API error.
  it("reports its own install failure with the installer's message", async () => {
    api.mockImplementation((path: string) =>
      Promise.resolve(path === "api/env/toolchains" ? toolchains(["21"], "17") : {}),
    );
    apiJSON.mockResolvedValue({ state: "error", major: "17", error: "download failed" });
    await mount();
    await act(async () => {
      javaBtn()!.click();
    });
    expect(toast).toHaveBeenCalledWith(expect.stringContaining("download failed"));
  });

  it("names the version Install would fetch for an absent major, plain Install offline", async () => {
    for (const [latest, label] of [
      [() => Promise.resolve({ major: "17", current: "", latest: "17.0.21+9", update_available: false }), "17.0.21+9 をインストール"],
      [() => Promise.reject(new Error("jdk_latest_unavailable")), "インストール"],
    ] as const) {
      api.mockImplementation((path: string) => {
        if (path === "api/env/toolchains") return Promise.resolve(toolchains(["21"], "17"));
        if (path === "api/env/jdk-latest?major=17") return latest();
        return Promise.resolve({});
      });
      await mount();
      await act(async () => {
        await Promise.resolve();
      });
      expect(javaBtn()!.textContent).toBe(label);
      act(() => root?.unmount());
      host?.remove();
    }
  });
});
