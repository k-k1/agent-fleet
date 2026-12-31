// Which agents have a page in Settings > Agents (ADR 0162 decision 4). Data only: the store, which most
// screens import, reads it to send a link to the right page.

/** The agents with a page, in the order of the rail. The page's section key is the kind, so
 *  `openSettings("codex")` opens Codex's. */
export const CARD_KINDS = ["claude", "codex", "opencode", "agy", "copilot", "pi", "cursor", "grok", "kiro", "muse", "lcpp"] as const;
export type CardKind = (typeof CARD_KINDS)[number];

export const isAgentPage = (section: string): section is CardKind => (CARD_KINDS as readonly string[]).includes(section);

/** Where `openSettings("agents" | "credentials", { target })` leads: both keys are deep links from
 *  before an agent had a page of its own, and named it by the target. "agents" meant what the agent
 *  does, "credentials" what it signs in with. Null = the section and target as they are. */
export function agentPageFor(section: string, target: string | undefined): { section: CardKind; target: string } | null {
  if (!target || !isAgentPage(target)) return null;
  if (section === "credentials") return { section: target, target };
  return section === "agents" ? { section: target, target: BEHAVIOR_TARGET } : null;
}

/** The behaviour settings of an agent's page, as a target. */
export const BEHAVIOR_TARGET = "behavior";
