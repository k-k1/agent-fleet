import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { api, getTenant, getUser } from "../../core/api/client.ts";
import { useT } from "../../lib/i18n/index.ts";
import { useSettings } from "../../lib/settings.ts";
import { waitPrefsSaved } from "../../lib/settings/sync.ts";
import { useHiddenModel } from "../../lib/agentModels.ts";
import { useSettingsUI } from "../settings/store.ts";
import { useDebounced } from "../../lib/useDebounced.ts";

/** GET /api/{kind}/launch-defaults (codex: workspace/agent/internal/agents/codex/launch_defaults.go). */
export interface SavedLaunchDefaults {
  model: string;
  effort: string;
  /** The Agent's saved "remember" preference, which decides whether a launch clears the values. */
  remembered: boolean;
  /** What the launch directory's project config pins. It wins over the two above. */
  projectModel: string;
  projectEffort: string;
  /** A new worktree's pins come from a fetched tip; a failed pull at launch keeps the local ones. */
  projectAsFetched: boolean;
  /** Why the model that would start cannot be told: "profile", "project", or "" when it can. */
  unknown: string;
  /** False for an Agent that has not restarted yet: it reads no project config. */
  checked: boolean;
  /** What a catalog read made for this answer says about `model` and `projectModel`; null when the
   *  answer was not asked to check, or no read after the files were read succeeded. */
  modelCatalog: CatalogVerdict | null;
  projectModelCatalog: CatalogVerdict | null;
}

/** One model against Codex's catalog: `retiring` is the picker's mark (the CLI's upgrade notice or
 *  models.dev's deprecated status). */
export interface CatalogVerdict {
  listed: boolean;
  retiring: boolean;
}

/** Where the session would start, as the dialog has it: the project config that applies depends
 *  on it. Empty for home. */
export interface LaunchPlace {
  repo?: string;
  subdir?: string;
  /** An existing space's folder. */
  space?: string;
  /** The launch makes a space: it is empty, but a repository above it can still pin a model. */
  newSpace?: boolean;
  /** Set for a launch into a new worktree: the base it forks from ("" = the copy's HEAD), or with
   *  `existing` the branch it checks out. `branch` is the name typed for a new branch; it names
   *  the folder, whose trust entry can switch the project's config off. */
  worktree?: { ref: string; existing: boolean; branch?: string };
}

function placeQuery(at: LaunchPlace, check = false): string {
  const q = new URLSearchParams();
  if (at.repo) q.set("repo", at.repo);
  if (at.subdir) q.set("subdir", at.subdir);
  if (at.space) q.set("space", at.space);
  if (at.newSpace) q.set("new_space", "1");
  if (at.worktree) {
    q.set("worktree", "1");
    q.set("ref", at.worktree.ref);
    if (at.worktree.existing) q.set("existing", "1");
    else if (at.worktree.branch) q.set("branch", at.worktree.branch);
  }
  if (check) q.set("check", "1");
  const s = q.toString();
  return s ? `?${s}` : "";
}

function parseVerdict(v: unknown): CatalogVerdict | null {
  const r = v as Partial<Record<keyof CatalogVerdict, unknown>> | null;
  return r && typeof r.listed === "boolean" && typeof r.retiring === "boolean" ? { listed: r.listed, retiring: r.retiring } : null;
}

function parseSaved(d: unknown): SavedLaunchDefaults | null {
  const r = d as Partial<Record<keyof SavedLaunchDefaults, unknown>> | null;
  if (!r || typeof r.model !== "string" || typeof r.effort !== "string" || typeof r.remembered !== "boolean") return null;
  const str = (v: unknown) => (typeof v === "string" ? v : "");
  return {
    model: r.model,
    effort: r.effort,
    remembered: r.remembered,
    projectModel: str(r.projectModel),
    projectEffort: str(r.projectEffort),
    projectAsFetched: r.projectAsFetched === true,
    unknown: str(r.unknown),
    checked: typeof r.unknown === "string",
    modelCatalog: parseVerdict(r.modelCatalog),
    projectModelCatalog: parseVerdict(r.projectModelCatalog),
  };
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
 *  its own answer lands, and a late answer for an earlier key is never shown. `ask` may show a
 *  first answer through `early` before it settles on its last; `early` returns false once the
 *  question is no longer current, so `ask` can stop before asking more. */
function useAnswer<T>(key: string, ask: (early: (value: T) => boolean) => Promise<T>): T | null {
  const [held, setHeld] = useState<{ key: string; value: T } | null>(null);
  // Set at commit: an effect's cleanup runs later, so `alive` alone still says true for a question
  // the screen has already left.
  const committed = useRef<string | null>(key);
  useLayoutEffect(() => {
    committed.current = key;
    return () => {
      committed.current = null;
    };
  }, [key]);
  useEffect(() => {
    let alive = true;
    const show = (value: T) => {
      const current = alive && committed.current === key;
      if (current) setHeld({ key, value });
      return current;
    };
    void ask(show).then(show);
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- key names every input of ask
  }, [key]);
  return held?.key === key ? held.value : null;
}

interface Props {
  /** A kind whose registry entry sets savedLaunchDefaults. */
  kind: string;
  /** The model the launch will send; the saved one applies only when this is "" (Default). */
  model: string;
  /** The reasoning level the launch will send, after the Settings default is applied. */
  effort: string;
  at: LaunchPlace;
}

/** CodexSavedDefaultHint names what Codex's config holds for a new session left on Default. With
 *  no model in the launch, Codex takes a configured `model` before its catalog recommendation, so
 *  without this line the first reply is where a member learns the session runs an older pin. A
 *  project's .codex/config.toml wins over the user's saved value, and the "remember" setting clears
 *  only the latter. Where the Agent cannot tell which applies, the line says that instead. Mount it
 *  only for a kind with savedLaunchDefaults.
 *  Whether the catalog still lists the model, or marks it retiring, comes from a second read of the
 *  same question, made after the first lands, in which the Agent judges each value against Codex's
 *  own latest fetch of the catalog: the Console's list is cached for the whole load and the
 *  Agent's for a minute, and a pin saved from a Terminal can be newer than either. Until that
 *  answer lands, or when it has no verdict, nothing is said about it. */
export function CodexSavedDefaultHint({ kind, model, effort, at }: Props) {
  const tr = useT();
  const { codexRememberDefaults } = useSettings();
  const tick = useFocusTick();
  const asker = askerKey();
  const rememberGen = useChangeCount(codexRememberDefaults);
  // A typed branch name is asked about once it settles, not on every key. Until then the held
  // answer of a new-branch launch is about another folder, so nothing is shown.
  const typed = at.worktree && !at.worktree.existing ? (at.worktree.branch ?? "") : "";
  const branch = useDebounced(typed, 300, at.repo);
  const place = at.worktree ? { ...at, worktree: { ...at.worktree, branch } } : at;
  const query = placeQuery(place);
  // Back at an earlier location the files may have changed, so its held answer is not current.
  const placeGen = useChangeCount(query);
  // A just-flipped "remember" reaches the Agent through a debounced save, so the read waits for
  // it: before that, the answer's `remembered` describes the old setting. A save that does not
  // land shows nothing.
  const read = (q: string): Promise<SavedLaunchDefaults | null> =>
    api(`api/${kind}/launch-defaults${q}`).then((d: unknown) => parseSaved(d), () => null);
  const held = useAnswer<SavedLaunchDefaults | null>(`${kind}\n${asker}\n${rememberGen}\n${tick}\n${placeGen}\n${query}`, async (early) => {
    if (!(await waitPrefsSaved())) return null;
    const plain = await read(query);
    if (!plain || plain.unknown || !(plain.model || plain.projectModel)) return plain;
    // The checked read waits on a CLI run (about 2 s), so the plain one names the model first. It
    // is sent only now, so it reads the files later and never takes the line back to an older
    // pin; every value then comes from it, so a verdict sits only beside the value it judged.
    // A dialog closed or moved elsewhere meanwhile has no use for a CLI run.
    if (!early(plain)) return plain;
    return (await read(placeQuery(place, true))) ?? plain;
  });
  const settling = at.worktree && !at.worktree.existing && branch !== typed;
  const saved = settling ? null : held;
  const open = model === "" && !saved?.unknown ? saved : null;
  // Both this tab's setting and the Agent's saved copy must say remember: the launch clears the
  // user's values when the Agent's copy is off, and this tab's newer choice is on its way there.
  const user = codexRememberDefaults && open?.remembered ? open : null;
  const projectModel = open?.projectModel ?? "";
  const userModel = projectModel ? "" : (user?.model ?? "");
  const projectEffort = effort === "" ? (open?.projectEffort ?? "") : "";
  const userEffort = effort === "" && !projectEffort ? (user?.effort ?? "") : "";
  const pinned = projectModel || userModel;
  const hidden = useHiddenModel(kind, pinned);

  if (model === "" && saved?.unknown) {
    const profile = saved.unknown === "profile";
    return (
      <span className={"ui-field-hint" + (profile ? " ui-field-hint--warn" : "")} role="status">
        {profile ? tr("launch.codex_unknown_profile") : tr("launch.codex_unknown_project")}
      </span>
    );
  }

  const projectLine = projectModel
    ? projectEffort
      ? tr("launch.codex_project_model_effort", { model: projectModel, effort: projectEffort })
      : tr("launch.codex_project_model", { model: projectModel })
    : projectEffort
      ? tr("launch.codex_project_effort", { effort: projectEffort })
      : "";
  const userLine = userModel
    ? userEffort
      ? tr("launch.codex_saved_model_effort", { model: userModel, effort: userEffort })
      : tr("launch.codex_saved_model", { model: userModel })
    : userEffort
      ? tr("launch.codex_saved_effort", { effort: userEffort })
      : "";
  // The sentence that names the model comes first.
  const lines = (userModel ? [userLine, projectLine] : [projectLine, userLine]).filter(Boolean);
  if (open && !open.checked && lines.length) lines.push(tr("launch.codex_saved_unchecked"));
  // Shown even alone: the fetched tip may have dropped a pin the local copy still has.
  if (open?.projectAsFetched) lines.push(tr("launch.codex_project_as_fetched"));
  if (!lines.length) return null;

  // An excluded model is refused only when named at launch; left on Default it still runs.
  const verdict = projectModel ? open?.projectModelCatalog : userModel ? open?.modelCatalog : null;
  const warning = [
    pinned && hidden ? tr("launch.codex_saved_hidden") : "",
    // "Not listed" says more than "retiring", which models.dev can mark on an unlisted id too.
    verdict && !verdict.listed ? tr("launch.codex_saved_unlisted") : verdict?.retiring ? tr("launch.codex_saved_retiring") : "",
  ]
    .filter(Boolean)
    .join(" ");
  return (
    <span className={"ui-field-hint" + (warning ? " ui-field-hint--warn" : "")} role="status">
      {lines.join(" ")}
      {warning && <> {warning}</>}{" "}
      <button type="button" className="linklike" onClick={() => useSettingsUI.getState().openSettings("agents", { target: kind })}>
        {tr("launch.codex_saved_settings")}
      </button>
    </span>
  );
}
