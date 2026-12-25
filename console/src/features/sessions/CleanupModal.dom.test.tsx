// The cleanup modal's cache section — the cache of sessions that are gone for good.
//
// What is pinned here is what a screenshot cannot show: that the cache rows stay out of the
// worktree tree, that the one-shot sends a delete only for rows the Agent offered an action
// for (a scan it could not trust comes back as keep and must not be deleted), and that the
// confirm says this delete has no trash behind it — the only one in the modal that does not.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

let candidates: unknown[] = [];
let writes: { url: string; method: string }[] = [];

let archives: unknown[] = [];
let purgeStatus = 200;
let restoreStatus = 200;
let restoreBody: unknown = null;
let restoreRaw: string | null = null;

const fetchMock = vi.fn(async (url: string, opts?: RequestInit) => {
  const u = String(url);
  const method = String(opts?.method || "GET");
  if (method !== "GET") writes.push({ url: u, method });
  const body = method === "POST" && u.includes("/restore") && restoreBody
    ? restoreBody
    : u.includes("sessions/cleanup")
    ? { candidates }
    : u.includes("cleanup/archives")
      ? { archives }
      : {};
  const status =
    method === "DELETE" && u.includes("cleanup/archives/")
      ? purgeStatus
      : method === "POST" && u.includes("/restore")
        ? restoreStatus
        : 200;
  // A real Response for the restore: its body can be read only once.
  if (method === "POST" && u.includes("/restore")) {
    return new Response(restoreRaw ?? JSON.stringify(body), { status });
  }
  return {
    ok: status < 400,
    status,
    statusText: "OK",
    headers: { get: () => null },
    text: async () => JSON.stringify(body),
    json: async () => body,
  } as unknown as Response;
});
vi.stubGlobal("fetch", fetchMock);

const { CleanupModal } = await import("./CleanupModal.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { setLocale } = await import("../../lib/i18n/index.ts");
const { getTenant, setTenant } = await import("../../core/api/client.ts");
const { useRepoJobsStore } = await import("../repos/jobs.ts");
const { useToastLog } = await import("../../lib/toastLog.ts");

let host: HTMLDivElement;
let root: Root;
const g = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };

const render = async () => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root.render(
      <ToastProvider>
        <ConfirmProvider>
          <CleanupModal />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
  // Two fetches (survey + trash) settle.
  await act(async () => {
    await new Promise((r) => setTimeout(r, 0));
  });
};

const click = async (el: Element | null | undefined) => {
  expect(el).toBeTruthy();
  await act(async () => {
    el!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    await new Promise((r) => setTimeout(r, 0));
  });
};

const buttonByText = (text: string) =>
  [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(text));

const cacheRow = (id: string, over: Record<string, unknown> = {}) => ({
  type: "cache",
  action: "delete_cache",
  id,
  safety: "safe",
  reason_key: "clean.reason.cache_orphan",
  reason: "…",
  bytes: 25 * 1024 * 1024,
  files: 274,
  dirs: 117,
  ...over,
});

beforeEach(() => {
  restoreRaw = null;
  g.IS_REACT_ACT_ENVIRONMENT = true;
  setLocale("ja");
  writes = [];
  archives = [];
  purgeStatus = 200;
  restoreStatus = 200;
  restoreBody = null;
  fetchMock.mockReset();
  useRepoJobsStore.getState().reset();
});
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  document.body.innerHTML = "";
});

describe("CleanupModal repo jobs", () => {
  const worktree = (id: string) => ({
    type: "worktree", action: "delete_worktree", id, repo: "app", safety: "safe", reason: "…",
  });
  const branch = { type: "branch", action: "delete_branch", id: "app", repo: "app", branch: "temp/x", safety: "safe", reason: "…" };
  const renderDeletePrompt = async () => {
    await render();
    await click(buttonByText("安全なものを一括削除"));
  };
  const confirmDelete = () => click(document.querySelectorAll(".ui-confirm-actions button")[1]);
  const repoRequests = () => fetchMock.mock.calls
    .map(([url, opts]) => [new URL(url).pathname, opts?.method ?? "GET"])
    .filter(([path]) => path.includes("/api/repo"));

  it("requests fresh jobs after deleting a worktree while a poll is in flight", async () => {
    candidates = [worktree("app@a")];
    await renderDeletePrompt();
    let answerPoll!: (response: Response) => void;
    fetchMock.mockReturnValueOnce(new Promise<Response>((resolve) => { answerPoll = resolve; }));
    const poll = useRepoJobsStore.getState().refresh();
    await confirmDelete();
    expect(repoRequests()).toEqual([
      ["/api/repo-jobs", "GET"],
      ["/api/repos/app%40a", "DELETE"],
      ["/api/repo-jobs", "GET"],
    ]);
    answerPoll(Response.json({ jobs: [] }));
    await poll;
  });

  it.each([
    { rows: [branch], responses: [200], paths: ["/api/repos/app/branch"], refresh: false },
    { rows: [worktree("app@a")], responses: [409], paths: ["/api/repos/app%40a"], refresh: false },
    {
      rows: [worktree("app@a"), worktree("app@b")],
      responses: [200, 409],
      paths: ["/api/repos/app%40a", "/api/repos/app%40b"],
      refresh: true,
    },
  ])("refreshes after the batch only if a worktree deletion succeeded ($responses, $paths)", async ({ rows, responses, paths, refresh }) => {
    candidates = rows;
    await renderDeletePrompt();
    for (const status of responses) fetchMock.mockResolvedValueOnce(new Response(null, { status }));
    await confirmDelete();
    const expected = paths.map((path) => [path, "DELETE"]);
    if (refresh) expected.push(["/api/repo-jobs", "GET"]);
    expect(repoRequests()).toEqual(expected);
  });

  it.each([true, false])("skips the job refresh if the tenant changed (before confirmation: %s)", async (beforeConfirm) => {
    const tenant = getTenant();
    candidates = [worktree("app@a")];
    await renderDeletePrompt();
    let answerDelete!: (response: Response) => void;
    fetchMock.mockReturnValueOnce(new Promise<Response>((resolve) => { answerDelete = resolve; }));
    try {
      if (beforeConfirm) setTenant("another-workspace");
      await confirmDelete();
      expect(repoRequests()).toEqual([["/api/repos/app%40a", "DELETE"]]);
      if (!beforeConfirm) setTenant("another-workspace");
      await act(async () => answerDelete(new Response(null, { status: 200 })));
      expect(repoRequests()).toEqual([["/api/repos/app%40a", "DELETE"]]);
    } finally {
      setTenant(tenant);
    }
  });
});

describe("CleanupModal cache section", () => {
  it("lists cache rows on their own, named and sized, outside the worktree stage", async () => {
    candidates = [
      cacheRow("pasted"),
      { type: "branch", action: "delete_branch", id: "app", repo: "app", branch: "temp/x", safety: "safe", reason: "…" },
    ];
    await render();
    const stages = [...document.querySelectorAll(".clean-stage")];
    const cacheStage = stages.find((s) => s.textContent?.includes("削除済みセッションのキャッシュ"))!;
    expect(cacheStage.textContent).toContain("貼り付け・添付したファイル");
    expect(cacheStage.textContent).toContain("117 件・25 MB");
    const stage2 = stages.find((s) => s.textContent?.includes("ワークツリー・ブランチを削除"))!;
    expect(stage2.textContent).not.toContain("貼り付け");
  });

  it("deletes only the rows the Agent offered, after a confirm that says it cannot be undone", async () => {
    candidates = [
      cacheRow("pasted"),
      // An unprovable scan: keep, no action — never sent.
      cacheRow("codex-view-image", {
        action: undefined,
        safety: "keep",
        reason_key: "clean.reason.cache_unsafe",
        bytes: undefined,
        dirs: undefined,
      }),
    ];
    await render();
    await click(buttonByText("まとめて削除"));
    expect(document.querySelector(".ui-confirm")?.textContent).toContain("元に戻すことはできません");
    expect(writes).toEqual([]);
    const buttons = [...document.querySelectorAll<HTMLButtonElement>(".ui-confirm-actions button")];
    // The keep row has no action, so it would never reach fetch even if it were targeted —
    // the count on the confirm is what shows it was left out.
    expect(buttons[1].textContent).toContain("1 件");
    await click(buttons[1]);
    expect(writes).toEqual([{ url: expect.stringContaining("api/cleanup/cache/pasted"), method: "DELETE" }]);
  });

  it("adds the no-trash warning when a selection mixes cache with trash-backed deletes", async () => {
    candidates = [
      cacheRow("pasted"),
      { type: "branch", action: "delete_branch", id: "app", repo: "app", branch: "temp/x", safety: "safe", reason: "…" },
    ];
    await render();
    await click(buttonByText("安全なものを全選択"));
    await click(buttonByText("選択したものを片付ける"));
    const text = document.querySelector(".ui-confirm")?.textContent || "";
    expect(text).toContain("ごみ箱へ退避");
    expect(text).toContain("キャッシュの削除はごみ箱を経由せず");
  });

  it("marks a row whose scan stopped at its budget as partial", async () => {
    candidates = [cacheRow("pasted", { truncated: true, reason_key: "clean.reason.cache_partial" })];
    await render();
    const row = document.querySelector(".clean-type-cache")!.closest(".clean-row")!;
    expect(row.textContent).toContain("（一部）");
    expect(row.textContent).toContain("一部だけ");
  });

  it("keeps the partial mark on a keep row that could clear nothing", async () => {
    candidates = [
      cacheRow("pasted", {
        action: undefined,
        safety: "keep",
        truncated: true,
        unreadable: 1,
        reason_key: "clean.reason.cache_unreadable",
        bytes: undefined,
        dirs: undefined,
      }),
    ];
    await render();
    const row = document.querySelector(".clean-type-cache")!.closest(".clean-row")!;
    expect(row.textContent).toContain("読めないフォルダあり");
    expect(row.textContent).toContain("（一部）");
  });

  it("says why a purge was refused when a restore of the archive did not finish", async () => {
    candidates = [];
    archives = [{ id: "20260901-000000-x", at: "2026-09-01T00:00:00Z", reason: "delete_session", sessions: [{ name: "x" }] }];
    purgeStatus = 409;
    await render();
    await click(document.querySelectorAll<HTMLButtonElement>(".clean-tab")[1]);
    // The row's own button: once this archive is past the "older ones" window, the bulk button
    // above the list says 完全に削除 too.
    await click(document.querySelectorAll<HTMLButtonElement>(".clean-arch-actions button")[1]);
    const buttons = [...document.querySelectorAll<HTMLButtonElement>(".ui-confirm-actions button")];
    await click(buttons[1]);
    expect(document.body.textContent).toContain("復元が途中で止まっています");
  });

  it("offers to purge the archives past the window in one press, and only then (ADR 0101)", async () => {
    candidates = [];
    const recent = new Date(Date.now() - 2 * 24 * 60 * 60 * 1000).toISOString();
    archives = [
      { id: "20200101-000000-old1", at: "2020-01-01T00:00:00Z", reason: "delete_session", bytes: 2 * 2 ** 20 },
      { id: "20200102-000000-old2", at: "2020-01-02T00:00:00Z", reason: "delete_session", bytes: 1 * 2 ** 20 },
      { id: "recent", at: recent, reason: "delete_session", bytes: 5 * 2 ** 20 },
    ];
    await render();
    await click(document.querySelectorAll<HTMLButtonElement>(".clean-tab")[1]);
    expect(document.querySelector(".clean-toolbar")?.textContent).toContain("30 日より古いアーカイブ 2 件（3.0 MB）");
    await click(buttonByText("30 日より古いものを完全に削除"));
    const buttons = [...document.querySelectorAll<HTMLButtonElement>(".ui-confirm-actions button")];
    await click(buttons[1]);
    expect(writes).toContainEqual({ url: expect.stringContaining("cleanup/archives?older_than_days=30"), method: "DELETE" });

    // Nothing past the window: no bulk button at all.
    await act(async () => root.unmount());
    host.remove();
    archives = [{ id: "recent", at: recent, reason: "delete_session", bytes: 5 * 2 ** 20 }];
    await render();
    await click(document.querySelectorAll<HTMLButtonElement>(".clean-tab")[1]);
    expect(document.querySelector(".clean-toolbar")).toBeNull();
  });

  it("says a restore that stopped part way can simply be run again", async () => {
    candidates = [];
    archives = [{ id: "20260901-000000-y", at: "2026-09-01T00:00:00Z", reason: "delete_session", sessions: [{ name: "y" }] }];
    restoreStatus = 409;
    await render();
    await click(document.querySelectorAll<HTMLButtonElement>(".clean-tab")[1]);
    await click(document.querySelector<HTMLButtonElement>(".clean-arch-actions button"));
    expect(document.body.textContent).toContain("もう一度「復元」すると続きから終わります");
  });

  it("names a deleted worktree in the trash and says why it cannot come back as it was", async () => {
    candidates = [];
    archives = [
      {
        id: "20260901-000000-w",
        at: "2026-09-01T00:00:00Z",
        reason: "delete_worktree",
        worktree: { name: "app@wip", path: "/home/dev/repos/app@wip", branch: "wip", snapshot: "abc" },
      },
    ];
    restoreStatus = 409;
    restoreBody = { error: { code: "recreate_needs_new_branch", message: "x" } };
    await render();
    await click(document.querySelectorAll<HTMLButtonElement>(".clean-tab")[1]);
    const row = document.querySelector(".clean-arch-what")?.textContent || "";
    expect(row).toContain("ワークツリー削除（app@wip）");
    expect(row).toContain("未コミットの変更を含む");
    await click(document.querySelector<HTMLButtonElement>(".clean-arch-actions button"));
    // Not the "stopped part way, restore again" text: that would send the person round in a loop.
    expect(document.body.textContent).toContain("新しいブランチ名を付けて作り直してください");
    expect(document.body.textContent).not.toContain("もう一度「復元」すると続きから終わります");
    // The way through opens right here: the archive may have no heading for this folder.
    expect(writes).not.toContainEqual(expect.objectContaining({ url: expect.stringContaining("/recreate") }));
    expect(fetchMock.mock.calls.map((c) => String(c[0]))).toContainEqual(
      expect.stringContaining("api/repos/app%40wip/recreate"),
    );
  });

  it("names a deleted space in the trash, says what a restore refused for, and warns that a purge removes the files", async () => {
    candidates = [];
    archives = [
      {
        id: "20260901-000000-space-q3",
        at: "2026-09-01T00:00:00Z",
        reason: "delete_space",
        space: { folder: "q3-abcdef", name: "Q3 report", path: "/home/dev/spaces/q3-abcdef" },
        bytes: 3 * 2 ** 20,
      },
    ];
    restoreStatus = 409;
    restoreBody = { error: { code: "space_restore_exists", message: "x" } };
    await render();
    await click(document.querySelectorAll<HTMLButtonElement>(".clean-tab")[1]);
    expect(document.querySelector(".clean-arch-what")?.textContent).toContain("スペース削除（Q3 report）");
    // The folder's size: what a purge gives back.
    expect(document.querySelector(".clean-arch-what")?.textContent).toContain("3.0 MB");
    await click(document.querySelector<HTMLButtonElement>(".clean-arch-actions button"));
    // Not "restore again to finish it": the folder's place has to be cleared first.
    expect(document.body.textContent).toContain("フォルダ名の場所に、すでに何かがあるため戻しませんでした");
    expect(document.body.textContent).not.toContain("もう一度「復元」すると続きから終わります");
    await click(document.querySelectorAll<HTMLButtonElement>(".clean-arch-actions button")[1]);
    expect(document.querySelector(".ui-confirm")?.textContent ?? document.body.textContent).toContain(
      "スペースのフォルダとその中のファイルがすべて完全に削除され",
    );
  });

  it("marks a deleted space's size as a lower bound when the Agent could not measure the whole folder", async () => {
    candidates = [];
    archives = [
      {
        id: "20260901-000000-space-big",
        at: "2026-09-01T00:00:00Z",
        reason: "delete_space",
        space: { folder: "big-abcdef", name: "Big", path: "/home/dev/spaces/big-abcdef" },
        bytes: 3 * 2 ** 20,
        bytesPartial: true,
      },
    ];
    await render();
    await click(document.querySelectorAll<HTMLButtonElement>(".clean-tab")[1]);
    expect(document.querySelector(".clean-arch-what")?.textContent).toContain("3.0 MB 以上");
  });
});

// ToastProvider treats a toast with no kind as an error (role=alert, kept in the notification
// center), so every outcome that is not a failure has to say so.
describe("CleanupModal toast kinds", () => {
  const toastOf = () => {
    const el = document.querySelector<HTMLElement>(".ui-toast")!;
    return { cls: el.className, role: el.getAttribute("role"), text: el.textContent };
  };
  const logged = () => useToastLog.getState().items.map((i) => i.kind);
  beforeEach(() => useToastLog.getState().clear());

  const restore = async () => {
    candidates = [];
    archives = [{ id: "20260901-000000-r", at: "2026-09-01T00:00:00Z", reason: "delete_session", sessions: [{ name: "r" }] }];
    await render();
    await click(document.querySelectorAll<HTMLButtonElement>(".clean-tab")[1]);
    await click(document.querySelector<HTMLButtonElement>(".clean-arch-actions button"));
  };

  it("shows a finished restore as a success that is not logged", async () => {
    await restore();
    expect(toastOf()).toMatchObject({ cls: expect.stringContaining("ui-toast-success"), role: "status" });
    expect(toastOf().text).toContain("復元しました");
    expect(logged()).toEqual([]);
  });

  it("names the branches a finished restore could not recreate, as a warning", async () => {
    restoreBody = {
      restored: {
        sessions: null,
        branches: null,
        branchesFailed: [
          { repo: "app", name: "feature/gone" },
          { repo: "lib", name: "fix/collected" },
        ],
      },
    };
    await restore();
    expect(toastOf()).toMatchObject({ cls: expect.stringContaining("ui-toast-warn"), role: "status" });
    expect(toastOf().text).toContain("app: feature/gone, lib: fix/collected");
    expect(toastOf().text).not.toContain("復元しました");
    expect(logged()).toEqual(["warn"]);
  });

  it("does not call a restore whose answer cannot be read a success", async () => {
    restoreRaw = '{"restored":{"branchesFai';
    await restore();
    expect(toastOf()).toMatchObject({ cls: expect.stringContaining("ui-toast-warn"), role: "status" });
    expect(toastOf().text).toContain("結果を確認できませんでした");
  });

  it("keeps a failed restore an error", async () => {
    restoreStatus = 500;
    await restore();
    expect(toastOf()).toMatchObject({ cls: expect.stringContaining("ui-toast-error"), role: "alert" });
    expect(logged()).toEqual(["error"]);
  });

  it.each([
    { status: 200, kind: "success", role: "status" },
    { status: 409, kind: "error", role: "alert" },
  ])("shows a cleanup run answered $status as $kind and logs it", async ({ status, kind, role }) => {
    candidates = [{ type: "branch", action: "delete_branch", id: "app", repo: "app", branch: "temp/x", safety: "safe", reason: "…" }];
    await render();
    await click(buttonByText("安全なものを一括削除"));
    fetchMock.mockResolvedValueOnce(new Response(null, { status }));
    await click(document.querySelectorAll(".ui-confirm-actions button")[1]);
    expect(toastOf()).toMatchObject({ cls: expect.stringContaining("ui-toast-" + kind), role });
    expect(logged()).toEqual([kind]);
  });

  it.each([
    { body: { dirs: 3 }, kind: "success", role: "status", text: "1 件を片付けました" },
    { body: { dirs: 3, truncated: true }, kind: "success", role: "status", text: "1 件を片付けました" },
    { body: { dirs: 0, stalled: true }, kind: "error", role: "alert", text: "1 件は失敗しました" },
    { body: { dirs: 0, stuck: true }, kind: "error", role: "alert", text: "1 件は失敗しました" },
    { body: { dirs: 2, failed: 1 }, kind: "error", role: "alert", text: "1 件は失敗しました" },
  ])("shows a cache delete answering $body as $kind", async ({ body, kind, role, text }) => {
    candidates = [cacheRow("pasted")];
    await render();
    await click(buttonByText("まとめて削除"));
    fetchMock.mockResolvedValueOnce(Response.json(body));
    await click(document.querySelectorAll(".ui-confirm-actions button")[1]);
    expect(toastOf()).toMatchObject({ cls: expect.stringContaining("ui-toast-" + kind), role });
    expect(toastOf().text).toContain(text);
    expect(logged()).toEqual([kind]);
  });

  it("counts a cache delete whose answer cannot be read as failed", async () => {
    candidates = [cacheRow("pasted")];
    await render();
    await click(buttonByText("まとめて削除"));
    fetchMock.mockResolvedValueOnce(new Response("{", { status: 200 }));
    await click(document.querySelectorAll(".ui-confirm-actions button")[1]);
    expect(toastOf()).toMatchObject({ cls: expect.stringContaining("ui-toast-error"), role: "alert" });
    expect(logged()).toEqual(["error"]);
  });

  it("keeps a cleanup run with one failure among successes an error", async () => {
    const branch = (b: string) => ({ type: "branch", action: "delete_branch", id: "app", repo: "app", branch: b, safety: "safe", reason: "…" });
    candidates = [branch("temp/x"), branch("temp/y")];
    await render();
    await click(buttonByText("安全なものを一括削除"));
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 200 }));
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 409 }));
    await click(document.querySelectorAll(".ui-confirm-actions button")[1]);
    expect(toastOf()).toMatchObject({ cls: expect.stringContaining("ui-toast-error"), role: "alert" });
    expect(toastOf().text).toContain("1 件は失敗しました");
    expect(logged()).toEqual(["error"]);
  });

  it.each([
    { status: 200, body: { purged: 1, bytes: 1 }, kind: "success", role: "status" },
    { status: 200, body: { purged: 1, kept: 1 }, kind: "warn", role: "status" },
    { status: 500, body: {}, kind: "error", role: "alert" },
  ])("shows a bulk purge answered $status $body as $kind and logs it", async ({ status, body, kind, role }) => {
    candidates = [];
    archives = [{ id: "20200101-000000-old", at: "2020-01-01T00:00:00Z", reason: "delete_session", bytes: 1 }];
    await render();
    await click(document.querySelectorAll<HTMLButtonElement>(".clean-tab")[1]);
    await click(buttonByText("30 日より古いものを完全に削除"));
    fetchMock.mockResolvedValueOnce(Response.json(body, { status }));
    await click(document.querySelectorAll(".ui-confirm-actions button")[1]);
    expect(toastOf()).toMatchObject({ cls: expect.stringContaining("ui-toast-" + kind), role });
    expect(logged()).toEqual([kind]);
  });
});
