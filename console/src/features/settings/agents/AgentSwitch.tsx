import { useT } from "../../../lib/i18n/index.ts";
import { getSettings, setSetting, setSettings, useSettings } from "../../../lib/settings.ts";
import { Choice, OnOff } from "../parts/controls.tsx";
import { SettingRow } from "../parts/cardSettings.tsx";
import type { CardKind } from "./agentPages.ts";

interface SwitchProps {
  kind: CardKind;
  /** Called when the switch is turned either way, so the page asks the Agent what is shown now. */
  onToggled: () => void;
}

function SharedSwitch({ kind, onToggled }: SwitchProps) {
  const tr = useT();
  const s = useSettings();
  return (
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
  );
}

/** llama.cpp has a preference of its own, which the Agent enforces the same way. */
function LcppSwitch({ onToggled }: SwitchProps) {
  const tr = useT();
  const s = useSettings();
  return (
    <>
      <SettingRow data-settings-item="agents.lcpp.enabled" label={tr("agents.lcpp_enabled")}>
        <Choice
          value={s.lcppEnabled ? "on" : "off"}
          options={[
            ["off", tr("agents.lcpp_enabled_off")],
            ["on", tr("agents.lcpp_enabled_on")],
          ]}
          onChange={(v) => {
            setSetting("lcppEnabled", v === "on");
            onToggled();
          }}
        />
      </SettingRow>
      <p className="ps-note">{tr(s.lcppEnabled ? "agents.lcpp_enabled_note_on" : "agents.lcpp_enabled_note_off")}</p>
    </>
  );
}

const OWN_PREFERENCE: ReadonlySet<CardKind> = new Set(["lcpp"]);

/** Whether the member uses the agent at all. */
export function AgentSwitch(props: SwitchProps) {
  return <div className="agent-switch">{OWN_PREFERENCE.has(props.kind) ? <LcppSwitch {...props} /> : <SharedSwitch {...props} />}</div>;
}
