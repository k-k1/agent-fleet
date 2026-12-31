import { useRef } from "react";
import { useT } from "../../../lib/i18n/index.ts";
import { AccessNotice } from "../agents/AccessNotice.tsx";
import type { AgentAccess } from "../agents/agentAccess.ts";
import { useSettingsTarget } from "../parts/useSettingsTarget.ts";
import { useSettingsUI } from "../store.ts";
import { SHARED_CARDS } from "./cardTables.ts";
import { useCredentialCards } from "./credentialCards.tsx";

/**
 * CredentialsTab is Settings > Agents > Model credentials: the keys and connections that several agents
 * can use (ADR 0162 decision 5). What one agent signs in with is on that agent's page.
 */
export function CredentialsTab({ access }: { access: AgentAccess }) {
  const tr = useT();
  const card = useCredentialCards(access, SHARED_CARDS);
  // Both answers are needed before any card is drawn.
  const phase = access.phase === "ok" ? access.connsPhase : access.phase;
  const rootRef = useRef<HTMLDivElement>(null);
  useSettingsTarget(rootRef, phase !== "checking");
  const cards = SHARED_CARDS.map(card).filter((n) => n !== null);
  return (
    <div className="conns" ref={rootRef}>
      <p className="field-help">
        {tr("cred.shared_intro")}{" "}
        <button type="button" className="linklike" onClick={() => useSettingsUI.getState().openSettings("agents")}>
          {tr("set.tab_agents")}
        </button>
      </p>
      <AccessNotice access={access} phase={phase} stopped="cred.ws_required_hint" />
      {phase === "ok" && cards.length === 0 && <p className="muted ds-note">{tr("cred.shared_none")}</p>}
      {cards}
    </div>
  );
}
