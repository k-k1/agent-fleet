// An import that lands after the member switched tenant or account (#7472) joins no working set and
// offers no launch: both would act on the scope switched to.
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  api: vi.fn(async (url: string) => (url.startsWith("api/repos") ? { repos: [] } : {})),
  isTransientErr: () => false,
  getTenant: () => "",
  getUser: () => "",
}));
let answer!: (v: unknown) => void;
vi.mock("../repos/clone.ts", async (orig) => ({ ...((await orig()) as object), initRepo: () => new Promise((r) => (answer = r)) }));
let init: ((name: string) => Promise<void>) | null = null;
vi.mock("../repos/NewRepoModal.tsx", () => ({
  NewRepoModal: (p: { onInit: (name: string) => Promise<void> }) => {
    init = p.onInit;
    return null;
  },
}));

const { ProjectTree } = await import("./ProjectTree.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { useReposStore } = await import("../repos/store.ts");
const { getSettings, setSettings } = await import("../../lib/settings.ts");
const { t } = await import("../../lib/i18n/index.ts");

let root: Root | null = null;
let host: HTMLDivElement;

beforeEach(async () => {
  localStorage.clear();
  init = null;
  useTenantStore.setState({ tenant: "acme", resolved: true, whoami: { email: "member@example.com" } as never });
  useWorkspaceStore.setState({ state: "running" } as never);
  setSettings({ workingSets: [{ id: "w1", name: "Set", repos: [], convs: [], sessions: [], schedules: [] }], workingSetActive: "w1" } as never);
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <ProjectTree />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
  await act(async () => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("pj.clone")}"]`)!.click());
});
afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
});

const importLate = async (move: () => void) => {
  let done!: Promise<void>;
  await act(async () => void (done = init!("fresh")));
  await act(async () => move());
  await act(async () => {
    useReposStore.setState({ repos: [{ name: "fresh", path: "/home/dev/repos/fresh", branch: "main" }] as never });
    answer({ ok: true, name: "fresh" });
    await done;
  });
};
const members = () => (getSettings().workingSets as { repos: string[] }[])[0].repos;

it("joins the selected set and offers a launch in the scope it was started in", async () => {
  await importLate(() => {});
  expect(members()).toEqual(["fresh"]);
  expect(document.body.textContent).toContain(t("pj.start_now"));
});

it.each([
  ["a tenant switch", { tenant: "other" }],
  ["an account switch", { whoami: { email: "second@example.com" } as never }],
])("does neither after %s", async (_, to) => {
  await importLate(() => useTenantStore.setState(to));
  expect(members()).toEqual([]);
  expect(document.body.textContent).not.toContain(t("pj.start_now"));
});
