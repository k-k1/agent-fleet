// The files a turn changed without naming them arrive in the messages payload as `turnChanges`,
// usually on a poll that brings no turn. The whole view is mounted, so the path from the payload to
// the turn is what is tested.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

import { MirrorView } from "./MirrorView.tsx";
import { ToastProvider } from "../../ui/ToastProvider.tsx";
import { ConfirmProvider } from "../../ui/ConfirmProvider.tsx";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { setLocale } from "../../lib/i18n/index.ts";
import type { Session } from "../../types/session.ts";

const TURNS = [
  { role: "user", idx: 0, anchorId: "t1", text: "generate it" },
  { role: "assistant", idx: 1, anchorId: "t1", cwd: "/h/repos/r", parts: [{ kind: "text", text: "Generated." }] },
];
const FILE = { path: "repos/r/gen.txt", repo: "r", rel: "gen.txt", verb: "add", count: 1, lastIdx: 1, compared: true };
const CHANGES = { files: [FILE], turnChanges: [{ turn: "t1", files: [{ path: FILE.path, verb: "add" }], partial: true }], aggSig: "sig1" };

let root: Root | null = null;
let host: HTMLDivElement | null = null;
let answers: Record<string, unknown>[] = [];
let asked: string[] = [];

async function settle(rounds = 5) {
  for (let i = 0; i < rounds; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  }
}

beforeEach(() => {
  localStorage.clear();
  setLocale("en");
  asked = [];
  useWorkspaceStore.setState({ state: "running" });
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    const url = String(input);
    let body: unknown = {};
    if (url.includes("/sessions/other/messages")) body = { cursor: 2, alive: true, status: "idle", messages: TURNS };
    else if (url.includes("/sessions/tc/messages")) {
      asked.push(url);
      body = { cursor: 2, alive: true, status: "idle", ...(answers.length > 1 ? answers.shift() : answers[0]) };
    }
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

async function show(session: string) {
  if (!root) {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  }
  const meta = { name: session, kind: "codex", alive: true } as unknown as Session;
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <MirrorView paneId="p1" session={session} sessionMeta={meta} active mirror onToggleMirror={() => {}} />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
  await settle();
}

/** Coming back to the tab polls at once, without waiting for the cadence. */
async function poll() {
  const before = asked.length;
  await act(async () => void document.dispatchEvent(new Event("visibilitychange")));
  await settle();
  expect(asked.length).toBeGreaterThan(before);
}

const chips = () => [...document.querySelectorAll(".mirror-turn-files .mtf-name")].map((n) => n.textContent);

describe("turnChanges in the mirror", () => {
  it("lands on a turn already shown, stays while the Agent says nothing moved, and leaves with the session", async () => {
    answers = [{ messages: TURNS }, { messages: [], ...CHANGES }, { messages: [], aggSame: true, aggSig: "sig1" }];
    await show("tc");
    expect(document.body.textContent).toContain("Generated.");
    expect(chips()).toEqual([]);

    await poll();
    expect(chips()).toEqual(["gen.txt"]);
    expect(document.querySelector(".mirror-files .mfl-count")?.textContent).toBe("1");

    await poll();
    expect(asked.at(-1)).toContain("agg=sig1");
    expect(chips()).toEqual(["gen.txt"]);

    await show("other"); // the same turn id in another conversation
    expect(document.body.textContent).toContain("Generated.");
    expect(chips()).toEqual([]);
  });
});
