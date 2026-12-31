import { useT, type MsgKey } from "../../../lib/i18n/index.ts";
import { kindDisplayName } from "../../../lib/sessionkind.ts";
import { OwnSettingsLine, UnusableLine } from "../credentials/MemberLines.tsx";
import { useSettingsUI } from "../store.ts";
import { AccessNotice } from "./AccessNotice.tsx";
import { agentState, isNamed, routeState, type AgentAccess } from "./agentAccess.ts";
import { CARD_KINDS } from "./agentPages.ts";
import { AgentStateLabel } from "./AgentStateLabel.tsx";

/** AgentsOverview is where the Agents scope opens (ADR 0162 decision 6): each agent the policy allows,
 *  whether it can be used now and on what. An agent is set up on its own page. */
export function AgentsOverview({ access }: { access: AgentAccess }) {
  const tr = useT();
  const { catalog, running } = access;
  const agents = CARD_KINDS.filter((k) => isNamed(k, catalog));
  return (
    <div className="conns">
      <p className="field-help">{tr("agentpage.overview_intro")}</p>
      <AccessNotice access={access} phase={access.phase} stopped="agents.ws_required_hint" />
      {access.phase === "ok" && <AccessNotice access={access} phase={access.connsPhase} stopped="agents.ws_required_hint" />}
      <UnusableLine running={running} />
      <OwnSettingsLine hidden={running && catalog.hiddenByOwn} onReset={access.refresh} />
      {access.phase === "ok" && agents.length === 0 && <p className="muted ds-note">{tr("agentpage.overview_none")}</p>}
      {agents.length > 0 && (
        <table className="agent-overview">
          <thead>
            <tr>
              <th scope="col">{tr("agentpage.col_agent")}</th>
              <th scope="col">{tr("agentpage.col_state")}</th>
              <th scope="col">{tr("agentpage.col_runs_on")}</th>
            </tr>
          </thead>
          <tbody>
            {agents.map((k) => (
              <tr key={k} data-agent={k}>
                <th scope="row">
                  <button type="button" className="linklike" onClick={() => useSettingsUI.getState().openSettings(k)}>
                    {kindDisplayName(k)}
                  </button>
                </th>
                <td>
                  <AgentStateLabel state={agentState(k, access)} />
                </td>
                <td>{(catalog.kinds?.get(k)?.usableRoutes ?? []).filter((r) => routeState(k, r, access) === "usable").map((r) => tr(("cred.route." + r) as MsgKey)).join(", ")}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}
