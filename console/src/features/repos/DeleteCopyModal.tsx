// DeleteCopyModal — "delete this working copy", and everything the rail shows below it.
//
// It replaced a plain confirm + a second "force?" confirm, for a reason the Cleanup modal
// does not cover: the thing people actually leave behind is a FINISHED SPAWN — a parent
// worktree with three or four children under it, each with a stopped session, all merged.
// Clearing that was archive + delete per copy, by hand, in the right order. A general
// survey of the whole workspace is the wrong shape for it (and goes unused); this is the
// same list the user is already looking at, on the row they already right-clicked.
//
// Two rules the layout exists to serve:
//   - Ticking a row IS the confirmation. Only rows that lose nothing are ticked for you;
//     a row with uncommitted or unmerged work starts empty, and ticking it is the same
//     deliberate act the old second dialog asked for.
//   - A blocked row is not a scarier review row. A lock or a live session is refused by
//     the Agent whatever flags we send, so those rows cannot be ticked at all and say why.
import { useEffect, useId, useMemo, useRef, useState, useSyncExternalStore } from "react";
import type { CSSProperties } from "react";
import { Modal } from "../../ui/Modal.tsx";
import { Button } from "../../ui/Button.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { StateIcon } from "../../ui/WorkSpinner.tsx";
import { raw, errText } from "../../core/api/client.ts";
import { getFoldScopeRev, subscribeFoldScope } from "../../lib/foldStore.ts";
import { useT } from "../../lib/i18n/index.ts";
import type { MsgKey } from "../../lib/i18n/index.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { useReposStore, type Repo } from "./store.ts";
import { useRepoJobsStore } from "./jobs.ts";
import { useFilesStore } from "../files/store.ts";
import type { RepoTreeNode } from "../../lib/project.ts";
import type { Session } from "../../types/session.ts";
import { stateClass, displayName, stateInfo } from "../../lib/sessionview.ts";
import { kindIcon } from "../../lib/sessionkind.ts";
import {
  planTree,
  defaultSelection,
  deleteOrder,
  deleteWaves,
  heldByDependents,
  holdLevels,
  runPool,
  DELETE_CONCURRENCY,
  baseBlockedByWorktrees,
  effectiveGrade,
  sessionsToStop,
  stopUnblocks,
  stoppableSessions,
  summarize,
  type CopyPlan,
  type DeleteSession,
} from "./deleteTree.ts";

const enc = encodeURIComponent;
const EMPTY_SET: ReadonlySet<string> = new Set();

/** Check against the latest inventory without changing the rows the user confirmed. */
function copyIsCurrent(repo: Repo, { checkBranch = false, allowMissing = false } = {}): boolean {
  const { loaded, repos } = useReposStore.getState();
  const current = repos.find((r) => r.name === repo.name);
  if (!current) return allowMissing || (!loaded && !repo.workingCopyId);
  // Both paths come from the repo inventory, whose paths are joined from the repos root and entry name.
  return !!current.worktree === !!repo.worktree &&
    (!repo.workingCopyId || current.workingCopyId === repo.workingCopyId) &&
    (!repo.createdAt || current.createdAt === repo.createdAt) &&
    (!checkBranch || (current.path === repo.path && current.branch === repo.branch && current.parent === repo.parent));
}

/** How long the session list of one copy is waited for before the dialog goes on without it. */
const LIST_TIMEOUT_MS = 15_000;

/** The sessions the Agent says deleting each copy settles or is refused for, by copy name. A copy
 *  is left out when the answer is not a list (an Agent without the route, or a failed read): its row
 *  then shows the rail's own match, and the DELETE still refuses a session that match missed. */
async function listDeleteSessions(names: string[], abandoned: () => boolean): Promise<Map<string, DeleteSession[]>> {
  const out = new Map<string, DeleteSession[]>();
  await runPool(names, DELETE_CONCURRENCY, async (name) => {
    // A closed dialog asks no further: the requests left would go out under whatever tenant is
    // active by then.
    if (abandoned()) return;
    // Every failure leaves the copy out: a throw here would leave the dialog listing forever.
    try {
      const res = await raw(`api/repos/${enc(name)}/delete-sessions`, { method: "GET", signal: AbortSignal.timeout(LIST_TIMEOUT_MS) });
      const j = res.ok ? await res.json() : null;
      if (Array.isArray(j?.sessions)) out.set(name, j.sessions as DeleteSession[]);
    } catch {
      /* the rail's match stands in */
    }
  });
  return out;
}

/** Sessions named under a row before the rest collapse into "+N". A spawned copy has one or
 *  two; a long list would push the grades — the dialog's actual argument — off screen. */
const SESSIONS_SHOWN = 3;

/** Grade → badge label. A lookup rather than a composed key, so tsc still checks all three. */
const GRADE_LABEL = {
  safe: "rp.del.grade_safe",
  review: "rp.del.grade_review",
  blocked: "rp.del.grade_blocked",
} as const;

/** Per-row outcome once the run has touched it. */
interface RowResult {
  ok: boolean;
  /** Already-localized line to show under the row. */
  note: string;
}

interface DeleteCopyModalProps {
  /** The right-clicked copy and the subtree the rail nests under it. */
  node?: RepoTreeNode;
  /** The session's original checkout is uncertain. Each row needs a manual tick. */
  requireSelection?: boolean;
  /** Unrelated copies offered together (Clear finished runs): each is planned at depth 0, none is
   *  the parent of another. Takes precedence over `node`. */
  nodes?: RepoTreeNode[];
  /** Copies that must go with a copy, or it stays (heldByDependents). */
  holds?: ReadonlyMap<string, readonly string[]>;
  /** Sessions outside the copies are still being archived (Clear finished runs). The rows are
   *  shown at once but nothing can be started until it settles: its failures decide which copies
   *  may still go. */
  pending?: boolean;
  /** Copies the archive's failures took back once it settled: shown blocked, never deleted. */
  keptBack?: ReadonlySet<string>;
  /** Read right before the run starts: the copies that may not go after all (something their
   *  sessions started appeared outside them since the dialog opened), and the dependencies
   *  between copies as they are now. Those rows are skipped and say why, and a copy whose
   *  dependency is not among the rows this run deletes stays too; nothing is added to the run. */
  recheck?: () => { kept: ReadonlySet<string>; holds: ReadonlyMap<string, readonly string[]> };
  onClose: () => void;
  /** Fired only when the run cleared EVERY selected row and the dialog closes itself —
   *  that is the one moment the outcome is not readable on screen, so it is the one that
   *  needs a toast. A partial run keeps the dialog open with a note per row instead. */
  onDeleted?: (count: number) => void;
}

export function DeleteCopyModal({ node, nodes, requireSelection = false, holds, pending = false, keptBack, recheck, onClose, onDeleted }: DeleteCopyModalProps) {
  const tr = useT();
  const uid = useId();
  const closeSessionPanes = useLayoutStore((s) => s.closeSessionPanes);
  // Polls can update both the session list and the subtree props. The selected
  // folder names must keep pointing to the exact rows the user reviewed.
  const [{ build, flat, baseCopies, inventoryLoaded }] = useState(() => {
    const { sessions } = useSessionsStore.getState();
    const { repos, loaded } = useReposStore.getState();
    const roots = nodes ?? (node ? [node] : []);
    return {
      build: (listed?: ReadonlyMap<string, DeleteSession[]>) => {
        const seen = new Set<string>();
        return roots.flatMap((n) => planTree(n, sessions, 0, seen, false, listed));
      },
      flat: !!nodes && nodes.length > 1,
      baseCopies: new Map(repos.filter((r) => !r.worktree).map((r) => [r.name, r])),
      inventoryLoaded: loaded,
    };
  });
  const [scope] = useState(getFoldScopeRev);
  // null until the Agent's session lists are in: the rows then show the rail's match and nothing can
  // be started, since a session reached through a link is in neither the rows nor their grades yet.
  const [listed, setListed] = useState<Map<string, DeleteSession[]> | null>(null);
  const listing = listed === null;
  const plans = useMemo(() => build(listed ?? undefined), [build, listed]);
  const [selected, setSelected] = useState<Set<string>>(() => requireSelection ? new Set() : defaultSelection(plans));
  useEffect(() => {
    let stale = false;
    const abandoned = () => stale || getFoldScopeRev() !== scope;
    void listDeleteSessions(build().map((p) => p.repo.name), abandoned).then((lists) => {
      if (stale) return;
      setListed(lists);
      if (!requireSelection) setSelected(defaultSelection(build(lists)));
    });
    return () => {
      stale = true;
    };
  }, [build, requireSelection, scope]);
  const [withStop, setWithStop] = useState(false);
  const [withBranches, setWithBranches] = useState(false);
  const [withRemote, setWithRemote] = useState(false);
  const [busy, setBusy] = useState(false);
  const [results, setResults] = useState<Map<string, RowResult>>(new Map());
  const scopeChanged = useSyncExternalStore(subscribeFoldScope, getFoldScopeRev) !== scope;
  const active = useRef(true);
  const changedTargets = useRef(new Set<string>());
  useEffect(() => {
    active.current = true;
    const watched = requireSelection ? plans : plans.filter((p) => p.branch);
    const unsubscribe = useReposStore.subscribe((current, previous) => {
      if (current.repos === previous.repos) return;
      // A removed row is expected after DELETE succeeds. Keep any change we
      // observed while the row still existed so its disappearance cannot clear it.
      for (const p of watched) {
        if (!copyIsCurrent(p.repo, { checkBranch: true, allowMissing: true })) {
          changedTargets.current.add(p.repo.name);
        }
      }
    });
    return () => {
      unsubscribe();
      active.current = false;
    };
  }, [plans, requireSelection]);
  // A wave or an old-Agent retry can outlive the dialog. The API client routes
  // each new request with the tenant and login active when that request starts.
  const workspaceIsCurrent = () => active.current && getFoldScopeRev() === scope;

  // The base clone's block depends on what is ticked right now, so it is recomputed here
  // rather than being part of the grade.
  const rootHeld = baseBlockedByWorktrees(plans, selected, withStop);
  const noHolds = useMemo(() => new Map<string, readonly string[]>(), []);
  const deps = holds ?? noHolds;
  const held = useMemo(() => heldByDependents(plans, selected, deps, withStop), [plans, selected, deps, withStop]);
  const kept = keptBack ?? EMPTY_SET;
  const effective = useMemo(() => {
    if (!rootHeld && held.size === 0 && kept.size === 0) return selected;
    const next = new Set(selected);
    if (rootHeld) next.delete(plans[0].repo.name);
    for (const n of held) next.delete(n);
    for (const n of kept) next.delete(n);
    return next;
  }, [rootHeld, held, kept, selected, plans]);
  const sum = summarize(plans, effective, withBranches, withStop);
  // Live sessions this plan could stop, and so whether the tick is worth offering at all.
  // Counted over the whole plan rather than the selection: the tick is what MAKES those rows
  // selectable, so gating it on them already being ticked would hide it forever.
  const stoppable = useMemo(() => stoppableSessions(plans), [plans]);
  // Offered independently of the tick: the checkbox has to be visible to be ticked, and its
  // count is "how many of the selected copies have a branch that could go", not "how many
  // will go".
  const branchable = useMemo(
    () => deleteOrder(plans, effective, withStop).filter((p) => p.branch).length,
    [plans, effective, withStop],
  );
  const done = results.size > 0;

  const toggle = (name: string) =>
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(name)) next.delete(name);
      else next.add(name);
      return next;
    });

  const planIsCurrent = (p: CopyPlan) => {
    // An explicitly selected checkout was identified by its displayed branch.
    const checkBranch = requireSelection || (withBranches && !!p.branch);
    return (!checkBranch || !changedTargets.current.has(p.repo.name)) && copyIsCurrent(p.repo, { checkBranch });
  };

  /** Halts (stops, keeping the row) the given sessions, for an Agent that does not stop them
   *  itself. Returns the first failure's text, "" when all landed: a copy whose live sessions could
   *  not be stopped is not asked again, since the Agent would refuse it anyway. */
  const haltSessions = async (p: CopyPlan, list: Session[]): Promise<string> => {
    for (const s of list) {
      if (!workspaceIsCurrent() || !planIsCurrent(p)) return tr("rp.del.copy_changed");
      const res = await raw(`api/sessions/${enc(s.name)}/halt`, { method: "POST" }).catch(() => null);
      if (!res?.ok) {
        const j = await res?.json().catch(() => null);
        return j?.error ? errText(j.error) : tr("rp.del.session_failed_generic", { name: s.name });
      }
    }
    return "";
  };

  /** The copy's DELETE, naming the live sessions it is to stop (sessionsToStop). The Agent answers
   *  the refusals it can before stopping them, with them still running; it then stops them and
   *  settles them with the copy. A refusal that can only come after the stop (a worktree they
   *  dirtied, a status it cannot read, the trash entry, the removal) leaves them stopped and
   *  listed, never shelved. An Agent that does not know ?stop= answers sessions_running_delete with
   *  nothing changed (a current one answers sessions_running_unlisted for a session the list
   *  missed): the dialog then halts them itself and asks once more without the list, which settles
   *  them the same way, or, refused, leaves them stopped and listed. */
  const deleteCopy = async (p: CopyPlan): Promise<{ ok: boolean; err: string; sessErr?: string }> => {
    const send = async (stop: Session[]) => {
      if (!workspaceIsCurrent() || !planIsCurrent(p)) return null;
      const q = new URLSearchParams();
      if (p.force) q.set("force", "true");
      if (stop.length) q.set("stop", stop.map((s) => s.name).join(","));
      // What the row lists is all the delete may settle; the Agent refuses one it was not shown.
      q.set("expect", p.sessions.map((s) => s.name).join(","));
      const res = await raw(`api/repos/${enc(p.repo.name)}?${q.toString()}`, { method: "DELETE" }).catch(() => null);
      const j = res?.ok ? null : await res?.json().catch(() => null);
      return { res, j };
    };
    const stop = sessionsToStop(p, withStop);
    let result = await send(stop);
    if (result?.res?.status === 409 && stop.length > 0 && result.j?.error?.code === "sessions_running_delete") {
      const sessErr = await haltSessions(p, stop);
      if (sessErr) return { ok: false, err: "", sessErr };
      result = await send([]);
    }
    if (!result) return { ok: false, err: tr("rp.del.copy_changed") };
    const { res, j } = result;
    if (res?.ok) return { ok: true, err: "" };
    return { ok: false, err: j?.error ? refusalText(j.error) : "" };
  };

  /** errText, plus the sessions the refusal names, and what the Agent says on sessions_unobservable
   *  (the record it could not read, what tmux said): the only way to find one that stays
   *  unreadable. */
  const refusalText = (error: { code?: string; message?: string; sessions?: string[] }) => {
    const wording = errText(error);
    if (error.sessions?.length) {
      const known = [...plans.flatMap((p) => p.sessions), ...useSessionsStore.getState().sessions];
      const names = error.sessions.map((n) => {
        const s = known.find((x) => x.name === n);
        return s ? displayName(s) : n;
      });
      return tr("rp.del.refused_sessions", { wording, names: names.join(", ") });
    }
    if (error.code !== "sessions_unobservable" || !error.message) return wording;
    return tr("rp.del.unobservable_detail", { wording, detail: error.message });
  };

  /** Deletes the copy's branch from the parent clone — after the copy is gone, because the
   *  branch is checked out in it until then. Returns a note to append, "" when silent. */
  const clearBranch = async (p: CopyPlan): Promise<string> => {
    if (!workspaceIsCurrent() || !withBranches || !p.branch || !p.branchIn) return "";
    const base = baseCopies.get(p.branchIn);
    const baseChanged = base ? !copyIsCurrent(base) : inventoryLoaded || useReposStore.getState().loaded;
    if (baseChanged || changedTargets.current.has(p.repo.name) ||
      !copyIsCurrent(p.repo, { checkBranch: true, allowMissing: true })) {
      return " " + tr("rp.del.branch_failed", { branch: p.branch, err: tr("rp.del.copy_changed") });
    }
    const q = `branch=${enc(p.branch)}` + (withRemote ? "&remote=1" : "");
    const res = await raw(`api/repos/${enc(p.branchIn)}/branch?${q}`, { method: "DELETE" }).catch(() => null);
    const j = await res?.json().catch(() => null);
    if (!res?.ok) {
      return " " + tr("rp.del.branch_failed", { branch: p.branch, err: j?.error ? errText(j.error) : "" });
    }
    // The push is reported in the body, not as a status: the local delete stood, and the
    // user has to know the remote ref is still there.
    if (j?.remote === "failed") {
      return " " + tr("rp.del.remote_failed", { branch: p.branch, err: String(j.remote_error || "") });
    }
    return "";
  };

  const run = async () => {
    if (!workspaceIsCurrent()) return;
    const now = recheck?.();
    const stale = now?.kept ?? EMPTY_SET;
    // The edges the dialog opened with, plus the ones that appeared since: a copy waits for, and
    // stays without, every copy its sessions' children now sit in.
    const depsNow = new Map<string, readonly string[]>(deps);
    for (const [k, v] of now?.holds ?? []) depsNow.set(k, [...new Set([...(deps.get(k) ?? []), ...v])]);
    const all = deleteOrder(plans, effective, withStop);
    const order = all.filter((p) => !stale.has(p.repo.name));
    if (all.length === 0) return;
    setBusy(true);
    const out = new Map<string, RowResult>();
    for (const p of all) {
      if (stale.has(p.repo.name)) out.set(p.repo.name, { ok: false, note: tr("rp.del.why_outside_failed") });
    }
    let deleted = 0;
    let branchWarning = false;
    try {
      // Rows of one depth have no order between them and run through a small pool; a wave
      // starts only after the deeper one settled, and a base clone is the last wave (see
      // deleteWaves). Branch deletes all write the parent clone's refs, so they take turns.
      let branchTurn: Promise<unknown> = Promise.resolve();
      const branchInTurn = (p: CopyPlan): Promise<string> => {
        const r = branchTurn.then(() => clearBranch(p));
        branchTurn = r.catch(() => null);
        return r;
      };
      const doRow = async (p: CopyPlan) => {
        if (!workspaceIsCurrent()) return;
        // A copy waits for the ones it depends on (holdLevels runs them first); if one of them
        // did not go, deleting this one would strand the sessions left in it.
        if ((depsNow.get(p.repo.name) ?? []).some((d) => !out.get(d)?.ok)) {
          out.set(p.repo.name, { ok: false, note: tr("rp.del.why_dependents_kept") });
          return;
        }
        const del = await deleteCopy(p);
        if (!workspaceIsCurrent()) return;
        if (del.sessErr) {
          out.set(p.repo.name, { ok: false, note: tr("rp.del.kept_sessions_failed", { err: del.sessErr }) });
          return;
        }
        if (!del.ok) {
          out.set(p.repo.name, { ok: false, note: tr("rp.del.row_failed", { err: del.err }) });
          return;
        }
        // The sessions went with the copy (the Agent stopped the live ones it was asked to and
        // settled them all): their panes would otherwise stay open on a session that is gone, the
        // last one included (the pane reconcile ignores an empty list on purpose).
        for (const s of p.sessions) closeSessionPanes(s.name);
        deleted += 1;
        const branchNote = await branchInTurn(p);
        if (branchNote) branchWarning = true;
        out.set(p.repo.name, { ok: true, note: tr("rp.del.row_done") + branchNote });
      };
      for (const level of holdLevels(order, depsNow)) {
        for (const wave of deleteWaves(level)) await runPool(wave, DELETE_CONCURRENCY, doRow);
      }
    } finally {
      setBusy(false);
      if (workspaceIsCurrent()) setResults(out);
    }
    if (!workspaceIsCurrent()) return;
    if (deleted > 0) void useRepoJobsStore.getState().refresh({ afterMutation: true });
    void useReposStore.getState().refresh();
    void useSessionsStore.getState().refresh();
    useFilesStore.getState().bump();
    // Nothing left to read means nothing left to fix — close instead of making the user
    // dismiss a list of ticks.
    if (deleted === all.length && !branchWarning) {
      onDeleted?.(deleted);
      onClose();
    }
  };

  const gradeOf = (p: CopyPlan) =>
    (p.repo.name === plans[0].repo.name && rootHeld) || held.has(p.repo.name) || kept.has(p.repo.name) ? "blocked" : effectiveGrade(p, withStop);
  const whyOf = (p: CopyPlan): { key: MsgKey | ""; count: number } => {
    if (p.repo.name === plans[0].repo.name && rootHeld) return { key: "rp.del.why_base_has_wt", count: 0 };
    if (kept.has(p.repo.name)) return { key: "rp.del.why_outside_failed", count: 0 };
    if (held.has(p.repo.name)) return { key: "rp.del.why_dependents_kept", count: 0 };
    // With the tick on, a row that was blocked by its sessions says what will happen to them
    // instead — unless it also takes work with it, which outranks the sessions as the thing
    // the user has to weigh (the stop is already counted in the footer either way).
    if (withStop && p.aliveOnlyBlock) {
      return p.stoppedWhyKey
        ? { key: p.stoppedWhyKey, count: p.stoppedWhyCount }
        : { key: "rp.del.why_alive_stop", count: p.alive.length };
    }
    return { key: p.whyKey, count: p.whyCount };
  };

  return (
    <Modal title={tr("rp.delete_workcopy_title")} onClose={onClose} lockClose={busy} className="wcdel-modal">
      <div className="ui-modal-body">
        <p className="wcdel-intro">
          {flat
            ? tr("rp.del.intro_flat", { count: plans.length })
            : plans.length > 1
            ? tr("rp.del.intro_tree", { name: plans[0].repo.name, count: plans.length - 1 })
            : tr("rp.delete_workcopy_body", { name: plans[0].repo.name })}
        </p>

        {requireSelection && <p className="wcdel-why">{tr("rp.del.select_current_checkout")}</p>}
        {listing && <p className="wcdel-why" role="status">{tr("rp.del.listing")}</p>}
        {pending && <p className="wcdel-why" role="status">{tr("rp.del.pending_outside")}</p>}
        {scopeChanged && <p className="wcdel-why" role="status">{tr("rp.del.workspace_changed")}</p>}

        <ul className="wcdel-list">
          {plans.map((p, i) => {
            const whyId = `${uid}-why-${i}`;
            const grade = gradeOf(p);
            const why = whyOf(p);
            // Nothing is ticked anyway under requireSelection, so there is nothing to explain.
            const filterNote = p.unmatched && !requireSelection;
            const filterId = `${uid}-filter-${i}`;
            const describedBy = [why.key && whyId, filterNote && filterId].filter(Boolean).join(" ");
            const res = results.get(p.repo.name);
            const alive = p.sessions.filter((s) => s.alive).length;
            return (
              <li
                key={p.repo.name}
                className={"wcdel-row wcdel-" + grade}
                style={{ "--wcdel-depth": Math.min(p.depth, 3) } as CSSProperties}
              >
                <label className="wcdel-head">
                  <input
                    type="checkbox"
                    checked={grade !== "blocked" && selected.has(p.repo.name)}
                    disabled={busy || done || listing || grade === "blocked"}
                    aria-describedby={!res && describedBy ? describedBy : undefined}
                    onChange={() => toggle(p.repo.name)}
                  />
                  <span className="wcdel-name">{p.repo.name}</span>
                  {p.detached && <span className="wcdel-branch" title={tr("rp.lineage_detached_hint")}>{tr("rp.lineage_detached")}</span>}
                  {(p.repo.branch || requireSelection) && <span className="wcdel-branch">{p.repo.branch || tr("rwt.detached_head")}</span>}
                  <span className="wcdel-sess">
                    {p.sessions.length === 0
                      ? tr("rp.del.no_sessions")
                      : alive > 0
                        ? tr("rp.del.sessions_n_alive", { count: p.sessions.length, alive })
                        : tr("rp.del.sessions_n", { count: p.sessions.length })}
                  </span>
                  <span className={"wcdel-grade wcdel-grade-" + grade}>{tr(GRADE_LABEL[grade])}</span>
                </label>
                {/* Folder and branch slugs are random, so the sessions' names are the only
                    thing on the row that says what the copy was FOR. Live ones carry their
                    state, since they are what the "stop them first" tick would cut. */}
                {p.sessions.length > 0 && (
                  <ul className="wcdel-sessions">
                    {p.sessions.slice(0, SESSIONS_SHOWN).map((s) => {
                      const st = s.alive ? stateInfo(s) : null;
                      return (
                        <li key={s.name} className="wcdel-session" title={s.name}>
                          <Icon name={kindIcon(s.kind)} className="wcdel-session-kind" />
                          <span className="wcdel-session-name">{displayName(s)}</span>
                          {st && (
                            <span className={stateClass("session-state", st.cls)} title={st.text}>
                              <StateIcon state={st} seed={s.name} /> {st.short ?? st.text}
                            </span>
                          )}
                        </li>
                      );
                    })}
                    {p.sessions.length > SESSIONS_SHOWN && (
                      <li className="wcdel-session-more">
                        {tr("rp.del.sessions_more", { count: p.sessions.length - SESSIONS_SHOWN })}
                      </li>
                    )}
                  </ul>
                )}
                {why.key && !res && <p id={whyId} className="wcdel-why" role="status">{tr(why.key, { count: why.count })}</p>}
                {filterNote && !res && <p id={filterId} className="wcdel-why">{tr("rp.del.why_filter")}</p>}
                {res && (
                  <p className={"wcdel-result" + (res.ok ? "" : " is-failed")}>
                    <Icon name={res.ok ? "check" : "error"} />
                    {res.note}
                  </p>
                )}
              </li>
            );
          })}
        </ul>

        {/* The dead end this dialog used to have: a copy whose session is still running is
            refused by the Agent, and the only way out was to leave, stop the sessions by hand
            and come back. Ticking this makes those rows actionable — each copy's DELETE is asked
            to stop them, which it does only once nothing else refuses it. The rows it frees
            and nothing else takes with it are ticked along with it; anything that would still
            lose work stays for the user to tick, as it does without the option. Offered for
            those rows too: a worktree still being worked on is usually one of them. */}
        {stoppable > 0 && (
          <label className="wcdel-opt">
            <input
              type="checkbox"
              checked={withStop}
              disabled={busy || done || listing}
              onChange={(e) => {
                setWithStop(e.target.checked);
                if (e.target.checked && !requireSelection)
                  setSelected((prev) => new Set([...prev, ...stopUnblocks(plans).map((p) => p.repo.name)]));
              }}
            />
            <span>{tr("rp.del.stop_alive", { count: stoppable })}</span>
            <span className="wcdel-opt-hint is-warn">{tr("rp.del.stop_alive_hint")}</span>
          </label>
        )}
        {branchable > 0 && (
          <label className="wcdel-opt">
            <input
              type="checkbox"
              checked={withBranches}
              disabled={busy || done || listing}
              onChange={(e) => {
                setWithBranches(e.target.checked);
                // Turning the branches off has to take the remote with it — otherwise the
                // ticked-but-inert remote box reads as a promise nothing keeps.
                if (!e.target.checked) setWithRemote(false);
              }}
            />
            <span>{tr("rp.del.branches", { count: branchable })}</span>
            <span className="wcdel-opt-hint">{tr("rp.del.branches_hint")}</span>
          </label>
        )}
        {withBranches && (
          <label className="wcdel-opt wcdel-opt-sub">
            <input
              type="checkbox"
              checked={withRemote}
              disabled={busy || done}
              onChange={(e) => setWithRemote(e.target.checked)}
            />
            <span>{tr("rp.del.remote")}</span>
            <span className="wcdel-opt-hint is-warn">{tr("rp.del.remote_hint")}</span>
          </label>
        )}
      </div>

      <footer className="ui-modal-foot wcdel-foot">
        <span className="wcdel-summary">
          {tr("rp.del.summary", { copies: sum.copies, archive: sum.archive })}
          {sum.forget > 0 && tr("rp.del.summary_forget", { count: sum.forget })}
          {sum.branches > 0 && tr("rp.del.summary_branches", { count: sum.branches })}
          {/* Last, and worded as a subset: those sessions are counted in the archive / discard
              clauses above too — stopping is how they get there, not a fourth group. */}
          {sum.stop > 0 && tr("rp.del.summary_stop", { count: sum.stop })}
          {sum.force > 0 && <span className="wcdel-warn">{tr("rp.del.force_warn", { count: sum.force })}</span>}
        </span>
        <span className="wcdel-foot-actions">
          <Button variant="ghost" onClick={onClose} disabled={busy}>
            {done ? tr("rp.del.close") : tr("common.cancel")}
          </Button>
          {!done && (
            <Button
              variant="danger"
              onClick={() => void run()}
              disabled={busy || pending || listing || scopeChanged || sum.copies === 0}
              data-autofocus
            >
              {tr("rp.del.run", { count: sum.copies })}
            </Button>
          )}
        </span>
      </footer>
    </Modal>
  );
}
