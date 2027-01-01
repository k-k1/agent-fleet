// The agent instructions tab (docs/log/60). What it has to protect is that the screen cannot
// be misread, and only those three points are pinned down in jsdom:
//   1. An unsupported kind stays as a row and its reason is readable (dropping it silently
//      reads as a gap in coverage).
//   2. "Written" and "in effect" are shown separately (a save can succeed with no effect).
//   3. Over the limit, saving is blocked (the Agent also rejects it with 400, but the screen
//      stops it first).
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
const apiJSON = vi.fn();
vi.mock("../../../core/api/client.ts", () => ({
  api: (...args: unknown[]) => api(...args),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
  errText: (e: { message?: string }) => e?.message || "",
  isTransientErr: () => false,
  getTenant: () => "",
  raw: () => Promise.resolve(new Response("")),
}));
vi.mock("../../../core/store/workspace.ts", () => ({
  useWorkspaceStore: (sel: (s: unknown) => unknown) =>
    sel({ state: "running", start: () => {} }),
  wsStartBusy: () => false,
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));

import { InstructionsTab } from "./InstructionsTab.tsx";
import { useScopeSwitches, useTenantStore } from "../../../core/store/tenant.ts";
import { t } from "../../../lib/i18n/index.ts";

const payload = {
  text: "always speak Japanese\n",
  bytes: 21,
  max_bytes: 64,
  enabled: true,
  path: "/home/dev/.config/agent-fleet/user-notes.md",
  fleet_bytes: 29521,
  targets: [
    {
      kind: "claude",
      supported: true,
      on: true,
      applied: true,
      delivery: "file",
      path: "/var/lib/af/claude/CLAUDE.md",
    },
    {
      kind: "opencode",
      supported: true,
      on: true,
      applied: false,
      delivery: "config",
      path: "/home/dev/.config/agent-fleet/instructions/opencode.md",
      error: "config_unreadable",
    },
    {
      kind: "cursor",
      supported: false,
      on: false,
      applied: false,
      reason: "no_user_scope",
    },
  ],
};

let root: Root | null = null;
let host: HTMLDivElement | null = null;

async function mount() {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<InstructionsTab />);
  });
  // Flush one round of useRetryLoad's resolution.
  await act(async () => {
    await Promise.resolve();
  });
}

beforeEach(() => {
  api.mockReset();
  apiJSON.mockReset();
  useTenantStore.setState({ tenant: "" });
  api.mockResolvedValue(payload);
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
});

const rows = () =>
  Array.from(
    document.querySelectorAll<HTMLTableRowElement>(".instr-targets tr"),
  );

describe("InstructionsTab", () => {
  it("keeps unsupported kinds and shows them with a reason", async () => {
    await mount();
    expect(rows()).toHaveLength(3);
    const unsupported = document.querySelector(".instr-unsupported");
    expect(unsupported).not.toBeNull();
    // The reason appears as prose; the raw code carries no meaning to the reader.
    expect(
      unsupported?.querySelector(".instr-badge")?.textContent,
    ).toBeTruthy();
    expect(unsupported?.textContent).not.toContain("no_user_scope");
    // No toggle on an unsupported row: something that looks pressable reads as "this works".
    expect(unsupported?.querySelector(".choice-seg")).toBeNull();
  });

  it("distinguishes written from in effect per row", async () => {
    await mount();
    expect(document.querySelectorAll(".instr-ok")).toHaveLength(1); // claude
    const fail = document.querySelector(".instr-fail");
    expect(fail).not.toBeNull();
    expect(fail?.textContent).toBeTruthy();
    expect(fail?.textContent).not.toContain("config_unreadable"); // never show the raw code
  });

  it("blocks saving once the limit is exceeded", async () => {
    await mount();
    const ta = document.querySelector<HTMLTextAreaElement>("#instr-body")!;
    const setter = Object.getOwnPropertyDescriptor(
      HTMLTextAreaElement.prototype,
      "value",
    )!.set!;
    await act(async () => {
      setter.call(ta, "x".repeat(payload.max_bytes + 1));
      ta.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const save = Array.from(
      document.querySelectorAll<HTMLButtonElement>(".instr-actions .ui-btn"),
    )[0];
    expect(save.disabled).toBe(true);
    expect(document.querySelector(".instr-over")).not.toBeNull();
    expect(apiJSON).not.toHaveBeenCalled();
  });

  it("shows a row with no file without an empty path, and previews the prompt", async () => {
    api.mockReset();
    api.mockImplementation((url: string) =>
      Promise.resolve(
        url.startsWith("api/user-notes/preview")
          ? { kind: "lcpp", path: "", exists: true, content: "PROMPTBODY" }
          : {
              ...payload,
              targets: [
                ...payload.targets,
                { kind: "lcpp", supported: true, on: true, applied: true, delivery: "prompt" },
              ],
            },
      ),
    );
    await mount();
    const row = rows()[3];
    expect(row.querySelector(".instr-where code")).toBeNull();
    // The delivery reads as prose, never as the raw code.
    expect(row.querySelector(".instr-delivery")?.textContent).not.toBe("prompt");
    const view = row.querySelector<HTMLButtonElement>(".ui-btn")!;
    await act(async () => {
      view.click();
    });
    expect(api).toHaveBeenCalledWith("api/user-notes/preview?kind=lcpp");
    expect(document.querySelector(".instr-peek-head code")).toBeNull();
    expect(document.querySelector(".instr-peek-body")?.textContent).toBe("PROMPTBODY");
  });

  it("says a path-less row applies to running sessions too, and names an empty prompt as such", async () => {
    api.mockReset();
    api.mockImplementation((url: string) =>
      Promise.resolve(
        url.startsWith("api/user-notes/preview")
          ? { kind: "lcpp", path: "", exists: true, content: "" }
          : {
              ...payload,
              targets: [
                { kind: "lcpp", supported: true, on: true, applied: true, delivery: "prompt" },
              ],
            },
      ),
    );
    await mount();
    const hints = Array.from(document.querySelectorAll(".ds-hint"), (e) => e.textContent);
    expect(hints.some((h) => h?.includes("lcpp"))).toBe(true);
    await act(async () => {
      rows()[0].querySelector<HTMLButtonElement>(".ui-btn")!.click();
    });
    expect(document.querySelector(".instr-peek-body")?.textContent).toBe(
      t("instr.peek_prompt_empty"),
    );
  });

  const area = () => document.querySelector<HTMLTextAreaElement>("#instr-body")!;
  const type = async (v: string) => {
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    await act(async () => {
      setter.call(area(), v);
      area().dispatchEvent(new Event("input", { bubbles: true }));
    });
  };
  const button = (n: number) =>
    document.querySelectorAll<HTMLButtonElement>(".instr-actions .ui-btn")[n];
  const press = async (b: HTMLButtonElement) => {
    await act(async () => {
      b.click();
    });
    await act(async () => {
      await Promise.resolve();
    });
  };
  const conflict = { error: { code: "instructions_conflict", status: 409 } };

  it("saves the text with the value the member saw", async () => {
    apiJSON.mockResolvedValue({ ...payload, text: "short\n" });
    await mount();
    await type("short\n");
    await press(button(0));
    expect(apiJSON).toHaveBeenCalledWith("api/user-notes/edit", "POST", {
      text: { was: payload.text, now: "short\n" },
    });
    expect(area().value).toBe("short\n");
    expect(button(0).disabled).toBe(true);
  });

  it("names the switches with the value shown", async () => {
    apiJSON.mockResolvedValue(payload);
    await mount();
    await press(rows()[0].querySelector<HTMLButtonElement>(".choice-seg .seg-btn:not(.seg-btn--active)")!);
    expect(apiJSON).toHaveBeenCalledWith("api/user-notes/edit", "POST", {
      targets: { claude: { was: true, now: false } },
    });
  });

  it("keeps what was typed on a conflict, shows what is saved now, and saves over that next", async () => {
    await mount();
    await type("mine\n");
    apiJSON.mockResolvedValueOnce(conflict);
    api.mockResolvedValue({ ...payload, text: "theirs\n" });
    await press(button(0));
    expect(area().value).toBe("mine\n");
    expect(document.querySelector(".instr-conflict .instr-peek-body")?.textContent).toBe("theirs\n");
    apiJSON.mockResolvedValueOnce({ ...payload, text: "mine\n" });
    await press(button(0));
    expect(apiJSON).toHaveBeenLastCalledWith("api/user-notes/edit", "POST", {
      text: { was: "theirs\n", now: "mine\n" },
    });
    expect(document.querySelector(".instr-conflict")).toBeNull();
  });

  it("keeps the base of the draft when another save's answer brings newer text", async () => {
    await mount();
    await type("mine\n");
    apiJSON.mockResolvedValueOnce({ ...payload, text: "theirs\n", enabled: false });
    await press(document.querySelector<HTMLButtonElement>('[data-settings-item="instructions.enabled"] .choice-seg .seg-btn:not(.seg-btn--active)')!);
    expect(area().value).toBe("mine\n");
    apiJSON.mockResolvedValueOnce(conflict);
    await press(button(0));
    expect(apiJSON).toHaveBeenLastCalledWith("api/user-notes/edit", "POST", {
      text: { was: payload.text, now: "mine\n" },
    });
  });

  const switchTenant = () => {
    useTenantStore.setState({ tenant: "other-tenant" });
    useScopeSwitches.setState((s) => ({ n: s.n + 1 }));
  };

  it.each([
    ["a 404", { error: { code: "http_404" } }],
    ["a conflict", conflict],
  ])("sends nothing more after the tenant is switched while %s is on its way", async (_, answer) => {
    let reply!: (v: unknown) => void;
    apiJSON.mockImplementation(() => new Promise((r) => (reply = r)));
    await mount();
    await type("mine\n");
    await press(button(0));
    api.mockClear();
    api.mockResolvedValue({ ...payload, text: "other tenant\n" });
    await act(async () => {
      switchTenant();
    });
    await act(async () => {
      reply(answer);
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(apiJSON).toHaveBeenCalledTimes(1);
    // The one read is the new tab's own load; the draft typed for the other tenant is gone.
    expect(api).toHaveBeenCalledTimes(1);
    expect(area().value).toBe("other tenant\n");
  });

  it.each([
    ["the Agent has the route", { ...payload, edit: true }],
    ["the read is not an Agent's answer", { error: { code: "http_404" } }],
  ])("does not send the old save after a 404 when %s", async (_, state) => {
    apiJSON.mockResolvedValue({ error: { code: "http_404" } });
    await mount();
    api.mockResolvedValue(state);
    await type("short\n");
    await press(button(0));
    expect(apiJSON.mock.calls.map((c) => c[1])).toEqual(["POST"]);
    expect(area().value).toBe("short\n");
  });

  it("takes one save at a time and holds the text while it is out", async () => {
    let reply!: (v: unknown) => void;
    apiJSON.mockImplementation(() => new Promise((r) => (reply = r)));
    await mount();
    await type("mine\n");
    await press(button(0));
    expect(area().readOnly).toBe(true);
    expect(button(1).disabled).toBe(true);
    await press(rows()[0].querySelector<HTMLButtonElement>(".choice-seg .seg-btn:not(.seg-btn--active)")!);
    expect(apiJSON).toHaveBeenCalledTimes(1);
    await act(async () => {
      reply({ ...payload, text: "mine\n" });
    });
    expect(area().readOnly).toBe(false);
  });

  it("saves the old way to an Agent without the edit route", async () => {
    apiJSON.mockImplementation((url: string) =>
      Promise.resolve(
        url.endsWith("/edit") ? { error: { code: "http_404" } } : { ...payload, text: "short\n" },
      ),
    );
    await mount();
    await type("short\n");
    await press(button(0));
    expect(apiJSON).toHaveBeenLastCalledWith("api/user-notes", "PUT", { text: "short\n" });
  });

  it("sends the edit again when the workspace restarted in between", async () => {
    apiJSON
      .mockResolvedValueOnce({ error: { code: "http_404" } })
      .mockResolvedValueOnce({ error: { code: "reload_required", status: 410 } })
      .mockResolvedValueOnce({ ...payload, text: "short\n" });
    await mount();
    await type("short\n");
    await press(button(0));
    expect(apiJSON.mock.calls.map((c) => c[0])).toEqual([
      "api/user-notes/edit",
      "api/user-notes",
      "api/user-notes/edit",
    ]);
    expect(area().value).toBe("short\n");
    expect(button(0).disabled).toBe(true);
  });
});
