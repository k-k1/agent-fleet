// Member detail: one person's surface — uptime, cost, size, role and removal in one place.
// Renders whoever was selected on the roster (tenantMembers.tsx).
//
// The bottom of this screen is arranged by CONSEQUENCE, not by "these are all buttons"
// (ADR 0045's addendum). It used to be one "Operations" row where changing a memory number
// stood between force-stop and wiping somebody's home, with the size editor unfolding
// inside that row — so the one control an admin reaches for weekly was mixed in with the
// four they must never press by accident. Now:
//
//	Size and limits   its own card, directly under the meters it explains. Editing a
//	                  number is not an operation on anybody.
//	Operations        force-stop, which is a pause and takes the work with it, and rotating
//	                  the internal git token, which breaks nothing that the new token
//	                  does not mend.
//	  Cannot be undone   ruled off below it: clean home, delete backups, remove, discard,
//	                     delete.
import { FieldLabel } from "../../../ui/FieldLabel.tsx";
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { errText, type ApiError } from "../../../core/api/client.ts";
import { getWorkspaceSizing, isDefinitiveRefusal, isOk, type ErrorReply, type MemberStats } from "../api.ts";
import {
  cleanMemberHome,
  deleteMemberHomeBackups,
  deleteMemberRow as deleteMemberRowCall,
  destroyMemberWorkspace,
  getMemberHomeBackups,
  getMemberSessions,
  getMemberStats,
  putMembershipRole,
  putUserLimits,
  removeMembership,
  rotateMemberGitToken,
  stopMemberWorkspace,
} from "./tenantApi.ts";
import type { Session } from "../../../types/session.ts";
import { Icon } from "../../../ui/Icon.tsx";
import { ConfirmDialog } from "../../../ui/ConfirmDialog.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { kindClasses, kindIcon, kindLabel } from "../../../lib/sessionkind.ts";
import { MemberCostPanel } from "../../cost/CloudCostView.tsx";
import { MemberUptimePanel } from "../../usage/UptimeHeatmap.tsx";
import { MemberBoostLine } from "./tenantBoost.tsx";
import { tCount, useT } from "../../../lib/i18n/index.ts";
import { fmtDateTime, relTime, DATETIME_FULL } from "../../../lib/intl.ts";
import { useNow } from "../../../lib/useNow.ts";
import { useTenantStore } from "../../../core/store/tenant.ts";
import { stateClass, stateInfo, stripLabelTag } from "../../../lib/sessionview.ts";
import type { HomeResize, Member, WsSizing, WsSlot } from "../parts/adminShared.ts";
import { fmtG, fmtPct, fmtGbHint, ladderFor, memberClassID, slotFor, slotMemLabel, WS_SIZE_PRESETS, WS_SIZING_FALLBACK } from "../parts/adminShared.ts";
import { bootReasonKey } from "../../../core/store/bootInstallReason.ts";
import { bootFailures, bootSkipped, diskFigureNote, homeFullFigures, memberStopAvailable, nextMemberHomePressure } from "./memberRoster.ts";
import { MemberAutoStopDetail, MemberIdleDetail, MemberSizeChips } from "./tenantMembers.tsx";
import { MemberEngineAccessPanel } from "./tenantEngineAccess.tsx";
import { useReadGuard } from "../../../lib/readGuard.ts";
import { useInterval } from "../../../lib/useInterval.ts";
import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";

// Whether a poll answer lands its lane: a real answer or a definitive refusal. Anything else is a
// transient fault that must leave an older good answer free to land.
const landsLane = (r: unknown): boolean => isOk(r as never) || isDefinitiveRefusal(r);

// What a request that got no answer at all looks like to the handlers below.
const networkFailure = (): ErrorReply => ({ error: { code: "network" } });

// GET …/home-backups: the copies of a member's home kept outside it, and whether the home
// itself still exists (control-plane runtime.HomeBackups).
export interface HomeBackupsView {
  count: number;
  newest?: string;
  home_exists?: boolean;
}

export function MemberView({
  slug,
  member,
  isSuper,
  onChanged,
  onRemoved,
}: {
  slug: string;
  member: Member;
  isSuper: boolean;
  onChanged: () => void;
  onRemoved: () => void;
}) {
  const tr = useT();
  const toast = useToast();
  const [stats, setStats] = useState<MemberStats | null>(null);
  const [sessions, setSessions] = useState<(Session & { started?: string })[] | null>(null);
  const [confirmStop, setConfirmStop] = useState(false);
  const [confirmClean, setConfirmClean] = useState(false);
  const [confirmRotate, setConfirmRotate] = useState(false);
  const [confirmGrant, setConfirmGrant] = useState(false);
  const [confirmRemove, setConfirmRemove] = useState(false);
  const [confirmDestroy, setConfirmDestroy] = useState(false);
  const [confirmPurgeRow, setConfirmPurgeRow] = useState(false);
  const [confirmDeleteBackups, setConfirmDeleteBackups] = useState(false);
  // What this deployment's runtime can do to a home (whoami, control-plane
  // internal/runtime/home_wipe.go). Clean home is not offered where the CP would refuse it,
  // and the backup copies exist only where the runtime keeps them (the EC2 slot pool).
  const homeErase = useTenantStore((s) => s.whoami?.home_erase === true);
  const homeBackups = useTenantStore((s) => s.whoami?.home_backups === true);
  // The copies of this home kept outside it. Clean home leaves them on purpose, so they are
  // shown — and deleted — on their own. null = not known (not loaded, or not kept here).
  // home_exists comes from the same answer: while the home exists the backup schedule goes
  // on copying it, and only the CP can say whether it does (`member` is a snapshot from
  // when the row was clicked).
  const [backups, setBackups] = useState<HomeBackupsView | null>(null);
  // Whether removal also destroys the workspace. Shown unchecked, so the current contract
  // (keep the home, and just re-invite if they come back) holds unless it is ticked.
  const [purge, setPurge] = useState(false);
  const [busy, setBusy] = useState(false);
  const [limitOpen, setLimitOpen] = useState(false);
  const [limit, setLimit] = useState<number | string>(member.max_sessions ?? 0);
  const [memoRunLimit, setMemoRunLimit] = useState<number | string>(member.memo_run_limit ?? 0);
  // The three workspace size axes. Memory is stored in bytes and edited in MB, CPU in
  // Fargate units (1024 = 1 vCPU) and disk in GiB — 0 means "unset → deployment default"
  // on every axis. They are independent on purpose (ADR 0044 decision 1): the presets below
  // just fill all three at once with a combination Fargate accepts.
  const [memMb, setMemMb] = useState<number | string>(member.mem_limit ? Math.round(member.mem_limit / 1048576) : 0);
  const [cpuUnits, setCpuUnits] = useState<number | string>(member.cpu_limit ?? 0);
  const [diskGb, setDiskGb] = useState<number | string>(member.disk_gb ?? 0);
  // Which KIND of machine, where the deployment offers a choice (docs/log/70). "" = the
  // tenant default, which is a real value here and not "unset means smallest": there
  // is no numeric fallback for a class.
  const [slotClass, setSlotClass] = useState<string>(member.slot_class ?? "");
  // `member` is a SNAPSHOT taken when its row was clicked. The parent
  // (TenantDialog / AdminTab) holds it in useState and `onChanged` reloads the tenant
  // LIST, not the selection — so the prop never reflects anything saved from here.
  // Re-seeding the editor from it after a save therefore shows the values from BEFORE
  // the save. It is least visible on the numbers (an old figure looks like a typo) and
  // most visible on the machine chips, which jump back to "tenant default" and read as
  // "the setting did not save" — while it very much did.
  //
  // So: keep what the server confirmed and seed from that. The server echo is the right
  // source rather than what was typed, because the stored value can differ from the
  // input (an unknown class is refused, a number is clamped).
  const [savedLimits, setSavedLimits] = useState<Partial<Member> | null>(null);
  const cur = { ...member, ...(savedLimits ?? {}) };
  // What the last save DID to the home that already exists. Kept until the editor is
  // opened again rather than shown as a toast: three of the five outcomes are things the
  // admin has to act on later (wait for it, ask for a restart, save again in six hours),
  // and a toast is gone before any of that is decided.
  const [resize, setResize] = useState<HomeResize | null>(null);
  // What those three numbers actually DO on this deployment's runtime (ADR 0045 decision 21).
  // Fetched rather than assumed: the same editor is shown for docker, native, Fargate and
  // the EC2 slot pool, and it used to describe all four as Fargate.
  const [sizing, setSizing] = useState<WsSizing>(WS_SIZING_FALLBACK);
  const [role, setMemberRole] = useState(member.role); // tenant-scoped role, live-updated on grant/revoke
  // Only setState on an actual change so an unchanged 4s poll doesn't re-render
  // (and flicker the cursor); mirrors the sessions poller in state.jsx.
  const statsSer = useRef("");
  const sessSer = useRef("");

  const key = member.user_key;
  // The tick's period does not restart when another member is opened, and the re-reads after an
  // action start late: tickets are bound to the member the poll was made for, so a read for the
  // member just left never draws its stats or sessions here.
  const guard = useReadGuard();
  const subject = slug + "/" + key;

  // fetchBackups asks the CP and never throws: an answer, or why there is none.
  const fetchBackups = useCallback(async (): Promise<{ backups?: HomeBackupsView; error?: ApiError }> => {
    try {
      const d = await getMemberHomeBackups(slug, key);
      if (isOk(d)) return { backups: { count: d.count ?? 0, newest: d.newest, home_exists: d.home_exists === true } };
      return { error: d?.error ?? { code: "unknown" } };
    } catch {
      return { error: { code: "network" } };
    }
  }, [slug, key]);
  const loadBackups = useCallback(async () => {
    if (!homeBackups) return;
    const r = await fetchBackups();
    if (r.backups) setBackups(r.backups);
    // No answer keeps the last one; the button only appears when there is something to delete.
    else if (r.error?.code !== "network") setBackups(null);
  }, [fetchBackups, homeBackups]);
  // The delete dialog opens only on a fresh answer: whether the home still exists — and so
  // whether the schedule goes on copying it — may have changed since this view loaded, and
  // a confirmation that leaves that warning out on a stale answer is worse than none.
  const openDeleteBackups = async () => {
    setBusy(true);
    try {
      const r = await fetchBackups();
      if (!r.backups) {
        toast(errText(r.error));
        return;
      }
      setBackups(r.backups);
      if (r.backups.count > 0) setConfirmDeleteBackups(true);
    } finally {
      setBusy(false);
    }
  };
  useEffect(() => {
    setBackups(null); // another member's count must not linger while this one loads
    void loadBackups();
  }, [loadBackups]);

  // The home-full flag keeps its hysteresis across polls (see nextMemberHomePressure).
  const [homeFull, setHomeFull] = useState(false);
  // Stats and sessions are applied independently: a slow sessions read must never hold back the
  // stats that decide whether Force-stop is offered.
  const poll = useCallback(async () => {
    const tk = guard.begin(subject);
    const readStats = async () => {
      try {
        const s = await getMemberStats(slug, key);
        // A transient error is shown as stopped but does not land the lane: it must not also drop
        // an older read's good answer that arrives after it. A definitive refusal (member gone,
        // access revoked) lands, so that older answer cannot put the member back on screen.
        if (!(landsLane(s) ? tk.land("stats") : tk.fresh("stats"))) return;
        const st: MemberStats = isOk(s) ? s : { running: false };
        const stSer = JSON.stringify(st);
        if (stSer !== statsSer.current) {
          statsSer.current = stSer;
          setStats(st);
          setHomeFull((prev) => nextMemberHomePressure(prev, st));
        }
      } catch {
        /* keep last values; transient */
      }
    };
    const readSessions = async () => {
      try {
        const ss = await getMemberSessions(slug, key);
        if (!(landsLane(ss) ? tk.land("sessions") : tk.fresh("sessions"))) return;
        const list = isOk(ss) && ss.sessions ? ss.sessions : [];
        const ssSer = JSON.stringify(list);
        if (ssSer !== sessSer.current) {
          sessSer.current = ssSer;
          setSessions(list);
        }
      } catch {
        /* keep last values; transient */
      }
    };
    await Promise.all([readStats(), readSessions()]);
  }, [guard, subject, slug, key]);

  // Deployment-wide and immutable while the Console runs, so it is read once per open
  // member rather than on the 4s poll.
  useEffect(() => {
    let live = true;
    getWorkspaceSizing()
      .then((d) => {
        if (live && isOk(d) && d.runtime) setSizing(d);
      })
      .catch(() => {
        /* keep the docker/Fargate description; the editor still works */
      });
    return () => {
      live = false;
    };
  }, []);

  // A layout effect, so the previous member's reads are dead from the commit that changed it.
  useLayoutEffect(() => {
    guard.reset(subject);
    statsSer.current = "";
    sessSer.current = "";
    setStats(null);
    setHomeFull(false);
    setSessions(null);
    void poll();
  }, [guard, subject, poll]);
  useInterval(() => {
    if (!document.hidden) void poll(); // hidden tab: skip the tick
  }, 4000);

  const running = stats?.running;
  // Running per the runtime, but the Agent has not answered for minutes (CP dead-man check, #2518).
  const agentSilent = !!stats?.agent_silent;
  const memRatio = stats?.mem_max ? stats.mem_used! / stats.mem_max : null;
  // The disk denominator prefers the measured value (disk_total = the capacity of the FS the
  // home sits on) and falls back to the configured cap (disk_quota). On ecs-ec2 disk_gb only
  // takes effect at creation, so if the number alone is changed later, using the configured
  // value as the denominator makes the ratio a lie — where a measurement exists, it is the
  // truth (docs/log/63 §63.9).
  const diskTotal = stats?.disk_total ?? stats?.disk_quota ?? null;
  // What the last start's install said, from the poll alone: the CP answers with the running
  // workspace's own report or, while stopped, the stored outcome. The roster snapshot in
  // `member` is fixed at click time and must never decide it.
  const bootFailed = bootFailures(stats?.boot_failed);
  const bootSkippedTools = bootSkipped(stats?.boot_failed);
  const homeFigures = homeFullFigures(stats);
  const fmtGiB = (b: number) => (b / 1024 ** 3).toFixed(1);
  const diskNote = diskFigureNote(stats);
  // Re-rendered on a clock: an unchanged /stats body never reaches setStats, so without it the age would freeze.
  const now = useNow(15000);
  const diskAge = diskNote?.kind === "observed" ? tr("admin.roster_observed", { ago: relTime(diskNote.at, now) }) : "";
  const diskRatio = diskTotal && stats?.disk_used != null ? stats.disk_used / diskTotal : null;

  // --- how to describe the three size axes on THIS runtime (ADR 0045 decision 21) ------
  // A ladder exists only on the EC2 slot pool; everywhere else the memory number is a
  // cap and keeps the wording it has always had.
  const onSlots = sizing.mem_meaning === "slot" && !!sizing.slots?.length;
  const slotSpec = (s: WsSlot) => (s.vcpu ? `${s.vcpu} vCPU / ${slotMemLabel(tr, s)}` : slotMemLabel(tr, s));
  // The machine-class picker exists only where the operator declared more than one
  // (docs/log/70 §70.10). The memory chips below are then the SELECTED class's ladder, so
  // switching class re-draws them and "you land on" recomputes — the same number can
  // land on a different box in a different class, and that is the whole point.
  const classes = onSlots ? (sizing.slot_classes ?? []) : [];
  // The class the editor's current pick lands on. "" is drawn from what the CP says "follow the
  // tenant default" resolves to; the unchanged stored value is drawn from the effective class,
  // because a stored id the deployment no longer offers is substituted by the CP.
  const pickedClass = slotClass === (cur.slot_class ?? "") ? memberClassID(cur) : slotClass || (cur.slot_class_default ?? "");
  const ladder = onSlots ? ladderFor(sizing, pickedClass) : undefined;
  const landed = onSlots ? slotFor(ladder, +memMb || 0) : null;
  // Warn only when there is a home to migrate. A member who has never started has
  // nothing architecture-dependent on disk yet, so the warning would be noise.
  const classChanged = classes.length > 0 && slotClass !== (cur.slot_class ?? "");
  const archOf = (id: string) => classes.find((c) => c.id === id)?.arch ?? "";
  const archChanged =
    classChanged && archOf(pickedClass || (sizing.default_slot_class ?? "")) !==
      archOf(memberClassID(cur) || (sizing.default_slot_class ?? ""));
  const memHint = !landed
    ? +memMb > 0
      ? tr("admin.eq_hint", { hint: fmtGbHint(+memMb) })
      : tr("admin.zero_deploy_default")
    : +memMb > 0
      ? tr("admin.ws_slot_lands", { type: landed.instance_type, spec: slotSpec(landed) })
      : // 0 is NOT "deployment default" here: slotTypeFor(0) lands on the smallest rung.
        tr("admin.ws_slot_zero", { type: landed.instance_type });
  const diskDefault = sizing.disk_default_gb ?? 0;
  const diskHint =
    sizing.disk_meaning === "home"
      ? // On a runtime that can grow a home in place, the field is no longer write-once,
        // and saying it is would send an admin to destroy-and-recreate for a member who
        // just wants more room. The two directions still differ, which is what the
        // grow-only wording is for.
        sizing.disk_grow_only
        ? tr("admin.ws_disk_home_grow_hint", { n: String(diskDefault) })
        : tr("admin.ws_disk_home_hint", { n: String(diskDefault) })
      : sizing.disk_meaning === "quota"
        ? tr("admin.ws_disk_quota_hint")
        : +diskGb > 0
          ? tr("admin.ws_disk_warn")
          : diskDefault && diskDefault !== 20
            ? tr("admin.ws_disk_work_hint", { n: String(diskDefault) })
            : tr("admin.ws_disk_hint");

  const stop = async () => {
    setBusy(true);
    try {
      const res = await stopMemberWorkspace(slug, key).catch(networkFailure);
      // A refusal (another lifecycle operation holds the workspace) stopped nothing: say so
      // and keep the dialog, rather than closing it as if the workspace were stopping.
      if (res && !isOk(res)) {
        toast(errText(res.error));
        poll();
        return;
      }
      // Here and below, only the field the CP's success reply carries confirms the action: a
      // null or empty body says nothing, so the dialog stays and the state is read again.
      if (!res?.stopped) {
        toast(tr("admin.stop_ws_unconfirmed"), { kind: "error" });
        poll();
        onChanged();
        return;
      }
      setConfirmStop(false);
      poll();
      onChanged();
    } finally {
      setBusy(false);
    }
  };
  // The CP answers how the running workspace took the new token (control-plane
  // git_token_rotate.go): the toast says whether anything is left for the admin to do.
  const rotateGitToken = async () => {
    setBusy(true);
    try {
      const res = await rotateMemberGitToken(slug, key).catch(networkFailure);
      if (res && !isOk(res)) {
        toast(errText(res.error));
        return;
      }
      // A reply that does not say how the workspace took the token confirms nothing: keep the
      // dialog, so the token can be reissued.
      if (!res?.workspace) {
        toast(tr("admin.rotate_git_unconfirmed"), { kind: "error" });
        return;
      }
      setConfirmRotate(false);
      const outcome: Record<string, string> = {
        updated: tr("admin.rotate_git_updated"),
        not_running: tr("admin.rotate_git_not_running"),
        pending: tr("admin.rotate_git_pending"),
        failed: tr("admin.rotate_git_failed"),
        disabled: tr("admin.rotate_git_disabled"),
      };
      toast(
        outcome[res.workspace] ?? tr("admin.rotate_git_not_running"),
        // The old token is already dead, so the outcome is worth keeping.
        res.workspace === "failed" ? { kind: "error" } : { kind: "success", persist: true },
      );
    } finally {
      setBusy(false);
    }
  };
  const cleanHome = async () => {
    setBusy(true);
    try {
      const res = await cleanMemberHome(slug, key).catch(networkFailure);
      // A refusal (not available here, another operation in progress) wiped nothing, and
      // closing the dialog as if it had is how an offboarding gets recorded as done. A
      // request that got no answer may have gone either way — the CP finishes an erase it
      // has started — so the member's state is read again rather than guessed.
      if (res && !isOk(res)) {
        toast(errText(res.error));
        if (res.error.code === "network") {
          poll();
          onChanged();
          void loadBackups();
        }
        return;
      }
      if (!res?.cleaned) {
        toast(tr("admin.clean_home_unconfirmed"), { kind: "error" });
        poll();
        onChanged();
        void loadBackups();
        return;
      }
      setConfirmClean(false);
      // On Fargate the erase is a task that takes minutes: the CP answers once the workspace
      // is stopped and records the outcome in the audit log, so say that rather than "done".
      if (res.pending) toast(tr("admin.clean_home_started"), { kind: "success", persist: true });
      poll();
      onChanged();
      void loadBackups();
    } finally {
      setBusy(false);
    }
  };
  // Deleting the backup copies Clean home leaves: the step for a home that must not survive
  // anywhere. Irreversible, audited by the CP.
  const deleteBackups = async () => {
    setBusy(true);
    try {
      const res = await deleteMemberHomeBackups(slug, key).catch(networkFailure);
      if (res && !isOk(res)) {
        toast(errText(res.error));
        // Some copies may be gone even so; show what is left rather than the old count.
        void loadBackups();
        return;
      }
      setConfirmDeleteBackups(false);
      // Without a count nothing says the copies are gone. The confirmation closes rather than
      // stay over a stale count; the delete button reads afresh before asking again.
      if (typeof res?.deleted !== "number") {
        toast(tr("admin.delete_backups_unconfirmed"), { kind: "error" });
        void loadBackups();
        return;
      }
      toast(tCount("admin.delete_backups_done", res.deleted), { kind: "success", persist: true });
      void loadBackups();
    } finally {
      setBusy(false);
    }
  };
  const saveLimit = async () => {
    // Same convention as the session limit: 0 (or blank) = the tenant's default.
    const runLimit = Number(memoRunLimit) || 0;
    if (!Number.isInteger(runLimit) || runLimit < 0 || runLimit > 10) {
      toast(tr("admin.memo_run_limit_member_range"), { kind: "error" });
      return;
    }
    const res = await putUserLimits({
      user_key: key,
      tenant_slug: slug,
      max_sessions: +limit || 0,
      memo_run_limit: runLimit,
      mem_limit: Math.round(+memMb || 0) * 1048576,
      cpu_limit: Math.round(+cpuUnits || 0),
      // Sent explicitly rather than omitted: the endpoint writes the whole quota row,
      // so leaving it out would silently reset a disk quota set elsewhere (MCP/API).
      disk_gb: Math.round(+diskGb || 0),
      slot_class: slotClass,
    });
    if (res && !isOk(res)) {
      toast(errText(res.error));
      return;
    }
    if (!res?.user_key) {
      toast(tr("admin.ws_size_unconfirmed"), { kind: "error" });
      poll();
      onChanged();
      return;
    }
    const limits = res;
    setSavedLimits({
      max_sessions: +limit || 0,
      memo_run_limit: limits.memo_run_limit ?? runLimit,
      memo_run_limit_effective: limits.memo_run_limit_effective ?? (runLimit || cur.memo_run_limit_default),
      // With no override the effective value IS the tenant default as of this save, which may
      // differ from the one read when the page opened (another admin changed it meanwhile). A
      // save with an override says nothing about the default, so the last known one is kept:
      // this object replaces the previous saved one, and the member snapshot is older still.
      memo_run_limit_default: runLimit === 0 && limits.memo_run_limit_effective !== undefined ? limits.memo_run_limit_effective : cur.memo_run_limit_default,
      mem_limit: Math.round(+memMb || 0) * 1048576,
      cpu_limit: Math.round(+cpuUnits || 0),
      disk_gb: Math.round(+diskGb || 0),
      // The stored id, not slot_class_effective: this editor edits what is STORED, and
      // the substitution (when there is one) is reported separately rather than
      // silently rewritten into the control.
      slot_class: typeof limits.slot_class === "string" ? limits.slot_class : slotClass,
      slot_class_effective: typeof limits.slot_class_effective === "string" ? limits.slot_class_effective : undefined,
    });
    setResize(limits.home_resize ?? null);
    setLimitOpen(false);
    poll(); // mem_max reflects the new cap after the next start; refresh sessions/stats
    onChanged();
  };
  // Offboarding (docs/log/61 §61.10.6). The membership is deactivated, not deleted:
  // the workspace, its home and its secrets stay put, so a transfer can be undone
  // by re-inviting. It is the step that actually revokes access — the signed
  // session cookie itself lives for up to AF_SESSION_TTL and cannot be revoked
  // individually — so it comes FIRST in the sequence, before stopping the
  // workspace and wiping the home.
  const removeMember = async () => {
    setBusy(true);
    try {
      const res = await removeMembership(slug, key, purge);
      if (res && !isOk(res)) {
        toast(errText(res.error));
        return;
      }
      if (!res?.removed) {
        toast(tr("admin.remove_member_unconfirmed"), { kind: "error" });
        onChanged();
        return;
      }
      setConfirmRemove(false);
      if (res.pending) toast(tr("admin.remove_purge_started"), { kind: "success", persist: true });
      onRemoved();
    } finally {
      setBusy(false);
    }
  };
  // Destroying the workspace (ADR 0045 decision 13). A second step, separate from removal, and
  // it applies only to members already removed — so that a current member's home is never one
  // click away in the admin screen (the server refuses with 409 as well).
  //
  // leftovers is what could not be deleted. On Fargate the EFS directory survives, and so does
  // the billing; reporting success and staying quiet leaves the operator believing it is gone.
  const destroyWorkspace = async () => {
    setBusy(true);
    try {
      const res = await destroyMemberWorkspace(slug, key);
      if (res && !isOk(res)) {
        toast(errText(res.error));
        return;
      }
      if (!res?.destroyed) {
        toast(tr("admin.destroy_unconfirmed"), { kind: "error" });
        poll();
        onChanged();
        return;
      }
      setConfirmDestroy(false);
      // pending: removing the EFS home is a Fargate task; the outcome goes to the audit log.
      if (res.pending) toast(tr("admin.destroy_started"), { kind: "success", persist: true });
      if (res.leftovers?.length) toast(tr("admin.destroy_leftovers", { list: res.leftovers.join(", ") }), { kind: "warn", persist: true });
      // The detail holds a snapshot of the member (has_workspace included), so going back to the
      // list and reloading is what lets the next open offer "Delete member for good".
      onRemoved();
    } finally {
      setBusy(false);
    }
  };
  // The third cleanup step (docs/log/61 §61.18): removal (a soft delete), then destroying the
  // Workspace, then this.
  //
  // Offered only once the workspace ROW is gone (member.has_workspace === false). member.state
  // cannot say that: it is the runtime's live state, and "none" there also covers a row that
  // survives (ecs-ec2 after Clean home, native when stopped). The server refuses with 409
  // workspace_present on the row, so a button keyed on state can only ever fail.
  const deleteMemberRow = async () => {
    setBusy(true);
    try {
      const res = await deleteMemberRowCall(slug, key);
      if (res && !isOk(res)) {
        toast(errText(res.error));
        return;
      }
      if (!res?.deleted) {
        toast(tr("admin.delete_member_row_unconfirmed"), { kind: "error" });
        onChanged();
        return;
      }
      setConfirmPurgeRow(false);
      onRemoved(); // the row itself is gone, so do not leave the detail open
    } finally {
      setBusy(false);
    }
  };
  const setRoleTo = async (newRole: string) => {
    setBusy(true);
    try {
      const res = await putMembershipRole(slug, key, newRole);
      if (res && !isOk(res)) {
        toast(errText(res.error));
        return;
      }
      if (!res?.role) {
        toast(tr("admin.role_unconfirmed"), { kind: "error" });
        onChanged();
        return;
      }
      setMemberRole(newRole);
      setConfirmGrant(false);
      onChanged();
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="admin-stage member-detail">
      <header className="member-head">
        <span className={"state-dot " + (stats == null ? "" : running ? "state-dot--on" : "state-dot--off")} />
        <span className={"state-word " + (stats == null ? "" : running ? "state-word--on" : "state-word--off")}>
          {stats == null ? tr("admin.checking") : running ? tr("admin.running_state") : tr("admin.stopped_state")}
        </span>
        {agentSilent && (
          <span className="state-word state-word--off" title={tr("admin.agent_silent_title")}>
            <Icon name="warning" /> {tr("admin.agent_silent")}
          </span>
        )}
        <span className="mh-key mono">{key}</span>
        {member.super_admin && <Icon name="star-full" className="mr-star" title={tr("admin.super_admin_deploy_title")} />}
        <span className="mh-role">
          {member.status === "removed"
            ? tr("admin.member_removed")
            : role + (role === "tenant_admin" ? tr("admin.tenant_admin_paren") : "")}
        </span>
        {member.email && <span className="mh-email muted">{member.email}</span>}
      </header>

      {/* Auto-stop outlook (docs/log/75 P4). A roster card fits only one holder, so the detail
          lists them all: "s5 is running" and "s3 is pinned" call for different next moves from
          the operator (wait, or ask for the pin to be released). */}
      <MemberIdleDetail idle={member.idle} state={member.state} />
      {/* From the poll, never from `member`: that snapshot keeps the reason after a restart. */}
      <MemberAutoStopDetail autoStop={stats?.auto_stop} />

      <section className="admin-panel">
        <h4>{tr("admin.ws_resources")}</h4>
        {stats === null ? (
          <p className="muted">{tr("common.loading")}</p>
        ) : !running ? (
          <p className="muted">{tr("admin.ws_stopped", { suffix: stats.disk_used != null ? tr("admin.ws_stopped_disk_suffix") : "" })}</p>
        ) : null}
        <div className="res-tiles">
          <ResTile
            label={tr("admin.res_memory")}
            value={stats?.mem_used != null ? fmtG(stats.mem_used) : "–"}
            sub={stats?.mem_max ? `/ ${fmtG(stats.mem_max)} · ${fmtPct(memRatio == null ? null : memRatio * 100)}` : ""}
            ratio={memRatio}
            warn={0.75}
            crit={0.9}
          />
          <ResTile
            label="CPU"
            value={stats?.cpu_pct != null ? fmtPct(stats.cpu_pct) : "–"}
            sub={tr("admin.cpu_sub")}
            ratio={stats?.cpu_pct != null ? stats.cpu_pct / 100 : null}
            warn={0.6}
            crit={0.9}
          />
          <ResTile
            label={tr("admin.res_disk")}
            value={stats?.disk_used != null ? fmtG(stats.disk_used) : "–"}
            sub={
              (diskTotal
                ? `/ ${fmtG(diskTotal)} · ${fmtPct(diskRatio == null ? null : diskRatio * 100)}`
                : tr("admin.disk_home_sub")) +
              (diskNote?.kind === "pending" ? ` · ${tr("admin.disk_pending")}` : diskAge ? ` · ${diskAge}` : "")
            }
            ratio={diskRatio}
            warn={0.75}
            crit={0.9}
          />
        </div>
      </section>

      {/* Size and limits, directly under the meters. The meters say how much is being used
          and this says of what — read together, and neither is an operation on anybody,
          which is why they are no longer separated by the cost and uptime cards with the
          editor hidden at the bottom of the page among the destructive buttons. */}
      <section className="admin-panel ws-size">
        <h4>{tr("admin.ws_size_heading")}</h4>
        <div className="ws-size-now">
          <MemberSizeChips m={cur} sizing={sizing} />
          {!cur.mem_limit && !cur.disk_gb && !cur.max_sessions && !cur.memo_run_limit && (
            <span className="muted">{tr("admin.ws_size_unset")}</span>
          )}
          {/* Hidden while the editor is open: pressing it again re-seeds every field from
              the stored values, so it would throw away whatever was typed with no warning
              and no undo. Cancel is the way out, and it says so. */}
          {!limitOpen && (
            <button
              className="ws-size-edit"
              onClick={() => {
                setLimit(cur.max_sessions ?? 0);
                setMemoRunLimit(cur.memo_run_limit ?? 0);
                setMemMb(cur.mem_limit ? Math.round(cur.mem_limit / 1048576) : 0);
                setCpuUnits(cur.cpu_limit ?? 0);
                setDiskGb(cur.disk_gb ?? 0);
                setSlotClass(cur.slot_class ?? "");
                setResize(null); // the last save's outcome is about the values being replaced
                setLimitOpen(true);
              }}
            >
              <Icon name="settings" /> {tr("admin.ws_size_change")}
            </button>
          )}
        </div>
        {/* Next to the size it is about: a full home or a failed install explains why a member
            "with enough disk" cannot start a CLI. Text and icon, never colour alone. */}
        {homeFull && running && homeFigures && (
          <p className="ws-size-flag" role="status">
            <Icon name="warning" />
            {tr("admin.ws_home_full", { used: fmtGiB(homeFigures.used), total: fmtGiB(homeFigures.total) })}
          </p>
        )}
        {bootFailed.length > 0 && (
          <p className="ws-size-flag" role="status">
            <Icon name="warning" />
            {tr("admin.ws_boot_failed", {
              list: bootFailed.map(([tool, reason]) => `${tool} (${tr(bootReasonKey(reason))})`).join(", "),
            })}
          </p>
        )}
        {bootSkippedTools.length > 0 && (
          <p className="ws-size-flag" role="status">
            <Icon name="warning" />
            {tr("admin.ws_boot_skipped", { list: bootSkippedTools.join(", ") })}
          </p>
        )}
        {limitOpen && (
          <div className="limit-edit">
            {/* Which KIND of machine, above the numbers — it changes what the numbers
                below mean (docs/log/70 §70.10). The operator's own label is what is shown;
                the instance type appears only in the "you land on" line. */}
            <div className="le-head">{tr("admin.ws_size_group")}</div>
            {classes.length > 0 && (
              <div className="le-presets">
                <span className="af-cap">{tr("admin.ws_machine")}</span>
                <button
                  className={slotClass === "" ? "chip chip--on" : "chip"}
                  onClick={() => setSlotClass("")}
                >
                  {tr("admin.ws_machine_tenant_default")}
                </button>
                {classes.map((c) => (
                  <button
                    key={c.id}
                    className={slotClass === c.id ? "chip chip--on" : "chip"}
                    onClick={() => setSlotClass(c.id)}
                  >
                    {c.label}
                  </button>
                ))}
              </div>
            )}
            <div className="admin-fgrid">
              <label className="admin-fld">
                <span className="af-cap">{onSlots ? tr("admin.ws_mem_req") : tr("admin.ws_memory")}</span>
                <span className="af-inputwrap">
                  <input {...NO_AUTOFILL} type="number" min="0" step="256" value={memMb} onChange={(e) => setMemMb(e.target.value)} autoFocus />
                  <span className="af-suffix">MB</span>
                </span>
                <span className="af-unit">{memHint}</span>
              </label>
              {/* A CPU number that never reaches the backend is worse than no field, so
                  on such a runtime it is not rendered at all — but saveLimit keeps
                  sending the stored value, so hiding it here cannot zero a value set
                  for a runtime where it does work. */}
              {sizing.cpu_effective && (
                <label className="admin-fld">
                  <span className="af-cap">{tr("admin.ws_cpu")}</span>
                  <input {...NO_AUTOFILL} type="number" min="0" step="256" value={cpuUnits} onChange={(e) => setCpuUnits(e.target.value)} />
                  <span className="af-unit">
                    {+cpuUnits > 0 ? tr("admin.ws_cpu_vcpu", { n: String(+cpuUnits / 1024) }) : tr("admin.zero_deploy_default_cpu")}
                  </span>
                </label>
              )}
              <label className="admin-fld">
                <span className="af-cap">{sizing.disk_meaning === "home" ? tr("admin.ws_disk_home") : tr("admin.ws_disk")}</span>
                <span className="af-inputwrap">
                  <input {...NO_AUTOFILL} type="number" min="0" step="10" value={diskGb} onChange={(e) => setDiskGb(e.target.value)} />
                  <span className="af-suffix">GB</span>
                </span>
                <span className="af-unit">{diskHint}</span>
              </label>
            </div>
            {/* Presets are a way to PRESENT valid combinations, not a stored size
                (ADR 0044 decision 1). On a slot pool the valid set is the ladder itself, so
                the chips become the rungs and touch only the memory axis — offering an
                in-between value there would just round up silently. */}
            <div className="le-presets">
              <span className="af-cap">{tr("admin.ws_size_preset")}</span>
              {onSlots
                ? ladder!.map((s) => (
                    <button
                      key={s.instance_type}
                      className={+memMb === s.mem_mib ? "chip chip--on" : "chip"}
                      onClick={() => setMemMb(s.mem_mib)}
                    >
                      {fmtGbHint(s.mem_mib)}
                    </button>
                  ))
                : WS_SIZE_PRESETS.map((p) => {
                    const on = +memMb === p.mem && +cpuUnits === p.cpu && +diskGb === p.disk;
                    return (
                      <button
                        key={p.id}
                        className={on ? "chip chip--on" : "chip"}
                        onClick={() => { setMemMb(p.mem); setCpuUnits(p.cpu); setDiskGb(p.disk); }}
                      >
                        {p.label}
                      </button>
                    );
                  })}
              <span className="af-unit">
                {(onSlots
                  ? ladder!.some((s) => +memMb === s.mem_mib)
                  : WS_SIZE_PRESETS.some((p) => +memMb === p.mem && +cpuUnits === p.cpu && +diskGb === p.disk))
                  ? ""
                  : tr("admin.ws_size_custom")}
              </span>
            </div>
            {!sizing.cpu_effective && <p className="admin-hint">{tr("admin.ws_cpu_na")}</p>}
            {onSlots && <p className="admin-hint">{tr("admin.ws_slot_note")}</p>}
            {/* The one destructive-ish consequence in this editor. `~` is a volume
                that follows the member, and its ~/.local CLIs, nvm node, Chromium and
                node_modules are architecture-dependent — a class change across
                architectures makes the next start reinstall them (docs/log/70 §70.5).
                Shown only when the architecture actually changes: within one
                architecture the home is portable and there is nothing to warn about. */}
            {archChanged && <p className="admin-hint admin-hint--warn">{tr("admin.ws_machine_arch_warn")}</p>}
            <p className="admin-hint">
              {tr("admin.mem_clamp_1")}<b>{tr("admin.ws_mem_hint_bold")}</b>{tr("admin.mem_clamp_2")}
            </p>
            {/* The session cap is not a size and shares nothing with the three axes above
                — different unit, different mechanism, different moment of effect. It rode
                in the same form only because both are stored on one quota row, and the
                form read as a pile. It is still saved by the one request below. */}
            <div className="le-head">{tr("admin.session_limit_group")}</div>
            <div className="admin-fgrid">
              <div className="admin-fld">
                <FieldLabel htmlFor="md-max-sessions" plain className="af-cap" info={tr("admin.max_sessions_hint")}>{tr("admin.max_sessions_label")}</FieldLabel>
                <input {...NO_AUTOFILL} id="md-max-sessions" type="number" min="0" value={limit} onChange={(e) => setLimit(e.target.value)} />
                <span className="af-unit">{tr("admin.max_sessions_zero")}</span>
              </div>
              <div className="admin-fld">
                <FieldLabel htmlFor="md-memo-run-limit" plain className="af-cap" info={tr("admin.memo_run_limit_member_range")}>{tr("admin.memo_run_limit")}</FieldLabel>
                <input {...NO_AUTOFILL} id="md-memo-run-limit" type="number" min="0" max="10" value={memoRunLimit} onChange={(e) => setMemoRunLimit(e.target.value)} />
                <span className="af-unit">
                  {cur.memo_run_limit_default !== undefined ? tr("admin.memo_run_limit_zero_n", { n: cur.memo_run_limit_default }) : tr("admin.memo_run_limit_zero")}
                </span>
              </div>
            </div>
            <div className="le-actions">
              <button className="primary" onClick={saveLimit}>{tr("common.save")}</button>
              <button className="ghost" onClick={() => setLimitOpen(false)}>{tr("common.cancel")}</button>
            </div>
          </div>
        )}
        <HomeResizeNote resize={resize} />
      </section>

      {/* Whether this person may use the self-hosted engines (#1215), next to the other
          per-member limits. The same ticks as the tenant's engine access table. */}
      <MemberEngineAccessPanel slug={slug} userKey={key} />

      {/* Cost over a period sits right after resources right now, in a separate card. Keeping
          them apart is ADR 0048 decision 2 (do not put time and dollars side by side): the
          tiles above are measured every 4 seconds, this is billing roughly 24 hours behind,
          and they are read differently. */}
      <MemberCostPanel slug={slug} userKey={key} />

      {/* This month's boosted running hours against the tenant's budget (ADR 0139 decision 5),
          next to the cost they drive. Absent where there is no boost or the hours are not
          counted. */}
      <MemberBoostLine slug={slug} userKey={key} />

      {/* Directly below cost: the same period's uptime broken down by hour (docs/log/83). Side
          by side, the reason one day is expensive can be read on the spot — a band running all
          night means someone forgot to stop it, dense only in the daytime means they were
          working. Unlike cost, this needs no capability check: uptime exists even on a
          deployment with no billing. */}
      <MemberUptimePanel slug={slug} userKey={key} />

      <section className="admin-panel">
        <h4>{tr("admin.sessions_heading")} {sessions ? `(${sessions.length})` : ""}</h4>
        {sessions === null ? (
          <p className="muted">{tr("common.loading")}</p>
        ) : sessions.length === 0 ? (
          <p className="muted">{tr("admin.no_sessions")}</p>
        ) : (
          <div className="admin-sessions">
            {sessions.map((s) => {
              const st = stateInfo(s);
              return (
                <div key={s.name} className="adm-session">
                  <span className={"kind-tag " + kindClasses(s.kind, "kind-tag")}>
                    <Icon name={kindIcon(s.kind)} /> {kindLabel(s.kind)}
                  </span>
                  <span className="as-name mono" title={s.dir || ""}>{s.label ? stripLabelTag(s.label) : s.name}</span>
                  <span className="as-repo muted">{s.repo || ""}</span>
                  <span className={stateClass("session-state", st.cls)}>
                    <Icon name={st.icon} spin={st.spin} /> {st.text}
                  </span>
                  <span className="as-time muted">{s.started || ""}</span>
                </div>
              );
            })}
          </div>
        )}
      </section>

      {isSuper && (
        <section className="admin-panel">
          <h4>{tr("admin.permissions")}</h4>
          {member.super_admin ? (
            <p className="muted">
              <Icon name="star-full" className="mr-star" /> {tr("admin.super_admin_note_1")}<code>SUPER_ADMIN_EMAILS</code>{tr("admin.super_admin_note_2")}
            </p>
          ) : (
            <div className="member-actions">
              {role === "tenant_admin" ? (
                <>
                  <span className="role-now"><Icon name="shield" /> {tr("admin.tenant_admin_role")}</span>
                  <button disabled={busy} onClick={() => setRoleTo("member")}>
                    {tr("admin.revoke_admin")}
                  </button>
                </>
              ) : (
                <button className="primary" disabled={busy} onClick={() => setConfirmGrant(true)}>
                  <Icon name="shield" /> {tr("admin.make_admin")}
                </button>
              )}
            </div>
          )}
          <p className="muted role-hint">
            {tr("admin.tenant_admin_hint_1")}<b>{slug}</b>{tr("admin.tenant_admin_hint_2")}
          </p>
        </section>
      )}

      <section className="admin-panel">
        <h4>{tr("admin.operations")}</h4>
        {/* Force-stop is NOT destructive — the home survives and the member starts it
            again themselves — so it does not wear the danger colour or sit below the
            rule. Painting a pause the same red as wiping a home is what teaches people
            to read past the red. */}
        <div className="member-actions">
          {/* Enabled while "starting" too: a start that never converges (an unplaceable task, a
              slot that never registers) has no other exit, and the CP stops a converging start
              cleanly on every runtime. */}
          <button disabled={!memberStopAvailable(stats)} onClick={() => setConfirmStop(true)}>
            <Icon name="debug-stop" /> {tr("admin.force_stop_ws")}
          </button>
          <button disabled={busy} onClick={() => setConfirmRotate(true)}>
            <Icon name="key" /> {tr("admin.rotate_git_token")}
          </button>
        </div>
        <div className="danger-zone">
          <div className="danger-zone-title">
            <Icon name="warning" /> {tr("admin.danger_zone")}
          </div>
          <div className="member-actions">
            {/* clean-home is a tenant_admin action now (docs/log/61 §61.10.6 / decision 26):
                the department knows who left, so the whole offboarding sequence
                belongs to it rather than half of it being a ticket to IT. */}
            {homeErase && (
              <button className="danger-btn" onClick={() => setConfirmClean(true)}>
                <Icon name="trash" /> {tr("admin.clean_home")}
              </button>
            )}
            {homeBackups && backups && backups.count > 0 && (
              <button className="danger-btn" disabled={busy} onClick={() => void openDeleteBackups()}>
                <Icon name="trash" /> {tCount("admin.delete_backups", backups.count)}
              </button>
            )}
            {member.status !== "removed" ? (
              <button className="danger-btn" disabled={busy} onClick={() => setConfirmRemove(true)}>
                <Icon name="close" /> {tr("admin.remove_member")}
              </button>
            ) : (
              <>
                {/* has_workspace is absent from an older CP: unknown offers both, since Destroy is
                    a no-op without a row and the delete is refused with a clear 409 with one. */}
                {member.has_workspace !== false && (
                  <button className="danger-btn" disabled={busy} onClick={() => setConfirmDestroy(true)}>
                    <Icon name="trash" /> {tr("admin.destroy_ws")}
                  </button>
                )}
                {member.has_workspace !== true && (
                  <button className="danger-btn" disabled={busy} onClick={() => setConfirmPurgeRow(true)}>
                    <Icon name="trash" /> {tr("admin.delete_member_row")}
                  </button>
                )}
              </>
            )}
          </div>
          {!homeErase && <p className="muted">{tr("admin.clean_home_unavailable")}</p>}
        </div>
      </section>

      {confirmStop && (
        <ConfirmDialog
          title={tr("admin.stop_ws_title", { key })}
          confirmLabel={tr("admin.stop_confirm")}
          busy={busy}
          onCancel={() => setConfirmStop(false)}
          onConfirm={stop}
        >
          <p>{tr(running ? "admin.stop_body" : "admin.stop_body_starting", { slug })}</p>
          {agentSilent && <p className="muted">{tr("admin.stop_body_silent")}</p>}
        </ConfirmDialog>
      )}
      {confirmRotate && (
        <ConfirmDialog
          title={tr("admin.rotate_git_title", { key })}
          confirmLabel={tr("admin.rotate_git_confirm")}
          busy={busy}
          onCancel={() => setConfirmRotate(false)}
          onConfirm={rotateGitToken}
        >
          <p>{tr("admin.rotate_git_body")}</p>
          <p className="muted">{tr("admin.rotate_git_breaks")}</p>
        </ConfirmDialog>
      )}
      {confirmClean && (
        <ConfirmDialog
          title={tr("admin.clean_title", { key })}
          confirmLabel={tr("admin.clean_confirm")}
          busy={busy}
          onCancel={() => setConfirmClean(false)}
          onConfirm={cleanHome}
        >
          <p>{tr("admin.clean_body")}</p>
          <p className="muted">{tr("admin.clean_keep")}</p>
          <p className="muted">{tr("admin.clean_delete")}</p>
          {homeBackups && backups && backups.count > 0 && (
            <p className="muted">{tCount("admin.clean_backups_stay", backups.count)}</p>
          )}
        </ConfirmDialog>
      )}
      {confirmDeleteBackups && backups && (
        <ConfirmDialog
          title={tr("admin.delete_backups_title", { key })}
          confirmLabel={tr("admin.delete_backups_confirm")}
          busy={busy}
          onCancel={() => setConfirmDeleteBackups(false)}
          onConfirm={deleteBackups}
        >
          <p>
            {tCount("admin.delete_backups_body", backups.count, {
              newest: backups.newest ? fmtDateTime(backups.newest, DATETIME_FULL) : "—",
            })}
          </p>
          {/* Deleting the copies does not stop the schedule: while the home exists, the next
              backup takes a new copy of it. The offboarding order puts Clean home first. */}
          {backups.home_exists && <p className="muted">{tr("admin.delete_backups_home_remains")}</p>}
        </ConfirmDialog>
      )}
      {confirmRemove && (
        <ConfirmDialog
          title={tr("admin.remove_title", { key, slug })}
          confirmLabel={tr("admin.remove_confirm")}
          busy={busy}
          onCancel={() => setConfirmRemove(false)}
          onConfirm={removeMember}
        >
          <p>{tr("admin.remove_body", { slug })}</p>
          <p className="muted">{tr("admin.remove_keeps")}</p>
          <p className="muted">{tr("admin.remove_undo")}</p>
          <label className="purge-opt">
            <input type="checkbox" checked={purge} onChange={(e) => setPurge(e.target.checked)} />
            <span>{tr("admin.remove_purge")}</span>
          </label>
          {purge && <p className="warn-text">{tr("admin.remove_purge_warn")}</p>}
        </ConfirmDialog>
      )}
      {confirmDestroy && (
        <ConfirmDialog
          title={tr("admin.destroy_title", { key })}
          confirmLabel={tr("admin.destroy_confirm")}
          busy={busy}
          onCancel={() => setConfirmDestroy(false)}
          onConfirm={destroyWorkspace}
        >
          <p>{tr("admin.destroy_body")}</p>
          <p className="warn-text">{tr("admin.destroy_locks")}</p>
          <p className="muted">{tr("admin.destroy_efs")}</p>
        </ConfirmDialog>
      )}
      {confirmPurgeRow && (
        <ConfirmDialog
          title={tr("admin.delete_member_row_title", { key })}
          confirmLabel={tr("admin.delete_member_row_confirm")}
          busy={busy}
          onCancel={() => setConfirmPurgeRow(false)}
          onConfirm={deleteMemberRow}
        >
          <p>{tr("admin.delete_member_row_body")}</p>
          <p className="warn-text">{tr("admin.delete_member_row_gone")}</p>
          <p className="muted">{tr("admin.delete_member_row_kept")}</p>
        </ConfirmDialog>
      )}
      {confirmGrant && (
        <ConfirmDialog
          title={tr("admin.grant_title", { key, slug })}
          confirmLabel={tr("admin.grant_confirm")}
          danger={false}
          busy={busy}
          onCancel={() => setConfirmGrant(false)}
          onConfirm={() => setRoleTo("tenant_admin")}
        >
          <p>{tr("admin.grant_body_1")}<b>{slug}</b>{tr("admin.grant_body_2")}</p>
          <p className="muted">{tr("admin.grant_note")}</p>
        </ConfirmDialog>
      )}
    </div>
  );
}

// HomeResizeNote — what the last save did to the home that already exists.
//
// It exists because the disk field is the only one on that form whose save reaches a
// resource outside the database, and the five things that can come back are not
// derivable from the numbers on screen. In particular "the setting is stored but the
// disk did not change" is a real, correct and non-obvious outcome in two of them — a
// shrink, which EBS cannot do at all, and a member with no home yet — and silence there
// is what makes an admin believe the disk grew.
//
// Switch on the outcome, never on from/to: `same` and `no_home` both show two equal or
// missing numbers, and they call for opposite sentences.
function HomeResizeNote({ resize }: { resize: HomeResize | null }) {
  const tr = useT();
  if (!resize) return null;
  const from = String(resize.from_gib ?? 0);
  const to = String(resize.to_gib ?? 0);
  switch (resize.outcome) {
    case "growing":
      return <p className="admin-hint admin-hint--ok">{tr("admin.home_resize_growing", { from, to })}</p>;
    case "shrink":
      return <p className="admin-hint admin-hint--warn">{tr("admin.home_resize_shrink", { from, to })}</p>;
    case "no_home":
      return <p className="admin-hint">{tr("admin.home_resize_no_home", { to })}</p>;
    case "failed":
      return <p className="admin-hint admin-hint--warn">{tr("admin.home_resize_failed", { detail: resize.detail ?? "" })}</p>;
    default:
      // `same` — saving this form for any other reason lands here every time, so it says
      // nothing at all rather than reporting a non-event.
      return null;
  }
}

// One resource tile: label, big value, sub-line, and a fill bar tinted by level.
function ResTile({
  label,
  value,
  sub,
  ratio,
  warn,
  crit,
}: {
  label: string;
  value: string;
  sub: string;
  ratio: number | null;
  warn: number;
  crit: number;
}) {
  const level = ratio == null ? 0 : ratio >= crit ? 2 : ratio >= warn ? 1 : 0;
  const cls = "res-tile" + (level === 2 ? " res-tile--crit" : level === 1 ? " res-tile--warn" : "");
  return (
    <div className={cls}>
      <div className="rt-label">{label}</div>
      <div className="rt-value">{value}</div>
      <div className="rt-sub muted">{sub}</div>
      {ratio != null && (
        <div className="rt-bar">
          <div className="rt-fill" style={{ width: Math.min(100, Math.round(ratio * 100)) + "%" }} />
        </div>
      )}
    </div>
  );
}
