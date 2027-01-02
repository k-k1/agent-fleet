// One screen for restoring a copy and importing a file (ADR 0160 decision 9): it shows each
// difference and changes only what is ticked. Preferences and instructions are written by the
// Agent's restore route, which checks everything again; cloud profiles are added; the rest is shown
// with a link. The file, its date and its name are untrusted.
import { useCallback, useEffect, useState } from "react";
import { errDetail } from "../../../core/api/client.ts";
import { holdScope } from "../../../core/store/tenant.ts";
import { useWorkspaceStore } from "../../../core/store/workspace.ts";
import { getSettings, setSettings, settingsDefaults, type Settings } from "../../../lib/settings.ts";
import { refreshUIPrefs, waitPrefsSaved } from "../../../lib/settings/sync.ts";
import { useT, tCount } from "../../../lib/i18n/index.ts";
import { fmtDateTime, DATETIME_FULL } from "../../../lib/intl.ts";
import { useConfirm } from "../../../ui/ConfirmProvider.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { restoreRules } from "../items/agentBackup.ts";
import { SETTINGS_ITEMS } from "../items/index.ts";
import type { SettingsItem } from "../items/types.ts";
import { isOk } from "../api.ts";
import { useSettingsUI } from "../store.ts";
import { createGcpProfile, getStoredPrefs, getUserNotes, listGcpProfiles, postRestore, type UserNotes } from "./backupApi.ts";
import { readNotifications, readWorkspaceSettings } from "./elsewhere.ts";
import {
  learnedPatch,
  planInstructions,
  planPrefs,
  restoreRequest,
  same,
  storedText,
  type InstructionRow,
  type Row,
} from "./restorePlan.ts";
import { CATEGORY, planGcpImport, planSsmImport, type BundleSections, type SettingsBundle } from "./settingsBundle.ts";
import { countOutcomes, executeSsmPlan, loadSsmLists } from "./ssmImportExec.ts";

type Tr = ReturnType<typeof useT>;

interface Present {
  /** The preferences as the Agent stores them; null when they could not be read. */
  prefs: Record<string, unknown> | null;
  notes: UserNotes | null;
  workspace: Record<string, unknown> | null;
  notifications: { off: string[]; offOrigins: string[]; offGroups?: string[]; onOrigins?: string[] } | null;
}

const ITEMS = new Map(SETTINGS_ITEMS.map((i) => [i.id, i]));

function itemName(tr: Tr, item: SettingsItem): string {
  const text = (t: SettingsItem["label"]) => (typeof t === "string" ? tr(t) : t.name);
  return item.under ? `${text(item.under)} / ${text(item.label)}` : text(item.label);
}

function show(tr: Tr, v: unknown): string {
  if (typeof v === "boolean") return tr(v ? "backup.on" : "backup.off");
  if (v === undefined || v === "") return tr("common.default");
  return typeof v === "string" ? v : JSON.stringify(v);
}

async function readPresent(running: boolean): Promise<Present> {
  if (!running) return { prefs: null, notes: null, workspace: null, notifications: await readNotifications() };
  const [prefs, notes, workspace, notifications] = await Promise.all([
    getStoredPrefs().catch(() => null) as Promise<Record<string, unknown> | null>,
    getUserNotes().catch(() => null),
    readWorkspaceSettings(),
    readNotifications(),
  ]);
  return {
    prefs: prefs && !("error" in prefs) ? prefs : null,
    notes: isOk(notes) && !(notes as UserNotes).unreadable ? (notes as UserNotes) : null,
    workspace,
    notifications,
  };
}

export function RestoreScreen({
  bundle,
  source,
  onClose,
  onWritten,
  onBusy,
}: {
  bundle: SettingsBundle;
  /** Where it came from, as the member would name it. */
  source: string;
  onClose: () => void;
  onWritten: () => void;
  /** From the confirmation to the end, during which nothing may change what is being written. */
  onBusy: (busy: boolean) => void;
}) {
  const tr = useT();
  const toast = useToast();
  const askConfirm = useConfirm();
  const running = useWorkspaceStore((s) => s.state) === "running";
  const s = bundle.sections;
  const [present, setPresent] = useState<Present | null>(null);
  // What the member ticked or unticked; a row not in it has its class's default.
  const [picks, setPicks] = useState<Record<string, boolean>>({});
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<string[]>([]);

  const reload = useCallback(async () => setPresent(await readPresent(running)), [running]);
  useEffect(() => {
    void reload();
  }, [reload]);

  if (!present) return <p className="muted">{tr("common.loading")}</p>;

  const prefs = s.prefs && present.prefs
    ? planPrefs(s.prefs, present.prefs, settingsDefaults() as unknown as Record<string, unknown>, restoreRules())
    : { rows: [], not: [], invalid: [] };
  const instructions = s.instructions && present.notes ? planInstructions(s.instructions, present.notes) : { rows: [], not: [] };
  const learned = learnedPatch({ ...s.prefs, ...s.learned }, getSettings() as unknown as Record<string, unknown>);
  // Careful and member-only rows start unticked: cost, what happens later, what cannot be taken back.
  const ticked = (key: string, byDefault: boolean) => picks[key] ?? byDefault;
  const rowTicked = (r: Row) =>
    r.boxes ? r.boxes.every((id) => ticked(`${r.key}:${id}`, false)) : ticked(r.key, r.class === "ordinary");
  const chosenRows = prefs.rows.filter(rowTicked);
  const chosenInstr = instructions.rows.filter((r) => ticked(r.key, false));
  const withLearned = running && learned.added > 0 && ticked("learned", false);
  const withSsm = !!s.ssm && ticked("ssm", true);
  const withGcp = !!s.gcpProfiles && ticked("gcpProfiles", true);
  const nothing = chosenRows.length + chosenInstr.length === 0 && !withLearned && !withSsm && !withGcp;
  const set = (key: string) => (v: boolean) => setPicks((p) => ({ ...p, [key]: v }));

  const apply = async () => {
    const held = holdScope();
    const lock = (v: boolean) => {
      setBusy(v);
      onBusy(v);
    };
    // Locked before the confirmation: what is written is what was ticked when it was asked for.
    lock(true);
    const ok = await askConfirm({
      title: tr("backup.confirm_title"),
      body: <p>{tr("backup.confirm_body")}</p>,
      confirmLabel: tr("backup.apply"),
    });
    if (!ok || !held()) return lock(false);
    setResult([]);
    const lines: string[] = [];
    try {
      if (chosenRows.length + chosenInstr.length > 0) {
        // A save still on its way would turn the values the screen saw into a conflict.
        const saved = await waitPrefsSaved();
        if (!held()) return;
        if (!saved) {
          setResult([tr("backup.res_unsaved")]);
          return;
        }
        const answer = await postRestore(restoreRequest(chosenRows, chosenInstr)).catch(() => null);
        if (!held()) return;
        const line = restoreLine(tr, answer, chosenRows.length + chosenInstr.length);
        await refreshUIPrefs();
        if (!held()) return;
        onWritten();
        if (line.failed) {
          // Nothing else goes on a refusal: the differences are read and drawn anew.
          setResult([line.text]);
          // What was ticked was ticked against values that may have changed: ask again.
          setPicks((p) => Object.fromEntries(Object.entries(p).filter(([, on]) => !on)));
          await reload();
          return;
        }
        lines.push(line.text);
      }
      if (withLearned) {
        // Worked out again: the restore above has read the preferences anew.
        const add = learnedPatch({ ...s.prefs, ...s.learned }, getSettings() as unknown as Record<string, unknown>);
        setSettings(add.patch as Partial<Settings>);
        const saved = await waitPrefsSaved();
        if (!held()) return;
        lines.push(saved ? tr("backup.res_learned", { added: add.added, skipped: add.skipped }) : tr("backup.res_learned_unsaved"));
      }
      if (withSsm && s.ssm) lines.push(...(await importSsm(s.ssm, tr, held)));
      if (!held()) return;
      if (withGcp && s.gcpProfiles) lines.push(...(await importGcp(s.gcpProfiles, tr, held)));
      if (!held()) return;
      setResult(lines);
      setPicks({ ssm: false, gcpProfiles: false });
      toast(tr("backup.import_done"), { kind: "success" });
      onWritten();
      await reload();
    } finally {
      lock(false);
    }
  };

  const name = (id: string, fallback: string) => {
    const item = ITEMS.get(id);
    return item ? itemName(tr, item) : fallback;
  };
  const prefRow = (r: Row) => {
    if (r.boxes) {
      return r.boxes.map((id) => (
        <Tick key={id} on={ticked(`${r.key}:${id}`, false)} onChange={set(`${r.key}:${id}`)} label={name(id, r.key)}>
          <span className="muted"> {show(tr, r.present)} → {show(tr, r.change.now)}</span>
        </Tick>
      ));
    }
    return (
      <Tick key={r.key} on={rowTicked(r)} onChange={set(r.key)} label={name(r.ids[0], r.key)}>
        <span className="muted"> {show(tr, r.present)} → {show(tr, r.change.now)}</span>
        {r.along && !same(r.along.was ?? "", r.along.now) && (
          <span className="muted"> ({tr("agents.default_effort")}: {show(tr, r.along.was)} → {show(tr, r.along.now)})</span>
        )}
        {r.class === "careful" && <span className="warn-text"> {tr("backup.careful")}</span>}
      </Tick>
    );
  };

  const instrRow = (r: InstructionRow) => (
    <Tick
      key={r.key}
      on={ticked(r.key, false)}
      onChange={set(r.key)}
      label={r.field === "text" ? tr("backup.instr_text") : r.field === "enabled" ? tr("backup.instr_enabled") : tr("backup.instr_target", { kind: r.kind! })}
    >
      {r.field === "text" ? (
        <>
          <p className="field-help">{tr("backup.instr_now")}</p>
          <pre className="backup-text">{(r.was as string) || tr("backup.instr_empty")}</pre>
          <p className="field-help">{tr("backup.instr_file")}</p>
          <pre className="backup-text">{storedText(r.now as string) || tr("backup.instr_empty")}</pre>
        </>
      ) : (
        <span className="muted"> {show(tr, r.was)} → {show(tr, r.now)}</span>
      )}
    </Tick>
  );

  const common = prefs.rows.filter((r) => r.class !== "member");
  const member = prefs.rows.filter((r) => r.class === "member");
  const beside = besideRows(tr, s, present);
  const not = [...prefs.not, ...instructions.not];
  const needsRunning = !running && !!(s.prefs || s.instructions);
  const unreadable = running && ((!!s.prefs && !present.prefs) || (!!s.instructions && !present.notes));

  return (
    <fieldset className="backup-preview restore-screen" disabled={busy}>
      <p className="muted">
        {tr("backup.preview_head", {
          source,
          when: Number.isNaN(Date.parse(bundle.exportedAt)) ? "-" : fmtDateTime(bundle.exportedAt, DATETIME_FULL),
        })}
      </p>
      {needsRunning && <p className="warn-text">{tr("backup.needs_ws_restore")}</p>}
      {unreadable && <p className="form-err">{tr("backup.present_unread")}</p>}
      {!!bundle.unread?.length && (
        <p className="warn-text">{tr("backup.file_unread", { parts: bundle.unread.map((k) => tr(CATEGORY[k])).join(", ") })}</p>
      )}
      {!!bundle.redacted?.length && <p className="warn-text">{tr("backup.file_left_out", { fields: bundle.redacted.join(", ") })}</p>}
      {!!bundle.bad?.length && <p className="warn-text">{tr("backup.file_bad", { fields: bundle.bad.join(", ") })}</p>}
      {prefs.invalid.length > 0 && <p className="warn-text">{tr("backup.invalid_values", { fields: prefs.invalid.join(", ") })}</p>}
      {common.length > 0 && (
        <>
          <h5>{tr("backup.cat_prefs")}</h5>
          <ul className="backup-picks">{common.map(prefRow)}</ul>
        </>
      )}
      {(member.length > 0 || instructions.rows.length > 0) && (
        <>
          <h5>{tr("backup.member_title")}</h5>
          <p className="field-help">{tr("backup.member_note")}</p>
          <ul className="backup-picks">
            {member.map(prefRow)}
            {instructions.rows.map(instrRow)}
          </ul>
          {instructions.rows.length > 0 && present.notes && (
            <p className="field-help">
              {tr("backup.instr_where", { kinds: destinations(present.notes, []) })}{" "}
              {tr("backup.instr_where_after", { kinds: destinations(present.notes, chosenInstr) })}
            </p>
          )}
        </>
      )}
      <ul className="backup-picks">
        {running && learned.added + learned.skipped > 0 && (
          <Tick on={ticked("learned", false)} onChange={set("learned")} label={tr("backup.cat_learned")}>
            <span className="muted"> {tr("backup.n_learned", { added: learned.added, skipped: learned.skipped })}</span>
          </Tick>
        )}
        {s.ssm && (
          <Tick on={withSsm} onChange={set("ssm")} label={tr("backup.cat_ssm")}>
            <span className="muted"> {tr("backup.n_ssm", { profiles: s.ssm.profiles.length, hosts: s.ssm.hosts.length })}</span>
          </Tick>
        )}
        {s.gcpProfiles && (
          <Tick on={withGcp} onChange={set("gcpProfiles")} label={tr("backup.cat_gcp")}>
            <span className="muted"> {tr("backup.n_gcp", { profiles: s.gcpProfiles.length })}</span>
          </Tick>
        )}
      </ul>
      {beside.length > 0 && (
        <>
          <h5>{tr("backup.beside_title")}</h5>
          <p className="field-help">{tr("backup.beside_note")}</p>
          <ul className="backup-result">
            {beside.map((b) => (
              <li key={b.id}>
                {itemName(tr, b.item)}: {show(tr, b.present)} / {tr("backup.in_file")} {show(tr, b.file)}{" "}
                <button type="button" className="ghost" onClick={() => useSettingsUI.getState().openSettings(b.item.section, { item: b.item.id })}>
                  {tr("backup.open_item")}
                </button>
              </li>
            ))}
          </ul>
        </>
      )}
      {not.length > 0 && (
        <>
          <h5>{tr("backup.not_title")}</h5>
          <p className="field-help">{tCount("backup.n_not", not.length)} {not.join(", ")}</p>
        </>
      )}
      {!needsRunning && !unreadable && prefs.rows.length + instructions.rows.length === 0 && (s.prefs || s.instructions) && (
        <p className="field-help">{tr("backup.no_difference")}</p>
      )}
      <div className="flow">
        <button type="button" className="primary" disabled={busy || nothing} onClick={() => void apply()}>
          {tr("backup.apply")}
        </button>
        <button type="button" className="ghost" disabled={busy} onClick={onClose}>
          {tr("common.close")}
        </button>
      </div>
      {result.length > 0 && (
        <ul className="backup-result">
          {result.map((line, i) => (
            <li key={i}>{line}</li>
          ))}
        </ul>
      )}
    </fieldset>
  );
}

function Tick({
  on,
  onChange,
  label,
  children,
}: {
  on: boolean;
  onChange: (v: boolean) => void;
  label: string;
  children?: React.ReactNode;
}) {
  return (
    <li>
      <label>
        <input type="checkbox" checked={on} onChange={(e) => onChange(e.target.checked)} />
        {label}
      </label>
      {children}
    </li>
  );
}

// Where the instructions are delivered once the ticked rows are written.
function destinations(notes: UserNotes, chosen: readonly InstructionRow[]): string {
  const on = new Map(notes.targets.map((t) => [t.kind, t.on]));
  let enabled = notes.enabled;
  for (const r of chosen) {
    if (r.field === "enabled") enabled = r.now as boolean;
    else if (r.field === "targets") on.set(r.kind!, r.now as boolean);
  }
  return (enabled && [...on].filter(([, v]) => v).map(([k]) => k).join(", ")) || "-";
}

type Answer = { status: number; res: unknown } | null;

function restoreLine(tr: Tr, answer: Answer, n: number): { text: string; failed: boolean } {
  const body = answer?.res as { error?: { code?: string; message?: string }; restored?: string[]; not_restored?: string[] } | null;
  if (!answer) return { text: tr("backup.res_unknown"), failed: true };
  if (answer.status >= 200 && answer.status < 300 && Array.isArray(body?.restored)) {
    return { text: tCount("backup.res_restored", n), failed: false };
  }
  const code = body?.error?.code;
  const text =
    answer.status === 404 || answer.status === 405
      ? tr("backup.res_old_agent")
      : code === "prefs_conflict" || code === "instructions_conflict"
        ? tr("backup.res_changed")
        : code === "restore_incomplete"
          ? tr("backup.res_incomplete")
          : code === "backup_failed"
            ? tr("backup.res_copy_failed")
            : tr("backup.res_refused", { msg: body?.error ? errDetail(body.error as Parameters<typeof errDetail>[0]) : String(answer.status) });
  return { text, failed: true };
}

// Workspace settings and notification choices that differ, shown only.
function besideRows(tr: Tr, s: BundleSections, present: Present) {
  const rows: { id: string; item: SettingsItem; present: unknown; file: unknown }[] = [];
  const add = (id: string, now: unknown, file: unknown) => {
    const item = ITEMS.get(id);
    if (item && !same(now, file)) rows.push({ id, item, present: now, file });
  };
  if (s.workspace && present.workspace) {
    for (const [id, v] of Object.entries(s.workspace)) add(id, present.workspace[id], v);
  }
  if (s.notifications && present.notifications) {
    for (const [list, prefix] of [["off", "notifications.push.kind."], ["offOrigins", "notifications.push.origin."]] as const) {
      const now = present.notifications[list];
      const file = s.notifications[list];
      for (const name of new Set([...now, ...file])) add(prefix + name, !now.includes(name), !file.includes(name));
    }
    // A file from before the groups chose nothing about them, so they are compared only when both
    // sides name them. The values are the ones that hold, followed or chosen; the marker that tells
    // the two apart has no row (no item carries its name). offGroups names what is off, onOrigins on.
    for (const [list, on] of [["offGroups", false], ["onOrigins", true]] as const) {
      const now = present.notifications[list];
      const file = s.notifications[list];
      if (!now || !file) continue;
      for (const name of new Set([...now, ...file])) add("notifications.push.origin." + name, now.includes(name) === on, file.includes(name) === on);
    }
  }
  return rows;
}

// importSsm — create the profiles first, then the hosts that reference their ids
// (executeSsmPlan keeps that order). Nothing is sent when the current lists cannot be read:
// the add-only rule depends on knowing what exists.
async function importSsm(section: NonNullable<BundleSections["ssm"]>, tr: Tr, held: () => boolean): Promise<string[]> {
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
  const cur = await listGcpProfiles().catch(() => null);
  // As with AWS: adding only needs to know what exists.
  if (!Array.isArray(cur)) return [tr("backup.res_gcp_unread")];
  const plan = planGcpImport(section, cur);
  let added = 0;
  let failed = 0;
  let unknown = 0;
  for (const p of plan.profiles) {
    if (!held()) break;
    const res = await createGcpProfile(p).catch(() => null);
    if (!res) unknown++;
    else if (res.ok) added++;
    else failed++;
  }
  const lines = [tr("backup.res_gcp", { profiles: added, skipped: plan.skipped.length })];
  if (failed > 0) lines.push(tr("backup.res_gcp_failed", { n: failed }));
  if (unknown > 0) lines.push(tr("backup.res_gcp_unknown", { n: unknown }));
  return lines;
}
