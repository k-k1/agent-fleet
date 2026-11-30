// "Archive stopped sessions in this worktree…" in the session context menu (#5354 part 3): it
// opens the bulk-archive dialog scoped to the session's own linked worktree, and is offered only
// where the dialog itself would list the session.
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ToastProvider } from "../../ui/ToastProvider.tsx";
import { SessionMenu } from "./SessionMenu.tsx";
import { useSessionsStore } from "./store.ts";
import { useReposStore } from "../repos/store.ts";
import { useArchiveStoppedTarget } from "../active/archiveStoppedStore.ts";
import { t } from "../../lib/i18n/index.ts";
import type { Session } from "../../types/session.ts";
import type { Repo } from "../repos/store.ts";
import type { SessionActions } from "./useSessionActions.tsx";

const actions = new Proxy({}, { get: () => async () => {} }) as SessionActions;
const base = { name: "app", path: "/r/app", remote: "github.com", remotePath: "acme/app" } as Repo;
const wt = { name: "app@a", path: "/r/app@a", worktree: true, parent: "app", branch: "feature/a", remote: "github.com", remotePath: "acme/app" } as Repo;
const inWt = (name: string, over: Partial<Session> = {}): Session =>
  ({ name, kind: "claude", alive: false, repo: "app@a", dir: "/r/app@a", place: { kind: "worktree", id: "app@a", parent: "app" }, worktree: true, ...over }) as Session;

let root: Root;
let host: HTMLDivElement;
const render = async (s: Session, running = true) => {
  await act(async () => {
    root.render(<ToastProvider><SessionMenu s={s} actions={actions} running={running} open place={() => {}} onClose={() => {}} /></ToastProvider>);
  });
};
const entry = () => [...document.querySelectorAll<HTMLElement>(".sess-menu button")].find((b) => b.textContent?.includes(t("srow.archive_worktree"))) ?? null;

beforeEach(() => {
  localStorage.clear();
  useReposStore.setState({ repos: [base, wt] });
  useArchiveStoppedTarget.setState({ target: null });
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
});
