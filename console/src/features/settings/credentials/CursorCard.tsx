import { useState } from "react";
import { canInstallCli } from "../../../agents/registry.ts";
import { errDetail } from "../../../core/api/client.ts";
import { disconnectCursor, disconnectGrok, pollCursorLogin, pollGrokLogin, startCursorLogin, startGrokLogin } from "./credentialsApi.ts";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { kindDisplayName } from "../../../lib/sessionkind.ts";
import { ProviderCard, StatusPill, Hint, DeviceSteps, DisconnectButton, ReauthButton } from "../parts/providerCard.tsx";
import { useActiveFlow } from "../parts/useActiveFlow.ts";
import { usePolling } from "../parts/usePolling.ts";
import { ConnPaused, type DeviceFlow } from "../agents/AgentCardParts.tsx";
import { NotInstalled } from "./NotInstalled.tsx";
import type { ProviderConn } from "../../../types/session.ts";

// Both CLIs finish approval in the browser and let the Agent poll the staged login.
const browserSignIn = {
  cursor: {
    start: startCursorLogin,
    poll: pollCursorLogin,
    disconnect: disconnectCursor,
    authFailed: "agents.cursor_auth_failed",
    unsupported: "agents.cursor_unsupported",
    description: "agents.cursor_desc",
    connect: "agents.cursor_connect",
  },
  grok: {
    start: startGrokLogin,
    poll: pollGrokLogin,
    disconnect: disconnectGrok,
    authFailed: "agents.grok_auth_failed",
    unsupported: "agents.grok_unsupported",
    description: "agents.grok_desc",
    connect: "agents.grok_connect",
  },
} as const;

interface SignInCardProps {
  running: boolean;
  st: ProviderConn | undefined;
  reload: () => void;
}

export function CursorCard(props: SignInCardProps) {
  return <BrowserSignInCard {...props} kind="cursor" />;
}

export function GrokCard(props: SignInCardProps) {
  return <BrowserSignInCard {...props} kind="grok" />;
}

function BrowserSignInCard({ kind, running, st, reload }: SignInCardProps & { kind: keyof typeof browserSignIn }) {
  const tr = useT();
  const toast = useToast();
  const poll = usePolling();
  const active = useActiveFlow();
  const [flow, setFlow] = useState<DeviceFlow | null>(null);
  const [busy, setBusy] = useState(false);
  const unsupported = st?.supported === false;
  const provider = browserSignIn[kind];

  const startLogin = async () => {
    setBusy(true);
    try {
      const res = await provider.start();
      if (!res || res.error || !res.url || !res.flow_id) {
        toast(tr(provider.authFailed, { msg: res?.error ? errDetail(res.error) : "" }));
        return;
      }
      active.begin(res.flow_id);
      setFlow({ url: res.url, flow_id: res.flow_id, status: tr("git.oauth_waiting") });
      poll({
        deadlineMs: 10 * 60 * 1000,
        firstDelayMs: 3000,
        onExpire: () => {
          if (active.is(res.flow_id)) setFlow((f) => (f ? { ...f, status: tr("git.oauth_expired"), ended: true } : f));
        },
        step: async () => {
          if (!active.is(res.flow_id)) return { stop: true };
          let p;
          try {
            p = await provider.poll(res.flow_id);
          } catch {
            p = null;
          }
          if (!active.is(res.flow_id)) return { stop: true };
          if (p && p.connected) {
            active.end();
            setFlow(null);
            reload();
            return { stop: true };
          }
          // The sign-in child exited without signing in (an expired code, a refused approval):
          // nothing more can arrive, so end the wait instead of spinning to the deadline.
          // An error answer means the Agent took the flow and could not install it: nothing
          // more will come for this flow either.
          if (p && (p.failed || p.error)) {
            active.end();
            const msg = p.failed ? p.detail || "" : errDetail(p.error);
            const status = msg ? tr("provider.login_ended_detail", { msg }) : tr("provider.login_ended");
            setFlow((f) => (f ? { ...f, status, ended: true } : f));
            return { stop: true };
          }
          return { stop: false, nextMs: 2500 };
        },
      });
    } catch {
      toast(tr(provider.authFailed, { msg: tr("err.network") }));
    } finally {
      setBusy(false);
    }
  };
  const disconnect = async () => {
    setBusy(true);
    try {
      const res = await provider.disconnect();
      if (!res || res.error || res.disconnected !== kind) {
        toast(res?.error ? errDetail(res.error) : tr("err.oauth_disconnect_failed"));
        return;
      }
    } catch {
      toast(tr("err.oauth_disconnect_failed"));
      return;
    } finally {
      setBusy(false);
    }
    active.end();
    setFlow(null);
    reload();
  };

  return (
    <ProviderCard
      id={kind}
      data-settings-item={`credentials.${kind}`}
      name={kindDisplayName(kind)}
      status={
        running ? (
          <StatusPill on={st?.connected}>{st?.connected ? tr("conn.connected") : tr("conn.disconnected")}</StatusPill>
        ) : undefined
      }
    >
      {!running ? (
        <ConnPaused />
      ) : unsupported && canInstallCli(kind) && st.reason === "not_installed" ? (
        <NotInstalled kind={kind} />
      ) : unsupported ? (
        <div className="p-desc">{tr(provider.unsupported, { reason: st?.reason || "" })}</div>
      ) : flow ? (
        // Before the connection state: re-auth opens the flow while the card is still connected.
        <div className="p-body">
          <DeviceSteps url={flow.url} status={flow.status} ended={flow.ended} />
          <div className="flow">
            <button
              className="ghost"
              onClick={() => {
                active.end();
                setFlow(null);
              }}
            >
              {tr("common.cancel")}
            </button>
          </div>
        </div>
      ) : st?.connected ? (
        <div className="p-who">
          <span className="p-em" title={st.email || ""}>
            {st.email || kindDisplayName(kind)}
          </span>
          <ReauthButton disabled={busy} onClick={() => void startLogin()} />
          <DisconnectButton disabled={busy} onClick={disconnect} />
        </div>
      ) : (
        <>
          <div className="p-desc">{tr(provider.description)}</div>
          <div className="p-body">
            <div className="p-opts">
              <button type="button" className="p-opt" disabled={busy} onClick={startLogin}>
                <span className="p-opt-t">{tr(provider.connect)}</span>
                <span className="p-opt-s">{tr("agents.cursor_connect_note")}</span>
              </button>
            </div>
            <Hint>
              {tr("agents.cursor_hint_1")}
              <a href="https://cursor.com/dashboard" target="_blank" rel="noopener" className="flow-link">
                {tr("agents.cursor_dashboard")}
              </a>
              {tr("agents.cursor_hint_2")}
            </Hint>
          </div>
        </>
      )}
    </ProviderCard>
  );
}
