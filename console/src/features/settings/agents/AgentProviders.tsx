import { useT, type MsgKey } from "../../../lib/i18n/index.ts";
import { exhaustedRoutes } from "../../../agents/launchAccess.ts";
import { Button } from "../../../ui/Button.tsx";
import { UsedUpKindHints } from "../../repos/UsedUpKindHints.tsx";
import { PROVIDER_NAME } from "../items/connections.ts";
import { itemText } from "../items/title.ts";
import { useSettingsUI } from "../store.ts";
import { agentRoutes, routeState, type AgentAccess } from "./agentAccess.ts";
import type { CardKind } from "./agentPages.ts";
import { AgentStateLabel } from "./AgentStateLabel.tsx";
import { PayerLabel } from "./PayerLabel.tsx";

/** The providers an agent can run on, out of the live catalogue: one the policy forbids is not named
 *  (ADR 0138 D10a). A single one is listed too: nothing else on the page says who is paid for it. */
export function AgentProviders({ kind, access }: { kind: CardKind; access: AgentAccess }) {
  const tr = useT();
  const live = access.catalog.kinds?.get(kind);
  const usedUp = exhaustedRoutes(live);
  const usable = live?.usableRoutes;
  const rows = agentRoutes(kind, access.catalog);
  if (rows.length === 0) return null;
  return (
    <section className="ds-group">
      <h4 className="ds-title">{tr("agentpage.providers")}</h4>
      <ul className="agent-providers">
        {rows.map(({ route, shared }) => (
          <li key={route} data-provider-route={route}>
            <span className="agent-provider-name">
              {tr(("cred.route." + route) as MsgKey)}
              <PayerLabel route={route} />
            </span>
            <AgentStateLabel state={routeState(kind, route, access)} />
            {shared && (
              <Button onClick={() => useSettingsUI.getState().openSettings(shared)}>
                {tr("agentpage.open", { name: itemText(tr, PROVIDER_NAME[shared]) })}
              </Button>
            )}
          </li>
        ))}
      </ul>
      {usable?.length === 0 && usedUp.length > 0 && <UsedUpKindHints usedUp={usedUp.slice(0, 1).map((route) => ({ kind, route }))} />}
    </section>
  );
}
