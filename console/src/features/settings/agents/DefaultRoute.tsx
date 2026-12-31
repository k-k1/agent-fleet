import { useT } from "../../../lib/i18n/index.ts";
import { agentLaunchDefault, getSettings, setSettings, useSettings } from "../../../lib/settings.ts";
import { agentOf } from "../../../agents/registry.ts";
import { Select } from "../parts/controls.tsx";
import { SettingRow } from "../parts/cardSettings.tsx";
import type { ModelRouteProfile } from "../../repos/bedrockProfiles.ts";
import { choiceKey, routeChoices } from "./routeChoices.ts";
import type { LiveKind } from "../credentials/memberCatalog.ts";

const SAVED_DEFAULT = "saved-default";

/** DefaultRoute is the agent's default route (ADR 0138 D11b). It offers what the live catalogue has, so
 *  it names only what the policy allows (D10a). */
export function DefaultRoute({
  kind,
  live,
  profiles,
  lcppBinding,
  connectionsKnown = true,
}: {
  kind: string;
  live: LiveKind | undefined;
  profiles: ModelRouteProfile[] | null;
  lcppBinding?: string;
  /** Whether the member's connections (marked profiles, the llama.cpp binding) have been read: until
   *  then a saved default that names one is not called unusable. */
  connectionsKnown?: boolean;
}) {
  const tr = useT();
  const s = useSettings();
  const routeLabel = (r: string) => tr(("cred.route." + r) as Parameters<typeof tr>[0]);
  const choices = routeChoices(live, routeLabel, profiles, lcppBinding);
  const saved = s.agentLaunchDefaults[kind]?.route;
  const savedKey = saved ? choiceKey(saved) : "";
  const savedMatches = choices.some((c) => choiceKey(c) === savedKey);
  // For route-scoped models the launch catalogue, rather than the member catalogue, identifies
  // the ChatGPT registration that supplied the models.
  const savedScopedLogin = agentOf(kind).routeScopedModels && saved?.route === "chatgpt-subscription" && !!saved.connection
    && choices.some((c) => c.route === saved.route);
  const savedUsable = !saved || savedMatches || (!connectionsKnown && !!saved.connection);
  const defaultNote = savedScopedLogin ? "agents.default_route_check_connection"
    : savedUsable ? "agents.default_route_note" : "agents.default_route_unusable";
  const options: [string, string][] = [["", tr("agents.default_route_none")]];
  if (saved && !savedMatches) {
    options.push([SAVED_DEFAULT, savedScopedLogin
      ? tr("agents.default_route_saved_connection", { route: routeLabel(saved.route) })
      : tr("agents.default_route_saved")]);
  }
  for (const choice of choices) options.push([choiceKey(choice), choice.label]);
  const setRoute = (key: string) => {
    const pick = choices.find((c) => choiceKey(c) === key);
    if (key && !pick) return;
    const settings = getSettings();
    const row = { ...agentLaunchDefault(settings, kind) };
    if (pick) row.route = pick.connection ? { route: pick.route, connection: pick.connection } : { route: pick.route };
    else delete row.route;
    setSettings({ agentLaunchDefaults: { ...settings.agentLaunchDefaults, [kind]: row } });
  };

  if (choices.length === 0 && !saved) return null;
  return (
    <>
      <SettingRow data-settings-item={`agents.${kind}.route`} label={tr("agents.default_route")}>
        <Select
          value={saved && !savedMatches ? SAVED_DEFAULT : savedKey}
          options={options}
          onChange={(v: string) => setRoute(v)}
        />
      </SettingRow>
      <p className="ps-note">{tr(defaultNote)}</p>
    </>
  );
}
