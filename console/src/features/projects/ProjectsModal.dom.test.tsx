import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Project } from "./api.ts";

const calls = { list: vi.fn(), create: vi.fn(), update: vi.fn(), del: vi.fn() };
vi.mock("./api.ts", async (orig) => ({
  ...((await orig()) as object),
  listProjects: () => calls.list(),
  createProject: (d: unknown) => calls.create(d),
  updateProject: (p: unknown, d: unknown) => calls.update(p, d),
  deleteProject: (p: unknown) => calls.del(p),
}));

const { ProjectsModal } = await import("./ProjectsModal.tsx");
const { useReposStore } = await import("../repos/store.ts");
const { useMySharesStore } = await import("../sharing/store.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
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

let root: Root;
let host: HTMLDivElement;
const onClose = vi.fn();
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

beforeEach(async () => {
  calls.list.mockResolvedValue({ projects: [saved] });
  useReposStore.setState({
    repos: [
      { name: "api", workingCopyId: "wc_api" },
      { name: "web", workingCopyId: "wc_web" },
      { name: "docs", workingCopyId: "wc_docs" },
      { name: "api@fix", workingCopyId: "wc_fix", worktree: true, parent: "api" },
    ],
    refresh: async () => {},
  } as never);
  useMySharesStore.setState({
    shares: [{ id: "1", recipientUserKey: "x", scope: { type: "repo", key: "wc_docs" }, permission: "ro" }],
    refresh: async () => {},
  });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await act(async () =>
    root.render(
      <ToastProvider>
        <ConfirmProvider>
          <ProjectsModal onClose={onClose} />
        </ConfirmProvider>
      </ToastProvider>,
    ),
  );
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  for (const f of Object.values(calls)) f.mockReset();
  onClose.mockReset();
});

describe("ProjectsModal", () => {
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
    expect(calls.create).toHaveBeenCalledWith({ name: "Docs", instructions: "", repos: [{ folder: "api" }, { folder: "docs" }] });
    expect(calls.list).toHaveBeenCalledTimes(2);
    expect(text()).toContain(t("pjx.intro"));
  });

  it("says which repository cannot be used, and accepts it only when told to", async () => {
    expect(text()).toContain(t("pjx.row_broken", { folders: "web" }));
    await click(button(t("pjx.edit", { name: "Checkout" })));
    expect(text()).toContain(t("pjx.state_replaced"));
    calls.update.mockResolvedValue({ id: saved.id, revision: 4 });
    await click(button(t("common.save")));
    expect(calls.update).toHaveBeenLastCalledWith(saved, expect.objectContaining({ repos: [{ folder: "api" }, { folder: "web" }] }));
    await click(button(t("pjx.edit", { name: "Checkout" })));
    await click(box(t("pjx.relink")));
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
  await act(async () => root.unmount());
  root = createRoot(host);
  await act(async () =>
    root.render(
      <ToastProvider>
        <ConfirmProvider>
          <ProjectsModal onClose={onClose} />
        </ConfirmProvider>
      </ToastProvider>,
    ),
  );
  expect(text()).toContain(t("err.projects_unavailable"));
  expect(text()).not.toContain(t("pjx.empty"));
  expect(button(t("pjx.new")).disabled).toBe(true);
});
