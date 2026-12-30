import { useState } from "react";
import { errText } from "../../../core/api/client.ts";
import { isOk, type Reply } from "../api.ts";
import { approveSshHostKey, getSshWorkspace, releaseSshHold, renewSshHold, type SshWorkspace } from "./connectApi.ts";
import { isNotServed } from "./sshServed.ts";
import { useConfirm } from "../../../ui/ConfirmProvider.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { fmtDateTime } from "../../../lib/intl.ts";
import { useGuardedPoll, type ReadTicket } from "../../../lib/readGuard.ts";

// The member's own Workspace as SSH sees it (ADR 0152, "Idle stop" and "Host key"): whether open
// connections keep it from idle auto-stop, with renew and release, and a host key that changed and
// waits for approval. Rendered only inside the SSH devices section.

// The Control Plane's streams follow a renewal or a release within about 20 seconds, so a slower
// read would leave the text wrong for longer than the change itself takes.
const REFRESH_MS = 20_000;

const isState = (r: Reply<SshWorkspace> | null): r is SshWorkspace => isOk(r) && !!r.hold && !!r.host_key;

export function SshWorkspaceState() {
  const tr = useT();
  const confirm = useConfirm();
  const toast = useToast();
  const [ws, setWs] = useState<SshWorkspace | null>(null);
  const [notServed, setNotServed] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  // A failed read reports itself and keeps the last good state; it never lands the "state" lane,
  // so an older read that did succeed can still show.
  const read = async (tk: ReadTicket) => {
    let res: Reply<SshWorkspace> | null = null;
    try {
      res = await getSshWorkspace();
    } catch {
      // Reported below, like an answer with no state in it.
    }
    if (isNotServed(res)) {
      if (tk.land("state")) setNotServed(true);
    } else if (isState(res)) {
      if (tk.land("state")) setWs(res);
      if (tk.land("error")) setError("");
    } else if (tk.land("error")) {
      setError(res?.error ? errText(res.error) : tr("tokens.ssh_ws_load_failed"));
    }
  };
  const guard = useGuardedPoll((tk) => void read(tk), notServed ? null : REFRESH_MS, []);
  // persist keeps the outcome of an action that cuts something off (it asked first) in the
  // notification center.
  const act = async (send: () => Promise<Reply<SshWorkspace> | null>, done: (next: SshWorkspace) => string, persist = false) => {
    setBusy(true);
    try {
      const res = await send();
      if (isState(res)) {
        // The write's answer is the newest state: a read still under way must not undo it.
        guard.claim("state", "error");
        setWs(res);
        setError("");
        toast(done(res), { kind: "success", persist });
        return;
      }
      toast(res?.error ? errText(res.error) : tr("err.unknown"));
    } catch {
      toast(tr("err.network"));
    } finally {
      setBusy(false);
    }
    // Refused, or the answer was lost: what is on screen may no longer be true.
    await read(guard.begin());
  };
  if (notServed) return null;
  if (!ws) return error ? <p role="alert" className="muted">{error}</p> : null;

  const { hold, host_key: key } = ws;
  const at = (sec: number) => fmtDateTime(sec * 1000);
  const hours = Math.round(hold.max_seconds / 3600);
  const over = hold.until * 1000 <= Date.now();
  const holdText = !ws.open ? tr("tokens.ssh_hold_closed")
    : hold.active ? tr("tokens.ssh_hold_active", { until: at(hold.until) })
      : !hold.until ? tr("tokens.ssh_hold_unused", { hours })
        : over ? tr("tokens.ssh_hold_over", { until: at(hold.until) })
          : tr("tokens.ssh_hold_ready", { until: at(hold.until) });
  const release = async () => {
    const ok = await confirm({
      title: tr("tokens.ssh_hold_release_title"),
      body: tr("tokens.ssh_hold_release_body"),
      confirmLabel: tr("tokens.ssh_hold_release"),
      danger: true,
      safeFocus: true,
    });
    if (ok) await act(releaseSshHold, () => tr("tokens.ssh_hold_released"), true);
  };
  // The fingerprint is taken when the button is pressed, so a key that changes behind the open
  // dialog is refused by the Control Plane instead of being approved unseen.
  const approve = async (fingerprint: string) => {
    const ok = await confirm({
      title: tr("tokens.ssh_key_approve_title"),
      body: tr("tokens.ssh_key_approve_body", { fingerprint }),
      confirmLabel: tr("tokens.ssh_key_approve"),
      danger: true,
      safeFocus: true,
    });
    if (ok) await act(() => approveSshHostKey(fingerprint), () => tr("tokens.ssh_key_approved"), true);
  };
  return (
    <div className="ssh-ws" data-settings-item="ssh.workspace">
      <h4>{tr("tokens.ssh_ws_title")}</h4>
      {error && <p role="alert">{error}</p>}
      {key.state === "held" && (
        <div className="ssh-ws-held" data-ssh-key="held">
          <strong>{tr("tokens.ssh_key_held")}</strong>
          <dl>
            {key.fingerprint && <><dt>{tr("tokens.ssh_key_recorded")}</dt><dd className="ssh-ws-fp">{key.fingerprint}</dd></>}
            <dt>{tr("tokens.ssh_key_pending")}</dt><dd className="ssh-ws-fp">{key.pending_fingerprint}</dd>
          </dl>
          {!key.checked && <p className="muted ds-note">{tr("tokens.ssh_key_unchecked")}</p>}
          {/* Until this start's key is compared, the held one is the previous start's: approving it
              could trust a key the Workspace no longer presents. */}
          <button type="button" disabled={busy || !key.checked} onClick={() => approve(key.pending_fingerprint)}>{tr("tokens.ssh_key_approve")}</button>
        </div>
      )}
      <p className="muted ds-note">{tr("tokens.ssh_ws_intro")}</p>
      <p data-ssh-hold>{holdText}</p>
      {hold.renewable && (
        <div className="ssh-ws-actions">
          <button type="button" disabled={busy} onClick={() => act(renewSshHold, (n) => tr("tokens.ssh_hold_renewed", { until: at(n.hold.until) }))}>
            {tr("tokens.ssh_hold_renew", { hours })}
          </button>
          {(hold.active || !over) && <button type="button" disabled={busy} onClick={release}>{tr("tokens.ssh_hold_release")}</button>}
        </div>
      )}
      {key.state !== "held" && (
        <>
          <h4>{tr("tokens.ssh_key_title")}</h4>
          {key.state === "none" ? <p className="muted ds-note">{tr(key.checked ? "tokens.ssh_key_none" : "tokens.ssh_key_unchecked")}</p> : (
            <>
              <p className="muted ds-note">{tr("tokens.ssh_key_trusted")}</p>
              <p className="ssh-ws-fp">{key.fingerprint}</p>
              {!key.checked && <p className="muted ds-note">{tr("tokens.ssh_key_unchecked")}</p>}
              <p className="muted ds-note">{tr("tokens.ssh_key_replace")}</p>
              <p className="ssh-ws-fp">{`af-ssh-helper trust --replace ${key.fingerprint}`}</p>
            </>
          )}
        </>
      )}
    </div>
  );
}
