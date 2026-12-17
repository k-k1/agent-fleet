// What the launch dialog shows when a review opens it (#6394): the source branch as the chosen one
// although the clone has not fetched it, and no prefix advisory for the Console's own mr-N / pr-N.
import "fake-indexeddb/auto";
import { IDBFactory } from "fake-indexeddb";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, type ComponentProps } from "react";
import { createRoot, type Root } from "react-dom/client";

const branchList = vi.hoisted(() => ({ answer: {} as unknown }));
vi.mock("../../core/api/client.ts", () => ({
  getTenant: () => "",
  getUser: () => "",
  api: async (url: string) =>
    url.endsWith("/branches") ? branchList.answer : { kinds: [] },
  apiJSON: async (url: string) =>
    url.endsWith("/branch-name/check")
      ? { warnings: [{ code: "prefix_mismatch", message: "no prefix" }, { code: "other_note", message: "another note" }] }
      : {},
  repoPromptTemplates: async () => ({ groups: [] }),
  errText: () => "",
  errDetail: () => "",
  isTransientErr: () => false,
}));

const { LaunchModal } = await import("./LaunchModal.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { resetAttachDraftDB } = await import("../../lib/attachDraft.ts");
const { t } = await import("../../lib/i18n/index.ts");
import { openAccess } from "../../test/launchAccess.ts";

let root: Root | null = null;
let host: HTMLDivElement;

async function settle(ms = 0): Promise<void> {
  await act(async () => void (await new Promise((r) => setTimeout(r, ms))));
  for (let i = 0; i < 5; i++) await act(async () => void (await new Promise((r) => setTimeout(r, 0))));
}
async function render(props: Partial<ComponentProps<typeof LaunchModal>>): Promise<void> {
  await act(async () => {
    root!.render(
      <ToastProvider>
        <LaunchModal access={openAccess()} repo="web" branch="main" kinds={["claude"]} onClose={() => {}} onLaunch={async () => ({ ok: true })} {...props} />
      </ToastProvider>,
    );
  });
  await settle();
}
const openLocation = async () => {
  const head = [...document.querySelectorAll<HTMLButtonElement>(".launch-sec-head")].find(
    (b) => b.querySelector(".launch-sec-label")?.textContent === t("launch.field.location"),
  )!;
  if (head.getAttribute("aria-expanded") !== "true") await act(async () => head.click());
  await settle();
};
const rows = () => [...document.querySelectorAll<HTMLButtonElement>(".branch-item")];
const chosen = () => rows().filter((r) => r.querySelector(".bi-name")?.textContent?.startsWith("●"));
const warnings = () => [...document.querySelectorAll(".launch-branch-warns li")];
async function typeName(text: string): Promise<void> {
  const input = document.querySelector<HTMLInputElement>(`input[placeholder="${t("launch.branch_ph")}"]`)!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, text);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await settle(450); // the check waits for typing to stop
}

beforeEach(() => {
  branchList.answer = { branches: [{ name: "main", current: true, unix: 200 }, { name: "old", unix: 100 }] };
  localStorage.clear();
  globalThis.indexedDB = new IDBFactory();
  resetAttachDraftDB();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root?.unmount());
  host.remove();
  root = null;
});

describe("a launch opened for a review", () => {
  it("lists the source branch the clone has not fetched, as the chosen one, and keeps it re-pickable", async () => {
    await render({ initialExistingBranch: "feature/from-mr" });
    await openLocation();
    expect(rows()[0].textContent).toContain("feature/from-mr");
    expect(rows()[0].textContent).toContain(t("rp.branch_unfetched"));
    expect(chosen()).toContain(rows()[0]);
    await act(async () => rows().find((r) => r.textContent?.includes("old"))!.click());
    expect(chosen()).not.toContain(rows()[0]);
    await act(async () => rows()[0].click());
    expect(chosen()).toContain(rows()[0]);
  });

  it("adds no second row for a source branch the clone already has", async () => {
    await render({ initialExistingBranch: "old" });
    await openLocation();
    expect(rows()).toHaveLength(2);
    expect(document.body.textContent).not.toContain(t("rp.branch_unfetched"));
  });

  it("claims nothing about the clone when its branch list could not be read", async () => {
    branchList.answer = { error: { code: "http_502" } };
    await render({ initialExistingBranch: "old" });
    await openLocation();
    expect(rows()).toHaveLength(0);
    expect(document.body.textContent).not.toContain(t("rp.branch_unfetched"));
  });

  it.each(["mr-12", "pr-12"])("has no prefix advisory for its own name %s until the member edits it", async (name) => {
    await render({ initialNewBranch: name, initialBase: "refs/merge-requests/12/head" });
    await openLocation();
    await settle(450);
    expect(warnings().map((w) => w.textContent?.trim())).toEqual(["another note"]);
    await typeName("my-review");
    expect(warnings()).toHaveLength(2);
  });

  it("keeps the advisory for a proposed name of any other launch", async () => {
    await render({ initialNewBranch: "mr-12" });
    await openLocation();
    await settle(450);
    expect(warnings()).toHaveLength(2);
  });
});
