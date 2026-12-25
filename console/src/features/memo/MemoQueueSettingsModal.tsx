// The auto-run settings of one memo category (ADR 0137 §3, §6, §10): the standing instruction, the
// consumer (agent, model, effort), the spend limit, a new worktree per run, how many sessions
// run at once, how many messages go to one session, when it runs by itself (any time, a time
// window, or once enough notes are waiting), runs per day, when a run counts as overdue, and on
// or off. Written through the Console only; nothing in the workspace can create or change them.
//
// A save replaces the whole row, so draftBody sends every setting the dialog loaded, including
// the route it does not show. The read-only state (paused, noReportAt, ...) is never sent.
// It names the revision of the settings the form was opened on, and the Control Plane refuses it
// when those are no longer the current ones.
//
// When the category belongs to a repository, the dialog also offers the repository settings card
// (MemoRepoSettingsCard): the difference from .agent-fleet/autorun.yaml, its approval, the export.
//
// With the tenant's switch off the dialog says so instead of offering to save. Removing the
// settings stays possible then: the Control Plane does not gate DELETE.
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { useEffect, useMemo, useRef, useState } from "react";
import { Modal } from "../../ui/Modal.tsx";
import { Button } from "../../ui/Button.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { t, useT, type MsgKey } from "../../lib/i18n/index.ts";
import { errText } from "../../core/api/client.ts";
import { scheduledKinds } from "../../agents/registry.ts";
import { kindOfferedForRuns, runCreateOk, usedUpRunKinds, savedBindingGone, savedRouteOf } from "../../agents/launchAccess.ts";
import { useSettings } from "../../lib/settings.ts";
import { UsedUpKindHints } from "../repos/UsedUpKindHints.tsx";
import { savedModelFits, savedModelRule, useHeldBindings } from "../repos/savedDefault.ts";
import { SavedDefaultHints } from "../repos/SavedDefaultHints.tsx";
import { useTenantStore } from "../../core/store/tenant.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { useMemberCatalog } from "../settings/credentials/memberCatalog.ts";
import type { MemoQueue } from "../../types/memo.ts";
import { memoQueueDelete, memoQueuePut } from "./api.ts";
import { isRepositoryBucket, isSpaceBucket, readQueue } from "./queues.ts";
import { queueScope, useQueueSettingsCache } from "./queueSettingsCache.ts";
import { FieldLabel } from "../../ui/FieldLabel.tsx";
import { MemoRepoSettingsCard } from "./MemoRepoSettingsCard.tsx";
import {
  QUEUE_BATCH_MAX,
  QUEUE_CONTINUATION_MAX,
  QUEUE_FIRES_PER_DAY_MAX,
  QUEUE_INSTRUCTION_MAX_BYTES,
  QUEUE_MAX_ACTIVE_MAX,
  QUEUE_OPEN_AFTER_MAX,
  QUEUE_SPEND_MAX,
  QUEUE_TIDY_DESTINATIONS_MAX,
  QUEUE_TASK_HOURS_MAX,
  QUEUE_WINDOW_MAX_MINUTES,
  type RunMode,
  draftBody,
  draftErrors,
  draftOf,
} from "./queues.ts";

const EFFORTS = ["low", "medium", "high", "xhigh", "max"];
const RUN_MODES: { mode: RunMode; label: MsgKey; hint: MsgKey }[] = [
  { mode: "always", label: "memo.q_when_always", hint: "memo.q_when_always_hint" },
  { mode: "window", label: "memo.q_when_window", hint: "memo.q_when_window_hint" },
  { mode: "threshold", label: "memo.q_when_threshold", hint: "memo.q_when_threshold_hint" },
];

interface Props {
  categoryName: string;
  categoryId: string;
  /** The repository the category belongs to; "" = the common bucket and spaces/<folder> = a space,
   *  neither of which has a settings file. */
  repo: string;
  /** The category's current settings; undefined = it has none yet. */
  queue: MemoQueue | undefined;
  tenantEnabled: boolean;
  /** The member's other auto-run categories: where a tidy may move a message to. */
  destinations: { id: string; label: string }[];
  onClose: () => void;
  /** Saved or removed: the caller refetches. */
  onChanged: () => void;
}

export function MemoQueueSettingsModal(props: Props) {
  const tr = useT();
  // An approval whose answer was lost may have changed these settings without the cached row
  // knowing: a form built from that row could save the old values back. It opens once a read
  // begun after the approval has landed, from the row that read brought.
  const unsure = useQueueSettingsCache((st) => st.unsure.includes(props.categoryId));
  if (unsure) {
    return (
      <Modal title={tr("memo.autorun_settings_title", { name: props.categoryName })} onClose={props.onClose} className="memo-q-modal">
        <div className="ui-modal-body">
          <div className="ui-field-hint" role="status">
            {tr("memo.q_rereading")}
          </div>
        </div>
        <footer className="ui-modal-foot">
          <Button variant="ghost" onClick={props.onClose} type="button">
            {tr("common.close")}
          </Button>
        </footer>
      </Modal>
    );
  }
  return <QueueSettingsForm {...props} />;
}

function QueueSettingsForm({ categoryName, categoryId, repo, queue, tenantEnabled, destinations, onClose, onChanged }: Props) {
  const tr = useT();
  const toast = useToast();
  const askConfirm = useConfirm();
  const [initial, setInitial] = useState(() => {
    // A destination that is no longer an auto-run category would make the save fail: leave it out.
    const d = draftOf(queue);
    return { ...d, tidyDestinations: d.tidyDestinations.filter((id) => destinations.some((x) => x.id === id)) };
  });
  const [draft, setDraft] = useState(initial);
  // Of the settings the draft was made from. `queue` follows the cache while the form is open: a
  // later row's revision would let the old draft through.
  const [revision] = useState(() => queue?.revision ?? "");
  const [busy, setBusy] = useState(false);
  // An approval of repository settings is on its way (MemoRepoSettingsCard): nothing else in the
  // dialog writes or closes until it lands.
  const [repoBusy, setRepoBusy] = useState(false);
  // An approval saved (or may have saved) the settings: the draft predates it and is never sent,
  // even if the dialog is still on screen until the caller closes it.
  const [stale, setStale] = useState(false);
  // A save was refused because the settings are no longer the ones this form was opened on (the
  // scope it was sent in). The form stays so that what was typed can be copied out; nothing more
  // is written from it.
  const [outdated, setOutdated] = useState<string | null>(null);
  const dirty = useMemo(() => JSON.stringify(draft) !== JSON.stringify(initial), [draft, initial]);
  // Errors show once the person has tried to save, so an untouched form is not red.
  const [tried, setTried] = useState(false);
  const errors = useMemo(() => draftErrors(draft), [draft]);
  const set = <K extends keyof typeof draft>(k: K, v: (typeof draft)[K]) => setDraft((d) => ({ ...d, [k]: v }));
  // Only the kinds the credential policy allows and the member has not switched off (ADR 0138
  // D10a), from the live catalogue; none without a fresh answer. The queue's own kind stays, so
  // an edit of another field never rewrites it.
  const running = useWorkspaceStore((st) => st.state) === "running";
  const catalog = useMemberCatalog(running);
  // A queue's runs name no route unless its settings already carry one for its own agent, so a
  // kind the policy would refuse such a create of is not offered.
  const settings = useSettings();
  const savedRoute = (k: string) => savedRouteOf(settings.agentLaunchDefaults[k]?.route);
  const namedRoute = (k: string) => (queue?.route && k === (queue.agentKind || "claude") ? queue.route : undefined);
  const restricted = !!catalog.restricted;
  const identity = useTenantStore((st) => `${st.tenant}|${st.identityRev}`);
  const held = useHeldBindings(restricted ? scheduledKinds.map((k) => savedRoute(k)?.route) : [], identity);
  const offered = (k: string) => kindOfferedForRuns(k, catalog.kinds) && runCreateOk(k, catalog.kinds, namedRoute(k), savedRoute(k), restricted);
  const allowed: string[] = scheduledKinds.filter(
    (k) => offered(k) && runCreateOk(k, catalog.kinds, namedRoute(k), savedRoute(k), restricted, held),
  );
  const staleDefaults = scheduledKinds.filter((k) => offered(k) && !allowed.includes(k));
  // A run with no route of its own runs on the saved default, and a Bedrock one takes only its own
  // models: an empty or ordinary model in this field would refuse every run.
  // A default whose connection is gone takes no model at all: its own hint says so. Judged on the
  // saved binding itself as well: when it names the only profile, the agent has no usable route
  // left and is not among the stale defaults, yet the connection is just as gone.
  const bindingGone = !namedRoute(draft.agentKind) && restricted && savedBindingGone(savedRoute(draft.agentKind), held);
  const goneDefault = bindingGone || (staleDefaults as string[]).includes(draft.agentKind);
  const hintedDefaults: string[] = bindingGone && !(staleDefaults as string[]).includes(draft.agentKind) ? [...staleDefaults, draft.agentKind] : staleDefaults;
  const modelRule = namedRoute(draft.agentKind) || goneDefault
    ? null
    : savedModelRule(draft.agentKind, catalog.kinds?.get(draft.agentKind), savedRoute(draft.agentKind), restricted);
  const modelMisfit = !savedModelFits(modelRule, draft.model.trim());
  const kinds = allowed.includes(draft.agentKind) ? allowed : [draft.agentKind, ...allowed];
  // A new queue starts on an agent nobody chose. Once, on the first answer and only while the form
  // is untouched, it is moved off one this member cannot run; never after, so a choice stays.
  const answered = !!catalog.kinds;
  const replacement = allowed.includes(draft.agentKind) ? "" : (allowed[0] ?? "");
  const startSettled = useRef(false);
  useEffect(() => {
    if (!answered || startSettled.current) return;
    startSettled.current = true;
    if (queue || dirty || !replacement) return;
    setInitial((d) => ({ ...d, agentKind: replacement }));
    setDraft((d) => ({ ...d, agentKind: replacement }));
  }, [answered, replacement, queue, dirty]);
  // The connections are read after the catalogue, so this can turn up once the start is settled.
  useEffect(() => {
    if (queue || dirty || !goneDefault || !replacement) return;
    setInitial((d) => ({ ...d, agentKind: replacement }));
    setDraft((d) => ({ ...d, agentKind: replacement }));
  }, [goneDefault, replacement, queue, dirty]);
  // Named even while the queue's own kind keeps it listed: every run is refused until the reset.
  const goneUsedUp = usedUpRunKinds(catalog.kinds, restricted, namedRoute, (k) => savedRoute(k)?.route).filter((u) =>
    (scheduledKinds as string[]).includes(u.kind),
  );
  // Every run of a new queue turned on for an agent no run can start would be refused. A used-up
  // one comes back at its reset. An existing queue stays editable whatever its agent can do now.
  const noKind = !allowed.includes(draft.agentKind) && !goneUsedUp.some((u) => u.kind === draft.agentKind);
  const cannotRun = !queue && draft.enabled && answered && (noKind || modelMisfit);
  // {max} is the limit of the field the message is about; messages without it ignore it.
  const maxOf: Record<keyof typeof errors, number> = {
    instruction: QUEUE_INSTRUCTION_MAX_BYTES >> 10,
    spendCapUsd: QUEUE_SPEND_MAX,
    maxActive: QUEUE_MAX_ACTIVE_MAX,
    batch: QUEUE_BATCH_MAX,
    continuationMax: QUEUE_CONTINUATION_MAX,
    openCron: 0,
    openMinutes: QUEUE_WINDOW_MAX_MINUTES,
    tz: 0,
    openAfter: QUEUE_OPEN_AFTER_MAX,
    maxFiresPerDay: QUEUE_FIRES_PER_DAY_MAX,
    maxTaskHours: QUEUE_TASK_HOURS_MAX,
    tidyDestinations: QUEUE_TIDY_DESTINATIONS_MAX,
  };
  const show = (f: keyof typeof errors) => (tried && errors[f] ? tr(errors[f]!, { max: maxOf[f] }) : null);
  const blocked = !tenantEnabled;
  // A space's runs start in the space itself: the Control Plane ignores the worktree setting there.
  const inSpace = isSpaceBucket(repo);
  const repoSettings = useQueueSettingsCache((st) => st.repoSettings) && isRepositoryBucket(repo);

  const save = async () => {
    if (blocked || busy || repoBusy || stale || outdated !== null || cannotRun) return;
    setTried(true);
    if (Object.keys(errors).length > 0) return;
    setBusy(true);
    try {
      const scope = queueScope(); // the answer is applied only if it still belongs to this scope
      const res = await memoQueuePut(categoryId, { ...draftBody(draft, namedRoute(draft.agentKind) ?? ""), revision });
      if (res?.error?.code === "memo_queue_settings_stale") {
        setOutdated(scope);
        onChanged();
        return;
      }
      if (res?.error) {
        toast(errText(res.error) || t("memo.q_save_failed"), { kind: "warn" });
        return;
      }
      // Into the shared cache at once, so the other view does not open this dialog from the
      // values before this save while its own refetch is still on the way (or fails).
      const saved = readQueue(res);
      if (saved) useQueueSettingsCache.getState().applySaved(scope, saved);
      toast(t("memo.q_saved"), { kind: "success" });
      onChanged();
      onClose();
    } catch {
      toast(t("memo.q_save_failed"), { kind: "warn" });
    } finally {
      setBusy(false);
    }
  };

  // The read after a refused save may still be on its way or have failed: the next dialog must not
  // open from the same old row, so it waits for a read begun now.
  const close = () => {
    if (outdated !== null && (queue?.revision ?? "") === revision) {
      useQueueSettingsCache.getState().markUnsure(outdated, categoryId);
      onChanged();
    }
    onClose();
  };

  const remove = async () => {
    const ok = await askConfirm({
      title: t("memo.q_remove"),
      body: t("memo.q_remove_confirm", { name: categoryName }),
      confirmLabel: t("memo.q_remove"),
      danger: true,
    });
    if (!ok || repoBusy) return;
    setBusy(true);
    try {
      const scope = queueScope();
      const res = await memoQueueDelete(categoryId);
      if (!res.ok) {
        toast(t("memo.q_remove_failed"), { kind: "warn" });
        return;
      }
      useQueueSettingsCache.getState().applyRemoved(scope, categoryId);
      toast(t("memo.q_removed"), { kind: "success", persist: true });
      onChanged();
      onClose();
    } catch {
      toast(t("memo.q_remove_failed"), { kind: "warn" });
    } finally {
      setBusy(false);
    }
  };

  const fieldErr = (f: keyof typeof errors) => {
    const m = show(f);
    return m ? (
      <div className="ui-field-hint" data-invalid role="alert">
        {m}
      </div>
    ) : null;
  };

  return (
    <Modal
      title={tr("memo.autorun_settings_title", { name: categoryName })}
      onClose={close}
      className="memo-q-modal"
      as="form"
      onSubmit={(e) => {
        e.preventDefault();
        void save();
      }}
      lockClose={busy || repoBusy}
    >
      <div className="ui-modal-body">
        {blocked && (
          <div className="ui-field-hint memo-q-notice" role="status">
            {queue ? tr("memo.q_tenant_off_existing") : tr("memo.q_tenant_off")}
          </div>
        )}

        {repoSettings && (
          <MemoRepoSettingsCard
            categoryId={categoryId}
            categoryName={categoryName}
            hasQueue={!!queue}
            lastCheck={queue?.repoCheck}
            blocked={blocked || busy || outdated !== null}
            dirty={dirty}
            onBusy={setRepoBusy}
            onApplied={() => {
              // The draft holds the values from before the approval: close rather than let a save
              // put them back.
              setStale(true);
              onChanged();
              onClose();
            }}
          />
        )}

        <div className="ui-field">
          <FieldLabel htmlFor="memo-q-instruction" info={tr("memo.q_instruction_hint", { max: QUEUE_INSTRUCTION_MAX_BYTES >> 10 })}>{tr("memo.q_instruction")}</FieldLabel>
          <textarea {...NO_AUTOFILL}
            id="memo-q-instruction"
            value={draft.instruction}
            rows={6}
            disabled={blocked}
            placeholder={tr("memo.q_instruction_ph")}
            onChange={(e) => set("instruction", e.target.value)}
            spellCheck={false}
          />
          {fieldErr("instruction")}
        </div>

        <div className="ui-field-row">
          <div className="ui-field memo-q-narrow">
            <label className="ui-field-label" htmlFor="memo-q-agent">
              {tr("memo.q_agent")}
            </label>
            <select id="memo-q-agent" value={draft.agentKind} disabled={blocked} onChange={(e) => set("agentKind", e.target.value)}>
              {kinds.map((k) => (
                <option key={k} value={k}>
                  {k}
                </option>
              ))}
            </select>
          </div>
          <div className="ui-field">
            <label className="ui-field-label" htmlFor="memo-q-model">
              {tr("memo.q_model")}
            </label>
            <input {...NO_AUTOFILL}
              id="memo-q-model"
              type="text"
              value={draft.model}
              disabled={blocked}
              placeholder={tr("memo.q_model_ph")}
              onChange={(e) => set("model", e.target.value)}
              spellCheck={false}
            />
            {modelMisfit && answered && <span className="ui-field-hint ui-field-hint--warn">{tr("memo.q_model_saved_default", { agent: draft.agentKind })}</span>}
          </div>
          <div className="ui-field memo-q-narrow">
            <label className="ui-field-label" htmlFor="memo-q-effort">
              {tr("memo.q_effort")}
            </label>
            <input {...NO_AUTOFILL}
              id="memo-q-effort"
              type="text"
              list="memo-q-efforts"
              value={draft.effort}
              disabled={blocked}
              placeholder={tr("memo.q_effort_ph")}
              onChange={(e) => set("effort", e.target.value)}
              spellCheck={false}
            />
            <datalist id="memo-q-efforts">
              {EFFORTS.map((x) => (
                <option key={x} value={x} />
              ))}
            </datalist>
          </div>
        </div>
        <UsedUpKindHints usedUp={goneUsedUp} />
        <SavedDefaultHints kinds={hintedDefaults} />

        <div className="ui-field-row">
          <div className="ui-field memo-q-narrow">
            <FieldLabel htmlFor="memo-q-budget" info={tr("memo.q_budget_hint")}>{tr("memo.q_budget")}</FieldLabel>
            <input {...NO_AUTOFILL}
              id="memo-q-budget"
              type="text"
              inputMode="decimal"
              value={draft.spendCapUsd}
              disabled={blocked}
              onChange={(e) => set("spendCapUsd", e.target.value)}
            />
            {fieldErr("spendCapUsd")}
          </div>
          <div className="ui-field memo-q-narrow">
            <label className="ui-field-label" htmlFor="memo-q-max-active">
              {tr("memo.q_max_active")}
            </label>
            <input {...NO_AUTOFILL}
              id="memo-q-max-active"
              type="text"
              inputMode="numeric"
              value={draft.maxActive}
              disabled={blocked}
              onChange={(e) => set("maxActive", e.target.value)}
            />
            {fieldErr("maxActive")}
          </div>
          <div className="ui-field memo-q-narrow">
            <label className="ui-field-label" htmlFor="memo-q-batch">
              {tr("memo.q_batch")}
            </label>
            <input {...NO_AUTOFILL}
              id="memo-q-batch"
              type="text"
              inputMode="numeric"
              value={draft.batch}
              disabled={blocked}
              onChange={(e) => set("batch", e.target.value)}
            />
            {fieldErr("batch")}
          </div>
        </div>

        {!inSpace && (
          <label className="ui-field" style={{ flexDirection: "row", alignItems: "flex-start", gap: 8 }}>
            <input type="checkbox" checked={draft.worktree} disabled={blocked} onChange={(e) => set("worktree", e.target.checked)} />
            <span>{tr("memo.q_worktree")}</span>
          </label>
        )}

        <div className="ui-field">
          <FieldLabel plain className="ui-field-check" info={tr("memo.q_accept_own_hint")}>
            <input
              type="checkbox"
              checked={draft.acceptOwnSessions}
              disabled={blocked}
              onChange={(e) => set("acceptOwnSessions", e.target.checked)}
            />
            <span>{tr("memo.q_accept_own")}</span>
          </FieldLabel>
          <div className="ui-field-hint ui-field-hint--warn">{tr("memo.q_accept_own_warn")}</div>
        </div>

        <div className="ui-field">
          <FieldLabel htmlFor="memo-q-continuation" info={tr("memo.q_continuation_hint")}>{tr("memo.q_continuation")}</FieldLabel>
          <input {...NO_AUTOFILL}
            id="memo-q-continuation"
            className="memo-q-short"
            type="text"
            inputMode="numeric"
            value={draft.continuationMax}
            disabled={blocked}
            onChange={(e) => set("continuationMax", e.target.value)}
          />
          {fieldErr("continuationMax")}
        </div>

        <div className="ui-field">
          <FieldLabel plain className="ui-field-check" info={tr("memo.q_tidy_hint")}>
            <input type="checkbox" checked={draft.tidy} disabled={blocked} onChange={(e) => set("tidy", e.target.checked)} />
            <span>{tr("memo.q_tidy")}</span>
          </FieldLabel>
          <div className="ui-field-hint ui-field-hint--warn">{tr("memo.q_tidy_warn")}</div>
        </div>

        {draft.tidy && (
          <fieldset className="ui-field memo-q-tidy-dest" disabled={blocked}>
            <legend>
              <FieldLabel as="span" info={tr("memo.q_tidy_dest_hint")}>
                {tr("memo.q_tidy_dest")}
              </FieldLabel>
            </legend>
            {destinations.length === 0 ? (
              <div className="ui-field-hint">{tr("memo.q_tidy_dest_none")}</div>
            ) : (
              destinations.map((x) => (
                <label key={x.id} className="memo-q-when-opt">
                  <input
                    type="checkbox"
                    checked={draft.tidyDestinations.includes(x.id)}
                    onChange={(e) =>
                      set(
                        "tidyDestinations",
                        e.target.checked ? [...draft.tidyDestinations, x.id] : draft.tidyDestinations.filter((id) => id !== x.id),
                      )
                    }
                  />
                  <span>{x.label}</span>
                </label>
              ))
            )}
            {fieldErr("tidyDestinations")}
          </fieldset>
        )}

        <fieldset className="ui-field memo-q-when" disabled={blocked}>
          <legend className="ui-field-label">{tr("memo.q_when")}</legend>
          {RUN_MODES.map((m) => (
            <label key={m.mode} className="memo-q-when-opt">
              <input type="radio" name="memo-q-when" checked={draft.runMode === m.mode} onChange={() => set("runMode", m.mode)} />
              <span>
                {tr(m.label)}
                <span className="ui-field-hint"> — {tr(m.hint)}</span>
              </span>
            </label>
          ))}
          {draft.runMode === "window" && (
            <div className="ui-field-row">
              <div className="ui-field">
                <FieldLabel htmlFor="memo-q-open-cron" info={tr("sched.spec_hint_cron")}>{tr("memo.q_open_cron")}</FieldLabel>
                <input {...NO_AUTOFILL}
                  id="memo-q-open-cron"
                  type="text"
                  value={draft.openCron}
                  placeholder="0 9 * * *"
                  onChange={(e) => set("openCron", e.target.value)}
                  spellCheck={false}
                />
                {fieldErr("openCron")}
              </div>
              <div className="ui-field memo-q-narrow">
                <label className="ui-field-label" htmlFor="memo-q-open-minutes">
                  {tr("memo.q_open_minutes")}
                </label>
                <input {...NO_AUTOFILL}
                  id="memo-q-open-minutes"
                  type="text"
                  inputMode="numeric"
                  value={draft.openMinutes}
                  onChange={(e) => set("openMinutes", e.target.value)}
                />
                {fieldErr("openMinutes")}
              </div>
              <div className="ui-field">
                <FieldLabel htmlFor="memo-q-tz" info={tr("memo.q_tz_hint")}>{tr("sched.f_tz")}</FieldLabel>
                <input {...NO_AUTOFILL} id="memo-q-tz" type="text" value={draft.tz} placeholder="UTC" onChange={(e) => set("tz", e.target.value)} spellCheck={false} />
                {fieldErr("tz")}
              </div>
            </div>
          )}
          {draft.runMode === "threshold" && (
            <div className="ui-field">
              <label className="ui-field-label" htmlFor="memo-q-open-after">
                {tr("memo.q_open_after")}
              </label>
              <input {...NO_AUTOFILL}
                id="memo-q-open-after"
                className="memo-q-short"
                type="text"
                inputMode="numeric"
                value={draft.openAfter}
                onChange={(e) => set("openAfter", e.target.value)}
              />
              {fieldErr("openAfter")}
            </div>
          )}
        </fieldset>

        <div className="ui-field-row">
          <div className="ui-field memo-q-narrow">
            <FieldLabel htmlFor="memo-q-fires" info={tr("memo.q_fires_hint")}>{tr("memo.q_fires")}</FieldLabel>
            <input {...NO_AUTOFILL}
              id="memo-q-fires"
              type="text"
              inputMode="numeric"
              value={draft.maxFiresPerDay}
              disabled={blocked}
              onChange={(e) => set("maxFiresPerDay", e.target.value)}
            />
            {fieldErr("maxFiresPerDay")}
          </div>
          <div className="ui-field memo-q-narrow">
            <FieldLabel htmlFor="memo-q-task-hours" info={tr("memo.q_task_hours_hint")}>{tr("memo.q_task_hours")}</FieldLabel>
            <input {...NO_AUTOFILL}
              id="memo-q-task-hours"
              type="text"
              inputMode="numeric"
              value={draft.maxTaskHours}
              disabled={blocked}
              onChange={(e) => set("maxTaskHours", e.target.value)}
            />
            {fieldErr("maxTaskHours")}
          </div>
        </div>

        <div className="ui-field">
          <FieldLabel plain className="ui-field-check" info={tr("memo.q_enabled_hint")}>
            <input type="checkbox" checked={draft.enabled} disabled={blocked} onChange={(e) => set("enabled", e.target.checked)} />
            <span>{tr("memo.q_enabled")}</span>
          </FieldLabel>
          {cannotRun && noKind && (
            <div className="ui-field-hint ui-field-hint--warn" role="alert">
              {tr("memo.q_err_no_agent", { kind: draft.agentKind })}
            </div>
          )}
        </div>
      </div>

      <footer className="ui-modal-foot memo-q-foot">
        {/* Not in the scrolling body: Save is pressed from anywhere in a long form. */}
        {outdated !== null && (
          <div className="ui-field-hint ui-field-hint--warn memo-q-outdated" role="alert">
            {tr("memo.q_outdated")}
          </div>
        )}
        {queue && (
          <Button variant="ghost" type="button" disabled={busy || repoBusy || outdated !== null} onClick={() => void remove()}>
            {tr("memo.q_remove")}
          </Button>
        )}
        <Button variant="ghost" onClick={close} type="button" disabled={repoBusy}>
          {tr("common.cancel")}
        </Button>
        <Button variant="primary" type="submit" disabled={blocked || busy || repoBusy || stale || outdated !== null || cannotRun}>
          {tr("common.save")}
        </Button>
      </footer>
    </Modal>
  );
}
