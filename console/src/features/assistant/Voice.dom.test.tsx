// The model-written summary in the main conversation (ADR 0159 decision 5): nothing goes to a model
// before the first message was on screen, one press asks once, and a model's text is only text.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Fact, MainView, Message, Voice } from "./api.ts";

const signals: AbortSignal[] = [];
const calls: { url: string; method?: string; body: unknown }[] = [];
let main: (body: { refresh?: string }) => Response | Promise<Response>;
let message: () => Response | Promise<Response>;
let voiceNow: () => Response;
let setVoice: (body: Partial<Voice>) => Response;
let wake: Record<string, unknown>;
let setWake: (body: Record<string, unknown>) => Response;
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
vi.stubGlobal(
  "fetch",
  vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const body = init?.body ? JSON.parse(String(init.body)) : undefined;
    calls.push({ url, method: init?.method, body });
    if (url.includes("api/assistant/main")) return main(body);
    if (url.includes("api/assistant/messages/")) {
      signals.push(init!.signal!);
      return Promise.race([message(), new Promise<never>((_, no) => init!.signal!.addEventListener("abort", () => no(new Error("aborted"))))]);
    }
    if (url.includes("api/assistant/wake")) return init?.method === "POST" ? setWake(body) : json(wake);
    if (url.includes("api/assistant/voice")) return init?.method === "POST" ? setVoice(body) : voiceNow();
    return json({});
  }),
);
// The first message is below the screen until `below` is false.
let below = false;
Object.defineProperty(HTMLElement.prototype, "clientHeight", { configurable: true, get: () => 100 });
// The line that names the destination is above the pane while this is true.
let above = false;
HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
  if (above && this.tagName === "LI" && this.textContent?.includes("Sent to:")) return { top: -50, bottom: -20 } as DOMRect;
  return { top: 0, bottom: this.dataset.msg === "first" && below ? 500 : 100 } as DOMRect;
};
Element.prototype.scrollIntoView = () => {};

const { AssistantMain } = await import("./AssistantMain.tsx");
const { VoiceSettings } = await import("./VoiceSettings.tsx");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { useSettingsUI } = await import("../settings/store.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { setFoldScope } = await import("../../lib/foldStore.ts");
const { useNotificationStore, openNotificationTarget, markPressed } = await import("../notifications/store.ts");
const { destinationShown } = await import("../notifications/read.ts");
const { openAssistantMain } = await import("./open.ts");
const { setLocale } = await import("../../lib/i18n/index.ts");

const at = "2026-12-29T00:00:00Z";
const to = { kind: "claude", route: "anthropic-subscription" };
const pr: Fact = {
  key: "pull_request:github:acme/web#7", version: "1", kind: "pull_request", reasons: ["checks_failed"], title: "Fix login",
  provider: "github", item: "acme/web#7", url: "https://github.com/acme/web/pull/7", since: at, observedAt: at, seen: "now",
};
const summary = (over: Partial<Message> = {}): Message => ({ id: "m1", kind: "summary", at, facts: [pr], more: 0, ...over });
const view = (voice: Partial<Voice> | undefined, messages = [summary()], over: Partial<MainView> = {}): MainView => ({
  workspace: "read", collectedAt: at, facts: [pr], sources: [], messages, readTo: "",
  voice: voice && { to, seen: true, off: false, extracts: true, ...voice }, ...over,
});

let root: Root;
let host: HTMLDivElement;
const settle = async () => {
  for (let i = 0; i < 5; i++) await act(async () => await new Promise((r) => setTimeout(r, 0)));
};
const show = async (el: React.ReactNode) => {
  await act(async () => root.render(<ToastProvider>{el}</ToastProvider>));
  await settle();
};
const button = (text: string) => [...document.querySelectorAll("button")].find((b) => b.textContent?.includes(text));
const press = async (text: string) => {
  await act(async () => button(text)!.click());
  await settle();
};
const posted = (part: string) => calls.filter((c) => c.url.includes(part) && c.method === "POST").map((c) => c.body);
/** Lets one poll pass. */
const poll = async () => {
  await act(async () => await vi.advanceTimersByTimeAsync(3000));
};

beforeEach(() => {
  setLocale("en");
  localStorage.clear();
  calls.length = 0;
  signals.length = 0;
  below = false;
  above = false;
  message = () => json({});
  voiceNow = () => json({ to, seen: true, off: false, extracts: true });
  setVoice = (b) => json({ to, seen: true, off: !!b.off, extracts: b.extracts ?? true });
  useWorkspaceStore.setState({ state: "running" });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.useRealTimers();
  setLocale("ja");
});

describe("the first message", () => {
  it("says where the text goes, and is recorded once it was on screen", async () => {
    main = () => json(view({ seen: false }));
    below = true;
    await show(<AssistantMain />);
    expect(host.textContent).toContain("Sent to: Anthropic (Claude subscription)");
    expect(posted("voice")).toEqual([]);
    expect(button("New summary")).toBeUndefined();
    below = false;
    await act(async () => document.querySelector(".asstmain-body")!.dispatchEvent(new Event("scroll")));
    await settle();
    expect(posted("voice")).toEqual([{ seen: to }]);
    expect(host.textContent).toContain("Sent to: Anthropic"); // it stays to be read
    expect(button("New summary")).toBeTruthy();
    await act(async () => document.querySelector(".asstmain-body")!.dispatchEvent(new Event("scroll")));
    await settle();
    expect(posted("voice")).toHaveLength(1);
    expect(posted("assistant/read")).toEqual([{ id: "m1" }]); // it is no message of the record
  });

  it("is not shown by its end alone", async () => {
    main = () => json(view({ seen: false }));
    above = true;
    await show(<AssistantMain />);
    expect(posted("voice")).toEqual([]);
    above = false;
    await act(async () => document.querySelector(".asstmain-body")!.dispatchEvent(new Event("scroll")));
    await settle();
    expect(posted("voice")).toEqual([{ seen: to }]);
  });

  it("is not shown while something lies over the destination alone", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    main = () => json(view({ seen: false }));
    let veiled = true;
    let line: Node | null = null;
    Range.prototype.getClientRects = function (this: Range) {
      line = this.startContainer;
      return [{ left: 10, right: 90, top: 0, bottom: 10 }] as unknown as DOMRectList;
    };
    // Points of a line come right after its boxes; the pane's own point is in the middle, and free.
    document.elementFromPoint = (x) =>
      Number.isNaN(x) ? document.querySelector(".asstmain-body") : veiled && x < 30 && line?.textContent?.includes("Sent to:") ? document.body : (line as Element);
    try {
      await show(<AssistantMain />);
      expect(posted("voice")).toEqual([]);
      veiled = false;
      await act(async () => await vi.advanceTimersByTimeAsync(500));
      await settle();
      expect(posted("voice")).toEqual([{ seen: to }]);
    } finally {
      delete (Range.prototype as { getClientRects?: unknown }).getClientRects;
      delete (document as { elementFromPoint?: unknown }).elementFromPoint;
    }
  });

  it("is reported again when the destination was not known at the first time", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    main = () => json(view({ seen: false }));
    setVoice = () => json({ checking: true, seen: false, off: false, extracts: true });
    voiceNow = () => json({ to, seen: false, off: false, extracts: true });
    await show(<AssistantMain />);
    expect(posted("voice")).toHaveLength(1);
    setVoice = () => json({ to, seen: true, off: false, extracts: true });
    await poll();
    await settle();
    expect(posted("voice")).toEqual([{ seen: to }, { seen: to }]);
    expect(button("New summary")).toBeTruthy();
  });

  it("follows the destination through changes in another tab", async () => {
    const back = async () => {
      await act(async () => document.dispatchEvent(new Event("visibilitychange")));
      await settle();
    };
    main = () => json(view({ seen: false }));
    await show(<AssistantMain />);
    main = () => json(view({ to: { kind: "claude", route: "bedrock" }, seen: true }));
    await back();
    expect(host.textContent).not.toContain("Sent to:");
    main = () => json(view({ seen: false }));
    await back();
    expect(posted("voice")).toEqual([{ seen: to }, { seen: to }]);
    await back(); // it was recorded, and lost again to another tab
    expect(posted("voice")).toHaveLength(3);
  });

  it("is reported once, whatever the answer says", async () => {
    main = () => json(view({ seen: false }));
    setVoice = () => json({ to: { ...to }, seen: false, off: false, extracts: true });
    await show(<AssistantMain />);
    await settle();
    expect(posted("voice")).toHaveLength(1);
  });

  it("stands before what is unread, or at the end", async () => {
    main = () => json(view({ seen: false }, [summary(), summary({ id: "m2" })], { readTo: "m1" }));
    await show(<AssistantMain />);
    const order = () => [...document.querySelectorAll<HTMLElement>("[data-msg]")].map((e) => e.dataset.msg);
    expect(order()).toEqual(["m1", "first", "m2"]);
    await act(async () => root.unmount());
    root = createRoot(host);
    main = () => json(view({ seen: false }, [summary(), summary({ id: "m2" })], { readTo: "m2" }));
    await show(<AssistantMain />);
    expect(order()).toEqual(["m1", "m2", "first"]);
  });

  it("is told again when it could not be recorded", async () => {
    main = () => json(view({ seen: false }));
    setVoice = () => json({ error: { code: "x", message: "x" } }, 500);
    await show(<AssistantMain />);
    expect(posted("voice")).toHaveLength(1);
    await act(async () => document.querySelector(".asstmain-body")!.dispatchEvent(new Event("scroll")));
    await settle();
    expect(posted("voice")).toHaveLength(2);
    expect(button("New summary")).toBeUndefined();
  });

  it("has a button to stop and one for the settings", async () => {
    main = () => json(view({ seen: false }));
    await show(<AssistantMain />);
    await press("Pause what it writes");
    expect(posted("voice").at(-1)).toEqual({ off: true });
    expect(host.textContent).toContain("What it writes by itself is paused.");
    await press("Resume");
    expect(posted("voice").at(-1)).toEqual({ off: false });
    await press("Settings");
    expect(useSettingsUI.getState().settingsOpen).toBeTruthy();
  });

  it("does not show without a destination, with an older Agent, or in a stopped workspace", async () => {
    for (const v of [view({ to: undefined, seen: false }), view(undefined), view({ seen: false }, undefined, { workspace: "stopped" })]) {
      main = () => json(v);
      await act(async () => root.unmount());
      root = createRoot(host);
      await show(<AssistantMain />);
      expect(host.textContent).not.toContain("Sent to:");
      expect(button("New summary")).toBeUndefined();
    }
    expect(posted("voice")).toEqual([]);
  });

  it("appears when the destination was found out", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    main = () => json(view({ to: undefined, checking: true, seen: false }));
    voiceNow = () => json({ to: { kind: "claude", route: "bedrock" }, seen: false, off: false, extracts: true });
    setVoice = () => json({ to: { kind: "claude", route: "bedrock" }, seen: true, off: false, extracts: true });
    await show(<AssistantMain />);
    expect(host.textContent).not.toContain("Sent to:");
    await poll();
    await settle();
    expect(host.textContent).toContain("Sent to: Amazon Web Services");
    expect(posted("voice")).toEqual([{ seen: { kind: "claude", route: "bedrock" } }]);
  });
});

describe("a summary of a model's", () => {
  const said = { state: "done", opening: "One <b>thing</b> waits.", proposals: [{ key: pr.key, opinion: "I would look at the log.", result: "CI is green.", prompt: "The lint step fails." }] };
  const offer = {
    offer: { key: pr.key, version: "1", folder: "web", whole: true, launch: { from: "s1", dir: "/r/web", kind: "claude", driver: "managed", route: "anthropic-subscription", asks: false } },
    audience: [],
  };

  it("shows its opinion as text and adds its advice to the prompt", async () => {
    main = () => json(view({}, [summary({ said })], { offers: [offer] }));
    await show(<AssistantMain />);
    expect(host.textContent).toContain("One <b>thing</b> waits.");
    expect(host.textContent).toContain("I would look at the log.");
    expect(host.textContent).toContain("Once done: CI is green.");
    expect(host.querySelector(".asstmain-prompt")!.textContent).toMatch(/pull\/7[\s\S]*check first:\nThe lint step fails\./);
  });

  it("keeps its advice out when the fact is another occurrence now", async () => {
    main = () => json(view({}, [summary({ said })], { facts: [{ ...pr, version: "2" }], offers: [{ ...offer, offer: { ...offer.offer, version: "2" } }] }));
    await show(<AssistantMain />);
    expect(host.querySelector(".asstmain-prompt")!.textContent).not.toContain("lint");
  });

  it("is followed while it is being written, and is read only then", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    main = () => json(view({}, [summary({ said: { state: "writing" } })]));
    message = () => json(summary({ said: { state: "writing" } }));
    await show(<AssistantMain />);
    expect(host.textContent).toContain("Writing the summary…");
    expect(button("New summary")!.disabled).toBe(true);
    await poll();
    expect(host.textContent).toContain("Writing the summary…");
    expect(posted("assistant/read")).toEqual([]);
    message = () => json(summary({ said }));
    await poll();
    await settle();
    expect(host.textContent).toContain("I would look at the log.");
    expect(button("New summary")!.disabled).toBe(false);
    expect(posted("assistant/read")).toEqual([{ id: "m1" }]);
    const n = calls.length;
    await poll();
    expect(calls).toHaveLength(n);
    expect(posted("assistant/main")).toHaveLength(1);
  });

  it("is followed no longer when the Agent does not know it, or does not answer", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    main = () => json(view({}, [summary({ said: { state: "writing" } })]));
    message = () => new Response("404 page not found", { status: 404 });
    await show(<AssistantMain />);
    await poll();
    await settle();
    await poll(); // the conversation says "writing" still
    await settle();
    expect(posted("assistant/main")).toHaveLength(2);
    expect(button("New summary")!.disabled).toBe(false);
    expect(host.textContent).toContain("so it has fixed wording");
    expect(posted("assistant/read")).toEqual([]); // the Agent may still write it
    await press("New summary"); // refused while it does
    await press("New summary");
    const ids = (posted("assistant/main") as { refresh?: string }[]).flatMap((b) => b.refresh ?? []);
    expect(ids).toHaveLength(2);
    expect(ids[1]).toBe(ids[0]);

    await act(async () => root.unmount());
    root = createRoot(host);
    main = () => json(view({}, [summary({ said: { state: "writing" } })]));
    message = () => json({ error: { code: "x", message: "x" } }, 502);
    await show(<AssistantMain />);
    for (let i = 0; i < 100; i++) await poll();
    expect(button("New summary")!.disabled).toBe(false);
    const n = calls.length;
    await poll();
    expect(calls).toHaveLength(n);
  });

  it("is asked for again when an answer never comes", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    main = () => json(view({}, [summary({ said: { state: "writing" } })]));
    message = () => new Promise<Response>(() => {});
    await show(<AssistantMain />);
    await poll();
    message = () => json(summary({ said }));
    expect(signals[0].aborted).toBe(false);
    await act(async () => await vi.advanceTimersByTimeAsync(10_000));
    expect(signals[0].aborted).toBe(true);
    await poll();
    await settle();
    expect(host.textContent).toContain("I would look at the log.");
  });

  it("falls back to the fixed wording", async () => {
    main = () => json(view({}, [summary({ said: { state: "failed" } })]));
    await show(<AssistantMain />);
    expect(host.textContent).toContain("so it has fixed wording");
    expect(host.textContent).toContain("Fix login");
  });
});

describe("New summary", () => {
  const presses = () => (posted("assistant/main") as { refresh?: string }[]).map((b) => b.refresh).filter(Boolean);

  it("sends the same press until its outcome is known", async () => {
    main = (b) => (b.refresh ? json({ error: { code: "x", message: "x" } }, 502) : json(view({})));
    await show(<AssistantMain />);
    await press("New summary");
    await press("New summary");
    expect(presses()).toHaveLength(2);
    expect(presses()[0]).toBe(presses()[1]);
    main = (b) => json(view({}, [summary(), summary({ id: "m2", press: b.refresh })]));
    await press("New summary");
    await press("New summary");
    expect(presses()[2]).toBe(presses()[0]);
    expect(presses()[3]).not.toBe(presses()[0]);
  });

  it("knows a press whose answer was lost by its message", async () => {
    let sent = "";
    main = (b) => {
      if (b.refresh) sent = b.refresh;
      return b.refresh ? json({ error: { code: "x", message: "x" } }, 502) : json(view({}, [summary({ press: sent })]));
    };
    await show(<AssistantMain />);
    await press("New summary");
    await act(async () => document.dispatchEvent(new Event("visibilitychange")));
    await settle();
    await press("New summary");
    expect(new Set(presses()).size).toBe(2);
  });

  it("keeps a press that came while another summary was being written", async () => {
    main = () => json(view({}));
    await show(<AssistantMain />);
    main = () => json(view({}, [summary({ said: { state: "writing" } })]));
    await press("New summary");
    expect(presses()).toHaveLength(1);
    main = () => json(view({})); // that one is done
    await act(async () => document.dispatchEvent(new Event("visibilitychange")));
    await settle();
    expect(presses()).toHaveLength(2);
    expect(presses()[1]).toBe(presses()[0]);
    await press("New summary"); // the last was answered without a message of its own and with none being written
    expect(presses()[2]).not.toBe(presses()[0]);
  });

  it("is sent after a summary that was followed no longer, once that has ended", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    main = () => json(view({}));
    await show(<AssistantMain />);
    main = () => json(view({}, [summary({ said: { state: "writing" } })]));
    message = () => json({ error: { code: "x", message: "x" } }, 404);
    await press("New summary");
    await poll();
    await settle();
    expect(presses()).toHaveLength(1);
    main = (b) => json(view({}, [summary({ said: { state: "done", opening: "Done." } }), ...(b.refresh ? [summary({ id: "m2", press: b.refresh })] : [])]));
    await act(async () => document.dispatchEvent(new Event("visibilitychange")));
    await settle();
    expect(presses()).toHaveLength(2);
    expect(presses()[1]).toBe(presses()[0]);
  });

  it("is not sent as another tenant's", async () => {
    main = () => json(view({}));
    await show(<AssistantMain />);
    calls.length = 0;
    await act(async () => {
      setFoldScope({ tenant: "other" }); // changed, and not drawn yet
      button("New summary")!.click();
      expect(calls).toEqual([]);
    });
    await settle();
    expect(presses()).toEqual([]);
    setFoldScope({ tenant: "" });
  });

  it("works while the daily summary is paused", async () => {
    main = () => json(view({ off: true }));
    await show(<AssistantMain />);
    expect(host.textContent).toContain("What it writes by itself is paused.");
    expect(button("New summary")!.disabled).toBe(false);
    await press("Resume");
    expect(posted("voice")).toEqual([{ off: false }]);
    expect(host.textContent).not.toContain("is paused");
  });
});

describe("the settings", () => {
  it("change one thing at a time and show what was stored", async () => {
    await show(<VoiceSettings />);
    expect(host.textContent).toContain("Sent to: Anthropic (Claude subscription)");
    const offs = [...host.querySelectorAll("button")].filter((b) => b.textContent === "Off");
    await act(async () => offs[1].click());
    await settle();
    expect(posted("voice")).toEqual([{ extracts: false }]);
    await act(async () => offs[0].click());
    await settle();
    expect(posted("voice")[1]).toEqual({ off: true });
  });

  it("say why they cannot be changed", async () => {
    useWorkspaceStore.setState({ state: "stopped" });
    await show(<VoiceSettings />);
    expect(host.textContent).toContain("while the workspace is running");
    // The Control Plane's switches alone, which a stopped workspace does not hold.
    expect(calls.map((c) => c.url.replace(/^.*api\//, ""))).toEqual(["assistant/wake"]);
    voiceNow = () => json({ error: { code: "x", message: "x" } }, 500);
    await act(async () => useWorkspaceStore.setState({ state: "running" }));
    await settle();
    expect(host.textContent).toContain("could not be read");
  });
});

describe("messages during the day", () => {
  const day = { terms: 2, limit: 5, quiet: { from: 22, to: 8 } };

  it("shows the first message again to a member who saw the one before, and records which", async () => {
    main = () => json(view({ ...day, seen: true, shown: 0 }));
    setVoice = () => json({ to, seen: true, off: false, extracts: true, ...day, shown: 2 });
    await show(<AssistantMain />);
    expect(host.textContent).toContain("at most 5 a day, none from 22:00 to 08:00");
    expect(posted("voice")).toEqual([{ seen: to, terms: 3 }]);
  });

  it("does not show it once more", async () => {
    main = () => json(view({ ...day, shown: 2 }));
    await show(<AssistantMain />);
    expect(host.textContent).not.toContain("at most 5 a day");
    expect(posted("voice")).toEqual([]);
  });

  it("promises nothing that an older Agent does not do", async () => {
    main = () => json(view({ seen: false }));
    await show(<AssistantMain />);
    expect(host.textContent).toContain("Nothing else is called.");
    expect(host.textContent).not.toContain("at most");
    expect(posted("voice")).toEqual([{ seen: to }]);
  });

  it("leaves the hours out when there are none", async () => {
    main = () => json(view({ ...day, seen: false, quiet: { from: 0, to: 0 } }));
    setVoice = () => json({ to, seen: true, off: false, extracts: true, ...day, shown: 2, quiet: { from: 0, to: 0 } });
    await show(<AssistantMain />);
    expect(host.textContent).toContain("(at most 5 a day)");
  });

  it("words a message in fixed wording as news", async () => {
    main = () => json(view({ ...day, shown: 2 }, [summary({ kind: "day" })]));
    await show(<AssistantMain />);
    expect(host.textContent).toContain("1 thing happened that you may want to know.");
  });

  it("tells a member without a model of the messages in fixed wording", async () => {
    main = () => json(view({ ...day, to: undefined, seen: false, shown: 0 }));
    setVoice = () => json({ seen: false, off: false, extracts: true, ...day, shown: 2 });
    await show(<AssistantMain />);
    expect(host.textContent).toContain("nothing is sent");
    expect(host.textContent).toContain("A summary at 08:00 while the workspace runs, and at most 5 messages a day, none from 22:00 to 08:00.");
    expect(host.textContent).not.toContain("Sent to:");
    expect(posted("voice")).toEqual([{ terms: 3 }]);
    main = () => json(view({ ...day, seen: false, shown: 0 })); // a model can be used now
    setVoice = () => json({ to, seen: true, off: false, extracts: true, ...day, shown: 2 });
    await act(async () => document.dispatchEvent(new Event("visibilitychange")));
    await settle();
    expect(host.textContent).toContain("at 08:00 while the workspace runs, or else when you first open this view");
    expect(host.textContent).toContain("Sent to: Anthropic");
    expect(posted("voice")[1]).toEqual({ seen: to, terms: 3 });
  });

  it("does not take a destination that is being found out for none", async () => {
    main = () => json(view({ ...day, to: undefined, checking: true, seen: false, shown: 0 }));
    await show(<AssistantMain />);
    expect(host.textContent).not.toContain("nothing is sent");
    expect(posted("voice")).toEqual([]);
  });

  describe("their notification", () => {
    const notice = (id: string) => ({ id: `agent:${id}`, seq: 1, seen: false, kind: "assistant-message", target: { type: "assistant", id: "" }, payload: {} }) as never;
    const marked = () => (posted("notifications/seen") as { eventIds: string[] }[]).flatMap((b) => b.eventIds);
    const pane = { content: { kind: "assistant" } } as never;
    afterEach(() => useNotificationStore.setState({ items: [] }));

    it("loads the message, and is read once that was on screen", async () => {
      main = () => json(view({ ...day, shown: 2 }));
      await show(<AssistantMain />);
      main = () => json(view({ ...day, shown: 2 }, [summary(), summary({ id: "d1", kind: "day" })]));
      await act(async () => useNotificationStore.setState({ items: [notice("d1")] }));
      await settle();
      expect(host.textContent).toContain("1 thing happened");
      expect(marked()).toEqual(["agent:d1"]);
    });

    it("stays unread and is announced while \u201cTo do\u201d is shown, and its press goes to the conversation", async () => {
      main = () => json(view({ ...day, shown: 2 }));
      await show(<AssistantMain />);
      await press("To do");
      main = () => json(view({ ...day, shown: 2 }, [summary(), summary({ id: "d7", kind: "day" })]));
      await act(async () => useNotificationStore.setState({ items: [notice("d7")] }));
      await settle();
      expect(marked()).toEqual([]);
      expect(destinationShown(notice("d7"), pane, [])).toBe(false);
      expect(host.textContent).not.toContain("1 thing happened");
      const went = vi.spyOn(Element.prototype, "scrollIntoView");
      await act(async () => void openNotificationTarget(notice("d7"), false));
      await settle();
      expect((went.mock.contexts.at(-1) as HTMLElement).dataset.msg).toBe("d7");
      expect(marked()).toEqual(["agent:d7"]);
      expect(destinationShown(notice("d7"), pane, [])).toBe(true);
    });

    it("asks for no summary by itself, and the member's opening does", async () => {
      main = () => json(view({ ...day, shown: 2 }));
      await show(<AssistantMain />);
      await act(async () => useNotificationStore.setState({ items: [notice("d3")] }));
      await settle();
      expect(posted("assistant/main")).toEqual([{}, { refresh: "look" }]);
      await act(async () => openAssistantMain());
      await settle();
      expect(posted("assistant/main")).toEqual([{}, { refresh: "look" }, {}]);
    });

    it("does not take the place of a load of the member's", async () => {
      main = () => json(view({ ...day, shown: 2 }));
      await show(<AssistantMain />);
      let answer: (r: Response) => void = () => {};
      main = (b) => (b.refresh ? new Promise<Response>((r) => (answer = r)) : json(view({ ...day, shown: 2 })));
      await press("New summary");
      await act(async () => useNotificationStore.setState({ items: [notice("d4")] }));
      await settle();
      expect(posted("assistant/main")).toHaveLength(2);
      answer(json(view({ ...day, shown: 2 }, [summary({ id: "n1" })])));
      await settle();
      expect(posted("assistant/main")[2]).toEqual({ refresh: "look" });
    });

    it("is not read by its press, and goes when its message is there no longer", async () => {
      useNotificationStore.setState({ items: [notice("d5")] });
      markPressed(notice("d5"));
      main = () => json(view({ ...day, shown: 2 }, [], { workspace: "stopped" }));
      await show(<AssistantMain />);
      expect(marked()).toEqual([]);
      main = () => json(view({ ...day, shown: 2 }));
      await act(async () => document.dispatchEvent(new Event("visibilitychange")));
      await settle();
      expect(marked()).toEqual(["agent:d5"]);
    });

    it("that comes after its message was read is read at once", async () => {
      main = () => json(view({ ...day, shown: 2 }, [summary({ id: "d1", kind: "day" })]));
      await show(<AssistantMain />);
      await act(async () => useNotificationStore.setState({ items: [notice("d1")] }));
      await settle();
      expect(marked()).toEqual(["agent:d1"]);
    });
  });

  it("finds a message that has no notification of the Assistant's", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    main = () => json(view({ ...day, shown: 2 }));
    voiceNow = () => json({ to, seen: true, off: false, extracts: true, ...day, shown: 2, latest: "m1" });
    await show(<AssistantMain />);
    const minute = async () => {
      await act(async () => await vi.advanceTimersByTimeAsync(60_000));
      await settle();
    };
    await minute();
    expect(posted("assistant/main")).toHaveLength(1);
    voiceNow = () => json({ to, seen: true, off: false, extracts: true, ...day, shown: 2, latest: "d9" });
    main = () => json(view({ ...day, shown: 2 }, [summary(), summary({ id: "d9", kind: "day" })]));
    await minute();
    expect(posted("assistant/main")).toEqual([{}, { refresh: "look" }]);
    expect(host.textContent).toContain("1 thing happened");
    await minute();
    expect(posted("assistant/main")).toHaveLength(2);
  });

  it("keeps the conversation when a look fails, and looks again", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    main = () => json(view({ ...day, shown: 2 }));
    voiceNow = () => json({ to, seen: true, off: false, extracts: true, ...day, shown: 2, latest: "d8" });
    await show(<AssistantMain />);
    main = () => json(view(undefined, undefined, { workspace: "failed", messages: undefined }));
    for (let i = 0; i < 2; i++) {
      await act(async () => await vi.advanceTimersByTimeAsync(60_000));
      await settle();
    }
    expect(posted("assistant/main")).toEqual([{}, { refresh: "look" }, { refresh: "look" }]);
    expect(host.textContent).toContain("Fix login");
  });

  it("names the limit of today when that is another one", async () => {
    main = () => json(view({ ...day, limit: 1, today: 5, seen: false, shown: 0 }));
    setVoice = () => json({ to, seen: true, off: false, extracts: true, ...day, limit: 1, today: 5, shown: 2 });
    await show(<AssistantMain />);
    expect(host.textContent).toContain("(at most 1 a day, 5 today, none from 22:00 to 08:00)");
  });

  it("says when an older Agent did not keep the limit", async () => {
    voiceNow = () => json({ to, seen: true, off: false, extracts: true, ...day, shown: 2 });
    setVoice = () => json({ to, seen: true, off: false, extracts: true });
    await show(<VoiceSettings />);
    const el = host.querySelectorAll("select")[0];
    await act(async () => {
      el.selectedIndex = 0;
      el.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await settle();
    expect(document.body.textContent).toContain("could not be saved");
  });

  it("changes the limit and the hours in the settings", async () => {
    voiceNow = () => json({ to, seen: true, off: false, extracts: true, ...day, shown: 2 });
    setVoice = (b) => json({ to, seen: true, off: false, extracts: true, ...day, shown: 2, ...b });
    await show(<VoiceSettings />);
    const pick = async (n: number, v: string) => {
      const el = host.querySelectorAll("select")[n];
      const option = [...el.options].findIndex((o) => o.textContent === v);
      await act(async () => {
        el.selectedIndex = option;
        el.dispatchEvent(new Event("change", { bubbles: true }));
      });
      await settle();
    };
    await pick(0, "None");
    await pick(1, "21:00");
    expect(posted("voice")).toEqual([{ limit: 0 }, { quiet: { from: 21, to: 8 } }]);
  });

  it("changes the hour of the daily summary, and names it", async () => {
    voiceNow = () => json({ to, seen: true, off: false, extracts: true, ...day, shown: 2, hour: 8 });
    setVoice = (b) => json({ to, seen: true, off: false, extracts: true, ...day, shown: 2, hour: 8, ...b });
    await show(<VoiceSettings />);
    const el = host.querySelector<HTMLSelectElement>('[data-settings-item="assistant.summary-hour"] select')!;
    await act(async () => {
      el.selectedIndex = 6;
      el.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await settle();
    expect(posted("voice")).toEqual([{ hour: 6 }]);
    expect(host.textContent).toContain("written at 06:00 in your time zone");
    expect(document.body.textContent).not.toContain("could not be saved");
  });

  it("offers no hour with an Agent where it cannot be chosen", async () => {
    voiceNow = () => json({ to, seen: true, off: false, extracts: true, ...day, shown: 2 });
    await show(<VoiceSettings />);
    expect(host.querySelector('[data-settings-item="assistant.summary-hour"]')).toBeNull();
    expect(host.textContent).toContain("written at 08:00 in your time zone");
  });

  it("names the chosen hour in the first message", async () => {
    main = () => json(view({ ...day, seen: false, shown: 0, hour: 17 }));
    setVoice = () => json({ to, seen: true, off: false, extracts: true, ...day, shown: 2, hour: 17 });
    await show(<AssistantMain />);
    expect(host.textContent).toContain("at 17:00 while the workspace runs");
  });
});

describe("the start of a stopped workspace", () => {
  const day = { terms: 2, shown: 2, limit: 5, quiet: { from: 22, to: 8 }, hour: 8 };
  const row = (id: string) => host.querySelector(`[data-settings-item="${id}"]`);
  const switchOf = async (id: string, label: string) => {
    await act(async () => [...row(id)!.querySelectorAll("button")].find((b) => b.textContent === label)!.click());
    await settle();
  };
  beforeEach(() => {
    wake = { available: true, held: true, wake: false, paused: false };
    setWake = (b) => json({ ...wake, ...b });
    voiceNow = () => json({ to, seen: true, off: false, extracts: true, ...day, canStart: true });
  });

  it("is allowed from the running workspace", async () => {
    await show(<VoiceSettings />);
    await switchOf("assistant.wake", "On");
    expect(posted("assistant/wake")).toEqual([{ wake: true }]);
  });

  it("is not offered with an Agent or a deployment without it", async () => {
    voiceNow = () => json({ to, seen: true, off: false, extracts: true, ...day });
    await show(<VoiceSettings />);
    expect(row("assistant.wake")).toBeNull();
    voiceNow = () => json({ to, seen: true, off: false, extracts: true, ...day, canStart: true });
    wake = { ...wake, available: false };
    await act(async () => useWorkspaceStore.setState({ state: "stopped" }));
    await settle();
    expect(row("assistant.wake")).toBeNull();
  });

  it("pauses and withdraws while the workspace is stopped", async () => {
    wake = { ...wake, wake: true };
    useWorkspaceStore.setState({ state: "stopped" });
    await show(<VoiceSettings />);
    await switchOf("assistant.writes", "Off");
    await switchOf("assistant.wake", "Off");
    expect(posted("assistant/wake")).toEqual([{ paused: true }, { wake: false }]);
  });

  it("says why it was refused", async () => {
    setWake = () => json({ error: { code: "assistant_wake_not_told", message: "x" } }, 409);
    await show(<VoiceSettings />);
    await switchOf("assistant.wake", "On");
    expect(document.body.textContent).toContain("Open the Assistant once first");
  });
});
