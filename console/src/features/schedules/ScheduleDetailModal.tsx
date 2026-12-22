// ScheduleDetailModal (docs/log/38 P5.2) — view a schedule's full detail and edit the
// structured, no-NL-needed fields (label / prompt / timing spec+tz / wake policy /
// agent+model). Reached from the row's ⋯ menu. The advanced execution fields
// (session_mode / reuse / rotation / repo / worktree) are shown read-only: those are
// changed by asking the operator in chat (ADR0021 decision 7 — the NL->spec translation
// lives with the operator; the Console edits structured fields directly).
//
// Only the fields the user actually changed are PATCHed, so re-saving an unchanged spec
// never resets next_run (an interval's initialNextRun is now+interval). The CP validates
// the spec/enums and recomputes next_run when the timing changed.
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import type { ReactNode } from "react";
import { Modal } from "../../ui/Modal.tsx";
import { Button } from "../../ui/Button.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { t, useT, type MsgKey } from "../../lib/i18n/index.ts";
import { errText } from "../../core/api/client.ts";
import { scheduleApprove, scheduleUpdate } from "./api.ts";
import {
  DELIVERY_TARGETS,
  type ScheduleDTO,
  type ScheduleEditable,
  canonicalTargets,
  gateFormError,
  gateFormOf,
  gatePatchOf,
  gateVerdictLine,
  isScheduleChanged,
  nextRunDetail,
  scheduleTargets,
  scheduleTitle,
} from "./read.ts";
import { scheduledKinds } from "../../agents/registry.ts";
import { defaultRouteUsable, kindOfferedForRuns, usedUpKinds } from "../../agents/launchAccess.ts";
import { UsedUpKindHints } from "../repos/UsedUpKindHints.tsx";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { useSettings } from "../../lib/settings.ts";
import { useMemberCatalog } from "../settings/credentials/memberCatalog.ts";
import { choiceKey, routeChoices } from "../settings/agents/routeChoices.ts";
import { useModelRouteProfiles } from "../repos/bedrockProfiles.ts";
import { FieldLabel } from "../../ui/FieldLabel.tsx";
import { workItemList } from "../workitems/api.ts";
import { readWorkItems, type WorkItemQuery } from "../workitems/read.ts";
import { openSessionFromList } from "../sessions/open.ts";
import { SessionRefLink } from "../sessions/SessionRefLink.tsx";
import { TargetStateBadge } from "./TargetStateBadge.tsx";
import { TeamsPermissionField } from "./TeamsPermissionField.tsx";
import { isWarnState, missingPolicy, type RetargetOffer, type ScheduleTarget, type TargetState } from "./target.ts";
import { SessionLinkMenuHost } from "../sessions/SessionLinkMenu.tsx";
import { useIsMobile } from "../../lib/device.ts";
import { useChromeBottom } from "../../ui/useChromeBottom.ts";
import { useSessionsStore } from "../sessions/store.ts";

// The agent kinds this picker offers come from the registry cap (AgentCaps.scheduledRuns),
// never from a list kept here: the hand-kept copy this replaced had already lost agy, whose
// scheduled runs shipped without the Console ever offering them. The schedule's current kind
// is still always included, so an unfamiliar value is never silently dropped from the select.
// Of these, only the kinds the credential policy allows and the member has not switched off are
// offered (ADR 0138 D10a), from the live catalogue; with no fresh answer, none is.
const AGENT_KINDS: string[] = scheduledKinds;
const SPEC_KINDS = ["cron", "interval", "once"];
const WAKE_POLICIES = ["wake", "skip", "catch_up"];
const TARGET_LABELS: Record<(typeof DELIVERY_TARGETS)[number], MsgKey> = {
  operator: "sched.target_operator",
  notifications: "sched.target_notifications",
  discord: "sched.target_discord",
  slack: "sched.target_slack",
};

interface Props {
  s: ScheduleDTO;
  onClose: () => void;
  onSaved: (dto: ScheduleDTO) => void;
  /** The CP refused a write because the schedule moved on: the caller re-reads the list. */
  onStale?: () => void;
  /** What the schedule acts on and whether it still can; the row's warning, repeated here. */
  scheduleTarget?: ScheduleTarget | null;
  targetState?: TargetState;
  /** The successor a handed-over pinned target can be retargeted to (retargetOffer). */
  retarget?: RetargetOffer | null;
  /** Asks the member and writes it; resolves the saved schedule, or null when nothing was written.
   * Runs onStale when the CP refused because the schedule moved on. */
  onRetarget?: (to: string, onStale: () => void) => Promise<ScheduleDTO | null>;
}

export function ScheduleDetailModal({ s, onClose, onSaved, onStale, scheduleTarget, targetState, retarget, onRetarget }: Props) {
  const tr = useT();
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  // A save was refused because the schedule changed after this modal opened. The form stays so that
  // what the member typed can be copied out, but nothing more is written from it: its other fields
  // are the old version's, and sending them against the new one is what the refusal prevents.
  const [outdated, setOutdated] = useState(false);
  const [viewingSession, setViewingSession] = useState(false);
  const returnToEditRef = useRef<HTMLButtonElement>(null);
  // Closes a session menu open over the form; see onBack below.
  const closeMenuRef = useRef<(() => boolean) | null>(null);
  // On a phone the opened session's composer and send button are at the bottom right, where the
  // return button sits on a desktop. It goes below the top bars instead, like the toasts, and is
  // marked as a floor so that a toast lands under it rather than over it (a toast is in front of
  // the button and a sticky one would keep it from being tapped).
  const phone = useIsMobile();
  const returnTop = useChromeBottom(phone && viewingSession, undefined, returnToEditRef);
  useEffect(() => {
    // Run after the departing modal's focus trap restores focus to its opener.
    returnToEditRef.current?.focus();
  }, [viewingSession]);

  // Edit state, seeded from the schedule. Prompt is kept verbatim (leading/trailing space
  // can matter); the rest are trimmed by the CP on save.
  const [specKind, setSpecKind] = useState(s.spec_kind || "cron");
  const [spec, setSpec] = useState(s.spec || "");
  const [tz, setTz] = useState(s.tz || "");
  const [label, setLabel] = useState(s.spec_label || "");
  const [prompt, setPrompt] = useState(s.prompt || "");
  const [wake, setWake] = useState(s.wake_policy || "wake");
  const [agent, setAgent] = useState(s.agent_kind || "claude");
  const [model, setModel] = useState(s.model || "");
  // The route as stored: choiceKey of {route, connection}; "" = none named.
  const [routeKey, setRouteKey] = useState(() => (s.route ? choiceKey({ route: s.route, connection: s.route_connection || undefined }) : ""));
  const [report, setReport] = useState(!!s.report);
  const [stopAfterRun, setStopAfterRun] = useState(!!s.stop_after_run);
  const [showInSessions, setShowInSessions] = useState(!!s.show_in_sessions);
  const [targets, setTargets] = useState<string[]>(() => canonicalTargets(scheduleTargets(s)));
  const [silent, setSilent] = useState(!!s.silent);
  // The gate (ADR 0021 addendum). A gate can only sit on a recurring session_mode=new schedule; one
  // that already has a gate keeps its section so it can be removed. A kind this Console does not
  // know is shown read-only and never patched, so saving another field cannot rewrite it.
  const [gateForm, setGateForm] = useState(() => gateFormOf(s.gate));
  const gateKnown = !s.gate || s.gate.kind === "work_items" || s.gate.kind === "none";
  const gateFits = s.session_mode === "new" && specKind !== "once";
  // "Also show in the Sessions view" only surfaces the worktree children a run starts, which only
  // session_mode=new does (reuse drives one existing session). A stored true on another mode is
  // kept, never rewritten: the box stays enabled so it can be unticked, but not re-ticked.
  const showFits = s.session_mode !== "reuse" && s.session_mode !== "wake";
  const showLocked = !showFits && !s.show_in_sessions;
  const showGate = gateKnown ? gateFits || !!s.gate : !!s.gate;
  const [queries, setQueries] = useState<WorkItemQuery[] | null>(null);
  const [queriesFailed, setQueriesFailed] = useState(false);
  useEffect(() => {
    if (!showGate || !gateKnown) return;
    let live = true;
    void workItemList()
      .then((res) => {
        if (!live) return;
        const { payload } = readWorkItems(res);
        if (payload) setQueries(payload.queries);
        else setQueriesFailed(true);
      })
      .catch(() => live && setQueriesFailed(true));
    return () => {
      live = false;
    };
  }, [showGate, gateKnown]);
  const toggleTarget = (target: string, on: boolean) =>
    setTargets((cur) => canonicalTargets(on ? [...cur, target] : cur.filter((x) => x !== target)));

  const running = useWorkspaceStore((st) => st.state) === "running";
  const catalog = useMemberCatalog(running);
  const allowedKinds = useMemo(() => AGENT_KINDS.filter((k) => kindOfferedForRuns(k, catalog.kinds)), [catalog.kinds]);
  const kinds = useMemo(
    () => (allowedKinds.includes(agent) ? allowedKinds : [agent, ...allowedKinds]),
    [agent, allowedKinds],
  );

  // Named even while the schedule's own kind keeps it listed: every run is refused until the reset.
  // Not where no fire reads the agent: an assistant or wake schedule, and a reuse pinned to a
  // session it never recreates with no route named, which sends to whatever that session runs.
  const sendsOnly = s.session_mode === "reuse" && !!s.reuse_target && s.missing_target_policy === "fail" && !routeKey;
  const usesAgent = s.session_mode !== "assistant" && s.session_mode !== "wake" && !sendsOnly;
  const goneUsedUp = usesAgent ? usedUpKinds(catalog.kinds).filter((u) => AGENT_KINDS.includes(u.kind)) : [];

  // The route picker (the user's decision 6a on #4169): the routes the policy lets this kind
  // select, each with the connection it needs, plus "unset", which runs on the member's default
  // route. Under a restriction a run with neither is refused at fire time (route_required), so
  // the choice is offered here rather than left to fail later.
  const settings = useSettings();
  const identity = useTenantStore((st) => `${st.tenant}|${st.identityRev}`);
  const live = catalog.kinds?.get(agent);
  const selectable = live?.routes ?? [];
  const profiles = useModelRouteProfiles(running && selectable.includes("bedrock"), identity);
  const routeLabel = (r: string) => tr(("cred.route." + r) as MsgKey);
  // Only selectable routes are offered. member-llamacpp needs the endpoint binding, but it is only
  // ever a fixed route (lcpp's, and lcpp takes no scheduled runs), so no binding is passed here.
  const choices = routeChoices(live, routeLabel, profiles, undefined).filter((c) => selectable.includes(c.route));
  const savedDefault = settings.agentLaunchDefaults[agent]?.route;
  const defaultLabel =
    savedDefault && live && defaultRouteUsable(live, savedDefault)
      ? (choices.find((c) => choiceKey(c) === choiceKey(savedDefault))?.label ?? routeLabel(savedDefault.route))
      : "";
  // A stored route this picker cannot offer (forbidden now, or its connection gone) stays the
  // value without being named: a member's screens never name what the policy hides.
  const storedKey = s.route ? choiceKey({ route: s.route, connection: s.route_connection || undefined }) : "";
  const storedHidden = !!storedKey && agent === (s.agent_kind || "claude") && !choices.some((c) => choiceKey(c) === storedKey);
  const routePatch = (key: string): { route: string; route_connection: string } => {
    if (key === "") return { route: "", route_connection: "" };
    const c = choices.find((x) => choiceKey(x) === key);
    if (c) return { route: c.route, route_connection: c.connection ?? "" };
    return { route: s.route || "", route_connection: s.route_connection || "" };
  };

  // Build the patch of only-changed fields (undefined = unchanged → omitted from the body).
  const patch = useMemo<ScheduleEditable>(() => {
    const p: ScheduleEditable = {};
    if (specKind !== (s.spec_kind || "cron")) p.spec_kind = specKind;
    if (spec !== (s.spec || "")) p.spec = spec;
    if (tz !== (s.tz || "")) p.tz = tz;
    if (label !== (s.spec_label || "")) p.spec_label = label;
    if (prompt !== (s.prompt || "")) p.prompt = prompt;
    if (wake !== (s.wake_policy || "wake")) p.wake_policy = wake;
    if (agent !== (s.agent_kind || "claude")) p.agent_kind = agent;
    if (model !== (s.model || "")) p.model = model;
    if (routeKey !== storedKey) {
      const r = routePatch(routeKey);
      p.route = r.route;
      p.route_connection = r.route_connection;
    }
    if (report !== !!s.report) p.report = report;
    if (stopAfterRun !== !!s.stop_after_run) p.stop_after_run = stopAfterRun;
    if (showInSessions !== !!s.show_in_sessions) p.show_in_sessions = showInSessions;
    if (targets.join(",") !== canonicalTargets(scheduleTargets(s)).join(",")) p.deliver_to = targets;
    if (silent !== !!s.silent) p.silent = silent;
    // A gate the schedule cannot carry (once, or not session_mode=new) is never patched in; only
    // removing an existing one is allowed then, otherwise the CP refuses the whole save.
    if (gateKnown && (gateFits || s.gate)) {
      const g = gatePatchOf(s.gate, gateForm);
      if (g) p.gate = g;
    }
    return p;
    // eslint-disable-next-line react-hooks/exhaustive-deps -- routePatch reads choices, keyed by routeKey and agent
  }, [s, specKind, spec, tz, label, prompt, wake, agent, model, routeKey, storedKey, report, stopAfterRun, showInSessions, targets, silent, gateKnown, gateFits, gateForm]);

  const dirty = Object.keys(patch).length > 0;
  // Reporting on with no target would deliver nowhere while looking switched on.
  const targetsOk = !report || targets.length > 0;
  const gateErr = !gateKnown ? "" : !gateFits ? (s.gate && gateForm.on ? "fit" : "") : gateFormError(gateForm);
  const canSave = dirty && !busy && !outdated && targetsOk && gateErr === "" && prompt.trim().length > 0 && spec.trim().length > 0;

  const save = async () => {
    if (!canSave) return;
    setBusy(true);
    try {
      const res = await scheduleUpdate(s.id, s.generation ?? 0, patch);
      if (res && typeof res === "object" && "id" in res) {
        onSaved(res as ScheduleDTO);
        toast(t("sched.saved"), { kind: "success" });
        onClose();
        return;
      }
      if (isScheduleChanged(res)) {
        setOutdated(true);
        onStale?.();
        return;
      }
      const err = (res as { error?: unknown })?.error;
      toast(errText(err as never) || t("sched.action_failed"), { kind: "warn" });
    } catch {
      toast(t("sched.action_failed"), { kind: "warn" });
    } finally {
      setBusy(false);
    }
  };

  // The member approves exactly the version this modal opened on (its generation), and never with
  // unsaved edits in the form: what they read must be what they approve.
  const approve = async () => {
    if (busy || dirty || outdated) return;
    setBusy(true);
    try {
      const res = await scheduleApprove(s.id, s.generation ?? 0);
      if (res && typeof res === "object" && "id" in res) {
        onSaved(res as ScheduleDTO);
        toast(t("sched.approved"), { kind: "success" });
        onClose();
        return;
      }
      const err = (res as { error?: { code?: string } })?.error;
      // not_pending: another tab approved it first, so this modal is stale in the same way.
      const changed = typeof err === "object" && (err?.code === "schedule_changed" || err?.code === "not_pending");
      toast(changed ? t("sched.approve_changed") : errText(err as never) || t("sched.action_failed"), { kind: "warn" });
      if (changed) {
        onStale?.();
        onClose();
      }
    } catch {
      toast(t("sched.action_failed"), { kind: "warn" });
    } finally {
      setBusy(false);
    }
  };

  const specHint =
    specKind === "interval"
      ? tr("sched.spec_hint_interval")
      : specKind === "once"
        ? tr("sched.spec_hint_once")
        : tr("sched.spec_hint_cron");

  // The target is looked up when the link is used, not when it is drawn: the list may have moved
  // on. SessionRefLink only draws a link for a session the list has, so a miss here is a session
  // that just went; one the list has but that cannot be opened (a stopped session with no
  // transcript and no folder) gets the same toast.
  function openReuseSession(name: string, openInNew: boolean) {
    const target = useSessionsStore.getState().sessions.find((session) => session.name === name);
    if (!target || !openSessionFromList(target, openInNew, running)) {
      toast(tr("sched.reuse_unavailable", { name }), { kind: "warn" });
      return;
    }
    if (dirty) setViewingSession(true);
    else onClose();
  }

  const retargetNow = async (to: string) => {
    if (busy || dirty || outdated || !onRetarget) return;
    setBusy(true);
    try {
      // Nothing unsaved is in the form here, so a refused retarget closes it like a refused approval.
      const dto = await onRetarget(to, () => {
        onStale?.();
        onClose();
      });
      if (dto) {
        onSaved(dto);
        onClose();
      }
    } finally {
      setBusy(false);
    }
  };

  const reuseSessionLink = (name?: string) => name && <SessionRefLink name={name} onOpen={openReuseSession} />;
  // The same warning the row shows, next to the target it is about; nothing when the target is fine.
  const targetNote =
    targetState && isWarnState(targetState) ? (
      <ReadRow
        label={tr("sched.f_target_state")}
        value={
          <TargetStateBadge
            state={targetState}
            target={scheduleTarget ?? null}
            policy={missingPolicy(s)}
            link={reuseSessionLink}
            // Not beside unsaved edits: the retarget closes the modal on the schedule the CP returns.
            retarget={retarget && onRetarget ? { offer: retarget, busy: busy || outdated, note: dirty ? tr("sched.retarget_unsaved") : null, onClick: () => void retargetNow(retarget.to) } : undefined}
          />
        }
      />
    ) : null;

  // Keep the form state mounted while letting the session pane take focus.
  if (viewingSession) {
    return createPortal(
      <Button ref={returnToEditRef} type="button" variant="primary" className={"sched-return-to-edit" + (phone ? " sched-return-phone" : "")}
        data-toast-floor={phone ? "" : undefined}
        style={phone && returnTop != null ? { top: returnTop + 8 } : undefined}
        onClick={() => setViewingSession(false)}>
        {tr("sched.return_to_edit", { name: scheduleTitle(s) })}
      </Button>,
      document.body,
    );
  }

  return (
    // Session links get a context menu only under a host; none above the Schedules rail.
    <SessionLinkMenuHost closeRef={closeMenuRef}>
      <Modal
        title={tr("sched.detail_title", { name: scheduleTitle(s) })}
        onClose={onClose}
        // The device's Back peels an open session menu first; without this it would close the
        // dialog and the unsaved form with it.
        onBack={() => (closeMenuRef.current?.() ? "hold" : onClose())}
        className="sched-detail-modal"
        as="form"
        onSubmit={(e) => {
          e.preventDefault();
          void save();
        }}
        lockClose={busy}
      >
        <div className="ui-modal-body">
          {s.approval_pending && (
            <div className="sched-held-note" role="note">
              {tr("sched.held_note")}
            </div>
          )}
          <div className="ui-field">
            <label className="ui-field-label" htmlFor="sched-label">
              {tr("sched.f_label")}
            </label>
            <input {...NO_AUTOFILL}
              id="sched-label"
              type="text"
              value={label}
              onChange={(e) => setLabel(e.target.value)}
              placeholder={tr("sched.f_label_ph")}
            />
          </div>

          <div className="ui-field-row">
            <div className="ui-field sched-narrow">
              <label className="ui-field-label" htmlFor="sched-kind">
                {tr("sched.f_spec_kind")}
              </label>
              <select id="sched-kind" value={specKind} onChange={(e) => setSpecKind(e.target.value)}>
                {SPEC_KINDS.map((k) => (
                  <option key={k} value={k}>
                    {k}
                  </option>
                ))}
              </select>
            </div>
            <div className="ui-field">
              <FieldLabel htmlFor="sched-spec" info={specHint}>{tr("sched.f_spec")}</FieldLabel>
              <input {...NO_AUTOFILL} id="sched-spec" type="text" value={spec} onChange={(e) => setSpec(e.target.value)} spellCheck={false} />
            </div>
          </div>

          <div className="ui-field-row">
            <div className="ui-field">
              <label className="ui-field-label" htmlFor="sched-tz">
                {tr("sched.f_tz")}
              </label>
              <input {...NO_AUTOFILL} id="sched-tz" type="text" value={tz} onChange={(e) => setTz(e.target.value)} placeholder="UTC" spellCheck={false} />
            </div>
            <div className="ui-field sched-narrow">
              <label className="ui-field-label" htmlFor="sched-wake">
                {tr("sched.f_wake")}
              </label>
              <select id="sched-wake" value={wake} onChange={(e) => setWake(e.target.value)}>
                {WAKE_POLICIES.map((k) => (
                  <option key={k} value={k}>
                    {k}
                  </option>
                ))}
              </select>
            </div>
          </div>

          <div className="ui-field-row">
            <div className="ui-field sched-narrow">
              <label className="ui-field-label" htmlFor="sched-agent">
                {tr("sched.f_agent")}
              </label>
              <select
                id="sched-agent"
                value={agent}
                onChange={(e) => {
                  setAgent(e.target.value);
                  // A route belongs to one kind; the CP refuses a kind change that keeps another's.
                  setRouteKey("");
                }}
              >
                {kinds.map((k) => (
                  <option key={k} value={k}>
                    {k}
                  </option>
                ))}
              </select>
            </div>
            <div className="ui-field">
              <label className="ui-field-label" htmlFor="sched-model">
                {tr("sched.f_model")}
              </label>
              <input {...NO_AUTOFILL} id="sched-model" type="text" value={model} onChange={(e) => setModel(e.target.value)} placeholder={tr("sched.f_model_ph")} spellCheck={false} />
            </div>
          </div>
          <UsedUpKindHints usedUp={goneUsedUp} />

          {s.session_mode !== "assistant" && (choices.length > 0 || storedHidden) && (
            <div className="ui-field">
              <FieldLabel htmlFor="sched-route" info={tr("sched.route_hint")}>{tr("sched.f_route")}</FieldLabel>
              <select id="sched-route" value={routeKey} onChange={(e) => setRouteKey(e.target.value)}>
                <option value="">{defaultLabel ? tr("sched.route_default_saved", { route: defaultLabel }) : tr("sched.route_none")}</option>
                {storedHidden && <option value={storedKey}>{tr("sched.route_unavailable")}</option>}
                {choices.map((c) => (
                  <option key={choiceKey(c)} value={choiceKey(c)}>
                    {c.label}
                  </option>
                ))}
              </select>
            </div>
          )}

          {/* Completion-report opt-in (default off). Hidden for session_mode=assistant —
              there the fire itself lands in the conversation, so a report is meaningless. */}
          {s.session_mode !== "assistant" && (
            <div className="ui-field">
              <FieldLabel plain className="ui-field-check" info={tr("sched.f_report_hint")}>
                <input type="checkbox" checked={report} onChange={(e) => setReport(e.target.checked)} />
                <span>{tr("sched.f_report")}</span>
              </FieldLabel>
            </div>
          )}

          {/* Delivery targets (#1560): where the report goes. Only while reporting is on; an
              empty choice is refused by canSave rather than saved as "report to nobody". */}
          {s.session_mode !== "assistant" && report && (
            <fieldset className="ui-field sched-targets">
              <legend>
                <FieldLabel as="span" info={tr("sched.f_deliver_to_hint")}>
                  {tr("sched.f_deliver_to")}
                </FieldLabel>
              </legend>
              <div className="sched-target-list">
                {DELIVERY_TARGETS.map((target) => (
                  <label key={target} className="sched-target">
                    <input
                      type="checkbox"
                      checked={targets.includes(target)}
                      onChange={(e) => toggleTarget(target, e.target.checked)}
                    />
                    <span>{tr(TARGET_LABELS[target])}</span>
                  </label>
                ))}
              </div>
              {!targetsOk && <div className="ui-field-hint">{tr("sched.f_deliver_to_empty")}</div>}
            </fieldset>
          )}

          {/* The silent sentinel (#1560), independent of the report: even with reporting off it
              keeps a [SILENT] answer out of the notifications and marks the run as silent. */}
          {s.session_mode !== "assistant" && (
            <div className="ui-field">
              <FieldLabel plain className="ui-field-check" info={tr("sched.f_silent_hint")}>
                <input type="checkbox" checked={silent} onChange={(e) => setSilent(e.target.checked)} />
                <span>{tr("sched.f_silent")}</span>
              </FieldLabel>
            </div>
          )}

          {/* Stop-after-run opt-in (docs/log/85), default off. Hidden for
              session_mode=assistant for the same reason as the report above: that mode drives a
              conversation and holds no session to stop. */}
          {s.session_mode !== "assistant" && (
            <div className="ui-field">
              <FieldLabel plain className="ui-field-check" info={tr("sched.f_stop_after_run_hint")}>
                <input type="checkbox" checked={stopAfterRun} onChange={(e) => setStopAfterRun(e.target.checked)} />
                <span>{tr("sched.f_stop_after_run")}</span>
              </FieldLabel>
            </div>
          )}

          {/* "Also show in the Sessions view", default off. Not offered for session_mode=assistant:
              it holds no sessions with a worktree of their own for the flag to surface. */}
          {s.session_mode !== "assistant" && (
            <div className="ui-field">
              <FieldLabel plain className="ui-field-check" info={showFits ? tr("sched.f_show_in_sessions_hint") : tr("sched.f_show_in_sessions_unfit")}>
                <input
                  type="checkbox"
                  checked={showInSessions}
                  disabled={showLocked}
                  onChange={(e) => setShowInSessions(showFits ? e.target.checked : false)}
                />
                <span>{tr("sched.f_show_in_sessions")}</span>
              </FieldLabel>
            </div>
          )}

          <div className="ui-field">
            <label className="ui-field-label" htmlFor="sched-prompt">
              {tr("sched.f_prompt")}
            </label>
            <textarea {...NO_AUTOFILL}
              id="sched-prompt"
              className="sched-prompt"
              value={prompt}
              onChange={(e) => setPrompt(e.target.value)}
              spellCheck={false}
              rows={6}
            />
          </div>

          {showGate && (
            <fieldset className="ui-field sched-gate">
              <legend>
                <FieldLabel as="span" info={tr("sched.gate_hint")}>
                  {tr("sched.gate_title")}
                </FieldLabel>
              </legend>
              {gateKnown ? (
                <>
                  <label className="sched-target">
                    <input
                      type="checkbox"
                      checked={gateForm.on}
                      onChange={(e) => setGateForm((f) => ({ ...f, on: e.target.checked }))}
                    />
                    <span>{tr("sched.gate_enable")}</span>
                  </label>
                  {gateErr === "fit" && <div className="ui-field-hint" data-invalid>{tr("sched.gate_unfit")}</div>}
                  {gateForm.on && (
                    <>
                      <div className="ui-field">
                        <label className="ui-field-label" htmlFor="sched-gate-query">
                          {tr("sched.gate_query")}
                        </label>
                        <select
                          id="sched-gate-query"
                          value={gateForm.queryId}
                          onChange={(e) => setGateForm((f) => ({ ...f, queryId: e.target.value }))}
                        >
                          <option value="">{tr("sched.gate_query_ph")}</option>
                          {/* The stored query stays selectable when the list does not hold it (not loaded yet,
                              deleted since): otherwise the select would silently show "choose" and a save
                              would point the gate somewhere else. */}
                          {gateForm.queryId && !(queries ?? []).some((q) => q.id === gateForm.queryId) && (
                            <option value={gateForm.queryId}>{tr("sched.gate_query_unknown", { id: gateForm.queryId })}</option>
                          )}
                          {(queries ?? []).map((q) => (
                            <option key={q.id} value={q.id}>
                              {q.label || q.query}
                            </option>
                          ))}
                        </select>
                        {queriesFailed && <div className="ui-field-hint">{tr("sched.gate_queries_failed")}</div>}
                        {queries && queries.length === 0 && <div className="ui-field-hint">{tr("sched.gate_queries_none")}</div>}
                        {gateErr === "query" && <div className="ui-field-hint" data-invalid>{tr("sched.gate_query_pick")}</div>}
                      </div>
                      <div className="ui-field">
                        <FieldLabel htmlFor="sched-gate-fp" info={tr("sched.gate_fp_hint")}>{tr("sched.gate_fingerprint")}</FieldLabel>
                        <select
                          id="sched-gate-fp"
                          value={gateForm.fingerprint}
                          onChange={(e) => setGateForm((f) => ({ ...f, fingerprint: e.target.value }))}
                        >
                          <option value="keys">{tr("sched.gate_fp_keys")}</option>
                          <option value="keys+updated">{tr("sched.gate_fp_updated")}</option>
                        </select>
                      </div>
                      <div className="ui-field-row">
                        <div className="ui-field sched-narrow">
                          <label className="ui-field-label" htmlFor="sched-gate-max">
                            {tr("sched.gate_max_fires")}
                          </label>
                          <input {...NO_AUTOFILL}
                            id="sched-gate-max"
                            type="text"
                            inputMode="numeric"
                            value={gateForm.maxFires}
                            placeholder="2"
                            onChange={(e) => setGateForm((f) => ({ ...f, maxFires: e.target.value }))}
                          />
                        </div>
                        <div className="ui-field sched-narrow">
                          <label className="ui-field-label" htmlFor="sched-gate-gap">
                            {tr("sched.gate_min_gap")}
                          </label>
                          <input {...NO_AUTOFILL}
                            id="sched-gate-gap"
                            type="text"
                            inputMode="numeric"
                            value={gateForm.minGap}
                            placeholder="21600"
                            onChange={(e) => setGateForm((f) => ({ ...f, minGap: e.target.value }))}
                          />
                        </div>
                      </div>
                      <div className="ui-field-hint" data-invalid={gateErr === "caps" || undefined}>
                        {tr("sched.gate_caps_hint")}
                      </div>
                    </>
                  )}
                </>
              ) : (
                <div className="ui-field-hint">{tr("sched.gate_unsupported", { kind: s.gate?.kind ?? "" })}</div>
              )}
              {s.gate && <GateLastLine gate={s.gate} />}
            </fieldset>
          )}

          {(!s.session_mode || s.session_mode === "new") && (
            <TeamsPermissionField s={s} blocked={dirty || outdated} onStale={onStale} />
          )}

          {/* Read-only: the advanced execution fields, changed via the operator chat. */}
          <div className="sched-readonly">
            <div className="sched-readonly-head">{tr("sched.detail_readonly")}</div>
            <dl className="sched-dl">
              <ReadRow label={tr("sched.f_session_mode")} value={s.session_mode} />
              {s.session_mode === "reuse" && (
                <>
                  <ReadRow label={tr("sched.f_reuse_target")} value={reuseSessionLink(s.reuse_target)} />
                  <ReadRow
                    label={tr("sched.f_reuse_session")}
                    value={s.reuse_session === s.reuse_target ? s.reuse_session : reuseSessionLink(s.reuse_session)}
                  />
                  {targetNote}
                  <ReadRow label={tr("sched.f_overlap")} value={s.overlap_policy} />
                  <ReadRow label={tr("sched.f_rotation")} value={s.rotation} />
                  <ReadRow label={tr("sched.f_missing")} value={s.missing_target_policy} />
                </>
              )}
              {s.approval_pending && s.session_mode !== "assistant" && s.report && scheduleTargets(s).includes("operator") && (
                <ReadRow label={tr("sched.f_report_conv")} value={s.owner_conv} />
              )}
              {s.session_mode === "assistant" && (
                <ReadRow label={tr("sched.f_assistant_conv")} value={s.reuse_target || s.owner_conv} />
              )}
              {s.session_mode === "assistant" && targetNote}
              <ReadRow label={tr("sched.f_repo")} value={s.repo} />
              {s.worktree && <ReadRow label={tr("sched.f_worktree")} value={s.worktree} />}
              <ReadRow label={tr("sched.f_next")} value={s.approval_pending ? tr("sched.held_tag") : s.enabled ? nextRunDetail(s) : tr("sched.paused_tag")} />
              <ReadRow label={tr("sched.f_last_status")} value={s.last_status} />
              <ReadRow label={tr("sched.f_updated")} value={s.updated_at} />
            </dl>
          </div>
        </div>

        <footer className="ui-modal-foot sched-detail-foot">
          {/* Not in the scrolling body: Save is pressed from anywhere in a long form. */}
          {outdated && (
            <div className="sched-outdated-note" role="alert">
              {tr("sched.edit_changed")}
            </div>
          )}
          <Button variant="ghost" onClick={onClose} type="button">
            {tr("common.cancel")}
          </Button>
          {s.approval_pending && (
            <Button
              variant="primary"
              disabled={busy || dirty || outdated}
              type="button"
              title={dirty ? tr("sched.approve_save_first") : undefined}
              onClick={() => void approve()}
            >
              {tr("sched.approve")}
            </Button>
          )}
          <Button variant={s.approval_pending ? "ghost" : "primary"} disabled={!canSave} type="submit">
            {tr("common.save")}
          </Button>
        </footer>
      </Modal>
    </SessionLinkMenuHost>
  );
}

function ReadRow({ label, value }: { label: string; value?: ReactNode }) {
  const v = value == null || value === "" ? "—" : value;
  return (
    <>
      <dt className="sched-dt">{label}</dt>
      <dd className="sched-dd">{v}</dd>
    </>
  );
}

// The last evaluation, read-only. An unknown verdict is shown as the CP sent it.
function GateLastLine({ gate }: { gate: NonNullable<ScheduleDTO["gate"]> }) {
  const tr = useT();
  const { at, text } = gateVerdictLine(gate);
  return (
    <div className="ui-field-hint sched-gate-last">
      {text ? (at ? tr("sched.gate_last", { at, text }) : text) : tr("sched.gate_last_never")}
    </div>
  );
}
