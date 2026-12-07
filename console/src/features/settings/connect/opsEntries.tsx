import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useState } from "react";
import type { ReactNode } from "react";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { Icon } from "../../../ui/Icon.tsx";
import { DisconnectButton } from "../parts/providerCard.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { isOk, type Reply } from "../api.ts";
import { errText } from "../../../core/api/client.ts";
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

/** The file an SSO-linked connection logs in against: the tool's own file for the first one,
 *  a file of its own for any other (workspace/agent/internal/mcpx/ops_conn.go opsAWSLoginPath). */
export const opsLoginFile = (tool: OpsTool, id: string, index: number): string =>
  index === 0 ? `~/.aws/af-ops/${tool}.config` : `~/.aws/af-ops/conn/${tool}-${id}.config`;

export function useOpsEntries<F>(tool: OpsTool, st: OpsToolStatus<F>, reload: () => void, legacyDelete: () => Promise<Response>) {
  const tr = useT();
  const toast = useToast();
  const { entries, multi } = opsEntriesOf(st);
  const [adding, setAdding] = useState(false);
  const [label, setLabel] = useState("");
  const [firstLabel, setFirstLabel] = useState("");
  const [busy, setBusy] = useState(false);

  const isAdd = entries.length > 0;
  // The form shows while nothing is connected, and on "Add another".
  const formOpen = !isAdd || (adding && multi);
  // Every connection needs a label once there are two: the only one may still have none.
  const needsFirstLabel = isAdd && entries.length === 1 && !entries[0].label;
  const labelsOk = !isAdd || (label.trim() !== "" && (!needsFirstLabel || firstLabel.trim() !== ""));

  const fail = (res: Reply<unknown> | null | undefined): boolean => {
    if (res && !isOk(res)) {
      toast(tr("conn.connect_failed", { msg: errText(replyError(res)) }));
      return true;
    }
    return false;
  };

  const cancel = () => {
    setAdding(false);
    setLabel("");
    setFirstLabel("");
  };

  // save connects the first connection through the card's own PUT, or adds another with its
  // label (labelling the existing one first when it has none). It reports whether it stored the
  // new connection, so the card clears its fields only then.
  const save = async <B extends OpsEntryBody>(body: B, firstPut: (b: B) => Promise<Reply<OpsConnReply>>): Promise<boolean> => {
    if (!labelsOk) return false;
    setBusy(true);
    try {
      if (!isAdd) {
        if (fail(await firstPut(body))) return false;
      } else {
        if (needsFirstLabel) {
          if (fail(await relabelOpsEntry(tool, entries[0].id, firstLabel.trim()))) return false;
        }
        const res = await addOpsEntry(tool, { ...body, label: label.trim() });
        if (fail(res)) {
          // A label given to the existing connection above is stored: show it.
          if (needsFirstLabel) reload();
          return false;
        }
      }
      cancel();
      reload();
      return true;
    } finally {
      setBusy(false);
    }
  };

  const remove = async (e: OpsEntry<F>) => {
    const res = e.id === "" ? await legacyDelete() : await deleteOpsEntry(tool, e.id);
    // 404: it is gone already (removed in another tab); the reload shows that.
    if (!res.ok && res.status !== 404) toast(tr("ops.conn_disconnect_failed"));
    reload();
  };

  return {
    tool,
    entries,
    multi,
    connected: !!st?.connected || entries.length > 0,
    isAdd,
    formOpen,
    adding,
    setAdding,
    label,
    setLabel,
    firstLabel,
    setFirstLabel,
    needsFirstLabel,
    labelsOk,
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
          <DisconnectButton onClick={() => void ops.remove(e)} />
        </div>
      ))}
      {ops.multi && ops.isAdd && !ops.adding && (
        <div className="ops-conn-add">
          <button type="button" className="ghost" onClick={() => ops.setAdding(true)}>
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
      <p className="ps-note">{tr("ops.conn_label_hint", { tool: ops.tool })}</p>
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
