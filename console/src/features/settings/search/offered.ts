// Which items of the list this member's role and deployment have, for the search. A page draws an
// item or leaves it out on an answer of its own; this asks the same answers, with the same GETs, and
// leaves an item out only on a definite "no". Unknown means offered: opening the result then says
// why the item is not there (parts/useSettingsItemLink.ts).
//
// What the member can change is not judged here: another switch, a stopped workspace, a list that
// is still empty. The agent policy is answered by the Agent alone, so it applies only while the
// workspace runs.
import { useEffect, useState } from "react";
import { assistantChatOffered, chatOffered, type LiveKinds } from "../../../agents/launchAccess.ts";
import { useTenantStore } from "../../../core/store/tenant.ts";
import { useWorkspaceStore } from "../../../core/store/workspace.ts";
import { useSettings } from "../../../lib/settings.ts";
import type { Settings } from "../../../lib/settings/prefs.ts";
import { loadTtsStatus, voicevoxAvailable } from "../../chat/ttsStatus.ts";
import { probePushKey } from "../../push/pushApi.ts";
import { getWsSettings, isOk } from "../api.ts";
import { getGitOAuthAvailability, listMcpOAuthGrants } from "../connect/connectApi.ts";
import { isNotServed } from "../connect/sshServed.ts";
import { isNamed, listed, pageOffer } from "../agents/agentAccess.ts";
import { isCatalogPage } from "../agents/agentPages.ts";
import { CARD_ROUTES, KEY_CARDS } from "../credentials/cardTables.ts";
import { getHostUpdateStatus } from "../hostUpdate.ts";
import { allowedRoutesOf, useMemberCatalog, type MemberCatalog } from "../credentials/memberCatalog.ts";
import { CREDENTIAL_USE, usableBy } from "../credentials/usableBy.ts";
import { settingsItemOf } from "../items/link.ts";
import type { SettingsItem } from "../items/types.ts";
import { getCatalogInfo } from "../mcp/mcpCatalogApi.ts";
import { useConnections } from "../parts/useConnections.ts";
import { lastTenantSlug } from "../store.ts";
import { getWorkspaceSizing } from "../workspace/workspaceApi.ts";
import { useOrgOffered } from "./offeredOrg.ts";
import { isOrgItemOffered, isOrgPageOffered, tenantToOpen } from "./orgGates.ts";
import type { Offered, SearchHit } from "./search.ts";

/** What the deployment and the tenant answered; a missing field is not known. */
export interface Facts {
  voicevox?: boolean;
  push?: boolean;
  boost?: boolean;
  hostUpdate?: boolean;
  connectedApps?: boolean;
  mcpCatalog?: boolean;
  teamsApp?: boolean;
  agentUpdate?: boolean;
  signinStart?: boolean;
  devIdp?: boolean;
}

export interface OfferedBy {
  facts: Facts;
  /** The member's agent catalogue; null while there is none. */
  catalog: Pick<MemberCatalog, "kinds" | "addable"> | null;
  severalTenants: boolean;
  /** Agents the member switched off. The catalogue leaves them out as it does forbidden ones, and
   *  a result for one still leads to the page that turns it on again. */
  off: (kind: string) => boolean;
  teamsConnected: boolean;
}

/** By the switch the agent's own entry writes: one key for most, a key of its own for some. */
export const offByOwn = (s: Settings) => (kind: string) => {
  const key = settingsItemOf(`agents.${kind}.enabled`)?.keys?.[0];
  if (!key) return false;
  return key === "agentEnabled" ? s.agentEnabled[kind] === false : s[key] === false;
};

/** The routes a sign-in card stores a credential for, the one outside that list too. */
const SIGN_IN_ROUTES: Record<string, string[]> = { ...CARD_ROUTES, pi: ["chatgpt-subscription"] };

function agentAllows(item: SettingsItem, by: OfferedBy): boolean {
  const kinds: LiveKinds | null | undefined = by.catalog?.kinds;
  if (!kinds) return true;
  const [section, second, third] = item.id.split(".");
  if (section === "agents") {
    return by.off(second) || listed(second, by.catalog!.kinds);
  }
  if ((section === "assistant" && second === "model") || (section === "aiassist" && (second === "short-model" || second === "prose-model"))) {
    // No off-switch exception for assistant chats: a switched-off kind has no catalogue entry, so
    // it cannot be told from one that switching on would not bring a row back for.
    if (section === "assistant") return assistantChatOffered(third, kinds);
    return by.off(third) || chatOffered(third, kinds);
  }
  if (section !== "credentials") return true;
  const takers = (id: string) => usableBy(CREDENTIAL_USE[id], kinds as Map<string, never>);
  const keys = KEY_CARDS[second];
  if (keys) {
    const routes = new Set(takers(second).flatMap((k) => [...allowedRoutesOf(kinds.get(k))]));
    return keys.presets.some((p) => routes.has(p.route));
  }
  if (second === "amazon-bedrock" || second === "af-engine") return takers(second).length > 0;
  const card = SIGN_IN_ROUTES[second];
  if (!card) return true;
  const allowed = allowedRoutesOf(kinds.get(second));
  return by.off(second) || card.some((r) => allowed.has(r) || by.catalog!.addable.has(r));
}

export function isOffered(item: SettingsItem, by: OfferedBy): boolean {
  const { facts } = by;
  const id = item.id;
  if (item.requires === "VOICEVOX" && facts.voicevox === false) return false;
  if (id.startsWith("notifications.push.") && facts.push === false) return false;
  if (id === "display.per-tenant") return by.severalTenants;
  if (id === "machine.boost") return facts.boost !== false;
  if (id === "env.update") return facts.hostUpdate !== false;
  if (id === "env.agent-update") return facts.agentUpdate !== false;
  if (id === "env.start-at-sign-in") return facts.signinStart !== false;
  if (id === "preview.dev-idp" || id === "preview.personas") return facts.devIdp !== false;
  if (id === "tokens.apps") return facts.connectedApps !== false;
  if (id === "mcp.catalog") return facts.mcpCatalog !== false;
  if (id === "chat.teams") return by.teamsConnected || facts.teamsApp !== false;
  return agentAllows(item, by);
}

/** Asks each fact once; `note` gets the ones that answered. */
export function loadFacts(note: (f: Facts) => void): void {
  const ignore = () => {};
  loadTtsStatus()
    .then((st) => {
      const v = voicevoxAvailable(st);
      if (v !== null) note({ voicevox: v });
    })
    .catch(ignore);
  probePushKey().then((key) => note({ push: key !== null }), ignore);
  getWorkspaceSizing().then((d) => {
    if (d && isOk(d)) note({ boost: !!d.supported });
  }, ignore);
  // Native only: elsewhere the route does not exist.
  hostUpdateServed().then((v) => v !== undefined && note({ hostUpdate: v }), ignore);
  listMcpOAuthGrants().then((d) => {
    if (d && isOk(d)) note({ connectedApps: !!d.enabled });
  }, ignore);
  getCatalogInfo().then((d) => {
    if (d && isOk(d)) note({ mcpCatalog: !!d.enabled });
  }, ignore);
  getGitOAuthAvailability().then((d) => {
    if (isOk(d)) note({ teamsApp: d.teams?.configured === true });
  }, ignore);
  getWsSettings().then((d) => {
    if (isOk(d)) note({ agentUpdate: !!d.allowAgentUpdate, signinStart: !!d.allowSigninStart, devIdp: !!d.devIdpAvailable });
  }, ignore);
}

async function hostUpdateServed(): Promise<boolean | undefined> {
  const res = await getHostUpdateStatus();
  if (isNotServed(res)) return false;
  return res && !res.error ? true : undefined;
}

/** What the search may show, and the tenant a result opens in ("" = the one last used). `hasPage`
 *  says which pages the rail of the personal settings has, and `cost` whether the deployment has a
 *  cost page (undefined = not known). `wanted` turns true when the search is first used: until then
 *  nothing is asked. */
export function useOffered(
  wanted: boolean,
  hasPage: (key: string) => boolean,
  cost: boolean | undefined,
): Offered & { tenantOf: (hit: SearchHit) => string } {
  const [facts, setFacts] = useState<Facts>({});
  const identity = useTenantStore((s) => `${s.tenant}|${s.identityRev}`);
  useEffect(() => {
    if (!wanted) return;
    let live = true;
    // Another tenant or member: nothing of the previous one's answers holds.
    setFacts({});
    loadFacts((f) => live && setFacts((cur) => ({ ...cur, ...f })));
    return () => {
      live = false;
    };
  }, [wanted, identity]);
  const running = useWorkspaceStore((s) => s.state) === "running";
  const catalog = useMemberCatalog(wanted && running);
  const severalTenants = useTenantStore((s) => s.showPicker);
  const settings = useSettings();
  const { conns } = useConnections();
  const teams = conns?.teams as { connected?: boolean; pending?: unknown } | undefined;
  // One the member switched off and the policy forbids anyway is hidden by the policy, and is not
  // named (ADR 0138 D10a). An older Agent says only that some are off, so none of them is offered.
  const mine = offByOwn(settings);
  const off = (kind: string) => mine(kind) && (!catalog.kinds || catalog.off.has(kind));
  const hasCatalogPage = (key: string) => !isCatalogPage(key) || off(key) || pageOffer(key, catalog) !== "absent";
  const by: OfferedBy = { facts, catalog, severalTenants, off, teamsConnected: !!(teams?.connected || teams?.pending) };
  const org = useOrgOffered(wanted, cost, facts.push);
  return {
    page: (section, scope) => (scope ? isOrgPageOffered(scope, section.key, org) : hasPage(section.key) && hasCatalogPage(section.key)),
    // The page of an agent or a provider is its name alone, which waits for the catalogue as the rail does. Its settings are
    // found before that, and opening one says what it waits for.
    pageHit: (section, scope) => !!scope || !isCatalogPage(section.key) || isNamed(section.key, catalog),
    item: (item) => ("scope" in item ? isOrgItemOffered(item, org) : isOffered(item, by)),
    tenantOf: (hit) => (hit.scope === "tenant" ? tenantToOpen(hit.section.key, org.facts, lastTenantSlug()) : ""),
  };
}
