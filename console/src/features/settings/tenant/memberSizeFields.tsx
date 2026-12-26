// The fields the two "Size and limits" forms share: the slot pool's (tenantMemberMachine.tsx) and
// the one for every other runtime (tenantMemberDetail.tsx).
import { FieldLabel } from "../../../ui/FieldLabel.tsx";
import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useT } from "../../../lib/i18n/index.ts";
import type { WsSizing } from "../parts/adminShared.ts";

type Num = number | string;

/** What one save writes. The endpoint writes the whole quota row, so a form that edits one of these
 *  still sends the stored value of the others: an omitted one would be reset to 0. */
export interface MemberLimits {
  max_sessions: number;
  memo_run_limit: number;
  mem_limit: number;
  cpu_limit: number;
  disk_gb: number;
  slot_class: string;
}

export function DiskField({ sizing, value, onChange }: { sizing: WsSizing; value: Num; onChange: (v: string) => void }) {
  const tr = useT();
  const dflt = sizing.disk_default_gb ?? 0;
  const hint =
    sizing.disk_meaning === "home"
      ? // On a runtime that can grow a home in place, the field is no longer write-once,
        // and saying it is would send an admin to destroy-and-recreate for a member who
        // just wants more room. The two directions still differ, which is what the
        // grow-only wording is for.
        sizing.disk_grow_only
        ? tr("admin.ws_disk_home_grow_hint", { n: String(dflt) })
        : tr("admin.ws_disk_home_hint", { n: String(dflt) })
      : sizing.disk_meaning === "quota"
        ? tr("admin.ws_disk_quota_hint")
        : +value > 0
          ? tr("admin.ws_disk_warn")
          : dflt && dflt !== 20
            ? tr("admin.ws_disk_work_hint", { n: String(dflt) })
            : tr("admin.ws_disk_hint");
  return (
    <label className="admin-fld">
      <span className="af-cap">{sizing.disk_meaning === "home" ? tr("admin.ws_disk_home") : tr("admin.ws_disk")}</span>
      <span className="af-inputwrap">
        <input {...NO_AUTOFILL} type="number" min="0" step="10" value={value} onChange={(e) => onChange(e.target.value)} />
        <span className="af-suffix">GB</span>
      </span>
      <span className="af-unit">{hint}</span>
    </label>
  );
}

export function SessionLimitFields({
  limit,
  onLimit,
  memoRunLimit,
  onMemoRunLimit,
  memoRunDefault,
}: {
  limit: Num;
  onLimit: (v: string) => void;
  memoRunLimit: Num;
  onMemoRunLimit: (v: string) => void;
  memoRunDefault?: number;
}) {
  const tr = useT();
  return (
    <div className="admin-fgrid">
      <div className="admin-fld">
        <FieldLabel htmlFor="md-max-sessions" plain className="af-cap" info={tr("admin.max_sessions_hint")}>{tr("admin.max_sessions_label")}</FieldLabel>
        <input {...NO_AUTOFILL} id="md-max-sessions" type="number" min="0" value={limit} onChange={(e) => onLimit(e.target.value)} />
        <span className="af-unit">{tr("admin.max_sessions_zero")}</span>
      </div>
      <div className="admin-fld">
        <FieldLabel htmlFor="md-memo-run-limit" plain className="af-cap" info={tr("admin.memo_run_limit_member_range")}>{tr("admin.memo_run_limit")}</FieldLabel>
        <input {...NO_AUTOFILL} id="md-memo-run-limit" type="number" min="0" max="10" value={memoRunLimit} onChange={(e) => onMemoRunLimit(e.target.value)} />
        <span className="af-unit">
          {memoRunDefault !== undefined ? tr("admin.memo_run_limit_zero_n", { n: memoRunDefault }) : tr("admin.memo_run_limit_zero")}
        </span>
      </div>
    </div>
  );
}
