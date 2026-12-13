// A model route's menu can arrive after the launch dialog's first fetch (the Agent is still listing
// it, or waits to retry a failed listing). The open picker, narrowed to the route, must ask again
// until the ids are there, without dropping what it already holds, and must stop asking.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const BEDROCK = "amazon-bedrock/anthropic.claude-sonnet-4-6";
const rows = (...ids: string[]) => ({ models: ids.map((id) => ({ id, label: id })) });

let answer: () => unknown = () => rows("opencode/free");
const api = vi.fn(async (_path: string) => answer());
vi.mock("../core/api/client.ts", async (orig) => {
  const real = (await orig()) as Record<string, unknown>;
  return { ...real, api: (path: string) => api(path) };
});

const { ModelPicker } = await import("./ModelPicker.tsx");
const { routeModelFilter } = await import("../features/repos/bedrockProfiles.ts");
const { ROUTE_MODELS_RETRY_MS } = await import("../lib/agentModels.ts");
const { t } = await import("../lib/i18n/index.ts");

const onBedrock = routeModelFilter("opencode", "bedrock");
const noRoute = routeModelFilter("opencode", "");

let root: Root | null = null;
let host: HTMLDivElement;

const rowLabels = () => [...host.querySelectorAll('[role="option"]')].map((n) => n.textContent || "");
const hints = () => [...host.querySelectorAll(".ui-field-hint")].map((n) => n.textContent?.trim() || "");
const advance = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
const total = ROUTE_MODELS_RETRY_MS.reduce((a, b) => a + b, 0);

async function mount(filter: typeof onBedrock) {
  await act(async () => {
    root!.render(<ModelPicker kind="opencode" model="" filter={filter} onChange={() => {}} />);
  });
  await advance(0);
}
async function openList() {
  await act(async () => {
    host.querySelector<HTMLInputElement>('input[role="combobox"]')!.focus();
  });
}

beforeEach(() => {
  vi.useFakeTimers();
  api.mockClear();
  answer = () => rows("opencode/free");
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root?.unmount());
  host.remove();
  root = null;
  vi.useRealTimers();
});

describe("a route menu that arrives after the picker's first fetch", () => {
  it("reaches the open picker", async () => {
    await mount(onBedrock);
    expect(hints()).toContain(t("ui.model_loading"));
    expect(hints()).not.toContain(t("ui.model_default_only"));
    await advance(ROUTE_MODELS_RETRY_MS[1]);

    answer = () => rows("opencode/free", BEDROCK);
    await advance(ROUTE_MODELS_RETRY_MS[2]);
    await openList();
    expect(rowLabels()).toEqual([BEDROCK]);
    expect(hints()).not.toContain(t("ui.model_loading"));
    // One id under the route filter is a model, not "only the default".
    expect(hints()).not.toContain(t("ui.model_default_only"));

    const calls = api.mock.calls.length;
    await advance(total);
    expect(api.mock.calls.length).toBe(calls);
  });

  it("is asked for when the route is chosen in an open dialog", async () => {
    await mount(noRoute);
    const before = api.mock.calls.length;
    await advance(total);
    expect(api.mock.calls.length).toBe(before);

    answer = () => rows("opencode/free", BEDROCK);
    await mount(onBedrock);
    await openList();
    expect(rowLabels()).toEqual([BEDROCK]);
  });

  it("stops asking after the schedule and explains the empty route", async () => {
    await mount(onBedrock);
    expect(hints()).not.toContain(t("ui.model_none_selected_route"));
    await advance(total);
    // The first fetch, then one per step of the schedule.
    expect(api.mock.calls.length).toBe(1 + ROUTE_MODELS_RETRY_MS.length);
    await advance(total);
    expect(api.mock.calls.length).toBe(1 + ROUTE_MODELS_RETRY_MS.length);
    expect(hints()).not.toContain(t("ui.model_loading"));
    expect(hints()).toEqual([t("ui.model_none_selected_route")]);
    await openList();
    expect(rowLabels()).toEqual([]);
  });

  it("explains the selected route when the Agent reports that all models are hidden", async () => {
    answer = () => ({ models: [], reason: "hidden" });
    await mount(onBedrock);
    await advance(total);
    expect(hints()).toEqual([t("ui.model_none_selected_route")]);
  });

  it("offers the default when no route is chosen and the catalog is empty", async () => {
    answer = () => rows();
    await mount(noRoute);
    expect(hints()).toEqual([t("ui.model_default_only")]);
    await openList();
    expect(rowLabels()).toEqual([t("ui.default")]);
  });

  it("keeps the list it holds when a refetch does not bring the route's ids", async () => {
    await mount(noRoute);
    answer = () => rows();
    await mount(onBedrock);
    await advance(total);
    await mount(noRoute);
    await openList();
    expect(rowLabels()).toContain("opencode/free");
  });
});
