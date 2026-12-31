import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useState } from "react";
import type { ReactNode } from "react";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { Icon } from "../../../ui/Icon.tsx";
import { DisconnectButton } from "../parts/providerCard.tsx";
import { connectionsResetSeq, useConnections } from "../parts/useConnections.ts";
import { useT } from "../../../lib/i18n/index.ts";
import { isOk, type Reply } from "../api.ts";
import { errText, getTenant } from "../../../core/api/client.ts";
import type { ProviderConn } from "../../../types/session.ts";
import {
  addOpsEntry,
  deleteOpsEntry,
  relabelOpsEntry,
  replyError,
  type OpsConnMeta,
  type OpsEntryBody,
  type OpsConnReply,
  type OpsTool,
} from "./connectApi.ts";
import { useReportDirty } from "../parts/dirtyScope.tsx";

// Grafana, CloudWatch and the Agent Toolkit for AWS can each hold several connections (#5778):
// a card lists them, disconnects each on its own and adds another through the Agent's
// /connections/<tool>/entries API.
//
// The first connection still goes through the card's own PUT, which every Agent serves. An
// Agent from before #5778 sends no `connections` list and has no entries API, so its card shows
// the one connection and no "Add another"; Disconnect then removes it with the card's DELETE.

/** One listed connection. `id` is "" for the single connection an older Agent reports. */
export type OpsEntry<F> = OpsConnMeta & F;

type OpsToolStatus<F> = (ProviderConn & F & { connections?: OpsEntry<F>[] }) | undefined;

/** The connections a status lists, and whether the Agent can address them one by one. */
export function opsEntriesOf<F>(st: OpsToolStatus<F>): { entries: OpsEntry<F>[]; multi: boolean } {
  if (Array.isArray(st?.connections)) return { entries: st.connections, multi: true };
  if (st?.connected) {
    const { connections: _omit, ...first } = st;
    return { entries: [{ ...(first as F), id: "" }], multi: false };
  }
  return { entries: [], multi: false };
}

/** The file an SSO-linked connection logs in against: its own, never the tool's front file, which
 *  can be left naming a removed connection (workspace/agent/internal/mcpx/ops_conn.go
 *  opsAWSLoginPath). An older Agent reports one connection without an id and writes only that. */
export const opsLoginFile = (tool: OpsTool, id: string): string =>
  id ? `~/.aws/af-ops/conn/${tool}-${id}.config` : `~/.aws/af-ops/${tool}.config`;

// A label as the Agent stores it (secrets.NormalizeOpsLabel): trimmed, lowercase, 1-24 of
// [a-z0-9-], a letter or digit at both ends. Checked here only to refuse before anything is
// written: a label given to the existing connection is stored before the add is tried.
const OPS_LABEL_RE = /^[a-z0-9](?:[a-z0-9-]{0,22}[a-z0-9])?$/;
const normLabel = (l: string | undefined) => (l ?? "").trim().toLowerCase();

export type OpsLabelError = "err.conn_ops_label_invalid" | "err.conn_ops_label_taken" | null;

/** Why the labels typed for an add would be refused, or null. Empty fields are left to the
 *  disabled button. */
export function opsLabelError(existing: string[], label: string, firstLabel: string | null): OpsLabelError {
  const typed = [label, ...(firstLabel === null ? [] : [firstLabel])].map(normLabel).filter(Boolean);
  if (typed.some((l) => !OPS_LABEL_RE.test(l))) return "err.conn_ops_label_invalid";
  const all = [...existing.map(normLabel).filter(Boolean), ...typed];
  return new Set(all).size < all.length ? "err.conn_ops_label_taken" : null;
}

/** A status the Agent answered a write with, when it carries the connections list. */
function answeredStatus<F>(res: unknown): OpsToolStatus<F> {
  const r = res as OpsToolStatus<F>;
  return r && Array.isArray(r.connections) ? r : undefined;
}

// The latest write started per tool, across every mounted card: only the latest write's answer
// is put on screen, so answers that arrive out of order cannot bring an older list back.
const opsLatestWrite: Record<string, number> = {};

/** Where a write began: the tenant it went to, the connections snapshot's reset count and its
 *  place among the tool's writes. */
type OpsWrite = { tenant: string; since: number; seq: number };

// resetForm clears the card's own fields (URL and token, profile, endpoint, write): it runs on
// Cancel and after a save, so nothing typed into a form that was given up reaches the next add.
export function useOpsEntries<F>(
  tool: OpsTool,
  st: OpsToolStatus<F>,
  reload: () => void,
  legacyDelete: () => Promise<Response>,
  resetForm: () => void,
) {
  const tr = useT();
  const toast = useToast();
  const { patch } = useConnections();
  const { entries, multi } = opsEntriesOf(st);
  const [adding, setAdding] = useState(false);
  const [label, setLabel] = useState("");
  const [firstLabel, setFirstLabel] = useState("");
  const [busy, setBusy] = useState(false);

  const isAdd = entries.length > 0;
  // The form shows while nothing is connected, and on "Add another".
  const formOpen = !isAdd || (adding && multi);
  useReportDirty(adding && (label !== "" || firstLabel !== ""));
  // Every connection needs a label once there are two: the only one may still have none.
  const needsFirstLabel = isAdd && entries.length === 1 && !entries[0].label;
  const labelError = isAdd
    ? opsLabelError(
        entries.map((e) => e.label ?? ""),
        label,
        needsFirstLabel ? firstLabel : null,
      )
    : null;
  const labelsOk =
    !isAdd || (label.trim() !== "" && (!needsFirstLabel || firstLabel.trim() !== "") && labelError === null);

  const fail = (res: Reply<unknown> | null | undefined): boolean => {
    if (res && !isOk(res)) {
      toast(tr("conn.connect_failed", { msg: errText(replyError(res)) }));
      return true;
    }
    return false;
  };
  // note puts the status a write answered with on the card at once, in the workspace the write
  // went to: until the reload answered, the card would otherwise offer "Add another" from the
  // list before the write, and an add from there could relabel a connection it no longer
  // describes.
  const begin = (): OpsWrite => ({
    tenant: getTenant(),
    since: connectionsResetSeq(),
    seq: (opsLatestWrite[tool] = (opsLatestWrite[tool] ?? 0) + 1),
  });
  const note = (res: unknown, w: OpsWrite) => {
    const a = answeredStatus<F>(res);
    if (a && getTenant() === w.tenant && opsLatestWrite[tool] === w.seq) patch(tool, a as ProviderConn, w.since);
  };

  const clear = () => {
    setLabel("");
    setFirstLabel("");
    resetForm();
  };
  const cancel = () => {
    setAdding(false);
    clear();
  };
  // A form can also close without Cancel or a save (a reload shows the first connection stored
  // although its answer was lost), so an add starts from empty fields.
  const openAdd = () => {
    clear();
    setAdding(true);
  };

  // save connects the first connection through the card's own PUT, or adds another with its
  // label (labelling the existing one first when it has none). It reports whether it stored the
  // new connection.
  const save = async <B extends OpsEntryBody>(body: B, firstPut: (b: B) => Promise<Reply<OpsConnReply>>): Promise<boolean> => {
    if (!labelsOk || busy) return false;
    setBusy(true);
    // Both requests of an add go to the workspace the member started it in, even if they
    // switch tenants while the first one is out.
    const w = begin();
    const tenant = w.tenant;
    try {
      if (!isAdd) {
        const res = await firstPut(body);
        if (fail(res)) return false;
        note(res, w);
      } else {
        if (needsFirstLabel) {
          const res = await relabelOpsEntry(tool, entries[0].id, firstLabel.trim(), tenant);
          if (fail(res)) return false;
          note(res, w);
          // The workspace went away (stopped, recreated) while the label was out: the add was
          // meant for that one, so it is not sent to whatever runs now.
          if (connectionsResetSeq() !== w.since) return false;
        }
        const res = await addOpsEntry(tool, { ...body, label: label.trim() }, tenant);
        if (fail(res)) return false;
        note(res, w);
      }
      cancel();
      return true;
    } catch (e) {
      // No answer (the network failed): what was stored is unknown, so the reload below shows
      // it, and the form keeps what was typed.
      toast(tr("conn.connect_failed", { msg: e instanceof Error ? e.message : String(e) }));
      return false;
    } finally {
      setBusy(false);
      reload();
    }
  };

  // One write at a time per card: Disconnect is disabled while a save or another disconnect is
  // out.
  const remove = async (e: OpsEntry<F>) => {
    if (busy) return;
    setBusy(true);
    const w = begin();
    try {
      const res = e.id === "" ? await legacyDelete() : await deleteOpsEntry(tool, e.id);
      // 404: it is gone already (removed in another tab); the reload shows that.
      if (!res.ok && res.status !== 404) toast(tr("ops.conn_disconnect_failed"));
      if (res.ok && e.id !== "") note(await res.json().catch(() => null), w);
    } catch {
      toast(tr("ops.conn_disconnect_failed"));
    } finally {
      setBusy(false);
      reload();
    }
  };

  return {
    tool,
    entries,
    multi,
    connected: !!st?.connected || entries.length > 0,
    isAdd,
    formOpen,
    adding,
    openAdd,
    label,
    setLabel,
    firstLabel,
    setFirstLabel,
    needsFirstLabel,
    labelsOk,
    labelError,
    busy,
    save,
    remove,
    cancel,
  };
}

export type OpsEntriesState<F> = ReturnType<typeof useOpsEntries<F>>;

// OpsConnRows lists the connections, each with its label, what the card shows of it, and its
// own Disconnect, then "Add another" while the form is closed.
export function OpsConnRows<F>({ ops, render }: { ops: OpsEntriesState<F>; render: (e: OpsEntry<F>, index: number) => ReactNode }) {
  const tr = useT();
  return (
    <>
      {ops.entries.map((e, i) => (
        <div className="p-who ops-conn" key={e.id || i} data-conn-id={e.id}>
          {e.label && <span className="ops-conn-label">{e.label}</span>}
          {render(e, i)}
          <DisconnectButton disabled={ops.busy} onClick={() => void ops.remove(e)} />
        </div>
      ))}
      {ops.multi && ops.isAdd && !ops.adding && (
        <div className="ops-conn-add">
          <button type="button" className="ghost" onClick={ops.openAdd}>
            <Icon name="add" /> {tr("ops.conn_add_another")}
          </button>
        </div>
      )}
    </>
  );
}

// OpsLabelFields asks for the new connection's label when adding another, and for the existing
// connection's too while it has none.
export function OpsLabelFields<F>({ ops, existing }: { ops: OpsEntriesState<F>; existing: string }) {
  const tr = useT();
  if (!ops.isAdd) return null;
  return (
    <>
      {ops.needsFirstLabel && (
        <div className="flow">
          <input {...NO_AUTOFILL}
            className="cinput"
            type="text"
            aria-label={tr("ops.conn_label_existing", { conn: existing })}
            placeholder={tr("ops.conn_label_existing", { conn: existing })}
            value={ops.firstLabel}
            onChange={(e) => ops.setFirstLabel(e.target.value)}
          />
        </div>
      )}
      <div className="flow">
        <input {...NO_AUTOFILL}
          className="cinput"
          type="text"
          aria-label={tr("ops.conn_label_new")}
          placeholder={tr("ops.conn_label_new")}
          value={ops.label}
          onChange={(e) => ops.setLabel(e.target.value)}
        />
      </div>
      {ops.labelError && <p className="ps-note ops-conn-err">{tr(ops.labelError)}</p>}
      <p className="ps-note">{tr(ops.tool === "aws" ? "ops.conn_label_hint_aws" : "ops.conn_label_hint", { tool: ops.tool })}</p>
    </>
  );
}

// OpsSaveButtons is the form's submit: "Connect" for the first connection, "Add" and "Cancel"
// for another.
export function OpsSaveButtons<F>({ ops, ok, onSave }: { ops: OpsEntriesState<F>; ok: boolean; onSave: () => void }) {
  const tr = useT();
  return (
    <>
      <button disabled={ops.busy || !ok || !ops.labelsOk} onClick={onSave}>
        {ops.isAdd ? tr("ops.conn_add") : tr("conn.connect")}
      </button>
      {ops.isAdd && (
        <button type="button" className="ghost" disabled={ops.busy} onClick={ops.cancel}>
          {tr("common.cancel")}
        </button>
      )}
    </>
  );
}
