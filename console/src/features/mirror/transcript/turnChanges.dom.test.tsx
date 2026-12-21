// Files a turn changed without naming them (TranscriptCaps.turnChanges): a row of their own under
// the answer, which says that another edit can be among them.
import { describe, it, expect, afterEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

import { ToastProvider } from "../../../ui/ToastProvider.tsx";
import { TranscriptView } from "./TranscriptView.tsx";
import { groupTurns } from "./model.ts";
import type { TranscriptCaps } from "./capabilities.ts";
import type { Turn, TurnChange } from "./types.ts";

let root: Root | null = null;
let host: HTMLDivElement | null = null;

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
});

const TURNS: Turn[] = [
  { role: "user", idx: 0, anchorId: "t1", text: "go" },
  {
    role: "assistant",
    idx: 1,
    anchorId: "t1",
    cwd: "/h/repos/r",
    parts: [{ kind: "tool", tool: "apply_patch", file: "a.ts", edits: [{ old: "1", new: "2" }] }],
  },
];

function render(change: TurnChange | null, over: Partial<TranscriptCaps> = {}) {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  const caps: TranscriptCaps = {
    agentName: "Codex",
    openFile: vi.fn(),
    openDiff: vi.fn(),
    turnChanges: change ? new Map([[change.turn, change]]) : undefined,
    ...over,
  };
  act(() =>
    root!.render(
      <ToastProvider>
        <TranscriptView groups={groupTurns(TURNS)} caps={caps} />
      </ToastProvider>,
    ),
  );
  return { rows: [...host.querySelectorAll(".mirror-turn-files")], caps };
}

const names = (row: Element) => [...row.querySelectorAll(".mtf-name")].map((n) => n.textContent);

describe("files found by comparing the working copy", () => {
  it("get their own labelled row and open as files", () => {
    const { rows, caps } = render({
      turn: "t1",
      files: [
        { path: "repos/r/gen.txt", verb: "add" },
        { path: "repos/r/old.txt", verb: "delete" },
      ],
    });
    expect(rows.map(names)).toEqual([["a.ts"], ["gen.txt", "old.txt"]]);
    expect(rows[1].querySelector(".mtf-note")?.textContent).toMatch(/may include other edits|ほかの編集を含む/);
    const [gen, old] = [...rows[1].querySelectorAll("button")];
    act(() => gen.click());
    expect(caps.openFile).toHaveBeenCalledWith("repos/r/gen.txt");
    expect(old.disabled).toBe(true);
  });

  it("wait behind a button past the first dozen", () => {
    const files = Array.from({ length: 30 }, (_, i) => ({ path: `repos/r/g${i}.txt`, verb: "add" }));
    const { rows } = render({ turn: "t1", files });
    expect(names(rows[1])).toHaveLength(12);
    act(() => [...rows[1].querySelectorAll("button")].at(-1)!.click());
    expect(names(rows[1])).toHaveLength(30);
  });

  it("say when files may be missing, even with none to list", () => {
    const { rows } = render({ turn: "t1", partial: true });
    expect(rows[1].textContent).toMatch(/may be missing|出ていない可能性/);
  });

  it("add nothing to a turn with no comparison, or where no file can be opened", () => {
    expect(render(null).rows).toHaveLength(1);
    act(() => root?.unmount());
    host?.remove();
    expect(render({ turn: "t1", partial: true }, { openFile: undefined }).rows).toHaveLength(1);
  });
});
