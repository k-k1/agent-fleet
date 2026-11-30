// GenerateForm — the left half of the studio (ADR 0081 decisions 4, 7, 8, 9, 11).
//
// Two rules shape almost every control here:
//
//   1. **What a family reads comes from the Agent, never from a table in the browser**
//      (decision 4). `knobs` is the status's word; this file only asks whether a name is in
//      it. An ABSENT `knobs` means "an Agent that predates this ADR", and then every field
//      stays enabled — greying the whole form out on an old workspace would make the pane
//      useless, while a knob the family ignores merely produces the Agent's own warning.
//   2. **Nothing is inserted into the user's text on its own** (decision 7, and the option
//      the ADR rejects by name). Quality prefixes and trigger words are chips that append
//      when pressed; the administrator's negative is a chip that cannot be removed and is
//      never merged into the textarea, so what is in the box is what the person wrote.
import { FieldLabel } from "../../../ui/FieldLabel.tsx";
import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useEffect, useId, useMemo, useState } from "react";
import type { KeyboardEvent as RKeyboardEvent, ReactNode } from "react";
import { useT } from "../../../lib/i18n/index.ts";
import { Icon } from "../../../ui/Icon.tsx";
import { Slider } from "../../settings/parts/controls.tsx";
import { loraTriggers, loraWeight, type ImagegenLora, type ImagegenModel, type ImagegenProvider, type Knob } from "../wire.ts";
import { familyFacts, SIZE_SHAPES, sizeOptions, sizeShape, sizesByShape, type SizeShape } from "../families.ts";
import { LOCKABLE, changeKey, marked, type StudioKey } from "../studioSync.ts";
import { effectiveParams, MAX_BATCH, MAX_JOBS, OPS, type ImagegenDraft } from "../draft.ts";
import { InputPicker } from "./InputPicker.tsx";
import { MaskEntry } from "./MaskEntry.tsx";
import { maskCanvasOffer } from "./MaskCanvasModal.tsx";

interface Props {
  draft: ImagegenDraft;
  patch: (p: Partial<ImagegenDraft>) => void;
  /** Every READY fleet row (ADR 0082 P1). The picker below renders only when there is more
   *  than one — a single-engine deployment sees exactly what it always did. */
  fleetProviders: ImagegenProvider[];
  /** The RESOLVED row driving the pane — ImagegenView's resolveFleetProvider(fleetProviders,
   *  draft.providerId), the same "parent resolves, child just reads" shape `model` already
   *  follows one field down. */
  provider: ImagegenProvider | null;
  models: ImagegenModel[];
  loras: ImagegenLora[];
  model: ImagegenModel | null;
  samplers: string[];
  schedulers: string[];
  loraWeightMax: number;
  alwaysNegative: string;
  busy: boolean;
  /** The Agent's caps, already evaluated. Pressing anyway is a 429 the person cannot act on,
   *  so the button says why instead (lane A, deviation 3). */
  trialFull: boolean;
  queueFull: boolean;
  onTrial: () => void;
  onEnqueue: () => void;
  /** The studio's per-field locks (ADR 0100 decision 4). Absent: the studio-less pane, no locks. */
  locks?: readonly string[];
  onToggleLock?: (key: StudioKey) => void;
  /** Keys the agent moved and the member has not touched since (decision 6). */
  highlight?: ReadonlySet<string>;
  /** The provider and model pickers sit in the pane's head (ADR 0100 §4: the model is the
   *  member's, and its place says so), so the form leaves them out. */
  modelInHead?: boolean;
  /** Drawn right under the family card: the studio's knowledge memo. */
  familyExtra?: ReactNode;
  /** Open the mask canvas on this picture (the pane owns the dialog, which "fix this part" opens
   *  too). Absent: no canvas, the path field only. */
  onPaintMask?: (picture: string, mask: string) => void;
}

export function GenerateForm({
  draft,
  patch,
  fleetProviders,
  provider,
  models,
  loras,
  model,
  samplers,
  schedulers,
  loraWeightMax,
  alwaysNegative,
  busy,
  trialFull,
  queueFull,
  onTrial,
  onEnqueue,
  locks,
  onToggleLock,
  highlight,
  modelInHead = false,
  familyExtra,
  onPaintMask,
}: Props) {
  const tr = useT();
  const jobsId = useId();
  const card = familyFacts(model);
  // A locked key shows its padlock beside the field's name; the switches themselves live in one
  // group inside the folded details, so an unlocked field carries no icon at all.
  const lk = (k: StudioKey): ReactNode => (locks?.includes(k) ? <LockBadge /> : null);
  // Outlines are per field (studioSync `markOf`): a knob is marked "params.<knob>", not with the
  // whole sampler group the lock covers.
  const hl = (mark: string): string => (marked(highlight, mark) ? " igen-hl" : "");
  const family = model?.family || "";
  // Undeclared knobs = an Agent from before this ADR. Everything stays enabled; see the
  // header comment for why that is the safe direction.
  const declared = model?.knobs;
  const reads = (k: Knob): boolean => !declared || declared.includes(k);
  // The one-family knobs are drawn only where the model's family declares them, not greyed out
  // on the other ten: an Agent that does not list them cannot apply them either. A value already
  // in the draft keeps its field on screen (greyed), so it cannot ride along unseen.
  const offers = (k: Knob, value: string): boolean => !!declared?.includes(k) || value.trim() !== "";

  const sizes = useMemo(() => sizeOptions(model?.sizes, model?.family), [model]);
  // A LoRA only loads on a checkpoint of its own family; offering the rest would be a form
  // that produces a 400 the person cannot read.
  const usable = useMemo(
    () => loras.filter((l) => !family || !l.baseModel || l.baseModel === family),
    [loras, family],
  );
  const picked = useMemo(() => new Set(draft.loras.map((l) => l.name)), [draft.loras]);
  const byName = useMemo(() => new Map(usable.map((l) => [l.name, l] as const)), [usable]);
  // The chips follow the SELECTION, so removing a LoRA removes the words it brought and
  // nothing else — they are derived, never stored.
  const triggers = useMemo(
    () => [...new Set(usable.filter((l) => picked.has(l.name)).flatMap(loraTriggers).filter(Boolean))],
    [usable, picked],
  );

  const isEdit = draft.op !== "generate";
  // Held HERE and not only at the Agent, which is the rule InputPicker already states for the
  // reference count: the Agent's refusal ("inpaint needs a mask image") arrives on the QUEUE route
  // as a failed job, so the member reads it in the job list rather than beside the field they have
  // to change. ADR 0081 decision 9 is why there is a field at all — a mask by path works on every
  // route; the canvas (MaskCanvasModal) is a second way to fill the same field.
  const needsMask = draft.op === "inpaint" && !draft.mask.trim();
  const append = (text: string) => {
    const cur = draft.prompt.trimEnd();
    if (cur.split(/\s*,\s*/).includes(text)) return;
    patch({ prompt: cur ? `${cur}, ${text}` : text });
  };

  const toggleLora = (name: string) => {
    patch(
      picked.has(name)
        ? { loras: draft.loras.filter((l) => l.name !== name) }
        : // The starting weight is the catalogue row's when it declares one, else the Agent's
          // default of 1 — a row that publishes 0.6 means 0.6, and 1 is a different picture.
          { loras: [...draft.loras, { name, weight: loraWeight(byName.get(name)!) }] },
    );
  };

  const setWeight = (name: string, weight: number) => {
    patch({ loras: draft.loras.map((l) => (l.name === name ? { ...l, weight } : l)) });
  };

  // Ctrl+Enter and Ctrl+Shift+Enter are decision 11's two verbs. They are bound on the form
  // rather than the window: the pane may be one of six on screen, and a global binding
  // would fire the wrong studio's trial.
  const onKeyDown = (e: RKeyboardEvent) => {
    if (e.key !== "Enter" || !(e.ctrlKey || e.metaKey) || busy) return;
    e.preventDefault();
    if (e.shiftKey) {
      if (!queueFull) onEnqueue();
    } else if (!trialFull) onTrial();
  };

  // The folded details open themselves when the agent moved a field inside them: an outline the
  // member cannot see is no signal at all.
  const hlAdv = [...(highlight || [])].some((m) => (ADVANCED_KEYS as readonly string[]).includes(changeKey(m)));
  const [advOpen, setAdvOpen] = useState(hlAdv);
  useEffect(() => {
    if (hlAdv) setAdvOpen(true);
  }, [hlAdv]);

  const knobOn = (k: Knob): boolean => !!declared?.includes(k);
  // What a press would use, one line: the member's value, else the model's default by name.
  const defaults = model?.params;
  const summary = [
    draft.op !== "generate" && tr(`imggen.op_${draft.op}` as "imggen.op_generate"),
    // The one-family knobs count only where the family declares them (knobOn), the rule their
    // fields follow: a value carried over to another family is sent but never applied.
    ...effectiveParams(draft, defaults, (k) => (ONE_FAMILY_KNOBS.includes(k) ? knobOn(k) : reads(k))).map(({ key, value, typed }) => {
      const label = key === "steps" || key === "cfg" || key === "sampler" || key === "scheduler" ? null : tr(`imggen.${key}`);
      if (value == null)
        return label ? tr("imggen.sum_knob_none", { k: label }) : tr(`imggen.sum_${key}_none` as "imggen.sum_steps_none");
      const shown =
        key === "steps"
          ? tr("imggen.sum_steps", { v: value })
          : key === "cfg"
            ? tr("imggen.sum_cfg", { v: value })
            : label
              ? `${label} ${value}`
              : String(value);
      return typed ? shown : tr("imggen.default_ph", { v: shown });
    }),
    draft.seedPolicy === "random"
      ? tr("imggen.seed_random")
      : draft.seedPolicy === "sequence"
        ? tr("imggen.sum_seed_sequence", { v: draft.seed.trim() || "?" })
        : tr("imggen.sum_seed", { v: draft.seed.trim() || tr("imggen.seed_fixed") }),
    draft.batchSize > 1 && tr("imggen.sum_batch", { n: draft.batchSize }),
  ]
    .filter(Boolean)
    .join(" · ");

  const stepsPh = model?.params?.steps != null ? tr("imggen.default_ph", { v: model.params.steps }) : tr("imggen.default_ph_none");
  const cfgPh = model?.params?.cfg != null ? tr("imggen.default_ph", { v: model.params.cfg }) : tr("imggen.default_ph_none");
  const ph = (v: number | undefined) => (v != null ? tr("imggen.default_ph", { v }) : tr("imggen.default_ph_none"));

  return (
    <div className="igen-form" onKeyDown={onKeyDown}>
      {!modelInHead && (
        <ModelSelect
          draft={draft}
          patch={patch}
          fleetProviders={fleetProviders}
          provider={provider}
          models={models}
        />
      )}

      {model && <FamilyCardBlock model={model} onQuality={append} />}
      {familyExtra}

      <label className={"igen-field" + hl("prompt")}>
        <span className="igen-label">
          {tr("imggen.prompt")}
          {lk("prompt")}
        </span>
        <textarea {...NO_AUTOFILL}
          className="igen-prompt"
          rows={5}
          value={draft.prompt}
          placeholder={tr("imggen.prompt_ph")}
          onChange={(e) => patch({ prompt: e.target.value })}
        />
      </label>
      {triggers.length > 0 && (
        <div className="igen-chips igen-triggers">
          <span className="igen-chips-cap">{tr("imggen.triggers")}</span>
          {triggers.map((w) => (
            <button
              key={w}
              type="button"
              className="ui-chip igen-chip"
              title={tr("imggen.trigger_add", { word: w })}
              onClick={() => append(w)}
            >
              {w}
            </button>
          ))}
        </div>
      )}
      <label className={"igen-field" + hl("negativePrompt")}>
        <span className="igen-label">
          {tr("imggen.negative")}
          {lk("negativePrompt")}
        </span>
        <textarea {...NO_AUTOFILL}
          className="igen-negative"
          rows={2}
          value={draft.negative}
          disabled={!reads("negative")}
          placeholder={reads("negative") ? tr("imggen.negative_ph") : tr("imggen.knob_off", { family })}
          onChange={(e) => patch({ negative: e.target.value })}
        />
      </label>
      {(model?.negative || alwaysNegative) && reads("negative") && (
        <div className="igen-chips igen-fixed">
          {model?.negative && (
            <span className="ui-chip igen-chip fixed" title={tr("imggen.negative_row")}>
              <Icon name="lock" /> {model.negative}
            </span>
          )}
          {alwaysNegative && (
            <span className="ui-chip igen-chip fixed" title={tr("imggen.negative_always")}>
              <Icon name="lock" /> {alwaysNegative}
            </span>
          )}
        </div>
      )}

      <div className="igen-grid">
        {/* ADR 0094 decision 4: a family whose size is decided from the input picture's own
            aspect ratio (sizes: []) does not draw the field at all, rather than a disabled one
            offering candidates that would silently do nothing. */}
        {sizes.length > 0 && (
          <SizeField
            sizes={sizes}
            value={draft.size}
            // On an edit the input's dimensions win (decision 9). Shown disabled with the
            // reason, so the rule is read before the run rather than in a warning after it.
            disabled={isEdit}
            badge={lk("size")}
            extra={hl("size")}
            onChange={(size) => patch({ size })}
          />
        )}
        <div className="igen-field">
          <FieldLabel htmlFor={jobsId} plain className="igen-label" info={tr("imggen.jobs_hint")}>
            {tr("imggen.jobs")}
          </FieldLabel>
          <input {...NO_AUTOFILL}
            id={jobsId}
            className="ds-input"
            type="number"
            min={1}
            max={MAX_JOBS}
            value={draft.jobs}
            onChange={(e) => patch({ jobs: Math.max(1, Math.min(MAX_JOBS, Number(e.target.value) || 1)) })}
          />
        </div>
      </div>

      {/* Drawn only when the family has LoRAs to offer: an empty section saying "none" was a
          permanent line of noise on every family without adapters. */}
      {usable.length > 0 && (
        <div className={"igen-loras" + hl("loras")}>
          <span className="igen-label">
            {tr("imggen.loras")}
            {lk("loras")}
          </span>
          {usable.map((l) => {
            const on = picked.has(l.name);
            const w = draft.loras.find((x) => x.name === l.name)?.weight ?? loraWeight(l);
            const words = loraTriggers(l);
            return (
              <div className="igen-lora" key={l.name}>
                <label className="igen-lora-pick">
                  <input type="checkbox" checked={on} onChange={() => toggleLora(l.name)} />
                  <span title={l.description}>{l.name}</span>
                </label>
                {/* What this row WILL bring, shown before it is ticked: the chips above answer
                    "what did I get", and until now nothing answered "what would I get" — which is
                    the question being asked while choosing between two adapters. Dropped once the
                    box is ticked, because the chips then carry the same words and can be pressed;
                    two copies of one list, one of them inert, is worse than one. */}
                {!on && words.length > 0 && (
                  <span className="igen-lora-trigger" title={tr("imggen.lora_triggers", { words: words.join(" / ") })}>
                    {words.join(" / ")}
                  </span>
                )}
                {on && (
                  <span className="igen-lora-weight" aria-label={tr("imggen.lora_weight", { name: l.name })}>
                    {/* Starts at the row's own declared strength (loraWeight), else 1, and the
                        ceiling is the Agent's `comfyMaxLoraWeight` as reported by the status. */}
                    <Slider
                      value={w}
                      min={0}
                      max={loraWeightMax}
                      step={0.05}
                      onChange={(v) => setWeight(l.name, v)}
                      format={(v) => v.toFixed(2)}
                    />
                  </span>
                )}
              </div>
            );
          })}
        </div>
      )}

      {/* The sampler knobs and the rest fold away, with the values a press would actually use
          on the summary line — the launch modal's rule: folded is fine, hidden is not. */}
      <details className="igen-advanced" open={advOpen} onToggle={(e) => setAdvOpen(e.currentTarget.open)}>
        <summary>
          <span className="igen-advanced-title">{tr("imggen.advanced")}</span>
          <span className="igen-advanced-sum">{summary}</span>
          {hlAdv && (
            <span className="igen-hl-mark" title={tr("imggen.hl_note")} aria-label={tr("imggen.hl_note")}>
              ●
            </span>
          )}
        </summary>
        <div className="igen-grid">
          <Knobbed label={tr("imggen.steps")} on={reads("steps")} family={family} lock={lk("params")} extra={hl("params.steps")}>
            <input {...NO_AUTOFILL}
              className="ds-input"
              type="number"
              min={1}
              max={150}
              value={draft.steps}
              disabled={!reads("steps")}
              placeholder={stepsPh}
              onChange={(e) => patch({ steps: e.target.value })}
            />
          </Knobbed>
          <Knobbed label={tr("imggen.cfg")} on={reads("cfg")} family={family} lock={lk("params")} extra={hl("params.cfg")}>
            <input {...NO_AUTOFILL}
              className="ds-input"
              type="number"
              min={0}
              max={30}
              step={0.5}
              value={draft.cfg}
              disabled={!reads("cfg")}
              placeholder={cfgPh}
              onChange={(e) => patch({ cfg: e.target.value })}
            />
          </Knobbed>
          {offers("guidance", draft.guidance) && (
            <Knobbed label={tr("imggen.guidance")} on={knobOn("guidance")} family={family} lock={lk("params")} extra={hl("params.guidance")}>
              <input {...NO_AUTOFILL}
                className="ds-input"
                type="number"
                min={0}
                max={30}
                step={0.1}
                value={draft.guidance}
                disabled={!knobOn("guidance")}
                placeholder={ph(model?.params?.guidance)}
                onChange={(e) => patch({ guidance: e.target.value })}
              />
            </Knobbed>
          )}
          {offers("shift", draft.shift) && (
            <Knobbed label={tr("imggen.shift")} on={knobOn("shift")} family={family} lock={lk("params")} extra={hl("params.shift")}>
              <input {...NO_AUTOFILL}
                className="ds-input"
                type="number"
                min={0}
                max={100}
                step={0.5}
                value={draft.shift}
                disabled={!knobOn("shift")}
                placeholder={ph(model?.params?.shift)}
                onChange={(e) => patch({ shift: e.target.value })}
              />
            </Knobbed>
          )}
          {offers("clip_skip", draft.clipSkip) && (
            <Knobbed label={tr("imggen.clip_skip")} on={knobOn("clip_skip")} family={family} lock={lk("params")} extra={hl("params.clip_skip")}>
              <input {...NO_AUTOFILL}
                className="ds-input"
                type="number"
                min={1}
                max={12}
                step={1}
                value={draft.clipSkip}
                disabled={!knobOn("clip_skip")}
                placeholder={ph(model?.params?.clip_skip)}
                onChange={(e) => patch({ clipSkip: e.target.value })}
              />
            </Knobbed>
          )}
          <Knobbed label={tr("imggen.sampler")} on={reads("sampler")} family={family} lock={lk("params")} extra={hl("params.sampler")}>
            {/* The options are the AGENT's allow-list: a name it does not know is refused with
                400, and the catalogue overlay's silent fallback does not apply to a member's
                typed value (decision 4). */}
            <select
              className="ds-select"
              value={draft.sampler}
              disabled={!reads("sampler")}
              onChange={(e) => patch({ sampler: e.target.value })}
            >
              <option value="">{tr("imggen.model_default")}</option>
              {samplers.map((s) => (
                <option key={s} value={s}>
                  {s}
                </option>
              ))}
            </select>
          </Knobbed>
          <Knobbed label={tr("imggen.scheduler")} on={reads("scheduler")} family={family} lock={lk("params")} extra={hl("params.scheduler")}>
            <select
              className="ds-select"
              value={draft.scheduler}
              disabled={!reads("scheduler")}
              onChange={(e) => patch({ scheduler: e.target.value })}
            >
              <option value="">{tr("imggen.model_default")}</option>
              {schedulers.map((s) => (
                <option key={s} value={s}>
                  {s}
                </option>
              ))}
            </select>
          </Knobbed>
          <label className="igen-field">
            <span className="igen-label">{tr("imggen.seed_policy")}</span>
            <select
              className="ds-select"
              value={draft.seedPolicy}
              onChange={(e) => patch({ seedPolicy: e.target.value as ImagegenDraft["seedPolicy"] })}
            >
              <option value="random">{tr("imggen.seed_random")}</option>
              <option value="fixed">{tr("imggen.seed_fixed")}</option>
              <option value="sequence">{tr("imggen.seed_sequence")}</option>
            </select>
          </label>
          {draft.seedPolicy !== "random" && (
            <label className="igen-field">
              <span className="igen-label">{tr("imggen.seed")}</span>
              <input {...NO_AUTOFILL}
                className="ds-input"
                value={draft.seed}
                placeholder={tr("imggen.seed_ph")}
                onChange={(e) => patch({ seed: e.target.value })}
              />
            </label>
          )}
          <label className="igen-field">
            <span className="igen-label">{tr("imggen.batch")}</span>
            <input {...NO_AUTOFILL}
              className="ds-input"
              type="number"
              min={1}
              max={MAX_BATCH}
              value={draft.batchSize}
              onChange={(e) => patch({ batchSize: Math.max(1, Math.min(MAX_BATCH, Number(e.target.value) || 1)) })}
            />
            <span className="igen-hint">{tr("imggen.batch_hint")}</span>
          </label>
          <label className={"igen-field" + hl("op")}>
            <span className="igen-label">
              {tr("imggen.op")}
              {lk("op")}
            </span>
            {/* This MODEL's own ops (ADR 0094 decision 12), not the fixed OPS list — an Agent
                that predates the ADR sends no `ops` at all, and the fallback keeps every op
                selectable exactly as before (the same "no signal, assume the old shape" rule
                `knobs` already follows). */}
            <select className="ds-select" value={draft.op} onChange={(e) => patch({ op: e.target.value })}>
              {(model?.ops?.length ? model.ops : OPS).map((o) => (
                <option key={o} value={o}>
                  {tr(`imggen.op_${o}` as "imggen.op_generate")}
                </option>
              ))}
            </select>
          </label>
          <label className="igen-field">
            <span className="igen-label">{tr("imggen.out_dir")}</span>
            <input {...NO_AUTOFILL}
              className="ds-input"
              value={draft.outDir}
              placeholder={tr("imggen.out_dir_ph")}
              onChange={(e) => patch({ outDir: e.target.value })}
            />
          </label>
          <label className="igen-field">
            <span className="igen-label">{tr("imggen.label")}</span>
            <input {...NO_AUTOFILL}
              className="ds-input"
              value={draft.label}
              placeholder={tr("imggen.label_ph")}
              onChange={(e) => patch({ label: e.target.value })}
            />
          </label>
        </div>
        {isEdit && (
          <>
            {/* ADR 0094 decision 5 (P3): the ceiling is the chosen model's, because it is the
                family that decides how many references its template can read. Absent = an Agent
                from before the ADR, and 1 is what every route took then. */}
            <div className={"igen-lockwrap" + hl("inputs")}>
              {lk("inputs") && <span className="igen-lockrow">{lk("inputs")}</span>}
              <InputPicker
                paths={draft.inputs}
                max={model?.max_inputs ?? 1}
                onChange={(inputs) => patch({ inputs })}
              />
            </div>
            {/* The mask is one path, in the same currency and through the same drop zone as the
                references above. Only on an inpaint: on an edit the Agent has nowhere to put it,
                and the stored draft keeps the value for the next time the op comes back. */}
            {draft.op === "inpaint" && (
              <InputPicker
                paths={draft.mask.trim() ? [draft.mask.trim()] : []}
                max={1}
                label={tr("imggen.mask")}
                onChange={(p) => patch({ mask: p[0] ?? "" })}
              />
            )}
            {/* ADR 0094 decision 2: a family that does not read strength at all (its denoise is
                fixed by construction) does not draw the slider — the same "no candidate, don't
                offer a control that does nothing" rule the size field above follows. */}
            {reads("strength") && (
              <label className={"igen-field" + hl("strength")}>
                <span className="igen-label">
                  {tr("imggen.strength")}
                  {lk("strength")}
                </span>
                <Slider value={draft.strength} min={0} max={1} step={0.05} onChange={(v) => patch({ strength: v })} />
              </label>
            )}
          </>
        )}
        {locks && onToggleLock && (
          <fieldset className="igen-lockset">
            <legend className="igen-label">{tr("imggen.lockset")}</legend>
            {LOCKABLE.map((k) => (
              <label key={k} className="igen-fullsteps">
                <input type="checkbox" checked={locks.includes(k)} onChange={() => onToggleLock(k)} />
                {LOCK_LABEL[k] ? tr(LOCK_LABEL[k] as "imggen.prompt") : k}
              </label>
            ))}
          </fieldset>
        )}
      </details>

      <MaskEntry draft={draft} patch={patch} offer={maskCanvasOffer(provider, model)} onPaint={onPaintMask} />
      <div className="igen-actions">
        <button
          type="button"
          className="ui-btn"
          disabled={busy || trialFull || needsMask}
          title={
            needsMask
              ? tr("imggen.mask_needed")
              : trialFull
              ? tr("imggen.trial_full")
              : tr("imggen.trial_title") + (card?.trialSteps ? ` (${tr("imggen.family_trial", { n: card.trialSteps })})` : "")
          }
          onClick={onTrial}
        >
          <Icon name="beaker" /> {tr("imggen.trial")}
        </button>
        <label className="igen-fullsteps" title={tr("imggen.trial_full_steps_hint")}>
          <input type="checkbox" checked={draft.fullSteps} onChange={(e) => patch({ fullSteps: e.target.checked })} />
          {tr("imggen.trial_full_steps")}
        </label>
        <button
          type="button"
          className="ui-btn ui-btn-primary"
          disabled={busy || queueFull || needsMask}
          title={
            needsMask
              ? tr("imggen.mask_needed")
              : queueFull
              ? tr("imggen.queue_full")
              : tr("imggen.enqueue_title", { n: draft.jobs })
          }
          onClick={onEnqueue}
        >
          <Icon name="play" /> {tr("imggen.enqueue", { n: draft.jobs })}
        </button>
      </div>
    </div>
  );
}

/** A field that a family may not read: disabled, WITH the reason, never silently ignored. */
function Knobbed({
  label,
  on,
  family,
  lock,
  extra = "",
  children,
}: {
  label: string;
  on: boolean;
  family: string;
  lock?: ReactNode;
  extra?: string;
  children: React.ReactNode;
}) {
  const tr = useT();
  return (
    <label className={"igen-field" + (on ? "" : " igen-field--off") + extra}>
      <span className="igen-label">
        {label}
        {lock}
      </span>
      {children}
      {!on && <span className="igen-hint">{tr("imggen.knob_off", { family })}</span>}
    </label>
  );
}

/** Layer A's family card: dialect, quality chips, whether the negative reaches, the ranges
 *  (decision 7). Content only — the knobs it describes are still the Agent's word. */
function FamilyCardBlock({ model, onQuality }: { model: ImagegenModel; onQuality: (s: string) => void }) {
  const tr = useT();
  const card = familyFacts(model);
  return (
    <details className="igen-family" open>
      <summary>
        {tr("imggen.family")}: {model.family || "—"}
      </summary>
      {model.description && <p className="igen-family-desc">{model.description}</p>}
      {!card ? (
        <p className="igen-hint">{tr("imggen.family_unknown")}</p>
      ) : (
        <>
          {card.dialect && (
            <p>{tr(`imggen.family_dialect_${card.dialect}` as "imggen.family_dialect_tags")}</p>
          )}
          <p className="igen-hint">
            {[
              card.steps && tr("imggen.family_steps", { lo: card.steps[0], hi: card.steps[1] }),
              card.cfg && tr("imggen.family_cfg", { lo: card.cfg[0], hi: card.cfg[1] }),
              card.guidance && tr("imggen.family_guidance", { lo: card.guidance[0], hi: card.guidance[1] }),
              card.shift && tr("imggen.family_shift", { lo: card.shift[0], hi: card.shift[1] }),
              card.trialSteps && tr("imggen.family_trial", { n: card.trialSteps }),
            ]
              .filter(Boolean)
              .join(" · ")}
          </p>
          <p className="igen-hint">
            {tr(
              model.knobs && !model.knobs.includes("negative")
                ? "imggen.family_negative_no"
                : "imggen.family_negative_yes",
            )}
          </p>
          {card.quality.length > 0 && (
            <div className="igen-chips">
              <span className="igen-chips-cap">{tr("imggen.family_quality")}</span>
              {card.quality.map((q) => (
                <button key={q} type="button" className="ui-chip igen-chip" onClick={() => onQuality(q)}>
                  {q}
                </button>
              ))}
            </div>
          )}
        </>
      )}
      {(model.license_name || model.source_url) && (
        <p className="igen-hint">
          {model.license_name && (
            <>
              {tr("imggen.license")}:{" "}
              {model.license_url ? (
                <a href={model.license_url} target="_blank" rel="noreferrer noopener">
                  {model.license_name}
                </a>
              ) : (
                model.license_name
              )}
            </>
          )}
          {model.source_url && (
            <>
              {model.license_name ? " · " : ""}
              <a href={model.source_url} target="_blank" rel="noreferrer noopener">
                {tr("imggen.source")}
              </a>
            </>
          )}
        </p>
      )}
    </details>
  );
}

/**
 * The provider and model pickers. In the studio they sit in the pane's head; in the
 * studio-less pane, at the top of the form as before.
 */
export function ModelSelect({
  draft,
  patch,
  fleetProviders,
  provider,
  models,
  compact = false,
  modelLabel,
}: {
  draft: ImagegenDraft;
  patch: (p: Partial<ImagegenDraft>) => void;
  fleetProviders: ImagegenProvider[];
  provider: ImagegenProvider | null;
  models: ImagegenModel[];
  compact?: boolean;
  /** The model field's name where another "model" sits beside it (the attach dialog's agent's). */
  modelLabel?: string;
}) {
  const tr = useT();
  // ADR 0082 unresolved question 2: shown only when there is a REAL choice — one fleet row is
  // not a choice (the same "more than one" rule the model/LoRA pickers already follow). `value`
  // reads the ALREADY-RESOLVED `provider` prop (ImagegenView's resolveFleetProvider) rather than
  // re-deriving it here, the same "parent resolves, child reads" split `model` already follows.
  const providerKindLabel = (kind?: string): string =>
    kind === "comfy" ? tr("agents.image_kind_comfy") : kind === "openai-compat" ? tr("agents.image_kind_openai_compat") : "";
  return (
    <>
      {fleetProviders.length > 1 && (
        <label className={"igen-field" + (compact ? " compact" : "")}>
          <span className="igen-label">{tr("imggen.provider")}</span>
          <select className="ds-select" value={provider?.id || ""} onChange={(e) => patch({ providerId: e.target.value })}>
            {fleetProviders.map((p) => {
              const kindLabel = providerKindLabel(p.kind);
              return (
                <option key={p.id} value={p.id}>
                  {kindLabel ? `${p.id} (${kindLabel})` : p.id}
                </option>
              );
            })}
          </select>
        </label>
      )}
      <label className={"igen-field" + (compact ? " compact" : "")}>
        <span className="igen-label">{modelLabel || tr("imggen.model")}</span>
        <select
          className="ds-select"
          value={draft.model}
          disabled={!models.length}
          onChange={(e) => patch({ model: e.target.value })}
        >
          <option value="">{models.length ? tr("imggen.model_none") : tr("imggen.no_models")}</option>
          {/* The name, not the id (ADR 0090). The value stays the id — it is what the generation
              names — and an option has no room for both, so the id is dropped rather than
              doubled up: a member never sees an S3 key, so for them the id buys nothing. */}
          {models.map((m) => (
            <option key={m.id} value={m.id}>
              {m.label || m.id}
              {m.warm ? " ●" : ""}
            </option>
          ))}
        </select>
      </label>
    </>
  );
}

/** #1035's knobs: each read by one family, drawn and summarized only where it is declared. */
const ONE_FAMILY_KNOBS: readonly Knob[] = ["guidance", "shift", "clip_skip"];

/** The keys whose fields sit inside the folded details. */
const ADVANCED_KEYS: readonly StudioKey[] = ["params", "op", "inputs", "strength"];

/** The lock group's label for each lockable key; a key without one falls back to its name. */
const LOCK_LABEL: Partial<Record<StudioKey, string>> = {
  prompt: "imggen.prompt",
  negativePrompt: "imggen.negative",
  params: "imggen.lock_params",
  size: "imggen.size",
  loras: "imggen.loras",
  strength: "imggen.strength",
  op: "imggen.op",
  inputs: "imggen.inputs",
};

/** 🔒 beside a field the member locked against the agent (ADR 0100 decision 4). An indicator
 *  only: it sits inside the field's <label>, where anything clickable would also catch every
 *  click on the field's name. */
function LockBadge() {
  const tr = useT();
  return (
    <span className="igen-lock igen-lock--on" role="img" title={tr("imggen.lock_on")} aria-label={tr("imggen.lock_on")}>
      <Icon name="lock" />
    </span>
  );
}

/** The size as orientation chips (model default, portrait, square, landscape) over the row's
 *  own list. A shape with several candidates adds a select of just those; `draft.size` keeps its
 *  `WxH` form, and a value the list lacks (the agent's, an older draft's) is still shown. */
function SizeField({
  sizes,
  value,
  disabled,
  badge,
  extra,
  onChange,
}: {
  sizes: string[];
  value: string;
  disabled: boolean;
  badge: ReactNode;
  extra: string;
  onChange: (size: string) => void;
}) {
  const tr = useT();
  const groups = useMemo(() => sizesByShape(sizes), [sizes]);
  const cur = value.trim();
  const curShape = cur ? sizeShape(cur) : null;
  const alts = curShape ? (groups[curShape].includes(cur) ? groups[curShape] : [cur, ...groups[curShape]]) : [];
  const pick = (k: SizeShape) => {
    if (curShape !== k) onChange(groups[k][0]);
  };
  return (
    <div className={"igen-field igen-size" + extra} role="group" aria-label={tr("imggen.size")}>
      <span className="igen-label">
        {tr("imggen.size")}
        {badge}
      </span>
      <div className="igen-size-chips">
        <button type="button" className="ui-chip igen-chip" aria-pressed={!cur} disabled={disabled} onClick={() => onChange("")}>
          {tr("imggen.model_default")}
        </button>
        {SIZE_SHAPES.filter((k) => groups[k].length > 0 || curShape === k).map((k) => (
          <button
            key={k}
            type="button"
            className="ui-chip igen-chip"
            aria-pressed={curShape === k}
            disabled={disabled}
            onClick={() => pick(k)}
          >
            <span className={"igen-shape igen-shape-" + k} aria-hidden="true" />
            {tr(`imggen.size_${k}` as "imggen.size_square")}
          </button>
        ))}
      </div>
      {alts.length > 1 ? (
        <select
          className="ds-select igen-size-alt"
          aria-label={tr("imggen.size_exact")}
          value={cur}
          disabled={disabled}
          onChange={(e) => onChange(e.target.value)}
        >
          {alts.map((s) => (
            <option key={s} value={s}>
              {s}
            </option>
          ))}
        </select>
      ) : (
        cur && <span className="igen-hint">{cur}</span>
      )}
      {disabled && <span className="igen-hint">{tr("imggen.size_from_input")}</span>}
    </div>
  );
}
