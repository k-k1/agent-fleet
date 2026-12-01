import { useEffect, useState } from "react";
import { api } from "../../core/api/client.ts";
import { useT } from "../../lib/i18n/index.ts";
import { useSettings } from "../../lib/settings.ts";
import {
  modelIsRetiring,
  useHiddenModel,
  useModelCatalogSettled,
  useModelInfo,
  useModelOptions,
} from "../../lib/agentModels.ts";
import { useSettingsUI } from "../settings/store.ts";

/** GET /api/{kind}/launch-defaults (codex: workspace/agent/internal/agents/codex/launch_defaults.go). */
export interface SavedLaunchDefaults {
  model: string;
  effort: string;
}

/** useSavedLaunchDefaults reads the CLI's saved model and reasoning level on mount and on a kind
 *  change — every time the launch dialog opens, because a Terminal model picker can save a new pin
 *  at any moment. null while loading and after a failure: a sentence drawn from nothing is worse
 *  than none. */
export function useSavedLaunchDefaults(kind: string): SavedLaunchDefaults | null {
  const [saved, setSaved] = useState<SavedLaunchDefaults | null>(null);
  useEffect(() => {
    let alive = true;
    setSaved(null);
    api(`api/${kind}/launch-defaults`)
      .then((d: Partial<SavedLaunchDefaults> | null) => {
        if (alive && d)
          setSaved({
            model: typeof d.model === "string" ? d.model : "",
            effort: typeof d.effort === "string" ? d.effort : "",
          });
      })
      .catch(() => {});
    return () => {
      alive = false;
    };
  }, [kind]);
  return saved;
}

interface Props {
  /** A kind whose registry entry sets savedLaunchDefaults. */
  kind: string;
  /** The model the launch will send; the saved one applies only when this is "" (Default). */
  model: string;
  /** The reasoning level the launch will send, after the Settings default is applied. */
  effort: string;
}

/** CodexSavedDefaultHint names what a new Codex session left on Default inherits from Codex's own
 *  user config. With no model in the launch, Codex takes a saved `model` before its catalog
 *  recommendation, so without this line the first reply is where a member learns the session runs
 *  an older pin. Mount it only for a kind with savedLaunchDefaults: it reads that kind's catalog. */
export function CodexSavedDefaultHint({ kind, model, effort }: Props) {
  const tr = useT();
  const { codexRememberDefaults } = useSettings();
  const saved = useSavedLaunchDefaults(kind);
  // The current setting in this tab, not the Agent's saved copy: with remembering off the launch
  // clears both keys before starting, so nothing below would apply.
  const applies = codexRememberDefaults && model === "" && !!saved;
  const pinned = applies ? saved.model : "";
  const pinnedEffort = applies && effort === "" ? saved.effort : "";
  const options = useModelOptions(kind);
  const settled = useModelCatalogSettled(kind);
  const hidden = useHiddenModel(kind, pinned);
  const retiring = modelIsRetiring(useModelInfo(kind, pinned));
  if (!pinned && !pinnedEffort) return null;

  const text = pinned
    ? pinnedEffort
      ? tr("launch.codex_saved_model_effort", { model: pinned, effort: pinnedEffort })
      : tr("launch.codex_saved_model", { model: pinned })
    : tr("launch.codex_saved_effort", { effort: pinnedEffort });
  // Only a settled, non-empty catalog can say a model is missing: an empty or failed one says
  // nothing about this model.
  const offered = (options ?? []).some(([v]) => v === pinned);
  const warning = !pinned
    ? ""
    : hidden
      ? tr("launch.codex_saved_hidden")
      : settled && (options ?? []).some(([v]) => v) && !offered
        ? tr("launch.codex_saved_unlisted")
        : retiring
          ? tr("launch.codex_saved_retiring")
          : "";
  return (
    <span className={"ui-field-hint" + (warning ? " ui-field-hint--warn" : "")} role="status">
      {text}
      {warning && <> {warning}</>}{" "}
      <button
        type="button"
        className="linklike"
        onClick={() => useSettingsUI.getState().openSettings("agents", { target: kind })}
      >
        {tr("launch.codex_saved_settings")}
      </button>
    </span>
  );
}
