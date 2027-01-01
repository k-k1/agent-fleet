// One panel per shared sign-in (ADR 0146 decision 4, #5448): the members of a grant are shown under
// one panel, each row keeps only how it differs, and a sign-in refreshes every member at once.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

// A fake Agent: the registry, which servers the shared grant covers, and the status it derives.
interface Fake {
  servers: Record<string, any>[];
  granted: boolean;
  covers: string[];
  reads: string[];
  calls: { method: string; path: string; body?: any }[];
  tenantFetchedAt: number;
  // A read of this id waits for the promise (the first one only).
  hold: Record<string, Promise<void>>;
  // The next start answers client_id_needed; a PUT of the client waits for this promise.
  startNeedsClient: boolean;
  // The stored grant, a sign-in the Agent still holds, and ids whose status read throws.
  connectedAt: number;
  grantGeneration?: string;
  pendingReg: boolean;
  // The servers whose callback took the pending record and is exchanging the code.
  exchanging?: string[];
  throwFor: string[];
  // The last refusal per server id, and the answer of a connection test.
  refusals: Record<string, unknown>;
  // Step-up scopes asked for by one server's own tool (kept per server by the Agent).
  stepUps: Record<string, string>;
  probe: Record<string, unknown>;
  holdClient?: Promise<void>;
  // The next start / DELETE answers 409 grant_group_changed (a tenant fetch landed after the re-read).
  groupMoves?: boolean;
  // The next start answers 409 with this code (same group, but the sign-in cannot be the group's).
  startRefusal?: string;
  // The name the Agent reports for the group (it sends one only when every enabled member agrees).
  groupLabel?: string;
  // The scopes every connected status carries (default: one).
  scopes?: string[];
}
let fake: Fake;
const toasts: string[] = [];
const toastKinds: (string | undefined)[] = [];
// The wire of a definition: the group stays inside the fake, but the tenant's client is on the wire.
const wire = ({ group, ...s }: Record<string, any>) => (group ? { ...s, oauthClient: { issuer: "https://as.example.com", clientId: "client-" + group } } : s);
const statusOf = (id: string) => {
  const s = fake.servers.find((x) => x.id === id)!;
  const peers = fake.servers.filter((x) => x.id !== id && x.enabled && x.group === s.group && s.group);
  // As the Agent: a shared grant is shown as its group's whatever the enabled count; without one,
  // only while a sign-in from this server would cover an enabled peer.
  const lastRefusal = fake.refusals[id];
  const group = s.group && (fake.granted || peers.length > 0) ? "grp-" + s.group : undefined;
  const exchanging = fake.exchanging?.includes(id) || undefined;
  if (!fake.granted || !s.group) return { serverId: id, state: "not_signed_in", grantGroup: fake.granted ? undefined : group, groupLabel: fake.granted ? undefined : group && fake.groupLabel, lastRefusal, exchanging };
  const covered = fake.covers.includes(id);
  const asked = covered ? fake.stepUps[id] : undefined;
  return {
    serverId: id,
    state: covered && !asked ? "connected" : "needs_more_permission",
    setChange: !covered || undefined,
    stepUpScope: covered ? asked : "s:new",
    scopes: fake.scopes ?? ["s:a"],
    connectedAt: fake.connectedAt,
    grantGeneration: fake.grantGeneration,
    pendingRegistration: fake.pendingReg ? "tenant" : undefined,
    exchanging,
    issuer: "https://as.example.com",
    grantGroup: group,
    groupLabel: group && fake.groupLabel,
    // As the Agent: the other servers this grant covers, by name.
    sharedWith: fake.covers.filter((c) => c !== id).map((c) => fake.servers.find((x) => x.id === c)!.name),
    lastRefusal,
  };
};
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: async (path: string) => {
    if (path === "api/mcp-servers") {
      return { servers: fake.servers.map(wire), tenantFetchedAt: fake.tenantFetchedAt };
    }
    const m = /^api\/mcp-servers\/([^/]+)\/oauth$/.exec(path);
    if (m) {
      const id = m[1]!;
      fake.reads.push(id);
      if (fake.throwFor.includes(id)) throw new Error("network down");
      const answer = statusOf(id); // what the Agent says when the read arrives
      const wait = fake.hold[id];
      if (wait) {
        delete fake.hold[id];
        await wait;
      }
      return answer;
    }
    return {};
  },
  apiJSON: async (path: string, method: string, body?: any) => {
    fake.calls.push({ method, path, body });
    if (method === "PUT" && path.endsWith("/oauth/client")) {
      await fake.holdClient;
      return {};
    }
    if (fake.groupMoves && (path.endsWith("/oauth/start") || (method === "DELETE" && path.includes("/oauth")))) {
      fake.groupMoves = false;
      // What the tenant fetch did: a leaves g1, so the group on screen is gone once it is re-read.
      fake.servers.find((x) => x.id === "a")!.group = "g2";
      return { error: { code: "grant_group_changed" } };
    }
    if (fake.startRefusal && path.endsWith("/oauth/start")) {
      const code = fake.startRefusal;
      fake.startRefusal = undefined;
      return { error: { code } };
    }
    if (path.endsWith("/oauth/start") && fake.startNeedsClient) {
      fake.startNeedsClient = false;
      return { error: { code: "client_id_needed", issuer: "https://as.example.com" } };
    }
    if (path.endsWith("/oauth/start")) return { authorize_url: "https://as.example.com/authorize", issuer: "https://as.example.com", registration: "tenant" };
    if (method === "DELETE" && path.includes("/oauth")) {
      fake.granted = false;
      return { hadGrant: true };
    }
    if (path === "api/mcp-servers/test") {
      return fake.probe;
    }
    if (path === "api/mcp-servers/tenant-refresh") return { servers: fake.servers.map(wire), tenantFetchedAt: fake.tenantFetchedAt };
    return {};
  },
  rawJSON: async (path: string, _m: string, body: { enabled: boolean }) => {
    const id = decodeURIComponent(path.split("/")[2]!);
    fake.servers.find((x) => x.id === id)!.enabled = body.enabled;
    return { ok: true, status: 200, json: async () => ({}) };
  },
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => (m: string, o?: { kind?: string }) => void (toasts.push(m), toastKinds.push(o?.kind)) }));
const confirmState = vi.hoisted(() => ({ answer: true }));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => async () => confirmState.answer }));

const { announceSignInDone } = await import("./mcpOAuthSignal.ts");
const { McpTab } = await import("./McpTab.tsx");
const { ConnectTestPage } = await import("../../../test/ConnectTestPage.tsx");
const { useOAuthBoardState } = await import("./mcpOAuthBoard.tsx");
const { EXCHANGE_RECHECK_MS } = await import("./mcpOAuth.ts");
const { useWorkspaceStore } = await import("../../../core/store/workspace.ts");
const { useTenantStore } = await import("../../../core/store/tenant.ts");
const { setLocale } = await import("../../../lib/i18n/index.ts");

const def = (id: string, over: Record<string, unknown> = {}) => ({
  id, name: id, label: id.toUpperCase(), origin: "tenant", transport: "http", url: `https://${id}.example.com/mcp`,
  auth: "oauth", enabled: true, targets: { assistant: true, session: true }, editable: false, ready: true, group: "g1", ...over,
});

let root: Root, host: HTMLDivElement;
const tab = { closed: false, close: vi.fn(), location: { href: "" }, opener: null };
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  fake = { servers: [def("a"), def("b"), def("solo", { group: "" })], granted: false, covers: [], reads: [], calls: [], tenantFetchedAt: 100, hold: {}, startNeedsClient: false, connectedAt: 1, pendingReg: false, throwFor: [], refusals: {}, stepUps: {}, probe: { ok: false, toolCount: 0, elapsedMs: 5, error: "OAuth required", oauth: { required: true, servers: [] } } };
  toasts.length = toastKinds.length = 0;
  confirmState.answer = true;
  vi.stubGlobal("open", vi.fn(() => tab));
  setLocale("en");
  useWorkspaceStore.setState({ state: "running" } as never);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const settle = async () => {
  await act(async () => {});
  await act(async () => {});
};
const mount = async (node: React.ReactNode = <McpTab />) => {
  await act(async () => root.render(node));
  await settle();
};
const q = (sel: string) => Array.from(host.querySelectorAll<HTMLElement>(sel));
const button = (scope: ParentNode, label: string) =>
  Array.from(scope.querySelectorAll("button")).find((b) => (b.textContent || "").trim() === label) as HTMLButtonElement;
const click = async (b: HTMLElement) => {
  expect(b).toBeTruthy();
  await act(async () => b.dispatchEvent(new MouseEvent("click", { bubbles: true })));
  await settle();
};
const returnToTab = async () => {
  await act(async () => window.dispatchEvent(new Event("focus")));
  await settle();
};
const rows = () => q("li.mcp-item");
const rowOf = (name: string) => rows().find((r) => r.querySelector(".mcp-title")?.textContent === name)!;
const groupPanel = () => q('[data-testid="mcp-oauth-group-panel"]')[0]!;
const diff = (row: HTMLElement) => row.querySelector('[data-testid="mcp-oauth-row-diff"]');
const starts = () => fake.calls.filter((c) => c.path.endsWith("/oauth/start"));
const deletes = () => fake.calls.filter((c) => c.method === "DELETE");

describe("a shared sign-in", () => {
  it("is one panel above its members; a server outside any group keeps its own", async () => {
    await mount();
    expect(q('[data-testid="mcp-oauth-group-panel"]')).toHaveLength(1);
    expect(groupPanel().textContent).toContain("A, B");
    const own = q('[data-testid="mcp-oauth-panel"]');
    expect(own).toHaveLength(1);
    expect(rowOf("SOLO").contains(own[0]!)).toBe(true);
    expect(rowOf("A").textContent).toContain("https://a.example.com/mcp");
    expect(rowOf("A").textContent).not.toContain("Not signed in");
    expect(diff(rowOf("A"))).toBeNull();
  });

  it("goes to the panel of the shared sign-in, or to the server's own row, when asked for a server", async () => {
    const { useSettingsUI } = await import("../store.ts");
    const flashed = () => q(".p-card-flash");
    useSettingsUI.setState({ settingsTarget: "mcp:b" });
    await mount();
    expect(flashed()).toEqual(q('[data-testid="mcp-group"]'));
    expect(useSettingsUI.getState().settingsTarget).toBeNull();
    flashed()[0]!.classList.remove("p-card-flash");
    await act(async () => useSettingsUI.setState({ settingsTarget: "mcp:solo" }));
    expect(flashed()).toEqual([rowOf("SOLO")]);
  });

  it("is one group card: the members sit in a nested list inside it, labelled by the panel; a server outside is not in it", async () => {
    await mount();
    const cards = q('[data-testid="mcp-group"]');
    expect(cards).toHaveLength(1);
    const card = cards[0]!;
    expect(card.contains(groupPanel())).toBe(true);
    const list = card.querySelector<HTMLElement>('ul[data-testid="mcp-group-members"]')!;
    expect(list).toBeTruthy();
    expect(Array.from(list.children).map((li) => li.querySelector(".mcp-title")?.textContent)).toEqual(["A", "B"]);
    expect(card.contains(rowOf("SOLO"))).toBe(false);
    // The nested list is a list item's child, and the panel's members line names it.
    expect(card.tagName).toBe("LI");
    const label = list.getAttribute("aria-labelledby")!;
    expect(label).toBeTruthy();
    expect(document.getElementById(label)).toBe(groupPanel().querySelector('[data-testid="mcp-oauth-group-members"]'));
    // Every row is still a direct item of some list: members of the nested one, SOLO of the top one.
    expect(rowOf("SOLO").parentElement).toBe(card.parentElement);
  });

  it("a named group shows its name as the card heading above the member line", async () => {
    fake.groupLabel = "Google Workspace";
    await mount();
    const name = groupPanel().querySelector('[data-testid="mcp-oauth-group-name"]');
    expect(name?.textContent).toBe("Google Workspace");
    const members = groupPanel().querySelector('[data-testid="mcp-oauth-group-members"]')!;
    expect(members.textContent).toContain("A, B");
    expect(name!.compareDocumentPosition(members) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(q('[data-testid="mcp-oauth-group-name"]')).toHaveLength(1);
  });

  it("a group the Agent sends no name for keeps today's member line and no heading", async () => {
    await mount();
    expect(q('[data-testid="mcp-oauth-group-name"]')).toHaveLength(0);
    expect(groupPanel().textContent).toContain("A, B");
  });

  it("the group panel lists a long granted-scope set one scope per row, sorted, closed by default", async () => {
    fake.granted = true;
    fake.covers = ["a", "b"];
    const urls = Array.from({ length: 18 }, (_, i) => `https://www.googleapis.com/auth/scope-${String(17 - i).padStart(2, "0")}`);
    fake.scopes = urls;
    await mount();
    const details = groupPanel().querySelector<HTMLDetailsElement>('[data-testid="mcp-scope-list"]')!;
    expect(details.open).toBe(false);
    expect(details.querySelector("summary")!.textContent).toBe("Scopes (18)");
    expect(Array.from(details.querySelectorAll("li")).map((li) => li.textContent)).toEqual([...urls].sort());
  });

  it("an edit form opened on a member replaces that row in place, inside the group card", async () => {
    fake.servers[0]!.editable = true;
    await mount();
    await click(button(rowOf("A"), "Edit"));
    const list = q('[data-testid="mcp-group-members"]')[0]!;
    expect(list.children).toHaveLength(2);
    expect(list.children[0]!.querySelector("form, input")).toBeTruthy();
    expect(list.children[1]!.querySelector(".mcp-title")?.textContent).toBe("B");
  });

  it("Sign in on the group panel starts through its member and updates the panel and both rows in place", async () => {
    await mount();
    const rowA = rowOf("A");
    const rowB = rowOf("B");
    expect(groupPanel().getAttribute("data-state")).toBe("not_signed_in");
    await click(button(groupPanel(), "Sign in"));
    expect(starts().map((c) => [c.method, c.path])).toEqual([["POST", "api/mcp-servers/a/oauth/start"]]);
    expect(tab.location.href).toBe("https://as.example.com/authorize");

    // The sign-in finishes in the other tab and the member comes back.
    fake.granted = true;
    fake.covers = ["a", "b"];
    fake.reads.length = 0;
    await returnToTab();
    expect(groupPanel().getAttribute("data-state")).toBe("connected");
    expect(rowOf("A")).toBe(rowA);
    expect(rowOf("B")).toBe(rowB);
    expect(diff(rowA)).toBeNull();
    expect(diff(rowB)).toBeNull();
    expect(new Set(fake.reads)).toEqual(new Set(["a", "b", "solo"]));
  });

  it("a member the grant does not cover says so and its button asks for the missing permission", async () => {
    fake.granted = true;
    fake.covers = ["a"]; // b joined the group after the sign-in
    await mount();
    expect(groupPanel().getAttribute("data-state")).toBe("connected");
    const rowB = rowOf("B");
    expect(diff(rowB)!.textContent).toContain("Not covered by this sign-in");
    expect(diff(rowOf("A"))).toBeNull();

    await click(button(rowB, "Approve the extra permission"));
    expect(starts()).toEqual([{ method: "POST", path: "api/mcp-servers/b/oauth/start", body: { scope: "s:a s:new", grantGroup: "grp-g1" } }]);
    fake.covers = ["a", "b"];
    await returnToTab();
    expect(rowOf("B")).toBe(rowB); // not remounted
    expect(diff(rowB)).toBeNull();
    expect(groupPanel().getAttribute("data-state")).toBe("connected");
  });

  it("Disconnect on the panel sends one DELETE, then every row shows the new state", async () => {
    fake.granted = true;
    fake.covers = ["a", "b"];
    await mount();
    expect(groupPanel().getAttribute("data-state")).toBe("connected");
    fake.reads.length = 0;
    await click(button(groupPanel(), "Disconnect"));
    expect(deletes().map((c) => c.path)).toEqual(["api/mcp-servers/a/oauth?grantGroup=grp-g1"]);
    expect(groupPanel().getAttribute("data-state")).toBe("not_signed_in");
    expect(new Set(fake.reads)).toEqual(new Set(["a", "b", "solo"]));
  });

  it("a member that is switched off leaves the group and the rest fall back to their own panels", async () => {
    await mount();
    expect(q('[data-testid="mcp-oauth-group-panel"]')).toHaveLength(1);
    await click(button(rowOf("B"), "Disable"));
    expect(q('[data-testid="mcp-oauth-group-panel"]')).toHaveLength(0);
    expect(q('[data-testid="mcp-oauth-panel"]')).toHaveLength(3);
    await click(button(rowOf("B"), "Enable"));
    expect(q('[data-testid="mcp-oauth-group-panel"]')).toHaveLength(1);
    expect(q('[data-testid="mcp-oauth-panel"]')).toHaveLength(1);
  });

  it("a disabled member stays in the group while two others are enabled", async () => {
    fake.servers.push(def("c", { enabled: false }));
    await mount();
    expect(groupPanel().textContent).toContain("A, B, C");
    expect(rowOf("C").className).toContain("mcp-item--off");
    expect(rowOf("C").querySelector('[data-testid="mcp-oauth-panel"]')).toBeNull();
  });

  it("with every member switched off the panel keeps the state and Disconnect, and no Sign in", async () => {
    fake.granted = true;
    fake.covers = ["a", "b"];
    await mount();
    await click(button(rowOf("A"), "Disable"));
    await click(button(rowOf("B"), "Disable"));
    const panel = groupPanel();
    expect(panel.getAttribute("data-state")).toBe("connected");
    expect(panel.querySelector('[data-testid="mcp-oauth-group-all-off"]')).toBeTruthy();
    expect(button(panel, "Disconnect")).toBeTruthy();
    // A disabled member's fix waits for the member to be switched on.
    fake.covers = [];
    await act(async () => window.dispatchEvent(new Event("focus")));
    expect(button(rowOf("A"), "Approve the extra permission")).toBeUndefined();
  });
});

describe("the group on screen is the one acted on", () => {
  it("Sign in sends the group digest it saw, and a plain row sends none", async () => {
    fake.servers = [def("a"), def("b"), def("solo", { group: "" })];
    await mount();
    await click(button(groupPanel(), "Sign in"));
    expect(starts()[0]!.body.grantGroup).toBe("grp-g1");
    await click(button(rowOf("SOLO"), "Sign in"));
    expect(starts()[1]!.body.grantGroup).toBeUndefined();
  });

  it("an Agent refusal after the re-read (grant_group_changed) shows the notice and re-reads", async () => {
    fake.granted = true;
    fake.covers = ["a", "b"];
    await mount();
    fake.groupMoves = true;
    fake.reads.length = 0;
    await click(button(groupPanel(), "Disconnect"));
    expect(toasts.join("\n")).toContain("changed");
    expect(toasts.join("\n")).not.toContain("disconnected");
    expect(toastKinds).toEqual(["info"]); // a notice, not a failure
    // The refresh reads every member (the re-read before the call reads this server only) and the
    // panel is drawn from what it found: a left g1, so no group panel remains.
    expect(new Set(fake.reads)).toContain("b");
    expect(q('[data-testid="mcp-oauth-group-panel"]')).toHaveLength(0);
  });

  it("a group whose sign-in cannot be shared now offers a sign-in of this server alone, checked against the same group", async () => {
    await mount();
    fake.startRefusal = "shared_signin_unavailable";
    await click(button(groupPanel(), "Sign in"));
    const sent = starts();
    expect(sent).toHaveLength(2);
    expect(sent[0]!.body.alone).toBeUndefined();
    expect(sent[1]!.body).toMatchObject({ alone: true, grantGroup: "grp-g1" });
  });

  it("cancelling the offer to sign in alone starts nothing", async () => {
    await mount();
    fake.startRefusal = "shared_signin_unavailable";
    confirmState.answer = false;
    await click(button(groupPanel(), "Sign in"));
    expect(starts()).toHaveLength(1);
  });

  const typeClientId = async () => {
    const inputs = q('[data-testid="mcp-oauth-client"] input');
    await act(async () => {
      const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      set.call(inputs[0], "my-client");
      inputs[0]!.dispatchEvent(new Event("input", { bubbles: true }));
    });
  };

  it("a confirmed sign-in alone that needs a client id asks on a form naming the row, then resumes alone with the same group", async () => {
    await mount();
    fake.startRefusal = "shared_signin_unavailable";
    fake.startNeedsClient = true;
    await click(button(groupPanel(), "Sign in"));
    expect(starts()).toHaveLength(2);
    const form = groupPanel().querySelector('[data-testid="mcp-oauth-client"]');
    expect(form).toBeTruthy();
    expect(groupPanel().querySelector('[data-testid="mcp-oauth-client-for"]')!.textContent).toContain("A");
    await typeClientId();
    await click(button(groupPanel(), "Save and sign in"));
    expect(fake.calls.some((c) => c.method === "PUT")).toBe(true);
    const sent = starts();
    expect(sent).toHaveLength(3);
    expect(sent[2]!.body).toMatchObject({ alone: true, grantGroup: "grp-g1" });
  });

  it("the resumed sign-in alone is refused when the group changed while the client id was being saved", async () => {
    await mount();
    fake.startRefusal = "shared_signin_unavailable";
    fake.startNeedsClient = true;
    await click(button(groupPanel(), "Sign in"));
    await typeClientId();
    fake.servers.find((x) => x.id === "a")!.group = "g2"; // a leaves g1 before the save returns
    await click(button(groupPanel(), "Save and sign in"));
    expect(starts()).toHaveLength(2);
    expect(toasts.join("\n")).toContain("changed");
  });

  it("a start the Agent refuses with grant_group_changed opens no sign-in page and says so", async () => {
    await mount();
    fake.groupMoves = true;
    fake.reads.length = 0;
    tab.location.href = "";
    tab.close.mockClear();
    await click(button(groupPanel(), "Sign in"));
    expect(toasts.join("\n")).toContain("changed");
    expect(tab.location.href).toBe("");
    expect(tab.close).toHaveBeenCalled();
    expect(new Set(fake.reads)).toContain("b");
    expect(q('[data-testid="mcp-oauth-group-panel"]')).toHaveLength(0);
  });

  it("a member moved to another group by a tenant fetch is re-read, and a stale panel's Disconnect is refused", async () => {
    // a and b share g1; c and d share g2.
    fake.servers = [def("a"), def("b"), def("c", { group: "g2" }), def("d", { group: "g2" })];
    fake.granted = true;
    fake.covers = ["a", "b", "c", "d"];
    await mount();
    expect(q('[data-testid="mcp-oauth-group-panel"]')).toHaveLength(2);

    // The administrator moves a to g2's client; the member's list has the same id, enabled and URL.
    fake.servers.find((x) => x.id === "a")!.group = "g2";
    fake.tenantFetchedAt = 200;
    await click(q(".mcp-tenant-bar button")[0]!);
    const panels = q('[data-testid="mcp-oauth-group-panel"]');
    expect(panels).toHaveLength(1); // b is alone in g1 now: its own panel; a, c, d share g2
    expect(panels[0]!.textContent).toContain("A, C, D");
    expect(deletes()).toHaveLength(0);

    // The window before the re-read lands: a stale panel (drawn for g1) cannot disconnect g2.
    fake.servers.find((x) => x.id === "a")!.group = "g1";
    await click(button(panels[0]!, "Disconnect"));
    expect(deletes()).toHaveLength(0);
    expect(toasts.join("\n")).toContain("changed");
  });

  it("a sign-in started from the panel survives its representative changing and a single server joining a group", async () => {
    // b is off: a signs in on its own panel.
    fake.servers = [def("a"), def("b", { enabled: false })];
    await mount();
    expect(q('[data-testid="mcp-oauth-group-panel"]')).toHaveLength(0);
    await click(button(rowOf("A"), "Sign in"));
    expect(starts()[0]!.path).toBe("api/mcp-servers/a/oauth/start");
    // Before it returns, b is switched on (a group forms) and a off (b is the representative).
    await click(button(rowOf("B"), "Enable"));
    expect(q('[data-testid="mcp-oauth-group-panel"]')).toHaveLength(1);
    await click(button(rowOf("A"), "Disable"));
    // The sign-in finished for the group.
    fake.granted = true;
    fake.covers = ["a", "b"];
    await returnToTab();
    expect(groupPanel().getAttribute("data-state")).toBe("connected");
    expect(diff(rowOf("A"))).toBeNull();
    expect(diff(rowOf("B"))).toBeNull();
  });
});

describe("a tenant or member switch", () => {
  it("drops the previous member's state: a late read of the old generation never lands", async () => {
    let release!: () => void;
    // The old generation's read of a is slow and says "connected"; the new member is not signed in.
    fake.granted = true;
    fake.covers = ["a", "b"];
    fake.hold = { a: new Promise<void>((r) => (release = r)) };
    useTenantStore.setState({ tenant: "t1", identityRev: 1 } as never);
    await mount(<ConnectTestPage id="mcp" />);

    fake.granted = false;
    await act(async () => useTenantStore.setState({ tenant: "t2", identityRev: 2 } as never));
    await settle();
    expect(groupPanel().getAttribute("data-state")).toBe("not_signed_in");
    await act(async () => release());
    await settle();
    expect(groupPanel().getAttribute("data-state")).toBe("not_signed_in");
    expect(deletes()).toHaveLength(0);
  });
});

describe("round 2", () => {
  const releaseOnce = () => {
    let release!: () => void;
    const p = new Promise<void>((r) => (release = r));
    return { p, release };
  };

  it("a client id saved for the previous member does not start a sign-in as the next one", async () => {
    // solo is a member's own OAuth server (no group): its panel asks for a client id.
    fake.servers = [def("solo", { group: "", origin: "user", editable: true })];
    fake.startNeedsClient = true;
    useTenantStore.setState({ tenant: "t1", identityRev: 1 } as never);
    await mount(<ConnectTestPage id="mcp" />);
    await click(button(host, "Sign in"));
    const inputs = q('[data-testid="mcp-oauth-client"] input');
    expect(inputs.length).toBeGreaterThan(0);
    await act(async () => {
      const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      set.call(inputs[0], "my-client");
      inputs[0]!.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const hold = releaseOnce();
    fake.holdClient = hold.p;
    await click(button(host, "Save and sign in"));
    expect(fake.calls.some((c) => c.method === "PUT")).toBe(true);
    const startsBefore = starts().length;

    await act(async () => useTenantStore.setState({ tenant: "t2", identityRev: 2 } as never));
    await settle();
    await act(async () => hold.release());
    await settle();
    expect(starts()).toHaveLength(startsBefore); // no POST /start for the new member
    expect(tab.close).toHaveBeenCalled();
  });

  it("a shared sign-in that needs a client of its own says so and opens no client form; a single server still does", async () => {
    fake.servers = [def("a"), def("b"), def("solo", { group: "", origin: "user", editable: true })];
    fake.startNeedsClient = true;
    await mount();
    await click(button(groupPanel(), "Sign in"));
    expect(q('[data-testid="mcp-oauth-client"]')).toHaveLength(0);
    expect(toasts.join("\n")).toContain("could not be signed in together");
    expect(toastKinds).toEqual(["warn"]);
    fake.startNeedsClient = true;
    await click(button(rowOf("SOLO"), "Sign in"));
    expect(rowOf("SOLO").querySelector('[data-testid="mcp-oauth-client"]')).toBeTruthy();
  });

  it("a tenant fetch in the same second that changes only the client re-reads and regroups at once", async () => {
    fake.servers = [def("a"), def("b"), def("c", { group: "g2" }), def("d", { group: "g2" })];
    fake.granted = true;
    fake.covers = ["a", "b", "c", "d"];
    await mount();
    expect(q('[data-testid="mcp-oauth-group-panel"]')).toHaveLength(2);
    fake.servers.find((x) => x.id === "a")!.group = "g2"; // tenantFetchedAt stays 100
    await click(q(".mcp-tenant-bar button")[0]!);
    const panels = q('[data-testid="mcp-oauth-group-panel"]');
    expect(panels).toHaveLength(1);
    expect(panels[0]!.textContent).toContain("A, C, D");
  });

  it("a real notice for the started server re-reads once and says Signed in once, after the representative changed; others are ignored", async () => {
    fake.servers = [def("a"), def("b"), def("c")];
    await mount();
    await click(button(groupPanel(), "Sign in")); // started through a
    await click(button(rowOf("A"), "Disable")); // b is the representative now
    fake.granted = true;
    fake.covers = ["a", "b", "c"];

    fake.reads.length = 0;
    toasts.length = toastKinds.length = 0;
    await act(async () => announceSignInDone({ server: "zzz", outcome: "ok" }));
    await settle();
    expect(fake.reads).toEqual([]);

    await act(async () => announceSignInDone({ server: "a", outcome: "ok" }));
    await settle();
    expect(fake.reads.sort()).toEqual(["a", "b", "c"]); // one round
    expect(groupPanel().getAttribute("data-state")).toBe("connected");
    expect(toasts.filter((m) => m.includes("Signed in"))).toHaveLength(1);
    // Named by the covered servers' row labels (the Agent lists them by name), as a success toast.
    expect(toasts).toEqual(["Signed in to A, B, C."]);
    expect(toastKinds).toEqual(["success"]);
  });

  it("a failed first sign-in of a named group names the group, as an error toast", async () => {
    fake.groupLabel = "Google Workspace";
    fake.servers = [def("a"), def("b")];
    await mount();
    await click(button(groupPanel(), "Sign in")); // nothing granted yet: the status lists no covered servers
    toasts.length = toastKinds.length = 0;
    await act(async () => announceSignInDone({ server: "a", outcome: "authorization_denied" }));
    await settle();
    expect(toasts).toHaveLength(1);
    expect(toasts[0]).toMatch(/^Sign-in to Google Workspace did not finish: /);
    expect(toastKinds).toEqual(["error"]);
  });

  it("a failure notice during the token exchange does not end the wait; the success that follows is said", async () => {
    fake.servers = [def("a"), def("b")];
    await mount();
    await click(button(groupPanel(), "Sign in"));
    toasts.length = toastKinds.length = 0;
    // The callback took the pending record and is exchanging the code (#6016).
    fake.exchanging = ["a"];
    await act(async () => announceSignInDone({ server: "a", outcome: "state_expired" }));
    await settle();
    expect(toasts).toEqual([]);
    fake.exchanging = [];
    fake.granted = true;
    fake.covers = ["a", "b"];
    await act(async () => announceSignInDone({ server: "a", outcome: "ok" }));
    await settle();
    expect(groupPanel().getAttribute("data-state")).toBe("connected");
    expect(toasts).toEqual(["Signed in to A, B."]);
    expect(toastKinds).toEqual(["success"]);
  });

  it("a refused exchange is still said once it is over", async () => {
    fake.servers = [def("a"), def("b")];
    await mount();
    await click(button(groupPanel(), "Sign in"));
    toasts.length = toastKinds.length = 0;
    fake.exchanging = ["a"];
    await act(async () => announceSignInDone({ server: "a", outcome: "token_exchange_failed" }));
    await settle();
    expect(toasts).toEqual([]);
    fake.exchanging = [];
    await act(async () => announceSignInDone({ server: "a", outcome: "token_exchange_failed" }));
    await settle();
    expect(toasts).toHaveLength(1);
    expect(toasts[0]).toContain("refused the code");
    expect(toastKinds).toEqual(["error"]);
  });

  it("a failure notice met during the exchange is decided once the exchange is over, with no notice after it", async () => {
    fake.servers = [def("a"), def("b")];
    await mount();
    await click(button(groupPanel(), "Sign in"));
    toasts.length = toastKinds.length = 0;
    vi.useFakeTimers();
    try {
      // The Control Plane gave up on the callback while the Agent was still exchanging the code.
      fake.exchanging = ["a"];
      await act(async () => announceSignInDone({ server: "a", outcome: "workspace_unreachable" }));
      await settle();
      expect(toasts).toEqual([]);
      await act(async () => vi.advanceTimersByTimeAsync(EXCHANGE_RECHECK_MS));
      await settle();
      expect(toasts).toEqual([]); // still exchanging: read again later
      fake.exchanging = []; // and it was refused
      await act(async () => vi.advanceTimersByTimeAsync(EXCHANGE_RECHECK_MS));
      await settle();
      expect(toasts).toHaveLength(1);
      expect(toastKinds).toEqual(["error"]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("a failure notice read after the exchange stored the grant says Signed in, once", async () => {
    fake.servers = [def("a"), def("b")];
    await mount();
    await click(button(groupPanel(), "Sign in"));
    toasts.length = toastKinds.length = 0;
    // A stray failure notice arrived during the exchange; by the time it is read, the grant is stored.
    // The real notice comes right behind it, before the stray one's read is answered.
    fake.granted = true;
    fake.covers = ["a", "b"];
    let release!: () => void;
    fake.hold = { a: new Promise<void>((r) => (release = r)) };
    await act(async () => announceSignInDone({ server: "a", outcome: "state_expired" }));
    await settle();
    await act(async () => announceSignInDone({ server: "a", outcome: "ok" }));
    await settle();
    await act(async () => release());
    await settle();
    expect(toasts).toEqual(["Signed in to A, B."]);
    expect(toastKinds).toEqual(["success"]);
  });

  it("a focus re-read that finds the new grant after a stray failure notice says Signed in, once", async () => {
    fake.servers = [def("a"), def("b")];
    await mount();
    await click(button(groupPanel(), "Sign in"));
    toasts.length = toastKinds.length = 0;
    vi.useFakeTimers();
    try {
      fake.exchanging = ["a"];
      await act(async () => announceSignInDone({ server: "a", outcome: "state_expired" }));
      await settle();
      expect(toasts).toEqual([]);
      // The member comes back to the tab before the real ok.
      fake.exchanging = [];
      fake.granted = true;
      fake.covers = ["a", "b"];
      await returnToTab();
      expect(toasts).toEqual(["Signed in to A, B."]);
      await act(async () => announceSignInDone({ server: "a", outcome: "ok" }));
      await act(async () => vi.advanceTimersByTimeAsync(EXCHANGE_RECHECK_MS * 2));
      await settle();
      expect(toasts).toEqual(["Signed in to A, B."]);
      expect(toastKinds).toEqual(["success"]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("an earlier sign-in's late read does not end the next sign-in's wait", async () => {
    fake.servers = [def("a"), def("b")];
    await mount();
    await click(button(groupPanel(), "Sign in"));
    toasts.length = toastKinds.length = 0;
    vi.useFakeTimers();
    try {
      fake.exchanging = ["a"];
      await act(async () => announceSignInDone({ server: "a", outcome: "workspace_unreachable" }));
      await settle();
      // The first sign-in's read again of a is held (it answers "failed"); a second one starts meanwhile.
      fake.exchanging = [];
      let release!: () => void;
      fake.hold = { a: new Promise<void>((r) => (release = r)) };
      await act(async () => vi.advanceTimersByTimeAsync(EXCHANGE_RECHECK_MS));
      await click(button(groupPanel(), "Sign in"));
      toasts.length = toastKinds.length = 0;
      await act(async () => release());
      await settle();
      expect(toasts).toEqual([]);
      fake.granted = true;
      fake.covers = ["a", "b"];
      await act(async () => announceSignInDone({ server: "a", outcome: "ok" }));
      await settle();
      expect(toasts).toEqual(["Signed in to A, B."]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("the exchange of the server the sign-in started from keeps the wait after the representative changed", async () => {
    fake.servers = [def("a"), def("b"), def("c")];
    await mount();
    await click(button(groupPanel(), "Sign in")); // started through a
    await click(button(rowOf("A"), "Disable")); // b is the representative now
    toasts.length = toastKinds.length = 0;
    fake.exchanging = ["a"]; // only a's callback is exchanging
    await act(async () => announceSignInDone({ server: "a", outcome: "state_expired" }));
    await settle();
    expect(toasts).toEqual([]);
    fake.exchanging = [];
    fake.granted = true;
    fake.covers = ["a", "b", "c"];
    await act(async () => announceSignInDone({ server: "a", outcome: "ok" }));
    await settle();
    expect(toasts).toEqual(["Signed in to A, B, C."]);
  });

  it("when every enabled member is uncovered the panel shows the state only and the rows carry the fix", async () => {
    fake.granted = true;
    fake.covers = [];
    await mount();
    const panel = groupPanel();
    expect(panel.querySelector('[data-testid="mcp-oauth-group-fix-rows"]')).toBeTruthy();
    expect(button(panel, "Approve the extra permission")).toBeUndefined();
    expect(button(panel, "Sign in")).toBeUndefined();
    expect(button(rowOf("A"), "Approve the extra permission")).toBeTruthy();
    expect(button(rowOf("B"), "Approve the extra permission")).toBeTruthy();
  });
});

describe("round 3", () => {
  it("a member's connection test result keeps its text but does not sign in from a shared row; a single server's does", async () => {
    fake.servers = [def("a"), def("b", { enabled: false }), def("c"), def("solo", { group: "", origin: "user", editable: true })];
    await mount();
    for (const name of ["A", "B", "SOLO"]) await click(button(rowOf(name), "Test connection"));
    for (const name of ["A", "B"]) {
      expect(rowOf(name).querySelector('[data-testid="mcp-oauth-probe"]')).toBeTruthy();
      expect(rowOf(name).textContent).toContain("OAuth sign-in required");
      expect(button(rowOf(name), "Sign in")).toBeUndefined();
    }
    expect(starts()).toHaveLength(0);
    expect(rowOf("SOLO").querySelector('[data-testid="mcp-oauth-probe"] button')).toBeTruthy();
  });

  it("keeps a started sign-in pending while the old grant is still there with the new one held", async () => {
    fake.servers = [def("a")];
    fake.granted = true;
    fake.covers = ["a"];
    fake.grantGeneration = "first";
    // The harness stands in for the tab: it holds the board and records the notices.
    let board!: ReturnType<typeof useOAuthBoardState>;
    const finished: boolean[] = [];
    function Harness() {
      board = useOAuthBoardState(fake.servers.map(wire) as never, true);
      return null;
    }
    await mount(<Harness />);
    board.onNotice((_notice, _statuses, done) => finished.push(done));
    await act(async () => board.markPending("a"));
    // A re-sign-in is under way: the Agent reports the old grant and the held sign-in. Focusing the
    // Console reads it and must not end the wait.
    fake.pendingReg = true;
    await returnToTab();
    // It finishes: a new grant, nothing held. The notice is acted on and judged by the new grant.
    fake.pendingReg = false;
    fake.grantGeneration = "second";
    await act(async () => announceSignInDone({ server: "a", outcome: "ok" }));
    await settle();
    expect(finished).toEqual([true]);
    await act(async () => announceSignInDone({ server: "a", outcome: "ok" }));
    await settle();
    expect(finished).toEqual([true]);
  });

  it("a read that began before a new sign-in started does not end that sign-in", async () => {
    fake.servers = [def("a")];
    let board!: ReturnType<typeof useOAuthBoardState>;
    const finished: boolean[] = [];
    function Harness() {
      board = useOAuthBoardState(fake.servers.map(wire) as never, true);
      return null;
    }
    await mount(<Harness />);
    board.onNotice((_notice, _statuses, done) => finished.push(done));
    await act(async () => board.markPending("a")); // sign-in A
    // A succeeded; a read that sees its grant is out, and the member starts B before it is answered.
    fake.granted = true;
    fake.covers = ["a"];
    fake.grantGeneration = "A";
    let release!: () => void;
    fake.hold = { a: new Promise<void>((r) => (release = r)) };
    let read!: Promise<unknown>;
    await act(async () => void (read = board.loadAll()));
    await act(async () => board.markPending("a")); // sign-in B, from the grant still on screen
    await act(async () => release());
    await act(async () => void (await read));
    await settle();
    expect(finished).toEqual([]); // A's grant is not B's end
    fake.grantGeneration = "B";
    await act(async () => announceSignInDone({ server: "a", outcome: "ok" }));
    await settle();
    expect(finished).toEqual([true]);
  });

  it("refreshes both Console tabs waiting for a re-sign-in to the same server", async () => {
    fake.servers = [def("a")];
    fake.granted = true;
    fake.covers = ["a"];
    fake.grantGeneration = "first";
    fake.scopes = ["mcp:read"];
    await mount(
      <>
        <div data-testid="console-tab"><McpTab /></div>
        <div data-testid="console-tab"><McpTab /></div>
      </>,
    );
    const tabs = q('[data-testid="console-tab"]');
    expect(tabs).toHaveLength(2);
    for (const tab of tabs) {
      expect(tab.textContent).toContain("Scopes: mcp:read");
      await click(button(tab, "Sign in again"));
    }
    expect(starts().map(({ path }) => path)).toEqual([
      "api/mcp-servers/a/oauth/start",
      "api/mcp-servers/a/oauth/start",
    ]);
    toasts.length = toastKinds.length = 0;

    fake.grantGeneration = "second";
    fake.scopes = ["mcp:write"];
    await act(async () => announceSignInDone({ server: "a", outcome: "ok" }));
    await settle();

    for (const tab of tabs) {
      expect(tab.querySelector('[data-testid="mcp-oauth-panel"]')?.getAttribute("data-state")).toBe("connected");
      expect(tab.textContent).toContain("Scopes: mcp:write");
    }
    expect(toasts).toEqual(["Signed in to A.", "Signed in to A."]);
    expect(toastKinds).toEqual(["success", "success"]);
  });

  it("a status read that throws is that server's own error; the others still arrive", async () => {
    fake.throwFor = ["solo"];
    await mount();
    expect(rowOf("SOLO").querySelector('[data-testid="mcp-oauth-status-error"]')).toBeTruthy();
    expect(button(rowOf("SOLO"), "Reload")).toBeTruthy();
    expect(groupPanel().getAttribute("data-state")).toBe("not_signed_in");
  });
});

describe("refusals shown on the tab", () => {
  const refused = { kind: "service_disabled", service: "docsmcp.googleapis.com", at: 1 };
  const solo = () => rowOf("SOLO");
  const note = (row: HTMLElement) => row.querySelector('[data-testid="mcp-refusal"]');

  it("a refusal made from a CLI session appears when the member comes back to the tab, and goes when the call is fixed", async () => {
    let now = 1_000_000;
    vi.spyOn(Date, "now").mockImplementation(() => now);
    fake.servers = [def("solo", { group: "", origin: "user", editable: true })];
    await mount();
    expect(note(solo())).toBeNull();
    fake.refusals.solo = refused;
    now += 30_000;
    await returnToTab();
    expect(note(solo())!.textContent).toContain("docsmcp.googleapis.com");
    expect(solo().querySelector('[data-testid="mcp-oauth-panel"]')).toBeTruthy(); // same row, no remount
    delete fake.refusals.solo;
    now += 30_000;
    await returnToTab();
    expect(note(solo())).toBeNull();
    vi.restoreAllMocks();
  });

  it("a connection test that makes or clears a refusal updates the row at once", async () => {
    fake.servers = [def("solo", { group: "", origin: "user", editable: true })];
    await mount();
    fake.refusals.solo = refused;
    fake.probe = { ok: true, toolCount: 3, elapsedMs: 5, serverName: "Docs", refusal: refused };
    await click(button(solo(), "Test connection"));
    expect(note(solo())).toBeTruthy();
    expect(solo().querySelector('[data-testid="mcp-probe-refusal"]')).toBeTruthy();
    delete fake.refusals.solo;
    fake.probe = { ok: true, toolCount: 3, elapsedMs: 5, serverName: "Docs" };
    await click(button(solo(), "Test connection"));
    expect(note(solo())).toBeNull();
  });

  it("an OAuth-required test result that carries a refusal shows it first and offers no Sign in", async () => {
    fake.servers = [def("solo", { group: "", origin: "user", editable: true })];
    await mount();
    fake.probe = { ok: false, toolCount: 0, elapsedMs: 5, error: "OAuth required", code: "oauth_required", oauth: { required: true, servers: [] }, refusal: refused };
    await click(button(solo(), "Test connection"));
    expect(solo().querySelector('[data-testid="mcp-probe-refusal"]')!.textContent).toContain("docsmcp.googleapis.com");
    expect(solo().querySelector('[data-testid="mcp-oauth-probe"] button')).toBeNull();
  });
});

describe("a step-up is one server's", () => {
  it("is what a request for that server goes to, and the panel for another member", async () => {
    const { useSettingsUI } = await import("../store.ts");
    fake.servers = [def("a"), def("b"), def("c")];
    fake.granted = true;
    fake.covers = ["a", "b", "c"];
    fake.stepUps = { b: "wide:mail" };
    useSettingsUI.setState({ settingsTarget: "mcp:b" });
    await mount();
    expect(q(".p-card-flash")).toEqual([rowOf("B")]);
    q(".p-card-flash")[0]!.classList.remove("p-card-flash");
    await act(async () => useSettingsUI.setState({ settingsTarget: "mcp:a" }));
    expect(q(".p-card-flash")).toEqual(q('[data-testid="mcp-group"]'));
  });

  it("shows on the row of the server whose tool asked, not on the group panel or the other rows", async () => {
    fake.servers = [def("a"), def("b"), def("c")];
    fake.granted = true;
    fake.covers = ["a", "b", "c"];
    fake.stepUps = { b: "wide:mail" };
    await mount();
    const panel = groupPanel();
    expect(panel.getAttribute("data-state")).toBe("connected");
    expect(button(panel, "Approve the extra permission")).toBeUndefined();
    expect(panel.textContent).not.toContain("wide:mail");
    expect(diff(rowOf("A"))).toBeNull();
    expect(diff(rowOf("C"))).toBeNull();
    const own = diff(rowOf("B"))!;
    expect(own.textContent).toContain("asked for more permission");
    expect(own.textContent).toContain("wide:mail");
    // Approving it asks through that server only.
    await click(button(rowOf("B"), "Approve the extra permission"));
    expect(starts()).toEqual([{ method: "POST", path: "api/mcp-servers/b/oauth/start", body: { scope: "s:a wide:mail", grantGroup: "grp-g1" } }]);
  });

  it("a member row's step-up, confirmed to sign in alone, asks for the client id on that row and resumes with the same scope and group", async () => {
    fake.servers = [def("a"), def("b"), def("c")];
    fake.granted = true;
    fake.covers = ["a", "b", "c"];
    fake.stepUps = { b: "wide:mail" };
    await mount();
    fake.startRefusal = "shared_signin_unavailable";
    fake.startNeedsClient = true;
    await click(button(rowOf("B"), "Approve the extra permission"));
    expect(starts()).toHaveLength(2);
    const form = rowOf("B").querySelector('[data-testid="mcp-oauth-client"]');
    expect(form).toBeTruthy();
    const inputs = Array.from(form!.querySelectorAll("input"));
    await act(async () => {
      const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      set.call(inputs[0], "my-client");
      inputs[0]!.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await click(button(rowOf("B"), "Save and sign in"));
    const put = fake.calls.find((c) => c.method === "PUT");
    expect(put?.path).toBe("api/mcp-servers/b/oauth/client");
    const sent = starts();
    expect(sent).toHaveLength(3);
    expect(sent[2]).toMatchObject({ path: "api/mcp-servers/b/oauth/start", body: { scope: "s:a wide:mail", alone: true, grantGroup: "grp-g1" } });
  });

  it("a row whose latest refusal is for a scope the tenant does not distribute shows no approval beside it", async () => {
    fake.servers = [def("a"), def("b")];
    fake.granted = true;
    fake.covers = ["a", "b"];
    fake.stepUps = { b: "s:a" }; // an earlier tool's step-up
    fake.refusals = { b: { kind: "scope_not_distributed", at: 1 } };
    await mount();
    expect(rowOf("B").querySelector('[data-testid="mcp-refusal"]')!.textContent).toContain("does not distribute");
    expect(diff(rowOf("B"))).toBeNull();
    expect(button(rowOf("B"), "Approve the extra permission")).toBeUndefined();
  });

  it("a step-up on every enabled member still leaves the group panel on the shared sign-in", async () => {
    fake.servers = [def("a"), def("b")];
    fake.granted = true;
    fake.covers = ["a", "b"];
    fake.stepUps = { a: "x", b: "y" };
    await mount();
    expect(groupPanel().getAttribute("data-state")).toBe("connected");
    expect(groupPanel().querySelector('[data-testid="mcp-oauth-group-fix-rows"]')).toBeNull();
    expect(diff(rowOf("A"))).toBeTruthy();
    expect(diff(rowOf("B"))).toBeTruthy();
  });
});
