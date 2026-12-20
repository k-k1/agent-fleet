// Render test for the item details' session list (#3166): which sessions offer Remove, the
// confirmation it goes through, and what a failed removal leaves on screen.
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const workItemDetail = vi.fn();
const workItemList = vi.fn();
const workItemMerge = vi.fn();
const onReport = vi.fn();
let pushUp = false;
vi.mock("../../core/push/events.ts", async (orig) => ({
  ...(await orig<typeof import("../../core/push/events.ts")>()),
  pushHealthy: () => pushUp,
}));
vi.mock("./api.ts", async (orig) => ({
  ...(await orig<typeof import("./api.ts")>()),
  workItemDetail: (...a: unknown[]) => workItemDetail(...a),
  workItemList: (...a: unknown[]) => workItemList(...a),
  workItemMerge: (...a: unknown[]) => workItemMerge(...a),
}));

const { WorkItemDetailModal } = await import("./WorkItemDetailModal.tsx");
const { t, setLocale } = await import("../../lib/i18n/index.ts");
type WorkItem = import("./read.ts").WorkItem;
type WorkItemSessionRef = import("./read.ts").WorkItemSessionRef;

let root: Root | null = null;
let host: HTMLDivElement;

const item: WorkItem = {
  id: "1",
  queryId: "q1",
  provider: "jira",
  kind: "issue",
  key: "PROJ-1",
  title: "Login",
  state: "open",
  url: "",
  assignee: "",
  labels: [],
  labelColors: {},
  repo: "",
  updatedAt: "2026-11-01T00:00:00Z",
  checks: { state: "", total: 0, failed: 0, pending: 0 },
  mergeable: "",
};

const ref = (name: string, over: Partial<WorkItemSessionRef> = {}): WorkItemSessionRef => ({
  id: `link:${name}`,
  provider: "jira",
  itemKey: "PROJ-1",
  sessionName: name,
  repo: "",
  branch: "",
  createdAt: "",
  ...over,
});

const render = async (
  started: WorkItemSessionRef[],
  onUnlink?: (name: string) => Promise<string>,
  row: WorkItem = item,
  reference = false,
  repos: import("../repos/store.ts").Repo[] = [],
) => {
  await act(async () => {
    root!.render(
      <WorkItemDetailModal
        key={row.id}
        item={row}
        reference={reference}
        repos={repos}
        defaultRepo=""
        started={started}
        onClose={() => {}}
        onPick={() => {}}
        onStartHub={() => {}}
        sessionRef={() => ({ state: "live", title: "" })}
        onOpenSession={() => {}}
        onReport={onReport}
        onUnlink={onUnlink}
      />,
    );
  });
};

const rows = () => [...document.querySelectorAll<HTMLLIElement>(".wi-dsrow")];
const removeOf = (li: HTMLLIElement) => li.querySelector<HTMLButtonElement>(".wi-dunlink");
const confirmButton = () =>
  [...document.querySelectorAll<HTMLButtonElement>(".confirm-actions button")].find(
    (b) => b.textContent === t("wi.unlink_confirm"),
  );

beforeEach(() => {
  localStorage.clear();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  host.remove();
  root = null;
});

describe("WorkItemDetailModal session list", () => {
  it("offers Remove for a link but never for a launch, and tags a finished PR with its state", async () => {
    await render(
      [
        ref("sledger", { id: "1" }), // a ledger row: a launch
        ref("sstart", { role: "started" }),
        ref("swork", { role: "working", state: "merged" }),
      ],
      async () => "",
    );
    expect(rows().map((li) => !!removeOf(li))).toEqual([false, false, true]);
    expect(rows()[2].textContent).toContain(t("srow.pr_state.merged"));
  });

  it("draws no Remove button without a handler", async () => {
    await render([ref("swork", { role: "working" })]);
    expect(rows().map((li) => !!removeOf(li))).toEqual([false]);
  });

  it("removes only after the confirmation, and hides the row once the Agent agreed", async () => {
    const onUnlink = vi.fn(async () => "");
    await render([ref("swork", { role: "working" }), ref("swatch", { role: "watching" })], onUnlink);
    await act(async () => removeOf(rows()[0])!.click());
    expect(onUnlink).not.toHaveBeenCalled();
    await act(async () => confirmButton()!.click());
    expect(onUnlink).toHaveBeenCalledWith("swork");
    expect(rows().map((li) => li.textContent?.includes("swatch"))).toEqual([true]);
    expect(confirmButton()).toBeUndefined();
  });

  it("keeps the row and shows the error when the removal fails", async () => {
    await render([ref("swork", { role: "working" })], async () => "nope");
    await act(async () => removeOf(rows()[0])!.click());
    await act(async () => confirmButton()!.click());
    expect(rows()).toHaveLength(1);
    expect(document.querySelector(".confirm [role=alert]")?.textContent).toBe("nope");
  });
});

describe("WorkItemDetailModal removed rows", () => {
  it("shows a removed session again once it is linked again after the list dropped it", async () => {
    const onUnlink = vi.fn(async () => "");
    const swork = ref("swork", { role: "working" });
    await render([swork], onUnlink);
    await act(async () => removeOf(rows()[0])!.click());
    await act(async () => confirmButton()!.click());
    expect(rows()).toHaveLength(0);
    await render([], onUnlink); // the next poll drops it
    await render([swork], onUnlink); // linked again later
    expect(rows()).toHaveLength(1);
  });
});

describe("WorkItemDetailModal Kind row", () => {
  const kindValue = () => {
    const dt = [...document.querySelectorAll("dt")].find((e) => e.textContent === t("wi.detail_kind"));
    return dt?.nextElementSibling?.textContent;
  };

  it("shows the tracker's issue type as-is", async () => {
    await render([], undefined, { ...item, type: "Epic" });
    expect(kindValue()).toBe("Epic");
  });

  const liveDetail = (over: Record<string, unknown>) => ({
    provider: "jira",
    key: "PROJ-1",
    kind: "issue",
    title: "Login",
    state: "open",
    url: "https://example.invalid/browse/PROJ-1",
    ...over,
  });

  it("prefers the live read's type over the row's", async () => {
    workItemDetail.mockResolvedValue(liveDetail({ type: "Task" }));
    await render([], undefined, { ...item, type: "Epic" }, true);
    expect(kindValue()).toBe("Task");
  });

  it("falls back to the row's type when the live read names none", async () => {
    workItemDetail.mockResolvedValue(liveDetail({}));
    await render([], undefined, { ...item, type: "Epic" }, true);
    expect(kindValue()).toBe("Epic");
  });

  it("falls back to Issue when the tracker names no type", async () => {
    await render([], undefined, item);
    expect(kindValue()).toBe(t("wi.kind_issue"));
  });

  it("reads Pull request for a PR even when the row carries a type", async () => {
    await render([], undefined, { ...item, provider: "github", kind: "pr", type: "Epic" });
    expect(kindValue()).toBe(t("wi.kind_pr"));
  });
});

// #5501: after a pull request's live read the rail re-reads the CP cache, which now holds what the
// CP kept of that read, instead of drawing the panel's answer.
describe("WorkItemDetailModal live read and the rail", () => {
  it("re-reads the rail cache after a pull request's live read", async () => {
    const { useWorkItemStore } = await import("./store.ts");
    const pr: WorkItem = { ...item, provider: "github", kind: "pr", key: "acme/web#7", title: "listed", mergeable: "unknown" };
    workItemList.mockReset();
    workItemList.mockResolvedValue({
      items: [{ ...pr, title: "kept by the CP", mergeable: "clean" }],
      queries: [],
      sessions: [],
      fetchedAt: "",
      running: true,
    });
    workItemDetail.mockResolvedValue({
      provider: "github",
      key: "acme/web#7",
      kind: "pr",
      title: "live",
      state: "open",
      url: "https://example.invalid/acme/web/pull/7",
      mergeable: "clean",
      checks: { state: "pending", total: 19, failed: 0, pending: 8 },
    });
    await render([], undefined, pr);
    expect(workItemList).toHaveBeenCalledTimes(1);
    const rows = useWorkItemStore.getState().payload!.items;
    expect(rows.map((r) => [r.title, r.mergeable])).toEqual([["kept by the CP", "clean"]]);
    useWorkItemStore.getState().reset();
  });

  it("leaves the rail to a healthy push stream", async () => {
    workItemList.mockReset();
    pushUp = true;
    workItemDetail.mockResolvedValue({ provider: "github", key: "acme/web#7", kind: "pr", title: "live", state: "open" });
    await render([], undefined, { ...item, provider: "github", kind: "pr", key: "acme/web#7" });
    pushUp = false;
    expect(workItemList).not.toHaveBeenCalled();
  });

  it("does not re-read the rail for an issue's read", async () => {
    workItemList.mockReset();
    workItemDetail.mockResolvedValue({ provider: "github", key: "acme/web#8", kind: "issue", title: "i", state: "open" });
    await render([], undefined, { ...item, provider: "github", kind: "issue", key: "acme/web#8" }, true);
    expect(workItemList).not.toHaveBeenCalled();
  });

  it("does not re-read the rail when the live read failed", async () => {
    workItemList.mockReset();
    workItemDetail.mockResolvedValue({ error: { code: "provider_error", message: "x" } });
    await render([], undefined, { ...item, provider: "github", kind: "pr", key: "acme/web#7" });
    expect(workItemList).not.toHaveBeenCalled();
  });
});

// #6296, #6297: a GitLab or Gitea / Forgejo item is read, linked, commented on and merged.
describe("WorkItemDetailModal for a forge item", () => {
  const forgeRef: WorkItem = {
    ...item,
    id: "ref:gitlab:git.example/grp/proj#3",
    queryId: "",
    provider: "gitlab",
    kind: "issue",
    key: "git.example/grp/proj#3",
    title: "",
    state: "",
    url: "https://git.example/grp/proj/-/issues/3",
    repo: "git.example/grp/proj",
    updatedAt: "",
  };

  it("shows the live title and state and links the forge's page, with nothing to start or run", async () => {
    workItemDetail.mockReset();
    workItemDetail.mockResolvedValue({
      provider: "gitlab", key: "git.example/grp/proj#3", kind: "issue", title: "Broken login", state: "done",
      url: "https://git.example/grp/proj/-/issues/3", repo: "git.example/grp/proj",
    });
    await render([ref("s1", { provider: "gitlab", itemKey: "git.example/grp/proj#3", role: "working" })], undefined, forgeRef, true);
    expect(workItemDetail).toHaveBeenCalledWith({ provider: "gitlab", key: "git.example/grp/proj#3", kind: "" });
    expect(document.querySelector(".wi-dtitle")?.textContent).toBe("Broken login");
    expect(document.querySelector(".wi-dstate")?.textContent).toBe(t("wi.state_closed"));
    const main = document.querySelector<HTMLAnchorElement>(".ui-modal-foot a.wi-dopen");
    expect(main?.href).toBe("https://git.example/grp/proj/-/issues/3");
    expect(main?.textContent).toContain("GitLab");
    expect(document.querySelector(".wi-dstart")).toBeNull();
    const footer = [...document.querySelectorAll(".ui-modal-foot button")].map((b) => b.textContent);
    expect(footer).not.toContain(t("memo.addrun_action"));
    expect(footer).not.toContain(t("wi.start"));
    expect(rows()).toHaveLength(1);
  });

  const reportButton = () =>
    [...document.querySelectorAll<HTMLButtonElement>(".wi-dstarted button")].find((b) => b.textContent?.includes(t("wi.report_title")));

  it("offers the report-back comment only on the Agent's word that the token may post it", async () => {
    const linked = [ref("s1", { provider: "gitlab", itemKey: "git.example/grp/proj#3", role: "working", server: "https://git.example" })];
    const answer = { provider: "gitlab", key: "git.example/grp/proj#3", kind: "issue", title: "Broken login", state: "open", url: forgeRef.url };
    const cases: [Record<string, unknown>, boolean][] = [
      [{}, false],
      [{ canComment: false }, false],
      [{ canComment: "true" }, false],
      [{ canComment: true, url: "" }, false], // which server answered is not known
      [{ canComment: true }, true],
    ];
    for (const [patch, offered] of cases) {
      workItemDetail.mockReset();
      workItemDetail.mockResolvedValue({ ...answer, ...patch });
      onReport.mockClear();
      await render(linked, undefined, { ...forgeRef, id: JSON.stringify(patch) }, true);
      expect(!!reportButton(), JSON.stringify(patch)).toBe(offered);
    }
    // A session linked under the host's previous connection worked on another server's item.
    workItemDetail.mockResolvedValue({ ...answer, canComment: true });
    await render([ref("s2", { ...linked[0], id: "link:s2", server: "https://git.example/old" })], undefined, { ...forgeRef, id: "old" }, true);
    expect(!!reportButton()).toBe(false);
    await render(linked, undefined, { ...forgeRef, id: "again" }, true);
    // The draft is opened for the item as read: its title, and the page it was read from.
    act(() => reportButton()!.click());
    expect(onReport).toHaveBeenCalledWith(expect.objectContaining({ key: "git.example/grp/proj#3", title: "Broken login", url: forgeRef.url }));
  });

  it("drops a live page that is not the item's", async () => {
    workItemDetail.mockReset();
    workItemDetail.mockResolvedValue({
      provider: "gitlab", key: "git.example/grp/proj#3", kind: "issue", title: "x", state: "open",
      url: "https://evil.example/grp/proj/-/issues/3",
    });
    await render([], undefined, forgeRef, true);
    // The stand-in's own page, which the session chip vetted, is the one linked.
    expect(document.querySelector<HTMLAnchorElement>(".ui-modal-foot a.wi-dopen")?.href).toBe("https://git.example/grp/proj/-/issues/3");
  });

  it("refuses an answer read under another base URL than the item was linked under", async () => {
    workItemDetail.mockReset();
    workItemDetail.mockResolvedValue({
      provider: "gitea", key: "gitea.example/o/r#5", kind: "issue", title: "Someone else's", state: "open",
      url: "https://gitea.example/team-b/o/r/issues/5",
    });
    await render(
      [ref("s1", { provider: "gitea", itemKey: "gitea.example/o/r#5", role: "working" })],
      async () => "",
      { ...forgeRef, provider: "gitea", key: "gitea.example/o/r#5", url: "https://gitea.example/team-a/o/r/issues/5" },
      true,
    );
    expect(document.querySelector(".wi-dtitle")?.textContent).toBe("gitea.example/o/r#5");
    // The link made earlier can still be removed.
    expect(removeOf(rows()[0])).not.toBeNull();
    expect(document.querySelector(".wi-dlive-why")?.textContent).toBe(t("wi.detail_forge_moved", { name: "Gitea / Forgejo" }));
  });

  it("shows in the panel why a listed item could not be read, not only in a tooltip", async () => {
    const reason = "the Gitea / Forgejo token cannot read issues: give it the read:issue scope and re-connect it";
    workItemDetail.mockReset();
    workItemDetail.mockResolvedValue({ error: { message: reason } });
    await render([], undefined, { ...forgeRef, provider: "gitea", key: "gitea.example/o/r#5", url: "https://gitea.example/o/r/issues/5" });
    const line = document.querySelector(".wi-dlive--bad")!;
    expect(line.textContent).toContain(t("wi.detail_live_failed"));
    expect(line.querySelector(".wi-dlive-why")?.textContent).toBe(reason);
    expect(line.getAttribute("title")).toBeNull();
  });

  it("adds no reason line when the read says nothing beyond the headline", async () => {
    for (const [id, answer] of [["empty", { error: { message: "" } }], ["same", { provider: "gitlab", key: "git.example/grp/proj#4" }]] as const) {
      workItemDetail.mockReset();
      workItemDetail.mockResolvedValue(answer);
      await render([], undefined, { ...forgeRef, id }, true);
      expect(document.querySelector(".wi-dlive--bad"), id).not.toBeNull();
      expect(document.querySelector(".wi-dlive-why"), id).toBeNull();
    }
  });

  it("calls the review a merge request on GitLab and a pull request elsewhere", async () => {
    // The Japanese hint is one sentence for both kinds; English tells them apart.
    setLocale("en");
    onTestFinished(() => setLocale("ja"));
    for (const [provider, key, url, head, hint] of [
      ["gitlab", "git.example/grp/proj!12", "https://git.example/grp/proj/-/merge_requests/12", "wi.detail_start_head_mr", "wi.start_new_worktree_hint_mr"],
      ["gitea", "git.example/grp/proj#12", "https://git.example/grp/proj/pulls/12", "wi.detail_start_head_pr", "wi.start_new_worktree_hint_pr"],
    ] as const) {
      workItemDetail.mockReset();
      workItemDetail.mockResolvedValue({ provider, key, kind: "pr", title: "Fix", state: "open", url, headBranch: "topic", baseBranch: "main" });
      await render([], undefined, { ...forgeRef, id: provider, provider, key, kind: "pr", url }, false, [
        { name: "proj", path: "/home/dev/repos/proj", forge: { kind: provider, base: "https://git.example", repo: "grp/proj" } },
      ]);
      // Nothing is pre-selected without a caller's default; the panel's own choice brings the hint.
      const select = document.querySelector<HTMLSelectElement>(".wi-dstart select")!;
      await act(async () => {
        select.value = "proj";
        select.dispatchEvent(new Event("change", { bubbles: true }));
      });
      const section = document.querySelector(".wi-dstart")!.textContent;
      expect(section, provider).toContain(t(head));
      expect(section, provider).toContain(t(hint));
    }
  });

  const SHA = "0123456789abcdef0123456789abcdef01234567";
  const mrRef: WorkItem = { ...forgeRef, kind: "pr", key: "git.example/grp/proj!12", url: "https://git.example/grp/proj/-/merge_requests/12" };
  const mr = {
    provider: "gitlab", key: mrRef.key, kind: "pr", title: "Fix", state: "open", mergeable: "clean", url: mrRef.url, baseBranch: "main",
    headBranch: "fix", headSha: SHA, mergeableState: "clean", canMerge: true, mergeMethods: ["squash"], defaultMergeMethod: "squash",
  };
  const mergeButton = () =>
    [...document.querySelectorAll<HTMLButtonElement>(".ui-modal-foot button:not([aria-hidden])")].find((b) => b.textContent?.includes(t("wi.merge")));
  const confirmMerge = () =>
    [...document.querySelectorAll<HTMLButtonElement>(".confirm-actions button")].find((b) => b.textContent === t("wi.merge_confirm"))!;

  it("calls a GitLab merge request a merge request and merges it with the page and the head it showed", async () => {
    workItemDetail.mockReset();
    workItemMerge.mockReset();
    workItemDetail.mockResolvedValue(mr);
    workItemMerge.mockResolvedValue({ merged: true, sha: "feedface" });
    await render([], undefined, mrRef, true);
    expect(document.querySelector(".ui-modal h2, .ui-modal-head")?.textContent).toContain(t("wi.kind_mr"));
    await act(async () => mergeButton()!.click());
    expect(workItemMerge).not.toHaveBeenCalled();
    const dialog = confirmMerge().closest("[role=dialog], .confirm-overlay, .ui-modal")!;
    expect(dialog.textContent).toContain(t("wi.merge_title_mr"));
    expect(dialog.textContent).toContain(t("wi.merge_method_squash"));
    expect(dialog.textContent).toContain(t("wi.merge_note_mr", { name: "GitLab", sha: SHA.slice(0, 7) }));
    expect(dialog.querySelector(".wi-mclose")).toBeNull();
    workItemDetail.mockResolvedValue({ ...mr, state: "done", merged: true });
    await act(async () => confirmMerge().click());
    expect(workItemMerge).toHaveBeenCalledTimes(1);
    expect(workItemMerge).toHaveBeenCalledWith({ provider: "gitlab", key: mrRef.key, sha: SHA, method: "squash", url: mrRef.url, base: "main" });
    expect(document.querySelector(".wi-dmergewhy")?.textContent).toBe(t("wi.merge_done"));
    expect(mergeButton()).toBeUndefined();
  });

  it("says a GitLab merge request moved, and that nothing was merged", async () => {
    workItemDetail.mockReset();
    workItemMerge.mockReset();
    workItemDetail.mockResolvedValue(mr);
    workItemMerge.mockResolvedValue({ error: { code: "head_changed", message: "moved" } });
    await render([], undefined, mrRef, true);
    await act(async () => mergeButton()!.click());
    await act(async () => confirmMerge().click());
    expect(document.querySelector(".wi-dmergewhy")?.textContent).toBe(t("wi.merge_head_changed_mr"));
  });

  it("does not call a lost answer a failure, and takes the confirm away", async () => {
    for (const lost of [() => Promise.resolve({ error: { code: "merge_unknown", message: "answered 502" } }), () => Promise.reject(new Error("cut"))]) {
      workItemDetail.mockReset();
      workItemMerge.mockReset();
      workItemDetail.mockResolvedValue(mr);
      workItemMerge.mockImplementation(lost);
      await render([], undefined, { ...mrRef, id: String(lost) }, true);
      await act(async () => mergeButton()!.click());
      await act(async () => confirmMerge().click());
      expect(document.querySelector(".wi-dmergewhy")?.textContent).toBe(t("wi.merge_unknown", { name: "GitLab" }));
      expect(confirmMerge()).toBeUndefined();
      expect(workItemDetail).toHaveBeenCalledTimes(2);
    }
  });

  it("keeps the dialog and says why when the forge refused", async () => {
    workItemDetail.mockReset();
    workItemMerge.mockReset();
    workItemDetail.mockResolvedValue(mr);
    workItemMerge.mockResolvedValue({ error: { code: "not_mergeable", message: "nope" } });
    await render([], undefined, mrRef, true);
    await act(async () => mergeButton()!.click());
    await act(async () => confirmMerge().click());
    expect(confirmMerge().closest("[role=dialog], .confirm-overlay, .ui-modal")!.textContent).toContain(t("wi.merge_failed", { message: "nope" }));
  });

  it("shows no other server's item when an automatic re-read finds the connection replaced", async () => {
    vi.useFakeTimers();
    try {
      workItemDetail.mockReset();
      workItemDetail.mockResolvedValueOnce({ ...mr, mergeableState: "unstable", checks: { state: "pending", total: 1, failed: 0, pending: 1 } });
      workItemDetail.mockResolvedValue({ ...mr, title: "Not this one", url: "https://git.example/sub/grp/proj/-/merge_requests/12" });
      await render([], undefined, mrRef, true);
      expect(document.querySelector(".wi-dtitle")?.textContent).toBe("Fix");
      await act(async () => vi.advanceTimersByTimeAsync(60_000));
      expect(workItemDetail).toHaveBeenCalledTimes(2);
      expect(document.body.textContent).not.toContain("Not this one");
      expect(document.querySelector(".wi-dlive-why")?.textContent).toBe(t("wi.detail_forge_moved", { name: "GitLab" }));
      expect(mergeButton()?.disabled ?? true).toBe(true);
    } finally {
      vi.useRealTimers();
    }
  });

  it("offers no Merge without the Agent's word, or on an answer whose page is not the item's", async () => {
    for (const over of [{ canMerge: false }, { canMerge: undefined }, { url: "" }, { url: "https://git.example/grp/other/-/merge_requests/12" }]) {
      workItemDetail.mockReset();
      workItemDetail.mockResolvedValue({ ...mr, ...over });
      await render([], undefined, { ...mrRef, id: JSON.stringify(over) }, true);
      expect(document.querySelector(".wi-dtitle")?.textContent, JSON.stringify(over)).toBe("Fix");
      expect(mergeButton(), JSON.stringify(over)).toBeUndefined();
    }
  });

  it("offers a Gitea pull request's merge methods, and says why a red one cannot be merged", async () => {
    const gitea: WorkItem = { ...forgeRef, provider: "gitea", key: "gitea.example/o/r#6", url: "https://gitea.example/o/r/pulls/6", repo: "gitea.example/o/r" };
    const pr = {
      ...mr, provider: "gitea", key: gitea.key, url: gitea.url, mergeMethods: ["merge", "rebase_merge", "fast_forward"], defaultMergeMethod: "rebase_merge",
    };
    workItemDetail.mockReset();
    workItemDetail.mockResolvedValue(pr);
    await render([], undefined, gitea, true);
    await act(async () => mergeButton()!.click());
    const sel = document.querySelector<HTMLSelectElement>(".wi-dfacts select")!;
    expect([...sel.options].map((o) => o.value)).toEqual(["merge", "rebase_merge", "fast_forward"]);
    expect(sel.value).toBe("rebase_merge");
    workItemDetail.mockResolvedValue({ ...pr, mergeableState: "unstable", checks: { state: "failure", total: 2, failed: 1, pending: 0 } });
    await render([], undefined, { ...gitea, id: "red" }, true);
    expect(mergeButton()!.disabled).toBe(true);
    expect(document.querySelector(".wi-dmergewhy")?.textContent).toBe(t("wi.merge_why_unstable"));
  });

  it("waits for the read to tell a Gitea issue from a pull request", async () => {
    workItemDetail.mockReset();
    let answer: (v: unknown) => void = () => {};
    workItemDetail.mockReturnValue(new Promise((r) => (answer = r)));
    const gitea: WorkItem = { ...forgeRef, provider: "gitea", key: "gitea.example/o/r#6", url: "https://gitea.example/o/r/issues/6", repo: "gitea.example/o/r" };
    await render([], undefined, gitea, true);
    expect(document.querySelector(".ui-modal-foot a.wi-dopen")).toBeNull();
    await act(async () =>
      answer({ provider: "gitea", key: "gitea.example/o/r#6", kind: "pr", title: "Add CI", state: "open", url: "https://gitea.example/o/r/pulls/6" }),
    );
    expect(document.querySelector<HTMLAnchorElement>(".ui-modal-foot a.wi-dopen")?.href).toBe("https://gitea.example/o/r/pulls/6");
  });
});

// #6460: workflows held for approval keep the panel re-reading, and a re-read may miss the source
// that reported them or a failure beside them.
describe("WorkItemDetailModal CI row over a partial re-read", () => {
  it("keeps the earlier line, says so and keeps reading until a whole answer", async () => {
    const pr: WorkItem = { ...item, id: "pr-held", provider: "github", kind: "pr", key: "acme/web#3", url: "https://github.com/acme/web/pull/3" };
    const answer = (checks: Record<string, unknown>, checksRead: boolean, checksPartial = !checksRead) => ({
      provider: "github", key: pr.key, kind: "pr", title: "Login", state: "open", url: pr.url, headSha: "a",
      mergeable: "clean", mergeableState: "blocked", checks, checksRead, checksPartial,
    });
    const passed = { state: "success", total: 1, failed: 0, pending: 0 };
    const row = () => [...document.querySelectorAll(".wi-dfacts dd")].map((d) => d.textContent ?? "");
    const red = t("wi.detail_checks_failed_approval", { failed: 1, total: 2, awaiting: 1 });
    const kept = `${red} ${t("wi.detail_checks_kept")}`;
    vi.useFakeTimers();
    try {
      workItemDetail.mockReset();
      workItemDetail.mockResolvedValueOnce(answer({ state: "failure", total: 2, failed: 1, pending: 1, awaitingApproval: 1 }, true));
      // The workflow runs not read: only the green check is left to see.
      workItemDetail.mockResolvedValueOnce(answer(passed, false));
      // The same with a red still in sight: it counts as read, and nothing is running.
      workItemDetail.mockResolvedValueOnce(answer({ state: "failure", total: 1, failed: 1, pending: 0 }, true, true));
      workItemDetail.mockResolvedValue(answer(passed, true));
      await render([], undefined, pr);
      expect(row()).toContain(red);
      await act(async () => vi.advanceTimersByTimeAsync(15_000));
      expect(row()).toContain(kept);
      await act(async () => vi.advanceTimersByTimeAsync(20_000));
      expect(row()).toContain(kept);
      await act(async () => vi.advanceTimersByTimeAsync(30_000));
      expect(row()).toContain(t("wi.detail_checks_ok", { total: 1 }));
      await act(async () => vi.advanceTimersByTimeAsync(120_000));
      expect(workItemDetail).toHaveBeenCalledTimes(4);
    } finally {
      vi.useRealTimers();
    }
  });

  // #6464: a first read that missed a source says so, and so does the disabled Merge note worded
  // from the CI line while that line is partial.
  it("marks a partial first read and words the Merge note as possibly out of date", async () => {
    const pr: WorkItem = { ...item, id: "pr-partial", provider: "github", kind: "pr", key: "acme/web#4", url: "https://github.com/acme/web/pull/4" };
    const base = {
      provider: "github", key: pr.key, kind: "pr", title: "Login", state: "open", url: pr.url, headSha: "a",
      mergeable: "clean", mergeableState: "unstable", canMerge: true, mergeMethods: ["merge"], defaultMergeMethod: "merge",
    };
    const row = () => [...document.querySelectorAll(".wi-dfacts dd")].map((d) => d.textContent ?? "");
    const kept = ` ${t("wi.detail_checks_kept")}`;
    const red = t("wi.detail_checks_failed", { failed: 1, total: 2 });
    const why = () => document.querySelector(".wi-dmergewhy")?.textContent;
    const checks = { state: "failure", total: 2, failed: 1, pending: 0 };
    workItemDetail.mockReset();
    // A red counts as read however little else answered; the rest of the line may be missing.
    workItemDetail.mockResolvedValue({ ...base, checks, checksRead: true, checksPartial: true });
    await render([], undefined, pr);
    expect(row()).toContain(red + kept);
    expect(why()).toBe(t("wi.merge_why_unstable") + kept);
    workItemDetail.mockReset();
    workItemDetail.mockResolvedValue({ ...base, checks, checksRead: true, checksPartial: false });
    await render([], undefined, { ...pr, id: "pr-whole" });
    expect(row()).toContain(red);
    expect(row().join("|")).not.toContain(t("wi.detail_checks_kept"));
    expect(why()).toBe(t("wi.merge_why_unstable"));
    // A partial GitHub read that found no check at all is not "no CI": the row says it could not tell.
    workItemDetail.mockReset();
    workItemDetail.mockResolvedValue({ ...base, checks: { state: "", total: 0, failed: 0, pending: 0 }, checksRead: false, checksPartial: true });
    await render([], undefined, { ...pr, id: "pr-empty-partial" });
    expect(row()).toContain(t("wi.detail_checks_kept"));
    workItemDetail.mockReset();
    workItemDetail.mockResolvedValue({ ...base, checks: { state: "", total: 0, failed: 0, pending: 0 }, checksRead: true, checksPartial: false });
    await render([], undefined, { ...pr, id: "pr-empty-whole" });
    expect(row()).not.toContain(t("wi.detail_checks_kept"));
  });
});
