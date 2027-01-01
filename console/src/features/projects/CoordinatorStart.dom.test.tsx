import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act } from "react";
import type { ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Session } from "../../types/session.ts";

const startWork = vi.fn();
vi.mock("../repos/useStartWork.ts", () => ({ useStartWork: () => startWork }));
interface LaunchProps { kinds: string[]; initialTitle: string; notice: ReactNode; coordinator: { title: string; driverOf: (k: string) => string; opens: (k: string) => boolean; blocked?: boolean }; onClose: () => void; onLaunch: (o: unknown) => Promise<{ ok: boolean }> }
let launch: LaunchProps | null;
vi.mock("../repos/LaunchModal.tsx", () => ({
  LaunchModal: (p: LaunchProps) => {
    launch = p;
    return <div data-launch>{p.notice}</div>;
  },
}));
vi.mock("../repos/useRepoRail.ts", () => ({ useRepoRailContext: () => ({ launchKinds: ["claude", "codex", "cursor"], access: {}, claudeExpired: false, connsSettling: false }) }));
let saved: () => Promise<boolean>;
const retry = vi.fn();
let sharing: { shared: Set<string>; sharing: string; checkSharing: () => void };
vi.mock("./useSharing.ts", () => ({ useSharing: () => sharing }));
vi.mock("../../lib/settings.ts", async (orig) => ({ ...((await orig()) as object), waitPrefsSaved: () => saved(), retryPrefsSync: () => retry() }));

const { CoordinatorStart } = await import("./CoordinatorStart.tsx");
const { parseKindCatalog, setKindCatalog } = await import("../../agents/kindCatalog.ts");
const { getSettings, setSetting } = await import("../../lib/settings.ts");
const { setUser } = await import("../../core/api/client.ts");
const { t } = await import("../../lib/i18n/index.ts");

const project = { id: "prj_1", name: "Shop", instructions: "", repos: [{ folder: "api", state: "ok" as const }, { folder: "web", state: "ok" as const }], revision: 1, createdAt: "", updatedAt: "" };
const row = (kind: string, coordinatorDrivers?: string[], coordinatorOpens?: boolean) => ({ kind, managedOnly: false, managedDefault: false, mcpClient: "yes", coordinatorDrivers, coordinatorOpens });
let root: Root;
let host: HTMLDivElement;
const show = (current?: Session) => act(async () => root.render(<CoordinatorStart project={project} current={current} />));
const button = (label: string) => [...host.querySelectorAll("button")].find((b) => b.textContent === label)!;
const click = (label: string) => act(async () => button(label).click());

beforeEach(() => {
  launch = null;
  saved = async () => true;
  retry.mockReset();
  sharing = { shared: new Set(), sharing: "known", checkSharing: vi.fn() };
  startWork.mockReset().mockResolvedValue({ ok: true });
  setUser("me");
  setSetting("sessionFleetSpawn", true);
  setKindCatalog(parseKindCatalog({ kinds: [row("claude", ["tui"]), row("codex", ["managed"]), row("cursor")] }));
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  setKindCatalog(null);
});

it("is not there when the Agent names no kind that can be one", async () => {
  setKindCatalog(parseKindCatalog({ kinds: [row("claude"), row("cursor")] }));
  await show();
  expect(host.textContent).toBe("");
});

it("offers the kinds that can be one, with their execution method and the project's name", async () => {
  await show();
  await click(t("pjx.coord_start"));
  expect(launch).toMatchObject({ kinds: ["claude", "codex"], initialTitle: t("pjx.coord_name", { name: "Shop" }) });
  expect(launch!.kinds.map(launch!.coordinator.driverOf)).toEqual(["", "managed"]);
  await act(async () => launch!.onLaunch({ kind: "codex" }));
  expect(startWork).toHaveBeenCalledWith({ dir: "", repo: "", seedless: true, project: { id: "prj_1", folder: "", coordinator: { replaces: "" } } }, { kind: "codex" });
});

it("names the one it replaces, as the member sees it when they launch", async () => {
  const lead = (name: string) => ({ name, title: "Title of " + name, kind: "claude" }) as Session;
  await show(lead("one"));
  await click(t("pjx.coord_replace"));
  await show(lead("two"));
  expect(host.textContent).toContain(t("pjx.coord_replaces", { name: "Title of two" }));
  await act(async () => launch!.onLaunch({}));
  expect(startWork.mock.calls[0][0].project.coordinator).toEqual({ replaces: "two" });
});

it("turns session steering on, and launches only once the Agent has it", async () => {
  setSetting("sessionFleetSpawn", false);
  await show();
  await click(t("pjx.coord_start"));
  expect(launch!.coordinator.blocked).toBe(true);
  await click(t("pjx.coord_steering_on"));
  expect(launch!.coordinator.blocked).toBe(false);
  expect(getSettings().sessionFleetSpawn).toBe(true);
  expect(host.textContent).not.toContain(t("pjx.coord_steering"));
  let done!: (ok: boolean) => void;
  saved = () => new Promise((r) => (done = r));
  const launched = launch!.onLaunch({});
  expect(startWork).not.toHaveBeenCalled();
  done(true);
  await launched;
  expect(startWork).toHaveBeenCalled();
});

it("does not launch under a member who came on screen meanwhile", async () => {
  await show();
  await click(t("pjx.coord_start"));
  saved = async () => (setUser("other"), setUser("me"), true); // left and came back
  expect(await launch!.onLaunch({})).toEqual({ ok: false });
  expect(startWork).not.toHaveBeenCalled();
});

it("does not launch when steering is turned off meanwhile", async () => {
  await show();
  await click(t("pjx.coord_start"));
  saved = async () => (setSetting("sessionFleetSpawn", false), true);
  await act(async () => void (await launch!.onLaunch({})));
  expect(startWork).not.toHaveBeenCalled();
});

it("does not launch when the settings may not have been saved, and saves them again", async () => {
  await show();
  await click(t("pjx.coord_start"));
  saved = async () => false;
  await act(async () => void (await launch!.onLaunch({})));
  expect(startWork).not.toHaveBeenCalled();
  expect(host.textContent).toContain(t("pjx.coord_unsaved"));
  expect(retry).toHaveBeenCalledTimes(1);
  saved = async () => true;
  await act(async () => void (await launch!.onLaunch({})));
  expect(startWork).toHaveBeenCalledTimes(1);
  expect(host.textContent).not.toContain(t("pjx.coord_unsaved"));
});

it("says which repositories of the project are shared, or that it is not known", async () => {
  sharing = { ...sharing, shared: new Set(["web", "other"]) };
  await show();
  await click(t("pjx.coord_start"));
  expect(host.textContent).toContain(t("pjx.shared_warning", { folders: "web" }));
  sharing = { ...sharing, shared: new Set(), sharing: "checking" };
  await show();
  expect(host.textContent).toContain(t("pjx.sharing_checking"));
  expect(launch!.coordinator.blocked).toBe(true);
  sharing = { ...sharing, sharing: "failed" };
  await show();
  expect(host.textContent).toContain(t("pjx.sharing_failed"));
  expect(launch!.coordinator.blocked).toBe(false);
  await click(t("pjx.retry"));
  expect(sharing.checkSharing).toHaveBeenCalled();
});

it("asks for a first prompt only from an Agent that does not write one", async () => {
  await show();
  await click(t("pjx.coord_start"));
  expect(launch!.coordinator.opens("claude")).toBe(false);
  expect(host.textContent).toContain(t("pjx.coord_notice"));
  await act(async () => setKindCatalog(parseKindCatalog({ kinds: [row("claude", ["tui"], true)] })));
  expect(launch!.coordinator.opens("claude")).toBe(true);
  expect(host.textContent).toContain(t("pjx.coord_notice_role"));
});
