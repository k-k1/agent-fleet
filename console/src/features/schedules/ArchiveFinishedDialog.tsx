// ArchiveFinishedDialog — "Archive finished sessions…" and "Archive all but the latest 5…" of a
// schedule (#7634). It says what will be archived and what will not, then sends the eligible names
// to POST /api/sessions/archive-stopped, which skips (never stops) one resumed since.
//
// The schedule list is read when the dialog opens and again before every request: it says which sessions a
// schedule reuses, and without it nothing is sent. Each request is planned again from the stores as
// they are then; the Agent judges one name at a time, so a session resumed after that is left running
// while the rest of its run is archived.
import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { Modal } from "../../ui/Modal.tsx";
import { Button } from "../../ui/Button.tsx";
import { useT, tCount } from "../../lib/i18n/index.ts";
import { displayName } from "../../lib/sessionview.ts";
import { activeWorkingSet, useActiveWorkingSet } from "../../lib/workingSetsStore.ts";
import { getSettings } from "../../lib/settings.ts";
import { useWorkspaceStore, wsRunning } from "../../core/store/workspace.ts";
import { foldScopeKey, getFoldScopeRev, subscribeFoldScope } from "../../lib/foldStore.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { useReposStore, type Repo } from "../repos/store.ts";
import type { Session } from "../../types/session.ts";
import type { WorkingSet } from "../../lib/workingSets.ts";
import { sessionListIsCurrent, useSessionsStore } from "../sessions/store.ts";
import { postArchiveStopped, useArchiveReason } from "../active/archiveRequest.ts";
import { ARCHIVE_BATCH, EMPTY_OUTCOME, addResults, resultsOf, type ArchiveOutcome } from "../active/archiveStopped.ts";
import { scheduleList } from "./api.ts";
import { readScheduleList } from "./read.ts";
import { buildScheduledRuns } from "./scheduledSessions.ts";
import { finishedRoots, keepNewest, planArchiveFinished, reusedSessions, type FinishedSkipReason } from "./archiveFinished.ts";
import { useArchiveFinishedTarget, type ArchiveFinishedTarget } from "./archiveFinishedStore.ts";

/** How long the schedule list may take before it counts as unread. */
export const SCHEDULES_READ_MS = 20_000;

async function readReused(): Promise<ReadonlySet<string> | null> {
  let timer = 0;
  const limit = new Promise<null>((resolve) => {
    timer = window.setTimeout(() => resolve(null), SCHEDULES_READ_MS);
  });
  const ask = (async () => {
    try {
      const { items } = readScheduleList(await scheduleList());
      return items ? reusedSessions(items) : null;
    } catch {
      return null;
    }
  })();
  try {
    return await Promise.race([ask, limit]);
  } finally {
    window.clearTimeout(timer);
  }
}

export function ArchiveFinishedHost() {
  const target = useArchiveFinishedTarget((s) => s.target);
  return target ? <ArchiveFinishedDialog key={`${target.keep} ${target.roots.join(" ")}`} target={target} /> : null;
}

function ArchiveFinishedDialog({ target }: { target: ArchiveFinishedTarget }) {
  const tr = useT();
  const words = useArchiveReason();
  const why = (code: string | undefined) => {
    switch (code as FinishedSkipReason) {
      case "reused": return tr("sched.arch_reason_reused");
      case "run_live": return tr("sched.arch_reason_run_live");
      case "run_waits": return tr("sched.arch_reason_run_waits");
      case "run_blocked": return tr("sched.arch_reason_run_blocked");
      case "run_too_large": return tr("sched.arch_reason_run_too_large", { n: ARCHIVE_BATCH });
      case "run_kept": return tr("sched.arch_reason_run_kept");
      case "run_changed": return tr("sched.arch_reason_run_changed");
      case "no_schedules": return tr("sched.arch_reason_no_schedules");
      default: return words(code);
    }
  };
  const close = useArchiveFinishedTarget((s) => s.close);
  // The member and tenant it was opened in, by revision too: names mean nothing in another one.
  const [scope] = useState(foldScopeKey);
  const [rev] = useState(getFoldScopeRev);
  const revNow = useSyncExternalStore(subscribeFoldScope, getFoldScopeRev);
  useEffect(() => {
    if (revNow !== rev) close();
  }, [revNow, rev, close]);
  const sessions = useSessionsStore((s) => s.sessions);
  const owner = useSessionsStore((s) => s.owner);
  const repos = useReposStore((s) => s.repos);
  const wset = useActiveWorkingSet();
  // undefined: being read; null: the read failed.
  const [reused, setReused] = useState<ReadonlySet<string> | null | undefined>(undefined);
  const running = wsRunning(useWorkspaceStore((s) => s.state));
  // Closing while the list is read again must stop the send that follows it.
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  const load = useCallback(() => {
    setReused(undefined);
    void readReused().then(setReused);
  }, []);
  useEffect(load, [load]);
  const [phase, setPhase] = useState<"ask" | "checking" | "running" | "done">("ask");
  const [progress, setProgress] = useState({ done: 0, total: 0 });
  const [outcome, setOutcome] = useState<ArchiveOutcome>(EMPTY_OUTCOME);
  // Names and titles as they were asked about: an archived session leaves the list.
  const [asked, setAsked] = useState<ReadonlyMap<string, string>>(() => new Map());

  const planOf = useCallback(
    (list: Session[], set: WorkingSet | null, repoList: Repo[], reusedNow: ReadonlySet<string>) => {
      const shown = buildScheduledRuns(list, set, repoList);
      const all = buildScheduledRuns(list);
      const planned = planArchiveFinished(new Set(target.roots), shown, all, reusedNow);
      if (!target.keep) return planned;
      const group = new Set(target.group);
      return keepNewest(planned, new Set(finishedRoots(shown.filter((r) => group.has(r.root.name)), all, target.keep)));
    },
    [target],
  );
  const plan = useMemo(() => planOf(sessions, wset, repos, reused ?? new Set()), [planOf, sessions, wset, repos, reused]);
  const busy = phase === "running";

  /** The plan as the stores are now: what was counted can only shrink. */
  const planNow = (reusedNow: ReadonlySet<string>) =>
    planOf(useSessionsStore.getState().sessions, activeWorkingSet(getSettings()), useReposStore.getState().repos, reusedNow);
  /** Nothing more may be sent: closed, another member or tenant, or no Agent to ask. */
  const gone = () => !mounted.current || getFoldScopeRev() !== rev || !wsRunning(useWorkspaceStore.getState().state);

  const run = async () => {
    const counted = new Set(plan.eligible.map((s) => s.name));
    if (counted.size === 0 || phase !== "ask") return;
    setAsked(new Map([...plan.eligible, ...plan.skipped.map((k) => k.session)].map((s) => [s.name, displayName(s)])));
    setPhase("checking");
    const fresh = await readReused();
    if (!mounted.current || getFoldScopeRev() !== rev) return;
    if (!fresh || gone()) {
      if (!fresh) setReused(null);
      setPhase("ask");
      return;
    }
    setPhase("running");
    // A run travels in one request, so that it is judged at one moment.
    const batches: (typeof plan.runs)[] = [];
    let size = 0;
    for (const r of plan.runs) {
      if (!batches.length || size + r.sessions.length > ARCHIVE_BATCH) {
        batches.push([]);
        size = 0;
      }
      batches[batches.length - 1].push(r);
      size += r.sessions.length;
    }
    const total = counted.size;
    let acc = addResults(EMPTY_OUTCOME, plan.skipped.map((k) => ({ name: k.session.name, outcome: "skipped" as const, reason: k.reason })));
    let done = 0;
    setOutcome(acc);
    setProgress({ done, total });
    const report = (names: string[], outcome: "skipped" | "failed", reason: string) => {
      acc = addResults(acc, names.map((name) => ({ name, outcome, reason })));
    };
    let reusedNow: ReadonlySet<string> | null = fresh;
    for (const [i, batch] of batches.entries()) {
      const names = batch.flatMap((r) => r.sessions.map((s) => s.name));
      // Read again for every request: a schedule may take one up while an earlier one is out.
      if (i > 0 && reusedNow) reusedNow = await readReused();
      if (getFoldScopeRev() !== rev) return;
      // Without the schedules, or an Agent to ask, the rest is reported, not dropped from the count.
      if (!reusedNow || gone()) {
        report(names, "failed", reusedNow ? "no_answer" : "no_schedules");
      } else {
        // Planned after the last wait, so that nothing happens between this judgement and the send.
        const now = planNow(reusedNow);
        const why = new Map(now.skipped.map((k) => [k.session.name, k.reason]));
        const current = new Map(now.runs.map((r) => [r.root, r.sessions.map((s) => s.name)]));
        const send: string[] = [];
        for (const r of batch) {
          const confirmed = r.sessions.map((s) => s.name);
          const here = current.get(r.root) ?? [];
          // A run that gained a session the member was not told of is left whole: archiving the
          // rest would drop that one from the view.
          if (here.some((n) => !counted.has(n))) {
            report(confirmed, "skipped", "run_changed");
            continue;
          }
          const still = new Set(here);
          send.push(...confirmed.filter((n) => still.has(n)));
          for (const n of confirmed) if (!still.has(n)) report([n], "skipped", why.get(n) ?? "not_found");
        }
        if (send.length) {
          const body = await postArchiveStopped(send);
          // A switch while it was out: the answer is about the scope the member left.
          if (getFoldScopeRev() !== rev) return;
          const results = resultsOf(send, body);
          for (const r of results) if (r.outcome === "archived") useLayoutStore.getState().closeSessionPanes(r.name);
          acc = addResults(acc, results);
        }
      }
      done += names.length;
      setOutcome(acc);
      setProgress({ done, total });
    }
    if (getFoldScopeRev() !== rev) return;
    // In the background: a read that stalls must not hold the result or Close.
    void useSessionsStore.getState().refresh();
    setPhase("done");
  };

  // The list on screen is another scope's: nothing here may be acted on.
  if (revNow !== rev || !sessionListIsCurrent(owner, scope)) return null;

  const problems = outcome.results.filter((r) => r.outcome !== "archived");
  const skipped = phase === "done" ? problems : plan.skipped.map((k) => ({ name: k.session.name, reason: k.reason as string }));
  const byName = new Map(sessions.map((s) => [s.name, displayName(s)]));
  const nameOf = (n: string) => byName.get(n) ?? asked.get(n) ?? n;
  const managed = skipped.some((k) => k.reason === "unverified");

  return (
    <Modal title={tr("sched.arch_title")} onClose={close} lockClose={busy} className="act-arch">
      <div className="ui-modal-body act-arch-body">
        {reused === undefined ? (
          <div className="section-empty">{tr("sched.loading")}</div>
        ) : reused === null ? (
          <p role="alert">{tr("sched.arch_no_schedules")}</p>
        ) : phase === "done" ? (
          <p className="act-arch-lead" role="status">
            {tr("sched.arch_result", { archived: outcome.archived, skipped: outcome.skipped, failed: outcome.failed })}
          </p>
        ) : (
          <p className="act-arch-lead">
            {plan.eligible.length ? tCount("sched.arch_lead", plan.eligible.length) : tr("sched.arch_none")}
          </p>
        )}
        {reused && busy && <p role="status">{tr("sched.arch_progress", { done: progress.done, total: progress.total })}</p>}
        {reused && skipped.length > 0 && (
          <>
            {phase !== "done" && <p>{tCount("sched.arch_skipped", skipped.length)}</p>}
            <ul className="act-arch-list sched-arch-skipped">
              {skipped.map((k) => (
                <li key={k.name} className="act-arch-s act-arch-s--skipped">
                  {nameOf(k.name)} — {why(k.reason)}
                </li>
              ))}
            </ul>
          </>
        )}
        {reused && managed && <p>{tr("sched.arch_managed")}</p>}
        {reused && phase !== "done" && plan.eligible.length > 0 && <p>{tr("sched.arch_resumed_note")}</p>}
      </div>
      <footer className="ui-modal-foot">
        {reused === null && <Button onClick={load}>{tr("sched.retry")}</Button>}
        <Button onClick={close} disabled={busy}>
          {phase === "done" ? tr("common.close") : tr("common.cancel")}
        </Button>
        {phase !== "done" && (
          <Button variant="primary" onClick={() => void run()} disabled={phase !== "ask" || !reused || !running || plan.eligible.length === 0}>
            {tCount("sched.arch_confirm", plan.eligible.length)}
          </Button>
        )}
      </footer>
    </Modal>
  );
}
