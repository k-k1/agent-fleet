import { useRef, useState } from "react";
import { errDetail } from "../../../core/api/client.ts";
import { useT } from "../../../lib/i18n/index.ts";
import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { DisconnectButton, Hint, ProviderCard, StatusPill } from "../parts/providerCard.tsx";
import {
  cancelPiLogin,
  completePiLogin,
  disconnectPi,
  startPiLogin,
} from "./credentialsApi.ts";
import { useReportDirty } from "../parts/dirtyScope.tsx";

function isPiRedirect(text: string, signInURL: string): boolean {
  const prefix = "http://127.0.0.1:1455/auth/callback?";
  if (!text.startsWith(prefix) || text.length > 8192 || /[\u0000-\u001f\u007f#]/.test(text)) return false;
  // The Agent uses net/url, which rejects raw semicolons and malformed percent escapes.
  if (/;|%(?![0-9a-f]{2})/i.test(text.slice(prefix.length)) || new TextEncoder().encode(text).length > 8192) return false;
  const redirect = new URL(text);
  const query = redirect.searchParams;
  const state = new URL(signInURL).searchParams.get("state");
  return !!state && query.getAll("state").length === 1 && query.get("state") === state &&
    query.getAll("code").length === 1 && !!query.get("code") &&
    query.getAll("client_id").length === 1 && !!query.get("client_id") && !query.has("error");
}

export function PiChatGPTCard({ connected, reload }: { connected: boolean; reload: () => void }) {
  const tr = useT();
  const toast = useToast();
  const [flow, setFlow] = useState<{ id: string; url: string } | null>(null);
  const [callback, setCallback] = useState("");
  useReportDirty(flow !== null && callback !== "");
  const [busy, setBusy] = useState(false);
  const callbackField = useRef<HTMLInputElement>(null);
  const canReadClipboard = !!navigator.clipboard?.readText;

  const start = async () => {
    setBusy(true);
    try {
      const res = await startPiLogin();
      if (!res || res.error || !res.url) {
        toast(tr("conn.connect_failed", { msg: res?.error ? errDetail(res.error) : "" }));
        return;
      }
      setFlow({ id: res.flow_id, url: res.url });
    } finally {
      setBusy(false);
    }
  };

  const finish = async (action: "complete" | "clipboard" | "cancel" | "disconnect") => {
    if (action !== "disconnect" && !flow) return;
    const id = flow?.id ?? "";
    setBusy(true);
    try {
      let url = callback.trim();
      if (action === "clipboard" && flow) {
        const text = await navigator.clipboard.readText().catch(() => null);
        if (!callbackField.current) return;
        url = text?.trim() ?? "";
        if (!isPiRedirect(url, flow.url)) {
          toast(tr(text === null ? "conn.pi_chatgpt_clipboard_unavailable" : "conn.pi_chatgpt_clipboard_invalid"), { kind: "error" });
          callbackField.current.focus();
          return;
        }
      }
      const result = action === "disconnect"
        ? await disconnectPi()
        : action === "cancel"
          ? await cancelPiLogin(id)
          : await completePiLogin(id, url);
      if (action === "clipboard" && result?.error?.code === "bad_callback") {
        toast(tr("conn.pi_chatgpt_clipboard_invalid"), { kind: "error" });
        callbackField.current?.focus();
        return;
      }
      if (!result || result.error) {
        toast(tr("conn.connect_failed", { msg: result?.error ? errDetail(result.error) : "" }));
        return;
      }
      setFlow(null);
      setCallback("");
      reload();
    } finally {
      setBusy(false);
    }
  };

  return (
    <ProviderCard
      id="pi"
      data-settings-item="credentials.pi"
      name={tr("conn.pi_chatgpt")}
      status={<StatusPill on={connected}>{tr(connected ? "conn.connected" : "conn.disconnected")}</StatusPill>}
    >
      {flow ? (
        <>
          <Hint>
            <a href={flow.url} target="_blank" rel="noopener noreferrer" className="flow-link">
              {tr("agents.claude_signin_link")}
            </a>
            {" "}{tr(canReadClipboard ? "conn.pi_chatgpt_clipboard_hint" : "conn.pi_chatgpt_callback_hint")}
          </Hint>
          <div className="flow">
            <input
              ref={callbackField}
              className="cinput"
              type="password"
              name="pi-oauth-callback"
              aria-label={tr("conn.pi_chatgpt_callback")}
              placeholder={tr("conn.pi_chatgpt_callback")}
              value={callback}
              onChange={(event) => setCallback(event.target.value)}
              {...NO_AUTOFILL}
              spellCheck={false}
            />
            {canReadClipboard && (
              <button type="button" disabled={busy} onClick={() => void finish("clipboard")}>
                {tr("conn.pi_chatgpt_clipboard_complete")}
              </button>
            )}
            <button type="button" disabled={busy} onClick={() => void finish("complete")}>{tr("agents.complete")}</button>
            <button type="button" className="ghost" disabled={busy} onClick={() => void finish("cancel")}>{tr("common.back")}</button>
          </div>
        </>
      ) : (
        <div className="p-who">
          <button type="button" disabled={busy} onClick={() => void start()}>
            {tr(connected ? "provider.reauth" : "conn.connect")}
          </button>
          {connected && <DisconnectButton disabled={busy} onClick={() => void finish("disconnect")} />}
        </div>
      )}
    </ProviderCard>
  );
}
