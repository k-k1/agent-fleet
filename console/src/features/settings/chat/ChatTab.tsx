import { useEffect, useState } from "react";
import { useWorkspaceStore, wsStartBusy } from "../../../core/store/workspace.ts";
import { EmptyState } from "../../../ui/EmptyState.tsx";
import { Button } from "../../../ui/Button.tsx";
import { useConnections } from "../parts/useConnections.ts";
import { useT } from "../../../lib/i18n/index.ts";
import { DiscordCard } from "./DiscordCard.tsx";
import { SlackCard } from "./SlackCard.tsx";
import { TeamsCard } from "./TeamsCard.tsx";
import type { TeamsConn } from "./chatApi.ts";
import { getGitOAuthAvailability } from "../connect/connectApi.ts";
import { isOk } from "../api.ts";

// ChatTab (the chat integrations tab) — the chat-bridge CONNECTIONS (Discord / Slack,
// docs/log/37), split out of ops monitoring into their own connections tab: these are
// notification destinations, not monitoring providers. Each card separates CONNECT (token →
// verify → pick channel → connect, minimal) from the detail SETTINGS (threads / mention /
// receive / mirror / events / full-text), which live in a collapsible notification-settings
// disclosure that AUTO-SAVES each toggle (like the agent behavior settings) — no edit/save
// button. The master notifications on/off lives in personal settings › notifications.
// Credentials are stored container-side (encrypted) and injected into the
// MCP/bridge at spawn; they never reach the CP.
export function ChatTab() {
  const tr = useT();
  const wsState = useWorkspaceStore((s) => s.state);
  const running = wsState === "running";
  const startWs = useWorkspaceStore((s) => s.start);
  const { conns, reload } = useConnections();
  // Teams has no way in but the tenant's app, so without one the card is not drawn at all.
  const [teamsApp, setTeamsApp] = useState(false);
  useEffect(() => {
    getGitOAuthAvailability()
      .then((d) => {
        if (isOk(d)) setTeamsApp(d.teams?.configured === true);
      })
      .catch(() => {});
  }, []);
  const teams = conns?.teams as TeamsConn | undefined;
  useEffect(() => {
    if (running) reload();
  }, [running, reload]);

  return (
    <div className="conns">
      {!running ? (
        <EmptyState icon="debug-disconnect" title={tr("ops.ws_required_title")} hint={tr("ops.ws_required_hint")}>
          <Button icon="play" disabled={wsStartBusy(wsState)} onClick={() => void startWs()}>
            {wsStartBusy(wsState) ? tr("common.starting") : tr("ops.start_ws")}
          </Button>
        </EmptyState>
      ) : !conns ? (
        <p className="muted pad">{tr("common.loading")}</p>
      ) : (
        <>
          <p className="muted ds-note">{tr("chat.intro")}</p>
          <DiscordCard st={conns.discord} reload={reload} />
          <SlackCard st={conns.slack} reload={reload} />
          {(teamsApp || teams?.connected || teams?.pending) && <TeamsCard st={teams} reload={reload} available={teamsApp} />}
        </>
      )}
    </div>
  );
}
