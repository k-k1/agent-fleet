import { useRef } from "react";
import { useT, type MsgKey } from "../../../lib/i18n/index.ts";
import { kindDisplayName } from "../../../lib/sessionkind.ts";
import { Button } from "../../../ui/Button.tsx";
import { useEnginesStore } from "../../engines/store.ts";
import { AccessNotice } from "../agents/AccessNotice.tsx";
import { providerState, type AgentAccess } from "../agents/agentAccess.ts";
import type { CardKind, ProviderId } from "../agents/agentPages.ts";
import { AgentStateLabel } from "../agents/AgentStateLabel.tsx";
import { PayerLabel } from "../agents/PayerLabel.tsx";
import { PROVIDER_NAME } from "../items/connections.ts";
import { itemText } from "../items/title.ts";
import { useSettingsTarget } from "../parts/useSettingsTarget.ts";
import { useSettingsUI } from "../store.ts";
import { useCredentialCards } from "./credentialCards.tsx";
import { allowedRoutesOf } from "./memberCatalog.ts";
import { CREDENTIAL_USE, usableBy } from "./usableBy.ts";

const INTRO: Record<ProviderId, MsgKey> = {
  anthropic: "provpage.key_intro",
  openai: "provpage.key_intro",
  google: "provpage.key_intro",
  "amazon-bedrock": "provpage.bedrock_intro",
  "af-engine": "provpage.engine_intro",
};

/** An agent of the same vendor that does not use the shared key, which a member would look for here. */
const APART: Partial<Record<ProviderId, { kind: CardKind; route: string; note: MsgKey }>> = {
  openai: { kind: "codex", route: "openai-api", note: "provpage.codex_apart" },
  google: { kind: "agy", route: "agy-login", note: "provpage.agy_apart" },
};

/**
 * ProviderPage is a provider that several agents can use (ADR 0162 decision 5): its key or connection,
 * and the agents that can use it. That list is read only until "Use for" (ADR 0138 D3) is enforced.
 */
export function ProviderPage({ id, access }: { id: ProviderId; access: AgentAccess }) {
  const tr = useT();
  const { kinds } = access.catalog;
  const use = CREDENTIAL_USE[id];
  const agents = usableBy(use, kinds);
  const card = useCredentialCards(access, [id])(id);
  const engines = useEnginesStore((s) => s.rows);
  // Both answers are needed before the card is drawn.
  const phase = access.phase === "ok" ? access.connsPhase : access.phase;
  const rootRef = useRef<HTMLDivElement>(null);
  useSettingsTarget(rootRef, phase !== "checking");
  const notice = <AccessNotice access={access} phase={phase} stopped="provpage.ws_required" />;

  // Not named here either: a link or the page remembered may be of a provider now forbidden (ADR 0138 D10a).
  if (agents.length === 0) {
    return (
      <div className="conns agent-page" ref={rootRef}>
        {notice}
      </div>
    );
  }

  // Codex and Antigravity are named only while the policy allows them what the note says.
  const apart = APART[id];
  return (
    <div className="conns agent-page" ref={rootRef} data-provider-page={id}>
      <h3 className="agent-page-name">
        {itemText(tr, PROVIDER_NAME[id])}
        <AgentStateLabel state={providerState(id, access, engines)} />
      </h3>
      <p className="field-help">
        {tr(INTRO[id])} <PayerLabel route={use.routes[0]} />
      </p>
      {notice}
      {card}
      <section className="ds-group provider-users">
        <h4 className="ds-title">{tr("provpage.agents")}</h4>
        <p className="ps-note">{tr("provpage.agents_note")}</p>
        <ul className="provider-agents">
          {agents.map((kind) => (
            <li key={kind}>
              <Button onClick={() => useSettingsUI.getState().openSettings(kind)}>{kindDisplayName(kind)}</Button>
            </li>
          ))}
        </ul>
        {apart && allowedRoutesOf(kinds?.get(apart.kind)).has(apart.route) && <p className="ps-note">{tr(apart.note)}</p>}
      </section>
    </div>
  );
}
