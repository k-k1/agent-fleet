// ArchiveStoppedDialog — "Archive stopped sessions in worktrees…" (#5354).
//
// The member picks linked worktrees of one repository; the dialog sends the eligible stopped
// sessions of the picked ones to POST /api/sessions/archive-stopped, which judges each again on
// the Agent and skips, never stops, one that was resumed since the list was drawn. The list is
// recomputed from the live stores: after a run the archived sessions are gone from it and the
// failed ones are still there, with their panes untouched.
import { useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { Modal } from "../../ui/Modal.tsx";
import { Button } from "../../ui/Button.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { useT, tCount } from "../../lib/i18n/index.ts";
import { raw } from "../../core/api/client.ts";
import { displayName } from "../../lib/sessionview.ts";
import { useActiveWorkingSet } from "../../lib/workingSetsStore.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { useReposStore } from "../repos/store.ts";
import { sessionListIsCurrent, useSessionsStore } from "../sessions/store.ts";
import { foldScopeKey, getFoldScopeRev, subscribeFoldScope } from "../../lib/foldStore.ts";
import { useArchiveStoppedTarget } from "./archiveStoppedStore.ts";
import type { ArchiveStoppedTarget } from "./archiveStoppedStore.ts";
import { ARCHIVE_BATCH, EMPTY_OUTCOME, addResults, archiveBatches, archiveSelection, archiveStoppedWorktrees, resultsOf } from "./archiveStopped.ts";
import type { ArchiveOutcome } from "./archiveStopped.ts";

/** The words for a skip or failure code. A code the Console does not know reads as itself. */
function useReason(): (code: string | undefined) => string {
  const tr = useT();
  return (code) => {
    switch (code) {
      case "live": return tr("active.arch_reason_live");
      case "locked": return tr("active.arch_reason_locked");
      case "terminal": return tr("active.arch_reason_terminal");
      case "needs_member": return tr("active.arch_reason_needs_member");
      case "moving": return tr("active.arch_reason_moving");
      case "unverified": return tr("active.arch_reason_unverified");
      case "archived": return tr("active.arch_reason_archived");
      case "not_found": return tr("active.arch_reason_not_found");
      case "busy": return tr("active.arch_reason_busy");
      case "timeout": return tr("active.arch_reason_timeout");
      case "no_answer": return tr("active.arch_reason_no_answer");
      default: return code || tr("active.arch_reason_unknown");
    }
  };
}

export function ArchiveStoppedHost() {
  const target = useArchiveStoppedTarget((s) => s.target);
  // Keyed so a second open for another heading starts from a clean selection.
  return target ? <ArchiveStoppedDialog key={target.groupKey + "\u0000" + (target.folder ?? "")} target={target} /> : null;
}

/** One request, bounded on the client too: the Agent's own budget does not help when the answer
 *  never arrives (a connection that stays open, a body that stalls). An unanswered request reads
 *  as no answer for every name in it. */
const REQUEST_MS = 30_000;

async function post(names: string[]): Promise<unknown> {
  const ctl = new AbortController();
  let timer = 0;
  const limit = new Promise<null>((resolve) => {
    timer = window.setTimeout(() => {
      ctl.abort();
      resolve(null);
    }, REQUEST_MS);
  });
  const ask = (async () => {
    try {
      const res = await raw("api/sessions/archive-stopped", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ names }),
        signal: ctl.signal,
      });
      return res.ok ? ((await res.json()) as unknown) : null;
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

/** How long a name whose archive the list cannot confirm stays hidden while the read that decides
 *  it is on its way. Short on purpose: a restored session that the read never reports must not stay
 *  out of the list for as long as a whole request may take. */
const DOUBT_MS = 8_000;

/** The promise's end, however it ends, and never later than `ms`. `cancels` collects what stops the
 *  timer when the dialog goes away. */
function settled(p: Promise<unknown>, ms: number, cancels: Set<() => void>): Promise<void> {
  return new Promise((resolve) => {
    const done = () => {
      window.clearTimeout(timer);
      cancels.delete(cancel);
      resolve();
    };
    const cancel = () => window.clearTimeout(timer);
    const timer = window.setTimeout(done, ms);
    cancels.add(cancel);
    p.then(done, done);
  });
}

function ArchiveStoppedDialog({ target }: { target: ArchiveStoppedTarget }) {
  const tr = useT();
  // The scope (member and tenant) the member opened this in. Names mean nothing in another one:
  // after a switch the dialog closes, and a run that was in flight stops sending and touching panes.
  // Taken as a revision as well as a key: a switch away and back (A, B, A) leaves the key as it
  // was but is still a switch, and what was opened for the first A must not act in the second.
  const [scope] = useState(foldScopeKey);
  const [rev] = useState(getFoldScopeRev);
  const revNow = useSyncExternalStore(subscribeFoldScope, getFoldScopeRev);
  const reason = useReason();
  const close = useArchiveStoppedTarget((s) => s.close);
  const rawSessions = useSessionsStore((s) => s.sessions);
  const owner = useSessionsStore((s) => s.owner);
  const [gone, setGone] = useState<ReadonlySet<string>>(() => new Set());
  // What a confirmed answer archived stays out of the candidates even while the refreshed list is
  // still on its way, so a retry never sends it again.
  const sessions = useMemo(() => (gone.size ? rawSessions.filter((s) => !gone.has(s.name)) : rawSessions), [rawSessions, gone]);
  const current = revNow === rev && sessionListIsCurrent(owner, scope);
  useEffect(() => {
    if (revNow !== rev) close();
  }, [revNow, rev, close]);
  // A name that left the list is no longer held back: the session may come back (restored in
  // another tab), and a stale exclusion would hide it for as long as the dialog stays open. The
  // store is read per publish, not per render: a removal and a restore that React batches into one
  // render would otherwise leave the name looking as if it never left.
  useEffect(
    () =>
      useSessionsStore.subscribe((st) => {
        setGone((g) => {
          if (g.size === 0) return g;
          const present = new Set(st.sessions.map((x) => x.name));
          const still = [...g].filter((n) => present.has(n));
          return still.length === g.size ? g : new Set(still);
        });
      }),
    [],
  );
  // Which hold on a name is the latest: a release that was decided for an earlier hold (a read that
  // finishes late) must not undo the hold a later run put on the same name.
  const holdSeq = useRef(0);
  const holdOf = useRef(new Map<string, number>());
  const cancels = useRef(new Set<() => void>());
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      for (const c of cancels.current) c();
    };
  }, []);
  const hold = (names: string[]): number => {
    const token = ++holdSeq.current;
    for (const n of names) holdOf.current.set(n, token);
    setGone((g) => new Set([...g, ...names]));
    return token;
  };
  const release = (names: string[], token: number) => {
    const mine = names.filter((n) => holdOf.current.get(n) === token);
    if (!mounted.current || getFoldScopeRev() !== rev || mine.length === 0) return;
    for (const n of mine) holdOf.current.delete(n);
    setGone((g) => new Set([...g].filter((n) => !mine.includes(n))));
  };
  const repos = useReposStore((s) => s.repos);
  const wset = useActiveWorkingSet();
  const closeSessionPanes = useLayoutStore((s) => s.closeSessionPanes);
  const refresh = useSessionsStore((s) => s.refresh);
  const worktrees = useMemo(
    () => archiveStoppedWorktrees(sessions, repos, wset, target.groupKey, target.folder),
    [sessions, repos, wset, target.groupKey, target.folder],
  );
  const [picked, setPicked] = useState<ReadonlySet<string>>(() => new Set(target.folder ? [target.folder] : []));
  const [phase, setPhase] = useState<"pick" | "running" | "done">("pick");
  const [progress, setProgress] = useState({ done: 0, total: 0 });
  const [outcome, setOutcome] = useState<ArchiveOutcome>(EMPTY_OUTCOME);

  // A worktree that left the list (its last session was archived, the set changed) cannot stay picked.
  const selected = useMemo(() => new Set([...picked].filter((f) => worktrees.some((w) => w.folder === f && w.eligible.length > 0))), [picked, worktrees]);
  const names = useMemo(() => archiveSelection(worktrees, selected), [worktrees, selected]);
  const selectable = worktrees.filter((w) => w.eligible.length > 0);
  const allPicked = selectable.length > 0 && selectable.every((w) => selected.has(w.folder));
  const busy = phase === "running";
  const byName = useMemo(() => new Map(sessions.map((s) => [s.name, s] as const)), [sessions]);

  const toggle = (folder: string) =>
    setPicked((p) => {
      const next = new Set(p);
      if (!next.delete(folder)) next.add(folder);
      return next;
    });

  const run = async () => {
    // The names are fixed here: what the member sees counted on the button is what is sent.
    const sent = names;
    if (sent.length === 0 || busy) return;
    setPhase("running");
    setOutcome(EMPTY_OUTCOME);
    setProgress({ done: 0, total: sent.length });
    let acc = EMPTY_OUTCOME;
    for (const batch of archiveBatches(sent, ARCHIVE_BATCH)) {
      // A member or tenant switch while the run goes: the rest of the names belong to the scope
      // the member left, so nothing more is sent, and nothing of the answer is applied.
      if (getFoldScopeRev() !== rev) return;
      // Names of this batch that were off the list at some moment before the answer: another tab
      // may have archived and restored them, so the answer alone cannot order them (see `doubtful`).
      const left = new Set<string>();
      const noteLeft = (list: { name: string }[]) => {
        const here = new Set(list.map((x) => x.name));
        for (const n of batch) if (!here.has(n)) left.add(n);
      };
      noteLeft(useSessionsStore.getState().sessions);
      // The store is read per publish, not per render: a removal and a restore that React batches
      // into one render would otherwise leave no trace.
      const unwatch = useSessionsStore.subscribe((st) => noteLeft(st.sessions));
      let body: unknown;
      try {
        body = await post(batch);
      } finally {
        unwatch();
      }
      if (getFoldScopeRev() !== rev) return;
      const results = resultsOf(batch, body);
      // Only a session that is really archived loses its panes; a failed or skipped one is
      // still there to look at.
      const done = results.filter((r) => r.outcome === "archived").map((r) => r.name);
      for (const n of done) closeSessionPanes(n);
      // Only names the list still holds are held back: a refresh that landed before this answer
      // already dropped the others, and a restore of one after the answer must show.
      const listed = new Set(useSessionsStore.getState().sessions.map((x) => x.name));
      const held = done.filter((n) => listed.has(n));
      if (held.length) {
        const token = hold(held);
        // Held names the list showed off at some moment during the request are doubtful: it cannot
        // say whether they were restored before the archive (still archived, the row is stale) or
        // after it (really back). A list requested after this answer is ordered after the archive,
        // so it decides; until it has been read (or DOUBT_MS pass) they stay hidden.
        const doubtful = held.filter((n) => left.has(n));
        if (doubtful.length) void settled(refresh(), DOUBT_MS, cancels.current).then(() => release(doubtful, token));
      }
      acc = addResults(acc, results);
      setOutcome(acc);
      setProgress({ done: acc.results.length, total: sent.length });
    }
    // The list is refreshed in the background: a read that stalls must not hold the result or Close.
    void refresh();
    setPhase("done");
  };

  const nameOf = (name: string) => {
    const s = byName.get(name);
    return s ? displayName(s) : name;
  };
  const problems = outcome.results.filter((r) => r.outcome !== "archived");
  // The list on screen is another scope's (a switch just happened): nothing here may be acted on.
  if (!current) return null;

  return (
    <Modal title={tr("active.arch_title", { repo: target.label })} onClose={close} lockClose={busy} className="act-arch">
      <div className="ui-modal-body act-arch-body">
        <p className="act-arch-lead">{tr("active.arch_lead")}</p>
        {worktrees.length === 0 ? (
          <div className="section-empty">{phase === "done" ? tr("active.arch_none_left") : tr("active.arch_none")}</div>
        ) : (
          <>
            {selectable.length > 1 && (
              <label className="act-arch-all">
                <input type="checkbox" checked={allPicked} disabled={busy} onChange={() => setPicked(allPicked ? new Set() : new Set(selectable.map((w) => w.folder)))} />
                {tr("active.arch_select_all")}
              </label>
            )}
            <ul className="act-arch-list">
              {worktrees.map((w) => (
                <li key={w.folder} className="act-arch-wt" data-archive-worktree={w.folder}>
                  <label className="act-arch-row">
                    <input type="checkbox" checked={selected.has(w.folder)} disabled={busy || w.eligible.length === 0} onChange={() => toggle(w.folder)} />
                    <span className="act-arch-name">
                      <span className="act-arch-folder">{w.folder}</span>
                      {w.branch && <span className="act-arch-branch">{w.branch}</span>}
                    </span>
                    <span className="act-arch-counts">
                      {tCount("active.arch_eligible", w.eligible.length)}
                      {w.skipped.length > 0 && <> · {tCount("active.arch_skipped", w.skipped.length)}</>}
                    </span>
                  </label>
                  <details className="act-arch-sessions">
                    <summary>{tr("active.arch_inspect")}</summary>
                    <ul>
                      {w.eligible.map((s) => (
                        <li key={s.name} className="act-arch-s">
                          <Icon name="archive" /> {displayName(s)}
                        </li>
                      ))}
                      {w.skipped.map(({ session, reason: why }) => (
                        <li key={session.name} className="act-arch-s act-arch-s--skipped">
                          <Icon name="circle-slash" /> {displayName(session)}
                          <span className="act-arch-why">{reason(why)}</span>
                        </li>
                      ))}
                    </ul>
                  </details>
                </li>
              ))}
            </ul>
          </>
        )}
        <p className="act-arch-keep">{tr("active.arch_keep")}</p>
        {busy && (
          <div className="act-arch-progress" role="status">
            <Icon name="loading" spin /> {tr("active.arch_progress", { done: progress.done, total: progress.total })}
          </div>
        )}
        {phase === "done" && (
          <div className="act-arch-result" role="status">
            <strong>{tr("active.arch_result", { archived: outcome.archived, skipped: outcome.skipped, failed: outcome.failed })}</strong>
            {problems.length > 0 && (
              <ul>
                {problems.map((r) => (
                  <li key={r.name} className={r.outcome === "failed" ? "act-arch-s act-arch-s--failed" : "act-arch-s act-arch-s--skipped"}>
                    {nameOf(r.name)}
                    <span className="act-arch-why">{r.outcome === "failed" && r.reason && r.reason !== "no_answer" ? r.reason : reason(r.reason)}</span>
                  </li>
                ))}
              </ul>
            )}
          </div>
        )}
      </div>
      <footer className="ui-modal-foot">
        <Button variant="ghost" onClick={close} disabled={busy}>
          {phase === "done" ? tr("ui.close") : tr("ui.cancel")}
        </Button>
        <Button variant="primary" icon="archive" onClick={() => void run()} disabled={busy || names.length === 0}>
          {tCount("active.arch_do", names.length)}
        </Button>
      </footer>
    </Modal>
  );
}
