// Rendering tests for the work item rail (docs/log/80 P0). Four points:
//   1. A stopped Workspace still shows the cached rows, with the last-fetched stamp and the
//      stopped note — if this screen does not work the feature does not exist (ADR 0061
//      decision 1).
//   2. A started row carries a badge, which stops a second person picking up the same ticket
//      before they launch.
//   3. No buttons on the row (§80.20): pressing a row opens the detail modal, where the controls
//      live.
//   4. The detail modal's start hands the existing launch stack its seed (prompt, title,
//      branch).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { t } from "../../lib/i18n/index.ts";
import { useToastLog } from "../../lib/toastLog.ts";

const workItemList = vi.fn();
const workItemRefresh = vi.fn();
const workItemQueryCreate = vi.fn();
const bitbucketRepoList = vi.fn();
const forgeRepoList = vi.fn();
const workItemDetail = vi.fn();
const workItemSearch = vi.fn();
const workItemQueryDelete = vi.fn();
const workItemMerge = vi.fn();
/** The answers workItemQueryCreate is given, as the Control Plane sends them. */
const savedAs = (id: string) => ({ status: 200, res: { id, query: "q" } });
const refusal = { status: 400, res: { error: { message: "refused" } } };
vi.mock("./api.ts", async () => {
  const { querySaveOutcome } = await import("./read.ts");
  return {
    workItemMerge: (...a: unknown[]) => workItemMerge(...a),
    workItemSearch: (...a: unknown[]) => workItemSearch(...a),
    workItemList: (...a: unknown[]) => workItemList(...a),
    workItemDetail: (...a: unknown[]) => workItemDetail(...a),
    workItemRefresh: (...a: unknown[]) => workItemRefresh(...a),
    workItemQueryCreate: (...a: unknown[]) =>
      workItemQueryCreate(...a).then((r: { status: number; res: unknown }) => querySaveOutcome(r.status, r.res)),
    workItemQueryUpdate: vi.fn(),
    workItemQueryDelete: (...a: unknown[]) => workItemQueryDelete(...a),
    workItemSessionCreate: vi.fn(),
    workItemSessionDelete: vi.fn(),
    bitbucketRepoList: (...a: unknown[]) => bitbucketRepoList(...a),
    forgeRepoList: (...a: unknown[]) => forgeRepoList(...a),
  };
});

// The session side (#1108): the archived shelf and restore go through the plain client, and
// opening a session is observed rather than performed. By default the shelf cannot be read,
// which is what a stopped workspace looks like.
const clientApi = vi.fn();
const clientRaw = vi.fn();
// The branch-template preview (ADR 0103): an Agent without the resolver by default.
const clientApiJSON = vi.fn();
vi.mock("../../core/api/client.ts", async (orig) => ({
  ...(await orig<typeof import("../../core/api/client.ts")>()),
  api: (...a: unknown[]) => clientApi(...a),
  apiJSON: (...a: unknown[]) => clientApiJSON(...a),
  raw: (...a: unknown[]) => clientRaw(...a),
}));
// Both opens are counted as "opened"; openTerminal also records which one it was.
const openChat = vi.fn();
const openTerminal = vi.fn();
vi.mock("../sessions/open.ts", () => ({
  openSessionChat: (...a: unknown[]) => openChat(...a),
  openSessionTerminal: (...a: unknown[]) => (openTerminal(...a), openChat(...a)),
}));

const { WorkItemsSection } = await import("./WorkItemsSection.tsx");
const { WorkItemModalHost } = await import("./WorkItemModalHost.tsx");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useWorkItemStore } = await import("./store.ts");
const { useWorkItemModal } = await import("./modal.ts");
const { useSeenStore } = await import("./seen.ts");
const { resolveWorkItemRef } = await import("./refs.ts");
const { useLaunchSeed, useLaunchTarget, useReposStore } = await import("../repos/store.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");

const item = (over: Record<string, unknown> = {}) => ({
  id: "1",
  queryId: "q1",
  provider: "github",
  kind: "issue",
  key: "acme/web#45",
  title: "ログイン後に一覧が空になる",
  state: "open",
  url: "https://github.com/acme/web/issues/45",
  assignee: "taro",
  labels: ["bug"],
  repo: "acme/web",
  updatedAt: "2026-08-26T00:00:00Z",
  ...over,
});

const query = { id: "q1", provider: "github", label: "自分の未完了", query: "assignee:@me", repoHint: "", enabled: true, position: 0, fetchedAt: "2026-08-26T09:00:00Z", lastError: "" };

let root: Root | null = null;
let host: HTMLDivElement;

async function render(): Promise<void> {
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <WorkItemsSection />
          <WorkItemModalHost />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
  await act(async () => {
    await Promise.resolve();
  });
}

const text = () => host.textContent || "";
const rows = () => host.querySelectorAll(".wi-row").length;
/** Pressing a row opens the detail modal (the path that replaced the row button in §80.20). */
const openRow = async (n = 0) => {
  await act(async () => {
    host.querySelectorAll<HTMLElement>(".wi-row")[n].click();
  });
};
/** The rightmost footer button of the detail modal is start. */
const detailStart = () =>
  [...document.querySelectorAll<HTMLButtonElement>(".wi-dmodal .ui-modal-foot button")].pop()!;

// Typing into a controlled input. `el.value = x` alone leaves React's value tracker thinking
// nothing changed, so onChange never fires — which yields the worst possible outcome, a green
// test over a filter that does nothing. Go through the prototype setter instead.
const typeInto = (el: HTMLInputElement, value: string) => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
};

// Same reason for select: go through the prototype setter (React's value tracker).
const selectInto = (el: HTMLSelectElement, value: string) => {
  Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("change", { bubbles: true }));
};

// Only the three shell elements may be direct children of ui-modal. Anything else here means
// content has fallen outside the container that carries the padding.
const strayChildren = (panel: Element) =>
  [...panel.children]
    // ui/Modal wraps the caller's children in a display:contents box; look through it.
    .flatMap((el) => (el.matches(".ui-modal-lock") ? [...el.children] : [el]))
    .filter((el) => !el.matches(".ui-modal-head, .ui-modal-body, .ui-modal-foot"))
    .map((el) => el.className);

beforeEach(() => {
  clientApi.mockReset();
  clientApi.mockRejectedValue(new Error("workspace stopped"));
  clientRaw.mockReset();
  clientApiJSON.mockReset();
  clientApiJSON.mockResolvedValue({ error: { code: "http_404" } });
  openChat.mockReset();
  openTerminal.mockReset();
  useSessionsStore.setState({ sessions: [], refresh: vi.fn(async () => {}) });
  workItemList.mockReset();
  workItemRefresh.mockReset().mockResolvedValue({ items: [], queries: [] });
  workItemMerge.mockReset();
  workItemSearch.mockReset();
  workItemQueryCreate.mockReset();
  workItemQueryCreate.mockResolvedValue(savedAs("new"));
  bitbucketRepoList.mockReset();
  bitbucketRepoList.mockResolvedValue({ repos: [] });
  forgeRepoList.mockReset();
  forgeRepoList.mockResolvedValue({ repos: [] });
  workItemDetail.mockReset();
  workItemDetail.mockResolvedValue({ error: { code: "workspace_stopped" } });
  useWorkItemStore.getState().reset();
  localStorage.clear();
  useSeenStore.setState({ map: {} });
  useWorkItemModal.getState().close();
  useLaunchSeed.getState().clear();
  useLaunchTarget.getState().clear();
  useReposStore.setState({ repos: [] });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
});

const { useTenantStore } = await import("../../core/store/tenant.ts");

describe("WorkItemsSection", () => {
  it("reads the inbox again on a sign-in as another member", async () => {
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    workItemList.mockClear();
    await act(async () => {
      useTenantStore.setState((s) => ({ identityRev: s.identityRev + 1 }));
    });
    expect(workItemList).toHaveBeenCalledTimes(1);
    expect(useWorkItemStore.getState().loaded).toBe(true);
  });

  // #2779: the first load seeds the baseline (nothing marked); a later move past it marks the row,
  // says "comments" only when the count grew, and opening the detail clears it.
  it("marks a row that moved since it was last seen, and clears it on open", async () => {
    const payload = (over: Record<string, unknown>) => ({
      items: [item({ commentCount: 2, ...over })], queries: [query], sessions: [], fetchedAt: "2026-08-26T09:00:00Z", running: true,
    });
    workItemList.mockResolvedValue(payload({}));
    await render();
    expect(host.querySelectorAll(".wi-unread").length).toBe(0);
    expect(host.querySelector(".wi-comments")?.textContent).toBe("2");
    await act(async () => {
      useWorkItemStore.getState().applyPush(payload({ updatedAt: "2026-08-27T00:00:00Z" }));
    });
    expect(host.querySelector(".wi-unread")?.getAttribute("title")).toBe(t("wi.unread_updated"));
    expect(host.querySelector(".wi-unread-total")?.textContent).toBe(t("wi.unread_total", { n: 1 }));
    await act(async () => {
      useWorkItemStore.getState().applyPush(payload({ updatedAt: "2026-08-27T00:00:00Z", commentCount: 3 }));
    });
    expect(host.querySelector(".wi-unread")?.getAttribute("title")).toBe(t("wi.unread_comments"));
    await openRow();
    expect(host.querySelectorAll(".wi-unread").length).toBe(0);
    expect(host.querySelector(".wi-unread-total")).toBeNull();
  });

  it("shows cached rows while stopped, with the last-fetched stamp and the stopped note", async () => {
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "2026-08-26T09:00:00Z", running: false });
    await render();
    expect(rows()).toBe(1);
    expect(text()).toContain("ログイン後に一覧が空になる");
    expect(text()).toContain(t("wi.stopped_note"));
    // Never show a possibly stale list without saying when it was fetched.
    expect(host.querySelector(".wi-stamp")?.textContent || "").not.toBe("");
  });

  it("draws every label on the row, priority first", async () => {
    workItemList.mockResolvedValue({
      items: [item({ labels: ["bug", "follow-up", "priority: high"] })],
      queries: [query],
      sessions: [],
      fetchedAt: "2026-08-26T09:00:00Z",
      running: true,
    });
    await render();
    const chips = [...host.querySelectorAll(".wi-row .wi-label")].map((el) => el.textContent);
    expect(chips).toEqual(["priority: high", "bug", "follow-up"]);
    // The line ellipsises at its end, so the full set must still be reachable on hover.
    expect(host.querySelector(".wi-meta")?.getAttribute("title")).toBe("priority: high, bug, follow-up");
  });

  it("colours each label badge from its tracker colour, or a derived one", async () => {
    workItemList.mockResolvedValue({
      items: [item({ labels: ["bug", "enhancement", "checkout"], labelColors: { bug: "d73a4a", enhancement: "a2eeef" } })],
      queries: [query],
      sessions: [],
      fetchedAt: "2026-08-26T09:00:00Z",
      running: true,
    });
    await render();
    const color = (name: string) =>
      [...host.querySelectorAll<HTMLElement>(".wi-row .wi-label")]
        .find((e) => e.textContent === name)!
        .style.getPropertyValue("--wi-label-color");
    expect(color("bug")).toBe("#d73a4a");
    expect(color("enhancement")).toBe("#a2eeef");
    // No tracker colour (Jira, or a row cached before colours were carried): still coloured.
    expect(color("checkout")).toMatch(/^#[0-9a-f]{6}$/);
  });

  it("marks each open pull request's CI and conflicts on the row, and nothing else (#1113)", async () => {
    const pr = (id: string, over: Record<string, unknown>) =>
      item({ id, key: `acme/web#${id}`, kind: "pr", labels: [], ...over });
    workItemList.mockResolvedValue({
      items: [
        pr("1", { checks: { state: "failure", total: 40, failed: 3, pending: 0 }, mergeable: "conflict" }),
        pr("2", { checks: { state: "pending", total: 5, failed: 0, pending: 2 }, mergeable: "unknown" }),
        pr("3", { checks: { state: "success", total: 7, failed: 0, pending: 0 }, mergeable: "clean" }),
        // No checks ran: no mark at all, never a green one.
        pr("4", { checks: { state: "", total: 0, failed: 0, pending: 0 }, mergeable: "clean" }),
        // An issue from an older CP, without either field.
        item({ id: "5", key: "acme/web#5" }),
      ],
      queries: [query],
      sessions: [],
      fetchedAt: "2026-08-26T09:00:00Z",
      running: true,
    });
    await render();
    const row = (key: string) =>
      [...host.querySelectorAll<HTMLElement>(".wi-row")].find((r) => r.querySelector(".wi-key")?.getAttribute("title") === key)!;
    const flags = (key: string) => row(key).querySelectorAll<HTMLElement>(".wi-flag");
    const ci = `${t("wi.detail_checks")}: ${t("wi.detail_checks_failed", { failed: 3, total: 40 })}`;
    const one = flags("acme/web#1");
    expect([...one].map((f) => f.className)).toEqual(["wi-flag tone-bad", "wi-flag tone-bad"]);
    expect(one[0].getAttribute("title")).toBe(ci);
    expect(one[1].getAttribute("title")).toBe(t("wi.detail_merge_conflict"));
    // The row is one button, so its label is what a screen reader announces: the status is in it.
    expect(row("acme/web#1").getAttribute("aria-label")).toBe(
      [t("wi.open_detail", { key: "acme/web#1" }), ci, t("wi.detail_merge_conflict")].join(" — "),
    );
    expect(row("acme/web#5").getAttribute("aria-label")).toBe(
      [t("wi.open_detail", { key: "acme/web#5" }), t("wi.state_open")].join(" — "),
    );
    // "unknown" mergeability is not a conflict and not drawn.
    expect([...flags("acme/web#2")].map((f) => f.className)).toEqual(["wi-flag tone-warn"]);
    expect([...flags("acme/web#3")].map((f) => f.className)).toEqual(["wi-flag tone-ok"]);
    expect(flags("acme/web#4").length).toBe(0);
    expect(flags("acme/web#5").length).toBe(0);
  });

  it("survives a row with null labels (this blanked the whole Console)", async () => {
    // The CP emitted a Go nil slice as JSON null; item.labels.slice(0, 2) in the row threw a
    // TypeError, and with no ErrorBoundary in the app the whole Console disappeared. The producer
    // was fixed, but this pins down that the rail still renders when an older CP sends null.
    workItemList.mockResolvedValue({
      items: [{ ...item(), labels: null }, { ...item(), id: "2", key: "acme/web#46", labels: ["bug"] }],
      queries: [query],
      sessions: [],
      fetchedAt: "2026-08-26T09:00:00Z",
      running: true,
    });
    await render();
    expect(rows()).toBe(2);
    expect(text()).toContain("ログイン後に一覧が空になる");
    expect(text()).toContain("bug");
  });

  it("shows a failed fetch as distinct from empty and keeps the previous rows", async () => {
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    expect(rows()).toBe(1);
    workItemList.mockResolvedValue({ error: { code: "boom", message: "nope" } });
    await act(async () => {
      await useWorkItemStore.getState().refresh();
    });
    expect(host.querySelector(".wi-err")).not.toBeNull();
    expect(rows()).toBe(1); // the rows stay
    expect(text()).not.toContain(t("wi.empty"));
  });

  it("offers the add path rather than \"empty\" when there is no query at all", async () => {
    workItemList.mockResolvedValue({ items: [], queries: [], sessions: [], fetchedAt: "", running: true });
    await render();
    expect(text()).toContain(t("wi.no_queries"));
    expect(text()).not.toContain(t("wi.empty"));
  });

  it("names the query in a per-query failure", async () => {
    workItemList.mockResolvedValue({
      items: [item()],
      queries: [{ ...query, lastError: "github rejected the token" }],
      sessions: [],
      fetchedAt: "2026-08-26T09:00:00Z",
      running: true,
    });
    await render();
    expect(text()).toContain(t("wi.query_failed", { label: "自分の未完了" }));
    expect(rows()).toBe(1); // the other rows stay visible through a failure
  });

  // #1095: the rail showed 50 of 59 and said nothing, so a ticket past the cut was just missing.
  it("says when a query's page left matches out", async () => {
    workItemList.mockResolvedValue({
      items: [item()],
      queries: [
        { ...query, matchTotal: 159 },
        { ...query, id: "q2", label: "Jira", matchTotal: -1 },
        { ...query, id: "q3", label: "全部入った", matchTotal: 0 },
      ],
      sessions: [],
      fetchedAt: "2026-08-26T09:00:00Z",
      running: true,
    });
    await render();
    expect(text()).toContain(t("wi.query_truncated", { label: "自分の未完了", shown: 1, total: 159 }));
    expect(text()).toContain(t("wi.query_truncated_unknown", { label: "Jira", shown: 0 }));
    expect(host.querySelectorAll(".wi-trunc").length).toBe(2);
  });

  it("puts a badge on a started row", async () => {
    workItemList.mockResolvedValue({
      items: [item(), item({ id: "2", key: "acme/web#46", title: "まだ誰も見ていない" })],
      queries: [query],
      sessions: [{ id: "l1", provider: "github", itemKey: "acme/web#45", sessionName: "sk7f3q9", repo: "web", branch: "", createdAt: "" }],
      fetchedAt: "2026-08-26T09:00:00Z",
      running: true,
    });
    await render();
    const badges = host.querySelectorAll(".wi-started");
    expect(badges.length).toBe(1);
    expect(badges[0].getAttribute("title")).toContain("sk7f3q9");
  });

  // --- §80.20: no buttons on the row; pressing it opens the detail modal, where controls live ---

  it("puts no start button on the row (41 rows no longer mean 41 buttons)", async () => {
    useReposStore.setState({ repos: [{ name: "web", path: "/home/dev/repos/web" }] });
    workItemList.mockResolvedValue({ items: jiraRows(5), queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    expect(host.querySelectorAll(".wi-start").length).toBe(0);
    expect(host.querySelectorAll(".wi-report").length).toBe(0);
    // Only the external link and, when started, the badge stay on the row; the row itself is
    // pressable.
    expect(host.querySelectorAll(".wi-link").length).toBe(5);
    expect(host.querySelector(".wi-row")?.getAttribute("role")).toBe("button");
  });

  it("links neither the row nor the panel to a URL that is not the item's page", async () => {
    useReposStore.setState({ repos: [{ name: "web", path: "/home/dev/repos/web" }] });
    workItemList.mockResolvedValue({ items: [item({ url: "https://evil.example/acme/web/issues/45" })], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    expect(host.querySelectorAll(".wi-link").length).toBe(0);
    await openRow();
    expect(document.querySelector(".wi-dmodal")).not.toBeNull();
    expect(document.querySelector(".wi-dmodal a[href*='evil']")).toBeNull();
    expect(document.querySelector(".wi-dlink")).toBeNull();
  });

  it("opens the detail modal on a row press, listing exactly what the CP holds and fetching no body", async () => {
    useReposStore.setState({ repos: [{ name: "web", path: "/home/dev/repos/web" }] });
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    await openRow();
    const modal = document.querySelector(".wi-dmodal")!;
    const shown = modal.textContent || "";
    expect(shown).toContain("ログイン後に一覧が空になる");
    expect(shown).toContain("acme/web#45");
    expect(shown).toContain(t("wi.state_open"));
    expect(shown).toContain("@taro");
    expect(shown).toContain("bug");
    expect(modal.querySelector<HTMLAnchorElement>(".wi-dlink")?.href).toBe("https://github.com/acme/web/issues/45");
  });

  it("shows bundled Jira type glyphs and preserves custom names in a stopped mixed-provider rail", async () => {
    const types = [
      ["Task", "task", "check"],
      ["Bug", "bug", "bug"],
      ["ストーリー", "story", "bookmark"],
      ["Epic", "epic", "zap"],
      ["Sub-task", "subtask", "layers"],
      ["Customer Bug", "unknown", "issues"],
      [undefined, "unknown", "issues"],
    ] as const;
    workItemList.mockResolvedValue({
      items: [item({ type: "Bug" }), ...types.map(([type], i) => item({
        id: `j${i}`, provider: "jira", key: `PROJ-${i}`, type,
      }))],
      queries: [query], sessions: [], fetchedAt: query.fetchedAt, running: false,
    });
    await render();

    const rowFor = (key: string) => [...host.querySelectorAll<HTMLElement>(".wi-row")]
      .find((row) => row.querySelector(".wi-key")?.getAttribute("title") === key)!;
    for (const [i, [type, style, glyph]] of types.entries()) {
      const row = rowFor(`PROJ-${i}`);
      const icon = row.querySelector(`.wi-jira-type.wi-jira-${style}`);
      expect(icon?.querySelector(`.codicon-${glyph}`)).toBeInstanceOf(HTMLElement);
      expect(icon?.getAttribute("title")).toBe(type ?? null);
      expect(row.getAttribute("aria-label")).toContain(t("wi.state_open"));
      if (type) expect(row.getAttribute("aria-label")).toContain(type);
    }
    expect(rowFor("acme/web#45").querySelector(".wi-dot.tone-ok .codicon-issues")).not.toBeNull();

    await act(async () => rowFor("PROJ-5").click());
    expect(document.querySelector(".wi-dhead .wi-jira-unknown .codicon-issues")).not.toBeNull();
    expect(document.querySelector(".wi-dmodal")?.textContent).toContain("Customer Bug");
  });

  it("marks done rows of every provider with the one dimming class, and open rows not", async () => {
    const payload = { queries: [query], sessions: [], fetchedAt: query.fetchedAt, running: true };
    workItemList.mockResolvedValue({
      ...payload,
      items: [
        item({ key: "acme/web#1", state: "done" }),
        item({ key: "acme/web#2", state: "open" }),
        item({ provider: "jira", key: "PROJ-1", type: "Task", state: "done" }),
        item({ provider: "jira", key: "PROJ-2", type: "Task", state: "in_progress" }),
      ],
    });
    await render();
    const done = (key: string) => [...host.querySelectorAll<HTMLElement>(".wi-row")]
      .find((row) => row.querySelector(".wi-key")?.getAttribute("title") === key)!.classList.contains("wi-row--done");
    expect([done("acme/web#1"), done("acme/web#2"), done("PROJ-1"), done("PROJ-2")]).toEqual([true, false, true, false]);
  });

  it("renders Jira workflow cues independently of the type in the rail and detail", async () => {
    const payload = { queries: [query], sessions: [], fetchedAt: query.fetchedAt, running: true };
    const task = item({ provider: "jira", key: "PROJ-1", type: "タスク" });
    workItemList.mockResolvedValue({ ...payload, items: [task] });
    await render();

    for (const [state, tone] of [["open", "grey"], ["in_progress", "blue"], ["done", "green"], ["other", "grey"]] as const) {
      if (state !== "open") {
        workItemRefresh.mockResolvedValue({ ...payload, items: [{ ...task, state }] });
        const button = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("wi.refresh")}"]`)!;
        await act(async () => button.click());
      }
      const row = host.querySelector(".wi-row")!;
      expect(row.querySelector(".wi-jira-task .codicon-check")).not.toBeNull();
      expect(row.querySelector(`.wi-jira-state--${state}`)?.getAttribute("title")).toBe(t(`wi.state_${state}`));
      // The rail cue takes its tone from stateBadge, as the detail pill does.
      expect(row.querySelector(`.wi-jira-state.tone-${tone}`)).not.toBeNull();
      expect(row.getAttribute("aria-label")).toContain(t(`wi.state_${state}`));
      await openRow();
      expect(document.querySelector(".wi-dhead .wi-jira-task .codicon-check")).not.toBeNull();
      expect(document.querySelector(`.wi-dstate.tone-${tone}`)?.textContent).toBe(t(`wi.state_${state}`));
      await act(async () => useWorkItemModal.getState().close());
    }
  });

  it("refreshes the GitHub issue icon and badge in an already-open detail", async () => {
    const payload = { queries: [query], sessions: [], fetchedAt: "", running: true };
    workItemList.mockResolvedValue({ ...payload, items: [item()] });
    await render();
    await openRow();
    const modal = document.querySelector(".wi-dmodal")!;
    const expectState = (icon: string, label: string) => {
      const row = host.querySelector(".wi-row")!;
      expect(row.querySelector(`.wi-dot.tone-ok ${icon}`)).not.toBeNull();
      expect(row.getAttribute("aria-label")).toContain(label);
      expect(modal.querySelector(`.wi-dhead .wi-dot.tone-ok ${icon}`)).not.toBeNull();
      expect(modal.querySelector(`.wi-dstate.tone-green ${icon}`)).not.toBeNull();
      expect(modal.querySelector(".wi-dstate")?.textContent).toBe(label);
    };
    const refreshTo = async (state: string) => {
      workItemRefresh.mockResolvedValue({ ...payload, items: [item({ state })] });
      const button = [...host.querySelectorAll("button")].find((b) => b.getAttribute("aria-label") === t("wi.refresh"))!;
      await act(async () => button.click());
    };

    expectState(".codicon-issues", t("wi.state_open"));
    await refreshTo("in_progress");
    expectState(".wi-issue-progress", t("wi.state_in_progress"));
    await refreshTo("open");
    expectState(".codicon-issues", t("wi.state_open"));
    await refreshTo("in_review");
    expectState(".codicon-eye", t("wi.state_in_review"));
    await refreshTo("open");
    expectState(".codicon-issues", t("wi.state_open"));
    expect(workItemDetail).not.toHaveBeenCalled();
  });

  it("does not open the detail modal from the row's link or started badge (nested controls)", async () => {
    workItemList.mockResolvedValue({
      items: [item()],
      queries: [query],
      sessions: [{ id: "l1", provider: "github", itemKey: "acme/web#45", sessionName: "sk7f3q9", repo: "web", branch: "", createdAt: "" }],
      fetchedAt: "",
      running: true,
    });
    await render();
    await act(async () => {
      host.querySelector<HTMLElement>(".wi-link")!.click();
    });
    expect(document.querySelector(".wi-dmodal")).toBeNull();
    await act(async () => {
      host.querySelector<HTMLButtonElement>(".wi-started")!.click();
    });
    expect(document.querySelector(".wi-dmodal")).toBeNull();
  });

  it("asks where to launch first, because a ticket knows nothing about working copies", async () => {
    useReposStore.setState({
      repos: [
        { name: "web", path: "/home/dev/repos/web" },
        { name: "web@wip-abc", path: "/home/dev/repos/web@wip-abc", worktree: true, parent: "web", branch: "feature/issue-9" },
      ],
    });
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    await openRow();
    // Opening alone launches nothing and seeds nothing yet, since it can still be cancelled.
    expect(useLaunchTarget.getState().target).toBeNull();
    expect(useLaunchSeed.getState().workItem).toBeNull();
    const selects = document.querySelectorAll<HTMLSelectElement>(".wi-sfield select");
    expect(selects.length).toBe(2);
    // The where options are: a new worktree, the base in place, and the existing worktree.
    expect(selects[1].options.length).toBe(3);
    expect(document.body.textContent || "").toContain("feature/issue-9");
  });

  it("hands the launch stack the base plus a seed when a new worktree is chosen", async () => {
    useReposStore.setState({ repos: [{ name: "web", path: "/home/dev/repos/web" }] });
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    await openRow();
    await act(async () => {
      detailStart().click();
    });
    const seed = useLaunchSeed.getState();
    expect(seed.prompt).toContain("acme/web#45");
    expect(seed.prompt).toContain("gh issue view 45");
    expect(seed.prompt).not.toContain(">"); // the body is not pasted by default
    expect(seed.title).toContain("#45");
    // The seed carries what the Agent's resolver names the branch from (ADR 0103 decision 8),
    // with branchForItem's suggestion kept for an Agent without it.
    expect(seed.workItem).toEqual({
      provider: "github",
      key: "acme/web#45",
      branch: "feature/issue-45",
      title: "ログイン後に一覧が空になる",
      type: "",
      labels: ["bug"],
      kind: "issue",
      url: "",
      base: "",
    });
    expect(useLaunchTarget.getState().target?.name).toBe("web");
    expect(useLaunchTarget.getState().inPlace).toBe(false);
  });

  it("passes inPlace for an existing working copy, so the launch dialog does not revert to a new worktree", async () => {
    useReposStore.setState({
      repos: [
        { name: "web", path: "/home/dev/repos/web" },
        { name: "web@wip-abc", path: "/home/dev/repos/web@wip-abc", worktree: true, parent: "web", branch: "feature/issue-9" },
      ],
    });
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    await openRow();
    const where = document.querySelectorAll<HTMLSelectElement>(".wi-sfield select")[1];
    await act(async () => {
      where.value = "web@wip-abc";
      where.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await act(async () => {
      detailStart().click();
    });
    expect(useLaunchTarget.getState().target?.name).toBe("web@wip-abc");
    expect(useLaunchTarget.getState().inPlace).toBe(true);
  });

  // Guards against the padding regression. ui-modal itself has no padding (the heading and footer
  // carry their own), so content placed directly in it sticks to the frame — which is what the
  // start hub actually did. Asserting on structure catches it without looking at the rendering.
  it("puts modal content in the shared ui-modal-body / ui-modal-foot, matching the other dialogs", async () => {
    useReposStore.setState({ repos: [{ name: "web", path: "/home/dev/repos/web" }] });
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();

    await openRow();
    const detail = document.querySelector(".wi-dmodal")!;
    expect(detail.querySelector(":scope > .ui-modal-lock > .ui-modal-body .wi-sfield")).not.toBeNull();
    expect(detail.querySelector(":scope > .ui-modal-lock > .ui-modal-foot button")).not.toBeNull();
    expect(strayChildren(detail)).toEqual([]);

    // The detail modal closes on Esc or cancel; without closing it first, opening the gear would
    // stack two modals.
    await act(async () => {
      [...document.querySelectorAll<HTMLButtonElement>(".wi-dmodal .ui-modal-foot button")][0].click();
    });

    // The saved queries modal (the gear) must have the same shape.
    const gear = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.getAttribute("aria-label") === t("wi.queries"),
    )!;
    await act(async () => gear.click());
    const queries = document.querySelector(".wi-qmodal")!;
    expect(queries.querySelector(":scope > .ui-modal-lock > .ui-modal-body .wi-qform")).not.toBeNull();
    expect(strayChildren(queries)).toEqual([]);
  });

  // --- docs/log/80 §80.18: information design reworked on real data (41 Jira rows, one assignee) ---

  const jiraRows = (n: number) =>
    Array.from({ length: n }, (_, i) =>
      item({
        id: "j" + i,
        queryId: "q1",
        provider: "jira",
        key: `G3M-${100 + i}`,
        url: `https://x.atlassian.net/browse/G3M-${100 + i}`,
        title: `課題 ${i}`,
        assignee: "Rin Aoyagi",
        repo: "",
        labels: [],
        // Use an unambiguously old date. Nothing is rendered within 24 hours, so a value near
        // the run date would make the .wi-when count depend on the day the suite runs.
        updatedAt: new Date(Date.UTC(2025, 11, 1, 0, i)).toISOString(),
      }),
    );

  it("draws every row past RAIL_VISIBLE with no fold, and the badge counts them all (#4448)", async () => {
    workItemList.mockResolvedValue({ items: jiraRows(150), queries: [query], sessions: [], fetchedAt: "2026-08-26T09:00:00Z", running: true });
    await render();
    expect(rows()).toBe(150);
    expect(host.querySelector(".ui-section-count")?.textContent).toBe("150");
    // The filter box still appears on a crowded rail; only the fold is gone.
    expect(host.querySelector(".wi-filter")).not.toBeNull();
    expect(host.querySelector(".wi-more, .wi-less")).toBeNull();
  });

  // docs/log/80 §80.20: reported from the real rail — the same JQL saved twice turned 41 items
  // into 82 rows.
  it("keeps one row when two queries return the same ticket, and the badge does not count the duplicate", async () => {
    const q2 = { ...query, id: "q2", provider: "jira" };
    const dup = jiraRows(41).map((r) => ({ ...r, id: r.id + "-dup", queryId: "q2" }));
    workItemList.mockResolvedValue({
      items: [...jiraRows(41), ...dup],
      queries: [query, q2],
      sessions: [],
      fetchedAt: "2026-08-26T09:00:00Z",
      running: true,
    });
    await render();
    expect(host.querySelector(".ui-section-count")?.textContent).toBe("41");
    expect(rows()).toBe(41);
  });

  it("drops an assignee shared by every row, and draws no second line when the meta is empty", async () => {
    workItemList.mockResolvedValue({ items: jiraRows(41), queries: [query], sessions: [], fetchedAt: "2026-08-26T09:00:00Z", running: true });
    await render();
    expect(text()).not.toContain("@Rin Aoyagi");
    expect(host.querySelectorAll(".wi-meta").length).toBe(0);
    // Only the rendering was dropped: the assignee is still in the row's tooltip.
    expect(host.querySelector(".wi-title")?.getAttribute("title")).toContain("Rin Aoyagi");
    // In place of the freed height, the reason for the sort order appears (relative update time).
    expect(host.querySelectorAll(".wi-when").length).toBe(41);
  });

  it("shows the assignee when it varies (a team query)", async () => {
    const mixed = jiraRows(41).map((r, i) => (i === 3 ? { ...r, assignee: "Sora Ueda" } : r));
    workItemList.mockResolvedValue({ items: mixed, queries: [query], sessions: [], fetchedAt: "2026-08-26T09:00:00Z", running: true });
    await render();
    expect(text()).toContain("@Rin Aoyagi");
  });

  it("filters the rail by reducing rows only", async () => {
    const mixed = [...jiraRows(40), item({ id: "gh", key: "acme/web#45", title: "ログイン後に一覧が空になる" })];
    workItemList.mockResolvedValue({ items: mixed, queries: [query], sessions: [], fetchedAt: "2026-08-26T09:00:00Z", running: true });
    await render();
    const input = host.querySelector<HTMLInputElement>(".wi-filter input")!;
    await act(async () => typeInto(input, "ログイン"));
    expect(rows()).toBe(1);
    await act(async () => typeInto(input, "存在しない語"));
    expect(rows()).toBe(0);
    expect(text()).toContain(t("wi.filter_empty"));
  });

  it("keeps minus queries local and ignores Enter while confirming a Japanese composition", async () => {
    const mixed = [...jiraRows(40), item({ id: "gh", key: "acme/web#45", title: "ログイン後に一覧が空になる" })];
    workItemList.mockResolvedValue({ items: mixed, queries: [query], sessions: [], fetchedAt: "2026-08-26T09:00:00Z", running: true });
    await render();
    const input = host.querySelector<HTMLInputElement>(".wi-filter input")!;
    await act(async () => typeInto(input, "ログイン　一覧 -下書き"));
    expect(rows()).toBe(1);
    await act(async () => typeInto(input, "ログイン　一覧 -一覧"));
    expect(rows()).toBe(0);
    await act(async () => input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    expect(workItemSearch).not.toHaveBeenCalled();
    await act(async () => typeInto(input, "存在しない語"));
    await act(async () => input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", isComposing: true, bubbles: true })));
    expect(workItemSearch).not.toHaveBeenCalled();
  });

  // #1095: a ticket past the rail's cut is found by asking the tracker, on a press only.
  it("searches the tracker when the filter finds nothing", async () => {
    workItemList.mockResolvedValue({ items: jiraRows(41), queries: [query], sessions: [], fetchedAt: "2026-08-26T09:00:00Z", running: true });
    workItemSearch.mockResolvedValue({
      items: [
        item({ id: "github:acme/web#1028", key: "acme/web#1028", title: "SSM login", state: "in_progress" }),
      ],
      errors: [],
      skipped: [],
    });
    await render();
    const input = host.querySelector<HTMLInputElement>(".wi-filter input")!;
    await act(async () => typeInto(input, "1028"));
    expect(workItemSearch).not.toHaveBeenCalled(); // typing alone never reaches the tracker
    const btn = host.querySelector<HTMLButtonElement>(".wi-search")!;
    expect(btn.textContent).toBe(t("wi.search_tracker", { q: "1028" }));
    await act(async () => btn.click());
    await act(async () => {
      await Promise.resolve();
    });
    expect(workItemSearch).toHaveBeenCalledWith("1028");
    const found = host.querySelectorAll(".wi-remote .wi-row");
    expect(found.length).toBe(1);
    expect(found[0].textContent).toContain("SSM login");
    expect(found[0].querySelector(".wi-dot.tone-ok .wi-issue-progress")).not.toBeNull();
    await openRow();
    expect(document.querySelector(".wi-dstate")?.textContent).toBe(t("wi.state_in_progress"));
    // Typing on drops the answer to the old needle.
    await act(async () => typeInto(input, "10289"));
    expect(host.querySelector(".wi-remote")).toBeNull();
  });

  it("offers the tracker search only when a saved query can be searched", async () => {
    const bitbucket = { ...query, id: "q2", provider: "bitbucket", query: "acme/web", matchTotal: 90 };
    const own = { ...query, id: "q3", provider: "gitlab", query: "gitlab.com issues?search=login" };
    const show = async (...queries: object[]) => {
      workItemList.mockResolvedValue({ items: jiraRows(41), queries, sessions: [], fetchedAt: query.fetchedAt, running: true });
      await act(async () => useWorkItemStore.getState().refresh());
    };
    workItemList.mockResolvedValue({ items: jiraRows(41), queries: [bitbucket], sessions: [], fetchedAt: query.fetchedAt, running: true });
    await render();
    const input = host.querySelector<HTMLInputElement>(".wi-filter input")!;
    await act(async () => typeInto(input, "1028"));
    const search = () => host.querySelector(".wi-search") !== null;
    expect([rows(), search()]).toEqual([0, false]);
    await show(bitbucket, own, { ...query, enabled: false });
    expect(search()).toBe(false);
    await show(bitbucket, query);
    expect(search()).toBe(true);
    await show(bitbucket, { ...own, query: "gitlab.com issues" });
    expect(search()).toBe(true);
    await show(bitbucket, { ...own, provider: "gitea", query: "git.example pulls" });
    expect(search()).toBe(true);
  });

  const searchFor = async (word: string) => {
    await act(async () => typeInto(host.querySelector<HTMLInputElement>(".wi-filter input")!, word));
    await act(async () => host.querySelector<HTMLButtonElement>(".wi-search")!.click());
    return host.querySelector(".wi-remote")!.textContent;
  };

  // A forge's key names its server by host only: a row kept from the server connected before does not
  // stand for the one found now.
  it("leaves out a found item only when that very item is on screen", async () => {
    const of = (base: string) =>
      item({ id: base, provider: "gitlab", key: "git.example/a/b#7", title: `found${base}`, labelColors: {}, url: `https://git.example${base}/a/b/-/issues/7` });
    const partial = { ...query, matchTotal: 90 };
    workItemList.mockResolvedValue({ items: [...jiraRows(41), of("/old")], queries: [partial], sessions: [], fetchedAt: "", running: true });
    workItemSearch.mockResolvedValue({ items: [of("/new"), of("/old")], errors: [], skipped: [] });
    await render();
    const remote = await searchFor("found");
    expect(rows()).toBe(1 + 1); // the listed /old and the found /new
    expect(remote).toContain("found/new");
    expect(remote).not.toContain("found/old");
  });

  it("marks a forge row started only for a launch on its own server", async () => {
    const of = (base: string) => item({ id: base, provider: "gitlab", key: "git.example/a/b#7", title: `at${base}`, url: `https://git.example${base}/a/b/-/issues/7` });
    const launch = { id: "l1", provider: "gitlab", itemKey: "git.example/a/b#7", sessionName: "sold", repo: "b", branch: "", createdAt: "", itemUrl: "https://git.example/old/a/b/-/issues/7" };
    const marks = async (base: string) => {
      workItemList.mockResolvedValue({ items: [of(base)], queries: [query], sessions: [launch], fetchedAt: "", running: true });
      await act(async () => useWorkItemStore.getState().refresh());
      return host.textContent!.includes("sold") || !!host.querySelector('[title*="sold"]');
    };
    workItemList.mockResolvedValue({ items: [of("/new")], queries: [query], sessions: [launch], fetchedAt: "", running: true });
    await render();
    expect(await marks("/new")).toBe(false);
    expect(await marks("/old")).toBe(true);
  });

  it("shows a found item the list has but the filter hides", async () => {
    const listed = jiraRows(41);
    workItemList.mockResolvedValue({ items: listed, queries: [query], sessions: [], fetchedAt: "", running: true });
    workItemSearch.mockResolvedValue({ items: [listed[0]], errors: [], skipped: [] });
    await render();
    const remote = await searchFor("only-in-the-description");
    expect(remote).toContain(listed[0].title);
    expect(remote).not.toContain(t("wi.search_none"));
  });

  it("says nothing matches only when a query was asked, whatever the saved queries are later", async () => {
    const forge = { ...query, id: "gl", provider: "gitlab", label: "My MRs", query: "gitlab.com merge_requests" };
    const show = (...queries: object[]) =>
      workItemList.mockResolvedValue({ items: jiraRows(41), queries, sessions: [], fetchedAt: "", running: true });
    const remote = () => host.querySelector(".wi-remote")!.textContent;
    show(forge);
    workItemSearch.mockResolvedValue({ items: [], errors: [], skipped: ["gl"], searched: 0 });
    await render();
    expect(await searchFor("!99999")).toContain(t("wi.search_skipped", { labels: "My MRs" }));
    expect(remote()).not.toContain(t("wi.search_none"));
    // Another query enabled afterwards was not part of that search.
    show(forge, query);
    await act(async () => useWorkItemStore.getState().refresh());
    expect(remote()).not.toContain(t("wi.search_none"));
    workItemSearch.mockResolvedValue({ items: [], errors: [], skipped: ["gl"], searched: 1 });
    expect(await searchFor("zzz")).toContain(t("wi.search_none"));
  });

  it("says so when every found item is already on screen", async () => {
    const listed = jiraRows(41);
    workItemList.mockResolvedValue({ items: listed, queries: [{ ...query, matchTotal: 90 }], sessions: [], fetchedAt: "", running: true });
    workItemSearch.mockResolvedValue({ items: [listed[0]], errors: [], skipped: [], searched: 1 });
    await render();
    const remote = await searchFor(listed[0].title);
    expect(remote).toContain(t("wi.search_all_shown"));
    expect(remote).not.toContain(t("wi.search_none"));
  });

  // #6297: a forge's key names its server by host only, so both rows have one key and kind.
  it("starts the panel over for the same key on another server, and drops the read in flight", async () => {
    const of = (base: string) =>
      item({ id: base, provider: "gitlab", kind: "issue", key: "git.example/a/b#7", title: `listed${base}`, labelColors: {}, url: `https://git.example${base}/a/b/-/issues/7` });
    workItemList.mockResolvedValue({ items: [of("/old"), of("/new")], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    expect(rows()).toBe(2);
    const answers: ((v: unknown) => void)[] = [];
    workItemDetail.mockImplementation(() => new Promise((r) => answers.push(r)));
    await act(async () => useWorkItemModal.getState().openDetail(of("/old") as never));
    await act(async () => useWorkItemModal.getState().openDetail(of("/new") as never));
    expect(answers).toHaveLength(2);
    const live = (base: string) => ({ ...of(base), title: `live${base}`, queryId: undefined });
    await act(async () => answers[0](live("/old")));
    expect(document.querySelector(".wi-dhead")?.textContent).not.toContain("live/old");
    await act(async () => answers[1](live("/new")));
    expect(document.querySelector(".wi-dhead")?.textContent).toContain("live/new");
  });

  it("shows the Jira type in tracker results and live detail for a direct reference", async () => {
    const bug = item({ provider: "jira", key: "PROJ-123", title: "Search result", type: "Bug" });
    workItemList.mockResolvedValue({ items: jiraRows(40), queries: [query], sessions: [], fetchedAt: query.fetchedAt, running: true });
    workItemSearch.mockResolvedValue({ items: [bug], errors: [], skipped: [] });
    await render();
    await act(async () => typeInto(host.querySelector<HTMLInputElement>(".wi-filter input")!, "PROJ-123"));
    await act(async () => host.querySelector<HTMLButtonElement>(".wi-search")!.click());
    expect(host.querySelector(".wi-remote .wi-jira-bug .codicon-bug")).not.toBeNull();

    const { item: reference } = resolveWorkItemRef({ provider: "jira", key: "PROJ-123" }, []);
    workItemDetail.mockResolvedValue({ ...bug, provider: undefined, type: "Epic" });
    await act(async () => useWorkItemModal.getState().openDetail(reference, { reference: true }));
    expect(document.querySelector(".wi-dhead .wi-jira-epic .codicon-zap")).not.toBeNull();
  });

  it("shows the neutral Jira type for a direct reference when live detail is unavailable", async () => {
    workItemList.mockResolvedValue({ items: [], queries: [query], sessions: [], fetchedAt: query.fetchedAt, running: false });
    await render();
    const { item: reference } = resolveWorkItemRef({ provider: "jira", key: "PROJ-123" }, []);
    await act(async () => useWorkItemModal.getState().openDetail(reference, { reference: true }));
    expect(document.querySelector(".wi-dhead .wi-jira-unknown .codicon-issues")).not.toBeNull();
    expect(document.querySelector(".wi-dref")?.textContent).toBe(t("wi.detail_ref_note", { name: "Jira" }));
  });

  it("does not offer the tracker search as usable while the workspace is stopped", async () => {
    workItemList.mockResolvedValue({ items: jiraRows(41), queries: [query], sessions: [], fetchedAt: "2026-08-26T09:00:00Z", running: false });
    await render();
    await act(async () => typeInto(host.querySelector<HTMLInputElement>(".wi-filter input")!, "1028"));
    expect(host.querySelector<HTMLButtonElement>(".wi-search")!.disabled).toBe(true);
    expect(text()).toContain(t("wi.search_stopped"));
  });

  // #1142: the box clears through its own button on every device, not the UA's search cancel.
  it("clears the filter with its × button and with Escape", async () => {
    const mixed = [...jiraRows(40), item({ id: "gh", key: "acme/web#45", title: "ログイン後に一覧が空になる" })];
    workItemList.mockResolvedValue({ items: mixed, queries: [query], sessions: [], fetchedAt: "2026-08-26T09:00:00Z", running: true });
    await render();
    const input = host.querySelector<HTMLInputElement>(".wi-filter input")!;
    expect(host.querySelector(".wi-filter .proj-filter-clear")).toBeNull(); // nothing to clear yet
    await act(async () => typeInto(input, "ログイン"));
    expect(rows()).toBe(1);
    await act(async () => host.querySelector<HTMLButtonElement>(".wi-filter .proj-filter-clear")!.click());
    expect(input.value).toBe("");
    expect(rows()).toBe(41);
    expect(host.querySelector(".wi-filter .proj-filter-clear")).toBeNull();

    await act(async () => typeInto(input, "ログイン"));
    await act(async () => input.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    expect(input.value).toBe("");
    expect(rows()).toBe(41);
  });

  it("returns focus to the filter only when the × was pressed from the keyboard", async () => {
    workItemList.mockResolvedValue({ items: jiraRows(41), queries: [query], sessions: [], fetchedAt: "2026-08-26T09:00:00Z", running: true });
    await render();
    const input = host.querySelector<HTMLInputElement>(".wi-filter input")!;
    const clear = () => host.querySelector<HTMLButtonElement>(".wi-filter .proj-filter-clear")!;

    // Enter / Space on a button fires a click with detail 0.
    await act(async () => typeInto(input, "x"));
    clear().focus();
    await act(async () => clear().dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 0 })));
    expect(input.value).toBe("");
    expect(document.activeElement).toBe(input);

    // A tap or mouse click (detail ≥ 1) must not focus the input: on a phone that pops the keyboard.
    await act(async () => typeInto(input, "x"));
    clear().focus();
    await act(async () => clear().dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 1 })));
    expect(input.value).toBe("");
    expect(document.activeElement).not.toBe(input);
  });

  it("drops the error of a tracker search that was still in flight when the filter was cleared", async () => {
    workItemList.mockResolvedValue({ items: jiraRows(41), queries: [query], sessions: [], fetchedAt: "2026-08-26T09:00:00Z", running: true });
    let fail!: (v: unknown) => void;
    workItemSearch.mockReturnValue(new Promise((res) => (fail = res)));
    await render();
    const input = host.querySelector<HTMLInputElement>(".wi-filter input")!;
    await act(async () => typeInto(input, "1028"));
    await act(async () => host.querySelector<HTMLButtonElement>(".wi-search")!.click());
    expect(workItemSearch).toHaveBeenCalledWith("1028");
    await act(async () => host.querySelector<HTMLButtonElement>(".wi-filter .proj-filter-clear")!.click());
    await act(async () => {
      fail({ error: "boom" });
      await Promise.resolve();
    });
    expect(host.querySelector(".wi-err")).toBeNull();
  });

  it("shows no filter box on a rail that is not crowded", async () => {
    workItemList.mockResolvedValue({ items: jiraRows(4), queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    expect(host.querySelector(".wi-filter")).toBeNull();
    expect(rows()).toBe(4);
  });

  it("defers to the start hub only when there is no working copy at all", async () => {
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    await openRow();
    // With nothing to choose, no options are offered and start hands straight over to the clone
    // path.
    expect(document.querySelector(".wi-sfield")).toBeNull();
    await act(async () => {
      detailStart().click();
    });
    expect(useLaunchTarget.getState().target).toBeNull();
    expect(useLaunchSeed.getState().workItem?.key).toBe("acme/web#45");
  });

  it("offers report in the detail modal only once started, swapping to the draft modal on press", async () => {
    useReposStore.setState({ repos: [{ name: "web", path: "/home/dev/repos/web" }] });
    workItemList.mockResolvedValue({
      items: [item(), item({ id: "2", key: "acme/web#46", title: "まだ誰も見ていない" })],
      queries: [query],
      sessions: [{ id: "l1", provider: "github", itemKey: "acme/web#45", sessionName: "sk7f3q9", repo: "web", branch: "feature/issue-45", createdAt: "" }],
      fetchedAt: "",
      running: true,
    });
    await render();
    // A row that was never started shows neither the report button nor the started section.
    await openRow(1);
    expect(document.querySelector(".wi-dstarted")).toBeNull();
    await act(async () => {
      [...document.querySelectorAll<HTMLButtonElement>(".wi-dmodal .ui-modal-foot button")][0].click();
    });

    await openRow(0);
    const started = document.querySelector(".wi-dstarted")!;
    expect(started.textContent).toContain("sk7f3q9");
    expect(started.textContent).toContain("feature/issue-45");
    const report = [...started.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      (b.textContent || "").includes(t("wi.report_title")),
    )!;
    await act(async () => report.click());
    // Never stack two: the detail modal closes and only the report one remains.
    expect(document.querySelector(".wi-dmodal")).toBeNull();
    expect(document.querySelector(".wi-rmodal")).not.toBeNull();
  });

  it("offers no report on a bitbucket item, since the control would always be refused once pressed", async () => {
    useReposStore.setState({ repos: [{ name: "web", path: "/home/dev/repos/web" }] });
    workItemList.mockResolvedValue({
      items: [item({ provider: "bitbucket", kind: "pr", key: "acme/web#45" })],
      queries: [query],
      sessions: [{ id: "l1", provider: "bitbucket", itemKey: "acme/web#45", sessionName: "sk7f3q9", repo: "web", branch: "", createdAt: "" }],
      fetchedAt: "",
      running: true,
    });
    await render();
    await openRow();
    expect(document.querySelector(".wi-dstarted")).not.toBeNull();
    expect(document.querySelector(".wi-dmodal")?.textContent).not.toContain(t("wi.report_title"));
  });

  // --- The saved query's source: three choices, so a segmented control instead of a select ---

  const openQueries = async () => {
    const gear = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.getAttribute("aria-label") === t("wi.queries"),
    )!;
    await act(async () => gear.click());
    return document.querySelector(".wi-qmodal")!;
  };

  it("renders the source as buttons, not a select (nothing to collapse, and options were unreadable in the dark theme)", async () => {
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    const modal = await openQueries();

    const segs = [...modal.querySelectorAll<HTMLButtonElement>(".wi-qform .ui-seg .seg-btn")];
    expect(segs.map((b) => b.textContent)).toEqual(["GitHub", "Jira", "Bitbucket", "GitLab", "Gitea / Forgejo"]);
    expect(segs.map((b) => b.getAttribute("aria-pressed"))).toEqual(["true", "false", "false", "false", "false"]);
    // The only select left is the default working copy; the source select is gone.
    expect(modal.querySelectorAll(".wi-qform select").length).toBe(1);

    await act(async () => segs[1].click());
    expect(segs.map((b) => b.getAttribute("aria-pressed"))).toEqual(["false", "true", "false", "false", "false"]);
    // The field swaps to the pressed source's default query (JQL), so the select's side effect
    // still works.
    const expr = [...modal.querySelectorAll<HTMLInputElement>(".wi-qform input")].pop()!;
    expect(expr.value).toContain("currentUser()");
  });

  it("prefills the GitHub default with a type qualifier", async () => {
    workItemList.mockResolvedValue({ items: [], queries: [], sessions: [], fetchedAt: "", running: true });
    await render();
    const modal = await openQueries();
    const expr = [...modal.querySelectorAll<HTMLInputElement>(".wi-qform input")].pop()!;
    // GitHub answers 422 to a search naming neither is:issue nor is:pull-request.
    expect(expr.value).toBe("is:open (is:issue OR is:pull-request) involves:@me");
    expect(modal.textContent).toContain(t("wi.query_gh_hint"));
    expect(t("wi.query_gh_hint")).toMatch(/is:issue/);
  });

  it("does not prefill the default over a query that is already saved", async () => {
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    const modal = await openQueries();
    const expr = [...modal.querySelectorAll<HTMLInputElement>(".wi-qform input")].pop()!;
    expect(expr.value).toBe("");
    expect(modal.textContent).toContain(query.query);
  });

  // --- The branch template's preview comes from the Agent's resolver (ADR 0103) ---

  const waitPreview = async () => {
    for (let i = 0; i < 3; i++) await act(async () => void (await new Promise((r) => setTimeout(r, 350))));
  };

  it("previews the template through the resolver, as typed, with the resolver's default as the placeholder", async () => {
    clientApiJSON.mockImplementation(async (_url: string, _m: string, body: { template: string }) => ({
      names: body.template === "{type}/{num}"
        ? [{ name: "feature/45", name_empty: false, kind: "feature" }, { name: "bugfix/123", name_empty: false, kind: "bugfix" }]
        : [{ name: "feature/45-fix-the-empty-list", name_empty: false, kind: "feature" }, { name: "fix/PROJ-123", name_empty: false, kind: "bugfix" }],
    }));
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    const modal = await openQueries();
    await waitPreview();
    const field = modal.querySelector<HTMLInputElement>(".wi-qbranch input")!;
    expect(field.placeholder).toBe("{prefix}{ref}-{slug}");
    expect(modal.querySelector(".wi-qbranch .wi-qhint")?.textContent).toContain("feature/45-fix-the-empty-list / fix/PROJ-123");
    const [url, , sent] = clientApiJSON.mock.calls.at(-1)!;
    expect(url).toBe("api/branch-rules/preview");
    expect((sent as { items: { type?: string }[] }).items[1].type).toBe("Bug");

    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, "{type}/{num}");
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await waitPreview();
    expect(modal.querySelector(".wi-qbranch .wi-qhint")?.textContent).toContain("feature/45 / bugfix/123");
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, "");
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
  });

  it("falls back to the Console's own rendering when the Agent has no resolver", async () => {
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    const modal = await openQueries();
    await waitPreview();
    expect(modal.querySelector<HTMLInputElement>(".wi-qbranch input")!.placeholder).toBe("feature/{key}");
    expect(modal.querySelector(".wi-qbranch .wi-qhint")?.textContent).toContain("feature/issue-45 / feature/PROJ-123");
  });

  // --- §80.23: a Bitbucket query is assembled, never typed ---

  /** Select Bitbucket and advance until the connection's repository list has arrived. */
  const openBitbucket = async () => {
    await render();
    const modal = await openQueries();
    const provs = [...modal.querySelectorAll<HTMLButtonElement>(".wi-qform .ui-seg .seg-btn")];
    await act(async () => provs[2].click());
    await act(async () => {
      await Promise.resolve();
    });
    return modal;
  };

  it("assembles Bitbucket from the connection list, so nobody types af's invented format", async () => {
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    bitbucketRepoList.mockResolvedValue({ repos: [{ full_name: "acme/web" }, { full_name: "acme/api" }] });
    const modal = await openBitbucket();

    // No free-text query field: the one text input is the label, and what to fetch is the three
    // checkboxes.
    expect(modal.querySelectorAll<HTMLInputElement>('.wi-qform input[type="text"], .wi-qform input:not([type])').length).toBe(1);
    expect(modal.querySelectorAll(".wi-qform .ui-seg").length).toBe(1); // the source only
    expect(modal.querySelectorAll('.wi-qchecks input[type="checkbox"]').length).toBe(3);

    // Choosing a target makes the string that will be saved visible as it is assembled.
    const target = modal.querySelectorAll<HTMLSelectElement>(".wi-qform select")[0];
    expect([...target.options].map((o) => o.value)).toEqual(["", "acme/api", "acme/web"]);
    await act(async () => selectInto(target, "acme/web"));
    expect(modal.querySelector(".wi-qfield code.wi-qquery")?.textContent).toBe('acme/web reviewers.uuid="@me"');

    // Adding saves that exact string; nobody typed the UUID or the leading target.
    await act(async () => [...modal.querySelectorAll<HTMLButtonElement>(".wi-qform button")].pop()!.click());
    expect(workItemQueryCreate).toHaveBeenCalledWith(
      expect.objectContaining({ provider: "bitbucket", query: 'acme/web reviewers.uuid="@me"' }),
    );
  });

  it("does not ask for a workspace-scoped target (my own PRs) when there is one candidate", async () => {
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    bitbucketRepoList.mockResolvedValue({ repos: [{ full_name: "acme/web" }, { full_name: "acme/api" }] });
    const modal = await openBitbucket();

    const checks = [...modal.querySelectorAll<HTMLInputElement>('.wi-qchecks input[type="checkbox"]')];
    await act(async () => checks[0].click()); // clear waiting-on-my-review
    await act(async () => checks[2].click()); // select my own PRs
    // There is only one workspace, so it is settled without being chosen.
    const target = modal.querySelectorAll<HTMLSelectElement>(".wi-qform select")[0];
    expect([...target.options].map((o) => o.value)).toEqual(["", "acme"]);
    expect(target.value).toBe("acme");
    expect(modal.querySelector(".wi-qfield code.wi-qquery")?.textContent).toBe("acme");
  });

  it("accepts several intents at once (the three are not exclusive), adding two queries in one go", async () => {
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    bitbucketRepoList.mockResolvedValue({ repos: [{ full_name: "acme/web" }] });
    const modal = await openBitbucket();

    const checks = [...modal.querySelectorAll<HTMLInputElement>('.wi-qchecks input[type="checkbox"]')];
    await act(async () => checks[2].click()); // waiting-on-my-review plus my own PRs
    // The target stays a repository, because a repository-scoped intent is still selected; af
    // folds it up to the workspace itself.
    expect([...modal.querySelectorAll(".wi-qfield code.wi-qquery")].map((c) => c.textContent)).toEqual([
      'acme/web reviewers.uuid="@me"',
      "acme",
    ]);
    // Adding several at once ignores the label, to avoid two rows with the same name.
    expect(modal.querySelector<HTMLInputElement>(".wi-qform input")?.disabled).toBe(true);

    await act(async () => [...modal.querySelectorAll<HTMLButtonElement>(".wi-qform button")].pop()!.click());
    expect(workItemQueryCreate).toHaveBeenCalledTimes(2);
    expect(workItemQueryCreate.mock.calls.map((c) => (c[0] as { query: string }).query)).toEqual([
      'acme/web reviewers.uuid="@me"',
      "acme",
    ]);
  });

  it("falls back to free text when the list cannot be fetched (stopped, not connected), never blocking in settings", async () => {
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    bitbucketRepoList.mockResolvedValue({ error: { code: "workspace_stopped" } });
    const modal = await openBitbucket();

    expect(modal.querySelectorAll(".wi-qchecks").length).toBe(0); // no assembly UI
    const expr = [...modal.querySelectorAll<HTMLInputElement>(".wi-qform input")].pop()!;
    expect(expr.placeholder).toContain("workspace/repo");
    expect(modal.textContent).toContain(t("wi.bb_list_failed"));
  });

  // --- #6297: a GitLab or Gitea / Forgejo query is assembled from the connected servers ---

  const openForge = async (name: string, forges: unknown[] | null, queries: object[] = []) => {
    workItemList.mockResolvedValue({ items: [item()], queries: [query, ...queries], sessions: [], fetchedAt: "", running: true });
    if (forges) clientApi.mockImplementation(async (url: string) => (url === "api/connections" ? { forges } : Promise.reject(new Error(url))));
    await render();
    const modal = await openQueries();
    await act(async () => [...modal.querySelectorAll<HTMLButtonElement>(".wi-qform .ui-seg .seg-btn")].find((b) => b.textContent === name)!.click());
    await act(async () => {
      await Promise.resolve();
    });
    return modal;
  };
  const server = (kind: string, host: string) => ({ kind, host, base_url: `https://${host}`, connected: true });
  const preview = (modal: Element) => [...modal.querySelectorAll(".wi-qfield code.wi-qquery")].map((c) => c.textContent);
  const addButton = (modal: Element) => [...modal.querySelectorAll<HTMLButtonElement>(".wi-qform button")].pop()!;

  it("assembles GitLab queries for the one connected server without asking for it", async () => {
    const modal = await openForge("GitLab", [server("gitlab", "gitlab.com"), server("gitea", "git.example")]);
    expect(preview(modal)).toEqual(["gitlab.com issues?scope=assigned_to_me", "gitlab.com merge_requests?scope=all&reviewer_username=@me"]);
    // Neither a server to choose nor a working copy: no session starts from a forge's item.
    expect(modal.querySelectorAll(".wi-qform select").length).toBe(0);
    expect(forgeRepoList).not.toHaveBeenCalled();
    await act(async () => addButton(modal).click());
    expect(workItemQueryCreate.mock.calls.map((c) => c[0])).toEqual([
      expect.objectContaining({ provider: "gitlab", query: "gitlab.com issues?scope=assigned_to_me", repoHint: "" }),
      expect.objectContaining({ provider: "gitlab", query: "gitlab.com merge_requests?scope=all&reviewer_username=@me", repoHint: "" }),
    ]);
  });

  it("asks for the server and the repository a Gitea query needs, and adds nothing until both are there", async () => {
    forgeRepoList.mockImplementation(async (h: string) => ({ repos: [{ full_name: h === "a.example" ? "acme/a" : "acme/b" }] }));
    const modal = await openForge("Gitea / Forgejo", [server("gitea", "a.example"), server("gitea", "b.example:3000"), server("gitlab", "gitlab.com")]);
    const selects = () => [...modal.querySelectorAll<HTMLSelectElement>(".wi-qform select")];
    expect([...selects()[0].options].map((o) => o.value)).toEqual(["", "a.example", "b.example:3000"]);
    expect(addButton(modal).disabled).toBe(true);
    await act(async () => selectInto(selects()[0], "a.example"));
    expect(preview(modal)).toEqual(["a.example issues?assigned=true", "a.example pulls?review_requested=true"]);

    const checks = [...modal.querySelectorAll<HTMLInputElement>('.wi-qchecks input[type="checkbox"]')];
    await act(async () => checks[4].click()); // the repository's pull requests
    expect(preview(modal)).toEqual([]);
    expect(addButton(modal).disabled).toBe(true);
    await act(async () => selectInto(selects()[1], "acme/a"));
    expect(preview(modal)).toContain("a.example/acme/a pulls");

    // Another server's repository is not this one's: the pick does not follow the server.
    await act(async () => selectInto(selects()[0], "b.example:3000"));
    expect([...selects()[1].options].map((o) => o.value)).toEqual(["", "acme/b"]);
    expect(preview(modal)).toEqual([]);
  });

  it("drops the repository when the server changes, even to one with a repository of the same path", async () => {
    forgeRepoList.mockResolvedValue({ repos: [{ full_name: "acme/web" }] });
    const modal = await openForge("Gitea / Forgejo", [server("gitea", "a.example"), server("gitea", "b.example")]);
    const selects = () => [...modal.querySelectorAll<HTMLSelectElement>(".wi-qform select")];
    const checks = [...modal.querySelectorAll<HTMLInputElement>('.wi-qchecks input[type="checkbox"]')];
    await act(async () => checks[3].click()); // the repository's issues
    await act(async () => selectInto(selects()[0], "a.example"));
    await act(async () => selectInto(selects()[1], "acme/web"));
    expect(preview(modal)).toContain("a.example/acme/web issues");
    await act(async () => selectInto(selects()[0], "b.example"));
    expect(selects()[1].value).toBe("");
    expect(preview(modal)).toEqual([]);
    expect(addButton(modal).disabled).toBe(true);
  });

  it("offers neither a field to type in nor an add while the servers are being read", async () => {
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    let answer: (v: unknown) => void = () => {};
    clientApi.mockImplementation((url: string) => (url === "api/connections" ? new Promise((r) => (answer = r)) : Promise.reject(new Error(url))));
    await render();
    const modal = await openQueries();
    const gitlab = [...modal.querySelectorAll<HTMLButtonElement>(".wi-qform .ui-seg .seg-btn")].find((b) => b.textContent === "GitLab")!;
    await act(async () => gitlab.click());
    expect(modal.textContent).toContain(t("wi.forge_loading"));
    expect(modal.textContent).not.toContain(t("wi.query_expr"));
    expect(addButton(modal).disabled).toBe(true);

    // One who chose to write keeps the field, and what is in it, when the servers arrive.
    await act(async () => [...modal.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("wi.bb_write_own"))!.click());
    const expr = () => [...modal.querySelectorAll<HTMLInputElement>(".wi-qform input")].pop()!;
    await act(async () => typeInto(expr(), "gitlab.com/acme/web issues"));
    await act(async () => answer({ forges: [server("gitlab", "gitlab.com")] }));
    expect(expr().value).toBe("gitlab.com/acme/web issues");
    expect(preview(modal)).toEqual([]);
  });

  describe("a half failed add", () => {
    const [mine, review] = ["gitlab.com issues?scope=assigned_to_me", "gitlab.com merge_requests?scope=all&reviewer_username=@me"];
    const saved = (id: string, q: string, over = {}) => ({ ...query, id, provider: "gitlab", label: q, query: q, ...over });
    const listed = (...queries: object[]) => ({ items: [], queries: [query, ...queries], sessions: [], fetchedAt: "", running: true });
    const sent = () => workItemQueryCreate.mock.calls.map((c) => (c[0] as { query: string }).query);
    const press = async (modal: Element) => {
      await act(async () => addButton(modal).click());
      await act(async () => {
        await Promise.resolve();
      });
    };

    it("re-reads the saved queries, and sends only what is missing on the next press", async () => {
      const modal = await openForge("GitLab", [server("gitlab", "gitlab.com")]);
      workItemQueryCreate.mockResolvedValueOnce(savedAs("n1")).mockRejectedValueOnce(new Error("network"));
      workItemList.mockResolvedValue(listed(saved("n1", mine)));
      await press(modal);
      expect([...modal.querySelectorAll(".wi-qrow")].some((r) => r.textContent?.includes(mine))).toBe(true);
      workItemQueryCreate.mockClear();
      await press(modal);
      expect(sent()).toEqual([review]);
    });

    it("sends no saved one again before the list has been read", async () => {
      const modal = await openForge("GitLab", [server("gitlab", "gitlab.com")]);
      workItemQueryCreate.mockResolvedValueOnce(savedAs("n1")).mockResolvedValueOnce(refusal);
      workItemList.mockReturnValue(new Promise(() => {}));
      await press(modal);
      workItemQueryCreate.mockClear();
      await press(modal);
      expect(sent()).toEqual([review]);
    });

    it.each([
      ["the network", () => Promise.reject(new Error("network"))],
      ["a gateway", () => Promise.resolve({ status: 504, res: { error: { code: "http_504", message: "504" } } })],
      ["a gateway with JSON of its own", () => Promise.resolve({ status: 504, res: { message: "gateway timeout" } })],
      ["a gateway with a JSON string", () => Promise.resolve({ status: 504, res: "gateway timeout" })],
      ["a gateway with an id of its own", () => Promise.resolve({ status: 504, res: { id: "req-1" } })],
    ])("waits for the list when %s lost the answer, and keeps the query that had been saved", async (_, lost) => {
      const modal = await openForge("GitLab", [server("gitlab", "gitlab.com")]);
      workItemQueryCreate.mockResolvedValueOnce(refusal).mockImplementationOnce(lost);
      let answer: (v: unknown) => void = () => {};
      workItemList.mockReturnValue(new Promise((r) => (answer = r)));
      await press(modal);
      expect(addButton(modal).disabled).toBe(true);
      expect(addButton(modal).textContent).toBe(t("wi.add_query"));
      await act(async () => answer(listed(saved("n2", review))));
      expect(addButton(modal).disabled).toBe(false);
      workItemQueryCreate.mockClear();
      await press(modal);
      expect(sent()).toEqual([mine]);
    });

    it.each([true, false])("keeps partial-add history through a failed list read (second query saved: %s)", async (secondSaved) => {
      const modal = await openForge("GitLab", [server("gitlab", "gitlab.com")]);
      workItemQueryCreate.mockResolvedValueOnce(savedAs("n1")).mockRejectedValueOnce(new Error("lost add answer"));
      workItemList.mockRejectedValueOnce(new Error("lost list answer"));
      await press(modal);
      expect(addButton(modal).textContent).toBe(t("wi.query_reload"));
      expect(sent()).toEqual([mine, review]);

      const rows = [saved("n1", mine)];
      if (secondSaved) rows.push(saved("n2", review));
      workItemList.mockResolvedValue(listed(...rows));
      await press(modal);
      expect(addButton(modal).textContent).toBe(t("wi.add_query"));
      expect(preview(modal)).toEqual([mine, review]);
      expect(sent()).toEqual([mine, review]);

      await press(modal);
      expect(sent()).toEqual(secondSaved ? [mine, review] : [mine, review, review]);
    });

    it("sends a single query no second time when the list shows it was saved", async () => {
      const modal = await openForge("GitLab", [server("gitlab", "gitlab.com")]);
      await act(async () => [...modal.querySelectorAll<HTMLInputElement>('.wi-qchecks input[type="checkbox"]')].find((c) => c.checked)!.click());
      expect(preview(modal)).toEqual([review]);
      workItemQueryCreate.mockRejectedValueOnce(new Error("network"));
      workItemList.mockResolvedValue(listed(saved("n1", review)));
      await press(modal);
      expect(sent()).toEqual([review]);
      await press(modal);
      expect(sent()).toEqual([review]);
      // That finished the add; the next one is a new one.
      await press(modal);
      expect(sent()).toEqual([review, review]);
    });

    const labelField = (modal: Element) => modal.querySelector<HTMLInputElement>(".wi-qform label input")!;
    const oneIntent = async (modal: Element) =>
      act(async () => [...modal.querySelectorAll<HTMLInputElement>('.wi-qchecks input[type="checkbox"]')].find((c) => c.checked)!.click());

    it("requires a successful list read before adding with a changed label after a lost answer", async () => {
      const modal = await openForge("GitLab", [server("gitlab", "gitlab.com")]);
      await oneIntent(modal);
      await act(async () => typeInto(labelField(modal), "A"));
      workItemQueryCreate.mockRejectedValueOnce(new Error("lost add answer"));
      workItemList.mockRejectedValueOnce(new Error("lost list answer"));
      await press(modal);
      expect(labelField(modal).value).toBe("A");

      const listedLabels = () => [...modal.querySelectorAll(".wi-qlabel")].map((row) => row.lastChild?.textContent);
      const checkedIntent = modal.querySelector<HTMLInputElement>('.wi-qchecks input[type="checkbox"]:checked')!;
      await act(async () => checkedIntent.click());
      expect(preview(modal)).toEqual([]);
      expect(addButton(modal).disabled).toBe(false);
      workItemList.mockResolvedValueOnce({ error: { code: "unavailable", message: "Try again" } });
      await press(modal);
      expect(addButton(modal).textContent).toBe(t("wi.query_reload"));
      expect(listedLabels()).toEqual([query.label]);
      expect([...document.querySelectorAll(".ui-toast-msg")].map((toast) => toast.textContent)).toContain(t("wi.load_failed"));
      expect(sent()).toEqual([review]);

      await act(async () => checkedIntent.click());
      await act(async () => typeInto(labelField(modal), "B"));
      workItemList.mockResolvedValue(listed(saved("n1", review, { label: "A" })));
      await press(modal);
      expect(addButton(modal).textContent).toBe(t("wi.add_query"));
      expect(listedLabels()).toEqual([query.label, "A"]);
      expect(labelField(modal).value).toBe("B");
      expect(sent()).toEqual([review]);

      // The preceding read put A in the new baseline. It cannot satisfy the unlabeled add.
      await act(async () => typeInto(labelField(modal), ""));
      workItemQueryCreate.mockRejectedValueOnce(new Error("lost add answer"));
      await press(modal);
      workItemQueryCreate.mockResolvedValueOnce(savedAs("n2"));
      await press(modal);
      expect(workItemQueryCreate.mock.calls.map((c) => (c[0] as { label: string }).label)).toEqual(["A", "", ""]);
    });

    it("adds a query again, with its new label, when the label changed after a lost answer", async () => {
      const modal = await openForge("GitLab", [server("gitlab", "gitlab.com")]);
      await oneIntent(modal);
      await act(async () => typeInto(labelField(modal), "A"));
      workItemQueryCreate.mockRejectedValueOnce(new Error("network"));
      workItemList.mockResolvedValue(listed(saved("n1", review, { label: "A" })));
      await press(modal);
      expect(sent()).toEqual([review]);
      await act(async () => typeInto(labelField(modal), "B"));
      workItemQueryCreate.mockResolvedValueOnce(savedAs("n2"));
      await press(modal);
      expect(workItemQueryCreate.mock.calls.map((c) => (c[0] as { label: string }).label)).toEqual(["A", "B"]);
      expect(labelField(modal).value).toBe("");
    });

    // The add of label A went through, but its row is not in the list yet; the add of label B then
    // fails, and A's row arrives with the read that failure starts.
    const lateRow = async (second: string, hint?: (modal: Element) => Promise<void>) => {
      const modal = await openForge("GitLab", [server("gitlab", "gitlab.com")]);
      await oneIntent(modal);
      await act(async () => typeInto(labelField(modal), "A"));
      workItemQueryCreate.mockResolvedValueOnce(savedAs("n1"));
      await press(modal);
      await act(async () => typeInto(labelField(modal), second));
      await hint?.(modal);
      workItemQueryCreate.mockRejectedValueOnce(new Error("network"));
      workItemList.mockResolvedValue(listed(saved("n1", review, { label: "A" })));
      await press(modal);
      workItemQueryCreate.mockResolvedValueOnce(savedAs("n2"));
      await press(modal);
      return modal;
    };

    it("does not take a row another add wrote with another label for its own", async () => {
      const modal = await lateRow("B");
      expect(workItemQueryCreate.mock.calls.map((c) => (c[0] as { label: string }).label)).toEqual(["A", "B", "B"]);
      expect(labelField(modal).value).toBe("");
    });

    it("does not take a row another add wrote with a label for one sent without a label", async () => {
      const modal = await lateRow("");
      expect(workItemQueryCreate.mock.calls.map((c) => (c[0] as { label: string }).label)).toEqual(["A", "", ""]);
      expect(labelField(modal).value).toBe("");
    });

    it("still takes a row the server labelled itself, for a press sent without a label", async () => {
      const modal = await openForge("GitLab", [server("gitlab", "gitlab.com")]);
      await oneIntent(modal);
      workItemQueryCreate.mockRejectedValueOnce(new Error("network"));
      workItemList.mockResolvedValue(listed(saved("n1", review)));
      await press(modal);
      await press(modal);
      expect(sent()).toEqual([review]);
      expect(labelField(modal).value).toBe("");
    });

    it("still counts a press with the same label as the repeat", async () => {
      const modal = await openForge("GitLab", [server("gitlab", "gitlab.com")]);
      await oneIntent(modal);
      await act(async () => typeInto(labelField(modal), "A"));
      workItemQueryCreate.mockRejectedValueOnce(new Error("network"));
      workItemList.mockResolvedValue(listed(saved("n1", review, { label: "A" })));
      await press(modal);
      await act(async () => typeInto(labelField(modal), " A "));
      await press(modal);
      expect(sent()).toEqual([review]);
      expect(labelField(modal).value).toBe("");
    });

    it("adds a query again, with its new working copy, when that changed after a lost answer", async () => {
      useReposStore.setState({ repos: [{ name: "web", path: "/home/dev/repos/web" }, { name: "api", path: "/home/dev/repos/api" }] } as never);
      workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
      await render();
      const modal = await openQueries();
      const select = () => [...modal.querySelectorAll<HTMLSelectElement>(".wi-qform select")].pop()!;
      const expr = [...modal.querySelectorAll<HTMLInputElement>(".wi-qform input")].pop()!;
      await act(async () => typeInto(expr, "is:open assignee:@me"));
      await act(async () => selectInto(select(), "web"));
      workItemQueryCreate.mockRejectedValueOnce(new Error("network"));
      workItemList.mockResolvedValue(listed({ ...query, id: "n1", provider: "github", query: "is:open assignee:@me", repoHint: "web" }));
      await press(modal);
      await act(async () => selectInto(select(), "api"));
      workItemQueryCreate.mockResolvedValueOnce(savedAs("n2"));
      await press(modal);
      expect(workItemQueryCreate.mock.calls.map((c) => (c[0] as { repoHint: string }).repoHint)).toEqual(["web", "api"]);
    });

    describe("on GitHub, typed in", () => {
      const row = (id: string, q: string, over = {}) => ({ ...query, id, provider: "github", label: q, query: q, repoHint: "", ...over });
      const open = async () => {
        useReposStore.setState({ repos: [{ name: "web", path: "/home/dev/repos/web" }, { name: "api", path: "/home/dev/repos/api" }] } as never);
        workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
        await render();
        const modal = await openQueries();
        const field = () => [...modal.querySelectorAll<HTMLInputElement>(".wi-qform input")].pop()!;
        const hint = (v: string) => act(async () => selectInto([...modal.querySelectorAll<HTMLSelectElement>(".wi-qform select")].pop()!, v));
        return { modal, field, hint };
      };
      const listing = (...rows: object[]) => ({ items: [item()], queries: [query, ...rows], sessions: [], fetchedAt: "", running: true });
      const calls = () => workItemQueryCreate.mock.calls.map((c) => c[0] as { label: string; query: string; repoHint: string });

      it("does not mistake another query's label equal to its text for a row another add wrote", async () => {
        const { modal, field } = await open();
        await act(async () => typeInto(field(), "is:open"));
        await act(async () => typeInto(labelField(modal), "Q"));
        workItemQueryCreate.mockResolvedValueOnce(savedAs("n1"));
        await press(modal);
        await act(async () => typeInto(field(), "Q"));
        workItemQueryCreate.mockRejectedValueOnce(new Error("network"));
        // The server saved the second add; it filled in the empty label with the query text.
        workItemList.mockResolvedValue(listing(row("n1", "is:open", { label: "Q" }), row("n2", "Q")));
        await press(modal);
        await press(modal);
        expect(calls().map((c) => c.query)).toEqual(["is:open", "Q"]);
        expect(field().value).toBe("");
      });

      it("does not send a query twice when an earlier add of it with the same text as its label is already listed", async () => {
        const { modal, field } = await open();
        await act(async () => typeInto(field(), "Q"));
        await act(async () => typeInto(labelField(modal), "Q"));
        workItemQueryCreate.mockResolvedValueOnce(savedAs("n1"));
        workItemList.mockResolvedValue(listing(row("n1", "Q")));
        await press(modal);
        await act(async () => typeInto(field(), "Q"));
        workItemQueryCreate.mockRejectedValueOnce(new Error("network"));
        // The second add was saved, and the server labelled it with the query text, as the first.
        workItemList.mockResolvedValue(listing(row("n1", "Q"), row("n2", "Q")));
        await press(modal);
        await press(modal);
        expect(calls().map((c) => c.label)).toEqual(["Q", ""]);
        expect(field().value).toBe("");
      });

      it("sends a query again when the row that turned up carries another working copy", async () => {
        const { modal, field, hint } = await open();
        await act(async () => typeInto(field(), "is:open"));
        await hint("web");
        workItemQueryCreate.mockResolvedValueOnce(savedAs("n1"));
        await press(modal);
        await act(async () => typeInto(field(), "is:open"));
        await hint("api");
        workItemQueryCreate.mockRejectedValueOnce(new Error("network"));
        workItemList.mockResolvedValue(listing(row("n1", "is:open", { repoHint: "web" })));
        await press(modal);
        workItemQueryCreate.mockResolvedValueOnce(savedAs("n2"));
        await press(modal);
        expect(calls().map((c) => c.repoHint)).toEqual(["web", "api", "api"]);
      });

      it("does not send a query again when the row that turned up carries its working copy", async () => {
        const { modal, field, hint } = await open();
        await act(async () => typeInto(field(), "is:open"));
        await hint("api");
        workItemQueryCreate.mockRejectedValueOnce(new Error("network"));
        workItemList.mockResolvedValue(listing(row("n1", "is:open", { repoHint: "api" })));
        await press(modal);
        await press(modal);
        expect(calls().map((c) => c.repoHint)).toEqual(["api"]);
        expect(field().value).toBe("");
      });
    });

    it("saves again one deleted since, though the list still shows it", async () => {
      const modal = await openForge("GitLab", [server("gitlab", "gitlab.com")]);
      workItemQueryCreate.mockResolvedValueOnce(savedAs("n1")).mockResolvedValueOnce(refusal);
      workItemList.mockResolvedValue(listed(saved("n1", mine)));
      await press(modal);
      workItemList.mockReturnValue(new Promise(() => {}));
      workItemQueryDelete.mockResolvedValue({ ok: true });
      const row = [...modal.querySelectorAll(".wi-qrow")].find((r) => r.textContent?.includes(mine))!;
      await act(async () => [...row.querySelectorAll<HTMLButtonElement>("button")].pop()!.click());
      await act(async () => [...document.querySelectorAll<HTMLButtonElement>(".ui-confirm-actions button")].find((b) => b.textContent === t("common.delete"))!.click());
      expect(workItemQueryDelete).toHaveBeenCalledWith("n1");
      workItemQueryCreate.mockClear();
      await press(modal);
      expect(sent()).toEqual([mine, review]);
    });

    it("does not take a query that was there before, switched off, for one it saved", async () => {
      const modal = await openForge("GitLab", [server("gitlab", "gitlab.com")], [saved("off", mine, { enabled: false })]);
      await press(modal);
      expect(sent()).toEqual([mine, review]);
    });
  });

  it("falls back to free text when no server can be listed, and says why", async () => {
    const modal = await openForge("GitLab", null);
    expect(modal.querySelectorAll(".wi-qchecks").length).toBe(0);
    const expr = [...modal.querySelectorAll<HTMLInputElement>(".wi-qform input")].pop()!;
    expect(expr.placeholder).toBe("gitlab.com issues?scope=assigned_to_me");
    expect(modal.textContent).toContain(t("wi.forge_none", { name: "GitLab" }));
    await act(async () => typeInto(expr, "gitlab.com issues?scope=all&labels=bug"));
    await act(async () => addButton(modal).click());
    expect(workItemQueryCreate).toHaveBeenCalledWith(expect.objectContaining({ provider: "gitlab", query: "gitlab.com issues?scope=all&labels=bug" }));
  });

  it("starts a hand-written forge query from the assembled one, and goes back", async () => {
    const modal = await openForge("GitLab", [server("gitlab", "gitlab.com")]);
    const press = (label: string) => act(async () => [...modal.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === label)!.click());
    await press(t("wi.bb_write_own"));
    expect([...modal.querySelectorAll<HTMLInputElement>(".wi-qform input")].pop()!.value).toBe("gitlab.com issues?scope=assigned_to_me");
    expect(modal.textContent).not.toContain(t("wi.forge_none", { name: "GitLab" }));
    await press(t("wi.bb_pick_list"));
    expect(modal.querySelectorAll(".wi-qchecks").length).toBe(1);
  });

  // A cached forge issue is read live, which a GitHub one is not.
  it("lists a forge's rows by their short key and reads one live when it is opened", async () => {
    const issue = { provider: "gitlab", key: "gitlab.com/grp/sub/web#7", url: "https://gitlab.com/grp/sub/web/-/issues/7", repo: "gitlab.com/grp/sub/web" };
    const mr = { id: "2", provider: "gitlab", kind: "pr", key: "gitlab.com/grp/sub/web!8", url: "https://gitlab.com/grp/sub/web/-/merge_requests/8", repo: "gitlab.com/grp/sub/web" };
    workItemList.mockResolvedValue({ items: [item(issue), item(mr)], queries: [query], sessions: [], fetchedAt: "", running: true });
    workItemDetail.mockResolvedValue({ ...issue, kind: "issue", title: "live title", state: "open", labels: [], labelColors: {} });
    await render();
    expect([...host.querySelectorAll(".wi-key")].map((k) => k.textContent).sort()).toEqual(["!8", "#7"]);
    const at = [...host.querySelectorAll(".wi-key")].findIndex((k) => k.textContent === "#7");
    expect(host.querySelectorAll(".wi-row")[at].getAttribute("aria-label")).toContain(t("wi.state_open"));
    workItemList.mockClear();
    await openRow(at);
    expect(workItemDetail).toHaveBeenCalledWith({ provider: "gitlab", key: issue.key, kind: "issue" });
    expect(workItemList).toHaveBeenCalledTimes(1); // the rail follows the read it was just written from
    const panel = document.querySelector(".wi-dmodal")!;
    expect(panel.querySelector(".wi-dtitle")?.textContent).toBe("live title");
    expect(panel.textContent).toContain(t("wi.detail_live_fresh_ref", { name: "GitLab" }));
    expect(panel.querySelector(".wi-dstart")).toBeNull();
  });
});

// The pull request panel (docs/log/80 §80.24). A PR row is opened to decide whether to pick the
// review up, so what it must get right is: read the pull request again on open, say plainly
// which of the two copies is on screen, and put "go to the provider" — not "start a session" —
// under the main button.
describe("WorkItemDetailModal — a pull request", () => {
  const pr = () =>
    item({ id: "pr1", kind: "pr", key: "acme/web#518", title: "埋め込みシェルを出す", url: "https://github.com/acme/web/pull/518" });
  const detail = {
    provider: "github",
    key: "acme/web#518",
    kind: "pr",
    title: "埋め込みシェルを出す",
    state: "open",
    url: "https://github.com/acme/web/pull/518",
    author: "taro",
    assignee: "",
    labels: [],
    repo: "acme/web",
    updatedAt: "2026-09-11T01:00:00Z",
    draft: false,
    merged: false,
    mergeable: "conflict",
    baseBranch: "develop",
    headBranch: "feature/x",
    additions: 120,
    deletions: 30,
    changedFiles: 7,
    comments: 5,
    reviews: [{ name: "hanako", state: "approved" }],
    checks: { state: "failure", total: 8, failed: 1, pending: 0 },
  };

  const openPR = async () => {
    workItemList.mockResolvedValue({ items: [pr()], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    await openRow();
    return document.querySelector(".wi-dmodal")!;
  };

  it("reads the pull request again and shows what the cached row cannot carry", async () => {
    workItemDetail.mockResolvedValue(detail);
    const modal = await openPR();

    expect(workItemDetail).toHaveBeenCalledWith({ provider: "github", key: "acme/web#518", kind: "pr" });
    expect(modal.textContent).toContain(t("wi.detail_live_fresh"));
    expect(modal.textContent).toContain("develop");
    expect(modal.textContent).toContain("feature/x");
    expect(modal.textContent).toContain(t("wi.detail_merge_conflict"));
    expect(modal.textContent).toContain(t("wi.detail_checks_failed", { failed: 1, total: 8 }));
    expect(modal.querySelector(".wi-dreview.approved")?.textContent).toContain("hanako");
    // The main button goes to the provider; the ticket's own page is where the diff and the
    // review thread live, and af holds neither.
    const main = modal.querySelector<HTMLAnchorElement>(".ui-modal-foot a.wi-dopen")!;
    expect(main.href).toBe("https://github.com/acme/web/pull/518");
    expect(main.textContent).toContain("GitHub");
    // Starting a session is still reachable, one fold away.
    const fold = modal.querySelector<HTMLDetailsElement>("details.wi-dfold")!;
    expect(fold.open).toBe(false);
    expect(fold.textContent).toContain(t("wi.detail_start_head_pr"));
  });

  it("draws the main button disabled when neither copy carries the pull request's page", async () => {
    workItemDetail.mockResolvedValue({ ...detail, url: "https://evil.example/acme/web/pull/518" });
    workItemList.mockResolvedValue({ items: [{ ...pr(), url: "https://evil.example/x" }], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    await openRow();
    const modal = document.querySelector(".wi-dmodal")!;
    expect(modal.querySelector("a.wi-dopen")).toBeNull();
    expect(modal.querySelector("a[href*='evil']")).toBeNull();
    const main = [...modal.querySelectorAll<HTMLButtonElement>(".ui-modal-foot button")].find((b) => b.textContent?.includes("GitHub"));
    expect(main?.disabled).toBe(true);
  });

  it("keeps the row's page when the live read answers with another repository's (a transfer or rename)", async () => {
    workItemDetail.mockResolvedValue({ ...detail, url: "https://github.com/new-org/web/pull/518" });
    const modal = await openPR();
    expect(modal.querySelector<HTMLAnchorElement>(".ui-modal-foot a.wi-dopen")?.href).toBe("https://github.com/acme/web/pull/518");
  });

  it("reserves the live-only rows while the read is running, then fills them in place (#2631)", async () => {
    let release: (v: unknown) => void = () => {};
    workItemDetail.mockImplementationOnce(() => new Promise((r) => (release = r)));
    const modal = await openPR();

    const labels = (m: Element) => [...m.querySelectorAll(".wi-dfacts dt")].map((e) => e.textContent);
    const live = [t("wi.detail_author"), t("wi.detail_branches"), t("wi.detail_merge"), t("wi.detail_diff"), t("wi.detail_checks")];
    for (const l of live) expect(labels(modal)).toContain(l);
    expect(modal.querySelectorAll(".wi-dfacts dd .wi-dskel").length).toBe(live.length);
    // Placeholders are decoration: the status line is what is announced.
    expect(modal.querySelector(".wi-dfacts dd .wi-dskel")?.closest("dd")?.getAttribute("aria-hidden")).toBe("true");
    expect(modal.querySelector(".wi-dlive")?.getAttribute("role")).toBe("status");

    await act(async () => release(detail));
    expect(modal.querySelectorAll(".wi-dskel").length).toBe(0);
    for (const l of live) expect(labels(modal)).toContain(l);
    expect(modal.textContent).toContain("feature/x");
  });

  it("keeps the diff and CI rows' room when the answer has neither (#2631)", async () => {
    let release: (v: unknown) => void = () => {};
    workItemDetail.mockImplementationOnce(() => new Promise((r) => (release = r)));
    const modal = await openPR();
    const dts = () => [...modal.querySelectorAll(".wi-dfacts dt")].map((e) => e.textContent);
    const from = (l: (string | null)[]) => l.slice(l.indexOf(t("wi.detail_branches")), l.indexOf(t("wi.detail_branches")) + 4);
    await act(async () => release({ ...detail, additions: 0, deletions: 0, changedFiles: 0, checks: { state: "", total: 0, failed: 0, pending: 0 }, reviews: [], comments: 0 }));
    expect(modal.querySelector(".wi-dskel")).toBeNull();
    // Branches and merge are real; the empty diff and CI keep a blank row each.
    expect(from(dts())).toEqual([t("wi.detail_branches"), t("wi.detail_merge"), "\u00a0", "\u00a0"]);
  });

  it("keeps the cached row and says so when the workspace is stopped (it is never started for a panel)", async () => {
    workItemDetail.mockResolvedValue({ error: { code: "workspace_stopped" } });
    const modal = await openPR();

    expect(modal.textContent).toContain(t("wi.detail_live_stopped"));
    expect(modal.textContent).toContain("埋め込みシェルを出す"); // the cached row is still drawn
    expect(modal.querySelector(".wi-dbranches")).toBeNull(); // and nothing is invented for it
  });

  it("says a failed read is a failed read, and offers to try again", async () => {
    workItemDetail.mockResolvedValue({ error: { code: "provider_error", message: "github rate limit reached" } });
    const modal = await openPR();

    expect(modal.textContent).toContain(t("wi.detail_live_failed"));
    const retry = [...modal.querySelectorAll<HTMLButtonElement>("button.linklike")].pop()!;
    workItemDetail.mockResolvedValue(detail);
    await act(async () => retry.click());
    expect(workItemDetail).toHaveBeenCalledTimes(2);
    expect(modal.textContent).toContain(t("wi.detail_live_fresh"));
  });

  it("does not read an issue live — its cached row already says everything the panel shows", async () => {
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    await openRow();
    expect(workItemDetail).not.toHaveBeenCalled();
    // And its main button is still start, not a link.
    expect(document.querySelector(".wi-dmodal .ui-modal-foot a.wi-dopen")).toBeNull();
    expect(detailStart().textContent).toContain(t("wi.start"));
  });

  // The button is a REVIEW button: it checks the PR's own head branch out in the new worktree
  // (the same existingBranch mechanism the SCM view's "work on this branch" uses) instead of
  // cutting a new one from a template, and the seeded prompt asks for a review, not a plan.
  it("checks the pull request's head branch out and seeds a review prompt", async () => {
    useReposStore.setState({ repos: [{ name: "web", path: "/home/dev/repos/web" }] });
    workItemDetail.mockResolvedValue(detail);
    const modal = await openPR();

    const start = [...modal.querySelectorAll<HTMLButtonElement>(".wi-dfold button")].find((b) =>
      b.textContent?.includes(t("wi.start_review")),
    )!;
    await act(async () => start.click());

    expect(useLaunchTarget.getState().target?.name).toBe("web");
    expect(useLaunchTarget.getState().existingBranch).toBe("feature/x");
    expect(useLaunchTarget.getState().inPlace).toBe(false);
    const seed = useLaunchSeed.getState();
    // The launch records that its row is a pull request (#5062); useStartWork sends it as it is.
    expect(seed.workItem?.kind).toBe("pull_request");
    expect(seed.prompt).toContain(t("wi.prompt_review"));
    expect(seed.prompt).toContain(t("wi.prompt_review_branch", { branch: "feature/x" }));
    expect(seed.prompt).not.toContain(t("wi.prompt_investigate"));
  });

  // Left at "new worktree" (the initial default), "start" would try to check the review branch
  // out a second time — git refuses (one working copy per branch) and the failure would only
  // surface after a round trip through the Agent. So when a working copy already has it, the
  // picker defaults straight there instead, with no manual selection needed.
  it("defaults to an existing working copy that already has the review branch", async () => {
    useReposStore.setState({
      repos: [
        { name: "web", path: "/home/dev/repos/web" },
        { name: "web@wip-old", path: "/home/dev/repos/web@wip-old", worktree: true, parent: "web", branch: "chore/unrelated" },
        { name: "web@wip-abc", path: "/home/dev/repos/web@wip-abc", worktree: true, parent: "web", branch: "feature/x" },
      ],
    });
    workItemDetail.mockResolvedValue(detail);
    const modal = await openPR();

    const where = [...modal.querySelectorAll<HTMLSelectElement>(".wi-sfield select")][1];
    expect(where.value).toBe("web@wip-abc"); // picked automatically, not "new worktree"

    const start = [...modal.querySelectorAll<HTMLButtonElement>(".wi-dfold button")].find((b) =>
      b.textContent?.includes(t("wi.start_review")),
    )!;
    await act(async () => start.click());

    expect(useLaunchTarget.getState().target?.name).toBe("web@wip-abc");
    expect(useLaunchTarget.getState().existingBranch).toBe("");
    expect(useLaunchTarget.getState().inPlace).toBe(true);
  });

  // An existing copy is picked by hand from the dropdown — it must not be silently switched to
  // the PR's branch out from under the user (docs/log/80 §80.24.4).
  it("does not force the PR's branch onto a working copy the user picked directly", async () => {
    useReposStore.setState({
      repos: [
        { name: "web", path: "/home/dev/repos/web" },
        { name: "web@wip-abc", path: "/home/dev/repos/web@wip-abc", worktree: true, parent: "web", branch: "feature/x" },
      ],
    });
    workItemDetail.mockResolvedValue(detail);
    const modal = await openPR();

    const where = [...modal.querySelectorAll<HTMLSelectElement>(".wi-sfield select")][1];
    await act(async () => {
      where.value = "web@wip-abc";
      where.dispatchEvent(new Event("change", { bubbles: true }));
    });
    const start = [...modal.querySelectorAll<HTMLButtonElement>(".wi-dfold button")].find((b) =>
      b.textContent?.includes(t("wi.start_review")),
    )!;
    await act(async () => start.click());

    expect(useLaunchTarget.getState().target?.name).toBe("web@wip-abc");
    expect(useLaunchTarget.getState().existingBranch).toBe("");
    expect(useLaunchTarget.getState().inPlace).toBe(true);
  });
});

// Merging a GitHub pull request from the panel (ADR 0061, 2026-10-25 note on #2632). The button is
// a write against GitHub, so what is pinned is when it is NOT there: Bitbucket, a connection that
// cannot merge, and any state GitHub would refuse — plus that a press sends the SHA the panel
// displayed, only after a confirm that names what will be merged.
describe("WorkItemDetailModal — merging a GitHub pull request", () => {
  const SHA = "0123456789abcdef0123456789abcdef01234567";
  const pr = (over: Record<string, unknown> = {}) =>
    item({ id: "pr1", kind: "pr", key: "acme/web#518", title: "埋め込みシェルを出す", url: "https://github.com/acme/web/pull/518", ...over });
  const mergeable = {
    provider: "github",
    key: "acme/web#518",
    kind: "pr",
    title: "埋め込みシェルを出す",
    state: "open",
    url: "https://github.com/acme/web/pull/518",
    author: "taro",
    assignee: "",
    labels: [],
    repo: "acme/web",
    updatedAt: "2026-09-11T01:00:00Z",
    draft: false,
    merged: false,
    mergeable: "clean",
    baseBranch: "develop",
    headBranch: "feature/x",
    additions: 1,
    deletions: 1,
    changedFiles: 1,
    comments: 0,
    reviews: [],
    checks: { state: "success", total: 2, failed: 0, pending: 0 },
    headSha: SHA,
    mergeableState: "clean",
    mergeMethods: ["merge", "squash"],
    defaultMergeMethod: "merge",
    canMerge: true,
  };
  const open = async (row = pr()) => {
    workItemList.mockResolvedValue({ items: [row], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    await openRow();
    return document.querySelector(".wi-dmodal")!;
  };
  const footer = (m: Element) => m.querySelector(".ui-modal-foot")!;
  /** The visible Merge button; the invisible placeholder that holds its room is not it. */
  const mergeBtn = (m: Element) =>
    [...footer(m).querySelectorAll<HTMLButtonElement>("button:not(.wi-dmergehold)")].find((b) => b.textContent?.includes(t("wi.merge")) && !b.textContent.includes(t("common.cancel")));
  const dialog = () => document.querySelector(".confirm");
  const confirmBtn = () => document.querySelector<HTMLButtonElement>(".confirm-actions button[data-autofocus]")!;
  const settle = async () => {
    for (let i = 0; i < 4; i++) await act(async () => { await Promise.resolve(); });
  };

  it("draws an enabled Merge button when GitHub says the merge would succeed", async () => {
    workItemDetail.mockResolvedValue(mergeable);
    const modal = await open();
    expect(mergeBtn(modal)?.disabled).toBe(false);
    expect(footer(modal).querySelector(".wi-dmergewhy")).toBeNull();
  });

  it("opens a dialog naming the pull request, base ← head and the method, and merges nothing until confirmed", async () => {
    workItemDetail.mockResolvedValue(mergeable);
    const modal = await open();
    await act(async () => mergeBtn(modal)!.click());
    expect(workItemMerge).not.toHaveBeenCalled();
    const d = dialog()!;
    expect(d.textContent).toContain("acme/web#518");
    expect(d.textContent).toContain("埋め込みシェルを出す");
    const codes = [...d.querySelectorAll(".wi-dbranches code")].map((c) => c.textContent);
    expect(codes).toEqual(["develop", "feature/x"]);
    const sel = d.querySelector<HTMLSelectElement>("select")!;
    expect([...sel.options].map((o) => o.value)).toEqual(["merge", "squash"]);
    expect(sel.value).toBe("merge"); // the Agent's default
    expect(d.textContent).toContain(SHA.slice(0, 7));
  });

  it("sends the displayed head SHA and the chosen method, then re-reads the pull request", async () => {
    workItemDetail.mockResolvedValue(mergeable);
    workItemMerge.mockResolvedValue({ merged: true, sha: "feedface" });
    const modal = await open();
    await act(async () => mergeBtn(modal)!.click());
    const sel = dialog()!.querySelector<HTMLSelectElement>("select")!;
    await act(async () => {
      sel.value = "squash";
      sel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    workItemDetail.mockResolvedValue({ ...mergeable, state: "done", merged: true });
    await act(async () => confirmBtn().click());
    await settle();
    expect(workItemMerge).toHaveBeenCalledWith({ provider: "github", key: "acme/web#518", sha: SHA, method: "squash" });
    expect(dialog()).toBeNull();
    expect(workItemDetail).toHaveBeenCalledTimes(2); // the read after the merge
    expect(modal.textContent).toContain(t("wi.detail_merge_merged"));
    expect(footer(modal).querySelector(".wi-dmergewhy")?.textContent).toBe(t("wi.merge_done"));
    expect(mergeBtn(modal)).toBeUndefined(); // merged: nothing left to press
  });

  it("refuses a moved pull request: says nothing was merged and shows the latest", async () => {
    workItemDetail.mockResolvedValue(mergeable);
    workItemMerge.mockResolvedValue({ error: { code: "head_changed", message: "moved" } });
    const modal = await open();
    await act(async () => mergeBtn(modal)!.click());
    workItemDetail.mockResolvedValue({ ...mergeable, headSha: "f".repeat(40) });
    await act(async () => confirmBtn().click());
    await settle();
    expect(dialog()).toBeNull();
    expect(workItemDetail).toHaveBeenCalledTimes(2);
    expect(footer(modal).querySelector(".wi-dmergewhy")?.textContent).toBe(t("wi.merge_head_changed"));
  });

  it("keeps the dialog open with GitHub's own words when the merge fails", async () => {
    workItemDetail.mockResolvedValue(mergeable);
    workItemMerge.mockResolvedValue({ error: { code: "not_mergeable", message: "GitHub did not accept the merge: Required status check" } });
    const modal = await open();
    await act(async () => mergeBtn(modal)!.click());
    await act(async () => confirmBtn().click());
    await settle();
    expect(dialog()?.querySelector("[role=alert]")?.textContent).toContain("Required status check");
  });

  it.each([
    ["blocked", "wi.merge_why_blocked"],
    ["behind", "wi.merge_why_behind"],
    ["dirty", "wi.merge_why_dirty"],
    ["unstable", "wi.merge_why_other"],
    // While the panel re-reads by itself (#3012); the spent-budget wording is tested below.
    ["unknown", "wi.merge_why_checking"],
    ["something_new", "wi.merge_why_other"],
  ] as const)("disables Merge for %s and says why next to it", async (state, why) => {
    workItemDetail.mockResolvedValue({ ...mergeable, mergeableState: state });
    const modal = await open();
    expect(mergeBtn(modal)?.disabled).toBe(true);
    expect(footer(modal).querySelector(".wi-dmergewhy")?.textContent).toBe(t(why, { name: "GitHub" }));
    await act(async () => mergeBtn(modal)!.click());
    expect(dialog()).toBeNull();
  });

  it.each([
    [{ state: "pending", total: 39, failed: 0, pending: 1 }, "wi.merge_why_pending"],
    [{ state: "failure", total: 39, failed: 1, pending: 0 }, "wi.merge_why_unstable"],
    [{ state: "success", total: 39, failed: 0, pending: 0 }, "wi.merge_why_other"],
    [{ state: "", total: 0, failed: 0, pending: 0 }, "wi.merge_why_other"],
  ] as const)("words an unstable pull request from its checks (#4483): %j", async (checks, why) => {
    workItemDetail.mockResolvedValue({ ...mergeable, mergeableState: "unstable", checks });
    const modal = await open();
    expect(mergeBtn(modal)?.disabled).toBe(true);
    const note = footer(modal).querySelector(".wi-dmergewhy");
    expect(note?.textContent).toBe(t(why, { name: "GitHub" }));
    expect(note?.getAttribute("title")).toBe(t(why, { name: "GitHub" }));
  });

  it("disables Merge for a draft", async () => {
    workItemDetail.mockResolvedValue({ ...mergeable, draft: true, state: "in_progress", mergeableState: "draft" });
    const modal = await open();
    expect(mergeBtn(modal)?.disabled).toBe(true);
    expect(footer(modal).querySelector(".wi-dmergewhy")?.textContent).toBe(t("wi.merge_why_draft"));
  });

  it("draws no Merge button when the connection is not known to be able to merge", async () => {
    workItemDetail.mockResolvedValue({ ...mergeable, canMerge: false });
    const modal = await open();
    expect(mergeBtn(modal)).toBeUndefined();
    expect(footer(modal).querySelector(".wi-dmergewhy")).toBeNull();
  });

  it("draws no Merge button for an Agent that sends no merge facts, or no allowed method", async () => {
    for (const patch of [{ canMerge: undefined, headSha: undefined, mergeMethods: undefined }, { mergeMethods: [] }, { headSha: "" }]) {
      workItemDetail.mockResolvedValue({ ...mergeable, ...patch });
      const modal = await open();
      expect(mergeBtn(modal)).toBeUndefined();
      await act(async () => root!.unmount());
      root = createRoot(host);
    }
  });

  const bbRow = () => pr({ provider: "bitbucket", key: "ws/repo#3", url: "https://bitbucket.org/ws/repo/pull-requests/3" });
  const bbMergeable = {
    ...mergeable,
    provider: "bitbucket",
    key: "ws/repo#3",
    url: "https://bitbucket.org/ws/repo/pull-requests/3",
    headSha: "ab37a6993eb10000000000000000000000000000",
    mergeMethods: ["merge_commit", "squash", "rebase_merge"],
    defaultMergeMethod: "merge_commit",
    closeSourceBranch: true,
  };

  it("draws no Merge on a Bitbucket row unless the Agent vouches for it", async () => {
    workItemDetail.mockResolvedValue({ ...bbMergeable, canMerge: false });
    const modal = await open(bbRow());
    expect(mergeBtn(modal)).toBeUndefined();
  });

  const greenChecks = { state: "success", total: 1, failed: 0, pending: 0 };

  it("shows Bitbucket merge blockers in the body with no conflicts and green CI", async () => {
    const message = '<img src=x onerror="alert(1)"> Update the release manifest.';
    workItemDetail.mockResolvedValue({
      ...bbMergeable,
      mergeableState: "blocked",
      checks: greenChecks,
      mergeBlockers: [
        { kind: "maximum_commits_behind" },
        { kind: "custom", name: "Release policy", message },
        { kind: "custom", name: "Release policy", message },
      ],
    });
    const modal = await open(bbRow());
    const button = mergeBtn(modal)!;
    expect(button.disabled).toBe(true);
    expect(modal.querySelector(".wi-dmerge")?.textContent).toBe(t("wi.detail_merge_clean"));
    expect(modal.querySelector(".wi-dfacts .tone-ok")?.textContent).toBe(t("wi.detail_checks_ok", { total: 1 }));
    const reasons = modal.querySelector(".ui-modal-body .wi-dmergeinfo");
    expect(reasons?.querySelectorAll("li")).toHaveLength(2);
    expect(reasons?.textContent).toContain(t("wi.bb_merge_commits_behind"));
    expect(reasons?.textContent).toContain("Release policy");
    expect(reasons?.textContent).toContain(message);
    expect(reasons?.querySelector("img")).toBeNull();
    expect(button.getAttribute("aria-describedby")).toBe(reasons?.querySelector("ul")?.id);
    expect(footer(modal).querySelector(".wi-dmergewhy")).toBeNull();
    await act(async () => button.click());
    expect(dialog()).toBeNull();
  });

  it.each([
    ["conflict", "dirty", t("wi.detail_merge_conflict"), false],
    ["clean", "clean", t("wi.detail_merge_clean"), true],
  ])("keeps Bitbucket's %s/%s result separate from blocking reasons", async (mergeable, mergeableState, fact, enabled) => {
    // The Agent drops advisory checks before sending detail, so the advisory arrives as clean.
    workItemDetail.mockResolvedValue({ ...bbMergeable, mergeable, mergeableState, checks: greenChecks });
    const modal = await open(bbRow());
    expect(mergeBtn(modal)?.disabled).toBe(!enabled);
    expect(modal.querySelector(".wi-dmerge")?.textContent).toBe(fact);
    expect(modal.querySelector(".wi-dmergeinfo")).toBeNull();
  });

  it("shows the Git conflict and the blocking branch rule in separate places", async () => {
    workItemDetail.mockResolvedValue({
      ...bbMergeable,
      mergeable: "conflict",
      mergeableState: "dirty",
      mergeBlockers: [{ kind: "maximum_commits_behind" }],
    });
    const modal = await open(bbRow());
    expect(mergeBtn(modal)?.disabled).toBe(true);
    expect(modal.querySelector(".wi-dmerge")?.textContent).toBe(t("wi.detail_merge_conflict"));
    const reasons = modal.querySelector(".wi-dmergeinfo");
    expect(reasons?.querySelector("h4")?.textContent).toBe(t("wi.bb_merge_blockers"));
    expect([...reasons!.querySelectorAll("li")].map((li) => li.textContent)).toEqual([t("wi.bb_merge_commits_behind")]);
  });

  it("explains a blocking Bitbucket permission check without drawing Merge", async () => {
    workItemDetail.mockResolvedValue({
      ...bbMergeable,
      mergeableState: "blocked",
      canMerge: false,
      mergeBlockers: [{ kind: "permission" }],
    });
    const modal = await open(bbRow());
    expect(mergeBtn(modal)).toBeUndefined();
    expect(modal.querySelector(".wi-dmergeinfo li")?.textContent).toBe(t("wi.bb_merge_permission"));
  });

  it.each([
    ["blocked", "clean", true, "wi.bb_merge_blocked"],
    ["unknown", "unknown", true, "wi.bb_merge_unavailable"],
    ["", "unknown", false, "wi.bb_merge_unavailable"],
  ] as const)("shows a readable fallback for Bitbucket merge state %j", async (mergeableState, mergeable, canMerge, why) => {
    workItemDetail.mockResolvedValue({ ...bbMergeable, mergeable, mergeableState, canMerge });
    const modal = await open(bbRow());
    const expected = mergeable === "clean" ? "wi.detail_merge_clean" : "wi.detail_merge_unknown";
    expect(modal.querySelector(".wi-dmerge")?.textContent).toBe(t(expected));
    const info = modal.querySelector(".ui-modal-body .wi-dmergeinfo");
    expect(info?.querySelector("h4")?.textContent).toBe(t("wi.bb_merge_checks"));
    expect(info?.querySelector("p")?.textContent).toBe(t(why));
    expect(mergeBtn(modal)?.disabled).toBe(canMerge ? true : undefined);
    expect(footer(modal).querySelector(".wi-dmergewhy")).toBeNull();
  });

  it("merges a Bitbucket pull request with the chosen strategy and the close-source choice", async () => {
    workItemDetail.mockResolvedValue(bbMergeable);
    workItemMerge.mockResolvedValue({ merged: true, sha: "feedface" });
    const modal = await open(bbRow());
    expect(mergeBtn(modal)?.disabled).toBe(false);
    await act(async () => mergeBtn(modal)!.click());
    // The checkbox starts from the pull request's own setting, and the strategies are Bitbucket's.
    const box = dialog()!.querySelector<HTMLInputElement>("input[type=checkbox]")!;
    expect(box.checked).toBe(true);
    // The GitHub promise ("only this commit is merged") is not made for Bitbucket.
    expect(dialog()!.textContent).toContain(t("wi.merge_note_bitbucket", { sha: "ab37a69" }));
    expect(dialog()!.textContent).not.toContain(t("wi.merge_note", { name: "Bitbucket", sha: "ab37a69" }));
    expect([...dialog()!.querySelectorAll("option")].map((o) => (o as HTMLOptionElement).value)).toEqual(["merge_commit", "squash", "rebase_merge"]);
    await act(async () => box.click());
    const sel = dialog()!.querySelector<HTMLSelectElement>("select")!;
    await act(async () => {
      sel.value = "squash";
      sel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await act(async () => confirmBtn().click());
    await settle();
    expect(workItemMerge).toHaveBeenCalledWith({
      provider: "bitbucket", key: "ws/repo#3", sha: "ab37a6993eb10000000000000000000000000000", method: "squash", closeSourceBranch: false,
    });
  });

  describe("remembering the close-source choice per device", () => {
    const KEY = "af.merge-close-source";
    const openBb = async (flag: boolean) => {
      workItemDetail.mockResolvedValue({ ...bbMergeable, closeSourceBranch: flag });
      workItemMerge.mockResolvedValue({ merged: true, sha: "feedface" });
      const modal = await open(bbRow());
      await act(async () => mergeBtn(modal)!.click());
      return dialog()!.querySelector<HTMLInputElement>("input[type=checkbox]")!;
    };
    beforeEach(() => localStorage.removeItem(KEY));
    afterEach(() => {
      vi.restoreAllMocks();
      localStorage.removeItem(KEY);
    });

    it("starts from the pull request's own flag when nothing is stored", async () => {
      expect((await openBb(true)).checked).toBe(true);
    });

    it("restores the stored choice over the pull request's flag", async () => {
      localStorage.setItem(KEY, "false");
      expect((await openBb(true)).checked).toBe(false);
    });

    it("saves the choice only on confirm, not on toggle or cancel", async () => {
      const box = await openBb(true);
      await act(async () => box.click());
      expect(localStorage.getItem(KEY)).toBeNull();
      await act(async () => {
        [...dialog()!.querySelectorAll<HTMLButtonElement>(".confirm-actions button")].find((b) => b !== confirmBtn())!.click();
      });
      expect(localStorage.getItem(KEY)).toBeNull();
      const modal = document.querySelector(".wi-dmodal")!;
      await act(async () => mergeBtn(modal)!.click());
      await act(async () => dialog()!.querySelector<HTMLInputElement>("input[type=checkbox]")!.click());
      await act(async () => confirmBtn().click());
      await settle();
      expect(localStorage.getItem(KEY)).toBe("false");
    });

    it("still merges when localStorage is unavailable", async () => {
      vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
        throw new Error("denied");
      });
      vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
        throw new Error("denied");
      });
      expect((await openBb(true)).checked).toBe(true);
      await act(async () => confirmBtn().click());
      await settle();
      expect(workItemMerge).toHaveBeenCalledWith(expect.objectContaining({ closeSourceBranch: true }));
    });
  });

  it("sends no close-source option for GitHub", async () => {
    workItemDetail.mockResolvedValue(mergeable);
    workItemMerge.mockResolvedValue({ merged: true, sha: "feedface" });
    const modal = await open();
    await act(async () => mergeBtn(modal)!.click());
    expect(dialog()!.querySelector("input[type=checkbox]")).toBeNull();
  });

  it("draws no Merge on a merged or closed pull request", async () => {
    for (const patch of [{ merged: true, state: "done" }, { state: "done" }]) {
      workItemDetail.mockResolvedValue({ ...mergeable, ...patch });
      const modal = await open();
      expect(mergeBtn(modal)).toBeUndefined();
      await act(async () => root!.unmount());
      root = createRoot(host);
    }
  });

  it("does not offer Merge on an issue", async () => {
    const modal = await open(item());
    expect(workItemDetail).not.toHaveBeenCalled();
    expect(mergeBtn(modal)).toBeUndefined();
  });

  it("shows Merge disabled with the stopped wording when the workspace is stopped, and sends nothing", async () => {
    workItemDetail.mockResolvedValue({ error: { code: "workspace_stopped" } });
    const modal = await open();
    expect(mergeBtn(modal)?.disabled).toBe(true);
    expect(footer(modal).querySelector(".wi-dmergewhy")?.textContent).toBe(t("wi.merge_why_stopped", { name: "GitHub" }));
    await act(async () => mergeBtn(modal)!.click());
    expect(workItemMerge).not.toHaveBeenCalled();
  });

  // #2631: the answer must not move the footer's other buttons. The slot Merge fills is reserved
  // (invisibly) from the first render, so the same number of buttons stands in the footer before
  // and after, whether or not the answer brings a button.
  it("holds Merge's room in the footer while reading, so the answer does not move the buttons", async () => {
    let release: (v: unknown) => void = () => {};
    workItemDetail.mockImplementationOnce(() => new Promise((r) => (release = r)));
    const modal = await open();
    const count = () => footer(modal).querySelectorAll("button, a").length;
    const before = count();
    expect(footer(modal).querySelector(".wi-dmergehold")?.getAttribute("aria-hidden")).toBe("true");
    expect(mergeBtn(modal)).toBeUndefined();
    await act(async () => release(mergeable));
    expect(count()).toBe(before);
    expect(footer(modal).querySelector(".wi-dmergehold")).toBeNull();
    expect(mergeBtn(modal)?.disabled).toBe(false);
  });

  it("keeps the room, drawing nothing, when the answer says no button", async () => {
    let release: (v: unknown) => void = () => {};
    workItemDetail.mockImplementationOnce(() => new Promise((r) => (release = r)));
    const modal = await open();
    const before = footer(modal).querySelectorAll("button, a").length;
    await act(async () => release({ ...mergeable, canMerge: false }));
    expect(footer(modal).querySelectorAll("button, a").length).toBe(before);
    expect(footer(modal).querySelector(".wi-dmergehold")).not.toBeNull();
  });

  // Right after another pull request merges into the same base, GitHub answers "unknown" until it
  // has recomputed (#3012). The panel re-reads by itself instead of waiting to be reopened.
  describe("while GitHub is still computing mergeability", () => {
    const unknown = { ...mergeable, mergeable: "unknown", mergeableState: "unknown" };
    beforeEach(() => vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] }));
    afterEach(() => {
      vi.restoreAllMocks(); // the timer spies, before the fakes they wrap go away
      vi.useRealTimers();
    });
    const tick = async (ms: number) => {
      await act(async () => {
        vi.advanceTimersByTime(ms);
      });
      await settle();
    };

    it("shows a spinner, re-reads without blanking the panel, and enables Merge once GitHub decides", async () => {
      workItemDetail.mockResolvedValue(unknown);
      const modal = await open();
      expect(modal.querySelector(".wi-dmerge .codicon-spin")).not.toBeNull();
      expect(modal.textContent).toContain(t("wi.detail_merge_checking", { name: "GitHub" }));
      expect(footer(modal).querySelector(".wi-dmergewhy")?.textContent).toBe(t("wi.merge_why_checking", { name: "GitHub" }));
      expect(mergeBtn(modal)?.disabled).toBe(true);

      let release: (v: unknown) => void = () => {};
      workItemDetail.mockImplementationOnce(() => new Promise((r) => (release = r)));
      await tick(2000);
      expect(workItemDetail).toHaveBeenCalledTimes(2);
      // In flight: the facts stay on screen, no skeletons.
      expect(modal.textContent).toContain("feature/x");
      expect(modal.querySelector(".wi-dskel")).toBeNull();

      const status = modal.querySelector(".wi-dmerge [role=status]")!;
      expect(status.textContent).toBe(t("wi.detail_merge_checking", { name: "GitHub" }));
      await act(async () => release(mergeable));
      await settle();
      expect(modal.querySelector(".wi-dmerge .codicon-spin")).toBeNull();
      // The same live region carries the answer, so it is announced.
      expect(modal.querySelector(".wi-dmerge [role=status]")).toBe(status);
      expect(status.textContent).toBe(t("wi.detail_merge_clean"));
      expect(mergeBtn(modal)?.disabled).toBe(false);
      await tick(60000);
      expect(workItemDetail).toHaveBeenCalledTimes(2); // decided: no more reads
    });

    it("stops after its budget and offers a manual re-check", async () => {
      workItemDetail.mockResolvedValue(unknown);
      const modal = await open();
      for (let i = 0; i < 10; i++) await tick(10000);
      expect(workItemDetail).toHaveBeenCalledTimes(6); // the open + five re-reads
      expect(modal.querySelector(".wi-dmerge .codicon-spin")).toBeNull();
      expect(modal.textContent).toContain(t("wi.detail_merge_unknown"));
      expect(footer(modal).querySelector(".wi-dmergewhy")?.textContent).toBe(t("wi.merge_why_unknown", { name: "GitHub" }));
      const again = [...modal.querySelectorAll<HTMLButtonElement>(".wi-dmerge button")].find((b) => b.textContent === t("wi.detail_merge_recheck"))!;
      workItemDetail.mockResolvedValue(mergeable);
      await act(async () => again.click());
      await tick(0);
      expect(workItemDetail).toHaveBeenCalledTimes(7);
      expect(mergeBtn(modal)?.disabled).toBe(false);
    });

    it("drops a poll in flight when a fresh read starts, even if both answers are unknown", async () => {
      // The merge dialog stays open after a plain failure, so a second press re-reads the pull
      // request while a poll from the first re-read may still be out.
      // Under act() the fresh read's blanking commits on its own, so the batched case (blank +
      // fast "unknown" in one commit) cannot be reproduced. What it depends on is observable
      // instead: the poll's cleanup has already run when the fresh read is sent.
      const setSpy = vi.spyOn(globalThis, "setTimeout");
      const clearSpy = vi.spyOn(globalThis, "clearTimeout");
      workItemDetail.mockResolvedValue(mergeable);
      workItemMerge.mockResolvedValue({ error: { code: "provider_error", message: "boom" } });
      const modal = await open();
      await act(async () => mergeBtn(modal)!.click());
      // The read after the failure: GitHub is recomputing.
      workItemDetail.mockResolvedValue(unknown);
      await act(async () => confirmBtn().click());
      await settle();
      expect(dialog()).not.toBeNull();
      expect(modal.textContent).toContain(t("wi.detail_merge_checking", { name: "GitHub" }));
      // The first poll goes out and hangs.
      let release: (v: unknown) => void = () => {};
      workItemDetail.mockImplementationOnce(() => new Promise((r) => (release = r)));
      await tick(2000);
      const calls = workItemDetail.mock.calls.length;
      const pollIdx = setSpy.mock.calls.map((c) => c[1]).lastIndexOf(2000);
      const pollTimer = setSpy.mock.results[pollIdx].value;
      // A second failed press re-reads; the answer is unknown again, with a newer head.
      const NEW = "f".repeat(40);
      let cleanedFirst = false;
      workItemDetail.mockImplementation(async () => {
        cleanedFirst = clearSpy.mock.calls.some((c) => c[0] === pollTimer);
        return { ...unknown, headSha: NEW, additions: 99 };
      });
      await act(async () => confirmBtn().click());
      await settle();
      expect(workItemDetail.mock.calls.length).toBe(calls + 1);
      expect(cleanedFirst).toBe(true);
      expect(modal.textContent).toContain("+99");
      // The stale poll answers last: it must not paint the older pull request back.
      await act(async () => release({ ...mergeable, additions: 1 }));
      await settle();
      expect(modal.textContent).toContain("+99");
      expect(mergeBtn(modal)?.disabled).toBe(true);
    });

    it("stops re-reading when the panel closes", async () => {
      workItemDetail.mockResolvedValue(unknown);
      const modal = await open();
      const cancel = [...footer(modal).querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("common.cancel"))!;
      await act(async () => cancel.click());
      expect(document.querySelector(".wi-dmodal")).toBeNull();
      await tick(60000);
      expect(workItemDetail).toHaveBeenCalledTimes(1);
    });
  });

  // CI running on an open pull request: the panel follows it on a fixed budget (#5504).
  describe("while the checks run", () => {
    const running = { ...mergeable, checks: { state: "pending", total: 3, failed: 0, pending: 2 } };
    const done = { ...mergeable, checks: { state: "success", total: 3, failed: 0, pending: 0 } };
    beforeEach(() => vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] }));
    afterEach(() => vi.useRealTimers());
    const tick = async (ms: number) => {
      await act(async () => {
        vi.advanceTimersByTime(ms);
      });
      await settle();
    };
    const recheckBtn = (m: Element) =>
      [...m.querySelectorAll<HTMLButtonElement>("dd button")].find((b) => b.textContent === t("wi.detail_merge_recheck"));

    it("re-reads without blanking and stops once the checks finish", async () => {
      workItemDetail.mockResolvedValue(running);
      const modal = await open();
      expect(modal.querySelector(".wi-dmerge .codicon-spin")).toBeNull(); // mergeability is decided
      let release: (v: unknown) => void = () => {};
      workItemDetail.mockImplementationOnce(() => new Promise((r) => (release = r)));
      await tick(14000);
      expect(workItemDetail).toHaveBeenCalledTimes(1);
      await tick(1000);
      expect(workItemDetail).toHaveBeenCalledTimes(2);
      expect(modal.textContent).toContain("feature/x");
      expect(modal.querySelector(".wi-dskel")).toBeNull();
      await act(async () => release(done));
      await settle();
      expect(modal.textContent).toContain(t("wi.detail_checks_ok", { total: 3 }));
      await tick(120000);
      expect(workItemDetail).toHaveBeenCalledTimes(2);
    });

    it("stops after its budget and offers a manual re-check that gets a fresh budget", async () => {
      workItemDetail.mockResolvedValue(running);
      const modal = await open();
      expect(modal.querySelector("dd.tone-warn .codicon-spin")).not.toBeNull();
      for (let i = 0; i < 12; i++) await tick(30000);
      expect(workItemDetail).toHaveBeenCalledTimes(7); // the open + six re-reads
      const again = recheckBtn(modal)!;
      expect(again).toBeDefined();
      workItemDetail.mockResolvedValue(done);
      await act(async () => again.click());
      await tick(0);
      expect(workItemDetail).toHaveBeenCalledTimes(8);
      expect(recheckBtn(modal)).toBeUndefined();
    });

    it("never re-reads a merged pull request", async () => {
      workItemDetail.mockResolvedValue({ ...running, merged: true, state: "done" });
      await open();
      await tick(120000);
      expect(workItemDetail).toHaveBeenCalledTimes(1);
    });

    it("pauses while the tab is hidden and resumes with the budget that is left", async () => {
      const setVis = (v: string) => {
        Object.defineProperty(document, "visibilityState", { configurable: true, get: () => v });
        document.dispatchEvent(new Event("visibilitychange"));
      };
      workItemDetail.mockResolvedValue(running);
      try {
        const modal = await open();
        await tick(15000);
        expect(workItemDetail).toHaveBeenCalledTimes(2); // first poll spent
        await act(async () => setVis("hidden"));
        await tick(300000);
        expect(workItemDetail).toHaveBeenCalledTimes(2);
        await act(async () => setVis("visible"));
        await tick(19999);
        expect(workItemDetail).toHaveBeenCalledTimes(2);
        await tick(1); // the second step (20 s), not the first again
        expect(workItemDetail).toHaveBeenCalledTimes(3);
        expect(modal.querySelector(".wi-dskel")).toBeNull();
      } finally {
        delete (document as unknown as Record<string, unknown>).visibilityState;
      }
    });

    it("spends its budget even when every answer flips between merge-undecided and checks-running", async () => {
      const unknownRunning = { ...running, mergeable: "unknown", mergeableState: "unknown" };
      let n = 0;
      workItemDetail.mockImplementation(async () => (n++ % 2 === 0 ? running : unknownRunning));
      await open();
      for (let i = 0; i < 40; i++) await tick(30000);
      // The open plus at most one budget's worth (the longer of the two, six reads).
      expect(workItemDetail.mock.calls.length).toBeLessThanOrEqual(1 + 6);
    });

    it("stops re-reading when the panel closes", async () => {
      workItemDetail.mockResolvedValue(running);
      const modal = await open();
      const cancel = [...footer(modal).querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("common.cancel"))!;
      await act(async () => cancel.click());
      await tick(300000);
      expect(workItemDetail).toHaveBeenCalledTimes(1);
    });
  });
});

describe("WorkItemsSection — the sessions a ticket was started in (#1108)", () => {
  const ledgerRow = (sessionName: string, id = "l1") => ({
    id,
    provider: "github",
    itemKey: "acme/web#45",
    sessionName,
    repo: "web",
    branch: "issue-45",
    createdAt: "",
  });
  const withLedger = (...names: string[]) =>
    workItemList.mockResolvedValue({
      items: [item()],
      queries: [query],
      sessions: names.map((n, i) => ledgerRow(n, `l${i}`)),
      fetchedAt: "",
      running: true,
    });
  const session = (name: string, title: string) => ({ name, title, kind: "claude", dir: "/home/dev/repos/web", createdAt: "" });
  const entries = () => [...document.querySelectorAll<HTMLButtonElement>(".wi-dsession")];
  const confirmButton = () => [...document.querySelectorAll<HTMLButtonElement>(".ui-confirm-actions button")].pop();
  /** The list refresh after a restore brings these rows onto the live list. */
  const listsAfterRefresh = (...rows: ReturnType<typeof session>[]) =>
    useSessionsStore.setState({
      refresh: vi.fn(async () => {
        useSessionsStore.setState({ sessions: rows as never });
      }),
    });
  const settle = async () => {
    for (let i = 0; i < 4; i++) {
      await act(async () => {
        await Promise.resolve();
      });
    }
  };

  it("names a live session by its display name, keeping the slug beside it", async () => {
    useSessionsStore.setState({ sessions: [session("sk7f3q9", "ログイン修正")] as never });
    withLedger("sk7f3q9");
    await render();
    expect(host.querySelector(".wi-started")?.getAttribute("title")).toContain("ログイン修正");
    await openRow();
    const [e] = entries();
    expect(e.querySelector(".wi-dname")?.textContent).toBe("ログイン修正");
    expect(e.querySelector(".wi-dslug")?.textContent).toBe("sk7f3q9");
    // Every slug was on the live list, so the shelf was never read.
    expect(clientApi).not.toHaveBeenCalled();
  });

  it("marks an archived session, and restores then opens it on click", async () => {
    clientApi.mockResolvedValue({ sessions: [session("sarch01", "古い調査")] });
    clientRaw.mockResolvedValue({ ok: true });
    listsAfterRefresh(session("sarch01", "古い調査"));
    withLedger("sarch01");
    await render();
    await openRow();
    await settle();
    const [e] = entries();
    expect(e.classList.contains("is-archived")).toBe(true);
    expect(e.querySelector(".wi-dname")?.textContent).toBe("古い調査");
    expect(e.textContent).toContain(t("wi.session_archived"));
    await act(async () => e.click());
    await settle();
    // Nothing is restored before the user says so.
    expect(clientRaw).not.toHaveBeenCalled();
    expect(document.body.textContent).toContain(t("wi.restore_title"));
    await act(async () => confirmButton()!.click());
    await settle();
    expect(clientRaw).toHaveBeenCalledWith("api/sessions/sarch01/restore", { method: "POST" });
    expect(useSessionsStore.getState().refresh).toHaveBeenCalled();
    expect(openChat).toHaveBeenCalledWith("sarch01");
  });

  it("opens nothing and restores nothing when the restore is declined", async () => {
    clientApi.mockResolvedValue({ sessions: [session("sarch01", "古い調査")] });
    withLedger("sarch01");
    await render();
    await openRow();
    await settle();
    await act(async () => entries()[0].click());
    await settle();
    const cancel = document.querySelector<HTMLButtonElement>(".ui-confirm-actions button")!;
    await act(async () => cancel.click());
    await settle();
    expect(clientRaw).not.toHaveBeenCalled();
    expect(openChat).not.toHaveBeenCalled();
  });

  it("says a session is gone when it is on neither list, instead of doing nothing", async () => {
    clientApi.mockResolvedValue({ sessions: [] });
    withLedger("sgone00");
    await render();
    await openRow();
    await settle();
    const [e] = entries();
    expect(e.classList.contains("is-gone")).toBe(true);
    await act(async () => e.click());
    await settle();
    expect(openChat).not.toHaveBeenCalled();
    expect(document.body.textContent).toContain(t("wi.session_gone", { name: "sgone00" }));
  });

  it("still opens a missing slug when the shelf cannot be read (a stopped workspace)", async () => {
    withLedger("sk7f3q9");
    await render();
    await act(async () => host.querySelector<HTMLButtonElement>(".wi-started")!.click());
    await settle();
    expect(openChat).toHaveBeenCalledWith("sk7f3q9");
  });

  // api() resolves an error body rather than throwing; that is an unreadable shelf, not an
  // empty one, so nothing may be called deleted.
  it("does not call a session deleted when the shelf answers with an error body", async () => {
    clientApi.mockResolvedValue({ error: { code: "workspace_stopped", status: 503 } });
    withLedger("sarch01");
    await render();
    await openRow();
    await settle();
    const [e] = entries();
    expect(e.classList.contains("is-gone")).toBe(false);
    expect(e.textContent).not.toContain(t("wi.session_deleted"));
    await act(async () => e.click());
    await settle();
    expect(openChat).toHaveBeenCalledWith("sarch01");
    expect(document.body.textContent).not.toContain(t("wi.session_gone", { name: "sarch01" }));
  });

  it("still restores a session whose folder is gone, saying it cannot resume", async () => {
    const gone = { ...session("sarch01", "古い調査"), resumable: false };
    clientApi.mockResolvedValue({ sessions: [gone] });
    clientRaw.mockResolvedValue({ ok: true });
    listsAfterRefresh(gone);
    withLedger("sarch01");
    await render();
    await act(async () => host.querySelector<HTMLButtonElement>(".wi-started")!.click());
    await settle();
    expect(document.querySelector(".ui-confirm-body")?.textContent).toContain(t("wi.restore_folder_gone"));
    await act(async () => confirmButton()!.click());
    await settle();
    expect(clientRaw).toHaveBeenCalledWith("api/sessions/sarch01/restore", { method: "POST" });
    expect(openChat).toHaveBeenCalledWith("sarch01");
  });

  // refresh() keeps the old list when its read fails, and a chat pane for a session the list
  // does not have draws nothing — so the restore is reported instead of opening a blank pane.
  it("does not open a restored session the list refresh did not bring back", async () => {
    clientApi.mockResolvedValue({ sessions: [session("sarch01", "古い調査")] });
    clientRaw.mockResolvedValue({ ok: true });
    withLedger("sarch01");
    await render();
    await act(async () => host.querySelector<HTMLButtonElement>(".wi-started")!.click());
    await settle();
    await act(async () => confirmButton()!.click());
    await settle();
    expect(clientRaw).toHaveBeenCalled();
    expect(openChat).not.toHaveBeenCalled();
    // Half done: restored but not opened, so it warns and stays in the notification center.
    const said = t("wi.restored_not_listed", { name: "古い調査" });
    expect(document.querySelector(".ui-toast-warn")?.textContent).toContain(said);
    expect(useToastLog.getState().items.map((i) => i.message)).toContain(said);
  });

  it("opens a restored session by the kind the list gives it", async () => {
    const shell = { ...session("sarch01", "シェル作業"), kind: "shell" };
    clientApi.mockResolvedValue({ sessions: [shell] });
    clientRaw.mockResolvedValue({ ok: true });
    listsAfterRefresh(shell);
    withLedger("sarch01");
    await render();
    await act(async () => host.querySelector<HTMLButtonElement>(".wi-started")!.click());
    await settle();
    await act(async () => confirmButton()!.click());
    await settle();
    expect(openTerminal).toHaveBeenCalledWith("sarch01");
  });
});

describe("WorkItemModalHost — opened from a ticket link outside the rail (#1659)", () => {
  it("shows a reference that is not in the inbox as itself, and still launches from it", async () => {
    useReposStore.setState({
      repos: [
        { name: "web", path: "/home/dev/repos/web" },
        { name: "web@wip-abc", path: "/home/dev/repos/web@wip-abc", worktree: true, parent: "web", branch: "x" },
        { name: "api", path: "/home/dev/repos/api" },
      ],
    });
    workItemList.mockResolvedValue({ items: [], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    const { item: ref } = resolveWorkItemRef({ provider: "github", key: "acme/web#1649" }, []);
    // The mirror rendering the web@wip-abc worktree passes it as the hint.
    await act(async () => {
      useWorkItemModal.getState().openDetail(ref, { reference: true, repoHint: "web@wip-abc" });
    });
    const modal = document.querySelector(".wi-dmodal")!;
    expect(modal.querySelector(".wi-dtitle")?.textContent).toBe("acme/web#1649");
    expect(modal.querySelector(".wi-dref")?.textContent).toBe(t("wi.detail_ref_note", { name: "GitHub" }));
    // An issue or a pull request: a stand-in cannot tell, so it claims neither, nor a state.
    expect(modal.textContent).not.toContain(t("wi.detail_kind"));
    expect(modal.textContent).not.toContain(t("wi.detail_state"));
    expect(modal.querySelector<HTMLAnchorElement>(".wi-dlink")?.href).toBe("https://github.com/acme/web/issues/1649");
    // The worktree hint resolves to its base.
    expect(document.querySelectorAll<HTMLSelectElement>(".wi-sfield select")[0].value).toBe("web");

    await act(async () => {
      detailStart().click();
    });
    expect(useLaunchTarget.getState().target?.name).toBe("web");
    // No cached title: the prompt names the key alone instead of an empty quote.
    expect(useLaunchSeed.getState().prompt.split("\n")[0]).toBe(t("wi.prompt_target_key", { key: "acme/web#1649" }));
    expect(document.querySelector(".wi-dmodal")).toBeNull();
  });

  it("re-points the open panel when a second link is clicked", async () => {
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: true });
    await render();
    await openRow();
    const { item: ref } = resolveWorkItemRef({ provider: "github", key: "acme/web#9" }, []);
    await act(async () => {
      useWorkItemModal.getState().openDetail(ref, { reference: true });
    });
    expect(document.querySelectorAll(".wi-dmodal")).toHaveLength(1);
    expect(document.querySelector(".wi-dmodal .wi-dtitle")?.textContent).toBe("acme/web#9");
  });

  // #1697: a reference's kind is unknown, so the live read decides what it is and where it stands.
  describe("live read for a reference", () => {
    const settle = async () => {
      for (let i = 0; i < 4; i++) {
        await act(async () => {
          await Promise.resolve();
        });
      }
    };
    const live = (over: Record<string, unknown>) => ({
      provider: "github", key: "acme/web#7", kind: "issue", title: "Crash on save", state: "done", url: "https://github.com/acme/web/issues/7",
      author: "alice", assignee: "bob", assignees: ["bob", "carol"], stateReason: "", labels: [], labelColors: {}, repo: "acme/web",
      updatedAt: "2026-10-01T00:00:00Z", draft: false, merged: false, mergeable: "unknown", baseBranch: "", headBranch: "",
      additions: 0, deletions: 0, changedFiles: 0, comments: 0, reviews: [], checks: { state: "", total: 0, failed: 0, pending: 0 }, ...over,
    });
    const openRef = async (key = "acme/web#7") => {
      workItemList.mockResolvedValue({ items: [], queries: [query], sessions: [], fetchedAt: "", running: true });
      await render();
      const { item: ref } = resolveWorkItemRef({ provider: "github", key }, []);
      await act(async () => {
        useWorkItemModal.getState().openDetail(ref, { reference: true });
      });
      await settle();
      return document.querySelector(".wi-dmodal")!;
    };

    it("shows a merged pull request as Merged, with its title", async () => {
      workItemDetail.mockResolvedValue(live({ kind: "pr", merged: true, headBranch: "feat", baseBranch: "develop" }));
      const modal = await openRef();
      expect(workItemDetail).toHaveBeenCalledWith({ provider: "github", key: "acme/web#7", kind: "" });
      expect(modal.querySelector(".wi-dtitle")?.textContent).toBe("Crash on save");
      expect(modal.querySelector(".wi-dot")?.className).toContain("tone-merged");
      expect(modal.querySelector(".wi-dstate")?.className).toContain("tone-purple");
      expect(modal.querySelector(".wi-dstate")?.textContent).toBe(t("wi.detail_merge_merged"));
      // The State name is still announced in front of the pill.
      expect(modal.querySelector(".wi-dstatebar")?.textContent).toBe(t("wi.detail_state") + t("wi.detail_merge_merged"));
      expect(modal.textContent).toContain(t("wi.detail_live_fresh_ref", { name: "GitHub" }));
      expect(modal.querySelector(".wi-dref")).toBeNull();
    });

    it("shows the progress glyph and label for a GitHub issue read outside the cache", async () => {
      workItemDetail.mockResolvedValue(live({ state: "in_progress" }));
      const modal = await openRef();
      expect(modal.querySelector(".wi-dhead .wi-dot.tone-ok .wi-issue-progress")).not.toBeNull();
      expect(modal.querySelector(".wi-dstate.tone-green .wi-issue-progress")).not.toBeNull();
      expect(modal.querySelector(".wi-dstate")?.textContent).toBe(t("wi.state_in_progress"));
    });

    it("reads a Jira key live and says Jira, without a completed/not-planned reason", async () => {
      workItemDetail.mockResolvedValue(live({ provider: "jira", key: "PROJ-12", kind: "issue", title: "Fix login", assignee: "Bob", assignees: ["Bob"], url: "https://x.atlassian.net/browse/PROJ-12" }));
      workItemList.mockResolvedValue({ items: [], queries: [query], sessions: [], fetchedAt: "", running: true });
      await render();
      const { item: ref } = resolveWorkItemRef({ provider: "jira", key: "PROJ-12" }, []);
      await act(async () => {
        useWorkItemModal.getState().openDetail(ref, { reference: true });
      });
      await settle();
      const modal = document.querySelector(".wi-dmodal")!;
      expect(workItemDetail).toHaveBeenCalledWith({ provider: "jira", key: "PROJ-12", kind: "" });
      expect(modal.querySelector(".wi-dtitle")?.textContent).toBe("Fix login");
      expect(modal.textContent).toContain(t("wi.detail_live_fresh_ref", { name: "Jira" }));
      expect(modal.querySelector(".wi-dstate")?.textContent).toBe(t("wi.state_done"));
      expect(modal.querySelector(".wi-dstate")?.className).toContain("tone-green");
      expect(modal.textContent).not.toContain(t("wi.state_closed_completed"));
    });

    // #6303: a stand-in's "issue" is a guess, so it is recorded only once the live read said so.
    it.each([
      ["a live read answered issue", () => workItemDetail.mockResolvedValue(live({})), "issue"],
      ["no live read answered", () => workItemDetail.mockResolvedValue({ error: { code: "x", message: "nope" } }), ""],
    ])("launches from a reference with its kind when %s", async (_, answer, want) => {
      useReposStore.setState({ repos: [{ name: "web", path: "/home/dev/repos/web" }] });
      useLaunchSeed.getState().clear();
      answer();
      await openRef();
      await act(async () => {
        detailStart().click();
      });
      expect(useLaunchSeed.getState().workItem?.key).toBe("acme/web#7");
      expect(useLaunchSeed.getState().workItem?.kind).toBe(want);
    });

    it("tells a closed pull request from a merged one", async () => {
      workItemDetail.mockResolvedValue(live({ kind: "pr", merged: false }));
      const modal = await openRef();
      const pill = modal.querySelector(".wi-dstate");
      expect(pill?.textContent).toBe(t("wi.state_closed"));
      expect(pill?.className).toContain("tone-red");
      expect(modal.querySelector(".wi-dot")?.className).not.toContain("tone-merged");
    });

    it("shows an issue closed as not planned with all its assignees", async () => {
      workItemDetail.mockResolvedValue(live({ stateReason: "not_planned" }));
      const modal = await openRef();
      expect(modal.textContent).toContain(t("wi.state_closed_not_planned"));
      expect(modal.textContent).toContain("@bob, @carol");
      // An issue has no merge row.
      expect(modal.textContent).not.toContain(t("wi.detail_merge"));
    });

    const startReview = () =>
      [...document.querySelectorAll<HTMLButtonElement>(".wi-dfold button")].find((b) => b.textContent?.includes(t("wi.start_review")))!;

    it("launches a resolved open pull request as a review of its head branch", async () => {
      useReposStore.setState({ repos: [{ name: "web", path: "/home/dev/repos/web" }] });
      workItemDetail.mockResolvedValue(live({ kind: "pr", state: "open", headBranch: "feature/x", baseBranch: "develop", title: "Add thing" }));
      await openRef("acme/web#7");
      await act(async () => startReview().click());
      expect(useLaunchTarget.getState().existingBranch).toBe("feature/x");
      const seed = useLaunchSeed.getState();
      expect(seed.prompt).toContain(t("wi.prompt_review"));
      expect(seed.prompt).toContain(t("wi.prompt_review_branch", { branch: "feature/x" }));
      expect(seed.prompt).toContain("Add thing");
    });

    it("does not try to check out the branch of a merged pull request", async () => {
      useReposStore.setState({ repos: [{ name: "web", path: "/home/dev/repos/web" }] });
      workItemDetail.mockResolvedValue(live({ kind: "pr", merged: true, headBranch: "feature/x" }));
      await openRef("acme/web#7");
      await act(async () => startReview().click());
      expect(useLaunchTarget.getState().existingBranch).toBe("");
    });

    it("draws no layout before the kind of a #N reference is known (#2631)", async () => {
      useReposStore.setState({ repos: [{ name: "web", path: "/home/dev/repos/web" }] });
      let release: (v: unknown) => void = () => {};
      workItemDetail.mockImplementationOnce(() => new Promise((r) => (release = r)));
      const modal = await openRef();

      // Neither the issue layout's start section / "Start" button nor the note is there yet.
      expect(modal.querySelector(".wi-dstart:not(.wi-dstart-pending)")).toBeNull();
      expect(modal.querySelector(".wi-dref")).toBeNull();
      expect(modal.querySelector(".wi-dlink")).toBeNull();
      const foot = [...modal.querySelectorAll<HTMLButtonElement>(".ui-modal-foot button")].map((b) => b.textContent);
      expect(foot).not.toContain(t("wi.start"));
      expect(modal.querySelector(".ui-modal-foot .wi-dopen")).toBeNull();
      expect(modal.querySelector(".wi-dtitle")?.textContent).toBe("acme/web#7");
      expect(modal.querySelectorAll(".wi-dfacts dd .wi-dskel").length).toBeGreaterThan(4);
      expect(modal.querySelector(".wi-dlive")?.getAttribute("role")).toBe("status");

      await act(async () => release(live({ kind: "pr", state: "open", headBranch: "f", baseBranch: "b" })));
      expect(modal.querySelector(".wi-dskel")).toBeNull();
      expect(modal.querySelector("details.wi-dfold")).not.toBeNull();
      expect(modal.querySelector(".ui-modal-foot .wi-dopen")).not.toBeNull();
    });

    it("falls back and offers a retry when the request itself rejects (#2631)", async () => {
      workItemDetail.mockRejectedValueOnce(new TypeError("Failed to fetch"));
      const modal = await openRef();
      expect(modal.querySelector(".wi-dskel")).toBeNull();
      const foot = [...modal.querySelectorAll<HTMLButtonElement>(".ui-modal-foot button")].map((b) => b.textContent);
      expect(foot).toContain(t("wi.start"));
      const retry = modal.querySelector<HTMLButtonElement>(".wi-dlive button.linklike")!;
      workItemDetail.mockResolvedValue(live({ kind: "pr", headBranch: "f", baseBranch: "b" }));
      await act(async () => retry.click());
      await settle();
      expect(modal.querySelector(".ui-modal-foot .wi-dopen")).not.toBeNull();
    });

    it("falls back to the note and the start section once the read fails (#2631)", async () => {
      workItemDetail.mockResolvedValue({ error: { code: "provider_error", message: "boom" } });
      const modal = await openRef();
      expect(modal.querySelector(".wi-dskel")).toBeNull();
      expect(modal.querySelector(".wi-dstart")).not.toBeNull();
      const foot = [...modal.querySelectorAll<HTMLButtonElement>(".ui-modal-foot button")].map((b) => b.textContent);
      expect(foot).toContain(t("wi.start"));
    });

    it("falls back to the reference note when GitHub has no such item", async () => {
      workItemDetail.mockResolvedValue({ error: { code: "provider_error", message: "github has no acme/web#7 visible to this connection" } });
      const modal = await openRef();
      expect(modal.querySelector(".wi-dref")?.textContent).toBe(t("wi.detail_ref_note", { name: "GitHub" }));
      expect(modal.querySelector(".wi-dtitle")?.textContent).toBe("acme/web#7");
      expect(modal.textContent).not.toContain(t("wi.detail_state"));
    });

    it("falls back to the note, and says so, when the workspace is stopped", async () => {
      workItemDetail.mockResolvedValue({ error: { code: "agent_outdated" } });
      const modal = await openRef();
      expect(modal.querySelector(".wi-dref")).not.toBeNull();
      expect(modal.querySelector(".wi-dlive")?.textContent).toContain(t("wi.detail_live_stopped_ref", { name: "GitHub" }));
    });

    it("does not paint a late answer onto the item the panel was re-pointed to", async () => {
      let release: (v: unknown) => void = () => {};
      workItemDetail.mockImplementationOnce(() => new Promise((r) => (release = r)));
      await openRef("acme/web#7");
      workItemDetail.mockResolvedValueOnce({ error: { code: "workspace_stopped" } });
      const { item: other } = resolveWorkItemRef({ provider: "github", key: "acme/web#8" }, []);
      await act(async () => {
        useWorkItemModal.getState().openDetail(other, { reference: true });
      });
      await settle();
      await act(async () => release(live({ title: "STALE" })));
      await settle();
      expect(document.querySelector(".wi-dmodal")?.textContent).not.toContain("STALE");
    });
  });
});

// #3166: Remove is offered only while the Workspace runs. Stopped, the rows still show the
// mirrored links, but the Agent that holds them cannot be reached.
describe("Remove in the item details", () => {
  const linked = async (state: string) => {
    const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
    useWorkspaceStore.setState({ state } as never);
    useSessionsStore.setState({
      sessions: [{ name: "swork", kind: "claude", alive: true, links: [{ provider: "github", key: "acme/web#45", role: "working" }] }] as never,
    });
    workItemList.mockResolvedValue({ items: [item()], queries: [query], sessions: [], fetchedAt: "", running: state === "running" });
    await render();
    await openRow();
    return document.querySelector(".wi-dmodal .wi-dunlink");
  };

  it("offers Remove for a linked session while the Workspace runs", async () => {
    expect(await linked("running")).not.toBeNull();
  });

  it("offers no Remove while the Workspace is stopped", async () => {
    const modal = await linked("stopped");
    expect(document.querySelector(".wi-dmodal")?.textContent).toContain("swork");
    expect(modal).toBeNull();
  });
});
