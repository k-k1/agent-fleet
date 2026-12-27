// Render tests for the working-copy row's identity affordances. A worktree row is
// labelled by its BRANCH, so the folder it actually lives in is only readable from
// the tooltip and the "copy directory name" menu item — both are checked here.
// The right-click menu also must not re-list every agent kind: the launch modal and the
// ▼ quick menu own that, and only shell — which the modal excludes — stays.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const copyText = vi.fn(async (_s: string) => true);
vi.mock("../../lib/clipboard.ts", () => ({ copyText: (s: string) => copyText(s) }));
const toast = vi.fn();
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));
vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  api: async () => ({}),
  repoPromptTemplates: async () => ({ groups: [] }),
  errText: (e: { message?: string }) => e?.message ?? "",
  isTransientErr: () => false,
  getTenant: () => "",
  getUser: () => "",
}));

// The real modal pulls the skills viewer (and its own client calls); the row only has to open it.
vi.mock("./RepoSkillsModal.tsx", () => ({ RepoSkillsModal: ({ repo }: { repo: string }) => <div>skills-modal:{repo}</div> }));

// The studio dialog pulls the image-generation stack; the row only has to open it.
vi.mock("../imagegen/parts/StartStudioModal.tsx", () => ({ StartStudioModal: ({ repo }: { repo: { name: string } }) => <div>studio-modal:{repo.name}</div> }));

const { RepoRow } = await import("./RepoRow.tsx");
import { setLocale } from "../../lib/i18n/index.ts";
import { fmtDateTime } from "../../lib/intl.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { noteImagegenStatus, _imagegenAvailability } from "../imagegen/available.ts";
import type { Repo } from "./store.ts";
import { getSettings, setSettings } from "../../lib/settings.ts";
import { workingSetList } from "../../lib/workingSetsStore.ts";

const g = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
let root: Root | null = null;
let host: HTMLDivElement;

const WT: Repo = { name: "app@wip-x", path: "/home/dev/repos/app@wip-x", branch: "temp/x", worktree: true, parent: "app" };

async function render(r: Repo, extra: { onGitflowInit?: () => void; onOpenChanges?: () => void } = {}): Promise<void> {
  await act(async () => {
    root!.render(
      <RepoRow
        r={r}
        kinds={["claude", "codex", "shell"]}
        onOpen={() => {}}
        onLaunch={() => {}}
        onStartWork={async () => ({ ok: true }) as never}
        {...extra}
      />,
    );
  });
}

async function openMenu(): Promise<void> {
  await act(async () => {
    host.querySelector(".repo-row")!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
  });
}

const menuItems = () => [...document.querySelectorAll<HTMLButtonElement>(".repo-ctxmenu .ui-menu-item")];
const itemFor = (label: string) => menuItems().find((b) => b.textContent?.includes(label));

beforeEach(() => {
  g.IS_REACT_ACT_ENVIRONMENT = true;
  // The locale comes from settings and its default depends on the environment; these tests
  // assert on wording, so pin it here.
  setLocale("ja");
  copyText.mockClear();
  toast.mockClear();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
  delete g.IS_REACT_ACT_ENVIRONMENT;
});

describe("RepoRow worktree row", () => {
  it("shows the branch name and puts the directory in the tooltip", async () => {
    await render(WT);
    expect(host.querySelector(".repo-name")!.textContent).toContain("temp/x");
    expect(host.querySelector<HTMLElement>(".repo-card")!.title).toContain("ディレクトリ: app@wip-x");
    expect(host.querySelector<HTMLElement>(".repo-name")!.title).toContain("ディレクトリ: app@wip-x");
  });

  it("copies the directory as the path relative to repos (that is, the folder name)", async () => {
    await render(WT);
    await openMenu();
    const branchIdx = menuItems().findIndex((b) => b.textContent?.includes("ブランチ名をコピー"));
    const dirIdx = menuItems().findIndex((b) => b.textContent?.includes("ディレクトリ名をコピー"));
    expect(dirIdx).toBe(branchIdx + 1);
    await act(async () => {
      menuItems()[dirIdx].dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    });
    expect(copyText).toHaveBeenCalledWith("app@wip-x");
  });

  it("leaves shell as the only launch item in the right-click menu", async () => {
    await render(WT);
    await openMenu();
    expect(itemFor("Shell を起動")).toBeTruthy();
    expect(itemFor("Claude を起動")).toBeUndefined();
    expect(itemFor("Codex を起動")).toBeUndefined();
  });

  it("has a Skills entry that opens the repository's skills view", async () => {
    await render(WT);
    await openMenu();
    expect(itemFor("スキル…")).toBeTruthy();
    await act(async () => {
      itemFor("スキル…")!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    });
    await vi.waitFor(() => expect(document.body.textContent).toContain("skills-modal:app@wip-x"));
  });

  it("offers to start an image studio only while the fleet has an image engine", async () => {
    await render(WT);
    await openMenu();
    expect(itemFor("画像スタジオを始める")).toBeUndefined();
    act(() => root?.unmount());
    root = createRoot(host);
    useWorkspaceStore.setState({ state: "running" });
    noteImagegenStatus({ providers: [{ id: "comfy", kind: "comfy", fleet: true, ready: true, models: [] }] } as never);
    await render(WT);
    await openMenu();
    expect(itemFor("画像スタジオを始める")).toBeTruthy();
    _imagegenAvailability.reset();
    useWorkspaceStore.setState({ state: "…" });
  });
});

// #6333: a member whose only route is a provided one, with its budget used up.
describe("RepoRow with a harness that is only used up", () => {
  const reset = "2027-01-01T00:00:00Z";
  const access = {
    kinds: new Map([["claude", { kind: "claude", routes: [], usableRoutes: [], providedRoutes: [{ route: "bedrock-deployment", models: [], remainingMicro: 0, reset, exhausted: true }] }]]),
    noRoute: false,
    allOff: false,
  };
  const onLaunch = vi.fn();
  const renderUsedUp = async (kinds: string[]) => {
    await act(async () => {
      root!.render(<RepoRow r={WT} kinds={kinds} access={access} onOpen={() => {}} onLaunch={onLaunch} onStartWork={async () => ({ ok: true }) as never} />);
    });
  };
  afterEach(() => {
    useWorkspaceStore.setState({ state: "…" });
    onLaunch.mockClear();
  });

  it("keeps Launch available and says why on it", async () => {
    useWorkspaceStore.setState({ state: "running" });
    await renderUsedUp(["shell"]);
    const main = host.querySelector<HTMLButtonElement>(".launch-main")!;
    expect(main.disabled).toBe(false);
    expect(main.title).toContain("Claude Code");
    expect(main.title).toContain(fmtDateTime(new Date(reset)));
  });

  it("lists the harness in the ▼ menu with its reset time, and launches nothing from it", async () => {
    useWorkspaceStore.setState({ state: "running" });
    await renderUsedUp(["shell"]);
    await act(async () => host.querySelector<HTMLButtonElement>(".launch-caret")!.click());
    const item = document.querySelector<HTMLButtonElement>(".launch-menu .launch-used-up-item")!;
    expect(item.getAttribute("aria-disabled")).toBe("true");
    expect(item.textContent).toContain("Claude");
    expect(item.textContent).toContain(fmtDateTime(new Date(reset)));
    await act(async () => item.click());
    expect(onLaunch).not.toHaveBeenCalled();
    expect(document.querySelector(".launch-menu")).not.toBeNull();
  });
});

describe("RepoRow ▼ quick-launch menu", () => {
  const items = () => [...document.querySelectorAll<HTMLElement>(".launch-menu .ui-menu-item")];
  const openCaret = async () => {
    await render(WT);
    await act(async () => host.querySelector<HTMLButtonElement>(".launch-caret")!.click());
  };
  afterEach(() => {
    _imagegenAvailability.reset();
    useWorkspaceStore.setState({ state: "…" });
  });

  it("closes when a scroll moves the row, and hands focus back to ▼", async () => {
    useWorkspaceStore.setState({ state: "running" });
    await openCaret();
    const caret = host.querySelector<HTMLButtonElement>(".launch-caret")!;
    items()[0].focus();
    vi.spyOn(host.querySelector<HTMLElement>(".launch-wrap")!, "getBoundingClientRect").mockReturnValue({ top: -40, left: 0 } as DOMRect);
    await act(async () => { host.dispatchEvent(new Event("scroll")); });
    expect(document.querySelector(".launch-menu")).toBeNull();
    expect(document.activeElement).toBe(caret);
  });

  it("lists the kinds and no studio entry or separator while there is no image engine", async () => {
    useWorkspaceStore.setState({ state: "running" });
    await openCaret();
    expect(items().map((b) => b.textContent?.trim())).toEqual(["Claude", "Codex", "Shell"]);
    expect(document.querySelector(".launch-menu .ui-menu-sep")).toBeNull();
  });

  it("adds a separator and the studio entry after the kinds while an image engine exists, and opens the studio", async () => {
    useWorkspaceStore.setState({ state: "running" });
    noteImagegenStatus({ providers: [{ id: "comfy", kind: "comfy", fleet: true, ready: true, models: [] }] } as never);
    await openCaret();
    const menu = document.querySelector(".launch-menu")!;
    const kids = [...menu.children];
    expect(kids.map((c) => (c.getAttribute("role") === "separator" ? "-" : c.textContent?.trim()))).toEqual(["Claude", "Codex", "Shell", "-", "画像スタジオを始める"]);
    await act(async () => items().at(-1)!.click());
    expect(document.querySelector(".launch-menu")).toBeNull();
    await vi.waitFor(() => expect(document.body.textContent).toContain("studio-modal:app@wip-x"));
  });
});

describe("RepoRow right-click menu under a scroll", () => {
  const menu = () => document.querySelector(".repo-ctxmenu");
  const moveRow = () =>
    vi.spyOn(host.querySelector<HTMLElement>(".repo-row")!, "getBoundingClientRect").mockReturnValue({ top: -40, left: 0 } as DOMRect);
  const scroll = () => act(async () => { host.dispatchEvent(new Event("scroll")); });

  it("closes when a scroll moves the row, and hands focus back without scrolling to it", async () => {
    await render(WT);
    const card = host.querySelector<HTMLElement>(".repo-card")!;
    card.focus();
    await openMenu();
    menuItems()[0].focus();
    const focus = vi.spyOn(card, "focus");
    moveRow();
    await scroll();
    expect(menu()).toBeNull();
    expect(document.activeElement).toBe(card);
    expect(focus).toHaveBeenCalledWith({ preventScroll: true });
  });

  it("stays open while the row does not move, as when its heading is pinned", async () => {
    await render(WT);
    await openMenu();
    await scroll();
    expect(menu()).not.toBeNull();
  });
});

describe("RepoRow tab order", () => {
  it("puts Launch right after the name, before the chips (the touch layout shows it there)", async () => {
    await render({ ...WT, dirty: true, ahead: 2 });
    const info = host.querySelector(".repo-info")!;
    const kids = [...info.children].map((c) => c.className.split(" ")[0]);
    expect(kids.indexOf("launch-wrap")).toBe(kids.indexOf("repo-lines") + 1);
    expect(kids.indexOf("repo-state")).toBeGreaterThan(kids.indexOf("launch-wrap"));
  });
});

describe("RepoRow Initialize Git Flow", () => {
  const CLONE: Repo = { name: "app", path: "/home/dev/repos/app", branch: "main", vcs: "git" };

  it("is offered on a git parent clone and opens the dialog", async () => {
    const open = vi.fn();
    await render(CLONE, { onGitflowInit: open });
    await openMenu();
    await act(async () => itemFor("Git Flow を初期化…")!.click());
    expect(open).toHaveBeenCalledTimes(1);
  });

  it("is not offered on a worktree or an svn working copy", async () => {
    await render(WT, { onGitflowInit: () => {} });
    await openMenu();
    expect(itemFor("Git Flow を初期化…")).toBeUndefined();
    act(() => root!.unmount());
    root = createRoot(host);
    await render({ ...CLONE, vcs: "svn" }, { onGitflowInit: () => {} });
    await openMenu();
    expect(itemFor("Git Flow を初期化…")).toBeUndefined();
  });
});

describe("RepoRow svn history entries (#1705)", () => {
  const CLONE: Repo = { name: "app", path: "/home/dev/repos/app", branch: "main", vcs: "git" };
  it("offers Show log and local changes on an svn row, and keeps the git entries off it", async () => {
    await render({ ...CLONE, vcs: "svn" }, { onOpenChanges: () => {} });
    await openMenu();
    expect(itemFor("ログを表示")).toBeDefined();
    expect(itemFor("ローカルの変更")).toBeDefined();
    expect(itemFor("コミットグラフを開く")).toBeUndefined();
    expect(itemFor("変更をコミット")).toBeUndefined();
  });

  it("leaves a git row as it was", async () => {
    await render(CLONE, { onOpenChanges: () => {} });
    await openMenu();
    expect(itemFor("コミットグラフを開く")).toBeDefined();
    expect(itemFor("変更をコミット")).toBeDefined();
    expect(itemFor("ログを表示")).toBeUndefined();
    expect(itemFor("ローカルの変更")).toBeUndefined();
  });
});

describe("RepoRow origin ahead/behind chip", () => {
  // The chip's flex gap is the only spacing between its parts; a part that falls back to
  // text-with-spaces is spaced by the font instead, which is what made the gaps uneven.
  const parts = () => [...host.querySelectorAll(".repo-chip.ab > span")].map((s) => s.textContent);

  it("renders each part as its own element with no literal spaces", async () => {
    await render({ ...WT, ahead: 4, behind: 4 });
    expect(parts()).toEqual(["↑4", "↓4", "要マージ"]);
    expect(host.querySelector(".repo-chip.ab")!.childNodes.length).toBe(3);
  });

  it("shows only the parts that apply", async () => {
    await render({ ...WT, behind: 2 });
    expect(parts()).toEqual(["↓2", "FF可"]);
    await render({ ...WT, ahead: 3 });
    expect(parts()).toEqual(["↑3"]);
  });
});

// ADR 0138 D11b: a quick launch that needs a route choice (no usable default, no subscription to
// run on) hands over to the launch dialog, opened on that agent, instead of launching.
describe("RepoRow quick launch that needs a route", () => {
  const PARENT: Repo = { name: "app", path: "/home/dev/repos/app", branch: "main" };
  it("opens the launch dialog on the kind the quick launch handed back", async () => {
    useWorkspaceStore.setState({ state: "running" } as never);
    const onLaunch = vi.fn(async () => "dialog" as const);
    const access = {
      kinds: new Map([
        ["claude", { kind: "claude" }],
        ["codex", { kind: "codex" }],
      ]),
      noRoute: false,
      allOff: false,
    };
    await act(async () => {
      root!.render(
        <RepoRow r={PARENT} kinds={["claude", "codex"]} access={access} onOpen={() => {}} onLaunch={onLaunch} onStartWork={async () => ({ ok: true }) as never} />,
      );
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('button[title="種別を選んで即起動（プロンプトなし）"]')!.click();
    });
    const codex = [...document.querySelectorAll<HTMLButtonElement>(".launch-menu .ui-menu-item")].find((b) => b.textContent?.includes("Codex"))!;
    await act(async () => {
      codex.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(onLaunch).toHaveBeenCalledWith("codex", false);
    // The run-with strip names the picked agent; Details stays folded.
    expect(document.querySelector('[data-testid="run-strip"]')?.textContent).toContain("Codex");
  });
});

describe("RepoRow working-set toggles", () => {
  const SET = { id: "w1", name: "案件X", repos: [] as string[], convs: [], sessions: [], schedules: [] };
  const toggles = () => menuItems().filter((b) => b.textContent?.includes("案件X"));

  beforeEach(() => setSettings({ workingSets: [{ ...SET }], workingSetActive: "" }));
  afterEach(() => setSettings({ workingSets: [], workingSetActive: "" }));

  it("is not offered on a worktree that names its parent: it follows the parent", async () => {
    await render(WT);
    await openMenu();
    expect(toggles()).toHaveLength(0);
  });

  it("is offered on a listed worktree without a parent, and stores its own folder name", async () => {
    // main copy outside ~/repos: the list has no parent, so the row is assigned by its own folder
    await render({ name: "app@topic", path: "/home/dev/repos/app@topic", branch: "topic", worktree: true });
    await openMenu();
    expect(toggles()).toHaveLength(1);
    await act(async () => toggles()[0].click());
    expect(workingSetList(getSettings())[0].repos).toEqual(["app@topic"]);
  });
});
