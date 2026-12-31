import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import type { ReactNode } from "react";
import { useContext, useState } from "react";
import { ConnChecking } from "../parts/providerCard.tsx";
import { Button } from "../../../ui/Button.tsx";
import { ModelPicker } from "../../../ui/ModelPicker.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { agentLaunchDefault, useSettings, setSettings, streamReplies, ASSISTANT_RECOMMENDED_MODEL, CLAUDE_MODELS, type StreamRepliesMode } from "../../../lib/settings.ts";
import { requiresConcreteModel, useEffortOptions, useModelOptions, type ModelOption } from "../../../lib/agentModels.ts";
import { modelMatchesHidden } from "../../../lib/modelDeny.ts";
import { CLAUDE_CUSTOM_MODEL_PLACEHOLDER } from "./modelFallbacks.ts";
import { forgetHiddenRepoModels } from "../../../lib/repoLast.ts";
import type { SessionKind } from "../../../agents/kindTable.ts";
import { agentOf, nonPlanModeLabel } from "../../../agents/registry.ts";
import { Choice, OnOff, Select } from "../parts/controls.tsx";
import { SettingRow, SettingsDisclosure } from "../parts/cardSettings.tsx";
import { useReportDirty } from "../parts/dirtyScope.tsx";

export { SettingRow };

/** A paste-a-code sign-in in flight (claude / agy): the page to open and the flow to complete. */
export type LoginFlow = { url: string; flow_id: string };

/** A device-code sign-in in flight: adds the status line, plus the code (`user_code`; opencode
 *  keeps it in `code`) and opencode's `instructions` when the provider sends them. */
// ended: the flow is over (expired, failed) and nothing is being waited for.
export type DeviceFlow = LoginFlow & { status: string; user_code?: string; code?: string; instructions?: string; ended?: boolean };

// CardSettings: the per-agent behavior-settings disclosure. Its body is the client launch
// defaults (always usable) + any container-backed toggles the card passes.
export function CardSettings({ kind, children }: { kind: string; children?: ReactNode }) {
  const tr = useT();
  const holds = (item: string) => item.startsWith(`agents.${kind}.`) && !ABOVE_THE_FOLD.some((name) => item === `agents.${kind}.${name}`);
  return (
    <SettingsDisclosure label={tr("agents.behavior")} holds={holds}>
      {children}
    </SettingsDisclosure>
  );
}
/** The card's items that are drawn outside the disclosure. */
const ABOVE_THE_FOLD = ["enabled", "route", "install"];

// ThinkingRow: "expand thinking" (kind-scoped, off by default). The mirror renders its thinking
// blocks collapsed, so only people who always want to read them make expanded the default here.
// Only on the cards of backends that emit thinking (claude / codex / opencode); each kind is
// independent — claude's blocks are the short summaries it narrates work with between tool runs,
// which is a different reading habit from codex's reasoning dumps.
export function ThinkingRow({ kind }: { kind: string }) {
  const s = useSettings();
  const tr = useT();
  return (
    <>
      <SettingRow data-settings-item={`agents.${kind}.thinking`} label={tr("agents.expand_thinking")}>
        <OnOff
          value={s.expandThinking[kind] === true}
          onChange={(v) => setSettings({ expandThinking: { ...s.expandThinking, [kind]: v } })}
        />
      </SettingRow>
      <p className="ps-note">{tr("agents.expand_thinking_note")}</p>
    </>
  );
}

// StreamRepliesRow: "stream replies in the chat view" (kind-scoped; #1250, #1274). Off / line by
// line / typewriter, typewriter by default; a stored boolean from the on/off days reads through
// streamReplies(). Only on the cards of kinds whose Agent route sends the in-progress reply
// (claude).
export function StreamRepliesRow({ kind }: { kind: string }) {
  const s = useSettings();
  const tr = useT();
  const options: [StreamRepliesMode, string][] = [
    ["off", tr("common.off")],
    ["lines", tr("agents.stream_replies_lines")],
    ["typewriter", tr("agents.stream_replies_typewriter")],
  ];
  return (
    <>
      <SettingRow data-settings-item={`agents.${kind}.stream`} label={tr("agents.stream_replies")}>
        <Choice
          value={streamReplies(s, kind)}
          options={options}
          // Off is stored as the boolean it always was: an older Console reading the synced
          // prefs takes any non-false value as on, so the string "off" would turn its mirror
          // back on. streamReplies() reads both.
          onChange={(v: StreamRepliesMode) => setSettings({ streamReplies: { ...s.streamReplies, [kind]: v === "off" ? false : v } })}
        />
      </SettingRow>
      <p className="ps-note">{tr("agents.stream_replies_note")}</p>
    </>
  );
}

// The connection body shown while the workspace is stopped: launch defaults below stay
// reachable, but the auth flow (Agent-proxied) waits for start.
export function ConnPaused() {
  const tr = useT();
  const phase = useContext(ConnChecking);
  return <div className="p-desc muted">{phase === "checking" ? tr("conn.checking_note") : phase === "failed" ? tr("conn.check_failed_note") : tr("agents.conn_paused")}</div>;
}

// tooWideForSegments decides between the segmented control and a dropdown, for the model row
// and the effort row alike.
//
// `.choice-seg` is an inline-flex of `flex: 0 0 auto` buttons: its width is simply the sum of
// its labels, and what a row too narrow to hold it does is not clip — rendered headless with
// muse's real catalogue, the strip takes the whole row, wraps onto a second line and DRAWS OVER
// the row's own "Default model" label. Two independent ways to get there, and muse is the kind
// that found both: FOUR ids like `muse-spark-1.3-contributor` pass the long-standing count
// rule, and its NINE reasoning-effort values (the wire enum, `none` … `ultra`) pass the width
// one. Both numbers are thresholds rather than measurements, and both are deliberately
// generous: a dropdown where a segmented control would have fitted is a plainer row, a
// segmented control over its own label is a broken one.
function tooWideForSegments(options: ModelOption[]): boolean {
  return options.length > 8 || options.reduce((n, [, label]) => Math.max(n, label.length), 0) > 16;
}

// LaunchDefaults: the common, per-agent starting point. A repo's last-used values
// still win in the launch dialog, so these are useful global defaults without
// repeatedly overwriting deliberate per-repo choices.
export function LaunchDefaults({ kind }: { kind: Exclude<SessionKind, "shell" | "ssm"> }) {
  const s = useSettings();
  const tr = useT();
  const desc = agentOf(kind);
  const row = agentLaunchDefault(s, kind);
  const models = useModelOptions(kind) || [["", tr("common.default")]] as [string, string][];
  const efforts = useEffortOptions(kind, row.model, desc.launchEffortUsesSettings ? tr("agents.effort_unspecified") : undefined);
  const update = (patch: Partial<typeof row>) => {
    const next = { ...row, ...patch };
    setSettings({
      agentLaunchDefaults: { ...s.agentLaunchDefaults, [kind]: next },
      // Keep the legacy key in sync while older Console images may still read it.
      ...(kind === "claude" ? { defaultModel: next.model } : {}),
    });
  };
  // A kind whose CLI has no default of its own (lcpp) has no "default" entry in its catalog. With
  // nothing chosen the row says so, instead of a list showing its first model as if it were chosen.
  // It must not save one by itself: showing a setting never writes it, and a launch picks its own.
  const choices: ModelOption[] = requiresConcreteModel(kind) && !row.model && models.length > 0 ? [["", tr("agents.default_model_unset")], ...models] : models;
  return (
    <>
      <SettingRow data-settings-item={`agents.${kind}.model`} label={tr("agents.default_model")}>
        {/* opencode offers dozens of candidates and muse four long ones; neither fits a
            segmented control (tooWideForSegments). */}
        {kind === "claude" ? (
          <ModelPicker kind={kind} model={row.model} onChange={(model) => update({ model, effort: "" })} />
        ) : models.length === 0 ? (
          // An empty catalog (lcpp with no reachable engine) would draw a segmented control
          // with no segments: a bare frame that reads as a rendering bug.
          <span className="muted">{tr("agents.default_model_none")}</span>
        ) : tooWideForSegments(choices) ? (
          <Select value={row.model} options={choices} onChange={(model) => update({ model, effort: "" })} />
        ) : (
          <Choice value={row.model} options={choices} onChange={(model) => update({ model, effort: "" })} />
        )}
      </SettingRow>
      {kind === "claude" && <ClaudeCustomModelsRow />}
      {/* Muse Code's contributor mode (#2535): on, Meta may use the conversation to improve its
          product (ADR 0095 decision 6 clamp 8). It sits beside the default model because, from
          1.4, it replaces the "-contributor" model twins this row used to explain. The Agent
          passes it on every muse spawn and refuses to switch it on without the member's mark. */}
      {kind === "muse" && (
        <>
          <SettingRow data-settings-item="agents.muse.contributor" label={tr("agents.muse_contributor")}>
            <OnOff value={s.museContributorMode} onChange={(museContributorMode) => setSettings({ museContributorMode })} />
          </SettingRow>
          <p className="ps-note">{tr("agents.muse_contributor_note")}</p>
        </>
      )}
      {/* agy bakes the effort equivalent into the model name ("(Medium)" and so on), so the row
          is omitted entirely. */}
      {desc.caps.effort && (
        <SettingRow data-settings-item={`agents.${kind}.effort`} label={tr("agents.default_effort")}>
          {tooWideForSegments(efforts) ? (
            <Select value={row.effort} options={efforts} onChange={(effort) => update({ effort })} />
          ) : (
            <Choice value={row.effort} options={efforts} onChange={(effort) => update({ effort })} />
          )}
        </SettingRow>
      )}
      <HiddenModelsRow kind={kind} />
      {/* A kind without planMode (the chat plan toggle) can still set a default start mode if it
          supports tuiStartMode, i.e. launching in plan (cursor/copilot/kiro — the same gate as
          the launch UI). */}
      {(desc.caps.planMode || desc.caps.tuiStartMode) && (
        <SettingRow data-settings-item={`agents.${kind}.start-mode`} label={tr("agents.start_mode")}>
          <Choice
            value={row.startMode}
            options={[["normal", nonPlanModeLabel(kind, row.skipPermissions) || tr("agents.mode_normal")], ["plan", "Plan"]]}
            onChange={(startMode) => update({ startMode: startMode === "plan" ? "plan" : "normal" })}
          />
        </SettingRow>
      )}
      {/* Whether to skip permission prompts (docs/log/76). The stored field is skipPermissions, but
          the row is labelled "Tool permissions: ask for approval", so On is its negation; the
          off-note describes the approvals-on state. Only shown for kinds whose pending
          approvals can be answered from the Console (claude / cursor / copilot / kiro / agy):
          allowing it off for a kind that cannot be answered would let a stuck session be
          created. */}
      {desc.caps.permissionChoice && (
        <SettingRow data-settings-item={`agents.${kind}.permission-prompts`} label={tr("agents.skip_permissions")} sub={tr("agents.skip_permissions_sub")}>
          <OnOff value={!row.skipPermissions} onChange={(ask) => update({ skipPermissions: !ask })} />
        </SettingRow>
      )}
      {desc.caps.permissionChoice && !row.skipPermissions && (
        <p className="ps-note">{tr("agents.skip_permissions_off_note")}</p>
      )}
      <p className="ps-note">{tr("agents.note_launch_defaults")}</p>
    </>
  );
}

// Claude Code OAuth exposes no account-aware model catalog. These user-owned full ids are
// therefore the durable catalog shared by launch pickers and MCP list_models.
function ClaudeCustomModelsRow() {
  const s = useSettings();
  const tr = useT();
  const [value, setValue] = useState("");
  useReportDirty(value !== "");
  const id = value.trim();
  const duplicate = s.claudeCustomModels.some((m) => m.toLowerCase() === id.toLowerCase());
  const valid = /^claude-[a-z0-9][a-z0-9._\-[\]]*$/i.test(id) && !duplicate;
  const add = () => {
    if (!valid) return;
    setSettings({ claudeCustomModels: [...s.claudeCustomModels, id] });
    setValue("");
  };
  return (
    <SettingRow data-settings-item="agents.claude.custom-models" label={tr("agents.claude_custom_models")} sub={tr("agents.claude_custom_models_sub")}>
      <div className="hidden-models">
        {s.claudeCustomModels.length > 0 && (
          <div className="hm-chips">
            {s.claudeCustomModels.map((model) => (
              <span key={model} className="hm-chip">
                {model}
                <button
                  type="button"
                  className="hm-chip-x"
                  aria-label={tr("agents.claude_custom_models_remove", { model })}
                  onClick={() => setSettings({ claudeCustomModels: s.claudeCustomModels.filter((m) => m !== model) })}
                >×</button>
              </span>
            ))}
          </div>
        )}
        <div className="ui-field-row">
          <input {...NO_AUTOFILL}
            className="ds-select"
            value={value}
            onChange={(e) => setValue(e.target.value)}
            onKeyDown={(e) => { if (e.key === "Enter") { e.preventDefault(); add(); } }}
            placeholder={CLAUDE_CUSTOM_MODEL_PLACEHOLDER}
            aria-label={tr("agents.claude_custom_models_input")}
            spellCheck={false}
          />
          <Button small icon="add" disabled={!valid} onClick={add}>{tr("agents.claude_custom_models_add")}</Button>
        </div>
      </div>
    </SettingRow>
  );
}

// HiddenModelsRow: the per-kind exclusion list (settings.hiddenModels), shown as "models not to
// use". It exists to prevent billing accidents — on Claude's Team plan, Fable is charged as API
// credits. An excluded model disappears from the Console picker and from MCP's list_models (the
// Agent reads the same ui-prefs), and a launch naming one is refused by the Agent.
//
// The editor is: current exclusions as chips (x removes) plus a select of the remaining
// candidates to add. Those candidates are already filtered, so no separate raw catalogue is
// needed to round-trip.
function HiddenModelsRow({ kind }: { kind: string }) {
  const tr = useT();
  const s = useSettings();
  const visible = (useModelOptions(kind) || []).filter(([id]) => id); // the "default" entry has no id
  const hidden = s.hiddenModels?.[kind] || [];
  // claude has four fixed tiers and no "default" option, so hiding them all would leave nothing
  // launchable. Refuse to hide the last one; the Agent has the same failsafe, but not letting a
  // dead end be created in the first place is kinder.
  const canAdd = visible.length > (kind === "claude" ? 1 : 0);

  const apply = (next: string[]) => {
    const patch: Parameters<typeof setSettings>[0] = {
      hiddenModels: { ...s.hiddenModels, [kind]: next },
    };
    const isHidden = (m: string) => !!m && next.some((h) => modelMatchesHidden(m, h));
    // Sweep the stored selections. Left alone, settings would show a model as excluded while
    // the launch flow still defaults to it, and every launch would be rejected by the Agent's
    // guard.
    const row = agentLaunchDefault(s, kind);
    if (isHidden(row.model)) {
      const fallback = kind === "claude" ? CLAUDE_MODELS.find(([id]) => !isHidden(id))?.[0] || "" : "";
      patch.agentLaunchDefaults = { ...s.agentLaunchDefaults, [kind]: { ...row, model: fallback, effort: "" } };
      if (kind === "claude") patch.defaultModel = fallback;
    }
    if (isHidden(s.assistantModels?.[kind] || "")) {
      patch.assistantModels = { ...s.assistantModels, [kind]: ASSISTANT_RECOMMENDED_MODEL };
    }
    if (isHidden(s.aiShortModels?.[kind] || "")) {
      patch.aiShortModels = { ...s.aiShortModels, [kind]: ASSISTANT_RECOMMENDED_MODEL };
    }
    if (isHidden(s.aiProseModels?.[kind] || "")) {
      patch.aiProseModels = { ...s.aiProseModels, [kind]: ASSISTANT_RECOMMENDED_MODEL };
    }
    if (kind === "claude" && isHidden(s.assistantAutoTurnModel)) patch.assistantAutoTurnModel = "";
    setSettings(patch);
    forgetHiddenRepoModels(kind, next); // sweep the per-repo "last used model" too
  };

  return (
    <SettingRow data-settings-item={`agents.${kind}.hidden-models`} label={tr("agents.hidden_models")} sub={tr("agents.hidden_models_sub")}>
      <div className="hidden-models">
        {hidden.length > 0 && (
          <div className="hm-chips">
            {hidden.map((id) => (
              <span key={id} className="hm-chip">
                {id}
                <button
                  type="button"
                  className="hm-chip-x"
                  aria-label={tr("agents.hidden_models_remove", { model: id })}
                  onClick={() => apply(hidden.filter((h) => h !== id))}
                >
                  ×
                </button>
              </span>
            ))}
          </div>
        )}
        <select
          className="ds-select"
          value=""
          disabled={!canAdd}
          aria-label={tr("agents.hidden_models_add")}
          onChange={(e) => e.target.value && apply([...hidden, e.target.value])}
        >
          <option value="">{tr("agents.hidden_models_add")}</option>
          {visible.map(([id, label]) => (
            <option key={id} value={id}>
              {label}
            </option>
          ))}
        </select>
      </div>
    </SettingRow>
  );
}

// RtkRow: the shared "RTK (token saving)" settings row — a toggle when the workspace
// has rtk, else an "unavailable" note. Used by all three agent cards.
export function RtkRow({
  kind,
  available,
  value,
  onChange,
}: {
  kind: string;
  available?: boolean;
  value?: boolean;
  onChange: (v: boolean) => void;
}) {
  const tr = useT();
  return (
    <SettingRow data-settings-item={`agents.${kind}.rtk`} label={tr("agents.rtk_row")}>
      {available ? (
        <OnOff value={value} onChange={onChange} />
      ) : (
        <span className="muted">{tr("agents.rtk_unavailable")}</span>
      )}
    </SettingRow>
  );
}
