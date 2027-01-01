// The connected services with a page of their own in Settings > Connections (ADR 0162 decision 8). Data
// only: the store, which most screens import, reads it to send a link to the right page.

/** In the order of the rail. The page's section key is the id, so `openSettings("github")` opens GitHub's. */
export const CONNECT_IDS = [
  "github", "bitbucket", "forges", "svn", "gitidentity",
  "slack", "discord", "teams", "jira",
  "pagerduty", "grafana", "zabbix", "cloudwatch", "awstoolkit",
  "awsprofiles", "ssmhosts", "gcp",
  "mcp",
  "tokens", "connectedapps", "ssh",
] as const;
export type ConnectId = (typeof CONNECT_IDS)[number];

export const isConnectPage = (section: string): section is ConnectId => (CONNECT_IDS as readonly string[]).includes(section);

/** The page that offers what is not connected. */
export const ADD_CONNECTION = "addconnection";

/** The groups of the rail that hold these pages. The key is also the group's target on ADD_CONNECTION. */
export const CONNECT_GROUPS = {
  connectgit: ["github", "bitbucket", "forges", "svn", "gitidentity"],
  connecttalk: ["slack", "discord", "teams", "jira"],
  connectops: ["pagerduty", "grafana", "zabbix", "cloudwatch", "awstoolkit"],
  connectcloud: ["awsprofiles", "ssmhosts", "gcp"],
  connecttools: ["mcp"],
  // Inbound: what drives this Workspace from outside. Every page above is outbound.
  outside: ["tokens", "connectedapps", "ssh"],
} as const satisfies Record<string, readonly ConnectId[]>;
export type ConnectGroup = keyof typeof CONNECT_GROUPS;

/** The pages that held several services each. They are gone, and their keys still arrive from links and
 *  browsers, with the card they meant as the target. */
const FORMER: Record<string, { page: string; target: ConnectGroup | null; cards: Readonly<Record<string, ConnectId>> }> = {
  git: {
    page: ADD_CONNECTION,
    target: "connectgit",
    cards: { github: "github", bitbucket: "bitbucket", svn: "svn", forge: "forges", gitlab: "forges", gitea: "forges" },
  },
  chat: { page: ADD_CONNECTION, target: "connecttalk", cards: { slack: "slack", discord: "discord", teams: "teams" } },
  tracker: { page: "jira", target: null, cards: {} },
  ops: {
    page: ADD_CONNECTION,
    target: "connectops",
    cards: { pagerduty: "pagerduty", grafana: "grafana", zabbix: "zabbix", cloudwatch: "cloudwatch", aws: "awstoolkit" },
  },
  ssm: { page: "awsprofiles", target: null, cards: {} },
};
export const isFormerConnectPage = (section: string): boolean => Object.hasOwn(FORMER, section);

/** Where a former page leads. Without a card to go by it is the group on ADD_CONNECTION, which names every
 *  service of it, connected or not: which are connected is not known here. Null = not a former page. */
export function connectPageFor(section: string, target: string | undefined): { section: string; target: string | null } | null {
  if (!isFormerConnectPage(section)) return null;
  const f = FORMER[section];
  const card = target !== undefined && Object.hasOwn(f.cards, target) ? f.cards[target] : undefined;
  return card ? { section: card, target: null } : { section: f.page, target: f.target };
}
