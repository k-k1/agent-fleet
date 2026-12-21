// ModelPicker — the launch-time model choices for an agent kind, shared by
// LaunchModal and NewSessionModal (always inside a .ui-field, whose select styling
// applies). claude renders as segmented buttons (four fixed tiers); codex/opencode
// through ModelCombo — their catalogs are fetched live and unbounded in count and id
// length. Callers gate on caps.model and re-resolve the value when the kind
// changes (resolveModel), so this only renders and reports picks.
import { useEffect, useMemo } from "react";
import { useT } from "../lib/i18n/index.ts";
import { Icon } from "./Icon.tsx";
import { useRouteModelOptions, useHiddenModel, useModelCatalogSettled, modelCatalogReason, useModelInfos, modelIsRetiring, requiresConcreteModel } from "../lib/agentModels.ts";
import { useEffortOptions } from "../lib/agentModels.ts";
import type { ModelOption } from "../lib/agentModels.ts";
import { ModelCombo } from "./ModelCombo.tsx";
import { ModelInfoLine } from "./ModelInfoLine.tsx";
import { refreshUIPrefs } from "../lib/settings.ts";

const CLAUDE_ALIASES = ["fable", "opus", "sonnet", "haiku"];

interface ModelPickerProps {
  kind: string;
  model: string;
  onChange: (model: string) => void;
  /** Narrows the live catalog to the ids a chosen model route can run ("" is the default entry). */
  filter?: (id: string) => boolean;
  catalogRoute?: string;
}

export function ModelPicker({ kind, model, onChange, filter, catalogRoute }: ModelPickerProps) {
  const tr = useT();
  const { options: fetched, awaiting } = useRouteModelOptions(kind, catalogRoute ? undefined : filter, catalogRoute);
  const options = useMemo(() => (fetched && filter ? fetched.filter(([v]) => filter(v)) : fetched), [fetched, filter]);
  // claude's registered full ids: asked for whenever there is one, not only once one is chosen,
  // because the retiring mark on the <option> is there to warn BEFORE the pick.
  const claudeInfos = useModelInfos(kind, kind === "claude" && !!options?.some(([v]) => !CLAUDE_ALIASES.includes(v)));
  // A long-lived phone tab may have been foregrounded the whole time another device
  // edited this server-backed catalog. Refresh when a Claude picker actually opens as
  // well as on App foreground, so both Settings and launch modals see the latest ids.
  useEffect(() => {
    if (kind === "claude") void refreshUIPrefs();
  }, [kind]);

  const hidden = useHiddenModel(kind, model);
  const settled = useModelCatalogSettled(kind, catalogRoute);
  const dynamicOptions = useMemo(() => {
    if (!options || kind === "claude" || catalogRoute) return options;
    // A stored last-used model can be missing from the fetched list (deprecated /
    // provider since disconnected, or the list hasn't loaded yet): keep it in the
    // full catalog rather than showing "default" while actually sending it. EXCEPT when the
    // user excluded it in settings — "gone" and "hidden" are different things, and adding it
    // back would resurrect a model the user hid (launching it is refused by the Agent's own
    // guard anyway, so offering the choice would be a lie).
    //
    // An empty model is never rescued: for a kind with a Default entry "" already IS present
    // in options, and for a kind with none (requiresConcreteModel — lcpp) there is nothing to
    // rescue, only a not-yet-resolved selection about to be auto-picked
    // (useAutoConcreteModel) — appending ["", ""] here would flash a blank row in the combo.
    if (hidden || !model || (filter && !filter(model))) return options;
    return options.some(([v]) => v === model) ? options : [...options, [model, model] as ModelOption];
  }, [kind, model, options, hidden, filter, catalogRoute]);

  if (!options) return null;
  if (kind !== "claude") {
    // Wait for the catalog and any route refetches before describing the empty menu.
    const loading = !settled || awaiting;
    // Check model IDs because the route can remove the default entry.
    const noConcreteModels = !loading && !dynamicOptions?.some(([id]) => id);
    // An unscoped list's reason cannot explain what a local route filter removed.
    const reason = noConcreteModels ? modelCatalogReason(kind, catalogRoute) : "";
    const routeNote = catalogRoute ? "ui.model_none_selected_route" : "";
    const note =
      !catalogRoute && filter && !filter("") ? "ui.model_none_selected_route"
        : reason === "hidden"
          ? "ui.model_none_hidden"
          : reason === "route_policy"
            ? "ui.model_none_route_policy"
            : reason === "reconnect_required"
              ? "ui.model_reconnect_chatgpt"
              : reason === "route_scope_unsupported"
                ? "ui.model_none_route_scope_unsupported"
                : reason === "route"
                  ? "ui.model_none_route"
                  : reason === "unreachable"
                    ? "ui.model_unreachable"
                    : routeNote || (requiresConcreteModel(kind) ? "ui.model_none_concrete" : "ui.model_default_only");
    return (
      <div className="model-picker-dynamic">
        <ModelCombo kind={kind} catalogRoute={catalogRoute} options={dynamicOptions ?? []} value={model} onChange={onChange} />
        <ModelInfoLine kind={kind} model={model} catalogRoute={catalogRoute} />
        {loading && (
          <span className="ui-field-hint model-picker-loading">
            <Icon name="loading" spin /> {tr("ui.model_loading")}
          </span>
        )}
        {noConcreteModels && <span className="ui-field-hint">{tr(note)}</span>}
      </div>
    );
  }
  // Claude Code OAuth has no account-aware model catalog to query. Keep the stable
  // tier aliases as the fast path and offer only full ids that the user deliberately
  // registered in Agent settings.
  const aliases = options.filter(([v]) => CLAUDE_ALIASES.includes(v));
  const registered = options
    .filter(([v]) => !CLAUDE_ALIASES.includes(v))
    .map(([v, label]): ModelOption => [v, modelIsRetiring(claudeInfos?.get(v) ?? null) ? tr("ui.mi_retiring_suffix", { label }) : label]);
  const registeredSelected = registered.some(([v]) => v === model);
  return (
    <div className="model-picker-claude">
      <div className="ui-seg">
        {aliases.map(([v, label]) => (
          <button
            key={v || "default"}
            type="button"
            className={"seg-btn" + (model === v ? " seg-btn--active" : "")}
            onClick={() => onChange(v)}
          >
            {label}
          </button>
        ))}
      </div>
      {registered.length > 0 && (
        <select
          value={registeredSelected ? model : ""}
          onChange={(e) => e.target.value && onChange(e.target.value)}
          aria-label={tr("ui.claude_registered_model")}
        >
          <option value="">{tr("ui.claude_registered_model")}</option>
          {registered.map(([v, label]) => <option key={v} value={v}>{label}</option>)}
        </select>
      )}
      {/* Registered full ids only: the aliases have no info (useModelInfo). */}
      {registeredSelected && <ModelInfoLine kind={kind} model={model} />}
    </div>
  );
}

interface EffortPickerProps {
  kind: string;
  model: string;
  effort: string;
  emptyLabel?: string;
  onChange: (effort: string) => void;
}

export function EffortPicker({ kind, model, effort, emptyLabel, onChange }: EffortPickerProps) {
  const options = useEffortOptions(kind, model, emptyLabel);
  const opts = options.some(([v]) => v === effort) ? options : [...options, [effort, effort] as [string, string]];
  return (
    <select value={effort} onChange={(e) => onChange(e.target.value)}>
      {opts.map(([v, label]) => (
        <option key={v || "default"} value={v}>
          {label}
        </option>
      ))}
    </select>
  );
}
