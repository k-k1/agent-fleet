// A kind whose connection is edited in Settings must not serve a CACHED model list for the
// rest of the Console load.
//
// Damage (reported on a real machine, 2026-09-21): a member saved their own llama.cpp
// connection (docs/log/107) and the launch picker kept offering the DEPLOYMENT engine's
// models — the list the Agent had already stopped answering. The Agent was right the whole
// time (GET /agents/lcpp/models answered the member connection's own list, and an empty one
// once that box went down); the stale copy was this module's per-load cache, which opencode
// was already exempt from for exactly the same reason and lcpp was not.
//
// So the assertion is about the REQUEST, not the rendered list: mounting the picker twice has
// to reach the Agent twice for a volatile kind, and exactly once for a cacheable one.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

type CatalogAnswer = {
  models?: { id: string; label: string; provider?: string }[];
  reason?: string;
  route?: string;
  connection?: string;
  error?: { code: string };
};
const api = vi.fn(async (_path: string): Promise<CatalogAnswer> => ({ models: [{ id: "m1", label: "m1" }] }));
vi.mock("../core/api/client.ts", async (orig) => {
  const real = (await orig()) as Record<string, unknown>;
  return { ...real, api: (path: string) => api(path), isTransientErr: () => false };
});

const {
  modelCatalogReason, modelProviderOf, requiresConcreteModel, resolveQuickLaunchModel, resolveQuickLaunchRouteModel,
  useAutoConcreteModel, useEffortOptions, useModelOptions,
} = await import("./agentModels.ts");

function Probe({ kind }: { kind: string }) {
  const opts = useModelOptions(kind);
  return <span data-testid="n">{opts ? opts.length : -1}</span>;
}

function AutoProbe({ kind, model, onChange }: { kind: string; model: string; onChange: (m: string) => void }) {
  useAutoConcreteModel(kind, model, onChange);
  return null;
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  api.mockClear();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

async function mountOnce(kind: string) {
  await act(async () => {
    root.render(<Probe kind={kind} />);
  });
  await act(async () => {
    root.render(<></>);
  });
}

describe("model catalog caching", () => {
  it("re-asks the Agent on every mount for lcpp — the member connection can change from Settings mid-load", async () => {
    await mountOnce("lcpp");
    const first = api.mock.calls.filter((c) => String(c[0]).includes("agents/lcpp/models")).length;
    expect(first).toBe(1);

    await mountOnce("lcpp");
    const second = api.mock.calls.filter((c) => String(c[0]).includes("agents/lcpp/models")).length;
    expect(second).toBe(2);
  });

  it("still caches a kind whose catalog cannot change from Settings", async () => {
    await mountOnce("codex");
    await mountOnce("codex");
    const calls = api.mock.calls.filter((c) => String(c[0]).includes("agents/codex/models")).length;
    expect(calls).toBe(1);
  });

  it("keeps the current route's model details and empty reason when other routes answer later", async () => {
    const id = "fixture/shared-model";
    let answerOlder!: (value: CatalogAnswer) => void;
    let answerEmpty!: (value: CatalogAnswer) => void;
    api.mockReturnValueOnce(new Promise((resolve) => { answerOlder = resolve; }));
    api.mockReturnValueOnce(new Promise((resolve) => { answerEmpty = resolve; }));
    api.mockResolvedValueOnce({
      route: "chatgpt-subscription",
      connection: "pi-chatgpt@fixture",
      models: [{ id, label: "Current", provider: "openai" }],
    });
    const older = resolveQuickLaunchRouteModel("pi", "gemini-api", "");
    const empty = resolveQuickLaunchRouteModel("pi", "openai-api", "");
    await expect(resolveQuickLaunchRouteModel("pi", "chatgpt-subscription", ""))
      .resolves.toEqual({ model: id, connection: "pi-chatgpt@fixture" });
    expect(api.mock.calls.map(([path]) => new URL(path, "https://example.test/").searchParams.get("route")))
      .toEqual(["gemini-api", "openai-api", "chatgpt-subscription"]);
    answerOlder({ route: "gemini-api", models: [{ id, label: "Other route", provider: "google" }] });
    answerEmpty({ route: "openai-api", models: [], reason: "hidden" });
    await Promise.all([older, empty]);
    expect(modelProviderOf("pi", id, "chatgpt-subscription")).toBe("openai");
    expect(modelProviderOf("pi", id, "gemini-api")).toBe("google");
    expect(modelCatalogReason("pi", "chatgpt-subscription")).toBe("");
    expect(modelCatalogReason("pi", "openai-api")).toBe("hidden");
  });

  it("refuses an unscoped list from an older Agent for a specific route", async () => {
    api.mockResolvedValueOnce({ models: [{ id: "openai/fixture-model", label: "Unscoped" }] });
    await expect(resolveQuickLaunchRouteModel("pi", "chatgpt-subscription", "")).resolves.toEqual({ model: "" });
    expect(modelCatalogReason("pi", "chatgpt-subscription")).toBe("route_scope_unsupported");
  });

  it.each([
    ["missing ChatGPT binding", { route: "chatgpt-subscription", models: [{ id: "openai/fixture-model", label: "Unbound" }] }, "route_scope_unsupported"],
    ["unsupported route response", { error: { code: "model_route_scope_unsupported" } }, "route_scope_unsupported"],
    ["unconfirmed refresh", { error: { code: "model_catalog_reconnect_required" } }, "reconnect_required"],
    ["empty list with a reason", { route: "chatgpt-subscription", models: [], reason: "hidden" }, "hidden"],
  ] satisfies [string, CatalogAnswer, string][])("stops launch with %s", async (_name, answer, reason) => {
    api.mockResolvedValueOnce(answer);
    await expect(resolveQuickLaunchRouteModel("pi", "chatgpt-subscription", "")).resolves.toEqual({ model: "" });
    expect(modelCatalogReason("pi", "chatgpt-subscription")).toBe(reason);
    expect(api).toHaveBeenCalledTimes(1);
  });

  // lcpp offers no "let the CLI decide" entry (docs/log/109): the mocked catalog above never
  // includes one, so a returned list of length 1 for lcpp means exactly the real model and
  // nothing else — the assertion a caller relying on defaultOnly's old unconditional Default
  // entry would have missed.
  it("offers no Default entry for lcpp", async () => {
    function Probe2() {
      const opts = useModelOptions("lcpp");
      return <span data-testid="ids">{(opts || []).map(([id]) => id).join(",")}</span>;
    }
    await act(async () => {
      root.render(<Probe2 />);
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(host.querySelector('[data-testid="ids"]')?.textContent).toBe("m1");
  });

  it("still offers a Default entry for a kind with a real CLI-picked default (negative control)", async () => {
    function Probe2() {
      const opts = useModelOptions("codex");
      return <span data-testid="ids">{(opts || []).map(([id]) => id).join(",")}</span>;
    }
    await act(async () => {
      root.render(<Probe2 />);
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(host.querySelector('[data-testid="ids"]')?.textContent).toBe(",m1");
  });
});

describe("requiresConcreteModel", () => {
  it("is true for lcpp and false for every other launchable kind", () => {
    expect(requiresConcreteModel("lcpp")).toBe(true);
    for (const kind of ["claude", "codex", "opencode", "copilot", "cursor", "kiro", "agy", "muse", "shell"]) {
      expect(requiresConcreteModel(kind)).toBe(false);
    }
  });
});

describe("useAutoConcreteModel", () => {
  it("auto-picks the catalog's sole entry for lcpp once it settles", async () => {
    const onChange = vi.fn();
    await act(async () => {
      root.render(<AutoProbe kind="lcpp" model="" onChange={onChange} />);
    });
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(onChange).toHaveBeenCalledWith("m1");
  });

  it("never overrides an already-picked model", async () => {
    const onChange = vi.fn();
    await act(async () => {
      root.render(<AutoProbe kind="lcpp" model="already-picked" onChange={onChange} />);
    });
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(onChange).not.toHaveBeenCalled();
  });

  it("is a no-op for a kind with a real CLI-picked default (negative control)", async () => {
    const onChange = vi.fn();
    await act(async () => {
      root.render(<AutoProbe kind="codex" model="" onChange={onChange} />);
    });
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(onChange).not.toHaveBeenCalled();
  });
});

describe("resolveQuickLaunchModel", () => {
  it("awaits the live catalog and returns its first entry when lcpp resolved to nothing", async () => {
    await expect(resolveQuickLaunchModel("lcpp", "")).resolves.toBe("m1");
  });

  it("returns an already-resolved model unchanged, without a fetch", async () => {
    api.mockClear();
    await expect(resolveQuickLaunchModel("lcpp", "already-picked")).resolves.toBe("already-picked");
    expect(api).not.toHaveBeenCalled();
  });

  it("validates a routed Pi model against the live options", async () => {
    const id = "google/gemini-4-hydrogen";
    api.mockResolvedValueOnce({ models: [{ id, label: id }] });
    const acceptsGoogle = (model: string) => model.startsWith("google/");
    await expect(resolveQuickLaunchModel("pi", "", acceptsGoogle)).resolves.toBe(id);
    await expect(resolveQuickLaunchModel("pi", "google/retired", acceptsGoogle)).resolves.toBe("");
    await expect(resolveQuickLaunchModel("pi", id, () => false)).resolves.toBe("");
  });

  it("is a no-op for a kind with a real CLI-picked default (negative control)", async () => {
    api.mockClear();
    await expect(resolveQuickLaunchModel("codex", "")).resolves.toBe("");
    expect(api).not.toHaveBeenCalled();
  });
});

describe("useEffortOptions for claude", () => {
  function efforts(model: string) {
    function EffortProbe() {
      const opts = useEffortOptions("claude", model);
      return <span data-testid="efforts">{opts.map(([v]) => v).join(",")}</span>;
    }
    act(() => {
      root.render(<EffortProbe />);
    });
    return host.querySelector('[data-testid="efforts"]')?.textContent;
  }

  // create_session refuses an effort for these (claude.EffortsFor), so the launch dialog must
  // not offer one either.
  it("offers only Default for Haiku 4.x and older ids", () => {
    expect(efforts("claude-haiku-4-5")).toBe("");
    expect(efforts("claude-haiku-4-5-20251001")).toBe("");
    expect(efforts("claude-3-5-haiku")).toBe("");
  });

  it("offers the effort levels for Haiku 5.x and the haiku alias", () => {
    expect(efforts("haiku")).toBe(",low,medium,high,xhigh,max");
    expect(efforts("claude-haiku-5-5")).toBe(",low,medium,high,xhigh,max");
  });

  it("offers the effort levels for other models (negative control)", () => {
    expect(efforts("claude-opus-5-5")).toBe(",low,medium,high,xhigh,max");
  });
});
