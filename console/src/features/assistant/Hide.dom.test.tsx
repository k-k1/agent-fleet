// "Later", "Not needed" and sources that are off (ADR 0159 decision 6): out of the messages and "To do",
// never without a word, and with a way back. And the button that starts a stopped workspace.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Fact, MainView } from "./api.ts";

const calls: { url: string; method?: string; body: unknown }[] = [];
let main: () => Response | Promise<Response>;
let hide: () => Response | Promise<Response>;
let setVoice: (b: { source?: { name: string; off: boolean } }) => Response;
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
vi.stubGlobal(
  "fetch",
  vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const body = init?.body ? JSON.parse(String(init.body)) : undefined;
    calls.push({ url, method: init?.method, body });
    if (url.includes("api/assistant/main")) return main();
    if (url.includes("api/assistant/hide")) return hide();
    if (url.includes("api/assistant/voice")) return init?.method === "POST" ? setVoice(body) : json(voice);
    return json({});
  }),
);
Element.prototype.scrollIntoView = () => {};

const { lapsed } = await import("./facts.ts");
const { AssistantMain } = await import("./AssistantMain.tsx");
const { VoiceSettings } = await import("./VoiceSettings.tsx");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { setLocale } = await import("../../lib/i18n/index.ts");

const at = "2026-12-29T00:00:00Z";
const fact = (over: Partial<Fact>): Fact => ({ key: "k", version: "1", kind: "session", reasons: ["question"], title: "Fix login", since: at, observedAt: at, seen: "now", ...over });
const a = fact({ key: "a" });
const b = fact({ key: "b", kind: "queue", reasons: ["waiting"], title: "Nightly" });
const sources = (off: string[]) => ["sessions", "queues"].map((name) => ({ name, off: off.includes(name) }));
const voice = { seen: true, off: false, extracts: true, terms: 2, shown: 2, limit: 5, quiet: { from: 22, to: 8 }, sources: sources([]) };
const view = (over: Partial<MainView> = {}): MainView => ({
  workspace: "read", collectedAt: at, facts: [a, b], sources: [], readTo: "", hidden: [], voice,
  messages: [{ id: "m1", kind: "summary", at, facts: [a, b], more: 0 }], ...over,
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
const button = (name: string) =>
  [...document.querySelectorAll<HTMLElement>("button, [role=tab]")].find((x) => (x.getAttribute("aria-label") ?? x.textContent ?? "").startsWith(name));
const press = async (name: string) => {
  await act(async () => button(name)!.click());
  await settle();
};
const hidden = () => calls.filter((c) => c.url.includes("assistant/hide")).map((c) => c.body);
const cards = () => [...host.querySelectorAll(".asstmain-list .asstmain-title")].map((x) => x.textContent);

beforeEach(() => {
  setLocale("en");
  localStorage.clear();
  calls.length = 0;
  main = () => json(view());
  hide = () => json({ hidden: [{ key: "a", version: "1", until: at }] });
  setVoice = (c) => json({ ...voice, sources: sources(c.source?.off ? [c.source.name] : []) });
  useWorkspaceStore.setState({ state: "running" });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  setLocale("ja");
});

describe("Later and Not needed", () => {
  it("leaves To do and its count, and can be shown again", async () => {
    await show(<AssistantMain />);
    await press("To do 2");
    await press("Later: Fix login");
    expect(hidden()).toEqual([{ key: "a", version: "1", until: "day" }]);
    expect(cards()).toEqual(["Nightly"]);
    expect(button("To do 1")).toBeTruthy();
    expect(document.activeElement?.getAttribute("role")).toBe("tabpanel"); // the button is gone
    await press("1 hidden");
    expect(cards()).toEqual(["Nightly", "Fix login"]);
    expect(host.textContent).toContain("Hidden until the next day.");
    hide = () => json({ hidden: [] });
    await press("Show again: Fix login");
    expect(hidden()[1]).toEqual({ key: "a", version: "1", until: "" });
    expect(button("To do 2")).toBeTruthy();
  });

  it("keeps the message readable without what acts on the fact", async () => {
    hide = () => json({ hidden: [{ key: "a", version: "1" }] });
    await show(<AssistantMain />);
    await press("Not needed: Fix login");
    expect(hidden()).toEqual([{ key: "a", version: "1", until: "change" }]);
    expect(host.textContent).toContain("Fix login");
    expect(host.textContent).toContain("Hidden until its state changes.");
    expect(button("Later: Fix login")).toBeUndefined();
    expect(button("Later: Nightly")).toBeTruthy();
  });

  it("says when it was not saved", async () => {
    hide = () => json({ error: { code: "x" } }, 500);
    await show(<AssistantMain />);
    await press("Later: Fix login");
    expect(document.body.textContent).toContain("could not be saved");
    expect(button("Later: Fix login")).toBeTruthy();
  });

  it("is not undone by a load that began before it", async () => {
    await show(<AssistantMain />);
    let answer!: (r: Response) => void;
    main = () => new Promise((r) => (answer = r));
    await press("Collect the present state again");
    await press("Later: Fix login");
    await act(async () => answer(json(view())));
    await settle();
    expect(button("To do 1")).toBeTruthy();
  });

  it("is not offered by an Agent that does not know it", async () => {
    main = () => json(view({ hidden: undefined }));
    await show(<AssistantMain />);
    expect(button("Later")).toBeUndefined();
  });

  it("leaves the focus of a member who went on meanwhile, and keeps it when it fails", async () => {
    await show(<AssistantMain />);
    let answer!: (r: Response) => void;
    hide = () => new Promise((r) => (answer = r));
    const later = button("Later: Fix login")!;
    later.focus();
    await press("Later: Fix login");
    await act(async () => answer(json({ error: { code: "x" } }, 500)));
    await settle();
    expect(document.activeElement).toBe(later);
    await press("Later: Fix login");
    const box = button("Collect the present state again")!;
    box.focus();
    await act(async () => answer(json({ hidden: [{ key: "a", version: "1" }] })));
    await settle();
    expect(button("Later: Fix login")).toBeUndefined();
    expect(document.activeElement).toBe(box);
  });

  it("says so in a summary that found nothing else", async () => {
    main = () => json(view({ messages: [{ id: "m1", kind: "summary", at, facts: [], more: 0, hidden: 1 }] }));
    await show(<AssistantMain />);
    expect(host.textContent).toContain("Nothing else is waiting.");
    expect(host.textContent).not.toContain("Nothing is waiting for you.");
  });

  it("does not say that nothing waits while something is hidden", async () => {
    main = () => json(view({ facts: [a], hidden: [{ key: "a", version: "1" }] }));
    await show(<AssistantMain />);
    await press("To do");
    expect(host.textContent).toContain("Nothing else is waiting.");
  });
});

describe("a source that is off", () => {
  it("is out of To do, which names it", async () => {
    main = () => json(view({ voice: { ...voice, sources: sources(["sessions"]) }, sources: [{ name: "sessions", read: false, observedAt: at }] }));
    await show(<AssistantMain />);
    expect(host.textContent).toContain("Its source is turned off in the settings.");
    await press("To do 1");
    expect(cards()).toEqual(["Nightly"]);
    expect(host.textContent).toContain("Turned off in the settings: sessions");
    expect(host.textContent).not.toContain("Not fully known");
  });

  it("is turned off in the settings, and an open view reads it", async () => {
    await show(<><VoiceSettings /><AssistantMain /></>);
    const row = [...host.querySelectorAll(".ds-row")].find((r) => r.textContent?.startsWith("Queues") || r.textContent?.startsWith("Message queues"))!;
    main = () => json(view({ voice: { ...voice, sources: sources(["queues"]) } }));
    await act(async () => [...row.querySelectorAll("button")].find((x) => x.textContent === "Off")!.click());
    await settle();
    expect(calls.filter((c) => c.url.includes("voice") && c.method === "POST").map((c) => c.body)).toEqual([{ source: { name: "queues", off: true } }]);
    expect(button("To do 1")).toBeTruthy();
    expect(document.body.textContent).not.toContain("could not be saved");
  });

  it("is out of sight at once, also beside a load that began before", async () => {
    await show(<><VoiceSettings /><AssistantMain /></>);
    let answer!: (r: Response) => void;
    main = () => new Promise((r) => (answer = r));
    await press("Collect the present state again");
    const row = [...host.querySelectorAll(".ds-row")].find((r) => r.textContent?.startsWith("Message queues"))!;
    await act(async () => [...row.querySelectorAll("button")].find((x) => x.textContent === "Off")!.click());
    await settle();
    expect(button("To do 1")).toBeTruthy();
    main = () => json(view({ workspace: "failed", messages: undefined }));
    await act(async () => answer(json(view())));
    await settle();
    expect(button("To do 1")).toBeTruthy();
  });

  it("stays so when the Agent gives no answer", async () => {
    main = () => json(view({ voice: { ...voice, sources: sources(["sessions"]) }, hidden: [{ key: "b", version: "1" }] }));
    await show(<AssistantMain />);
    main = () => json(view({ workspace: "failed", messages: undefined, voice: undefined, hidden: undefined }));
    await press("Collect the present state again");
    await press("To do");
    expect(cards()).toEqual([]);
    await press("1 hidden");
    expect((button("Show again: Nightly") as HTMLButtonElement).disabled).toBe(true);
  });

  it("counts beside a first load that began before", async () => {
    let answer!: (r: Response) => void;
    main = () => new Promise((r) => (answer = r));
    await show(<AssistantMain />);
    const { useSettingsChanged } = await import("./open.ts");
    await act(async () => useSettingsChanged.setState((s) => ({ n: s.n + 1, may: { sources: sources(["queues"]), extracts: true } })));
    await act(async () => answer(json(view())));
    await settle();
    expect(button("To do 1")).toBeTruthy();
  });

  it("keeps the sources of the newest load beside a fact that is hidden", async () => {
    const { useSettingsChanged } = await import("./open.ts");
    main = () => json(view({ voice: { ...voice, sources: sources([]) } }));
    await show(<AssistantMain />);
    await act(async () => useSettingsChanged.setState((s) => ({ n: s.n + 1, may: { sources: sources([]), extracts: true } })));
    await settle();
    main = () => json(view({ voice: { ...voice, sources: sources(["queues"]) } })); // turned off in another tab
    await press("Collect the present state again");
    expect(button("To do 1")).toBeTruthy();
    let answer!: (r: Response) => void;
    main = () => new Promise((r) => (answer = r));
    await press("Collect the present state again");
    await press("Later: Fix login");
    await act(async () => answer(json(view({ voice: { ...voice, sources: sources(["queues"]) } }))));
    await settle();
    await press("To do");
    expect(cards()).toEqual([]);
  });

  it("takes the extracts into account at once", async () => {
    const { useSettingsChanged } = await import("./open.ts");
    const pr = fact({ key: "p", kind: "pull_request", reasons: ["checks_failed"], provider: "github", item: "acme/web#7", url: "https://github.com/acme/web/pull/7" });
    const launch = { from: "s", dir: "/r", kind: "claude", driver: "tui", route: "bedrock", asks: true };
    main = () =>
      json(view({ facts: [pr], offers: [{ offer: { key: "p", version: "1", folder: "web", whole: true, launch }, audience: [] }],
        messages: [{ id: "m1", kind: "summary", at, facts: [pr], said: { state: "done", opening: "x", from: ["pull_requests", "sessions", "extracts"], proposals: [{ key: "p", prompt: "Mind the plum" }] } }] }));
    await show(<AssistantMain />);
    expect(host.textContent).toContain("Mind the plum");
    main = () => json({ error: { code: "x" } }, 500);
    await act(async () => useSettingsChanged.setState((s) => ({ n: s.n + 1, may: { sources: sources([]), extracts: false } })));
    await settle();
    expect(host.textContent).not.toContain("Mind the plum");
    expect(button("Start: acme/web#7")).toBeTruthy();
  });

  it("takes what a model added to a first prompt with it", () => {
    const v = view({ voice: { ...voice, sources: sources(["queues"]) } });
    expect(lapsed({ state: "done", from: ["queues", "sessions"] }, v)).toBe(true);
    expect(lapsed({ state: "done", from: ["sessions"] }, v)).toBe(false);
    expect(lapsed({ state: "done" }, v)).toBe(true);
    expect(lapsed({ state: "done" }, view())).toBe(false);
    expect(lapsed({ state: "done", from: ["extracts"] }, view({ voice: { ...voice, extracts: false } }))).toBe(true);
  });

  it("does not reach the view of another tenant", async () => {
    const { useSettingsChanged } = await import("./open.ts");
    const { setFoldScope } = await import("../../lib/foldStore.ts");
    await show(<VoiceSettings />);
    const n = useSettingsChanged.getState().n;
    setVoice = () => {
      setFoldScope({ user: "someone", tenant: "elsewhere" });
      return json(voice);
    };
    await act(async () => [...host.querySelectorAll<HTMLElement>(".ds-row button")].filter((x) => x.textContent === "Off").at(-1)!.click());
    await settle();
    expect(useSettingsChanged.getState().n).toBe(n);
  });

  it("says when an Agent did not keep it", async () => {
    setVoice = () => json(voice);
    await show(<VoiceSettings />);
    await act(async () => [...host.querySelectorAll<HTMLElement>(".ds-row button")].filter((x) => x.textContent === "Off").at(-1)!.click());
    await settle();
    expect(document.body.textContent).toContain("could not be saved");
  });
});

describe("a stopped workspace", () => {
  it("is started by a button alone", async () => {
    const start = vi.fn(async () => {});
    useWorkspaceStore.setState({ state: "stopped", start });
    main = () => json(view({ workspace: "stopped", messages: undefined, hidden: undefined, voice: undefined, facts: [b] }));
    await show(<AssistantMain />);
    expect(start).not.toHaveBeenCalled();
    expect(button("New summary")).toBeUndefined();
    await press("Start workspace");
    expect(start).toHaveBeenCalledTimes(1);
    for (const state of ["starting", "starting…"]) {
      await act(async () => useWorkspaceStore.setState({ state }));
      await settle();
      expect((button("Starting…") as HTMLButtonElement).disabled).toBe(true);
    }
    expect((button("Starting…") as HTMLButtonElement).disabled).toBe(true);
    main = () => json(view());
    await act(async () => useWorkspaceStore.setState({ state: "running" }));
    await settle();
    expect(button("Start workspace")).toBeUndefined();
    expect(button("To do 2")).toBeTruthy();
  });
});
