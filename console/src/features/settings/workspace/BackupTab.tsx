// BackupTab — settings export / import (docs/log/79 / ADR 0060).
//
// Carries one person's settings out as a single JSON file so they can be read back on
// another deployment, another tenant or a new account. Only secret-free layers are carried:
// personal settings (what ui-prefs sync covers), AWS SSM (profiles and hosts), Google Cloud
// profiles and the user instructions. Connection tokens are deliberately excluded: the file is plaintext
// and meant to be shared casually as "just a settings file", and a single secret in it would
// make the whole artefact something that has to be handled carefully.
//
// Importing a file and opening one of the Agent's copies are one screen (RestoreScreen.tsx).
import { useCallback, useEffect, useRef, useState } from "react";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useWorkspaceStore } from "../../../core/store/workspace.ts";
import { getSettings, settingsDefaults, isDeviceLocalSetting, type Settings } from "../../../lib/settings.ts";
import {
  bundleFileName,
  CATEGORY,
  buildBundle,
  exportablePrefs,
  parseBundle,
  parseCopy,
  toGcpSection,
  toInstructionsSection,
  toSsmSection,
  utf8Bytes,
  type BundleSections,
  type ParseError,
  type SectionKey,
  type SettingsBundle,
} from "./settingsBundle.ts";
import { tCount, useT } from "../../../lib/i18n/index.ts";
import { fmtDateTime, DATETIME_FULL } from "../../../lib/intl.ts";
import { useSettingsUI } from "../store.ts";
import { waitPrefsSaved } from "../../../lib/settings/sync.ts";
import { holdScope, useScopeSwitches } from "../../../core/store/tenant.ts";
import { isOk } from "../api.ts";
import {
  getSettingsBackups,
  getSettingsCopy,
  getStoredPrefs,
  getUserNotes,
  listGcpProfiles,
  listSsmHostRows,
  listSsmProfileRows,
  type BackupRow,
  type GcpProfileRow,
  type SettingsBackups,
  type UserNotes,
} from "./backupApi.ts";
import { RestoreScreen } from "./RestoreScreen.tsx";
import { readNotifications, readWorkspaceSettings } from "./elsewhere.ts";
import { scanned, splitLearned } from "./download.ts";

type Picked = Record<SectionKey, boolean>;
/** A list is null when it could not be read, which is not the same as empty. */
interface Loaded {
  profiles: BackupRow[] | null;
  hosts: BackupRow[] | null;
  gcpProfiles: GcpProfileRow[] | null;
  instructions: UserNotes | null;
}

export function BackupTab() {
  // What was read and the file picked belong to one tenant and member: a switch starts over.
  const switches = useScopeSwitches((s) => s.n);
  return <Backup key={switches} />;
}

function Backup() {
  const tr = useT();
  const toast = useToast();
  const running = useWorkspaceStore((s) => s.state) === "running";
  const fileRef = useRef<HTMLInputElement>(null);

  const [loaded, setLoaded] = useState<Loaded | null>(null);
  const [busy, setBusy] = useState(false);
  const [instrUnreadable, setInstrUnreadable] = useState(false);
  const [copies, setCopies] = useState<SettingsBackups | null>(null);
  // Learned data is text the member once sent: not ticked.
  const [exportPick, setExportPick] = useState<Picked>({
    prefs: true, learned: false, ssm: true, gcpProfiles: true, instructions: true, workspace: true, notifications: true,
  });
  const [opened, setOpened] = useState<{ bundle: SettingsBundle; source: string; n: number } | null>(null);
  const [notes, setNotes] = useState<string[]>([]);
  const opens = useRef(0);
  // While the opened one is being written, no other is opened in its place.
  const [applying, setApplying] = useState(false);
  const reload = useCallback(async () => {
    const [profiles, hosts, gcpProfiles] = await Promise.all([
      listSsmProfileRows().catch(() => null),
      listSsmHostRows().catch(() => null),
      listGcpProfiles().catch(() => null),
    ]);
    // The user instructions live in the Agent, so they are readable only while the workspace
    // is running. When it is stopped, drop the whole category so the UI can show it is absent
    // rather than silently exporting it as empty.
    const instructions = running ? await getUserNotes() : null;
    const backups = running ? ((await getSettingsBackups()) as Partial<SettingsBackups> | null) : null;
    // An Agent from before these copies answers 404: the section is left out.
    setCopies(Array.isArray(backups?.copies) ? (backups as SettingsBackups) : null);
    setLoaded({
      profiles: Array.isArray(profiles) ? profiles : null,
      hosts: Array.isArray(hosts) ? hosts : null,
      gcpProfiles: Array.isArray(gcpProfiles) ? gcpProfiles : null,
      // What could not be read is not the member's instructions: exported, its default switches
      // would turn things on in the workspace it is imported into.
      instructions: isOk(instructions) && !instructions.unreadable ? instructions : null,
    });
    setInstrUnreadable(!!(instructions as UserNotes | null)?.unreadable);
  }, [running]);
  useEffect(() => {
    void reload();
  }, [reload]);

  const prefsCount = Object.keys(splitLearned(exportablePrefs(getSettings(), settingsDefaults())).prefs).length;
  const instrBytes = utf8Bytes(loaded?.instructions?.text ?? "");
  const canExport = !!loaded && !busy && Object.values(exportPick).some(Boolean);

  const doExport = async () => {
    if (!loaded) return;
    // A switch of tenant or member remounts the tab but does not stop this: nothing read after it
    // may join what was read before, and nothing may go to the other one's Agent.
    const held = holdScope();
    setBusy(true);
    setNotes([]);
    try {
      const sections: BundleSections = {};
      const unread: SectionKey[] = [];
      if (exportPick.prefs || exportPick.learned) {
        // What the workspace saved, and this browser's own choices over it.
        let stored: Record<string, unknown> | null = null;
        if (running && (await waitPrefsSaved()) && held()) {
          stored = (await getStoredPrefs().catch(() => null)) as Record<string, unknown> | null;
        }
        if (!held()) return;
        if (stored && !("error" in stored)) {
          const defaults = settingsDefaults();
          const local = Object.fromEntries(
            Object.entries(getSettings()).filter(([k]) => isDeviceLocalSetting(k as keyof Settings)),
          );
          const split = splitLearned(exportablePrefs({ ...defaults, ...stored, ...local }, defaults));
          if (exportPick.prefs) sections.prefs = split.prefs;
          if (exportPick.learned) sections.learned = split.learned;
        } else {
          if (exportPick.prefs) unread.push("prefs");
          if (exportPick.learned) unread.push("learned");
        }
      }
      if (exportPick.ssm) {
        if (loaded.profiles && loaded.hosts) sections.ssm = toSsmSection(loaded.profiles, loaded.hosts);
        else unread.push("ssm");
      }
      if (exportPick.gcpProfiles) {
        if (loaded.gcpProfiles) sections.gcpProfiles = toGcpSection(loaded.gcpProfiles);
        else unread.push("gcpProfiles");
      }
      if (exportPick.instructions) {
        if (loaded.instructions) sections.instructions = toInstructionsSection(loaded.instructions);
        else unread.push("instructions");
      }
      if (exportPick.workspace) {
        const ws = running ? await readWorkspaceSettings() : null;
        if (!held()) return;
        if (ws) sections.workspace = ws;
        else unread.push("workspace");
      }
      if (exportPick.notifications) {
        const noti = await readNotifications();
        if (!held()) return;
        if (noti) sections.notifications = noti;
        else unread.push("notifications");
      }
      const checked = await scanned(sections);
      if (!held()) return;
      unread.push(...checked.unread);
      const now = new Date();
      const bundle = buildBundle(checked.sections, now.toISOString(), { unread, redacted: checked.redacted });
      const url = URL.createObjectURL(new Blob([JSON.stringify(bundle, null, 2)], { type: "application/json" }));
      const a = document.createElement("a");
      a.href = url;
      a.download = bundleFileName(now);
      a.click();
      setTimeout(() => URL.revokeObjectURL(url), 10_000);
      const lines: string[] = [];
      if (unread.length) lines.push(tr("backup.export_unread", { parts: unread.map((k) => tr(CATEGORY[k])).join(", ") }));
      if (checked.redacted.length) lines.push(tr("backup.export_redacted", { fields: checked.redacted.join(", ") }));
      setNotes(lines);
      toast(tr("backup.export_done"), { kind: "success" });
    } finally {
      setBusy(false);
    }
  };

  const open = (parsed: ReturnType<typeof parseBundle>, source: string) => {
    if ("error" in parsed) {
      toast(tr(("backup.err_" + parsed.error) as `backup.err_${ParseError}`));
      return;
    }
    // A new one starts with its own ticks.
    setOpened({ bundle: parsed.bundle, source, n: ++opens.current });
  };

  // A file or a copy is read at leisure: its answer opens only if nothing was asked for since.
  // Asking closes the screen at once, so there is none to press while the newest one is on its way:
  // a late answer can never replace what is being confirmed.
  const asked = useRef(0);
  const ask = () => {
    const mine = ++asked.current;
    setOpened(null);
    return () => asked.current === mine;
  };

  const readFile = async (file: File) => {
    const latest = ask();
    const text = await file.text();
    if (fileRef.current) fileRef.current.value = ""; // so the same file can be picked again
    if (latest()) open(parseBundle(text), file.name);
  };

  const openCopy = async (name: string) => {
    const latest = ask();
    const res = (await getSettingsCopy(name)) as { text?: unknown } | null;
    if (!latest()) return;
    if (typeof res?.text !== "string") {
      toast(tr("backup.copy_unread"), { kind: "error" });
      return;
    }
    open(parseCopy(res.text), tr("backup.source_copy"));
  };

  const pick = (key: SectionKey, note: string) => (
    <Pick
      key={key}
      on={exportPick[key]}
      onChange={(v) => setExportPick((p) => ({ ...p, [key]: v }))}
      label={tr(CATEGORY[key])}
      note={note}
    />
  );

  return (
    <div className="display-settings backup-tab">
      <p className="field-help">{tr("backup.intro")}</p>
      <p className="field-help">{tr("backup.secrets_note")}</p>

      <section className="ds-group" data-settings-item="backup.export">
        <h4 className="ds-title">{tr("backup.export_title")}</h4>
        <ul className="backup-picks">
          {pick("prefs", tCount("backup.n_keys", prefsCount))}
          {pick("learned", "")}
          {pick("ssm", tr("backup.n_ssm", { profiles: (loaded?.profiles?.length ?? 0), hosts: (loaded?.hosts?.length ?? 0) }))}
          {pick("gcpProfiles", tr("backup.n_gcp", { profiles: (loaded?.gcpProfiles?.length ?? 0) }))}
          {pick(
            "instructions",
            loaded?.instructions
              ? tCount("backup.n_bytes", instrBytes)
              : tr(instrUnreadable ? "instr.err_read_failed" : "backup.needs_ws"),
          )}
          {pick("workspace", running ? "" : tr("backup.needs_ws"))}
          {pick("notifications", "")}
        </ul>
        <p className="field-help">{tr("backup.read_before_giving")}</p>
        <div className="flow">
          <button type="button" className="primary" disabled={!canExport} onClick={() => void doExport()}>
            {tr("backup.export_do")}
          </button>
        </div>
        {notes.map((line, i) => (
          <p key={i} className="warn-text">{line}</p>
        ))}
      </section>

      {copies && <Copies list={copies} onOpen={openCopy} disabled={applying} />}

      <section className="ds-group" data-settings-item="backup.import">
        <h4 className="ds-title">{tr("backup.import_title")}</h4>
        <input
          ref={fileRef}
          type="file"
          disabled={applying}
          className="cinput"
          accept="application/json,.json"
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
        {opened && (
          <RestoreScreen
            key={opened.n}
            bundle={opened.bundle}
            source={opened.source}
            onClose={() => setOpened(null)}
            onBusy={setApplying}
            onWritten={() => void reload().catch(() => {})}
          />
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

// The copies the Agent made by itself.
function Copies({ list, onOpen, disabled }: { list: SettingsBackups; onOpen: (name: string) => Promise<void>; disabled: boolean }) {
  const tr = useT();
  const why: Record<string, string> = {
    change: tr("backup.copy_change"),
    import: tr("backup.copy_import"),
    restore: tr("backup.copy_restore"),
    proposal: tr("backup.copy_proposal"),
  };
  return (
    <section className="ds-group" data-settings-item="backup.copies">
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
              {fmtDateTime(c.at, DATETIME_FULL)} — {why[c.reason] ?? c.reason}{" "}
              <button type="button" className="ghost" disabled={disabled} onClick={() => void onOpen(c.name)}>
                {tr("backup.copy_open")}
              </button>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
