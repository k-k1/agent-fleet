// Several connections per ops tool (#5778): the card lists every connection with its own
// Disconnect, adds another through the entries API (labelling the existing one first when it has
// no label), and keeps the one-connection card for an Agent that predates the list.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

let conns: Record<string, unknown> = {};
// When set, GET /connections answers (with the state at the time it was asked) only once it
// resolves: a request that started before a write and lands after it.
let connsGate: Promise<void> | null = null;
let profiles: unknown[] = [];
let profilesGate: Promise<void> | null = null;
const calls: { method: string; path: string; body?: unknown }[] = [];
// The X-AF-Tenant each apiJSON call pinned, in call order ("" for none).
const pinned: string[] = [];
const toasts: string[] = [];
let tenant = "";
// What an apiJSON call answers; a test replaces it to delay, fail or answer with a list.
let answer: (path: string, method: string) => Promise<unknown> = async () => ({ connected: true });
type RawReply = { ok: boolean; status: number; json?: () => Promise<unknown> };
// What a raw call (an entry's DELETE) answers.
let rawAnswer: (path: string) => Promise<RawReply> = async () => ({ ok: true, status: 200 });

vi.mock("../../../core/api/client.ts", () => ({
  api: vi.fn(async (path: string) => {
    if (path === "api/connections") {
      const now = structuredClone(conns);
      return connsGate ? connsGate.then(() => now) : now;
    }
    if (path === "api/ssm/profiles") {
      const now = structuredClone(profiles);
      return profilesGate ? profilesGate.then(() => now) : now;
    }
    return {};
  }),
  apiJSON: vi.fn(async (path: string, method: string, body?: unknown, headers?: Record<string, string>) => {
    calls.push({ method, path, body });
    pinned.push(headers?.["X-AF-Tenant"] ?? "");
    return answer(path, method);
  }),
  errText: (e: { message?: string } | undefined) => e?.message ?? "",
  raw: vi.fn(async (path: string, opts?: RequestInit) => {
    calls.push({ method: opts?.method ?? "GET", path });
    return rawAnswer(path);
  }),
  getTenant: () => tenant,
  setTenant: () => {},
}));
vi.mock("../../../core/store/workspace.ts", () => ({
  useWorkspaceStore: (sel: (s: unknown) => unknown) => sel({ state: "running", start: async () => {} }),
  wsStartBusy: () => false,
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => (m: string) => toasts.push(m) }));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => async () => true }));

const { OpsTestCards } = await import("../../../test/OpsTestCards.tsx");
const { resetConnectionsCache, useConnections } = await import("../parts/useConnections.ts");

// The connections snapshot every card draws from, as the last render saw it.
let snapshot: Record<string, unknown> | null = null;
function Probe() {
  snapshot = useConnections().conns as Record<string, unknown> | null;
  return null;
}

let root: Root | null = null;
let host: HTMLDivElement;

beforeEach(() => {
  calls.length = 0;
  pinned.length = 0;
  toasts.length = 0;
  tenant = "";
  answer = async () => ({ connected: true });
  rawAnswer = async () => ({ ok: true, status: 200 });
  connsGate = null;
  profiles = [];
  profilesGate = null;
  resetConnectionsCache();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root?.unmount());
  root = null;
  host.remove();
});

async function render(): Promise<void> {
  await act(async () => root!.render(<OpsTestCards />));
  await act(async () => {});
}

async function type(el: HTMLInputElement, value: string): Promise<void> {
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

const card = (id: string): HTMLElement => {
  const el = host.querySelector<HTMLElement>(`[data-card="${id}"]`);
  if (!el) throw new Error(`no ${id} card`);
  return el;
};
const button = (scope: HTMLElement, re: RegExp) =>
  Array.from(scope.querySelectorAll<HTMLButtonElement>("button")).find((b) => re.test(b.textContent ?? ""));

const twoAWS = () => ({
  connected: true,
  profile: "p",
  connections: [
    { id: "default", label: "prod", profile: "p" },
    { id: "0a1b2c3d", label: "stg", profile: "q" },
  ],
});
const awsLabels = () => ((snapshot?.aws as { connections?: { label: string }[] } | undefined)?.connections ?? []).map((c) => c.label);
const deferred = <T,>() => {
  let resolve!: (v: T) => void;
  const promise = new Promise<T>((r) => (resolve = r));
  return { promise, resolve };
};

describe("Ops cards, several connections", () => {
  it("lets one card send one write at a time", async () => {
    conns = { aws: twoAWS() };
    await render();
    const first = deferred<RawReply>();
    rawAnswer = () => first.promise;
    const rows = () => card("aws").querySelectorAll<HTMLElement>(".ops-conn");
    await act(async () => button(rows()[1], /disconnect|切断/i)!.click());
    expect(button(rows()[0], /disconnect|切断/i)!.disabled).toBe(true);
    await act(async () => first.resolve({ ok: true, status: 200 }));
    await act(async () => {});
    expect(button(rows()[0], /disconnect|切断/i)!.disabled).toBe(false);
  });

  // Two Settings pages open at once (two mounts): stg goes in one, prod in the other, and the
  // Agent answers the later one first.
  it("puts only the latest write's answer on screen", async () => {
    conns = { aws: twoAWS() };
    const host2 = document.createElement("div");
    document.body.appendChild(host2);
    const root2 = createRoot(host2);
    await act(async () => root!.render(<><OpsTestCards /><Probe /></>));
    await act(async () => root2.render(<OpsTestCards />));
    await act(async () => {});
    connsGate = new Promise(() => {}); // the reloads after the writes never answer
    const stg = deferred<RawReply>();
    rawAnswer = () => stg.promise;
    const awsIn = (h: HTMLElement) => h.querySelector<HTMLElement>('[data-card="aws"]')!;
    await act(async () => button(awsIn(host).querySelectorAll<HTMLElement>(".ops-conn")[1], /disconnect|切断/i)!.click());
    const prodOnly = { connected: true, connections: [{ id: "default", label: "prod", profile: "p" }] };
    rawAnswer = async () => ({ ok: true, status: 200, json: async () => ({ connected: false, connections: [] }) });
    await act(async () => button(awsIn(host2).querySelectorAll<HTMLElement>(".ops-conn")[0], /disconnect|切断/i)!.click());
    await act(async () => {});
    expect(awsLabels()).toEqual([]);
    await act(async () => stg.resolve({ ok: true, status: 200, json: async () => prodOnly }));
    await act(async () => {});
    expect(awsLabels()).toEqual([]); // prod does not come back
    await act(async () => root2.unmount());
    host2.remove();
  });

  it("does not refill a snapshot reset while a write was out", async () => {
    conns = { aws: twoAWS() };
    await act(async () => root!.render(<><OpsTestCards /><Probe /></>));
    await act(async () => {});
    connsGate = new Promise(() => {});
    const out = deferred<RawReply>();
    rawAnswer = () => out.promise;
    await act(async () => button(card("aws").querySelectorAll<HTMLElement>(".ops-conn")[1], /disconnect|切断/i)!.click());
    await act(async () => resetConnectionsCache()); // the workspace was stopped meanwhile
    expect(snapshot).toBeNull();
    // The new workspace answers first, with no AWS connection.
    connsGate = null;
    conns = { aws: { connected: false, connections: [] } };
    await act(async () => root!.unmount());
    root = createRoot(host);
    await act(async () => root!.render(<><OpsTestCards /><Probe /></>));
    await act(async () => {});
    expect(snapshot).not.toBeNull();
    connsGate = new Promise(() => {}); // the reload after the old write never answers
    const prodOnly = { connected: true, connections: [{ id: "default", label: "prod", profile: "p" }] };
    await act(async () => out.resolve({ ok: true, status: 200, json: async () => prodOnly }));
    await act(async () => {});
    expect(awsLabels()).toEqual([]);
  });

  it("lists every connection and disconnects one by its id", async () => {
    conns = {
      grafana: {
        connected: true,
        url: "https://prod.example.test",
        connections: [
          { id: "default", label: "prod", url: "https://prod.example.test" },
          { id: "0a1b2c3d", label: "stg", url: "https://stg.example.test" },
        ],
      },
    };
    await render();
    const rows = card("grafana").querySelectorAll<HTMLElement>(".ops-conn");
    expect(Array.from(rows).map((r) => r.querySelector(".ops-conn-label")?.textContent)).toEqual(["prod", "stg"]);
    expect(rows[1].textContent).toContain("https://stg.example.test");
    await act(async () => button(rows[1], /disconnect|切断/i)!.click());
    await act(async () => {});
    expect(calls).toContainEqual({ method: "DELETE", path: "api/connections/grafana/entries/0a1b2c3d" });
    expect(calls.some((c) => c.path === "api/connections/grafana")).toBe(false);
  });

  it("labels an unlabelled connection before adding another", async () => {
    conns = {
      grafana: { connected: true, url: "https://prod.example.test", connections: [{ id: "default", label: "", url: "https://prod.example.test" }] },
    };
    await render();
    const g = card("grafana");
    expect(g.querySelector("input")).toBeNull(); // the form stays shut until asked for
    await act(async () => button(g, /add another|別の接続を追加/i)!.click());
    const inputs = () => Array.from(g.querySelectorAll<HTMLInputElement>("input"));
    // existing label, new label, URL, token
    expect(inputs()).toHaveLength(4);
    await type(inputs()[2], "https://stg.example.test");
    await type(inputs()[3], "tok");
    const add = () => button(g, /^(add|追加)$/i)!;
    await type(inputs()[1], "stg");
    expect(add().disabled).toBe(true); // the existing one still has no label
    await type(inputs()[0], "prod");
    expect(add().disabled).toBe(false);
    await act(async () => add().click());
    expect(calls).toEqual([
      { method: "PUT", path: "api/connections/grafana/entries/default", body: { label: "prod" } },
      { method: "POST", path: "api/connections/grafana/entries", body: { url: "https://stg.example.test", token: "tok", label: "stg" } },
    ]);
  });

  it("connects the first connection through the card's own PUT", async () => {
    conns = { grafana: { connected: false, connections: [] } };
    await render();
    const g = card("grafana");
    expect(button(g, /add another|別の接続を追加/i)).toBeUndefined();
    const inputs = Array.from(g.querySelectorAll<HTMLInputElement>("input"));
    expect(inputs).toHaveLength(2); // no label for the only connection
    await type(inputs[0], "https://prod.example.test");
    await type(inputs[1], "tok");
    await act(async () => button(g, /^(connect|接続)$/i)!.click());
    expect(calls).toEqual([{ method: "PUT", path: "api/connections/grafana", body: { url: "https://prod.example.test", token: "tok" } }]);
  });

  it("connects Zabbix with a URL, a user and a password, and lists the user", async () => {
    conns = { zabbix: { connected: false, connections: [] } };
    await render();
    const z = card("zabbix");
    const inputs = Array.from(z.querySelectorAll<HTMLInputElement>("input"));
    expect(inputs.map((i) => i.type)).toEqual(["text", "text", "password"]);
    const connect = () => button(z, /^(connect|接続)$/i)!;
    await type(inputs[0], "https://zabbix.example.test/zabbix");
    await type(inputs[1], "ro");
    expect(connect().disabled).toBe(true); // no password yet
    await type(inputs[2], " pw ");
    await act(async () => connect().click());
    expect(calls).toEqual([
      { method: "PUT", path: "api/connections/zabbix", body: { url: "https://zabbix.example.test/zabbix", user: "ro", password: " pw " } },
    ]);
  });

  it("adds a second Zabbix server through the entries API", async () => {
    conns = {
      zabbix: {
        connected: true,
        url: "https://a.example.test",
        user: "ro",
        connections: [{ id: "default", label: "prod", url: "https://a.example.test", user: "ro" }],
      },
    };
    await render();
    const z = card("zabbix");
    expect(z.querySelector(".ops-conn")?.textContent).toContain("ro");
    await act(async () => button(z, /add another|別の接続を追加/i)!.click());
    const inputs = Array.from(z.querySelectorAll<HTMLInputElement>("input"));
    // new label, URL, user, password (the existing one is labelled already)
    expect(inputs).toHaveLength(4);
    await type(inputs[0], "stg");
    await type(inputs[1], "https://b.example.test");
    await type(inputs[2], "ro2");
    await type(inputs[3], "pw2");
    await act(async () => button(z, /^(add|追加)$/i)!.click());
    expect(calls).toEqual([
      { method: "POST", path: "api/connections/zabbix/entries", body: { url: "https://b.example.test", user: "ro2", password: "pw2", label: "stg" } },
    ]);
  });

  it("keeps the one-connection card for an Agent without the connections list", async () => {
    conns = { cloudwatch: { connected: true, profile: "ops", region: "us-east-1", sso: true } };
    await render();
    const cw = card("cloudwatch");
    expect(cw.querySelectorAll(".ops-conn")).toHaveLength(1);
    expect(button(cw, /add another|別の接続を追加/i)).toBeUndefined();
    await act(async () => button(cw, /disconnect|切断/i)!.click());
    await act(async () => {});
    expect(calls).toContainEqual({ method: "DELETE", path: "api/connections/cloudwatch" });
  });

  it("names each SSO connection's own login file", async () => {
    conns = {
      aws: {
        connected: true,
        profile: "prod",
        connections: [
          { id: "default", label: "prod", profile: "prod", sso: true, endpoint: "us-east-1", write: false },
          { id: "0a1b2c3d", label: "stg", profile: "stg", sso: true, endpoint: "us-east-1", write: true },
        ],
      },
    };
    await render();
    const titles = Array.from(card("aws").querySelectorAll<HTMLElement>(".ops-conn span[title]")).map((e) => e.title);
    expect(titles[0]).toContain("~/.aws/af-ops/conn/aws-default.config");
    expect(titles[1]).toContain("~/.aws/af-ops/conn/aws-0a1b2c3d.config");
  });

  it("names the tool's file for an older Agent, which writes no other", async () => {
    conns = { aws: { connected: true, profile: "prod", sso: true, endpoint: "us-east-1", write: false } };
    await render();
    const mark = card("aws").querySelector<HTMLElement>(".ops-conn span[title]");
    expect(mark?.title).toContain("~/.aws/af-ops/aws.config");
  });

  const oneUnlabelled = () => ({
    grafana: { connected: true, url: "https://prod.example.test", connections: [{ id: "default", label: "", url: "https://prod.example.test" }] },
  });
  async function openAdd(g: HTMLElement, existing: string, label: string): Promise<HTMLInputElement[]> {
    await act(async () => button(g, /add another|別の接続を追加/i)!.click());
    const inputs = Array.from(g.querySelectorAll<HTMLInputElement>("input"));
    await type(inputs[0], existing);
    await type(inputs[1], label);
    await type(inputs[2], "https://stg.example.test");
    await type(inputs[3], "tok");
    return inputs;
  }

  // The label is stored, a GET from before it lands, and the add is then refused: nothing
  // answers with a list after the label, so a GET from before it must not put it back.
  it("keeps a stored label when a GET from before it lands and the add is refused", async () => {
    conns = oneUnlabelled();
    await render();
    const stale = deferred<void>();
    connsGate = stale.promise;
    await act(async () => root!.unmount());
    root = createRoot(host);
    await render(); // reopening asks again; that GET reads the unlabelled connection
    const labelled = { connected: true, url: "https://prod.example.test", connections: [{ id: "default", label: "prod", url: "https://prod.example.test" }] };
    const put = deferred<unknown>();
    const post = deferred<unknown>();
    answer = (path, method) => (method === "PUT" ? put.promise : post.promise);
    const g = card("grafana");
    await openAdd(g, "prod", "stg");
    await act(async () => button(g, /^(add|追加)$/i)!.click());
    connsGate = new Promise(() => {}); // later GETs never answer
    conns = { grafana: labelled };
    await act(async () => put.resolve(labelled));
    await act(async () => stale.resolve());
    await act(async () => post.resolve({ error: { code: "conn_bad_url", message: "bad URL" } }));
    await act(async () => {});
    expect(Array.from(g.querySelectorAll(".ops-conn-label")).map((e) => e.textContent)).toEqual(["prod"]);
    expect(g.querySelectorAll("input")).toHaveLength(3); // the existing label is not asked again
  });

  // A GET that started before the label also carries another card's news (PagerDuty connected
  // meanwhile): the label stays and the news is published, with the add still out.
  it("keeps the label and publishes the rest of a GET from before it", async () => {
    conns = oneUnlabelled();
    await act(async () => root!.render(<><OpsTestCards /><Probe /></>));
    await act(async () => {});
    const labelled = { connected: true, url: "https://prod.example.test", connections: [{ id: "default", label: "prod", url: "https://prod.example.test" }] };
    const put = deferred<unknown>();
    answer = (path, method) => (method === "PUT" ? put.promise : new Promise(() => {}));
    const g = card("grafana");
    await openAdd(g, "prod", "stg");
    await act(async () => button(g, /^(add|追加)$/i)!.click());
    // A GET goes out before the label answers and reads PagerDuty connected.
    const stale = deferred<void>();
    connsGate = stale.promise;
    conns = { ...oneUnlabelled(), pagerduty: { connected: true } };
    await act(async () => root!.render(<><OpsTestCards key="again" /><Probe /></>)); // remounted: asks again
    await act(async () => {});
    connsGate = new Promise(() => {});
    await act(async () => put.resolve(labelled));
    await act(async () => stale.resolve());
    await act(async () => {});
    expect(Array.from(card("grafana").querySelectorAll(".ops-conn-label")).map((e) => e.textContent)).toEqual(["prod"]);
    expect((snapshot?.pagerduty as { connected?: boolean } | undefined)?.connected).toBe(true);
  });

  it("does not send the add when the workspace went away during the label", async () => {
    conns = oneUnlabelled();
    await render();
    const put = deferred<unknown>();
    answer = (path, method) => (method === "PUT" ? put.promise : Promise.resolve({ connected: true }));
    const g = card("grafana");
    await openAdd(g, "prod", "stg");
    await act(async () => button(g, /^(add|追加)$/i)!.click());
    await act(async () => resetConnectionsCache());
    await act(async () => put.resolve({ connected: true }));
    await act(async () => {});
    expect(calls.map((c) => c.method)).toEqual(["PUT"]);
  });

  it("sends both requests of an add to the tenant it started in", async () => {
    conns = oneUnlabelled();
    tenant = "a";
    let release = () => {};
    answer = (path, method) =>
      method === "PUT" ? new Promise((r) => (release = () => r({ connected: true }))) : Promise.resolve({ connected: true });
    await render();
    const g = card("grafana");
    await openAdd(g, "prod", "stg");
    let done: Promise<void> = Promise.resolve();
    await act(async () => {
      done = (async () => button(g, /^(add|追加)$/i)!.click())();
    });
    tenant = "b"; // switched while the relabel is out
    await act(async () => {
      release();
      await done;
    });
    await act(async () => {});
    expect(calls.map((c) => c.method)).toEqual(["PUT", "POST"]);
    expect(pinned).toEqual(["a", "a"]);
  });

  it("shows the answered list at once, and a GET from before the write cannot put the old one back", async () => {
    conns = oneUnlabelled();
    const two = {
      connected: true,
      url: "https://prod.example.test",
      connections: [
        { id: "default", label: "prod", url: "https://prod.example.test" },
        { id: "0a1b2c3d", label: "stg", url: "https://stg.example.test" },
      ],
    };
    let releaseStale = () => {};
    await render();
    // Reopening the tab draws from the cache and asks again; that GET is slow.
    connsGate = new Promise((r) => (releaseStale = r));
    await act(async () => root!.unmount());
    root = createRoot(host);
    await render();
    connsGate = null;
    answer = async (path, method) => {
      if (method === "POST") {
        conns = { grafana: two };
        connsGate = new Promise(() => {}); // the reload after the write never answers here
        return two;
      }
      return { connected: true, url: "https://prod.example.test", connections: [{ ...two.connections[0] }] };
    };
    const g = card("grafana");
    await openAdd(g, "prod", "stg");
    await act(async () => button(g, /^(add|追加)$/i)!.click());
    await act(async () => releaseStale());
    await act(async () => {});
    expect(Array.from(g.querySelectorAll(".ops-conn-label")).map((e) => e.textContent)).toEqual(["prod", "stg"]);
    await act(async () => button(g, /add another|別の接続を追加/i)!.click());
    expect(g.querySelectorAll("input")).toHaveLength(3); // no label asked for the existing one
  });

  it("starts an add from empty fields even when the form closed without Cancel", async () => {
    conns = { aws: { connected: false, connections: [] } };
    // The first connection is stored but its answer is lost.
    answer = async () => {
      conns = { aws: { connected: true, profile: "p", connections: [{ id: "default", label: "", profile: "p", endpoint: "us-east-1", write: true }] } };
      throw new TypeError("Failed to fetch");
    };
    await render();
    const a = card("aws");
    await type(a.querySelector<HTMLInputElement>("input")!, "p");
    await act(async () => button(a, /^on$|^オン$/i)!.click());
    await act(async () => button(a, /^(connect|接続)$/i)!.click());
    await act(async () => {});
    expect(a.querySelectorAll(".ops-conn")).toHaveLength(1); // the reload shows it stored
    answer = async () => ({ connected: true });
    await act(async () => button(a, /add another|別の接続を追加/i)!.click());
    await act(async () => {});
    const inputs = Array.from(a.querySelectorAll<HTMLInputElement>("input"));
    await type(inputs[0], "prod");
    await type(inputs[1], "stg");
    await type(inputs[2], "q");
    await act(async () => button(a, /^(add|追加)$/i)!.click());
    expect(calls.at(-1)).toMatchObject({ method: "POST", path: "api/connections/aws/entries", body: { profile: "q", write: false } });
  });

  it("offers the SSM profiles as they are when the form opens again", async () => {
    conns = { cloudwatch: { connected: true, profile: "p", connections: [{ id: "default", label: "prod", profile: "p" }] } };
    profiles = [{ id: "p1", label: "old", region: "", startUrl: "", ssoRegion: "", accountId: "111111111111", roleName: "" }];
    await render();
    const c = card("cloudwatch");
    const options = () => Array.from(c.querySelectorAll("option")).map((o) => o.textContent ?? "");
    await act(async () => button(c, /add another|別の接続を追加/i)!.click());
    await act(async () => {});
    expect(options().some((o) => o.includes("111111111111"))).toBe(true);
    await act(async () => button(c, /cancel|キャンセル/i)!.click());
    profiles = [{ id: "p1", label: "old", region: "", startUrl: "", ssoRegion: "", accountId: "222222222222", roleName: "" }];
    let release = () => {};
    profilesGate = new Promise((r) => (release = r));
    await act(async () => button(c, /add another|別の接続を追加/i)!.click());
    expect(c.querySelector("select")).toBeNull(); // nothing to pick while it is asked again
    await act(async () => release());
    await act(async () => {});
    expect(options().some((o) => o.includes("111111111111"))).toBe(false);
    expect(options().some((o) => o.includes("222222222222"))).toBe(true);
  });

  it("keeps the form and reloads when an add gets no answer", async () => {
    conns = oneUnlabelled();
    answer = async (path, method) => {
      if (method === "POST") throw new TypeError("Failed to fetch");
      return { connected: true };
    };
    await render();
    const g = card("grafana");
    await openAdd(g, "prod", "stg");
    const before = calls.length;
    await act(async () => button(g, /^(add|追加)$/i)!.click());
    await act(async () => {});
    expect(calls.slice(before).map((c) => c.method)).toEqual(["PUT", "POST"]);
    expect(toasts.join(" ")).toContain("Failed to fetch");
    const inputs = Array.from(g.querySelectorAll<HTMLInputElement>("input"));
    expect(inputs.map((i) => i.value)).toContain("https://stg.example.test");
  });

  it("refuses a label the Agent would refuse before anything is written", async () => {
    conns = {
      grafana: { connected: true, url: "https://prod.example.test", connections: [{ id: "default", label: "prod", url: "https://prod.example.test" }] },
    };
    await render();
    const g = card("grafana");
    await act(async () => button(g, /add another|別の接続を追加/i)!.click());
    const inputs = Array.from(g.querySelectorAll<HTMLInputElement>("input"));
    await type(inputs[1], "https://stg.example.test");
    await type(inputs[2], "tok");
    const add = () => button(g, /^(add|追加)$/i)!;
    for (const bad of ["PROD", "-stg", "a".repeat(25), "s g"]) {
      await type(inputs[0], bad);
      expect(add().disabled).toBe(true);
      expect(g.querySelector(".ops-conn-err")).not.toBeNull();
    }
    await type(inputs[0], "Stg");
    expect(add().disabled).toBe(false);
    expect(g.querySelector(".ops-conn-err")).toBeNull();
  });

  it("drops what a cancelled AWS form held, write tools included", async () => {
    conns = {
      aws: { connected: true, profile: "prod", connections: [{ id: "default", label: "prod", profile: "prod", endpoint: "us-east-1", write: false }] },
    };
    await render();
    const a = card("aws");
    const openForm = async () => {
      await act(async () => button(a, /add another|別の接続を追加/i)!.click());
      await act(async () => {});
    };
    await openForm();
    await act(async () => button(a, /^on$|^オン$/i)!.click());
    await act(async () => button(a, /cancel|キャンセル/i)!.click());
    await openForm();
    const inputs = Array.from(a.querySelectorAll<HTMLInputElement>("input"));
    await type(inputs[0], "stg"); // label
    await type(inputs[1], "stg-profile"); // manual profile (no SSM profiles)
    await act(async () => button(a, /^(add|追加)$/i)!.click());
    expect(calls.at(-1)).toMatchObject({ method: "POST", path: "api/connections/aws/entries", body: { profile: "stg-profile", write: false, label: "stg" } });
  });
});
