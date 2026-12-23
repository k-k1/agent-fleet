import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

vi.mock("./api.ts", () => ({ teamsPermission: vi.fn(), teamsPermissionGive: vi.fn(), teamsPermissionStop: vi.fn(), teamsDestination: vi.fn() }));
vi.mock("../../core/api/client.ts", () => ({ apiJSON: async () => ({}), errText: (e: { message?: string }) => e?.message ?? "" }));

const { TeamsPermissionField } = await import("./TeamsPermissionField.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { t } = await import("../../lib/i18n/index.ts");
const api = await import("./api.ts");

const limits = { runs_per_week: 7, max_posts_per_run: 5, max_run_seconds: 21600, max_days: 90 };
const none = { permission: null, ...limits };
const given = { permission: { account: "Dev", team_id: "team", channel_id: "chan", team: "Ops", channel: "Audit", posts_per_run: 2, run_seconds: 21600, ends_at: "2027-01-01T00:00:00Z" }, ...limits };
const dest = { accountId: "acc", account: "Dev", teamId: "team", channelId: "chan", team: "Ops", channel: "Audit" };

let root: Root;
let host: HTMLDivElement;
const submitted = vi.fn((e: Event) => e.preventDefault());
const stale = vi.fn();
const settle = () => act(async () => void (await new Promise((r) => setTimeout(r, 0))));

async function render(blocked = false, extra: object = {}) {
  await act(async () =>
    root.render(
      <ToastProvider>
        <TeamsPermissionField s={{ id: "s1", generation: 4, ...extra } as never} blocked={blocked} onStale={stale} />
      </ToastProvider>,
    ),
  );
  await settle();
}
const button = (label: string) => [...host.querySelectorAll("button")].find((b) => b.textContent === label);
async function type(value: string) {
  const el = host.querySelector<HTMLInputElement>('input[type="text"]')!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
}
async function press(label: string) {
  await act(async () => button(label)!.click());
  await settle();
}

beforeEach(() => {
  vi.clearAllMocks();
  const form = document.createElement("form");
  form.addEventListener("submit", submitted);
  host = document.createElement("div");
  form.appendChild(host);
  document.body.appendChild(form);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  document.body.replaceChildren();
});

describe("TeamsPermissionField", () => {
  it("is not there where the tenant or the Control Plane does not offer it", async () => {
    for (const res of [{ ...none, unavailable: "teams_unattended_off" }, { error: { code: "http_404" } }, {}]) {
      vi.mocked(api.teamsPermission).mockResolvedValue(res);
      await render();
      expect(host.querySelector("fieldset")).toBeNull();
    }
  });

  it("says that the permission could not be read, and reads it again", async () => {
    vi.mocked(api.teamsPermission).mockResolvedValueOnce({ error: { code: "internal" } }).mockRejectedValueOnce(new Error("offline")).mockResolvedValue(given);
    await render();
    for (let i = 0; i < 2; i++) {
      expect(host.querySelector('[role="alert"]')!.textContent).toBe(t("sched.teams_unread"));
      await press(t("sched.teams_retry"));
    }
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(button(t("sched.teams_stop"))).toBeDefined();
    expect(host.textContent).toContain(t("sched.teams_for_hours", { hours: "6" }));
  });

  it("shows a time that is not whole hours in minutes, never less than it is", async () => {
    vi.mocked(api.teamsPermission).mockResolvedValue({ ...given, permission: { ...given.permission, run_seconds: 61 } });
    await render();
    expect(host.textContent).toContain(t("sched.teams_for_minutes", { minutes: "2" }));
  });

  it("keeps a permission in reach after the schedule stopped starting new sessions", async () => {
    vi.mocked(api.teamsPermission).mockResolvedValue({ ...given, unavailable: "teams_schedule_unfit" });
    await render(false, { session_mode: "reuse" });
    expect(button(t("sched.teams_stop"))).toBeDefined();
    vi.mocked(api.teamsPermission).mockResolvedValue({ ...none, unavailable: "teams_schedule_unfit" });
    await render(false, { session_mode: "reuse", generation: 5 });
    expect(host.querySelector("fieldset")).toBeNull();
  });

  it("says what a schedule needs when this one does not fit", async () => {
    vi.mocked(api.teamsPermission).mockResolvedValue({ ...none, unavailable: "teams_schedule_unfit" });
    await render();
    expect(host.textContent).toContain(t("sched.teams_unfit"));
    expect(host.querySelector("input")).toBeNull();
  });

  it("gives exactly the destination that was shown", async () => {
    vi.mocked(api.teamsPermission).mockResolvedValue(none);
    vi.mocked(api.teamsDestination).mockResolvedValue(dest);
    vi.mocked(api.teamsPermissionGive).mockResolvedValue(given);
    await render();
    expect(button(t("sched.teams_give"))).toBeUndefined();
    await type("https://teams.microsoft.com/l/channel/x");
    await press(t("sched.teams_check"));
    expect(host.textContent).toContain(t("sched.teams_most", { posts: "7", runs: "7" }));
    await press(t("sched.teams_give"));
    expect(api.teamsPermissionGive).toHaveBeenCalledWith("s1", {
      generation: 4, account_id: "acc", team_id: "team", channel_id: "chan", root_id: "", posts_per_run: 1, run_seconds: 3600, days: 30,
    });
    expect(host.textContent).toContain(t("sched.teams_most", { posts: "14", runs: "7" }));
    expect(submitted).not.toHaveBeenCalled();
  });

  it("shows the thread's subject once, with hidden characters marked", async () => {
    vi.mocked(api.teamsPermission).mockResolvedValue(none);
    vi.mocked(api.teamsDestination).mockResolvedValue({ ...dest, rootId: "1", rootFrom: "Alice", rootSubject: "Night\u202Ely", rootText: "Night\u202Ely\nAll good" });
    await render();
    await type("one");
    await press(t("sched.teams_check"));
    expect([...host.querySelector("blockquote")!.children].map((c) => c.textContent)).toEqual(["Alice", "Night⟨U+202E⟩ly", "All good"]);
  });

  it("drops a checked destination when the link changes", async () => {
    vi.mocked(api.teamsPermission).mockResolvedValue(none);
    vi.mocked(api.teamsDestination).mockResolvedValue(dest);
    await render();
    await type("one");
    await press(t("sched.teams_check"));
    await type("two");
    expect(button(t("sched.teams_give"))).toBeUndefined();
  });

  it("does not give with unsaved edits, and reports a schedule that moved on", async () => {
    vi.mocked(api.teamsPermission).mockResolvedValue(none);
    vi.mocked(api.teamsDestination).mockResolvedValue(dest);
    vi.mocked(api.teamsPermissionGive).mockResolvedValue({ error: { code: "schedule_changed", message: "changed" } });
    await render(true);
    await type("one");
    await press(t("sched.teams_check"));
    expect(button(t("sched.teams_give"))!.disabled).toBe(true);
    await render(false);
    await press(t("sched.teams_give"));
    expect(stale).toHaveBeenCalledOnce();
    expect(host.querySelector('[role="alert"]')!.textContent).toBe(t("sched.teams_changed"));
  });

  it("checks the same place again before giving it again", async () => {
    vi.mocked(api.teamsPermission).mockResolvedValue(given);
    vi.mocked(api.teamsDestination).mockResolvedValue(dest);
    await render();
    await press(t("sched.teams_same"));
    expect(api.teamsDestination).toHaveBeenCalledWith({ team: "team", channel: "chan", message: "" });
    expect(button(t("sched.teams_give"))).toBeDefined();
  });

  it("offers the own chat by its own setting, and gives it", async () => {
    const self = { ...dest, teamId: "self", channelId: "48:notes", team: "", channel: "" };
    vi.mocked(api.teamsPermission).mockResolvedValue({ ...none, unavailable: "teams_unattended_off", self_available: true });
    vi.mocked(api.teamsDestination).mockResolvedValue(self);
    vi.mocked(api.teamsPermissionGive).mockResolvedValue({
      ...given, permission: { ...given.permission, team_id: "self", channel_id: "48:notes", team: "", channel: "" }, unavailable: "teams_unattended_off", self_available: true,
    });
    await render();
    expect(host.querySelector('input[type="text"]')).toBeNull();
    await press(t("sched.teams_self"));
    expect(api.teamsDestination).toHaveBeenCalledWith({ team: "self", channel: "48:notes", message: "" });
    expect(host.textContent).toContain(t("sched.teams_self_hint"));
    await press(t("sched.teams_give"));
    expect(vi.mocked(api.teamsPermissionGive).mock.calls[0]![1]).toMatchObject({ team_id: "self", channel_id: "48:notes", root_id: "" });
    expect(host.textContent).toContain(t("sched.teams_where_self"));
    expect(button(t("sched.teams_self"))).toBeUndefined();
    expect(button(t("sched.teams_same"))).toBeDefined();
  });

  it("stops a permission", async () => {
    vi.mocked(api.teamsPermission).mockResolvedValue({ ...given, unavailable: "teams_unattended_off" });
    vi.mocked(api.teamsPermissionStop).mockResolvedValue(none);
    await render();
    await press(t("sched.teams_stop"));
    expect(api.teamsPermissionStop).toHaveBeenCalledWith("s1");
    expect(button(t("sched.teams_stop"))).toBeUndefined();
  });
});
