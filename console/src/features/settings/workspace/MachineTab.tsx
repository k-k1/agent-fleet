import { useEffect, useState } from "react";
import { deleteCleanupLeftover, getCleanupLeftovers, getCleanupUsage, getWorkspaceMachine } from "./workspaceApi.ts";
import { Button } from "../../../ui/Button.tsx";
import { ConfirmDialog } from "../../../ui/ConfirmDialog.tsx";
import { humanSize } from "../../../lib/filemeta.ts";
import { useSettingsUI } from "../store.ts";
import { useSessionUI } from "../../sessions/ui.ts";
import { useWorkspaceStore } from "../../../core/store/workspace.ts";
import { OnOff, Row } from "../parts/controls.tsx";
import { setSetting, useSettings } from "../../../lib/settings.ts";
import { PlaceLine, type Place } from "./machinePlace.tsx";
import { emptyToolCache, loadToolCaches, type ToolCacheRow } from "./toolCaches.ts";
import { BoostSection, useSizing } from "./BoostSection.tsx";
import { HomeBreakdownSection } from "./HomeBreakdownSection.tsx";
import { AfWorkAgeSection } from "./AfWorkAgeSection.tsx";
import { tMaybe, useT } from "../../../lib/i18n/index.ts";
import { fmtGiB } from "../../../lib/bytes.ts";
import { TrendChart } from "../../../ui/TrendChart.tsx";
import { useWsStatsSeries, type StatSample } from "../../../core/store/wsStatsFeed.ts";
import {
  machineArch,
  machineDisk,
  machineInstance,
  machineMemBox,
  machineMemLimit,
  machineNextStart,
  machineVCPU,
  type MachineValue,
  type WsMachine,
} from "../../../lib/machine.ts";

// MachineTab — what this workspace RUNS ON: instance type, architecture, vCPU, memory and
// the home volume. Read-only; the size and the class themselves are a tenant_admin setting.
//
// It exists because on `ecs-ec2` a member gets an EC2 box to themselves and had no way to
// see which one. That is not trivia: arm64 decides whether rtk is installed at all and
// which JDK gets downloaded, and the memory limit is the difference between a build that
// finishes and one the kernel kills.
//
// Every row states whether its value was measured or only configured, and the two are
// never blended — see lib/machine.ts for why.
// The usage chart's x-axis: it grows with the data rather than reserving the buffer's whole
// hour, so a tab opened a minute ago is a full chart instead of a line hugging the right edge.
const MIN_SPAN_MS = 2 * 60 * 1000;
const MAX_SPAN_MS = 60 * 60 * 1000;

export function MachineTab() {
  const tr = useT();
  const wsState = useWorkspaceStore((s) => s.state);
  const [d, setD] = useState<WsMachine | null>(null);
  const [err, setErr] = useState(false);

  // Re-read on every workspace state change: a Stop → Start is exactly when the configured
  // box becomes the running one, and a stale answer would keep showing a "changes at the
  // next start" note for a change that has already been applied.
  useEffect(() => {
    let cancelled = false;
    setErr(false);
    getWorkspaceMachine()
      .then((res) => {
        if (cancelled) return;
        if (!res || res.error) throw new Error("");
        setD(res);
      })
      .catch(() => !cancelled && setErr(true));
    return () => {
      cancelled = true;
    };
  }, [wsState]);

  if (err) return <p className="muted pad">{tr("machine.load_failed")}</p>;
  if (!d) return <p className="muted pad">{tr("common.loading")}</p>;
  return <MachineView d={d} />;
}

// Split from the fetch so the rendering can be exercised against a payload directly.
export function MachineView({ d }: { d: WsMachine }) {
  const tr = useT();
  const own = !!d.declared?.dedicated;
  const instance = machineInstance(d);
  const arch = machineArch(d);
  const vcpu = machineVCPU(d);
  const memLimit = machineMemLimit(d);
  const memBox = machineMemBox(d);
  const disk = machineDisk(d);
  const next = machineNextStart(d);
  const quota = d.measured?.cpu_quota;
  // The CP's own answer to "which box does the next start use, and why" — never recomputed here.
  const sizing = useSizing();

  const gib = (bytes: number) => fmtGiB(bytes) + " GiB";
  // The source marker qualifies the number rather than judging it: "configured" is the
  // right and only possible answer while the workspace is stopped.
  const src = (v: MachineValue<unknown>) => (
    <span className={"mv-src" + (v.measured ? "" : " is-declared")}>
      {tr(v.measured ? "machine.src_measured" : "machine.src_declared")}
    </span>
  );

  return (
    <div className="display-settings">
      <section className="ds-group">
        <h4 className="ds-title">{tr("machine.title")}</h4>
        {!d.running && <p className="muted ds-note">{tr("machine.stopped_note")}</p>}
        {instance.value && (
          <Row label={tr("machine.instance_type")}>
            <span className="mv-val">
              {instance.value}
              {d.declared?.class_label && <span className="mv-class">{d.declared.class_label}</span>}
              {src(instance)}
            </span>
          </Row>
        )}
        {arch.value && (
          <Row label={tr("machine.arch")}>
            <span className="mv-val">
              <code>{arch.value}</code>
              {src(arch)}
            </span>
          </Row>
        )}
        {vcpu.value > 0 && (
          <Row label={tr("machine.vcpu")}>
            <span className="mv-val">
              {quota ? tr("machine.vcpu_quota", { n: String(vcpu.value), q: String(quota) }) : String(vcpu.value)}
              {src(vcpu)}
            </span>
          </Row>
        )}
        {/* An uncapped workspace has no cgroup limit at all, and there the box IS the
            answer — so the row falls back to the box rather than disappearing. */}
        {(memLimit.value > 0 || memBox.value > 0) && (
          <Row label={tr("machine.memory")}>
            <span className="mv-val">
              {memLimit.value > 0 && memBox.value > 0 && memBox.value !== memLimit.value
                ? tr("machine.mem_of_box", { n: gib(memLimit.value), box: gib(memBox.value) })
                : gib(memLimit.value || memBox.value)}
              {src(memLimit.value > 0 ? memLimit : memBox)}
            </span>
          </Row>
        )}
        {disk.value > 0 && (
          <Row label={tr(own || !disk.measured ? "machine.home_disk" : "machine.home_disk_fs")}>
            <span className="mv-val">
              {gib(disk.value)}
              {src(disk)}
            </span>
          </Row>
        )}
        {next.changed && (
          <p className="muted ds-note mv-drift">
            {next.box ? tr("machine.next_start_box", { type: next.box }) : tr("machine.next_start_size")}
          </p>
        )}
        <p className="muted ds-note">{own ? tr("machine.note_own_box") : tr("machine.note_shared_host")}</p>
        <p className="muted ds-note">{tr("machine.note_who_changes")}</p>
      </section>
      <BoostSection sizing={sizing} />
      {d.running && (
        <UsageSection memMax={memLimit.value} vcpu={vcpu.value} own={own} boostable={!!sizing.d?.boost?.available} />
      )}
      {d.running && <HomeBreakdownSection own={own} />}
      {d.running && <DiskSection />}
      {d.running && <ToolCacheSection />}
      {d.running && <LeftoverSection />}
    </div>
  );
}

// UsageSection — how much of the machine above is being used, as a moving chart.
//
// The ceilings come from the rows above rather than from the series: memory is drawn against
// THIS workspace's limit and CPU against its core count, so "70% of what?" is answered on the
// same screen. That is the reason these charts belong here and not only in the WS bar, where
// a 28px sparkline has no room to say what it is a fraction of.
//
// The samples come from wsStatsFeed, which keeps its own clock — see that module for why the
// push stream alone cannot produce a moving chart.
function UsageSection({ memMax, vcpu, own, boostable }: { memMax: number; vcpu: number; own: boolean; boostable: boolean }) {
  const tr = useT();
  const samples = useWsStatsSeries();
  const last = samples[samples.length - 1];
  // The window grows with the data up to the buffer's hour, so the chart is full from the
  // first minute instead of a line hugging the right edge of an empty hour.
  const spanMs = Math.min(MAX_SPAN_MS, Math.max(MIN_SPAN_MS, samples.length ? Date.now() - samples[0].t : 0));
  const memCeil = last?.memMax || memMax;
  const cpuCeil = vcpu > 0 ? vcpu * 100 : undefined;
  const oom = samples.some((s) => s.oom);

  if (!samples.length || !last) return null;
  const memPct = memCeil && last.memUsed != null ? (last.memUsed / memCeil) * 100 : null;
  const diskPct = last.diskTotal && last.diskUsed != null ? (last.diskUsed / last.diskTotal) * 100 : null;
  const lvl = (pct: number | null, warn: number, crit: number) =>
    pct == null ? "" : pct >= crit ? " mu-crit" : pct >= warn ? " mu-warn" : "";

  return (
    <section className="ds-group">
      <h4 className="ds-title">
        {tr("machine.usage_title")}
        <span className="mu-span">{tr("machine.usage_window", { n: String(Math.round(spanMs / 60000)) })}</span>
      </h4>
      {oom && <p className="mu-oom">{tr("machine.usage_oom")}</p>}
      <div className={"mu-chart" + lvl(memPct, 75, 90)}>
        <div className="mu-head">
          <span className="mu-k">{tr("machine.memory")}</span>
          <span className="mu-v">
            {last.memUsed != null
              ? tr("machine.usage_of", {
                  used: fmtGiB(last.memUsed) + " GiB",
                  total: memCeil ? fmtGiB(memCeil) + " GiB" : "?",
                  pct: memPct != null ? String(Math.round(memPct)) : "–",
                })
              : "–"}
          </span>
        </div>
        <TrendChart points={samples.map((s) => ({ t: s.t, v: s.memUsed }))} max={memCeil || undefined} spanMs={spanMs} />
      </div>
      <div className={"mu-chart" + lvl(last.cpu, 60, 90)}>
        <div className="mu-head">
          <span className="mu-k">{tr("machine.vcpu")}</span>
          <span className="mu-v">
            {last.cpu != null
              ? cpuCeil
                ? tr("machine.usage_cpu_of", { pct: String(Math.round(last.cpu)), max: String(cpuCeil) })
                : `${Math.round(last.cpu)}%`
              : "–"}
          </span>
        </div>
        <TrendChart points={samples.map((s) => ({ t: s.t, v: s.cpu }))} max={cpuCeil} spanMs={spanMs} />
      </div>
      <PressureChart samples={samples} spanMs={spanMs} boostable={boostable} />
      {/* Disk is a level, not a rate: it moves in steps over hours, so a trend line of it
          says nothing a bar does not.
          The figure is a statfs of the filesystem home sits on. Only on a box of one's own is
          that one's own disk; elsewhere it is the whole host (or the shared EFS), so it is
          labelled as such and never tinted — a warning colour would say "you did this" about
          a number other people fill. */}
      {diskPct != null && last.diskUsed != null && last.diskTotal != null && (
        <div className={"mu-chart" + (own ? lvl(diskPct, 80, 92) : "")}>
          <div className="mu-head">
            <span className="mu-k">{tr(own ? "machine.home_disk" : "machine.home_disk_fs")}</span>
            <span className="mu-v">
              {tr("machine.usage_of", {
                used: fmtGiB(last.diskUsed) + " GiB",
                total: fmtGiB(last.diskTotal) + " GiB",
                pct: String(Math.round(diskPct)),
              })}
            </span>
          </div>
          <div className="mu-bar">
            <span style={{ width: `${Math.min(100, diskPct)}%` }} />
          </div>
        </div>
      )}
      <p className="muted ds-note">{tr("machine.usage_note")}</p>
    </section>
  );
}

/** Provisional, like every ADR 0120 threshold: the `some` avg10 percentage from which the
 *  pressure line suggests a boost. */
const PRESSURE_BOOST_HINT_SOME10 = 20;

// PressureChart — memory pressure (PSI) beside the Agent's own latency. Measurement only: no
// threshold tints it, because the thresholds are exactly what the data is being collected to fix
// (ADR 0120). An Agent that cannot measure it says so instead of drawing a calm line.
function PressureChart({ samples, spanMs, boostable }: { samples: StatSample[]; spanMs: number; boostable: boolean }) {
  const tr = useT();
  const last = samples[samples.length - 1]?.memPressure;
  if (!last) return null; // an Agent from before the axis: nothing to say
  const peak = Math.max(0, ...samples.map((s) => s.memPressure?.some10 ?? 0));
  return (
    <div className="mu-chart">
      <div className="mu-head">
        <span className="mu-k">{tr("machine.pressure")}</span>
        <span className="mu-v">
          {last.available && last.some10 != null && last.full10 != null
            ? tr("machine.pressure_of", {
                some: String(Math.round(last.some10)),
                full: String(Math.round(last.full10)),
                lat: last.latencyMs != null ? String(Math.round(last.latencyMs)) : "–",
              })
            : tr("machine.pressure_unavailable")}
        </span>
      </div>
      {last.available && (
        <TrendChart
          points={samples.map((s) => ({ t: s.t, v: s.memPressure?.available ? s.memPressure.some10 : null }))}
          max={Math.max(10, peak)}
          spanMs={spanMs}
        />
      )}
      <p className="muted ds-note">{tr("machine.pressure_note")}</p>
      {/* ADR 0139 decision 5: where the warning of ADR 0120 will sit, the notice offers the boost
          next to "close a session". That warning is not built yet (ADR 0120 phase 0 is measure
          only), so this line stands in for it with a provisional level. */}
      {boostable && last.available && (last.some10 ?? 0) >= PRESSURE_BOOST_HINT_SOME10 && (
        <p className="ds-note boost-hint">{tr("boost.pressure_hint")}</p>
      )}
    </div>
  );
}

// The /cleanup/usage answer (workspace/agent/cleanup_cache.go).
export interface CleanupUsage {
  cache?: { bytes: number; files: number; parts?: ({ name: string; bytes: number; files: number } & Place)[] } & Place;
  orphans?: { ok: boolean; bytes: number; files: number; dirs: number; unjudged?: number };
  /** oldest = YYYY-MM-DD of the oldest archive; nothing in the trash expires on its own. */
  trash?: { bytes: number; archives: number; oldest?: string } & Place;
  truncated?: boolean;
}

/** Cache parts that hold pictures, so "open in the gallery" means something. */
const IMAGE_PARTS = new Set(["generated", "thumbs", "codex-view-image", "pasted", "memo-images"]);

// DiskSection — what Agent Fleet itself has piled up on the disk, and the way to the
// cleanup that gives it back.
//
// Not the home disk figure above: that is the whole filesystem, and outside a dedicated box
// mostly other people's. A cleanup button next to it would promise to move a number it
// barely touches. These rows are exactly what the cleanup modal can reclaim (the cache of
// deleted sessions, the trash) plus what ages out on its own (generated images, thumbnails),
// so the button and the numbers answer the same question.
//
// Measured on demand by the Agent (a du), held there for 30 seconds — never on the 4-second
// stats path.
function DiskSection() {
  const tr = useT();
  const [u, setU] = useState<CleanupUsage | null>(null);
  const [err, setErr] = useState(false);
  const closeSettingsThen = useSettingsUI((s) => s.closeSettingsThen);
  const openCleanup = useSessionUI((s) => s.openCleanup);

  useEffect(() => {
    let cancelled = false;
    getCleanupUsage()
      .then((res) => {
        if (cancelled) return;
        // An Agent older than the endpoint answers with an error or without the fields.
        if (!res || res.error || !res.cache) throw new Error("");
        setU(res);
      })
      .catch(() => !cancelled && setErr(true));
    return () => {
      cancelled = true;
    };
  }, []);

  // The cleanup modal is another modal: close this one first rather than stack two.
  const open = () => closeSettingsThen(() => openCleanup());

  const partLabel = (name: string) =>
    name ? (tMaybe("machine.disk_part_" + name.replace(/-/g, "_")) ?? name) : tr("machine.disk_part_other");

  return (
    <section className="ds-group" data-settings-item="machine.trash">
      <h4 className="ds-title">{tr("machine.disk_title")}</h4>
      {err ? (
        <p className="muted ds-note">{tr("machine.disk_failed")}</p>
      ) : !u || !u.cache ? (
        <p className="muted ds-note">{tr("common.loading")}</p>
      ) : (
        <>
          <Row label={tr("machine.disk_cache")}>
            <span className="mv-val mv-size">{humanSize(u.cache.bytes)}</span>
            <PlaceLine place={u.cache} />
          </Row>
          {(u.cache.parts || [])
            .filter((p) => p.bytes > 0)
            .map((p) => (
              <Row key={p.name || "-"} label={<span className="mv-sub">{partLabel(p.name)}</span>}>
                <span className="mv-val mv-size">{humanSize(p.bytes)}</span>
                {/* The unnamed part is the loose files at the cache root: its place is the root,
                    already on the line above. */}
                {p.name && <PlaceLine place={p} gallery={IMAGE_PARTS.has(p.name)} />}
              </Row>
            ))}
          <Row label={tr("machine.disk_orphans")}>
            <span className="mv-val">
              {u.orphans?.ok ? humanSize(u.orphans.bytes) : tr("machine.disk_orphans_unknown")}
            </span>
          </Row>
          {u.trash && (
            <Row label={tr("machine.disk_trash")}>
              <span className="mv-val">
                {tr("machine.disk_trash_of", { size: humanSize(u.trash.bytes), count: u.trash.archives })}
                {u.trash.oldest ? tr("machine.disk_trash_oldest", { date: u.trash.oldest }) : ""}
              </span>
              <PlaceLine place={u.trash} />
            </Row>
          )}
          <div className="mv-actions">
            <Button small icon="trash" onClick={open}>
              {tr("machine.disk_open_cleanup")}
            </Button>
          </div>
          {u.truncated && <p className="muted ds-note">{tr("machine.disk_truncated")}</p>}
          {/* Its own note: not "too many files" — the session folders were not judged at all
              because the session store is missing, so the figure above is the chats' only. */}
          {!!u.orphans?.unjudged && <p className="muted ds-note">{tr("machine.disk_orphans_unjudged")}</p>}
          <p className="muted ds-note">{tr("machine.disk_note")}</p>
        </>
      )}
    </section>
  );
}

// ToolCacheSection — the go / npm / npx / uv / pip / Maven / Gradle caches in home, and emptying one (docs/log/116).
//
// Not part of DiskSection: those rows are Agent Fleet's own and are walked when the tab
// opens. These run to hundreds of thousands of files, so they are measured only on a press.
// Nothing here runs on a timer — neither Go nor npm can evict by age, so emptying means all
// of it, and when to pay the slower next build is the person's call.
function ToolCacheSection() {
  const tr = useT();
  const s = useSettings();
  // The outcome of the last "empty", said under the rows it changed.
  const [msg, setMsg] = useState("");
  const [rows, setRows] = useState<ToolCacheRow[] | null>(null);
  const [truncated, setTruncated] = useState(false);
  const [measuring, setMeasuring] = useState(false);
  const [err, setErr] = useState(false);
  const [confirm, setConfirm] = useState<ToolCacheRow | null>(null);
  const [busy, setBusy] = useState(false);

  const measure = async () => {
    setMeasuring(true);
    setErr(false);
    try {
      // An Agent older than the endpoint answers with an error, which loadToolCaches throws.
      const res = await loadToolCaches();
      setRows(res.caches);
      setTruncated(res.truncated);
    } catch {
      setErr(true);
    } finally {
      setMeasuring(false);
    }
  };

  const empty = async (row: ToolCacheRow) => {
    setBusy(true);
    try {
      const res = await emptyToolCache(row.name);
      if (res?.error?.code === "cache_in_use") setMsg(tr("machine.tool_in_use", { name: row.name }));
      else if (res?.error) setMsg(tr("machine.tool_empty_failed", { name: row.name }) + (res.error.message ?? res.error.code));
      else setMsg(tr("machine.tool_emptied", { name: row.name, size: humanSize(res?.bytes ?? row.bytes) }));
    } finally {
      setBusy(false);
      setConfirm(null);
    }
    await measure();
  };

  return (
    <section className="ds-group" data-settings-item="machine.tool-caches">
      <h4 className="ds-title">{tr("machine.tool_title")}</h4>
      {err && <p className="muted ds-note">{tr("machine.tool_failed")}</p>}
      {rows && rows.length === 0 && <p className="muted ds-note">{tr("machine.tool_none")}</p>}
      {rows?.map((r) => (
        <Row key={r.name} label={r.name}>
          <span className="mv-val mv-size">{humanSize(r.bytes)}</span>
          <PlaceLine place={r} />
          {r.busy?.length ? (
            <span className="muted">{tr("machine.tool_busy", { pids: r.busy.join(", ") })}</span>
          ) : r.skipped ? (
            <span className="muted">{tr("machine.tool_skipped", { why: r.skipped })}</span>
          ) : (
            r.bytes > 0 && (
              <Button small icon="trash" onClick={() => setConfirm(r)}>
                {tr("machine.tool_empty")}
              </Button>
            )
          )}
        </Row>
      ))}
      <div className="mv-actions">
        <Button small icon="refresh" onClick={measure} disabled={measuring}>
          {measuring ? tr("machine.tool_measuring") : tr("machine.tool_measure")}
        </Button>
      </div>
      {msg && <p className="ds-note">{msg}</p>}
      {truncated && <p className="muted ds-note">{tr("machine.disk_truncated")}</p>}
      <p className="muted ds-note">{tr("machine.tool_note")}</p>
      <Row data-settings-item="machine.go-cache" label={tr("machine.go_trim_switch")}>
        <OnOff value={s.goCacheAutoTrim} onChange={(v) => setSetting("goCacheAutoTrim", v)} />
      </Row>
      <p className="muted ds-note">{tr("machine.go_trim_note")}</p>
      {confirm && (
        <ConfirmDialog
          title={tr("machine.tool_confirm_title", { name: confirm.name })}
          confirmLabel={tr("machine.tool_empty")}
          busy={busy}
          onConfirm={() => empty(confirm)}
          onCancel={() => setConfirm(null)}
        >
          <p>{tr("machine.tool_confirm_body", { size: humanSize(confirm.bytes) })}</p>
        </ConfirmDialog>
      )}
    </section>
  );
}

// The /cleanup/leftovers answer (workspace/agent/leftovers.go).
export interface LeftoverRow extends Place {
  kind: string;
  count: number;
  bytes: number;
  /** The Agent removes this kind only with confirm=1 (af-work-archived, #3299). */
  confirm?: boolean;
}

// A kind this Console has no label for (a newer Agent) shows by its name.
const leftoverLabel = (kind: string) => tMaybe("machine.left_kind_" + kind.replace(/-/g, "_")) ?? kind;

// LeftoverSection — throwaway chromium profiles, orphaned ~/.af-work folders and superseded
// node / kiro versions: things nothing reads again (#1038).
//
// Not part of ToolCacheSection on purpose: emptying a cache costs the next build, removing
// these costs nothing, and one warning over both would blur the two. The Agent already
// removes them at boot; this is for a workspace that runs for weeks without a restart, and
// it shows what a removal took. The delete runs the boot pass for one kind, so there is no
// confirmation — what it would keep (in use, changed within the hour) is judged there. The
// exception is a row marked `confirm` (archived sessions' folders inside their week): the
// Agent keeps those on its own, so removing them is a trade the member makes, and asks first.
function LeftoverSection() {
  const tr = useT();
  const [msg, setMsg] = useState("");
  const [rows, setRows] = useState<LeftoverRow[] | null>(null);
  const [hidden, setHidden] = useState(false);
  const [truncated, setTruncated] = useState(false);
  const [measuring, setMeasuring] = useState(false);
  const [err, setErr] = useState(false);
  const [busy, setBusy] = useState("");
  const [confirm, setConfirm] = useState<LeftoverRow | null>(null);

  const measure = async () => {
    setMeasuring(true);
    setErr(false);
    try {
      const res = await getCleanupLeftovers();
      if (!res || res.error || !Array.isArray(res.kinds)) throw new Error("");
      setHidden(!!res.unsupported);
      setRows(res.kinds);
      setTruncated(!!res.truncated);
    } catch {
      setErr(true);
    } finally {
      setMeasuring(false);
    }
  };

  const remove = async (row: LeftoverRow) => {
    const label = leftoverLabel(row.kind);
    setBusy(row.kind);
    try {
      const res = await deleteCleanupLeftover(row.kind, !!row.confirm);
      if (res?.error) setMsg(tr("machine.left_failed_delete", { name: label }) + (res.error.message ?? res.error.code));
      else {
        const done = tr("machine.left_deleted", { name: label, count: res?.count ?? 0, size: humanSize(res?.bytes ?? 0) });
        // Some went and some did not: say both, not a clean success.
        setMsg(res?.failed ? done + " " + tr("machine.left_partial") + res.failed : done);
      }
    } catch {
      setMsg(tr("machine.left_failed_delete", { name: label }));
    } finally {
      setBusy("");
      setConfirm(null);
    }
    // Whatever happened, the counts above are stale now.
    await measure();
  };

  // Outside a Workspace image the Agent does not touch home, so there is nothing to offer.
  if (hidden) return null;
  return (
    <section className="ds-group" data-settings-item="machine.leftovers">
      <h4 className="ds-title">{tr("machine.left_title")}</h4>
      {err && <p className="muted ds-note">{tr("machine.left_failed")}</p>}
      {rows?.map((r) => (
        <Row key={r.kind} label={leftoverLabel(r.kind)}>
          <span className="mv-val mv-size">
            {r.count > 0 ? tr("machine.left_count", { size: humanSize(r.bytes), count: r.count }) : tr("machine.left_zero")}
          </span>
          <PlaceLine place={r} />
          {r.count > 0 && (
            <Button small icon="trash" onClick={() => (r.confirm ? setConfirm(r) : remove(r))} disabled={!!busy}>
              {busy === r.kind ? tr("machine.left_deleting") : tr("machine.left_delete")}
            </Button>
          )}
        </Row>
      ))}
      <div className="mv-actions">
        <Button small icon="refresh" onClick={measure} disabled={measuring}>
          {measuring ? tr("machine.tool_measuring") : tr("machine.tool_measure")}
        </Button>
      </div>
      {msg && <p className="ds-note">{msg}</p>}
      {truncated && <p className="muted ds-note">{tr("machine.disk_truncated")}</p>}
      <p className="muted ds-note">{tr("machine.left_note")}</p>
      <AfWorkAgeSection />
      {confirm && (
        <ConfirmDialog
          title={tr("machine.left_confirm_title", { name: leftoverLabel(confirm.kind) })}
          confirmLabel={tr("machine.left_delete")}
          busy={busy === confirm.kind}
          onConfirm={() => remove(confirm)}
          onCancel={() => setConfirm(null)}
        >
          <p>
            {tMaybe("machine.left_confirm_body_" + confirm.kind.replace(/-/g, "_"), {
              count: confirm.count,
              size: humanSize(confirm.bytes),
            }) ?? tr("machine.left_confirm_body", { count: confirm.count, size: humanSize(confirm.bytes) })}
          </p>
        </ConfirmDialog>
      )}
    </section>
  );
}
