import { useEffect, useRef, useState } from "react";
import { api, getTenant, getUser } from "../../core/api/client.ts";
import { useT } from "../../lib/i18n/index.ts";
import { useSettings } from "../../lib/settings.ts";
import { waitPrefsSaved } from "../../lib/settings/sync.ts";
import { useHiddenModel } from "../../lib/agentModels.ts";
import { useSettingsUI } from "../settings/store.ts";

/** GET /api/{kind}/launch-defaults (codex: workspace/agent/internal/agents/codex/launch_defaults.go). */
export interface SavedLaunchDefaults {
  model: string;
  effort: string;
  /** The Agent's saved "remember" preference, which decides whether a launch clears the values. */
  remembered: boolean;
  /** With ?check=1 only, from a catalog read made for that request; absent when nothing is known. */
  listed?: boolean;
  retiring?: boolean;
}

function parseSaved(d: unknown): SavedLaunchDefaults | null {
  const r = d as Partial<Record<keyof SavedLaunchDefaults, unknown>> | null;
  if (!r || typeof r.model !== "string" || typeof r.effort !== "string" || typeof r.remembered !== "boolean") return null;
  const out: SavedLaunchDefaults = { model: r.model, effort: r.effort, remembered: r.remembered };
  if (typeof r.listed === "boolean") out.listed = r.listed;
  if (typeof r.retiring === "boolean") out.retiring = r.retiring;
  return out;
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

/** useChangeCount counts the changes of v, counted in the render that sees them. An answer keyed by
 *  the count rather than by v is not taken for current again when v goes off and back on, while
 *  the read for the new value is still pending. */
function useChangeCount(v: unknown): number {
  const seen = useRef({ v, n: 0 });
  if (seen.current.v !== v) seen.current = { v, n: seen.current.n + 1 };
  return seen.current.n;
}

/** useAnswer runs `ask` for one question and returns its answer only while that question is still
 *  the current one: `key` names everything the answer depends on, so a new key shows nothing until
 *  its own answer lands, and a late answer for an earlier key is never shown. */
function useAnswer<T>(key: string | null, ask: () => Promise<T>): T | null {
  const [held, setHeld] = useState<{ key: string; value: T } | null>(null);
  useEffect(() => {
    if (key === null) return;
    let alive = true;
    void ask().then((value) => alive && setHeld({ key, value }));
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- key names every input of ask
  }, [key]);
  return key !== null && held?.key === key ? held.value : null;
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
 *  user layer, and only the user layer is read. Mount it only for a kind with savedLaunchDefaults.
 *
 *  Two reads: the saved values (a file read, shown at once), then for a saved model a catalog
 *  verdict the Agent makes from a read of its own (?check=1, about 2 s). The Console's own model
 *  list is cached for the whole load and the Agent's for a minute, and a model saved from a
 *  Terminal can be newer than either. */
export function CodexSavedDefaultHint({ kind, model, effort }: Props) {
  const tr = useT();
  const { codexRememberDefaults } = useSettings();
  const tick = useFocusTick();
  const asker = askerKey();
  const rememberGen = useChangeCount(codexRememberDefaults);
  // A just-flipped "remember" reaches the Agent through a debounced save, so the read waits for
  // it: before that, the answer's `remembered` describes the old setting. A save that does not
  // land shows nothing.
  const saved = useAnswer(`${kind}\n${asker}\n${rememberGen}\n${tick}`, async () =>
    (await waitPrefsSaved()) ? parseSaved(await api(`api/${kind}/launch-defaults`).catch(() => null)) : null,
  );
  // Both this tab's setting and the Agent's saved copy must say remember: the launch clears the
  // values when the Agent's copy is off, and this tab's newer choice is on its way there.
  const applies = codexRememberDefaults && model === "" && !!saved?.remembered;
  const pinned = applies ? saved.model : "";
  const pinnedEffort = applies && effort === "" ? saved.effort : "";
  const hidden = useHiddenModel(kind, pinned);
  const checked = useAnswer(pinned ? `${kind}\n${asker}\n${pinned}\n${tick}` : null, async () =>
    parseSaved(await api(`api/${kind}/launch-defaults?check=1`).catch(() => null)),
  );
  // A verdict about another model (the file changed between the two reads) says nothing here.
  const verdict = checked?.model === pinned ? checked : null;
  if (!pinned && !pinnedEffort) return null;

  const text = pinned
    ? pinnedEffort
      ? tr("launch.codex_saved_model_effort", { model: pinned, effort: pinnedEffort })
      : tr("launch.codex_saved_model", { model: pinned })
    : tr("launch.codex_saved_effort", { effort: pinnedEffort });
  const warning = !pinned
    ? ""
    : hidden
      ? tr("launch.codex_saved_hidden")
      : verdict?.listed === false
        ? tr("launch.codex_saved_unlisted")
        : verdict?.retiring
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
