// The tenant's default machine class (docs/log/70 §70.4.3).
//
// It lives in the "limits" section yet is not super_admin only, because it belongs to the
// tenant admin: the operator declares the classes, super_admin decides the set a tenant may
// use, and the tenant picks which of those is its default — the same cut as the
// connection-source restriction (docs/log/66). This value never travels outside the tenant.
//
// The selectable set is copied verbatim from the server, which has already intersected it. An
// allow-list can still name a class the operator has since deleted, and listing that would
// offer an entry that can be picked but has no effect (the save succeeds and resolution falls
// back to the default).
//
// A single-class deployment answers editable=false, and this surface then only states that
// there is nothing to choose. Offering a one-option choice is asking a question with one
// possible answer.
import { useCallback, useEffect, useState } from "react";
import { errText } from "../../../core/api/client.ts";
import { isOk, type ErrorReply } from "../api.ts";
import { getTenantMachine, putTenantMachine } from "./tenantApi.ts";
import { Icon } from "../../../ui/Icon.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { fmtGbHint } from "../parts/adminShared.ts";
import { MachineRows } from "./MachineRows.tsx";
import type { WsSlotClass } from "../parts/adminShared.ts";
import { useReportDirty } from "../parts/dirtyScope.tsx";

export interface MachineView {
  slot_class?: string;
  classes?: WsSlotClass[];
  default_slot_class?: string;
  editable?: boolean;
}

export function TenantMachineView({ slug }: { slug: string }) {
  const tr = useT();
  const toast = useToast();
  const [view, setView] = useState<MachineView | null>(null);
  const [pick, setPick] = useState("");
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState(false);

  const load = useCallback(async () => {
    try {
      const d = await getTenantMachine(slug);
      if (isOk(d)) {
        setView(d);
        setPick(d.slot_class || "");
      }
    } catch {
      /* transient; the panel keeps its last values */
    }
  }, [slug]);
  useEffect(() => {
    load();
  }, [load]);
  useReportDirty(!!view && pick !== (view.slot_class || ""));

  // Nothing to show at all until the first read answers, and nothing to show ever on a
  // deployment with no classes — the whole panel is absent rather than empty.
  if (!view || !view.editable || !view.classes?.length) return null;

  const save = async () => {
    setBusy(true);
    try {
      const res = await putTenantMachine(slug, pick).catch((): ErrorReply => ({ error: { code: "network" } }));
      if (res && !isOk(res)) {
        toast(errText(res.error));
        return;
      }
      // Only the stored value in the reply confirms the write; an empty body says nothing.
      const stored = res?.slot_class;
      if (typeof stored !== "string") {
        toast(tr("tenant.machine_unconfirmed"), { kind: "error" });
        return;
      }
      setView((v) => v && { ...v, slot_class: stored });
      setSaved(true);
      setTimeout(() => setSaved(false), 2000);
    } finally {
      setBusy(false);
    }
  };

  const spec = (c: WsSlotClass) => {
    const first = c.slots[0];
    const last = c.slots[c.slots.length - 1];
    if (!first) return c.arch;
    const range = first === last ? first.instance_type : `${first.instance_type}–${last.instance_type}`;
    // The memory a workspace can use, as in the member's picker, not what the instance carries.
    const [low, high] = [first, last].map((s) => fmtGbHint(s.usable_mem_mib || s.mem_mib));
    return `${range} · ${low === high ? low : `${low}–${high}`} · ${c.arch}`;
  };

  // From the offered set only: the tenant may not be allowed the deployment's default, and the
  // Control Plane then starts another class, which this answer does not name.
  const deployDefault = view.classes.find((c) => c.id === view.default_slot_class);

  return (
    <section className="admin-panel machine-picker" data-settings-item="tenant.limits.machine">
      <h4>{tr("tenant.machine_title")}</h4>
      <p className="admin-hint">{tr("tenant.machine_note")}</p>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          void save();
        }}
      >
        <MachineRows
          name="tenant-machine"
          label={tr("tenant.machine_title")}
          disabled={busy}
          value={pick}
          onPick={setPick}
          groups={[
            {
              rows: [
                { key: "", main: tr("tenant.machine_deploy_default"), sub: deployDefault && `${deployDefault.label} · ${spec(deployDefault)}` },
                ...view.classes.map((c) => ({ key: c.id, main: c.label, sub: spec(c) })),
              ],
            },
          ]}
        />
        <div className="le-actions">
          <button type="submit" className="primary" disabled={busy || pick === (view.slot_class || "")}>{tr("common.save")}</button>
          {saved && (
            <span className="saved-note" role="status">
              <Icon name="check" /> {tr("admin.saved")}
            </span>
          )}
        </div>
      </form>
      {/* Members who chose for themselves are unaffected — say so, because the obvious
          reading of "the tenant default" is "everybody". */}
      <p className="admin-hint">{tr("tenant.machine_member_note")}</p>
    </section>
  );
}
