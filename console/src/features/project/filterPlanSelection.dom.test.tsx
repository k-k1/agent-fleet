// What the stop and delete dialogs tick when they are opened on a filtered rail tree (#5729): a copy
// the tree draws only to lead to a match, or only for a row placed by working-copy id, must not put
// an unrelated unattended run into the initial selection.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Repo } from "../repos/store.ts";
import type { Session } from "../../types/session.ts";
import type { RepoTreeNode } from "../../lib/project.ts";

vi.mock("../../core/api/client.ts", async (orig) => ({ ...((await orig()) as object), raw: vi.fn() }));
vi.mock("../../layout/store.ts", () => ({
  useLayoutStore: (sel: (s: unknown) => unknown) => sel({ closeSessionPanes: () => {} }),
}));

const { projectRepoTrees } = await import("./filter.ts");
const { StopSessionsModal } = await import("../repos/StopSessionsModal.tsx");
const { DeleteCopyModal } = await import("../repos/DeleteCopyModal.tsx");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useReposStore } = await import("../repos/store.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { parseSearchQuery } = await import("../../lib/searchQuery.ts");
const { t } = await import("../../lib/i18n/index.ts");

const at = (n: number) => `2026-09-0${n}T00:00:00Z`;
const contained = { relation: "contained" as const, targetUnique: 1, worktreeUnique: 0 };
const wt = (name: string, n: number): Repo => ({
  name,
  worktree: true,
  parent: "app",
  branch: "temp/" + name.split("@")[1],
  createdAt: at(n),
  workingCopyId: "wc_" + name.split("@")[1],
  integration: contained,
});
// The base matches the query by its branch.
const BASE: Repo = { name: "app", branch: "needle", workingCopyId: "wc_app" };
const REPOS = [BASE, wt("app@a", 1), wt("app@b", 2)];

const sess = (name: string, extra: Partial<Session>): Session => ({ name, title: name, kind: "claude", alive: true, ...extra });
const run = sess("run", { repo: "app@a", origin: "queue", createdAt: at(1) });
// The member's handoff from the run's worktree, in a copy of its own.
const hand = sess("hand", { repo: "app@b", origin: "user", originSession: "run", createdAt: at(2) });
// Started through a symlink: stored as "other", drawn under app@b by its working-copy id.
const linked = sess("linked", { title: "needle", repo: "..", place: { kind: "other" }, workingCopyId: "wc_b", createdAt: at(3) });

let root: Root | null = null;
let host: HTMLDivElement;

beforeEach(() => {
  localStorage.clear();
  useReposStore.setState({ repos: REPOS, loaded: true });
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
});

/** The node the rail draws for `name` under `query`, as its row menu hands it to the dialogs. */
function drawn(sessions: Session[], name = "app", query = "needle", repos: Repo[] = REPOS, shown = new Set<string>()): RepoTreeNode {
  const { roots } = projectRepoTrees(repos, sessions, {
    set: null,
    shown,
    terms: parseSearchQuery(query),
    refs: new Map(),
  });
  const find = (nodes: RepoTreeNode[]): RepoTreeNode | undefined => {
    for (const n of nodes) {
      const hit = n.repo.name === name ? n : find(n.children);
      if (hit) return hit;
    }
  };
  return find(roots)!;
}

async function open(dialog: "stop" | "delete", sessions: Session[], node: RepoTreeNode): Promise<void> {
  useSessionsStore.setState({ sessions });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <ToastProvider>
        {dialog === "stop" ? <StopSessionsModal node={node} onClose={() => {}} /> : <DeleteCopyModal node={node} onClose={() => {}} />}
      </ToastProvider>,
    );
  });
}

/** Every listed row of a dialog with whether it opens ticked. */
const ticks = (dialog: "stop" | "delete"): Record<string, boolean> =>
  Object.fromEntries(
    [...document.querySelectorAll(dialog === "stop" ? ".wcstop-head" : ".wcdel-head")].map((row) => [
      row.querySelector(dialog === "stop" ? ".wcstop-name" : ".wcdel-name")!.textContent,
      row.querySelector("input")!.checked,
    ]),
  );
const noted = (dialog: "stop" | "delete") =>
  [...document.querySelectorAll(dialog === "stop" ? ".wcstop-why" : ".wcdel-why")].filter(
    (el) => el.textContent === t(dialog === "stop" ? "rp.stop.why_filter" : "rp.del.why_filter"),
  ).length;

const stopped = (s: Session): Session => ({ ...s, alive: false });

describe("a link-placed match in a child of an unattended run's copy", () => {
  it("ticks neither the run nor the copy the link drew in the stop dialog", async () => {
    const sessions = [run, hand, linked];
    await open("stop", sessions, drawn(sessions));
    expect(ticks("stop")).toEqual({ hand: false, run: false });
    expect(noted("stop")).toBe(2);
  });

  it("ticks neither the run's copy nor the copy the link drew in the delete dialog", async () => {
    const sessions = [run, hand, linked].map(stopped);
    await open("delete", sessions, drawn(sessions));
    expect(ticks("delete")).toEqual({ app: false, "app@a": false, "app@b": false });
    expect(noted("delete")).toBe(2);
  });

  it("ticks the member's sessions of the drawn copy when that copy's own menu opens the plan", async () => {
    const sessions = [run, hand, linked];
    await open("stop", sessions, drawn(sessions, "app@b"));
    expect(ticks("stop")).toEqual({ hand: true });
    act(() => root!.unmount());
    host.remove();
    const off = sessions.map(stopped);
    await open("delete", off, drawn(off, "app@b"));
    expect(ticks("delete")).toEqual({ "app@b": true });
  });
});

describe("a stored match below an unattended run's copy", () => {
  const sessions = [run, { ...hand, title: "needle" }, linked];

  it("lists the run in the stop dialog but leaves it unticked", async () => {
    await open("stop", sessions, drawn(sessions));
    expect(ticks("stop")).toEqual({ needle: true, run: false });
    expect(noted("stop")).toBe(1);
  });

  it("lists the run's copy in the delete dialog but leaves it unticked", async () => {
    const off = sessions.map(stopped);
    await open("delete", off, drawn(off));
    expect(ticks("delete")).toMatchObject({ "app@a": false, "app@b": true });
    expect(noted("delete")).toBe(1);
  });

  it("keeps the run's copy unticked when the live sessions are to be stopped first", async () => {
    await open("delete", sessions, drawn(sessions));
    const withStop = document.querySelector<HTMLInputElement>(".wcdel-opt input")!;
    await act(async () => withStop.click());
    expect(ticks("delete")).toMatchObject({ "app@a": false, "app@b": true });
  });

  it("ticks the run when the filter matches the run itself", async () => {
    const named = [{ ...run, title: "needle run" }, hand];
    await open("stop", named, drawn(named));
    expect(ticks("stop")).toMatchObject({ "needle run": true });
    expect(noted("stop")).toBe(0);
  });
});

describe("a member's copy between the base and a match", () => {
  const repos = [BASE, wt("app@c", 1), wt("app@d", 2)];
  const mid = sess("mid", { repo: "app@c", origin: "user", createdAt: at(1) });
  const leaf = sess("leaf", { title: "needle", repo: "app@d", origin: "session", originSession: "mid", createdAt: at(2) });

  it("keeps its member session ticked: only unattended runs are held back there", async () => {
    const sessions = [mid, leaf];
    useReposStore.setState({ repos });
    await open("stop", sessions, drawn(sessions, "app", "needle", repos));
    expect(ticks("stop")).toEqual({ mid: true, needle: true });
  });

  it("counts a scheduled run's child as the member's own when the schedule is shown", async () => {
    const cron = sess("cron", { repo: "app@x", origin: "schedule", scheduleId: "s1", createdAt: at(1) });
    const kept = { ...mid, origin: "session" as const, originSession: "cron", worktree: true };
    const sessions = [cron, kept, leaf];
    useReposStore.setState({ repos });
    await open("stop", sessions, drawn(sessions, "app", "needle", repos, new Set(["s1"])));
    expect(ticks("stop")).toMatchObject({ mid: true });
    act(() => root!.unmount());
    host.remove();
    await open("stop", sessions, drawn(sessions, "app", "needle", repos));
    expect(ticks("stop")).toMatchObject({ mid: false });
  });
});

describe("a base shown only to lead to a match", () => {
  const repos = [{ ...BASE, branch: "develop", integration: contained }, wt("app@b", 2)];
  const baseRun = sess("baserun", { repo: "app", origin: "queue", createdAt: at(1) });
  const own = sess("own", { repo: "app", origin: "user", createdAt: at(2) });
  const match = sess("match", { title: "needle", repo: "app@b", origin: "user", createdAt: at(3) });

  it("leaves its unattended run unticked and its member sessions as before", async () => {
    const sessions = [baseRun, own, match];
    useReposStore.setState({ repos });
    await open("stop", sessions, drawn(sessions, "app", "needle", repos));
    expect(ticks("stop")).toEqual({ baserun: false, own: true, needle: true });
  });
});

describe("a copy the plan reaches by two paths", () => {
  // C holds the run A in `detached`, A holds the handoff B, and B (listed under the base) has the
  // child D that is drawn only for a link-placed row. The walk meets B through A first.
  const repos = [
    { ...BASE, branch: "develop", integration: contained },
    { ...wt("app@c", 1), branch: "needle-c" },
    wt("app@a", 2),
    wt("app@b", 3),
    wt("app@d", 4),
  ];
  const sessions = [
    sess("c", { repo: "app@c", origin: "user", createdAt: at(1) }),
    sess("a", { title: "needle a", repo: "app@a", origin: "queue", originSession: "c", createdAt: at(2) }),
    sess("b", { title: "needle b", repo: "app@b", origin: "user", originSession: "a", createdAt: at(3) }),
    sess("d", { repo: "app@d", origin: "user", originSession: "b", createdAt: at(4) }),
    sess("dlink", { title: "needle", repo: "..", place: { kind: "other" }, workingCopyId: "wc_d", createdAt: at(5) }),
  ];

  it("keeps the drawn child in the stop dialog, once and unticked", async () => {
    useReposStore.setState({ repos });
    await open("stop", sessions, drawn(sessions, "app", "needle", repos));
    expect(document.querySelectorAll(".wcstop-row")).toHaveLength(4);
    expect(ticks("stop")).toEqual({ c: true, "needle a": true, "needle b": true, d: false });
  });

  it("keeps it in the delete dialog too, so the base cannot go past it", async () => {
    const off = sessions.map(stopped);
    useReposStore.setState({ repos });
    await open("delete", off, drawn(off, "app", "needle", repos));
    expect(ticks("delete")).toEqual({ app: false, "app@c": true, "app@a": true, "app@b": true, "app@d": false });
  });
});
