import { useRef } from "react";
import type { ComponentType } from "react";
import { canInstallCli } from "../../../agents/registry.ts";
import { waitPrefsSaved } from "../../../lib/settings.ts";
import { kindDisplayName } from "../../../lib/sessionkind.ts";
import { useT, type MsgKey } from "../../../lib/i18n/index.ts";
import { useModelRouteProfiles } from "../../repos/bedrockProfiles.ts";
import { useCredentialCards } from "../credentials/credentialCards.tsx";
import { allowedRoutesOf } from "../credentials/memberCatalog.ts";
import { useSettingsTarget } from "../parts/useSettingsTarget.ts";
import { AccessNotice } from "./AccessNotice.tsx";
import {
  AgyBehavior, ClaudeBehavior, CodexBehavior, CopilotBehavior, CursorBehavior, GrokBehavior, KiroBehavior, LcppBehavior, MuseBehavior, OpencodeBehavior, PiBehavior,
  type BehaviorProps,
} from "./AgentBehaviors.tsx";
import { agentState, pageOffer, type AgentAccess } from "./agentAccess.ts";
import type { CardKind } from "./agentPages.ts";
import { AgentProviders } from "./AgentProviders.tsx";
import { AgentStateLabel } from "./AgentStateLabel.tsx";
import { AgentSwitch } from "./AgentSwitch.tsx";
import { CliInstall } from "./CliInstall.tsx";
import { DefaultRoute } from "./DefaultRoute.tsx";
import { useAgentCliSettings } from "./useAgentCliSettings.ts";

const BEHAVIOR: Record<CardKind, ComponentType<BehaviorProps>> = {
  claude: ClaudeBehavior,
  codex: CodexBehavior,
  opencode: OpencodeBehavior,
  agy: AgyBehavior,
  copilot: CopilotBehavior,
  pi: PiBehavior,
  cursor: CursorBehavior,
  grok: GrokBehavior,
  kiro: KiroBehavior,
  muse: MuseBehavior,
  lcpp: LcppBehavior,
};

/** Keys that only this agent reads, beside its sign-in. */
const OWN_KEYS: Partial<Record<CardKind, string>> = { opencode: "provider-keys" };

/** An account that another agent signs in to as well: signing in to one does nothing for the other. */
const SAME_ACCOUNT: Partial<Record<CardKind, { other: CardKind; route: string }>> = {
  cursor: { other: "grok", route: "cursor-login" },
  grok: { other: "cursor", route: "cursor-login" },
  codex: { other: "pi", route: "chatgpt-subscription" },
  pi: { other: "codex", route: "chatgpt-subscription" },
};
const SIGN_IN_TITLE: Partial<Record<CardKind, MsgKey>> = { lcpp: "agentpage.own_server" };

/**
 * AgentPage is all that only this agent uses (ADR 0162 decision 4): on or off, its install, its own
 * sign-in, the providers it can run on and its behaviour. What several agents can use is on Model
 * credentials, and what applies to every session on Settings > Sessions.
 */
export function AgentPage({ kind, access }: { kind: CardKind; access: AgentAccess }) {
  const tr = useT();
  const { running, catalog, conns, identity } = access;
  const offer = pageOffer(kind, catalog);
  const on = offer === "on";
  const live = catalog.kinds?.get(kind);
  const ownKeys = OWN_KEYS[kind];
  const card = useCredentialCards(access, ownKeys ? [kind, ownKeys] : [kind]);
  const signIn = on ? card(kind) : null;
  const keys = on && ownKeys ? card(ownKeys) : null;
  // Named only while the policy allows the account to both (ADR 0138 D10a).
  const same = SAME_ACCOUNT[kind];
  const twin = same && [kind, same.other].every((k) => allowedRoutesOf(catalog.kinds?.get(k)).has(same.route)) ? same : undefined;
  const cli = useAgentCliSettings(kind, running && on && !!live);
  // The connections a default route may name: marked AWS profiles, and the llama.cpp endpoint's
  // binding. Until both answers are in, a saved default naming one is not called unusable.
  const bedrock = allowedRoutesOf(live).has("bedrock");
  const profiles = useModelRouteProfiles(bedrock, identity);

  // A link lands on its card once the page has drawn it.
  const rootRef = useRef<HTMLDivElement>(null);
  useSettingsTarget(rootRef, access.phase !== "checking" && access.connsPhase !== "checking");

  // Not named here either: a link or the page remembered may be of an agent now forbidden.
  if (!on && offer !== "off") {
    return (
      <div className="conns agent-page" ref={rootRef}>
        <AccessNotice access={access} phase={access.phase} stopped="agents.ws_required_hint" />
      </div>
    );
  }

  const Behavior = BEHAVIOR[kind];
  const supported = (conns as Record<string, { supported?: boolean } | undefined> | null)?.[kind]?.supported;
  return (
    <div className="conns agent-page" ref={rootRef} data-agent-page={on ? kind : undefined}>
      <h3 className="agent-page-name">
        {kindDisplayName(kind)}
        <AgentStateLabel state={agentState(kind, access)} />
      </h3>
      {(offer === "off" || (on && live)) && <AgentSwitch kind={kind} onToggled={() => void waitPrefsSaved().then(access.refresh)} />}
      {on && (
        <>
          {live && canInstallCli(kind) && (
            <div className="agent-install">
              <CliInstall kind={kind} running={running} supported={supported} />
            </div>
          )}
          {(signIn || access.connsPhase !== "ok") && (
            <section className="ds-group">
              <h4 className="ds-title">{tr(SIGN_IN_TITLE[kind] ?? "agentpage.sign_in")}</h4>
              <AccessNotice access={access} phase={access.connsPhase} stopped="agents.ws_required_hint" />
              {signIn}
              {signIn && twin && (
                <p className="ps-note">{tr("agentpage.same_account", { other: kindDisplayName(twin.other) })}</p>
              )}
            </section>
          )}
          {keys && (
            <section className="ds-group">
              <h4 className="ds-title">{tr("agentpage.own_keys", { name: kindDisplayName(kind) })}</h4>
              {keys}
            </section>
          )}
          <AgentProviders kind={kind} live={live} signIn={!!signIn} />
          {live && (
            <Behavior
              {...cli}
              head={
                <DefaultRoute
                  kind={kind}
                  live={live}
                  profiles={profiles}
                  lcppBinding={conns?.lcpp?.binding}
                  connectionsKnown={!!conns && (!bedrock || profiles !== null)}
                />
              }
            />
          )}
          {cli.agents === false && <p className="muted ds-note">{tr("agents.rtk_unsupported")}</p>}
        </>
      )}
    </div>
  );
}
