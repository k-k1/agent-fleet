// ArchiveFinishedDialog — "Archive finished sessions…" and "Archive all but the latest 5…" of a
// schedule (#7634). It says what will be archived and what will not, then sends the eligible names
// to POST /api/sessions/archive-stopped, which skips (never stops) one resumed since.
//
// The schedule list is read when the dialog opens and again before sending: it says which sessions a
// schedule reuses, and without it nothing is sent.
import { useCallback, useEffect, useMemo, useState, useSyncExternalStore } from "react";
import { Modal } from "../../ui/Modal.tsx";
import { Button } from "../../ui/Button.tsx";
import { useT, tCount } from "../../lib/i18n/index.ts";
import { displayName } from "../../lib/sessionview.ts";
import { useActiveWorkingSet } from "../../lib/workingSetsStore.ts";
import { foldScopeKey, getFoldScopeRev, subscribeFoldScope } from "../../lib/foldStore.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { useReposStore } from "../repos/store.ts";
import { sessionListIsCurrent, useSessionsStore } from "../sessions/store.ts";
import { postArchiveStopped, useArchiveReason } from "../active/archiveRequest.ts";
import { ARCHIVE_BATCH, EMPTY_OUTCOME, addResults, archiveBatches, resultsOf, type ArchiveOutcome } from "../active/archiveStopped.ts";
import { scheduleList } from "./api.ts";
import { readScheduleList } from "./read.ts";
import { buildScheduledRuns } from "./scheduledSessions.ts";
import { planArchiveFinished, reusedSessions, type FinishedSkipReason } from "./archiveFinished.ts";
import { useArchiveFinishedTarget, type ArchiveFinishedTarget } from "./archiveFinishedStore.ts";

async function readReused(): Promise<ReadonlySet<string> | null> {
  try {
    const { items } = readScheduleList(await scheduleList());
    return items ? reusedSessions(items) : null;
  } catch {
    return null;
  }
}

export function ArchiveFinishedHost() {
  const target = useArchiveFinishedTarget((s) => s.target);
  return target ? <ArchiveFinishedDialog key={target.roots.join(" ")} target={target} /> : null;
}

function ArchiveFinishedDialog({ target }: { target: ArchiveFinishedTarget }) {
  const tr = useT();
  const words = useArchiveReason();
  const why = (code: string | undefined) => {
    switch (code as FinishedSkipReason) {
      case "reused": return tr("sched.arch_reason_reused");
      case "run_live": return tr("sched.arch_reason_run_live");
      case "run_waits": return tr("sched.arch_reason_run_waits");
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
  const load = useCallback(() => {
    setReused(undefined);
    void readReused().then(setReused);
  }, []);
  useEffect(load, [load]);
  const [phase, setPhase] = useState<"ask" | "running" | "done">("ask");
  const [progress, setProgress] = useState({ done: 0, total: 0 });
  const [outcome, setOutcome] = useState<ArchiveOutcome>(EMPTY_OUTCOME);
  // Names and titles as they were asked about: an archived session leaves the list.
  const [asked, setAsked] = useState<ReadonlyMap<string, string>>(() => new Map());

  const plan = useMemo(
    () => planArchiveFinished(new Set(target.roots), buildScheduledRuns(sessions, wset, repos), buildScheduledRuns(sessions), reused ?? new Set()),
    [target, sessions, wset, repos, reused],
  );
  const busy = phase === "running";

  const run = async () => {
    // What the member sees counted on the button is what may be sent: the fresh read only takes away.
    const counted = plan.eligible.map((s) => s.name);
    if (counted.length === 0 || busy) return;
    setAsked(new Map([...plan.eligible, ...plan.skipped.map((k) => k.session)].map((s) => [s.name, displayName(s)])));
    setPhase("running");
    setProgress({ done: 0, total: counted.length });
    const fresh = await readReused();
    if (getFoldScopeRev() !== rev) return;
    if (!fresh) {
      setReused(null);
      setPhase("ask");
      return;
    }
    const sent = counted.filter((n) => !fresh.has(n));
    let acc = addResults(EMPTY_OUTCOME, [
      ...plan.skipped.map((k) => ({ name: k.session.name, outcome: "skipped" as const, reason: k.reason })),
      ...counted.filter((n) => fresh.has(n)).map((name) => ({ name, outcome: "skipped" as const, reason: "reused" })),
    ]);
    let done = 0;
    setOutcome(acc);
    for (const batch of archiveBatches(sent, ARCHIVE_BATCH)) {
      // A switch while it runs: the rest belongs to the scope the member left.
      if (getFoldScopeRev() !== rev) return;
      const body = await postArchiveStopped(batch);
      if (getFoldScopeRev() !== rev) return;
      const results = resultsOf(batch, body);
      for (const r of results) if (r.outcome === "archived") useLayoutStore.getState().closeSessionPanes(r.name);
      acc = addResults(acc, results);
      done += batch.length;
      setOutcome(acc);
      setProgress({ done, total: sent.length });
    }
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
      </div>
      <footer className="ui-modal-foot">
        {reused === null && <Button onClick={load}>{tr("sched.retry")}</Button>}
        <Button onClick={close} disabled={busy}>
          {phase === "done" ? tr("common.close") : tr("common.cancel")}
        </Button>
        {phase !== "done" && (
          <Button variant="primary" onClick={() => void run()} disabled={busy || !reused || plan.eligible.length === 0}>
            {tCount("sched.arch_confirm", plan.eligible.length)}
          </Button>
        )}
      </footer>
    </Modal>
  );
}
