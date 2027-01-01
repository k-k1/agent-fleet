import type { MsgKey, t } from "../../../lib/i18n/index.ts";
import type { ConnectId } from "./connectPages.ts";

const USES: Record<ConnectId, readonly (MsgKey | { cmd: string })[]> = {
  github: ["connpage.use_clone", "connpage.use_prs", { cmd: "gh" }],
  bitbucket: ["connpage.use_clone", "connpage.use_prs", { cmd: "bkt" }],
  forges: ["connpage.use_clone", "connpage.use_prs", { cmd: "glab" }, { cmd: "tea" }],
  svn: ["connpage.use_svn"],
  gitidentity: ["connpage.use_identity"],
  slack: ["connpage.use_notify", "connpage.use_reply"],
  discord: ["connpage.use_notify", "connpage.use_reply"],
  teams: ["connpage.use_teams_read", "connpage.use_teams_post"],
  jira: ["connpage.use_work_items", { cmd: "jira" }, { cmd: "confluence" }],
};

/** What works through the connection, in words. */
export const connectUses = (tr: typeof t, id: ConnectId): string[] => USES[id].map((u) => (typeof u === "string" ? tr(u) : tr("connpage.use_cmd", u)));
