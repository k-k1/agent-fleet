// RepoPicker gives each connected GitLab or Gitea / Forgejo a tab of its own (#5793), keyed by
// its host[:port], and lists its repositories and branches through the same Agent endpoints as
// GitHub and Bitbucket.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const apiMock = vi.fn();
vi.mock("../../core/api/client.ts", () => ({
  api: (...a: unknown[]) => apiMock(...a),
  apiJSON: vi.fn(),
  raw: vi.fn(),
  errText: (e: unknown) => String(e),
  getTenant: () => "",
  setTenant: () => {},
}));

const { RepoPicker } = await import("./RepoPicker.tsx");

let root: Root | null = null;
let host: HTMLDivElement;

const settle = async () =>
  act(async () => {
    for (let i = 0; i < 6; i++) await Promise.resolve();
  });

beforeEach(() => {
  apiMock.mockReset();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
});

describe("RepoPicker forges", () => {
  it("falls back to the only connected forge and picks a repository and branch from it", async () => {
    apiMock.mockImplementation((p: string) => {
      if (p === "api/connections")
        return Promise.resolve({
          github: { connected: false },
          bitbucket: { connected: false },
          forges: [{ host: "git.example.test:8443", kind: "gitea", base_url: "https://git.example.test:8443/forge", connected: true }],
        });
      if (p === "api/connections/git/git.example.test%3A8443/repos")
        return Promise.resolve({
          repos: [{ full_name: "me/demo", clone_url: "https://git.example.test:8443/forge/me/demo.git", private: true }],
        });
      if (p === "api/connections/git/git.example.test%3A8443/branches?repo=me%2Fdemo")
        return Promise.resolve({ branches: [{ name: "main", default: true }], default: "main" });
      return Promise.resolve({ error: { code: "unexpected", message: p } });
    });
    const onChange = vi.fn();
    await act(async () => root!.render(<RepoPicker onChange={onChange} />));
    await settle();

    const tab = [...host.querySelectorAll<HTMLButtonElement>(".provider-tabs button")].find((b) =>
      (b.textContent || "").includes("Gitea / Forgejo (git.example.test:8443)"),
    );
    expect(tab?.className).toContain("prov--active");

    const repo = [...host.querySelectorAll<HTMLButtonElement>(".repo-list button")].find((b) =>
      (b.textContent || "").includes("me/demo"),
    )!;
    await act(async () => repo.click());
    await settle();
    expect(onChange).toHaveBeenLastCalledWith({
      host: "git.example.test:8443",
      cloneUrl: "https://git.example.test:8443/forge/me/demo.git",
      fullName: "me/demo",
      branch: "main",
    });
  });
});
