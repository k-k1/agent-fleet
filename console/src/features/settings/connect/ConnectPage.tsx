import { useCallback, useState } from "react";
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
  const draw = !!conns && (drawn || state.is !== "unknown");
  if (draw !== drawn) setDrawn(draw);
  const hidden = state.is === "unknown";
  if (id === "gitidentity") {
    return access.identity && (
      <div data-settings-item="git.identity">
        <GlobalIdentity identity={access.identity} onSaved={access.setIdentity} />
      </div>
    );
  }
  if (!conns || !draw) return null;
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
      return state.is === "absent" ? null : (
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
  }
}
