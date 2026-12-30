// The memory consolidator's two screens (ADR 0130 decisions 6 and 7): its switch with the status of
// the last run (Agent memory > Settings), and the proposals it queued (Agent memory > Suggestions).
//
// Nothing here applies anything by itself. A proposal changes a memory only when the member clicks
// Approve on that one proposal and confirms; there is no approve-all, and a notification only
// opens this view. Every write goes through the Control Plane's signed relay (the member-origin
// mark, ADR 0113), so a session cannot decide a proposal. The list, detail and diff reuse the
// change list's layout (memoryChanges.tsx) on purpose.

import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { errDetail, getTenant, isTransientErr } from "../../../core/api/client.ts";
import { isOk } from "../api.ts";
import {
  decideConsolProposal,
  getConsolProposal,
  getConsolProposals,
  getConsolStatus,
  runConsolidation,
} from "./memoryApi.ts";
import { useMemoryStore } from "../../memory/store.ts";
import { useTenantStore } from "../../../core/store/tenant.ts";
import { useRetryLoad } from "../../../lib/retryLoad.ts";
import { useReadGuard, type ReadTicket } from "../../../lib/readGuard.ts";
import { useInterval } from "../../../lib/useInterval.ts";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useConfirm } from "../../../ui/ConfirmProvider.tsx";
import { Choice, OnOff, Row } from "../parts/controls.tsx";
import { setSetting, useSettings } from "../../../lib/settings.ts";
import { useT, tMaybe } from "../../../lib/i18n/index.ts";
import { fmtDateTime, DATETIME_FULL } from "../../../lib/intl.ts";
import { ProposalPreview, proposalSubject, writes } from "./memoryProposalPreview.tsx";
import type {
  ConsolDelay,
  ConsolProposal,
  ConsolProposalView,
  ConsolStatus,
} from "./memoryTypes.ts";

const RUN_POLL_MS = 3000;

/** Go's Duration.String ("3h0m0s", "1m30.5s", "500ms") in milliseconds; 0 when it is not one. */
export function parseGoDuration(s: string | undefined): number {
  if (!s) return 0;
  const unit: Record<string, number> = { h: 3600e3, m: 60e3, s: 1e3, ms: 1 };
  let total = 0;
  for (const m of s.matchAll(/(\d+(?:\.\d+)?)(ms|h|m|s)/g)) total += parseFloat(m[1]) * unit[m[2]];
  return total;
}

/** A Go duration as "15 min" / "2 h" for the status line; the raw string when it is not one. */
export function humanDuration(s: string | undefined): string {
  const ms = parseGoDuration(s);
  if (!ms) return s ?? "";
  const min = Math.round(ms / 60e3);
  return min % 60 === 0 && min >= 60 ? `${min / 60} h` : `${min} min`;
}

/** A proposal with nothing the Agent can publish (every item is a note) is advice: it has no Approve. */
export const isAdviceOnly = (p: Pick<ConsolProposal, "items">): boolean =>
  !p.items.some(writes);

export type StatusFilter = "all" | "pending" | "decided" | "expired";
const DECIDED = new Set(["approved", "rejected", "refused", "partial"]);
export const matchesFilter = (status: string, f: StatusFilter): boolean =>
  f === "all" || (f === "decided" ? DECIDED.has(status) : status === f);

/** Retry reopens the observations of a proposal that did not end in a publish. */
export const canRetry = (status: string): boolean => status === "rejected" || status === "expired" || status === "refused" || status === "partial";

export const delayCause = (d: ConsolDelay): string =>
  tMaybe("mem.cs_cause_" + d.cause.replace(/-/g, "_"), { n: d.estimate ? d.estimate.toLocaleString() : "?" }) ?? d.cause;

/** The Agent's refusal of a decision as a sentence a member can act on. `code` is the Agent's
 *  error code (not_pending, stale, forgotten, exists, invalid, secret). */
export function refusalText(tr: ReturnType<typeof useT>, code: string | undefined, fallback: string): string {
  switch (code) {
    case "stale":
      return tr("mem.cs_err_stale");
    case "forgotten":
      return tr("mem.cs_err_forgotten");
    case "exists":
      return tr("mem.cs_err_exists");
    case "invalid":
      return tr("mem.cs_err_invalid");
    case "secret":
      return tr("mem.cs_err_secret");
    case "not_pending":
      return tr("mem.cs_err_not_pending");
    case "not_found":
      return tr("mem.cs_err_not_found");
    case "run_in_flight":
      return tr("mem.cs_err_run_in_flight");
    case "disabled":
      return tr("mem.cs_err_disabled");
  }
  return fallback;
}

// ConsolidationSettings is the switch and the last run's status (Agent memory > Settings). The
// switch is a ui-pref (memoryConsolidation, default off): turning it on sends memory text to a model
// and spends tokens while the workspace is idle, so it says so, and the Agent only accepts the
// change with the member-origin mark (the ui-prefs relay is signed).
export function ConsolidationSettings({ running, reload = 0 }: { running: boolean; reload?: number }) {
  const tr = useT();
  const s = useSettings();
  const enabled = s.memoryConsolidation;
  return (
    <>
      <Row data-settings-item="memory.tidy-up" label={tr("mem.cs_switch")}>
        <OnOff value={enabled} onChange={(v) => setSetting("memoryConsolidation", v)} />
      </Row>
      <p className="muted ds-note">{tr("mem.cs_switch_note")}</p>
      {enabled && !s.agentMemory && <p className="mem-warn">{tr("mem.cs_needs_memory")}</p>}
      {enabled && running && <ConsolidationStatus reload={reload} />}
    </>
  );
}

// LintScheduleSettings is the switch of the scheduled lint --apply (ui-pref memoryLintSchedule, default
// off). It calls no model; it is separate from the tidy-up switch above. The Agent only accepts turning
// it on with the member-origin mark, like the tidy-up switch.
export function LintScheduleSettings() {
  const tr = useT();
  const s = useSettings();
  const enabled = s.memoryLintSchedule;
  return (
    <>
      <Row data-settings-item="memory.lint" label={tr("mem.ls_switch")}>
        <OnOff value={enabled} onChange={(v) => setSetting("memoryLintSchedule", v)} />
      </Row>
      <p className="muted ds-note">{tr("mem.ls_switch_note")}</p>
      {enabled && !s.agentMemory && <p className="mem-warn">{tr("mem.cs_needs_memory")}</p>}
    </>
  );
}

/**
 * The consolidator's status and its "run now", shared by Settings and the left pane's Memory view.
 * `active` false stops the read and the run poll (a hidden view makes no read of its own, ADR 0140
 * decision 3); `reload` re-reads; `tenant` is the workspace on screen, another one replaces this
 * status, and "run now" writes to the one confirmed and sends nothing once it changed. Required: a
 * caller that left it out could neither notice a switch nor pin the write.
 */
export function useConsolRun(reload: number, active: boolean, tenant: string) {
  const tr = useT();
  const [st, setSt] = useState<ConsolStatus | null>(null);
  const [err, setErr] = useState(false);
  // Whether the last status read said a run was going: a run that ends refreshes memory below. A
  // tenant switch empties the status, which is not a run ending, so it forgets this too.
  const wasRunning = useRef(false);
  useEffect(() => {
    wasRunning.current = false;
    setSt(null);
    setErr(false);
  }, [tenant]);
  // The first read (and its retries), the run poll and the re-read after "run now" overlap, and
  // the poll's period does not restart with each answer: only a read newer than the last one
  // landed may set the status, and a tenant switch or the view going inactive drops every read
  // begun before it.
  const guard = useReadGuard();
  const running = st?.run?.running === true;
  useLayoutEffect(() => guard.reset(tenant), [guard, tenant, active]);
  // The run poll's own lifetime, set at commit: its reads are dropped once the run has ended, so a
  // late failure cannot leave a warning nothing will clear with the poll stopped, and a tick due
  // before useInterval's passive cleanup starts none. Not the shared guard: a run ending seen just
  // after a tenant switch must not kill the new tenant's first read. `load` also aborts it the
  // moment it adopts a finished status: the layout cleanup only runs at commit, and a failure
  // answered in the same batch would otherwise still pass. A running status adopted right after
  // in that batch replaces the aborted controller, since `running` never changes across the commit
  // and the layout effect would not start a new lifetime.
  const pollAc = useRef<AbortController | null>(null);
  useLayoutEffect(() => {
    if (!running || !active) return;
    const ac = new AbortController();
    pollAc.current = ac;
    return () => {
      ac.abort();
      pollAc.current?.abort();
      pollAc.current = null;
    };
  }, [running, active, tenant]);
  const load = useCallback(async (tk: ReadTicket, signal?: AbortSignal) => {
    const res = await getConsolStatus();
    // useRetryLoad aborts a read whose reload was superseded, even for the same tenant; the poll's
    // signal is aborted once the run has ended.
    if (signal?.aborted || !tk.current()) return true;
    // Right after a start the Agent answers 5xx for a moment: retried, never settled as a failure.
    if (isTransientErr(res)) return false;
    if (res !== null && !isOk(res)) {
      // Shown but not landed: an older read that does succeed still clears it and sets the status
      // (the next poll clears it too, see below).
      if (tk.fresh()) setErr(true);
      return true;
    }
    if (!tk.land()) return true;
    setErr(false);
    setSt(res);
    if (res?.run?.running !== true) pollAc.current?.abort();
    else if (pollAc.current?.signal.aborted) pollAc.current = new AbortController();
    return true;
  }, []);
  useRetryLoad(async (signal) => (active ? load(guard.begin(tenant), signal) : true), [reload, active, tenant, load]);
  // A run that just finished may have queued proposals: everything memory-shaped reads again, the
  // list and the activity bar's count included, instead of waiting for the next poll.
  useEffect(() => {
    if (wasRunning.current && !running) useMemoryStore.getState().bump();
    wasRunning.current = running;
  }, [running]);
  // While a run is in flight the status is re-read so the progress and the final report appear
  // without a page action; it stops by itself once the Agent says nothing is running.
  // A failed read does not stop it: the next poll clears the warning by itself, whereas stopping would
  // leave a stale "running" that only a reload could end. The interval is bounded and cleared on unmount.
  useInterval(() => {
    const signal = pollAc.current?.signal;
    if (signal && !signal.aborted) void load(guard.begin(tenant), signal);
  }, running && active ? RUN_POLL_MS : null);

  const [starting, setStarting] = useState(false);
  // setStarting is asynchronous state; the ref stops a second click that lands before it renders.
  const inFlight = useRef(false);
  const toast = useToast();
  const askConfirm = useConfirm();
  const runNow = async (all: boolean) => {
    if (!st || inFlight.current || running) return;
    // The view this click was made in: a tenant switch or the view being hidden while the dialog is
    // open (or before the re-read) leaves this ticket dead.
    const origin = guard.begin(tenant);
    const confirmedFor = tenant;
    // The selection itself, read live: the ticket only dies once React re-renders after a switch,
    // and an empty `tenant` sends no header, so the wrapper would fill in the new selection. A
    // click made while the screen still shows another tenant is refused too, dialog included.
    const selectedAtClick = getTenant();
    if (selectedAtClick !== confirmedFor) return;
    const budget = st.config.tokenBudget;
    const ok = await askConfirm({
      title: tr("mem.cs_run_title"),
      body: (
        <>
          <p>{tr(all ? "mem.cs_run_body_all" : "mem.cs_run_body")}</p>
          <p>{budget ? tr("mem.cs_run_budget", { n: budget.toLocaleString() }) : tr("mem.cs_run_budget_unknown")}</p>
          <p className="muted">{tr("mem.cs_run_note")}</p>
        </>
      ),
      confirmLabel: tr("mem.cs_run_confirm"),
    });
    if (!ok || inFlight.current || !origin.current() || getTenant() !== selectedAtClick) return;
    inFlight.current = true;
    setStarting(true);
    try {
      // No id to repeat in the query: the CP audit row for this write has no target.
      const res = await runConsolidation(all, confirmedFor);
      if (!isOk(res)) toast(refusalText(tr, res.error.code, errDetail(res.error)));
      else toast(tr("mem.cs_run_started"), { kind: "success" });
    } catch {
      // The request may or may not have reached the Agent: the re-read below shows which.
      toast(tr("mem.af_failed"));
    } finally {
      inFlight.current = false;
      setStarting(false);
      if (origin.current()) await load(guard.begin(tenant));
    }
  };
  return { st, err, running, starting, runNow };
}

function ConsolidationStatus({ reload }: { reload: number }) {
  const tr = useT();
  const tenant = useTenantStore((s) => s.tenant);
  const { st, err, running, starting, runNow: run } = useConsolRun(reload, true, tenant);
  const [all, setAll] = useState(false);
  const runNow = () => run(all);
  if (err) return <p className="mem-warn">{tr("mem.cs_status_failed")}</p>;
  if (!st) return <p className="muted ds-note">{tr("common.loading")}</p>;
  const last = st.lastRun;
  const lastRun = st.trigger.lastRun ? Date.parse(st.trigger.lastRun) : NaN;
  const next = Number.isNaN(lastRun) ? NaN : lastRun + parseGoDuration(st.config.minInterval);
  const pending = st.counts.pending ?? 0;
  return (
    <div className="mem-cs-status" role="status" data-settings-item="memory.tidy-up-run">
      <h4>{tr("mem.cs_status_title")}</h4>
      <p>
        {last
          ? tr("mem.cs_last_run", {
              when: fmtDateTime(last.finished, DATETIME_FULL),
              status: tMaybe("mem.cs_run_" + last.status) ?? last.status,
            })
          : tr("mem.cs_never_run")}
        {last?.manual ? ` ${tr("mem.cs_last_manual")}` : ""}
        {last?.error ? ` — ${last.error}` : ""}
      </p>
      <p className="muted">
        {Number.isNaN(next)
          ? tr("mem.cs_next_any")
          : next <= Date.now()
            ? tr("mem.cs_next_due")
            : tr("mem.cs_next_at", { when: fmtDateTime(next, DATETIME_FULL) })}
        {" · "}
        {tr("mem.cs_next_rule", { idle: humanDuration(st.config.idleAfter) })}
      </p>
      <p>{tr("mem.cs_pending_count", { n: pending })}</p>
      <div className="mem-cs-run">
        {running ? (
          <p>
            {tr(st.run?.manual ? "mem.cs_running_manual" : "mem.cs_running_auto")}
            {(st.run?.total ?? 0) > 0 ? ` ${tr("mem.cs_running_progress", { n: Math.min((st.run?.done ?? 0) + 1, st.run!.total), m: st.run!.total })}` : ""}
          </p>
        ) : null}
        <button type="button" disabled={running || starting} onClick={() => void runNow()}>
          {tr("mem.cs_run_button")}
        </button>{" "}
        <label className="muted">
          <input type="checkbox" checked={all} disabled={running || starting} onChange={(e) => setAll(e.target.checked)} />{" "}
          {tr("mem.cs_run_all")}
        </label>
      </div>
      {st.waiting.length > 0 && (
        <>
          <p>{tr("mem.cs_delayed_title")}</p>
          <ul className="mem-findings">
            {st.waiting.map((d) => (
              <li key={d.topic}>
                <code>{d.memory || d.topic}</code> — {delayCause(d)}
              </li>
            ))}
          </ul>
        </>
      )}
    </div>
  );
}

const statusLabel = (status: string): string => tMaybe("mem.cs_status_" + status) ?? status;

export function ProposalDetail({
  id,
  version,
  onDecided,
}: {
  id: string;
  version: number;
  onDecided: () => void;
}) {
  const tr = useT();
  const toast = useToast();
  const askConfirm = useConfirm();
  const [view, setView] = useState<ConsolProposalView | null>(null);
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  // setBusy is asynchronous state; the ref stops a second click that lands before it renders.
  const inFlight = useRef(false);

  useEffect(() => {
    let live = true;
    setView(null);
    setErr("");
    getConsolProposal(id)
      .then((r) => {
        if (!live) return;
        if (r !== null && !isOk(r)) setErr(refusalText(tr, r.error.code, errDetail(r.error)));
        else setView(r);
      })
      .catch(() => live && setErr(tr("mem.cs_load_failed")));
    return () => {
      live = false;
    };
  }, [id, version, tr]);

  // The id goes in the query as well as the body: the CP audit ledger reads the URL only.
  const send = (verb: "approve" | "reject" | "retry") => decideConsolProposal(verb, id);

  // After any refusal the proposal is re-read: a decided or expired one must not keep its buttons.
  const refused = async (code: string | undefined, fallback: string) => {
    toast(refusalText(tr, code, fallback));
    onDecided();
  };

  const decide = async (verb: "approve" | "reject" | "retry") => {
    if (!view || inFlight.current) return;
    if (verb === "approve") {
      const targets = view.items.filter(writes);
      const ok = await askConfirm({
        title: tr("mem.cs_approve_title"),
        body: (
          <>
            <p>{tr("mem.cs_approve_body", { n: targets.length })}</p>
            <ul>
              {targets.map((i) => (
                <li key={i.op + i.name}>
                  <code>{i.name}</code> ({tMaybe("mem.cs_op_" + i.op) ?? i.op})
                </li>
              ))}
            </ul>
          </>
        ),
        confirmLabel: tr("mem.cs_approve"),
      });
      if (!ok) return;
    }
    if (inFlight.current) return;
    inFlight.current = true;
    setBusy(true);
    try {
      const res = await send(verb);
      if (!isOk(res)) return await refused(res.error.code, errDetail(res.error));
      toast(verb === "approve" ? tr("mem.cs_done_approve") : verb === "reject" ? tr("mem.cs_done_reject") : tr("mem.cs_done_retry"), {
        kind: "success",
      });
      onDecided();
    } catch {
      // The request may or may not have reached the Agent: re-read what is there.
      toast(tr("mem.af_failed"));
      onDecided();
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  };

  if (err) return <p className="mem-warn pad">{err}</p>;
  if (!view) return <p className="muted pad">{tr("common.loading")}</p>;
  const pending = view.status === "pending";
  const advice = isAdviceOnly(view);
  const stale = view.itemViews.some((i) => i.stale);
  return (
    <div className="mem-cs-detail">
      {/* The subject of the change, not the clustering topic: for an exported create the topic
          memory may be unrelated to what is written (#3718). */}
      <h4 className="mem-cs-subject">
        <span className={"mem-badge cs-" + view.status}>{statusLabel(view.status)}</span> <code>{proposalSubject(view)}</code>
      </h4>
      {advice && <p className="muted ds-note">{tr("mem.cs_advice_only")}</p>}
      {pending && stale && <p className="mem-warn">{tr("mem.cs_err_stale")}</p>}
      {view.status === "expired" && <p className="mem-warn">{tr("mem.cs_err_not_pending_expired")}</p>}
      {view.reason && (view.status === "refused" || view.status === "partial") && (
        <p className="mem-warn">{tr("mem.cs_refused_why", { why: view.reason })}</p>
      )}
      <ProposalPreview view={view} />
      {/* After the preview: the buttons come after what they would do. */}
      <div className="mem-cs-actions">
        {pending && !advice && (
          <button type="button" disabled={busy || stale} onClick={() => void decide("approve")}>
            {tr("mem.cs_approve")}
          </button>
        )}
        {pending && (
          <button type="button" disabled={busy} onClick={() => void decide("reject")}>
            {tr("mem.cs_reject")}
          </button>
        )}
        {canRetry(view.status) && (
          <button type="button" disabled={busy} onClick={() => void decide("retry")}>
            {tr("mem.cs_retry")}
          </button>
        )}
      </div>
      <p className="muted">
        {tr("mem.pv_topic")} <code>{view.memory}</code> · {view.scope === "user" ? tr("mem.af_scope_user") : view.projectId || ""}
        {" · "}
        {tr("mem.cs_created", { when: fmtDateTime(view.created, DATETIME_FULL) })}
        {pending && ` · ${tr("mem.cs_expires", { when: fmtDateTime(view.expires, DATETIME_FULL) })}`}
      </p>
      {view.targetRevisions && Object.keys(view.targetRevisions).length > 0 && (
        <p className="muted">
          {tr("mem.cs_target_revisions")}{" "}
          {Object.entries(view.targetRevisions).map(([n, r]) => (
            <code key={n}>
              {n}@{r}{" "}
            </code>
          ))}
        </p>
      )}
      <h5>{tr("mem.cs_evidence")}</h5>
      {view.evidence.length === 0 ? (
        <p className="muted">{tr("mem.cs_evidence_none")}</p>
      ) : (
        <ul className="mem-findings">
          {view.evidence.map((e) => (
            <li key={e.id}>
              <code>{e.source}</code> {e.rule && <code>{e.rule}</code>} {e.note}
            </li>
          ))}
        </ul>
      )}
      <p className="muted ds-note">{tr("mem.cs_observations", { n: view.observationIds.length })}</p>
    </div>
  );
}

export function ProposalsPanel({ reload, onChanged }: { reload: number; onChanged: () => void }) {
  const tr = useT();
  const [list, setList] = useState<ConsolProposal[] | null>(null);
  const [loadErr, setLoadErr] = useState("");
  const [filter, setFilter] = useState<StatusFilter>("pending");
  const [sel, setSel] = useState("");
  const [version, setVersion] = useState(0);

  useRetryLoad(async (signal) => {
    const res = await getConsolProposals();
    if (signal.aborted) return true;
    setLoadErr(isOk(res) ? "" : errDetail(res.error));
    setList(isOk(res) ? (res.proposals ?? []) : []);
    return true;
  }, [reload, version]);

  const shown = useMemo(() => (list ?? []).filter((p) => matchesFilter(p.status, filter)), [list, filter]);
  useEffect(() => {
    setSel((cur) => (cur && shown.some((p) => p.id === cur) ? cur : (shown[0]?.id ?? "")));
  }, [shown]);

  const count = (f: StatusFilter) => (list ?? []).filter((p) => matchesFilter(p.status, f)).length;
  const filters: [StatusFilter, string][] = [
    ["pending", tr("mem.cs_filter_pending", { n: count("pending") })],
    ["decided", tr("mem.cs_filter_decided", { n: count("decided") })],
    ["expired", tr("mem.cs_filter_expired", { n: count("expired") })],
    ["all", tr("mem.cs_filter_all", { n: count("all") })],
  ];

  return (
    <div className="mem-changes mem-cs">
      <h4>{tr("mem.cs_title")}</h4>
      <p className="muted ds-hint">{tr("mem.cs_hint")}</p>
      {loadErr && <p className="mem-warn">{loadErr}</p>}
      <Choice value={filter} options={filters} onChange={(v) => setFilter(v as StatusFilter)} />
      <div className="mem-body">
        <ul className="mem-list">
          {list === null ? (
            <li className="muted pad">{tr("common.loading")}</li>
          ) : shown.length === 0 ? (
            !loadErr && <li className="muted pad">{tr("mem.cs_empty")}</li>
          ) : (
            shown.map((p) => (
              <li key={p.id}>
                <button
                  type="button"
                  className={"mem-snap" + (p.id === sel ? " mem-snap--active" : "")}
                  aria-current={p.id === sel ? "true" : undefined}
                  onClick={() => setSel(p.id)}
                >
                  <span className="mem-snap-when">{fmtDateTime(p.created, DATETIME_FULL)}</span>
                  <span className={"mem-badge cs-" + p.status}>{statusLabel(p.status)}</span>
                  <span className="mem-af-name">{proposalSubject(p)}</span>
                  <span className="mem-snap-what muted">
                    {isAdviceOnly(p) ? tr("mem.cs_advice") : tr("mem.cs_items", { n: p.items.length })}
                  </span>
                </button>
              </li>
            ))
          )}
        </ul>
        <div className="mem-diff">
          {sel && (
            <ProposalDetail
              id={sel}
              version={version}
              onDecided={() => {
                setVersion((n) => n + 1);
                onChanged();
              }}
            />
          )}
        </div>
      </div>
    </div>
  );
}
