import { useEffect, useState } from "react";
import { putChatConn, type ChatConn } from "../chat/chatApi.ts";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useSettings, setSetting } from "../../../lib/settings.ts";
import { useWorkspaceStore } from "../../../core/store/workspace.ts";
import { useConnections } from "../parts/useConnections.ts";
import { useSettingsUI } from "../store.ts";
import { OnOff, Row } from "../parts/controls.tsx";
import { getLocale, useT } from "../../../lib/i18n/index.ts";
import { PushSection } from "../../push/PushSection.tsx";
import { NotificationTable } from "./NotificationTable.tsx";

// NotificationsTab — notification preferences. The top section is the notification table
// (NotificationTable: kinds × unread dot / OS notification / read aloud) under its two column
// masters, the browser's notification permission and the session voice notification switch. The
// lower one is the master on/off for notifications to the chat integrations (Discord / Slack):
// they are configured per connection on the server, so they stay out of the table; only a
// connected service is operable, and an unconnected one offers a link to its page in Connections.
// The master toggles the connection's notifyOff on the backend, which stops sending without
// disconnecting. To avoid wiping the other detailed settings, the whole payload is rebuilt
// from the current status and only notifyOff is replaced.
export function NotificationsTab() {
  const tr = useT();
  const toast = useToast();
  const s = useSettings();
  const running = useWorkspaceStore((st) => st.state) === "running";
  const openSettings = useSettingsUI((st) => st.openSettings);
  const { conns, reload } = useConnections();
  useEffect(() => {
    if (running) reload();
  }, [running, reload]);

  // Flip only the master mute, preserving the connection's other settings (the backend
  // PUT overwrites non-pointer fields, so resend them from the current status).
  const setNotify = async (kind: "discord" | "slack", st: ChatConn | undefined, on: boolean) => {
    const res = await putChatConn(kind, {
      // token + destination omitted → the backend reuses the stored connection.
      events: Array.isArray(st?.events) ? st.events : [],
      threads: !!st?.threads,
      receive: !!st?.receive,
      fullText: !!st?.fullText,
      mirrorInput: st?.mirrorInput !== false,
      mentionUserId: st?.mentionUserId || "",
      // lang is a non-pointer field: omitting it resets the stored value to the default
      // (Japanese). Send the current locale every time, as the connection card does — the
      // notification language follows the Console's display language by design.
      lang: getLocale(),
      notifyOff: !on,
    });
    if (res && res.error) {
      toast(tr("common.save_failed_msg", { msg: String(res.error.message || res.error) }));
      return;
    }
    reload();
  };

  const services: ["discord" | "slack", string][] = [
    ["discord", "Discord"],
    ["slack", "Slack"],
  ];

  return (
    <div className="display-settings">
      <section className="ds-group">
        <h4 className="ds-title">{tr("noti.table_title")}</h4>
        <OsPermission />
        <Row data-settings-item="notifications.voice" label={tr("tts.session_notify")}>
          <OnOff value={s.ttsSessionNotify} onChange={(v) => setSetting("ttsSessionNotify", v)} />
        </Row>
        <p className="muted ds-note">{tr("tts.note_session_notify")}</p>
        <NotificationTable />
        <p className="muted ds-note">{tr("noti.table_note")}</p>
      </section>

      <PushSection />

      <section className="ds-group">
        <h4 className="ds-title">{tr("noti.svc_title")}</h4>
        {!running ? (
          <p className="muted ds-note">{tr("noti.svc_ws_stopped")}</p>
        ) : !conns ? (
          <p className="muted pad">{tr("common.loading")}</p>
        ) : (
          services.map(([kind, name]) => {
            const st = conns[kind];
            return (
              <Row data-settings-item={`notifications.service.${kind}`} key={kind} label={name}>
                {st?.connected ? (
                  <OnOff value={st.notify !== false} onChange={(v) => setNotify(kind, st, v)} />
                ) : (
                  <button type="button" className="linklike" onClick={() => openSettings(kind)}>
                    {tr("noti.svc_open_chat")}
                  </button>
                )}
              </Row>
            );
          })
        )}
        <p className="muted ds-note">{tr("noti.svc_note")}</p>
      </section>
    </div>
  );
}

// OsPermission is the OS-notification column's master: the browser permission. The request is
// only offered while the browser would still ask; once denied, only the site settings can undo it.
function OsPermission() {
  const tr = useT();
  const [perm, setPerm] = useState(() => ("Notification" in window ? Notification.permission : "unsupported"));
  if (perm === "granted") return null;
  if (perm === "unsupported") return <p className="muted ds-note">{tr("noti.os_unsupported")}</p>;
  if (perm === "denied") return <p className="muted ds-note">{tr("noti.os_permission_denied")}</p>;
  return (
    <Row data-settings-item="notifications.os-permission" label={tr("noti.col_os")}>
      <button type="button" onClick={() => void Notification.requestPermission().then(setPerm, () => {})}>
        {tr("noti.allow_desktop")}
      </button>
    </Row>
  );
}
