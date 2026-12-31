// The project's text is folded only in the turn the Agent put it into (Turn.project).
import { afterEach, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

vi.mock("../../viewer/MarkdownView.tsx", () => ({
  MarkdownView: ({ source }: { source?: string }) => <div className="markdown">{source}</div>,
}));
import { TranscriptView } from "./TranscriptView.tsx";
import { groupTurns } from "./model.ts";
import type { TranscriptCaps } from "./capabilities.ts";
import type { Turn } from "./types.ts";

let root: Root;
let host: HTMLDivElement;
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const text = '[agent-fleet:project id=prj_1] Context.\nProject: "Shop"\n[/agent-fleet:project]\n\nLook at it.';
const render = (turns: Turn[]) => {
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  act(() => root.render(<TranscriptView groups={groupTurns(turns)} caps={{} as TranscriptCaps} working={false} />));
};

it("folds the project's text of a marked turn and leaves a quote of it whole", () => {
  render([
    { role: "user", text, idx: 1, anchorId: "u1", project: true },
    { role: "user", text, idx: 2, anchorId: "u2" },
  ]);
  expect(host.querySelectorAll(".mt-project")).toHaveLength(1);
  expect(host.querySelector(".mt-project-text")!.textContent).toBe('Project: "Shop"');
  // The quote stays in the message, its first line included.
  expect(host.textContent!.split("[agent-fleet:project id=prj_1]")).toHaveLength(2);
});

it("shows who started a coordinator's child, and folds the project's text", () => {
  render([{ role: "user", text: "[agent-fleet:spawn from=s1abc]\n" + text, idx: 1, anchorId: "u1", project: true, source: "spawn" }]);
  expect(host.querySelector(".mt-project-text")!.textContent).toBe('Project: "Shop"');
  expect(host.querySelector(".markdown")!.textContent).toBe("[agent-fleet:spawn from=s1abc]\nLook at it.");
  expect(host.querySelector(".mt-peer")!.textContent).toContain("s1abc");
});

it("copies the task, and the whole message while the project's text is open", async () => {
  const writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  render([{ role: "user", text, idx: 1, anchorId: "u1", project: true }]);
  const copy = () => act(async () => host.querySelector<HTMLButtonElement>(".mt-copy")!.click());
  await copy();
  expect(writeText).toHaveBeenLastCalledWith("Look at it.");
  const details = host.querySelector<HTMLDetailsElement>(".mt-project")!;
  await act(async () => {
    details.open = true;
    details.dispatchEvent(new Event("toggle"));
  });
  await copy();
  expect(writeText).toHaveBeenLastCalledWith(text);
});
