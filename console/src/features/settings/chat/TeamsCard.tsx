import { useState } from "react";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { isOk, type Reply } from "../api.ts";
import { ProviderCard, StatusPill, Hint, DisconnectButton } from "../parts/providerCard.tsx";
import { usePolling } from "../parts/usePolling.ts";
import { getConnections, replyError } from "../connect/connectApi.ts";
import { confirmTeams, deleteTeams, discardTeams, startTeamsOAuth, type TeamsAccount, type TeamsConn } from "./chatApi.ts";

const accountText = (a: TeamsAccount | undefined) => [a?.name, a?.username].filter(Boolean).join(" · ");

// TeamsCard is the member's Microsoft Teams sign-in (ADR 0154). Coming back from Microsoft does not
// connect it: the account is shown first, and only the member's confirmation puts it to use.
export function TeamsCard({ st, reload, available }: { st: TeamsConn | undefined; reload: () => void; available: boolean }) {
  const tr = useT();
  const toast = useToast();
  const poll = usePolling();
  const [status, setStatus] = useState("");
  const [busy, setBusy] = useState(false);
  const pending = st?.pending;

  const act = async (fn: () => Promise<Reply<unknown> | null>) => {
    setBusy(true);
    try {
      const res = await fn();
      const err = replyError(res);
      if (err) toast(tr("conn.connect_failed", { msg: err.message || "" }), { kind: "warn" });
      reload();
    } finally {
      setBusy(false);
    }
  };

  const start = async () => {
    setBusy(true);
    let res;
    try {
      res = await startTeamsOAuth();
    } finally {
      setBusy(false);
    }
    if (!isOk(res) || !res.authorize_url) {
      const err = replyError(res);
      toast(err?.code === "not_configured" ? tr("teams.unconfigured") : tr("git.oauth_start_failed", { msg: err?.message || "" }), {
        kind: "warn",
      });
      return;
    }
    window.open(res.authorize_url, "_blank", "noopener");
    setStatus(tr("teams.waiting"));
    const before = pending?.signInId;
    poll({
      deadlineMs: 10 * 60 * 1000,
      firstDelayMs: 2500,
      onExpire: () => setStatus(tr("teams.timeout")),
      step: async () => {
        const d = await getConnections().catch(() => null);
        const now = isOk(d) ? (d.teams as TeamsConn | undefined)?.pending?.signInId : undefined;
        if (!now || now === before) return { stop: false, nextMs: 2000 };
        setStatus("");
        reload();
        return { stop: true };
      },
    });
  };

  const live = !!st?.connected && !st.signInAgain;
  return (
    <ProviderCard
      id="teams"
      name="Microsoft Teams"
      status={
        <StatusPill on={live}>
          {st?.signInAgain ? tr("teams.sign_in_again") : live ? tr("conn.connected") : tr("conn.disconnected")}
        </StatusPill>
      }
    >
      <div className="p-body">
        {st?.connected && (
          <div className="p-who p-who-flush">
            <span className="p-em">{accountText(st.account)}</span>
            <DisconnectButton onClick={() => act(deleteTeams)} />
          </div>
        )}
        {pending ? (
          <>
            <p>{tr("teams.confirm_question", { account: accountText(pending.account) })}</p>
            {st?.connected && <Hint>{tr("teams.confirm_replaces")}</Hint>}
            <div className="flow">
              <button disabled={busy} onClick={() => void act(() => confirmTeams(pending.signInId))}>
                {tr("teams.confirm")}
              </button>
              <button disabled={busy} onClick={() => void act(discardTeams)}>
                {tr("teams.discard")}
              </button>
            </div>
          </>
        ) : (
          <>
            <div className="flow">
              <button disabled={busy || !available} onClick={() => void start()}>
                {st?.connected ? tr("teams.reconnect") : tr("teams.connect")}
              </button>
            </div>
            {!available && <Hint>{tr("teams.unconfigured")}</Hint>}
            {status && <p className="muted">{status}</p>}
          </>
        )}
        <Hint>{tr("teams.hint")}</Hint>
      </div>
    </ProviderCard>
  );
}
