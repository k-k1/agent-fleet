// The Terminal view (ADR 0142 decision 10): shells by place, SSM logins by machine labelled from
// the registered hosts, the header's actions, and the reveal a count chip asks for.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Session } from "../../types/session.ts";

const LIST = { root: "/home/dev/spaces", spaces: [{ folder: "q3-abcdef", name: "Q3 report", dir: "/home/dev/spaces/q3-abcdef" }] };
let HOSTS: unknown[] = [{ id: "h1", alias: "build box", profileId: "p", region: "ap-northeast-1", instanceId: "i-aaa", documentName: "" }];
const PROFILE_OPS = { id: "p", name: "ops", label: "ops", accountId: "111122223333", region: "ap-northeast-1" };
const PROFILE_AUDIT = { ...PROFILE_OPS, id: "p-audit", name: "audit", label: "audit" };
let profiles: Array<Omit<typeof PROFILE_OPS, "name"> & { name?: string }>;
let tenant = "";
let hostsGate: Promise<void> | null = null;
const api = vi.fn(async (url: string): Promise<unknown> => {
  if (url.startsWith("api/spaces")) return LIST;
  if (url.startsWith("api/ssm/hosts")) {
    const answer = HOSTS;
    if (hostsGate) await hostsGate;
    return answer;
  }
  if (url.startsWith("api/ssm/profiles")) return profiles;
  return {};
});
const HOST_AUDIT = { id: "h-audit", alias: "audit box", profileId: "p-audit", region: "ap-northeast-1", instanceId: "i-aaa", documentName: "AF-Shell" };
const create = vi.fn(async (..._args: unknown[]): Promise<unknown> => ({ error: "test refusal" }));
const sessionDelete = vi.fn(async (..._a: unknown[]) => ({ ok: true, status: 200 }));

vi.mock("../../core/api/client.ts", () => ({
  apiJSON: (...args: unknown[]) => create(...args),
  api: (url: string) => api(url),
  raw: async () => ({ ok: true, status: 200 }),
  sessionDelete: (...a: unknown[]) => sessionDelete(...a),
  errText: () => "",
  errDetail: () => "",
  sessionSetLock: async () => ({ ok: true }),
  sessionKeepAwake: async () => ({ ok: true }),
  sessionStopAfterTurn: async () => ({ ok: true }),
  isTransientErr: (d: { error?: { status?: number } }) => (d?.error?.status ?? 0) >= 500,
  getTenant: () => tenant,
  getUser: () => "",
}));

const { TerminalsSection } = await import("./TerminalsSection.tsx");
const { SessionModals } = await import("../sessions/SessionModals.tsx");
const { useSessionUI } = await import("../sessions/ui.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useReposStore } = await import("../repos/store.ts");
const { useSpacesStore } = await import("../spaces/store.ts");
const { useTerminalReveal } = await import("./store.ts");
const { ViewShownContext } = await import("../../lib/viewShown.ts");
const { getSettings, setSettings } = await import("../../lib/settings.ts");
const { useSettingsUI } = await import("../settings/store.ts");

const { useWorkspaceStore } = await import("../../core/store/workspace.ts");

let root: Root | null = null;
let host: HTMLDivElement;

const flush = () =>
  act(async () => {
    await new Promise((r) => setTimeout(r, 5));
  });

async function render(shown = true, settle = true): Promise<void> {
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <ViewShownContext.Provider value={shown}>
            <SessionModals />
            <TerminalsSection />
          </ViewShownContext.Provider>
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
  if (settle) await flush();
}

const sess = (name: string, extra: Partial<Session> = {}): Session => ({ name, kind: "shell", alive: true, createdAt: "2026-11-01T00:00:00Z", ...extra });
const ssm = (name: string, target: string, extra: Partial<Session> = {}): Session =>
  sess(name, { kind: "ssm", ssm: { target, region: "ap-northeast-1", accountId: "111122223333", profile: "ops" }, ...extra });
const heads = () => [...host.querySelectorAll(".term-group-row .space-group-name")].map((e) => e.textContent);
const subs = () => [...host.querySelectorAll(".term-group-sub")].map((e) => e.textContent);

beforeEach(() => {
  localStorage.clear();
  api.mockClear();
  create.mockClear();
  useSessionsStore.setState({ sessions: [] });
  useSessionUI.getState().dismiss("ssmLogin");
  useWorkspaceStore.setState({ state: "running" });
  sessionDelete.mockClear();
  tenant = "";
  useSettingsUI.setState({ settingsOpen: false });
  hostsGate = null;
  profiles = [PROFILE_OPS, PROFILE_AUDIT];
  HOSTS = [{ id: "h1", alias: "build box", profileId: "p", region: "ap-northeast-1", instanceId: "i-aaa", documentName: "" }];
  setSettings({ workingSets: [], workingSetActive: "" });
  useSpacesStore.getState().clear();
  useTerminalReveal.setState({ key: null, n: 0 });
  useReposStore.setState({ repos: [{ name: "app" }] });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  // jsdom has no layout: the reveal scrolls its target into view.
  Element.prototype.scrollIntoView = vi.fn();
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
});

describe("Terminal view", () => {
  it("says there is nothing yet, and offers no tidy", async () => {
    useSessionsStore.setState({ sessions: [] });
    await render();
    expect(host.textContent).toContain("No shell or SSM session");
    expect(host.querySelector<HTMLButtonElement>('button[aria-label="Delete stopped shell and SSM sessions"]')!.disabled).toBe(true);
  });

  it("lists shells by place and SSM logins by machine, named from the registered hosts", async () => {
    useSessionsStore.setState({
      sessions: [
        sess("h", { dir: "/home/dev" }),
        sess("r", { repo: "app", dir: "/home/dev/repos/app" }),
        sess("s", { repo: "q3-abcdef", dir: "/home/dev/spaces/q3-abcdef", space: "q3-abcdef" }),
        ssm("m1", "i-aaa"),
        ssm("m2", "i-aaa", { ssm: { target: "i-aaa", region: "ap-northeast-1", accountId: "111122223333", profile: "audit", document: "AF-Shell" } }),
        ssm("m3", "i-zzz"),
        sess("agent", { kind: "claude", repo: "app" }),
      ],
    });
    await render();
    expect(heads()).toEqual(["Home", "app", "Q3 report", "build box", "i-zzz"]);
    expect(api).toHaveBeenCalledWith("api/ssm/hosts");
    // The alias took the instance id's place, so the id moves to the line beside it; the account
    // and region tell machines with one id apart.
    expect(subs()).toContain("i-aaa · 111122223333 · ap-northeast-1");
    // Two profiles on one machine are one group; the row says which one it is.
    expect(host.querySelectorAll("[data-term-group^='ssm:']").length).toBe(2);
    const rows = [...host.querySelectorAll(".term-card-meta")].map((e) => e.textContent ?? "");
    expect(rows.some((t) => t.includes("ops"))).toBe(true);
    expect(rows.some((t) => t.includes("audit · AF-Shell"))).toBe(true);
    // No agent session in here.
    expect(host.querySelectorAll(".sess-row").length).toBe(6);
    // Nothing between the tree and a group head or a session keeps list semantics.
    for (const li of host.querySelectorAll("[role=tree] li")) expect(li.getAttribute("role")).toBe("presentation");
    expect(host.querySelector("[data-term-group]")!.getAttribute("aria-level")).toBe("1");
    expect(host.querySelector(".sess-btn")!.getAttribute("aria-level")).toBe("2");
  });

  it("scrolls to and focuses the group a chip asked for, on a view mounted by that very request", async () => {
    useSessionsStore.setState({ sessions: [sess("h", { dir: "/home/dev" }), sess("r", { repo: "app", dir: "/home/dev/repos/app" })] });
    // The request that shows the view comes before the view exists.
    act(() => useTerminalReveal.getState().reveal("shell:repo:app"));
    await render();
    await act(async () => {
      await new Promise((r) => requestAnimationFrame(() => r(null)));
    });
    expect(document.activeElement?.getAttribute("data-term-group")).toBe("shell:repo:app");
    // A later request for another place moves it.
    act(() => useTerminalReveal.getState().reveal("shell:home"));
    await act(async () => {
      await new Promise((r) => requestAnimationFrame(() => r(null)));
    });
    expect(document.activeElement?.getAttribute("data-term-group")).toBe("shell:home");
  });

  it("builds group ids without whitespace so aria-owns reads one idref", async () => {
    useReposStore.setState({ repos: [{ name: "My Project" }] });
    useSessionsStore.setState({ sessions: [sess("r", { repo: "My Project", dir: "/home/dev/repos/My Project" })] });
    await render();
    const owns = [...host.querySelectorAll("[aria-owns]")].map((e) => e.getAttribute("aria-owns") ?? "");
    expect(owns.length).toBeGreaterThan(0);
    for (const o of owns) {
      expect(/\s/.test(o)).toBe(false);
      expect(host.querySelector(`[id="${o}"]`)).not.toBeNull();
    }
  });

  it("tidies the stopped terminals only: not a running one, not a locked one", async () => {
    useSessionsStore.setState({
      sessions: [
        sess("up", { dir: "/home/dev" }),
        sess("down1", { dir: "/home/dev", alive: false }),
        ssm("down2", "i-aaa", { alive: false }),
        sess("kept", { dir: "/home/dev", alive: false, locked: true }),
      ],
    });
    await render();
    const tidy = host.querySelector<HTMLButtonElement>('button[aria-label="Delete stopped shell and SSM sessions"]')!;
    expect(tidy.disabled).toBe(false);
    await act(async () => tidy.click());
    // The confirmation names what it will delete: the two stopped, unlocked ones.
    const confirm = [...document.querySelectorAll("button")].find((b) => b.textContent === "Clean up 2");
    expect(confirm).toBeTruthy();
    await act(async () => confirm!.click());
    // Without `stop`: a session that was resumed while the dialog was open is refused by the
    // Agent instead of being stopped and trashed.
    expect(sessionDelete.mock.calls.map(([n, o]) => [n, o]).sort()).toEqual([
      ["down1", { stop: false }],
      ["down2", { stop: false }],
    ]);
  });

  it("asks for the hosts again when the view comes back on screen, and names the machine by the new alias", async () => {
    useSessionsStore.setState({ sessions: [ssm("m1", "i-aaa")] });
    await render(false);
    // Nothing is read while the view is off screen.
    expect(api).not.toHaveBeenCalledWith("api/ssm/hosts");
    await render(true);
    expect(heads()).toEqual(["build box"]);
    // A host renamed in Settings meanwhile.
    HOSTS = [{ id: "h1", alias: "renamed", profileId: "p", region: "ap-northeast-1", instanceId: "i-aaa", documentName: "" }];
    await render(false);
    expect(heads()).toEqual(["build box"]);
    await render(true);
    expect(heads()).toEqual(["renamed"]);
  });

  it("reads the hosts again when the Settings dialog over the view closes, without leaving the view", async () => {
    useSessionsStore.setState({ sessions: [ssm("m1", "i-aaa")] });
    await render(true);
    expect(heads()).toEqual(["build box"]);
    // Rename the host in Settings, a dialog laid over this view: the view stays selected and shown.
    await act(async () => useSettingsUI.setState({ settingsOpen: true }));
    HOSTS = [{ id: "h1", alias: "renamed", profileId: "p", region: "ap-northeast-1", instanceId: "i-aaa", documentName: "" }];
    await act(async () => useSettingsUI.setState({ settingsOpen: false }));
    await flush();
    expect(heads()).toEqual(["renamed"]);
  });

  it("falls back to the instance id when a read of the hosts gets no answer, and recovers on the next one", async () => {
    useSessionsStore.setState({ sessions: [ssm("m1", "i-aaa")] });
    await render(true);
    expect(heads()).toEqual(["build box"]);
    const base = api.getMockImplementation()!;
    api.mockImplementation(async (url: string) => {
      if (url.startsWith("api/ssm/hosts")) throw new Error("network");
      return base(url);
    });
    // Settings closes after a rename, and the read that follows is lost.
    await act(async () => useSettingsUI.setState({ settingsOpen: true }));
    await act(async () => useSettingsUI.setState({ settingsOpen: false }));
    await flush();
    expect(heads()).toEqual(["i-aaa"]);
    api.mockImplementation(base);
    HOSTS = [{ id: "h1", alias: "renamed", profileId: "p", region: "ap-northeast-1", instanceId: "i-aaa", documentName: "" }];
    await act(async () => useSettingsUI.setState({ settingsOpen: true }));
    await flush();
    expect(heads()).toEqual(["renamed"]);
  });

  it("names nothing when the profiles cannot be read, as the account of a host is in its profile", async () => {
    useSessionsStore.setState({ sessions: [ssm("m1", "i-aaa")] });
    const base = api.getMockImplementation()!;
    api.mockImplementation(async (url: string) => (url.startsWith("api/ssm/profiles") ? { error: { code: "http_500", status: 500 } } : base(url)));
    await render(true);
    expect(heads()).toEqual(["i-aaa"]);
    api.mockImplementation(base);
  });

  it("does not name this workspace's machines with an answer that came from another", async () => {
    useSessionsStore.setState({ sessions: [ssm("m1", "i-aaa")] });
    tenant = "t1";
    await render(true);
    expect(heads()).toEqual(["build box"]);
    // The tenant changes; the other workspace's answer is still on its way.
    let release!: () => void;
    hostsGate = new Promise((r) => (release = r));
    HOSTS = [];
    tenant = "t2";
    // A tenant switch replaces the session list, which is what re-renders the view.
    await act(async () => useSessionsStore.setState({ sessions: [ssm("m1", "i-aaa")] }));
    expect(heads()).toEqual(["i-aaa"]);
    release();
    await flush();
    expect(heads()).toEqual(["i-aaa"]);
  });

  it("shows a worktree's shells under a set that lists its parent, and leaves out a set's strangers", async () => {
    useReposStore.setState({ repos: [{ name: "app" }, { name: "scratch", worktree: true, parent: "app" }, { name: "other" }] });
    useSessionsStore.setState({
      sessions: [
        sess("w", { repo: "scratch", dir: "/home/dev/repos/scratch" }),
        sess("o", { repo: "other", dir: "/home/dev/repos/other" }),
      ],
    });
    setSettings({ workingSets: [{ id: "w1", name: "A", repos: ["app"], convs: [], sessions: [], schedules: [] }], workingSetActive: "w1" });
    await render();
    expect(heads()).toEqual(["app"]);
  });

  it("leaves a shell out of a set that lists only the copy of the same name, unless it was added directly", async () => {
    useReposStore.setState({ repos: [{ name: "app", path: "/home/dev/repos/app" }] });
    useSessionsStore.setState({ sessions: [sess("x", { repo: "app", dir: "/home/dev/notes/repos/app" })] });
    const set = { id: "w1", name: "A", repos: ["app"], convs: [], sessions: [] as string[], schedules: [] };
    setSettings({ workingSets: [set], workingSetActive: "w1" });
    await render();
    expect(heads()).toEqual([]);
    await act(async () => setSettings({ workingSets: [{ ...set, sessions: ["x"] }], workingSetActive: "w1" }));
    expect(heads()).toEqual(["Home"]);
  });

  it("consumes a reveal, so a view mounted again later does not jump back", async () => {
    useSessionsStore.setState({ sessions: [sess("h", { dir: "/home/dev" })] });
    act(() => useTerminalReveal.getState().reveal("shell:home"));
    await render();
    await act(async () => {
      await new Promise((r) => requestAnimationFrame(() => r(null)));
    });
    expect(useTerminalReveal.getState().key).toBeNull();
  });
});

const rowFor = (name: string) => [...host.querySelectorAll<HTMLButtonElement>(".sess-btn")].find((e) => e.title.endsWith("ID: " + name))!;

async function duplicate(name: string) {
  await act(async () => {
    rowFor(name).dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
  });
  await flush();
  const item = [...document.querySelectorAll<HTMLButtonElement>(".ui-menu-item")].find((e) => e.textContent?.trim() === "Duplicate");
  expect(item).toBeDefined();
  return item!;
}

describe("Terminal cards", () => {
  it("uses member titles before OSC titles, and keeps the original name in the tooltip", async () => {
    useSessionsStore.setState({ sessions: [
      sess("user", { title: "My shell", titleSetBy: "user", termTitle: "OSC ignored" }),
      sess("osc", { title: "Default shell", termTitle: "OSC title" }),
      sess("fallback", { title: "Fallback shell" }),
    ] });
    await render();
    expect(rowFor("user").textContent).toContain("My shell");
    expect(rowFor("user").textContent).not.toContain("OSC ignored");
    expect(rowFor("osc").textContent).toContain("OSC title");
    expect(rowFor("osc").title).toContain("Default shell");
    expect(rowFor("fallback").textContent).toContain("Fallback shell");
  });

  it("hides a uniform command but keeps varying paths and full tooltip metadata", async () => {
    useSessionsStore.setState({ sessions: [
      sess("one", { currentCommand: "bash", place: { kind: "home" }, dir: "/home/dev", currentPath: "/home/dev" }),
      sess("two", { currentCommand: "bash", place: { kind: "home" }, dir: "/home/dev", currentPath: "/home/dev/src" }),
    ] });
    await render();
    expect(rowFor("one").querySelector(".term-card-meta")?.textContent).toBe("~");
    expect(rowFor("two").querySelector(".term-card-meta")?.textContent).toBe("~/src");
    expect(rowFor("two").title).toContain("bash");
    await act(async () => useSessionsStore.setState({ sessions: [
      sess("one", { currentCommand: "bash" }),
      sess("two", { currentCommand: "bash" }),
    ] }));
    expect(host.querySelectorAll(".term-card-meta")).toHaveLength(0);
  });

  it("keeps SSM profile details and hides repeated commands only among visible live shells", async () => {
    const now = new Date().toISOString();
    setSettings({ workingSets: [{
      id: "w1", name: "Visible", repos: [], convs: [], schedules: [], sessions: ["one", "two", "down", "remote"],
    }], workingSetActive: "w1" });
    useSessionsStore.setState({ sessions: [
      sess("one", { currentCommand: "bash", currentPath: "/tmp/one", lastUsedAt: now }),
      sess("two", { currentCommand: "bash", currentPath: "/tmp/two", lastUsedAt: now }),
      sess("down", { alive: false }),
      sess("filtered", { currentCommand: "zsh" }),
      ssm("remote", "i-aaa", { currentCommand: "session-manager-plugin", currentPath: "/home/dev",
        ssm: { target: "i-aaa", profile: "audit", document: "AF-Shell" } }),
    ] });
    await render();
    expect(rowFor("filtered")).toBeUndefined();
    expect(rowFor("remote").querySelector(".term-card-meta")?.textContent).toBe("audit · AF-Shell");
    expect(rowFor("one").querySelector(".term-card-meta")?.textContent).toBe("/tmp/one");
    expect(rowFor("two").querySelector(".term-card-meta")?.textContent).toBe("/tmp/two");
    expect(rowFor("one").querySelector(".term-card-time")).not.toBeNull();
    expect(rowFor("two").querySelector(".term-card-time")).not.toBeNull();
  });

  it("keeps equal relative times on both cards and uses their second line when available", async () => {
    const now = new Date().toISOString();
    useSessionsStore.setState({ sessions: [
      sess("one", { currentCommand: "bash", lastUsedAt: now }),
      sess("two", { currentCommand: "zsh", lastUsedAt: now }),
    ] });
    await render();
    for (const name of ["one", "two"]) {
      expect(rowFor(name).querySelector(".term-card-secondary .term-card-time")?.textContent).toBe("just now");
    }
  });

  it("accepts a small clock skew, ages output out, and refreshes age when shown again", async () => {
    vi.useFakeTimers();
    try {
      const now = Date.now();
      useSessionsStore.setState({ sessions: [
        sess("live", { lastUsedAt: new Date(now + 2000).toISOString(), lastOutputAt: new Date(now + 2000).toISOString() }),
        sess("old", { lastUsedAt: new Date(now - 4 * 60000).toISOString() }),
        sess("skewed", { lastOutputAt: new Date(now + 60000).toISOString() }),
      ] });
      await render(true, false);
      expect(rowFor("live").querySelector(".term-card-activity")).not.toBeNull();
      expect(rowFor("skewed").querySelector(".term-card-activity")).toBeNull();
      expect(rowFor("old").title).toContain("Last used 4 minutes ago");
      await act(async () => vi.advanceTimersByTime(12_000));
      expect(rowFor("live").querySelector(".term-card-activity")).toBeNull();
      await render(false, false);
      vi.setSystemTime(now + 10 * 60000);
      await render(true, false);
      expect(rowFor("live").title).toContain("Last used 10 minutes ago");
      expect(rowFor("live").querySelector(".term-card-activity")).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("expires the output dot if the timer fires before the wall clock reaches the deadline", async () => {
    vi.useFakeTimers();
    const now = Date.now();
    const clock = vi.spyOn(Date, "now");
    try {
      useSessionsStore.setState({ sessions: [
        sess("live", { lastOutputAt: new Date(now).toISOString() }),
      ] });
      await render(true, false);
      expect(rowFor("live").querySelector(".term-card-activity")).not.toBeNull();
      clock.mockReturnValue(now + 9999);
      await act(async () => vi.advanceTimersByTime(10_000));
      expect(rowFor("live").querySelector(".term-card-activity")).not.toBeNull();
      clock.mockReturnValue(now + 10_000);
      await act(async () => vi.advanceTimersByTime(1));
      expect(rowFor("live").querySelector(".term-card-activity")).toBeNull();
    } finally {
      clock.mockRestore();
      vi.useRealTimers();
    }
  });

  it("uses stoppedAt for a stopped card and shows no live dot", async () => {
    useSessionsStore.setState({ sessions: [
      sess("down", { alive: false, stoppedAt: new Date(Date.now() - 5 * 60000).toISOString() }),
    ] });
    await render();
    expect(rowFor("down").closest(".sess-row--stopped")).not.toBeNull();
    expect(rowFor("down").querySelector(".term-card-time")?.textContent).toBe("5m ago");
    expect(rowFor("down").title).toContain("Stopped 5 minutes ago");
    expect(rowFor("down").querySelector(".term-card-activity")).toBeNull();
    expect(rowFor("down").querySelector(".term-card-meta")).toBeNull();
  });
});

describe("Duplicate terminal", () => {
  it.each([
    ["/home/dev/repos/app@topic/ui", "ui"],
    ["/home/dev/repos/app@topic-other/ui", undefined],
    ["/home/dev/repos/app@topic/../other", undefined],
  ])("starts a shell in the same worktree for %s", async (currentPath, subdir) => {
    const dir = "/home/dev/repos/app@topic";
    useReposStore.setState({ repos: [{ name: "app@topic", path: dir, worktree: true }] });
    useSessionsStore.setState({ sessions: [sess("shell", { repo: "app@topic", dir, currentPath })] });
    await render();
    const item = await duplicate("shell");
    await act(async () => item.click());
    expect(create).toHaveBeenCalledTimes(1);
    const [url, method, body] = create.mock.calls[0] as [string, string, { subdir?: string }];
    expect([url, method, body]).toEqual(["api/sessions", "POST", expect.objectContaining({ kind: "shell", dir: "repos/app@topic" })]);
    expect(body.subdir).toBe(subdir);
  });

  it("connects to the registered SSM host with its color", async () => {
    useSessionsStore.setState({ sessions: [ssm("remote", "i-aaa")] });
    await render();
    const item = await duplicate("remote");
    await act(async () => item.click());
    expect(create).toHaveBeenCalledWith("api/sessions", "POST", expect.objectContaining({
      kind: "ssm", ssm_host_id: "h1", color: expect.any(String),
    }));
  });

  it("disables Duplicate with a reason when the SSM host is unregistered", async () => {
    useSessionsStore.setState({ sessions: [ssm("remote", "i-zzz")] });
    await render();
    const item = await duplicate("remote");
    expect(item.disabled).toBe(true);
    expect(item.title).toMatch(/no longer registered/i);
    expect(create).not.toHaveBeenCalled();
  });
});

describe("Duplicate launch boundaries", () => {
  it.each([true, false])("resolves a matching profile and document when the matching host is registered (%s)", async (registered) => {
    HOSTS.push(
      { ...HOST_AUDIT, id: "wrong-document", documentName: "" },
      { ...HOST_AUDIT, id: "wrong-profile", profileId: "p" },
      ...(registered ? [HOST_AUDIT] : []),
    );
    useSessionsStore.setState({ sessions: [ssm("remote", "i-aaa", {
      ssm: { target: "i-aaa", region: "ap-northeast-1", accountId: "111122223333", profile: "audit", document: "AF-Shell" },
    })] });
    await render();
    const item = await duplicate("remote");
    expect(item.disabled).toBe(!registered);
    await act(async () => item.click());
    if (registered) {
      expect(create).toHaveBeenCalledWith("api/sessions", "POST", expect.objectContaining({ ssm_host_id: "h-audit" }));
    } else {
      expect(item.title).toMatch(/no longer registered/i);
      expect(create).not.toHaveBeenCalled();
    }
  });

  it.each([
    ["Prod Ops", "Prod-Ops", true],
    ["Prod Ops", "Prod-Ops", false],
    ["本番 ReadOnly", "-ReadOnly", false],
    ["", "ssm", false],
  ])("matches the AWS profile name for label %j as %j (name supplied: %s)", async (label, profile, explicit) => {
    profiles = [{ ...PROFILE_OPS, label, name: explicit ? profile : undefined }];
    const source = ssm("remote", "i-aaa");
    useSessionsStore.setState({ sessions: [{ ...source, ssm: { ...source.ssm!, profile } }] });
    await render();
    const item = await duplicate("remote");
    expect(item.disabled).toBe(false);
    await act(async () => item.click());
    expect(create).toHaveBeenCalledWith("api/sessions", "POST", expect.objectContaining({ ssm_host_id: "h1" }));
  });

  it("does not infer the home directory from a legacy shell's directory", async () => {
    useSessionsStore.setState({ sessions: [sess("legacy", { dir: "/home/dev/notes", currentPath: "/home/dev/notes/sub" })] });
    await render();
    expect(rowFor("legacy").querySelector(".term-card-meta")?.textContent).toBe("/home/dev/notes/sub");
    const item = await duplicate("legacy");
    await act(async () => item.click());
    expect(create).toHaveBeenCalledWith("api/sessions", "POST", { kind: "shell", dir: "" });
  });

  it("retries at the place root when the Agent refuses the subdirectory", async () => {
    create.mockResolvedValueOnce({ error: { code: "bad_subdir" } });
    useSessionsStore.setState({ sessions: [sess("shell", { place: { kind: "home" }, dir: "/home/dev", currentPath: "/home/dev/gone" })] });
    await render();
    const item = await duplicate("shell");
    await act(async () => item.click());
    expect(create.mock.calls).toEqual([
      ["api/sessions", "POST", { kind: "shell", dir: "", subdir: "gone" }],
      ["api/sessions", "POST", { kind: "shell", dir: "" }],
    ]);
  });

  it.each(["home", "space", "repo", "ssm"])("handles a successful Duplicate in %s and suppresses repeat clicks", async (place) => {
    setSettings({ workingSets: [{
      id: "w1", name: "Visible", repos: ["app"], convs: [], schedules: [], sessions: ["source"],
    }], workingSetActive: "w1" });
    const source = {
      home: sess("source", { alive: false, place: { kind: "home" }, dir: "/home/dev" }),
      space: sess("source", { space: "q3-abcdef", dir: "/home/dev/spaces/q3-abcdef" }),
      repo: sess("source", { repo: "app", dir: "/home/dev/repos/app" }),
      ssm: ssm("source", "i-aaa"),
    }[place]!;
    useSessionsStore.setState({ sessions: [source] });
    create.mockResolvedValueOnce({ name: "new-terminal" });
    await render();
    const item = await duplicate("source");
    await act(async () => { item.click(); item.click(); });
    expect(create).toHaveBeenCalledTimes(1);
    if (place === "home") expect(create).toHaveBeenCalledWith("api/sessions", "POST", { kind: "shell", dir: "" });
    expect(getSettings().workingSets[0].sessions.includes("new-terminal")).toBe(place !== "repo");
  });

  it("discards an SSM login dialog when the workspace changes", async () => {
    useSessionsStore.setState({ sessions: [ssm("source", "i-aaa")] });
    create.mockResolvedValueOnce({ name: "new-terminal" });
    await render();
    const item = await duplicate("source");
    await act(async () => item.click());
    expect(document.querySelector(".ui-modal")?.textContent).toContain("new-terminal");
    tenant = "other";
    await render(false);
    expect(document.querySelector(".ui-modal")).toBeNull();
    tenant = "";
    await render(true);
    expect(document.querySelector(".ui-modal")).toBeNull();
  });
});
