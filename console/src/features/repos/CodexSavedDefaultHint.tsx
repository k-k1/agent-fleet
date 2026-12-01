import { useEffect, useState } from "react";
import { api, getTenant, getUser } from "../../core/api/client.ts";
import { useT } from "../../lib/i18n/index.ts";
import { useSettings } from "../../lib/settings.ts";
import { waitPrefsSaved } from "../../lib/settings/sync.ts";
import { modelInfoOf, modelIsRetiring, refreshModelOptions, useHiddenModel } from "../../lib/agentModels.ts";
import type { ModelOption } from "../../lib/agentModels.ts";
import { useSettingsUI } from "../settings/store.ts";

/** GET /api/{kind}/launch-defaults (codex: workspace/agent/internal/agents/codex/launch_defaults.go). */
export interface SavedLaunchDefaults {
  model: string;
  effort: string;
  /** The Agent's saved "remember" preference, which decides whether a launch clears the values. */
  remembered: boolean;
}

function parseSaved(d: unknown): SavedLaunchDefaults | null {
  const r = d as Partial<Record<keyof SavedLaunchDefaults, unknown>> | null;
  if (!r || typeof r.model !== "string" || typeof r.effort !== "string" || typeof r.remembered !== "boolean") return null;
  return { model: r.model, effort: r.effort, remembered: r.remembered };
}

// Whose Agent answers: an answer is shown only to the tenant and user it was asked for.
const askerKey = () => `${getTenant()}\n${getUser()}`;

/** useFocusTick counts the times the window regains focus. A member who left the dialog open to
 *  save a model from a Codex Terminal comes back through focus, and the line must follow. */
function useFocusTick(): number {
  const [tick, setTick] = useState(0);
  useEffect(() => {
    const on = () => setTick((n) => n + 1);
    window.addEventListener("focus", on);
    return () => window.removeEventListener("focus", on);
  }, []);
  return tick;
}

/** useSavedLaunchDefaults reads the CLI's saved model and reasoning level on mount, on a kind,
 *  asker or "remember" change, and on focus. A just-flipped "remember" reaches the Agent through a
 *  debounced save, so the read waits for it: before that, the answer's `remembered` describes the
 *  old setting. null while loading, after a failure and while the save has not landed: a sentence
 *  drawn from nothing is worse than none. */
export function useSavedLaunchDefaults(kind: string, remember: boolean, tick: number): SavedLaunchDefaults | null {
  const asker = askerKey();
  const [held, setHeld] = useState<{ asker: string; kind: string; value: SavedLaunchDefaults | null } | null>(null);
  useEffect(() => {
    let alive = true;
    void (async () => {
      const saved = await waitPrefsSaved();
      const d = saved ? await api(`api/${kind}/launch-defaults`).catch(() => null) : null;
      if (alive && askerKey() === asker) setHeld({ asker, kind, value: parseSaved(d) });
    })();
    return () => {
      alive = false;
    };
  }, [kind, asker, remember, tick]);
  return held?.asker === asker && held.kind === kind ? held.value : null;
}

interface Props {
  /** A kind whose registry entry sets savedLaunchDefaults. */
  kind: string;
  /** The model the launch will send; the saved one applies only when this is "" (Default). */
  model: string;
  /** The reasoning level the launch will send, after the Settings default is applied. */
  effort: string;
}

/** CodexSavedDefaultHint names what Codex's user config holds for a new session left on Default.
 *  With no model in the launch, Codex takes a saved `model` before its catalog recommendation, so
 *  without this line the first reply is where a member learns the session runs an older pin. The
 *  wording stops short of "will run": a trusted project's or a profile's own setting wins over the
 *  user layer, and only the user layer is read. Mount it only for a kind with savedLaunchDefaults. */
export function CodexSavedDefaultHint({ kind, model, effort }: Props) {
  const tr = useT();
  const { codexRememberDefaults } = useSettings();
  const tick = useFocusTick();
  const saved = useSavedLaunchDefaults(kind, codexRememberDefaults, tick);
  // Both this tab's setting and the Agent's saved copy must say remember: the launch clears the
  // values when the Agent's copy is off, and this tab's newer choice is on its way there.
  const applies = codexRememberDefaults && model === "" && !!saved?.remembered;
  const pinned = applies ? saved.model : "";
  const pinnedEffort = applies && effort === "" ? saved.effort : "";
  const hidden = useHiddenModel(kind, pinned);
  const asker = askerKey();
  // The catalog read again for this pin: the Console otherwise keeps the codex list for the whole
  // load, and a model added since then would be called missing.
  const [catalog, setCatalog] = useState<{ key: string; opts: ModelOption[] } | null>(null);
  const catalogKey = `${asker}\n${pinned}`;
  useEffect(() => {
    if (!pinned) return;
    let alive = true;
    void refreshModelOptions(kind).then((opts) => alive && askerKey() === asker && setCatalog({ key: catalogKey, opts }));
    return () => {
      alive = false;
    };
  }, [kind, pinned, asker, catalogKey, tick]);
  if (!pinned && !pinnedEffort) return null;

  const text = pinned
    ? pinnedEffort
      ? tr("launch.codex_saved_model_effort", { model: pinned, effort: pinnedEffort })
      : tr("launch.codex_saved_model", { model: pinned })
    : tr("launch.codex_saved_effort", { effort: pinnedEffort });
  // Only a non-empty list read for this pin can say a model is missing or retiring: a failed or
  // empty read says nothing about it.
  const opts = catalog?.key === catalogKey ? catalog.opts : [];
  const verified = opts.some(([v]) => v);
  const warning = !pinned
    ? ""
    : hidden
      ? tr("launch.codex_saved_hidden")
      : verified && !opts.some(([v]) => v === pinned)
        ? tr("launch.codex_saved_unlisted")
        : verified && modelIsRetiring(modelInfoOf(kind, pinned))
          ? tr("launch.codex_saved_retiring")
          : "";
  return (
    <span className={"ui-field-hint" + (warning ? " ui-field-hint--warn" : "")} role="status">
      {text}
      {warning && <> {warning}</>}{" "}
      <button type="button" className="linklike" onClick={() => useSettingsUI.getState().openSettings("agents", { target: kind })}>
        {tr("launch.codex_saved_settings")}
      </button>
    </span>
  );
}
