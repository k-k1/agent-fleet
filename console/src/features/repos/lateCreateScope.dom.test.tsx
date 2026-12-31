// A session create that answers after the member switched tenant or account (#7472): nothing that
// follows it is written to the scope switched to. The API client stamps each request with the tenant
// selected when it is sent, so any write seen here after the switch would be one to the new scope.
import "fake-indexeddb/auto";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { LaunchOpts, LaunchResult } from "./LaunchModal.tsx";

const opened = vi.hoisted(() => vi.fn());
vi.mock("../sessions/open.ts", () => ({ openSessionChat: opened, openSessionTerminal: opened, openSessionChatSplit: opened, openSessionTerminalSplit: opened }));
const access = vi.hoisted(() => ({ kinds: new Map([["claude", { kind: "claude" }]]), noRoute: false, allOff: false, refresh: () => {} }));
vi.mock("./useRepoRail.ts", () => ({ useRepoRailContext: () => ({ access, launchKinds: ["claude"], connsSettling: false }) }));
vi.mock("../../agents/launchAccess.ts", async (orig) => ({ ...((await orig()) as object), quickLaunchRoute: () => ({}) }));
vi.mock("../../lib/agentModels.ts", async (orig) => ({ ...((await orig()) as object), resolveQuickLaunchModel: () => modelRead }));

/** What a quick launch waits for before its create. */
let modelRead: Promise<string> = Promise.resolve("");

// The hub and the dialogs are stand-ins that hand their launch callback out.
type Launch = (o: LaunchOpts) => Promise<LaunchResult>;
let hub: { onLaunchSpace: Launch; onPickHome: () => void } | null = null;
let dialog: { onLaunch: Launch } | null = null;
vi.mock("./StartModal.tsx", () => ({
  StartModal: (p: { onLaunchSpace: Launch; onPickHome: () => void }) => {
    hub = p;
    return null;
  },
}));
vi.mock("./LaunchModal.tsx", () => ({
  LaunchModal: (p: { onLaunch: Launch }) => {
    dialog = p;
    return null;
  },
}));

const { StartHost } = await import("./StartHost.tsx");
const { SsmStage } = await import("./SsmStage.tsx");
const { useStartWork } = await import("./useStartWork.ts");
const { useQuickLaunch } = await import("./useQuickLaunch.ts");
const { useLaunchSeed, useLaunchTarget } = await import("./store.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { setTenant } = await import("../../core/api/client.ts");
const { getSettings, setSettings } = await import("../../lib/settings.ts");
const { readRepoLast, resolveSubdir, writeRepoSubdir } = await import("../../lib/repoLast.ts");
const { readPromptHistory } = await import("../../lib/promptHistory.ts");
const { takeLaunchSeed } = await import("../../lib/launchSeed.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");

let root: Root | null = null;
let host: HTMLDivElement;
let startWork: ReturnType<typeof useStartWork>;
let quickLaunch: ReturnType<typeof useQuickLaunch>;
function Probe() {
  startWork = useStartWork();
  quickLaunch = useQuickLaunch(access as never);
  return null;
}

const opts = { kind: "claude", driver: "", model: "", effort: "", startMode: "normal", prompt: "go", title: "", images: [], subdir: "", base: "", newBranch: "", worktree: false } as unknown as LaunchOpts;
const HOSTS = [{ id: "h1", alias: "web", instanceId: "i-1", profileId: "p1" }];
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const pathOf = (url: unknown) => new URL(String(url), "http://c.test/").pathname;

const fetchMock = vi.fn();
let creates: ((r: Response) => void)[] = [];
/** The writes sent to the workspace, without the settings sync (the settings themselves are asserted). */
const writes = () =>
  fetchMock.mock.calls
    .filter(([url, init]) => init?.method && init.method !== "GET" && !pathOf(url).endsWith("/ui-prefs"))
    .map(([url, init]) => `${init.method} ${pathOf(url).replace(/^.*\/api\//, "")}`);
const members = () => (getSettings().workingSets as { sessions: string[] }[])[0].sessions;

const settle = async () => {
  for (let i = 0; i < 5; i++) await act(async () => await new Promise((r) => setTimeout(r, 0)));
};
const toTenant = (slug: string) =>
  act(async () => {
    setTenant(slug);
    useTenantStore.setState({ tenant: slug });
  });
const toMember = (email: string) => act(async () => useTenantStore.setState({ whoami: { email } as never }));
const away: [string, () => Promise<unknown>][] = [
  ["a tenant switch", () => toTenant("other")],
  ["an account switch", () => toMember("second@example.com")],
];
const stays: [string, () => Promise<unknown>][] = [
  ["no switch", async () => {}],
  ["a switch away and back", async () => {
    await toTenant("other");
    await toTenant("acme");
  }],
];
const answer = async (body: unknown, status = 201) => {
  expect(creates).toHaveLength(1);
  await act(async () => creates.shift()!(json(body, status)));
  await settle();
};
/** Starts work, lets its create go out, moves, then answers the create. */
const late = async <T,>(begin: () => Promise<T>, move: () => Promise<unknown>, name = "late-1"): Promise<T> => {
  let result!: Promise<T>;
  await act(async () => void (result = begin()));
  await settle();
  await move();
  await answer({ name });
  return result;
};

beforeEach(async () => {
  localStorage.clear();
  takeLaunchSeed("late-1"); // an echo an earlier launch left under this name
  setTenant("acme");
  useTenantStore.setState({ tenant: "acme", resolved: true, notProvisioned: false, whoami: { email: "member@example.com" } as never });
  useWorkspaceStore.setState({ state: "running" } as never);
  useSessionsStore.setState({ sessions: [] });
  setSettings({ workingSets: [{ id: "w1", name: "Set", repos: [], convs: [], sessions: [], schedules: [] }], workingSetActive: "w1", ssmHostUsage: {}, launchHistory: { items: [] } } as never);
  opened.mockClear();
  creates = [];
  modelRead = Promise.resolve("");
  hub = dialog = null;
  fetchMock.mockReset().mockImplementation(async (url: string, init?: RequestInit) => {
    const path = pathOf(url);
    if (init?.method === "POST" && path.endsWith("/api/sessions")) return new Promise<Response>((r) => creates.push(r));
    return json(path.endsWith("/api/ssm/hosts") ? HOSTS : {});
  });
  vi.stubGlobal("fetch", fetchMock);
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root?.unmount());
  host.remove();
  useLaunchSeed.getState().clear();
  useLaunchTarget.getState().clear();
  vi.unstubAllGlobals();
});
const render = async (node: React.ReactNode) => {
  await act(async () => root!.render(<ToastProvider>{node}</ToastProvider>));
  await settle();
};

describe("what the Start host writes after a create", () => {
  const item = { provider: "github", key: "acme/web#12", branch: "feature/12", title: "Fix", type: "", labels: [], kind: "issue" as const, url: "", base: "" };
  const finished = vi.fn();
  const seed = () => {
    useLaunchSeed.getState().set("text", "title", "src", "p-1", "", item as never);
    useLaunchSeed.getState().setOnLaunched(finished);
  };
  const BADGE = "POST sessions/src/handoff-proposal";
  const LEDGER = "POST work-item-sessions";
  // Each way to launch, and what it writes when the scope held.
  const ways: [string, () => Promise<Launch>, string[]][] = [
    ["the repository dialog", async () => {
      await act(async () => {
        seed();
        useLaunchTarget.getState().open({ name: "site", path: "/home/dev/repos/site", branch: "main" });
      });
      return dialog!.onLaunch;
    }, [BADGE, LEDGER]],
    ["the hub's space form", async () => {
      await act(async () => {
        seed();
        useSessionsStore.getState().openStart();
      });
      return hub!.onLaunchSpace;
    }, [BADGE]],
    ["the home dialog", async () => {
      await act(async () => {
        seed();
        useSessionsStore.getState().openStart();
      });
      await act(async () => hub!.onPickHome());
      return dialog!.onLaunch;
    }, []],
  ];
  beforeEach(async () => {
    finished.mockClear();
    await render(<StartHost />);
  });

  describe.each(ways)("%s", (_, open, wrote) => {
    it.each(away)("writes nothing after %s", async (_name, move) => {
      const launch = await open();
      const r = await late(() => launch(opts), move);
      expect(r).toMatchObject({ ok: true, name: "late-1" });
      expect(writes()).toEqual(["POST sessions"]);
      expect(finished).not.toHaveBeenCalled();
      expect(opened).not.toHaveBeenCalled();
      expect(members()).toEqual([]);
    });

    it.each(stays)("writes what it owes after %s", async (_name, move) => {
      const launch = await open();
      await late(() => launch(opts), move);
      expect(writes()).toEqual(["POST sessions", ...wrote]);
      expect(finished).toHaveBeenCalledWith("late-1");
      expect(opened).toHaveBeenCalledWith("late-1");
    });
  });
});

describe("a launch without attachments, a project or an offer", () => {
  beforeEach(() => render(<Probe />));
  const home = () => startWork({ dir: "", repo: "" }, opts);
  const inRepo = () => startWork({ dir: "/home/dev/repos/site", repo: "site" }, { ...opts, subdir: "docs" });

  it.each(away)("opens no pane and joins no working set after %s", async (_, move) => {
    expect(await late(home, move)).toMatchObject({ ok: true, name: "late-1" });
    expect(opened).not.toHaveBeenCalled();
    expect(members()).toEqual([]);
  });

  it.each(away)("remembers and shows nothing for the repository after %s", async (_, move) => {
    writeRepoSubdir("site", "kept");
    await late(inRepo, move);
    expect(readRepoLast("site").kind).toBeUndefined();
    expect(resolveSubdir("site")).toBe("kept");
    expect(readPromptHistory("site")).toEqual([]);
    expect(takeLaunchSeed("late-1")).toBeUndefined();
    expect(opened).not.toHaveBeenCalled();
  });

  it.each(stays)("does all of it after %s", async (_, move) => {
    await late(home, move);
    expect(opened).toHaveBeenCalledWith("late-1");
    expect(members()).toEqual(["late-1"]);
    writeRepoSubdir("site", "kept");
    await late(inRepo, move, "late-2");
    expect(readRepoLast("site").kind).toBe("claude");
    expect(resolveSubdir("site")).toBe("docs");
    expect(readPromptHistory("site")).toEqual(["go"]);
    expect(takeLaunchSeed("late-2")).toBe("go");
    expect(opened).toHaveBeenCalledWith("late-2");
  });

  const FIRST = "member@example.com";
  const SECOND = "second@example.com";
  it.each([
    ["became known", [FIRST], true],
    ["became known and then changed", [FIRST, SECOND], false],
    ["became known, changed and came back", [FIRST, SECOND, FIRST], true],
  ])("follows a member not known at the start who %s", async (_, named, acts) => {
    useTenantStore.setState({ whoami: null });
    await late(home, async () => {
      for (const email of named) await toMember(email);
    });
    expect(members()).toEqual(acts ? ["late-1"] : []);
    expect(opened).toHaveBeenCalledTimes(acts ? 1 : 0);
  });

  it.each([
    ["a member who then became known", () => toMember("member@example.com")],
    ["no member ever named, as in the dev auth mode", async () => {}],
  ])("does all of it after a tenant switch away and back with %s", async (_, known) => {
    useTenantStore.setState({ whoami: null });
    await late(home, async () => {
      await known();
      await toTenant("other");
      await toTenant("acme");
    });
    expect(opened).toHaveBeenCalledWith("late-1");
    expect(members()).toEqual(["late-1"]);
  });

  it.each(away)("sends no second create for an old Agent's managed refusal after %s", async (_, move) => {
    let r!: Promise<LaunchResult>;
    await act(async () => void (r = startWork({ dir: "", repo: "" }, { ...opts, driver: "managed" })));
    await settle();
    await move();
    await answer({ error: { code: "driver_unsupported", message: "no managed" } }, 400);
    expect(await r).toEqual({ ok: false });
    expect(writes()).toEqual(["POST sessions"]);
  });
});

describe("a quick launch", () => {
  beforeEach(() => render(<Probe />));
  describe.each([
    ["a working copy", { name: "site", path: "/home/dev/repos/site" }],
    ["a space", { space: "old-aaa" }],
  ])("into %s", (_, target) => {
    const begin = () => quickLaunch(target, "claude", false);
    it.each(away)("leaves the new scope alone after %s", async (_name, move) => {
      await late(begin, move);
      expect(opened).not.toHaveBeenCalled();
      expect(members()).toEqual([]);
      expect(readRepoLast("site").kind).toBeUndefined();
    });
    it.each(stays)("opens and remembers after %s", async (_name, move) => {
      await late(begin, move);
      expect(opened).toHaveBeenCalledWith("late-1");
      expect(readRepoLast("site").kind).toBe("space" in target ? undefined : "claude");
      expect(members()).toEqual("space" in target ? ["late-1"] : []);
    });

    // The model is read before the create, which would go to the scope switched to.
    const whileModelRead = async (move: () => Promise<unknown>) => {
      let read!: (model: string) => void;
      modelRead = new Promise((r) => (read = r));
      let done!: Promise<unknown>;
      await act(async () => void (done = begin()));
      await settle();
      expect(writes()).toEqual([]);
      await move();
      await act(async () => read(""));
      await settle();
      return done;
    };
    it.each(away)("sends no create after %s while the model was read", async (_name, move) => {
      await whileModelRead(move);
      expect(writes()).toEqual([]);
    });
    it.each(stays)("sends the create after %s while the model was read", async (_name, move) => {
      const done = whileModelRead(move);
      await vi.waitFor(() => expect(writes()).toEqual(["POST sessions"]));
      await answer({ name: "late-1" });
      await done;
    });

    // An old Agent refuses the managed driver, and the launch is sent again without it.
    const refused = async (move: () => Promise<unknown>) => {
      let done!: Promise<unknown>;
      await act(async () => void (done = quickLaunch(target, "opencode", false)));
      await settle();
      expect(JSON.parse(String(fetchMock.mock.calls.find(([, init]) => init?.method === "POST")![1].body)).driver).toBe("managed");
      await move();
      await answer({ error: { code: "driver_unsupported", message: "no managed" } }, 400);
      return done;
    };
    it.each(away)("sends no second create for an old Agent's managed refusal after %s", async (_name, move) => {
      await refused(move);
      expect(writes()).toEqual(["POST sessions"]);
      expect(opened).not.toHaveBeenCalled();
    });
    it.each(stays)("sends the second create after %s", async (_name, move) => {
      const done = refused(move);
      await vi.waitFor(() => expect(writes()).toEqual(["POST sessions", "POST sessions"]));
      await answer({ name: "late-1" });
      await done;
      expect(opened).toHaveBeenCalledWith("late-1");
      expect(readRepoLast("site").kind).toBe("space" in target ? undefined : "opencode");
      expect(members()).toEqual("space" in target ? ["late-1"] : []);
    });
    it.each(away)("leaves the new scope alone after %s while the second create was out", async (_name, move) => {
      const done = refused(async () => {});
      await vi.waitFor(() => expect(writes()).toHaveLength(2));
      await move();
      await answer({ name: "late-1" });
      await done;
      expect(opened).not.toHaveBeenCalled();
      expect(readRepoLast("site").kind).toBeUndefined();
      expect(members()).toEqual([]);
    });
  });
});

describe("an SSM start", () => {
  const onStarted = vi.fn();
  const begin = async () => host.querySelector<HTMLButtonElement>(".ssm-card")!.click();
  const usage = () => (getSettings().ssmHostUsage as Record<string, { count: number }>).h1?.count;
  beforeEach(async () => {
    onStarted.mockClear();
    await render(<SsmStage busy={false} setBusy={() => {}} ssmProfiles={[{ id: "p1", label: "prod", accountId: "" }]} onStarted={onStarted} layout="inline" onClose={() => {}} />);
  });
  it.each(away)("counts no use, joins no working set and shows no login after %s", async (_, move) => {
    await late(begin, move);
    expect(usage()).toBeUndefined();
    expect(members()).toEqual([]);
    expect(onStarted).not.toHaveBeenCalled();
  });
  it.each(stays)("does all three after %s", async (_, move) => {
    await late(begin, move);
    expect(usage()).toBe(1);
    expect(members()).toEqual(["late-1"]);
    expect(onStarted).toHaveBeenCalledWith("late-1");
  });
});
