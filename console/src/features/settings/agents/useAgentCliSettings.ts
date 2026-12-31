import { useCallback, useEffect, useState } from "react";
import { errDetail } from "../../../core/api/client.ts";
import { useT } from "../../../lib/i18n/index.ts";
import { useToast } from "../../../ui/ToastProvider.tsx";
import {
  getAgentRtk, getClaudeSettings, getCodexSettings, isOk, putAgentRtk, putClaudeSettings, putCodexSettings,
  type AgentRtkPatch, type AgentRtkSettings, type ClaudeSettings, type ClaudeSettingsPatch, type CodexSettings, type CodexSettingsPatch, type Reply,
} from "../api.ts";
import type { CardKind } from "./agentPages.ts";

const CLAUDE: readonly CardKind[] = ["claude"];
const CODEX: readonly CardKind[] = ["codex"];
/** Agents whose RTK switch is in the shared endpoint; claude's is with its own settings. */
const RTK: readonly CardKind[] = ["codex", "grok", "copilot", "agy", "opencode"];

/** A settings file in the Workspace: null = loading or not asked for, false = the endpoint does not
 *  answer (an older image), which takes its rows off the page and nothing else. */
function useHeld<T, P>(wanted: boolean, get: () => Promise<Reply<T>>, put: (patch: P) => Promise<Reply<T>>) {
  const tr = useT();
  const toast = useToast();
  const [value, setValue] = useState<T | false | null>(null);
  useEffect(() => {
    if (!wanted) return;
    let live = true;
    get().then(
      (r) => live && setValue(isOk(r) ? r : false),
      () => live && setValue(false),
    );
    return () => {
      live = false;
    };
  }, [wanted, get]);
  const update = useCallback(
    async (patch: P) => {
      const r = await put(patch);
      if (isOk(r)) setValue(r);
      else toast(tr("common.save_failed_msg", { msg: errDetail(r?.error) }));
    },
    [put, toast, tr],
  );
  return [value, (patch: P) => void update(patch)] as const;
}

/** What the CLIs' own settings files hold of one agent, with the way to change each. */
export function useAgentCliSettings(kind: CardKind, running: boolean) {
  const [claude, updateClaude] = useHeld<ClaudeSettings, ClaudeSettingsPatch>(running && CLAUDE.includes(kind), getClaudeSettings, putClaudeSettings);
  const [codex, updateCodex] = useHeld<CodexSettings, CodexSettingsPatch>(running && CODEX.includes(kind), getCodexSettings, putCodexSettings);
  const [agents, updateAgents] = useHeld<AgentRtkSettings, AgentRtkPatch>(running && RTK.includes(kind), getAgentRtk, putAgentRtk);
  return { claude: claude || null, updateClaude, codex: codex || null, updateCodex, agents, updateAgents };
}
export type AgentCliSettings = ReturnType<typeof useAgentCliSettings>;
