// Linking a session to a work item by hand (#6060): which sessions the panel offers, what is
// sent to the Agent, and that the row is there without waiting for the next list poll.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const sessionLinkItem = vi.fn();
const sessionUnlinkItem = vi.fn();
vi.mock("../../core/api/client.ts", async (orig) => ({
  ...(await orig<typeof import("../../core/api/client.ts")>()),
  api: vi.fn(async () => ({ sessions: [] })),
  sessionLinkItem: (...a: unknown[]) => sessionLinkItem(...a),
  sessionUnlinkItem: (...a: unknown[]) => sessionUnlinkItem(...a),
}));
const workItemDetail = vi.fn();
vi.mock("./api.ts", async (orig) => ({
  ...(await orig<typeof import("./api.ts")>()),
  workItemDetail: (...a: unknown[]) => workItemDetail(...a),
  workItemList: vi.fn(async () => ({ items: [], queries: [], sessions: [] })),
}));

const { WorkItemModalHost } = await import("./WorkItemModalHost.tsx");
const { useWorkItemModal } = await import("./modal.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { t } = await import("../../lib/i18n/index.ts");
type WorkItem = import("./read.ts").WorkItem;
type Session = import("../../types/session.ts").Session;

const item: WorkItem = {
  id: "1",
  queryId: "q1",
  provider: "github",
  kind: "issue",
  key: "acme/web#45",
  title: "Login",
  state: "open",
  url: "https://github.com/acme/web/issues/45",
  assignee: "",
  labels: [],
  labelColors: {},
  repo: "acme/web",
  updatedAt: "",
  checks: { state: "", total: 0, failed: 0, pending: 0 },
  mergeable: "",
};

const session = (name: string, over: Partial<Session> = {}): Session =>
  ({ name, kind: "claude", title: `Title ${name}`, alive: true, createdAt: "2026-11-01T00:00:00Z", ...over }) as Session;

const linkOf = (role = "working") => ({ provider: "github", key: "acme/web#45", role });

let root: Root | null = null;
let host: HTMLDivElement;

const open = async (row: WorkItem = item, reference = false) => {
  await act(async () => {
    useWorkItemModal.getState().openDetail(row, { reference });
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <WorkItemModalHost />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
};

const addButton = () => document.querySelector<HTMLButtonElement>(".wi-dlinkadd");
const selects = () => [...document.querySelectorAll<HTMLSelectElement>(".confirm select")];
const choices = () => [...selects()[0].options].filter((o) => o.value).map((o) => o.value);
const buttonNamed = (label: string) =>
  [...document.querySelectorAll<HTMLButtonElement>(".confirm-actions button")].find((b) => b.textContent === label)!;
const confirmButton = () => buttonNamed(t("wi.link_confirm"));
const rowTexts = () => [...document.querySelectorAll(".wi-dsrow")].map((r) => r.textContent || "");
const alertText = () => document.querySelector(".confirm [role=alert]")?.textContent;
const hint = () => document.querySelector(".confirm .wi-shint")?.textContent;

const pick = async (index: number, value: string) => {
  const el = selects()[index];
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("change", { bubbles: true }));
  });
};
const openDialog = async () => {
  await act(async () => addButton()!.click());
};

beforeEach(() => {
  sessionLinkItem.mockReset().mockResolvedValue({ changed: true, links: [linkOf()] });
  sessionUnlinkItem.mockReset().mockResolvedValue({ changed: true });
  workItemDetail.mockReset().mockResolvedValue({ error: { code: "provider_error", message: "x" } });
  useWorkspaceStore.setState({ state: "running" });
  useSessionsStore.setState({ sessions: [session("sone"), session("stwo", { alive: false })], refresh: vi.fn(async () => {}) });
  useWorkItemModal.getState().close();
  localStorage.clear();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
});

describe("linking a session from the work item panel", () => {
  it("offers only sessions that do not hold the item yet, running ones first", async () => {
    useSessionsStore.setState({
      sessions: [
        session("sstopped", { alive: false }),
        session("sheld", { links: [{ provider: "GitHub", key: "ACME/web#45", role: "watching" }] }),
        session("srunning"),
      ],
    });
    await open();
    await openDialog();
    expect(choices()).toEqual(["srunning", "sstopped"]);
  });

  it("sends the item's coordinates and shows the row without a list poll", async () => {
    await open();
    expect(rowTexts()).toEqual([]);
    await openDialog();
    expect(confirmButton().disabled).toBe(true);
    await pick(0, "stwo");
    await pick(1, "reviewing");
    sessionLinkItem.mockResolvedValue({ changed: true, links: [linkOf("reviewing")] });
    await act(async () => confirmButton().click());
    expect(sessionLinkItem).toHaveBeenCalledWith("stwo", {
      provider: "github",
      key: "acme/web#45",
      role: "reviewing",
      title: "Login",
      url: "https://github.com/acme/web/issues/45",
    });
    expect(selects()).toEqual([]);
    expect(rowTexts()).toHaveLength(1);
    expect(rowTexts()[0]).toContain("Title stwo");
    expect(rowTexts()[0]).toContain(t("wi.link_role.reviewing"));
  });

  it("keeps the dialog open with the Agent's refusal", async () => {
    sessionLinkItem.mockResolvedValue({ error: { code: "not_found", message: "no such session" } });
    await open();
    await openDialog();
    await pick(0, "sone");
    await act(async () => confirmButton().click());
    expect(alertText()).toBeTruthy();
    expect(rowTexts()).toEqual([]);
  });

  it("says so when the session is full and the item was not added", async () => {
    sessionLinkItem.mockResolvedValue({ changed: false, links: [] });
    await open();
    await openDialog();
    await pick(0, "sone");
    await act(async () => confirmButton().click());
    expect(alertText()).toBe(t("wi.link_full"));
  });

  it.each([
    ["an answer with no links (a proxy's non-JSON 200)", () => sessionLinkItem.mockResolvedValue({})],
    ["links that are not a list", () => sessionLinkItem.mockResolvedValue({ links: "x" })],
    ["an error with an empty message", () => sessionLinkItem.mockResolvedValue({ error: { code: "no_such_code", message: "" } })],
    ["a rejected request", () => sessionLinkItem.mockRejectedValue(new Error(""))],
  ])("does not take %s for success", async (_what, arrange) => {
    arrange();
    await open();
    await openDialog();
    await pick(0, "sone");
    await act(async () => confirmButton().click());
    expect(alertText()).toBe(t("err.unknown"));
    expect(confirmButton().disabled).toBe(false);
    expect(useSessionsStore.getState().sessions[0].links).toBeUndefined();
  });

  it("sends what the live read resolved for a referenced pull request", async () => {
    workItemDetail.mockResolvedValue({
      provider: "github",
      key: "acme/web#7",
      kind: "pr",
      title: "Resolved title",
      state: "open",
      url: "https://github.com/acme/web/pull/7",
    });
    await open({ ...item, key: "acme/web#7", title: "", url: "https://github.com/acme/web/issues/7" }, true);
    await openDialog();
    expect(hint()).toBe(t("wi.link_pr_feedback"));
    await pick(0, "sone");
    await act(async () => confirmButton().click());
    expect(sessionLinkItem).toHaveBeenCalledWith("sone", expect.objectContaining({
      title: "Resolved title",
      url: "https://github.com/acme/web/pull/7",
    }));
  });

  it("sends a cached pull request's live title, and no trailing slash", async () => {
    workItemDetail.mockResolvedValue({
      provider: "bitbucket",
      key: "acme/web#7",
      kind: "pr",
      title: "New title",
      state: "open",
      url: "https://bitbucket.org/acme/web/pull-requests/7/",
    });
    await open({ ...item, provider: "bitbucket", kind: "pr", key: "acme/web#7", title: "Old title" });
    await openDialog();
    await pick(0, "sone");
    await act(async () => confirmButton().click());
    expect(sessionLinkItem).toHaveBeenCalledWith("sone", expect.objectContaining({
      title: "New title",
      url: "https://bitbucket.org/acme/web/pull-requests/7",
    }));
  });

  it("disarms the confirmation when the chosen session leaves the list", async () => {
    await open();
    await openDialog();
    await pick(0, "sone");
    expect(confirmButton().disabled).toBe(false);
    await act(async () => useSessionsStore.setState({ sessions: [session("stwo")] }));
    expect(confirmButton().disabled).toBe(true);
  });

  it("drops a late answer after a tenant switch", async () => {
    let answer!: (r: unknown) => void;
    sessionLinkItem.mockReturnValue(new Promise((resolve) => (answer = resolve)));
    await open();
    await openDialog();
    await pick(0, "sone");
    await act(async () => confirmButton().click());
    await act(async () => useTenantStore.setState({ tenant: "other" }));
    await act(async () => answer({ links: [linkOf()] }));
    expect(useSessionsStore.getState().sessions[0].links).toBeUndefined();
    useTenantStore.setState({ tenant: "" });
  });

  it("offers a session again right after its link was removed here, and shows it once linked", async () => {
    useSessionsStore.setState({ sessions: [session("sone", { links: [{ provider: "github", key: "acme/web#45", role: "working" }] })] });
    await open();
    expect(addButton()).toBeNull();
    await act(async () => document.querySelector<HTMLButtonElement>(".wi-dunlink")!.click());
    await act(async () => buttonNamed(t("wi.unlink_confirm")).click());
    expect(rowTexts()).toEqual([]);
    await openDialog();
    await pick(0, "sone");
    await act(async () => confirmButton().click());
    expect(rowTexts()).toHaveLength(1);
  });

  it("warns about PR feedback only for a pull request linked as working", async () => {
    await open();
    await openDialog();
    expect(hint()).toBeUndefined();
    act(() => useWorkItemModal.getState().close());
    await open({ ...item, kind: "pr", key: "acme/web#7", url: "https://github.com/acme/web/pull/7" });
    await openDialog();
    expect(hint()).toBe(t("wi.link_pr_feedback"));
    await pick(1, "watching");
    expect(hint()).toBeUndefined();
  });

  it("offers nothing while the workspace is stopped", async () => {
    useWorkspaceStore.setState({ state: "stopped" });
    await open();
    expect(addButton()).toBeNull();
  });

  it("offers nothing for a reference whose kind could not be read", async () => {
    await open({ ...item, title: "" }, true);
    expect(workItemDetail).toHaveBeenCalled();
    expect(addButton()).toBeNull();
  });
});

describe("linking a session to a forge item", () => {
  const forgeItem: WorkItem = {
    ...item,
    provider: "gitlab",
    key: "git.example/grp/proj#3",
    title: "Typo",
    url: "https://git.example/team-a/grp/proj/-/issues/3",
    repo: "",
  };
  const answer = (base: string) => ({
    provider: "gitlab",
    key: "git.example/grp/proj#3",
    kind: "issue",
    title: "Typo",
    state: "open",
    url: `${base}/grp/proj/-/issues/3`,
  });

  it("offers the link once a read under the item's own base has answered", async () => {
    workItemDetail.mockResolvedValue(answer("https://git.example/team-a"));
    await open(forgeItem, true);
    expect(addButton()).not.toBeNull();
  });

  it("links a session that holds another server's item of the same key, and says when an older Agent kept that one", async () => {
    const at = (base: string) => ({ provider: "gitlab", key: forgeItem.key, role: "working" as const, url: `https://git.example/${base}/grp/proj/-/issues/3` });
    useSessionsStore.setState({ sessions: [session("sold", { links: [at("team-b")] }), session("snow", { links: [at("team-a")] })] as Session[] });
    workItemDetail.mockResolvedValue(answer("https://git.example/team-a"));
    sessionLinkItem.mockResolvedValue({ changed: false, links: [at("team-b")] });
    await open(forgeItem, true);
    await openDialog();
    expect(choices()).toEqual(["sold"]);
    await pick(0, "sold");
    await act(async () => confirmButton().click());
    expect(alertText()).toBe(t("wi.link_other_server"));
    sessionLinkItem.mockResolvedValue({ changed: true, links: [at("team-a")] });
    await act(async () => confirmButton().click());
    expect(document.querySelector(".confirm")).toBeNull();
  });

  it("offers no link while the forge has not answered, or answered from another server", async () => {
    await open(forgeItem, true); // the read failed
    expect(addButton()).toBeNull();
    act(() => root?.unmount());
    root = createRoot(host);
    workItemDetail.mockResolvedValue(answer("https://git.example/team-b"));
    await open(forgeItem, true);
    expect(addButton()).toBeNull();
    expect(sessionLinkItem).not.toHaveBeenCalled();
  });
});

describe("linking a session to a forge item whose answer cannot be placed", () => {
  const forgeItem: WorkItem = {
    ...item,
    provider: "gitlab",
    key: "git.example/grp/proj#3",
    title: "Typo",
    url: "https://git.example/team-a/grp/proj/-/issues/3",
    repo: "",
  };

  it("offers no link for an answer whose page is not the key's", async () => {
    workItemDetail.mockResolvedValue({ provider: "gitlab", key: "git.example/grp/proj#3", kind: "issue", title: "Typo", state: "open", url: "https://elsewhere.example/x" });
    await open(forgeItem, true);
    expect(addButton()).toBeNull();
    // The page link is the one the item was linked with.
    expect(document.querySelector<HTMLAnchorElement>(".wi-dopen")?.href).toBe(forgeItem.url);
  });

  it("refuses an answer for another key, and its page", async () => {
    workItemDetail.mockResolvedValue({
      provider: "gitlab", key: "git.example/grp/other#9", kind: "issue", title: "Other", state: "open",
      url: "https://git.example/team-a/grp/other/-/issues/9",
    });
    await open(forgeItem, true);
    expect(addButton()).toBeNull();
    expect(document.querySelector<HTMLAnchorElement>(".wi-dopen")?.href).toBe(forgeItem.url);
    expect(document.body.textContent).not.toContain("Other");
  });

  // That link is another item's: it is not this panel's to remove.
  it("shows no session linked to another server's item of the same key, nor a way to unlink it", async () => {
    const at = (base: string) => ({ provider: "gitlab", key: forgeItem.key, role: "working" as const, url: `https://git.example/${base}/grp/proj/-/issues/3` });
    useSessionsStore.setState({
      sessions: [session("sold", { links: [at("team-b")] }), session("snow", { links: [at("team-a")] })] as Session[],
    });
    await open(forgeItem);
    expect(rowTexts()).toHaveLength(1);
    expect(rowTexts()[0]).toContain("snow");
    expect(document.querySelectorAll(".wi-dunlink")).toHaveLength(1);
    // The page goes with the removal, so the Agent refuses it if the link names another server by now.
    await act(async () => document.querySelector<HTMLButtonElement>(".wi-dunlink")!.click());
    await act(async () => buttonNamed(t("wi.unlink_confirm")).click());
    expect(sessionUnlinkItem).toHaveBeenCalledWith("snow", "gitlab", forgeItem.key, forgeItem.url);
  });
});
