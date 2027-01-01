import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useEffect, useRef, useState } from "react";
import { errText, raw } from "../../../core/api/client.ts";
import { connectionsResetSeq, useConnections } from "../parts/useConnections.ts";
import type { ProviderConn } from "../../../types/session.ts";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { OnOff } from "../parts/controls.tsx";
import { Hint, DisconnectButton, IssueLink } from "../parts/providerCard.tsx";
import { getLocale, useT } from "../../../lib/i18n/index.ts";
import { assertBody } from "../workspace/workspaceApi.ts";
import { getConnections } from "../connect/connectApi.ts";
import { isOk } from "../api.ts";
import { inspectDiscord, listDiscordGuilds, putDiscordConn, type ChatConn } from "./chatApi.ts";
import { ConnectBox, ConnectSection } from "../connect/ConnectFrame.tsx";
import { SettingsPanel, PsRow, CHAT_EVENTS, ALL_EVENTS } from "./chatCardParts.tsx";
import { useGuardedPoll } from "../../../lib/readGuard.ts";
import { useReportDirty } from "../parts/dirtyScope.tsx";

// DiscordCard — connect = token → verify → invite → pick channel → connect (adjacent). The
// detail settings appear only AFTER connect, in the collapsible SettingsPanel that
// auto-saves each toggle. docs/log/37 P1.
export function DiscordCard({ st, reload }: { st: ChatConn | undefined; reload: () => void }) {
  const tr = useT();
  const toast = useToast();
  const { patch } = useConnections();
  const [token, setToken] = useState("");
  const [insp, setInsp] = useState<{ botName: string; inviteUrl: string; token: string } | null>(null);
  const [chans, setChans] = useState<{ id: string; label: string; ownerId?: string; ownerName?: string }[] | null>(null);
  const [channel, setChannel] = useState("");
  const [dm, setDm] = useState(false);
  const [userId, setUserId] = useState("");
  // Detail settings — defaults applied on connect, then edited in the panel (auto-save).
  const [threads, setThreads] = useState(true);
  const [receive, setReceive] = useState(false);
  const [fullText, setFullText] = useState(false);
  const [mirror, setMirror] = useState(true);
  const [mention, setMention] = useState("");
  const [autoMention, setAutoMention] = useState<{ id: string; name: string } | null>(null);
  const [events, setEvents] = useState<string[]>(ALL_EVENTS);
  const [busy, setBusy] = useState(false);
  // The PUT response is the fresh status — trust it immediately (a transient parent
  // refetch failure otherwise flips the card back to "not connected" right after a change).
  const [localSt, setLocalSt] = useState<ChatConn | null>(null);
  const view = localSt?.connected ? localSt : st?.connected ? st : null;
  // An unconfirmed connect may turn out saved on the re-read: the verified token must not
  // outlive that, or a later disconnect would offer to reconnect with it.
  const connected = !!view;
  useReportDirty(!connected && (insp !== null || token !== ""));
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
    setMention((cur) => (sent === undefined || cur === sent ? v.mentionUserId || "" : cur));
    setChannel(v.channelId || "");
    setEvents(Array.isArray(v.events) && v.events.length ? v.events : ALL_EVENTS);
  };

  // Seed the detail settings from the live connection, re-seeding only when the
  // connection IDENTITY changes (mode/channel) — not on every status refresh, so a
  // just-toggled value isn't clobbered before the parent reload catches up.
  useEffect(() => {
    if (view) seed(view);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [view?.mode, view?.channelId]);

  const pickChannel = (id: string, opts?: typeof chans) => {
    setChannel(id);
    const opt = (opts ?? chans ?? []).find((c) => c.id === id);
    if (opt?.ownerId && (mention === "" || mention === autoMention?.id)) {
      setMention(opt.ownerId);
      setAutoMention({ id: opt.ownerId, name: opt.ownerName || "" });
    }
  };

  const verify = async () => {
    if (!token.trim()) return;
    setBusy(true);
    try {
      const res = await inspectDiscord(token.trim());
      if (res && res.error) {
        toast(tr("conn.connect_failed", { msg: errText(res.error) }));
        return;
      }
      assertBody(res);
      setInsp({ botName: res.botName, inviteUrl: res.inviteUrl, token: token.trim() });
      setToken("");
    } finally {
      setBusy(false);
    }
  };

  // Poll the bot's guilds while the invite is pending; fill the channel picker on arrival. The
  // period does not restart with each answer, so reads can overlap: only an answer newer than the
  // last one landed fills the picker, and one still in flight when the poll stops (a list arrived,
  // DM chosen, connected) or the token changes is dropped.
  const found = !!(chans && chans.length > 0);
  useGuardedPoll(
    (tk) => {
      if (!insp) return;
      void listDiscordGuilds(insp.token).then((res) => {
        if (!res || res.error || !tk.land()) return;
        const guilds = Array.isArray(res.guilds) ? res.guilds : [];
        const opts = guilds.flatMap((g) =>
          (g.channels || []).map((c) => ({
            id: c.id,
            label: (guilds.length > 1 ? g.name + " / " : "") + "#" + c.name,
            ownerId: g.ownerId,
            ownerName: g.ownerName,
          })),
        );
        setChans(opts);
        if (opts.length === 1) pickChannel(opts[0].id, opts);
      });
    },
    insp && !dm && !found ? 3000 : null,
    [insp],
  );

  // Build the PUT body from the current settings; `token` empty = edit (reuse stored).
  const body = (token: string, over: Record<string, unknown> = {}) => ({
    token,
    channelId: dm ? "" : channel,
    userId: dm ? userId.trim() : "",
    events,
    threads: !dm && threads,
    receive: !dm && receive,
    mirrorInput: !dm && threads ? mirror : undefined,
    mentionUserId: dm ? "" : mention.trim(),
    fullText,
    lang: getLocale(),
    ...over,
  });

  // Fresh connect: sends the token + destination + the DEFAULT settings; the backend
  // fires one test notification so "did it arrive?" is answered on the spot.
  const connect = async () => {
    if (!insp || (dm ? !userId.trim() : !channel)) return;
    setBusy(true);
    try {
      const since = connectionsResetSeq();
      const res = await putDiscordConn(body(insp.token));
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
        if (isOk(now) && now.discord?.connected) {
          setInsp(null);
          setChans(null);
        }
        reload();
        return;
      }
      toast(res.testError ? tr("ops.dc_test_failed", { msg: String(res.testError) }) : tr("ops.dc_test_sent"), res.testError ? { kind: "error" } : { kind: "success" });
      setLocalSt(res);
      // The list and a later visit know it from here, whether or not the read below comes through.
      patch("discord", res as ProviderConn, since);
      setInsp(null);
      setChans(null);
    } finally {
      setBusy(false);
    }
    reload();
  };

  // Auto-save a settings change on a live connection (edit: token omitted → reuse stored).
  // The full payload is sent so the backend's non-pointer fields aren't wiped; no test
  // notification fires on an edit (backend), so per-toggle saves don't spam the channel.
  const persist = async (over: Record<string, unknown> = {}) => {
    const seq = ++saveSeq.current;
    const since = connectionsResetSeq();
    const res = await putDiscordConn(body("", over));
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
      const saved = isOk(now) && now.discord?.connected ? now.discord : viewRef.current;
      if (saved) seed(saved, mention);
      reload();
      return;
    }
    setLocalSt(res);
    if (seq === saveSeq.current) patch("discord", res as ProviderConn, since);
    reload();
  };

  const disconnect = async () => {
    saveSeq.current++;
    await raw("api/connections/discord", { method: "DELETE" });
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
                    placeholder={tr("ops.dc_token_placeholder")}
                    value={token}
                    onChange={(e) => setToken(e.target.value)}
                  />
                  <button disabled={busy || !token.trim()} onClick={verify}>
                    {tr("ops.dc_verify")}
                  </button>
                </div>
                <Hint>{tr("ops.dc_hint")}</Hint>
                <IssueLink url="https://discord.com/developers/applications" />
              </div>
            ) : (
              <div className="p-body">
                <div className="flow">
                  <span className="p-em">{insp.botName}</span>
                  <button onClick={() => window.open(insp.inviteUrl, "_blank", "noopener")}>{tr("ops.dc_invite")}</button>
                </div>
                {dm ? (
                  <div className="flow">
                    <input {...NO_AUTOFILL}
                      className="cinput"
                      type="text"
                      placeholder={tr("ops.dc_user_placeholder")}
                      value={userId}
                      onChange={(e) => setUserId(e.target.value)}
                    />
                    <button disabled={busy || !userId.trim()} onClick={connect}>
                      {tr("conn.connect")}
                    </button>
                  </div>
                ) : !found ? (
                  <p className="muted">{tr("ops.dc_waiting_guild")}</p>
                ) : (
                  <div className="flow">
                    <select className="cinput" value={channel} onChange={(e) => pickChannel(e.target.value)}>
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
              <PsRow data-settings-item="chat.discord.threads" label={tr("ops.dc_threads_label")} sub={tr("ops.dc_threads_sub")}>
                <OnOff value={threads} onChange={(v) => (setThreads(v), persist({ threads: v }))} />
              </PsRow>
              <PsRow data-settings-item="chat.discord.mention"
                label={tr("ops.dc_mention_label")}
                sub={autoMention && mention === autoMention.id && autoMention.name ? tr("ops.dc_mention_auto", { name: autoMention.name }) : undefined}
              >
                <input {...NO_AUTOFILL}
                  className="cinput"
                  type="text"
                  style={{ maxWidth: "14em" }}
                  placeholder={tr("ops.dc_mention_placeholder")}
                  value={mention}
                  onChange={(e) => setMention(e.target.value)}
                  onBlur={() => persist()}
                />
              </PsRow>
              <PsRow data-settings-item="chat.discord.receive" label={tr("ops.dc_receive_label")} sub={tr("ops.dc_receive_sub")}>
                <OnOff value={receive} onChange={(v) => (setReceive(v), persist({ receive: v }))} />
              </PsRow>
              {threads && (
                <PsRow data-settings-item="chat.discord.mirror" label={tr("ops.dc_mirror_label")} sub={tr("ops.dc_mirror_sub")}>
                  <OnOff value={mirror} onChange={(v) => (setMirror(v), persist({ mirrorInput: v }))} />
                </PsRow>
              )}
            </>
          )}
          {CHAT_EVENTS.map(([key, label]) => (
            <PsRow data-settings-item={`chat.discord.event.${key}`} key={key} label={tr(label as Parameters<typeof tr>[0])}>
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
          <PsRow data-settings-item="chat.discord.full-text" label={tr("ops.dc_fulltext_label")} sub={tr("ops.dc_fulltext_sub")}>
            <OnOff value={fullText} onChange={(v) => (setFullText(v), persist({ fullText: v }))} />
          </PsRow>
        </SettingsPanel>
      )}
    </>
  );
}
