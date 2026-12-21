import { useState } from "react";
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

export function PiChatGPTCard({ connected, reload }: { connected: boolean; reload: () => void }) {
  const tr = useT();
  const toast = useToast();
  const [flow, setFlow] = useState<{ id: string; url: string } | null>(null);
  const [callback, setCallback] = useState("");
  const [busy, setBusy] = useState(false);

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

  const finish = async (action: "complete" | "cancel" | "disconnect") => {
    if (action !== "disconnect" && !flow) return;
    const id = flow?.id ?? "";
    setBusy(true);
    try {
      const result = action === "disconnect"
        ? await disconnectPi()
        : action === "cancel"
          ? await cancelPiLogin(id)
          : await completePiLogin(id, callback.trim());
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
      name={tr("conn.pi_chatgpt")}
      status={<StatusPill on={connected}>{tr(connected ? "conn.connected" : "conn.disconnected")}</StatusPill>}
    >
      {flow ? (
        <>
          <Hint>
            <a href={flow.url} target="_blank" rel="noopener noreferrer" className="flow-link">
              {tr("agents.claude_signin_link")}
            </a>
            {" "}{tr("conn.pi_chatgpt_callback_hint")}
          </Hint>
          <div className="flow">
            <input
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
