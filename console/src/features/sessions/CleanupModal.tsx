// CleanupModal — the on-demand tidy-up panel (docs/log/32). Two tabs:
//   Candidates — the /sessions/cleanup survey, laid out as the two stages of the
//     after-work tidy-up: ① stopped sessions (agent → archive, shell/ssm → delete),
//     ② worktrees and merged branches. Each stage has a one-shot bulk button next to
//     the fine-grained checkboxes, so the everyday "clear everything" is two clicks.
//     ARCHIVED sessions are NOT listed here — they are the shelf, managed (browsed,
//     restored, reclaimed) in ArchivedModal; a pointer row links there instead. The
//     survey still reports them (the assistant/operator has no shelf UI), we filter.
//     Rows are nested repo → working copy (cleanupGroups.ts) so a dozen worktrees of one
//     repo read as one repo, and each group shows what goes away together.
//     Below the two stages, unnumbered (③ is the shelf's final reclaim): the cache left
//     behind by sessions that are gone for good, one sized row per cache — the only delete
//     here with no trash behind it, so it says so.
//     Last, also unnumbered: build output (node_modules, target, ...) inside dormant
//     worktrees, surveyed on demand and dropped one working copy at a time after a dry run
//     (WorktreeOutputSection). Never part of the checkboxes or the one-shots above.
//   Trash — the gz safety net that delete_session/delete_branch write before removing
//     anything: restore (undo) or purge (reclaim for good).
import { watchWorktreePointers } from "../repos/worktreePointers.ts";
import { useRepoJobsStore } from "../repos/jobs.ts";
import { useEffect, useMemo, useState } from "react";
import { Modal } from "../../ui/Modal.tsx";
import { Button, IconButton } from "../../ui/Button.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { api, errText, rawJSON, raw } from "../../core/api/client.ts";
import { t, tMaybe, useT } from "../../lib/i18n/index.ts";
import { getFoldScopeRev } from "../../lib/foldStore.ts";
import { fmtDateTime, DATETIME_FULL } from "../../lib/intl.ts";
import { humanSize } from "../../lib/filemeta.ts";
import { cleanupReasonParts } from "./cleanupReason.ts";
import { safetyBadgeClass, groupCandidates, rowLabel, type CleanupCandidate, type CleanupRepoGroup } from "./cleanupGroups.ts";
import { useSessionUI } from "./ui.ts";
import { RecreateWorktreeModal } from "./RecreateWorktreeModal.tsx";
import { WorktreeOutputSection } from "./WorktreeOutputSection.tsx";
import type { Session } from "../../types/session.ts";

/** Refusals of a deleted worktree's restore that a new branch name gets past — the recreate
 *  dialog can ask for one, the trash cannot. */
const NEEDS_RECREATE_DIALOG = new Set(["recreate_needs_new_branch", "branch_in_use"]);

interface CleanupArchive {
  id: string;
  at?: string;
  reason?: string;
  sessions?: { name: string; display?: string }[];
  branches?: { repo: string; name: string }[];
  /** A deleted worktree's tombstone (reason "delete_worktree"). */
  worktree?: { name: string; path: string; branch?: string; snapshot?: string };
  /** A deleted space (reason "delete_space"); its folder waits in the trash. */
  space?: { folder: string; name?: string; path: string; shelved?: string[] };
  /** Size of the archive's tarball and, for a deleted space, of its folder (what purging it reclaims). */
  bytes?: number;
  /** The walk of the folder ran out of budget: `bytes` is a lower bound. */
  bytesPartial?: boolean;
}

/** "Delete permanently: older ones" in the trash tab (ADR 0101 decision 6). A person presses it —
 *  nothing in the trash expires on its own (ADR 0097) — so a fixed window is enough; the point is
 *  not to pick hundreds of rows one by one. */
const PURGE_OLDER_DAYS = 30;

interface CleanupModalProps {
  onClose?: () => void;
  onChanged?: () => void;
}

// A stable key for a candidate row (id alone can repeat across types, e.g. a repo id
// carrying several branch candidates).
const rowKey = (c: CleanupCandidate) => `${c.type}:${c.id}:${c.branch || ""}`;

// Archived sessions belong to the shelf (ArchivedModal), not the cleanup survey — one
// object, one venue. An Agent older than the reason keys sends prose only; for those,
// session+delete_session can only mean "archived" (ephemeral grading shipped together
// with the keys), so the fallback stays correct across version skew.
const isShelfRow = (c: CleanupCandidate) =>
  c.type === "session" &&
  (c.reason_key === "clean.reason.archived" || (!c.reason_key && c.action === "delete_session"));

// The endpoint call that performs a candidate's action. Returns the raw Response so the
// caller can count ok/failed. delete_worktree/delete_session never pass force/aggressive
// flags — the Agent keeps its dirty/ahead/live guards.
function runAction(c: CleanupCandidate): Promise<Response> {
  const enc = encodeURIComponent;
  switch (c.action) {
    case "archive_session":
      return raw(`api/sessions/${enc(c.id)}/archive`, { method: "POST" });
    case "delete_session":
      return raw(`api/sessions/${enc(c.id)}?reclaim=1`, { method: "DELETE" });
    case "delete_worktree":
      // The Agent shelves the stopped AI sessions in it and trashes its shell / ssm itself
      // (ADR 0101 decision 4). prune_sessions=1 would make an Agent older than that FORGET them.
      return raw(`api/repos/${enc(c.id)}`, { method: "DELETE" });
    case "delete_branch":
      return raw(`api/repos/${enc(c.id)}/branch?branch=${enc(c.branch || "")}`, { method: "DELETE" });
    case "delete_cache":
      return raw(`api/cleanup/cache/${enc(c.id)}`, { method: "DELETE" });
    default:
      return Promise.resolve(new Response(null, { status: 400 }));
  }
}

// The display name of a cache row's id ("pasted", "codex-view-image"). An id this Console
// does not know (an Agent newer than it) shows as itself.
export const cacheLabel = (id: string) => tMaybe("clean.cache_feature_" + id.replace(/-/g, "_")) ?? id;

export function CleanupModal({ onClose, onChanged }: CleanupModalProps) {
  const [tab, setTab] = useState<"candidates" | "archives">("candidates");
  const [items, setItems] = useState<CleanupCandidate[] | null>(null);
  const [archives, setArchives] = useState<CleanupArchive[] | null>(null);
  const [checked, setChecked] = useState<Set<string>>(new Set());
  // Collapsed tree nodes, keyed "repo:<name>" / "copy:<folder>". Default is expanded:
  // the survey is a to-do list, and a collapsed-by-default one hides the work.
  const [collapsed, setCollapsed] = useState<Set<string>>(new Set());
  const [busy, setBusy] = useState(false);
  // A deleted worktree whose restore needs a new branch name, open in the recreate dialog.
  const [recreate, setRecreate] = useState<{ dir: string; sessions: Session[] } | null>(null);
  const askConfirm = useConfirm();
  const toast = useToast();
  const tr = useT();

  const loadCandidates = () =>
    api("api/sessions/cleanup")
      .then((d) => setItems(Array.isArray(d.candidates) ? d.candidates : []))
      .catch(() => setItems([]));
  const loadArchives = () =>
    api("api/cleanup/archives")
      .then((d) => setArchives(Array.isArray(d.archives) ? d.archives : []))
      .catch(() => setArchives([]));

  useEffect(() => {
    void loadCandidates();
    void loadArchives();
  }, []);

  // The shelf rows are counted for the pointer, everything else is the two stages.
  const visible = useMemo(() => (items || []).filter((c) => !isShelfRow(c)), [items]);
  const shelfCount = (items?.length ?? 0) - visible.length;
  const stage1 = useMemo(() => visible.filter((c) => c.type === "session"), [visible]);
  const stage2 = useMemo(() => visible.filter((c) => c.type !== "session" && c.type !== "cache"), [visible]);
  const cacheRows = useMemo(() => visible.filter((c) => c.type === "cache"), [visible]);
  const actionable = useMemo(
    () => visible.filter((c) => c.action && c.safety !== "keep"),
    [visible],
  );
  // repo → working copy → rows. `keep` rows live in their group too: a group is "what
  // this working copy holds", and a live/dirty copy is exactly what the user needs to
  // see to understand why it is not going anywhere.
  const repos1 = useMemo(() => groupCandidates(stage1), [stage1]);
  const repos2 = useMemo(() => groupCandidates(stage2), [stage2]);

  const toggle = (key: string) =>
    setChecked((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  const selectAllSafe = () =>
    setChecked(new Set(actionable.filter((c) => c.safety === "safe").map(rowKey)));
  const clearSelection = () => setChecked(new Set());

  const toggleNode = (key: string) =>
    setCollapsed((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  // Collapse-all folds the repo level only — reopening one repo then shows its working
  // copies rather than a second layer of closed nodes. Node keys carry the stage prefix
  // so the same repo appearing in both stages folds independently.
  const repoNodes = useMemo(
    () => [
      ...repos1.map((r) => "1|repo:" + r.repo),
      ...repos2.map((r) => "2|repo:" + r.repo),
    ],
    [repos1, repos2],
  );
  const allCollapsed = repoNodes.length > 0 && repoNodes.every((k) => collapsed.has(k));
  const toggleAll = () => setCollapsed(allCollapsed ? new Set() : new Set(repoNodes));

  // The shared executor behind "run selection" and the per-stage one-shot buttons.
  const runTargets = async (
    targets: CleanupCandidate[],
    confirm: { title: string; body: string; confirmLabel: string },
  ) => {
    if (targets.length === 0) return;
    const scope = getFoldScopeRev();
    const ok = await askConfirm({ ...confirm, danger: true });
    if (!ok) return;
    setBusy(true);
    let done = 0;
    let failed = 0;
    let worktreeDeleted = false;
    try {
      // Sequential: cleanup mutates the workspace Agent; no gain from bursting.
      for (const c of targets) {
        try {
          const res = await runAction(c);
          // A cache delete answers 200 even when it could take nothing (stalled / stuck) or
          // some folders would not go (failed). An unreadable answer throws into failed too.
          const cache = res.ok && c.action === "delete_cache" ? await res.json() : null;
          if (res.ok && !(cache?.stalled || cache?.stuck || cache?.failed)) {
            done += 1;
            worktreeDeleted ||= c.action === "delete_worktree";
          } else failed += 1;
        } catch {
          failed += 1;
        }
      }
    } finally {
      setBusy(false);
    }
    if (worktreeDeleted && getFoldScopeRev() === scope) {
      void useRepoJobsStore.getState().refresh({ afterMutation: true });
    }
    // toast() defaults to an error. persist keeps the destructive result in the notification center.
    toast(
      failed ? t("clean.run_done", { done, failed }) : t("clean.run_done_ok", { done }),
      failed ? { kind: "error" } : { kind: "success", persist: true },
    );
    clearSelection();
    await loadCandidates();
    await loadArchives();
    onChanged?.();
  };

  const runSelected = () => {
    const targets = actionable.filter((c) => checked.has(rowKey(c)));
    // The general body promises a trash; a cache delete has none, so a selection that
    // includes one says that too.
    const body = targets.some((c) => c.action === "delete_cache")
      ? tr("clean.confirm_body") + " " + tr("clean.confirm_body_cache")
      : tr("clean.confirm_body");
    return runTargets(targets, {
      title: tr("clean.confirm_title", { count: targets.length }),
      body,
      confirmLabel: tr("clean.confirm_do", { count: targets.length }),
    });
  };

  // Stage ① one-shot — replaces the old tree-header clear-all button: archive every
  // stopped agent session, delete stopped shell/ssm. Review rows included: archive is
  // reversible, and the survey grades every plain stopped session review.
  const stage1Targets = useMemo(
    () => stage1.filter((c) => c.action && c.safety !== "keep"),
    [stage1],
  );
  const runStage1 = () => {
    const archN = stage1Targets.filter((c) => c.action === "archive_session").length;
    const delN = stage1Targets.filter((c) => c.action === "delete_session").length;
    const parts = [];
    if (archN) parts.push(t("sess.cleanup_archive_n", { count: archN }));
    if (delN) parts.push(t("sess.cleanup_delete_n", { count: delN }));
    return runTargets(stage1Targets, {
      title: tr("clean.stage1_confirm_title"),
      body: tr("clean.stage1_confirm_body", { parts: parts.join(tr("common.list_sep")) }),
      confirmLabel: tr("clean.confirm_do", { count: stage1Targets.length }),
    });
  };

  // Stage ② one-shot takes SAFE rows only (merged+clean worktrees, merged branches) —
  // review rows (unmerged commits) stay a deliberate checkbox choice.
  const stage2Safe = useMemo(
    () => stage2.filter((c) => c.action && c.safety === "safe"),
    [stage2],
  );
  const runStage2 = () =>
    runTargets(stage2Safe, {
      title: tr("clean.stage2_confirm_title"),
      body: tr("clean.stage2_confirm_body", { count: stage2Safe.length }),
      confirmLabel: tr("clean.confirm_do", { count: stage2Safe.length }),
    });

  // Cache one-shot: every cache row that has an action (a scan the Agent could not trust
  // comes as keep, with none).
  const cacheTargets = useMemo(() => cacheRows.filter((c) => c.action && c.safety !== "keep"), [cacheRows]);
  const cacheBytes = cacheTargets.reduce((n, c) => n + (c.bytes || 0), 0);
  const runCache = () =>
    runTargets(cacheTargets, {
      title: tr("clean.cache_stage_confirm_title"),
      body: tr("clean.cache_stage_confirm_body", { size: humanSize(cacheBytes) }),
      confirmLabel: tr("clean.confirm_do", { count: cacheTargets.length }),
    });

  const restore = async (id: string) => {
    setBusy(true);
    try {
      const announcePointers = watchWorktreePointers();
      const res = await rawJSON(`api/cleanup/archives/${encodeURIComponent(id)}/restore`, "POST");
      const body = await res.json().catch(() => null);
      const code: string | undefined = res.ok ? undefined : body?.error?.code;
      // A 200 can still leave branches out: the commit was collected, or the repository is gone.
      const missed: { repo: string; name: string }[] = (res.ok && body?.restored?.branchesFailed) || [];
      const wt = archives?.find((a) => a.id === id)?.worktree;
      // Also after a refusal: a restore that stopped part way can have made the worktree.
      if (wt?.path) void announcePointers(wt.path.split("/").pop() || "");
      if (code && wt?.path && NEEDS_RECREATE_DIALOG.has(code)) {
        // The archive's own heading may not exist for this folder (no AI session was shelved),
        // so the way through is opened from here, with whatever of it is still on the shelf.
        const shelf = await api("api/sessions/archived").catch(() => null);
        // At or under the folder, as the delete shelved them (subfolder launches included).
        const sessions = ((shelf?.sessions || []) as Session[]).filter(
          (s) => s.dir === wt.path || !!s.dir?.startsWith(wt.path + "/"),
        );
        toast(errText({ code, message: t("clean.restore_failed") }));
        setRecreate({ dir: wt.path, sessions });
        return;
      }
      // restore_incomplete = it stopped part way: nothing was undone, and restoring again
      // finishes it. Any other code is a deleted worktree that cannot come back as it was.
      // An unreadable 200 may have carried missed branches, so it is not reported as a success.
      const warning = missed.length
        ? t("clean.restore_branches_missed", { branches: missed.map((b) => `${b.repo}: ${b.name}`).join(", ") })
        : res.ok && !body
          ? t("clean.restore_unconfirmed")
          : "";
      if (warning) {
        toast(warning, { kind: "warn", duration: 8000, persist: true });
      } else {
        toast(
          res.ok
            ? t("clean.restored")
            : code && code !== "restore_incomplete"
              ? errText({ code, message: t("clean.restore_failed") })
              : res.status === 409
                ? t("clean.restore_incomplete")
                : t("clean.restore_failed"),
          res.ok ? { kind: "success" } : { kind: "error" },
        );
      }
      await loadArchives();
      await loadCandidates();
      onChanged?.();
    } finally {
      setBusy(false);
    }
  };

  const purge = async (id: string) => {
    const ok = await askConfirm({
      title: tr("clean.purge_title"),
      body: archives?.find((a) => a.id === id)?.space ? tr("clean.purge_space_body") : tr("clean.purge_body"),
      confirmLabel: tr("clean.purge_do"),
      danger: true,
    });
    if (!ok) return;
    setBusy(true);
    try {
      const res = await raw(`api/cleanup/archives/${encodeURIComponent(id)}`, { method: "DELETE" }).catch(() => null);
      if (!res || !res.ok) {
        const code = res?.status === 409 ? (await res.json().catch(() => null))?.error?.code : undefined;
        toast(
          code === "delete_in_progress"
            ? errText({ code, message: t("clean.purge_failed") })
            : res?.status === 409
              ? t("clean.purge_restore_incomplete")
              : t("clean.purge_failed"),
          { kind: "error" },
        );
      }
      await loadArchives();
    } finally {
      setBusy(false);
    }
  };

  // Archives past the window, by their write time (at is the Agent's RFC3339). One without a
  // parseable at is left out: the Agent would not purge it either.
  const oldArchives = useMemo(() => {
    if (!archives) return [];
    const cutoff = Date.now() - PURGE_OLDER_DAYS * 24 * 60 * 60 * 1000;
    return archives.filter((a) => {
      const at = a.at ? Date.parse(a.at) : NaN;
      return Number.isFinite(at) && at < cutoff;
    });
  }, [archives]);
  const oldBytes = oldArchives.reduce((n, a) => n + (a.bytes || 0), 0);

  const purgeOld = async () => {
    const ok = await askConfirm({
      title: tr("clean.purge_old_title", { days: PURGE_OLDER_DAYS }),
      // Always said: the list this was drawn from can be older than the Agent's cut-off, and a
      // deleted space's folder goes with its entry, as the single purge says.
      body: tr("clean.purge_old_body", { count: oldArchives.length, size: humanSize(oldBytes) }) + " " + tr("clean.purge_old_space"),
      confirmLabel: tr("clean.purge_do"),
      danger: true,
    });
    if (!ok) return;
    setBusy(true);
    try {
      const res = await raw(`api/cleanup/archives?older_than_days=${PURGE_OLDER_DAYS}`, { method: "DELETE" }).catch(
        () => null,
      );
      const j = res?.ok ? await res.json().catch(() => null) : null;
      if (!j) {
        toast(t("clean.purge_failed"));
      } else {
        // kept = archives a restore left half done: the Agent keeps them, as the single purge does.
        toast(
          j.kept
            ? t("clean.purge_old_done_kept", { count: j.purged ?? 0, kept: j.kept })
            : t("clean.purge_old_done", { count: j.purged ?? 0, size: humanSize(j.bytes ?? 0) }),
          { kind: j.kept ? "warn" : "success", persist: true },
        );
      }
      await loadArchives();
      onChanged?.();
    } finally {
      setBusy(false);
    }
  };

  const selectedCount = useMemo(
    () => actionable.filter((c) => checked.has(rowKey(c))).length,
    [actionable, checked],
  );

  // Stage ③ lives on the shelf: swap this modal for the archive browser.
  const openArchived = useSessionUI((s) => s.openArchived);
  const openShelf = () => {
    onClose?.();
    openArchived();
  };

  // One row of the flat cache list: the same columns as a tree row, with the size where a
  // tree row names its target.
  const renderCacheRow = (c: CleanupCandidate) => {
    const key = rowKey(c);
    const selectable = !!c.action && c.safety !== "keep";
    const reason = cleanupReasonParts(c);
    return (
      <li key={key} className={"clean-row" + (selectable ? "" : " is-keep")}>
        {selectable ? (
          <label className="clean-check">
            <input type="checkbox" checked={checked.has(key)} disabled={busy} onChange={() => toggle(key)} />
          </label>
        ) : (
          <span className="clean-check" aria-hidden="true" />
        )}
        <span className={safetyBadgeClass(c.safety)}>{tMaybe("clean.safety_" + c.safety) ?? c.safety}</span>
        <span className="clean-type clean-type-cache">{tr("clean.type_cache")}</span>
        <span className="clean-target" title={c.id}>
          {cacheLabel(c.id)}
          {/* The partial mark stands on its own: a keep row (nothing it could clear) is
              exactly where "there is more it did not reach" must still be visible. */}
          {(c.bytes != null && c.dirs != null) || c.truncated || c.stuck ? (
            <span className="clean-size">
              {c.bytes != null && c.dirs != null ? tr("clean.cache_size", { dirs: c.dirs, size: humanSize(c.bytes) }) : ""}
              {c.truncated || c.stuck ? tr("clean.cache_partial") : ""}
            </span>
          ) : null}
        </span>
        <span className="clean-act">{c.action ? (tMaybe("clean.action_" + c.action) ?? c.action) : ""}</span>
        <span className="clean-reason">
          {reason.badge && <span className="ui-badge clean-reason-badge">{reason.badge}</span>}
          {reason.text && <span className="clean-reason-text">{reason.text}</span>}
        </span>
      </li>
    );
  };

  // One stage's repo → working copy → rows tree. `prefix` namespaces the collapse
  // keys so the same repo folds independently per stage.
  const renderTree = (repos: CleanupRepoGroup[], prefix: string) => (
    <ul className="clean-list">
      {repos.map((r) => {
        const repoNode = prefix + "repo:" + r.repo;
        const repoOpen = !collapsed.has(repoNode);
        return (
          <li key={repoNode} className="clean-repo">
            <button type="button" className="sess-group-btn" onClick={() => toggleNode(repoNode)}>
              <Icon name={repoOpen ? "chevron-down" : "chevron-right"} />
              <Icon name="folder" />
              <span className="sess-group-name">
                <span className="sess-group-branch">{r.repo || tr("clean.group_other")}</span>
              </span>
              {r.safeCount > 0 && (
                <span className="clean-group-safe">{tr("clean.group_safe_n", { count: r.safeCount })}</span>
              )}
              <span className="sess-group-count">{r.count}</span>
            </button>
            {repoOpen && (
              <ul className="clean-copies">
                {r.copies.map((g) => {
                  const copyNode = prefix + "copy:" + g.key;
                  const copyOpen = !collapsed.has(copyNode);
                  // A repo whose only working copy is the clone itself needs no
                  // second heading — it would just repeat the repo name. Rows
                  // with no known working copy (orphan panes) have none either.
                  const headed = g.key !== "" && (r.copies.length > 1 || g.isWorktree);
                  return (
                    <li key={copyNode} className="clean-copy">
                      {headed && (
                        <button
                          type="button"
                          className="sess-group-btn clean-copy-btn"
                          title={g.rows.find((c) => c.path)?.path || g.key}
                          onClick={() => toggleNode(copyNode)}
                        >
                          <Icon name={copyOpen ? "chevron-down" : "chevron-right"} />
                          <span className="sess-group-name">
                            <span className="clean-copy-seg">{g.isWorktree ? g.suffix : g.key}</span>
                            {g.isWorktree ? (
                              g.branch && <span className="clean-copy-branch">{g.branch}</span>
                            ) : (
                              <span className="clean-copy-main">{tr("clean.group_main")}</span>
                            )}
                          </span>
                          <span className="sess-group-count">{g.rows.length}</span>
                        </button>
                      )}
                      {(!headed || copyOpen) && (
                        <ul className="clean-rows">
                          {g.rows.map((c) => {
                            const key = rowKey(c);
                            const selectable = !!c.action && c.safety !== "keep";
                            // A worktree row has no target of its own — the heading
                            // names it; its first line is just badges + action.
                            const label = rowLabel(c);
                            const reason = cleanupReasonParts(c);
                            return (
                              <li
                                key={key}
                                className={"clean-row" + (selectable ? "" : " is-keep")}
                                title={selectable ? undefined : tr("clean.keep_hint")}
                              >
                                {selectable ? (
                                  <label className="clean-check">
                                    <input
                                      type="checkbox"
                                      checked={checked.has(key)}
                                      disabled={busy}
                                      onChange={() => toggle(key)}
                                    />
                                  </label>
                                ) : (
                                  <span className="clean-check" aria-hidden="true" />
                                )}
                                {/* A dynamic key from the Agent can be a value we do not know
                                    — rather than an unchecked cast that would print the raw
                                    key, fall back to the Agent's own text. */}
                                <span className={safetyBadgeClass(c.safety)}>
                                  {tMaybe("clean.safety_" + c.safety) ?? c.safety}
                                </span>
                                <span className={"clean-type clean-type-" + c.type}>
                                  {tMaybe("clean.type_" + c.type) ?? c.type}
                                </span>
                                {label && (
                                  <span className="clean-target" title={label}>
                                    {label}
                                  </span>
                                )}
                                <span className="clean-act">
                                  {c.action ? (tMaybe("clean.action_" + c.action) ?? c.action) : ""}
                                </span>
                                {/* Line 2: state badge + note. On one line the reason column
                                    was squeezed until it was cut off. */}
                                <span className="clean-reason">
                                  {reason.badge && <span className="ui-badge clean-reason-badge">{reason.badge}</span>}
                                  {reason.text && <span className="clean-reason-text">{reason.text}</span>}
                                </span>
                              </li>
                            );
                          })}
                        </ul>
                      )}
                    </li>
                  );
                })}
              </ul>
            )}
          </li>
        );
      })}
    </ul>
  );

  return (
    <Modal title={tr("clean.title")} onClose={onClose} className="clean-modal">
      {/* Wrap in the shared ui-modal-body: ui-modal itself has no padding (the heading
          carries its own), so a child placed directly inside sticks to the frame. */}
      <div className="ui-modal-body">
        <p className="clean-subtitle">{tr("clean.subtitle")}</p>

        <div className="clean-tabs" role="tablist">
          <button
            role="tab"
            aria-selected={tab === "candidates"}
            className={"clean-tab" + (tab === "candidates" ? " clean-tab-active" : "")}
            onClick={() => setTab("candidates")}
          >
            {tr("clean.tab_candidates")}
          </button>
          <button
            role="tab"
            aria-selected={tab === "archives"}
            className={"clean-tab" + (tab === "archives" ? " clean-tab-active" : "")}
            onClick={() => setTab("archives")}
          >
            {tr("clean.tab_archives")}
          </button>
          <span className="clean-tabs-spacer" />
          <IconButton
            icon="refresh"
            label={tr("clean.reload")}
            onClick={() => {
              void loadCandidates();
              void loadArchives();
            }}
          />
        </div>

        {tab === "candidates" && (
          <div className="clean-body">
            {items === null ? (
              <div className="clean-empty">{tr("clean.loading")}</div>
            ) : items.length === 0 ? (
              <div className="clean-empty">{tr("clean.empty")}</div>
            ) : (
              <>
                <div className="clean-toolbar">
                  <Button variant="ghost" onClick={selectAllSafe} disabled={busy}>
                    {tr("clean.select_all_safe")}
                  </Button>
                  <Button variant="ghost" onClick={clearSelection} disabled={busy || checked.size === 0}>
                    {tr("clean.clear_selection")}
                  </Button>
                  <Button
                    variant="ghost"
                    icon={allCollapsed ? "expand-all" : "collapse-all"}
                    title={allCollapsed ? tr("clean.expand_all") : tr("clean.collapse_all")}
                    onClick={toggleAll}
                  >
                    {allCollapsed ? tr("clean.expand_all") : tr("clean.collapse_all")}
                  </Button>
                  <span className="clean-toolbar-spacer" />
                  {selectedCount > 0 && (
                    <span className="clean-selected">{tr("clean.selected_n", { count: selectedCount })}</span>
                  )}
                  <Button variant="danger" onClick={runSelected} disabled={busy || selectedCount === 0}>
                    {tr("clean.run_selected")}
                  </Button>
                </div>

                <section className="clean-stage">
                  <div className="clean-stage-head">
                    <span className="clean-stage-title">{tr("clean.stage1_title")}</span>
                    <span className="clean-toolbar-spacer" />
                    <Button
                      small
                      disabled={busy || stage1Targets.length === 0}
                      title={tr("clean.stage1_run_title")}
                      onClick={() => void runStage1()}
                    >
                      {tr("clean.stage1_run")}
                      {stage1Targets.length ? tr("common.paren", { v: stage1Targets.length }) : ""}
                    </Button>
                  </div>
                  {repos1.length === 0 ? (
                    <p className="clean-stage-empty">{tr("clean.stage1_empty")}</p>
                  ) : (
                    renderTree(repos1, "1|")
                  )}
                </section>

                <section className="clean-stage">
                  <div className="clean-stage-head">
                    <span className="clean-stage-title">{tr("clean.stage2_title")}</span>
                    <span className="clean-toolbar-spacer" />
                    <Button
                      small
                      variant="danger"
                      disabled={busy || stage2Safe.length === 0}
                      title={tr("clean.stage2_run_title")}
                      onClick={() => void runStage2()}
                    >
                      {tr("clean.stage2_run")}
                      {stage2Safe.length ? tr("common.paren", { v: stage2Safe.length }) : ""}
                    </Button>
                  </div>
                  {repos2.length === 0 ? (
                    <p className="clean-stage-empty">{tr("clean.stage2_empty")}</p>
                  ) : (
                    renderTree(repos2, "2|")
                  )}
                </section>

                <section className="clean-stage">
                  <div className="clean-stage-head">
                    <span className="clean-stage-title">{tr("clean.cache_stage_title")}</span>
                    <span className="clean-toolbar-spacer" />
                    <Button
                      small
                      variant="danger"
                      disabled={busy || cacheTargets.length === 0}
                      title={tr("clean.cache_stage_run_title")}
                      onClick={() => void runCache()}
                    >
                      {tr("clean.cache_stage_run")}
                      {cacheTargets.length ? tr("common.paren", { v: humanSize(cacheBytes) }) : ""}
                    </Button>
                  </div>
                  {cacheRows.length === 0 ? (
                    <p className="clean-stage-empty">{tr("clean.cache_stage_empty")}</p>
                  ) : (
                    <ul className="clean-list clean-rows">{cacheRows.map(renderCacheRow)}</ul>
                  )}
                </section>

                {shelfCount > 0 && (
                  <div className="clean-shelf">
                    <Icon name="archive" />
                    <span className="clean-shelf-text">{tr("clean.shelf_n", { count: shelfCount })}</span>
                    <Button small variant="ghost" onClick={openShelf}>
                      {tr("clean.open_shelf")}
                    </Button>
                  </div>
                )}
              </>
            )}
            <WorktreeOutputSection onChanged={onChanged} />
          </div>
        )}

        {tab === "archives" && (
          <div className="clean-body">
            {archives === null ? (
              <div className="clean-empty">{tr("clean.loading")}</div>
            ) : archives.length === 0 ? (
              <div className="clean-empty">{tr("clean.archives_empty")}</div>
            ) : (
              <>
                {oldArchives.length > 0 && (
                  <div className="clean-toolbar">
                    <span className="muted">
                      {tr("clean.purge_old_hint", {
                        days: PURGE_OLDER_DAYS,
                        count: oldArchives.length,
                        size: humanSize(oldBytes),
                      })}
                    </span>
                    <span className="clean-toolbar-spacer" />
                    <Button variant="danger" onClick={() => void purgeOld()} disabled={busy}>
                      {tr("clean.purge_old", { days: PURGE_OLDER_DAYS })}
                    </Button>
                  </div>
                )}
                <ul className="clean-list">
                  {archives.map((a) => (
                    <li key={a.id} className="clean-row clean-archive-row">
                      {/* at is the Agent's RFC3339 (UTC), so render it as a locale date-time
                          rather than reusing the raw value in the viewer's timezone. When at
                          is missing, id is not a valid date and fmtDateTime returns it as-is. */}
                      <span className="clean-arch-when">{fmtDateTime(a.at || a.id, DATETIME_FULL)}</span>
                      <span className="clean-arch-what">
                        {a.reason === "delete_branch"
                          ? tr("clean.archive_reason_delete_branch")
                          : a.reason === "delete_worktree"
                            ? tr("clean.archive_reason_delete_worktree", { name: a.worktree?.name || "" })
                            : a.reason === "delete_space"
                              ? tr("clean.archive_reason_delete_space", { name: a.space?.name || a.space?.folder || "" })
                              : tr("clean.archive_reason_delete_session")}
                        {a.worktree?.snapshot ? " · " + tr("clean.archive_worktree_snapshot") : ""}
                        {a.space && a.bytes ? " · " + humanSize(a.bytes) + (a.bytesPartial ? tr("clean.archive_size_partial") : "") : ""}
                        {a.sessions && a.sessions.length > 0
                          ? " · " + tr("clean.archive_sessions_n", { count: a.sessions.length })
                          : ""}
                        {a.branches && a.branches.length > 0
                          ? " · " + tr("clean.archive_branches_n", { count: a.branches.length })
                          : ""}
                      </span>
                      <span className="clean-arch-actions">
                        <Button variant="ghost" onClick={() => void restore(a.id)} disabled={busy}>
                          {tr("clean.restore")}
                        </Button>
                        <Button variant="danger" onClick={() => void purge(a.id)} disabled={busy}>
                          {tr("clean.purge")}
                        </Button>
                      </span>
                    </li>
                  ))}
                </ul>
              </>
            )}
          </div>
        )}
      </div>
      {recreate && (
        <RecreateWorktreeModal
          dir={recreate.dir}
          sessions={recreate.sessions}
          onClose={() => setRecreate(null)}
          onChanged={() => {
            void loadArchives();
            onChanged?.();
          }}
        />
      )}
    </Modal>
  );
}
