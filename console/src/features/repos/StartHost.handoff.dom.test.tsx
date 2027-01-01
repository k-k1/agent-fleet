// Launching from a handoff another member offered (issue #2020, ADR 0057 decision 6).
//
// The offer is taken before the session is created, so an offer the sender withdrew while the
// recipient's launch dialog was open is never launched, and the recipient is told why. A launch
// that fails gives the take back. These replace run-sheet step H-14 on #1960.
//
// StartHost, useStartWork and the API client are the real ones: only fetch is stubbed, so the
// answers go through the same parsing the Console applies to the CP's (the client stamps every
// error's `status` with the HTTP status, which is why the CP names the offer's in offerStatus).
// The dialog is a stub that presses launch.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { LaunchOpts } from "./LaunchModal.tsx";

vi.mock("../sessions/open.ts", () => ({ openSessionChat: vi.fn(), openSessionTerminal: vi.fn() }));
vi.mock("./useRepoRail.ts", () => ({ useRepoRailContext: () => ({ access: { kinds: { get: (k: string) => ({ kind: k }), has: () => true }, noRoute: false, allOff: false, refresh: () => {} }, launchKinds: ["claude"], connsSettling: false }) }));
vi.mock("./StartModal.tsx", () => ({ StartModal: () => null }));
vi.mock("../mirror/HandoffProposal.tsx", () => ({ markHandoffLaunched: vi.fn() }));
vi.mock("./LaunchModal.tsx", () => ({
  LaunchModal: (p: { notice?: ReactNode; onLaunch: (o: LaunchOpts) => Promise<{ ok: boolean }> }) => (<>
    {p.notice}
    <button
      type="button"
      data-testid="launch"
      onClick={() =>
        void p
          .onLaunch({
            kind: "claude", driver: (globalThis as { __launchDriver?: string }).__launchDriver ?? "", model: "", effort: "", startMode: "normal", prompt: "carry on",
            title: "Carry on", images: [], subdir: "", base: "feature/x", newBranch: "take/x", worktree: true,
          } as LaunchOpts)
          .catch(() => undefined) // a thrown launch is the dialog's to show; here only the offer matters
      }
    >
      launch
    </button>
  </>),
}));

const { StartHost } = await import("./StartHost.tsx");
const { useReposStore } = await import("./store.ts");
const { useLaunchSeed, useLaunchTarget } = await import("./store.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { setTenant } = await import("../../core/api/client.ts");
const { forgetHandoffLaunches } = await import("../sharing/acceptHandoff.ts");
const { t } = await import("../../lib/i18n/index.ts");

let root: Root | null = null;
let host: HTMLDivElement;
const fetchMock = vi.fn();

type Answer = { status: number; body: unknown } | { status: number; raw: string } | "network-error";

/** Answers fetch per path suffix (POSTs only; the handoff store's GETs get empty lists). */
function routes(answers: Record<string, Answer>) {
  fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
    const path = new URL(url, "http://console.test/").pathname;
    if ((init?.method ?? "GET") === "GET") return new Response(JSON.stringify({ offers: [] }), { status: 200 });
    for (const [suffix, a] of Object.entries(answers)) {
      if (!path.endsWith(suffix)) continue;
      if (a === "network-error") throw new TypeError("Failed to fetch");
      if ("raw" in a) return new Response(a.raw, { status: a.status, headers: { "Content-Type": "text/html" } });
      return new Response(JSON.stringify(a.body), { status: a.status, headers: { "Content-Type": "application/json" } });
    }
    throw new Error("unexpected call " + path);
  });
}

/** The POSTs made to paths ending in suffix, with their parsed bodies. */
const posts = (suffix: string) =>
  fetchMock.mock.calls
    .filter(([url, init]) => (init?.method ?? "GET") === "POST" && new URL(url, "http://console.test/").pathname.endsWith(suffix))
    .map(([, init]) => JSON.parse(String(init?.body ?? "null")) as Record<string, unknown>);
const postPaths = () =>
  fetchMock.mock.calls
    .filter(([, init]) => (init?.method ?? "GET") === "POST")
    .map(([url]) => new URL(url, "http://console.test/").pathname);

async function pressLaunch() {
  await act(async () => {
    host.querySelector<HTMLButtonElement>("[data-testid=launch]")!.click();
  });
  // Let the take → create → accept/release chain settle.
  for (let i = 0; i < 10; i++) await act(async () => await new Promise((r) => setTimeout(r, 0)));
}

beforeEach(async () => {
  useTenantStore.setState({ resolved: true }); // booted: a launch waits for the tenant
  fetchMock.mockReset();
  vi.stubGlobal("fetch", fetchMock);
  useLaunchSeed.getState().set("carry on", "Carry on", "", "", "offer-1");
  useLaunchTarget.getState().open({ name: "private", path: "/home/dev/repos/private", branch: "feature/x" } as never);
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
  root = null;
  useLaunchSeed.getState().clear();
  useLaunchTarget.getState().clear();
  useTenantStore.setState({ tenant: "", whoami: null });
  setTenant("");
  forgetHandoffLaunches();
  vi.unstubAllGlobals();
});

const decided = (offerStatus: string): Answer => ({
  status: 409,
  body: { error: { code: "handoff_already_decided", message: "the handoff was already decided", status: offerStatus, offerStatus } },
});

describe("launching from a received handoff", () => {
  it("refuses the launch of an offer withdrawn while the dialog was open, creates nothing, and says why", async () => {
    routes({ "/offer-1/take": decided("withdrawn") });
    await pressLaunch();
    expect(posts("/api/sessions")).toHaveLength(0);
    expect(posts("/accept")).toHaveLength(0);
    expect(document.body.textContent).toContain(t("handoff.take_withdrawn"));
    // The dialog stays up (no launch happened), so the user can read why and close it.
    expect(host.querySelector("[data-testid=launch]")).not.toBeNull();
  });

  it.each([
    ["declined", "handoff.take_declined"],
    ["accepted", "handoff.take_accepted"],
    ["expired", "handoff.take_expired"],
  ] as const)("names a %s offer as such", async (status, key) => {
    routes({ "/offer-1/take": decided(status) });
    await pressLaunch();
    expect(posts("/api/sessions")).toHaveLength(0);
    expect(document.body.textContent).toContain(t(key));
  });

  it("takes the offer before the session is created, carries the take, and accepts with its token", async () => {
    routes({
      "/offer-1/take": { status: 200, body: { status: "pending", token: "tok-1" } },
      "/api/sessions": { status: 201, body: { name: "s-taken" } },
      "/offer-1/accept": { status: 200, body: { status: "accepted" } },
    });
    await pressLaunch();
    const order = postPaths();
    expect(order.findIndex((p) => p.endsWith("/offer-1/take"))).toBeLessThan(order.findIndex((p) => p.endsWith("/api/sessions")));
    expect(posts("/api/sessions")[0].handoff_take).toEqual({ offerId: "offer-1", token: "tok-1" });
    expect(posts("/offer-1/accept")[0]).toEqual({ sessionName: "s-taken", token: "tok-1" });
    expect(posts("/release")).toHaveLength(0);
  });

  it("gives the offer back when the launch fails, and does not accept it", async () => {
    routes({
      "/offer-1/take": { status: 200, body: { status: "pending", token: "tok-2" } },
      "/api/sessions": { status: 502, body: { error: { code: "worktree_failed", message: "worktree add: invalid reference" } } },
      "/offer-1/release": { status: 200, body: { status: "pending" } },
    });
    await pressLaunch();
    expect(posts("/offer-1/release")[0]).toEqual({ token: "tok-2" });
    expect(posts("/accept")).toHaveLength(0);
  });

  it("creates nothing and says why when the CP fences the create (the take was lost meanwhile)", async () => {
    routes({
      "/offer-1/take": { status: 200, body: { status: "pending", token: "tok-5" } },
      "/api/sessions": { status: 409, body: { error: { code: "handoff_take_lost", message: "lost" } } },
      "/offer-1/release": { status: 409, body: { error: { code: "handoff_not_taken", status: "withdrawn", offerStatus: "withdrawn" } } },
    });
    await pressLaunch();
    expect(posts("/accept")).toHaveLength(0);
    expect(document.body.textContent).toContain(t("err.handoff_take_lost"));
  });

  // #2040: the create's outcome is unknown, so the session may exist. Giving the offer back
  // would let the sender withdraw it and start the same work.
  it.each([
    ["the request throws", "network-error" as Answer],
    ["a gateway answers with its own page", { status: 504, raw: "<html>Gateway Timeout</html>" } as Answer],
  ])("keeps the take when %s, and the next press accepts the session the lost launch created", async (_, lost) => {
    routes({ "/offer-1/take": { status: 200, body: { status: "pending", token: "tok-3" } }, "/api/sessions": lost });
    await pressLaunch();
    expect(posts("/release")).toHaveLength(0);
    expect(posts("/accept")).toHaveLength(0);
    expect(document.body.textContent).toContain(t("handoff.launch_unknown"));
    expect(host.querySelector("[data-testid=launch]")).not.toBeNull();

    fetchMock.mockClear();
    routes({ "/offer-1/take": { status: 200, body: { status: "accepted", sessionName: "s-lost" } } });
    await pressLaunch();
    expect(posts("/offer-1/take")[0]).toEqual({ token: "tok-3" });
    expect(posts("/api/sessions")).toHaveLength(0);
    expect(posts("/release")).toHaveLength(0);
    expect(document.body.textContent).toContain(t("handoff.launch_recovered", { name: "s-lost" }));
  });

  it("launches under the fresh take the next press gets when nothing was created", async () => {
    routes({ "/offer-1/take": { status: 200, body: { status: "pending", token: "tok-6" } }, "/api/sessions": "network-error" });
    await pressLaunch();
    fetchMock.mockClear();
    routes({
      "/offer-1/take": { status: 200, body: { status: "pending", token: "tok-7" } },
      "/api/sessions": { status: 201, body: { name: "s-again" } },
      "/offer-1/accept": { status: 200, body: { status: "accepted" } },
    });
    await pressLaunch();
    expect(posts("/offer-1/take")[0]).toEqual({ token: "tok-6" });
    expect(posts("/api/sessions")[0].handoff_take).toEqual({ offerId: "offer-1", token: "tok-7" });
    expect(posts("/offer-1/accept")[0]).toEqual({ sessionName: "s-again", token: "tok-7" });
  });

  it("keeps the take when the CP refuses to release it because the create reached the Agent", async () => {
    routes({
      "/offer-1/take": { status: 200, body: { status: "pending", token: "tok-8" } },
      "/api/sessions": { status: 504, body: { error: { code: "upstream_timeout", message: "gateway" } } },
      "/offer-1/release": { status: 409, body: { error: { code: "handoff_launch_unknown", message: "x", status: "pending", offerStatus: "pending" } } },
    });
    await pressLaunch();
    expect(document.body.textContent).toContain(t("handoff.launch_unknown"));
    fetchMock.mockClear();
    routes({ "/offer-1/take": { status: 200, body: { status: "accepted", sessionName: "s-proxied" } } });
    await pressLaunch();
    expect(posts("/offer-1/take")[0]).toEqual({ token: "tok-8" });
    expect(document.body.textContent).toContain(t("handoff.launch_recovered", { name: "s-proxied" }));
  });

  it("starts the driver fallback over under a new take, since a take starts one create", async () => {
    (globalThis as { __launchDriver?: string }).__launchDriver = "managed";
    let takes = 0;
    let creates = 0;
    fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
      const path = new URL(url, "http://console.test/").pathname;
      const json = (status: number, body: unknown) =>
        new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
      if ((init?.method ?? "GET") === "GET") return json(200, { offers: [] });
      if (path.endsWith("/offer-1/take")) return json(200, { status: "pending", token: `tok-r${++takes}` });
      if (path.endsWith("/offer-1/release")) return json(409, { error: { code: "handoff_not_taken", status: "pending", offerStatus: "pending" } });
      if (path.endsWith("/offer-1/accept")) return json(200, { status: "accepted" });
      if (path.endsWith("/api/sessions")) {
        return ++creates === 1
          ? json(400, { error: { code: "driver_unsupported", message: "no managed" } })
          : json(201, { name: "s-tui" });
      }
      throw new Error("unexpected call " + path);
    });
    try {
      await pressLaunch();
    } finally {
      delete (globalThis as { __launchDriver?: string }).__launchDriver;
    }
    const created = posts("/api/sessions");
    expect(created.map((b) => b.handoff_take)).toEqual([
      { offerId: "offer-1", token: "tok-r1" },
      { offerId: "offer-1", token: "tok-r2" },
    ]);
    expect(created[1].driver).toBeUndefined();
    expect(posts("/offer-1/accept")[0]).toEqual({ sessionName: "s-tui", token: "tok-r2" });
  });

  it("says the outcome is still unknown when the CP cannot ask the workspace", async () => {
    routes({
      "/offer-1/take": { status: 409, body: { error: { code: "handoff_launch_unknown", message: "x", status: "pending", offerStatus: "pending" } } },
    });
    await pressLaunch();
    expect(posts("/api/sessions")).toHaveLength(0);
    expect(document.body.textContent).toContain(t("handoff.take_unknown"));
  });

  it("launches nothing from an offer that is no longer launchable (#2058 review F5)", async () => {
    routes({
      "/offer-1/take": { status: 409, body: { error: { code: "handoff_unavailable", message: "x", offerStatus: "pending" } } },
    });
    await pressLaunch();
    expect(posts("/api/sessions")).toHaveLength(0);
    expect(document.body.textContent).toContain(t("handoff.take_unavailable"));
  });

  it("shows a session the workspace reports after the handoff was given back (#2058)", async () => {
    routes({
      "/offer-1/take": {
        status: 409,
        body: { error: { code: "handoff_session_after_give_back", message: "x", offerStatus: "pending", sessionName: "s-late" } },
      },
    });
    await pressLaunch();
    expect(posts("/api/sessions")).toHaveLength(0);
    expect(document.body.textContent).toContain(t("handoff.take_after_give_back", { name: "s-late" }));
  });

  it("tells the user when the session started but the acceptance could not be recorded", async () => {
    routes({
      "/offer-1/take": { status: 200, body: { status: "pending", token: "tok-4" } },
      "/api/sessions": { status: 201, body: { name: "s-late" } },
      "/offer-1/accept": { status: 409, body: { error: { code: "handoff_not_taken", message: "x", status: "expired", offerStatus: "expired" } } },
    });
    await pressLaunch();
    expect(document.body.textContent).toContain(t("handoff.accept_unrecorded", { err: "expired" }));
  });

  it("does not take anything for a launch that is not from an offer", async () => {
    await act(async () => useLaunchSeed.getState().clear());
    routes({ "/api/sessions": { status: 201, body: { name: "s-plain" } } });
    await pressLaunch();
    expect(posts("/take")).toHaveLength(0);
    expect(posts("/api/sessions")).toHaveLength(1);
    expect(posts("/api/sessions")[0].handoff_take).toBeUndefined();
  });

  // #5254: the API client stamps each request with the tenant that is active when it is SENT, so
  // a switch while the chain is in flight would send the create to a tenant the take was never
  // made in. Each case switches at one hop of the chain and expects nothing past it.
  describe("when the tenant or account switches mid-launch", () => {
    const json = (status: number, body: unknown) =>
      new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
    const switches = {
      tenant: () => useTenantStore.setState({ tenant: "other" }),
      account: () => useTenantStore.setState({ whoami: { email: "someone-else@example.test" } as never }),
      // A tenant switch whose storage write threw: the request side moved, the store did not.
      sent: () => setTenant("other"),
    };
    const back = () => {
      useTenantStore.setState({ tenant: "", whoami: { email: "first@example.test" } as never });
      setTenant("");
    };
    beforeEach(() => {
      useTenantStore.setState({ tenant: "", whoami: { email: "first@example.test" } as never });
    });
    const seq = () => postPaths().map((p) => p.split("/").slice(-1)[0]);

    it.each(Object.entries(switches))("sends no create, release or accept when the %s switched while the take was out", async (_, doSwitch) => {
      fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
        const path = new URL(url, "http://console.test/").pathname;
        if ((init?.method ?? "GET") === "GET") return json(200, { offers: [] });
        if (path.endsWith("/offer-1/take")) {
          doSwitch();
          return json(200, { status: "pending", token: "tok-s1" });
        }
        throw new Error("unexpected call " + path);
      });
      await pressLaunch();
      expect(seq()).toEqual(["take"]);
      // The take's answer belongs to the tenant it was sent to: nothing is said about it here.
      expect(document.body.textContent).not.toContain(t("handoff.launch_unknown"));
    });

    // The store and the request side already disagreed when the button was pressed (a failed
    // storage write earlier): both would be taken as the baseline, and the take would go to the
    // tenant the screen does not show.
    it("begins nothing and says so when the store and the request side disagree before the first take", async () => {
      fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
        const path = new URL(url, "http://console.test/").pathname;
        if ((init?.method ?? "GET") === "GET") return json(200, { offers: [] });
        throw new Error("unexpected call " + path);
      });
      setTenant("other");
      await pressLaunch();
      expect(postPaths()).toEqual([]);
      expect(document.body.textContent).toContain(t("handoff.scope_mismatch"));
    });

    it("does not report a refusal that came from the tenant the member has left", async () => {
      fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
        const path = new URL(url, "http://console.test/").pathname;
        if ((init?.method ?? "GET") === "GET") return json(200, { offers: [] });
        if (path.endsWith("/offer-1/take")) {
          switches.tenant();
          return json(409, { error: { code: "handoff_already_decided", offerStatus: "withdrawn" } });
        }
        throw new Error("unexpected call " + path);
      });
      await pressLaunch();
      expect(posts("/api/sessions")).toHaveLength(0);
      expect(document.body.textContent).not.toContain(t("handoff.take_withdrawn"));
    });

    it("sends no second create when it switched while the driver fallback renewed the take", async () => {
      (globalThis as { __launchDriver?: string }).__launchDriver = "managed";
      fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
        const path = new URL(url, "http://console.test/").pathname;
        if ((init?.method ?? "GET") === "GET") return json(200, { offers: [] });
        if (path.endsWith("/offer-1/take")) return json(200, { status: "pending", token: "tok-n" });
        if (path.endsWith("/offer-1/release")) {
          switches.tenant();
          return json(200, { status: "pending" });
        }
        if (path.endsWith("/api/sessions")) return json(400, { error: { code: "driver_unsupported", message: "no managed" } });
        throw new Error("unexpected call " + path);
      });
      try {
        await pressLaunch();
      } finally {
        delete (globalThis as { __launchDriver?: string }).__launchDriver;
      }
      expect(posts("/api/sessions")).toHaveLength(1);
      expect(posts("/offer-1/take")).toHaveLength(1);
      expect(posts("/accept")).toHaveLength(0);
    });

    it("sends neither accept nor release to the new tenant when it switched while the create was out", async () => {
      fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
        const path = new URL(url, "http://console.test/").pathname;
        if ((init?.method ?? "GET") === "GET") return json(200, { offers: [] });
        if (path.endsWith("/offer-1/take")) return json(200, { status: "pending", token: "tok-s2" });
        if (path.endsWith("/api/sessions")) {
          switches.tenant();
          return json(201, { name: "s-there" });
        }
        throw new Error("unexpected call " + path);
      });
      await pressLaunch();
      expect(posts("/api/sessions")).toHaveLength(1);
      expect(posts("/accept")).toHaveLength(0);
      expect(posts("/release")).toHaveLength(0);
    });

    it("sends no release to the new tenant when the create failed after the switch", async () => {
      fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
        const path = new URL(url, "http://console.test/").pathname;
        if ((init?.method ?? "GET") === "GET") return json(200, { offers: [] });
        if (path.endsWith("/offer-1/take")) return json(200, { status: "pending", token: "tok-s3" });
        if (path.endsWith("/api/sessions")) {
          switches.account();
          return json(502, { error: { code: "worktree_failed", message: "x" } });
        }
        throw new Error("unexpected call " + path);
      });
      await pressLaunch();
      expect(posts("/release")).toHaveLength(0);
      expect(posts("/accept")).toHaveLength(0);
    });

    it("goes on when the account was unresolved at the start and resolves to the same login", async () => {
      useTenantStore.setState({ whoami: null });
      fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
        const path = new URL(url, "http://console.test/").pathname;
        if ((init?.method ?? "GET") === "GET") return json(200, { offers: [] });
        if (path.endsWith("/offer-1/take")) {
          useTenantStore.setState({ whoami: { email: "first@example.test" } as never });
          return json(200, { status: "pending", token: "tok-late" });
        }
        if (path.endsWith("/api/sessions")) return json(201, { name: "s-late-who" });
        if (path.endsWith("/offer-1/accept")) return json(200, { status: "accepted" });
        throw new Error("unexpected call " + path);
      });
      await pressLaunch();
      expect(seq()).toEqual(["take", "sessions", "accept"]);
    });

    it("stops when the account resolved late and then changed", async () => {
      useTenantStore.setState({ whoami: null });
      fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
        const path = new URL(url, "http://console.test/").pathname;
        if ((init?.method ?? "GET") === "GET") return json(200, { offers: [] });
        if (path.endsWith("/offer-1/take")) {
          useTenantStore.setState({ whoami: { email: "first@example.test" } as never });
          return json(200, { status: "pending", token: "tok-x" });
        }
        if (path.endsWith("/api/sessions")) {
          switches.account();
          return json(201, { name: "s-x" });
        }
        throw new Error("unexpected call " + path);
      });
      await pressLaunch();
      expect(seq()).toEqual(["take", "sessions"]);
    });

    it("stops when only the request side's tenant moved (the storage write threw)", async () => {
      fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
        const path = new URL(url, "http://console.test/").pathname;
        if ((init?.method ?? "GET") === "GET") return json(200, { offers: [] });
        if (path.endsWith("/offer-1/take")) {
          switches.sent();
          return json(200, { status: "pending", token: "tok-w" });
        }
        throw new Error("unexpected call " + path);
      });
      await pressLaunch();
      expect(seq()).toEqual(["take"]);
    });

    it("sends no release or second take when it switched while the first create was out (driver fallback)", async () => {
      (globalThis as { __launchDriver?: string }).__launchDriver = "managed";
      fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
        const path = new URL(url, "http://console.test/").pathname;
        if ((init?.method ?? "GET") === "GET") return json(200, { offers: [] });
        if (path.endsWith("/offer-1/take")) return json(200, { status: "pending", token: "tok-f" });
        if (path.endsWith("/api/sessions")) {
          switches.account();
          return json(400, { error: { code: "driver_unsupported", message: "no managed" } });
        }
        throw new Error("unexpected call " + path);
      });
      try {
        await pressLaunch();
      } finally {
        delete (globalThis as { __launchDriver?: string }).__launchDriver;
      }
      expect(seq()).toEqual(["take", "sessions"]);
    });

    it("sends no second create and reports no refusal when it switched while the renewed take was out", async () => {
      (globalThis as { __launchDriver?: string }).__launchDriver = "managed";
      let takes = 0;
      fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
        const path = new URL(url, "http://console.test/").pathname;
        if ((init?.method ?? "GET") === "GET") return json(200, { offers: [] });
        if (path.endsWith("/offer-1/take")) {
          if (++takes === 1) return json(200, { status: "pending", token: "tok-g1" });
          switches.tenant();
          return json(409, { error: { code: "handoff_already_decided", offerStatus: "withdrawn" } });
        }
        if (path.endsWith("/offer-1/release")) return json(200, { status: "pending" });
        if (path.endsWith("/api/sessions")) return json(400, { error: { code: "driver_unsupported", message: "no managed" } });
        throw new Error("unexpected call " + path);
      });
      try {
        await pressLaunch();
      } finally {
        delete (globalThis as { __launchDriver?: string }).__launchDriver;
      }
      expect(seq()).toEqual(["take", "sessions", "release", "take"]);
      expect(document.body.textContent).not.toContain(t("handoff.take_withdrawn"));
    });

    describe("a create that finished after a switch", () => {
      const finishAfterSwitch = async (returnToScope = true, lateWho = false) => {
        if (lateWho) useTenantStore.setState({ whoami: null });
        fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
          const path = new URL(url, "http://console.test/").pathname;
          if ((init?.method ?? "GET") === "GET") return json(200, { offers: [] });
          if (path.endsWith("/offer-1/take")) {
            // The account resolves while the take is out; the create then waits across a switch.
            if (lateWho) useTenantStore.setState({ whoami: { email: "first@example.test" } as never });
            return json(200, { status: "pending", token: "tok-k" });
          }
          if (path.endsWith("/api/sessions")) {
            switches.tenant();
            return json(201, { name: "s-k" });
          }
          throw new Error("unexpected call " + path);
        });
        await pressLaunch();
        expect(seq()).toEqual(["take", "sessions"]);
        if (returnToScope) back();
        // A created session closes the dialog; the offer is still pending on the CP, so it is opened again.
        await act(async () => {
          useLaunchSeed.getState().set("carry on", "Carry on", "", "", "offer-1");
          useLaunchTarget.getState().open({ name: "private", path: "/home/dev/repos/private", branch: "feature/x" } as never);
        });
        fetchMock.mockClear();
      };

      // An Agent that cannot confirm a create leaves the CP's take unsettled, and its take then
      // answers unknown: only the Console's own accept can finish the offer.
      it.each([
        ["the account was known at the start", false],
        ["the account resolved while the take was out", true],
      ])("sends the accept for it, with its token and session, before any new take in the original scope (%s)", async (_, lateWho) => {
        await finishAfterSwitch(true, lateWho);
        routes({ "/offer-1/accept": { status: 200, body: { status: "accepted" } } });
        await pressLaunch();
        expect(seq()).toEqual(["accept"]);
        expect(posts("/offer-1/accept")[0]).toEqual({ sessionName: "s-k", token: "tok-k" });
        expect(document.body.textContent).toContain(t("handoff.launch_recovered", { name: "s-k" }));
      });

      it("never sends that accept to the tenant the member switched to", async () => {
        await finishAfterSwitch(false);
        // The member really is in the other tenant now: the request side moved with the store.
        setTenant("other");
        routes({ "/offer-1/take": { status: 409, body: { error: { code: "not_found", message: "no such offer" } } } });
        await pressLaunch();
        expect(seq()).toEqual(["take"]);
      });

      // The session exists, and the accept may or may not have landed: no take, which could only
      // call the offer already decided or start the work a second time.
      it.each([
        ["a null body", { status: 200, body: null } as Answer],
        ["no body", { status: 200, raw: "" } as Answer],
      ])("takes nothing and keeps the accept and the take when the accept gets %s", async (_, lost) => {
        await finishAfterSwitch();
        routes({ "/offer-1/accept": lost });
        await pressLaunch();
        expect(seq()).toEqual(["accept"]);
        expect(document.body.textContent).toContain(t("handoff.accept_unconfirmed", { name: "s-k" }));
        expect(document.body.textContent).not.toContain(t("handoff.launch_recovered", { name: "s-k" }));
        // The next press sends the same accept again.
        fetchMock.mockClear();
        routes({ "/offer-1/accept": lost });
        await pressLaunch();
        expect(posts("/offer-1/accept")[0]).toEqual({ sessionName: "s-k", token: "tok-k" });
        // And the take's token is still held for when the accept cannot be sent at all.
        fetchMock.mockClear();
        routes({ "/offer-1/accept": "network-error", "/offer-1/take": { status: 200, body: { status: "accepted", sessionName: "s-k" } } });
        await pressLaunch();
        expect(posts("/offer-1/take")[0]).toEqual({ token: "tok-k" });
        expect(document.body.textContent).toContain(t("handoff.launch_recovered", { name: "s-k" }));
      });

      it("falls back to the token take when the accept cannot be sent", async () => {
        await finishAfterSwitch();
        routes({ "/offer-1/accept": "network-error", "/offer-1/take": { status: 200, body: { status: "accepted", sessionName: "s-k" } } });
        await pressLaunch();
        expect(seq()).toEqual(["accept", "take"]);
        expect(posts("/offer-1/take")[0]).toEqual({ token: "tok-k" });
      });
    });

    it("stops when the account resolved and then changed within the take's round trip", async () => {
      useTenantStore.setState({ whoami: null });
      fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
        const path = new URL(url, "http://console.test/").pathname;
        if ((init?.method ?? "GET") === "GET") return json(200, { offers: [] });
        if (path.endsWith("/offer-1/take")) {
          useTenantStore.setState({ whoami: { email: "first@example.test" } as never });
          switches.account();
          return json(200, { status: "pending", token: "tok-r" });
        }
        throw new Error("unexpected call " + path);
      });
      await pressLaunch();
      expect(seq()).toEqual(["take"]);
    });

    it("stops when the tenant switched away and back within the take's round trip", async () => {
      fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
        const path = new URL(url, "http://console.test/").pathname;
        if ((init?.method ?? "GET") === "GET") return json(200, { offers: [] });
        if (path.endsWith("/offer-1/take")) {
          switches.tenant();
          back();
          return json(200, { status: "pending", token: "tok-ab" });
        }
        throw new Error("unexpected call " + path);
      });
      await pressLaunch();
      expect(seq()).toEqual(["take"]);
    });

    it("does not send a spent token with the next take when the switch came right after the fresh take", async () => {
      routes({ "/offer-1/take": { status: 200, body: { status: "pending", token: "tok-a" } }, "/api/sessions": "network-error" });
      await pressLaunch();
      fetchMock.mockClear();
      fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
        const path = new URL(url, "http://console.test/").pathname;
        if ((init?.method ?? "GET") === "GET") return json(200, { offers: [] });
        if (path.endsWith("/offer-1/take")) {
          switches.tenant();
          return json(200, { status: "pending", token: "tok-b" });
        }
        throw new Error("unexpected call " + path);
      });
      await pressLaunch();
      expect(posts("/offer-1/take")[0]).toEqual({ token: "tok-a" });
      expect(seq()).toEqual(["take"]);
      back();
      fetchMock.mockClear();
      routes({ "/offer-1/take": { status: 200, body: { status: "pending", token: "tok-c" } }, "/api/sessions": { status: 201, body: { name: "s-c" } }, "/offer-1/accept": { status: 200, body: { status: "accepted" } } });
      await pressLaunch();
      expect(posts("/offer-1/take")[0]).toEqual({});
    });

    it("keeps the token of a create left unknown across a switch", async () => {
      routes({ "/offer-1/take": { status: 200, body: { status: "pending", token: "tok-u" } }, "/api/sessions": "network-error" });
      fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
        const path = new URL(url, "http://console.test/").pathname;
        if ((init?.method ?? "GET") === "GET") return json(200, { offers: [] });
        if (path.endsWith("/offer-1/take")) return json(200, { status: "pending", token: "tok-u" });
        if (path.endsWith("/api/sessions")) {
          switches.tenant();
          throw new TypeError("Failed to fetch");
        }
        throw new Error("unexpected call " + path);
      });
      await pressLaunch();
      expect(seq()).toEqual(["take", "sessions"]);
      back();
      fetchMock.mockClear();
      routes({ "/offer-1/take": { status: 200, body: { status: "accepted", sessionName: "s-u" } } });
      await pressLaunch();
      expect(posts("/offer-1/take")[0]).toEqual({ token: "tok-u" });
    });
  });
});

describe("the project of a launch from the member's own proposal", () => {
  const select = () => host.querySelector("select");
  const base = "/home/dev/repos/private";
  // What the server says of the working copy and its shares, whatever the page held before.
  let shares: unknown[] = [];
  let gone = false;
  const open = async (folder: string, seed: [string, string, string?] = ["s-old", "h-1"], path = base) => {
    const lists: Record<string, unknown> = {
      "/api/projects": { projects: [{ id: "prj_1", name: "Shop", instructions: "", repos: [{ folder, state: "ok" }] }] },
      "/api/session-shares": { shares },
      get "/api/repos"() {
        return { repos: gone ? [] : [{ name: "private", path: base, workingCopyId: "wc_new" }] };
      },
    };
    gone = false;
    routes({ "/api/projects/launch": { status: 200, body: { name: "s-new" } }, "/api/sessions": { status: 200, body: { name: "s-new" } } });
    const answer = fetchMock.getMockImplementation()!;
    fetchMock.mockImplementation(async (url: string, init?: RequestInit) =>
      lists[new URL(url, "http://console.test/").pathname] ? new Response(JSON.stringify(lists[new URL(url, "http://console.test/").pathname]), { status: 200 }) : answer(url, init),
    );
    await act(async () => {
      useLaunchSeed.getState().set("carry on", "Carry on", ...seed);
      useLaunchTarget.getState().open({ name: "private", path, branch: "main" } as never);
    });
    for (let i = 0; i < 5; i++) await act(async () => await new Promise((r) => setTimeout(r, 0)));
  };

  const choose = () =>
    act(async () => {
      select()!.value = "prj_1";
      select()!.dispatchEvent(new Event("change", { bubbles: true }));
    });

  it("is none unless the member chooses one", async () => {
    await open("private");
    expect(select()!.value).toBe("");
    await pressLaunch();
    expect(posts("/api/projects/launch")).toEqual([]);
    expect(posts("/api/sessions")[0]).not.toHaveProperty("project_id");
  });

  it("is sent with the proposal once chosen", async () => {
    await open("private");
    await choose();
    await pressLaunch();
    expect(posts("/api/sessions")).toEqual([]);
    expect(posts("/api/projects/launch")[0]).toMatchObject({ project_id: "prj_1", project_repo: "private", origin_session: "s-old", origin_proposal: "h-1", initial_prompt: "carry on" });
  });

  it("is not offered for a handoff from another member, nor without a proposal", async () => {
    await open("private", ["", "", "offer-1"]);
    expect(select()).toBeNull();
    await open("private", ["", ""]);
    expect(select()).toBeNull();
  });

  it("is not offered in another checkout of the same name", async () => {
    await open("private", undefined, "/home/dev/checkout/private");
    expect(select()).toBeNull();
    await open("private", undefined, base + "/sub");
    expect(select()).toBeNull();
  });

  it("is taken back when the repository leaves the list", async () => {
    await open("private");
    await choose();
    gone = true;
    await act(async () => useReposStore.setState({ repos: [] }));
    expect(select()).toBeNull();
    await pressLaunch();
    expect(posts("/api/projects/launch")).toEqual([]);
    expect(posts("/api/sessions")).toHaveLength(1);
  });

  it("warns of the share of a clone the page does not know yet", async () => {
    useReposStore.setState({ repos: [{ name: "private", path: base, workingCopyId: "wc_old" }] as never });
    shares = [{ id: "sh", scope: { type: "repo", key: "wc_new" } }];
    await open("private");
    await choose();
    expect(host.querySelector(".pjx-warn")?.textContent).toBe(t("pjx.shared_warning", { folders: "private" }));
    shares = [];
  });

  it("is not offered in a repository no project lists", async () => {
    await open("other");
    expect(select()).toBeNull();
  });
});
