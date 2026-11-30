// "Archive stopped sessions in this worktree…" in the session context menu (#5354 part 3): it
// opens the bulk-archive dialog scoped to the session's own linked worktree, and is offered only
// where the dialog itself would list the session.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import * as scope from "../active/archiveStopped.ts";
import { ToastProvider } from "../../ui/ToastProvider.tsx";
import { SessionMenu } from "./SessionMenu.tsx";
import { SessionModals } from "./SessionModals.tsx";
import { foldScopeKey } from "../../lib/foldStore.ts";
import { useSessionsStore } from "./store.ts";
import { useReposStore } from "../repos/store.ts";
import { useArchiveStoppedTarget } from "../active/archiveStoppedStore.ts";
import { t } from "../../lib/i18n/index.ts";
import type { Session } from "../../types/session.ts";
import type { Repo } from "../repos/store.ts";
import type { SessionActions } from "./useSessionActions.tsx";

vi.mock("../active/archiveStopped.ts", { spy: true });

const actions = new Proxy({}, { get: () => async () => {} }) as SessionActions;
const base = { name: "app", path: "/r/app", remote: "github.com", remotePath: "acme/app" } as Repo;
const wt = { name: "app@a", path: "/r/app@a", worktree: true, parent: "app", branch: "feature/a", remote: "github.com", remotePath: "acme/app" } as Repo;
const inWt = (name: string, over: Partial<Session> = {}): Session =>
  ({ name, kind: "claude", alive: false, repo: "app@a", dir: "/r/app@a", place: { kind: "worktree", id: "app@a", parent: "app" }, worktree: true, ...over }) as Session;

let root: Root;
let host: HTMLDivElement;
const render = async (s: Session, running = true) => {
  await act(async () => {
    root.render(<ToastProvider><SessionModals /><SessionMenu s={s} actions={actions} running={running} open place={() => {}} onClose={() => {}} /></ToastProvider>);
  });
};
const entry = () => [...document.querySelectorAll<HTMLElement>(".sess-menu button")].find((b) => b.textContent?.includes(t("srow.archive_worktree"))) ?? null;

beforeEach(() => {
  localStorage.clear();
  useReposStore.setState({ repos: [base, wt] });
  useArchiveStoppedTarget.setState({ target: null });
  useSessionsStore.setState({ owner: null });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("session menu → archive stopped sessions in this worktree", () => {
  it("opens the dialog scoped to the session's worktree", async () => {
    const s = inWt("s1");
    useSessionsStore.setState({ sessions: [s] });
    await render(s);
    await act(async () => entry()!.click());
    expect(useArchiveStoppedTarget.getState().target).toEqual({ groupKey: "r:github.com/acme/app", label: "app", folder: "app@a" });
  });

  it("is not offered for a base checkout's session", async () => {
    const s = { name: "b1", kind: "claude", alive: false, repo: "app", dir: "/r/app", place: { kind: "repo", id: "app" } } as Session;
    useSessionsStore.setState({ sessions: [s] });
    await render(s);
    expect(entry()).toBeNull();
  });

  it("is not offered while the Agent is unreachable", async () => {
    const s = inWt("s1");
    useSessionsStore.setState({ sessions: [s] });
    await render(s, false);
    expect(entry()).toBeNull();
  });

  it("opens the dialog itself (the host lives with the app-level session dialogs), with only that worktree picked", async () => {
    const s = inWt("s1");
    const other = inWt("s2", { repo: "app@b", dir: "/r/app@b", place: { kind: "worktree", id: "app@b", parent: "app" } });
    useReposStore.setState({ repos: [base, wt, { ...wt, name: "app@b", path: "/r/app@b", branch: "feature/b" } as Repo] });
    useSessionsStore.setState({ sessions: [s, other] });
    await render(s);
    await act(async () => entry()!.click());
    const boxes = [...document.querySelectorAll<HTMLInputElement>('[data-archive-worktree] input[type="checkbox"]')];
    expect(boxes).toHaveLength(1);
    expect(boxes[0]!.checked).toBe(true);
  });

  it("is hidden while the session list belongs to another scope, and back once it is the current one's", async () => {
    const s = inWt("s1");
    useSessionsStore.setState({ sessions: [s], owner: "someone-else\u0000other-tenant" });
    await render(s);
    expect(entry()).toBeNull();
    await act(async () => useSessionsStore.setState({ owner: foldScopeKey() }));
    expect(entry()).not.toBeNull();
  });

  it("does not scan the worktrees for a closed menu, only once it opens", async () => {
    const s = inWt("s1");
    useSessionsStore.setState({ sessions: [s] });
    const spy = vi.mocked(scope.sessionArchiveScope);
    spy.mockClear();
    const menu = (open: boolean) => (
      <ToastProvider><SessionMenu s={s} actions={actions} running open={open} place={() => {}} onClose={() => {}} /></ToastProvider>
    );
    await act(async () => root.render(menu(false)));
    expect(spy).not.toHaveBeenCalled();
    expect(entry()).toBeNull();
    await act(async () => root.render(menu(true)));
    expect(spy).toHaveBeenCalled();
    expect(entry()).not.toBeNull();
  });
});
