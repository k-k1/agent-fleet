// Which agents and shared providers have a page in Settings > Agents (ADR 0162 decisions 4 and 5). Data
// only: the store, which most screens import, reads it to send a link to the right page.

/** The agents with a page, in the order of the rail. The page's section key is the kind, so
 *  `openSettings("codex")` opens Codex's. */
export const CARD_KINDS = ["claude", "codex", "opencode", "agy", "copilot", "pi", "cursor", "grok", "kiro", "muse", "lcpp"] as const;
export type CardKind = (typeof CARD_KINDS)[number];

export const isAgentPage = (section: string): section is CardKind => (CARD_KINDS as readonly string[]).includes(section);

/** The providers several agents can use, in the order of the rail. The page's section key is the id of
 *  its card. What one agent alone uses is on that agent's page. */
export const PROVIDER_IDS = ["anthropic", "openai", "google", "amazon-bedrock", "af-engine"] as const;
export type ProviderId = (typeof PROVIDER_IDS)[number];

export const isProviderPage = (section: string): section is ProviderId => (PROVIDER_IDS as readonly string[]).includes(section);

/** A page that is there, and is named, only as the live catalogue says (agentAccess.ts pageOffer). */
export const isCatalogPage = (section: string): section is CardKind | ProviderId => isAgentPage(section) || isProviderPage(section);

/** The page that held every credential. It is gone, and its key still arrives from links and browsers. */
export const FORMER_CREDENTIALS = "credentials";

/** Where `openSettings("agents" | "credentials", { target })` leads: both keys are deep links from
 *  before an agent or a provider had a page of its own, and named it by the target. "agents" meant what
 *  the agent does, "credentials" what is signed in with. Null = the section and target as they are. */
export function pageFor(section: string, target: string | undefined): { section: string; target: string | null } | null {
  if (section === FORMER_CREDENTIALS) {
    if (target === "provider-keys") return { section: "opencode", target };
    return target && isCatalogPage(target) ? { section: target, target } : { section: "agents", target: null };
  }
  return section === "agents" && target && isAgentPage(target) ? { section: target, target: BEHAVIOR_TARGET } : null;
}

/** The behaviour settings of an agent's page, as a target. */
export const BEHAVIOR_TARGET = "behavior";
