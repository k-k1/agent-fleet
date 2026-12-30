// The Start hub's space section and its one draft, through the whole stack (StartHost ->
// StartModal -> the space form -> useStartWork) against a mocked client: a space launch sends
// `space` with the draft, a memo that seeded the draft is finished by it, and a repository picked
// in the hub takes the draft into its start-work dialog.
import "fake-indexeddb/auto";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useTenantStore } from "../../core/store/tenant.ts";
import { t } from "../../lib/i18n/index.ts";

vi.mock("../sessions/open.ts", () => ({ openSessionChat: vi.fn(), openSessionTerminal: vi.fn() }));
let launchKinds = ["claude"];
vi.mock("./useRepoRail.ts", () => ({
  useRepoRailContext: () => ({ access: { kinds: { get: (k: string) => ({ kind: k }), has: () => true }, noRoute: false, allOff: false, refresh: () => {} }, launchKinds, connsSettling: false, claudeExpired: false }),
}));
const markHandoffLaunched = vi.fn();
vi.mock("../mirror/HandoffProposal.tsx", () => ({ markHandoffLaunched: (...a: unknown[]) => markHandoffLaunched(...a) }));

const ws = vi.hoisted(() => ({ tenant: "" }));
const apiGet = vi.fn(async (_path: string): Promise<unknown> => []);
const apiPost = vi.fn(async (..._a: unknown[]): Promise<unknown> => ({}));
const pasteImage = vi.fn(async (..._a: unknown[]) => ({ status: 201, path: "/home/dev/.cache/pasted/space-1/shot.png" }));
const stashLaunchDraft = vi.fn(async (..._a: unknown[]) => ({ ok: true }));
const fetchMemoAttachments = vi.fn(async (_a: unknown[]): Promise<File[]> => []);
vi.mock("../../core/api/client.ts", () => ({
  getTenant: () => ws.tenant,
  getUser: () => "",
  api: (path: string) => apiGet(path),
  apiJSON: (...a: unknown[]) => apiPost(...a),
  pasteImage: (...a: unknown[]) => pasteImage(...a),
  repoPromptTemplates: vi.fn(async () => ({ groups: [] })),
  repoSkills: vi.fn(async () => ({ skills: [] })),
  isTransientErr: () => false,
  errText: (e: { message?: string }) => e?.message || "",
  errDetail: (e: { message?: string }) => e?.message || "",
}));
// The repository's memo stash is not what these tests are about.
vi.mock("../memo/launchStash.ts", () => ({
  stashStoredDraft: async () => ({ ok: true }),
  toastDraftStash: () => {},
  fetchMemoAttachments: (a: unknown[]) => fetchMemoAttachments(a),
  stashLaunchDraft: (...a: unknown[]) => stashLaunchDraft(...a),
}));

const ssmLogin = vi.fn();
vi.mock("../sessions/SsmLoginModal.tsx", () => ({
  SsmLoginModal: ({ name }: { name: string }) => {
    ssmLogin(name);
    return null;
  },
}));

const initRepo = vi.fn();
vi.mock("./clone.ts", () => ({ cloneRepo: vi.fn(), svnCheckout: vi.fn(), initRepo: (...a: unknown[]) => initRepo(...a) }));

const { StartHost } = await import("./StartHost.tsx");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useLaunchSeed, useLaunchTarget, useReposStore, useSpaceHandoff } = await import("./store.ts");
const { useUIStateStore } = await import("../../core/store/uiState.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { writeFoldValue } = await import("../../lib/foldStore.ts");
const { useSpacesStore } = await import("../spaces/store.ts");

let root: Root | null = null;
let host: HTMLDivElement;

const settle = async () => {
  for (let i = 0; i < 5; i++) await act(async () => await new Promise((r) => setTimeout(r, 0)));
};
const click = async (el: Element) => {
  await act(async () => {
    el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  });
  await settle();
};
const hubBox = () => document.querySelector<HTMLTextAreaElement>("#start-draft-text")!;
const lastBox = () => [...document.querySelectorAll<HTMLTextAreaElement>("textarea")].pop()!;
const createCalls = () => apiPost.mock.calls.filter((c) => c[0] === "api/sessions");
const spaceGo = () => document.querySelector<HTMLButtonElement>(".start-space-actions button")!;

async function typeInto(box: HTMLTextAreaElement, text: string): Promise<void> {
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, text);
    box.dispatchEvent(new Event("input", { bubbles: true }));
  });
}
const head = (label: string) => [...document.querySelectorAll<HTMLButtonElement>(".start-sec-head")].find((b) => b.textContent?.includes(label))!;
const chips = () => document.querySelectorAll(".ma-chip").length;
async function attachToHub(file: File): Promise<void> {
  const input = document.querySelector<HTMLInputElement>(".start-draft input[type=file]")!;
  Object.defineProperty(input, "files", { value: [file], configurable: true });
  await act(async () => {
    input.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await settle();
}
async function openHub(section: "space" | "repo" | "other" = "space"): Promise<void> {
  writeFoldValue("af-start-section", section);
  await act(async () => useSessionsStore.getState().openStart());
  await settle();
}

beforeEach(async () => {
  ws.tenant = "";
  localStorage.clear();
  useTenantStore.setState({ tenant: "", resolved: true, whoami: { email: "member@example.com" } });
  pasteImage.mockClear();
  stashLaunchDraft.mockClear();
  fetchMemoAttachments.mockReset();
  fetchMemoAttachments.mockImplementation(async () => []);
  launchKinds = ["claude"];
  useUIStateStore.setState({ state: {} as never });
  useReposStore.setState({ repos: [{ name: "app", path: "/home/dev/repos/app", branch: "main" }] as never, loadState: "ok" });
  useSpacesStore.getState().clear();
  useSessionsStore.setState({ sessions: [] });
  apiGet.mockReset();
  apiGet.mockImplementation(async (path: string) => (path === "api/spaces" ? { spaces: [] } : []));
  apiPost.mockReset();
  apiPost.mockImplementation(async (...a: unknown[]) => (a[0] === "api/sessions" ? { name: "space-1" } : {}));
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <ToastProvider>
        <StartHost />
      </ToastProvider>,
    );
  });
});

afterEach(async () => {
  await act(async () => root?.unmount());
  host.remove();
  useLaunchSeed.getState().clear();
  useLaunchTarget.getState().clear();
  useSpaceHandoff.getState().clear();
});

describe("Start hub — start in a space", () => {
  it("creates a new space with the draft as the first prompt, and nothing that names a directory", async () => {
    await openHub();
    await typeInto(hubBox(), "調べものをして");
    await click(spaceGo());
    expect(createCalls()).toHaveLength(1);
    const body = createCalls()[0][2] as Record<string, unknown>;
    expect(body).toMatchObject({ dir: "", kind: "claude", space: { name: "" }, initial_prompt: "調べものをして" });
    for (const k of ["worktree", "branch", "new_branch", "subdir"]) expect(body).not.toHaveProperty(k);
    expect(document.querySelector(".ui-modal-body")).toBeNull(); // launched: the hub is gone
  });

  it("launches managed where the harness has a managed driver, whatever the driver default says", async () => {
    launchKinds = ["codex"];
    const launch = { agent: "", model: "", driver: "terminal", permission_mode: "", budget_usd: null };
    const ops = { grafana_url: "", aws_sso_start_url: "", aws_account_id: "", aws_role_name: "" };
    useUIStateStore.setState({ state: { effective: { launch, repos: [], ops } } as never });
    await openHub();
    await click(spaceGo());
    expect((createCalls()[0][2] as Record<string, unknown>).driver).toBe("managed");
  });

  it("opens with the memo being sent, and finishes the memo once a space session has it", async () => {
    const launched = vi.fn();
    useLaunchSeed.getState().set("メモの本文");
    useLaunchSeed.getState().setMemoId("m1");
    useLaunchSeed.getState().setInboxMemo("im1");
    useLaunchSeed.getState().setOnLaunched(launched);
    await openHub();
    expect(hubBox().value).toBe("メモの本文");
    await click(spaceGo());
    expect((createCalls()[0][2] as Record<string, unknown>).initial_prompt).toBe("メモの本文");
    expect(launched).toHaveBeenCalledWith("space-1");
    expect((createCalls()[0][2] as Record<string, unknown>).inbox_memo_id).toBe("im1"); // it did get the memo
  });

  it("opens on a new space from the Spaces section's ＋, and leaves the remembered section alone", async () => {
    writeFoldValue("af-start-section", "repo");
    await act(async () => useSessionsStore.getState().openStartAt("space"));
    await settle();
    expect(head(t("start.sec_space")).getAttribute("aria-expanded")).toBe("true");
    const place = document.querySelector<HTMLButtonElement>(".start-place-chip--btn")!; // a button: not locked
    expect(place.textContent).toContain(t("start.place_new_space"));
    // Another section can still be opened from there.
    expect(head(t("start.sec_repo")).disabled).toBe(false);
    await typeInto(hubBox(), "draft a memo");
    await click(spaceGo());
    expect(createCalls()[0][2]).toMatchObject({ space: { name: "" }, initial_prompt: "draft a memo" });
    // The next ordinary opening is on the section the member used last.
    await act(async () => useSessionsStore.getState().openStart());
    await settle();
    expect(head(t("start.sec_repo")).getAttribute("aria-expanded")).toBe("true");
    expect(head(t("start.sec_space")).getAttribute("aria-expanded")).toBe("false");
  });

  describe("an opening that arrives while the hub is already open", () => {
    const openAt = async (stage: "ssm" | "space" | null) => {
      await act(async () => (stage ? useSessionsStore.getState().openStartAt(stage) : useSessionsStore.getState().openStart()));
      await settle();
    };
    const openSec = () => document.querySelector(".start-sec--open .start-sec-label")?.textContent ?? null;
    beforeEach(() => writeFoldValue("af-start-section", "repo"));

    it.each([
      ["space, then ordinary", "space", null, "start.sec_repo"],
      ["ordinary, then space", null, "space", "start.sec_space"],
      ["SSM, then space", "ssm", "space", "start.sec_space"],
      ["SSM, then ordinary", "ssm", null, "start.sec_repo"],
    ] as const)("follows the newer one: %s", async (_name, first, second, label) => {
      await openAt(first);
      expect(document.querySelector(".ui-modal-body")).not.toBeNull();
      await openAt(second);
      expect(openSec()).toBe(t(label));
    });

    it("is asked for the space section again after another section was picked", async () => {
      await openAt("space");
      await click(head(t("start.sec_other")));
      expect(openSec()).toBe(t("start.sec_other"));
      await openAt("space");
      expect(openSec()).toBe(t("start.sec_space"));
    });

    it.each([["ordinary", null], ["space", "space"]] as const)("is on a new space again after an existing one was picked in the %s opening", async (_name, first) => {
      apiGet.mockImplementation(async (path: string) => (path === "api/spaces" ? { spaces: [{ folder: "old-aaa", name: "Budget", dir: "/home/dev/spaces/old-aaa" }] } : []));
      writeFoldValue("af-start-section", "space");
      const place = () => document.querySelector<HTMLButtonElement>(".start-place-chip--btn")!;
      await openAt(first);
      await click(place());
      await click([...document.querySelectorAll(".start-place-opt")].find((b) => b.textContent?.includes("Budget"))!);
      expect(place().textContent).toContain("Budget");
      await openAt("space");
      expect(place().textContent).toContain(t("start.place_new_space"));
      await click(spaceGo());
      expect(createCalls()[0][2]).toMatchObject({ space: { name: "" } });
    });

    it("still reaches the login of an SSM session whose create was out", async () => {
      let answer: (v: unknown) => void = () => {};
      apiGet.mockImplementation(async (path: string) =>
        path === "api/ssm/hosts" ? [{ id: "h1", alias: "web", instanceId: "i-1", profileId: "p1" }]
          : path === "api/ssm/profiles" ? [{ id: "p1", label: "prod" }]
            : path === "api/spaces" ? { spaces: [] } : []);
      apiPost.mockImplementation((...a: unknown[]) => (a[0] === "api/sessions" ? new Promise((r) => (answer = r)) : Promise.resolve({})));
      await openAt("ssm");
      await click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("web"))!);
      expect(createCalls()).toHaveLength(1);
      await openAt("space");
      await act(async () => answer({ name: "ssm-1" }));
      await settle();
      // The login has taken the hub's place.
      expect(ssmLogin).toHaveBeenCalledWith("ssm-1");
    });

    it("goes back to the remembered section when the tenant switches under it", async () => {
      await openAt("space");
      expect(openSec()).toBe(t("start.sec_space"));
      await act(async () => useTenantStore.setState({ tenant: "other-tenant" }));
      await settle();
      expect(openSec()).toBe(t("start.sec_repo"));
    });
  });

  it("starts the draft over at each opening of the hub", async () => {
    await openHub();
    await typeInto(hubBox(), "古い下書き");
    await openHub();
    expect(hubBox().value).toBe("");
  });
});

describe("Start hub — seeded by a session that runs in a space", () => {
  const space = (folder: string, name: string) => ({ folder, name, dir: "/home/dev/spaces/" + folder });
  const chip = () => document.querySelector<HTMLButtonElement>(".start-place-chip--btn")!;
  const seedFromSpaceSession = () => {
    useLaunchSeed.getState().set("引き継ぎの本文", "続き その2", "src", "p-1");
    useLaunchSeed.getState().setSpace("old-aaa");
  };
  beforeEach(() => {
    markHandoffLaunched.mockClear();
    apiGet.mockImplementation(async (path: string) => (path === "api/spaces" ? { spaces: [space("old-aaa", "Budget"), space("new-bbb", "Other")] } : []));
  });

  it("opens the space section on that space with the handoff text, whatever section was open last", async () => {
    seedFromSpaceSession();
    await openHub("repo");
    expect(head(t("start.sec_space")).getAttribute("aria-expanded")).toBe("true");
    expect(chip().textContent).toContain("Budget");
    expect(hubBox().value).toBe("引き継ぎの本文");
  });

  it("preselects the requested kind when handing a quick launch to the space form", async () => {
    launchKinds = ["claude", "codex"];
    useLaunchSeed.getState().setSpace("old-aaa", "codex");
    await openHub("repo");
    expect(chip().textContent).toContain("Budget");
    expect(chip().disabled).toBe(true);
    await click(spaceGo());
    expect(createCalls()[0]?.[2]).toMatchObject({ kind: "codex", space: { folder: "old-aaa" } });
  });

  it("starts the successor in that space by its folder, keeps the handoff lineage and badges the proposal", async () => {
    seedFromSpaceSession();
    await openHub();
    await click(spaceGo());
    expect(createCalls()).toHaveLength(1);
    const body = createCalls()[0][2] as Record<string, unknown>;
    expect(body).toMatchObject({ dir: "", space: { folder: "old-aaa" }, initial_prompt: "引き継ぎの本文", title: "続き その2", origin_session: "src", origin_proposal: "p-1" });
    for (const k of ["worktree", "branch", "new_branch", "subdir"]) expect(body).not.toHaveProperty(k);
    expect(markHandoffLaunched).toHaveBeenCalledWith("src", "p-1");
  });

  it("does not badge the proposal when the launch failed", async () => {
    seedFromSpaceSession();
    apiPost.mockImplementation(async (...a: unknown[]) => (a[0] === "api/sessions" ? { error: { code: "runtime_failed", message: "boom" } } : {}));
    await openHub();
    await click(spaceGo());
    expect(markHandoffLaunched).not.toHaveBeenCalled();
  });

  it("closes the repository and Other sections to a continuation, so its text and callbacks stay with the space", async () => {
    seedFromSpaceSession();
    await openHub("repo");
    for (const label of [t("start.sec_repo"), t("start.sec_other")]) expect(head(label).disabled).toBe(true);
    expect(head(t("start.sec_space")).getAttribute("aria-expanded")).toBe("true");
  });

  it("does not carry the space, or the closed sections, into the next opening", async () => {
    seedFromSpaceSession();
    await openHub("repo");
    const close = document.querySelector<HTMLButtonElement>(`button[aria-label="${t("ui.close")}"]`)!;
    await click(close);
    expect(useLaunchSeed.getState().space).toBe("");
    await openHub();
    expect(chip().textContent).toContain(t("start.place_new_space"));
    expect(head(t("start.sec_repo")).disabled).toBe(false);
  });

  it("starts the open hub over on the seeded space: a hub opened meanwhile is not left on its old place", async () => {
    await openHub("repo"); // an ordinary hub, the repository section open
    expect(head(t("start.sec_repo")).getAttribute("aria-expanded")).toBe("true");
    await act(async () => {
      seedFromSpaceSession();
      useSessionsStore.getState().openStart();
    });
    await settle();
    expect(head(t("start.sec_space")).getAttribute("aria-expanded")).toBe("true");
    expect(chip().textContent).toContain("Budget");
    expect(hubBox().value).toBe("引き継ぎの本文");
    await click(spaceGo());
    expect(createCalls()[0][2]).toMatchObject({ space: { folder: "old-aaa" }, initial_prompt: "引き継ぎの本文", origin_proposal: "p-1" });
  });

  it("mounts the hub's form once when a continuation is opened over a visible hub", async () => {
    await openHub("repo"); // an ordinary hub, already showing
    const profileReads = () => apiGet.mock.calls.filter((c) => c[0] === "api/ssm/profiles").length;
    const before = profileReads();
    await act(async () => {
      seedFromSpaceSession();
      useSessionsStore.getState().openStart();
    });
    await settle();
    expect(chip().textContent).toContain("Budget");
    expect(profileReads() - before).toBe(1); // the form was remounted for the new opening, not twice
  });

  it("drops a space continuation's place when the tenant switches under an open hub", async () => {
    seedFromSpaceSession();
    await openHub();
    expect(chip().disabled).toBe(true);
    await act(async () => {
      // What the inbox does on a tenant switch: the seed goes, and no start request is made.
      useTenantStore.setState({ tenant: "other-tenant" });
      useLaunchSeed.getState().clear();
    });
    await settle();
    expect(head(t("start.sec_repo")).disabled).toBe(false);
    expect(chip().textContent).toContain(t("start.place_new_space"));
  });

  it("does not bring a continuation's place back when the tenant switches away and back", async () => {
    seedFromSpaceSession();
    await openHub();
    expect(chip().disabled).toBe(true);
    await act(async () => {
      useTenantStore.setState({ tenant: "other-tenant" });
      useLaunchSeed.getState().clear();
    });
    await settle();
    await act(async () => useTenantStore.setState({ tenant: "" }));
    await settle();
    expect(head(t("start.sec_repo")).disabled).toBe(false);
    expect(chip().textContent).toContain(t("start.place_new_space"));
  });

  it("keeps the place of the continuation: another space or a new one cannot be picked, even once that space is gone", async () => {
    seedFromSpaceSession();
    await openHub();
    expect(chip().disabled).toBe(true);
    await act(async () => useSpacesStore.setState({ spaces: [] })); // the space was removed
    await settle();
    // Not rescued into another place: the text, lineage and callbacks belong to this one.
    expect(chip().disabled).toBe(true);
    expect(document.body.textContent).toContain(t("start.space_gone_locked"));
    expect(spaceGo().disabled).toBe(true);
    await click(spaceGo());
    expect(createCalls()).toHaveLength(0);
    expect(markHandoffLaunched).not.toHaveBeenCalled();
  });

  it("asks the busy-space question without offering a new space: the source session itself is running there", async () => {
    useSessionsStore.setState({ sessions: [{ name: "src", kind: "claude", space: "old-aaa", alive: true }] as never });
    seedFromSpaceSession();
    await openHub();
    await click(spaceGo());
    expect(createCalls()).toHaveLength(0);
    const answers = [...document.querySelectorAll<HTMLButtonElement>(".start-space-busy button")];
    expect(answers.map((b) => b.textContent)).toEqual([t("start.space_busy_here")]); // never "start in a new space"
    await click(answers[0]);
    expect(createCalls()).toHaveLength(1);
    expect(createCalls()[0][2]).toMatchObject({ space: { folder: "old-aaa", allow_busy: true }, origin_session: "src", origin_proposal: "p-1" });
    expect(markHandoffLaunched).toHaveBeenCalledWith("src", "p-1");
  });

  it("leaves a newer hub alone when an older launch finishes late, and finishes only its own seed", async () => {
    const finishedA = vi.fn();
    const finishedB = vi.fn();
    useLaunchSeed.getState().set("本文A", "題A", "srcA", "pA");
    useLaunchSeed.getState().setSpace("old-aaa");
    useLaunchSeed.getState().setOnLaunched(finishedA);
    let answerA!: (v: unknown) => void;
    apiPost.mockImplementationOnce((...a: unknown[]) => (a[0] === "api/sessions" ? new Promise((r) => (answerA = r)) : Promise.resolve({})));
    await openHub();
    await click(spaceGo()); // A is in flight
    await act(async () => {
      useLaunchSeed.getState().set("本文B", "題B", "srcB", "pB");
      useLaunchSeed.getState().setSpace("new-bbb");
      useLaunchSeed.getState().setOnLaunched(finishedB);
      useSessionsStore.getState().openStart(); // B's hub opens over A's
    });
    await settle();
    expect(hubBox().value).toBe("本文B");
    await act(async () => answerA({ name: "space-A" }));
    await settle();
    expect(finishedA).toHaveBeenCalledWith("space-A");
    expect(markHandoffLaunched).toHaveBeenCalledWith("srcA", "pA");
    expect(markHandoffLaunched).not.toHaveBeenCalledWith("srcB", "pB");
    expect(finishedB).not.toHaveBeenCalled();
    expect(hubBox()).not.toBeNull(); // B's hub is still there
    expect(hubBox().value).toBe("本文B");
    expect(useLaunchSeed.getState()).toMatchObject({ handoffSession: "srcB", space: "new-bbb" });
  });

  it("keeps the text and files typed in a newer hub when an older launch finishes late", async () => {
    useLaunchSeed.getState().set("本文A", "題A", "srcA", "pA");
    useLaunchSeed.getState().setSpace("old-aaa");
    let answerA!: (v: unknown) => void;
    apiPost.mockImplementationOnce((...a: unknown[]) => (a[0] === "api/sessions" ? new Promise((r) => (answerA = r)) : Promise.resolve({})));
    await openHub();
    await click(spaceGo()); // A is in flight
    await act(async () => {
      useLaunchSeed.getState().set("本文B", "題B", "srcB", "pB");
      useLaunchSeed.getState().setSpace("new-bbb");
      useSessionsStore.getState().openStart(); // B's hub opens over A's
    });
    await settle();
    await typeInto(hubBox(), "本文B、追記");
    await attachToHub(new File(["BYTES"], "shot.png", { type: "image/png" }));
    expect(chips()).toBe(1);
    await act(async () => answerA({ name: "space-A" }));
    await settle();
    expect(hubBox().value).toBe("本文B、追記");
    expect(chips()).toBe(1);
  });

  it("still closes and empties a hub whose start request was swallowed by a space handoff's own dialog", async () => {
    let answerA!: (v: unknown) => void;
    apiPost.mockImplementationOnce((...a: unknown[]) => (a[0] === "api/sessions" ? new Promise((r) => (answerA = r)) : Promise.resolve({})));
    await openHub();
    await typeInto(hubBox(), "本文A");
    await click(spaceGo()); // A is in flight
    await act(async () => {
      useSpaceHandoff.getState().open("offer-1", "別の引き継ぎ", "題");
      useSessionsStore.getState().openStart(); // the hub does not reopen over the handoff's dialog
    });
    await settle();
    await act(async () => answerA({ name: "space-A" }));
    await settle();
    expect(document.querySelector("#start-draft-text")).toBeNull();
  });

  describe("a repository dialog opened without the hub after a start request a handoff dialog swallowed", () => {
    const openSwallowed = async () => {
      useLaunchSeed.getState().set("本文X", "題X", "", "");
      await act(async () => {
        useSpaceHandoff.getState().open("offer-1", "別の引き継ぎ", "題");
        useSessionsStore.getState().openStart(); // the hub does not open over the handoff's dialog
      });
      await settle();
      await act(async () => useSpaceHandoff.getState().clear());
      await act(async () => useLaunchTarget.getState().open({ name: "app", path: "/home/dev/repos/app", branch: "main" } as never));
      await settle();
    };
    it("closes with its close button, dropping the target and the seed", async () => {
      await openSwallowed();
      expect(useLaunchTarget.getState().target).not.toBeNull();
      const closes = document.querySelectorAll<HTMLButtonElement>(`button[aria-label="${t("ui.close")}"]`);
      await click(closes[closes.length - 1]);
      expect(useLaunchTarget.getState().target).toBeNull();
      expect(useLaunchSeed.getState().prompt).toBe("");
    });
    it("drops the target and the seed once its launch succeeds", async () => {
      await openSwallowed();
      await act(async () => {
        lastBox().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
      });
      await settle();
      expect(createCalls()).toHaveLength(1);
      expect(useLaunchTarget.getState().target).toBeNull();
      expect(useLaunchSeed.getState().prompt).toBe("");
    });
  });

  describe("a repository dialog replaced by another one while its launch is out", () => {
    const repoA = { name: "app", path: "/home/dev/repos/app", branch: "main" } as never;
    const repoB = { name: "other", path: "/home/dev/repos/other", branch: "main" } as never;
    const startA = async (answer: (resolve: (v: unknown) => void) => void) => {
      useLaunchSeed.getState().set("本文A", "題A", "", "");
      await act(async () => useLaunchTarget.getState().open(repoA));
      await settle();
      apiPost.mockImplementationOnce((...a: unknown[]) => (a[0] === "api/sessions" ? new Promise((r) => answer(r)) : Promise.resolve({})));
      await act(async () => {
        lastBox().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
      });
      await settle();
      expect(createCalls()).toHaveLength(1); // A is in flight
    };
    const openB = async () => {
      await act(async () => {
        useLaunchSeed.getState().set("本文B", "題B", "", "");
        useLaunchTarget.getState().open(repoB);
      });
      await settle();
    };

    it("keeps the newer dialog (its target and seed) when the older launch succeeds late", async () => {
      let answerA!: (v: unknown) => void;
      await startA((r) => (answerA = r));
      await openB();
      await act(async () => answerA({ name: "space-A" }));
      await settle();
      expect(useLaunchTarget.getState().target).toMatchObject({ name: "other" });
      expect(useLaunchSeed.getState().prompt).toBe("本文B");
    });

    it("keeps the replacing dialog locked while the older launch fails late", async () => {
      let answerA!: (v: unknown) => void;
      let answerB!: (v: unknown) => void;
      await startA((r) => (answerA = r));
      await openB();
      apiPost.mockImplementationOnce((...a: unknown[]) => (a[0] === "api/sessions" ? new Promise((r) => (answerB = r)) : Promise.resolve({})));
      await act(async () => {
        lastBox().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
      });
      await settle();
      expect(createCalls()).toHaveLength(2); // B is in flight too
      await act(async () => answerA({ error: { code: "runtime_failed", message: "boom" } }));
      await settle();
      await act(async () => {
        lastBox().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
      });
      await settle();
      expect(createCalls()).toHaveLength(2); // still locked: no second send of B
      await act(async () => answerB({ name: "space-B" }));
      await settle();
    });

    it("keeps the hub under a dialog opened from it when the older launch succeeds late", async () => {
      let answerA!: (v: unknown) => void;
      await openHub("repo");
      await typeInto(hubBox(), "本文A");
      await click([...document.querySelectorAll<HTMLButtonElement>(".start-row")].find((b) => b.textContent?.includes("app"))!);
      apiPost.mockImplementationOnce((...a: unknown[]) => (a[0] === "api/sessions" ? new Promise((r) => (answerA = r)) : Promise.resolve({})));
      await act(async () => {
        lastBox().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
      });
      await settle();
      expect(createCalls()).toHaveLength(1); // A is in flight
      await act(async () => useLaunchTarget.getState().open(repoB));
      await settle();
      await act(async () => answerA({ name: "space-A" }));
      await settle();
      expect(useLaunchTarget.getState().target).toMatchObject({ name: "other" });
      expect(hubBox()).not.toBeNull(); // the hub was not closed by the replaced dialog's launch
    });

    it("keeps the stored draft of the same repository's newer dialog when the older launch succeeds late", async () => {
      let answerA!: (v: unknown) => void;
      await startA((r) => (answerA = r));
      expect(localStorage.getItem("af.launch-prompt.app")).toBe("本文A");
      await act(async () => {
        useLaunchSeed.getState().set("本文B", "題B", "", "");
        useLaunchTarget.getState().open(repoA);
      });
      await settle();
      await typeInto(lastBox(), "本文B、追記");
      await act(async () => answerA({ name: "space-A" }));
      await settle();
      expect(lastBox().value).toBe("本文B、追記");
      expect(localStorage.getItem("af.launch-prompt.app")).toBe("本文B、追記");
    });

    it("still empties the stored draft when the dialog that replaced the launch edits the hub's draft instead", async () => {
      let answerA!: (v: unknown) => void;
      await startA((r) => (answerA = r));
      expect(localStorage.getItem("af.launch-prompt.app")).toBe("本文A");
      await openHub("repo"); // the hub replaces A's dialog, which is still out
      await typeInto(hubBox(), "本文H");
      await click([...document.querySelectorAll<HTMLButtonElement>(".start-row")].find((b) => b.textContent?.includes("app"))!);
      expect(lastBox().value).toBe("本文H"); // B shows the hub's draft, not the stored one
      await act(async () => answerA({ name: "space-A" }));
      await settle();
      expect(localStorage.getItem("af.launch-prompt.app")).toBeNull();
      expect(lastBox().value).toBe("本文H");
    });

    it("still empties the stored draft of a repository no newer dialog took", async () => {
      let answerA!: (v: unknown) => void;
      await startA((r) => (answerA = r));
      expect(localStorage.getItem("af.launch-prompt.app")).toBe("本文A");
      await openB();
      await act(async () => answerA({ name: "space-A" }));
      await settle();
      expect(localStorage.getItem("af.launch-prompt.app")).toBeNull();
      expect(localStorage.getItem("af.launch-prompt.other")).toBe("本文B");
    });

    it("keeps the hub's draft of a newer dialog opened over the older one when it succeeds late", async () => {
      let answerA!: (v: unknown) => void;
      await openHub("repo");
      await typeInto(hubBox(), "本文A");
      await click([...document.querySelectorAll<HTMLButtonElement>(".start-row")].find((b) => b.textContent?.includes("app"))!);
      apiPost.mockImplementationOnce((...a: unknown[]) => (a[0] === "api/sessions" ? new Promise((r) => (answerA = r)) : Promise.resolve({})));
      await act(async () => {
        lastBox().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
      });
      await settle();
      expect(createCalls()).toHaveLength(1); // A is in flight
      await act(async () => useLaunchTarget.getState().open(repoB)); // B takes the same hub draft
      await settle();
      await typeInto(lastBox(), "本文B");
      await act(async () => answerA({ name: "space-A" }));
      await settle();
      expect(lastBox().value).toBe("本文B");
      expect(hubBox().value).toBe("本文B");
    });

    it.each([
      ["another repository", repoB],
      ["the same repository", repoA],
    ] as const)("leaves %s's replacing dialog usable (not locked by the older launch) and able to send", async (_n, next) => {
      let answerA!: (v: unknown) => void;
      await startA((r) => (answerA = r));
      await act(async () => {
        useLaunchSeed.getState().set("本文B", "題B", "", "");
        useLaunchTarget.getState().open(next);
      });
      await settle();
      expect(lastBox().value).toBe("本文B"); // a form of its own, not the older one carried over
      await act(async () => answerA({ name: "space-A" }));
      await settle();
      expect(document.querySelector(".ui-modal-lock[inert]")).toBeNull();
      await act(async () => {
        lastBox().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
      });
      await settle();
      expect(createCalls()).toHaveLength(2);
      expect(useLaunchTarget.getState().target).toBeNull(); // B's own success closes it
    });
  });

  it("finishes what seeded the launch (a plan review's record and the carried card) only once the space session exists", async () => {
    const onLaunched = vi.fn();
    seedFromSpaceSession();
    useLaunchSeed.getState().setOnLaunched(onLaunched);
    apiPost.mockImplementationOnce(async (...a: unknown[]) => (a[0] === "api/sessions" ? { error: { code: "runtime_failed", message: "boom" } } : {}));
    await openHub();
    await click(spaceGo()); // refused by the Agent
    expect(onLaunched).not.toHaveBeenCalled();
    await click(spaceGo()); // second press succeeds
    expect(onLaunched).toHaveBeenCalledTimes(1);
    expect(onLaunched).toHaveBeenCalledWith("space-1");
  });

  it("drops the completion callback when the hub is closed without launching", async () => {
    const onLaunched = vi.fn();
    seedFromSpaceSession();
    useLaunchSeed.getState().setOnLaunched(onLaunched);
    await openHub();
    const close = document.querySelector<HTMLButtonElement>(`button[aria-label="${t("ui.close")}"]`)!;
    await click(close);
    expect(onLaunched).not.toHaveBeenCalled();
    expect(useLaunchSeed.getState().onLaunched).toBeNull();
    expect(markHandoffLaunched).not.toHaveBeenCalled();
  });
});

describe("Start hub — a repository picked with the draft", () => {
  const repoRow = () => [...document.querySelectorAll<HTMLButtonElement>(".start-row")].find((b) => b.textContent?.includes("app"))!;

  it("takes the draft into the start-work dialog, and back to the hub with the edits", async () => {
    localStorage.setItem("af.launch-prompt.app", "保存済みの下書き");
    await openHub("repo");
    await typeInto(hubBox(), "ハブで書いた文");
    await click(repoRow());
    expect(lastBox().value).toBe("ハブで書いた文");
    await typeInto(lastBox(), "ハブで書いた文、追記");
    const foots = document.querySelectorAll(".ui-modal-foot");
    const back = [...foots[foots.length - 1].querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(t("launch.back_to_hub")))!;
    await click(back);
    expect(hubBox().value).toBe("ハブで書いた文、追記");
    // The repository's own stored draft was never overwritten.
    expect(localStorage.getItem("af.launch-prompt.app")).toBe("保存済みの下書き");
  });

  it("shows the repository's own stored draft when the hub's is empty", async () => {
    localStorage.setItem("af.launch-prompt.app", "保存済みの下書き");
    await openHub("repo");
    await click(repoRow());
    expect(lastBox().value).toBe("保存済みの下書き");
  });
});

describe("Start hub — a dialog launch that finishes after a newer hub opened", () => {
  const rowWith = (label: string) => [...document.querySelectorAll<HTMLButtonElement>(".start-row")].find((b) => b.textContent?.includes(label))!;
  const sendKey = async () => {
    await act(async () => {
      lastBox().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
    });
    await settle();
  };
  beforeEach(() => {
    apiGet.mockImplementation(async (path: string) => (path === "api/spaces" ? { spaces: [{ folder: "new-bbb", name: "B", dir: "/home/dev/spaces/new-bbb" }] } : []));
  });

  it.each([
    ["a repository dialog", "repo", "app"],
    ["the home dialog", "other", t("start.home_title")],
  ] as const)("leaves the newer hub's screen, text and seed alone after %s of the older one answers", async (_n, section, rowLabel) => {
    const finishedB = vi.fn();
    let answerA!: (v: unknown) => void;
    await openHub(section);
    await typeInto(hubBox(), "本文A");
    await click(rowWith(rowLabel));
    apiPost.mockImplementationOnce((...a: unknown[]) => (a[0] === "api/sessions" ? new Promise((r) => (answerA = r)) : Promise.resolve({})));
    await sendKey(); // A is in flight
    await act(async () => {
      useLaunchSeed.getState().set("本文B", "題B", "srcB", "pB");
      useLaunchSeed.getState().setSpace("new-bbb");
      useLaunchSeed.getState().setOnLaunched(finishedB);
      useSessionsStore.getState().openStart(); // B's hub opens over A's dialog
    });
    await settle();
    await typeInto(hubBox(), "本文B、追記");
    await act(async () => answerA({ name: "space-A" }));
    await settle();
    expect(hubBox()).not.toBeNull();
    expect(hubBox().value).toBe("本文B、追記");
    expect(finishedB).not.toHaveBeenCalled();
    expect(useLaunchSeed.getState()).toMatchObject({ handoffSession: "srcB", space: "new-bbb" });
  });
});

describe("Start hub — the draft's files and the memo it came from", () => {
  const shot = () => new File(["BYTES"], "shot.png", { type: "image/png" });

  it("keeps attached files across sections and uploads them to the new space's session", async () => {
    await openHub();
    await typeInto(hubBox(), "このスクショを見て");
    const file = shot();
    await attachToHub(file);
    await click(head(t("start.sec_other")));
    expect(chips()).toBe(1);
    await click(head(t("start.sec_space")));
    expect(chips()).toBe(1);
    await click(spaceGo());
    expect(createCalls()).toHaveLength(1);
    expect(pasteImage).toHaveBeenCalledTimes(1);
    expect(pasteImage.mock.calls[0]).toEqual(["space-1", file]);
  });

  it("does not launch an agent that cannot take the attached files, and keeps them", async () => {
    launchKinds = ["cursor"];
    await openHub();
    await attachToHub(shot());
    expect(spaceGo().disabled).toBe(true);
    expect(document.body.textContent).toContain(t("launch.attach_not_taken"));
    await act(async () => {
      hubBox().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
    });
    await settle();
    expect(createCalls()).toHaveLength(0);
    expect(chips()).toBe(1);
  });

  it("takes the files into the repository dialog and back", async () => {
    await openHub("repo");
    await attachToHub(shot());
    await click([...document.querySelectorAll<HTMLButtonElement>(".start-row")].find((b) => b.textContent?.includes("app"))!);
    const modals = document.querySelectorAll(".ui-modal");
    expect(modals[modals.length - 1].querySelectorAll(".ma-chip")).toHaveLength(1);
    const foots = document.querySelectorAll(".ui-modal-foot");
    await click([...foots[foots.length - 1].querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(t("launch.back_to_hub")))!);
    expect(chips()).toBe(1);
  });

  it("saves every file to the memo, even from an agent that cannot take them", async () => {
    launchKinds = ["cursor"];
    await openHub("repo");
    await typeInto(hubBox(), "あとでやる");
    const file = shot();
    await attachToHub(file);
    await click([...document.querySelectorAll<HTMLButtonElement>(".start-row")].find((b) => b.textContent?.includes("app"))!);
    await click(document.querySelector<HTMLButtonElement>(".launch-stash-btn")!);
    expect(stashLaunchDraft).toHaveBeenCalledWith("app", "あとでやる", [file], expect.any(String));
  });

  it("refuses the send key and keeps the files in a home dialog whose agent cannot take them", async () => {
    launchKinds = ["cursor"];
    await openHub("other");
    await attachToHub(shot());
    await click([...document.querySelectorAll<HTMLButtonElement>(".start-row")].find((b) => b.textContent?.includes(t("start.home_title")))!);
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(2);
    await act(async () => {
      lastBox().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
    });
    await settle();
    expect(createCalls()).toHaveLength(0);
    const modals = document.querySelectorAll(".ui-modal");
    expect(modals[modals.length - 1].querySelectorAll(".ma-chip")).toHaveLength(1);
  });

  it("keeps the memo when the launch did not take the hub's draft (Other → Start in a new folder)", async () => {
    const launched = vi.fn();
    initRepo.mockImplementation(async () => {
      useReposStore.setState({ repos: [{ name: "app", path: "/home/dev/repos/app", branch: "main" }, { name: "fresh", path: "/home/dev/repos/fresh", branch: "main", unborn: true }] as never });
      return { ok: true, name: "fresh" };
    });
    useLaunchSeed.getState().set("メモの本文");
    useLaunchSeed.getState().setMemoId("m1");
    useLaunchSeed.getState().setInboxMemo("im1"); // a memo taken in from the inbox
    useLaunchSeed.getState().setOnLaunched(launched);
    await openHub("other");
    await click([...document.querySelectorAll<HTMLButtonElement>(".start-row")].find((b) => b.textContent?.includes(t("start.newdir_title")))!);
    const name = document.querySelector<HTMLInputElement>(".ui-modal-body input")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(name, "fresh");
      name.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const foot = () => document.querySelectorAll(".ui-modal-foot")[document.querySelectorAll(".ui-modal-foot").length - 1];
    await click([...foot().querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(t("start.create_and_continue")))!);
    expect(lastBox().value).not.toBe("メモの本文"); // the dialog shows its own draft, not the memo
    await click(foot().querySelector<HTMLButtonElement>("button.ui-btn-primary")!);
    expect(createCalls()).toHaveLength(1);
    expect(createCalls()[0][2]).not.toHaveProperty("inbox_memo_id"); // no provenance for a memo it never got
    expect(launched).not.toHaveBeenCalled();
  });

  it("keeps a files-only memo whose file could not be fetched when a repository is launched", async () => {
    const launched = vi.fn();
    fetchMemoAttachments.mockImplementation(async () => []);
    useLaunchSeed.getState().set("");
    useLaunchSeed.getState().setAttachments([{ path: "/m/a.png", name: "a.png" }]);
    useLaunchSeed.getState().setMemoId("m1");
    useLaunchSeed.getState().setOnLaunched(launched);
    await openHub("repo");
    await click([...document.querySelectorAll<HTMLButtonElement>(".start-row")].find((b) => b.textContent?.includes("app"))!);
    const foots = document.querySelectorAll(".ui-modal-foot");
    await click(foots[foots.length - 1].querySelector<HTMLButtonElement>("button.ui-btn-primary")!);
    expect(createCalls()).toHaveLength(1);
    expect(launched).not.toHaveBeenCalled();
  });

  it("waits for a memo's files, and keeps the memo when one of them could not be fetched", async () => {
    let release!: (f: File[]) => void;
    fetchMemoAttachments.mockImplementation(() => new Promise<File[]>((r) => (release = r)));
    const launched = vi.fn();
    useLaunchSeed.getState().set("メモの本文");
    useLaunchSeed.getState().setAttachments([
      { path: "/m/a.png", name: "a.png" },
      { path: "/m/b.png", name: "b.png" },
    ]);
    useLaunchSeed.getState().setMemoId("m1");
    useLaunchSeed.getState().setOnLaunched(launched);
    await openHub();
    expect(spaceGo().disabled).toBe(true);
    await act(async () => release([shot()]));
    await settle();
    expect(chips()).toBe(1);
    expect(document.body.textContent).toContain(t("launch.memo_attach_missing", { count: 1 }));
    await click(spaceGo());
    expect(createCalls()).toHaveLength(1);
    expect(launched).not.toHaveBeenCalled();
  });

  it("comes back with the draft when the create got no answer, and says the session may exist", async () => {
    apiPost.mockImplementation(async (...a: unknown[]) => {
      if (a[0] === "api/sessions") throw new TypeError("network");
      return {};
    });
    await openHub();
    await typeInto(hubBox(), "調べものをして");
    await click(spaceGo());
    expect(spaceGo().disabled).toBe(false);
    expect(hubBox().value).toBe("調べものをして");
    expect(document.body.textContent).toContain(t("launch.result_unknown"));
  });

  it("keeps the memo to finish when the repository dialog is closed back to the hub", async () => {
    const launched = vi.fn();
    useLaunchSeed.getState().set("メモの本文");
    useLaunchSeed.getState().setMemoId("m1");
    useLaunchSeed.getState().setOnLaunched(launched);
    await openHub("repo");
    await click([...document.querySelectorAll<HTMLButtonElement>(".start-row")].find((b) => b.textContent?.includes("app"))!);
    const closes = document.querySelectorAll<HTMLButtonElement>(`button[aria-label="${t("ui.close")}"]`);
    await click(closes[closes.length - 1]);
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(1);
    await click(head(t("start.sec_space")));
    await click(spaceGo());
    expect(launched).toHaveBeenCalledWith("space-1");
  });
});

describe("Start hub — an existing space", () => {
  const space = (folder: string, name: string, createdAt: string) => ({ folder, name, dir: "/home/dev/spaces/" + folder, createdAt });
  const withSpaces = (spaces: ReturnType<typeof space>[]) =>
    apiGet.mockImplementation(async (path: string) => (path === "api/spaces" ? { spaces } : []));
  const chip = () => document.querySelector<HTMLButtonElement>(".start-place-chip--btn")!;
  const options = () => [...document.querySelectorAll<HTMLButtonElement>(".start-place-opt")];
  const optionLabels = () => options().map((o) => o.textContent);
  const nameBox = () => document.querySelector<HTMLInputElement>(".start-place input[type=text]");

  it("offers the spaces by last use, and starts a session in the one picked, by folder alone", async () => {
    withSpaces([space("old-aaa", "Budget", "2026-09-01T00:00:00Z"), space("new-bbb", "", "2026-11-20T00:00:00Z")]);
    // Budget's own age is older, but a session started in it yesterday.
    useSessionsStore.setState({ sessions: [{ name: "s1", kind: "claude", space: "old-aaa", createdAt: "2026-11-23T10:00:00Z" }] as never });
    await openHub();
    expect(nameBox()).not.toBeNull(); // a new space is named in place
    await click(chip());
    expect(optionLabels()).toEqual([t("start.place_new_space"), "Budget", "new-bbb"]);
    await click(options()[1]);
    expect(chip().textContent).toContain("Budget");
    expect(nameBox()).toBeNull(); // an existing space is not renamed by a launch
    expect(spaceGo().textContent).toContain(t("start.space_launch_existing"));
    await typeInto(hubBox(), "続きをお願い");
    await click(spaceGo());
    const body = createCalls()[0][2] as Record<string, unknown>;
    expect(body).toMatchObject({ dir: "", space: { folder: "old-aaa" }, initial_prompt: "続きをお願い" });
    expect((body.space as Record<string, unknown>).name).toBeUndefined();
  });

  it("lists five as recent and the rest behind All spaces", async () => {
    const many = Array.from({ length: 8 }, (_, i) => space("sp-" + i, "Space " + i, `2026-11-0${i + 1}T00:00:00Z`));
    withSpaces(many);
    await openHub();
    await click(chip());
    expect(options()).toHaveLength(1 + 5); // New space + five recent
    expect(optionLabels().slice(1)).toEqual(["Space 7", "Space 6", "Space 5", "Space 4", "Space 3"]);
    await click(document.querySelector<HTMLButtonElement>(".start-place-more")!);
    expect(optionLabels().slice(6)).toEqual(["Space 2", "Space 1", "Space 0"]);
    await click(options()[8]); // an older one can be picked too
    expect(chip().textContent).toContain("Space 0");
  });

  it("renames a space from the list, even one with no session and no shell to show a row for it", async () => {
    let list = [space("old-aaa", "Budget", "2026-09-01T00:00:00Z")];
    apiGet.mockImplementation(async (path: string) => (path === "api/spaces" ? { spaces: list } : []));
    apiPost.mockImplementation(async (...a: unknown[]) => {
      if (a[0] === "api/spaces/old-aaa" && a[1] === "PATCH") {
        list = [{ ...list[0], name: (a[2] as { name: string }).name }];
        return { space: list[0] };
      }
      return {};
    });
    await openHub();
    await click(chip());
    const pencil = document.querySelector<HTMLButtonElement>(".start-place-rename")!;
    expect(pencil.getAttribute("aria-label")).toBe(t("pj.space_rename_aria", { name: "Budget" }));
    // Only a real space has one: the "New space" entry is not renamed.
    expect(document.querySelectorAll(".start-place-rename")).toHaveLength(1);
    await click(pencil);
    const input = [...document.querySelectorAll<HTMLInputElement>(".ui-modal input[type=text]")].pop()!;
    expect(input.value).toBe("Budget");
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "Budget 2027");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      input.form!.requestSubmit();
    });
    await settle();
    expect(apiPost).toHaveBeenCalledWith("api/spaces/old-aaa", "PATCH", { name: "Budget 2027" });
    // Picking the pencil did not pick the space; the list shows the new name.
    expect(chip().textContent).not.toContain("Budget");
    expect(optionLabels()).toEqual([t("start.place_new_space"), "Budget 2027"]);
  });

  const renameInput = () => [...document.querySelectorAll<HTMLInputElement>(".ui-modal input[type=text]")].pop()!;
  const typeName = async (v: string) => {
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(renameInput(), v);
      renameInput().dispatchEvent(new Event("input", { bubbles: true }));
    });
  };
  const esc = () =>
    act(async () => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
  const many = () => Array.from({ length: 8 }, (_, i) => space("sp-" + i, "Space " + i, `2026-11-0${i + 1}T00:00:00Z`));

  it("renames an older space from All spaces by the pencil beside it, without picking it", async () => {
    withSpaces(many());
    apiPost.mockImplementation(async (...a: unknown[]) => (String(a[0]).startsWith("api/spaces/") ? { space: {} } : {}));
    await openHub();
    await click(chip());
    await click(document.querySelector<HTMLButtonElement>(".start-place-more")!);
    // The first row the button revealed takes the focus, and every older row has its pencil.
    expect(document.activeElement).toBe(options()[6]);
    expect(options()[6].textContent).toContain("Space 2");
    const pencils = [...document.querySelectorAll<HTMLButtonElement>(".start-place-rename")];
    expect(pencils).toHaveLength(8);
    await click(pencils[7]); // beside "Space 0", the oldest
    expect(renameInput().value).toBe("Space 0");
    await typeName("Zero");
    await act(async () => {
      renameInput().form!.requestSubmit();
    });
    await settle();
    expect(apiPost).toHaveBeenCalledWith("api/spaces/sp-0", "PATCH", { name: "Zero" });
    expect(chip().textContent).toContain(t("start.place_new_space")); // nothing was picked
  });

  it("holds Escape on the rename dialog while its request is out, then peels dialog, list and hub in turn", async () => {
    withSpaces([space("old-aaa", "Budget", "2026-09-01T00:00:00Z")]);
    let answer: (v: unknown) => void = () => {};
    apiPost.mockImplementation((...a: unknown[]) => (a[0] === "api/spaces/old-aaa" ? new Promise((r) => (answer = r)) : Promise.resolve({})));
    await openHub();
    await click(chip());
    await click(document.querySelector<HTMLButtonElement>(".start-place-rename")!);
    await typeName("Budget 2");
    await act(async () => {
      renameInput().form!.requestSubmit();
    });
    await esc();
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(2); // hub and rename dialog
    expect(document.querySelector(".start-place-list")).not.toBeNull();
    await act(async () => answer({ error: { code: "bad_name", message: "x" } }));
    await settle();
    await esc();
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(1); // the rename dialog first
    expect(document.querySelector(".start-place-list")).not.toBeNull();
    await esc();
    expect(document.querySelector(".start-place-list")).toBeNull();
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(1);
    await esc();
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(0);
  });

  it("does not bring a rename dialog back after a trip to another workspace and back", async () => {
    withSpaces([space("old-aaa", "Budget", "2026-09-01T00:00:00Z")]);
    await openHub();
    await click(chip());
    await click(document.querySelector<HTMLButtonElement>(".start-place-rename")!);
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(2);
    ws.tenant = "other";
    await act(async () => useSpacesStore.getState().clear());
    await settle();
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(1);
    ws.tenant = "";
    await act(async () => useSpacesStore.getState().clear());
    await settle();
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(1); // only when the pencil is pressed again
  });

  const trashOf = (folder: string) => [...document.querySelectorAll<HTMLButtonElement>(".start-place-delete")].find((b) => b.dataset.folder === folder);
  const confirmDelete = () => document.querySelector<HTMLButtonElement>(".ui-modal-foot .ui-btn-danger")!;

  it("deletes a space from the list, even one with no session and no shell to show a row for it", async () => {
    let list = [space("old-aaa", "Budget", "2026-09-01T00:00:00Z"), space("new-bbb", "Plans", "2026-11-20T00:00:00Z")];
    apiGet.mockImplementation(async (path: string) => (path === "api/spaces" ? { spaces: list } : []));
    apiPost.mockImplementation(async (...a: unknown[]) => {
      if (String(a[0]).startsWith("api/spaces/old-aaa") && a[1] === "DELETE") {
        list = list.filter((x) => x.folder !== "old-aaa");
        return {};
      }
      return {};
    });
    await openHub();
    await click(chip());
    // Only a real space has one: the "New space" entry is not deleted.
    expect(document.querySelectorAll(".start-place-delete")).toHaveLength(2);
    const trash = trashOf("old-aaa")!;
    expect(trash.getAttribute("aria-label")).toBe(t("pj.space_delete_aria", { name: "Budget" }));
    await click(trash);
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(2); // hub and delete dialog
    expect(confirmDelete().disabled).toBe(false);
    await click(confirmDelete());
    await settle();
    // The folder alone is sent, with the (empty) list of sessions the member was shown.
    expect(apiPost).toHaveBeenCalledWith("api/spaces/old-aaa?expect=", "DELETE");
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(1);
    // Pressing the trash can did not pick the space, and the list no longer holds it.
    expect(chip().textContent).toContain(t("start.place_new_space"));
    expect(optionLabels()).toEqual([t("start.place_new_space"), "Plans"]);
    expect(document.activeElement).toBe(chip()); // the trash can that opened the dialog is gone
  });

  it("holds Escape on the delete dialog while its request is out, then peels dialog, list and hub in turn", async () => {
    withSpaces([space("old-aaa", "Budget", "2026-09-01T00:00:00Z")]);
    let answer: (v: unknown) => void = () => {};
    apiPost.mockImplementation((...a: unknown[]) => (String(a[0]).startsWith("api/spaces/old-aaa") ? new Promise((r) => (answer = r)) : Promise.resolve({})));
    await openHub();
    await click(chip());
    await click(trashOf("old-aaa")!);
    await click(confirmDelete());
    await esc();
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(2); // hub and delete dialog
    expect(document.querySelector(".start-place-list")).not.toBeNull();
    await act(async () => answer({ error: { code: "space_trash_failed", message: "x" } }));
    await settle();
    await esc();
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(1); // the delete dialog first
    expect(document.querySelector(".start-place-list")).not.toBeNull();
    await esc();
    expect(document.querySelector(".start-place-list")).toBeNull();
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(1);
    await esc();
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(0);
  });

  it("marks the pick gone and launches nothing when the picked space itself is deleted from the list", async () => {
    let list = [space("old-aaa", "Budget", "2026-09-01T00:00:00Z")];
    apiGet.mockImplementation(async (path: string) => (path === "api/spaces" ? { spaces: list } : []));
    apiPost.mockImplementation(async (...a: unknown[]) => {
      if (String(a[0]).startsWith("api/spaces/old-aaa") && a[1] === "DELETE") list = [];
      return {};
    });
    await openHub();
    await click(chip());
    await click(options()[1]); // Budget is the pick
    await typeInto(hubBox(), "続きの作業");
    await click(chip());
    await click(trashOf("old-aaa")!);
    await click(confirmDelete());
    await settle();
    expect(chip().textContent).toContain("old-aaa"); // its name left with the list; the folder stands in
    expect(chip().className).toContain("start-place-chip--gone");
    expect(hubBox().value).toBe("続きの作業");
    expect(spaceGo().disabled).toBe(true);
    await act(async () => {
      hubBox().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
    });
    await settle();
    expect(createCalls()).toHaveLength(0);
  });

  it("keeps the dialog's Delete off while a session in the space is running", async () => {
    const dir = "/home/dev/spaces/old-aaa";
    withSpaces([space("old-aaa", "Budget", "2026-09-01T00:00:00Z")]);
    useSessionsStore.setState({ sessions: [{ name: "s1", kind: "claude", space: "old-aaa", dir, alive: true, createdAt: "2026-11-23T10:00:00Z" }] as never });
    await openHub();
    await click(chip());
    await click(trashOf("old-aaa")!);
    expect(confirmDelete().disabled).toBe(true);
    await click(confirmDelete());
    expect(apiPost.mock.calls.filter((c) => c[1] === "DELETE")).toHaveLength(0);
  });

  it("puts the focus back on the trash can when the delete dialog is cancelled", async () => {
    withSpaces([space("old-aaa", "Budget", "2026-09-01T00:00:00Z")]);
    await openHub();
    await click(chip());
    const trash = trashOf("old-aaa")!;
    await click(trash);
    await esc();
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(1);
    expect(document.activeElement).toBe(trash);
  });

  it("does not bring a delete dialog back after a trip to another workspace and back", async () => {
    withSpaces([space("old-aaa", "Budget", "2026-09-01T00:00:00Z")]);
    await openHub();
    await click(chip());
    await click(trashOf("old-aaa")!);
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(2);
    ws.tenant = "other";
    await act(async () => useSpacesStore.getState().clear());
    await settle();
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(1);
    ws.tenant = "";
    await act(async () => useSpacesStore.getState().clear());
    await settle();
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(1);
  });

  // Space 3 is the 5th recent one; a session started in the oldest space (another tab) moves it
  // out of the recent part of the list while its rename dialog is open.
  const pencilOf = (folder: string) => [...document.querySelectorAll<HTMLButtonElement>(".start-place-rename")].find((b) => b.dataset.folder === folder);
  const moveRanking = async () => {
    await act(async () => useSessionsStore.setState({ sessions: [{ name: "s9", kind: "claude", space: "sp-0", createdAt: "2026-12-01T00:00:00Z" }] as never }));
    await settle();
  };

  it("puts the focus on the place chip when the pencil that opened the dialog has left the list", async () => {
    withSpaces(many());
    await openHub();
    await click(chip());
    const old = pencilOf("sp-3")!;
    await click(old);
    await moveRanking();
    expect(old.isConnected).toBe(false);
    expect(pencilOf("sp-3")).toBeUndefined(); // the older part is not unfolded
    await esc();
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(1);
    expect(document.activeElement).toBe(chip());
  });

  it("puts the focus on the same space's new pencil when the list is unfolded and the space moved within it", async () => {
    withSpaces(many());
    await openHub();
    await click(chip());
    await click(document.querySelector<HTMLButtonElement>(".start-place-more")!);
    const old = pencilOf("sp-3")!;
    await click(old);
    await moveRanking();
    expect(old.isConnected).toBe(false);
    const now = pencilOf("sp-3")!;
    expect(now).toBeDefined();
    expect(now).not.toBe(old);
    await esc();
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(1);
    expect(document.activeElement).toBe(now);
  });

  const spaceAsks = () => apiGet.mock.calls.filter((c) => c[0] === "api/spaces").length;

  it("stops a launch aimed at a space that is gone, keeps the draft, and goes on once another place is picked", async () => {
    withSpaces([space("gone-aaa", "Gone", "2026-11-01T00:00:00Z")]);
    await openHub();
    await click(chip());
    await click(options()[1]);
    await typeInto(hubBox(), "続きの作業");
    await act(async () => useSpacesStore.setState({ spaces: [] }));
    await settle();
    // Not silently a new space: the pick stays, marked, and nothing can launch it.
    expect(chip().textContent).toContain("gone-aaa"); // its name left with the list; the folder stands in
    expect(chip().className).toContain("start-place-chip--gone");
    expect(document.body.textContent).toContain(t("start.space_gone"));
    expect(spaceGo().disabled).toBe(true);
    await act(async () => {
      hubBox().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
    });
    await settle();
    expect(createCalls()).toHaveLength(0);
    expect(hubBox().value).toBe("続きの作業");
    await click(chip());
    await click(options()[0]); // New space, chosen on purpose
    await click(spaceGo());
    expect(createCalls()[0][2]).toMatchObject({ space: { name: "" }, initial_prompt: "続きの作業" });
  });

  it("refuses the same pick right after the Agent says the space is not found, even while the list is still being read", async () => {
    withSpaces([space("gone-aaa", "Gone", "2026-11-01T00:00:00Z")]);
    apiPost.mockImplementation(async (...a: unknown[]) =>
      a[0] === "api/sessions" ? { error: { code: "space_not_found", message: "no such space: gone-aaa" } } : {},
    );
    await openHub();
    await click(chip());
    await click(options()[1]);
    await typeInto(hubBox(), "続き");
    // The re-read that follows the 404 never answers: the refusal cannot wait for it.
    apiGet.mockImplementation(() => new Promise(() => {}));
    await click(spaceGo());
    expect(createCalls()).toHaveLength(1);
    expect(spaceAsks()).toBe(2); // the hub's one ask, then the re-read after the 404
    expect(spaceGo().disabled).toBe(true);
    expect(chip().className).toContain("start-place-chip--gone");
    await click(spaceGo());
    await act(async () => {
      hubBox().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
    });
    await settle();
    expect(createCalls()).toHaveLength(1); // the retry is not sent
    expect(hubBox().value).toBe("続き");
  });

  it("lets a space the Agent refused as unknown be launched once it is picked by hand again", async () => {
    withSpaces([space("gone-aaa", "Gone", "2026-11-01T00:00:00Z")]);
    let known = false;
    apiPost.mockImplementation(async (...a: unknown[]) =>
      a[0] !== "api/sessions" ? {} : known ? { name: "space-1" } : { error: { code: "space_not_found", message: "no such space: gone-aaa" } },
    );
    await openHub();
    await click(chip());
    await click(options()[1]);
    await typeInto(hubBox(), "続き");
    await click(spaceGo());
    expect(createCalls()).toHaveLength(1);
    expect(spaceGo().disabled).toBe(true);
    // The space comes back from the trash: the list holds it again, but the refusal outlives the list.
    known = true;
    withSpaces([space("gone-aaa", "Gone", "2026-11-01T00:00:00Z")]);
    await act(async () => useSpacesStore.setState({ spaces: [space("gone-aaa", "Gone", "2026-11-01T00:00:00Z")] as never }));
    await settle();
    expect(spaceGo().disabled).toBe(true);
    await click(chip());
    await click(options()[1]);
    expect(chip().className).not.toContain("start-place-chip--gone");
    expect(spaceGo().disabled).toBe(false);
    await click(spaceGo());
    expect(createCalls()).toHaveLength(2);
    expect(createCalls()[1][2]).toMatchObject({ space: { folder: "gone-aaa" }, initial_prompt: "続き" });
  });

  it("asks the Agent for the spaces once when the hub opens, and \"Check again\" refills the chip's list", async () => {
    apiGet.mockImplementation(async (path: string) => (path === "api/spaces" ? { error: { code: "http_500", message: "x" } } : []));
    await openHub();
    expect(spaceAsks()).toBe(1);
    expect(document.body.textContent).toContain(t("start.space_check_failed"));
    withSpaces([space("sp-a", "Notes", "2026-11-01T00:00:00Z")]);
    await click([...document.querySelectorAll<HTMLButtonElement>("button.linklike")].find((b) => b.textContent === t("start.space_check_again"))!);
    expect(spaceAsks()).toBe(2);
    await click(chip());
    expect(optionLabels()).toEqual([t("start.place_new_space"), "Notes"]);
  });

  it("still gets the list when the probe's answer arrives after something cleared or superseded it", async () => {
    // First ask (the probe) is held; every later ask answers at once.
    let answerProbe!: (v: unknown) => void;
    let asks = 0;
    apiGet.mockImplementation((path: string) => {
      if (path !== "api/spaces") return Promise.resolve([]);
      asks++;
      return asks === 1 ? new Promise((r) => (answerProbe = r)) : Promise.resolve({ spaces: [space("sp-a", "Notes", "2026-11-01T00:00:00Z")] });
    });
    await openHub();
    // A switch of workspace clears the store after the probe began (App does this).
    await act(async () => useSpacesStore.getState().clear());
    await act(async () => answerProbe({ spaces: [space("sp-a", "Notes", "2026-11-01T00:00:00Z")] }));
    await settle();
    expect(spaceAsks()).toBe(2); // the probe, then the re-read for the workspace now current
    await click(chip());
    expect(optionLabels()).toEqual([t("start.place_new_space"), "Notes"]);
    expect(document.body.textContent).not.toContain(t("start.space_check_failed"));
  });

  it("closes the list with Escape alone, and returns the focus to the chip after a pick", async () => {
    withSpaces([space("sp-a", "Notes", "2026-11-01T00:00:00Z")]);
    await openHub();
    await click(chip());
    expect(options()).toHaveLength(2);
    await act(async () => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await settle();
    expect(options()).toHaveLength(0);
    expect(document.querySelector(".start-hub")).not.toBeNull(); // the hub itself stayed open
    expect(document.activeElement).toBe(chip());
    await click(chip());
    await click(options()[1]);
    expect(document.activeElement).toBe(chip());
  });

  it("uploads the draft's files to the existing space's new session like a new one's", async () => {
    withSpaces([space("sp-a", "Notes", "2026-11-01T00:00:00Z")]);
    await openHub();
    await click(chip());
    await click(options()[1]);
    const file = new File(["B"], "shot.png", { type: "image/png" });
    await attachToHub(file);
    await click(spaceGo());
    expect(pasteImage.mock.calls[0]).toEqual(["space-1", file]);
  });

  describe("a space an agent is running in (#5230)", () => {
    const busyText = (who: string) => t("start.space_busy", { who });
    const askButtons = () => [...document.querySelectorAll<HTMLButtonElement>(".start-space-busy button")];
    const pickNotes = async () => {
      await openHub();
      await click(chip());
      await click(options()[1]);
    };
    beforeEach(() => withSpaces([space("sp-a", "Notes", "2026-11-01T00:00:00Z")]));

    it("marks the space, asks before launching, and starts in a new space by default", async () => {
      useSessionsStore.setState({ sessions: [{ name: "s1", kind: "codex", space: "sp-a", alive: true, title: "Report draft" }] as never });
      await openHub();
      await click(chip());
      expect(options()[1].querySelector(".start-place-busy")?.textContent).toBe(t("start.place_running"));
      expect(options()[0].querySelector(".start-place-busy")).toBeNull();
      await click(options()[1]);
      expect(chip().querySelector(".start-place-busy")).not.toBeNull();
      await typeInto(hubBox(), "続き");
      await click(spaceGo());
      expect(createCalls()).toHaveLength(0);
      expect(document.body.textContent).toContain(busyText("Report draft"));
      const [fresh, here] = askButtons();
      expect(fresh.textContent).toBe(t("start.space_busy_new"));
      expect(here.textContent).toBe(t("start.space_busy_here"));
      expect(document.activeElement).toBe(fresh); // the default is the safe answer
      await click(fresh);
      expect(createCalls()).toHaveLength(1);
      expect(createCalls()[0][2]).toMatchObject({ space: { name: "" }, initial_prompt: "続き" });
    });

    it("starts in the busy space only on the explicit answer, and says so to the Agent", async () => {
      useSessionsStore.setState({ sessions: [{ name: "s1", kind: "claude", space: "sp-a", alive: true }] as never });
      await pickNotes();
      await click(spaceGo());
      await click(askButtons()[1]);
      expect(createCalls()).toHaveLength(1);
      expect(createCalls()[0][2]).toMatchObject({ space: { folder: "sp-a", allow_busy: true } });
    });

    it("does not ask for a terminal or a stopped session, and sends no opt-in", async () => {
      useSessionsStore.setState({
        sessions: [
          { name: "t1", kind: "shell", space: "sp-a", alive: true },
          { name: "s1", kind: "claude", space: "sp-a", alive: false },
        ] as never,
      });
      await pickNotes();
      expect(chip().querySelector(".start-place-busy")).toBeNull();
      await click(spaceGo());
      expect(askButtons()).toHaveLength(0);
      const body = createCalls()[0][2] as { space: Record<string, unknown> };
      expect(body.space).toEqual({ folder: "sp-a" });
    });

    it("asks with the Agent's answer when the list was stale, without a toast, and drops the question on another pick", async () => {
      apiPost.mockImplementation(async (...a: unknown[]) => {
        if (a[0] !== "api/sessions") return {};
        const sp = (a[2] as { space: { allow_busy?: boolean } }).space;
        return sp.allow_busy ? { name: "space-2" } : { error: { code: "space_busy", message: "busy", session: "s9", display: "Nightly run" } };
      });
      // The list still has a title that has since been cleared: the Agent's current name wins.
      useSessionsStore.setState({ sessions: [{ name: "s9", kind: "claude", space: "elsewhere", alive: true, title: "Old title" }] as never });
      await pickNotes();
      await typeInto(hubBox(), "続き");
      // The re-read after the 409 is held, so the old title is still in the list when the question is drawn.
      apiGet.mockImplementation((path: string) => (path === "api/sessions" ? new Promise(() => {}) : Promise.resolve(path === "api/spaces" ? { spaces: [] } : [])));
      await click(spaceGo());
      expect(createCalls()).toHaveLength(1);
      expect(document.body.textContent).toContain(busyText("Nightly run"));
      expect(document.body.textContent).not.toContain("Old title");
      expect(document.querySelector(".ui-toast")).toBeNull();
      expect(hubBox().value).toBe("続き");
      await click(chip());
      await click(options()[0]);
      expect(askButtons()).toHaveLength(0);
      await click(chip());
      await click(options()[1]);
      await click(spaceGo());
      await click(askButtons()[1]);
      expect(createCalls()).toHaveLength(3);
      expect(createCalls()[2][2]).toMatchObject({ space: { folder: "sp-a", allow_busy: true } });
    });

    it("after the Agent's 409, sends nothing but an explicit answer while the session list is still being read", async () => {
      apiPost.mockImplementation(async (...a: unknown[]) => {
        if (a[0] !== "api/sessions") return {};
        const sp = (a[2] as { space: { allow_busy?: boolean } }).space;
        return sp.allow_busy ? { name: "space-2" } : { error: { code: "space_busy", message: "busy", session: "s9", title: "Nightly run" } };
      });
      await pickNotes();
      await typeInto(hubBox(), "続き");
      // The re-read after the 409 never answers: the store still says nobody runs there.
      apiGet.mockImplementation((path: string) => (path === "api/sessions" ? new Promise(() => {}) : Promise.resolve(path === "api/spaces" ? { spaces: [] } : [])));
      await click(spaceGo());
      expect(createCalls()).toHaveLength(1);
      expect(askButtons()).toHaveLength(2);
      expect(spaceGo().disabled).toBe(true);
      await click(spaceGo());
      await act(async () => {
        hubBox().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
      });
      await settle();
      expect(createCalls()).toHaveLength(1); // neither the button nor the send key re-sent it
      expect(document.activeElement).toBe(askButtons()[0]); // the send key points at the default answer
      // Picking the same space again keeps the question.
      await click(chip());
      await click(options()[1]);
      expect(askButtons()).toHaveLength(2);
      await click(askButtons()[1]);
      expect(createCalls()).toHaveLength(2);
      expect(createCalls()[1][2]).toMatchObject({ space: { folder: "sp-a", allow_busy: true } });
    });

    it("starts the new space under the typed name, and keeps it picked with the draft when that launch fails", async () => {
      useSessionsStore.setState({ sessions: [{ name: "s1", kind: "claude", space: "sp-a", alive: true }] as never });
      apiPost.mockImplementation(async (...a: unknown[]) => (a[0] === "api/sessions" ? { error: { code: "runtime_failed", message: "no" } } : {}));
      await openHub();
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(nameBox()!, "Draft 2");
        nameBox()!.dispatchEvent(new Event("input", { bubbles: true }));
      });
      await click(chip());
      await click(options()[1]);
      await typeInto(hubBox(), "続き");
      await act(async () => {
        hubBox().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
      });
      await settle();
      expect(createCalls()).toHaveLength(0);
      await click(askButtons()[0]);
      expect(createCalls()).toHaveLength(1);
      expect(createCalls()[0][2]).toMatchObject({ space: { name: "Draft 2" }, initial_prompt: "続き" });
      // Failed: the form is on New space now, with the name and the draft, and launches again.
      expect(chip().textContent).toContain(t("start.place_new_space"));
      expect(nameBox()!.value).toBe("Draft 2");
      expect(hubBox().value).toBe("続き");
      expect(askButtons()).toHaveLength(0);
      await click(spaceGo());
      expect(createCalls()).toHaveLength(2);
      expect(createCalls()[1][2]).toMatchObject({ space: { name: "Draft 2" } });
    });
  });
});
