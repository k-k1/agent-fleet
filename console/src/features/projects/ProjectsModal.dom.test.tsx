import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import type { ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Project } from "./api.ts";

const calls = { list: vi.fn(), create: vi.fn(), update: vi.fn(), del: vi.fn() };
// The sharing check's read of the working copies.
vi.mock("../../core/api/client.ts", async (orig) => ({ ...((await orig()) as object), api: async () => ({ repos: useReposStore.getState().repos }) }));
vi.mock("./api.ts", async (orig) => ({
  ...((await orig()) as object),
  listProjects: () => calls.list(),
  createProject: (d: unknown) => calls.create(d),
  updateProject: (p: unknown, d: unknown) => calls.update(p, d),
  deleteProject: (p: unknown) => calls.del(p),
}));

const startWork = vi.fn();
vi.mock("../repos/useStartWork.ts", () => ({ useStartWork: () => startWork }));
interface LaunchProps { repo: string; notice: ReactNode; onBack: () => void; onLaunch: (o: unknown) => Promise<{ ok: boolean }> }
let launch: LaunchProps;
vi.mock("../repos/LaunchModal.tsx", () => ({
  LaunchModal: (p: LaunchProps) => {
    launch = p;
    return <div role="dialog" data-launch>{p.notice}</div>;
  },
}));
vi.mock("../repos/useRepoRail.ts", () => ({ useRepoRailContext: () => ({ launchKinds: [], access: {}, claudeExpired: false, connsSettling: false }) }));

const { Modal } = await import("../../ui/Modal.tsx");
const { ProjectsModal } = await import("./ProjectsModal.tsx");
const { useProjectsStore } = await import("./store.ts");
const { useReposStore } = await import("../repos/store.ts");
const { useMySharesStore } = await import("../sharing/store.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { setUser } = await import("../../core/api/client.ts");
const { t } = await import("../../lib/i18n/index.ts");

const saved: Project = {
  id: "prj_0123456789abcdef",
  name: "Checkout",
  instructions: "Test both.",
  repos: [
    { folder: "api", state: "ok" },
    { folder: "web", state: "replaced" },
  ],
  revision: 3,
  createdAt: "",
  updatedAt: "",
};

let shareRead: () => Promise<boolean>;
let root: Root;
let host: HTMLDivElement;
const onClose = vi.fn();
const onLaunched = vi.fn();
const text = () => document.body.textContent ?? "";
const button = (label: string) =>
  [...document.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent === label || b.getAttribute("aria-label") === label).at(-1)!;
const click = (el: HTMLElement) => act(async () => el.click());
const box = (label: string) => [...document.querySelectorAll("label")].find((l) => l.textContent === label)!.querySelector("input")!;
const type = (el: HTMLInputElement | HTMLTextAreaElement, value: string) =>
  act(async () => {
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });

const show = () =>
  act(async () =>
    root.render(
      <ToastProvider>
        <ConfirmProvider>
          <ProjectsModal onClose={onClose} onLaunched={onLaunched} />
        </ConfirmProvider>
      </ToastProvider>,
    ),
  );
const reopen = async () => {
  await act(async () => root.unmount());
  root = createRoot(host);
  await show();
};

beforeEach(async () => {
  useProjectsStore.setState({ owner: null, projects: null, error: "" });
  shareRead = async () => true;
  calls.list.mockResolvedValue({ projects: [saved] });
  useReposStore.setState({
    repos: [
      { name: "api", workingCopyId: "wc_api" },
      { name: "web", workingCopyId: "wc_web" },
      { name: "docs", workingCopyId: "wc_docs" },
      { name: "api@fix", workingCopyId: "wc_fix", worktree: true, parent: "api" },
    ],
    loadState: "ok",
    refresh: async () => true,
    settle: async () => true,
  } as never);
  useMySharesStore.setState({
    shares: [{ id: "1", recipientUserKey: "x", scope: { type: "repo", key: "wc_docs" }, permission: "ro" }],
    refresh: () => shareRead(),
  });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await show();
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  for (const f of Object.values(calls)) f.mockReset();
  onClose.mockReset();
});

describe("ProjectsModal", () => {
  it("closes when another member is on screen, and shows nothing of theirs", async () => {
    calls.list.mockResolvedValue({ projects: [{ ...saved, name: "Theirs" }] });
    await act(async () => setUser("somebody-else"));
    expect(onClose).toHaveBeenCalled();
    await act(async () => useProjectsStore.getState().load());
    expect(text()).not.toContain("Theirs");
    expect(text()).not.toContain("Checkout");
    await act(async () => setUser(""));
  });

  it("opens a project's pane and leaves the hub", async () => {
    const { useLayoutStore } = await import("../../layout/store.ts");
    const { allPanes } = await import("../../layout/ops.ts");
    onLaunched.mockReset();
    await click(button(t("pjx.view_open_of", { name: "Checkout" })));
    expect(allPanes(useLayoutStore.getState().layout).map((p) => p.content)).toContainEqual({ kind: "project", projectId: saved.id });
    expect(onLaunched).toHaveBeenCalledOnce();
  });

  it("keeps Escape from the dialog under it while a save or a delete runs", async () => {
    const hub = vi.fn();
    const escape = () => act(async () => void document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })));
    await act(async () =>
      root.render(
        <ToastProvider>
          <ConfirmProvider>
            <Modal title="hub" onClose={hub}>x</Modal>
            <ProjectsModal onClose={onClose} onLaunched={onLaunched} />
          </ConfirmProvider>
        </ToastProvider>,
      ),
    );
    let done!: (r: unknown) => void;
    calls.del.mockReturnValue(new Promise((r) => (done = r)));
    await click(button(t("pjx.delete", { name: "Checkout" })));
    await click(button(t("common.delete")));
    expect(calls.del).toHaveBeenCalledOnce();
    await escape();
    await act(async () => done({ id: saved.id, revision: 0 }));
    calls.update.mockReturnValue(new Promise(() => {}));
    await click(button(t("pjx.edit", { name: "Checkout" })));
    await click(button(t("common.save")));
    expect(calls.update).toHaveBeenCalledOnce();
    await escape();
    expect(hub).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("creates a project, and warns when a chosen repository is shared", async () => {
    await click(button(t("pjx.new")));
    expect(text()).toContain(t("pjx.instructions_hint"));
    expect(text()).not.toContain("api@fix"); // a worktree is no repository of its own
    expect(button(t("common.save")).disabled).toBe(true);
    await type(document.querySelector<HTMLInputElement>("input[type=text]")!, " Docs ");
    await click(box("api"));
    expect(text()).not.toContain(t("pjx.shared_warning", { folders: "docs" }));
    await click(box("docs"));
    expect(text()).toContain(t("pjx.shared_warning", { folders: "docs" }));
    calls.create.mockResolvedValue({ id: saved.id, revision: 4 });
    await click(button(t("common.save")));
    expect(calls.create).toHaveBeenCalledWith({ name: "Docs", instructions: "", sessionsMayMerge: false, repos: [{ folder: "api" }, { folder: "docs" }] });
    expect(calls.list).toHaveBeenCalledTimes(2);
    expect(text()).toContain(t("pjx.intro"));
  });

  // Off unless the member ticks it: the permission to merge is theirs to give.
  it("saves the permission to merge only when it is ticked", async () => {
    await click(button(t("pjx.new")));
    await type(document.querySelector<HTMLInputElement>("input[type=text]")!, "Docs");
    const may = box(t("pjx.may_merge"));
    expect(may.checked).toBe(false);
    await click(may);
    calls.create.mockResolvedValue({ id: saved.id, revision: 4 });
    await click(button(t("common.save")));
    expect(calls.create).toHaveBeenCalledWith({ name: "Docs", instructions: "", sessionsMayMerge: true, repos: [] });
  });

  it("says which repository cannot be used, and accepts it only when told to", async () => {
    expect(text()).toContain(t("pjx.row_broken", { folders: "web" }));
    await click(button(t("pjx.edit", { name: "Checkout" })));
    expect(text()).toContain(t("pjx.state_replaced"));
    calls.update.mockResolvedValue({ id: saved.id, revision: 4 });
    await click(button(t("common.save")));
    expect(calls.update).toHaveBeenLastCalledWith(saved, expect.objectContaining({ repos: [{ folder: "api" }, { folder: "web" }] }));
    await click(button(t("pjx.edit", { name: "Checkout" })));
    await click(box(t("pjx.relink", { folder: "web" })));
    await click(button(t("common.save")));
    expect(calls.update).toHaveBeenLastCalledWith(
      saved,
      expect.objectContaining({ repos: [{ folder: "api" }, { folder: "web", relink: true }] }),
    );
  });

  it("keeps the text when the save is refused, and asks before it is thrown away", async () => {
    await click(button(t("pjx.edit", { name: "Checkout" })));
    const area = document.querySelector("textarea")!;
    await type(area, "New text");
    calls.update.mockResolvedValue({ error: { code: "project_changed", message: "x" } });
    await click(button(t("common.save")));
    expect(text()).toContain(t("err.project_changed"));
    expect(document.querySelector("textarea")!.value).toBe("New text");
    await click(button(t("common.cancel")));
    expect(text()).toContain(t("pjx.discard_body"));
    await click(button(t("pjx.discard")));
    expect(document.querySelector("textarea")).toBeNull();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("names the folder a refusal is about", async () => {
    await click(button(t("pjx.edit", { name: "Checkout" })));
    calls.update.mockResolvedValue({ error: { code: "project_repo_no_id", message: "x", folder: "docs" } });
    await click(button(t("common.save")));
    expect(text()).toContain("docs: " + t("err.project_repo_no_id"));
  });

  it("does not save text over the limit, counted in bytes", async () => {
    await click(button(t("pjx.edit", { name: "Checkout" })));
    await type(document.querySelector("textarea")!, "あ".repeat(6000));
    expect(button(t("common.save")).disabled).toBe(true);
    expect(text()).toContain(t("pjx.instructions_too_long", { kib: "17.6" }));
  });

  it("does not send a create twice without a yes when the first answer was unclear", async () => {
    await click(button(t("pjx.new")));
    await type(document.querySelector<HTMLInputElement>("input[type=text]")!, "Docs");
    calls.create.mockResolvedValue({ error: "unclear" });
    await click(button(t("common.save")));
    expect(text()).toContain(t("pjx.unknown_result"));
    await click(button(t("common.save")));
    expect(text()).toContain(t("pjx.again_body"));
    expect(calls.create).toHaveBeenCalledTimes(1);
    await click(button(t("pjx.again")));
    expect(calls.create).toHaveBeenCalledTimes(2);
    // The list shows it now: the next press finds it and sends nothing.
    calls.list.mockResolvedValue({ projects: [saved, { ...saved, id: "prj_new", name: "Docs", instructions: "", repos: [] }] });
    await click(button(t("common.save")));
    expect(calls.create).toHaveBeenCalledTimes(2);
    expect(text()).toContain(t("pjx.intro"));
  });

  it("closes when an unclear save turns out to have arrived, and only then", async () => {
    await click(button(t("pjx.edit", { name: "Checkout" })));
    await type(document.querySelector("textarea")!, "New text");
    calls.update.mockResolvedValue({ error: "unclear" });
    calls.list.mockResolvedValue({ projects: [{ ...saved, instructions: "New text" }] }); // same revision: not this save
    await click(button(t("common.save")));
    expect(document.querySelector("textarea")!.value).toBe("New text");
    calls.list.mockResolvedValue({ projects: [{ ...saved, instructions: "New text", revision: 4 }] });
    await click(button(t("common.save")));
    expect(document.querySelector("textarea")).toBeNull();
  });

  it("does not take another save for its own when the repository is still not linked", async () => {
    await click(button(t("pjx.edit", { name: "Checkout" })));
    await click(box(t("pjx.relink", { folder: "web" })));
    calls.update.mockResolvedValue({ error: "unclear" });
    calls.list.mockResolvedValue({ projects: [{ ...saved, revision: 4 }] });
    await click(button(t("common.save")));
    expect(text()).toContain(t("pjx.unknown_result"));
  });

  it("keeps the draft when another account is on screen, and saves nothing", async () => {
    await click(button(t("pjx.edit", { name: "Checkout" })));
    await type(document.querySelector("textarea")!, "New text");
    setUser("somebody-else");
    try {
      await click(button(t("common.save")));
      expect(calls.update).not.toHaveBeenCalled();
      expect(text()).toContain(t("pjx.moved"));
      expect(document.querySelector("textarea")!.value).toBe("New text");
      await click(button(t("common.cancel")));
      await click(button(t("pjx.discard")));
      expect(onClose).toHaveBeenCalled();
    } finally {
      setUser("");
    }
  });

  it("holds a save until the shares are known, and says when they are not", async () => {
    let answer!: (ok: boolean) => void;
    shareRead = () => new Promise((r) => (answer = r));
    await reopen();
    await click(button(t("pjx.edit", { name: "Checkout" })));
    expect(button(t("common.save")).disabled).toBe(true);
    expect(text()).toContain(t("pjx.sharing_checking"));
    await act(async () => answer(false));
    expect(text()).toContain(t("pjx.sharing_failed"));
    expect(button(t("common.save")).disabled).toBe(false);
    await click(button(t("pjx.retry")));
    await act(async () => answer(true));
    expect(text()).not.toContain(t("pjx.sharing_failed"));
  });

  it("does not warn about sharing while no project lists a repository", async () => {
    shareRead = async () => false;
    await reopen();
    expect(text()).toContain(t("pjx.sharing_failed"));
    calls.list.mockResolvedValue({ projects: [] });
    await reopen();
    expect(text()).toContain(t("pjx.empty"));
    expect(text()).not.toContain(t("pjx.sharing_failed"));
    await click(button(t("pjx.new")));
    await click(box("api"));
    expect(text()).toContain(t("pjx.sharing_failed"));
  });

  it("deletes only after a yes, and shows the list as it is then", async () => {
    calls.del.mockResolvedValue({ id: saved.id, revision: 0 });
    await click(button(t("pjx.delete", { name: "Checkout" })));
    expect(calls.del).not.toHaveBeenCalled();
    calls.list.mockResolvedValue({ projects: [] });
    await click(button(t("common.delete")));
    expect(calls.del).toHaveBeenCalledWith(saved);
    expect(text()).toContain(t("pjx.empty"));
  });
});

it("does not take a failed load for an empty list", async () => {
  calls.list.mockResolvedValue({ error: { code: "projects_unavailable", message: "x" } });
  useProjectsStore.setState({ owner: null, projects: null }); // nothing was read before
  await reopen();
  expect(text()).toContain(t("err.projects_unavailable"));
  expect(text()).not.toContain(t("pjx.empty"));
  expect(button(t("pjx.new")).disabled).toBe(true);
});

it("starts a session in a listed repository that is still the linked one", async () => {
  expect(button(t("pjx.start_in", { name: "Checkout", folder: "web" }))).toBeUndefined(); // it was replaced
  await click(button(t("pjx.start_in", { name: "Checkout", folder: "api" })));
  expect(document.querySelector("[data-launch]")!.textContent).toContain(t("pjx.launch_notice", { name: "Checkout" }));
  startWork.mockResolvedValue({ ok: true, name: "s1" });
  await act(async () => launch.onLaunch({ kind: "codex" }));
  expect(startWork).toHaveBeenCalledWith(expect.objectContaining({ seedless: true, project: { id: saved.id, folder: "api" } }), { kind: "codex" });
  expect(onLaunched).toHaveBeenCalled();
});

it("does not start a session in another workspace", async () => {
  startWork.mockClear();
  await click(button(t("pjx.start_in", { name: "Checkout", folder: "api" })));
  setUser("somebody@example.com");
  await act(async () => launch.onLaunch({ kind: "codex" }));
  expect(startWork).not.toHaveBeenCalled();
  setUser("");
});
