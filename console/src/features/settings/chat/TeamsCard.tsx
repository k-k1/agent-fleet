import { useEffect, useRef, useState } from "react";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { t, useT, type MsgKey } from "../../../lib/i18n/index.ts";
import { fmtDateTime } from "../../../lib/intl.ts";
import { isOk, type Reply } from "../api.ts";
import { Hint, DisconnectButton } from "../parts/providerCard.tsx";
import { usePolling } from "../parts/usePolling.ts";
import { openSignInTab } from "../parts/signInTab.ts";
import { safeAuthorizeUrl } from "../mcp/mcpOAuth.ts";
import { ConnectBox, ConnectSection } from "../connect/ConnectFrame.tsx";
import { getConnections, replyError } from "../connect/connectApi.ts";
import { confirmTeams, deleteTeams, discardTeams, startTeamsOAuth, type TeamsAccount, type TeamsConn } from "./chatApi.ts";
import { announceTeams, onTeams, setTeamsSameTab } from "./teamsReturn.ts";

// Entra's errors a member can make something of. Any other shows its number, for an administrator.
const ENDED_WHY: Record<string, MsgKey> = {
  app_changed: "teams.ended_app_changed",
  AADSTS50072: "teams.ended_mfa",
  AADSTS50074: "teams.ended_mfa",
  AADSTS50076: "teams.ended_mfa",
  AADSTS50078: "teams.ended_mfa",
  AADSTS50079: "teams.ended_mfa",
  AADSTS50132: "teams.ended_password",
  AADSTS50133: "teams.ended_password",
  AADSTS50173: "teams.ended_password",
  AADSTS700082: "teams.ended_unused",
  AADSTS53003: "teams.ended_policy",
  AADSTS50057: "teams.ended_disabled",
};

function endedText(st: TeamsConn): string {
  const by = st.endedBy || "";
  const why = Object.hasOwn(ENDED_WHY, by) ? t(ENDED_WHY[by]!) : t("teams.ended_other");
  const code = /^AADSTS\d+$/.test(by) ? t("teams.ended_code", { code: by }) : "";
  const at = st.endedAt ? t("teams.ended_at", { at: fmtDateTime(st.endedAt * 1000) }) : "";
  return [at, why, code].filter(Boolean).join(" ");
}

const accountText = (a: TeamsAccount | undefined) => [a?.name, a?.username].filter(Boolean).join(" · ");

// mark changes when a sign-in came back, also when it was already confirmed in another tab.
const mark = (c: TeamsConn | undefined) => `${c?.pending?.signInId ?? ""}/${c?.connectedAt ?? ""}`;

// TeamsCard is the member's Microsoft Teams sign-in (ADR 0154). Coming back from Microsoft
// connects it, unless another account is in use: then the card asks before that one is replaced.
export function TeamsCard({ st, reload, onSignIn, available }: { st: TeamsConn | undefined; reload: () => void; onSignIn: () => void; available: boolean }) {
  const tr = useT();
  const toast = useToast();
  const poll = usePolling();
  const [status, setStatus] = useState("");
  const [busy, setBusy] = useState(false);
  const pending = st?.pending;

  // The attempt under way, or 0. A poll whose attempt is no longer this one ends silently.
  const attempt = useRef(0);
  const seq = useRef(0);
  const settle = (text: string) => {
    attempt.current = 0;
    setStatus(text);
  };
  useEffect(
    () =>
      onTeams((o) => {
        if (attempt.current) settle(o === "ok" || o === "confirm" ? "" : tr(`teams.return_${o}`));
        reload();
      }),
    [reload, tr],
  );

  const failed = (msg: string) => toast(tr("conn.connect_failed", { msg }), { kind: "warn" });
  const act = async (fn: () => Promise<Reply<unknown> | null>) => {
    settle("");
    setBusy(true);
    try {
      const err = replyError(await fn());
      if (err) failed(err.message || "");
      else announceTeams("ok");
    } catch (e) {
      failed(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
      reload();
    }
  };

  const start = async () => {
    setTeamsSameTab(false);
    const tab = openSignInTab(); // inside the click, before the first await
    setBusy(true);
    try {
      const res = await startTeamsOAuth();
      const url = isOk(res) ? safeAuthorizeUrl(res.authorize_url) : null;
      if (!url) {
        tab?.close();
        const err = replyError(res);
        toast(err?.code === "not_configured" ? tr("teams.unconfigured") : tr("git.oauth_start_failed", { msg: err?.message || "" }), {
          kind: "warn",
        });
        return;
      }
      if (!tab) {
        setTeamsSameTab(true);
        window.location.assign(url); // the browser blocked the new tab
        return;
      }
      if (tab.closed) return;
      tab.location.href = url;
      onSignIn();
    } catch (e) {
      tab?.close();
      toast(tr("git.oauth_start_failed", { msg: e instanceof Error ? e.message : String(e) }), { kind: "warn" });
      return;
    } finally {
      setBusy(false);
    }
    const mine = ++seq.current;
    attempt.current = mine;
    setStatus(tr("teams.waiting"));
    const before = mark(st);
    poll({
      deadlineMs: 10 * 60 * 1000,
      firstDelayMs: 2500,
      onExpire: () => {
        if (attempt.current === mine) settle(tr("teams.timeout"));
      },
      step: async () => {
        if (attempt.current !== mine) return { stop: true };
        const d = await getConnections().catch(() => null);
        if (attempt.current !== mine) return { stop: true };
        if (!isOk(d) || mark(d.teams as TeamsConn | undefined) === before) return { stop: false, nextMs: 2000 };
        settle("");
        reload();
        return { stop: true };
      },
    });
  };

  return (
    <>
      {(st?.connected || st?.signInAgain || pending) && (
        <ConnectBox>
          {st?.connected && (
            <div className="p-who">
              <span className="p-em">{accountText(st.account)}</span>
              <DisconnectButton onClick={() => act(deleteTeams)} />
            </div>
          )}
          {st?.signInAgain && <p className="ps-note ps-note-warn p-card-note">{endedText(st)}</p>}
          {pending && (
            <div className="p-body">
              <p>{tr("teams.confirm_question", { account: accountText(pending.account) })}</p>
              {st?.connected && <Hint>{tr("teams.confirm_replaces")}</Hint>}
              <div className="flow">
                <button disabled={busy} onClick={() => void act(() => confirmTeams(pending.signInId))}>
                  {tr("teams.confirm")}
                </button>
                <button disabled={busy} onClick={() => void act(() => discardTeams(pending.signInId))}>
                  {tr("teams.discard")}
                </button>
              </div>
            </div>
          )}
        </ConnectBox>
      )}
      {(!pending || status) && (
        <ConnectSection title="connpage.ways">
          <ConnectBox>
            <div className="p-body">
              {!pending && (
                <div className="flow">
                  <button disabled={busy || !available} onClick={() => void start()}>
                    {st?.connected ? tr("teams.reconnect") : tr("teams.connect")}
                  </button>
                </div>
              )}
              {!pending && !available && <Hint>{tr("teams.unconfigured")}</Hint>}
              {status && <p className="muted">{status}</p>}
            </div>
          </ConnectBox>
        </ConnectSection>
      )}
    </>
  );
}
