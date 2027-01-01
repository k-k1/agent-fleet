import { useCallback, useState, type ReactNode } from "react";
import { DiscordCard } from "../chat/DiscordCard.tsx";
import { SlackCard } from "../chat/SlackCard.tsx";
import { TeamsCard } from "../chat/TeamsCard.tsx";
import type { TeamsConn } from "../chat/chatApi.ts";
import { ConnectFrame } from "./ConnectFrame.tsx";
import { svnServers } from "./connLists.ts";
import type { ConnectAccess } from "./connectAccess.ts";
import type { JiraConn } from "./connectApi.ts";
import type { ConnectId } from "./connectPages.ts";
import { connectState } from "./connectState.ts";
import { ConnectedApps } from "./ConnectedApps.tsx";
import { AWSCard, CloudWatchCard, GrafanaCard, PagerDutyCard, ZabbixCard } from "./OpsCards.tsx";
import { SshDevices } from "./SshDevices.tsx";
import { TokensTab } from "./TokensTab.tsx";
import { McpTab } from "../mcp/McpTab.tsx";
import { AwsProfiles } from "../workspace/AwsProfiles.tsx";
import { GcpTab } from "../workspace/GcpTab.tsx";
import { SsmHosts } from "../workspace/SsmHosts.tsx";
import { ForgeSection } from "./ForgeCards.tsx";
import { BitbucketCard, GithubCard, GlobalIdentity, SvnCard } from "./GitCards.tsx";
import { JiraCard } from "./JiraCard.tsx";

/** ConnectPage is one connected service, or the default commit identity (ADR 0162 decision 8). */
export function ConnectPage({ id, access }: { id: ConnectId; access: ConnectAccess }) {
  return (
    <ConnectFrame id={id} access={access}>
      <Service id={id} access={access} />
    </ConnectFrame>
  );
}

/** The page of a service that is a list of its own, or null for the others. Each reads its list itself, and again
 *  when the member asks for that or the workspace starts. */
function listPage(id: ConnectId, { lists, round, phase }: ConnectAccess): ReactNode {
  const own = { lists, fresh: `${round}|${phase === "stopped"}` };
  switch (id) {
    case "awsprofiles":
      return <AwsProfiles {...own} />;
    case "ssmhosts":
      return <SsmHosts {...own} />;
    case "gcp":
      return <GcpTab {...own} />;
    case "mcp":
      return <McpTab {...own} />;
    case "tokens":
      return <TokensTab {...own} />;
    case "connectedapps":
      return <ConnectedApps {...own} />;
    case "ssh":
      return <SshDevices {...own} />;
    default:
      return null;
  }
}

// Not drawn before the answer is in: a form over a connection that is only not read yet would offer to
// connect it again. Once drawn it is only hidden for the same reason, not taken away: what the card holds (a
// token not saved yet, what the last sign-in reported) is needed again when the answer comes.
function Service({ id, access }: { id: ConnectId; access: ConnectAccess }) {
  const { conns, apps } = access;
  const state = connectState(id, access);
  const { changed, signInBegun: begun } = access;
  const reload = useCallback(() => changed(id), [changed, id]);
  const signInBegun = useCallback(() => begun(id), [begun, id]);
  const [drawn, setDrawn] = useState(false);
  const page = listPage(id, access);
  const draw = (!!page || !!conns) && (drawn || state.is !== "unknown");
  if (draw !== drawn) setDrawn(draw);
  const hidden = state.is === "unknown";
  if (id === "gitidentity") {
    return access.identity && (
      <div data-settings-item="git.identity">
        <GlobalIdentity identity={access.identity} onSaved={access.setIdentity} />
      </div>
    );
  }
  if (!draw || state.is === "absent") return null;
  // For another tenant or member it is another page: what one was asked or typed for never reaches the other.
  if (page) return <div key={access.who} hidden={hidden}>{page}</div>;
  if (!conns) return null;
  // While the tenant's apps are not known the OAuth button is offered: hiding it because the read failed
  // would leave a screen with no button though the app is registered.
  const oauth = (app: string) => apps?.[app]?.configured !== false;
  switch (id) {
    case "github":
      return (
        <div data-settings-item="git.github" hidden={hidden}>
          <GithubCard
            st={conns.github}
            reload={reload}
            oauthAvailable={oauth("github")}
            installURL={apps?.github?.app_type === "github_app" ? apps.github.install_url || "" : undefined}
          />
        </div>
      );
    case "bitbucket":
      return (
        <div data-settings-item="git.bitbucket" hidden={hidden}>
          <BitbucketCard st={conns.bitbucket} reload={reload} onSignIn={signInBegun} oauthAvailable={oauth("bitbucket")} />
        </div>
      );
    case "forges":
      return (
        <div data-settings-item="git.forge" hidden={hidden}>
          <ForgeSection conns={conns} reload={reload} />
        </div>
      );
    case "svn":
      return (
        <div data-settings-item="git.svn" hidden={hidden}>
          <SvnCard servers={svnServers(conns)} reload={reload} />
        </div>
      );
    case "slack":
      return (
        <div data-settings-item="chat.slack" hidden={hidden}>
          <SlackCard st={conns.slack} reload={reload} />
        </div>
      );
    case "discord":
      return (
        <div data-settings-item="chat.discord" hidden={hidden}>
          <DiscordCard st={conns.discord} reload={reload} />
        </div>
      );
    case "teams":
      return (
        <div data-settings-item="chat.teams" hidden={hidden}>
          <TeamsCard st={conns.teams as TeamsConn | undefined} reload={reload} onSignIn={signInBegun} available={!apps || apps.teams?.configured === true} />
        </div>
      );
    case "jira":
      return (
        <div data-settings-item="tracker.jira" hidden={hidden}>
          <JiraCard st={conns.jira as JiraConn | undefined} reload={reload} onSignIn={signInBegun} oauthAvailable={oauth("jira")} />
        </div>
      );
    case "pagerduty":
      return (
        <div data-settings-item="ops.pagerduty" hidden={hidden}>
          <PagerDutyCard st={conns.pagerduty} reload={reload} />
        </div>
      );
    case "grafana":
      return (
        <div data-settings-item="ops.grafana" hidden={hidden}>
          <GrafanaCard st={conns.grafana} reload={reload} />
        </div>
      );
    case "zabbix":
      return (
        <div data-settings-item="ops.zabbix" hidden={hidden}>
          <ZabbixCard st={conns.zabbix} reload={reload} />
        </div>
      );
    case "cloudwatch":
      return (
        <div data-settings-item="ops.cloudwatch" hidden={hidden}>
          <CloudWatchCard st={conns.cloudwatch} reload={reload} />
        </div>
      );
    case "awstoolkit":
      return (
        <div data-settings-item="ops.aws" hidden={hidden}>
          <AWSCard st={conns.aws} reload={reload} />
        </div>
      );
  }
}
