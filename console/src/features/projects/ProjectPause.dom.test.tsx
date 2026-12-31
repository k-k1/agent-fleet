import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Session } from "../../types/session.ts";
import type { Project, ProjectPause } from "./api.ts";

type Answer = { status?: number; body: unknown };
let answers: Record<string, Answer>;
let onRequest: (path: string) => void;
const sent: { path: string; body: unknown }[] = [];
const askConfirm = vi.fn();
const toast = vi.fn();
vi.mock("../../ui/confirmBridge.ts", () => ({ askConfirm: (o: unknown) => askConfirm(o), registerConfirm: () => {} }));
vi.mock("../../ui/toast.ts", async (orig) => ({ ...((await orig()) as object), toast: (...a: unknown[]) => toast(...a) }));

const { PauseButton, PausePanel } = await import("./ProjectPause.tsx");
const { takeUp } = await import("./takeUp.ts");
const { HeldBand } = await import("./HeldBand.tsx");
const { useProjectsStore } = await import("./store.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { foldScopeKey } = await import("../../lib/foldStore.ts");
const { setTenant, getTenant } = await import("../../core/api/client.ts");
const { t } = await import("../../lib/i18n/index.ts");

const pause = (over: Partial<ProjectPause>): ProjectPause => ({ at: "2027-01-01T00:00:00Z", lifted: "", stopping: false, stopped: [], ...over });
const project = (p?: ProjectPause): Project => ({ id: "prj_1", name: "Shop", instructions: "", repos: [], revision: 1, createdAt: "", updatedAt: "", pause: p });
const row = (name: string, over: Partial<Session> = {}) => ({ name, title: name, kind: "claude", projectId: "prj_1", alive: false, ...over }) as Session;
const realStart = useSessionsStore.getInitialState().start;
const load = vi.fn();
let root: Root;
let host: HTMLDivElement;
const button = (label: string) => [...host.querySelectorAll("button")].find((b) => (b.getAttribute("aria-label") ?? b.textContent) === label);
const show = (el: React.ReactNode) => act(async () => root.render(el));
const press = (label: string) => act(async () => button(label)!.click());
const paths = () => sent.map((s) => s.path).filter((p) => p !== "api/sessions");

beforeEach(() => {
  answers = {
    "api/projects/pause": { body: { id: "prj_1", revision: 1 } },
    "api/projects/lift": { body: { id: "prj_1", revision: 1 } },
    "api/projects/take-up": { body: { ok: true, session: "own" } },
    "api/projects/resume": { body: { ok: true, session: "own" } },
  };
  sent.length = 0;
  onRequest = () => {};
  askConfirm.mockReset().mockResolvedValue(true);
  toast.mockReset();
  load.mockReset().mockResolvedValue(undefined);
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const path = String(url).replace(/^(https?:\/\/[^/]+)?\//, "");
    sent.push({ path, body: init?.body ? JSON.parse(String(init.body)) : undefined });
    onRequest(path);
    const a = answers[path] ?? { body: { sessions: [] } };
    return new Response(JSON.stringify(a.body), { status: a.status ?? 200, headers: { "Content-Type": "application/json" } });
  });
  useProjectsStore.setState({ load } as never);
  useSessionsStore.setState({ sessions: [], loaded: true, owner: foldScopeKey(), refresh: async () => {} } as never);
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it("pauses only after the member agreed, and lifts at once", async () => {
  askConfirm.mockResolvedValueOnce(false);
  await show(<PauseButton project={project()} />);
  await press(t("pjx.pause"));
  expect(paths()).toEqual([]);
  await press(t("pjx.pause"));
  expect(sent[0]).toEqual({ path: "api/projects/pause", body: { id: "prj_1" } });
  expect(load).toHaveBeenCalled();
  askConfirm.mockClear();
  await show(<PauseButton project={project(pause({}))} />);
  await press(t("pjx.lift"));
  expect(paths()).toEqual(["api/projects/pause", "api/projects/lift"]);
  expect(askConfirm).not.toHaveBeenCalled();
  expect(toast).not.toHaveBeenCalled();
});

it("says so when it is not known whether the pause went through", async () => {
  answers["api/projects/pause"] = { status: 502, body: { error: { code: "bad_gateway", message: "x" } } };
  await show(<PauseButton project={project()} />);
  await press(t("pjx.pause"));
  expect(toast).toHaveBeenCalledWith(t("pjx.pause_unclear"), { kind: "error" });
  expect(load).toHaveBeenCalled();
});

it("lists what the pause stopped, the archived ones too", async () => {
  const start = vi.fn().mockResolvedValue(true);
  useSessionsStore.setState({ start } as never);
  answers["api/sessions/archived"] = { body: { sessions: [row("shelved"), row("unrelated")] } };
  answers["api/sessions/shelved/restore"] = { body: { ok: true } };
  const p = project(pause({ stopped: ["asleep", "awake", "shelved", "deleted"] }));
  await show(<PausePanel project={p} sessions={[row("asleep"), row("awake", { alive: true }), row("own")]} />);
  expect(host.querySelector("summary")!.textContent).toBe(t("pjx.stopped_title", { n: 2 }));
  expect(host.querySelector("details")!.open).toBe(true);
  await press(t("pjx.resume_of", { name: "asleep" }));
  expect(start).toHaveBeenCalledWith("asleep");
  await press(t("pjx.restore_of", { name: "shelved" }));
  expect(paths()).toContain("api/sessions/shelved/restore");
  await show(<PausePanel project={project(pause({ ...p.pause, lifted: "2027-01-01T01:00:00Z" }))} sessions={[row("asleep")]} />);
  expect(host.querySelector("details")!.open).toBe(false);
  expect(host.textContent).not.toContain(t("pjx.stopping"));
});

it("reads the project again while its sessions are being stopped", async () => {
  vi.useFakeTimers();
  await show(<PausePanel project={project(pause({ stopping: true }))} sessions={[]} />);
  expect(host.textContent).toContain(t("pjx.stopping"));
  await act(async () => vi.advanceTimersByTimeAsync(3000));
  expect(load).toHaveBeenCalledTimes(1);
  await show(<PausePanel project={project(pause({}))} sessions={[]} />);
  await act(async () => vi.advanceTimersByTimeAsync(9000));
  expect(load).toHaveBeenCalledTimes(1);
});

it("hands over what waits only when asked, also to a child outside the project", async () => {
  const p = project(pause({ lifted: "2027-01-01T01:00:00Z", stopped: [] }));
  const held = { heldByPause: ["prj_1"] };
  useSessionsStore.setState({ sessions: [row("own", held)] } as never);
  await show(<PausePanel project={p} sessions={[row("own", held), row("child", { ...held, projectId: undefined }), row("stranger", { heldByPause: ["prj_2"] })]} />);
  expect(button(t("pjx.held_take_of", { name: "child" }))).toBeTruthy();
  expect(button(t("pjx.held_take_of", { name: "stranger" }))).toBeUndefined();
  expect(paths()).toEqual([]);
  await press(t("pjx.held_take_of", { name: "own" }));
  expect(sent.find((s) => s.path === "api/projects/take-up")?.body).toEqual({ session: "own" });
  await show(<HeldBand session={row("own")} />);
  expect(host.textContent).toBe("");
  await show(<HeldBand session={row("own", held)} />);
  answers["api/projects/take-up"] = { status: 409, body: { error: { code: "nothing_held", message: "x" } } };
  await press(t("pjx.held_take"));
  expect(toast).toHaveBeenCalledWith(t("err.nothing_held"), { kind: "error" });
});

it("does nothing with a row of the member before", async () => {
  const mine = row("own", { heldByPause: ["prj_1"] });
  useSessionsStore.setState({ sessions: [mine], owner: "someone else" } as never);
  await show(<HeldBand session={mine} />);
  expect(host.textContent).toBe("");
  await takeUp("own");
  expect(paths()).toEqual([]);
});

it("reads the archive again when it could not be read", async () => {
  vi.useFakeTimers();
  answers["api/sessions/archived"] = { status: 502, body: {} };
  await show(<PausePanel project={project(pause({ stopped: ["shelved"] }))} sessions={[]} />);
  await act(async () => vi.advanceTimersByTimeAsync(10));
  expect(host.querySelector("summary")).toBeNull();
  answers["api/sessions/archived"] = { body: { sessions: [row("shelved")] } };
  await act(async () => vi.advanceTimersByTimeAsync(60_000));
  expect(button(t("pjx.restore_of", { name: "shelved" }))).toBeTruthy();
});

it("keeps an answer to itself after a switch of tenant", async () => {
  const was = getTenant();
  const refresh = vi.fn().mockResolvedValue(undefined);
  const refused = { status: 409, body: { error: { code: "restore_busy", message: "x" } } };
  answers["api/sessions/archived"] = { body: { sessions: [row("shelved")] } };
  answers["api/sessions/shelved/restore"] = refused;
  answers["api/sessions/own/start"] = { status: 409, body: { error: { code: "project_paused", message: "x" } } };
  useSessionsStore.setState({ refresh } as never);
  try {
    await show(<PausePanel project={project(pause({ stopped: ["shelved"] }))} sessions={[]} />);
    onRequest = (path) => path.endsWith("/restore") && setTenant("elsewhere");
    await press(t("pjx.restore_of", { name: "shelved" }));
    expect(paths()).toContain("api/sessions/shelved/restore");
    setTenant(was);
    onRequest = (path) => path === "api/projects/resume" && setTenant("elsewhere");
    expect(await realStart("own")).toBe(false);
    expect(paths()).toContain("api/projects/resume");
    // Or while the list is read after it.
    setTenant(was);
    onRequest = () => {};
    const late = vi.fn(async () => setTenant("elsewhere"));
    useSessionsStore.setState({ refresh: late } as never);
    expect(await realStart("own")).toBe(false);
    expect(late).toHaveBeenCalled();
  } finally {
    setTenant(was);
  }
  expect(toast).not.toHaveBeenCalled();
  expect(refresh).not.toHaveBeenCalled();
});

it("shows nothing for a project that was never paused", async () => {
  await show(<PausePanel project={project()} sessions={[row("own")]} />);
  expect(host.textContent).toBe("");
});

it("resumes one session of a paused project on the member's word alone", async () => {
  const start = realStart;
  useSessionsStore.setState({ sessions: [row("own")] } as never);
  answers["api/sessions/own/start"] = { status: 409, body: { error: { code: "project_paused", message: "x" } } };
  askConfirm.mockResolvedValueOnce(false);
  expect(await start("own")).toBe(false);
  expect(paths()).toEqual(["api/sessions/own/start"]);
  expect(await start("own")).toBe(true);
  expect(sent.find((s) => s.path === "api/projects/resume")?.body).toEqual({ session: "own" });
  answers["api/projects/resume"] = { body: {} }; // a sign-in page
  expect(await start("own")).toBe(false);
  expect(toast).toHaveBeenCalledWith(t("srow.resume_failed"), { kind: "error" });
  answers["api/sessions/own/start"] = { body: { ok: true } };
  askConfirm.mockClear();
  expect(await start("own")).toBe(true);
  expect(askConfirm).not.toHaveBeenCalled();
});
