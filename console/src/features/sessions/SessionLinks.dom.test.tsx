// Render test for a rail row's link line (#1062): the PR of the session's branch and the ports
// its processes listen on, each opening the browser pane.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const { SessionRow } = await import("./SessionRow.tsx");
const { t } = await import("../../lib/i18n/index.ts");
const { useLayoutStore } = await import("../../layout/store.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { useWorkItemModal } = await import("../workitems/modal.ts");
const { useWorkItemStore } = await import("../workitems/store.ts");
type Session = import("../../types/session.ts").Session;

let root: Root | null = null;
let host: HTMLDivElement;
const openTarget = vi.fn();
const openTargetInNew = vi.fn();
const original = { openTarget: useLayoutStore.getState().openTarget, openTargetInNew: useLayoutStore.getState().openTargetInNew };

const render = async (over: Partial<Session>, running = true): Promise<void> => {
  const s: Session = { name: "s1", kind: "claude", alive: true, state: "idle", title: "作業", ...over };
  await act(async () => {
    root!.render(
      <ul>
        <SessionRow s={s} selected={false} opens={[]} multi={false} running={running} readOnly />
      </ul>,
    );
  });
};

const line = () => host.querySelector<HTMLElement>(".sess-links");
const prLink = () => host.querySelector<HTMLButtonElement>("button.sess-pr");
const ports = () => [...host.querySelectorAll<HTMLButtonElement>(".sess-port")];

beforeEach(() => {
  localStorage.clear();
  openTarget.mockReset();
  openTargetInNew.mockReset();
  useLayoutStore.setState({ openTarget, openTargetInNew });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  host.remove();
  root = null;
  useLayoutStore.setState(original);
  useWorkspaceStore.setState({ browserUnavailable: "" });
});

describe("SessionRow link line", () => {
  it("stays a one-line row when there is nothing to link", async () => {
    await render({});
    expect(line()).toBeNull();
    expect(host.querySelector("li")?.className).not.toContain("sess-has-links");
  });

  it("links the branch's open PR with its CI state", async () => {
    await render({ pr: { number: 1062, state: "open", url: "https://github.com/o/r/pull/1062", checks: "failure" } });
    const a = prLink()!;
    expect(a.getAttribute("href")).toBeNull();
    expect(a.className).toContain("pr-open");
    expect(a.textContent).toContain("#1062");
    expect(a.querySelector(".sess-pr-ci.ci-failure")).not.toBeNull();
    expect(a.title).toBe(
      t("srow.pr_title", { n: 1062, state: t("srow.pr_state.open"), checks: t("srow.pr_checks.failure") }),
    );
    expect(host.querySelector("li")?.className).toContain("sess-has-links");
  });

  it("words checks held for a maintainer's approval as a wait, not as running (#6464)", async () => {
    const pr = { number: 5, state: "open" as const, url: "https://github.com/o/r/pull/5", checks: "pending" as const };
    await render({ pr: { ...pr, awaitingApproval: true } });
    expect(prLink()!.querySelector(".sess-pr-ci.ci-pending")).not.toBeNull();
    expect(prLink()!.title).toBe(t("srow.pr_title", { n: 5, state: t("srow.pr_state.open"), checks: t("srow.pr_checks.approval") }));
    await render({ pr });
    expect(prLink()!.title).toBe(t("srow.pr_title", { n: 5, state: t("srow.pr_state.open"), checks: t("srow.pr_checks.pending") }));
  });

  it("marks changes requested and a conflict after the CI state, open PRs only (#3129)", async () => {
    const pr = { number: 7, url: "https://github.com/o/r/pull/7", checks: "success" as const, changesRequested: true, conflict: true };
    await render({ pr: { ...pr, state: "open" } });
    const a = prLink()!;
    expect(a.querySelector(".sess-pr-flag.flag-changes")).not.toBeNull();
    expect(a.querySelector(".sess-pr-flag.flag-conflict")).not.toBeNull();
    expect(a.title).toBe(
      t("srow.pr_title", {
        n: 7,
        state: t("srow.pr_state.open"),
        checks: t("srow.pr_checks.success") + t("srow.pr_flag.changes") + t("srow.pr_flag.conflict"),
      }),
    );
    await render({ pr: { ...pr, state: "merged" } });
    expect(prLink()!.querySelector(".sess-pr-flag")).toBeNull();
  });

  it("names a draft and a merged PR, and drops CI once merged", async () => {
    await render({ pr: { number: 7, state: "open", draft: true, url: "https://github.com/o/r/pull/7" } });
    expect(prLink()?.className).toContain("pr-draft");
    expect(prLink()?.querySelector(".sess-pr-ci")).toBeNull(); // no checks is not green
    await render({ pr: { number: 7, state: "merged", url: "https://github.com/o/r/pull/7", checks: "failure" } });
    expect(prLink()?.className).toContain("pr-merged");
    expect(prLink()?.querySelector(".sess-pr-ci")).toBeNull();
  });

  it("links a forge's PR to its own page, GitLab's as !N", async () => {
    await render({
      pr: { number: 7, state: "open", url: "https://gl.example:8443/sub/g/p/-/merge_requests/7?x=1", provider: "gitlab", checks: "success" },
    });
    expect(prLink()).toBeNull(); // no in-app view of a forge item
    const a = host.querySelector<HTMLAnchorElement>("a.sess-pr")!;
    expect(a.getAttribute("href")).toBe("https://gl.example:8443/sub/g/p/-/merge_requests/7");
    expect(a.target).toBe("_blank");
    expect(a.rel).toContain("noopener");
    expect(a.textContent).toContain("!7");
    expect(a.title).toBe(t("srow.pr_title_gitlab", { n: 7, state: t("srow.pr_state.open"), checks: t("srow.pr_checks.success") }));
    await render({ pr: { number: 3, state: "merged", url: "https://gt.example/o/r/pulls/3", provider: "gitea" } });
    expect(host.querySelector("a.sess-pr")?.textContent).toContain("#3");
    // The provider decides the shape: a GitHub URL named as a forge's is refused.
    await render({ pr: { number: 3, state: "open", url: "https://github.com/o/r/pull/3", provider: "gitea" } });
    expect(line()).toBeNull();
  });

  it("refuses a PR URL that is not a GitHub page", async () => {
    await render({ pr: { number: 7, state: "open", url: "javascript:alert(1)" } });
    expect(line()).toBeNull();
  });

  it("opens a listening port in the browser pane, Ctrl-click in a new one", async () => {
    await render({ ports: [5173, 7700, 8080] });
    // 7700 is the Agent's own port, which the browser pane refuses.
    expect(ports().map((b) => b.textContent)).toEqual([":5173", ":8080"]);
    expect(ports()[0].title).toBe(t("portopen.title_pane", { port: 5173 }));
    await act(async () => ports()[0].click());
    expect(openTarget).toHaveBeenCalledWith({ content: { kind: "browser", port: 5173, path: "/" } });
    await act(async () => {
      ports()[1].dispatchEvent(new MouseEvent("click", { bubbles: true, ctrlKey: true }));
    });
    expect(openTargetInNew).toHaveBeenCalledWith({ content: { kind: "browser", port: 8080, path: "/" } }, true);
  });

  it("opens a port in the lightweight preview where the runtime has no browser features", async () => {
    useWorkspaceStore.setState({ browserUnavailable: "kubernetes" });
    const open = vi.spyOn(window, "open").mockReturnValue(null);
    await render({ ports: [5173] });
    expect(ports()[0].title).toBe(t("portopen.title_light", { port: 5173 }));
    await act(async () => ports()[0].click());
    expect(openTarget).not.toHaveBeenCalled();
    expect(open).toHaveBeenCalledWith(expect.stringMatching(/5173\/$/), "_blank", "noopener");
    open.mockRestore();
  });

  it("folds ports past the third behind +N, which unfolds them", async () => {
    await render({ ports: [4000, 4001, 4002, 4003, 4004] });
    expect(ports().map((b) => b.textContent)).toEqual([":4000", ":4001", ":4002", "+2"]);
    expect(ports()[3].title).toBe(t("srow.ports_more", { n: 2 }));
    await act(async () => ports()[3].click());
    expect(ports().map((b) => b.textContent)).toEqual([":4000", ":4001", ":4002", ":4003", ":4004"]);
    expect(openTarget).not.toHaveBeenCalled();
  });

  it("offers no port of a stopped session or a stopped Workspace", async () => {
    await render({ alive: false, ports: [5173] });
    expect(ports()).toHaveLength(0);
    await render({ ports: [5173] }, false);
    expect(ports()).toHaveLength(0);
  });

  it("draws linked items and opens the work item panel for one (#3134)", async () => {
    await render({
      pr: { number: 7, state: "open", url: "https://github.com/o/r/pull/7" },
      links: [
        { provider: "github", key: "o/r#7", role: "working" },
        { provider: "jira", key: "PROJ-9", role: "watching", title: "Login" },
        { provider: "jira", key: "PROJ-1", role: "started" },
        { provider: "github", key: "o/r#3", role: "reviewing" },
      ],
    });
    const chips = () => [...host.querySelectorAll<HTMLButtonElement>(".sess-item")];
    // The branch's PR is the PR chip, not an item; two items show and the rest fold.
    expect(chips().map((c) => c.textContent)).toEqual(["PROJ-1", "o/r#3"]);
    const more = host.querySelector<HTMLButtonElement>(".sess-items .sess-port-more");
    expect(more?.textContent).toBe("+1");
    await act(async () => more!.click());
    expect(chips().map((c) => c.textContent)).toEqual(["PROJ-1", "o/r#3", "PROJ-9"]);
    expect(chips()[2].title).toContain("Login");

    await act(async () => chips()[0].click());
    const detail = useWorkItemModal.getState().detail;
    expect(detail?.item).toMatchObject({ provider: "jira", key: "PROJ-1" });
    expect(detail?.reference).toBe(true);
    useWorkItemModal.getState().close();
  });

  it("opens a forge item's panel with the page the Agent built, and only when it is that item's (#6296)", async () => {
    await render({
      links: [
        { provider: "gitlab", key: "git.example/grp/proj!12", role: "working", url: "https://git.example/gl/grp/proj/-/merge_requests/12" },
        { provider: "gitea", key: "gitea.example/o/r#5", role: "watching", url: "https://evil.example/o/r/issues/5" },
      ],
    });
    const chips = () => [...host.querySelectorAll<HTMLButtonElement>(".sess-item")];
    expect(chips().map((c) => c.textContent)).toEqual(["grp/proj!12", "o/r#5"]);
    expect(chips()[0].title).toContain("git.example/grp/proj!12");

    await act(async () => chips()[0].click());
    let detail = useWorkItemModal.getState().detail;
    expect(detail?.item).toMatchObject({ provider: "gitlab", key: "git.example/grp/proj!12", kind: "pr", url: "https://git.example/gl/grp/proj/-/merge_requests/12" });
    expect(detail?.reference).toBe(true);
    useWorkItemModal.getState().close();

    // A recorded page on another host is not this item's: the stand-in carries none.
    await act(async () => chips()[1].click());
    detail = useWorkItemModal.getState().detail;
    expect(detail?.item).toMatchObject({ provider: "gitea", key: "gitea.example/o/r#5", url: "" });
    useWorkItemModal.getState().close();
  });

  it("opens the work item modal from the PR chip: a reference stand-in when uncached, the row when cached", async () => {
    await render({ pr: { number: 7, state: "open", url: "https://github.com/o/r/pull/7" } });
    await act(async () => prLink()!.click());
    let detail = useWorkItemModal.getState().detail;
    expect(detail?.item).toMatchObject({ provider: "github", key: "o/r#7" });
    expect(detail?.reference).toBe(true);
    useWorkItemModal.getState().close();

    const row = {
      id: "row7", queryId: "q", provider: "github", kind: "pr", key: "o/r#7", title: "Cached PR", state: "open",
      url: "https://github.com/o/r/pull/7", assignee: "", labels: [], labelColors: {}, repo: "o/r",
      updatedAt: "", checks: { state: "", total: 0, failed: 0, pending: 0 }, mergeable: "",
    };
    const before = useWorkItemStore.getState().payload;
    useWorkItemStore.setState({ payload: { items: [row] } as never });
    try {
      await act(async () => prLink()!.click());
      detail = useWorkItemModal.getState().detail;
      expect(detail?.item.id).toBe("row7");
      expect(detail?.reference).toBe(false);
    } finally {
      useWorkItemStore.setState({ payload: before });
      useWorkItemModal.getState().close();
    }
  });

  it("matches the cached row whatever the case of the PR URL, and opens a Bitbucket PR as a bitbucket reference", async () => {
    const row = {
      id: "row7", queryId: "q", provider: "github", kind: "pr", key: "o/r#7", title: "Cached PR", state: "open",
      url: "https://github.com/o/r/pull/7", assignee: "", labels: [], labelColors: {}, repo: "o/r",
      updatedAt: "", checks: { state: "", total: 0, failed: 0, pending: 0 }, mergeable: "",
    };
    const before = useWorkItemStore.getState().payload;
    useWorkItemStore.setState({ payload: { items: [row] } as never });
    try {
      await render({ pr: { number: 7, state: "open", url: "https://github.com/O/R/pull/7" } });
      await act(async () => prLink()!.click());
      expect(useWorkItemModal.getState().detail?.item.id).toBe("row7");
      expect(useWorkItemModal.getState().detail?.reference).toBe(false);
      useWorkItemModal.getState().close();
    } finally {
      useWorkItemStore.setState({ payload: before });
    }
    await render({ pr: { number: 3, state: "open", url: "https://bitbucket.org/w/r/pull-requests/3" } });
    await act(async () => prLink()!.click());
    const detail = useWorkItemModal.getState().detail;
    expect(detail?.item).toMatchObject({ provider: "bitbucket", key: "w/r#3", url: "https://bitbucket.org/w/r/pull-requests/3" });
    expect(detail?.reference).toBe(true);
    useWorkItemModal.getState().close();
  });

  it("draws a merged PR link dimmed, with the merge icon and its state in the title (#3166)", async () => {
    await render({
      links: [
        { provider: "github", key: "o/r#3", role: "working", state: "merged" },
        { provider: "github", key: "o/r#4", role: "working", state: "open" },
      ],
    });
    const chips = [...host.querySelectorAll<HTMLButtonElement>(".sess-item")];
    expect(chips.map((c) => [c.textContent, c.classList.contains("sess-item--done")])).toEqual([
      ["o/r#4", false],
      ["o/r#3", true],
    ]);
    expect(chips[1].querySelector(".codicon-git-merge")).not.toBeNull();
    expect(chips[1].title).toContain(t("srow.pr_state.merged"));
    expect(chips[0].querySelector(".codicon-tools")).not.toBeNull();
  });
});
