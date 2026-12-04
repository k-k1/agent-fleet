// The new-release notice panel and its switch (control-plane/version_info.go). The server's
// answer drives everything on screen, so each state is a fixture: a newer release per
// deployment type, nothing newer, switched off, and a deployment type the notice does not apply to.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
const apiJSON = vi.fn();
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: (...args: unknown[]) => api(...args),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
}));

import { t } from "../../../lib/i18n/index.ts";
import { ReleaseNoticeAdminView } from "./adminReleaseNotice.tsx";

let root: Root | null = null;
let host: HTMLDivElement | null = null;

const status = (over: Record<string, unknown> = {}) => ({
  enabled: true,
  target: "compose",
  current: "0.54.0",
  latest: "0.55.0",
  url: "https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.55.0",
  ...over,
});

async function mount() {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<ReleaseNoticeAdminView />);
  });
  await act(async () => {
    await Promise.resolve();
  });
}

const box = () => host!.querySelector<HTMLInputElement>("#relnotice-enabled")!;
const text = () => host!.textContent ?? "";
const links = () => [...host!.querySelectorAll<HTMLAnchorElement>("a")];

beforeEach(() => {
  api.mockReset();
  apiJSON.mockReset();
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
});

describe("ReleaseNoticeAdminView", () => {
  it("names the newer release, links its notes, and gives the compose command and runbook", async () => {
    api.mockResolvedValue(status());
    await mount();
    expect(text()).toContain(t("admin.relnotice_available", { latest: "0.55.0", current: "0.54.0" }));
    expect(text()).toContain(t("admin.relnotice_cmd_compose"));
    const hrefs = links().map((a) => a.href);
    expect(hrefs).toContain("https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.55.0");
    expect(hrefs.some((h) => h.includes("/operate/run/upgrade/"))).toBe(true);
    expect(box().checked).toBe(true);
  });

  it("points ECS and Kubernetes at their own runbooks, with no compose command", async () => {
    for (const [target, path] of [
      ["ecs", "/operate/aws-ecs/upgrade/"],
      ["kubernetes", "/operate/kubernetes/upgrade/"],
    ] as const) {
      api.mockResolvedValue(status({ target }));
      await mount();
      expect(text()).not.toContain(t("admin.relnotice_cmd_compose"));
      expect(links().some((a) => a.href.includes(path))).toBe(true);
      act(() => root?.unmount());
      host?.remove();
    }
  });

  it("says nothing newer is known when the server names no release", async () => {
    api.mockResolvedValue(status({ latest: "", url: "" }));
    await mount();
    expect(text()).toContain(t("admin.relnotice_none"));
    expect(text()).not.toContain("0.55.0");
    expect(links()).toHaveLength(0);
  });

  it("PUTs the opposite of the box and draws the answer", async () => {
    api.mockResolvedValue(status());
    apiJSON.mockResolvedValue(status({ enabled: false, latest: "", url: "" }));
    await mount();
    await act(async () => {
      box().click();
    });
    expect(apiJSON).toHaveBeenCalledWith("api/admin/release-notice", "PUT", { enabled: false });
    expect(box().checked).toBe(false);
    expect(text()).toContain(t("admin.relnotice_off"));
    expect(links()).toHaveLength(0);
  });

  it("explains a deployment type the notice does not apply to", async () => {
    api.mockResolvedValue(status({ target: "", latest: "", url: "" }));
    await mount();
    expect(text()).toContain(t("admin.relnotice_native"));
    expect(text()).not.toContain(t("admin.relnotice_none"));
  });

  it("drops the old state when a PUT answers with nothing it can trust", async () => {
    api.mockResolvedValue(status());
    apiJSON.mockResolvedValue(null);
    await mount();
    await act(async () => {
      box().click();
    });
    expect(box().disabled).toBe(true);
    expect(links()).toHaveLength(0);
  });

  it("does not let a slow refresh put the old switch back over a successful change", async () => {
    let releaseSlow: (v: unknown) => void = () => {};
    api
      .mockResolvedValueOnce(status()) // the first load
      .mockReturnValueOnce(new Promise((r) => (releaseSlow = r))); // a refresh that is slow to answer
    apiJSON.mockResolvedValue(status({ enabled: false, latest: "", url: "" }));
    await mount();
    await act(async () => {
      host!.querySelector<HTMLButtonElement>("button.ghost")!.click(); // refresh: the slow read starts
    });
    await act(async () => {
      box().click(); // the user turns it off and the PUT succeeds
    });
    expect(box().checked).toBe(false);
    await act(async () => {
      releaseSlow(status()); // the old "on" arrives late
    });
    expect(box().checked).toBe(false);
    expect(links()).toHaveLength(0);
  });

  it("reads the state again when a PUT is refused, instead of keeping the switch as it was", async () => {
    api.mockResolvedValueOnce(status()).mockResolvedValue(status({ enabled: false, latest: "", url: "" }));
    apiJSON.mockResolvedValue({ error: { code: "internal", message: "internal error" } });
    await mount();
    await act(async () => {
      box().click();
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(api).toHaveBeenCalledTimes(2);
    expect(box().checked).toBe(false);
  });

  it("keeps refresh off while a change is being saved", async () => {
    api.mockResolvedValue(status());
    let finish: (v: unknown) => void = () => {};
    apiJSON.mockReturnValue(new Promise((r) => (finish = r)));
    await mount();
    await act(async () => {
      box().click();
    });
    expect(host!.querySelector<HTMLButtonElement>("button.ghost")!.disabled).toBe(true);
    await act(async () => {
      finish(status({ enabled: false, latest: "", url: "" }));
    });
    expect(host!.querySelector<HTMLButtonElement>("button.ghost")!.disabled).toBe(false);
    expect(box().checked).toBe(false);
  });

  it("does not leave the old switch operable when a refused PUT cannot be re-read either", async () => {
    api.mockResolvedValueOnce(status()).mockRejectedValue(new Error("down"));
    apiJSON.mockResolvedValue({ error: { code: "internal", message: "internal error" } });
    await mount();
    await act(async () => {
      box().click();
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(box().disabled).toBe(true);
    expect(links()).toHaveLength(0);
  });

  it("treats an empty 2xx body as unreadable, not as a confirmed state", async () => {
    api.mockResolvedValue({});
    await mount();
    expect(box().disabled).toBe(true);
    expect(text()).toContain(t("admin.load_error"));
    expect(text()).not.toContain(t("admin.relnotice_none"));
  });

  it("says the answer was lost, but shows the state, when a PUT returns an empty body and the re-read works", async () => {
    api.mockResolvedValueOnce(status()).mockResolvedValue(status({ enabled: false, latest: "", url: "" }));
    apiJSON.mockResolvedValue({});
    await mount();
    await act(async () => {
      box().click();
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(box().checked).toBe(false);
    expect(box().disabled).toBe(false);
    expect(text()).toContain(t("admin.relnotice_save_error"));
    expect(text()).not.toContain(t("admin.relnotice_unknown"));
  });

  it("does not trust a PUT body that carries the switch but not the rest of the status", async () => {
    api.mockResolvedValueOnce(status()).mockResolvedValue(status({ enabled: false, latest: "", url: "" }));
    apiJSON.mockResolvedValue({ enabled: false });
    await mount();
    await act(async () => {
      box().click();
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(api).toHaveBeenCalledTimes(2); // it re-read instead of drawing the partial body
    expect(text()).toContain(t("admin.relnotice_current", { version: "0.54.0" }));
  });

  it("says the state is unknown, with the switch off and no link, when an empty PUT body is followed by a failed re-read", async () => {
    api.mockResolvedValueOnce(status()).mockRejectedValue(new Error("down"));
    apiJSON.mockResolvedValue({});
    await mount();
    await act(async () => {
      box().click();
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(text()).toContain(t("admin.relnotice_unknown"));
    expect(text()).not.toContain(t("admin.relnotice_save_error"));
    expect(box().disabled).toBe(true);
    expect(links()).toHaveLength(0);
  });
});
