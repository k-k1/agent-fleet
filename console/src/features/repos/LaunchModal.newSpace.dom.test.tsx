// The new-space dialog (#5233): a handoff from another member's space has no repository to open
// it in, so the dialog starts the session in a new space of the recipient's own. It keeps the
// dialog's prompt box and title, and sends `space` where the home dialog sends nothing.
import "fake-indexeddb/auto";
import { IDBFactory } from "fake-indexeddb";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Mock } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  getTenant: () => "",
  getUser: () => "",
  api: async (url: string) => (url.includes("api/ssm/profiles") ? [] : url.includes("api/me/ui-state") ? {} : url.includes("api/env/ui-prefs") ? {} : { branches: [] }),
  repoPromptTemplates: async () => ({ groups: [] }),
  errText: (e: { message?: string }) => e?.message ?? "",
  errDetail: (e: { message?: string }) => e?.message ?? "",
  isTransientErr: () => false,
}));

const { LaunchModal } = await import("./LaunchModal.tsx");
const { resetAttachDraftDB } = await import("../../lib/attachDraft.ts");
const { setSettings, cancelPrefsTimersForTest } = await import("../../lib/settings.ts");
const { resumePrefsTimersForTest } = await import("../../lib/settings/sync.ts");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { Modal } = await import("../../ui/Modal.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { t } = await import("../../lib/i18n/index.ts");
import { openAccess } from "../../test/launchAccess.ts";
import type { LaunchAccess, LaunchOpts, LaunchResult } from "./LaunchModal.tsx";

type Launch = (o: LaunchOpts) => Promise<LaunchResult>;

let root: Root | null = null;
let host: HTMLDivElement;
let onLaunch: Mock<Launch>;

const liveKinds = new Map<string, unknown>([["claude", { kind: "claude", routes: ["anthropic-subscription"], usableRoutes: ["anthropic-subscription"] }]]);
const access: LaunchAccess = { kinds: liveKinds as LaunchAccess["kinds"], noRoute: false, allOff: false };

async function settle(): Promise<void> {
  for (let i = 0; i < 5; i++) await act(async () => void (await new Promise((r) => setTimeout(r, 0))));
}
async function mount(props: { newSpace?: boolean; home?: boolean; onClose?: () => void; under?: () => void }): Promise<void> {
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          {/* What the dialog is stacked on (the Start hub, the inbox). */}
          {props.under && <Modal title="under" onClose={props.under}>under</Modal>}
          <LaunchModal newSpace={props.newSpace} home={props.home} repo="" kinds={["claude"]} access={access} initialPrompt="carry on" initialTitle="Carry on" onClose={props.onClose ?? (() => {})} onLaunch={onLaunch} />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
  await settle();
}
const goButton = () => document.querySelector<HTMLButtonElement>("button.launch-go")!;

beforeEach(() => {
  localStorage.clear();
  globalThis.indexedDB = new IDBFactory();
  resetAttachDraftDB();
  cancelPrefsTimersForTest();
  resumePrefsTimersForTest();
  onLaunch = vi.fn<Launch>(async () => ({ ok: true }));
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
  setSettings({});
});

describe("the coordinator dialog (ADR 0158)", () => {
  let method: string;
  const coordinator = { title: "Lead of Shop", place: "In its own folder", driverOf: () => method, blocked: false };
  let opens = false;
  beforeEach(() => void (opens = false));
  const show = (initialPrompt: string) =>
    act(async () =>
      root!.render(
        <ToastProvider>
          <ConfirmProvider>
            <LaunchModal home coordinator={{ ...coordinator, ...(opens ? { opens: () => true } : {}) }} repo="" kinds={["codex"]} access={openAccess()} initialPrompt={initialPrompt} initialTitle="Shop" onClose={() => {}} onLaunch={onLaunch} />
          </ConfirmProvider>
        </ToastProvider>,
      ),
    );

  it.each(["managed", ""])("takes the execution method from the opener and offers no choice of it (%j)", async (want) => {
    method = want;
    await show("divide the work");
    await settle();
    expect(document.body.textContent).toContain("Lead of Shop");
    expect(document.body.textContent).not.toContain(t("launch.first_prompt")); // it is not optional here
    const details = [...document.querySelectorAll<HTMLButtonElement>(".launch-sec-head")].find((b) => b.textContent!.includes(t("start.details")));
    if (details?.getAttribute("aria-expanded") === "false") await act(async () => details.click());
    expect(document.body.textContent).not.toContain(t("launch.driver_terminal"));
    expect(document.body.textContent).not.toContain(t("launch.own_default_save"));
    await act(async () => goButton().click());
    await settle();
    expect(onLaunch.mock.calls[0][0]).toMatchObject({ kind: "codex", driver: want, title: "Shop", worktree: false });
  });

  it("waits for a first task", async () => {
    await show("");
    await settle();
    expect(goButton().disabled).toBe(true);
  });

  it("waits for what the opener needs first", async () => {
    await show("divide the work");
    await settle();
    expect(goButton().disabled).toBe(false);
    coordinator.blocked = true;
    await show("divide the work");
    expect(goButton().disabled).toBe(true);
    coordinator.blocked = false;
  });

  it("asks for no first prompt where the Agent writes it, and leaves the home draft alone", async () => {
    method = "";
    opens = true;
    await show("a draft of the home launch");
    await settle();
    expect(document.querySelector("textarea")).toBeNull();
    expect(goButton().disabled).toBe(false);
    await act(async () => goButton().click());
    await settle();
    expect(onLaunch.mock.calls[0][0]).toMatchObject({ prompt: "", images: [], title: "Shop" });
  });
});

describe("the new-space dialog", () => {
  it("launches into a new space with the seeded text and title, in no worktree", async () => {
    await mount({ newSpace: true });
    expect(document.body.textContent).toContain(t("launch.title_new_space"));
    await act(async () => goButton().click());
    await settle();
    expect(onLaunch).toHaveBeenCalledTimes(1);
    const o = onLaunch.mock.calls[0][0];
    expect(o.space).toEqual({ name: "" });
    expect(o).toMatchObject({ prompt: "carry on", title: "Carry on", worktree: false, subdir: "", newBranch: "" });
  });

  it("is the only dialog that sends a space: the home dialog sends none", async () => {
    await mount({ home: true });
    await act(async () => goButton().click());
    await settle();
    expect(onLaunch.mock.calls[0][0].space).toBeUndefined();
  });

  // Stacked on the hub: while the create is out, Escape must not fall to the hub under it, whose
  // close would take the dialog (and the means to learn the outcome) down with it.
  it("keeps Escape here while the create is out, instead of closing what it is stacked on", async () => {
    let answer!: (r: LaunchResult) => void;
    onLaunch.mockImplementation(() => new Promise<LaunchResult>((r) => (answer = r)));
    const under = vi.fn();
    const onClose = vi.fn();
    await mount({ newSpace: true, under, onClose });
    await act(async () => goButton().click());
    await settle();
    await act(async () => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    expect(under).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
    await act(async () => answer({ ok: false }));
    await settle();
    await act(async () => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    expect(onClose).toHaveBeenCalled();
    expect(under).not.toHaveBeenCalled();
  });

  // The reverse stack: a repository dialog opened over the new-space dialog (the clone toast does
  // it). Its create in flight must keep Escape, or the dialog under it closes and drops the
  // handoff text the member typed there.
  it("keeps Escape on a repository dialog stacked over it while its create is out", async () => {
    let answer!: (r: LaunchResult) => void;
    const bottomClose = vi.fn();
    const topClose = vi.fn();
    const bottom = vi.fn<Launch>(async () => ({ ok: true }));
    const top = vi.fn<Launch>(() => new Promise<LaunchResult>((r) => (answer = r)));
    await act(async () => {
      root!.render(
        <ToastProvider>
          <ConfirmProvider>
            <LaunchModal newSpace repo="" kinds={["claude"]} access={access} initialPrompt="carry on" onClose={bottomClose} onLaunch={bottom} />
            <LaunchModal repo="private" holdKeys kinds={["claude"]} access={access} onClose={topClose} onLaunch={top} />
          </ConfirmProvider>
        </ToastProvider>,
      );
    });
    await settle();
    const goButtons = document.querySelectorAll<HTMLButtonElement>("button.launch-go");
    await act(async () => goButtons[goButtons.length - 1].click());
    await settle();
    await act(async () => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    expect(bottomClose).not.toHaveBeenCalled();
    expect(topClose).not.toHaveBeenCalled();
    await act(async () => answer({ ok: false }));
    await settle();
    await act(async () => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    expect(topClose).toHaveBeenCalled();
    expect(bottomClose).not.toHaveBeenCalled();
  });
});
