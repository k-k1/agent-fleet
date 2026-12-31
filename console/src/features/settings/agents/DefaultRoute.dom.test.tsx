// The default route of an agent (ADR 0138 D11b). It reads the live catalogue, so it offers only what
// the policy allows, and is saved with the connection the Agent holds a launch to.
import { describe, it, expect, afterEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: vi.fn(() => Promise.resolve({})),
  apiJSON: vi.fn(() => Promise.resolve({})),
}));

const { DefaultRoute } = await import("./DefaultRoute.tsx");
const { getSettings, setSettings, settingsDefaults } = await import("../../../lib/settings.ts");
const { t } = await import("../../../lib/i18n/index.ts");

let root: Root | null = null;
let host: HTMLDivElement | null = null;

async function mount(node: React.ReactNode) {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => root!.render(node));
}
const select = () => host!.querySelector<HTMLSelectElement>("select.ds-select");
const options = () => Array.from(select()?.options ?? []).map((o) => o.textContent);
const choose = async (label: string) => {
  const sel = select()!;
  const opt = Array.from(sel.options).find((o) => o.textContent === label)!;
  await act(async () => {
    sel.value = opt.value;
    sel.dispatchEvent(new Event("change", { bubbles: true }));
  });
};
const route = (r: string) => t(("cred.route." + r) as never);

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  setSettings(settingsDefaults());
});

describe("DefaultRoute", () => {
  it("offers only the routes the catalogue allows, and saves the pick", async () => {
    await mount(
      <DefaultRoute kind="claude" live={{ kind: "claude", routes: ["anthropic-api"] }} profiles={[]} />,
    );
    expect(options()).toEqual([t("agents.default_route_none"), route("anthropic-api")]);
    expect(options()).not.toContain(route("anthropic-subscription"));
    await choose(route("anthropic-api"));
    expect(getSettings().agentLaunchDefaults.claude.route).toEqual({ route: "anthropic-api" });
    // The row keeps what it does not set.
    expect(getSettings().agentLaunchDefaults.claude.model).toBe(settingsDefaults().agentLaunchDefaults.claude.model);
    await choose(t("agents.default_route_none"));
    expect(getSettings().agentLaunchDefaults.claude.route).toBeUndefined();
  });

  it("saves a Bedrock default with the marked profile it runs on", async () => {
    await mount(
      <DefaultRoute
        kind="claude"
        live={{ kind: "claude", routes: ["bedrock"] }}
        profiles={[{ id: "work", label: "Work", region: "us-east-1" }]}
      />,
    );
    await choose(`${route("bedrock")} — Work`);
    expect(getSettings().agentLaunchDefaults.claude.route).toEqual({ route: "bedrock", connection: "work@us-east-1" });
  });

  it("saves a llama.cpp default with the endpoint's binding, and offers none without an endpoint", async () => {
    await mount(
      <DefaultRoute kind="lcpp" live={{ kind: "lcpp", fixedRoutes: ["member-llamacpp"] }} profiles={null} />,
    );
    expect(select()).toBeNull();
    act(() => root?.unmount());
    host?.remove();
    await mount(
      <DefaultRoute
        kind="lcpp"
        live={{ kind: "lcpp", fixedRoutes: ["member-llamacpp"] }}
        profiles={null}
        lcppBinding="member-llamacpp@mac123"
      />,
    );
    await choose(route("member-llamacpp"));
    expect(getSettings().agentLaunchDefaults.lcpp.route).toEqual({ route: "member-llamacpp", connection: "member-llamacpp@mac123" });
  });

  it("does not name a saved default the policy now hides, and says it cannot be used", async () => {
    const saved = { route: "anthropic-subscription", connection: "retired-connection" };
    const defaults = settingsDefaults().agentLaunchDefaults;
    setSettings({
      agentLaunchDefaults: { ...defaults, claude: { ...defaults.claude, route: saved } },
    });
    await mount(
      <DefaultRoute kind="claude" live={{ kind: "claude", routes: ["anthropic-api"] }} profiles={[]} />,
    );
    expect(select()!.selectedOptions[0].textContent).toBe(t("agents.default_route_saved"));
    expect(host!.textContent).toContain(t("agents.default_route_unusable"));
    expect(host!.textContent).not.toContain(route(saved.route));
    expect(select()!.outerHTML).not.toContain(saved.route);
    expect(select()!.outerHTML).not.toContain(saved.connection);
    expect(getSettings().agentLaunchDefaults.claude.route).toEqual(saved);
    await choose(t("agents.default_route_none"));
    expect(getSettings().agentLaunchDefaults.claude.route).toBeUndefined();
  });

  it("shows a saved Pi registration separately and lets the member clear it", async () => {
    const saved = { route: "chatgpt-subscription", connection: "pi-chatgpt@fixture" };
    const defaults = settingsDefaults().agentLaunchDefaults;
    setSettings({ agentLaunchDefaults: { ...defaults, pi: { ...defaults.pi, route: saved } } });
    await mount(
      <DefaultRoute kind="pi" live={{ kind: "pi", routes: [saved.route], usableRoutes: [saved.route] }}
        profiles={[]} />,
    );
    const label = route(saved.route);
    expect(options()).toEqual([
      t("agents.default_route_none"),
      t("agents.default_route_saved_connection", { route: label }),
      label,
    ]);
    expect(select()!.selectedOptions[0].textContent).toBe(t("agents.default_route_saved_connection", { route: label }));
    expect(host!.textContent).toContain(t("agents.default_route_check_connection"));
    expect(select()!.outerHTML).not.toContain(saved.connection);
    expect(getSettings().agentLaunchDefaults.pi.route).toEqual(saved);
    await choose(t("agents.default_route_none"));
    expect(getSettings().agentLaunchDefaults.pi.route).toBeUndefined();
  });

  it("does not call a saved Bedrock default unusable while the profiles are still loading", async () => {
    setSettings({
      agentLaunchDefaults: {
        ...settingsDefaults().agentLaunchDefaults,
        claude: { ...settingsDefaults().agentLaunchDefaults.claude, route: { route: "bedrock", connection: "work@us-east-1" } },
      },
    });
    const live = { kind: "claude", routes: ["bedrock", "anthropic-api"] };
    await mount(<DefaultRoute kind="claude" live={live} profiles={null} connectionsKnown={false} />);
    expect(host!.textContent).not.toContain(t("agents.default_route_unusable"));
    act(() => root?.unmount());
    host?.remove();
    // Loaded: the saved profile is chosen.
    await mount(
      <DefaultRoute kind="claude" live={live} profiles={[{ id: "work", label: "Work", region: "us-east-1" }]} />,
    );
    expect(select()!.selectedOptions[0].textContent).toBe(`${route("bedrock")} — Work`);
    expect(host!.textContent).not.toContain(t("agents.default_route_unusable"));
    act(() => root?.unmount());
    host?.remove();
    // Loaded and the profile is gone: now it is unusable.
    await mount(<DefaultRoute kind="claude" live={live} profiles={[]} />);
    expect(host!.textContent).toContain(t("agents.default_route_unusable"));
  });

});
