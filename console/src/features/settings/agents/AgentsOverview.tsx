import { useTenantStore } from "../../../core/store/tenant.ts";
import { agoText } from "../../../app/wsbar/usageCommon.tsx";
import { readingsFor, useUsageReadings } from "../../../app/wsbar/usageReadings.ts";
import { useT } from "../../../lib/i18n/index.ts";
import { kindDisplayName } from "../../../lib/sessionkind.ts";
import { useNow } from "../../../lib/useNow.ts";
import { Button } from "../../../ui/Button.tsx";
import { OwnSettingsLine, UnusableLine } from "../credentials/MemberLines.tsx";
import { useSettingsUI } from "../store.ts";
import { AccessNotice } from "./AccessNotice.tsx";
import { agentState, isNamed, type AgentAccess } from "./agentAccess.ts";
import { linksOf, providerName, quotaLeft, type AgentLink } from "./agentMap.ts";
import { AgentMapView } from "./AgentMapView.tsx";
import { CARD_KINDS } from "./agentPages.ts";
import { AgentStateLabel } from "./AgentStateLabel.tsx";
import { PAYER_LABEL, payerOf } from "./PayerLabel.tsx";

/** One provider in words: its name, who is paid and whether the agent keeps its own login or key, which
 *  the diagram tells by colour and by the kind of line. */
function ProviderWords({ link }: { link: AgentLink }) {
  const tr = useT();
  const payer = payerOf(link.route);
  const how = [payer && tr(PAYER_LABEL[payer]), link.own && tr("agentpage.own")].filter(Boolean).join(" · ");
  return (
    <>
      {providerName(tr, link.route)}
      {how && <small>{how}</small>}
    </>
  );
}

/** What an agent can use now, and behind a fold what else the policy allows it, with its state. */
function RunsOn({ links }: { links: AgentLink[] }) {
  const tr = useT();
  const usable = links.filter((l) => l.state === "usable");
  const rest = links.filter((l) => l.state !== "usable");
  return (
    <>
      {usable.length > 0 && (
        <ul className="agent-runs-on" data-usable="">
          {usable.map((l) => (
            <li key={l.route}>
              <ProviderWords link={l} />
            </li>
          ))}
        </ul>
      )}
      {/* Said only when it is known of every one of them. */}
      {links.length > 0 && links.every((l) => l.state !== "usable" && l.state !== "unknown") && <div>{tr("agentpage.runs_on_none")}</div>}
      {rest.length > 0 && (
        <details className="agent-runs-on-rest">
          <summary>{tr("agentpage.others", { n: rest.length })}</summary>
          <ul className="agent-runs-on">
            {rest.map((l) => (
              <li key={l.route}>
                <ProviderWords link={l} /> {l.state === "unknown" ? <span className="agent-state">{tr("agentpage.state_unknown")}</span> : <AgentStateLabel state={l.state} />}
              </li>
            ))}
          </ul>
        </details>
      )}
    </>
  );
}

/** AgentsOverview is where the Agents scope opens (ADR 0162 decision 6): what needs attention, which
 *  agent runs on which provider as a diagram, and the same as a table with what is left of each
 *  subscription. An agent is set up on its own page. */
export function AgentsOverview({ access }: { access: AgentAccess }) {
  const tr = useT();
  const { catalog, running } = access;
  // Read only: the WS bar behind this screen owns the poll (usageReadings.ts).
  const tenant = useTenantStore((s) => s.tenant);
  const readings = useUsageReadings((s) => readingsFor(s, tenant));
  const agents = CARD_KINDS.filter((k) => isNamed(k, catalog));
  const expired = agents.filter((k) => agentState(k, access) === "attention");
  const now = useNow(60_000);
  const open = (kind: string) => useSettingsUI.getState().openSettings(kind);
  return (
    <div className="conns agents-overview">
      <p className="field-help">{tr("agentpage.overview_intro")}</p>
      <AccessNotice access={access} phase={access.phase} stopped="agents.ws_required_hint" />
      {access.phase === "ok" && <AccessNotice access={access} phase={access.connsPhase} stopped="agents.ws_required_hint" />}
      {expired.length > 0 && (
        <ul className="agent-attention">
          {expired.map((k) => (
            <li key={k} data-attention={k}>
              <span>
                <b>{kindDisplayName(k)}</b>: {tr("agentpage.login_expired")}
              </span>
              <Button onClick={() => open(k)}>{tr("agentpage.open_sign_in", { name: kindDisplayName(k) })}</Button>
            </li>
          ))}
        </ul>
      )}
      <UnusableLine running={running} />
      <OwnSettingsLine hidden={running && catalog.hiddenByOwn} onReset={access.refresh} />
      {access.phase === "ok" && agents.length === 0 && <p className="muted ds-note">{tr("agentpage.overview_none")}</p>}
      {/* Until the connections are in, every login's line would say that nothing is known of it. */}
      {access.phase === "ok" && access.connsPhase !== "checking" && <AgentMapView access={access} />}
      {agents.length > 0 && (
        <section className="ds-group">
          <h4 className="ds-title">{tr("agentpage.overview_table")}</h4>
          <div className="agent-overview-scroll">
            <table className="agent-overview">
              <thead>
                <tr>
                  <th scope="col">{tr("agentpage.col_agent")}</th>
                  <th scope="col">{tr("agentpage.col_state")}</th>
                  <th scope="col">{tr("agentpage.col_runs_on")}</th>
                  <th scope="col">{tr("agentpage.col_left")}</th>
                </tr>
              </thead>
              <tbody>
                {agents.map((k) => {
                  const left = quotaLeft(k, access, readings, now, tr);
                  return (
                    <tr key={k} data-agent={k}>
                      <th scope="row">
                        <button type="button" className="linklike" onClick={() => open(k)}>
                          {kindDisplayName(k)}
                        </button>
                      </th>
                      <td>
                        <AgentStateLabel state={agentState(k, access)} />
                      </td>
                      <td data-col="runs-on">
                        <RunsOn links={linksOf(k, access)} />
                      </td>
                      <td data-col="left">
                        {left ? tr("agentpage.left", { label: left.label, pct: left.pct }) : "—"}
                        {left && <small>{left.ageSec === null ? tr("agentpage.left_undated") : tr("wsbar.usage.fetched", { ago: agoText(left.ageSec) })}</small>}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </section>
      )}
    </div>
  );
}
