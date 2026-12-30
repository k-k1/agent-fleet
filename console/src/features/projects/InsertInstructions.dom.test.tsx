import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const listProjects = vi.fn();
vi.mock("./api.ts", async (orig) => ({ ...((await orig()) as object), listProjects: () => listProjects() }));
const { InsertInstructions } = await import("./InsertInstructions.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { t } = await import("../../lib/i18n/index.ts");

let root: Root;
let host: HTMLDivElement;
const onInsert = vi.fn();
const show = (session: string) =>
  act(async () =>
    root.render(
      <ToastProvider>
        <InsertInstructions session={session} projectId="prj_1" disabled={false} onInsert={onInsert} />
      </ToastProvider>,
    ),
  );
const press = () => act(async () => host.querySelector<HTMLButtonElement>("button")!.click());

beforeEach(() => {
  onInsert.mockReset();
  listProjects.mockReset();
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});

it("inserts the instructions as they are now", async () => {
  listProjects.mockResolvedValue({ projects: [{ id: "prj_1", name: "Shop", instructions: " Test both.\n" }] });
  await show("s1");
  await press();
  expect(onInsert).toHaveBeenCalledWith('Instructions of the project "Shop":\nTest both.');
});

it("says why nothing was inserted", async () => {
  await show("s1");
  for (const [res, text] of [
    [{ projects: [] }, t("pjx.insert_gone")],
    [{ projects: [{ id: "prj_1", name: "Shop", instructions: "" }] }, t("pjx.insert_none", { name: "Shop" })],
    [{ error: "unclear" }, t("pjx.insert_no_answer")],
  ] as const) {
    listProjects.mockResolvedValue(res);
    await press();
    expect(document.body.textContent).toContain(text);
  }
  expect(onInsert).not.toHaveBeenCalled();
});

it("leaves the box of another session alone", async () => {
  let answer!: (v: unknown) => void;
  listProjects.mockReturnValue(new Promise((r) => (answer = r)));
  await show("s1");
  await press();
  await show("s2");
  await act(async () => answer({ projects: [{ id: "prj_1", name: "Shop", instructions: "x" }] }));
  expect(onInsert).not.toHaveBeenCalled();
});
