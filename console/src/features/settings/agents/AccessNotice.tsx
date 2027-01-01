import { useT, type MsgKey } from "../../../lib/i18n/index.ts";
import { useWorkspaceStore, wsStartBusy } from "../../../core/store/workspace.ts";
import { Button } from "../../../ui/Button.tsx";
import type { AccessPhase, AgentAccess } from "./agentAccess.ts";

/** Why a page shows less than it has: the Workspace is stopped, or an answer it needs (`phase`) is out or
 *  could not be read. Nothing once the answer is in. */
export function AccessNotice({
  access,
  phase,
  stopped,
  checking = "cred.checking",
}: {
  access: Pick<AgentAccess, "refresh">;
  phase: AccessPhase;
  stopped: MsgKey;
  checking?: MsgKey;
}) {
  const tr = useT();
  const wsState = useWorkspaceStore((s) => s.state);
  const startWs = useWorkspaceStore((s) => s.start);
  if (phase === "ok") return null;
  if (phase === "checking") return <p className="muted ds-note">{tr(checking)}</p>;
  return (
    <div className="agents-ws-hint">
      <p className="muted ds-note">{tr(phase === "stopped" ? stopped : "conn.check_failed_note")}</p>
      {phase === "stopped" ? (
        <Button icon="play" disabled={wsStartBusy(wsState)} onClick={() => void startWs()}>
          {wsStartBusy(wsState) ? tr("common.starting") : tr("ops.start_ws")}
        </Button>
      ) : (
        <Button icon="refresh" onClick={() => void access.refresh()}>
          {tr("conn.retry")}
        </Button>
      )}
    </div>
  );
}
