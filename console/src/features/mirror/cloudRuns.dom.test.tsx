// ADR 0126 decision 2: af-aws-exec runs that reported this session come in the messages payload
// as `cloudRuns` and are drawn in the conversation at the time they started. The whole view is
// mounted so the wiring from the payload to the timeline is what is tested.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

import { MirrorView } from "./MirrorView.tsx";
import { ToastProvider } from "../../ui/ToastProvider.tsx";
import { ConfirmProvider } from "../../ui/ConfirmProvider.tsx";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { setLocale } from "../../lib/i18n/index.ts";
import type { Session } from "../../types/session.ts";

const SESSION = "cloud-runs-session";
const TURNS = [
  { role: "user", idx: 0, ts: "2026-10-30T12:00:00Z", text: "list the buckets" },
  { role: "assistant", idx: 1, ts: "2026-10-30T12:00:05Z", parts: [{ kind: "text", text: "Listing them now." }] },
  { role: "user", idx: 2, ts: "2026-10-30T12:10:00Z", text: "thanks" },
];

let root: Root | null = null;
let host: HTMLDivElement | null = null;
let runs: unknown[] | undefined;
let turns: unknown[] = TURNS;
let status = "idle";

async function settle(rounds = 5) {
  for (let i = 0; i < rounds; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  }
}

async function until(cond: () => boolean, what: string) {
  for (let i = 0; i < 50; i++) {
    if (cond()) return;
    await settle(1);
  }
  throw new Error("timed out waiting for " + what);
}

beforeEach(() => {
  turns = TURNS;
  status = "idle";
  localStorage.clear();
  setLocale("en");
  useWorkspaceStore.setState({ state: "running" });
  runs = [
    {
      id: "1793366109333295724-c19c781c",
      provider: "aws",
      session: SESSION,
      startedAt: "2026-10-30T12:05:00Z",
      endedAt: "2026-10-30T12:05:03Z",
      profile: "prod-admin",
      account: "123456789012",
      role: "AdministratorAccess",
      region: "ap-northeast-1",
      program: "aws",
      service: "s3",
      operation: "ls",
      exitCode: 0,
      durationMs: 3000,
    },
  ];
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    const url = String(input);
    const body = url.includes(`/sessions/${SESSION}/messages`)
      ? { cursor: turns.length, alive: true, status, messages: turns, ...(runs ? { cloudRuns: runs } : {}) }
      : {};
    return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
  });
});

afterEach(async () => {
  await act(async () => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.unstubAllGlobals();
});

async function mount(kind = "claude") {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  const meta = { name: SESSION, kind, alive: true } as unknown as Session;
  await act(async () => {
    root!.render(
      <ToastProvider>
<ConfirmProvider>
        <MirrorView paneId="p1" session={SESSION} sessionMeta={meta} active mirror onToggleMirror={() => {}} />
      </ConfirmProvider>
</ToastProvider>,
    );
  });
}

describe("af-aws-exec runs in the mirror", () => {
  it("draws a run between the turns it happened between, with its identity", async () => {
    await mount();
    await until(() => !!document.querySelector(".cloud-run"), "the run row");
    const row = document.querySelector(".cloud-run")!.textContent!;
    expect(row).toContain("prod-admin");
    expect(row).toContain("123456789012 / AdministratorAccess");
    expect(row).toContain("aws s3 ls");
    const text = document.body.textContent!;
    expect(text.indexOf("123456789012")).toBeGreaterThan(text.indexOf("Listing them now."));
    expect(text.indexOf("123456789012")).toBeLessThan(text.indexOf("thanks"));
  });

  it("draws nothing when the session has no runs", async () => {
    runs = undefined;
    await mount();
    await until(() => document.body.textContent!.includes("thanks"), "the transcript");
    expect(document.querySelector(".cloud-run")).toBeNull();
  });

  it("puts the runs of a call on that call, inside the work fold, not under the reply", async () => {
    const cmd = "af-aws-exec --profile prod-admin --account 123456789012 -- bash -c 'aws s3 ls'";
    turns = [
      { role: "user", idx: 0, ts: "2026-10-30T12:00:00Z", text: "list the buckets" },
      { role: "assistant", idx: 1, ts: "2026-10-30T12:04:00Z", parts: [{ kind: "tool", tool: "Bash", info: cmd }] },
      { role: "assistant", idx: 2, ts: "2026-10-30T12:06:00Z", parts: [{ kind: "text", text: "Listing them now." }] },
      { role: "user", idx: 3, ts: "2026-10-30T12:10:00Z", text: "thanks" },
    ];
    const one = (runs as Array<Record<string, unknown>>)[0];
    runs = [one, { ...one, id: "1793366109333295725-c19c781d", startedAt: "2026-10-30T12:05:30Z" }];
    await mount();
    await until(() => document.body.textContent!.includes("thanks"), "the transcript");
    // Nothing between the turns: both runs belong to the Bash call.
    expect([...document.querySelectorAll(".cloud-run")].filter((e) => !e.closest(".mt-tool-noted"))).toEqual([]);
    const tool = [...document.querySelectorAll(".mt-tool")].find((e) => e.textContent!.includes("af-aws-exec"));
    expect(tool).toBeTruthy();
    await until(() => !!document.querySelector(".mt-tool-noted .cloud-run-head"), "the runs under the call");
    expect(document.querySelector(".mt-tool-noted .cloud-run-head")!.textContent).toContain("2 runs");
  });

  it.each([
    { label: "a multiline command", launch: { tool: "exec_command", info: "set -e", command: "set -e\naf-aws-exec --profile prod-admin -- aws s3 ls" }, attached: true },
    { label: "a double-quoted command", launch: { tool: "exec_command", info: "af-aws-exec --profile prod-admin -- aws s3 ls" }, attached: true },
    { label: "an opaque cell", launch: { tool: "exec", info: '// @exec: {"yield_time_ms": 1}' }, attached: false },
  ])("places a Codex run from $label", async ({ launch, attached }) => {
    turns = [
      TURNS[0],
      { role: "assistant", idx: 1, ts: "2026-10-30T12:01:00Z", parts: [{ kind: "tool", tool: "exec_command", info: "af-aws-exec --list" }] },
      { role: "assistant", idx: 2, ts: "2026-10-30T12:04:00Z", parts: [{ kind: "tool", ...launch, output: "Script running with cell ID 1" }] },
      { role: "assistant", idx: 3, ts: "2026-10-30T12:04:30Z", parts: [{ kind: "tool", tool: "wait", info: '{"cell_id":"1"}', output: "Script completed" }] },
      { ...TURNS[1], idx: 4, ts: "2026-10-30T12:06:00Z" },
      { ...TURNS[2], idx: 5 },
    ];
    const [run] = runs as Array<Record<string, unknown>>;
    runs = [
      run,
      { ...run, id: "second-run", startedAt: "2026-10-30T12:05:30Z", operation: "cp", refused: "confirm_required" },
      { ...run, id: "ssm-pane", startedAt: "2026-10-30T12:05:45Z", service: "ssm", operation: "start-session", identityFromSettings: true },
    ];
    await mount("codex");
    await until(() => document.body.textContent!.includes("thanks"), "the transcript");
    // Closed, the work fold counts the runs on its calls and in its work trace alike.
    expect(document.querySelector(".mt-work-head .cloud-run-count")?.textContent).toBe("2 runs");
    expect(document.querySelector(".mt-work-head .cloud-run-failed")?.textContent).toBe("1 failed");
    await act(async () => document.querySelector<HTMLButtonElement>('.mt-work-head[aria-expanded="false"]')?.click());
    const tools = document.querySelector<HTMLButtonElement>(".mt-work .mt-toolrun-head");
    expect(tools).toBeTruthy();
    if (attached) await act(async () => tools!.click());

    const heads = [...document.querySelectorAll<HTMLButtonElement>(".cloud-run-head")];
    expect(heads).toHaveLength(1);
    const [head] = heads;
    expect(head.closest(".mt-work")).toBeTruthy();
    expect(head.textContent).toContain("2 runs");
    expect(head.textContent).toContain("1 failed");
    expect(head.getAttribute("aria-expanded")).toBe("false");
    const noted = head.closest(".mt-tool-noted");
    if (attached) {
      expect(noted?.querySelector(".mt-tool")?.textContent).toContain(launch.info);
    } else {
      expect(noted).toBeNull();
      expect(head.textContent).toContain("Tool unknown");
      expect(tools!.getAttribute("aria-expanded")).toBe("false");
      await act(async () => head.click());
      const details = [...document.querySelectorAll(".mt-work .cloud-run-list .cloud-run")];
      expect(details.map((row) => row.querySelector("time")?.dateTime)).toEqual([run.startedAt, "2026-10-30T12:05:30Z"]);
      expect(details[0].textContent).toContain("prod-admin");
      expect(details[0].textContent).toContain("aws s3 ls · started");
      expect(details[1].textContent).toContain("aws s3 cp · not run: confirmation not given");
    }
    const loose = [...document.querySelectorAll(".cloud-run")].filter((row) => !row.closest(".mt-work"));
    expect(loose).toHaveLength(1);
    expect(loose[0].textContent).toContain("aws ssm start-session");
    const text = document.body.textContent!;
    expect(text.indexOf("aws ssm start-session")).toBeGreaterThan(text.indexOf("Listing them now."));
    expect(text.indexOf("aws ssm start-session")).toBeLessThan(text.indexOf("thanks"));
  });

  it.each([
    { refused: undefined, outcome: "started" },
    { refused: "confirm_required", outcome: "not run: confirmation not given" },
  ])("shows a single unmatched run in a tool-only Codex turn ($outcome)", async ({ refused, outcome }) => {
    turns = [
      TURNS[0],
      { role: "assistant", idx: 1, ts: "2026-10-30T12:04:00Z", parts: [{ kind: "tool", tool: "exec", info: "tools.exec_command({cmd})" }] },
      TURNS[2],
    ];
    const [run] = runs as Array<Record<string, unknown>>;
    runs = [{ ...run, refused }];
    await mount("codex");
    await until(() => document.body.textContent!.includes("thanks"), "the transcript");

    const heads = [...document.querySelectorAll<HTMLButtonElement>(".cloud-run-head")];
    expect(heads).toHaveLength(1);
    const [head] = heads;
    expect(head.closest("[data-turn-idx]")?.querySelector(".mt-tool")).toBeTruthy();
    expect(head.closest(".mt-work, .mt-tool-noted")).toBeNull();
    expect(head.textContent).toContain("Tool unknown");
    expect(head.textContent).toContain("1 run");
    expect(head.textContent?.includes("1 failed")).toBe(!!refused);
    expect(head.getAttribute("aria-expanded")).toBe("false");

    await act(async () => head.click());
    const rows = [...document.querySelectorAll(".cloud-run-list .cloud-run")];
    expect(rows).toHaveLength(1);
    const [row] = rows;
    expect(row.querySelector("time")?.dateTime).toBe(run.startedAt);
    expect(row.textContent).toContain("prod-admin");
    expect(row.textContent).toContain("aws s3 ls · " + outcome);
  });

  const click = (sel: string) => act(async () => document.querySelector<HTMLButtonElement>(sel)!.click());
  const badge = (sel: string) => document.querySelector(sel + " .cloud-run-badge");

  it.each([
    { provider: "aws", label: "AWS", wrapper: "af-aws-exec" },
    { provider: "gcp", label: "Google Cloud", wrapper: "af-gcloud-exec" },
  ])("says on a closed fold that $label runs are inside, and shows each run once when opened", async ({ provider, label, wrapper }) => {
    const cmd = wrapper + " --profile prod-admin -- ./deploy.sh";
    turns = [
      TURNS[0],
      {
        role: "assistant", idx: 1, ts: "2026-10-30T12:04:00Z",
        parts: [{ kind: "tool", tool: "Bash", info: cmd }, { kind: "tool", tool: "Bash", info: cmd }, { kind: "tool", tool: "Read", info: "log" }],
      },
      { role: "assistant", idx: 2, ts: "2026-10-30T12:06:00Z", parts: [{ kind: "text", text: "Deployed." }] },
      { ...TURNS[2], idx: 3 },
    ];
    const [run] = runs as Array<Record<string, unknown>>;
    const one = { ...run, provider };
    runs = [one, { ...one, id: "second", startedAt: "2026-10-30T12:05:30Z", refused: "confirm_required" }];
    await mount();
    await until(() => !!badge(".mt-work-head"), "the badge on the work fold");

    const work = badge(".mt-work-head")!;
    expect(work.querySelector('[role="img"]')?.getAttribute("aria-label")).toBe(label);
    expect(work.querySelector(".cloud-run-count")?.textContent).toBe("2 runs");
    expect(work.querySelector(".cloud-run-failed")?.textContent).toBe("1 failed");

    await click(".mt-work-head");
    expect(badge(".mt-work-head")).toBeNull();
    const tools = badge(".mt-toolrun-head")!;
    expect(tools.querySelector(".cloud-run-count")?.textContent).toBe("2 runs");
    expect(tools.querySelector(".cloud-run-failed")?.textContent).toBe("1 failed");

    await click(".mt-toolrun-head");
    expect(document.querySelector(".cloud-run-badge")).toBeNull();
    const heads = [...document.querySelectorAll(".cloud-run-head")];
    expect(heads).toHaveLength(1);
    expect(heads[0].closest(".mt-tool-noted")).toBeTruthy();
    expect(heads[0].textContent).toContain("2 runs");
  });

  it("leaves the folds of a turn without runs as they were", async () => {
    turns = [
      TURNS[0],
      { role: "assistant", idx: 1, ts: "2026-10-30T12:04:00Z", parts: [{ kind: "tool", tool: "Bash", info: "ls" }, { kind: "tool", tool: "Read", info: "log" }] },
      { role: "assistant", idx: 2, ts: "2026-10-30T12:06:00Z", parts: [{ kind: "text", text: "Done." }] },
      { ...TURNS[2], idx: 3 },
    ];
    runs = undefined;
    await mount();
    await until(() => document.body.textContent!.includes("thanks"), "the transcript");
    expect(document.querySelector(".mt-work-head")!.textContent).toBe("Working steps2 tools");
    await click(".mt-work-head");
    expect(document.querySelector(".mt-toolrun-head")!.textContent).toBe("2 toolsBash · Read");
    expect(document.querySelector(".cloud-run-badge")).toBeNull();
  });

  it.each([
    { label: "once the turn is over", now: "idle", onCall: true },
    { label: "not while the new turn is running", now: "working", onCall: false },
  ])("moves a background run onto the earlier call $label", async ({ now, onCall }) => {
    status = now;
    turns = [
      TURNS[0],
      { role: "assistant", idx: 1, ts: "2026-10-30T12:01:00Z", parts: [{ kind: "tool", tool: "Bash", info: "./wait-then-deploy.sh" }] },
      { role: "user", idx: 2, ts: "2026-10-30T12:04:00Z", text: "thanks" },
      { role: "assistant", idx: 3, ts: "2026-10-30T12:04:30Z", parts: [{ kind: "text", text: "You are welcome." }] },
    ];
    await mount();
    await until(() => !!document.querySelector(".cloud-run"), "the run row");
    await settle();
    expect(!!document.querySelector(".mt-tool-noted .cloud-run")).toBe(onCall);
  });

  // The row is hidden from the transcript, so only the view's wiring can tell the placement of it.
  it("moves no background run past a Codex command it does not show", async () => {
    const ls = { kind: "tool", tool: "exec_command", info: "ls" };
    turns = [
      TURNS[0],
      { role: "assistant", idx: 1, ts: "2026-10-30T12:01:00Z", parts: [ls] },
      { role: "assistant", idx: 2, ts: "2026-10-30T12:02:00Z", parts: [{ ...ls, info: "./start.sh", codexExecId: "nested" }] },
      { role: "user", idx: 3, ts: "2026-10-30T12:04:00Z", text: "thanks" },
      { role: "assistant", idx: 4, ts: "2026-10-30T12:04:30Z", parts: [{ kind: "text", text: "You are welcome." }] },
    ];
    await mount("codex");
    await until(() => !!document.querySelector(".cloud-run"), "the run row");
    await settle();
    expect(document.querySelector(".mt-tool-noted .cloud-run")).toBeNull();
    expect(document.body.textContent).not.toContain("./start.sh");
  });
});
