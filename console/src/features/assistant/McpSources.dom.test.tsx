// Settings > Assistant > MCP sources (ADR 0159 decision 7): a switch names whose model it sends to,
// one free text is all that is typed, and a server's words are only text.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const calls: { url: string; body: string }[] = [];
let servers: () => Response;
let saved: () => Response;
let change: () => Response | Promise<Response>;
let tools: () => Response;
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
vi.stubGlobal(
  "fetch",
  vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    calls.push({ url, body: init?.body ? String(init.body) : "" });
    if (url.endsWith("api/assistant/servers")) return servers();
    if (url.endsWith("api/assistant/sources")) return saved();
    if (url.endsWith("sources/tools"))
      return tools();
    return change();
  }),
);

const { McpSources } = await import("./McpSources.tsx");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { setLocale } = await import("../../lib/i18n/index.ts");
const { setFoldScope } = await import("../../lib/foldStore.ts");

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
  tools = () => json({ tools: [{ name: "search", declared: "undeclared", listed: "t1" }, { name: "events", declared: "read" }] });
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

  it("keeps a consent that reads nothing shown, and lets it be taken back", async () => {
    for (const held of [{ ...on, vendorChanged: true }, { ...off, changed: true }]) {
      calls.length = 0;
      await mount({ servers: [held], enabled: true, vendor });
      expect(host.textContent).toContain("so nothing is read");
      expect(button("On")!.getAttribute("aria-pressed")).toBe("true");
      await press(button("Agree and turn on again")!);
      await press(button("Off")!);
      expect(posted("servers/switch")).toEqual([
        { serverId: "cal", on: true, listed: "l1", vendor },
        { serverId: "cal", on: false },
      ]);
      await act(async () => root.render(null));
    }
  });

  it("offers a changed tool as not allowed", async () => {
    tools = () => json({ tools: [{ name: "search", declared: "undeclared", listed: "t2", outdated: true }] });
    await mount({ servers: [{ ...on, allowed: ["search"] }], enabled: true, vendor });
    const fold = [...host.querySelectorAll("details")].find((d) => d.textContent!.startsWith("Tools that do not say"))!;
    await act(async () => {
      fold.open = true;
      fold.dispatchEvent(new Event("toggle"));
    });
    await tick();
    expect(fold.querySelector('[aria-pressed="true"]')!.textContent).toBe("Off");
    await press(button("Allow again")!);
    expect(posted("servers/allow")).toEqual([{ serverId: "cal", tool: "search", allow: true, listed: "t2" }]);
  });

  it("sends nothing once another user or tenant is signed in, though a question was open", async () => {
    await mount({ servers: [off], enabled: true, vendor }, [{ id: "s1", server: "calendar", tool: "events" }]);
    await press(button("Delete")!);
    const approve = [...document.querySelectorAll("button")].filter((b) => b.textContent === "Delete").at(-1) as HTMLButtonElement;
    await act(async () => setFoldScope({ user: "another" }));
    await tick();
    await press(approve);
    expect(posted("sources/delete")).toEqual([]);
  });

  it("keeps what it showed and what is typed when a later reading fails", async () => {
    await mount({ servers: [on], enabled: true, vendor }, [{ id: "s1", server: "calendar", tool: "events" }]);
    servers = () => json({}, 502);
    await press(button("Stop")!);
    expect(host.textContent).toContain("today's meetings");
    expect(host.textContent).toContain("Saved with the earlier form");
    expect(button("Try again")).toBeDefined();
  });

  it("still lists what was saved on an Agent without the switches", async () => {
    servers = () => json({}, 404);
    saved = () => json({ sources: [{ id: "s1", server: "calendar", tool: "events" }] });
    await act(async () => {
      root.render(
        <ConfirmProvider>
          <McpSources />
        </ConfirmProvider>,
      );
    });
    await tick();
    expect(button("Delete")).toBeDefined();
  });

  const openUndeclared = async () => {
    const fold = [...host.querySelectorAll("details")].find((d) => d.textContent!.startsWith("Tools that do not say"))!;
    await act(async () => {
      fold.open = true;
      fold.dispatchEvent(new Event("toggle"));
    });
    await tick();
  };

  it("withdraws an allowance that is held but not in effect", async () => {
    tools = () => json({ tools: [{ name: "search", declared: "undeclared", listed: "t2", outdated: true }, { name: "find", declared: "read" }] });
    await mount({ servers: [{ ...on, allowed: ["find", "search"] }], enabled: true, vendor });
    await openUndeclared();
    for (const b of [...host.querySelectorAll("button")].filter((x) => x.textContent === "Withdraw")) await press(b);
    expect(posted("servers/allow").map((x) => [x.tool, x.allow])).toEqual([
      ["search", false],
      ["find", false],
    ]);
  });

  it("keeps the saved text on screen when reading it back fails", async () => {
    await mount({ servers: [on], enabled: true, vendor });
    const area = host.querySelector("textarea")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(area, "mail to answer");
      area.dispatchEvent(new Event("input", { bubbles: true }));
    });
    servers = () => json({}, 502);
    await press(button("Save")!);
    expect(host.querySelector("textarea")!.value).toBe("mail to answer");
    expect(button("Try again")).toBeDefined();
  });

  it("reads nothing while the vendor cannot be told, and still lets the consent be taken back", async () => {
    await mount({ servers: [on], enabled: true });
    expect(host.textContent).toContain("cannot be told now");
    expect(button("Read now")).toBeUndefined();
    expect(host.querySelector("textarea")).toBeNull();
    await press(button("Off")!);
    expect(posted("servers/switch")).toEqual([{ serverId: "cal", on: false }]);
  });

  it("lists what was saved while the servers do not answer", async () => {
    servers = () => new Promise<Response>(() => {}) as unknown as Response;
    saved = () => json({ sources: [{ id: "s1", server: "calendar", tool: "events" }] });
    await act(async () => {
      root.render(
        <ConfirmProvider>
          <McpSources />
        </ConfirmProvider>,
      );
    });
    await tick();
    expect(button("Delete")).toBeDefined();
  });

  it("does not bring an older text back after a later reading showed another", async () => {
    await mount({ servers: [on], enabled: true, vendor });
    const area = () => host.querySelector("textarea")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(area(), "mine");
      area().dispatchEvent(new Event("input", { bubbles: true }));
    });
    servers = () => json({ servers: [{ ...on, words: "another tab's" }], enabled: true, vendor });
    await press(button("Save")!);
    expect(area().value).toBe("another tab's");
    servers = () => json({}, 502);
    await press(button("Stop")!);
    expect(area().value).toBe("another tab's");
  });

  it("does not hold the buttons while a reading does not answer", async () => {
    await mount({ servers: [on], enabled: true, vendor });
    saved = () => new Promise<Response>(() => {}) as unknown as Response;
    await press(button("Stop")!);
    expect(button("Off")!.disabled).toBe(false);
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

describe("McpSources with nothing to read", () => {
  const empty = { ...on, calls: [], stopped: [], planEmpty: "chose_none" };

  it("says why and offers to choose again", async () => {
    await mount({ servers: [empty], enabled: true, vendor });
    expect(host.textContent).toContain("The model found nothing to read here.");
    await press(button("Choose again")!);
    expect(posted("servers/words")).toEqual([{ serverId: "cal", words: "meetings" }]);
  });

  it("counts the tools it could not use", async () => {
    await mount({ servers: [{ ...on, planUnusable: 2, planRejected: 1 }], enabled: true, vendor });
    expect(host.textContent).toContain("could not use: 2.");
    expect(host.textContent).toContain("could not be used: 1.");
  });

  it("keeps the progress on the button until the summary is written, then says the reason", async () => {
    vi.useFakeTimers();
    try {
      let state = "writing";
      change = () => {
        const last = calls[calls.length - 1];
        if (last.url.endsWith("assistant/main")) return json({ workspace: "read", messages: [{ id: "m1", press: JSON.parse(last.body).refresh, found: { state: "writing" } }] });
        return json({ id: "m1", found: { state, problems: [{ server: "mail", tool: "t", status: "failed", reason: "call_failed" }] } });
      };
      servers = () => json({ servers: [empty], enabled: true, vendor });
      saved = () => json({ sources: [] });
      await act(async () => {
        root.render(
          <ConfirmProvider>
            <McpSources />
          </ConfirmProvider>,
        );
      });
      await act(() => vi.advanceTimersByTimeAsync(0));
      await act(async () => button("Read now")!.click());
      await act(() => vi.advanceTimersByTimeAsync(3000));
      expect(button("Reading…")!.disabled).toBe(true);
      expect(host.textContent).not.toContain("Done.");
      state = "done";
      await act(() => vi.advanceTimersByTimeAsync(3000));
      expect(button("Read now")!.disabled).toBe(false);
      expect(host.textContent).toContain("Done.");
      expect(host.textContent).toContain("\u2068mail\u2069:");
      expect(host.textContent).toContain("\u2068calendar\u2069: The model found nothing to read here.");
    } finally {
      vi.useRealTimers();
    }
  });

  it("says nothing was read for a summary made from no read, with the latest reason", async () => {
    change = () => {
      const last = calls[calls.length - 1];
      return json({ workspace: "read", messages: [{ id: "m1", press: JSON.parse(last.body).refresh, found: { state: "done", reads: 0 } }] });
    };
    await mount({ servers: [{ ...empty, plan: "unfit" }], enabled: true, vendor });
    await press(button("Read now")!);
    expect(host.textContent).toContain("Nothing was read.");
    expect(host.textContent).not.toContain("Done.");
    expect(host.textContent).toContain("did not fit");
    expect(host.textContent).not.toContain("The model found nothing to read here.");
  });
});
