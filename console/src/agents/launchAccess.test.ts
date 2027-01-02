import { describe, expect, it } from "vitest";
import {
  assistantChatOffered,
  chatOffered,
  defaultRouteUsable,
  emptyRouteOk,
  exhaustedRoutes,
  kindLaunchable,
  mergeVisibleOrder,
  quickLaunchRoute,
  routelessAllowed,
  routelessCreateOk,
  routelessOk,
  runCreateOk,
  unaffordableMin,
  usedUpKinds,
  usedUpRunKinds,
  type LiveKindAccess,
} from "./launchAccess.ts";

// ADR 0138 D10a / D11b over the live, policy-filtered kind catalogue: what a launch menu offers,
// and when a launch may leave its route unchosen.

const live = (...ks: LiveKindAccess[]) => new Map(ks.map((k) => [k.kind, k]));
const claude = (routes: string[], usableRoutes?: string[]): LiveKindAccess => ({ kind: "claude", routes, ...(usableRoutes ? { usableRoutes } : {}) });

describe("kindLaunchable", () => {
  it("offers nothing that runs a model without a confirmed catalogue", () => {
    expect(kindLaunchable("claude", { conns: { claude: { connected: true } } }, null)).toBe(false);
    // A shell runs no model, so an unknown policy does not take it away.
    expect(kindLaunchable("shell", { conns: {} }, null)).toBe(true);
  });

  it("offers no kind the catalogue leaves out (forbidden, or switched off by the member)", () => {
    const conns = { claude: { connected: true }, codex: { connected: true } };
    expect(kindLaunchable("codex", { conns }, live(claude(["anthropic-subscription"])))).toBe(false);
  });

  it("offers claude on an Anthropic key alone (no subscription login)", () => {
    const l = live(claude(["anthropic-api", "anthropic-subscription"], ["anthropic-api"]));
    expect(kindLaunchable("claude", { conns: { claude: { connected: false } } }, l)).toBe(true);
  });

  it("does not offer claude with no usable route, even when its login is connected", () => {
    const l = live(claude(["anthropic-api"], []));
    expect(kindLaunchable("claude", { conns: { claude: { connected: true } } }, l)).toBe(false);
  });

  it("keeps another kind's own connection check", () => {
    const codex: LiveKindAccess = { kind: "codex", fixedRoutes: ["openai-api"], usableRoutes: ["openai-api"] };
    expect(kindLaunchable("codex", { conns: { codex: { connected: false } } }, live(codex))).toBe(false);
    expect(kindLaunchable("codex", { conns: { codex: { connected: true } } }, live(codex))).toBe(true);
    // A login the policy forbids leaves the kind listed (another of its routes is allowed) but
    // with nothing usable: not offered.
    expect(kindLaunchable("codex", { conns: { codex: { connected: true } } }, live({ ...codex, usableRoutes: [] }))).toBe(false);
  });

  it("offers opencode on a marked Bedrock profile alone, unless its binary is unsupported", () => {
    const oc: LiveKindAccess = { kind: "opencode", routes: ["bedrock"], fixedRoutes: ["opencode-zen"], usableRoutes: ["bedrock"] };
    expect(kindLaunchable("opencode", { conns: { opencode: { connected: false } } }, live(oc))).toBe(true);
    expect(kindLaunchable("opencode", { conns: { opencode: { connected: false, supported: false } } }, live(oc))).toBe(false);
    // Nothing usable at all: not offered, as before.
    expect(kindLaunchable("opencode", { conns: { opencode: { connected: false } } }, live({ ...oc, usableRoutes: [] }))).toBe(false);
    // Another kind with no selectable route keeps its own connection check.
    const codex: LiveKindAccess = { kind: "codex", fixedRoutes: ["openai-api"], usableRoutes: ["openai-api"] };
    expect(kindLaunchable("codex", { conns: { codex: { connected: false } } }, live(codex))).toBe(false);
  });

  it("does not offer a route-only kind to a caller that cannot carry a route (a session move)", () => {
    const oc: LiveKindAccess = { kind: "opencode", routes: ["bedrock"], fixedRoutes: ["opencode-zen"], usableRoutes: ["bedrock"] };
    const conns = { opencode: { connected: false } };
    expect(kindLaunchable("opencode", { conns }, live(oc), { routeless: true })).toBe(false);
    expect(kindLaunchable("opencode", { conns: { opencode: { connected: true } } }, live({ ...oc, usableRoutes: ["bedrock", "opencode-zen"] }), { routeless: true })).toBe(true);
  });

  it("does not offer a kind to a routeless caller when only a selectable route is usable, connected or not", () => {
    // opencode's Free choice leaves it connected, but the policy leaves bedrock as the only usable route.
    const oc: LiveKindAccess = { kind: "opencode", routes: ["bedrock"], fixedRoutes: ["opencode-zen"], usableRoutes: ["bedrock"] };
    expect(kindLaunchable("opencode", { conns: { opencode: { connected: true } } }, live(oc), { routeless: true })).toBe(false);
    expect(kindLaunchable("opencode", { conns: { opencode: { connected: true } } }, live(oc))).toBe(true);
    // claude whose only usable route is Bedrock has no login to launch with.
    const cl = claude(["anthropic-subscription", "bedrock"], ["bedrock"]);
    expect(kindLaunchable("claude", { conns: { claude: { connected: true } } }, live(cl), { routeless: true })).toBe(false);
    // The catalogue alone (connections not read yet) says the same.
    expect(routelessOk("opencode", live(oc))).toBe(false);
    expect(routelessOk("claude", live(cl))).toBe(false);
    expect(routelessOk("claude", live(claude(["anthropic-subscription"], ["anthropic-subscription"])))).toBe(true);
    expect(routelessOk("opencode", null)).toBe(false);
  });

  it("falls back to the connection check while the kind cannot tell its usable routes", () => {
    expect(kindLaunchable("claude", { conns: { claude: { connected: true } } }, live(claude(["anthropic-subscription"])))).toBe(true);
    expect(kindLaunchable("claude", { conns: { claude: { connected: false } } }, live(claude(["anthropic-subscription"])))).toBe(false);
  });
});

describe("emptyRouteOk", () => {
  it("lets claude launch with no route only on an allowed, signed-in subscription", () => {
    expect(emptyRouteOk("claude", claude(["anthropic-api", "anthropic-subscription"], ["anthropic-subscription"]))).toBe(true);
    expect(emptyRouteOk("claude", claude(["anthropic-api", "anthropic-subscription"], ["anthropic-api"]))).toBe(false);
    expect(emptyRouteOk("claude", claude(["anthropic-api"], ["anthropic-api"]))).toBe(false);
  });

  it("leaves every other kind to its own resolution", () => {
    expect(emptyRouteOk("opencode", { kind: "opencode", routes: ["bedrock"], usableRoutes: [] })).toBe(true);
    // opencode with another credential held may still launch with no route.
    expect(emptyRouteOk("opencode", { kind: "opencode", routes: ["bedrock"], fixedRoutes: ["opencode-zen"], usableRoutes: ["bedrock", "opencode-zen"] })).toBe(true);
  });

  it("does not let opencode launch with no route when only a selectable route is usable", () => {
    const oc: LiveKindAccess = { kind: "opencode", routes: ["bedrock"], fixedRoutes: ["opencode-zen"], usableRoutes: ["bedrock"] };
    expect(emptyRouteOk("opencode", oc)).toBe(false);
    expect(quickLaunchRoute("opencode", live(oc), undefined)).toBe("dialog");
  });
});

describe("defaultRouteUsable", () => {
  it("needs the route allowed, its credential held, and its connection listed when known", () => {
    const k = claude(["anthropic-api", "bedrock"], ["bedrock"]);
    expect(defaultRouteUsable(k, { route: "anthropic-api" })).toBe(false);
    expect(defaultRouteUsable(k, { route: "anthropic-subscription" })).toBe(false);
    const bed = { route: "bedrock", connection: "p@eu-west-1" };
    expect(defaultRouteUsable(k, bed, { profileIds: null, lcppBinding: null })).toBe(true);
    expect(defaultRouteUsable(k, bed, { profileIds: ["q"], lcppBinding: null })).toBe(false);
    // The saved region is the Agent's to take: only the profile id is judged.
    expect(defaultRouteUsable(k, { route: "bedrock", connection: "p@us-east-1" }, { profileIds: ["p"], lcppBinding: null })).toBe(true);
  });
});

describe("quickLaunchRoute", () => {
  it("opens the dialog for a provided route, which needs a model of its own", () => {
    const k = claude(["bedrock-deployment"], ["bedrock-deployment"]);
    expect(quickLaunchRoute("claude", live(k), { route: "bedrock-deployment" })).toBe("dialog");
  });

  const l = live(claude(["anthropic-api", "anthropic-subscription", "bedrock"], ["anthropic-api", "bedrock"]), {
    kind: "codex",
    fixedRoutes: ["chatgpt-subscription", "openai-api"],
    usableRoutes: ["openai-api"],
  });

  it("sends a usable selectable default", () => {
    expect(quickLaunchRoute("claude", l, { route: "anthropic-api" })).toEqual({ route: { route: "anthropic-api" } });
  });

  it("opens the dialog for a default that cannot be used, never another route", () => {
    expect(quickLaunchRoute("claude", l, { route: "anthropic-subscription" })).toBe("dialog");
    expect(quickLaunchRoute("codex", l, { route: "chatgpt-subscription" })).toBe("dialog");
  });

  it("sends nothing for a usable fixed default: the Agent holds the launch to it", () => {
    expect(quickLaunchRoute("codex", l, { route: "openai-api" })).toEqual({});
  });

  it("opens the dialog for claude on Bedrock, which needs a Bedrock model id", () => {
    expect(quickLaunchRoute("claude", l, { route: "bedrock", connection: "p@" })).toBe("dialog");
  });

  it("opens the dialog when claude has no default and no subscription to run on", () => {
    expect(quickLaunchRoute("claude", l, undefined)).toBe("dialog");
    const signedIn = live(claude(["anthropic-subscription"], ["anthropic-subscription"]));
    expect(quickLaunchRoute("claude", signedIn, undefined)).toEqual({});
  });

  it("opens the dialog with no catalogue", () => {
    expect(quickLaunchRoute("claude", null, undefined)).toBe("dialog");
  });
});

describe("assistant backends", () => {
  it("offers a backend only when the catalogue says its chat is offered", () => {
    const l = live({ kind: "claude", chat: true }, { kind: "codex", chat: false }, { kind: "cursor" });
    expect(chatOffered("claude", l)).toBe(true);
    expect(chatOffered("codex", l)).toBe(false);
    expect(chatOffered("cursor", l)).toBe(false);
    expect(chatOffered("claude", null)).toBe(false);
  });

  it("reorders the visible backends and leaves hidden ones where they were", () => {
    expect(mergeVisibleOrder(["claude", "codex", "cursor", "copilot"], ["copilot", "claude"])).toEqual([
      "copilot",
      "codex",
      "cursor",
      "claude",
    ]);
  });
});

// The move dialog names no budget for a harness it leaves out: the Console's move carries no route,
// so a harness whose only route is a provided one is no target with budget left either.
describe("a session move and a provided route", () => {
  it("offers a provided-only harness neither with budget left nor with it used up", () => {
    const conns = { claude: { connected: false } };
    const left = claude(["bedrock-deployment"], ["bedrock-deployment"]);
    const usedUp = claude([], []);
    expect(kindLaunchable("claude", { conns }, live(left), { routeless: true })).toBe(false);
    expect(kindLaunchable("claude", { conns }, live(usedUp), { routeless: true })).toBe(false);
    // The same member can launch it where the route can be named.
    expect(kindLaunchable("claude", { conns }, live(left))).toBe(true);
  });
});

// The row the Agent lists only to say when a used-up route resets carries no route at all.
describe("a kind listed only for a used-up route", () => {
  const spent = { route: "bedrock-deployment", models: [], remainingMicro: 0, reset: "2027-01-01T00:00:00Z", exhausted: true };
  const row: LiveKindAccess = { kind: "claude", usableRoutes: [], providedRoutes: [spent] };
  const conns = { claude: { connected: true } };

  it("launches nowhere", () => {
    expect(kindLaunchable("claude", { conns }, live(row))).toBe(false);
    expect(routelessOk("claude", live(row))).toBe(false);
    expect(emptyRouteOk("claude", row)).toBe(false);
    expect(quickLaunchRoute("claude", live(row), undefined)).toBe("dialog");
  });

  it("says why", () => {
    expect(usedUpKinds(live(row))).toEqual([{ kind: "claude", route: spent }]);
  });
});

describe("routelessAllowed", () => {
  const open = (routes: string[], fixedRoutes?: string[], usableRoutes?: string[]): LiveKindAccess => ({
    kind: "opencode",
    routes,
    ...(fixedRoutes ? { fixedRoutes } : {}),
    ...(usableRoutes ? { usableRoutes } : {}),
  });

  it("is false where the policy leaves only routes to be chosen, and for a kind not listed", () => {
    expect(routelessAllowed("claude", live(claude(["bedrock-deployment"], [])), false)).toBe(false);
    expect(routelessAllowed("claude", live(), false)).toBe(false);
    expect(routelessAllowed("opencode", live(open(["bedrock"])), false)).toBe(false);
    // A probe that missed its budget leaves usableRoutes out; the answer is certain anyway.
    expect(routelessAllowed("opencode", live(open(["bedrock"])), true)).toBe(false);
  });

  it("asks claude to name its route under a restriction: its login does not prove one", () => {
    const sub = live(claude(["anthropic-subscription"], ["anthropic-subscription"]));
    expect(routelessAllowed("claude", sub, false)).toBe(true);
    expect(routelessAllowed("claude", sub, true)).toBe(false);
  });

  it("is true where a login, or an approved endpoint's provider, could still run it", () => {
    // Only Bedrock is reported usable, yet a model on the member's own endpoint runs with no route.
    expect(routelessAllowed("opencode", live(open(["bedrock"], ["custom-api"], ["bedrock"])), true)).toBe(true);
    expect(routelessAllowed("codex", live({ kind: "codex", fixedRoutes: ["chatgpt-subscription"] }), true)).toBe(true);
    expect(routelessAllowed("codex", live({ kind: "codex" }), true)).toBe(true);
  });
});

describe("routelessCreateOk", () => {
  const only = live(claude(["bedrock-deployment"], ["bedrock-deployment"]));
  const deployment = { route: "bedrock-deployment" };

  it("lets a saved default decide under a restriction", () => {
    expect(routelessCreateOk("claude", only, deployment, true)).toBe(true);
    expect(routelessCreateOk("claude", only, undefined, true)).toBe(false);
    // The Agent fills an unusable default in and refuses, even where "no route" alone would run.
    const codex = live({ kind: "codex", fixedRoutes: ["chatgpt-subscription"] });
    expect(routelessCreateOk("codex", codex, { route: "openai-api" }, true)).toBe(false);
    expect(routelessCreateOk("codex", codex, undefined, true)).toBe(true);
  });

  // Also an Agent too old to say it restricts, and an API key the CLI reads from the environment,
  // which the catalogue cannot tell from a stored one.
  it("takes nothing away without a restriction", () => {
    expect(routelessCreateOk("claude", only, undefined, false)).toBe(true);
    expect(routelessCreateOk("claude", live(claude(["anthropic-api"], ["anthropic-api"])), undefined, false)).toBe(true);
  });

  it("offers nothing without a catalogue row", () => {
    expect(routelessCreateOk("claude", null, undefined, false)).toBe(false);
    expect(routelessCreateOk("codex", only, undefined, false)).toBe(false);
  });
});

describe("runCreateOk", () => {
  const spent = { route: "bedrock-deployment", models: [], remainingMicro: 0, reset: "2027-01-01T00:00:00Z", exhausted: true };
  const row = live({ kind: "claude", routes: ["anthropic-api"], providedRoutes: [spent] });

  it("judges a carried route by the policy, a used-up one included", () => {
    expect(runCreateOk("claude", row, "anthropic-api", undefined, true)).toBe(true);
    expect(runCreateOk("claude", row, "bedrock-deployment", undefined, true)).toBe(true);
    expect(runCreateOk("claude", row, "bedrock", undefined, true)).toBe(false);
    expect(runCreateOk("claude", row, "bedrock", undefined, false)).toBe(true);
    expect(runCreateOk("codex", row, "openai-api", undefined, false)).toBe(false);
  });

  it("does not take a fixed route of the same name for one that can be asked for", () => {
    const opencode = live({ kind: "opencode", routes: ["bedrock"], fixedRoutes: ["anthropic-api"] });
    expect(runCreateOk("opencode", opencode, "anthropic-api", undefined, true)).toBe(false);
  });
});

describe("usedUpRunKinds", () => {
  const spent = { route: "bedrock-deployment", models: [], remainingMicro: 0, reset: "2027-01-01T00:00:00Z", exhausted: true };
  const row = live({ kind: "claude", usableRoutes: [], providedRoutes: [spent] });
  const named = [{ kind: "claude", route: spent }];

  const none = () => undefined;
  const provided = () => "bedrock-deployment";

  it("names a kind whose run would be on the used-up route", () => {
    expect(usedUpRunKinds(row, true, provided, none)).toEqual(named);
    expect(usedUpRunKinds(row, true, none, provided)).toEqual(named);
    expect(usedUpRunKinds(row, false, provided, none)).toEqual(named);
  });

  it("names nothing the reset would not bring back under a restriction", () => {
    expect(usedUpRunKinds(row, true, none, none)).toEqual([]);
    expect(usedUpRunKinds(row, true, () => "anthropic-api", provided)).toEqual([]);
  });

  it("does not count a saved default without a restriction, where no create is filled in from it", () => {
    expect(usedUpRunKinds(row, false, none, provided)).toEqual([]);
    expect(usedUpRunKinds(row, false, none, none)).toEqual([]);
  });
});

describe("a provided route's budget", () => {
  const p = { route: "bedrock-deployment", models: ["a", "b"], remainingMicro: 5_930_000, reset: "2027-01-01T00:00:00Z" };

  it("judges only the models whose smallest reservation it was told", () => {
    const told = { ...p, reservations: [{ model: "a", minMicro: 5_930_000 }, { model: "b", minMicro: 6_600_000 }] };
    expect(unaffordableMin(told, "a")).toBeUndefined();
    expect(unaffordableMin(told, "b")).toBe(6_600_000);
    expect(unaffordableMin(told, "unpriced")).toBeUndefined();
    expect(unaffordableMin(p, "b")).toBeUndefined();
  });

  it("keeps a used-up route out of everything that launches", () => {
    const k: LiveKindAccess = {
      kind: "claude",
      routes: ["anthropic-subscription"],
      usableRoutes: ["anthropic-subscription"],
      providedRoutes: [{ ...p, models: [], remainingMicro: 0, exhausted: true }],
    };
    const saved = { route: "bedrock-deployment" };
    expect(exhaustedRoutes(k).map((x) => x.route)).toEqual(["bedrock-deployment"]);
    expect(defaultRouteUsable(k, saved)).toBe(false);
    expect(quickLaunchRoute("claude", live(k), saved)).toBe("dialog");
    expect(exhaustedRoutes({ ...k, providedRoutes: [p] })).toEqual([]);
  });
});

describe("usedUpKinds", () => {
  const spent = { route: "bedrock-deployment", models: [], remainingMicro: 0, reset: "2027-01-01T00:00:00Z", exhausted: true };
  const only: LiveKindAccess = { kind: "claude", routes: [], usableRoutes: [], providedRoutes: [spent] };

  it("names a kind with nothing usable and a used-up provided route", () => {
    expect(usedUpKinds(live(only))).toEqual([{ kind: "claude", route: spent }]);
  });

  it("leaves out a kind that can still be launched, or that says nothing about usable routes", () => {
    expect(usedUpKinds(live({ ...only, routes: ["anthropic-subscription"], usableRoutes: ["anthropic-subscription"] }))).toEqual([]);
    expect(usedUpKinds(live({ kind: "claude", providedRoutes: [spent] }))).toEqual([]);
  });

  it("leaves out a kind that is unusable for another reason, and an unconfirmed catalogue", () => {
    expect(usedUpKinds(live(claude(["anthropic-subscription"], [])))).toEqual([]);
    expect(usedUpKinds(null)).toEqual([]);
  });
});

describe("assistant chats", () => {
  it("offer less than the AI assist when the Agent says so, and all of it when it says nothing", () => {
    const live = new Map([
      ["cursor", { chat: true, assistantChat: false }],
      ["codex", { chat: true }],
      ["muse", { chat: false }],
    ]) as unknown as Parameters<typeof assistantChatOffered>[1];
    expect(["cursor", "codex", "muse"].filter((k) => chatOffered(k, live))).toEqual(["cursor", "codex"]);
    expect(["cursor", "codex", "muse"].filter((k) => assistantChatOffered(k, live))).toEqual(["codex"]);
  });
});
