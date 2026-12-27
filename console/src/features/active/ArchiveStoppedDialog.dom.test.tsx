// "Archive stopped sessions in worktrees…" (#5354): the heading menu that opens it, the worktree
// selection and scope, what is sent, a session resumed after the preview, and a partial failure.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Session } from "../../types/session.ts";

const { raw, rail } = vi.hoisted(() => ({
  raw: vi.fn(async (_url: string, _init?: RequestInit): Promise<unknown> => ({ ok: true, status: 200, json: async () => ({ results: [] }) })),
  rail: { launchKinds: ["claude"] as string[], access: { kinds: null, refresh: async () => {} } },
}));
vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  api: async () => ({}),
  raw,
  sessionDelete: async () => ({ ok: true, status: 200 }),
  errText: () => "",
  sessionSetLock: async () => ({ ok: true }),
  sessionKeepAwake: async () => ({ ok: true }),
  sessionStopAfterTurn: async () => ({ ok: true }),
  isTransientErr: () => false,
  getTenant: () => "",
  getUser: () => "",
}));
vi.mock("../repos/useRepoRail.ts", () => ({ useRepoRailContext: () => rail }));
vi.mock("../repos/useQuickLaunch.ts", () => ({ useQuickLaunch: () => async () => undefined }));

const { ActiveSection } = await import("./ActiveSection.tsx");
const { ArchiveStoppedHost } = await import("./ArchiveStoppedDialog.tsx");
const { useArchiveStoppedTarget } = await import("./archiveStoppedStore.ts");
const { foldScopeKey, setFoldScope } = await import("../../lib/foldStore.ts");
const { useLayoutStore } = await import("../../layout/store.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { useReposStore } = await import("../repos/store.ts");
const { setSettings } = await import("../../lib/settings.ts");

let root: Root | null = null;
let host: HTMLDivElement;
const flush = () => act(async () => { await new Promise((r) => setTimeout(r, 5)); });

const wtRepo = (slug: string, branch: string) => ({
  name: "app@" + slug, path: "/home/dev/repos/app@" + slug, worktree: true, parent: "app", branch,
  remote: "github.com", remotePath: "acme/app", createdAt: "2026-11-0" + (slug === "a" ? 1 : 2) + "T00:00:00Z",
});
const inWt = (name: string, slug: string, extra: Partial<Session> = {}): Session => ({
  name, kind: "claude", alive: false, createdAt: "2026-11-01T00:00:00Z", repo: "app@" + slug, dir: "/home/dev/repos/app@" + slug,
  place: { kind: "worktree", id: "app@" + slug, parent: "app" }, worktree: true, ...extra,
});

// A heading exists only while the repository lists a session: a running one in the base checkout.
async function render(list: Session[]) {
  const sessions = list.some((s) => s.name === "live") ? list : [LIVE, ...list];
  useSessionsStore.setState({ sessions, owner: foldScopeKey(), refresh: async () => {} });
  await act(async () => {
    root!.render(<ToastProvider><ConfirmProvider><ActiveSection /><ArchiveStoppedHost /></ConfirmProvider></ToastProvider>);
  });
  await flush();
}
const heading = () => host.querySelector<HTMLElement>(".act-gtitle")!;
const rightClick = async () => {
  await act(async () => {
    heading().dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 }));
  });
};
const dialog = () => document.body.querySelector<HTMLElement>(".act-arch");
const row = (folder: string) => dialog()!.querySelector<HTMLElement>(`[data-archive-worktree="${folder}"]`)!;
const box = (folder: string) => row(folder).querySelector<HTMLInputElement>("input[type=checkbox]")!;
const click = (el: Element) => act(async () => { (el as HTMLElement).click(); });
const doBtn = () => [...dialog()!.querySelectorAll<HTMLButtonElement>("footer button")].find((b) => /^Archive \d/.test(b.textContent || ""))!;
const openDialog = async () => {
  await rightClick();
  await click(document.body.querySelector<HTMLElement>(".act-gmenu [role=menuitem]")!);
};
const body = (names: string[], outcome: Record<string, [string, string?]> = {}) => ({
  ok: true, status: 200,
  json: async () => ({ results: names.map((n) => ({ name: n, outcome: outcome[n]?.[0] ?? "archived", reason: outcome[n]?.[1] })) }),
});
const sent = (): string[][] => raw.mock.calls.map((c) => (JSON.parse(String(c[1]?.body)) as { names: string[] }).names);

beforeEach(() => {
  localStorage.clear();
  raw.mockReset();
  setSettings({ workingSets: [], workingSetActive: "" });
  useWorkspaceStore.setState({ state: "running" });
  setFoldScope({ user: "u", tenant: "t1" });
  useReposStore.setState({
    repos: [{ name: "app", path: "/home/dev/repos/app", remote: "github.com", remotePath: "acme/app" }, wtRepo("a", "feature/a"), wtRepo("b", "feature/b")],
    loaded: true,
  });
  useArchiveStoppedTarget.getState().close();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
  document.body.innerHTML = "";
});

const LIVE = { name: "live", kind: "claude", alive: true, state: "idle", repo: "app", dir: "/home/dev/repos/app", place: { kind: "repo" as const, id: "app" } } satisfies Session;

describe("Active heading menu", () => {
  it("opens from a right click, and from the Menu key on the heading", async () => {
    await render([LIVE, inWt("s1", "a")]);
    await rightClick();
    expect(document.body.querySelector(".act-gmenu [role=menuitem]")?.textContent).toContain("Archive stopped sessions in worktrees…");
    await act(async () => { document.body.dispatchEvent(new MouseEvent("mousedown", { bubbles: true })); });
    expect(document.body.querySelector(".act-gmenu")).toBeNull();
    await act(async () => {
      host.querySelector(".act-gfold")!.dispatchEvent(new KeyboardEvent("keydown", { key: "ContextMenu", bubbles: true, cancelable: true }));
    });
    expect(document.body.querySelector(".act-gmenu")).not.toBeNull();
  });

  it("is not offered while the workspace is stopped", async () => {
    useWorkspaceStore.setState({ state: "stopped" });
    await render([LIVE]);
    await rightClick();
    expect(document.body.querySelector(".act-gmenu")).toBeNull();
  });
});

describe("ArchiveStoppedDialog", () => {
  it("lists the worktrees with their counts, sessions hidden by the recent-stop window included", async () => {
    await render([
      LIVE,
      inWt("old", "a", { stoppedAt: "2020-01-01T00:00:00Z" }),
      inWt("lk", "a", { locked: true }),
      inWt("b1", "b"),
      // A stopped session in the base checkout is never offered.
      { name: "base", kind: "claude", alive: false, repo: "app", dir: "/home/dev/repos/app", place: { kind: "repo", id: "app" } },
    ]);
    await openDialog();
    expect([...dialog()!.querySelectorAll(".act-arch-folder")].map((e) => e.textContent)).toEqual(["app@a", "app@b"]);
    expect(row("app@a").textContent).toContain("feature/a");
    expect(row("app@a").querySelector(".act-arch-counts")?.textContent).toBe("1 to archive · 1 skipped");
    expect(row("app@a").textContent).toContain("Locked against deletion");
    expect(row("app@b").querySelector(".act-arch-counts")?.textContent).toBe("1 to archive");
    expect(dialog()!.textContent).not.toContain("base");
  });

  it("sends only the sessions of the selected worktrees", async () => {
    raw.mockResolvedValue(body(["s1"]));
    await render([inWt("s1", "a"), inWt("s2", "b"), inWt("lk", "a", { locked: true })]);
    await openDialog();
    expect(doBtn().disabled).toBe(true);
    await click(box("app@a"));
    expect(doBtn().textContent).toBe("Archive 1 session");
    await click(doBtn());
    await flush();
    expect(raw).toHaveBeenCalledTimes(1);
    expect(raw.mock.calls[0]![0]).toBe("api/sessions/archive-stopped");
    expect(sent()).toEqual([["s1"]]);
  });

  it("is scoped to one worktree, preselected, when opened for it", async () => {
    await render([inWt("s1", "a"), inWt("s2", "b")]);
    await act(async () => { useArchiveStoppedTarget.getState().open({ groupKey: "r:github.com/acme/app", label: "app", folder: "app@b" }); });
    expect([...dialog()!.querySelectorAll(".act-arch-folder")].map((e) => e.textContent)).toEqual(["app@b"]);
    expect(box("app@b").checked).toBe(true);
  });

  it("reports a session resumed after the preview as skipped, and keeps it and its panes", async () => {
    raw.mockResolvedValue(body(["s1", "s2"], { s2: ["skipped", "live"] }));
    const closeSessionPanes = vi.spyOn(useLayoutStore.getState(), "closeSessionPanes");
    await render([inWt("s1", "a"), inWt("s2", "a")]);
    await openDialog();
    await click(box("app@a"));
    await click(doBtn());
    await flush();
    expect(dialog()!.querySelector(".act-arch-result")?.textContent).toContain("Archived 1, skipped 1, failed 0.");
    expect(dialog()!.querySelector(".act-arch-result")?.textContent).toContain("Running again");
    expect(closeSessionPanes.mock.calls.map((c) => c[0])).toEqual(["s1"]);
    closeSessionPanes.mockRestore();
  });

  it("counts a failed request as failed, closes no pane for it, and sends large selections in batches of 100", async () => {
    const many = Array.from({ length: 101 }, (_, i) => inWt("m" + i, "a"));
    raw.mockResolvedValueOnce(body(many.slice(0, 100).map((s) => s.name)));
    raw.mockResolvedValueOnce({ ok: false, status: 502, json: async () => ({}) });
    const closeSessionPanes = vi.spyOn(useLayoutStore.getState(), "closeSessionPanes");
    await render(many);
    await openDialog();
    await click(box("app@a"));
    await click(doBtn());
    await flush();
    expect(sent().map((n) => n.length)).toEqual([100, 1]);
    expect(dialog()!.querySelector(".act-arch-result")?.textContent).toContain("Archived 100, skipped 0, failed 1.");
    expect(closeSessionPanes).toHaveBeenCalledTimes(100);
    expect(dialog()!.querySelector(".act-arch-s--failed")).not.toBeNull();
    closeSessionPanes.mockRestore();
  });

  it("keeps a failed session in the list after the refresh", async () => {
    raw.mockResolvedValue(body(["s1", "s2"], { s2: ["failed", "boom"] }));
    await render([inWt("s1", "a"), inWt("s2", "a")]);
    await openDialog();
    await click(box("app@a"));
    // The refresh the dialog asks for after a run: the archived session leaves the list.
    await act(async () => { useSessionsStore.setState({ refresh: async () => useSessionsStore.setState({ sessions: [LIVE, inWt("s2", "a")] }) }); });
    await click(doBtn());
    await flush();
    expect(dialog()!.querySelector(".act-arch-s--failed")?.textContent).toContain("boom");
    expect(row("app@a").querySelector(".act-arch-counts")?.textContent).toBe("1 to archive");
  });

  it("keeps going after a failed batch in the middle, and closes panes only for the batches that were archived", async () => {
    const many = Array.from({ length: 201 }, (_, i) => inWt("m" + i, "a"));
    raw.mockResolvedValueOnce(body(many.slice(0, 100).map((s) => s.name)));
    raw.mockRejectedValueOnce(new Error("network"));
    raw.mockResolvedValueOnce(body(many.slice(200).map((s) => s.name)));
    const closeSessionPanes = vi.spyOn(useLayoutStore.getState(), "closeSessionPanes");
    await render(many);
    await openDialog();
    await click(box("app@a"));
    await click(doBtn());
    await flush();
    expect(sent().map((n) => n.length)).toEqual([100, 100, 1]);
    expect(dialog()!.querySelector(".act-arch-result")?.textContent).toContain("Archived 101, skipped 0, failed 100.");
    expect(closeSessionPanes).toHaveBeenCalledTimes(101);
    closeSessionPanes.mockRestore();
  });

  it("stops sending, and touches no pane, once the member or tenant changed during a run", async () => {
    const many = Array.from({ length: 101 }, (_, i) => inWt("m" + i, "a"));
    let answer: (v: unknown) => void = () => {};
    raw.mockReturnValueOnce(new Promise((r) => { answer = r; }));
    const closeSessionPanes = vi.spyOn(useLayoutStore.getState(), "closeSessionPanes");
    await render(many);
    await openDialog();
    await click(box("app@a"));
    await click(doBtn());
    await act(async () => { setFoldScope({ user: "u", tenant: "t2" }); });
    await act(async () => { answer(body(many.slice(0, 100).map((s) => s.name))); });
    await flush();
    expect(raw).toHaveBeenCalledTimes(1);
    expect(closeSessionPanes).not.toHaveBeenCalled();
    expect(dialog()).toBeNull();
    closeSessionPanes.mockRestore();
  });

  it("does not resume a run after a switch away and back, nor keep a menu opened before the switch", async () => {
    const many = Array.from({ length: 101 }, (_, i) => inWt("m" + i, "a"));
    let answer: (v: unknown) => void = () => {};
    raw.mockReturnValueOnce(new Promise((r) => { answer = r; }));
    await render(many);
    await openDialog();
    await click(box("app@a"));
    await click(doBtn());
    await act(async () => { setFoldScope({ user: "u", tenant: "t2" }); });
    await act(async () => { setFoldScope({ user: "u", tenant: "t1" }); });
    await act(async () => { answer(body(many.slice(0, 100).map((s) => s.name))); });
    await flush();
    expect(raw).toHaveBeenCalledTimes(1);
    expect(dialog()).toBeNull();
    // A menu left open across a switch is gone, and cannot open the dialog in the new scope.
    await rightClick();
    expect(document.body.querySelector(".act-gmenu")).not.toBeNull();
    await act(async () => { setFoldScope({ user: "u", tenant: "t2" }); });
    await act(async () => { setFoldScope({ user: "u", tenant: "t1" }); });
    expect(document.body.querySelector(".act-gmenu")).toBeNull();
  });

  it("brings a restored session back after the archived row left the list", async () => {
    raw.mockResolvedValue(body(["s1"]));
    await render([inWt("s1", "a"), inWt("s2", "a")]);
    await openDialog();
    await click(box("app@a"));
    await act(async () => { useSessionsStore.setState({ refresh: async () => {} }); });
    await click(doBtn());
    await flush();
    expect(row("app@a").querySelector(".act-arch-counts")?.textContent).toBe("1 to archive");
    // The refreshed list no longer has s1; later another tab restores it.
    await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s2", "a")] }); });
    await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s1", "a"), inWt("s2", "a")] }); });
    expect(row("app@a").querySelector(".act-arch-counts")?.textContent).toBe("2 to archive");
  });

  it("keeps a restored session visible when the refreshed list arrives before the answer", async () => {
    let answer: (v: unknown) => void = () => {};
    raw.mockReturnValueOnce(new Promise((r) => { answer = r; }));
    await render([inWt("s1", "a"), inWt("s2", "a")]);
    await openDialog();
    await click(box("app@a"));
    await click(doBtn());
    // The list drops s1 first, then the POST answers, then another tab restores s1.
    await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s2", "a")] }); });
    await act(async () => { answer(body(["s1", "s2"])); });
    await flush();
    await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s1", "a")] }); });
    expect(row("app@a").querySelector(".act-arch-counts")?.textContent).toBe("1 to archive");
  });

  it("offers a session again that left the list and was restored before the answer arrived", async () => {
    let answer: (v: unknown) => void = () => {};
    raw.mockReturnValueOnce(new Promise((r) => { answer = r; }));
    await render([inWt("s1", "a"), inWt("s2", "a")]);
    await openDialog();
    await click(box("app@a"));
    await click(doBtn());
    // s1 leaves the list (pushed), another tab restores it, and only then does the POST answer.
    await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s2", "a")] }); });
    await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s1", "a"), inWt("s2", "a")] }); });
    await act(async () => { answer(body(["s1", "s2"])); });
    await flush();
    expect(dialog()!.querySelector(".act-arch-result")?.textContent).toContain("Archived 2, skipped 0, failed 0.");
    expect(row("app@a").querySelector(".act-arch-counts")?.textContent).toBe("1 to archive");
  });

  it("offers a session again when its removal and restore land in one render", async () => {
    let answer: (v: unknown) => void = () => {};
    raw.mockReturnValueOnce(new Promise((r) => { answer = r; }));
    await render([inWt("s1", "a")]);
    await openDialog();
    await click(box("app@a"));
    await click(doBtn());
    await act(async () => {
      useSessionsStore.setState({ sessions: [LIVE] });
      useSessionsStore.setState({ sessions: [LIVE, inWt("s1", "a")] });
    });
    await act(async () => { answer(body(["s1"])); });
    await flush();
    expect(row("app@a").querySelector(".act-arch-counts")?.textContent).toBe("1 to archive");
  });

  it("keeps a session hidden that another tab archived and restored while the batch was in flight, until the refreshed list says", async () => {
    let answer: (v: unknown) => void = () => {};
    raw.mockReturnValueOnce(new Promise((r) => { answer = r; }));
    let land: () => void = () => {};
    await render([inWt("s1", "a"), inWt("s3", "b")]);
    await openDialog();
    await click(box("app@a"));
    await act(async () => {
      const waiting: (() => void)[] = [];
      land = () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s3", "b")] }); waiting.splice(0).forEach((r) => r()); };
      useSessionsStore.setState({ refresh: () => new Promise<void>((r) => { waiting.push(r); }) });
    });
    await click(doBtn());
    // Another tab archives and restores s1; this batch's POST then really archives it, and its
    // answer comes before the removal has reached the list.
    await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s3", "b")] }); });
    await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s1", "a"), inWt("s3", "b")] }); });
    await act(async () => { answer(body(["s1"])); });
    await flush();
    expect(dialog()!.querySelector('[data-archive-worktree="app@a"]')).toBeNull();
    await act(async () => { land(); });
    await flush();
    expect(dialog()!.querySelector('[data-archive-worktree="app@a"]')).toBeNull();
    expect(sent()).toEqual([["s1"]]);
  });

  it("shows a session again that was restored after the batch archived it, once the refreshed list has it", async () => {
    let answer: (v: unknown) => void = () => {};
    raw.mockReturnValueOnce(new Promise((r) => { answer = r; }));
    let land: () => void = () => {};
    await render([inWt("s1", "a"), inWt("s3", "b")]);
    await openDialog();
    await click(box("app@a"));
    // The refreshed list will still have s1: it was restored after the archive.
    await act(async () => {
      const waiting: (() => void)[] = [];
      land = () => waiting.splice(0).forEach((r) => r());
      useSessionsStore.setState({ refresh: () => new Promise<void>((r) => { waiting.push(r); }) });
    });
    await click(doBtn());
    await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s3", "b")] }); });
    await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s1", "a"), inWt("s3", "b")] }); });
    await act(async () => { answer(body(["s1"])); });
    await flush();
    expect(dialog()!.querySelector('[data-archive-worktree="app@a"]')).toBeNull();
    await act(async () => { land(); });
    await flush();
    expect(row("app@a").querySelector(".act-arch-counts")?.textContent).toBe("1 to archive");
  });

  it("shows a restored session again once the short limit passes when the deciding read never answers", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      let answer: (v: unknown) => void = () => {};
      raw.mockReturnValueOnce(new Promise((r) => { answer = r; }));
      await render([inWt("s1", "a"), inWt("s3", "b")]);
      await openDialog();
      await click(box("app@a"));
      await act(async () => { useSessionsStore.setState({ refresh: () => new Promise(() => {}) }); });
      await click(doBtn());
      await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s3", "b")] }); });
      await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s1", "a"), inWt("s3", "b")] }); });
      await act(async () => { answer(body(["s1"])); });
      await act(async () => { await vi.advanceTimersByTimeAsync(100); });
      // The run is over and Close works while the row is held back.
      expect(dialog()!.querySelector('[data-archive-worktree="app@a"]')).toBeNull();
      expect(dialog()!.querySelector(".act-arch-result")).not.toBeNull();
      expect([...dialog()!.querySelectorAll<HTMLButtonElement>("footer button")].find((b) => b.textContent === "Close")!.disabled).toBe(false);
      await act(async () => { await vi.advanceTimersByTimeAsync(9_000); });
      expect(row("app@a").querySelector(".act-arch-counts")?.textContent).toBe("1 to archive");
    } finally {
      vi.useRealTimers();
    }
  });

  it("shows a restored session again when the deciding read leaves the list as it was", async () => {
    let answer: (v: unknown) => void = () => {};
    raw.mockReturnValueOnce(new Promise((r) => { answer = r; }));
    await render([inWt("s1", "a"), inWt("s3", "b")]);
    await openDialog();
    await click(box("app@a"));
    await act(async () => { useSessionsStore.setState({ refresh: async () => {} }); });
    await click(doBtn());
    await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s3", "b")] }); });
    await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s1", "a"), inWt("s3", "b")] }); });
    await act(async () => { answer(body(["s1"])); });
    await flush();
    expect(row("app@a").querySelector(".act-arch-counts")?.textContent).toBe("1 to archive");
  });

  it("does not let a late read of an earlier run unhide a name a later run archived", async () => {
    let answer1: (v: unknown) => void = () => {};
    raw.mockReturnValueOnce(new Promise((r) => { answer1 = r; })).mockResolvedValueOnce(body(["s1"]));
    await render([inWt("s1", "a"), inWt("s3", "b")]);
    await openDialog();
    await click(box("app@a"));
    const waiting: (() => void)[] = [];
    await act(async () => { useSessionsStore.setState({ refresh: () => new Promise<void>((r) => { waiting.push(r); }) }); });
    await click(doBtn());
    // Run 1: s1 left and came back during the request, so it is doubtful and its read is pending.
    await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s3", "b")] }); });
    await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s1", "a"), inWt("s3", "b")] }); });
    await act(async () => { answer1(body(["s1"])); });
    await flush();
    expect(dialog()!.querySelector('[data-archive-worktree="app@a"]')).toBeNull();
    // Another tab archives and restores s1 again: the subscription shows it, and run 2 archives it.
    await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s3", "b")] }); });
    await act(async () => { useSessionsStore.setState({ sessions: [LIVE, inWt("s1", "a"), inWt("s3", "b")] }); });
    await click(doBtn());
    await flush();
    expect(sent()).toEqual([["s1"], ["s1"]]);
    expect(dialog()!.querySelector('[data-archive-worktree="app@a"]')).toBeNull();
    // Run 1's read comes back late (a push made it not apply): run 2's hold must stay.
    await act(async () => { waiting.shift()!(); });
    await flush();
    expect(dialog()!.querySelector('[data-archive-worktree="app@a"]')).toBeNull();
    expect(sent()).toEqual([["s1"], ["s1"]]);
  });

  it("starts the limit of a doubtful name at its own batch's answer, not after the last batch", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const names = Array.from({ length: 101 }, (_, i) => "n" + String(i + 1).padStart(3, "0"));
      const list = () => names.map((n) => inWt(n, "a"));
      let answer1: (v: unknown) => void = () => {};
      raw.mockReturnValueOnce(new Promise((r) => { answer1 = r; })).mockReturnValueOnce(new Promise(() => {}));
      await render(list());
      await openDialog();
      await click(box("app@a"));
      await act(async () => { useSessionsStore.setState({ refresh: () => new Promise(() => {}) }); });
      await click(doBtn());
      // A name of batch 1 leaves the list and comes back while that POST is in flight.
      const doubtful = sent()[0][0];
      await act(async () => { useSessionsStore.setState({ sessions: [LIVE, ...list().filter((x) => x.name !== doubtful)] }); });
      await act(async () => { useSessionsStore.setState({ sessions: [LIVE, ...list()] }); });
      await act(async () => { answer1(body(sent()[0])); });
      await act(async () => { await vi.advanceTimersByTimeAsync(100); });
      // Batch 1 is answered, batch 2's POST never is: only the 101st name is left on screen.
      expect(sent().length).toBe(2);
      expect(row("app@a").querySelector(".act-arch-counts")?.textContent).toBe("1 to archive");
      await act(async () => { await vi.advanceTimersByTimeAsync(9_000); });
      expect(row("app@a").querySelector(".act-arch-counts")?.textContent).toBe("2 to archive");
    } finally {
      vi.useRealTimers();
    }
  });

  it("releases a name held since an earlier run when it leaves the list and returns in one render", async () => {
    raw.mockResolvedValue(body(["s1"]));
    await render([inWt("s1", "a"), inWt("s3", "b")]);
    await openDialog();
    await click(box("app@a"));
    await click(doBtn());
    await flush();
    // The list is stale: it still has s1, which the answer archived, so it stays hidden.
    expect(dialog()!.querySelector('[data-archive-worktree="app@a"]')).toBeNull();
    await act(async () => {
      useSessionsStore.setState({ sessions: [LIVE, inWt("s3", "b")] });
      useSessionsStore.setState({ sessions: [LIVE, inWt("s1", "a"), inWt("s3", "b")] });
    });
    expect(row("app@a").querySelector(".act-arch-counts")?.textContent).toBe("1 to archive");
  });

  it("counts a request that never answers as failed once its time is up, without holding the dialog", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      raw.mockReturnValue(new Promise(() => {}));
      await render([inWt("s1", "a")]);
      await openDialog();
      await click(box("app@a"));
      await click(doBtn());
      await act(async () => { await vi.advanceTimersByTimeAsync(31_000); });
      expect(dialog()!.querySelector(".act-arch-result")?.textContent).toContain("Archived 0, skipped 0, failed 1.");
      expect(doBtn().disabled).toBe(false);
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not offer a session that was archived again while the refreshed list is still on its way", async () => {
    raw.mockResolvedValue(body(["s1", "s2"], { s2: ["failed", "boom"] }));
    await render([inWt("s1", "a"), inWt("s2", "a")]);
    await openDialog();
    await click(box("app@a"));
    // The refresh never lands: the archived session must still leave the candidates.
    await act(async () => { useSessionsStore.setState({ refresh: () => new Promise(() => {}) }); });
    await click(doBtn());
    await flush();
    expect(dialog()!.querySelector(".act-arch-result")).not.toBeNull();
    await click(doBtn());
    await flush();
    expect(sent()).toEqual([["s1", "s2"], ["s2"]]);
  });
});

describe("heading menu focus", () => {
  it("puts focus back on the heading when Tab closes the menu", async () => {
    await render([inWt("s1", "a")]);
    const fold = host.querySelector<HTMLElement>(".act-gfold")!;
    fold.focus();
    await act(async () => { fold.dispatchEvent(new KeyboardEvent("keydown", { key: "ContextMenu", bubbles: true, cancelable: true })); });
    const item = document.body.querySelector<HTMLElement>(".act-gmenu [role=menuitem]")!;
    item.focus();
    await act(async () => { item.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true })); });
    expect(document.body.querySelector(".act-gmenu")).toBeNull();
    expect(document.activeElement).toBe(fold);
  });

  it("hands focus back to the heading on Escape, and when the dialog closes", async () => {
    raw.mockResolvedValue(body([]));
    await render([inWt("s1", "a")]);
    const fold = host.querySelector<HTMLElement>(".act-gfold")!;
    fold.focus();
    await act(async () => { fold.dispatchEvent(new KeyboardEvent("keydown", { key: "ContextMenu", bubbles: true, cancelable: true })); });
    const item = document.body.querySelector<HTMLElement>(".act-gmenu [role=menuitem]")!;
    item.focus();
    await act(async () => { document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
    expect(document.body.querySelector(".act-gmenu")).toBeNull();
    expect(document.activeElement).toBe(fold);
    // Through the dialog: Close returns to the heading, not to <body>.
    await act(async () => { fold.dispatchEvent(new KeyboardEvent("keydown", { key: "ContextMenu", bubbles: true, cancelable: true })); });
    await click(document.body.querySelector(".act-gmenu [role=menuitem]")!);
    await click([...dialog()!.querySelectorAll<HTMLButtonElement>("footer button")].find((b) => b.textContent === "Cancel")!);
    expect(dialog()).toBeNull();
    expect(document.activeElement).toBe(fold);
  });

  it("does not fold the heading with the click that follows a touch long press, but folds on the next tap", async () => {
    await render([inWt("s1", "a")]);
    const fold = host.querySelector<HTMLElement>(".act-gfold")!;
    await act(async () => {
      const ev = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 });
      Object.defineProperty(ev, "pointerType", { value: "touch" });
      fold.dispatchEvent(ev);
    });
    expect(document.body.querySelector(".act-gmenu")).not.toBeNull();
    await act(async () => { fold.click(); });
    expect(fold.getAttribute("aria-expanded")).toBe("true");
    await act(async () => { fold.click(); });
    expect(fold.getAttribute("aria-expanded")).toBe("false");
  });

  it("opens from the long-press timer alone, and the click after the lift does not fold the heading", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      await render([inWt("s1", "a")]);
      const head = heading();
      const fold = host.querySelector<HTMLElement>(".act-gfold")!;
      const touches = (e: Event) => Object.defineProperty(e, "touches", { value: [{ clientX: 5, clientY: 5 }] });
      await act(async () => {
        const down = new Event("pointerdown", { bubbles: true });
        Object.defineProperty(down, "pointerType", { value: "touch" });
        fold.dispatchEvent(down);
        fold.dispatchEvent(touches(new Event("touchstart", { bubbles: true, cancelable: true })));
        await vi.advanceTimersByTimeAsync(600);
      });
      expect(document.body.querySelector(".act-gmenu")).not.toBeNull();
      await act(async () => { fold.dispatchEvent(new Event("touchend", { bubbles: true, cancelable: true })); });
      await act(async () => { fold.click(); });
      expect(fold.getAttribute("aria-expanded")).toBe("true");
      expect(head).toBeTruthy();
    } finally {
      vi.useRealTimers();
    }
  });

  it("opens from the native contextmenu of a touch press that stayed in its scope", async () => {
    await render([inWt("s1", "a")]);
    const fold = host.querySelector<HTMLElement>(".act-gfold")!;
    await act(async () => {
      const down = new Event("pointerdown", { bubbles: true });
      Object.defineProperty(down, "pointerType", { value: "touch" });
      fold.dispatchEvent(down);
      const ev = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 });
      Object.defineProperty(ev, "pointerType", { value: "touch" });
      fold.dispatchEvent(ev);
    });
    expect(document.body.querySelector(".act-gmenu")).not.toBeNull();
  });

  it("does not open from the native contextmenu of a touch press that began in another scope", async () => {
    await render([inWt("s1", "a")]);
    const fold = host.querySelector<HTMLElement>(".act-gfold")!;
    await act(async () => {
      const down = new Event("pointerdown", { bubbles: true });
      Object.defineProperty(down, "pointerType", { value: "touch" });
      fold.dispatchEvent(down);
      const start = new Event("touchstart", { bubbles: true, cancelable: true });
      Object.defineProperty(start, "touches", { value: [{ clientX: 5, clientY: 5 }] });
      fold.dispatchEvent(start);
    });
    await act(async () => { setFoldScope({ user: "u", tenant: "t2" }); });
    await act(async () => { setFoldScope({ user: "u", tenant: "t1" }); });
    const ev = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 });
    Object.defineProperty(ev, "pointerType", { value: "touch" });
    await act(async () => { fold.dispatchEvent(ev); });
    expect(ev.defaultPrevented).toBe(true);
    expect(document.body.querySelector(".act-gmenu")).toBeNull();
    // A mouse right click is its own act, in the scope now.
    await rightClick();
    expect(document.body.querySelector(".act-gmenu")).not.toBeNull();
  });

  it("judges a touch contextmenu by a press that began with a pointerdown alone", async () => {
    await render([inWt("s1", "a")]);
    const fold = host.querySelector<HTMLElement>(".act-gfold")!;
    await act(async () => {
      const down = new Event("pointerdown", { bubbles: true });
      Object.defineProperty(down, "pointerType", { value: "touch" });
      fold.dispatchEvent(down);
    });
    await act(async () => { setFoldScope({ user: "u", tenant: "t2" }); });
    await act(async () => { setFoldScope({ user: "u", tenant: "t1" }); });
    const ev = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 });
    Object.defineProperty(ev, "pointerType", { value: "touch" });
    await act(async () => { fold.dispatchEvent(ev); });
    expect(document.body.querySelector(".act-gmenu")).toBeNull();
  });

  it("does not open from a touch contextmenu delivered on the lift of a press that began in another scope", async () => {
    await render([inWt("s1", "a")]);
    const fold = host.querySelector<HTMLElement>(".act-gfold")!;
    await act(async () => {
      const down = new Event("pointerdown", { bubbles: true });
      Object.defineProperty(down, "pointerType", { value: "touch" });
      fold.dispatchEvent(down);
    });
    await act(async () => { setFoldScope({ user: "u", tenant: "t2" }); });
    await act(async () => { setFoldScope({ user: "u", tenant: "t1" }); });
    await act(async () => {
      const up = new Event("pointerup", { bubbles: true });
      Object.defineProperty(up, "pointerType", { value: "touch" });
      fold.dispatchEvent(up);
      fold.dispatchEvent(new Event("touchend", { bubbles: true, cancelable: true }));
    });
    const ev = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 });
    Object.defineProperty(ev, "pointerType", { value: "touch" });
    await act(async () => { fold.dispatchEvent(ev); });
    expect(document.body.querySelector(".act-gmenu")).toBeNull();
  });

  it("still opens from the long-press timer when a mouse button is released over the heading meanwhile", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      await render([inWt("s1", "a")]);
      const fold = host.querySelector<HTMLElement>(".act-gfold")!;
      await act(async () => {
        const down = new Event("pointerdown", { bubbles: true });
        Object.defineProperty(down, "pointerType", { value: "touch" });
        fold.dispatchEvent(down);
        const start = new Event("touchstart", { bubbles: true, cancelable: true });
        Object.defineProperty(start, "touches", { value: [{ clientX: 5, clientY: 5 }] });
        fold.dispatchEvent(start);
        await vi.advanceTimersByTimeAsync(200);
        const up = new Event("pointerup", { bubbles: true });
        Object.defineProperty(up, "pointerType", { value: "mouse" });
        fold.dispatchEvent(up);
        await vi.advanceTimersByTimeAsync(400);
      });
      expect(document.body.querySelector(".act-gmenu")).not.toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not judge a touch contextmenu by a press whose end was never seen and is long past", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      await render([inWt("s1", "a")]);
      const fold = host.querySelector<HTMLElement>(".act-gfold")!;
      await act(async () => {
        const down = new Event("pointerdown", { bubbles: true });
        Object.defineProperty(down, "pointerType", { value: "touch" });
        fold.dispatchEvent(down);
        // The finger lifts while the heading has no handlers (the new scope's list is loading).
        await vi.advanceTimersByTimeAsync(3500);
      });
      await act(async () => { setFoldScope({ user: "u", tenant: "t2" }); });
      await act(async () => { setFoldScope({ user: "u", tenant: "t1" }); });
      const ev = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 });
      Object.defineProperty(ev, "pointerType", { value: "touch" });
      await act(async () => { fold.dispatchEvent(ev); });
      expect(document.body.querySelector(".act-gmenu")).not.toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not revive an expired press record with the end of a later press", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      await render([inWt("s1", "a")]);
      const fold = host.querySelector<HTMLElement>(".act-gfold")!;
      await act(async () => {
        const down = new Event("pointerdown", { bubbles: true });
        Object.defineProperty(down, "pointerType", { value: "touch" });
        Object.defineProperty(down, "pointerId", { value: 1 });
        fold.dispatchEvent(down);
        // That press never reported its end (the heading had no handlers while a list loaded).
        await vi.advanceTimersByTimeAsync(3500);
      });
      await act(async () => { setFoldScope({ user: "u", tenant: "t2" }); });
      await act(async () => { setFoldScope({ user: "u", tenant: "t1" }); });
      // A second press whose start the heading did not see ends here, and its contextmenu comes
      // on the lift.
      await act(async () => {
        const up = new Event("pointerup", { bubbles: true });
        Object.defineProperty(up, "pointerType", { value: "touch" });
        Object.defineProperty(up, "pointerId", { value: 2 });
        fold.dispatchEvent(up);
        const ev = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 });
        Object.defineProperty(ev, "pointerType", { value: "touch" });
        Object.defineProperty(ev, "pointerId", { value: 2 });
        fold.dispatchEvent(ev);
      });
      expect(document.body.querySelector(".act-gmenu")).not.toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("keeps the guard of a finger still down when another finger lifts first", async () => {
    await render([inWt("s1", "a")]);
    const fold = host.querySelector<HTMLElement>(".act-gfold")!;
    const touch = (type: string, id: number) => {
      const e = new Event(type, { bubbles: true });
      Object.defineProperty(e, "pointerType", { value: "touch" });
      Object.defineProperty(e, "pointerId", { value: id });
      return e;
    };
    await act(async () => { fold.dispatchEvent(touch("pointerdown", 1)); });
    await act(async () => { setFoldScope({ user: "u", tenant: "t2" }); });
    await act(async () => { setFoldScope({ user: "u", tenant: "t1" }); });
    // A second finger, whose start the heading never saw, lifts first; then the first finger's
    // contextmenu comes on its lift.
    await act(async () => {
      fold.dispatchEvent(touch("pointerup", 2));
      const ev = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 });
      Object.defineProperty(ev, "pointerType", { value: "touch" });
      Object.defineProperty(ev, "pointerId", { value: 1 });
      fold.dispatchEvent(ev);
    });
    expect(document.body.querySelector(".act-gmenu")).toBeNull();
  });

  it("keeps the guard of a finger held for over 3 s when another finger lifts first, and opens for the other finger's own contextmenu", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      await render([inWt("s1", "a")]);
      const fold = host.querySelector<HTMLElement>(".act-gfold")!;
      const touch = (type: string, id: number) => {
        const e = new Event(type, { bubbles: true });
        Object.defineProperty(e, "pointerType", { value: "touch" });
        Object.defineProperty(e, "pointerId", { value: id });
        return e;
      };
      const menu = (id: number) => {
        const ev = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 });
        Object.defineProperty(ev, "pointerType", { value: "touch" });
        Object.defineProperty(ev, "pointerId", { value: id });
        return ev;
      };
      await act(async () => { fold.dispatchEvent(touch("pointerdown", 1)); });
      await act(async () => { setFoldScope({ user: "u", tenant: "t2" }); });
      await act(async () => { setFoldScope({ user: "u", tenant: "t1" }); });
      await act(async () => { await vi.advanceTimersByTimeAsync(3500); });
      await act(async () => {
        fold.dispatchEvent(touch("pointerup", 2));
        fold.dispatchEvent(touch("pointerup", 1));
        fold.dispatchEvent(menu(1));
      });
      expect(document.body.querySelector(".act-gmenu")).toBeNull();
      // The second finger's own contextmenu is not that press's: it opens.
      await act(async () => {
        fold.dispatchEvent(touch("pointerup", 2));
        fold.dispatchEvent(menu(2));
      });
      expect(document.body.querySelector(".act-gmenu")).not.toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("judges each finger's contextmenu by the scope its own press began in when two were seen to start", async () => {
    await render([inWt("s1", "a")]);
    const fold = host.querySelector<HTMLElement>(".act-gfold")!;
    const touch = (type: string, id: number) => {
      const e = new Event(type, { bubbles: true });
      Object.defineProperty(e, "pointerType", { value: "touch" });
      Object.defineProperty(e, "pointerId", { value: id });
      return e;
    };
    const menu = (id: number) => {
      const ev = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 });
      Object.defineProperty(ev, "pointerType", { value: "touch" });
      Object.defineProperty(ev, "pointerId", { value: id });
      return ev;
    };
    await act(async () => { fold.dispatchEvent(touch("pointerdown", 1)); fold.dispatchEvent(touch("pointerdown", 2)); });
    // The new scope's list arrives, so the heading has its handlers again.
    await act(async () => { setFoldScope({ user: "u", tenant: "t2" }); useSessionsStore.setState({ owner: foldScopeKey() }); });
    // The first finger lifts first; its contextmenu is the first press's, which began in the old scope.
    await act(async () => { fold.dispatchEvent(touch("pointerup", 1)); fold.dispatchEvent(menu(1)); });
    expect(document.body.querySelector(".act-gmenu")).toBeNull();
    // A finger that pressed in the new scope is not held back by the older ones.
    await act(async () => { fold.dispatchEvent(touch("pointerdown", 3)); });
    await act(async () => { fold.dispatchEvent(touch("pointerup", 3)); fold.dispatchEvent(menu(3)); });
    expect(document.body.querySelector(".act-gmenu")).not.toBeNull();
  });

  it("ends a seen press by its touchend alone, so a contextmenu on a lift after over 3 s is still refused", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      await render([inWt("s1", "a")]);
      const fold = host.querySelector<HTMLElement>(".act-gfold")!;
      const pointer = (type: string) => {
        const e = new Event(type, { bubbles: true });
        Object.defineProperty(e, "pointerType", { value: "touch" });
        Object.defineProperty(e, "pointerId", { value: 7 });
        return e;
      };
      const touch = (type: string) => {
        const e = new Event(type, { bubbles: true, cancelable: true });
        const t = [{ identifier: 0, clientX: 5, clientY: 5 }];
        Object.defineProperty(e, "touches", { value: type === "touchstart" ? t : [] });
        Object.defineProperty(e, "changedTouches", { value: t });
        return e;
      };
      await act(async () => { fold.dispatchEvent(pointer("pointerdown")); fold.dispatchEvent(touch("touchstart")); });
      await act(async () => { setFoldScope({ user: "u", tenant: "t2" }); useSessionsStore.setState({ owner: foldScopeKey() }); });
      await act(async () => { await vi.advanceTimersByTimeAsync(3500); });
      // No `pointerup` is seen: the lift is reported by the touch events alone.
      await act(async () => {
        fold.dispatchEvent(touch("touchend"));
        const ev = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 });
        Object.defineProperty(ev, "pointerType", { value: "touch" });
        Object.defineProperty(ev, "pointerId", { value: 7 });
        fold.dispatchEvent(ev);
      });
      expect(document.body.querySelector(".act-gmenu")).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not open from the contextmenu on the lift of a press held for over 3 s across a scope switch", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      await render([inWt("s1", "a")]);
      const fold = host.querySelector<HTMLElement>(".act-gfold")!;
      const touch = (type: string) => {
        const e = new Event(type, { bubbles: true });
        Object.defineProperty(e, "pointerType", { value: "touch" });
        Object.defineProperty(e, "pointerId", { value: 7 });
        return e;
      };
      await act(async () => { fold.dispatchEvent(touch("pointerdown")); });
      await act(async () => { setFoldScope({ user: "u", tenant: "t2" }); });
      await act(async () => { setFoldScope({ user: "u", tenant: "t1" }); });
      await act(async () => { await vi.advanceTimersByTimeAsync(3500); });
      await act(async () => {
        fold.dispatchEvent(touch("pointerup"));
        const ev = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 });
        Object.defineProperty(ev, "pointerType", { value: "touch" });
        fold.dispatchEvent(ev);
      });
      expect(document.body.querySelector(".act-gmenu")).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not judge a touch contextmenu by a tap that already ended in an older scope", async () => {
    await render([inWt("s1", "a")]);
    const fold = host.querySelector<HTMLElement>(".act-gfold")!;
    await act(async () => {
      const down = new Event("pointerdown", { bubbles: true });
      Object.defineProperty(down, "pointerType", { value: "touch" });
      fold.dispatchEvent(down);
      const start = new Event("touchstart", { bubbles: true, cancelable: true });
      Object.defineProperty(start, "touches", { value: [{ clientX: 5, clientY: 5 }] });
      fold.dispatchEvent(start);
      fold.dispatchEvent(new Event("touchend", { bubbles: true, cancelable: true }));
      fold.dispatchEvent(new Event("pointerup", { bubbles: true }));
    });
    // The new scope's list arrives, so the heading has its handlers again.
    await act(async () => { await new Promise((r) => setTimeout(r, 350)); });
    await act(async () => { setFoldScope({ user: "u", tenant: "t2" }); useSessionsStore.setState({ owner: foldScopeKey() }); });
    const ev = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 });
    Object.defineProperty(ev, "pointerType", { value: "touch" });
    await act(async () => { fold.dispatchEvent(ev); });
    expect(document.body.querySelector(".act-gmenu")).not.toBeNull();
  });

  it("does not open from a press that began in another scope", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      await render([inWt("s1", "a")]);
      const fold = host.querySelector<HTMLElement>(".act-gfold")!;
      await act(async () => {
        const down = new Event("pointerdown", { bubbles: true });
        Object.defineProperty(down, "pointerType", { value: "touch" });
        fold.dispatchEvent(down);
        const start = new Event("touchstart", { bubbles: true, cancelable: true });
        Object.defineProperty(start, "touches", { value: [{ clientX: 5, clientY: 5 }] });
        fold.dispatchEvent(start);
        await vi.advanceTimersByTimeAsync(200);
      });
      await act(async () => { setFoldScope({ user: "u", tenant: "t2" }); });
      await act(async () => { setFoldScope({ user: "u", tenant: "t1" }); });
      await act(async () => { await vi.advanceTimersByTimeAsync(600); });
      expect(document.body.querySelector(".act-gmenu")).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });
});

describe("heading menu under a scroll", () => {
  const menu = () => document.body.querySelector(".act-gmenu");
  const foldButton = () => host.querySelector<HTMLElement>(".act-gfold")!;
  const moveHeading = () =>
    vi.spyOn(foldButton(), "getBoundingClientRect").mockReturnValue({ top: -40, left: 0 } as DOMRect);
  const scroll = () => act(async () => { host.dispatchEvent(new Event("scroll")); });

  it("closes when a scroll moves the heading, and hands focus back to it", async () => {
    await render([inWt("s1", "a")]);
    await rightClick();
    await scroll();
    expect(menu()).not.toBeNull();
    document.body.querySelector<HTMLElement>(".act-gmenu [role=menuitem]")!.focus();
    moveHeading();
    await scroll();
    expect(menu()).toBeNull();
    expect(document.activeElement).toBe(foldButton());
  });

  // A long press opens the menu with no element of its own: the heading is looked up.
  it("closes a long-press menu when a scroll moves the heading", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      await render([inWt("s1", "a")]);
      await act(async () => {
        const down = new Event("pointerdown", { bubbles: true });
        Object.defineProperty(down, "pointerType", { value: "touch" });
        foldButton().dispatchEvent(down);
        const start = new Event("touchstart", { bubbles: true, cancelable: true });
        Object.defineProperty(start, "touches", { value: [{ clientX: 5, clientY: 5 }] });
        foldButton().dispatchEvent(start);
        await vi.advanceTimersByTimeAsync(600);
      });
      expect(menu()).not.toBeNull();
      moveHeading();
      await scroll();
      expect(menu()).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });
});
