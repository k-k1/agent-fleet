import { useCallback, useEffect, useRef, useState } from "react";
import { errText } from "../../../core/api/client.ts";
import { isOk } from "../api.ts";
import { ConnectSection } from "./ConnectFrame.tsx";
import type { ConnectLists } from "./connectLists.ts";
import { usePageReads } from "./useAnswer.ts";
import { listSshDevices, revokeSshDevice, type SshDevice } from "./connectApi.ts";
import { sshDeviceStatus } from "./sshDevice.ts";
import { fetchSshDevices, isNotServed, noteSshDevicesReply } from "./sshServed.ts";
import { SshInstallHelper } from "./SshInstallHelper.tsx";
import { SshWorkspaceState } from "./SshWorkspaceState.tsx";
import { useConfirm } from "../../../ui/ConfirmProvider.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { fmtDateTime } from "../../../lib/intl.ts";

// The member's own Workspace SSH devices (ADR 0152, "Device" and "Revocation"): the computers
// that signed in with `af-ssh-helper login`, and the way to cut off a lost one.
//
// A deployment that does not serve SSH answers the whole route with a plain-text 404, before any
// session is looked at. That is "nothing to show", not a fault, so the section is absent there
// (the same as the tenant switch panel), and so is the install block inside it. The tab that holds
// the section is absent there too (sshServed.ts). Any other failure
// is reported, and a list already on screen stays: an older good answer is better than a blank
// after a failed reload.

const STATUS_KEY = {
  active: "tokens.ssh_status_active",
  expired: "tokens.ssh_status_expired",
  revoked: "tokens.ssh_status_revoked",
} as const;

/** `lists` and `fresh` as in TokensTab.tsx. */
export function SshDevices({ lists, fresh }: { lists?: Pick<ConnectLists, "sshDevices">; fresh?: string } = {}) {
  const tr = useT();
  const confirm = useConfirm();
  const toast = useToast();
  const [devices, setDevices] = useState<SshDevice[] | null>(null);
  // True once the deployment has answered 404: the section is not rendered at all.
  const [notServed, setNotServed] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState<string | null>(null);
  // The first load joins the rail's request for "is SSH served" when the two overlap; a reload after
  // a revoke asks again, so it never lands on an answer older than the change.
  const report = lists?.sshDevices.set;
  const held = useRef<SshDevice[]>([]);
  held.current = devices ?? [];
  const begin = usePageReads(lists?.sshDevices.lost);
  const load = useCallback(async (reload = false) => {
    const read = begin(reload);
    try {
      const res = reload ? await listSshDevices() : await fetchSshDevices();
      if (reload) noteSshDevicesReply(res);
      if (isNotServed(res)) {
        if (read.answered()) setNotServed(true);
        return;
      }
      if (res && !isOk(res)) {
        if (read.failed()) setError(errText(res.error));
        return;
      }
      // A reply with no list is a failed load: it must not read as "no devices".
      if (!res || !Array.isArray(res.devices)) throw new Error("no list");
      if (!read.answered()) return;
      setDevices(res.devices);
      report?.(res.devices);
      setError("");
    } catch {
      if (read.failed()) setError(tr("tokens.ssh_load_failed"));
    }
  }, [tr, report, begin]);
  useEffect(() => {
    void load();
  }, [load, fresh]);
  const revoke = async (d: SshDevice) => {
    const ok = await confirm({
      title: tr("tokens.ssh_revoke_title"),
      body: tr("tokens.ssh_revoke_body", { name: d.name || tr("tokens.unnamed") }),
      confirmLabel: tr("tokens.revoke"),
      danger: true,
    });
    if (!ok) return;
    setBusy(d.id);
    try {
      const res = await revokeSshDevice(d.id);
      // 404 is the answer for a device that is not (or no longer) the member's: reload shows the truth.
      if (!res.ok && res.status !== 404) {
        toast(tr("tokens.ssh_revoke_failed"));
        return;
      }
      if (res.ok) {
        toast(tr("tokens.ssh_revoked"), { kind: "success", persist: true });
        // The revoke is a confirmed fact: show it even if the reload below fails, so the row never
        // reads Active (with a Revoke button) for a device that is already revoked.
        const now = held.current.map((x) => (x.id === d.id ? { ...x, revoked: true } : x));
        setDevices(now);
        report?.(now);
      }
      await load(true);
    } catch {
      toast(tr("tokens.ssh_revoke_failed"));
    } finally {
      setBusy(null);
    }
  };
  if (notServed) return null;
  if (!devices) return error ? <p role="alert" className="muted">{error}</p> : null;
  const nowSec = Date.now() / 1000;
  const when = (ts: number) => (ts ? fmtDateTime(ts * 1000) : tr("tokens.ssh_never_used"));
  return (
    <>
      <ConnectSection title="tokens.ssh_title">
        <p className="muted ds-note">{tr("tokens.ssh_devices_per_tenant")}</p>
        {error && <p role="alert">{error}</p>}
        {devices.length === 0 ? <p className="muted">{tr("tokens.ssh_empty")}</p> : (
          <div className="conn-table" data-settings-item="ssh.devices">
            <table className="pat-table">
              <thead><tr>
                <th>{tr("tokens.ssh_device")}</th><th>{tr("tokens.ssh_os")}</th><th>{tr("tokens.ssh_helper")}</th>
                <th>{tr("tokens.th_last_used")}</th><th>{tr("tokens.ssh_addr")}</th><th>{tr("tokens.ssh_status")}</th><th />
              </tr></thead>
              <tbody>
                {devices.map((d) => {
                  const st = sshDeviceStatus(d, nowSec);
                  return (
                    <tr key={d.id} data-device={d.id} className={st === "active" ? undefined : "muted"}>
                      <td>{d.name || tr("tokens.unnamed")}{d.fingerprint && <small className="muted" style={{ display: "block" }}>{d.fingerprint}</small>}</td>
                      <td>{d.os}</td><td>{d.helper_version}</td>
                      <td>{when(d.last_used_at)}</td><td>{d.last_addr}</td>
                      <td>{tr(STATUS_KEY[st])}</td>
                      <td>
                        {st !== "revoked" && (
                          <button type="button" className="btn-ghost" disabled={busy !== null} onClick={() => revoke(d)}>{tr("tokens.revoke")}</button>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </ConnectSection>
      <SshInstallHelper />
      <SshWorkspaceState />
    </>
  );
}
