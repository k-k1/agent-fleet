// The memo queue's agent picker lists only the kinds the credential policy allows and the member
// has not switched off (ADR 0138 D10a), like the schedule editor; a kind with nothing usable is out.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { MemoQueue } from "../../types/memo.ts";
import { fmtDateTime } from "../../lib/intl.ts";

let liveKinds: Record<string, unknown>[] = [];
let restricted = false;
let profilesAnswer: unknown = {};
vi.mock("../../core/api/client.ts", () => ({
  api: async (url: string) =>
    url.includes("agents/kinds") ? { kinds: liveKinds, access: { policyConfirmed: true, restricted } } : url === "api/ssm/profiles" ? profilesAnswer : {},
  apiJSON: async () => ({}),
  getTenant: () => "",
  getUser: () => "",
  errText: (e: { message?: string }) => e?.message ?? "",
  errDetail: (e: { message?: string }) => e?.message ?? "",
  isTransientErr: () => false,
}));
const memoQueuePut = vi.fn(async (_id: string, _body: unknown): Promise<unknown> => ({}));
let repoAnswer: unknown = {};
let approveGate: Promise<unknown> = Promise.resolve({});
const memoRepoApprove = vi.fn((_id: string, _body: unknown) => approveGate);
vi.mock("./api.ts", () => ({
  memoQueuePut: (id: string, body: unknown) => memoQueuePut(id, body),
  memoQueueDelete: vi.fn(),
  memoRepoSettings: async () => repoAnswer,
  memoRepoApprove: (id: string, body: unknown) => memoRepoApprove(id, body),
  memoRepoExport: vi.fn(),
}));

const { MemoQueueSettingsModal } = await import("./MemoQueueSettingsModal.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { queueScope, useQueueSettingsCache } = await import("./queueSettingsCache.ts");
const { readQueue } = await import("./queues.ts");
const { t } = await import("../../lib/i18n/index.ts");
const { getSettings, setSettings } = await import("../../lib/settings.ts");
const { CATALOG_REFRESH_MS } = await import("../settings/credentials/memberCatalog.ts");

const saveDefaultRoute = (route?: string, connection?: string) => setSettings({ agentLaunchDefaults: { ...getSettings().agentLaunchDefaults, claude: { ...getSettings().agentLaunchDefaults.claude, route: route ? { route, ...(connection ? { connection } : {}) } : undefined } } });
// A claude the policy allows only the deployment's route, with budget left or used up.
const providedOnly = (usedUp: boolean) => ({
  kind: "claude",
  ...(usedUp ? { usableRoutes: [] } : { routes: ["bedrock-deployment"], usableRoutes: ["bedrock-deployment"] }),
  providedRoutes: [{ route: "bedrock-deployment", models: [], remainingMicro: usedUp ? 0 : 1, reset: "2027-01-01T00:00:00Z", exhausted: usedUp }],
});

let root: Root | null = null;
let host: HTMLDivElement;

async function render(repo = "", onClose: () => void = () => {}, queue: MemoQueue | undefined = undefined): Promise<void> {
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <MemoQueueSettingsModal categoryName="c" categoryId="cat1" repo={repo} queue={queue} tenantEnabled destinations={[]} onClose={onClose} onChanged={() => {}} />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
  for (let i = 0; i < 5; i++) await act(async () => void (await new Promise((r) => setTimeout(r, 0))));
}

const acceptBox = () => {
  const label = [...document.querySelectorAll("label")].find((l) => l.textContent?.includes("承認なしで受け付ける") || l.textContent?.includes("without approval"));
  return label?.querySelector<HTMLInputElement>("input[type=checkbox]") ?? null;
};

const agentOptions = () => [...document.querySelectorAll<HTMLOptionElement>("#memo-q-agent option")].map((o) => o.value);

beforeEach(() => {
  useWorkspaceStore.setState({ state: "running" } as never);
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  restricted = false;
  profilesAnswer = {};
  saveDefaultRoute(undefined);
  act(() => root?.unmount());
  root = null;
  host.remove();
});

// The catalogue's own periodic refresh, without waiting for it (vi.useFakeTimers before render).
async function refreshCatalog() {
  await act(async () => void vi.advanceTimersByTime(CATALOG_REFRESH_MS));
  for (let i = 0; i < 5; i++) await act(async () => void (await new Promise((r) => setTimeout(r, 0))));
}

describe("MemoQueueSettingsModal agent picker", () => {
  it("lists only allowed kinds with something usable", async () => {
    liveKinds = [{ kind: "claude", usableRoutes: ["anthropic-api"] }, { kind: "codex", usableRoutes: [] }, { kind: "agy" }];
    await render();
    const opts = agentOptions();
    expect(opts).toContain("agy");
    expect(opts).not.toContain("codex");
    expect(opts).not.toContain("cursor");
  });
});

describe("MemoQueueSettingsModal used-up provided route", () => {
  const hint = () => document.querySelector(".launch-used-up-kind")?.textContent ?? null;

  it("says why the saved default's agent left the picker and when it returns", async () => {
    restricted = true;
    saveDefaultRoute("bedrock-deployment");
    liveKinds = [providedOnly(true), { kind: "agy" }];
    await render();
    expect(hint()).toContain("Claude Code");
    expect(hint()).toContain(fmtDateTime(new Date("2027-01-01T00:00:00Z")));
  });

  // A run names no route: without that default the reset would not bring the agent back.
  it("promises no return without a saved default to run on", async () => {
    restricted = true;
    liveKinds = [providedOnly(true), { kind: "agy" }];
    await render();
    expect(hint()).toBeNull();
  });
});

describe("MemoQueueSettingsModal agents a run can start without naming a route", () => {
  it("leaves out an agent that has only a route to be chosen, and starts a new queue on another", async () => {
    restricted = true;
    liveKinds = [providedOnly(false), { kind: "agy" }];
    await render();
    expect(agentOptions()).toEqual(["agy"]);
    expect(document.querySelector<HTMLSelectElement>("#memo-q-agent")!.value).toBe("agy");
  });

  it("offers it once a usable default route is saved", async () => {
    restricted = true;
    saveDefaultRoute("bedrock-deployment");
    liveKinds = [providedOnly(false), { kind: "agy" }];
    await render();
    expect(agentOptions()).toContain("claude");
  });

  // Unrestricted the Agent refuses nothing, and the CLI may hold a login the catalogue cannot see.
  it("takes no agent away without a restriction", async () => {
    liveKinds = [{ kind: "claude", usableRoutes: ["anthropic-api"] }, { kind: "agy" }];
    await render();
    expect(agentOptions()).toContain("claude");
  });

  it("keeps an agent the member chose when a refresh takes it off", async () => {
    restricted = true;
    saveDefaultRoute("bedrock-deployment");
    liveKinds = [providedOnly(false), { kind: "agy" }];
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    await render();
    const sel = () => document.querySelector<HTMLSelectElement>("#memo-q-agent")!;
    for (const v of ["agy", "claude"])
      await act(async () => {
        sel().value = v;
        sel().dispatchEvent(new Event("change", { bubbles: true }));
      });
    liveKinds = [providedOnly(true), { kind: "agy" }];
    await refreshCatalog();
    expect(document.querySelector(".launch-used-up-kind")).not.toBeNull(); // the new answer arrived
    expect(sel().value).toBe("claude");
    vi.useRealTimers();
  });

  it("keeps the queue's own agent when its settings carry the route", async () => {
    restricted = true;
    liveKinds = [providedOnly(false), { kind: "codex" }];
    await render("", () => {}, { agentKind: "claude", route: "bedrock-deployment" } as MemoQueue);
    const sel = document.querySelector<HTMLSelectElement>("#memo-q-agent")!;
    await act(async () => {
      sel.value = "codex";
      sel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(agentOptions()).toContain("claude");
  });
});

describe("MemoQueueSettingsModal route and agent on save", () => {
  const pick = async (v: string) =>
    act(async () => {
      const sel = document.querySelector<HTMLSelectElement>("#memo-q-agent")!;
      sel.value = v;
      sel.dispatchEvent(new Event("change", { bubbles: true }));
    });
  const save = async () => {
    await act(async () => void document.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    for (let i = 0; i < 5; i++) await act(async () => void (await new Promise((r) => setTimeout(r, 0))));
  };
  const sentRoute = () => (memoQueuePut.mock.calls.at(-1)![1] as { route: string }).route;
  const stored = { agentKind: "claude", route: "bedrock", instruction: "x", spendCapUsd: 0, openMinutes: 0, openAfter: 0 } as MemoQueue;

  it("drops the stored route with another agent, and keeps it for its own", async () => {
    liveKinds = [{ kind: "claude" }, { kind: "opencode" }];
    memoQueuePut.mockClear();
    await render("", () => {}, stored);
    await pick("opencode");
    await save();
    expect(sentRoute()).toBe("");
    await pick("claude");
    await save();
    expect(sentRoute()).toBe("bedrock");
  });

  const enable = async () => {
    const box = [...document.querySelectorAll("label")].find((l) => l.textContent?.includes(t("memo.q_enabled")))!.querySelector("input")!;
    await act(async () => box.click());
    const text = document.getElementById("memo-q-instruction") as HTMLTextAreaElement;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(text, "do it");
      text.dispatchEvent(new Event("input", { bubbles: true }));
    });
  };
  const refusal = () => document.body.textContent!.includes(t("memo.q_err_no_agent", { kind: "claude" }));
  const saveButton = () => document.querySelector<HTMLButtonElement>('.ui-modal-foot button[type="submit"]')!;

  it("does not turn on a new queue no agent can run", async () => {
    restricted = true;
    liveKinds = [providedOnly(false)];
    memoQueuePut.mockClear();
    await render();
    expect(saveButton().disabled).toBe(false);
    await enable();
    expect(refusal()).toBe(true);
    expect(saveButton().disabled).toBe(true);
    await save();
    expect(memoQueuePut).not.toHaveBeenCalled();
  });

  it("refuses nothing while there is no catalogue to judge by", async () => {
    useWorkspaceStore.setState({ state: "stopped" } as never);
    await render();
    await enable();
    expect(refusal()).toBe(false);
    expect(saveButton().disabled).toBe(false);
  });

  it("turns on a new queue whose agent only waits for its budget", async () => {
    restricted = true;
    saveDefaultRoute("bedrock-deployment");
    liveKinds = [providedOnly(true)];
    await render();
    await enable();
    expect(refusal()).toBe(false);
    expect(saveButton().disabled).toBe(false);
  });

  it("does not turn on a new queue whose model the saved Bedrock default cannot run", async () => {
    restricted = true;
    saveDefaultRoute("bedrock-deployment");
    liveKinds = [{ ...providedOnly(false), providedRoutes: [{ route: "bedrock-deployment", models: ["anthropic.a"], remainingMicro: 100, reset: "2027-01-01T00:00:00Z" }] }];
    await render();
    await enable();
    expect(saveButton().disabled).toBe(true);
    expect(document.body.textContent).toContain(t("memo.q_model_saved_default", { agent: "claude" }));
    const model = document.querySelector<HTMLInputElement>("#memo-q-model")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(model, "anthropic.a");
      model.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(saveButton().disabled).toBe(false);
  });

  it("takes a listed model the month's budget cannot pay for: the run is later", async () => {
    restricted = true;
    saveDefaultRoute("bedrock-deployment");
    liveKinds = [{ ...providedOnly(false), providedRoutes: [{ route: "bedrock-deployment", models: ["anthropic.a"], remainingMicro: 1, reset: "2027-01-01T00:00:00Z", reservations: [{ model: "anthropic.a", minMicro: 500 }] }] }];
    await render("", () => {}, { ...stored, route: "", agentKind: "claude", model: "anthropic.a" });
    expect(document.body.textContent).not.toContain(t("memo.q_model_saved_default", { agent: "claude" }));
  });

  it("moves a new queue off an agent whose saved profile is gone, and says why", async () => {
    restricted = true;
    saveDefaultRoute("bedrock", "gone@us-east-1");
    profilesAnswer = [{ id: "other", modelRoute: true }];
    liveKinds = [{ kind: "claude", routes: ["bedrock"], usableRoutes: ["bedrock"] }, { kind: "agy" }];
    await render();
    expect(agentOptions()).toEqual(["agy"]);
    expect(document.querySelector<HTMLSelectElement>("#memo-q-agent")!.value).toBe("agy");
    expect(document.querySelector(".launch-saved-default-gone")?.textContent).toContain("Claude Code");
  });

  it("flags no model on a queue whose saved profile is gone", async () => {
    restricted = true;
    saveDefaultRoute("bedrock", "gone@us-east-1");
    profilesAnswer = [{ id: "other", modelRoute: true }];
    liveKinds = [{ kind: "claude", routes: ["bedrock"], usableRoutes: ["bedrock"] }, { kind: "agy" }];
    await render("", () => {}, { ...stored, route: "", agentKind: "claude" });
    expect(document.querySelector(".launch-saved-default-gone")).not.toBeNull();
    expect(document.body.textContent).not.toContain(t("memo.q_model_saved_default", { agent: "claude" }));
  });

  it("says the connection is gone, not to enter a model, when the last profile is unmarked", async () => {
    restricted = true;
    saveDefaultRoute("bedrock", "gone@us-east-1");
    profilesAnswer = [];
    liveKinds = [{ kind: "claude", routes: ["bedrock"], usableRoutes: [] }, { kind: "agy" }];
    await render("", () => {}, { ...stored, route: "", agentKind: "claude", model: "opus" });
    expect(document.querySelector(".launch-saved-default-gone")?.textContent).toContain("Claude Code");
    expect(document.body.textContent).not.toContain(t("memo.q_model_saved_default", { agent: "claude" }));
  });

  it("does not call a default gone when the queue names a route of its own", async () => {
    restricted = true;
    saveDefaultRoute("bedrock", "gone@us-east-1");
    profilesAnswer = [];
    liveKinds = [{ kind: "claude", routes: ["bedrock-deployment", "bedrock"], usableRoutes: ["bedrock-deployment"], providedRoutes: [{ route: "bedrock-deployment", models: ["anthropic.a"], remainingMicro: 1, reset: "2027-01-01T00:00:00Z" }] }];
    memoQueuePut.mockClear();
    await render("", () => {}, { ...stored, route: "bedrock-deployment", agentKind: "claude", model: "anthropic.a" });
    expect(document.querySelector(".launch-saved-default-gone")).toBeNull();
    await save();
    expect(sentRoute()).toBe("bedrock-deployment");
  });

  it("says nothing of a saved default without a connection when nothing is restricted", async () => {
    saveDefaultRoute("bedrock");
    liveKinds = [{ kind: "claude", routes: ["bedrock"], usableRoutes: ["bedrock"] }];
    await render("", () => {}, { ...stored, route: "", agentKind: "claude" });
    expect(document.querySelector(".launch-saved-default-gone")).toBeNull();
  });

  it("leaves an existing queue editable", async () => {
    restricted = true;
    liveKinds = [providedOnly(false)];
    await render("", () => {}, { ...stored, route: "", enabled: true });
    expect(refusal()).toBe(false);
    expect(saveButton().disabled).toBe(false);
  });
});

describe("MemoQueueSettingsModal field explanations", () => {
  it("keeps the static explanation behind ⓘ and the validation error inline", async () => {
    await render();
    const budget = document.getElementById("memo-q-budget") as HTMLInputElement;
    const info = budget.closest(".ui-field")!.querySelector<HTMLButtonElement>(".ui-field-info")!;
    const panel = document.getElementById(info.getAttribute("aria-describedby")!)!;
    expect(panel.textContent).toMatch(/0/);
    expect(panel.hidden).toBe(true);
    await act(async () => info.click());
    expect(panel.hidden).toBe(false);
    // No hint line sits under the field while the form is valid.
    expect(budget.closest(".ui-field")!.querySelectorAll(".ui-field-hint:not(.ui-field-info-panel)").length).toBe(0);
  });
});

describe("MemoQueueSettingsModal spacing guard", () => {
  // `.memo-q-narrow` sets `flex: 0 0 9em`, which is a width only inside a row. As a direct child of
  // the column-flex form it became a 9em-tall box: the blank band under the follow-up limit.
  it("renders no empty hint and keeps every narrow field inside a row", async () => {
    await render();
    const radio = (i: number) => document.querySelectorAll<HTMLInputElement>('input[name="memo-q-when"]')[i];
    // The window and threshold run modes add fields that "always" does not render.
    await act(async () => radio(2).click());
    expect(document.getElementById("memo-q-open-after")!.closest(".ui-field")!.classList.contains("memo-q-narrow")).toBe(false);
    await act(async () => radio(1).click());
    expect(document.getElementById("memo-q-open-minutes")).not.toBeNull();
    const empty = [...document.querySelectorAll(".ui-field-hint")].filter((h) => !h.textContent?.trim());
    expect(empty.length).toBe(0);
    const narrow = [...document.querySelectorAll(".memo-q-narrow")];
    expect(narrow.length).toBeGreaterThan(0);
    for (const n of narrow) expect(n.parentElement!.classList.contains("ui-field-row")).toBe(true);
    // The follow-up limit stands alone: capped on the input, not by a narrow field.
    expect(document.getElementById("memo-q-continuation")!.closest(".ui-field")!.classList.contains("memo-q-narrow")).toBe(false);
  });
});

describe("MemoQueueSettingsModal accept-from-own-sessions switch", () => {
  it("is off by default, carries the warning text, and goes into the PUT body when turned on", async () => {
    liveKinds = [{ kind: "claude", usableRoutes: ["anthropic-api"] }];
    memoQueuePut.mockClear();
    await render();
    const box = acceptBox();
    expect(box).not.toBeNull();
    expect(box!.checked).toBe(false);
    // The spoofing risk is a warning: shown at once, not behind ⓘ.
    const warn = box!.closest(".ui-field")!.querySelector<HTMLElement>(".ui-field-hint--warn")!;
    expect(warn.hidden).toBe(false);
    expect(warn.textContent).toMatch(/なりすま|pass itself off/);
    const save = async () => {
      await act(async () => {
        document.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      });
      for (let i = 0; i < 3; i++) await act(async () => void (await new Promise((r) => setTimeout(r, 0))));
    };
    await save();
    expect(memoQueuePut).toHaveBeenLastCalledWith("cat1", expect.objectContaining({ acceptOwnSessions: false }));
    await act(async () => {
      box!.click();
    });
    expect(acceptBox()!.checked).toBe(true);
    await save();
    expect(memoQueuePut).toHaveBeenLastCalledWith("cat1", expect.objectContaining({ acceptOwnSessions: true }));
  });
});

describe("MemoQueueSettingsModal refused save of an old form", () => {
  const flush = async () => {
    for (let i = 0; i < 5; i++) await act(async () => void (await new Promise((r) => setTimeout(r, 0))));
  };
  const submit = async () => {
    await act(async () => void document.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    await flush();
  };
  const type = async (id: string, v: string) => {
    const el = document.getElementById(id) as HTMLInputElement | HTMLTextAreaElement;
    const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    await act(async () => {
      Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(el, v);
      el.dispatchEvent(new Event("input", { bubbles: true }));
    });
  };
  const cancel = () => [...document.querySelectorAll<HTMLButtonElement>(".ui-modal-foot button")].find((b) => b.textContent === t("common.cancel"))!;
  const submitBtn = () => document.querySelector<HTMLButtonElement>('.ui-modal-foot button[type="submit"]')!;
  const sent = () => memoQueuePut.mock.calls.at(-1)![1] as { revision: string; spendCapUsd: number; instruction: string };
  const budget = () => document.querySelector<HTMLInputElement>("#memo-q-budget");
  let changed = 0;

  // The way the sections host it: the row follows the shared cache, and closing takes it away.
  function Host() {
    const q = useQueueSettingsCache((st) => st.queues.find((x) => x.categoryId === "cat1"));
    const [open, setOpen] = useState(true);
    return (
      <>
        <button id="reopen" onClick={() => setOpen(true)} />
        {open && (
          <MemoQueueSettingsModal categoryName="c" categoryId="cat1" repo="app" queue={q} tenantEnabled destinations={[]} onClose={() => setOpen(false)} onChanged={() => changed++} />
        )}
      </>
    );
  }
  const read = async (revision: string, spendCapUsd: number) =>
    act(async () => {
      const queue = readQueue({ categoryId: "cat1", instruction: "x", spendCapUsd, revision })!;
      useQueueSettingsCache.getState().publish(queueScope(), useQueueSettingsCache.getState().begin(), { tenantEnabled: true, repoSettings: true, queues: [queue] });
    });
  const reopen = async () => {
    await act(async () => document.getElementById("reopen")!.click());
    await flush();
  };
  const open = async () => {
    await act(async () => root!.render(<ToastProvider><ConfirmProvider><Host /></ConfirmProvider></ToastProvider>));
    await flush();
  };

  beforeEach(() => {
    changed = 0;
    liveKinds = [{ kind: "claude" }];
    useQueueSettingsCache.getState().reset();
    memoQueuePut.mockReset();
    // The Control Plane holds r2, the approved settings: a save made from anything else is refused.
    memoQueuePut.mockImplementation(async (_id, body) =>
      (body as { revision: string }).revision === "r2"
        ? { ...(body as object), categoryId: "cat1", revision: "r3" }
        : { error: { code: "memo_queue_settings_stale", message: "changed" } },
    );
  });
  afterEach(() => {
    memoQueuePut.mockReset();
    memoQueuePut.mockImplementation(async () => ({}));
    useQueueSettingsCache.getState().reset();
  });

  it("sends nothing over an approval that a refresh overtook, and keeps what was typed", async () => {
    // The read after the timed-out approval was served before it committed: it holds the old row.
    useQueueSettingsCache.getState().markUnsure(queueScope(), "cat1");
    await read("r1", 60);
    await open();
    await type("memo-q-instruction", "my long text");
    await submit();
    expect(sent().revision).toBe("r1");
    expect(document.querySelector('.ui-modal-foot [role="alert"]')!.textContent).toBe(t("memo.q_outdated"));
    expect((document.getElementById("memo-q-instruction") as HTMLTextAreaElement).value).toBe("my long text");
    expect(submitBtn().disabled).toBe(true);
    expect(changed).toBe(1);
    // The current row arriving under the open form does not lend the old draft its revision.
    await read("r2", 30);
    expect(budget()!.value).toBe("60");
    await submit();
    expect(memoQueuePut).toHaveBeenCalledTimes(1);

    await act(async () => cancel().click());
    await reopen();
    expect(budget()!.value).toBe("30");
    await submit();
    expect(sent()).toMatchObject({ revision: "r2", spendCapUsd: 30 });
    expect(useQueueSettingsCache.getState().queues[0].revision).toBe("r3");
  });

  it("locks the approval and the removal of a refused form too", async () => {
    repoAnswer = {
      categoryId: "cat1",
      commit: "c0ffeec0ffeec0ffeec0ffeec0ffeec0ffeec0ff",
      found: true,
      entry: true,
      approvalTag: "t1",
      errors: [],
      warnings: [],
      diffs: [{ key: "batch", field: "batch", line: 4, current: 1, file: 2, raise: false }],
    };
    await read("r1", 60);
    await open();
    await act(async () => document.querySelector<HTMLButtonElement>(".memo-reposet-head button:not(.ui-field-info)")!.click());
    await flush();
    const locked = () =>
      [
        document.querySelector<HTMLButtonElement>(".memo-reposet-card .ui-btn-primary")!,
        document.querySelector<HTMLInputElement>(".memo-reposet-card input[type=checkbox]")!,
        [...document.querySelectorAll<HTMLButtonElement>(".ui-modal-foot button")].find((b) => b.textContent === t("memo.q_remove"))!,
      ].map((el) => el.disabled);
    expect(locked()).toEqual([false, false, false]);
    await submit(); // nothing edited: the approval is not merely held by unsaved edits
    expect(locked()).toEqual([true, true, true]);
  });

  it("pins the revision of the row the form was opened on", async () => {
    await read("r1", 60);
    await open();
    await read("r2", 30);
    await submit();
    expect(sent()).toMatchObject({ revision: "r1", spendCapUsd: 60 });
  });

  it("waits for a new read when it is opened again before the current settings arrived", async () => {
    await read("r1", 60);
    await open();
    await submit();
    await act(async () => cancel().click());
    expect(changed).toBe(2);
    await reopen();
    expect(budget()).toBeNull();
    expect(document.body.textContent).toContain(t("memo.q_rereading"));
    await read("r2", 30);
    await flush();
    expect(budget()!.value).toBe("30");
  });

  it("sends an empty revision for a category without settings", async () => {
    await open();
    await submit();
    expect(sent().revision).toBe("");
    expect(submitBtn().disabled).toBe(true);
  });
});

describe("MemoQueueSettingsModal repository settings card", () => {
  const flush = async () => {
    for (let i = 0; i < 5; i++) await act(async () => void (await new Promise((r) => setTimeout(r, 0))));
  };
  const submit = async () => {
    await act(async () => {
      document.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    await flush();
  };
  const checkFile = async () => {
    await act(async () => document.querySelector<HTMLButtonElement>(".memo-reposet-head button:not(.ui-field-info)")!.click());
    await flush();
  };
  const approveBtn = () => document.querySelector<HTMLButtonElement>(".memo-reposet-card .ui-btn-primary")!;

  beforeEach(() => {
    liveKinds = [{ kind: "claude", usableRoutes: ["anthropic-api"] }];
    useQueueSettingsCache.getState().reset();
    useQueueSettingsCache.setState({ repoSettings: true });
    memoQueuePut.mockClear();
    memoRepoApprove.mockClear();
    repoAnswer = {
      categoryId: "cat1",
      commit: "c0ffeec0ffeec0ffeec0ffeec0ffeec0ffeec0ff",
      found: true,
      entry: true,
      approvalTag: "t1",
      errors: [],
      warnings: [],
      diffs: [{ key: "batch", field: "batch", line: 4, current: 1, file: 2, raise: false }],
    };
  });
  // The cache is shared by every test of the file: a test that leaves a category unsure would
  // open the next one's dialog on the "reading again" screen.
  afterEach(() => useQueueSettingsCache.getState().reset());

  it("is not shown for a category without a repository", async () => {
    await render("");
    expect(document.querySelector(".memo-reposet")).toBeNull();
  });

  // A space has no repository: no settings file to read, and its runs start in the space itself,
  // so the worktree switch would claim something the Control Plane ignores.
  it("is not shown for a space, and neither is the worktree switch", async () => {
    await render("spaces/app");
    expect(document.querySelector(".memo-reposet")).toBeNull();
    expect(document.body.textContent).not.toContain(t("memo.q_worktree"));
    await render("app");
    expect(document.querySelector(".memo-reposet")).not.toBeNull();
    expect(document.body.textContent).toContain(t("memo.q_worktree"));
  });

  it("does not save the dialog while an approval is on its way", async () => {
    let finish: (v: unknown) => void = () => {};
    approveGate = new Promise((r) => (finish = r));
    let closed = 0;
    await render("app", () => closed++);
    await checkFile();
    await act(async () => approveBtn().click());
    expect(memoRepoApprove).toHaveBeenCalledTimes(1);
    await submit();
    expect(memoQueuePut).not.toHaveBeenCalled();
    await act(async () => finish({ categoryId: "cat1" }));
    await flush();
    expect(memoQueuePut).not.toHaveBeenCalled();
    expect(closed).toBe(1);
  });

  it("never saves the old draft after an approval whose answer was lost", async () => {
    approveGate = Promise.reject(new TypeError("network"));
    approveGate.catch(() => {});
    let closed = 0;
    await render("app", () => closed++);
    await checkFile();
    await act(async () => approveBtn().click());
    await flush();
    expect(closed).toBe(1);
    // The form is gone until the settings are read again, so nothing can be sent from it.
    expect(document.querySelector("form")).toBeNull();
    expect(memoQueuePut).not.toHaveBeenCalled();
  });

  it("marks the settings unsure after a lost answer, and opens again only from a row read after it", async () => {
    approveGate = Promise.reject(new TypeError("network"));
    approveGate.catch(() => {});
    const old = readQueue({ categoryId: "cat1", instruction: "x", spendCapUsd: 60 })!;
    useQueueSettingsCache.getState().reset();
    useQueueSettingsCache.getState().publish(queueScope(), useQueueSettingsCache.getState().begin(), { tenantEnabled: true, repoSettings: true, queues: [old] });
    await render("app", () => {}, old);
    await checkFile();
    await act(async () => approveBtn().click());
    await flush();
    expect(useQueueSettingsCache.getState().unsure).toEqual(["cat1"]);
    // Opened again, the way the sections do: the row comes from the shared cache, which still
    // holds the one from before the approval. No form, nothing to save.
    function Live() {
      const q = useQueueSettingsCache((st) => st.queues.find((x) => x.categoryId === "cat1"));
      return <MemoQueueSettingsModal categoryName="c" categoryId="cat1" repo="app" queue={q} tenantEnabled destinations={[]} onClose={() => {}} onChanged={() => {}} />;
    }
    await act(async () => root!.unmount());
    root = createRoot(host);
    await act(async () => root!.render(<ToastProvider><ConfirmProvider><Live /></ConfirmProvider></ToastProvider>));
    await flush();
    expect(document.querySelector("#memo-q-budget")).toBeNull();
    expect(document.querySelector("form")).toBeNull();
    // A read begun after the mark lands with the approved value: the form opens from it.
    const fresh = readQueue({ categoryId: "cat1", instruction: "x", spendCapUsd: 30 })!;
    await act(async () =>
      useQueueSettingsCache.getState().publish(queueScope(), useQueueSettingsCache.getState().begin(), { tenantEnabled: true, repoSettings: true, queues: [fresh] }),
    );
    await flush();
    expect(document.querySelector<HTMLInputElement>("#memo-q-budget")!.value).toBe("30");
  });

  it("asks to save or cancel edits before an approval, which would drop them", async () => {
    await render("app");
    await checkFile();
    expect(approveBtn().disabled).toBe(false);
    const box = acceptBox()!;
    await act(async () => box.click());
    expect(approveBtn().disabled).toBe(true);
    expect(document.querySelector(".memo-reposet-foot-hint")!.hasAttribute("data-invalid")).toBe(true);
    await act(async () => box.click());
    expect(approveBtn().disabled).toBe(false);
  });
});
