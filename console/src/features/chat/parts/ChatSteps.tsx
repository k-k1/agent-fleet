import { useRef, useState } from "react";
import { Icon } from "../../../ui/Icon.tsx";
import { WorkSpinner } from "../../../ui/WorkSpinner.tsx";
import { tCount, useT } from "../../../lib/i18n/index.ts";
// The work trace reuses the mirror's .mt-work verbatim, so the "close" control at the bottom
// uses the same component.
import { DisclosureFoot, revealHead } from "../../mirror/transcript/blocks.tsx";
import { ChatMarkdown } from "./ChatMarkdown.tsx";
import type { ChatStep } from "../../../types/chat.ts";

// ChatSteps renders an assistant turn's work trace (docs/log/19 §separation): the narration the model
// emitted before each tool call, kept separate from — but alongside — the final answer.
// Collapsible; open while streaming so progress is visible, collapsed once the turn is done.
export function ChatSteps({ steps, defaultOpen, live, seed = "" }: { steps: ChatStep[]; defaultOpen?: boolean; live?: boolean; seed?: string }) {
  const tr = useT();
  const [open, setOpen] = useState(!!defaultOpen);
  // The heading (summary). After the bottom "close" collapses it, scroll the heading back
  // if it has drifted off the top of the screen.
  const head = useRef<HTMLElement>(null);
  if (!steps.length) return null;
  const toolCount = steps.reduce((n, step) => n + (step.tools?.length ?? 0), 0);
  return (
    <details
      className={"mt-work chat-steps" + (live ? " live" : "")}
      open={open}
      onToggle={(e) => setOpen(e.currentTarget.open)}
    >
      <summary className="mt-work-head" ref={head}>
        <Icon name={open ? "chevron-down" : "chevron-right"} />
        {live && <WorkSpinner seed={seed} />}
        <span className="mt-work-title">{tr("chat.work_process")}</span>
        <span className="mt-work-count muted">
          {tCount("chat.tool_count", toolCount)}
          {steps.length > 0 ? tCount("chat.interim_count", steps.length) : ""}
        </span>
      </summary>
      <div className="mt-work-body">
        {foldStepParts(steps).map((it, i) =>
          it.kind === "text" ? (
            <div key={i} className="chat-step">
              <ChatMarkdown source={it.text} breaks />
            </div>
          ) : (
            <ChatToolRun key={i} tools={it.tools} />
          ),
        )}
        <DisclosureFoot
          onClose={() => {
            setOpen(false);
            revealHead(head.current);
          }}
        />
      </div>
    </details>
  );
}

// Flatten a turn's work trace into an ordered list of parts (narration text / tool name), then
// coalesce each maximal run of CONSECUTIVE tool calls into one folded run — matching
// MirrorView's foldParts/ToolRun. Narration between tools breaks a run (so a lone tool stays
// on its own; back-to-back tool-only steps fold together).
type StepItem = { kind: "text"; text: string } | { kind: "toolrun"; tools: string[] };
function foldStepParts(steps: ChatStep[]): StepItem[] {
  const items: StepItem[] = [];
  const pushTool = (name: string) => {
    const last = items[items.length - 1];
    if (last && last.kind === "toolrun") last.tools.push(name);
    else items.push({ kind: "toolrun", tools: [name] });
  };
  for (const s of steps) {
    const text = s.text?.trim();
    if (text) items.push({ kind: "text", text });
    for (const tool of s.tools ?? []) pushTool(tool);
  }
  return items;
}

// ChatToolRun renders a run of consecutive tool/mcp calls in the work trace. A lone call shows
// as a plain chip (as the mirror does for output-less traces); two or more fold into one
// collapsed "N tools · tally" summary that expands to the individual calls. Mirrors
// MirrorView's ToolRun, reusing its .mt-toolrun / .mt-tool styling.
function ChatToolRun({ tools }: { tools: string[] }) {
  const tr = useT();
  const [open, setOpen] = useState(false);
  if (tools.length === 1) {
    return (
      <div className="mt-tool">
        <Icon name="tools" />
        <span className="mt-tool-name">{tools[0]}</span>
      </div>
    );
  }
  // Tally repeated names (Read×3 · Grep) so a long run reads at a glance.
  const tally: [string, number][] = [];
  const at: Record<string, number> = {};
  for (const name of tools) {
    if (at[name] === undefined) {
      at[name] = tally.length;
      tally.push([name, 0]);
    }
    tally[at[name]][1]++;
  }
  const summary = tally.map(([n, c]) => (c > 1 ? `${n}×${c}` : n)).join(" · ");
  return (
    <div className={"mt-toolrun" + (open ? " mt-toolrun--open" : "")}>
      <button
        type="button"
        className="mt-tool mt-toolrun-head"
        onClick={() => setOpen((o) => !o)}
        aria-expanded={open}
        title={open ? tr("mirror.collapse_tools") : tr("mirror.expand_tools")}
      >
        <Icon name={open ? "chevron-down" : "chevron-right"} />
        <span className="mt-tool-name">{tCount("mirror.tools_count", tools.length)}</span>
        <span className="mt-tool-info">{summary}</span>
      </button>
      {open && (
        <div className="mt-toolrun-body">
          {tools.map((name, i) => (
            <div key={i} className="mt-tool">
              <Icon name="tools" />
              <span className="mt-tool-name">{name}</span>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
