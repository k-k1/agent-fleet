import { useT, type MsgKey } from "../../../lib/i18n/index.ts";

export type Payer = "subscription" | "metered" | "aws" | "own-server" | "provided";

/** Who is paid for a route, and how. One missing here is shown without a label. */
const PAYER: Record<string, Payer> = {
  "anthropic-subscription": "subscription",
  "chatgpt-subscription": "subscription",
  "cursor-login": "subscription",
  "copilot-login": "subscription",
  "kiro-login": "subscription",
  "agy-login": "subscription",
  "muse-login": "subscription",
  "opencode-go": "subscription",
  "opencode-account": "metered",
  "opencode-zen": "metered",
  "anthropic-api": "metered",
  "openai-api": "metered",
  "gemini-api": "metered",
  "openrouter-api": "metered",
  "sakana-api": "metered",
  "custom-api": "metered",
  "meta-api": "metered",
  bedrock: "aws",
  "bedrock-tenant": "provided",
  "bedrock-deployment": "provided",
  "af-engine-llm": "provided",
  "member-llamacpp": "own-server",
};
export const PAYER_LABEL = {
  subscription: "agentpage.payer_subscription",
  metered: "agentpage.payer_metered",
  aws: "agentpage.payer_aws",
  "own-server": "agentpage.payer_own_server",
  provided: "agentpage.payer_provided",
} as const satisfies Record<Payer, MsgKey>;

export const payerOf = (route: string): Payer | undefined => PAYER[route];

export function PayerLabel({ route }: { route: string }) {
  const tr = useT();
  const payer = payerOf(route);
  return payer ? <span className={`agent-payer agent-payer--${payer}`}>{tr(PAYER_LABEL[payer])}</span> : null;
}
