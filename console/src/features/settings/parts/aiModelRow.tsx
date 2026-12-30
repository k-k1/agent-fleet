// AiModelRow — one row for picking a model per CLI. Both the assistant chat tab
// (AssistantTab) and AI-assisted generation (AiAssistTab) use it in the same shape.
//
// A tier says what the call needs, not where the row sits:
//   chat  … conversation; needs a strong model.
//   prose … text a person reads and keeps (file-edit proposals, plan updates); mid, as chat.
//   short … short labels (titles, branch names, reply suggestions); a cheap fast model does.
// Splitting prose from short is the point: one shared "utility" setting covered both, so
// choosing haiku for titles silently downgraded file-edit proposals to haiku as well.
import { ASSISTANT_AGENT_KINDS, ASSISTANT_RECOMMENDED_MODEL } from "../../../lib/settings.ts";
import { agentOf } from "../../../agents/registry.ts";
import { Row, Select } from "./controls.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { modelInfoOf, modelIsRetiring, useHiddenModel, useModelOptions, useRecommendedModels } from "../../../lib/agentModels.ts";
import { ModelInfoLine } from "../../../ui/ModelInfoLine.tsx";

export type AiModelTier = "chat" | "prose" | "short";

export type AiAgentKind = (typeof ASSISTANT_AGENT_KINDS)[number];

// useResolvedModelLabel answers "what does this kind x tier x stored value actually show/run
// as", for both AiModelRow's own "推奨（現在: X）" option label and AiFeatureCard's "いま使う
// のは" line (docs/log/103 decision 5's Y — the Console draws the NAME from the catalog it
// already has).
//
// Which model "推奨" IS comes from the Agent (useRecommendedModels — Issue #972), the same
// functions its run paths call. The Console used to re-derive it here (recommendedModelId) and
// the two drifted: codex's newest cheap tier, muse's contributor twins, opencode's route-shaped
// list. Until the Agent answers, the label names no model rather than guess one.
//
// 103-impl-review (a) still holds: a recommended id the user has hidden is shown as ui.default,
// which is what runs (the Agent also re-asks under the new hidden list — the fetch is keyed by
// it — but the check here makes the label right before that answer lands).
// value is string | undefined, not just string, because the two carry different meanings a
// caller can produce (103-final-review 中3): undefined ⇒ nothing decided this at any level, so
// show what "推奨" resolves to; "" ⇒ something in the chain explicitly picked the CLI's own
// default (assistantModelPref's `ok` marks this the same way on the Agent side), which is a
// different answer and must not fall into the "推奨" branch just because it is falsy.
export function useResolvedModelLabel(kind: AiAgentKind, tier: AiModelTier, value: string | undefined): string {
  const tr = useT();
  const live = useModelOptions(kind) || [["", tr("ui.default")]];
  const recommendedSet = useRecommendedModels(kind);
  const recommended = recommendedSet?.[tier];
  const recommendedHidden = useHiddenModel(kind, recommended || "");
  if (value === undefined || value === ASSISTANT_RECOMMENDED_MODEL) {
    if (recommended === undefined) return tr("assistant.recommended");
    const model =
      !recommended || recommendedHidden
        ? tr("ui.default")
        : live.find(([id]) => id === recommended)?.[1] || recommended;
    return tr("assistant.recommended_now", { model });
  }
  if (value === "") return tr("ui.default");
  return live.find(([id]) => id === value)?.[1] || value;
}

export function AiModelRow({
  kind,
  tier,
  value,
  onChange,
  extraOption,
  inherited,
  "data-settings-item": item,
}: {
  kind: AiAgentKind;
  tier: AiModelTier;
  value: string;
  onChange: (v: string) => void;
  /** An extra choice prepended before "推奨" (docs/log/103 中6 — AiFeatureCard's "デフォルト（上の
   *  設定に従う）", mapped by the caller's onChange to deleting the per-feature override rather
   *  than storing this sentinel literally). Omitted by every other caller. */
  extraOption?: [string, string];
  /** What extraOption resolves to — the tier default it follows (undefined ⇒ "推奨"), so the
   *  line under the row describes the model that actually runs rather than the sentinel. */
  inherited?: string;
  /** As on Row. */
  "data-settings-item"?: string;
}) {
  const tr = useT();
  const listed = useModelOptions(kind) || [["", tr("ui.default")]];
  // A native <option> cannot carry the combo's badge, so a model on its way out says so in its
  // text. modelInfoOf reads the same answer the list came from.
  const live = listed.map(([id, label]): [string, string] =>
    modelIsRetiring(modelInfoOf(kind, id)) ? [id, tr("ui.mi_retiring_suffix", { label })] : [id, label],
  );
  const recommendedSet = useRecommendedModels(kind);
  const recommendedId = recommendedSet?.[tier] || "";
  const recommendedHidden = useHiddenModel(kind, recommendedId);
  // Same resolution AiFeatureCard's "currently uses" line draws Y from (useResolvedModelLabel) —
  // one function decides what "推奨" resolves to, so the two can never drift apart again the way
  // the pre-fix duplicate here did (103-impl-review (a)).
  const recommendedOption: [string, string] = [
    ASSISTANT_RECOMMENDED_MODEL,
    useResolvedModelLabel(kind, tier, ASSISTANT_RECOMMENDED_MODEL),
  ];
  const choices = extraOption ? [extraOption, recommendedOption, ...live] : [recommendedOption, ...live];
  // Preserve a configured model that temporarily disappeared from a live catalog
  // (workspace stopped, provider disconnected, upstream rename). Dropping it from
  // the select would make the visible value lie about the persisted setting.
  // A model hidden in settings is excluded from that rescue (gone is not hidden): the Agent
  // treats a hidden value as unset and falls back to the recommendation, so adding it back
  // would make the display the thing that lies.
  const hidden = useHiddenModel(kind, value);
  // The line under the row describes what runs: for "推奨" that is the model it resolves to,
  // and so it is for a hidden model, which the Agent treats as unset (see above).
  const effective = extraOption && value === extraOption[0] ? inherited : value;
  const effectiveHidden = useHiddenModel(kind, effective || "");
  const described =
    effective === undefined || effective === ASSISTANT_RECOMMENDED_MODEL || effectiveHidden
      ? recommendedHidden
        ? ""
        : recommendedId
      : effective;
  const options =
    value && !hidden && !choices.some(([id]) => id === value)
      ? [...choices, [value, value] as [string, string]]
      : choices;
  return (
    <Row data-settings-item={item} label={agentOf(kind).assistantName}>
      <div className="ai-model-field">
        <Select value={value} options={options} onChange={onChange} />
        <ModelInfoLine kind={kind} model={described} />
      </div>
    </Row>
  );
}
