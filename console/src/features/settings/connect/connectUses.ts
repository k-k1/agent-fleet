import type { MsgKey, t } from "../../../lib/i18n/index.ts";
import type { ConnectId } from "./connectPages.ts";

const USES: Record<ConnectId, readonly (MsgKey | { cmd: string } | { name: string })[]> = {
  github: ["connpage.use_clone", "connpage.use_prs", { cmd: "gh" }],
  bitbucket: ["connpage.use_clone", "connpage.use_prs", { cmd: "bkt" }],
  forges: ["connpage.use_clone", "connpage.use_prs", { cmd: "glab" }, { cmd: "tea" }],
  svn: ["connpage.use_svn"],
  gitidentity: ["connpage.use_identity"],
  slack: ["connpage.use_notify", "connpage.use_reply"],
  discord: ["connpage.use_notify", "connpage.use_reply"],
  teams: ["connpage.use_teams_read", "connpage.use_teams_post"],
  jira: ["connpage.use_work_items", { cmd: "jira" }, { cmd: "confluence" }],
  // What a built-in server attaches to: workspace/agent/internal/mcpreg/builtin.go.
  pagerduty: ["connpage.use_assistant"],
  grafana: ["connpage.use_assistant"],
  zabbix: ["connpage.use_assistant", "connpage.use_sessions"],
  cloudwatch: ["connpage.use_assistant"],
  awstoolkit: ["connpage.use_assistant", "connpage.use_sessions"],
  awsprofiles: [{ cmd: "af-aws-exec" }, "set.tab_ssmhosts", { name: "Amazon CloudWatch" }, { name: "Agent Toolkit for AWS" }, { name: "Amazon Bedrock" }],
  ssmhosts: ["connpage.use_terminal"],
  gcp: [{ cmd: "af-gcloud-exec" }],
  mcp: ["connpage.use_sessions", "connpage.use_assistant", "connpage.use_watches"],
  tokens: ["connpage.use_outside_apps"],
  connectedapps: ["connpage.use_outside_apps"],
  ssh: ["connpage.use_ssh"],
};

/** What works through the connection, in words. */
export const connectUses = (tr: typeof t, id: ConnectId): string[] => USES[id].map((u) => (typeof u === "string" ? tr(u) : "name" in u ? u.name : tr("connpage.use_cmd", u)));
