import { useEffect, useState, type ReactNode } from "react";
import { useT } from "../../../lib/i18n/index.ts";
import { useEnginesStore } from "../../engines/store.ts";
import { useModelRouteProfiles } from "../../repos/bedrockProfiles.ts";
import type { ProviderConn } from "../../../types/session.ts";
import type { AgentAccess } from "../agents/agentAccess.ts";
import { CardNote } from "../parts/providerCard.tsx";
import { AgyCard } from "./AgyCard.tsx";
import { CARD_ROUTES, KEY_CARDS, KNOWN_ENVS, keyCardOf, keyRouteOf } from "./cardTables.ts";
import { ClaudeCard } from "./ClaudeCard.tsx";
import { CodexCard } from "./CodexCard.tsx";
import { CopilotCard } from "./CopilotCard.tsx";
import { getPiLoginStatus, type PiLoginStatus } from "./credentialsApi.ts";
import { CursorCard, GrokCard } from "./CursorCard.tsx";
import { KiroCard } from "./KiroCard.tsx";
import { LcppCard } from "./LcppCard.tsx";
import { allowedRoutesOf } from "./memberCatalog.ts";
import { MuseCard } from "./MuseCard.tsx";
import { OpencodeCard } from "./OpencodeCard.tsx";
import { PiChatGPTCard } from "./PiChatGPTCard.tsx";
import { ProviderKeyCard } from "./ProviderKeyCard.tsx";
import { BedrockCard, EngineCard } from "./ReadOnlyCards.tsx";
import { CREDENTIAL_USE, usableBy, usableByLine } from "./usableBy.ts";

/** What the page knows that opencode's own card cannot see: the direct provider keys and the engine
 *  that make its "own" route usable. */
interface OwnRoute {
  directKeys: string[];
  engine: boolean;
}

// One card per GET /connections entry. A map rather than a switch, so the kind names stay data.
const CARDS: Record<string, (st: ProviderConn | undefined, reload: () => void, allowed: Set<string>, own: OwnRoute) => ReactNode> = {
  claude: (st, reload) => <ClaudeCard running st={st} reload={reload} />,
  codex: (st, reload, allowed) => <CodexCard running st={st} reload={reload} allowed={allowed} />,
  cursor: (st, reload) => <CursorCard running st={st} reload={reload} />,
  grok: (st, reload) => <GrokCard running st={st} reload={reload} />,
  copilot: (st) => <CopilotCard running st={st} />,
  kiro: (st, reload) => <KiroCard running st={st} reload={reload} />,
  agy: (st, reload) => <AgyCard running st={st} reload={reload} />,
  opencode: (st, reload, allowed, own) => (
    <OpencodeCard running st={st} reload={reload} allowed={allowed} directKeys={own.directKeys} engine={own.engine} />
  ),
  lcpp: (st, reload, allowed) => <LcppCard running st={st} reload={reload} endpointAllowed={allowed.has("member-llamacpp")} />,
  muse: (st, reload, allowed) => <MuseCard running st={st} reload={reload} allowed={allowed} />,
};

/**
 * useCredentialCards draws the cards named in `ids`: null for one that is not to be drawn.
 *
 * A credential the policy forbids is not shown (ADR 0138 D10a, D14a): GET /connections has no entry
 * for a kind the policy forbids altogether, or one the member switched off, and the catalogue names
 * the routes that are allowed. While either is unknown (stopped, still checking, failed) no card is
 * drawn at all, rather than every card.
 */
export function useCredentialCards(access: AgentAccess, ids: readonly string[]): (id: string) => ReactNode {
  const tr = useT();
  const { conns, catalog, identity, answered } = access;
  const kinds = catalog.kinds;
  const known = access.connsPhase === "ok" && kinds !== null;
  const allowedFor = (k: string) => allowedRoutesOf(kinds?.get(k));
  // A stored or removed credential can change what the policy allows (a member endpoint on an
  // approved host makes member-llamacpp usable), so a card's reload asks for both answers again.
  const reload = () => void access.refresh();

  const piLoginAllowed = known && ids.includes("pi") && allowedFor("pi").has("chatgpt-subscription");
  const [piLogin, setPiLogin] = useState<{ identity: string; status: PiLoginStatus | null } | null>(null);
  useEffect(() => {
    if (!piLoginAllowed) {
      setPiLogin(null);
      return;
    }
    let active = true;
    void getPiLoginStatus().then((status) => {
      if (active) setPiLogin({ identity, status: status && !status.error ? status : null });
    }).catch(() => {
      if (active) setPiLogin({ identity, status: null });
    });
    return () => { active = false; };
  }, [piLoginAllowed, identity, answered]);

  // The stored provider keys, by name only: their own entry, which a hidden opencode does not take
  // away (an Agent older than it: opencode's entry, without the opencode.ai key).
  const conn = conns as Record<string, { envs?: string[] } | undefined> | null;
  const storedKeys = (conn?.provider_keys?.envs ?? conn?.opencode?.envs ?? []).filter((e) => e !== "OPENCODE_API_KEY");
  // What makes opencode's "own" route usable, judged by the routes the policy allows opencode itself
  // (a key another harness may use but opencode may not does not count).
  const opencodeAllowed = allowedFor("opencode");
  const engineAllowed = ids.includes("opencode") && opencodeAllowed.has("af-engine-llm");
  const engineRows = useEnginesStore((s) => s.rows);
  const refreshEngines = useEnginesStore((s) => s.refresh);
  useEffect(() => {
    if (engineAllowed && engineRows === null) void refreshEngines();
  }, [engineAllowed, engineRows, refreshEngines]);
  const own: OwnRoute = {
    directKeys: storedKeys.filter((e) => opencodeAllowed.has(keyRouteOf(e))),
    engine: engineAllowed && (engineRows ?? []).some((r) => r.api === "chat"),
  };
  const bedrockShown = ids.includes("amazon-bedrock") && usableBy(CREDENTIAL_USE["amazon-bedrock"], kinds).length > 0;
  const profiles = useModelRouteProfiles(known && bedrockShown, identity);

  const keyCard = (id: string): ReactNode => {
    const { name, presets: all } = KEY_CARDS[id];
    // The routes the harnesses able to take the key may run on now.
    const routes = new Set(usableBy(CREDENTIAL_USE[id], kinds).flatMap((k) => [...allowedFor(k)]));
    const presets = all.filter((p) => routes.has(p.route));
    // A stored key is listed only while its route is allowed to a harness that takes it.
    const stored = storedKeys.filter((e) => keyCardOf(e) === id && routes.has(keyRouteOf(e)));
    if (presets.length === 0 && stored.length === 0) return null;
    return (
      <ProviderKeyCard
        id={id}
        name={tr(name as Parameters<typeof tr>[0])}
        presets={presets.map((p) => (p.env ? p : { ...p, label: tr("agents.oc_custom") }))}
        stored={stored}
        ownsEnv={(env) => !KNOWN_ENVS.has(env)}
        reload={reload}
        restartPending={!!(conns?.opencode as { restart_required?: boolean } | undefined)?.restart_required}
      />
    );
  };
  const signInCard = (id: string): ReactNode => {
    const st = conn?.[id] as ProviderConn | undefined;
    if (!st || !CARDS[id]) return null;
    const allowed = allowedFor(id);
    // A per-connection route the policy allows only on an approved host (the member's llama.cpp
    // endpoint) is offered for entry before any connection is stored there.
    if (!CARD_ROUTES[id].some((r) => allowed.has(r) || catalog.addable.has(r))) return null;
    return CARDS[id](st, reload, allowed, own);
  };
  const piStatus = piLoginAllowed && piLogin?.identity === identity ? piLogin.status : null;
  const others: Record<string, () => ReactNode> = {
    pi: () => (piStatus?.supported ? <PiChatGPTCard connected={piStatus.connected} reload={reload} /> : null),
    "amazon-bedrock": () => (bedrockShown && profiles !== null ? <BedrockCard profiles={profiles} /> : null),
    "af-engine": () => (usableBy(CREDENTIAL_USE["af-engine"], kinds).length > 0 ? <EngineCard /> : null),
  };

  return (id) => {
    if (!known) return null;
    const node = KEY_CARDS[id] ? keyCard(id) : others[id] ? others[id]() : signInCard(id);
    return node && (
      <CardNote.Provider key={id} value={usableByLine(tr, CREDENTIAL_USE[id], usableBy(CREDENTIAL_USE[id], kinds))}>
        {node}
      </CardNote.Provider>
    );
  };
}
