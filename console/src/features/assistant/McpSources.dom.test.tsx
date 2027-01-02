// Settings > Assistant > MCP sources (ADR 0159 decision 7): a switch names whose model it sends to,
// one free text is all that is typed, and a server's words are only text.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const calls: { url: string; body: string }[] = [];
let servers: () => Response;
let saved: () => Response;
let change: () => Response;
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
vi.stubGlobal(
  "fetch",
  vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    calls.push({ url, body: init?.body ? String(init.body) : "" });
    if (url.endsWith("api/assistant/servers")) return servers();
    if (url.endsWith("api/assistant/sources")) return saved();
    if (url.endsWith("sources/tools"))
      return json({ tools: [{ name: "search", declared: "undeclared", listed: "t1" }, { name: "events", declared: "read" }] });
    return change();
  }),
);

const { McpSources } = await import("./McpSources.tsx");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { setLocale } = await import("../../lib/i18n/index.ts");

const vendor = { kind: "claude", route: "anthropic" };
const off = { id: "cal", name: "calendar", on: false, listed: "l1" };
const on = {
  ...off,
  on: true,
  words: "meetings",
  calls: [{ tool: "events", argsText: '{"day":"{{today}}"}', note: "<a href=x>today's meetings</a>", lastRun: 1_800_000_000 }],
  stopped: ["rooms"],
};

let root: Root;
let host: HTMLElement;

const tick = () => act(async () => new Promise((r) => setTimeout(r, 0)));
const button = (name: string) => [...host.querySelectorAll("button")].find((b) => b.textContent === name) as HTMLButtonElement | undefined;
const press = async (el: HTMLButtonElement) => {
  await act(async () => el.click());
  await tick();
};
const posted = (path: string) => calls.filter((c) => c.url.endsWith(path) && c.body).map((c) => JSON.parse(c.body));
const mount = async (list: unknown, old: unknown[] = []) => {
  servers = () => json(list);
  saved = () => json({ sources: old });
  await act(async () => {
    root.render(
      <ConfirmProvider>
        <McpSources />
      </ConfirmProvider>,
    );
  });
  await tick();
};

beforeEach(() => {
  calls.length = 0;
  change = () => new Response(null, { status: 204 });
  setLocale("en");
  useWorkspaceStore.setState({ state: "running" });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});

describe("McpSources", () => {
  it("names the vendor before a server is turned on, and sends it back", async () => {
    await mount({ servers: [off], enabled: true, vendor });
    expect(host.textContent).toContain("sends this server's tool descriptions");
    expect(host.textContent).toContain("Anthropic");
    expect(host.querySelector("textarea")).toBeNull();
    await press(button("On")!);
    expect(posted("servers/switch")).toEqual([{ serverId: "cal", on: true, listed: "l1", vendor }]);
  });

  it("cannot be turned on while the vendor is not known", async () => {
    await mount({ servers: [off], enabled: true });
    await press(button("On")!);
    expect(posted("servers/switch")).toEqual([]);
  });

  it("shows what is read as text, with the call behind a fold, and stops it", async () => {
    await mount({ servers: [on], enabled: true, vendor });
    expect(host.textContent).toContain("<a href=x>today's meetings</a>");
    expect(host.querySelector("a")).toBeNull();
    const fold = [...host.querySelectorAll("details")].find((d) => d.textContent!.includes("{{today}}"))!;
    expect(fold.open).toBe(false);
    await press(button("Stop")!);
    await press(button("Read again")!);
    expect(posted("servers/stop")).toEqual([
      { serverId: "cal", tool: "events", stop: true },
      { serverId: "cal", tool: "rooms", stop: false },
    ]);
  });

  it("offers only the tools that declare nothing, off until allowed", async () => {
    await mount({ servers: [on], enabled: true, vendor });
    expect(calls.some((c) => c.url.endsWith("sources/tools"))).toBe(false);
    const fold = [...host.querySelectorAll("details")].find((d) => d.textContent!.startsWith("Tools that do not say"))!;
    await act(async () => {
      fold.open = true;
      fold.dispatchEvent(new Event("toggle"));
    });
    await tick();
    const group = fold.querySelectorAll('[role="group"]');
    expect(group).toHaveLength(1);
    await press([...group[0]!.querySelectorAll("button")].find((b) => b.textContent === "On")!);
    expect(posted("servers/allow")).toEqual([{ serverId: "cal", tool: "search", allow: true, listed: "t1" }]);
  });

  it("says why a change was refused, in that server's card", async () => {
    await mount({ servers: [off], enabled: true, vendor });
    change = () => json({ error: { code: "assistant_server_vendor", message: "x" } }, 409);
    await press(button("On")!);
    expect(host.querySelector('[role="alert"]')!.textContent).toContain("has changed");
  });

  it("deletes a source saved with the earlier form, after asking", async () => {
    await mount({ servers: [off], enabled: true, vendor }, [{ id: "s1", server: "calendar", tool: "events" }]);
    await press(button("Delete")!);
    await press([...document.querySelectorAll("button")].filter((b) => b.textContent === "Delete").at(-1) as HTMLButtonElement);
    expect(posted("sources/delete")).toEqual([{ id: "s1" }]);
  });

  it("shows nothing on an Agent without the switches", async () => {
    servers = () => json({}, 404);
    saved = () => json({ sources: [] });
    await act(async () => {
      root.render(
        <ConfirmProvider>
          <McpSources />
        </ConfirmProvider>,
      );
    });
    await tick();
    expect(host.textContent).toBe("");
  });
});
