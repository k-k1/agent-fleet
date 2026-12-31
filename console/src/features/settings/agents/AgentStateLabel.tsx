import { useT } from "../../../lib/i18n/index.ts";
import type { AgentState } from "./agentAccess.ts";

const LABEL = {
  usable: "agentpage.state_usable",
  connected: "conn.connected",
  attention: "agentpage.state_attention",
  "used-up": "agentpage.state_used_up",
  none: "agentpage.state_none",
  off: "common.off",
} as const;

/** The state in words, coloured too. Nothing for one that is not known. */
export function AgentStateLabel({ state }: { state: AgentState }) {
  const tr = useT();
  return state === "unknown" ? null : <span className={`agent-state agent-state--${state}`}>{tr(LABEL[state])}</span>;
}
