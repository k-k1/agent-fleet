import { useT, type MsgKey } from "../../../lib/i18n/index.ts";
import { Choice } from "../parts/controls.tsx";
import type { ConnectAccess } from "./connectAccess.ts";

export type ConnectShow = "all" | "attention";

const WHY: Record<Exclude<ConnectAccess["phase"], "ok">, MsgKey> = {
  checking: "conn.checking_note",
  failed: "conn.check_failed_note",
  stopped: "connpage.filter_stopped",
};

/** Narrows the list of connections to what needs the member. `found` is how many that leaves, and
 *  `unread` names the pages whose state the list does not know: a narrowed list that hid them in silence
 *  would say that they are fine. */
export function ConnectFilter({ show, onShow, phase, found, unread }: { show: ConnectShow; onShow: (v: ConnectShow) => void; phase: ConnectAccess["phase"]; found: number; unread: string[] }) {
  const tr = useT();
  const note = phase === "ok" ? (found === 0 ? "connpage.filter_none" : null) : WHY[phase];
  return (
    <div className="conn-filter" role="group" aria-label={tr("connpage.filter")}>
      <Choice<ConnectShow>
        value={show}
        options={[
          ["all", tr("connpage.filter_all")],
          ["attention", tr("agentpage.state_attention")],
        ]}
        onChange={onShow}
      />
      {show === "attention" && (
        <div role="status">
          {note && <p className="conn-filter-note">{tr(note)}</p>}
          {unread.length > 0 && <p className="conn-filter-note">{tr("connpage.filter_unread", { names: unread.join(tr("connpage.list_sep")) })}</p>}
        </div>
      )}
    </div>
  );
}
