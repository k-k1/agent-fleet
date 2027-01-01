import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useEffect, useRef, useState } from "react";
import { errText, raw } from "../../../core/api/client.ts";
import { connectionsResetSeq, useConnections } from "../parts/useConnections.ts";
import type { ProviderConn } from "../../../types/session.ts";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { OnOff } from "../parts/controls.tsx";
import { Hint, DisconnectButton, IssueLink } from "../parts/providerCard.tsx";
import { useTenantStore } from "../../../core/store/tenant.ts";
import { getLocale, useT } from "../../../lib/i18n/index.ts";
import { assertBody } from "../workspace/workspaceApi.ts";
import { getConnections } from "../connect/connectApi.ts";
import { isOk } from "../api.ts";
import { inspectSlack, listSlackChannels, putSlackConn, type ChatConn } from "./chatApi.ts";
import { ConnectBox, ConnectSection } from "../connect/ConnectFrame.tsx";
import { SettingsPanel, PsRow, CHAT_EVENTS, ALL_EVENTS } from "./chatCardParts.tsx";
import { useGuardedPoll } from "../../../lib/readGuard.ts";
import { useReportDirty } from "../parts/dirtyScope.tsx";

// SlackCard — the Socket-Mode twin of DiscordCard (docs/log/37 Slack follow-up). Two tokens (bot
// xoxb- + app-level xapp-) → verify → pick channel → connect; details auto-save afterward.
export function SlackCard({ st, reload }: { st: ChatConn | undefined; reload: () => void }) {
  const tr = useT();
  const toast = useToast();
  const { patch } = useConnections();
  const email = useTenantStore((s) => s.whoami?.email || "");
  const [botToken, setBotToken] = useState("");
  const [appToken, setAppToken] = useState("");
  const [insp, setInsp] = useState<{ botName: string; teamName: string; botToken: string; appToken: string } | null>(null);
  const [chans, setChans] = useState<{ id: string; label: string }[] | null>(null);
  const [channel, setChannel] = useState("");
  const [dm, setDm] = useState(false);
  const [userId, setUserId] = useState("");
  const [threads, setThreads] = useState(true);
  const [receive, setReceive] = useState(false);
  const [fullText, setFullText] = useState(false);
  const [mirror, setMirror] = useState(true);
  const [events, setEvents] = useState<string[]>(ALL_EVENTS);
  const [busy, setBusy] = useState(false);
  const [localSt, setLocalSt] = useState<ChatConn | null>(null);
  const view = localSt?.connected ? localSt : st?.connected ? st : null;
  // An unconfirmed connect may turn out saved on the re-read: the verified token must not
  // outlive that, or a later disconnect would offer to reconnect with it.
  const connected = !!view;
  useReportDirty(!connected && (insp !== null || botToken !== "" || appToken !== ""));
  const viewRef = useRef(view);
  viewRef.current = view;
  const saveSeq = useRef(0);
  useEffect(() => {
    if (!connected) return;
    setInsp(null);
    setChans(null);
  }, [connected]);

  // `sent` is the text field as an unconfirmed save carried it: text typed since then stays.
  const seed = (v: ChatConn, sent?: string) => {
    setDm(v.mode === "dm");
    setThreads(!!v.threads);
    setReceive(!!v.receive);
    setMirror(v.mirrorInput !== false);
    setFullText(!!v.fullText);
    setUserId((cur) => (sent === undefined || cur === sent ? v.userId || "" : cur));
    setChannel(v.channelId || "");
    setEvents(Array.isArray(v.events) && v.events.length ? v.events : ALL_EVENTS);
  };

  useEffect(() => {
    if (view) seed(view);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [view?.mode, view?.channelId]);

  const verify = async () => {
    if (!botToken.trim()) return;
    setBusy(true);
    try {
      const res = await inspectSlack(botToken.trim(), appToken.trim());
      if (res && res.error) {
        toast(tr("conn.connect_failed", { msg: errText(res.error) }));
        return;
      }
      assertBody(res);
      setInsp({ botName: res.botName, teamName: res.teamName, botToken: botToken.trim(), appToken: appToken.trim() });
      setBotToken("");
      setAppToken("");
    } finally {
      setBusy(false);
    }
  };

  // Poll the bot's channels while the app is being added to one. The period does not restart with
  // each answer, so reads can overlap: only an answer newer than the last one landed fills the
  // picker, and one still in flight when the poll stops (a list arrived, DM chosen, connected) or
  // the bot token changes is dropped. A user id the first answer resolves reads again at once: the
  // Agent looks the user up after listing the channels, so the bot may have been invited since.
  const found = !!(chans && chans.length > 0);
  useGuardedPoll(
    (tk) => {
      if (!insp) return;
      void listSlackChannels(insp.botToken, email).then((res) => {
        if (!res || res.error || !tk.land()) return;
        const opts = (Array.isArray(res.channels) ? res.channels : []).map((c) => ({ id: c.id, label: "#" + c.name }));
        setChans(opts);
        const resolved = res.resolvedUserId;
        // An update, not the closure's userId: the answer may arrive after a render that set one.
        if (resolved) setUserId((cur) => (cur === "" ? resolved : cur));
        if (opts.length === 1) setChannel(opts[0].id);
      });
    },
    insp && !dm && !found ? 3000 : null,
    [insp, email, userId],
  );

  const body = (botToken: string, appToken: string, over: Record<string, unknown> = {}) => ({
    botToken,
    appToken,
    channelId: dm ? "" : channel,
    userId: userId.trim(),
    events,
    threads: !dm && threads,
    receive: !dm && receive,
    mirrorInput: !dm && threads ? mirror : undefined,
    fullText,
    lang: getLocale(),
    ...over,
  });

  const connect = async () => {
    if (!insp || (dm ? !userId.trim() : !channel) || (receive && !userId.trim())) return;
    setBusy(true);
    try {
      const since = connectionsResetSeq();
      const res = await putSlackConn(body(insp.botToken, insp.appToken));
      if (res && res.error) {
        toast(tr("conn.connect_failed", { msg: errText(res.error) }));
        return;
      }
      // Only the saved connection's status confirms the connect. Without it the status is read
      // while connect stays busy: pressing it over a connection that was saved sends the test
      // notification again. Anything but "connected" keeps the token and destination to retry.
      // The card reads for itself: a shared read is dropped when another card starts a reload.
      // Its answer only ends the form; in localSt it would hide later reads.
      if (!res?.connected) {
        toast(tr("conn.connect_unconfirmed"), { kind: "error" });
        const now = await getConnections().catch(() => null);
        if (isOk(now) && now.slack?.connected) {
          setInsp(null);
          setChans(null);
        }
        reload();
        return;
      }
      toast(res.testError ? tr("ops.dc_test_failed", { msg: String(res.testError) }) : tr("ops.sl_test_sent"), res.testError ? { kind: "error" } : { kind: "success" });
      setLocalSt(res);
      // The list and a later visit know it from here, whether or not the read below comes through.
      patch("slack", res as ProviderConn, since);
      setInsp(null);
      setChans(null);
    } finally {
      setBusy(false);
    }
    reload();
  };

  const persist = async (over: Record<string, unknown> = {}) => {
    const seq = ++saveSeq.current;
    const since = connectionsResetSeq();
    const res = await putSlackConn(body("", "", over));
    if (res && res.error) {
      toast(tr("conn.connect_failed", { msg: errText(res.error) }));
      return;
    }
    // Without the saved status the toggled value is unconfirmed: put the form back to what a
    // read shows, or else to the last confirmed status. A later save or a disconnect takes
    // over, as every save carries the whole form.
    if (!res?.connected) {
      toast(tr("conn.save_unconfirmed"), { kind: "error" });
      const now = await getConnections().catch(() => null);
      if (seq !== saveSeq.current) return;
      const saved = isOk(now) && now.slack?.connected ? now.slack : viewRef.current;
      if (saved) seed(saved, userId);
      reload();
      return;
    }
    setLocalSt(res);
    if (seq === saveSeq.current) patch("slack", res as ProviderConn, since);
    reload();
  };

  const disconnect = async () => {
    saveSeq.current++;
    await raw("api/connections/slack", { method: "DELETE" });
    setLocalSt(null);
    reload();
  };

  return (
    <>
      {view && (
        <ConnectBox>
          <div className="p-who">
            <span className="p-em">{tr(view.mode === "channel" ? "ops.dc_connected_channel" : "ops.dc_connected_dm")}</span>
            {view.botName && <span className="p-pl">{view.botName}</span>}
            {view.teamName && <span className="p-pl">{view.teamName}</span>}
            {view.operator && <span className="p-pl">{tr("ops.dc_pill_operator")}</span>}
            <DisconnectButton onClick={disconnect} />
          </div>
        </ConnectBox>
      )}
      {!view && (
        <ConnectSection title="connpage.ways">
          <ConnectBox>
            {!insp ? (
              <div className="p-body">
                <div className="flow">
                  <input {...NO_AUTOFILL}
                    className="cinput"
                    type="password"
                    placeholder={tr("ops.sl_bot_placeholder")}
                    value={botToken}
                    onChange={(e) => setBotToken(e.target.value)}
                  />
                </div>
                <div className="flow">
                  <input {...NO_AUTOFILL}
                    className="cinput"
                    type="password"
                    placeholder={tr("ops.sl_app_placeholder")}
                    value={appToken}
                    onChange={(e) => setAppToken(e.target.value)}
                  />
                  <button disabled={busy || !botToken.trim()} onClick={verify}>
                    {tr("ops.dc_verify")}
                  </button>
                </div>
                <Hint>{tr("ops.sl_hint")}</Hint>
                <IssueLink url="https://api.slack.com/apps" />
              </div>
            ) : (
              <div className="p-body">
                <div className="flow">
                  <span className="p-em">{insp.botName}</span>
                  {insp.teamName && <span className="p-pl">{insp.teamName}</span>}
                </div>
                {dm ? (
                  <div className="flow">
                    <input {...NO_AUTOFILL}
                      className="cinput"
                      type="text"
                      placeholder={tr("ops.sl_user_placeholder")}
                      value={userId}
                      onChange={(e) => setUserId(e.target.value)}
                    />
                    <button disabled={busy || !userId.trim()} onClick={connect}>
                      {tr("conn.connect")}
                    </button>
                  </div>
                ) : !found ? (
                  <p className="muted">{tr("ops.sl_waiting_channel")}</p>
                ) : (
                  <div className="flow">
                    <select className="cinput" value={channel} onChange={(e) => setChannel(e.target.value)}>
                      <option value="">{tr("ops.dc_channel_select")}</option>
                      {chans!.map((c) => (
                        <option key={c.id} value={c.id}>
                          {c.label}
                        </option>
                      ))}
                    </select>
                    <button disabled={busy || !channel} onClick={connect}>
                      {tr("conn.connect")}
                    </button>
                  </div>
                )}
                <button className="linklike" onClick={() => setDm(!dm)}>
                  {tr(dm ? "ops.dc_advanced_channel" : "ops.dc_advanced_dm")}
                </button>
              </div>
            )}
          </ConnectBox>
        </ConnectSection>
      )}
      {view && (
        <SettingsPanel>
          {view.mode === "channel" && (
            <>
              <PsRow data-settings-item="chat.slack.threads" label={tr("ops.dc_threads_label")} sub={tr("ops.dc_threads_sub")}>
                <OnOff value={threads} onChange={(v) => (setThreads(v), persist({ threads: v }))} />
              </PsRow>
              <PsRow data-settings-item="chat.slack.member-id" label={tr("ops.sl_user_label")} sub={tr("ops.sl_user_sub")}>
                <input {...NO_AUTOFILL}
                  className="cinput"
                  type="text"
                  style={{ maxWidth: "12em" }}
                  placeholder={tr("ops.sl_user_placeholder")}
                  value={userId}
                  onChange={(e) => setUserId(e.target.value)}
                  onBlur={() => persist()}
                />
              </PsRow>
              <PsRow data-settings-item="chat.slack.receive" label={tr("ops.dc_receive_label")} sub={tr("ops.sl_receive_sub")}>
                <OnOff value={receive} onChange={(v) => (setReceive(v), persist({ receive: v }))} />
              </PsRow>
              {threads && (
                <PsRow data-settings-item="chat.slack.mirror" label={tr("ops.dc_mirror_label")} sub={tr("ops.dc_mirror_sub")}>
                  <OnOff value={mirror} onChange={(v) => (setMirror(v), persist({ mirrorInput: v }))} />
                </PsRow>
              )}
            </>
          )}
          {CHAT_EVENTS.map(([key, label]) => (
            <PsRow data-settings-item={`chat.slack.event.${key}`} key={key} label={tr(label as Parameters<typeof tr>[0])}>
              <OnOff
                value={events.includes(key)}
                onChange={(on) => {
                  const next = on ? [...events.filter((k) => k !== key), key] : events.filter((k) => k !== key);
                  setEvents(next);
                  persist({ events: next });
                }}
              />
            </PsRow>
          ))}
          <PsRow data-settings-item="chat.slack.full-text" label={tr("ops.dc_fulltext_label")} sub={tr("ops.dc_fulltext_sub")}>
            <OnOff value={fullText} onChange={(v) => (setFullText(v), persist({ fullText: v }))} />
          </PsRow>
        </SettingsPanel>
      )}
    </>
  );
}
