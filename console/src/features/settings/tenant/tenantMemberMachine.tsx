// "Size and limits" on a slot pool, where a workspace gets a whole instance (#7137).
//
// The administrator picks the instance itself. The home disk and the session limits are separate
// rows with their own editor and Save, because they take effect at other moments and have nothing
// to do with the machine. Each editor keeps its own draft, so saving one leaves the others alone.
import { useCallback, useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { Icon } from "../../../ui/Icon.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { fmtDateTime } from "../../../lib/intl.ts";
import { isOk } from "../api.ts";
import type { Member, WsSizing, WsSlot, WsSlotClass } from "../parts/adminShared.ts";
import { fmtGbHint } from "../parts/adminShared.ts";
import { boostWith, boxOf, machineChoices, pickKey, storedPick, type MachineBox, type MachinePick } from "./machineChoice.ts";
import { MachineRows, type MachineRow } from "./MachineRows.tsx";
import { DiskField, SessionLimitFields, type MemberLimits } from "./memberSizeFields.tsx";
import { getTenantMachine } from "./tenantApi.ts";
import { MemberSizeChips } from "./tenantMembers.tsx";
import { useReportDirty, useReportEdited } from "../parts/dirtyScope.tsx";

/** Writes the given fields over the stored ones; true once the server confirmed it. */
type Save = (patch: Partial<MemberLimits>) => Promise<boolean>;

type Boost = Member["next_start"];

/** boost is the member's next start as read when the page opened (see boostWith). */
export function MemberSlotLimits({ slug, cur, boost, sizing, save }: { slug: string; cur: Member; boost: Boost; sizing: WsSizing; save: Save }) {
  const tr = useT();
  const [busy, setBusy] = useState(false);
  // A ref besides the state: each save sends the whole row, so a second editor submitted before
  // the re-render would write the first one's old value back.
  const saving = useRef(false);
  const run: Save = async (patch) => {
    if (saving.current) return false;
    saving.current = true;
    setBusy(true);
    try {
      return await save(patch);
    } finally {
      saving.current = false;
      setBusy(false);
    }
  };
  const box = boxOf(sizing, cur, storedPick(cur));
  const dflt = sizing.disk_default_gb ?? 0;
  return (
    <div className="mlim">
      <LimitRow
        id="machine"
        title={tr("admin.ws_machine")}
        value={
          <>
            {box?.cls && <span className="mr-size">{box.cls.label}</span>}
            <MemberSizeChips m={{ ...cur, disk_gb: 0, max_sessions: 0, memo_run_limit: 0 }} sizing={sizing} />
          </>
        }
        editor={(close) => <MachineEditor slug={slug} cur={cur} boost={boost} sizing={sizing} busy={busy} save={run} close={close} />}
      />
      <LimitRow
        id="disk"
        title={sizing.disk_meaning === "home" ? tr("admin.ws_disk_home") : tr("admin.ws_disk")}
        value={cur.disk_gb ? `${cur.disk_gb} GiB` : dflt ? tr("admin.ws_default_n", { n: String(dflt) }) : tr("admin.ws_default")}
        editor={(close) => <DiskEditor cur={cur} sizing={sizing} busy={busy} save={run} close={close} />}
      />
      <LimitRow
        id="sessions"
        title={tr("admin.session_limit_group")}
        value={
          [
            cur.max_sessions ? `${tr("admin.max_sessions_label")}: ${cur.max_sessions}` : "",
            cur.memo_run_limit ? `${tr("admin.memo_run_limit")}: ${cur.memo_run_limit}` : "",
          ]
            .filter(Boolean)
            .join(" · ") || tr("admin.ws_sessions_default")
        }
        editor={(close) => <SessionsEditor cur={cur} busy={busy} save={run} close={close} />}
      />
    </div>
  );
}

function LimitRow({ id, title, value, editor }: { id: string; title: string; value: ReactNode; editor: (close: () => void) => ReactNode }) {
  const tr = useT();
  const [open, setOpen] = useState(false);
  const row = useRef<HTMLDivElement>(null);
  const body = useRef<HTMLDivElement>(null);
  const was = useRef(false);
  // The button and the editor replace each other, so keyboard focus has to be carried over. Not
  // when it is elsewhere: a save can finish while the administrator types in another row.
  useEffect(() => {
    if (open === was.current) return;
    was.current = open;
    const at = document.activeElement;
    if (at && at !== document.body && !row.current?.contains(at)) return;
    (open ? body.current : row.current?.querySelector<HTMLElement>(".ws-size-edit"))?.focus();
  }, [open]);
  return (
    <div className="mlim-row" data-limit={id} ref={row}>
      <div className="mlim-head">
        <div className="mlim-what">
          <div className="mlim-title">{title}</div>
          <div className="mlim-value">{value}</div>
        </div>
        {/* Hidden while the editor is open: pressing it again would drop what was typed. */}
        {!open && (
          <button className="ws-size-edit" aria-label={tr("admin.ws_change_of", { what: title })} onClick={() => setOpen(true)}>
            <Icon name="settings" /> {tr("admin.ws_size_change")}
          </button>
        )}
      </div>
      {open && (
        <div className="mlim-body" ref={body} tabIndex={-1} role="group" aria-label={title}>
          {editor(() => setOpen(false))}
        </div>
      )}
    </div>
  );
}

function Actions({ busy, same, close }: { busy: boolean; same: boolean; close: () => void }) {
  const tr = useT();
  return (
    <div className="le-actions">
      <button type="submit" className="primary" disabled={busy || same}>{tr("common.save")}</button>
      <button type="button" className="ghost" onClick={close}>{tr("common.cancel")}</button>
    </div>
  );
}

interface MachineEditorProps {
  slug: string;
  cur: Member;
  boost: Boost;
  sizing: WsSizing;
  busy: boolean;
  save: Save;
  close: () => void;
}

// Waits for the classes this tenant may use. The sizing profile lists every declared one, and the
// Control Plane accepts a class the tenant is not allowed and then starts another, so nothing is
// offered until the set is known.
function MachineEditor(props: MachineEditorProps) {
  const { slug, sizing, close } = props;
  const tr = useT();
  const named = !!sizing.slot_classes?.length;
  const [offered, setOffered] = useState<WsSlotClass[] | null>(null);
  const [failed, setFailed] = useState(false);
  const latest = useRef(0);
  const load = useCallback(async () => {
    const n = ++latest.current;
    setFailed(false);
    const d = await getTenantMachine(slug).catch(() => null);
    if (n !== latest.current) return;
    if (d && isOk(d) && d.classes) setOffered(d.classes);
    else setFailed(true);
  }, [slug]);
  useEffect(() => {
    if (named) void load();
    return () => {
      latest.current++;
    };
  }, [named, load]);
  if (!named || offered) return <MachineForm {...props} offered={named ? offered : null} />;
  return (
    <div className="limit-edit">
      <p className={failed ? "admin-hint admin-hint--warn" : "admin-hint"} role="status">
        {failed ? tr("admin.ws_machine_load_failed") : tr("common.loading")}
      </p>
      <div className="le-actions">
        {failed && <button type="button" onClick={() => void load()}>{tr("admin.ws_machine_retry")}</button>}
        <button type="button" className="ghost" onClick={close}>{tr("common.cancel")}</button>
      </div>
    </div>
  );
}

function MachineForm({ cur, boost, sizing, busy, save, close, offered }: MachineEditorProps & { offered: WsSlotClass[] | null }) {
  const tr = useT();
  const named = !!sizing.slot_classes?.length;
  const choices = machineChoices(sizing, offered, cur);
  const [pick, setPick] = useState<MachinePick>(choices.stored);
  const byKey = new Map(
    [choices.stored, choices.follow, ...choices.groups.flatMap((g) => g.rows.map((r) => r.pick))].map((p) => [pickKey(p), p]),
  );
  const same = pickKey(pick) === pickKey(choices.stored);
  useReportDirty(!same);
  const now = boxOf(sizing, cur, choices.stored);
  const next = boxOf(sizing, cur, pick);

  const memory = (s: WsSlot) => fmtGbHint(s.usable_mem_mib || s.mem_mib);
  const size = (s: WsSlot) =>
    s.vcpu ? tr("admin.ws_row_size", { mem: memory(s), n: String(s.vcpu) }) : tr("admin.ws_row_mem", { mem: memory(s) });
  const type = (s: WsSlot) =>
    s.usable_mem_mib && s.usable_mem_mib !== s.mem_mib
      ? tr("admin.ws_row_type", { type: s.instance_type, box: fmtGbHint(s.mem_mib) })
      : s.instance_type;
  const boxText = (b: MachineBox | null) => (b ? [b.cls?.label, memory(b.slot), b.slot.instance_type].filter(Boolean).join(" · ") : "–");
  const className = (id: string) => sizing.slot_classes?.find((c) => c.id === id)?.label ?? id;
  const storedText = [
    named ? (choices.stored.slotClass ? className(choices.stored.slotClass) : tr("admin.ws_machine_tenant_default")) : "",
    choices.stored.memMib ? tr("admin.ws_at_least", { mem: fmtGbHint(choices.stored.memMib) }) : tr("admin.ws_no_size"),
  ]
    .filter(Boolean)
    .join(" · ");

  const top: MachineRow[] = [
    ...(choices.keep
      ? [{ key: pickKey(choices.keep), main: tr("admin.ws_machine_keep"), sub: `${storedText} → ${boxText(now)}` }]
      : []),
    {
      key: pickKey(choices.follow),
      main: named ? tr("admin.ws_machine_tenant_default") : tr("admin.ws_default"),
      sub: tr("admin.ws_machine_resolves", { box: boxText(boxOf(sizing, cur, choices.follow)) }),
    },
  ];

  // Warn only when the family really changes: within one the home is portable.
  const archChanged = !same && !!now?.cls && !!next?.cls && now.cls.arch !== next.cls.arch;
  const boosted = boostWith(boost, now);
  const stillBoosted = boostWith(boost, next);
  // Also a boost the stored choice shadows and this one brings back.
  const shown = boosted ?? stillBoosted;
  const boostedBox = shown ? boxOf(sizing, cur, { slotClass: shown.slot_class, memMib: shown.mem_mib }) : null;

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (same) return;
    if (await save({ slot_class: pick.slotClass, mem_limit: pick.memMib * 1048576 })) close();
  };
  return (
    <form className="limit-edit" onSubmit={submit}>
      {choices.unusable && (
        <p className="admin-hint admin-hint--warn">
          {tr("admin.ws_machine_unusable", { name: className(choices.unusable), box: boxText(now) })}
        </p>
      )}
      <MachineRows
        name="member-machine"
        label={tr("admin.ws_machine_which")}
        disabled={busy}
        value={pickKey(pick)}
        onPick={(k) => setPick(byKey.get(k)!)}
        groups={[
          { rows: top },
          ...choices.groups.map((g) => ({
            label: g.cls?.label,
            rows: g.rows.map((r) => ({ key: pickKey(r.pick), main: size(r.slot), sub: type(r.slot) })),
          })),
        ]}
      />
      <div className="mnext-live" aria-live="polite">
        <dl className="mnext">
          <dt>{tr("admin.ws_now")}</dt>
          <dd>{boxText(now)}</dd>
          {shown && (
            <>
              <dt>{tr("boost.roster_boost")}</dt>
              <dd>
                {boxText(boostedBox)}
                {shown.until && ` (${tr("admin.ws_until", { at: fmtDateTime(shown.until) })})`}
              </dd>
            </>
          )}
          <dt>{stillBoosted ? tr("admin.ws_after_boost") : tr("admin.ws_from_next")}</dt>
          <dd className="mnext-pick">{boxText(next)}</dd>
        </dl>
        {boosted && !stillBoosted && <p className="admin-hint admin-hint--warn">{tr("admin.ws_boost_dropped")}</p>}
        {/* `~` is a volume that follows the member, and its CLIs, node, Chromium and node_modules are
            architecture-dependent, so the next start reinstalls them (docs/log/70 §70.5). */}
        {archChanged && <p className="admin-hint admin-hint--warn">{tr("admin.ws_machine_arch_warn")}</p>}
      </div>
      <p className="admin-hint">{tr("admin.ws_slot_clamp")}</p>
      <Actions busy={busy} same={same} close={close} />
    </form>
  );
}

function DiskEditor({ cur, sizing, busy, save, close }: { cur: Member; sizing: WsSizing; busy: boolean; save: Save; close: () => void }) {
  const [gb, setGb] = useState<number | string>(cur.disk_gb ?? 0);
  const want = Math.max(0, Math.round(+gb || 0));
  useReportEdited(String(gb));
  return (
    // noValidate: the field steps by 10, and any whole number is a valid size.
    <form
      className="limit-edit"
      noValidate
      onSubmit={async (e) => {
        e.preventDefault();
        if (await save({ disk_gb: want })) close();
      }}
    >
      <div className="admin-fgrid">
        <DiskField sizing={sizing} value={gb} onChange={setGb} />
      </div>
      {/* Saving the same number stays possible: a grow that AWS refused is retried that way. */}
      <Actions busy={busy} same={false} close={close} />
    </form>
  );
}

function SessionsEditor({ cur, busy, save, close }: { cur: Member; busy: boolean; save: Save; close: () => void }) {
  const [limit, setLimit] = useState<number | string>(cur.max_sessions ?? 0);
  const [runs, setRuns] = useState<number | string>(cur.memo_run_limit ?? 0);
  useReportEdited([String(limit), String(runs)]);
  return (
    <form
      className="limit-edit"
      noValidate
      onSubmit={async (e) => {
        e.preventDefault();
        if (await save({ max_sessions: +limit || 0, memo_run_limit: Number(runs) || 0 })) close();
      }}
    >
      <SessionLimitFields limit={limit} onLimit={setLimit} memoRunLimit={runs} onMemoRunLimit={setRuns} memoRunDefault={cur.memo_run_limit_default} />
      <Actions busy={busy} same={false} close={close} />
    </form>
  );
}
