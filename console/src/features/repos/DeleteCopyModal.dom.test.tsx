// What the modal actually SENDS, in what order. The plan's grading is covered by
// deleteTree.test.ts; this pins the half that touches the workspace, because the ordering
// is the safety: a live session is named to the copy's DELETE rather than archived before it, a
// copy is deleted before the branch that is checked out in it, and a child goes before its parent.
//
// Only the api client and the layout store are swapped out — the plan, the stores' shapes
// and the modal's own state are real, so "the tick is what sends force=true" is pinned
// against the component the user clicks.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const raw = vi.fn();
/** The Agent's session list of one copy, kept apart from `raw` so the request log is the writes. */
const listSessions = vi.fn();
const listRepoJobs = vi.fn();
vi.mock("../../core/api/client.ts", async (orig) => {
  const real = await orig<typeof import("../../core/api/client.ts")>();
  // sessionDelete is recorded through the same spy, as the request it sends.
  const sessionDelete = (name: string, opts: { stop?: boolean } = {}) =>
    raw(`api/sessions/${encodeURIComponent(name)}?reclaim=1${opts.stop ? "&stop=1" : ""}`, { method: "DELETE" });
  return {
    ...real,
    api: (path: string, opts?: RequestInit) => path === "api/repo-jobs" ? listRepoJobs() : real.api(path, opts),
    raw: (...a: unknown[]) => String(a[0]).endsWith("/delete-sessions") ? listSessions(...a) : raw(...a),
    sessionDelete,
  };
});
const closeSessionPanes = vi.fn();
vi.mock("../../layout/store.ts", () => ({
  useLayoutStore: (sel: (s: unknown) => unknown) => sel({ closeSessionPanes: (n: string) => closeSessionPanes(n) }),
}));

const { DeleteCopyModal } = await import("./DeleteCopyModal.tsx");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useReposStore } = await import("./store.ts");
const { useRepoJobsStore } = await import("./jobs.ts");
const { useFilesStore } = await import("../files/store.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { getTenant, getUser, setTenant, setUser } = await import("../../core/api/client.ts");
const { t } = await import("../../lib/i18n/index.ts");
type Repo = import("./store.ts").Repo;
type Session = import("../../types/session.ts").Session;
type RepoTreeNode = import("../../lib/project.ts").RepoTreeNode;

const ok = () => ({ ok: true, json: async () => ({}) });

const repo = (name: string, over: Partial<Repo> = {}): Repo => ({
  name,
  worktree: true,
  parent: "app",
  branch: "temp/" + name.split("@")[1],
  integration: { relation: "contained", targetUnique: 5, worktreeUnique: 0 },
  ...over,
});
const node = (r: Repo, children: RepoTreeNode[] = []): RepoTreeNode => ({ repo: r, children, spine: "" });
const sess = (name: string, folder: string, over: Partial<Session> = {}): Session => ({
  name,
  kind: "claude",
  repo: folder,
  ...over,
});

const onClose = vi.fn();
let root: Root | null = null;
let host: HTMLDivElement;

const render = async (n: RepoTreeNode | RepoTreeNode[], sessions: Session[], holds?: Map<string, string[]>) => {
  // Tests that compare "without the tick" against "with it" render twice; both dialogs
  // portal to <body>, so leaving the first mounted would make every query read the wrong one.
  if (root) {
    await act(async () => root?.unmount());
    host.remove();
  }
  useSessionsStore.setState({ sessions });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <ToastProvider>
        <DeleteCopyModal {...(Array.isArray(n) ? { nodes: n } : { node: n })} holds={holds} onClose={onClose} />
      </ToastProvider>,
    );
  });
};

/** The dialog portals to <body>, so query there rather than in the host div. */
const rows = () => [...document.querySelectorAll<HTMLInputElement>(".wcdel-head input")];
const rowFor = (name: string) =>
  rows()[[...document.querySelectorAll(".wcdel-name")].findIndex((el) => el.textContent === name)];
const optBoxes = () => [...document.querySelectorAll<HTMLInputElement>(".wcdel-opt input")];
const click = async (el: HTMLElement | undefined) => {
  await act(async () => el?.click());
};
const runButton = () =>
  [...document.querySelectorAll<HTMLButtonElement>(".wcdel-foot-actions button")].at(-1)!;
/** Calls as "METHOD url" so an assertion reads like the request log. Every DELETE of a copy carries
 *  ?expect=, so it is left out here and asserted on its own (expected). */
const sent = () => raw.mock.calls.map((c) => `${(c[1] as { method: string }).method} ${String(c[0]).replace(/[?&]expect=[^&]*/, "")}`.replace(/(api\/repos\/[^?&]*)&/, "$1?"));
const expected = () => raw.mock.calls.map((c) => new URL(String(c[0]), "http://x").searchParams.get("expect"));

beforeEach(() => {
  raw.mockReset();
  listRepoJobs.mockReset().mockResolvedValue({ jobs: [] });
  useRepoJobsStore.getState().reset();
  closeSessionPanes.mockReset();
  onClose.mockReset();
  raw.mockResolvedValue(ok());
  // An Agent without the list: the rows are the rail's own match.
  listSessions.mockReset().mockResolvedValue({ ok: false, status: 404, json: async () => ({}) });
  useReposStore.setState({ repos: [], loaded: false });
  useFilesStore.setState({ ...useFilesStore.getState() });
});

afterEach(async () => {
  await act(async () => root?.unmount());
  host?.remove();
  root = null;
  useSessionsStore.setState({ sessions: [] });
});

describe("作業コピー削除モーダル", () => {
  it.each([true, false])("refreshes repo jobs only after a successful deletion (success: %s)", async (success) => {
    const pointerJob = { id: "pointers", kind: "git", name: "app@a", state: "incomplete", op: "worktree", startedAt: "" } as const;
    useRepoJobsStore.setState({ jobs: [pointerJob] });
    let answerPoll!: (res: { jobs: readonly [typeof pointerJob] }) => void;
    listRepoJobs.mockReturnValueOnce(new Promise((resolve) => { answerPoll = resolve; }));
    const poll = useRepoJobsStore.getState().refresh();
    let completeDelete!: (res: ReturnType<typeof ok>) => void;
    raw.mockReturnValueOnce(new Promise<ReturnType<typeof ok>>((resolve) => { completeDelete = resolve; }));

    await render(node(repo("app@a")), []);
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40a"]);
    expect(listRepoJobs).toHaveBeenCalledTimes(1);

    await act(async () => completeDelete({ ...ok(), ok: success }));
    expect(listRepoJobs).toHaveBeenCalledTimes(success ? 2 : 1);
    expect(useRepoJobsStore.getState().jobs).toEqual(success ? [] : [pointerJob]);
    await act(async () => {
      answerPoll({ jobs: [pointerJob] });
      await poll;
    });
    expect(useRepoJobsStore.getState().jobs).toEqual(success ? [] : [pointerJob]);
  });

  it.each([
    ["branch", { branch: "temp/renamed" }],
    ["parent", { parent: "another-base" }],
    ["path", { path: "/repos/moved/app@a" }],
  ])("requires review again when the planned %s changes before branch cleanup", async (_field, change) => {
    const base = repo("app", { worktree: false, workingCopyId: "base" });
    const copy = repo("app@a", { workingCopyId: "copy", path: "/repos/app@a" });
    useReposStore.setState({ repos: [base, copy], loaded: true });
    await render(node(copy), []);
    await click(optBoxes()[0]); // local branch
    await click(optBoxes()[1]); // remote branch
    useReposStore.setState({ repos: [base, { ...copy, ...change }] });
    await click(runButton());
    expect(sent()).toEqual([]);
    expect(document.querySelector(".wcdel-result.is-failed")?.textContent).toContain(t("rp.del.copy_changed"));
  });

  it.each([false, true])("skips branch cleanup if the planned ref changes in flight (row vanishes: %s)", async (vanishes) => {
    const base = repo("app", { worktree: false, workingCopyId: "base" });
    const copy = repo("app@a", { workingCopyId: "copy" });
    useReposStore.setState({ repos: [base, copy], loaded: true });
    let release!: (response: ReturnType<typeof ok>) => void;
    raw.mockImplementationOnce(() => new Promise((resolve) => { release = resolve; }));
    await render(node(copy), []);
    await click(optBoxes()[0]);
    await click(runButton());
    useReposStore.setState({ repos: [base, { ...copy, branch: "temp/renamed" }] });
    if (vanishes) useReposStore.setState({ repos: [base] });
    await act(async () => release(ok()));
    expect(sent()).toEqual(["DELETE api/repos/app%40a"]);
    expect(document.querySelector(".wcdel-result")?.textContent).toContain(t("rp.del.copy_changed"));
    expect(onClose).not.toHaveBeenCalled();
  });

  it("disables an open confirmation when the member changes in the same tenant", async () => {
    const user = getUser();
    await render(node(repo("app@a")), []);
    expect(runButton().disabled).toBe(false);
    try {
      await act(async () => setUser("another-member"));
      expect(runButton().disabled).toBe(true);
      expect(document.querySelector(".wcdel-why")?.textContent).toBe(t("rp.del.workspace_changed"));
      await click(runButton());
      expect(sent()).toEqual([]);
    } finally {
      await act(async () => setUser(user));
    }
  });

  it("keeps branch cleanup from running in a same-named replacement base", async () => {
    const base = repo("app", { worktree: false, workingCopyId: "base" });
    const child = repo("app@b", { workingCopyId: "child" });
    useReposStore.setState({ repos: [base, child], loaded: true });
    let release!: (response: ReturnType<typeof ok>) => void;
    raw.mockImplementationOnce(() => new Promise((resolve) => { release = resolve; }));
    await render(node(child), []);
    await click(optBoxes()[0]);
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40b"]);
    useReposStore.setState({ repos: [{ ...base, workingCopyId: "replacement" }] });
    await act(async () => release(ok()));
    expect(sent()).toEqual(["DELETE api/repos/app%40b"]);
    expect(document.querySelector(".wcdel-result")?.textContent).toContain(t("rp.del.copy_changed"));
    expect(onClose).not.toHaveBeenCalled();
  });

  it("skips a child replaced at the same path after its row was confirmed", async () => {
    const parent = repo("app@a", { workingCopyId: "parent" });
    const child = repo("app@b", { workingCopyId: "child" });
    useReposStore.setState({ repos: [parent, child], loaded: true });
    await render(node(parent, [node(child)]), []);
    expect(rowFor(child.name).checked).toBe(true);
    useReposStore.setState({ repos: [parent, { ...child, workingCopyId: "replacement" }] });
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40a"]);
    expect(document.querySelector(".wcdel-result.is-failed")?.textContent).toContain(t("rp.del.copy_changed"));
    expect(onClose).not.toHaveBeenCalled();
  });

  it("does not re-plan selected rows when its subtree prop changes", async () => {
    const parent = repo("app@a", { workingCopyId: "parent" });
    const child = repo("app@b", { workingCopyId: "child" });
    useReposStore.setState({ repos: [parent, child], loaded: true });
    await render(node(parent, [node(child)]), []);
    const replacement = { ...child, workingCopyId: "replacement", dirty: true };
    await act(async () => {
      useReposStore.setState({ repos: [parent, replacement] });
      root!.render(
        <ToastProvider>
          <DeleteCopyModal node={node(parent, [node(replacement)])} onClose={onClose} />
        </ToastProvider>,
      );
    });
    expect(rowFor(child.name).checked).toBe(true);
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40a"]);
    expect(onClose).not.toHaveBeenCalled();
  });

  it.each([false, true])("stops between waves after a tenant switch (switch back: %s)", async (switchBack) => {
    const tenant = getTenant();
    let release!: (response: ReturnType<typeof ok>) => void;
    raw.mockImplementationOnce(() => new Promise((resolve) => { release = resolve; }));
    const child = repo("app@b");
    await render(node(repo("app@a"), [node(child)]), [sess("s1", child.name)]);
    await click(optBoxes()[0]);
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40b"]);
    try {
      setTenant("different-workspace");
      if (switchBack) setTenant(tenant);
      await act(async () => release(ok()));
      expect(sent()).toEqual(["DELETE api/repos/app%40b"]);
      expect(closeSessionPanes).not.toHaveBeenCalled();
      expect(onClose).not.toHaveBeenCalled();
      expect(listRepoJobs).not.toHaveBeenCalled();
    } finally {
      setTenant(tenant);
    }
  });

  it("安全な行だけ既定でチェックが入り、要確認は空、不可は触れない", async () => {
    await render(
      node(repo("app@a"), [
        node(repo("app@b", { dirty: true })),
        node(repo("app@c", { locked: true })),
      ]),
      [],
    );
    expect(rowFor("app@a").checked).toBe(true);
    expect(rowFor("app@b").checked).toBe(false);
    expect(rowFor("app@c").checked).toBe(false);
    expect(rowFor("app@c").disabled).toBe(true);
  });

  it("行の下にセッションの表示名を出し、稼働中のものは状態も出す（フォルダ名だけでは何の作業か分からない）", async () => {
    await render(node(repo("app@a"), [node(repo("app@b"))]), [
      sess("s1", "app@a", { title: "ログイン画面の修正" }),
      sess("s2", "app@b", { title: "API のテスト追加", alive: true, state: "idle" }),
      sess("s3", "app@b", { title: "t3" }),
      sess("s4", "app@b", { title: "t4" }),
      sess("s5", "app@b", { title: "t5" }),
    ]);
    const lines = [...document.querySelectorAll(".wcdel-sessions")].map((ul) =>
      [...ul.querySelectorAll(".wcdel-session-name")].map((el) => el.textContent),
    );
    expect(lines).toEqual([["ログイン画面の修正"], ["API のテスト追加", "t3", "t4"]]);
    const states = [...document.querySelectorAll(".wcdel-session")].map((li) => !!li.querySelector(".session-state"));
    expect(states).toEqual([false, true, false, false]);
    expect(document.querySelector(".wcdel-session-more")?.textContent).toMatch(/1/);
  });

  // The Agent's DELETE settles a copy's stopped sessions itself (archive for an AI session, trash
  // for a shell) and records them on the worktree's tombstone, so a restore brings them back. A
  // session archived by the dialog first would be missing from that record, and a refused DELETE
  // would leave the copy standing with its run already archived out of the list (#5606).
  it("停止中のセッションには触れず、深い方の作業コピーから DELETE だけ送る（片付けは Agent の DELETE に任せる）", async () => {
    await render(node(repo("app@a"), [node(repo("app@b"))]), [sess("s1", "app@a"), sess("s2", "app@b")]);
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40b", "DELETE api/repos/app%40a"]);
  });

  it("DELETE が拒否されても、停止中のセッションはアーカイブされないまま残る（run が一覧から消えない）", async () => {
    raw.mockImplementation(async (url: string) =>
      url.startsWith("api/repos/")
        ? { ok: false, status: 403, json: async () => ({ error: { code: "locked_sessions", message: "locked session(s) live here" } }) }
        : ok(),
    );
    await render(node(repo("app@a")), [sess("root", "app@a", { origin: "queue" }), sess("k", "app@a", { originSession: "root" })]);
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40a"]);
    expect(document.querySelector(".wcdel-result.is-failed")).not.toBeNull();
    // Refused: the copy is still there, so its sessions' panes stay.
    expect(closeSessionPanes).not.toHaveBeenCalled();
  });

  it("DELETE が通ったら、委譲した停止中セッション（最後の1件を含む）のペインを閉じる", async () => {
    await render(node(repo("app@a")), [sess("s1", "app@a"), sess("s2", "app@a")]);
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40a"]);
    expect(closeSessionPanes.mock.calls.map((c) => c[0]).sort()).toEqual(["s1", "s2"]);
  });

  it("shell も停止中なら事前に消さない（DELETE がごみ箱へ移す, ADR 0101）", async () => {
    await render(node(repo("app@a")), [sess("s1", "app@a", { kind: "shell" })]);
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40a"]);
  });

  it("稼働中の shell も、止めるチェックの時だけ DELETE に止めさせる（事前にごみ箱へ移さない）", async () => {
    await render(node(repo("app@a")), [sess("s1", "app@a", { kind: "shell", alive: true })]);
    await click(optBoxes()[0]);
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40a?stop=s1"]);
  });

  it("要確認の行はチェックして初めて実行され、force=true が付く", async () => {
    await render(node(repo("app@a"), [node(repo("app@b", { dirty: true }))]), []);
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40a"]);

    raw.mockClear();
    await render(node(repo("app@a"), [node(repo("app@b", { dirty: true }))]), []);
    await click(rowFor("app@b"));
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40b?force=true", "DELETE api/repos/app%40a"]);
  });

  // #5639: the live sessions are stopped by the DELETE itself, once nothing else refuses it. A
  // refused DELETE leaves them running and listed, and nothing is archived on the way.
  it("止める指定の DELETE が拒否されたら、稼働中のセッションにも何もしない（アーカイブしない）", async () => {
    raw.mockImplementation(async (url: string) =>
      url.startsWith("api/repos/")
        ? { ok: false, status: 403, json: async () => ({ error: { code: "locked_sessions", message: "locked" } }) }
        : ok(),
    );
    await render(node(repo("app@a")), [sess("s1", "app@a", { alive: true }), sess("s2", "app@a")]);
    await click(optBoxes()[0]);
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40a?stop=s1"]);
    expect(document.querySelector(".wcdel-result.is-failed")).not.toBeNull();
    expect(closeSessionPanes).not.toHaveBeenCalled();
  });

  it("名指ししていないセッションが動いていて拒否されたら（sessions_running_unlisted）、自分では止めない", async () => {
    raw.mockImplementation(async (url: string) =>
      url.startsWith("api/repos/")
        ? { ok: false, status: 409, json: async () => ({ error: { code: "sessions_running_unlisted", message: "x" } }) }
        : ok(),
    );
    await render(node(repo("app@a")), [sess("s1", "app@a", { alive: true })]);
    await click(optBoxes()[0]);
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40a?stop=s1"]);
    expect(document.querySelector(".wcdel-result.is-failed")).not.toBeNull();
  });

  // An Agent from before ?stop= refuses the copy for its running session and changes nothing: the
  // dialog halts the session (stopped, still listed) and asks again without the list, so the
  // DELETE settles it with the stopped ones and records it on the tombstone.
  it("?stop= を知らない Agent には、halt で止めてから止める指定なしでもう一度 DELETE する", async () => {
    let first = true;
    raw.mockImplementation(async (url: string) => {
      if (url.startsWith("api/repos/") && first) {
        first = false;
        return { ok: false, status: 409, json: async () => ({ error: { code: "sessions_running_delete", message: "x" } }) };
      }
      return ok();
    });
    await render(node(repo("app@a", { ahead: 1 })), [sess("s1", "app@a", { alive: true }), sess("s2", "app@a", { kind: "shell", alive: true })]);
    await click(optBoxes()[0]);
    await click(rowFor("app@a"));
    await click(runButton());
    expect(sent()).toEqual([
      "DELETE api/repos/app%40a?force=true&stop=s1%2Cs2",
      "POST api/sessions/s1/halt",
      "POST api/sessions/s2/halt",
      "DELETE api/repos/app%40a?force=true",
    ]);
    expect(onClose).toHaveBeenCalled();
  });

  it("sessions_running_delete でも 409 でなければ、halt には進まず DELETE の失敗として出す", async () => {
    raw.mockImplementation(async (url: string) =>
      url.startsWith("api/repos/")
        ? { ok: false, status: 500, json: async () => ({ error: { code: "sessions_running_delete", message: "x" } }) }
        : ok(),
    );
    await render(node(repo("app@a")), [sess("s1", "app@a", { alive: true })]);
    await click(optBoxes()[0]);
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40a?stop=s1"]);
    expect(document.querySelector(".wcdel-result.is-failed")).not.toBeNull();
  });

  it("?stop= を知らない Agent で halt に失敗したら、作業コピーは削除しに行かない", async () => {
    raw.mockImplementation(async (url: string) => {
      if (url.startsWith("api/repos/"))
        return { ok: false, status: 409, json: async () => ({ error: { code: "sessions_running_delete", message: "x" } }) };
      return { ok: false, json: async () => ({ error: "nope" }) };
    });
    await render(node(repo("app@a")), [sess("s1", "app@a", { alive: true })]);
    await click(optBoxes()[0]);
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40a?stop=s1", "POST api/sessions/s1/halt"]);
    expect(document.querySelector(".wcdel-result.is-failed")).not.toBeNull();
  });

  it("ブランチはチェックした時だけ、作業コピーを消した後に、親の作業コピーで消す", async () => {
    await render(node(repo("app@a")), []);
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40a"]);

    raw.mockClear();
    await render(node(repo("app@a")), []);
    await click(optBoxes()[0]);
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40a", "DELETE api/repos/app/branch?branch=temp%2Fa"]);
  });

  it("リモートも消すのは二段目のチェックだけで、ブランチを外すと一緒に下りる", async () => {
    await render(node(repo("app@a")), []);
    await click(optBoxes()[0]); // branches
    await click(optBoxes()[1]); // remote
    await click(optBoxes()[0]); // branches off — the remote tick must not survive it
    await click(optBoxes()[0]); // branches on again
    await click(runButton());
    expect(sent().at(-1)).toBe("DELETE api/repos/app/branch?branch=temp%2Fa");

    raw.mockClear();
    await render(node(repo("app@a")), []);
    await click(optBoxes()[0]);
    await click(optBoxes()[1]);
    await click(runButton());
    expect(sent().at(-1)).toBe("DELETE api/repos/app/branch?branch=temp%2Fa&remote=1");
  });

  it("稼働中のセッションは、チェックを入れて初めて止めてから消す", async () => {
    await render(node(repo("app@a")), [sess("s1", "app@a", { alive: true })]);
    // Blocked as it stands: the row cannot be ticked and nothing is sent.
    expect(rowFor("app@a").disabled).toBe(true);
    await click(runButton());
    expect(sent()).toEqual([]);

    raw.mockClear();
    await render(node(repo("app@a")), [sess("s1", "app@a", { alive: true })]);
    await click(optBoxes()[0]); // "stop the running sessions first"
    await click(runButton());
    // The DELETE names it: the Agent stops it once nothing else refuses the copy, and settles it
    // with the copy.
    expect(sent()).toEqual(["DELETE api/repos/app%40a?stop=s1"]);
    expect(closeSessionPanes).toHaveBeenCalledWith("s1");
  });

  it("止めると要確認になる行にも停止のチェックを出し、入れても自動では選ばず、選べば force 付きで消す", async () => {
    await render(node(repo("app@a", { ahead: 2 })), [sess("s1", "app@a", { alive: true })]);
    expect(optBoxes()).toHaveLength(1);
    await click(optBoxes()[0]);
    // Work would go with it, so the user has to tick the row themselves.
    expect(rowFor("app@a").disabled).toBe(false);
    expect(rowFor("app@a").checked).toBe(false);
    expect(document.querySelector(".wcdel-why")?.textContent).toBeTruthy();
    await click(runButton());
    expect(sent()).toEqual([]);
    await click(rowFor("app@a"));
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40a?force=true&stop=s1"]);
  });

  it("削除ロック中のセッションがいる行は、停止にチェックしても触らない", async () => {
    await render(node(repo("app@a")), [
      sess("s1", "app@a", { alive: true }),
      sess("s2", "app@a", { locked: true }),
    ]);
    // No tick is offered at all: the lock survives stopping, so there is nothing the run
    // could do with this row (and with no runnable row there is no branch to offer either).
    expect(optBoxes()).toHaveLength(0);
    await click(runButton());
    expect(sent()).toEqual([]);
  });

  it("worktree を1つでも残す間は本体クローンを消しに行かない", async () => {
    const base = node(repo("app", { worktree: false, parent: undefined, branch: "develop" }), [
      node(repo("app@b")),
      node(repo("app@c", { dirty: true })),
    ]);
    await render(base, []);
    await click(runButton());
    // app@c is left behind (unticked), so the clone itself cannot go this round — and the
    // row says so rather than failing with has_worktrees halfway through the run.
    expect(sent()).toEqual(["DELETE api/repos/app%40b"]);
  });

  it("offers unrelated copies as siblings at depth 0, none worded as the parent of another", async () => {
    const names = ["app@wip-a", "app@wip-b", "app@wip-c"];
    await render(names.map((n) => node(repo(n))), []);
    const depths = [...document.querySelectorAll<HTMLElement>(".wcdel-row")].map((el) => el.style.getPropertyValue("--wcdel-depth"));
    expect(depths).toEqual(["0", "0", "0"]);
    const intro = document.querySelector(".wcdel-intro")!.textContent!;
    expect(intro).toContain("3");
    for (const n of names) expect(intro).not.toContain(n);
  });

  it("sibling copies: only the ticked ones are archived and deleted, each after its own sessions", async () => {
    await render([node(repo("app@a")), node(repo("app@b"))], [sess("s1", "app@a"), sess("s2", "app@b")]);
    await click(rowFor("app@a"));
    await click(runButton());
    expect(sent()).toEqual(["DELETE api/repos/app%40b"]);
  });

  // Clear finished runs: the run's root in app@a, a reviewer it started in app@b. Deleting a
  // while b stays would archive the root and strand the reviewer outside any run.
  describe("a copy held by the copies it depends on", () => {
    const holds = new Map([["app@a", ["app@b"]]]);
    const unmerged = { relation: "unmerged" as const, targetUnique: 0, worktreeUnique: 3 };
    const pair = () => [node(repo("app@a")), node(repo("app@b", { integration: unmerged }))];
    const both = [sess("root", "app@a"), sess("rv", "app@b", { originSession: "root" })];

    it("is not deleted while its dependency is left unticked, as it opens", async () => {
      await render(pair(), both, holds);
      expect(rowFor("app@a").disabled).toBe(true);
      expect(runButton().disabled).toBe(true);
    });

    it("goes after its dependency once that is ticked", async () => {
      await render(pair(), both, holds);
      await click(rowFor("app@b"));
      expect(rowFor("app@a").disabled).toBe(false);
      await click(runButton());
      expect(sent()).toEqual(["DELETE api/repos/app%40b", "DELETE api/repos/app%40a"]);
    });

    it("stays, sessions and all, when the dependency's delete fails", async () => {
      raw.mockImplementation((url: string, init: { method: string }) =>
        Promise.resolve(init.method === "DELETE" && url.includes("app%40b?") ? { ok: false, json: async () => ({ error: "nope" }) } : ok()),
      );
      await render(pair(), both, holds);
      await click(rowFor("app@b"));
      await click(runButton());
      expect(sent()).toEqual(["DELETE api/repos/app%40b"]);
    });
  });

  describe("Clear finished runs: the archive outside the copies is still settling", () => {
    const renderWith = async (extra: { pending?: boolean; keptBack?: ReadonlySet<string> }) => {
      if (root) {
        await act(async () => root?.unmount());
        host.remove();
      }
      useSessionsStore.setState({ sessions: [] });
      host = document.createElement("div");
      document.body.appendChild(host);
      root = createRoot(host);
      await act(async () => {
        root!.render(
          <ToastProvider>
            <DeleteCopyModal nodes={[node(repo("app@a")), node(repo("app@b"))]} onClose={onClose} {...extra} />
          </ToastProvider>,
        );
      });
    };

    it("shows the rows at once but starts nothing until the archive has settled", async () => {
      await renderWith({ pending: true });
      expect(document.querySelectorAll(".wcdel-row")).toHaveLength(2);
      expect(runButton().disabled).toBe(true);
      await click(runButton());
      expect(sent()).toEqual([]);
    });

    it("skips a copy the re-check names right before the run, and says why", async () => {
      if (root) {
        await act(async () => root?.unmount());
        host.remove();
      }
      useSessionsStore.setState({ sessions: [] });
      host = document.createElement("div");
      document.body.appendChild(host);
      root = createRoot(host);
      await act(async () => {
        root!.render(
          <ToastProvider>
            <DeleteCopyModal nodes={[node(repo("app@a")), node(repo("app@b"))]} recheck={() => ({ kept: new Set(["app@a"]), holds: new Map() })} onClose={onClose} />
          </ToastProvider>,
        );
      });
      await click(runButton());
      expect(sent()).toEqual(["DELETE api/repos/app%40b"]);
      expect(document.querySelectorAll(".wcdel-result.is-failed")).toHaveLength(1);
      expect(onClose).not.toHaveBeenCalled();
    });

    // A and B opened as independent rows; while the dialog waited, a session A's run started
    // appeared in B, so deleting A would archive the run's root and strand it there.
    describe("a dependency that appeared after the dialog opened", () => {
      const mount = async (nodes: RepoTreeNode[]) => {
        if (root) {
          await act(async () => root?.unmount());
          host.remove();
        }
        useSessionsStore.setState({ sessions: [] });
        host = document.createElement("div");
        document.body.appendChild(host);
        root = createRoot(host);
        await act(async () => {
          root!.render(
            <ToastProvider>
              <DeleteCopyModal nodes={nodes} recheck={() => ({ kept: new Set(), holds: new Map([["app@a", ["app@b"]]]) })} onClose={onClose} />
            </ToastProvider>,
          );
        });
      };

      it("keeps A when B is not selected", async () => {
        await mount([node(repo("app@a")), node(repo("app@b", { dirty: true }))]);
        expect(rowFor("app@b").checked).toBe(false);
        await click(runButton());
        expect(sent()).toEqual([]);
      });

      it("keeps A when B's DELETE is refused, and deletes A after B when it goes", async () => {
        raw.mockImplementation(async (url: string, init: { method: string }) =>
          init.method === "DELETE" && url.includes("app%40b?")
            ? { ok: false, json: async () => ({ error: { code: "locked_sessions", message: "locked" } }) }
            : ok(),
        );
        await mount([node(repo("app@a")), node(repo("app@b"))]);
        await click(runButton());
        expect(sent()).toEqual(["DELETE api/repos/app%40b"]);

        raw.mockReset();
        raw.mockResolvedValue(ok());
        await mount([node(repo("app@a")), node(repo("app@b"))]);
        await click(runButton());
        expect(sent()).toEqual(["DELETE api/repos/app%40b", "DELETE api/repos/app%40a"]);
      });
    });

    it("announces the wait and ties a blocked row's reason to its checkbox", async () => {
      await renderWith({ pending: true, keptBack: new Set(["app@a"]) });
      expect(document.querySelector("p.wcdel-why[role=status]")).not.toBeNull();
      const id = rowFor("app@a").getAttribute("aria-describedby");
      expect(id).toBeTruthy();
      expect(document.getElementById(id!)?.textContent).toBeTruthy();
    });

    it("holds the copies a failed archive took back, and deletes only the rest", async () => {
      await renderWith({ keptBack: new Set(["app@a"]) });
      expect(rowFor("app@a").disabled).toBe(true);
      expect(rowFor("app@a").checked).toBe(false);
      expect(document.querySelector(".wcdel-grade-blocked")).not.toBeNull();
      await click(runButton());
      expect(sent()).toEqual(["DELETE api/repos/app%40b"]);
    });
  });

  it("a single entry in `nodes` keeps the single-copy wording", async () => {
    await render([node(repo("app@a"))], []);
    const intro = document.querySelector(".wcdel-intro")!.textContent!;
    expect(intro).toContain("app@a");
  });

  it("rows of one depth overlap, but the parent waits until every child delete has settled (#4736)", async () => {
    // Hold every child DELETE open so what has been SENT while they are pending is observable.
    const release: Array<() => void> = [];
    raw.mockImplementation((url: string, init: { method: string }) =>
      init.method === "DELETE" && /app%40[bc]\?/.test(url)
        ? new Promise((r) => release.push(() => r(ok())))
        : Promise.resolve(ok()),
    );
    await render(node(repo("app@a"), [node(repo("app@b")), node(repo("app@c"))]), [
      sess("s2", "app@b"),
      sess("s3", "app@c"),
    ]);
    await click(runButton());
    // Both children are in flight at once (c did not wait for b's delete); the parent is not sent.
    expect(sent()).toEqual(["DELETE api/repos/app%40b", "DELETE api/repos/app%40c"]);
    await act(async () => release[0]());
    expect(sent()).not.toContain("DELETE api/repos/app%40a");
    await act(async () => release[1]());
    expect(sent().at(-1)).toBe("DELETE api/repos/app%40a");
  });

  it("branch deletes take turns on the parent clone, and a failed one does not stall the next (#4736)", async () => {
    const release: Array<(r: unknown) => void> = [];
    raw.mockImplementation((url: string, init: { method: string }) =>
      url.includes("/branch?") ? new Promise((r) => release.push(r)) : Promise.resolve(ok()),
    );
    await render([node(repo("app@a")), node(repo("app@b"))], []);
    await click(optBoxes()[0]);
    await click(runButton());
    const branchCalls = () => sent().filter((c) => c.includes("/branch?"));
    // Both copies are gone, but only the first branch delete is on the wire.
    expect(sent().filter((c) => c.startsWith("DELETE api/repos/app%40"))).toHaveLength(2);
    expect(branchCalls()).toHaveLength(1);
    await act(async () => release[0]({ ok: false, json: async () => ({ error: "locked" }) }));
    expect(branchCalls()).toHaveLength(2);
    await act(async () => release[1](ok()));
  });

  it("a failed sibling keeps its note while the other finishes; the dialog stays open (#4736)", async () => {
    let finishB: () => void = () => {};
    raw.mockImplementation((url: string, init: { method: string }) => {
      if (url.startsWith("api/repos/app%40a?stop=s1&")) return Promise.resolve({ ok: false, json: async () => ({ error: "nope" }) });
      if (init.method === "DELETE" && url.startsWith("api/repos/app%40b?")) return new Promise((r) => (finishB = () => r(ok())));
      return Promise.resolve(ok());
    });
    await render([node(repo("app@a")), node(repo("app@b"))], [sess("s1", "app@a", { alive: true })]);
    await click(optBoxes()[0]);
    await click(runButton());
    // a's DELETE was refused; b is still pending, so no results yet.
    expect(sent()).toContain("DELETE api/repos/app%40a?stop=s1");
    expect(document.querySelectorAll(".wcdel-result")).toHaveLength(0);
    await act(async () => finishB());
    expect(sent()).toContain("DELETE api/repos/app%40b");
    expect(document.querySelectorAll(".wcdel-result.is-failed")).toHaveLength(1);
    expect(document.querySelectorAll(".wcdel-result:not(.is-failed)")).toHaveLength(1);
    expect(onClose).not.toHaveBeenCalled();
  });

  it.each([
    ["sessions_unobservable", true],
    ["worktree_archive_failed", false],
  ])("shows what the Agent names only for %s", async (code, named) => {
    const message = "read session meta /home/dev/.config/x/sbroken.json: unexpected end of JSON input";
    raw.mockResolvedValue({ ok: false, json: async () => ({ error: { code, message } }) });
    await render(node(repo("app@a")), []);
    await click(runButton());
    const note = document.querySelector(".wcdel-result.is-failed")?.textContent ?? "";
    expect(note).toContain(t(("err." + code) as Parameters<typeof t>[0]));
    expect(note.includes(message)).toBe(named);
  });
  describe("the Agent's list of the sessions a delete acts on (#7042)", () => {
    const listed = (...entries: object[]) =>
      listSessions.mockResolvedValue({ ok: true, json: async () => ({ sessions: entries }) });
    const linked = (name: string, over: object = {}) => ({
      name,
      label: "linked " + name,
      kind: "shell",
      settles: true,
      running: false,
      locked: false,
      ...over,
    });

    it("shows a session the rail does not have, counts it, and sends what it showed as ?expect=", async () => {
      listed(linked("sh1"), linked("sh2"));
      await render(node(repo("app@a")), [sess("sh1", "app@a", { kind: "shell", title: "own" })]);
      expect(listSessions.mock.calls[0][0]).toBe("api/repos/app%40a/delete-sessions");
      expect([...document.querySelectorAll(".wcdel-session-name")].map((e) => e.textContent).sort()).toEqual(["linked sh2", "own"]);
      expect(document.querySelector(".wcdel-summary")?.textContent).toContain(t("rp.del.summary_forget", { count: 2 }));
      await click(runButton());
      expect(expected()[0]?.split(",").sort()).toEqual(["sh1", "sh2"]);
      expect(closeSessionPanes.mock.calls.map((c) => c[0]).sort()).toEqual(["sh1", "sh2"]);
    });

    it("blocks the copy for a running linked shell and stops it only with the tick", async () => {
      listed(linked("sh1", { running: true }));
      await render(node(repo("app@a")), []);
      expect(rowFor("app@a")?.disabled).toBe(true);
      await click(optBoxes()[0]);
      await click(runButton());
      expect(sent()).toEqual(["DELETE api/repos/app%40a?stop=sh1"]);
      expect(expected()).toEqual(["sh1"]);
    });

    it("starts nothing until the list is in", async () => {
      let answer: (r: unknown) => void = () => {};
      listSessions.mockReturnValue(new Promise((resolve) => (answer = resolve)));
      await render(node(repo("app@a")), []);
      expect(runButton().disabled).toBe(true);
      expect(rowFor("app@a")?.disabled).toBe(true);
      expect(document.body.textContent).toContain(t("rp.del.listing"));
      await act(async () => answer({ ok: true, json: async () => ({ sessions: [] }) }));
      expect(runButton().disabled).toBe(false);
      expect(document.body.textContent).not.toContain(t("rp.del.listing"));
    });

    it("asks for no further list once it is closed", async () => {
      const answers: Array<(r: unknown) => void> = [];
      listSessions.mockImplementation(() => new Promise((resolve) => answers.push(resolve)));
      // More copies than run at once, so some are still to be asked when the dialog goes.
      await render(["a", "b", "c", "d", "e"].map((n) => node(repo("app@" + n))), []);
      const asked = listSessions.mock.calls.length;
      expect(asked).toBeLessThan(5);
      await act(async () => root?.unmount());
      root = null;
      await act(async () => answers.forEach((a) => a({ ok: false })));
      expect(listSessions.mock.calls.length).toBe(asked);
    });

    it("goes on with the rail's match when the read throws, still sending ?expect=", async () => {
      listSessions.mockRejectedValue(new Error("offline"));
      await render(node(repo("app@a")), [sess("s1", "app@a")]);
      await click(runButton());
      expect(expected()).toEqual(["s1"]);
    });

    it("names the sessions a refusal is about", async () => {
      listed(linked("sh1"));
      raw.mockResolvedValue({
        ok: false,
        status: 409,
        json: async () => ({ error: { code: "working_copy_sessions_changed", message: "x", sessions: ["sh1", "other"] } }),
      });
      await render(node(repo("app@a")), []);
      await click(runButton());
      expect(document.querySelector(".wcdel-result.is-failed")?.textContent).toContain(
        t("rp.del.refused_sessions", { wording: t("err.working_copy_sessions_changed"), names: "linked sh1, other" }),
      );
    });
  });
});
