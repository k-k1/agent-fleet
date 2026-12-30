import { useT } from "../../../lib/i18n/index.ts";
import { agentLaunchDefault, getSettings, setSettings, useSettings } from "../../../lib/settings.ts";
import { agentOf } from "../../../agents/registry.ts";
import { OnOff, Select } from "../parts/controls.tsx";
import { SettingRow } from "../parts/cardSettings.tsx";
import { useSettingsUI } from "../store.ts";
import type { ModelRouteProfile } from "../../repos/bedrockProfiles.ts";
import { choiceKey, routeChoices } from "./routeChoices.ts";
import type { LiveKind } from "../credentials/memberCatalog.ts";
import { exhaustedRoutes } from "../../../agents/launchAccess.ts";
import { UsedUpKindHints } from "../../repos/UsedUpKindHints.tsx";

// The rows every harness card on the Agents page opens with (ADR 0138 D16): the member's on/off
// for the harness, its default route, and "Runs on". All of them read the live catalogue, so they
// name only what the policy allows (D10a).

const SAVED_DEFAULT = "saved-default";

export function HarnessHead({
  kind,
  live,
  profiles,
  lcppBinding,
  connectionsKnown = true,
  ownSwitch,
  onToggled,
}: {
  kind: string;
  live: LiveKind | undefined;
  profiles: ModelRouteProfile[] | null;
  lcppBinding?: string;
  /** The harness has an on/off of its own (llama.cpp's lcppEnabled), drawn by its card. */
  ownSwitch?: boolean;
  /** Whether the member's connections (marked profiles, the llama.cpp binding) have been read: until
   *  then a saved default that names one is not called unusable. */
  connectionsKnown?: boolean;
  /** Called when the switch is turned either way, so the page asks the Agent what is shown now. */
  onToggled: () => void;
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
  const usable = live?.usableRoutes;
  // Nothing to run on only until a budget resets: "nothing is set up" would send the member to add
  // a credential they do not lack.
  const usedUp = usable?.length === 0 ? exhaustedRoutes(live).slice(0, 1) : [];

  const setRoute = (key: string) => {
    const pick = choices.find((c) => choiceKey(c) === key);
    if (key && !pick) return;
    const settings = getSettings();
    const row = { ...agentLaunchDefault(settings, kind) };
    if (pick) row.route = pick.connection ? { route: pick.route, connection: pick.connection } : { route: pick.route };
    else delete row.route;
    setSettings({ agentLaunchDefaults: { ...settings.agentLaunchDefaults, [kind]: row } });
  };

  return (
    <div className="p-body harness-head">
      {!ownSwitch && (
        <>
          <SettingRow data-settings-item={`agents.${kind}.enabled`} label={tr("agents.enabled")}>
            <OnOff
              value={s.agentEnabled[kind] !== false}
              onChange={(v) => {
                const next = { ...getSettings().agentEnabled };
                if (v) delete next[kind];
                else next[kind] = false;
                setSettings({ agentEnabled: next });
                onToggled();
              }}
            />
          </SettingRow>
          <p className="ps-note">{tr("agents.enabled_note")}</p>
        </>
      )}
      {(choices.length > 0 || saved) && (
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
      )}
      {usedUp.length > 0 ? (
        <UsedUpKindHints usedUp={usedUp.map((route) => ({ kind, route }))} />
      ) : (
        <p className="ps-note harness-runs-on">
          {usable && usable.length > 0
            ? `${tr("agents.runs_on")} ${usable.map(routeLabel).join(", ")}`
            : tr("agents.runs_on_none")}{" "}
          <button type="button" className="linklike" onClick={() => useSettingsUI.getState().openSettings("credentials")}>
            {tr("agents.runs_on_link")}
          </button>
        </p>
      )}
    </div>
  );
}
