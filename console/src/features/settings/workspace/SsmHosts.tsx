import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useEffect, useState } from "react";
import { Icon } from "../../../ui/Icon.tsx";
import { useConfirm } from "../../../ui/ConfirmProvider.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useSettings, setSetting } from "../../../lib/settings.ts";
import { SSM_HOST_COLORS, hostColorBase, termBackground } from "../../../lib/termcolor.ts";
import { useT } from "../../../lib/i18n/index.ts";
import type { ConnectLists } from "../connect/connectLists.ts";
import { useReportEdited } from "../parts/dirtyScope.tsx";
import { Field, Meta } from "../parts/mcpForm.tsx";
import { RegionSelect } from "../parts/RegionSelect.tsx";
import { useSettingsUI } from "../store.ts";
import { FieldGroup, deleteRow, pick, postJSON, useRows, type FieldEvent } from "./rowApi.tsx";
import { SshConfigImport } from "./SshConfigImport.tsx";
import { listSsmHosts, listSsmProfiles, type SsmHost, type SsmHostWrite } from "./ssmApi.ts";

// HostColorPicker chooses the terminal background hue for a host's sessions. The
// choice is a per-user setting (synced), applied to a session's terminal when it is
// created (new sessions to this host pick it up). Swatches show the vivid hue; the
// terminal itself renders a subtle dark tint of it.
function HostColorPicker({ hostId }: { hostId: string }) {
  const tr = useT();
  const settings = useSettings();
  const cur = settings.ssmHostColors?.[hostId] || "auto";
  const setColor = (id: string) =>
    setSetting("ssmHostColors", { ...(settings.ssmHostColors || {}), [hostId]: id });
  return (
    <div className="ssm-host-color" data-settings-item="ssm.host-color">
      <span className="ssm-meta-k">{tr("ssm.term_color")}</span>
      <div className="ssm-swatches">
        {SSM_HOST_COLORS.map((c) => {
          const base = c.base || hostColorBase("auto", hostId); // vivid identity color
          return (
            <button
              key={c.id}
              type="button"
              className={"ssm-swatch" + (cur === c.id ? " ssm-swatch--active" : "")}
              title={c.id === "auto" ? tr("ssm.color_auto_title") : tr(c.labelKey)}
              style={{ background: base }}
              onClick={() => setColor(c.id)}
            >
              {c.id === "auto" ? "A" : ""}
            </button>
          );
        })}
        <span className="ssm-swatch-preview" title={tr("ssm.term_preview_title")} style={{ background: termBackground("ssm", hostColorBase(cur, hostId)) }}>
          {tr("ssm.term_label")}
        </span>
      </div>
    </div>
  );
}

const emptyHost: Record<string, string> = { alias: "", profileId: "", instanceId: "", documentName: "", region: "" };

/** The page of the SSM hosts: an instance (alias, instance id, run-as document, optional region) and the AWS
 *  profile to reach it with. `lists` and `fresh` as in AwsProfiles.tsx. */
export function SsmHosts({ lists, fresh }: { lists?: Pick<ConnectLists, "awsProfiles" | "ssmHosts">; fresh?: string }) {
  const tr = useT();
  const askConfirm = useConfirm();
  const toast = useToast();
  const { rows: hosts, err: loadErr, reload: reloadHosts } = useRows(listSsmHosts, lists?.ssmHosts, fresh);
  const { rows: profiles, reload: reloadProfiles } = useRows(listSsmProfiles, lists?.awsProfiles, fresh);
  const reload = () => {
    reloadHosts();
    reloadProfiles();
  };
  const [importOpen, setImportOpen] = useState(false);
  const [f, setF] = useState<Record<string, string>>(emptyHost);
  const [busy, setBusy] = useState(false);
  const [open, setOpen] = useState(false);
  // The host being edited (its id); its form replaces the row's details.
  const [editing, setEditing] = useState<string | null>(null);
  const edited = editing ? hosts?.find((h) => h.id === editing) : undefined;
  useReportEdited(f, edited ? pick(edited, emptyHost) : emptyHost);
  const set = (k: string) => (e: FieldEvent) => setF((p) => ({ ...p, [k]: e.target.value }));
  const setVal = (k: string) => (v: string) => setF((p) => ({ ...p, [k]: v }));
  const profileOf = (id: string) => (profiles || []).find((p) => p.id === id);
  const profileRegion = profileOf(f.profileId)?.region;
  const noProfiles = profiles !== null && profiles.length === 0;
  // The profile must be one the current list holds: a dead id (deleted while the form was
  // open, or the list not loaded yet) would only come back from the CP as bad_profile.
  const valid = f.alias.trim() && f.instanceId.trim() && !!profileOf(f.profileId);

  const close = () => {
    setOpen(false);
    setEditing(null);
    setF(emptyHost);
  };
  useEffect(() => {
    if (editing && hosts && !hosts.some((h) => h.id === editing)) close();
  }, [hosts, editing]);
  // Drop a picked profile that the refreshed list no longer has, so the select and what Save
  // sends agree.
  useEffect(() => {
    if (profiles !== null && f.profileId && !profiles.some((p) => p.id === f.profileId)) {
      setF((p) => ({ ...p, profileId: "" }));
    }
  }, [profiles, f.profileId]);
  const startAdd = () => {
    setEditing(null);
    setF(emptyHost);
    setOpen(true);
  };
  const startEdit = (h: SsmHost) => {
    setOpen(false);
    setF(pick(h, emptyHost));
    setEditing(h.id);
  };
  const save = async () => {
    if (!valid) return;
    setBusy(true);
    try {
      const body: SsmHostWrite = {
        alias: f.alias.trim(),
        profileId: f.profileId,
        instanceId: f.instanceId.trim(),
        documentName: f.documentName.trim(),
        region: f.region.trim(),
      };
      const ok = editing
        ? await postJSON(`api/ssm/hosts/${encodeURIComponent(editing)}`, "PUT", body, toast)
        : await postJSON("api/ssm/hosts", "POST", body, toast);
      if (!ok) return;
      close();
      reload();
    } finally {
      setBusy(false);
    }
  };
  const remove = async (id: string) => {
    const ok = await askConfirm({
      title: tr("ssm.host_del_title"),
      body: tr("ssm.host_del_body"),
      confirmLabel: tr("common.delete_confirm"),
      danger: true,
    });
    if (!ok) return;
    setBusy(true);
    try {
      if ((await deleteRow(`api/ssm/hosts/${encodeURIComponent(id)}`, toast)) !== "ok") return;
      reload();
    } finally {
      setBusy(false);
    }
  };

  const form = (
    <div className={"ssm-frm" + (editing ? " ssm-frm-edit" : "")}>
      <fieldset className="ssm-fieldset" disabled={busy}>
        <FieldGroup>
          <Field label={tr("ssm.f_use_profile")} req wide hint={tr("ssm.f_use_profile_hint")}>
            <select className="cinput" value={f.profileId} onChange={set("profileId")} autoFocus>
              <option value="">{tr("ssm.select_profile")}</option>
              {(profiles || []).map((p) => (
                <option key={p.id} value={p.id}>
                  {p.label}
                </option>
              ))}
            </select>
          </Field>
          <Field label={tr("ssm.f_alias")} req hint={tr("ssm.f_alias_hint")}>
            <input {...NO_AUTOFILL} className="cinput" placeholder="admin@web-01" value={f.alias} onChange={set("alias")} />
          </Field>
          <Field label={tr("ssm.f_instance_id")} req hint={<>{tr("ssm.f_instance_hint_1")}<code>aws ec2 describe-instances</code>{tr("ssm.f_instance_hint_2")}</>}>
            <input {...NO_AUTOFILL} className="cinput" placeholder="i-0123456789abcdef0" value={f.instanceId} onChange={set("instanceId")} />
          </Field>
          <Field label={tr("ssm.f_document")} hint={tr("ssm.f_document_hint")}>
            <input {...NO_AUTOFILL} className="cinput" placeholder="SSM-SessionManagerRunShell" value={f.documentName} onChange={set("documentName")} />
          </Field>
          <Field label={tr("ssm.meta_region")} hint={tr("ssm.f_region_hint")}>
            <RegionSelect
              value={f.region}
              onChange={setVal("region")}
              emptyLabel={
                profileRegion ? tr("ssm.region_profile_default", { region: profileRegion }) : tr("ssm.f_region_placeholder")
              }
            />
          </Field>
        </FieldGroup>
      </fieldset>
      {editing && <p className="field-help ssm-edit-notes">{tr("ssm.edit_host_note")}</p>}
      <div className="ssm-frm-foot">
        <button className="primary" disabled={busy || !valid} onClick={save}>
          {editing ? tr("common.save") : tr("ssm.add_host")}
        </button>
        <button className="ghost" disabled={busy} onClick={close}>
          {tr("common.cancel")}
        </button>
        <span className="req-note">
          <b>*</b> {tr("ssm.req_note")}
        </span>
      </div>
    </div>
  );

  // Offered without a profile too: the import can bring the profiles its hosts name.
  const importButton = (
    <button className="ghost ssm-import-ssh-toggle" onClick={() => setImportOpen(true)}>
      <Icon name="cloud-upload" /> {tr("ssm.ssh_open")}
    </button>
  );

  return (
    <section className="ds-group ssm-tab" data-settings-item="ssm.hosts">
      <div className="ds-title">{tr("ssm.host_cat")}</div>
      <div className="field-help">
        {tr("ssm.host_help_1")}
        <code>aws ssm start-session --target &lt;instance&gt; --document-name &lt;document&gt;</code>
        {tr("ssm.host_help_2")}
      </div>
      {loadErr && <p className="ssm-load-err">{tr(hosts === null ? "ssm.load_failed" : "ssm.refresh_failed", { msg: loadErr })}</p>}
      {hosts === null ? (
        !loadErr && <p className="muted pad">{tr("common.loading")}</p>
      ) : hosts.length === 0 ? (
        <p className="muted">{tr("ssm.host_empty")}</p>
      ) : (
        <ul className="ssm-list">
          {hosts.map((h) => {
            const prof = profileOf(h.profileId);
            return (
              <li key={h.id} className="ssm-item">
                <div className="ssm-item-head">
                  <span className="ssm-alias">{h.alias}</span>
                  <button
                    className="ghost ssm-row-action ssm-edit push"
                    title={tr("ssm.edit_host_title")}
                    disabled={busy || editing === h.id}
                    onClick={() => startEdit(h)}
                  >
                    {tr("ssm.edit")}
                  </button>
                  <button className="ghost danger ssm-row-action ssm-row-action--danger ssm-del" title={tr("common.delete")} disabled={busy} onClick={() => remove(h.id)}>
                    {tr("common.delete")}
                  </button>
                </div>
                {editing === h.id ? (
                  form
                ) : (
                  <>
                    <div className="ssm-meta">
                      <Meta k={tr("ssm.meta_instance")} v={h.instanceId} />
                      <Meta k={tr("ssm.meta_document")} v={h.documentName} />
                      <Meta k={tr("ssm.meta_region")} v={h.region} />
                      <Meta
                        k={tr("ssm.meta_profile")}
                        v={prof ? prof.label : profiles === null ? "" : <span className="ssm-missing">{tr("ssm.profile_missing")}</span>}
                        mono={false}
                      />
                    </div>
                    <HostColorPicker hostId={h.id} />
                  </>
                )}
              </li>
            );
          })}
        </ul>
      )}
      {noProfiles && !editing ? (
        <div className="ssm-dep">
          <span className="i">
            <Icon name="info" />
          </span>
          <span className="t">{tr("ssm.need_profile")}</span>
          <button className="primary" onClick={() => useSettingsUI.getState().openSettings("awsprofiles:add")}>
            {tr("ssm.add_profile")}
          </button>
          {importButton}
        </div>
      ) : open ? (
        form
      ) : (
        !editing && (
          <div className="flow">
            <button className="ghost ssm-add-toggle" onClick={startAdd}>
              <Icon name="add" /> {tr("ssm.add_host")}
            </button>
            {importButton}
          </div>
        )
      )}
      {importOpen && <SshConfigImport onClose={() => setImportOpen(false)} onImported={reload} />}
    </section>
  );
}
