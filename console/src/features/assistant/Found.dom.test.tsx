// The member's sources on the Assistant's screen (ADR 0159 decision 7): drawn as data, sorted into
// messages and "To do", and started from only through the launch dialog with the draft's name.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Found, FoundRecord, MainView, Suggestion } from "./api.ts";
import type { LaunchOpts, LaunchResult } from "../repos/LaunchModal.tsx";
import type { SharedDraft } from "../repos/hubDraft.ts";

// The dialog itself is tested elsewhere. This one shows what it is given and launches on a press.
vi.mock("../repos/LaunchModal.tsx", () => ({
  LaunchModal: (p: { notice?: React.ReactNode; shared?: SharedDraft; launchBlocked?: boolean; onBack?(): void; onClose(): void; fromDraft?: boolean; onLaunch(o: LaunchOpts): Promise<LaunchResult> }) => (
    <div className="launch" data-from-draft={String(!!p.fromDraft)}>
      {p.notice}
      <textarea className="prompt" value={p.shared!.prompt} onChange={(e) => p.shared!.setPrompt(e.target.value)} />
      <button type="button" onClick={p.onBack}>Back</button>
      <button
        type="button"
        disabled={p.launchBlocked}
        onClick={() => void p.onLaunch({ kind: "claude", driver: "", model: "", effort: "", prompt: p.shared!.prompt, title: "", images: [], worktree: false, subdir: "", base: "", newBranch: "", useExisting: false, startMode: "normal" } as unknown as LaunchOpts)}
      >
        Start session
      </button>
    </div>
  ),
}));
vi.mock("../repos/useRepoRail.ts", () => ({ useRepoRailContext: () => ({ launchKinds: ["claude"], access: {}, claudeExpired: false, connsSettling: false }) }));
vi.mock("../projects/useSharing.ts", () => ({ useSharing: () => ({ shared: new Set<string>(), sharing: "known", checkSharing: () => {} }) }));

const calls: { url: string; method?: string; body: Record<string, unknown> | undefined }[] = [];
let main: () => MainView;
let draft: () => Response;
let create: () => Response;
let sessions: Record<string, unknown>[];
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
const refused = (code: string, status = 409) => json({ error: { code, message: code } }, status);
vi.stubGlobal(
  "fetch",
  vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const body = init?.body ? JSON.parse(String(init.body)) : undefined;
    calls.push({ url, method: init?.method, body });
    if (url.includes("api/assistant/main")) return json(main());
    if (url.includes("api/assistant/drafts")) return draft();
    if (url.includes("api/assistant/hide")) return json({ hidden: [{ key: body.key, version: body.version }] });
    if (url.includes("api/projects/launch") || url.endsWith("api/sessions")) return init?.method === "POST" ? create() : json({ sessions });
    if (url.includes("api/projects")) return json({ projects: [{ id: "p1", name: "Site", instructions: "", repos: [{ folder: "web", state: "ok" }], revision: 1, createdAt: "", updatedAt: "" }] });
    return json({});
  }),
);
Element.prototype.scrollIntoView = () => {};

const { AssistantMain } = await import("./AssistantMain.tsx");
const { clearLocalState, setTenant, setUser } = await import("../../core/api/client.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { useReposStore } = await import("../repos/store.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { readPromptHistory } = await import("../../lib/promptHistory.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { setLocale } = await import("../../lib/i18n/index.ts");

const at = "2026-12-29T00:00:00Z";
const record = (over: Partial<FoundRecord>): FoundRecord => ({ sourceId: "s", server: "mail", tool: "list", key: "k", version: "1", quote: "Meeting at 14:00", plain: { text: typeof over.quote === "string" ? over.quote : "Meeting at 14:00" }, ...over });
const suggestion = (over: Partial<Suggestion>): Suggestion => ({ ...record({}), title: "Prepare the meeting", prompt: "Draft an agenda.", top: true, ...over });
const found: Found = {
  state: "done",
  problems: [{ server: "calendar", tool: "events", status: "stopped", reason: "signin_changed" }],
  proposals: [
    suggestion({ key: "k1", sourceId: "whole", opinion: "<img src=x onerror=alert(1)>", link: "https://mail.example.com/m/1", byResult: true }),
    suggestion({ key: "k2", title: "Answer the invoice", top: false, link: "javascript:alert(1)" }),
    suggestion({ key: "k3", title: "Old one", top: false, lapsed: true, prompt: "" }),
  ],
  others: [record({ key: "k4", quote: "A newsletter" })],
};
const voice = { seen: true, off: false, extracts: true, terms: 3, shown: 3, limit: 5, quiet: { from: 22, to: 8 }, sources: [] };
const view = (over: Partial<MainView> = {}): MainView => ({
  workspace: "read", collectedAt: at, facts: [], sources: [], readTo: "", hidden: [], voice, drafts: true,
  messages: [{ id: "m1", kind: "summary", at, facts: [], found }], ...over,
});

let root: Root;
let host: HTMLDivElement;
const settle = async () => {
  for (let i = 0; i < 6; i++) await act(async () => await new Promise((r) => setTimeout(r, 0)));
};
const show = async () => {
  await act(async () => root.render(<ToastProvider><AssistantMain /></ToastProvider>));
  await settle();
};
const button = (name: string) =>
  [...document.querySelectorAll<HTMLButtonElement>("button, [role=tab]")].find((x) => (x.getAttribute("aria-label") ?? x.textContent ?? "").trim().startsWith(name));
const press = async (name: string) => {
  expect(button(name), name).toBeTruthy();
  await act(async () => button(name)!.click());
  await settle();
};
const titles = () => [...host.querySelectorAll(".asstmain-card .asstmain-title")].map((x) => x.textContent);
const text = () => document.body.textContent!;
const typeIn = async (value: string) => {
  const el = document.querySelector<HTMLTextAreaElement>("textarea.prompt")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
};
const creates = () => calls.filter((c) => c.method === "POST" && (c.url.endsWith("api/sessions") || c.url.includes("api/projects/launch")));

beforeEach(() => {
  setLocale("en");
  setUser("");
  setTenant("");
  localStorage.clear();
  calls.length = 0;
  main = () => view();
  draft = () => json({ title: "Prepare the meeting", prompt: "Draft an agenda.", quote: "{\"id\":1}", plain: { text: "Meeting at 14:00" }, version: "1" });
  create = () => json({ name: "s1" });
  sessions = [];
  useSessionsStore.setState({ sessions: [], loaded: false });
  useWorkspaceStore.setState({ state: "running" });
  useReposStore.setState({ repos: [{ name: "web", path: "/home/dev/repos/web", branch: "main" }] as never });
  useTenantStore.setState({ resolved: true, notProvisioned: false });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  setLocale("ja");
});

describe("what the sources gave", () => {
  it("is drawn as text, links only http(s) with the host, and the rest stands in To do", async () => {
    await show();
    expect(titles()).toEqual(["Prepare the meeting"]);
    expect(host.querySelector("img")).toBeNull();
    expect(text()).toContain("<img src=x onerror=alert(1)>");
    expect([...host.querySelectorAll("a.asstmain-link")].map((a) => [a.getAttribute("href"), a.textContent])).toEqual([["https://mail.example.com/m/1", "Open at mail.example.com"]]);
    expect(text()).toContain("calendar · events: the sign-in changed");
    expect(text()).toContain("“Not needed” holds only while the whole result stays the same.");
    expect(text()).toContain("1 suggestion no longer holds");
    expect(text()).toContain("1 more from your sources in “To do”");
    expect(text()).toContain("1 other");
    expect(text()).toContain("Here is what your sources gave.");
    await press("To do 2");
    expect(titles()).toEqual(["Prepare the meeting", "Answer the invoice"]);
    expect(text()).toContain("A newsletter");
    expect(host.querySelectorAll("a.asstmain-link")).toHaveLength(1);
    expect(text()).not.toContain("Old one");
  });

  it.each([
    ["a Control Plane that relays no draft", { drafts: undefined }],
    ["an Agent that reads no source", { messages: [{ id: "m1", kind: "summary", at, facts: [] }] }],
  ])("is left out with %s", async (_, over) => {
    main = () => view(over);
    await show();
    expect(titles()).toEqual([]);
    expect(text()).toContain("Nothing is waiting for you.");
    expect(button("To do")!.textContent).not.toMatch(/[1-9]/);
  });

  it("does not say that nothing waits when a source was not read", async () => {
    main = () => view({ messages: [{ id: "m1", kind: "summary", at, facts: [], found: { state: "done", problems: found.problems } }] });
    await show();
    expect(text()).toContain("In what could be checked");
    await press("To do");
    expect(text()).toContain("In what could be checked, nothing is waiting.");
    expect(text()).toContain("calendar · events: the sign-in changed");
  });

  it("is hidden from the message and To do alike, and comes back", async () => {
    await show();
    await press("Later: Prepare the meeting");
    expect(titles()).toEqual([]);
    expect(button("To do 1")).toBeTruthy();
    // As another tab or a reload is answered.
    main = () => view({ hidden: [{ key: "k1", version: "1" }, { key: "k4", version: "1" }] });
    await press("Collect the present state again");
    expect(titles()).toEqual([]);
    await press("To do 1");
    expect(titles()).toEqual(["Answer the invoice"]);
    await press("2 hidden");
    expect(text()).toContain("A newsletter");
    await press("Show again: mail");
    expect(calls.filter((c) => c.url.includes("assistant/hide")).at(-1)!.body).toMatchObject({ until: "" });
  });
});

describe("starting from a suggestion", () => {
  const open = async () => {
    await show();
    await press("Open the launch dialog: Prepare the meeting");
  };

  it("shows the draft beside what the model was given, and sends the draft's name", async () => {
    await open();
    expect(calls.some((c) => c.url.includes("api/assistant/drafts/m1/k1"))).toBe(true);
    expect(creates()).toEqual([]);
    await press("web");
    expect(document.querySelector<HTMLTextAreaElement>("textarea.prompt")!.value).toBe("Draft an agenda.");
    expect(document.querySelector(".launch .asstmain-quote")!.textContent).toBe("Meeting at 14:00");
    await typeIn("Draft a short agenda.");
    await press("Start session");
    expect(creates()).toHaveLength(1);
    expect(creates()[0].url.endsWith("api/sessions")).toBe(true);
    expect(creates()[0].body).toMatchObject({ dir: "/home/dev/repos/web", initial_prompt: "Draft a short agenda.", assistantDraft: { message: "m1", key: "k1" } });
  });

  it("does the same for a project", async () => {
    await open();
    await press("Start a session of Site in web");
    await press("Start session");
    expect(creates()[0].url).toContain("api/projects/launch");
    expect(creates()[0].body).toMatchObject({ project_id: "p1", project_repo: "web", assistantDraft: { message: "m1", key: "k1" } });
  });

  it("says a draft had lapsed when the dialog opens, and offers no launch", async () => {
    draft = () => refused("assistant_draft_lapsed");
    await open();
    expect(text()).toContain("This draft can no longer be used");
    expect(button("Home directory")).toBeUndefined();
    expect(button("Start session")).toBeUndefined();
  });

  it("keeps what was typed when the draft lapsed before the launch", async () => {
    await open();
    await press("Home directory");
    await typeIn("My own words.");
    create = () => refused("assistant_draft_lapsed");
    draft = () => refused("unavailable", 503); // the refusal of the create says it by itself
    await press("Start session");
    expect(text()).toContain("What this draft was made from has changed");
    expect(document.querySelector<HTMLTextAreaElement>("textarea.prompt")!.value).toBe("My own words.");
    expect(button("Start session")!.disabled).toBe(true);
    expect(document.querySelector(".launch")!.getAttribute("data-from-draft")).toBe("true");
    // Another place does not lift it.
    await press("Back");
    await press("New space");
    expect(document.querySelector<HTMLTextAreaElement>("textarea.prompt")!.value).toBe("My own words.");
    expect(button("Start session")!.disabled).toBe(true);
  });

  it("keeps a started launch's words out of the prompt history", async () => {
    await open();
    await press("web");
    await press("Start session");
    expect(creates()).toHaveLength(1);
    expect(readPromptHistory("web")).toEqual([]);
  });

  it.each([
    ["a repository", "web"],
    ["a project", "Start a session of Site in web"],
  ])("keeps the words of %s launch whose prompt was not sent", async (_, place) => {
    create = () => json({ name: "s1", initialPromptState: "failed" });
    await open();
    await press(place);
    await typeIn("My own words.");
    await press("Start session");
    expect(text()).toContain("Session s1 was started, but your prompt was not sent.");
    expect(document.querySelector<HTMLTextAreaElement>("textarea.prompt")!.value).toBe("My own words.");
    expect(button("Start session")!.disabled).toBe(true);
    expect(creates()).toHaveLength(1);
  });

  it.each(["pending", "unknown"])("gives back the words of a %s prompt that failed after the dialog closed", async (state) => {
    create = () => json({ name: "s1", initialPromptState: state });
    await open();
    await press("Home directory");
    await typeIn("My own words.");
    sessions = [{ name: "s1", initialPromptState: state }];
    await press("Start session");
    expect(document.querySelector("textarea.asstmain-unsent")).toBeNull();
    await act(async () => useSessionsStore.setState({ sessions: [{ name: "s1", initialPromptState: "failed" }] as never, loaded: true }));
    expect(document.querySelector<HTMLTextAreaElement>("textarea.asstmain-unsent")!.value).toBe("My own words.");
    await press("Discard");
    expect(document.querySelector("textarea.asstmain-unsent")).toBeNull();
  });
});

describe("a launch that answers after the tenant changed", () => {
  it("keeps the words with whoever pressed", async () => {
    let answer!: (r: Response) => void;
    create = () => new Promise<Response>((r) => (answer = r)) as never;
    setUser("u1");
    setTenant("A");
    await show();
    await press("Open the launch dialog: Prepare the meeting");
    await press("Home directory");
    await typeIn("My own words.");
    await press("Start session");
    await act(async () => setTenant("B"));
    await act(async () => answer(json({ name: "s1", initialPromptState: "pending" })));
    await settle();
    const held = Object.keys(localStorage).filter((k) => k.startsWith("af.assistant-unsent."));
    expect(held).toEqual(['af.assistant-unsent.["u1","A"]']);
  });
});

describe("a launch that answers after a logout", () => {
  it.each(["stays signed out", "signs in again"])("writes nothing when the member %s", async (then) => {
    let answer!: (r: Response) => void;
    create = () => new Promise<Response>((r) => (answer = r)) as never;
    setUser("u1");
    await show();
    await press("Open the launch dialog: Prepare the meeting");
    await press("Home directory");
    await typeIn("My own words.");
    await press("Start session");
    await act(async () => clearLocalState());
    if (then === "signs in again") await act(async () => setUser("u1"));
    await act(async () => answer(json({ name: "s1", initialPromptState: "pending" })));
    await settle();
    expect(Object.keys(localStorage).filter((k) => (localStorage.getItem(k) ?? "").includes("My own words."))).toEqual([]);
  });
});

describe("a kept prompt whose session was deleted", () => {
  it("can still be copied and discarded, with nothing to open", async () => {
    create = () => json({ name: "s1", initialPromptState: "pending" });
    await show();
    await press("Open the launch dialog: Prepare the meeting");
    await press("Home directory");
    await typeIn("My own words.");
    sessions = [{ name: "s1", initialPromptState: "failed" }];
    await press("Start session");
    await act(async () => useSessionsStore.getState().refresh());
    await settle();
    expect(document.querySelector("textarea.asstmain-unsent")).not.toBeNull();
    sessions = [];
    await act(async () => useSessionsStore.getState().refresh());
    await settle();
    const text = document.querySelector<HTMLTextAreaElement>("textarea.asstmain-unsent");
    expect(text?.value).toBe("My own words.");
    const card = text!.closest(".asstmain-note")!;
    expect([...card.querySelectorAll("button")].map((b) => b.textContent)).toEqual(["Discard"]);
  });
});

describe("records from one day to the next", () => {
  const part = (over: Partial<Found>) => ({ state: "done", ...over }) as Found;
  const days = (a: Found, b: Found) => ({ messages: [a, b].map((found, i) => ({ id: "m" + i, kind: "summary", at, facts: [], found })) });

  it.each([
    ["an id", {} as Partial<FoundRecord>],
    ["no id", { byResult: true } as Partial<FoundRecord>],
  ])("shows only the newest version of one with %s", async (_, over) => {
    const old = record({ quote: "Meeting at 14:00", ...over });
    const now = record({ quote: "Meeting at 15:00", version: "2", ...(over.byResult ? { ...over, key: "k-new" } : {}) });
    main = () => view(days(part({ listed: [old] }), part({ listed: [now] })));
    await show();
    await press("To do");
    expect(text()).not.toContain("14:00");
    expect(text()).toContain("15:00");
  });

  it.each([
    ["ids, then none", {}, { byResult: true, key: "whole" }],
    ["none, then ids", { byResult: true, key: "whole" }, {}],
  ])("drops the older naming of a source that went from %s", async (_, a, b) => {
    main = () => view(days(part({ listed: [record({ quote: "Meeting at 14:00", ...a })] }), part({ listed: [record({ quote: "Meeting at 15:00", ...b })] })));
    await show();
    await press("To do");
    expect(text()).not.toContain("14:00");
    expect(text()).toContain("15:00");
  });

  it("leaves out a row it cannot draw, alone", async () => {
    const bad = [record({ key: "b1", quote: { a: 1 } as never }), suggestion({ key: "b2", title: {} as never }), record({ key: "b3", link: 5 as never })];
    main = () => view({ messages: [{ id: "m1", kind: "summary", at, facts: [], found: { state: "done", listed: [bad[0], bad[2], record({ key: "ok" })], proposals: [bad[1] as never], problems: [{ status: {} } as never] } }] });
    await show();
    expect(host.querySelectorAll(".asstmain-card")).toHaveLength(1);
    expect(text()).toContain("Meeting at 14:00");
  });

  it("draws what is whole of a message that is not", async () => {
    main = () => view({ messages: [{ id: "m1", kind: "summary", at, facts: [], found: { state: "done", problems: [null], listed: [null], others: {} } as never }] });
    await show();
    expect(text()).toContain("Nothing is waiting for you.");
  });

  it("never draws a record's JSON, and no row that says only where it came from", async () => {
    const raw = '{"id":"18c2a9f0","messages":[{"addressDisplayNames":[';
    const mail = record({ key: "a", quote: raw, plain: {}, line: "Sato asks for the quote by Friday.", matters: true, you: true });
    const stub = record({ key: "b", quote: raw, plain: { when: "2026-10-01 14:05" } });
    const read = record({ key: "c", quote: raw, tool: "search_threads", plain: { title: "Estimate", who: "Sato", when: "2026-10-01 14:05", text: "By Friday?" } });
    main = () => view({ messages: [{ id: "m1", kind: "summary", at, facts: [], found: { state: "done", listed: [mail, stub], others: [read, stub] } }] });
    await show();
    expect(host.querySelectorAll(".asstmain-card")).toHaveLength(1);
    const others = host.querySelector(".asstmain-others")!;
    expect(others.querySelector("summary")!.textContent).toBe("1 other");
    const details = others.querySelector(".asstmain-details")!.textContent;
    for (const s of ["Estimate", "Sato", "2026-10-01 14:05", "By Friday?", "search_threads"]) expect(details).toContain(s);
    // The card whose line is all that can be read has no details.
    expect(host.querySelector(".asstmain-card .asstmain-details")).toBeNull();
    expect(host.textContent).not.toContain("addressDisplayNames");
  });

  it("puts no number over the folded rows when there is no card", async () => {
    main = () => view({ messages: [{ id: "m1", kind: "summary", at, facts: [], found: { state: "done", others: [record({ key: "c" })] } }] });
    await show();
    await press("To do");
    const head = [...host.querySelectorAll("h3")].find((h) => h.textContent!.startsWith("From your sources"))!;
    expect(head.textContent!.trim()).toBe("From your sources");
  });
});
