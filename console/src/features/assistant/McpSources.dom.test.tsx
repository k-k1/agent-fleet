// Settings > Assistant > MCP sources (ADR 0159 decision 7): nothing runs before the member presses,
// only the call that was run is saved, and a server's words are only text.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const calls: { url: string; body: string }[] = [];
let list: () => Response;
let tools: () => Response | Promise<Response>;
let run: () => Response | Promise<Response>;
let voice: () => Response;
let remove: () => Response | Promise<Response>;
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
vi.stubGlobal(
  "fetch",
  vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    calls.push({ url, body: init?.body ? String(init.body) : "" });
    if (url.endsWith("api/assistant/sources")) return list();
    if (url.endsWith("sources/tools")) return tools();
    if (url.endsWith("sources/run")) return run();
    if (url.endsWith("sources/save")) return json({});
    if (url.endsWith("sources/delete")) return remove();
    if (url.includes("api/assistant/voice")) return voice();
    return json({});
  }),
);
Element.prototype.scrollIntoView = () => {};

const { McpSources } = await import("./McpSources.tsx");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { setLocale } = await import("../../lib/i18n/index.ts");

const servers = [{ id: "cal", name: "calendar" }];
const saved = {
  id: "s1", serverId: "cal", server: "calendar", tool: "events", args: { day: "{{today}}" }, stopped: "tool_changed",
};
const offered = [
  { name: "events", declared: "read", inputSchema: { type: "object" } },
  { name: "search", declared: "undeclared" },
  { name: "send", declared: "writes" },
];
const big = `{"day":"{{today}}","id":12345678901234567890}`;
const ran = { runId: "r1", args: {}, keyedBy: "result", declared: "read", records: [{ key: "a", text: "<a href=x>Standup</a>" }, { key: "b", withheld: true }] };

let root: Root;
let host: HTMLElement;

const tick = () => act(async () => new Promise((r) => setTimeout(r, 0)));
const button = (name: string) => [...host.querySelectorAll("button")].find((b) => b.textContent === name) as HTMLButtonElement | undefined;
const press = async (name: string) => {
  await act(async () => button(name)!.click());
  await tick();
};
const choose = async (n: number, value: string) => {
  const el = host.querySelectorAll("select")[n]!;
  await act(async () => {
    el.value = value;
    el.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await tick();
};
const write = async (value: string) => {
  const el = host.querySelector("textarea")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
};
const posted = (path: string) => calls.filter((c) => c.url.endsWith("sources/" + path)).map((c) => c.body);
const mount = async () => {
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
  setLocale("en");
  calls.length = 0;
  list = () => json({ enabled: true, servers, sources: [] });
  tools = () => json({ tools: offered });
  run = () => json(ran);
  voice = () => json({ seen: true, to: { kind: "claude", route: "anthropic-subscription" } });
  remove = () => new Response(null, { status: 204 });
  useWorkspaceStore.setState({ state: "running" });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  document.body.innerHTML = "";
});

describe("MCP sources", () => {
  it("runs only what was pressed and saves only that run, the arguments as typed", async () => {
    await mount();
    await press("Add a source");
    await choose(0, "cal");
    await choose(1, "events");
    // Who gets the results is on screen before anything runs.
    expect(host.textContent).toContain("are sent to Anthropic");
    expect(posted("run")).toEqual([]);
    await write('{"id": 12345678901234567890}');
    await press("Run once");
    expect(posted("run")[0]).toContain('"args":{"id": 12345678901234567890}');
    expect(host.textContent).toContain("<a href=x>Standup</a>");
    expect(host.querySelector("a")).toBeNull();
    expect(host.textContent).toContain("A record is withheld");
    expect(host.textContent).toContain("have no ids");
    // A change after the run takes its Save away.
    await write('{"id": 1}');
    expect(button("Save as a source")).toBeUndefined();
    await press("Run once");
    await press("Save as a source");
    expect(posted("save")[0]).toContain('"runId":"r1"');
    expect(posted("save")[0]).toContain('"args":{"id": 1}');
    expect(host.querySelector(".asstsrc-form")).toBeNull();
    expect(Object.keys(localStorage).map((k) => localStorage.getItem(k)).join()).not.toContain("12345678901234567890");
  });

  it("needs the statement for a tool that declares nothing, and does not offer one that writes", async () => {
    await mount();
    await press("Add a source");
    await choose(0, "cal");
    const send = [...host.querySelectorAll("option")].find((o) => o.value === "send")!;
    expect(send.disabled).toBe(true);
    expect(send.textContent).toContain("writes");
    await choose(1, "search");
    expect(button("Run once")!.disabled).toBe(true);
    await act(async () => host.querySelector<HTMLInputElement>('input[type="checkbox"]')!.click());
    await press("Run once");
    expect(posted("run")[0]).toContain('"readOnly":true');
  });

  it("takes the keyboard to the result when the run's button dropped it", async () => {
    await mount();
    await press("Add a source");
    await choose(0, "cal");
    await choose(1, "events");
    (document.activeElement as HTMLElement).blur();
    await press("Run once");
    expect(document.activeElement?.textContent).toContain("Standup");
  });

  it("drops a run that was cancelled", async () => {
    let answer!: (r: Response) => void;
    run = () => new Promise((r) => (answer = r));
    await mount();
    await press("Add a source");
    await choose(0, "cal");
    await choose(1, "events");
    await press("Run once");
    await press("Cancel");
    await act(async () => answer(json(ran)));
    await tick();
    expect(host.textContent).not.toContain("Standup");
  });

  it("runs a stopped source again from its own place, and asks before deleting", async () => {
    list = () => json({ enabled: true, servers, sources: [saved] });
    await mount();
    expect(host.textContent).toContain("State: stopped");
    expect(host.textContent).toContain("The tool's definition has changed.");
    await press("Run again");
    expect(host.querySelector("textarea")!.value).toContain("{{today}}");
    expect(host.querySelectorAll("select")[1]!.value).toBe("events");
    await press("Delete");
    expect(posted("delete")).toEqual([]);
    const ok = [...document.querySelectorAll("button")].filter((b) => b.textContent === "Delete").at(-1)!;
    await act(async () => ok.click());
    await tick();
    expect(posted("delete")).toEqual(['{"id":"s1"}']);
  });

  it("with the tenant switch off says who can turn it on, and offers only deleting", async () => {
    list = () => json({ enabled: false, servers, sources: [saved] });
    await mount();
    expect(host.textContent).toContain("A tenant administrator can turn them on");
    expect(button("Add a source")).toBeUndefined();
    expect(button("Run again")).toBeUndefined();
    expect(button("Delete")).toBeDefined();
  });

  it("shows nothing for an Agent without the routes, and no form for one that names no servers", async () => {
    // What Go's mux answers for a route it does not have.
    list = () => new Response("404 page not found\n", { status: 404, headers: { "Content-Type": "text/plain" } });
    await mount();
    expect(host.textContent).toBe("");
    act(() => root.unmount());
    root = createRoot(host);
    list = () => json({ enabled: true, sources: [] });
    await mount();
    expect(host.textContent).toContain("Update the workspace");
    expect(button("Add a source")).toBeUndefined();
  });

  const openForm = async (tool = "events") => {
    await press("Add a source");
    await choose(0, "cal");
    await choose(1, tool);
  };

  it("saves the latest run of a stopped source, with its long number and placeholder as saved", async () => {
    list = () => json({ enabled: true, servers, sources: [{ ...saved, args: { day: "{{today}}" }, argsText: big }] });
    let n = 0;
    run = () => json({ ...ran, runId: `r${++n}` });
    await mount();
    expect(host.textContent).toContain("12345678901234567890");
    await press("Run again");
    await press("Run once");
    await press("Run once");
    await press("Save as a source");
    expect(posted("run")[1]).toContain(`"args":${big}`);
    expect(posted("save")).toEqual([`{"runId":"r2","serverId":"cal","tool":"events","readOnly":false,"args":${big}}`]);
  });

  it("does not run while the destination is unknown, and drops a preview when it changes", async () => {
    voice = () => json({ error: { code: "x" } }, 500);
    await mount();
    await openForm();
    expect(button("Run once")!.disabled).toBe(true);
    voice = () => json({ seen: true, to: { kind: "claude", route: "anthropic-subscription" } });
    await press("Try again");
    await press("Run once");
    expect(host.textContent).toContain("Standup");
    voice = () => json({ seen: true, to: { kind: "codex", route: "openai-api" } });
    await press("Save as a source");
    expect(posted("save")).toEqual([]);
    expect(host.textContent).not.toContain("Standup");
    expect(host.textContent).toContain("has changed");
  });

  it("takes the statement back when the arguments change", async () => {
    await mount();
    await openForm("search");
    await act(async () => host.querySelector<HTMLInputElement>('input[type="checkbox"]')!.click());
    await write('{"q":1}');
    expect(host.querySelector<HTMLInputElement>('input[type="checkbox"]')!.checked).toBe(false);
    expect(button("Run once")!.disabled).toBe(true);
  });

  it("sends the list's token with a run and lists again when the Agent refuses it", async () => {
    tools = () => json({ tools: [{ name: "events", declared: "read", listed: "a.b.c" }] });
    run = () => json({ error: { code: "assistant_source_server_changed" } }, 409);
    await mount();
    await openForm();
    await press("Run once");
    expect(posted("run")[0]).toContain('"listed":"a.b.c"');
    expect(posted("tools")).toHaveLength(2);
    expect(host.textContent).toContain("definition has changed");
  });

  it("writes out control characters and does not offer a name the Agent refuses", async () => {
    const long = "t".repeat(201);
    tools = () => json({ tools: [{ name: "a\u202Eb", declared: "read" }, { name: long, declared: "read" }] });
    await mount();
    await press("Add a source");
    await choose(0, "cal");
    const options = [...host.querySelectorAll("select")[1]!.querySelectorAll("option")];
    expect(options[1]!.textContent).toContain("\\u{202e}");
    expect(options[1]!.textContent).not.toContain("\u202E");
    expect(options[1]!.value).toBe("a\u202Eb");
    expect(options[2]!.disabled).toBe(true);
  });

  it("does not let a late delete close another row's form", async () => {
    const other = { ...saved, id: "s2", server: "mail" };
    list = () => json({ enabled: true, servers, sources: [saved, other] });
    let done!: (r: Response) => void;
    remove = () => new Promise((r) => (done = r));
    await mount();
    await press("Run again");
    await press("Delete");
    await act(async () => [...document.querySelectorAll("button")].filter((b) => b.textContent === "Delete").at(-1)!.click());
    await act(async () => [...host.querySelectorAll("button")].filter((b) => b.textContent === "Run again")[1]!.click());
    await act(async () => done(new Response(null, { status: 204 })));
    await tick();
    expect(host.querySelector(".asstsrc-form")).not.toBeNull();
  });

  it("keeps the rows deletable when the servers could not be read", async () => {
    list = () => json({ enabled: true, servers: null, serversUnread: true, sources: [saved] });
    await mount();
    expect(host.textContent).toContain("could not be read");
    expect(button("Delete")!.disabled).toBe(false);
    expect(button("Run again")).toBeUndefined();
  });

  const confirmDelete = () => act(async () => [...document.querySelectorAll("button")].filter((b) => b.textContent === "Delete").at(-1)!.click());

  it("saves nothing beside a delete", async () => {
    list = () => json({ enabled: true, servers, sources: [saved] });
    remove = () => new Promise(() => {});
    await mount();
    await press("Run again");
    await press("Run once");
    await press("Delete");
    await confirmDelete();
    expect(button("Save as a source")!.disabled).toBe(true);
  });

  it("runs one delete at a time, from its question on", async () => {
    const other = { ...saved, id: "s2", server: "mail" };
    list = () => json({ enabled: true, servers, sources: [saved, other] });
    remove = () => new Promise(() => {});
    await mount();
    await press("Run again");
    await press("Run once");
    const rows = () => [...host.querySelectorAll<HTMLButtonElement>("[data-delete]")];
    await press("Delete");
    expect(rows().every((x) => x.disabled)).toBe(true);
    expect(button("Save as a source")!.disabled).toBe(true);
    await confirmDelete();
    await act(async () => rows()[1]!.click());
    expect(posted("delete")).toHaveLength(1);
    expect(button("Save as a source")!.disabled).toBe(true);
  });

  it("has the server chosen again when it is no longer the one named", async () => {
    let n = 0;
    list = () => json({ enabled: true, sources: [], servers: [{ id: "cal", name: ++n === 1 ? "calendar" : "mail", listed: `t${n}` }] });
    tools = () => json({ error: { code: "assistant_source_server_changed" } }, 409);
    await mount();
    await press("Add a source");
    await choose(0, "cal");
    await tick();
    expect(posted("tools")).toEqual(['{"serverId":"cal","listed":"t1"}']);
    expect(host.querySelectorAll("select")[0]!.value).toBe("");
    expect(host.textContent).toContain("mail");
    expect(host.textContent).toContain("definition has changed");
  });

  it("shows only the latest answer about the destination", async () => {
    voice = () => json({ error: { code: "x" } }, 500);
    await mount();
    await openForm();
    const answers: ((r: Response) => void)[] = [];
    voice = () => new Promise<Response>((r) => answers.push(r)) as unknown as Response;
    await press("Try again");
    await press("Try again");
    await act(async () => answers[1]!(json({ seen: true, to: { kind: "claude", route: "anthropic-subscription" } })));
    await act(async () => answers[0]!(json({ error: { code: "x" } }, 500)));
    await tick();
    expect(host.textContent).toContain("are sent to Anthropic");
    expect(button("Run once")!.disabled).toBe(false);
  });
});
