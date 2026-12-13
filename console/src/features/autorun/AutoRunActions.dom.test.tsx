// The Auto-run view's row menu and "Clear finished runs": which dialog opens with what scope, and
// what the clear action archives after its confirmation.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { ConfirmProvider } from "../../ui/ConfirmProvider.tsx";
import { ToastProvider } from "../../ui/ToastProvider.tsx";
import { createRoot, type Root } from "react-dom/client";
import type { Session } from "../../types/session.ts";

vi.mock("../sessions/open.ts", () => ({ openSessionChat: () => {} }));
vi.mock("../memo/api.ts", () => ({
  memoQueueList: async () => ({ tenantEnabled: true, queues: [{ categoryId: "c1", repo: "r", category: "q" }] }),
  memoQueueDeliveries: async () => [
    { id: "d1", session: "run-a", state: "open" },
    { id: "d0", session: "run-old", state: "closed", sentAt: "2026-11-01T00:00:00Z", closedAt: "2026-11-01T00:45:00Z" },
  ],
}));
vi.mock("../repos/StopSessionsModal.tsx", () => ({
  StopSessionsModal: (p: { node: { repo: { name: string } }; only?: Set<string> }) => (
    <div data-stop-modal={p.node.repo.name} data-only={[...(p.only ?? [])].sort().join(",")} />
  ),
}));
vi.mock("../repos/DeleteCopyModal.tsx", () => ({
  DeleteCopyModal: (p: { node?: { repo: { name: string } }; nodes?: { repo: { name: string } }[]; pending?: boolean; keptBack?: ReadonlySet<string>; recheck?: () => { kept: ReadonlySet<string> } }) => (
    <div
      data-delete-modal={(p.nodes ?? (p.node ? [p.node] : [])).map((n) => n.repo.name).join(",")}
      data-pending={p.pending ? "1" : "0"}
      data-kept={[...(p.keptBack ?? [])].join(",")}
      data-recheck={p.recheck ? [...p.recheck().kept].join(",") : ""}
    />
  ),
}));
const confirm = vi.fn(async (_o: unknown) => true);
vi.mock("../../ui/confirmBridge.ts", async (orig) => ({ ...(await orig<object>()), askConfirm: (o: unknown) => confirm(o) }));
const rawCall = vi.fn(async (_u: string, _o?: unknown) => ({ ok: true }));
// An archive that lands: the session leaves the list, as the refresh after it would show.
const archiveLands = async (u: string) => {
  const name = u.split("/")[2];
  const { useSessionsStore: st } = await import("../sessions/store.ts");
  st.setState({ sessions: st.getState().sessions.filter((x) => x.name !== name) } as never);
  return { ok: true };
};
// The Agent's shelf (GET api/sessions/archived): every session whose archive answered ok, minus
// those a test restores from it. It is the only read of a parent's clean-up that is not the
// polled list, so it is served here rather than through rawCall (which counts archive requests).
const shelf = new Set<string>();
const restored = new Set<string>();
let shelfDown = false;
vi.mock("../../core/api/client.ts", async (orig) => ({
  ...(await orig<object>()),
  raw: async (u: string, o?: unknown) => {
    if (u === "api/sessions/archived") {
      return shelfDown
        ? ({ ok: false, json: async () => ({}) } as never)
        : ({ ok: true, json: async () => ({ sessions: [...shelf].filter((n) => !restored.has(n)).map((name) => ({ name })) }) } as never);
    }
    const r = await rawCall(u, o);
    if (r?.ok && u.endsWith("/archive?unless_run_child=1")) shelf.add(u.split("/")[2]);
    return r;
  },
  sessionDelete: async () => ({ ok: true }),
}));

const { AutoRunSection } = await import("./AutoRunSection.tsx");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useReposStore } = await import("../repos/store.ts");
const { ViewShownContext } = await import("../../lib/viewShown.ts");
const { t } = await import("../../lib/i18n/index.ts");

const g = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
g.IS_REACT_ACT_ENVIRONMENT = true;
let root: Root;
let host: HTMLDivElement;
const sess = (name: string, extra: Partial<Session>): Session => ({ name, title: name, kind: "claude", alive: true, ...extra });
const flush = () => act(async () => { await Promise.resolve(); await Promise.resolve(); });

beforeEach(async () => {
  confirm.mockClear();
  rawCall.mockReset();
  shelf.clear();
  restored.clear();
  shelfDown = false;
  rawCall.mockImplementation(archiveLands);
  useReposStore.setState({
    repos: [{ name: "base" }, { name: "base@wip-a", worktree: true, parent: "base" }, { name: "base@wip-o", worktree: true, parent: "base" }],
    loaded: true,
  } as never);
  useSessionsStore.setState({
    sessions: [
      sess("run-a", { origin: "queue", repo: "base@wip-a", createdAt: new Date().toISOString() }),
      sess("rev-a", { origin: "session", originSession: "run-a", repo: "base@wip-a" }),
      sess("mine", { origin: "user", repo: "base@wip-a" }),
      sess("run-old", { origin: "queue", alive: false, repo: "base@wip-o", createdAt: "2026-11-01T00:00:00Z", pr: { number: 3, state: "merged", url: "u" } }),
      sess("rev-old", { origin: "session", originSession: "run-old", alive: false, repo: "base" }),
    ],
    refresh: async () => {},
  } as never);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () =>
    root.render(
      <ViewShownContext.Provider value={true}>
        <ConfirmProvider>
          <ToastProvider>
            <AutoRunSection />
          </ToastProvider>
        </ConfirmProvider>
      </ViewShownContext.Provider>,
    ),
  );
  await flush();
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

const openMenu = async (run: string) => {
  await act(async () => host.querySelector<HTMLButtonElement>(`[data-autorun-run="${run}"] .autorun-run-menu`)!.click());
};
const item = (i: number) => document.body.querySelectorAll<HTMLButtonElement>(".ui-menu .ui-menu-item")[i];

describe("run row menu", () => {
  it("stops only the run's sessions, never the member's own session in the same copy", async () => {
    await openMenu("run-a");
    await act(async () => item(0).click());
    const m = document.body.querySelector("[data-stop-modal]")!;
    expect(m.getAttribute("data-stop-modal")).toBe("base@wip-a");
    expect(m.getAttribute("data-only")).toBe("rev-a,run-a");
  });

  it("opens the delete dialog on the run's worktree", async () => {
    useSessionsStore.setState({ sessions: useSessionsStore.getState().sessions.filter((s) => s.name !== "mine") } as never);
    await flush();
    await openMenu("run-a");
    await act(async () => item(1).click());
    expect(document.body.querySelector("[data-delete-modal]")!.getAttribute("data-delete-modal")).toBe("base@wip-a");
  });

  const sameSecond = "2026-11-02T00:00:00Z";
  it.each([
    ["another run sorted first", "ahead", "queue", undefined, sameSecond, sameSecond, false],
    ["another run sorted last", "z-last", "queue", undefined, sameSecond, sameSecond, false],
    ["another run without a timestamp", "ahead", "queue", undefined, sameSecond, undefined, false],
    ["another run with an undated creator", "ahead", "queue", undefined, undefined, sameSecond, false],
    ["a member handoff", "ahead", "handoff", "run-a", sameSecond, sameSecond, false],
    ["a child of this run", "ahead", "session", "run-a", sameSecond, sameSecond, true],
  ] as const)("offers the appropriate actions when the copy holds %s", async (_case, name, origin, originSession, rootTime, sessionTime, offersDelete) => {
    const worktree = { name: "base@wip-a", worktree: true, parent: "base", createdBy: "run-a" };
    await act(async () => {
      useReposStore.setState({ repos: [{ name: "base" }, worktree] });
      useSessionsStore.setState({ sessions: [
        sess("run-a", { origin: "queue", repo: worktree.name, createdAt: rootTime }),
        sess(name, { origin, originSession, repo: worktree.name, createdAt: sessionTime }),
      ] });
    });
    await openMenu("run-a");
    expect([...document.body.querySelectorAll(".ui-menu .ui-menu-item")].map((el) => el.textContent?.trim())).toEqual([
      t("autorun.stop_run"),
      ...(offersDelete ? [t("autorun.delete_worktree")] : []),
    ]);
  });

  // The dialog would archive the member's session along with the copy.
  it("offers no worktree deletion while a member's own session is in the copy", async () => {
    await openMenu("run-a");
    expect(document.body.querySelectorAll(".ui-menu .ui-menu-item")).toHaveLength(1);
  });

  it("offers no worktree deletion for a run in a base clone, and no stop once nothing is alive", async () => {
    useSessionsStore.setState({ sessions: useSessionsStore.getState().sessions.map((s) => (s.name === "run-a" ? { ...s, repo: "base" } : s)) } as never);
    await flush();
    await openMenu("run-a");
    expect(document.body.querySelectorAll(".ui-menu .ui-menu-item")).toHaveLength(1);
  });
});

describe("dialog lifetime", () => {
  it("keeps the stop dialog open when the run's sessions stop and the row moves away", async () => {
    await openMenu("run-a");
    await act(async () => item(0).click());
    useSessionsStore.setState({ sessions: useSessionsStore.getState().sessions.map((s) => (s.origin === "user" ? s : { ...s, alive: false })) } as never);
    await flush();
    expect(document.body.querySelector("[data-stop-modal]")).not.toBeNull();
  });
});

describe("dialog lifetime when the last run goes", () => {
  it("keeps the same dialog instance mounted when the run list empties", async () => {
    await openMenu("run-a");
    await act(async () => item(0).click());
    const before = document.body.querySelector("[data-stop-modal]")!;
    useSessionsStore.setState({ sessions: [] } as never);
    await flush();
    expect(host.querySelector(".pane-empty")).not.toBeNull();
    expect(document.body.querySelector("[data-stop-modal]")).toBe(before);
  });
});

describe("Clear finished runs", () => {
  it("archives the stopped sessions that do not go with a merged worktree, after one confirmation, then offers the worktree", async () => {
    await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
    await flush();
    expect(confirm).toHaveBeenCalledTimes(1);
    // rev-old sits in the base clone: archived here; run-old's merged worktree goes through the delete dialog.
    expect(rawCall.mock.calls.map((c) => c[0])).toEqual(["api/sessions/rev-old/archive?unless_run_child=1"]);
    expect(document.body.querySelector("[data-delete-modal]")!.getAttribute("data-delete-modal")).toBe("base@wip-o");
  });

  it("opens the delete dialog without waiting for the archive calls to settle", async () => {
    let release: (v: { ok: boolean }) => void = () => {};
    rawCall.mockImplementation(() => new Promise((r) => (release = r)));
    await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
    await flush();
    // rev-old's archive is still pending, yet the copy of the merged run is on offer.
    expect(rawCall.mock.calls.map((c) => c[0])).toEqual(["api/sessions/rev-old/archive?unless_run_child=1"]);
    expect(document.body.querySelector("[data-delete-modal]")!.getAttribute("data-delete-modal")).toBe("base@wip-o");
    expect(host.querySelector<HTMLButtonElement>(".autorun-clear")!.disabled).toBe(true);
    await act(async () => release({ ok: true }));
    await flush();
    expect(host.querySelector<HTMLButtonElement>(".autorun-clear")!.disabled).toBe(false);
  });

  it("holds the dialog back while the outside archive runs, and releases it once the archive landed", async () => {
    let release: (v: { ok: boolean }) => void = () => {};
    rawCall.mockImplementation(() => new Promise((r) => (release = r)));
    await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
    await flush();
    const modal = () => document.body.querySelector("[data-delete-modal]")!;
    expect(modal().getAttribute("data-pending")).toBe("1");
    useSessionsStore.setState({ sessions: useSessionsStore.getState().sessions.filter((x) => x.name !== "rev-old") } as never);
    await act(async () => release({ ok: true }));
    await flush();
    expect(modal().getAttribute("data-pending")).toBe("0");
    expect(modal().getAttribute("data-kept")).toBe("");
  });

  // rev-old (a session run-old started, in the base clone) is refused. If the dialog then deleted
  // run-old's copy, run-old would be archived with it and rev-old would stay with no run (#5606).
  it("takes the copy back when the archive of a session outside it failed", async () => {
    rawCall.mockImplementation(
      async () => ({ ok: false, json: async () => ({ error: { code: "meta_write_failed", message: "could not write the meta" } }) }) as never,
    );
    await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
    await flush();
    const modal = document.body.querySelector("[data-delete-modal]")!;
    expect(modal.getAttribute("data-pending")).toBe("0");
    expect(modal.getAttribute("data-kept")).toBe("base@wip-o");
  });

  // Everything archived fine, but a stopped child of the run appeared outside the copy while the
  // archive ran (another tab, or a restore from the shelf): the plan never saw it.
  it("takes the copy back when a new stopped child of the run appears outside it meanwhile", async () => {
    rawCall.mockImplementation(async (u: string) => {
      const r = await archiveLands(u);
      useSessionsStore.setState({
        sessions: [
          ...useSessionsStore.getState().sessions,
          sess("rev-new", { origin: "session", originSession: "run-old", alive: false, repo: "base", createdAt: "2026-11-05T00:00:00Z" }),
        ],
      } as never);
      return r;
    });
    await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
    await flush();
    const modal = document.body.querySelector("[data-delete-modal]")!;
    expect(modal.getAttribute("data-pending")).toBe("0");
    expect(modal.getAttribute("data-kept")).toBe("base@wip-o");
    // Run re-reads it too, so a child that shows up after the dialog settled is caught as well.
    expect(modal.getAttribute("data-recheck")).toBe("base@wip-o");
  });

  // The run's root queues behind its child in one group. The member resumes it while the child's
  // request is in flight; /archive would stop the running session, so it must not be sent.
  it("does not archive a session resumed after the plan, and keeps what it holds", async () => {
    const old = (n: string, extra: Partial<Session>) => sess(n, { alive: false, repo: "base", createdAt: "2026-11-01T00:00:00Z", ...extra });
    useSessionsStore.setState({
      sessions: [old("run-z", { origin: "queue" }), old("rev-z", { origin: "session", originSession: "run-z" })],
    } as never);
    await flush();
    let release: (v: { ok: boolean }) => void = () => {};
    rawCall.mockImplementation(() => new Promise((r) => (release = r)));
    await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
    await flush();
    expect(rawCall.mock.calls.map((c) => c[0])).toEqual(["api/sessions/rev-z/archive?unless_run_child=1"]);
    useSessionsStore.setState({
      sessions: useSessionsStore.getState().sessions.map((s) => (s.name === "run-z" ? { ...s, alive: true } : s)),
    } as never);
    await act(async () => release({ ok: true }));
    await flush();
    expect(rawCall.mock.calls.map((c) => c[0])).toEqual(["api/sessions/rev-z/archive?unless_run_child=1"]);
  });

  // run-z -> rev-z (X) -> c-z (C), all in the base clone. While C's request is in flight, another
  // tab restores X's other child (Y) from the shelf: X is unchanged, but archiving it would leave Y
  // outside any run.
  it("keeps a parent whose child was restored while the batch ran", async () => {
    const old = (n: string, extra: Partial<Session>) => sess(n, { alive: false, repo: "base", createdAt: "2026-11-01T00:00:00Z", ...extra });
    useSessionsStore.setState({
      sessions: [
        old("run-z", { origin: "queue" }),
        old("rev-z", { origin: "session", originSession: "run-z" }),
        old("c-z", { origin: "session", originSession: "rev-z" }),
      ],
    } as never);
    await flush();
    let release: (v: { ok: boolean }) => void = () => {};
    rawCall.mockImplementation(() => new Promise((r) => (release = r)));
    await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
    await flush();
    expect(rawCall.mock.calls.map((c) => c[0])).toEqual(["api/sessions/c-z/archive?unless_run_child=1"]);
    useSessionsStore.setState({
      sessions: [...useSessionsStore.getState().sessions, old("y-z", { origin: "session", originSession: "rev-z", createdAt: "2026-11-04T00:00:00Z" })],
    } as never);
    // c-z lands but stays listed until the next refresh.
    await act(async () => release({ ok: true }));
    await flush();
    expect(rawCall.mock.calls.map((c) => c[0])).toEqual(["api/sessions/c-z/archive?unless_run_child=1"]);
  });

  // R -> C and D in the base clone. C is archived and leaves the list; while D's request waits,
  // another tab restores C. Passing over C by name alone would archive R and strand C.
  it("keeps the parent when a child archived in this batch is restored while it ran", async () => {
    const old = (n: string, extra: Partial<Session>) => sess(n, { alive: false, repo: "base", createdAt: "2026-11-01T00:00:00Z", ...extra });
    const c = old("c-r", { origin: "session", originSession: "run-r", createdAt: "2026-11-02T00:00:00Z" });
    useSessionsStore.setState({
      sessions: [old("run-r", { origin: "queue" }), c, old("d-r", { origin: "session", originSession: "run-r", createdAt: "2026-11-03T00:00:00Z" })],
    } as never);
    await flush();
    const release = new Map<string, () => void>();
    rawCall.mockImplementation((u: string) => new Promise((r) => release.set(u.split("/")[2], () => r({ ok: true }))));
    await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
    await flush();
    // A run's sessions go one after another: c first. It lands and leaves the list.
    expect([...release.keys()]).toEqual(["c-r"]);
    useSessionsStore.setState({ sessions: useSessionsStore.getState().sessions.filter((x) => x.name !== "c-r") } as never);
    await act(async () => release.get("c-r")!());
    await flush();
    // d's request is out; before the run's own turn another tab brings c back.
    expect([...release.keys()]).toEqual(["c-r", "d-r"]);
    restored.add("c-r");
    useSessionsStore.setState({ sessions: [...useSessionsStore.getState().sessions, c] } as never);
    await act(async () => release.get("d-r")!());
    await flush();
    expect([...release.keys()]).not.toContain("run-r");
  });

  // The reviewer's timeline: the list is only polled and never shows c-r absent, so a name-only
  // pass-over would archive run-r. The Agent's shelf says c-r is not archived any more.
  it("keeps the parent when a child archived in this batch is restored and the list never showed it gone", async () => {
    const old = (n: string, extra: Partial<Session>) => sess(n, { alive: false, repo: "base", createdAt: "2026-11-01T00:00:00Z", ...extra });
    useSessionsStore.setState({
      sessions: [
        old("run-r", { origin: "queue" }),
        old("c-r", { origin: "session", originSession: "run-r", createdAt: "2026-11-02T00:00:00Z" }),
        old("d-r", { origin: "session", originSession: "run-r", createdAt: "2026-11-03T00:00:00Z" }),
      ],
    } as never);
    await flush();
    const release = new Map<string, () => void>();
    rawCall.mockImplementation((u: string) => new Promise((r) => release.set(u.split("/")[2], () => r({ ok: true }))));
    await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
    await flush();
    await act(async () => release.get("c-r")!());
    await flush();
    expect([...release.keys()]).toEqual(["c-r", "d-r"]);
    restored.add("c-r"); // restored in another tab; the polled list is untouched
    await act(async () => release.get("d-r")!());
    await flush();
    expect([...release.keys()]).not.toContain("run-r");
  });

  it("archives the parent once the shelf lists every child archived under it", async () => {
    const old = (n: string, extra: Partial<Session>) => sess(n, { alive: false, repo: "base", createdAt: "2026-11-01T00:00:00Z", ...extra });
    useSessionsStore.setState({
      sessions: [old("run-r", { origin: "queue" }), old("c-r", { origin: "session", originSession: "run-r" })],
    } as never);
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
    await flush();
    expect(rawCall.mock.calls.map((c) => c[0])).toEqual(["api/sessions/c-r/archive?unless_run_child=1", "api/sessions/run-r/archive?unless_run_child=1"]);
  });

  // The window the Console's own checks cannot close: a child restored in another tab after the
  // shelf read and before the parent's request. The Agent refuses the parent (409); the parent and
  // everything above it stay for the next clear.
  it("keeps the parent and its ancestors when the Agent refuses the parent for a run child back on the list", async () => {
    const old = (n: string, extra: Partial<Session>) => sess(n, { alive: false, repo: "base", createdAt: "2026-11-01T00:00:00Z", ...extra });
    useSessionsStore.setState({
      sessions: [
        old("run-z", { origin: "queue" }),
        old("rev-z", { origin: "session", originSession: "run-z" }),
        old("c-z", { origin: "session", originSession: "rev-z" }),
      ],
    } as never);
    await flush();
    rawCall.mockImplementation(async (u: string) =>
      u.startsWith("api/sessions/rev-z/")
        ? ({ ok: false, status: 409, json: async () => ({ error: { code: "run_child_listed", message: "a session this run started below it is still listed: c-z" } }) } as never)
        : archiveLands(u),
    );
    await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
    await flush();
    expect(rawCall.mock.calls.map((c) => c[0])).toEqual([
      "api/sessions/c-z/archive?unless_run_child=1",
      "api/sessions/rev-z/archive?unless_run_child=1",
    ]);
    const toasts = [...document.querySelectorAll(".ui-toast-msg")].map((e) => e.textContent ?? "");
    expect(toasts).toContain(t("autorun.clear_failed", { name: "rev-z", err: t("err.run_child_listed") }));
  });

  it("keeps the parent when the shelf cannot be read (unknown is not archived)", async () => {
    const old = (n: string, extra: Partial<Session>) => sess(n, { alive: false, repo: "base", createdAt: "2026-11-01T00:00:00Z", ...extra });
    useSessionsStore.setState({
      sessions: [old("run-r", { origin: "queue" }), old("c-r", { origin: "session", originSession: "run-r" })],
    } as never);
    await flush();
    shelfDown = true;
    await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
    await flush();
    expect(rawCall.mock.calls.map((c) => c[0])).toEqual(["api/sessions/c-r/archive?unless_run_child=1"]);
  });

  it("does not wait for ever on an archive that never answers: Run is released with the copy held", async () => {
    vi.useFakeTimers();
    try {
      rawCall.mockImplementation(() => new Promise(() => {}));
      await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
      await flush();
      const modal = () => document.body.querySelector("[data-delete-modal]")!;
      expect(modal().getAttribute("data-pending")).toBe("1");
      // The request, then its (absent) error body... the first wait is the request itself.
      await act(async () => { await vi.advanceTimersByTimeAsync(31000); });
      await act(async () => { await vi.advanceTimersByTimeAsync(31000); });
      expect(modal().getAttribute("data-pending")).toBe("0");
      expect(modal().getAttribute("data-kept")).toBe("base@wip-o");
    } finally {
      vi.useRealTimers();
    }
  });

  it("archives at most three runs at once, each run child-first, and a failure keeps only its own ancestors", async () => {
    const old = (n: string, extra: Partial<Session>) => sess(n, { alive: false, repo: "base", createdAt: "2026-11-01T00:00:00Z", ...extra });
    const many: Session[] = [];
    for (const i of [1, 2, 3, 4]) {
      many.push(old(`r${i}`, { origin: "queue" }), old(`c${i}`, { origin: "session", originSession: `r${i}` }));
    }
    const refresh = vi.fn(async () => {});
    useSessionsStore.setState({ sessions: many, refresh } as never);
    await flush();
    const pending = new Map<string, (v: { ok: boolean; json?: () => Promise<unknown> }) => void>();
    const order: string[] = [];
    let inflight = 0;
    let max = 0;
    rawCall.mockImplementation((u: string) => {
      const name = u.split("/")[2];
      order.push(name);
      max = Math.max(max, ++inflight);
      return new Promise((r) =>
        pending.set(name, (v) => {
          inflight--;
          r(v);
        }),
      );
    });
    const settle = async (name: string, ok: boolean) => {
      await act(async () => pending.get(name)!({ ok, json: async () => ({}) }));
      await flush();
    };
    await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
    await flush();
    // Three runs start (in the list's order); the fourth waits for a free slot.
    expect(order).toHaveLength(3);
    expect(order.every((n) => n.startsWith("c"))).toBe(true);
    const [first, second, third] = order;
    const waiting = ["c1", "c2", "c3", "c4"].find((n) => !order.includes(n))!;
    const run = (c: string) => c.replace("c", "r");
    await settle(second, false); // its run must stay: the child failed
    expect(order).toEqual([first, second, third, waiting]);
    await settle(first, true);
    expect(order).toContain(run(first));
    for (const n of [run(first), third, waiting]) await settle(n, true);
    expect(order).toContain(run(third));
    expect(order).toContain(run(waiting));
    // The last two parents are still in flight, so the refresh has not run.
    expect(refresh).not.toHaveBeenCalled();
    for (const n of [run(third), run(waiting)]) await settle(n, true);
    expect(order).not.toContain(run(second));
    expect(max).toBe(3);
    for (const c of [first, third, waiting]) expect(order.indexOf(c)).toBeLessThan(order.indexOf(run(c)));
    expect(refresh).toHaveBeenCalledTimes(1);
    expect(host.querySelector<HTMLButtonElement>(".autorun-clear")!.disabled).toBe(false);
  });

  it("leaves the sessions inside a listed copy to the dialog", async () => {
    useSessionsStore.setState({
      sessions: [
        ...useSessionsStore.getState().sessions,
        sess("rev-in", { origin: "session", originSession: "run-old", alive: false, repo: "base@wip-o", createdAt: "2026-11-02T00:00:00Z" }),
      ],
    } as never);
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
    await flush();
    expect(rawCall.mock.calls.map((c) => c[0])).toEqual(["api/sessions/rev-old/archive?unless_run_child=1"]);
    expect(document.body.querySelector("[data-delete-modal]")!.getAttribute("data-delete-modal")).toBe("base@wip-o");
  });

  it("does not offer a worktree a member's session entered while the confirmation was open", async () => {
    confirm.mockImplementationOnce(async () => {
      useSessionsStore.setState({
        sessions: [...useSessionsStore.getState().sessions, sess("late", { origin: "user", alive: false, repo: "base@wip-o", createdAt: "2026-11-05T00:00:00Z" })],
      } as never);
      return true;
    });
    await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
    await flush();
    expect(document.body.querySelector("[data-delete-modal]")).toBeNull();
  });

  it("archives the run's own session only after its children succeeded", async () => {
    useSessionsStore.setState({
      sessions: useSessionsStore.getState().sessions.map((s) => (s.name === "run-old" ? { ...s, repo: "base" } : s)),
    } as never);
    await flush();
    rawCall.mockImplementation(async (u: string) => ({ ok: !u.includes("rev-old"), json: async () => ({}) }) as never);
    await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
    await flush();
    expect(rawCall.mock.calls.map((c) => c[0])).toEqual(["api/sessions/rev-old/archive?unless_run_child=1"]);
    rawCall.mockImplementation(async () => ({ ok: true }));
  });

  it("archives nothing when the confirmation is declined", async () => {
    confirm.mockResolvedValueOnce(false);
    await act(async () => host.querySelector<HTMLButtonElement>(".autorun-clear")!.click());
    await flush();
    expect(rawCall).not.toHaveBeenCalled();
    expect(document.body.querySelector("[data-delete-modal]")).toBeNull();
  });
});
