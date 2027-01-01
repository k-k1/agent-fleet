// ArchivedModal — the shelf: archived sessions (hidden from the list but kept on
// disk). Restore (back as a stopped session), or delete — which reclaims the
// conversation through DELETE ?reclaim=1, so it is bundled to the cleanup trash
// (gz) first and stays restorable from the Cleanup modal's trash tab. Grouped by
// working dir, filterable, bulk-prunable by age (>7 days). A group whose folder was a
// deleted worktree offers to recreate it at the same path (RecreateWorktreeModal), which is
// what makes its sessions resumable again.
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { useEffect, useMemo, useState } from "react";
import { Modal } from "../../ui/Modal.tsx";
import { Button, IconButton } from "../../ui/Button.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { api, raw } from "../../core/api/client.ts";
import { kindClasses, kindIcon, kindLabel } from "../../lib/sessionkind.ts";
import { displayName } from "../../lib/sessionview.ts";
import { restoreFailText } from "./restoreError.ts";
import { t, useLocale, useT } from "../../lib/i18n/index.ts";
import { compareText, fmtDateTime } from "../../lib/intl.ts";
import type { Session } from "../../types/session.ts";
import { RecreateWorktreeModal } from "./RecreateWorktreeModal.tsx";
import { descendantNames } from "./family.ts";
import { useSessionsStore } from "./store.ts";

// archivedAt is a shelf-only field (RFC 3339, absent when unstamped), so it is not on `Session`,
// which the Control Plane's sessionWire contract test pins to the live list.
type ArchivedSession = Session & { started?: string; archivedAt?: string; archivedBy?: string };

interface ArchivedModalProps {
  onClose?: () => void;
  onRestored?: () => void;
  /** Open scoped to one working copy's folder (the working-copy row menu). */
  dir?: string | null;
  /** Open narrowed to one session by name (a past-session search hit). Wins over `dir`. */
  session?: string | null;
}

// Group heading, split into the base repo (a prefix) and a branch/folder label.
// A worktree's folder is "<repo>@<seg>", so for those show the base repo before
// the "@" plus the newest session's recorded branch — otherwise every worktree
// reads as a bare "temp/…" branch with no hint of which repo it belongs to. The
// archived endpoint never sends the `worktree` flag, so the "@" is the only wt
// signal. A plain clone has no repo prefix — just its folder name.
const groupHeading = (dir: string, head?: ArchivedSession): { repo?: string; label: string } => {
  const seg = dir ? dir.split("/").filter(Boolean).pop() || dir : "";
  if (!seg) return { label: t("arch.other") };
  const at = seg.indexOf("@");
  if (at >= 0) {
    return { repo: seg.slice(0, at) || undefined, label: head?.branch || seg.slice(at + 1) || seg };
  }
  return { label: seg };
};

// A group can be recreated when its folder was a worktree ("<repo>@<seg>") and every session
// in it reports the folder gone. The Agent decides the rest (parent still there, path free).
export const recreatableGroup = (dir: string, list: ArchivedSession[]): boolean => {
  const seg = dir.split("/").filter(Boolean).pop() || "";
  return seg.indexOf("@") > 0 && list.length > 0 && list.every((s) => s.resumable === false);
};

// "Old" cutoff for bulk-prune. No createdAt = never pruned by age.
const OLD_DAYS = 7;
// A deletion-locked row (docs/log/45) is out of scope for the bulk delete — the Agent refuses
// it with 403, so it must not be counted either.
const isOld = (s: ArchivedSession, now: number) => {
  if (!s.createdAt || s.locked) return false;
  const ts = new Date(s.createdAt).getTime(); // named ts so it does not shadow i18n's t
  return !isNaN(ts) && now - ts > OLD_DAYS * 86400_000;
};

export function ArchivedModal({ onClose, onRestored, dir: scopeDir, session: scopeSession }: ArchivedModalProps) {
  const [items, setItems] = useState<ArchivedSession[] | null>(null);
  const [scope, setScope] = useState<string | null>(scopeDir || null);
  const [only, setOnly] = useState<string | null>(scopeSession || null);
  const [recreate, setRecreate] = useState<{ dir: string; list: ArchivedSession[] } | null>(null);
  const [busy, setBusy] = useState(false);
  const [q, setQ] = useState("");
  const [collapsed, setCollapsed] = useState<Set<string>>(new Set());
  const askConfirm = useConfirm();
  const toast = useToast();
  const tr = useT();
  const locale = useLocale(); // keeps groupHeading's t() in step with a locale switch
  const live = useSessionsStore((st) => st.sessions);

  const load = () =>
    api("api/sessions/archived")
      .then((d) => setItems(d.sessions || []))
      .catch(() => setItems([]));
  useEffect(() => {
    void load();
  }, []);

  // A folder scope also takes in the archived children of that folder's sessions: a child
  // spawned with create_session usually gets its own worktree, so matching on dir alone
  // hides it from the very folder whose row the user opened this from. The parent may be
  // live or archived, so both lists feed the lineage.
  const scoped = useMemo(() => {
    const all = items || [];
    if (only) return all.filter((s) => s.name === only);
    if (!scope) return all;
    const pool = [...live, ...all];
    const roots = pool.filter((s) => s.dir === scope).map((s) => s.name);
    const kin = descendantNames(roots, pool);
    return all.filter((s) => s.dir === scope || kin.has(s.name));
  }, [items, live, scope, only]);

  const filtered = useMemo(() => {
    const list = scoped;
    const needle = q.trim().toLowerCase();
    if (!needle) return list;
    return list.filter((s) =>
      [displayName(s), s.name, s.dir || "", kindLabel(s.kind)].join(" ").toLowerCase().includes(needle),
    );
  }, [scoped, q]);

  // Group by dir. Groups sorted by repo name (asc), rows by createdAt desc.
  const groups = useMemo(() => {
    void locale; // dep: rebuild groupHeading ("arch.other") on a locale switch
    const by = new Map<string, ArchivedSession[]>();
    for (const s of filtered) {
      const key = s.dir || "";
      const list = by.get(key);
      if (list) list.push(s);
      else by.set(key, [s]);
    }
    const arr = [...by.entries()].map(([dir, list]) => {
      list.sort((a, b) => compareText(b.createdAt || "", a.createdAt || ""));
      const head = list[0];
      const heading = groupHeading(dir, head);
      return {
        dir,
        list,
        newest: head?.createdAt || "",
        repo: heading.repo,
        label: heading.label,
        repoKey: head?.repo || heading.label,
      };
    });
    arr.sort((a, b) => compareText(a.repoKey, b.repoKey) || compareText(b.newest, a.newest));
    return arr;
  }, [filtered, locale]);

  const allCollapsed = groups.length > 0 && groups.every((g) => collapsed.has(g.dir));
  const toggleAll = () =>
    setCollapsed(allCollapsed ? new Set() : new Set(groups.map((g) => g.dir)));

  const toggleGroup = (dir: string) =>
    setCollapsed((prev) => {
      const next = new Set(prev);
      if (next.has(dir)) next.delete(dir);
      else next.add(dir);
      return next;
    });

  const restore = async (name: string) => {
    setBusy(true);
    try {
      const res = await raw(`api/sessions/${encodeURIComponent(name)}/restore`, { method: "POST" });
      if (!res.ok) {
        toast(await restoreFailText(res));
        return;
      }
      await load();
      onRestored?.();
    } finally {
      setBusy(false);
    }
  };

  const del = async (name: string, display: string) => {
    const ok = await askConfirm({
      title: tr("arch.delete_title"),
      body: tr("arch.delete_body", { name: display }),
      confirmLabel: tr("common.delete_do"),
      danger: true,
    });
    if (!ok) return;
    setBusy(true);
    try {
      // reclaim=1: stash a gz copy, then reclaim meta+jsonl (restorable from the cleanup
      // modal's trash tab). Deleting only the row would leave the jsonl behind — the worst
      // possible half-state.
      const res = await raw(`api/sessions/${encodeURIComponent(name)}?reclaim=1`, { method: "DELETE" }).catch(
        () => null,
      );
      if (!res?.ok) toast(t("common.delete_failed"));
      await load();
    } finally {
      setBusy(false);
    }
  };

  const delOld = async () => {
    const now = Date.now();
    const old = filtered.filter((s) => isOld(s, now));
    if (old.length === 0) return;
    const ok = await askConfirm({
      title: tr("arch.bulk_title"),
      body: tr("arch.bulk_body", { days: OLD_DAYS, count: old.length }),
      confirmLabel: tr("arch.bulk_confirm", { count: old.length }),
      danger: true,
    });
    if (!ok) return;
    setBusy(true);
    try {
      // Sequential like the cleanup modal: each delete writes a gz archive on the
      // Agent — no gain from bursting mutations at it.
      for (const s of old) {
        await raw(`api/sessions/${encodeURIComponent(s.name)}?reclaim=1`, { method: "DELETE" }).catch(() => {});
      }
      await load();
    } finally {
      setBusy(false);
    }
  };

  // The bulk actions act on the rows on screen — the session or folder scope and the filter —
  // never on archives the user cannot see.
  const oldCount = useMemo(() => {
    const now = Date.now();
    return filtered.filter((s) => isOld(s, now)).length;
  }, [filtered]);

  const restorable = useMemo(() => filtered.filter((s) => s.resumable !== false), [filtered]);

  const restoreAll = async () => {
    if (restorable.length === 0) return;
    setBusy(true);
    let restored = 0;
    let failed = 0;
    try {
      // Restore sequentially: this can cover many archived sessions, and there is
      // no benefit in sending a burst of mutations to the workspace Agent.
      for (const s of restorable) {
        try {
          const res = await raw(`api/sessions/${encodeURIComponent(s.name)}/restore`, { method: "POST" });
          if (res.ok) restored += 1;
          else failed += 1;
        } catch {
          failed += 1;
        }
      }
      await load();
      if (restored > 0) onRestored?.();
      if (failed > 0) {
        toast(t("arch.restored_some", { restored, failed }), { kind: "error" });
      } else {
        toast(t("arch.restored_n", { restored }), { kind: "success" });
      }
    } finally {
      setBusy(false);
    }
  };

  const total = items?.length ?? 0;
  // The narrowed session's title, or its slug once it is no longer on the shelf.
  const onlyItem = only ? (items || []).find((s) => s.name === only) : undefined;
  const onlyLabel = onlyItem ? displayName(onlyItem) : only || "";

  // Once there are enough rows to fill the panel, pin the panel height so typing
  // in the filter scrolls the list instead of resizing/recentering the modal.
  const tall = total > 6;

  return (
    <Modal title={tr("arch.title")} onClose={onClose} className={tall ? "arch-modal arch-modal-tall" : "arch-modal"}>
      <div className="ui-modal-body arch-modal-body">
        {items === null && <p className="sm-muted">{tr("chat.ph_loading")}</p>}
        {items && total === 0 && <p className="sm-muted">{tr("arch.empty")}</p>}
        {items && total > 0 && (
          <>
            <div className="arch-toolbar">
              <div className="arch-search">
                <Icon name="search" />
                <input {...NO_AUTOFILL}
                  type="search"
                  placeholder={tr("arch.filter_ph")}
                  value={q}
                  onChange={(e) => setQ(e.target.value)}
                />
              </div>
              <Button
                small
                variant="ghost"
                icon={allCollapsed ? "expand-all" : "collapse-all"}
                disabled={groups.length === 0}
                title={allCollapsed ? tr("arch.expand_all") : tr("arch.collapse_all")}
                onClick={toggleAll}
              >
                {allCollapsed ? tr("arch.expand_all_short") : tr("arch.collapse_all_short")}
              </Button>
              <Button
                small
                variant="danger"
                icon="clear-all"
                disabled={busy || oldCount === 0}
                title={oldCount ? tr("arch.delete_old_title", { days: OLD_DAYS, count: oldCount }) : tr("arch.no_old", { days: OLD_DAYS })}
                onClick={delOld}
              >
                {tr("arch.delete_old")}{oldCount ? tr("common.paren", { v: oldCount }) : ""}
              </Button>
            </div>

            {only && (
              <div className="arch-scope">
                <Icon name="filter" />
                <span className="arch-scope-dir" title={"ID: " + only}>
                  {tr("arch.scope_session", { name: onlyLabel })}
                </span>
                <Button small variant="ghost" onClick={() => setOnly(null)}>
                  {tr("arch.scope_clear")}
                </Button>
              </div>
            )}
            {!only && scope && (
              <div className="arch-scope">
                <Icon name="filter" />
                <span className="arch-scope-dir" title={scope}>
                  {tr("arch.scope", { folder: scope.split("/").filter(Boolean).pop() || scope })}
                </span>
                <Button small variant="ghost" onClick={() => setScope(null)}>
                  {tr("arch.scope_clear")}
                </Button>
              </div>
            )}
            {groups.length === 0 && <p className="sm-muted">{tr("arch.no_match")}</p>}
            <ul className="arch-list">
              {groups.map((g) => {
                const isCollapsed = collapsed.has(g.dir);
                return (
                  <li key={g.dir || "__nodir"}>
                    <div className="arch-group-head">
                      <button
                        type="button"
                        className="sess-group-btn"
                        onClick={() => toggleGroup(g.dir)}
                        title={g.dir || tr("arch.no_workdir")}
                      >
                        <Icon name={isCollapsed ? "chevron-right" : "chevron-down"} />
                        <Icon name="folder" />
                        <span className="sess-group-name">
                          {g.repo && <span className="sess-group-repo">{g.repo}</span>}
                          <span className="sess-group-branch">{g.label}</span>
                        </span>
                        <span className="sess-group-count">{g.list.length}</span>
                      </button>
                      {recreatableGroup(g.dir, g.list) && (
                        <Button
                          small
                          variant="ghost"
                          icon="repo"
                          disabled={busy}
                          title={tr("arch.recreate_title")}
                          onClick={() =>
                            // Every shelved session of the folder, not just the filtered rows.
                            setRecreate({ dir: g.dir, list: (items || []).filter((s) => s.dir === g.dir) })
                          }
                        >
                          {tr("arch.recreate")}
                        </Button>
                      )}
                    </div>
                    {!isCollapsed &&
                      g.list.map((s) => (
                        <div key={s.name} className="arch-row">
                          <div className="arch-info" title={"ID: " + s.name}>
                            <span className="arch-name">{displayName(s)}</span>
                            <span className="arch-sub">
                              <span className={"kind-tag " + kindClasses(s.kind, "kind-tag")}>
                                <Icon name={kindIcon(s.kind)} /> {kindLabel(s.kind)}
                              </span>
                              {s.started ? " · " + s.started : ""}
                              {s.archivedAt ? tr("arch.archived_on", { date: fmtDateTime(s.archivedAt) }) : ""}
                              {s.archivedBy ? tr("arch.archived_by", { name: s.archivedBy }) : ""}
                              {s.resumable === false ? tr("arch.folder_missing_suffix") : ""}
                            </span>
                          </div>
                          <div className="arch-actions">
                            <Button small disabled={busy} onClick={() => restore(s.name)}>
                              {tr("arch.restore")}
                            </Button>
                            <IconButton
                              icon={s.locked ? "lock" : "trash"}
                              label={s.locked ? tr("srow.locked_hint") : tr("arch.delete_perm")}
                              variant="danger"
                              disabled={busy || !!s.locked}
                              onClick={() => del(s.name, displayName(s))}
                            />
                          </div>
                        </div>
                      ))}
                  </li>
                );
              })}
            </ul>
          </>
        )}
      </div>
      {recreate && (
        <RecreateWorktreeModal
          dir={recreate.dir}
          sessions={recreate.list}
          onClose={() => setRecreate(null)}
          onChanged={() => {
            void load();
            onRestored?.();
          }}
        />
      )}
      <footer className="ui-modal-foot">
        <Button
          variant="primary"
          icon="debug-restart"
          disabled={busy || restorable.length === 0}
          title={restorable.length ? tr("arch.restore_all_title", { count: restorable.length }) : tr("arch.no_restorable")}
          onClick={restoreAll}
        >
          {tr("arch.restore_all")}{restorable.length ? tr("common.paren", { v: restorable.length }) : ""}
        </Button>
        <Button variant="ghost" onClick={onClose}>
          {tr("common.close")}
        </Button>
      </footer>
    </Modal>
  );
}
