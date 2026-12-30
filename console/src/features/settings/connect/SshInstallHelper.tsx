import { useEffect, useState } from "react";
import { getSshHelperInstall } from "./connectApi.ts";
import { detectInstallOs, installCommand, isSafeChannelUrl, isSafeTenantSlug, loginCommand, safeLoginOrigin, type InstallOs } from "./sshInstall.ts";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useT } from "../../../lib/i18n/index.ts";
import { guideLinkProps } from "../../../lib/guideDocs.ts";
import { useTenantStore } from "../../../core/store/tenant.ts";

// The "Install the helper" block of the Workspace SSH tab (#6546): the one-line command for the
// member's OS, with the channel URL the Control Plane reports (it alone knows an operator's mirror),
// and under it the sign-in command with the Console's own address. The OS tab drives both boxes, and
// each copy button reads only the text of its own box.
// It is rendered only inside the SSH devices section, whose tab is absent where the deployment serves no SSH, so it
// has no "not served" state of its own.

const OS_TABS: { os: InstallOs; label: "tokens.ssh_install_os_unix" | "tokens.ssh_install_os_windows" }[] = [
  { os: "unix", label: "tokens.ssh_install_os_unix" },
  { os: "windows", label: "tokens.ssh_install_os_windows" },
];

export function SshInstallHelper() {
  const tr = useT();
  const toast = useToast();
  // The picker is shown from two memberships on; only then does the sign-in name the tenant, so
  // the device is the one for the tenant on screen (a single-tenant member has nothing to choose).
  const activeSlug = useTenantStore((s) => (s.showPicker ? s.tenant : ""));
  const [os, setOs] = useState<InstallOs>(() => detectInstallOs());
  // null until the answer is in; "" after a failed load, so a command is never built from nothing.
  const [channel, setChannel] = useState<string | null>(null);
  useEffect(() => {
    let alive = true;
    getSshHelperInstall().then(
      (res) => {
        const url = (res as { channel_url?: unknown } | null)?.channel_url;
        // Checked again here, with the Control Plane's whitelist: the command is pasted into a shell.
        if (alive) setChannel(isSafeChannelUrl(url) ? url : "");
      },
      () => { if (alive) setChannel(""); },
    );
    return () => { alive = false; };
  }, []);
  if (channel === null) return null;
  if (channel === "") return <p className="muted">{tr("tokens.ssh_install_failed")}</p>;
  const command = installCommand(os, channel);
  const origin = safeLoginOrigin(window.location.origin);
  const login = origin ? loginCommand(os, origin, activeSlug) : null;
  const copy = (text: string, done: string) => {
    if (!navigator.clipboard?.writeText) return toast(tr("common.copy_failed"));
    navigator.clipboard.writeText(text).then(
      () => toast(done, { kind: "success" }),
      () => toast(tr("common.copy_failed")),
    );
  };
  return (
    <div className="ssh-install" data-settings-item="ssh.install">
      <h4>{tr("tokens.ssh_install_title")}</h4>
      <p className="muted ds-note">{tr("tokens.ssh_install_intro")}</p>
      <div className="ui-seg choice-seg" role="tablist" aria-label={tr("tokens.ssh_install_os_tabs")}>
        {OS_TABS.map((t) => (
          <button
            key={t.os}
            type="button"
            role="tab"
            aria-selected={os === t.os}
            className={"seg-btn" + (os === t.os ? " seg-btn--active" : "")}
            onClick={() => setOs(t.os)}
          >
            {tr(t.label)}
          </button>
        ))}
      </div>
      <p className="muted ds-note">{tr("tokens.ssh_install_wsl")}</p>
      <textarea
        {...NO_AUTOFILL}
        className="ssh-install-cmd"
        readOnly
        rows={3}
        spellCheck={false}
        aria-label={tr("tokens.ssh_install_cmd_label")}
        value={command}
        onFocus={(e) => e.currentTarget.select()}
      />
      <div className="ssh-install-actions">
        <button type="button" onClick={() => copy(command, tr("tokens.ssh_install_copied"))}>{tr("tokens.ssh_install_copy")}</button>
        <a {...guideLinkProps("user/workspace/ssh")}>{tr("tokens.ssh_install_guide")}</a>
      </div>
      <p className="muted ds-note">{tr(login ? "tokens.ssh_install_where" : "tokens.ssh_install_where_other")}</p>
      {login && (
        <>
          <p className="muted ds-note">{tr("tokens.ssh_install_login_intro")}</p>
          {isSafeTenantSlug(activeSlug) && <p className="muted ds-note">{tr("tokens.ssh_install_login_tenant", { tenant: activeSlug })}</p>}
          <textarea
            {...NO_AUTOFILL}
            className="ssh-install-cmd"
            readOnly
            rows={2}
            spellCheck={false}
            aria-label={tr("tokens.ssh_install_login_cmd_label")}
            value={login}
            onFocus={(e) => e.currentTarget.select()}
          />
          <div className="ssh-install-actions">
            <button type="button" onClick={() => copy(login, tr("tokens.ssh_install_login_copied"))}>{tr("tokens.ssh_install_login_copy")}</button>
          </div>
        </>
      )}
    </div>
  );
}
