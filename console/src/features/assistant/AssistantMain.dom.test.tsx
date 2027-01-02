// The main conversation (ADR 0159): it never reads as "nothing to do" where something was not read,
// an old message follows the present state, and nothing is sent by opening or typing.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Fact, MainView } from "./api.ts";
import { setChatSeed, takeChatSeed } from "../chat/chatSeed.ts";

const calls: { url: string; method?: string; body: unknown }[] = [];
let answer: () => Response | Promise<Response>;
let readAnswer: () => Response | Promise<Response>;
let create: () => Response | Promise<Response>;
/** What is in a conversation that was made and not opened. */
let left: () => Response;
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
vi.stubGlobal(
  "fetch",
  vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    calls.push({ url, method: init?.method, body: init?.body ? JSON.parse(String(init.body)) : undefined });
    if (url.includes("api/assistant/main")) return answer();
    if (url.includes("api/assistant/read")) return readAnswer();
    if (url.includes("api/chat/conversations/")) return left();
    if (url.includes("api/chat/conversations")) return create();
    return json({});
  }),
);
// A screen of 100 px that shows one message, each 100 px high.
const body = () => document.querySelector<HTMLElement>(".asstmain-body") as HTMLElement;
const rows = () => [...(body()?.querySelectorAll("[data-msg]") ?? [])];
const place = (el: Element) => rows().indexOf(el);
let screen = 100;
Object.defineProperty(HTMLElement.prototype, "clientHeight", { configurable: true, get: () => screen });
Object.defineProperty(HTMLElement.prototype, "scrollHeight", { configurable: true, get: () => rows().length * 100 });
HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
  const bottom = this === body() ? 100 : (place(this) + 1) * 100 - (body()?.scrollTop ?? 0);
  return { top: bottom - 100, bottom } as DOMRect;
};
Element.prototype.scrollIntoView = function (this: Element) {
  body().scrollTop = place(this) * 100;
};
const scrollTo = async (top: number) => {
  body().scrollTop = top;
  await act(async () => body().dispatchEvent(new Event("scroll")));
  await settle();
};
const reads = () => calls.filter((c) => c.url.includes("assistant/read")).map((c) => (c.body as { id: string }).id);

const openChat = vi.fn();
vi.mock("../chat/open.ts", () => ({
  openChatAsked: async (id: string, text: string, wanted: () => boolean, taken: () => void) => {
    const wait = confirming();
    if (wait) await wait; // no tick without one: React would draw the view again in it
    if (!wanted()) return false;
    openChat(id, text);
    setChatSeed(id, text, taken);
    const opened = opening();
    if (opened) takeChatSeed(id); // as the chat does once it is there
    return opened;
  },
}));
let opening: () => boolean;
let confirming: () => unknown;
const openSessionByName = vi.fn();
vi.mock("../sessions/open.ts", () => ({ openSessionByName: (n: string) => openSessionByName(n) }));

const { AssistantMain } = await import("./AssistantMain.tsx");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { setPopoutMode } = await import("../../lib/popoutMode.ts");
const { setTenant, setUser } = await import("../../core/api/client.ts");
const { useReposStore } = await import("../repos/store.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useWorkItemModal } = await import("../workitems/modal.ts");
const { useSettingsUI } = await import("../settings/store.ts");
const { setLocale } = await import("../../lib/i18n/index.ts");

const at = "2026-12-27T00:00:00Z";
const fact = (over: Partial<Fact> = {}): Fact => ({
  key: "session:s1", version: "1", kind: "session", reasons: ["question"], title: "Fix login",
  sessions: [{ name: "s1", display: "Fix login" }], since: at, observedAt: at, seen: "now", ...over,
});
const sources = [{ name: "sessions", read: true, observedAt: at }];
const view = (over: Partial<MainView> = {}): MainView => ({
  workspace: "read", collectedAt: at, facts: [fact()], sources,
  messages: [{ id: "m1", kind: "summary", at, day: "2026-12-27", facts: [fact()], more: 0 }], readTo: "", ...over,
});

let root: Root;
let host: HTMLDivElement;
const settle = async () => {
  for (let i = 0; i < 5; i++) await act(async () => await new Promise((r) => setTimeout(r, 0)));
};
const mount = async (v: MainView | (() => Response | Promise<Response>)) => {
  answer = typeof v === "function" ? v : () => json(v);
  await act(async () => root.render(<ToastProvider><AssistantMain /></ToastProvider>));
  await settle();
};
const button = (text: string) => [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(text))!;
const press = async (text: string) => {
  await act(async () => button(text).click());
  await settle();
};

beforeEach(() => {
  setLocale("en");
  localStorage.clear();
  calls.length = 0;
  openChat.mockClear();
  openSessionByName.mockClear();
  screen = 100;
  readAnswer = () => new Response(null, { status: 204 });
  create = () => json({ id: "c1" });
  left = () => json({ id: "c1", messages: [] });
  opening = () => true;
  setUser("me");
  useTenantStore.setState({ resolved: true });
  confirming = () => undefined;
  useReposStore.setState({ repos: [] });
  useWorkspaceStore.setState({ state: "running" });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  setLocale("ja");
});

describe("the main conversation", () => {
  it("shows a proposal, opens its session on a press, and marks the message as read", async () => {
    await mount(view());
    expect(host.textContent).toContain("1 thing is waiting for you.");
    expect(host.textContent).toContain("Waits for your answer to a question");
    expect(calls.find((c) => c.url.includes("assistant/read"))?.body).toEqual({ id: "m1" });
    expect(openSessionByName).not.toHaveBeenCalled();
    await press("Open session");
    expect(openSessionByName).toHaveBeenCalledWith("s1");
  });

  it("marks a message that loaded in a hidden tab only once it is looked at", async () => {
    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
    await mount(view());
    expect(calls.some((c) => c.url.includes("assistant/read"))).toBe(false);
    hidden.mockReturnValue(false);
    await act(async () => document.dispatchEvent(new Event("visibilitychange")));
    await settle();
    expect(calls.some((c) => c.url.includes("assistant/read"))).toBe(true);
    hidden.mockRestore();
  });

  it("starts at the first unread message", async () => {
    const m = view().messages![0];
    await mount(view({ messages: [m, { ...m, id: "m2" }, { ...m, id: "m3" }], readTo: "m1" }));
    const mark = host.querySelector("[data-new]")!;
    expect([...mark.parentElement!.children].indexOf(mark)).toBe(1);
    expect(mark.textContent).toContain("New messages");
  });

  const many = (readTo: string, n = 4) => {
    const m = view().messages![0];
    return view({ messages: Array.from({ length: n }, (_, i) => ({ ...m, id: "m" + (i + 1) })), readTo });
  };

  it("marks as read only what has been on screen", async () => {
    await mount(many("m1"));
    expect(reads()).toEqual(["m2"]);
    await scrollTo(150); // half of m3
    expect(reads()).toEqual(["m2"]);
    await scrollTo(200);
    await scrollTo(0);
    expect(reads()).toEqual(["m2", "m3"]);
  });

  it("leaves what was jumped over unread, with what is after it, until it is read", async () => {
    await mount(many("m1", 5));
    expect(reads()).toEqual(["m2"]);
    await scrollTo(400); // the End key
    expect(reads()).toEqual(["m2"]);
    await scrollTo(200);
    expect(reads()).toEqual(["m2", "m3"]);
    await scrollTo(300);
    expect(reads()).toEqual(["m2", "m3", "m5"]);
  });

  it("takes every message for unread when the read one has left the record", async () => {
    await mount(many("gone"));
    expect(reads()).toEqual(["m1"]);
  });

  it("marks nothing under a drawer or a dialog, and looks again once that is gone", async () => {
    const cover = document.body.appendChild(document.createElement("div"));
    let covered = true;
    document.elementFromPoint = () => (covered ? cover : body());
    try {
      await mount(view());
      expect(reads()).toEqual([]);
      covered = false;
      await act(async () => await new Promise((r) => setTimeout(r, 600)));
      expect(reads()).toEqual(["m1"]);
    } finally {
      delete (document as Partial<Document>).elementFromPoint;
      cover.remove();
    }
  });

  it("looks again with one timer, however much is covered, and with none once closed", async () => {
    const cover = document.body.appendChild(document.createElement("div"));
    document.elementFromPoint = () => cover;
    const set = vi.spyOn(globalThis, "setTimeout");
    const clear = vi.spyOn(globalThis, "clearTimeout");
    const live = () => {
      const made = set.mock.results.filter((_, i) => set.mock.calls[i][1] === 500).map((r) => r.value);
      return made.filter((t) => !clear.mock.calls.some((c) => c[0] === t)).length;
    };
    const rect = HTMLElement.prototype.getBoundingClientRect;
    HTMLElement.prototype.getBoundingClientRect = () => ({ top: 0, bottom: 100, left: 0 }) as DOMRect; // all on screen
    try {
      await mount(many("m1"));
      await scrollTo(0);
      await scrollTo(0);
      expect(live()).toBe(1);
      await act(async () => root.render(null));
      expect(live()).toBe(0);
      expect(reads()).toEqual([]);
    } finally {
      HTMLElement.prototype.getBoundingClientRect = rect;
      delete (document as Partial<Document>).elementFromPoint;
      set.mockRestore();
      clear.mockRestore();
      cover.remove();
    }
  });

  it("comes back from To do, or from a stop, to where the member was", async () => {
    await mount(many("m1"));
    await scrollTo(200);
    await press("To do");
    await press("Conversation");
    expect(body().scrollTop).toBe(200);
    await reload(view({ workspace: "stopped", messages: undefined }));
    await scrollTo(0); // as a browser does to a list that got short
    await reload(many("m3"));
    expect(body().scrollTop).toBe(200);
    // A message that came meanwhile is gone to.
    await press("To do");
    await reload(many("m3", 5));
    await press("Conversation");
    expect(body().scrollTop).toBe(300);
  });

  it("marks nothing in a pane that is not shown", async () => {
    screen = 0;
    await mount(view());
    expect(reads()).toEqual([]);
  });

  it("tells a read that failed again, and one that went through only once", async () => {
    readAnswer = () => json({ error: { code: "x", message: "x" } }, 500);
    await mount(view());
    readAnswer = () => new Response(null, { status: 204 });
    await scrollTo(0);
    await scrollTo(0);
    expect(reads()).toEqual(["m1", "m1"]);
  });

  const reload = async (v: MainView) => {
    answer = () => json(v);
    await act(async () => host.querySelector<HTMLButtonElement>('button[aria-label="Collect the present state again"]')!.click());
    await settle();
  };

  it("shows a message that arrives while the view is open, and does not pull a reader away", async () => {
    await mount(many("m1", 2));
    await reload(many("m2", 3));
    expect(body().scrollTop).toBe(200);
    expect(reads()).toEqual(["m2", "m3"]);
    await scrollTo(0);
    await reload(many("m3", 4));
    expect(body().scrollTop).toBe(0);
    expect(reads()).toEqual(["m2", "m3"]);
    expect(host.querySelector("[data-new]")?.getAttribute("data-msg")).toBe("m4");
  });

  it("says when the present state is only the last one seen", async () => {
    const f = fact({ version: "2", reasons: ["turn_failed"], seen: "last" });
    await mount(view({ facts: [f], sources: [{ ...sources[0], gaps: [{ key: f.key, reason: "stale" }] }] }));
    expect(host.textContent).toContain("Last known state: Its last turn failed");
    expect(host.textContent).not.toContain("Now:");
    expect(host.textContent).toContain("Last seen");
    expect(host.textContent).toContain("not fully known: last checked too long ago");
  });

  it("says what holds only as far as it could be checked", async () => {
    const f = fact({ version: "2", reasons: ["turn_failed"] });
    await mount(view({ facts: [f], sources: [{ ...sources[0], gaps: [{ key: f.key, reason: "stale" }] }] }));
    expect(host.textContent).toContain("As far as could be checked: Its last turn failed");
    expect(host.textContent).toContain("Last seen");
    expect(host.textContent).not.toContain("Now:");
  });

  it("offers a schedule or a queue only where the left pane can show it", async () => {
    const f = [fact({ key: "s", kind: "schedule", reasons: ["failed"], item: "s1" }), fact({ key: "q", kind: "queue", reasons: ["held"], item: "q1" }), fact({ key: "a", kind: "sign_in", reasons: ["sign_in_again"], provider: "aws", item: "dev" })];
    await mount(view({ facts: f, messages: [{ id: "m1", kind: "summary", at, day: "d", facts: f }] }));
    const signIn = () => !!host.querySelector('button[aria-label^="Sign in"]');
    expect([!!button("Open schedule"), !!button("Open queue"), signIn()]).toEqual([true, true, true]);
    await act(async () => useTenantStore.setState({ whoami: { scheduler_enabled: false } as never }));
    expect([!!button("Open schedule"), !!button("Open queue")]).toEqual([false, true]);
    expect(host.textContent).toContain("Schedules do not run on this deployment");
    await act(async () => setPopoutMode("popout"));
    expect([!!button("Open schedule"), !!button("Open queue"), signIn()]).toEqual([false, false, false]);
    expect(host.textContent).toContain("Expand this tab to open it");
    await act(async () => {
      setPopoutMode(null);
      useTenantStore.setState({ whoami: null });
    });
  });

  it("moves between the tabs with the arrow keys, and into the panel with the button", async () => {
    await mount(view({ messages: undefined, workspace: "stopped" }));
    const tabs = () => [...host.querySelectorAll<HTMLElement>("[role=tab]")];
    const panel = host.querySelector<HTMLElement>("[role=tabpanel]")!;
    expect(tabs()[0].getAttribute("aria-controls")).toBe(panel.id);
    expect(panel.getAttribute("aria-labelledby")).toBe(tabs()[0].id);
    await press("See To do");
    expect(document.activeElement).toBe(panel);
    expect(panel.getAttribute("aria-labelledby")).toBe(tabs()[1].id);
    await act(async () => tabs()[1].dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true })));
    expect(tabs()[0].getAttribute("aria-selected")).toBe("true");
    expect(document.activeElement).toBe(tabs()[0]);
  });

  it("offers the changes of a working copy only when it is the same folder, also once the list arrives", async () => {
    const f = fact({ key: "copy:/home/dev/repos/web", kind: "working_copy", reasons: ["unpushed"], folder: "web" });
    await mount(view({ facts: [f], messages: [{ id: "m1", kind: "summary", at, day: "d", facts: [f] }] }));
    await act(async () => useReposStore.setState({ repos: [{ name: "web", path: "/home/dev/other/web" }] }));
    expect(button("See changes")).toBeUndefined();
    expect(button("Open session")).toBeTruthy();
    await act(async () => useReposStore.setState({ repos: [{ name: "web", path: "/home/dev/repos/web" }] }));
    expect(button("See changes")).toBeTruthy();
  });

  it("hands on the page of a pull request only when it is that pull request's", async () => {
    const pr = (url: string) => fact({ key: "pr", kind: "pull_request", reasons: ["ready"], provider: "github", item: "acme/web#7", url });
    const opened = async (url: string) => {
      await mount(view({ facts: [pr(url)], messages: [{ id: "m1", kind: "summary", at, day: "d", facts: [pr(url)] }] }));
      await reload(view({ facts: [pr(url)], messages: [{ id: "m1", kind: "summary", at, day: "d", facts: [pr(url)] }] }));
      await press("Open pull request");
      return useWorkItemModal.getState().detail?.item.url;
    };
    expect(await opened("https://github.com/acme/web/pull/7?x=1")).toBe("https://github.com/acme/web/pull/7");
    expect(await opened("https://evil.example/acme/web/pull/7")).not.toContain("evil");
  });

  it("opens the first session of a fact that is still one to open", async () => {
    const f = fact({ sessions: [{ name: "s1", display: "" }, { name: "s2", display: "" }] });
    const s = (name: string, o = {}) => ({ name, kind: "claude", alive: true, ...o }) as never;
    await mount(view({ facts: [f] }));
    await act(async () => useSessionsStore.setState({ loaded: true, sessions: [s("s2")] }));
    await press("Open session");
    expect(openSessionByName).toHaveBeenCalledWith("s2");
    await act(async () => useSessionsStore.setState({ sessions: [s("s1", { kind: "shell", alive: false, resumable: false })] }));
    expect(button("Open session")).toBeUndefined();
    await act(async () => useSessionsStore.setState({ loaded: false, sessions: [] }));
    expect(button("Open session")).toBeTruthy();
  });

  it("goes to the MCP server that asks for a sign-in", async () => {
    const f = fact({ key: "s", kind: "sign_in", reasons: ["sign_in_again"], provider: "mcp", item: "srv1", title: "Docs" });
    await mount(view({ facts: [f], messages: [{ id: "m1", kind: "summary", at, day: "d", facts: [f] }] }));
    await press("Reconnect");
    expect(useSettingsUI.getState()).toMatchObject({ settingsSection: "mcp", settingsTarget: "mcp:srv1" });
  });

  it("follows the present state of what a message named", async () => {
    await mount(view({ facts: [fact({ version: "2", reasons: ["turn_failed"], sessions: [{ name: "s2", display: "" }] })] }));
    expect(host.textContent).toContain("This has changed since. Now: Its last turn failed");
    await press("Open session");
    expect(openSessionByName).toHaveBeenCalledWith("s2");
  });

  it("drops the action of what ended, and does not call unread things ended", async () => {
    await mount(view({ facts: [] }));
    expect(host.textContent).toContain("This no longer waits.");
    expect(button("Open session")).toBeUndefined();
    answer = () => json(view({ facts: [], sources: [{ ...sources[0], read: false }] }));
    await act(async () => host.querySelector<HTMLButtonElement>('button[aria-label="Collect the present state again"]')!.click());
    await settle();
    expect(host.textContent).toContain("Its present state could not be read.");
  });

  it("names what could not be read instead of a quiet day", async () => {
    await mount(view({ facts: [], sources: [{ ...sources[0], read: false }], messages: [{ id: "m1", kind: "summary", at, day: "d", facts: [], unsure: [{ source: "sessions", reasons: ["unreadable", "stale"] }] }] }));
    expect(host.textContent).toContain("In what could be checked, nothing is waiting for you.");
    expect(host.textContent).toContain("Not fully known: sessions (could not be read, last checked too long ago)");
    await press("To do");
    expect(host.textContent).toContain("In what could be checked, nothing is waiting.");
    expect(host.textContent).toContain("Not fully known: sessions");
  });

  it("shows what is known while the workspace is stopped, without a claim about the rest", async () => {
    useWorkspaceStore.setState({ state: "stopped" });
    await mount(view({ workspace: "stopped", messages: undefined, facts: [], sources: [] }));
    expect(host.textContent).toContain("The workspace is not running");
    expect(host.textContent).toContain("Nothing waits in what can be read now.");
    expect(host.querySelector("textarea")!.placeholder).toContain("once the workspace runs");
    expect(calls.every((c) => !c.url.includes("workspace"))).toBe(true);
  });

  it("keeps the last state, with its time, when a reload fails", async () => {
    await mount(view());
    answer = () => json({ error: { code: "internal", message: "x" } }, 500);
    await act(async () => host.querySelector<HTMLButtonElement>('button[aria-label="Collect the present state again"]')!.click());
    await settle();
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("This could not be updated.");
    expect(host.textContent).toContain("Fix login");
  });

  it("draws other people's text as text", async () => {
    await mount(view({ facts: [], messages: [{ id: "m1", kind: "summary", at, day: "d", facts: [fact({ title: '<img src="https://x.example/a.png"> [a](https://x.example)' })] }] }));
    expect(host.querySelector("img")).toBeNull();
    expect(host.querySelector("a")).toBeNull();
  });

  it("puts only what was typed into the draft of a conversation, and sends nothing", async () => {
    await mount(view());
    const box = host.querySelector("textarea")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, "How do I start?");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await press("Ask");
    expect(openChat).toHaveBeenCalledWith("c1", "How do I start?");
    const chat = calls.filter((c) => c.url.includes("api/chat"));
    expect(chat.map((c) => c.body)).toEqual([{ assistant_id: "af" }]);
    expect(box.value).toBe("");
  });

  it("lists everything in To do, by kind", async () => {
    await mount(view({ facts: [fact({ key: "w", kind: "working_copy", reasons: ["unpushed"], folder: "web", seen: "last" }), fact()] }));
    await press("To do");
    expect([...host.querySelectorAll("h3")].map((h) => h.textContent)).toEqual(["Sessions 1", "Working copies 1"]);
    expect(host.textContent).toContain("Last seen");
  });

  const type = async (text: string) => {
    const box = host.querySelector("textarea")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, text);
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
  };
  const goTo = async (tenant: string) => {
    await act(async () => {
      setTenant(tenant);
      useTenantStore.setState({ tenant });
    });
    await settle();
  };

  const signIn = async (user: string) => {
    await act(async () => setUser(user));
    await settle();
  };

  it("keeps a draft, and a conversation asked for, with their tenant", async () => {
    await goTo("a");
    await mount(view());
    await type("Only for A");
    let done!: (r: Response) => void;
    create = () => new Promise((r) => (done = r));
    await press("Ask");
    await goTo("b");
    expect(host.querySelector("textarea")!.value).toBe("");
    await act(async () => done(json({ id: "c-of-a" })));
    await settle();
    expect(openChat).not.toHaveBeenCalled();
    await goTo("a");
    expect(host.querySelector("textarea")!.value).toBe("Only for A");
    expect(button("Ask").disabled).toBe(false);
    await goTo("");
  });

  // The names of the user and tenant are the same again when the answer comes, or never changed.
  for (const [name, leave] of [
    ["a sign-in as somebody else in the same tenant", async () => signIn("other@example.com")],
    ["a switch to another tenant and back", async () => goTo("b").then(() => goTo("a"))],
  ] as const) {
    it("drops what an earlier stay asked for after " + name, async () => {
      await goTo("a");
      await signIn("me@example.com");
      await mount(view());
      await type("Mine");
      let made!: (r: Response) => void;
      create = () => new Promise((r) => (made = r));
      await press("Ask");
      let loaded!: (r: Response) => void;
      const old = new Promise<Response>((r) => (loaded = r));
      const stale = view({ messages: [], facts: [fact({ title: "Of the earlier stay" })] });
      answer = () => old;
      await act(async () => host.querySelector<HTMLButtonElement>('button[aria-label="Collect the present state again"]')!.click());
      answer = () => json(view({ messages: [], facts: [] }));
      await leave();
      await act(async () => {
        made(json({ id: "c-old" }));
        loaded(json(stale));
      });
      await settle();
      expect(openChat).not.toHaveBeenCalled();
      expect(host.textContent).not.toContain("Of the earlier stay");
      expect(host.querySelector(".asstmain-count")).toBeNull();
      expect(host.querySelector("textarea")!.value).toBe(name.startsWith("a switch") ? "Mine" : "");
      await signIn("me");
      await goTo("");
    });
  }

  it("finishes a press under the other tab, and only once", async () => {
    await mount(view());
    await type("Once");
    let made!: (r: Response) => void;
    create = () => new Promise((r) => (made = r));
    await press("Ask");
    await act(async () => host.querySelectorAll<HTMLElement>("[role=tab]")[1].click());
    expect(host.querySelector<HTMLElement>("form")!.hidden).toBe(true);
    await act(async () => host.querySelectorAll<HTMLElement>("[role=tab]")[0].click());
    expect(button("Ask").disabled).toBe(true);
    await act(async () => made(json({ id: "c1" })));
    await settle();
    expect(openChat).toHaveBeenCalledTimes(1);
    expect(host.querySelector("textarea")!.value).toBe("");
  });

  it("gives the draft up to a chat that takes the place of the view", async () => {
    await mount(view());
    await type("Handed over");
    opening = () => (root.render(null), true);
    await press("Ask");
    await settle();
    expect(openChat).toHaveBeenCalledTimes(1);
    expect(host.querySelector("textarea")).toBeNull();
    await act(async () => root.render(<ToastProvider><AssistantMain /></ToastProvider>));
    await settle();
    expect(host.querySelector("textarea")!.value).toBe("");
  });

  it("opens nothing for another user who came while an editor was being confirmed", async () => {
    await mount(view());
    await type("Of the first user");
    // The answer comes before the view was drawn again for the new user.
    let asked = false;
    confirming = () => {
      asked = true;
      setUser("someone-else");
    };
    await press("Ask");
    await settle();
    expect(asked).toBe(true);
    expect(openChat).not.toHaveBeenCalled();
    await act(async () => setUser("me"));
  });

  it("takes no text before it is known who is signed in", async () => {
    setUser("");
    useTenantStore.setState({ resolved: false });
    await mount(view());
    expect(host.querySelector("textarea")!.disabled).toBe(true);
    await act(async () => {
      setUser("me");
      useTenantStore.setState({ resolved: true });
    });
    await settle();
    expect(host.querySelector("textarea")!.disabled).toBe(false);
  });

  it("stores no draft where there is no user", async () => {
    setUser("");
    await mount(view());
    await type("Of nobody");
    expect(host.querySelector("textarea")!.value).toBe("Of nobody");
    expect(JSON.stringify({ ...localStorage })).not.toContain("Of nobody");
    await press("Ask");
    await settle();
    expect(openChat).toHaveBeenCalledWith("c1", "Of nobody");
    expect(host.querySelector("textarea")!.value).toBe("");
  });

  it("keeps the draft for its user when another came right after the chat opened", async () => {
    await mount(view());
    await type("Still of the first user");
    opening = () => (setUser("someone-else"), true);
    await press("Ask");
    await settle();
    expect(openChat).toHaveBeenCalledTimes(1);
    expect(host.querySelector("textarea")!.value).toBe("");
    await act(async () => setUser("me"));
    await settle();
    expect(host.querySelector("textarea")!.value).toBe("Still of the first user");
  });

  it("opens nothing once the view is gone while an editor was being confirmed", async () => {
    await mount(view());
    await type("Of a closed pane");
    let answer!: () => void;
    confirming = () => new Promise<void>((r) => (answer = r));
    await press("Ask");
    await settle();
    await act(async () => root.render(null));
    await act(async () => answer());
    await settle();
    expect(openChat).not.toHaveBeenCalled();
  });

  it("gives up a draft that another tab handed over, and not one written since", async () => {
    await mount(view());
    await type("Shared");
    const key = Object.keys(localStorage).find((k) => k.startsWith("af.assistant-main-draft."))!;
    const gone = (oldValue: string) => act(async () => window.dispatchEvent(new StorageEvent("storage", { key, oldValue, newValue: null })));
    await gone("An older one");
    expect(host.querySelector("textarea")!.value).toBe("Shared");
    localStorage.setItem(key, "Written there since"); // the news came late
    await gone("Shared");
    expect(host.querySelector("textarea")!.value).toBe("Written there since");
    expect(localStorage.getItem(key)).toBe("Written there since");
    localStorage.removeItem(key);
    // The other tab writes right after this one looked at what is stored.
    const read = vi.spyOn(Storage.prototype, "getItem").mockImplementationOnce(() => {
      localStorage.setItem(key, "Right after the look");
      return null;
    });
    await gone("Written there since");
    read.mockRestore();
    expect(host.querySelector("textarea")!.value).toBe("");
    expect(localStorage.getItem(key)).toBe("Right after the look");
  });

  it("does not ask what another tab handed over meanwhile", async () => {
    await mount(view());
    await type("Once only");
    const key = Object.keys(localStorage).find((k) => k.startsWith("af.assistant-main-draft."))!;
    confirming = () => {
      localStorage.removeItem(key);
      for (const oldValue of ["Once only", "Another draft emptied there"]) window.dispatchEvent(new StorageEvent("storage", { key, oldValue, newValue: null }));
    };
    await press("Ask");
    await settle();
    expect(openChat).not.toHaveBeenCalled();
    expect(host.querySelector("textarea")!.value).toBe("");
    await type("Another");
    expect(button("Ask").disabled).toBe(false);
  });

  it("keeps a conversation that somebody used before it was given up", async () => {
    await mount(view());
    await type("Not yet");
    opening = () => false;
    create = () => json({ id: "c1", updated_at: 1 });
    left = () => json({ id: "c1", updated_at: 1, messages: [{ role: "user", content: "x" }] });
    await press("Ask");
    await settle();
    left = () => json({ id: "c1", updated_at: 2, messages: [], plan: "A plan" });
    await press("Ask");
    await settle();
    expect(calls.filter((c) => c.url.includes("conversations/c1"))).toHaveLength(2);
    expect(calls.some((c) => c.url.includes("conversations/c1"))).toBe(true);
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);
  });

  it("keeps the draft when the chat did not open", async () => {
    await mount(view());
    await type("Not yet");
    opening = () => false;
    await press("Ask");
    await settle();
    expect(host.querySelector("textarea")!.value).toBe("Not yet");
    expect(button("Ask").disabled).toBe(false);
    // Nor does the empty conversation stay behind.
    expect(calls.filter((c) => c.method === "DELETE").map((c) => c.url)).toEqual([expect.stringContaining("api/chat/conversations/c1")]);
    await type("");
  });

  it("opens nothing for a pane that was closed meanwhile", async () => {
    await mount(view());
    await type("Closed");
    let made!: (r: Response) => void;
    create = () => new Promise((r) => (made = r));
    await press("Ask");
    await act(async () => root.render(null));
    await act(async () => made(json({ id: "c1" })));
    await settle();
    expect(openChat).not.toHaveBeenCalled();
    await act(async () => root.render(<ToastProvider><AssistantMain /></ToastProvider>));
    await settle();
    expect(host.querySelector("textarea")!.value).toBe("Closed");
    await type("");
  });

  it("keeps what was typed while the conversation was made", async () => {
    await mount(view());
    await type("First");
    let done!: (r: Response) => void;
    create = () => new Promise((r) => (done = r));
    await press("Ask");
    await type("First and more");
    await act(async () => done(json({ id: "c1" })));
    await settle();
    expect(openChat).toHaveBeenCalledWith("c1", "First");
    expect(host.querySelector("textarea")!.value).toBe("First and more");
  });
});

describe("what \"To do\" numbers", () => {
  const many = (n: number, over: (i: number) => Partial<Fact>) => Array.from({ length: n }, (_, i) => fact({ sessions: [], ...over(i) }));
  const item = (reason: string, n: number, more: Partial<Fact> = {}) =>
    many(n, (i) => ({ kind: "work_item", reasons: [reason], key: `${reason}${more.started ? "s" : ""}${i}`, title: `Item ${i}`, ...more }));
  const copies = many(5, (i) => ({ kind: "working_copy", reasons: ["uncommitted"], key: `c${i}`, folder: `repo-${i}`, title: "" }));
  const mix = [...copies, ...item("open", 95), ...item("in_progress", 13), ...item("open", 1, { started: [{ session: "x" }] })];
  const folds = () => [...host.querySelectorAll<HTMLDetailsElement>("details.asstmain-fold")];
  const rowsOf = (d: Element) => d.querySelectorAll("li").length;

  it("folds the items not started and the working copies, and counts the latter once", async () => {
    await mount(view({ facts: mix, messages: [{ id: "m1", kind: "summary", at, facts: [], more: 0 }] }));
    expect(button("To do").textContent).toContain("15");
    await press("To do");
    expect(folds().map((d) => [d.querySelector("summary")!.textContent, rowsOf(d), d.open])).toEqual([
      ["5 working copies not cleaned up", 5, false],
      ["95 items not started", 95, false],
    ]);
    // The one with a session and those in progress stay rows.
    expect(host.querySelectorAll("section > .asstmain-list > li")).toHaveLength(14);
  });

  it("shows a single working copy as a row, and an item of an unknown state too", async () => {
    await mount(view({ facts: [copies[0]!, ...item("other", 1)] }));
    await press("To do");
    expect(folds()).toHaveLength(0);
    expect(host.querySelectorAll("section > .asstmain-list > li")).toHaveLength(2);
  });

  it("says that nothing waits when only items nobody started are named", async () => {
    const backlog = item("open", 2);
    await mount(view({ facts: backlog, messages: [{ id: "m1", kind: "summary", at, facts: backlog, more: 0 }] }));
    expect(host.textContent).toContain("Nothing is waiting for you now. There are work items nobody has started.");
    expect(button("To do").textContent).toBe("To do");
  });
});

it("says what could not be read before it says that only items nobody started wait", async () => {
  const backlog = [fact({ kind: "work_item", reasons: ["open"], key: "w", sessions: [] })];
  await mount(view({ facts: backlog, messages: [{ id: "m1", kind: "summary", at, facts: backlog, more: 0, unsure: [{ source: "sessions", reasons: ["unreadable"] }] }] }));
  expect(host.textContent).not.toContain("Nothing is waiting for you now.");
});

it("does not show a model's opening over items nobody started", async () => {
  const backlog = [fact({ kind: "work_item", reasons: ["open"], key: "w", sessions: [] })];
  const said = { state: "done", opening: "1 item is waiting.", proposals: [{ key: "w", opinion: "Start it." }] };
  await mount(view({ facts: backlog, messages: [{ id: "m1", kind: "summary", at, facts: backlog, more: 0, said }] }));
  expect(host.textContent).not.toContain("1 item is waiting.");
  expect(host.textContent).toContain("Nothing is waiting for you now.");
  expect(host.textContent).toContain("Start it.");
});
