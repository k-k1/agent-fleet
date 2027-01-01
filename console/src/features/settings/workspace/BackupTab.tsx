// BackupTab — settings export / import (docs/log/79 / ADR 0060).
//
// Carries one person's settings out as a single JSON file so they can be read back on
// another deployment, another tenant or a new account. Only secret-free layers are carried:
// personal settings (what ui-prefs sync covers), AWS SSM (profiles and hosts), Google Cloud
// profiles and the user instructions. Connection tokens are deliberately excluded: the file is plaintext
// and meant to be shared casually as "just a settings file", and a single secret in it would
// make the whole artefact something that has to be handled carefully.
//
// Import rules:
//   1. Add only. Existing profiles / hosts are never overwritten (same name or same instance
//      is skipped, with the reason reported).
//   2. Never flatten accumulated data with an empty value. Personal settings are merged onto
//      the current ones (mergeImportedPrefs in settingsBundle.ts), so import cannot reopen the
//      hole that a whole-object PUT sync did when it wiped every device's learned state.
//   3. Never silence what did not go in. Version mismatches, type mismatches and hosts whose
//      referent is missing are surfaced as counts.
import { useCallback, useEffect, useRef, useState } from "react";
import { errDetail } from "../../../core/api/client.ts";
import { useConfirm } from "../../../ui/ConfirmProvider.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useWorkspaceStore } from "../../../core/store/workspace.ts";
import {
  getSettings,
  isAccumulatedSetting,
  isDeviceLocalSetting,
  setSettings,
  settingsDefaults,
  type Settings,
} from "../../../lib/settings.ts";
import {
  bundleFileName,
  buildBundle,
  exportablePrefs,
  mergeImportedPrefs,
  parseBundle,
  planGcpImport,
  planSsmImport,
  sanitizeImportedPrefs,
  summarizeBundle,
  toGcpSection,
  toInstructionsSection,
  toSsmSection,
  utf8Bytes,
  type BundleSections,
  type ParseError,
  type SectionKey,
  type SettingsBundle,
  type InstructionsSection,
} from "./settingsBundle.ts";
import { tCount, useT } from "../../../lib/i18n/index.ts";
import { fmtDateTime, DATETIME_FULL } from "../../../lib/intl.ts";
import { countOutcomes, executeSsmPlan, loadSsmLists } from "./ssmImportExec.ts";
import { useSettingsUI } from "../store.ts";
import { holdScope, useScopeSwitches } from "../../../core/store/tenant.ts";
import { editUserNotes, type UserNotesEdit } from "../personal/personalApi.ts";
import { isOk } from "../api.ts";
import {
  createGcpProfile,
  copyBeforeImport,
  getSettingsBackups,
  getUserNotes,
  listGcpProfiles,
  listSsmHostRows,
  listSsmProfileRows,
  type BackupRow,
  type GcpProfileRow,
  type SettingsBackups,
  type UserNotes,
} from "./backupApi.ts";

type Picked = Record<SectionKey, boolean>;
type Tr = ReturnType<typeof useT>;

interface Loaded {
  profiles: BackupRow[];
  hosts: BackupRow[];
  gcpProfiles: GcpProfileRow[];
  instructions: UserNotes | null;
}

/** The edit that puts the file's instructions in place of the ones read. A kind the Agent does not
 *  take instructions for is left out. */
function instructionsEdit(seen: UserNotes, file: InstructionsSection): UserNotesEdit {
  const targets: NonNullable<UserNotesEdit["targets"]> = {};
  for (const t of seen.targets) {
    if (t.supported && t.kind in file.targets) targets[t.kind] = { was: t.on, now: file.targets[t.kind] };
  }
  return {
    text: { was: seen.text, now: file.text },
    enabled: { was: seen.enabled, now: file.enabled },
    targets,
  };
}

export function BackupTab() {
  // What was read and the file picked belong to one tenant and member: a switch starts over.
  const switches = useScopeSwitches((s) => s.n);
  return <Backup key={switches} />;
}

function Backup() {
  const tr = useT();
  const toast = useToast();
  const askConfirm = useConfirm();
  const running = useWorkspaceStore((s) => s.state) === "running";
  const fileRef = useRef<HTMLInputElement>(null);

  const [loaded, setLoaded] = useState<Loaded>({ profiles: [], hosts: [], gcpProfiles: [], instructions: null });
  const [busy, setBusy] = useState(false);
  const [instrUnreadable, setInstrUnreadable] = useState(false);
  const [copies, setCopies] = useState<SettingsBackups | null>(null);
  const [exportPick, setExportPick] = useState<Picked>({ prefs: true, ssm: true, gcpProfiles: true, instructions: true });
  const [bundle, setBundle] = useState<SettingsBundle | null>(null);
  const [importPick, setImportPick] = useState<Picked>({ prefs: true, ssm: true, gcpProfiles: true, instructions: true });
  const [result, setResult] = useState<string[] | null>(null);

  const reload = useCallback(async () => {
    const [profiles, hosts, gcpProfiles] = await Promise.all([
      listSsmProfileRows(),
      listSsmHostRows(),
      listGcpProfiles(),
    ]);
    // The user instructions live in the Agent, so they are readable only while the workspace
    // is running. When it is stopped, drop the whole category so the UI can show it is absent
    // rather than silently exporting it as empty.
    const instructions = running ? await getUserNotes() : null;
    const backups = running ? ((await getSettingsBackups()) as Partial<SettingsBackups> | null) : null;
    // An Agent from before these copies answers 404: the section is left out.
    setCopies(Array.isArray(backups?.copies) ? (backups as SettingsBackups) : null);
    setLoaded({
      profiles: Array.isArray(profiles) ? profiles : [],
      hosts: Array.isArray(hosts) ? hosts : [],
      gcpProfiles: Array.isArray(gcpProfiles) ? gcpProfiles : [],
      // What could not be read is not the member's instructions: exported, its default switches
      // would turn things on in the workspace it is imported into.
      instructions: isOk(instructions) && !instructions.unreadable ? instructions : null,
    });
    setInstrUnreadable(!!(instructions as UserNotes | null)?.unreadable);
  }, [running]);
  useEffect(() => {
    void reload();
  }, [reload]);

  const prefsCount = Object.keys(exportablePrefs(getSettings(), settingsDefaults())).length;
  const instrBytes = utf8Bytes(loaded.instructions?.text ?? "");
  const canExport =
    exportPick.prefs || exportPick.ssm || exportPick.gcpProfiles || (exportPick.instructions && !!loaded.instructions);

  const doExport = () => {
    const sections: BundleSections = {};
    if (exportPick.prefs) sections.prefs = exportablePrefs(getSettings(), settingsDefaults());
    if (exportPick.ssm) sections.ssm = toSsmSection(loaded.profiles, loaded.hosts);
    if (exportPick.gcpProfiles) sections.gcpProfiles = toGcpSection(loaded.gcpProfiles);
    if (exportPick.instructions && loaded.instructions) {
      sections.instructions = toInstructionsSection(loaded.instructions);
    }
    const now = new Date();
    const text = JSON.stringify(buildBundle(sections, now.toISOString()), null, 2);
    const url = URL.createObjectURL(new Blob([text], { type: "application/json" }));
    const a = document.createElement("a");
    a.href = url;
    a.download = bundleFileName(now);
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 10_000);
    toast(tr("backup.export_done"), { kind: "success" });
  };

  const readFile = async (file: File) => {
    setResult(null);
    setBundle(null);
    const text = await file.text();
    const parsed = parseBundle(text);
    if ("error" in parsed) {
      toast(tr(("backup.err_" + parsed.error) as `backup.err_${ParseError}`));
      if (fileRef.current) fileRef.current.value = "";
      return;
    }
    const s = parsed.bundle.sections;
    setImportPick({ prefs: !!s.prefs, ssm: !!s.ssm, gcpProfiles: !!s.gcpProfiles, instructions: !!s.instructions });
    setBundle(parsed.bundle);
    if (fileRef.current) fileRef.current.value = ""; // so the same file can be picked again
  };

  const applyImport = async () => {
    if (!bundle) return;
    const s = bundle.sections;
    const wantPrefs = importPick.prefs && !!s.prefs;
    const wantSsm = importPick.ssm && !!s.ssm;
    const wantGcp = importPick.gcpProfiles && !!s.gcpProfiles;
    const wantInstr = importPick.instructions && !!s.instructions;
    if (!wantPrefs && !wantSsm && !wantGcp && !wantInstr) return;
    const held = holdScope();
    const ok = await askConfirm({
      title: tr("backup.confirm_title"),
      body: (
        <>
          <p>{tr("backup.confirm_body")}</p>
          {wantInstr && <p className="warn-text">{tr("backup.confirm_instructions")}</p>}
        </>
      ),
      confirmLabel: tr("backup.import_do"),
    });
    // Every write below goes to the tenant selected when it is sent: after a switch nothing more is
    // written, and this run says nothing to the tab that took its place.
    if (!ok || !held()) return;

    setBusy(true);
    const lines: string[] = [];
    let instructionsLeft = false;
    try {
      // The Agent copies what it holds before an import replaces it; without that copy nothing is
      // imported (ADR 0160 decision 7).
      const prefs = wantPrefs && s.prefs ? preparePrefs(s.prefs) : null;
      const replaces =
        (prefs && changesAgentPrefs(prefs.merged)) ||
        (wantInstr && s.instructions && changesInstructions(loaded.instructions, s.instructions));
      if (replaces) {
        const copied = await copyBeforeImport().catch(() => false);
        if (!held()) return;
        if (!copied) {
          setResult([tr("backup.res_copy_failed")]);
          return;
        }
      }
      if (prefs) {
        const { merged, skipped } = prefs;
        setSettings(merged as Partial<Settings>);
        lines.push(
          tr("backup.res_prefs", { applied: Object.keys(merged).length, skipped }),
        );
      }
      if (wantSsm && s.ssm) {
        lines.push(...(await importSsm(s.ssm, tr, held)));
        if (!held()) return;
      }
      if (wantGcp && s.gcpProfiles) {
        lines.push(...(await importGcp(s.gcpProfiles, tr, held)));
        if (!held()) return;
      }
      if (wantInstr && s.instructions) {
        // A request that dies here must not take the report of the sections already applied along.
        try {
          // The values this tab read are what the member saw: changed since, nothing is written.
          const seen = loaded.instructions ?? (await getUserNotes());
          const res = isOk(seen) ? await editUserNotes(instructionsEdit(seen as UserNotes, s.instructions), held) : seen;
          const failed = (res as { error?: Parameters<typeof errDetail>[0] } | null)?.error;
          instructionsLeft = !res || !!failed;
          if (!instructionsLeft) {
            lines.push(tr("backup.res_instructions", { bytes: utf8Bytes(s.instructions.text) }));
          } else {
            lines.push(tr("backup.res_instructions_failed", { msg: failed ? errDetail(failed) : "" }));
          }
        } catch {
          instructionsLeft = true;
          lines.push(tr("backup.res_instructions_unknown"));
        }
      }
      if (!held()) return;
      setResult(lines);
      if (instructionsLeft) {
        // The file stays, with only the part that is left ticked.
        setImportPick({ prefs: false, ssm: false, gcpProfiles: false, instructions: true });
      } else {
        setBundle(null);
        toast(tr("backup.import_done"), { kind: "success", persist: true });
      }
      await reload().catch(() => {});
    } finally {
      setBusy(false);
    }
  };

  const summary = bundle ? summarizeBundle(bundle) : null;

  return (
    <div className="display-settings backup-tab">
      <p className="field-help">{tr("backup.intro")}</p>
      <p className="field-help">{tr("backup.secrets_note")}</p>

      <section className="ds-group" data-settings-item="backup.export">
        <h4 className="ds-title">{tr("backup.export_title")}</h4>
        <ul className="backup-picks">
          <Pick
            on={exportPick.prefs}
            onChange={(v) => setExportPick((p) => ({ ...p, prefs: v }))}
            label={tr("backup.cat_prefs")}
            note={tCount("backup.n_keys", prefsCount)}
          />
          <Pick
            on={exportPick.ssm}
            onChange={(v) => setExportPick((p) => ({ ...p, ssm: v }))}
            label={tr("backup.cat_ssm")}
            note={tr("backup.n_ssm", { profiles: loaded.profiles.length, hosts: loaded.hosts.length })}
          />
          <Pick
            on={exportPick.gcpProfiles}
            onChange={(v) => setExportPick((p) => ({ ...p, gcpProfiles: v }))}
            label={tr("backup.cat_gcp")}
            note={tr("backup.n_gcp", { profiles: loaded.gcpProfiles.length })}
          />
          <Pick
            on={exportPick.instructions && !!loaded.instructions}
            disabled={!loaded.instructions}
            onChange={(v) => setExportPick((p) => ({ ...p, instructions: v }))}
            label={tr("backup.cat_instructions")}
            note={
              loaded.instructions
                ? tCount("backup.n_bytes", instrBytes)
                : tr(instrUnreadable ? "instr.err_read_failed" : "backup.needs_ws")
            }
          />
        </ul>
        <div className="flow">
          <button type="button" className="primary" disabled={!canExport} onClick={doExport}>
            {tr("backup.export_do")}
          </button>
        </div>
      </section>

      {copies && <Copies list={copies} />}

      <section className="ds-group" data-settings-item="backup.import">
        <h4 className="ds-title">{tr("backup.import_title")}</h4>
        <input
          ref={fileRef}
          type="file"
          className="cinput"
          accept="application/json,.json"
          disabled={busy}
          onChange={(e) => {
            const f = e.target.files?.[0];
            if (f) void readFile(f);
          }}
        />
        <p className="field-help">{tr("backup.import_hint")}</p>
        <p className="field-help">
          {tr("backup.native_hint")}{" "}
          <button type="button" className="ghost" onClick={() => useSettingsUI.getState().openSettings("awsprofiles:import")}>
            {tr("backup.native_open")}
          </button>
        </p>

        {bundle && summary && (
          <div className="backup-preview">
            <p className="muted">{tr("backup.preview_head", {
                when: bundle.exportedAt ? fmtDateTime(bundle.exportedAt, DATETIME_FULL) : "-",
              })}</p>
            <ul className="backup-picks">
              {bundle.sections.prefs && (
                <Pick
                  on={importPick.prefs}
                  onChange={(v) => setImportPick((p) => ({ ...p, prefs: v }))}
                  label={tr("backup.cat_prefs")}
                  note={tCount("backup.n_keys", summary.prefs)}
                />
              )}
              {bundle.sections.ssm && (
                <Pick
                  on={importPick.ssm}
                  onChange={(v) => setImportPick((p) => ({ ...p, ssm: v }))}
                  label={tr("backup.cat_ssm")}
                  note={tr("backup.n_ssm", { profiles: summary.profiles, hosts: summary.hosts })}
                />
              )}
              {bundle.sections.gcpProfiles && (
                <Pick
                  on={importPick.gcpProfiles}
                  onChange={(v) => setImportPick((p) => ({ ...p, gcpProfiles: v }))}
                  label={tr("backup.cat_gcp")}
                  note={tr("backup.n_gcp", { profiles: summary.gcpProfiles })}
                />
              )}
              {bundle.sections.instructions && (
                <Pick
                  on={importPick.instructions && running}
                  disabled={!running}
                  onChange={(v) => setImportPick((p) => ({ ...p, instructions: v }))}
                  label={tr("backup.cat_instructions")}
                  note={running ? tCount("backup.n_bytes", summary.instructionBytes) : tr("backup.needs_ws")}
                />
              )}
            </ul>
            <div className="flow">
              <button type="button" className="primary" disabled={busy} onClick={() => void applyImport()}>
                {tr("backup.import_do")}
              </button>
              <button type="button" className="ghost" onClick={() => setBundle(null)}>
                {tr("common.cancel")}
              </button>
            </div>
          </div>
        )}

        {result && (
          <ul className="backup-result">
            {result.map((line, i) => (
              <li key={i}>{line}</li>
            ))}
          </ul>
        )}
      </section>
    </div>
  );
}

function Pick({
  on,
  disabled,
  onChange,
  label,
  note,
}: {
  on: boolean;
  disabled?: boolean;
  onChange: (v: boolean) => void;
  label: string;
  note: string;
}) {
  return (
    <li>
      <label>
        <input type="checkbox" checked={on} disabled={disabled} onChange={(e) => onChange(e.target.checked)} />
        {label}
        <span className="muted"> {note}</span>
      </label>
    </li>
  );
}

function preparePrefs(section: NonNullable<BundleSections["prefs"]>) {
  const { patch, skipped } = sanitizeImportedPrefs(section, settingsDefaults());
  const merged = mergeImportedPrefs(getSettings(), patch, (k) => isAccumulatedSetting(k as keyof Settings));
  return { merged, skipped: skipped.length };
}

// Whether writing `merged` changes something the workspace holds, in a copy or not: every synced
// preference is the Agent's, the ones of this browser alone are not.
function changesAgentPrefs(merged: Record<string, unknown>): boolean {
  const now = getSettings() as unknown as Record<string, unknown>;
  return Object.entries(merged).some(
    ([k, v]) => !isDeviceLocalSetting(k as keyof Settings) && JSON.stringify(v) !== JSON.stringify(now[k]),
  );
}

// Go's unicode.IsSpace, which is not what trim() strips.
const BLANK = /^[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]*$/;

// What the Agent would store for `text` (userinstr's normalize and stored): any other difference
// from the present body is a write.
function storedText(text: string): string {
  const t = text.replace(/\r\n/g, "\n");
  if (BLANK.test(t)) return "";
  return t.endsWith("\n") ? t : t + "\n";
}

// Whether the file's instructions differ from the ones read here. Unread counts as different.
function changesInstructions(seen: UserNotes | null, file: InstructionsSection): boolean {
  if (!seen) return true;
  const edit = instructionsEdit(seen, file);
  return (
    (!!edit.text && edit.text.was !== storedText(edit.text.now)) ||
    (!!edit.enabled && edit.enabled.was !== edit.enabled.now) ||
    Object.values(edit.targets ?? {}).some((c) => c.was !== c.now)
  );
}

// importSsm — create the profiles first, then the hosts that reference their ids
// (executeSsmPlan keeps that order). Nothing is sent when the current lists cannot be read:
// the add-only rule depends on knowing what exists.
async function importSsm(
  section: NonNullable<BundleSections["ssm"]>,
  tr: Tr,
  held: () => boolean,
): Promise<string[]> {
  if (!held()) return [];
  const cur = await loadSsmLists();
  if (!cur) return [tr("backup.res_ssm_unread")];
  const plan = planSsmImport(section, cur.profiles, cur.hosts);
  const c = countOutcomes(await executeSsmPlan(plan, cur.profiles, { cancelled: () => !held() }));
  const skipped = plan.skippedProfiles.length + plan.skippedHosts.length;
  const lines = [tr("backup.res_ssm", { profiles: c.profiles, hosts: c.hosts, skipped })];
  const notIn = c.failed + c.unknown + c.skipped_source + c.not_run;
  if (notIn > 0) lines.push(tr("backup.res_ssm_failed", { n: notIn }));
  return lines;
}

// importGcp adds the Google Cloud profiles one by one; each POST is answered on its own, so a
// refused entry is counted rather than aborting the rest.
async function importGcp(
  section: NonNullable<BundleSections["gcpProfiles"]>,
  tr: Tr,
  held: () => boolean,
): Promise<string[]> {
  if (!held()) return [];
  const cur = await listGcpProfiles();
  const plan = planGcpImport(section, Array.isArray(cur) ? cur : []);
  let added = 0;
  let failed = 0;
  for (const p of plan.profiles) {
    if (!held()) break;
    const res = await createGcpProfile(p);
    if (res.ok) added++;
    else failed++;
  }
  const lines = [tr("backup.res_gcp", { profiles: added, skipped: plan.skipped.length })];
  if (failed > 0) lines.push(tr("backup.res_gcp_failed", { n: failed }));
  return lines;
}

// The copies the Agent made by itself. Opening one comes with the restore screen.
function Copies({ list }: { list: SettingsBackups }) {
  const tr = useT();
  const why: Record<string, string> = {
    change: tr("backup.copy_change"),
    import: tr("backup.copy_import"),
    restore: tr("backup.copy_restore"),
    proposal: tr("backup.copy_proposal"),
  };
  return (
    <section className="ds-group">
      <h4 className="ds-title">{tr("backup.copies_title")}</h4>
      <p className="field-help">{tr("backup.copies_intro", { dir: list.dir })}</p>
      {list.failed && (
        <div className="form-err">
          {tr("backup.copies_failed", { when: fmtDateTime(list.failed.at, DATETIME_FULL) })}
        </div>
      )}
      {list.copies.length === 0 ? (
        <p className="field-help">{tr("backup.copies_none")}</p>
      ) : (
        <ul className="backup-result backup-copies">
          {list.copies.map((c) => (
            <li key={c.name}>
              {fmtDateTime(c.at, DATETIME_FULL)} — {why[c.reason] ?? c.reason}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
