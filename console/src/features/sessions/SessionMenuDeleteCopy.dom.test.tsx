import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ToastProvider } from "../../ui/ToastProvider.tsx";
import { t } from "../../lib/i18n/index.ts";
import { useProjectFilter } from "../project/filter.ts";
import { useReposStore, type Repo } from "../repos/store.ts";
import type { Session } from "../../types/session.ts";
import { SessionMenu } from "./SessionMenu.tsx";
import { SessionModals } from "./SessionModals.tsx";
import { useSessionsStore } from "./store.ts";
import { useSessionUI } from "./ui.ts";
import type { SessionActions } from "./useSessionActions.tsx";

const actions = new Proxy({}, { get: () => async () => {} }) as SessionActions;
const base: Repo = { name: "app", path: "/repos/app" };
const worktree = (name: string): Repo => ({
  name: "app@" + name,
  path: "/repos/app@" + name,
  worktree: true,
  parent: base.name,
  branch: "temp/" + name,
  workingCopyId: "copy-" + name,
});
const parent = worktree("parent");
const child = worktree("child");
const sibling = worktree("sibling");
const session = (name: string, r: Repo, over: Partial<Session> = {}): Session => ({
  name,
  kind: "claude",
  repo: r.name,
  dir: r.path,
  workingCopyId: r.workingCopyId,
  ...over,
});
const source = session("sparent", parent);

function Menu({ s, running }: { s: Session; running: boolean }) {
  const [open, setOpen] = useState(true);
  return <SessionMenu s={s} actions={actions} running={running} open={open} place={() => {}} onClose={() => setOpen(false)} />;
}

let root: Root;
let host: HTMLDivElement;
const render = async (s = source, running = true) => {
  await act(async () => root.render(<ToastProvider><SessionModals /><Menu s={s} running={running} /></ToastProvider>));
};
const entry = () => [...document.querySelectorAll<HTMLButtonElement>(".sess-menu button")]
  .find((b) => b.textContent?.trim() === t("repo.delete_wc"));
const folders = () => [...document.querySelectorAll(".wcdel-name")].map((el) => el.textContent);

beforeEach(() => {
  useReposStore.setState({ repos: [base, parent, child, sibling] });
  useSessionsStore.setState({
    owner: null,
    sessions: [source, session("schild", child, { originSession: source.name }), session("ssibling", sibling)],
  });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  useSessionUI.getState().dismiss("deleteCopy");
  useProjectFilter.getState().setQ("");
  host.remove();
});

describe("session menu working-copy deletion", () => {
  it("opens the existing deletion plan with the worktree and its nested copies", async () => {
    await render();
    expect(entry()?.classList.contains("danger")).toBe(true);
    await act(async () => entry()!.click());
    expect(entry()).toBeUndefined();
    expect(folders()).toEqual([parent.name, child.name]);
  });

  it("uses the same filtered descendants as the working-copy row", async () => {
    useProjectFilter.getState().setQ(parent.name);
    await render();
    await act(async () => entry()!.click());
    expect(folders()).toEqual([parent.name]);
  });

  it("includes a detached descendant whose unattended session matches the search", async () => {
    const matchingSource = { ...source, title: "delete target" };
    useSessionsStore.setState({
      sessions: [
        matchingSource,
        session("srun", parent, { origin: "queue" }),
        session("schild", child, { origin: "session", originSession: "srun", title: "delete target" }),
        session("ssibling", sibling),
      ],
    });
    useProjectFilter.getState().setQ("delete target");
    await render(matchingSource);
    await act(async () => entry()!.click());
    expect(folders()).toEqual([parent.name, child.name]);
    expect(document.querySelector(".wcdel-row:nth-child(2) .wcdel-branch")?.textContent).toBe(t("rp.lineage_detached"));
  });

  it("hides the action when matching IDs come from a checkout created after the session", async () => {
    useReposStore.setState({ repos: [base, { ...parent, createdAt: "2026-12-12T10:00:00Z" }] });
    await render({ ...source, createdAt: "2026-12-12T09:00:00Z" });
    expect(entry()).toBeUndefined();
  });

  it("disables deletion for a locked worktree", async () => {
    useReposStore.getState().setLocked(parent.name, true);
    await render();
    expect(entry()?.disabled).toBe(true);
    expect(entry()?.title).toBe(t("repo.locked_hint"));
  });

  it.each([
    ["the base checkout", session("sbase", base), true],
    ["a replaced worktree", { ...source, workingCopyId: "previous-copy" }, true],
    ["an unreachable workspace", source, false],
  ])("hides the action for %s", async (_label, s, running) => {
    await render(s, running);
    expect(entry()).toBeUndefined();
  });
});
