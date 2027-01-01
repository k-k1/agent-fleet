// The credential cards of Settings > Agents, as data: which routes each stores a credential for, and
// the provider keys. The cards themselves are credentialCards.tsx.
import type { KeyPreset } from "./ProviderKeyCard.tsx";

/** The routes each sign-in card stores a credential for (ADR 0138). A card is drawn only when the
 *  policy allows at least one of them; a card holding several (codex, muse, opencode) also hides each
 *  control whose route is forbidden. Claude's card is the subscription sign-in alone: the Anthropic
 *  API key lives on opencode's slot. */
export const CARD_ROUTES: Record<string, string[]> = {
  claude: ["anthropic-subscription"],
  codex: ["chatgpt-subscription", "openai-api"],
  cursor: ["cursor-login"],
  grok: ["cursor-login"],
  copilot: ["copilot-login"],
  kiro: ["kiro-login"],
  agy: ["agy-login"],
  opencode: [
    "anthropic-api", "openai-api", "openrouter-api", "gemini-api", "sakana-api", "custom-api",
    "opencode-account", "opencode-go", "opencode-zen",
  ],
  lcpp: ["member-llamacpp"],
  muse: ["muse-login", "meta-api"],
};

/** The provider-key cards, by card id: the keys of the store opencode serves from, shown under
 *  the provider that is paid (ADR 0138 decision 3a). A stored key's card is the one whose preset names
 *  its env; any other name is a custom key under "provider-keys", which only opencode reads. */
export const KEY_CARDS: Record<string, { name: string; presets: KeyPreset[] }> = {
  anthropic: {
    name: "cred.card_anthropic_key",
    presets: [{ id: "anthropic", label: "Anthropic", env: "ANTHROPIC_API_KEY", route: "anthropic-api", issueUrl: "https://console.anthropic.com/settings/keys" }],
  },
  openai: {
    name: "cred.card_openai_key",
    presets: [{ id: "openai", label: "OpenAI", env: "OPENAI_API_KEY", route: "openai-api", issueUrl: "https://platform.openai.com/api-keys" }],
  },
  google: {
    name: "cred.card_gemini_key",
    presets: [{ id: "google", label: "Google Gemini", env: "GEMINI_API_KEY", route: "gemini-api", issueUrl: "https://aistudio.google.com/apikey" }],
  },
  "provider-keys": {
    name: "cred.card_other_keys",
    presets: [
      { id: "openrouter", label: "OpenRouter", env: "OPENROUTER_API_KEY", route: "openrouter-api", issueUrl: "https://openrouter.ai/keys" },
      { id: "sakana", label: "Sakana AI", env: "SAKANA_API_KEY", route: "sakana-api", issueUrl: "https://console.sakana.ai/api-keys" },
      { id: "custom", label: "", env: "", route: "custom-api" },
    ],
  },
};

const PRESETS = Object.values(KEY_CARDS).flatMap((c) => c.presets);
/** Names with a card of their own, which a custom key may not take. */
export const KNOWN_ENVS: ReadonlySet<string> = new Set([...PRESETS.map((p) => p.env).filter(Boolean), "OPENCODE_API_KEY"]);
/** The card a stored key's env name belongs to. */
export const keyCardOf = (env: string): string =>
  Object.entries(KEY_CARDS).find(([, c]) => c.presets.some((p) => p.env === env))?.[0] ?? "provider-keys";
/** The stored provider keys, by name only: their own entry, which a hidden opencode does not take away. An
 *  Agent older than it names them on opencode's entry, with the opencode.ai key, and a policy can hide that
 *  one: with neither entry there is no answer about them, which is null. */
export function storedKeysOf(conns: object | null): string[] | null {
  const c = conns as Record<string, { envs?: string[] } | undefined> | null;
  if (!c?.provider_keys && !c?.opencode) return null;
  return (c.provider_keys?.envs ?? c.opencode?.envs ?? []).filter((e) => e !== "OPENCODE_API_KEY");
}
/** The route a stored key opens, by its env name. */
export const keyRouteOf = (env: string): string => PRESETS.find((p) => p.env === env)?.route ?? "custom-api";
