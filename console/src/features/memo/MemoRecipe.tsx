// A message's own run recipe (agent, model, effort; ADR 0137 addendum, #4845): the badge that says
// a message does not follow the category's setting, and the editor row that sets it. A field left
// empty follows the category, so a message with no badge runs exactly as before.
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { useT } from "../../lib/i18n/index.ts";
import { scheduledKinds } from "../../agents/registry.ts";
import { kindOfferedForRuns, runCreateOk, savedBindingGone, savedRouteOf, usedUpRunKinds } from "../../agents/launchAccess.ts";
import { useSettings } from "../../lib/settings.ts";
import { UsedUpKindHints } from "../repos/UsedUpKindHints.tsx";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { savedModelFits, savedModelRule, useHeldBindings } from "../repos/savedDefault.ts";
import { SavedDefaultHints } from "../repos/SavedDefaultHints.tsx";
import { useMemberCatalog } from "../settings/credentials/memberCatalog.ts";
import type { Memo } from "../../types/memo.ts";
import { hasRecipe, recipeParts } from "./queues.ts";

export const RECIPE_EFFORTS = ["low", "medium", "high", "xhigh", "max"];

type Recipe = Pick<Memo, "agentKind" | "model" | "effort" | "route">;

/** The recipe as one line: "codex · gpt-x · high"; the route is told apart by its word. */
export function recipeLine(m: Recipe, route: (r: string) => string): string {
  return [m.agentKind, m.model, m.effort, m.route ? route(m.route) : ""].filter((v): v is string => !!v).join(" · ");
}

/** Nothing for a message that follows the category's setting. */
export function MemoRecipeBadge({ memo, className = "memo-qorigin memo-qrecipe" }: { memo: Recipe; className?: string }) {
  const tr = useT();
  if (!hasRecipe(memo) || recipeParts(memo).length === 0) return null;
  const line = recipeLine(memo, (r) => tr("memo.recipe_route", { route: r }));
  return (
    <span className={className} title={tr("memo.recipe_badge_title", { value: line })} data-recipe-badge="">
      {line}
    </span>
  );
}

export interface RecipeDraft {
  agentKind: string;
  model: string;
  effort: string;
}

export const recipeDraftOf = (m: Recipe): RecipeDraft => ({ agentKind: m.agentKind ?? "", model: m.model ?? "", effort: m.effort ?? "" });

/** The fields the member changed, to send in a patch (absent keeps one, "" clears it). */
export function recipePatch(was: RecipeDraft, now: RecipeDraft): Partial<RecipeDraft> {
  const out: Partial<RecipeDraft> = {};
  const model = now.model.trim();
  const effort = now.effort.trim();
  if (now.agentKind !== was.agentKind) out.agentKind = now.agentKind;
  if (model !== was.model) out.model = model;
  if (effort !== was.effort) out.effort = effort;
  return out;
}

interface FieldsProps {
  value: RecipeDraft;
  onChange: (v: RecipeDraft) => void;
  /** The category's own agent, said in the empty choice. */
  categoryAgent: string;
  /** The note is being moved out of every auto-run category: its own setting is dropped. */
  dropped?: boolean;
  /** False while the category's queue settings are unread or in doubt: what the note inherits is
   *  then unknown. */
  categoryKnown?: boolean;
  /** The note names a route of its own: it outranks the category's, so what a run carries is known
   *  whatever the settings say. */
  ownRoute?: boolean;
  /** The route a run on that agent would carry (the Control Plane's memorecipe.Effective). */
  routeFor?: (kind: string) => string | undefined;
}

/** The editor row: agent (default "category setting"), model and effort. */
export function MemoRecipeFields({ value, onChange, categoryAgent, dropped, categoryKnown = true, ownRoute = false, routeFor = () => undefined }: FieldsProps) {
  const tr = useT();
  const running = useWorkspaceStore((st) => st.state) === "running";
  const catalog = useMemberCatalog(running);
  // The kinds the credential policy allows and a run would start, with its route or with none; the
  // one the memo already names stays on offer, so opening an edit never rewrites it.
  const settings = useSettings();
  const savedRoute = (k: string) => savedRouteOf(settings.agentLaunchDefaults[k]?.route);
  const restricted = !!catalog.restricted;
  const identity = useTenantStore((st) => `${st.tenant}|${st.identityRev}`);
  const held = useHeldBindings(restricted ? scheduledKinds.map((k) => savedRoute(k)?.route) : [], identity);
  const offered = (k: string) => kindOfferedForRuns(k, catalog.kinds) && runCreateOk(k, catalog.kinds, routeFor(k), savedRoute(k), restricted);
  const allowed: string[] = scheduledKinds.filter(
    (k) => offered(k) && runCreateOk(k, catalog.kinds, routeFor(k), savedRoute(k), restricted, held),
  );
  // Both hints below read the route a run carries, so they wait for the category's settings like
  // the model warning does: unread, the category may carry a route of its own. A route the note
  // names itself needs no wait.
  const routeKnown = categoryKnown || ownRoute;
  const staleDefaults = dropped || !routeKnown ? [] : scheduledKinds.filter((k) => offered(k) && !allowed.includes(k));
  const kinds = value.agentKind && !allowed.includes(value.agentKind) ? [value.agentKind, ...allowed] : allowed;
  // Only what the note itself chooses is judged: an empty model on the category's agent runs the
  // category's, which its settings dialog judges. A note naming another agent takes none of it.
  const agent = value.agentKind || categoryAgent;
  const ownModel = value.model.trim();
  const otherAgent = !!categoryAgent && !!value.agentKind && value.agentKind !== categoryAgent;
  // A run naming a route does not use the saved default, and whether one is inherited from the
  // category is unknown until its settings are read and current.
  const judged = categoryKnown && !dropped && !!(ownModel || otherAgent) && !routeFor(agent);
  // A default whose connection is gone takes no model at all. Said even when that left the agent
  // with no usable route, and so off the list the hints are otherwise drawn from.
  const gone = judged && restricted && savedBindingGone(savedRoute(agent), held);
  const hinted: string[] = gone && !(staleDefaults as string[]).includes(agent) ? [...staleDefaults, agent] : staleDefaults;
  const modelRule = judged && !gone ? savedModelRule(agent, catalog.kinds?.get(agent), savedRoute(agent), restricted) : null;
  const modelMisfit = !savedModelFits(modelRule, ownModel);
  // Nothing to say of an agent whose setting is being dropped anyway.
  const goneUsedUp = dropped || !routeKnown
    ? []
    : usedUpRunKinds(catalog.kinds, restricted, routeFor, (k) => savedRoute(k)?.route).filter((u) => (scheduledKinds as string[]).includes(u.kind));
  return (
    <fieldset className="memo-edit-recipe">
      <legend>{tr("memo.recipe_label")}</legend>
      <div className="memo-edit-recipe-row">
        <select aria-label={tr("memo.q_agent")} value={value.agentKind} onChange={(e) => onChange({ ...value, agentKind: e.target.value })}>
          <option value="">{categoryAgent ? tr("memo.recipe_default_with", { value: categoryAgent }) : tr("memo.recipe_default")}</option>
          {kinds.map((k) => (
            <option key={k} value={k}>
              {k}
            </option>
          ))}
        </select>
        <input {...NO_AUTOFILL}
          type="text"
          aria-label={tr("memo.q_model")}
          value={value.model}
          placeholder={tr("memo.recipe_model_ph")}
          spellCheck={false}
          onChange={(e) => onChange({ ...value, model: e.target.value })}
        />
        <input {...NO_AUTOFILL}
          type="text"
          list="memo-recipe-efforts"
          aria-label={tr("memo.q_effort")}
          value={value.effort}
          placeholder={tr("memo.recipe_effort_ph")}
          spellCheck={false}
          onChange={(e) => onChange({ ...value, effort: e.target.value })}
        />
        <datalist id="memo-recipe-efforts">
          {RECIPE_EFFORTS.map((x) => (
            <option key={x} value={x} />
          ))}
        </datalist>
      </div>
      {modelMisfit && <div className="ui-field-hint ui-field-hint--warn memo-recipe-model-misfit">{tr("memo.q_model_saved_default", { agent })}</div>}
      <UsedUpKindHints usedUp={goneUsedUp} />
      <SavedDefaultHints kinds={hinted} />
      <div className="memo-edit-hint">{tr(dropped ? "memo.recipe_dropped" : "memo.recipe_hint")}</div>
    </fieldset>
  );
}
