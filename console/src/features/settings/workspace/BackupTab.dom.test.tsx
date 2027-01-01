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
  raw: () => Promise.resolve(new Response("")),
  rawJSON: (...args: unknown[]) => rawJSON(...args),
  errText: (e: { message?: string }) => e?.message || "",
  errDetail: (e: { message?: string }) => e?.message || "",
  isTransientErr: () => false,
  getTenant: () => "t1",
  setTenant: () => {},
}));
let running = true;
vi.mock("../../../core/store/workspace.ts", () => ({
  useWorkspaceStore: (sel: (s: unknown) => unknown) => sel({ state: running ? "running" : "stopped" }),
  wsStartBusy: () => false,
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
let confirm: () => Promise<boolean> = () => Promise.resolve(true);
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => () => confirm() }));

import { BackupTab } from "./BackupTab.tsx";
import { getSettings, setSettings } from "../../../lib/settings.ts";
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
  api.mockReset();
  rawJSON.mockReset();
  apiJSON.mockReset();
  apiJSON.mockImplementation((path: string) => Promise.resolve(path === "api/settings-backup" ? { made: "m" } : {}));
  // Existing state: only the profile "kept" is registered, and there are no hosts.
  api.mockImplementation((path: string) => {
    if (path === "api/ssm/profiles") return Promise.resolve([{ id: "p-kept", label: "kept" }]);
    if (path === "api/ssm/hosts") return Promise.resolve([]);
    if (path === "api/gcp/profiles") return Promise.resolve(gcpRows);
    if (path === "api/user-notes") return Promise.resolve({ text: "hi\n", enabled: true, targets: [] });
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
    expect(boxes).toHaveLength(4);
    expect(boxes[3].disabled).toBe(true); // the agent instructions
    expect(boxes[3].checked).toBe(false);
  });

  it.each([
    ["the saved state cannot be read", { unreadable: true }, false],
    ["only one CLI failed to receive them", { targets: [{ kind: "claude", error: "read_failed" }] }, true],
  ])("offers the instructions for export according to whether %s", async (_, state, offered) => {
    const base = api.getMockImplementation()!;
    api.mockImplementation((path: string) =>
      path === "api/user-notes"
        ? Promise.resolve({ text: "hi", enabled: true, targets: [], ...state })
        : base(path),
    );
    await mount();
    const box = document.querySelectorAll<HTMLInputElement>(".ds-group .backup-picks input[type=checkbox]")[3];
    expect(box.disabled).toBe(!offered);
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

  it("imports the instructions with the values this tab read, as one edit", async () => {
    api.mockImplementation((path: string) => {
      if (path === "api/user-notes") {
        return Promise.resolve({
          text: "seen\n",
          enabled: true,
          targets: [
            { kind: "claude", supported: true, on: true },
            { kind: "cursor", supported: false, on: false },
          ],
        });
      }
      return Promise.resolve([]);
    });
    apiJSON.mockImplementation((path: string) =>
      Promise.resolve(
        path === "api/user-notes/edit"
          ? { error: { code: "instructions_conflict", message: "changed elsewhere", status: 409 } }
          : { made: "m" },
      ),
    );
    await mount();
    await pickFile(
      JSON.stringify({
        ...bundle,
        sections: { instructions: { text: "from file\n", enabled: false, targets: { claude: false, cursor: true } } },
      }),
    );
    const apply = document.querySelector<HTMLButtonElement>(".backup-preview button.primary")!;
    await act(async () => {
      apply.click();
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(apiJSON).toHaveBeenCalledWith("api/user-notes/edit", "POST", {
      text: { was: "seen\n", now: "from file\n" },
      enabled: { was: true, now: false },
      targets: { claude: { was: true, now: false } },
    });
    // The refusal is reported, not counted as imported.
    expect(document.querySelector(".backup-result")?.textContent).toContain("changed elsewhere");
  });

  it("reports what was applied and keeps the instructions to retry when the connection is lost", async () => {
    apiJSON.mockImplementation((path: string) =>
      path === "api/user-notes/edit" ? Promise.reject(new TypeError("network")) : Promise.resolve({ made: "m" }),
    );
    await mount();
    await pickFile(
      JSON.stringify({
        ...bundle,
        sections: { prefs: { termSize: 15 }, instructions: { text: "t\n", enabled: true, targets: {} } },
      }),
    );
    const apply = document.querySelector<HTMLButtonElement>(".backup-preview button.primary")!;
    await act(async () => {
      apply.click();
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.querySelectorAll(".backup-result li").length).toBe(2);
    expect(picks().map((p) => p.checked)).toEqual([false, true]);
  });

  const switchTenant = () =>
    act(async () => {
      useTenantStore.setState({ tenant: "other-tenant" });
      useScopeSwitches.setState((st) => ({ n: st.n + 1 }));
    });
  const importFile = async (sections: Record<string, unknown>) => {
    await mount();
    await pickFile(JSON.stringify({ ...bundle, sections }));
    await act(async () => {
      document.querySelector<HTMLButtonElement>(".backup-preview button.primary")!.click();
    });
  };

  it("writes nothing when the tenant is switched while the confirmation is open", async () => {
    let answer!: (ok: boolean) => void;
    confirm = () => new Promise((r) => (answer = r));
    setSettings({ termSize: 12 });
    await importFile({ ...bundle.sections, instructions: { text: "t\n", enabled: true, targets: {} } });
    await switchTenant();
    await act(async () => {
      answer(true);
    });
    expect(rawJSON).not.toHaveBeenCalled();
    expect(apiJSON).not.toHaveBeenCalled();
    expect(getSettings().termSize).toBe(12);
    expect(document.querySelector(".backup-result")).toBeNull();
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
    await importFile({ ...sections, instructions: { text: "t\n", enabled: true, targets: {} } });
    expect(rawJSON).toHaveBeenCalledTimes(1);
    await switchTenant();
    await act(async () => {
      reply();
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(rawJSON).toHaveBeenCalledTimes(1);
    // The copy before the import is the one request, made before any of it.
    expect(apiJSON.mock.calls.map((c) => c[0])).toEqual(["api/settings-backup"]);
    expect(document.querySelector(".backup-result")).toBeNull();
  });

  const importSections = async (sections: Record<string, unknown>) => {
    await mount();
    await pickFile(JSON.stringify({ ...bundle, sections }));
    await act(async () => {
      document.querySelector<HTMLButtonElement>(".backup-preview button.primary")!.click();
    });
    await act(async () => {
      await Promise.resolve();
    });
  };
  const instructions = { text: "t\n", enabled: true, targets: {} };

  it("asks the Agent for a copy before it imports, and imports nothing without one", async () => {
    setSettings({ termSize: 12 });
    apiJSON.mockResolvedValue({ error: { code: "backup_failed" } });
    await importSections({ ...bundle.sections, instructions });
    expect(apiJSON.mock.calls.map((c) => c[0])).toEqual(["api/settings-backup"]);
    expect(rawJSON).not.toHaveBeenCalled();
    expect(getSettings().termSize).toBe(12);
    expect(document.querySelectorAll(".backup-result li")).toHaveLength(1);
  });

  it.each([
    ["an empty answer, which an HTML page reads as too", {}, { targets: [] }],
    ["a 404 from an Agent that copies", { error: { code: "http_404" } }, { targets: [], backup: true }],
    ["a failure that names a copy and no error", { made: "m", __status: 502 }, { targets: [] }],
    ["a 404 and no Agent behind it", { error: { code: "http_404" } }, { error: { code: "http_404" } }],
  ])("imports nothing on %s", async (_, answer, notes) => {
    setSettings({ termSize: 12 });
    apiJSON.mockResolvedValue(answer);
    const base = api.getMockImplementation()!;
    api.mockImplementation((path: string) => (path === "api/user-notes" ? Promise.resolve(notes) : base(path)));
    await importSections({ prefs: { termSize: 15 } });
    expect(getSettings().termSize).toBe(12);
  });

  it.each([
    ["a synced preference no copy holds", { workingSets: [{ id: "w", name: "n", repos: [] }] }, 1],
    ["instructions equal to the present ones", undefined, 0],
  ])("asks for a copy according to %s", async (_, prefs, calls) => {
    await importSections(prefs ? { prefs } : { instructions: { text: "hi\n", enabled: true, targets: {} } });
    expect(apiJSON.mock.calls.filter((c) => c[0] === "api/settings-backup")).toHaveLength(calls);
  });

  it.each([
    ["one newline fewer", "rule\n\n", "rule\n", 1],
    ["a space at the end", "rule \n", "rule\n", 1],
    ["a newline the Agent adds", "rule\n", "rule", 0],
    ["CRLF endings", "a\nb\n", "a\r\nb\r\n", 0],
    ["blanks over nothing", "", " \n\t\n", 0],
    ["blanks over a body", "rule\n", "  ", 1],
  ])("compares instructions the way the Agent stores them: %s", async (_, present, file, calls) => {
    const base = api.getMockImplementation()!;
    api.mockImplementation((path: string) =>
      path === "api/user-notes" ? Promise.resolve({ text: present, enabled: true, targets: [] }) : base(path),
    );
    await importSections({ instructions: { text: file, enabled: true, targets: {} } });
    expect(apiJSON.mock.calls.filter((c) => c[0] === "api/settings-backup")).toHaveLength(calls);
  });

  it("imports cloud profiles while the workspace is stopped, asking for no copy", async () => {
    running = false;
    await importSections({ ssm: bundle.sections.ssm });
    expect(apiJSON).not.toHaveBeenCalled();
    expect(rawJSON).toHaveBeenCalled();
  });

  it("imports when the Agent is from before the copies", async () => {
    setSettings({ termSize: 12 });
    apiJSON.mockImplementation((path: string) =>
      Promise.resolve(path === "api/settings-backup" ? { error: { code: "http_404" } } : {}),
    );
    const base = api.getMockImplementation()!;
    api.mockImplementation((path: string) =>
      path === "api/user-notes" ? Promise.resolve({ text: "hi", enabled: true, targets: [] }) : base(path),
    );
    await importSections({ prefs: { termSize: 15 } });
    expect(getSettings().termSize).toBe(15);
  });

  it("asks for no copy when the import changes nothing the Agent holds", async () => {
    setSettings({ termSize: 15 });
    await importSections({ prefs: { termSize: 15 } });
    expect(apiJSON).not.toHaveBeenCalled();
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
