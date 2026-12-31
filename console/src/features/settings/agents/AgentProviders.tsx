import { useT, type MsgKey } from "../../../lib/i18n/index.ts";
import { exhaustedRoutes } from "../../../agents/launchAccess.ts";
import { Button } from "../../../ui/Button.tsx";
import { UsedUpKindHints } from "../../repos/UsedUpKindHints.tsx";
import { KEY_CARDS, SHARED_CARDS } from "../credentials/cardTables.ts";
import { allowedRoutesOf, type LiveKind } from "../credentials/memberCatalog.ts";
import { CREDENTIAL_USE } from "../credentials/usableBy.ts";
import { useSettingsUI } from "../store.ts";
import { AgentStateLabel } from "./AgentStateLabel.tsx";

type Payer = "subscription" | "metered" | "aws" | "own-server" | "provided";

/** Who is paid for a route, and how. One missing here is shown without a label. */
const PAYER: Record<string, Payer> = {
  "anthropic-subscription": "subscription",
  "chatgpt-subscription": "subscription",
  "cursor-login": "subscription",
  "copilot-login": "subscription",
  "kiro-login": "subscription",
  "agy-login": "subscription",
  "muse-login": "subscription",
  "opencode-go": "subscription",
  "opencode-account": "metered",
  "opencode-zen": "metered",
  "anthropic-api": "metered",
  "openai-api": "metered",
  "gemini-api": "metered",
  "openrouter-api": "metered",
  "sakana-api": "metered",
  "custom-api": "metered",
  "meta-api": "metered",
  bedrock: "aws",
  "bedrock-tenant": "provided",
  "bedrock-deployment": "provided",
  "af-engine-llm": "provided",
  "member-llamacpp": "own-server",
};
const PAYER_LABEL = {
  subscription: "agentpage.payer_subscription",
  metered: "agentpage.payer_metered",
  aws: "agentpage.payer_aws",
  "own-server": "agentpage.payer_own_server",
  provided: "agentpage.payer_provided",
} as const satisfies Record<Payer, MsgKey>;

const SHARED_NAME: Record<string, MsgKey> = { "af-engine": "cred.engine_name" };

/** The shared provider's card a route's credential is on, when the agent does not keep its own copy
 *  (Codex and its OpenAI key). */
const sharedCardOf = (kind: string, route: string) =>
  SHARED_CARDS.find((id) => CREDENTIAL_USE[id].kinds.includes(kind) && CREDENTIAL_USE[id].routes.includes(route));

/** The providers an agent can run on, out of the live catalogue: one the policy forbids is not named
 *  (ADR 0138 D10a). `signIn` says that the page shows the agent's own sign-in, which then says all there
 *  is to say of a single provider. */
export function AgentProviders({ kind, live, signIn }: { kind: string; live: LiveKind | undefined; signIn: boolean }) {
  const tr = useT();
  const usedUp = exhaustedRoutes(live);
  const usable = live?.usableRoutes;
  const rows = [...new Set([...allowedRoutesOf(live), ...usedUp.map((p) => p.route)])]
    .map((route) => ({ route, shared: sharedCardOf(kind, route) }))
    // The agent's own first; the order is otherwise the catalogue's.
    .sort((a, b) => Number(!!a.shared) - Number(!!b.shared));
  if (rows.length === 0 || (rows.length === 1 && signIn && !usedUp.length)) return null;
  const nameOf = (id: string) => {
    const key = (KEY_CARDS[id]?.name as MsgKey | undefined) ?? SHARED_NAME[id];
    return key ? tr(key) : "Amazon Bedrock";
  };
  return (
    <section className="ds-group">
      <h4 className="ds-title">{tr("agentpage.providers")}</h4>
      <ul className="agent-providers">
        {rows.map(({ route, shared }) => (
          <li key={route} data-provider-route={route}>
            <span className="agent-provider-name">
              {tr(("cred.route." + route) as MsgKey)}
              {PAYER[route] && <span className={`agent-payer agent-payer--${PAYER[route]}`}>{tr(PAYER_LABEL[PAYER[route]])}</span>}
            </span>
            {usedUp.some((p) => p.route === route) ? (
              <AgentStateLabel state="used-up" />
            ) : (
              usable && <AgentStateLabel state={usable.includes(route) ? "usable" : "none"} />
            )}
            {shared && (
              <Button onClick={() => useSettingsUI.getState().openSettings("credentials", { target: shared })}>
                {tr("agentpage.open", { name: nameOf(shared) })}
              </Button>
            )}
          </li>
        ))}
      </ul>
      {usable?.length === 0 && usedUp.length > 0 && <UsedUpKindHints usedUp={usedUp.slice(0, 1).map((route) => ({ kind, route }))} />}
    </section>
  );
}
