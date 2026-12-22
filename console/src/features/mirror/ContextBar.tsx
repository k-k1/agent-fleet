import type { ReactNode } from "react";
import { fmtTok } from "../../lib/fmttok.ts";
import { Icon } from "../../ui/Icon.tsx";
import { Sparkline } from "../../ui/Sparkline.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { fmtNum } from "../../lib/intl.ts";

// contextWindow returns the model's context length. Claude is 1M-native from Opus
// 4.6 / Sonnet 4.6 onward and new models are expected to stay that way, so 1M is the
// default and only the *small* windows are enumerated — listing the big ones instead
// meant every new model (Opus 5, Sonnet 5, …) silently read as 200k until someone
// remembered to add it. SMALL_WINDOW_CLAUDE covers haiku through 4.5 (Haiku 5.5 is 1M), Claude
// 3.x and older, and Opus 4.0/4.1/4.5 + Sonnet 4.0/4.5 — dated ids look like
// opus-4-20250514, hence the "4-2" in the class (it can't collide with the 1M-side
// 4-6/4-7/4-8). GPT-5.x is 272k (codex normally records its real window; this is the
// fallback for paths without it, e.g. the assistant chat's codex exec). Non-Claude
// unknowns assume 200k but grow to fit once observed usage exceeds it.
// Mirrored in Go as usagex.WindowGuess() (workspace/agent/internal/usagex/usage.go, the MCP
// get_session_usage aggregation) — keep the two in sync.
// A claude session's reading carries its own window from the Agent (claude.GaugeWindow): the CLI
// auto-compacts a 1M model at about 400K unless the member turned that off, which this guess
// cannot know.
const SMALL_WINDOW_CLAUDE = /haiku-[1-4](?:\D|$)|claude-[123]|opus-4-[0125]|sonnet-4-[025]/;

export function contextWindow(model: string | null | undefined, used: number): number {
  const m = (model || "").toLowerCase();
  if (/gpt-5/.test(m)) return 272000;
  if (SMALL_WINDOW_CLAUDE.test(m)) return 200000;
  if (m.includes("claude")) return 1000000;
  return used > 200000 ? 1000000 : 200000;
}

// agentWindow is the window for a reading the Console parsed from the transcript itself, which
// carries none unless the agent recorded one. The Agent's own reading of the same session does:
// for claude it knows the CLI's auto-compact point (about 400K unless turned off), which the name
// guess cannot. That reading can be older than the transcript's, so the window is recomputed for
// the fill shown here from its steps, the same rule as the Agent's (claude.gaugeWindowFor): the
// compaction point (compactAt) while the fill is below it, then the model's window when it is
// smaller than the name suggests (modelWindow), then the name guess. Without either step, the
// Agent's window is used only while the fill fits.
export function agentWindow(
  log: { read: number; create: number; fresh: number; model?: string; window?: number },
  agent: { model?: string; window?: number; compactAt?: number; modelWindow?: number } | null | undefined,
): number | undefined {
  if (log.window && log.window > 0) return log.window;
  if (!agent || (agent.model && log.model && agent.model !== log.model)) return undefined;
  const used = log.read + log.create + log.fresh;
  const steps = [agent.compactAt, agent.modelWindow].filter((n): n is number => !!n && n > 0);
  if (steps.length) return steps.find((n) => used <= n);
  const w = agent.window;
  return w && w > 0 && used <= w ? w : undefined;
}

interface ContextBarProps {
  read: number;
  create: number;
  fresh: number;
  model?: string;
  // Explicit context-window size when the agent records it (codex model_context_window);
  // overrides the model-name guess so the gauge % is exact.
  window?: number;
  unknown?: boolean;
  // Optional per-turn spend series (chat only): renders a token-spend trend Sparkline on
  // the same row, after the context gauge. Omitted by the terminal head, which has none.
  spends?: number[];
  maxSpend?: number;
  // Optional trailing action (assistant chat only: the compact button, docs/log/33) rendered
  // at the row's end. The mirror/terminal heads pass nothing.
  action?: ReactNode;
}

// ContextBar is a /context-like fill gauge for the context window, segmented by how
// the prompt tokens break down (cache read / cache creation / fresh input). Shared
// by the chat (MirrorView) and terminal (TerminalView) heads so the current context
// fill is always visible, whichever view a claude pane is showing.
export function ContextBar({ read, create, fresh, model, window: windowOverride, unknown, spends, maxSpend, action }: ContextBarProps) {
  const tr = useT();
  const used = read + create + fresh;
  // Prefer the agent-reported window (exact); fall back to the model-name guess.
  // (Named ctxWindow so it does not shadow the global `window`.)
  const ctxWindow = windowOverride && windowOverride > 0 ? windowOverride : contextWindow(model, used);
  const pct = Math.min(100, (used / ctxWindow) * 100);
  const w = (n: number) => (n / ctxWindow) * 100 + "%";
  // As the window fills, claude auto-compacts near the top — surface that the strip
  // is approaching that zone instead of a full bar looking the same as an empty one.
  const level = pct >= 93 ? "full" : pct >= 80 ? "near" : "";
  if (unknown && !action && (!spends || spends.length < 2)) return null;
  const title =
    tr("mirror.ctx_title", { used: fmtNum(used), window: fmtNum(ctxWindow), pct: pct.toFixed(0) }) +
    "\n" +
    tr("mirror.ctx_breakdown", { read: fmtNum(read), create: fmtNum(create), fresh: fmtNum(fresh) }) +
    (level ? "\n" + tr("mirror.ctx_near_compact") : "");
  return (
    <div className={"mirror-ctxbar" + (level ? " cb-" + level : "")} title={unknown ? undefined : title}>
      {!unknown && <div className="cb-ctx">
        <span className="cb-ctx-label">
          <span className="cb-lbl-full">{tr("mirror.ctx_label")}</span>
          <span className="cb-lbl-short">ctx</span>
        </span>
        <div className="cb-track">
          <div className="cb-seg cb-read" style={{ width: w(read) }} />
          <div className="cb-seg cb-create" style={{ width: w(create) }} />
          <div className="cb-seg cb-fresh" style={{ width: w(fresh) }} />
        </div>
        <span className="cb-label">
          {level && <Icon name="warning" />} {fmtTok(used)} / {fmtTok(ctxWindow)}
          {tr("common.mid_dot")}
          {pct.toFixed(0)}%
        </span>
      </div>}
      {spends && spends.length >= 2 && (
        <>
          {!unknown && <span className="cb-div" aria-hidden="true" />}
          <span className="cb-trend" title={tr("mirror.ctx_trend_title")}>
            <span className="cb-trend-label">
              <span className="cb-lbl-full">{tr("mirror.ctx_trend_label")}</span>
              <span className="cb-lbl-short">token</span>
            </span>
            <Sparkline data={spends} width={120} height={14} />
            <span className="cb-trend-peak">{tr("mirror.ctx_trend_peak", { v: fmtTok(maxSpend ?? 0) })}</span>
          </span>
        </>
      )}
      {action}
    </div>
  );
}
