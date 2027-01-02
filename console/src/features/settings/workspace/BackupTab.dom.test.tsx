// Settings export / import tab (docs/log/79). Three things the UI has to hold, pinned in jsdom:
//   1. While the workspace is stopped, the agent-instructions category cannot be picked (it
//      lives in the Agent and is unreadable; letting it be picked would fake a successful run)
//   2. Only the categories actually present in the loaded file appear in the checklist
//   3. Import creates profiles before hosts and never recreates what already exists (the other
//      order 400s on the missing referent, and recreating would overwrite a live environment)
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
const rawJSON = vi.fn();
const apiJSON = vi.fn();
vi.mock("../../../core/api/client.ts", () => ({
  api: (...args: unknown[]) => api(...args),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
  // Answered by the same mock: 200, the status an `http_NNN` code names, or `__status`.
  apiJSONStatus: async (...args: unknown[]) => {
    const res = (await apiJSON(...args)) as { __status?: number; error?: { code?: string } };
    const named = /^http_(\d+)$/.exec(res?.error?.code ?? "");
    return { status: res?.__status ?? (named ? Number(named[1]) : res?.error ? 500 : 200), res };
  },
  raw: () => raw(),
  rawJSON: (...args: unknown[]) => rawJSON(...args),
  errText: (e: { message?: string }) => e?.message || "",
  errDetail: (e: { message?: string }) => e?.message || "",
  isTransientErr: () => false,
  getTenant: () => "t1",
  setTenant: () => {},
}));
let running = true;
let raw: () => Promise<Response>;
vi.mock("../../../core/store/workspace.ts", () => ({
  useWorkspaceStore: (sel: (s: unknown) => unknown) => sel({ state: running ? "running" : "stopped" }),
  wsStartBusy: () => false,
}));
let saved: () => Promise<boolean> = () => Promise.resolve(true);
vi.mock("../../../lib/settings/sync.ts", async (original) => ({
  ...(await original<object>()),
  waitPrefsSaved: () => saved(),
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
let confirm: () => Promise<boolean> = () => Promise.resolve(true);
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => () => confirm() }));

import { BackupTab } from "./BackupTab.tsx";
import { useScopeSwitches, useTenantStore } from "../../../core/store/tenant.ts";
import { BUNDLE_KIND, BUNDLE_VERSION } from "./settingsBundle.ts";

const bundle = {
  kind: BUNDLE_KIND,
  version: BUNDLE_VERSION,
  exportedAt: "2026-08-26T00:00:00.000Z",
  sections: {
    prefs: { termSize: 15 },
    ssm: {
      profiles: [
        { label: "prod", startUrl: "https://c.awsapps.com/start", ssoRegion: "ap-northeast-1", accountId: "", roleName: "", region: "" },
        { label: "kept", startUrl: "https://c.awsapps.com/start", ssoRegion: "ap-northeast-1", accountId: "", roleName: "", region: "" },
      ],
      hosts: [{ alias: "mng@web-01", profile: "prod", instanceId: "i-1", documentName: "", region: "" }],
    },
  },
};

// The CP's Google Cloud rows, as GET /api/gcp/profiles returns them (with id, name, conflict).
let gcpRows: Record<string, unknown>[] = [];
// The preferences as the Agent stores them, and what its scan flags.
let stored: Record<string, unknown> = {};
let flagged: string[] | null = [];

let root: Root | null = null;
let host: HTMLDivElement | null = null;

async function mount() {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<BackupTab />);
  });
  await act(async () => {
    await Promise.resolve();
  });
}

async function pickFile(text: string) {
  const input = document.querySelector<HTMLInputElement>('input[type="file"]')!;
  const file = new File([text], "af-settings.json", { type: "application/json" });
  Object.defineProperty(input, "files", { value: [file], configurable: true });
  await act(async () => {
    input.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await act(async () => {
    await Promise.resolve();
  });
}

const picks = () => Array.from(document.querySelectorAll<HTMLInputElement>(".backup-preview input[type=checkbox]"));

beforeEach(() => {
  running = true;
  confirm = () => Promise.resolve(true);
  useTenantStore.setState({ tenant: "" });
  gcpRows = [];
  stored = { termSize: 12 };
  flagged = [];
  raw = () => Promise.resolve(new Response(""));
  saved = () => Promise.resolve(true);
  api.mockReset();
  rawJSON.mockReset();
  apiJSON.mockReset();
  apiJSON.mockImplementation((path: string) =>
    Promise.resolve(
      path === "api/settings-restore" ? { restored: ["preferences"], not_restored: [] } : path === "api/settings-scan" ? { flagged } : {},
    ),
  );
  // Existing state: only the profile "kept" is registered, and there are no hosts.
  api.mockImplementation((path: string) => {
    if (path === "api/ssm/profiles") return Promise.resolve([{ id: "p-kept", label: "kept" }]);
    if (path === "api/ssm/hosts") return Promise.resolve([]);
    if (path === "api/gcp/profiles") return Promise.resolve(gcpRows);
    if (path === "api/user-notes") return Promise.resolve({ text: "hi\n", enabled: true, targets: [] });
    if (path === "api/env/ui-prefs?strict=1") return Promise.resolve(stored);
    if (path === "api/env/ws-settings") return Promise.resolve({ autoImageRefresh: true, previewPublic: false });
    if (path === "api/env/toolchains") return Promise.resolve({ node: "22", java: "21", go: "1.25", timezone: "" });
    return Promise.resolve({});
  });
  rawJSON.mockImplementation((path: string) =>
    Promise.resolve(new Response(JSON.stringify({ id: "new-" + path }), { status: 201 })),
  );
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
});

describe("BackupTab", () => {
  it("does not let the instructions category be picked while the workspace is stopped", async () => {
    running = false;
    await mount();
    const boxes = Array.from(document.querySelectorAll<HTMLInputElement>(".ds-group .backup-picks input[type=checkbox]"));
    expect(boxes).toHaveLength(7);
    expect(boxes[1].checked).toBe(false); // learned data is not ticked
  });

  const download = async () => {
    let blob: Blob | null = null;
    const create = vi.spyOn(URL, "createObjectURL").mockImplementation((b) => {
      blob = b as Blob;
      return "blob:x";
    });
    vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    try {
      await mount();
      await act(async () => {
        document.querySelector<HTMLButtonElement>(".ds-group button.primary")!.click();
      });
      await act(async () => {
        await Promise.resolve();
      });
      return JSON.parse(await blob!.text());
    } finally {
      create.mockRestore();
      click.mockRestore();
    }
  };

  it("names what it could not read, and does not write it as empty", async () => {
    const base = api.getMockImplementation()!;
    api.mockImplementation((path: string) =>
      path === "api/user-notes" ? Promise.resolve({ text: "", enabled: true, targets: [], unreadable: true }) : base(path),
    );
    const out = await download();
    expect(out.unread).toContain("instructions");
    expect(out.sections).not.toHaveProperty("instructions");
    expect(out.sections.workspace).toMatchObject({ "env.image-refresh": true, "env.node": "22" });
    expect(out.sections).not.toHaveProperty("learned");
  });

  it("leaves out what the scan flags, and says so", async () => {
    flagged = ["prefs.termSize", "instructions.text"];
    const out = await download();
    expect(out.redacted).toEqual(flagged);
    expect(out.sections.prefs).not.toHaveProperty("termSize");
    expect(out.sections.instructions).toEqual({ enabled: true, targets: {} });
    expect(document.querySelector(".backup-tab")?.textContent).toContain("prefs.termSize");
  });

  it("writes no typed text it could not have checked", async () => {
    flagged = null;
    gcpRows = [{ label: "typed", project: "p" }];
    const out = await download();
    expect(out.sections).toEqual({});
    expect(out.unread).toEqual(expect.arrayContaining(["prefs", "ssm", "gcpProfiles", "instructions"]));
    expect(JSON.stringify(out)).not.toContain("typed");
  });

  it("leaves out a flagged cloud row whole, with the rows that point at it, and names them by place", async () => {
    const base = api.getMockImplementation()!;
    api.mockImplementation((path: string) => {
      if (path === "api/ssm/profiles")
        return Promise.resolve([
          { id: "a", label: "leaked" },
          { id: "b", label: "ok" },
          { id: "c", label: "role", kind: "assume_role", sourceProfileId: "a" },
        ]);
      if (path === "api/ssm/hosts")
        return Promise.resolve([
          { alias: "h", profileId: "a", instanceId: "i" },
          { alias: "via-role", profileId: "c", instanceId: "j" },
        ]);
      return base(path);
    });
    flagged = ["ssm.profiles.0"];
    const out = await download();
    expect(out.sections.ssm).toMatchObject({ profiles: [{ label: "ok" }], hosts: [] });
    expect(out.redacted).toEqual(["ssm.profiles.0", "ssm.profiles.2", "ssm.hosts.0", "ssm.hosts.1"]);
    const sent = apiJSON.mock.calls.find((c) => c[0] === "api/settings-scan")![2] as { values: object };
    expect(Object.keys(sent.values)).toEqual(expect.arrayContaining(["ssm.profiles.0", "ssm.profiles.1", "ssm.hosts.0"]));
    expect(JSON.stringify(out)).not.toContain("leaked");
  });

  it("names a list it could not read instead of writing it as empty", async () => {
    const base = api.getMockImplementation()!;
    api.mockImplementation((path: string) =>
      path === "api/ssm/profiles" || path === "api/gcp/profiles" || path === "api/env/ui-prefs?strict=1"
        ? Promise.resolve({ error: { code: "read_failed" } })
        : base(path),
    );
    const out = await download();
    expect(out.unread).toEqual(expect.arrayContaining(["prefs", "ssm", "gcpProfiles"]));
    expect(Object.keys(out.sections)).not.toContain("ssm");
  });

  it("sends nothing it read to another tenant's scan", async () => {
    let answer!: (v: unknown) => void;
    const base = api.getMockImplementation()!;
    api.mockImplementation((path: string) =>
      path === "api/env/ws-settings" ? new Promise((r) => (answer = r)) : base(path),
    );
    await mount();
    await act(async () => {
      document.querySelector<HTMLButtonElement>(".ds-group button.primary")!.click();
    });
    await switchTenant();
    await act(async () => {
      answer({});
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(apiJSON).not.toHaveBeenCalled();
  });

  it("offers only the categories present in the file as import options", async () => {
    await mount();
    await pickFile(JSON.stringify(bundle));
    // prefs and ssm are present but instructions is not, so only 2 rows.
    expect(picks()).toHaveLength(2);
    // The export timestamp is formatted for display, never shown as the raw ISO string.
    const head = document.querySelector(".backup-preview")?.textContent ?? "";
    expect(head).toContain("2026");
    expect(head).not.toContain("2026-08-26T00:00:00.000Z");
  });

  it("creates profiles before hosts and does not recreate what already exists", async () => {
    await mount();
    await pickFile(JSON.stringify(bundle));
    const apply = Array.from(document.querySelectorAll<HTMLButtonElement>(".backup-preview button")).find(
      (b) => b.className.includes("primary"),
    )!;
    await act(async () => {
      apply.click();
    });
    await act(async () => {
      await Promise.resolve();
    });
    const calls = rawJSON.mock.calls.map((c) => [c[0], c[1], c[2]] as [string, string, any]);
    // "kept" already exists, so it is not created: one profile (prod), then the host.
    expect(calls.map((c) => c[0])).toEqual(["api/ssm/profiles", "api/ssm/hosts"]);
    expect(calls[0][2].label).toBe("prod");
    // The host references the newly issued id (the bundle only carries the display label).
    expect(calls[1][2].profileId).toBe("new-api/ssm/profiles");
    expect(document.querySelector(".backup-result")?.textContent).toBeTruthy();
  });

  it("does not proceed to import unless the file is a settings export", async () => {
    await mount();
    await pickFile(JSON.stringify({ kind: "something-else" }));
    expect(document.querySelector(".backup-preview")).toBeNull();
  });

  it("exports Google Cloud profiles without id, name or conflict", async () => {
    gcpRows = [
      {
        id: "g1",
        label: "Prod",
        loginMethod: "google",
        project: "my-prod-1",
        quotaProject: "",
        account: "me@example.com",
        region: "asia-northeast1",
        zone: "",
        impersonateServiceAccount: "",
        name: "prod",
        conflict: { reason: "collision", labels: ["Prod", "prod"] },
      },
    ];
    let blob: Blob | null = null;
    const create = vi.spyOn(URL, "createObjectURL").mockImplementation((b) => {
      blob = b as Blob;
      return "blob:x";
    });
    vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    try {
      await mount();
      const exp = Array.from(document.querySelectorAll<HTMLButtonElement>(".ds-group button.primary"))[0];
      await act(async () => {
        exp.click();
      });
      const out = JSON.parse(await blob!.text());
      expect(out.sections.gcpProfiles).toEqual([
        {
          label: "Prod",
          loginMethod: "google",
          project: "my-prod-1",
          quotaProject: "",
          account: "me@example.com",
          region: "asia-northeast1",
          zone: "",
          impersonateServiceAccount: "",
        },
      ]);
    } finally {
      create.mockRestore();
      click.mockRestore();
    }
  });

  it("imports Google Cloud profiles add-only", async () => {
    gcpRows = [{ id: "g-kept", label: "kept", project: "kept-proj-1", name: "kept" }];
    await mount();
    await pickFile(
      JSON.stringify({
        ...bundle,
        sections: {
          gcpProfiles: [
            { label: "Kept", project: "other-proj-1" },
            { label: "dev", project: "my-dev-1", loginMethod: "google", region: "asia-northeast1" },
            { label: "wf", project: "my-wf-1", loginMethod: "workforce" },
            { label: "", project: "my-x-1" },
          ],
        },
      }),
    );
    expect(picks()).toHaveLength(1);
    const apply = Array.from(document.querySelectorAll<HTMLButtonElement>(".backup-preview button")).find((b) =>
      b.className.includes("primary"),
    )!;
    await act(async () => {
      apply.click();
    });
    await act(async () => {
      await Promise.resolve();
    });
    const calls = rawJSON.mock.calls.map((c) => [c[0], c[1], c[2]] as [string, string, any]);
    expect(calls.map((c) => c[0] + " " + c[1])).toEqual(["api/gcp/profiles POST"]);
    expect(calls[0][2]).toMatchObject({ label: "dev", project: "my-dev-1", loginMethod: "google", region: "asia-northeast1" });
    expect(calls[0][2]).not.toHaveProperty("id");
    expect(calls[0][2]).not.toHaveProperty("name");
  });

  const switchTenant = () =>
    act(async () => {
      useTenantStore.setState({ tenant: "other-tenant" });
      useScopeSwitches.setState((st) => ({ n: st.n + 1 }));
    });
  const apply = () => document.querySelector<HTMLButtonElement>(".backup-preview button.primary")!;
  const open = async (sections: Record<string, unknown>) => {
    await mount();
    await pickFile(JSON.stringify({ ...bundle, sections }));
  };
  const press = async () => {
    await act(async () => {
      apply().click();
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  };
  const restores = () => apiJSON.mock.calls.filter((c) => c[0] === "api/settings-restore").map((c) => c[2]);
  const differing = {
    prefs: {
      termSize: 15,
      sessionSpendCapUsd: 5,
      assistantAutoTurn: true,
      assistantAutoPilot: true,
      agentLaunchDefaults: { claude: { model: "opus", effort: "low", skipPermissions: true } },
    },
    instructions: { text: "from file\n", enabled: true, targets: {} },
  };

  it("ticks only the ordinary differences, and never offers what is not restored", async () => {
    stored = { termSize: 12, agentLaunchDefaults: { claude: { model: "sonnet", effort: "high", skipPermissions: false } } };
    await open(differing);
    const checked = picks().filter((p) => p.checked);
    expect(checked).toHaveLength(1);
    const text = document.querySelector(".backup-preview")!.textContent!;
    expect(text).toContain("assistantAutoPilot");
    expect(text).toContain("agentLaunchDefaults.claude.skipPermissions");
    expect(Array.from(document.querySelectorAll(".backup-text"), (e) => e.textContent)).toEqual(["hi\n", "from file\n"]);
    await press();
    expect(restores()).toEqual([{ prefs: [{ path: ["termSize"], was: 12, now: 15 }], confirmed: [] }]);
  });

  it("sends what was ticked with the values it saw and a confirmation for each member-only item", async () => {
    stored = { agentLaunchDefaults: { claude: { model: "sonnet", effort: "high" } } };
    await open({ prefs: { agentLaunchDefaults: { claude: { model: "opus" } }, assistantAutoTurnLimit: 49 }, instructions: differing.instructions });
    await act(async () => {
      for (const p of picks()) if (!p.checked) p.click();
    });
    await press();
    expect(restores()).toEqual([
      {
        prefs: [
          { path: ["agentLaunchDefaults", "claude", "model"], was: "sonnet", now: "opus" },
          { path: ["agentLaunchDefaults", "claude", "effort"], was: "high", now: "" },
          { path: ["assistantAutoTurnLimit"], was: undefined, now: 49 },
        ],
        instructions: { text: { was: "hi\n", now: "from file\n" } },
        confirmed: ["assistant.auto-reply-limit", "instructions.text"],
      },
    ]);
  });

  it.each([
    ["a value changed since", { error: { code: "prefs_conflict" } }],
    ["half of it written", { __status: 500, error: { code: "restore_incomplete" }, restored: ["instructions"] }],
    ["an older workspace", { error: { code: "http_404" } }],
  ])("adds nothing after %s, and reads the differences anew", async (_, answer) => {
    apiJSON.mockResolvedValue(answer);
    await open({ prefs: { termSize: 15 }, ssm: bundle.sections.ssm });
    stored = { termSize: 13 };
    await press();
    expect(rawJSON).not.toHaveBeenCalled();
    expect(document.querySelectorAll(".backup-result li")).toHaveLength(1);
    expect(document.querySelector(".backup-preview")!.textContent).toContain("13 → 15");
  });

  it("imports cloud profiles while the workspace is stopped, writing no setting", async () => {
    running = false;
    await open({ prefs: { termSize: 15 }, ssm: bundle.sections.ssm });
    await press();
    expect(restores()).toEqual([]);
    expect(rawJSON).toHaveBeenCalled();
  });

  it.each([
    ["a save still on its way", "unsaved"],
    ["a switch during that wait", "switch"],
  ])("posts no restore after %s", async (_, what) => {
    let done!: (ok: boolean) => void;
    await open({ prefs: { termSize: 15 } });
    saved = () => new Promise((r) => (done = r));
    await press();
    if (what === "switch") await switchTenant();
    await act(async () => {
      done(what === "switch");
    });
    expect(restores()).toEqual([]);
  });

  it("asks again for a member-only tick after a refusal", async () => {
    apiJSON.mockResolvedValue({ error: { code: "prefs_conflict" } });
    await open({ prefs: { assistantAutoTurnLimit: 49 } });
    await act(async () => {
      picks()[0].click();
    });
    await press();
    expect(picks()[0].checked).toBe(false);
  });

  it("wants a tick of its own for each item opencode's value changes", async () => {
    await open({ prefs: { opencodeCatalog: "zen" } });
    expect(picks()).toHaveLength(2);
    await act(async () => {
      picks()[0].click();
    });
    expect(apply().disabled).toBe(true);
    await act(async () => {
      picks()[1].click();
    });
    await press();
    expect(restores()[0]).toMatchObject({ confirmed: ["credentials.opencode.enabled", "credentials.opencode.usage"] });
  });

  it("neither offers nor ticks a value the setting does not take", async () => {
    await open({ prefs: { termSize: 9999, spawnChildLimit: "many" } });
    expect(picks()).toHaveLength(0);
    expect(document.querySelector(".backup-preview")!.textContent).toContain("termSize");
  });

  it("adds no Google Cloud profile when the present ones cannot be read", async () => {
    const base = api.getMockImplementation()!;
    await open({ gcpProfiles: [{ label: "dev", project: "p" }] });
    api.mockImplementation((path: string) => (path === "api/gcp/profiles" ? Promise.reject(new Error("x")) : base(path)));
    await press();
    expect(rawJSON).not.toHaveBeenCalled();
    expect(document.querySelectorAll(".backup-result li")).toHaveLength(1);
  });

  it("reports what was added when a later profile's request is lost", async () => {
    rawJSON.mockImplementationOnce(() => Promise.resolve(new Response("{}", { status: 201 })));
    rawJSON.mockImplementationOnce(() => Promise.reject(new TypeError("network")));
    await open({ gcpProfiles: ["one", "two"].map((label) => ({ label, project: "p-" + label })) });
    await press();
    expect(document.querySelectorAll(".backup-result li")).toHaveLength(2);
  });

  it("takes no other tick or file while a restore is on its way", async () => {
    let done!: (ok: boolean) => void;
    const base = api.getMockImplementation()!;
    api.mockImplementation((path: string) =>
      path === "api/settings-backup"
        ? Promise.resolve({ dir: "/d", copies: [{ name: "a", at: "2027-01-01T12:00:00Z", reason: "change" }] })
        : base(path),
    );
    await open({ prefs: { termSize: 15 } });
    saved = () => new Promise((r) => (done = r));
    await press();
    await act(async () => {
      picks()[0].click();
    });
    expect(picks()[0].checked).toBe(true);
    expect(document.querySelector<HTMLInputElement>('input[type="file"]')!.disabled).toBe(true);
    expect(document.querySelector<HTMLButtonElement>(".backup-copies button")!.disabled).toBe(true);
    await act(async () => {
      done(true);
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(document.querySelector<HTMLInputElement>('input[type="file"]')!.disabled).toBe(false);
  });

  it.each([
    ["before the restore starts", false],
    ["while its confirmation is open", true],
  ])("drops a file that finishes reading %s", async (_, duringConfirm) => {
    let late!: (text: string) => void;
    let answer!: (ok: boolean) => void;
    const base = api.getMockImplementation()!;
    api.mockImplementation((path: string) => {
      if (path === "api/settings-backup")
        return Promise.resolve({ dir: "/d", copies: [{ name: "a", at: "2027-01-01T12:00:00Z", reason: "change" }] });
      if (path.startsWith("api/settings-backup/copy"))
        return Promise.resolve({ text: JSON.stringify({ version: 1, at: "x", prefs: { termSize: 20 } }) });
      return base(path);
    });
    await mount();
    const input = document.querySelector<HTMLInputElement>('input[type="file"]')!;
    const file = new File(["x"], "a.json");
    file.text = () => new Promise((r) => (late = r));
    Object.defineProperty(input, "files", { value: [file], configurable: true });
    await act(async () => {
      input.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await act(async () => {
      document.querySelector<HTMLButtonElement>(".backup-copies button")!.click();
      await new Promise((r) => setTimeout(r, 0));
    });
    if (duringConfirm) {
      confirm = () => new Promise((r) => (answer = r));
      await press();
    }
    await act(async () => {
      late(JSON.stringify({ ...bundle, sections: { prefs: { termSize: 30 } } }));
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(document.querySelector(".backup-preview")!.textContent).toContain("12 → 20");
    if (duringConfirm) {
      await act(async () => {
        answer(true);
        await new Promise((r) => setTimeout(r, 0));
      });
      expect(restores()).toEqual([{ prefs: [{ path: ["termSize"], was: 12, now: 20 }], confirmed: [] }]);
    }
  });

  it("does not write notification choices the server did not state", async () => {
    raw = () => Promise.resolve(new Response("{}"));
    const out = await download();
    expect(out.unread).toContain("notifications");
    expect(out.sections).not.toHaveProperty("notifications");
  });

  it("shows workspace settings beside the present ones and writes none", async () => {
    await open({ workspace: { "env.image-refresh": false, "env.node": "22" } });
    const rows = document.querySelectorAll(".backup-preview .backup-result li");
    expect(rows).toHaveLength(1);
    expect(apply().disabled).toBe(true);
  });

  it("opens one of the copies on the same screen", async () => {
    const base = api.getMockImplementation()!;
    api.mockImplementation((path: string) => {
      if (path === "api/settings-backup") {
        return Promise.resolve({ dir: "/d", copies: [{ name: "a b", at: "2027-01-01T12:00:00Z", reason: "change" }] });
      }
      if (path === "api/settings-backup/copy?name=a%20b") {
        return Promise.resolve({ text: JSON.stringify({ version: 1, at: "x", prefs: { termSize: 20 } }) });
      }
      return base(path);
    });
    await mount();
    await act(async () => {
      document.querySelector<HTMLButtonElement>(".backup-copies button")!.click();
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(document.querySelector(".backup-preview")!.textContent).toContain("12 → 20");
  });

  it("writes nothing when the tenant is switched while the confirmation is open", async () => {
    let answer!: (ok: boolean) => void;
    confirm = () => new Promise((r) => (answer = r));
    await open({ prefs: { termSize: 15 }, ssm: bundle.sections.ssm });
    await act(async () => {
      apply().click();
    });
    await switchTenant();
    await act(async () => {
      answer(true);
    });
    expect(rawJSON).not.toHaveBeenCalled();
    expect(apiJSON).not.toHaveBeenCalled();
  });

  it.each([
    [
      "Google Cloud profile",
      { gcpProfiles: ["one", "two"].map((label) => ({ label, project: "p-" + label, loginMethod: "google" })) },
    ],
    ["AWS profile", { ssm: { profiles: bundle.sections.ssm.profiles.map((p, i) => ({ ...p, label: "p" + i })), hosts: [] } }],
  ])("sends no further %s after the tenant is switched", async (_, sections) => {
    let reply!: () => void;
    rawJSON.mockImplementation(
      () => new Promise((r) => (reply = () => r(new Response(JSON.stringify({ id: "n" }), { status: 201 })))),
    );
    await open(sections);
    await press();
    expect(rawJSON).toHaveBeenCalledTimes(1);
    await switchTenant();
    await act(async () => {
      reply();
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(rawJSON).toHaveBeenCalledTimes(1);
  });

  it("lists the copies with their reason, and says when one failed", async () => {
    const base = api.getMockImplementation()!;
    api.mockImplementation((path: string) =>
      path === "api/settings-backup"
        ? Promise.resolve({
            dir: "/d",
            copies: [{ name: "a", at: "2027-01-01T12:00:00Z", reason: "import" }],
            failed: { at: "2027-01-01T13:00:00Z", reason: "change" },
          })
        : base(path),
    );
    await mount();
    expect(document.querySelectorAll(".backup-copies li")).toHaveLength(1);
    expect(document.querySelector(".form-err")).not.toBeNull();
  });
});
