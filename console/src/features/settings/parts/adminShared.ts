// What the pages of the Tenant and the Deployment scope both need, and nothing else.
//
// useAdminPages (deployment admin) and useTenantPages (tenant admin) read the same CP admin API, so
// the API shapes (Tenant / Member) and the way their numbers are rendered (GiB, %) have to
// exist once: copied into two places, they drift the moment only one of them is fixed.
//
// No permission decisions belong here — only the tools that put what the server holds on screen.
import { fmtGiB } from "../../../lib/bytes.ts";
import type { MsgKey } from "../../../lib/i18n/index.ts";

// Admin API shapes (only the fields the UI reads; server responses may carry more).
export interface Tenant {
  slug: string;
  name: string;
  users?: number;
  running?: number;
  max_workspaces?: number;
  max_sessions?: number;
  memo_run_limit?: number;
  max_git_repos?: number;
  max_lfs_bytes?: number;
  max_workspace_mem?: number; // per-workspace RAM cap in bytes (0 = no tenant cap)
  session_idle_timeout?: string;
  ws_idle_timeout?: string;
  image_refresh_quiet?: string;
  /** Start a member's stopped workspace when they sign in (#2031); members can opt out. */
  autostart_on_signin?: boolean;
  /** tier1 timeout used only while waiting on a human decision (docs/log/75).
   *  Empty = follow session_idle_timeout. */
  interaction_idle_timeout?: string;
  /** How long one stretch of background work may hold the Workspace awake (#2338).
   *  Empty = deploy default (2h), "0" = unbounded. */
  background_hold_max?: string;
  // How long a home may sit unopened before it is put away as a snapshot (ecs-ec2 only;
  // "" = deploy default, "0" = never). ADR 0045 decision 13-2.
  home_hibernate_after?: string;
  // How often to keep a copy of a home outside its AZ — the tenant's RPO (ecs-ec2 only;
  // "" = deploy default, "0" = no backups). ADR 0045 decision 17.
  home_backup_every?: string;
  allow_agent_self_update?: boolean;
  // Whether this tenant's tenant_admins may take models into the engine catalogue
  // (ADR 0072 open question 11). The catalogue itself stays one per deployment — this only
  // says who may add to it, and every tenant sees every id either way.
  allow_engine_ingest?: boolean;
  // Whether this tenant may USE the deployment's self-hosted engines at all (ADR 0084
  // decision 7) — the cost decision, as opposed to allow_engine_ingest above (who may add to
  // the catalogue). super_admin only: absent from a tenant_admin's own row. The server
  // resolves its stored nil ("nobody has said") to true before sending, so undefined here only
  // means "not loaded yet" — never treat it as denied.
  allow_engine_llm?: boolean;
  allow_engine_image?: boolean;
  terminal_history_retention_days?: number;
  pat_max_days?: number;
  // Per-tenant login rules, stored as CSV (docs/log/61 §61.9.7).
  allowed_providers?: string;
  auto_join_domains?: string;
  allowed_domains?: string;
  // Providers that are accepted but not offered on that tenant's login screen
  // (docs/log/61 §61.15.9).
  hidden_providers?: string;
}

export interface Member {
  user_key: string;
  email?: string;
  role: string;
  super_admin?: boolean;
  state?: string;
  /** Whether a workspaces row exists, apart from the live `state` (which is "none" for a
   *  surviving row on some runtimes). Absent from an older CP. */
  has_workspace?: boolean;
  max_sessions?: number | null;
  memo_run_limit?: number;
  memo_run_limit_default?: number;
  memo_run_limit_effective?: number;
  mem_limit?: number | null; // per-workspace RAM cap in bytes (0/undefined = unset)
  cpu_limit?: number | null; // per-workspace CPU cap in Fargate units, 1024 = 1 vCPU (0/undefined = unset)
  disk_gb?: number | null; // per-workspace working disk in GiB (0/undefined = unset → 20 GiB free default)
  /** Which KIND of machine the workspace lands on, as a deployment-declared class id
   *  ("" / undefined = the tenant default). Not a size — mem_limit still picks the
   *  rung within the class (docs/log/70). */
  slot_class?: string | null;
  /** The class the member's next start actually lands on: the stored value, else the
   *  tenant default, else the deployment default (the CP's resolveSlotClass). "" / absent
   *  when the deployment declares no classes. What the roster draws — the stored
   *  slot_class alone cannot say which box a member who follows the tenant default gets. */
  slot_class_effective?: string | null;
  /** What "" (follow the tenant default) resolves to for this member, whatever is stored. */
  slot_class_default?: string | null;
  /** The box the next start lands on with any boost laid over the stored choice, as the CP
   *  resolved it (ADR 0139). The roster draws THIS; the stored mem_limit alone no longer says. */
  next_start?: { slot_class: string; mem_mib: number; source: "stored" | "boost" | "auto"; until?: string };
  /** "active" | "removed". A removed member is off the roster and can no longer
   *  sign in, but stays on THIS list so the rest of the offboarding sequence
   *  (stop workspace → clean home) is still reachable (docs/log/61 §61.10.6). */
  status?: string;
  /** The auto-stop outlook (docs/log/75 P4): what the reaper last observed, present only on a
   *  running Workspace. The screen must not recompute it — a locally derived answer drifts
   *  from what the reaper actually sees (presence, pins, background work), and the screen
   *  people open to find out why a workspace will not stop would then give a different one. */
  idle?: MemberIdle;
  /** Why the Control Plane itself stopped the workspace (#1384), present only while it is
   *  still down after that stop. The member got a notification; this is the admin's only
   *  view of it short of the CP log. */
  auto_stop?: MemberAutoStop;
  /** The CP's session mirror for this workspace (#2388): live = sessions the Agent reported
   *  alive at the last refresh (0 while stopped), total = every mirrored session. observed_at is
   *  when the mirror was last written, absent when it holds no rows. A DB read, not an Agent
   *  call, so it can be minutes old. Absent from an older CP and for a member with no workspace. */
  sessions?: { live: number; total: number; observed_at?: string };
  /** workspaces.last_active_at (RFC 3339), absent when never set. */
  last_active_at?: string;
  /** The last home-disk reading the usage sampler took (#2388): used bytes, total bytes when the
   *  reading has a denominator (absent for a deployment with no disk quota), and when it was
   *  taken. Absent where nothing is measured (Fargate's working disk) and before the first
   *  sample. A stopped workspace keeps its last reading, so observed_at is its age. */
  disk?: { used: number; total?: number; observed_at?: string };
  /** The CLIs whose install failed at the workspace's last start, tool to reason (no_space,
   *  network, checksum, other). Absent when none failed or the Agent did not say, which is
   *  never a failure. Taken with the disk reading, so a stopped card keeps the last start's. */
  boot_failed?: Record<string, string>;
}

/** GET …/members auto_stop (store.WorkspaceAutoStop). kind is "start-deadline" (phase: the last
 *  boot phase before the stop, raw, worded through startDeadlineBody), "agent-silent" (limit_minutes:
 *  how long the Agent had been silent) or "home-wipe-failed"
 *  (phase: why a background Recreate / Clean home left the workspace stopped). */
export interface MemberAutoStop {
  kind: string;
  phase: string;
  limit_minutes: number;
  stopped_at: string;
}

export interface MemberIdle {
  /** Whether tier2 (stopping the Workspace) is enabled for this tenant. false means the
   *  feature is switched off, not "nothing scheduled" — the two must stay distinguishable
   *  from a misconfiguration. */
  enabled: boolean;
  /** When it would stop if the current observation holds (RFC3339). Meaningful only while
   *  holders is empty. */
  stopAt?: string;
  /** What is holding it open. Empty = nothing is, and the countdown to stopAt is running. */
  holders?: Array<{
    kind: string;
    session?: string;
    until?: string;
    /** kind "working": when the session's busy state began (approximate), and when the hold
     *  stops counting if nothing moves. lapseAt is absent for an Agent that reports no progress.
     *  kind "background": since / lapseAt likewise, lapseAt absent when the bound is off. */
    since?: string;
    lapseAt?: string;
  }>;
  /** When it was observed. It is one sweep interval stale, and is shown so nobody asserts
   *  anything to the second. */
  observedAt: string;
}

/** What the three size axes MEAN on this deployment's runtime
 *  (GET /api/admin/workspace-sizing, ADR 0045 decision 21).
 *
 *  The stored shape is the same everywhere — three independent numbers — but what a
 *  stored number BECOMES is not. On the EC2 slot pool the CPU axis never reaches the
 *  backend, memory picks a box instead of capping one, and the disk number sizes the
 *  PERSISTENT home. The UI reads this instead of describing every deployment as if it
 *  were Fargate, which is what it used to do (docs/log/64 §64.27). */
export interface WsSizing {
  runtime: string;
  cpu_effective: boolean;
  /** "limit" = a cap (docker/Fargate) · "slot" = a requirement that picks a box. */
  mem_meaning: "limit" | "slot";
  /** "work" = wiped on stop · "home" = the persistent home · "quota" = display only. */
  disk_meaning: "work" | "home" | "quota";
  disk_default_gb?: number;
  /** Raising the number grows the disk that ALREADY EXISTS; lowering it reaches only the
   *  next one created. True on ecs-ec2, where the axis is a persistent EBS volume — EBS
   *  grows online and cannot shrink — so the two directions of one input do different
   *  things and the field has to say so before anything is typed. */
  disk_grow_only?: boolean;
  /** The DEFAULT class's ladder when there is more than one class. */
  slots?: WsSlot[];
  /** The machine classes this deployment offers. Absent on a deployment that declared
   *  a single unnamed ladder — a picker with one entry is a question with one possible
   *  answer, so there is no picker at all (docs/log/70 §70.10). */
  slot_classes?: WsSlotClass[];
  default_slot_class?: string;
}

/** What a save DID to the home that already exists (the `home_resize` half of
 *  PUT /api/admin/user-limits, ADR 0045's addendum). Absent on every runtime with no
 *  persistent home to grow, and then nothing is said at all.
 *
 *  Read the outcome, never the numbers: "50 → 50" is what both "already that size" and
 *  "there is no volume yet" look like, and they call for opposite sentences. */
export interface HomeResize {
  outcome: "growing" | "same" | "shrink" | "no_home" | "failed";
  from_gib?: number;
  to_gib?: number;
  /** AWS's refusal verbatim, on "failed" only. Not translated: the two that happen in
   *  practice (the 6-hour cooldown, a service quota) are only tellable apart by it. */
  detail?: string;
}

/** One declared machine class: the operator's own label, a CPU architecture and its own ladder.
 *  The label leads wherever a class is named, because it carries what the operator wants an admin
 *  to weigh ("low cost (Arm)"); the instance type is the secondary text. */
export interface WsSlotClass {
  id: string;
  label: string;
  arch: string;
  slots: WsSlot[];
}

export interface WsSlot {
  instance_type: string;
  mem_mib: number;
  /** 0 or absent when the operator did not declare it — then no vCPU count is shown. */
  vcpu?: number;
  /** What the WORKSPACE gets, as opposed to what the box has: the rung less the reserve
   *  held back for the box's own daemons (ADR 0045 decision 28). Absent on a deployment that
   *  runs uncapped — there the box IS the answer and one number is honest. */
  usable_mem_mib?: number;
}

/** The runtime's own answer, used while the profile is still loading. It matches the
 *  docker/Fargate description the UI has always shown, so nothing flickers into view. */
export const WS_SIZING_FALLBACK: WsSizing = {
  runtime: "",
  cpu_effective: true,
  mem_meaning: "limit",
  disk_meaning: "work",
};

/** How much memory a rung is worth SAYING. Two numbers exist once the workspace is
 *  capped — the machine's and the cgroup's — and the one a member can spend is the
 *  cgroup's, so that leads and the box follows in parentheses. While a deployment runs
 *  uncapped they are the same number and only one is printed. */
export function slotMemLabel(tr: (k: MsgKey, v?: Record<string, string>) => string, s: WsSlot): string {
  const usable = s.usable_mem_mib ?? 0;
  if (!usable || usable === s.mem_mib) return fmtGbHint(s.mem_mib);
  return tr("admin.ws_slot_usable", { n: fmtGbHint(usable), box: fmtGbHint(s.mem_mib) });
}

/** The slot a memory request (in MiB) lands on: the smallest rung that holds it, and
 *  the top rung when nothing does — the same rule as the CP's slotTypeFor, including
 *  0 landing on the SMALLEST slot (on Fargate/docker 0 means the deployment default
 *  instead, which is why the caller must not reuse this for those runtimes). */
export function slotFor(slots: WsSlot[] | undefined, memMib: number): WsSlot | null {
  if (!slots || slots.length === 0) return null;
  return slots.find((s) => memMib <= s.mem_mib) ?? slots[slots.length - 1];
}

/** The ladder a class id lands on: its own rungs, or the profile's default ladder when
 *  the deployment has no classes (or the id names one it no longer declares — the CP
 *  falls back the same way, so the screen must not promise a class that will not be
 *  used). */
export function ladderFor(sizing: WsSizing, classID: string): WsSlot[] | undefined {
  const cs = sizing.slot_classes;
  if (!cs || cs.length === 0) return sizing.slots;
  const want = classID || sizing.default_slot_class || cs[0].id;
  return (cs.find((c) => c.id === want) ?? cs.find((c) => c.id === sizing.default_slot_class) ?? cs[0]).slots;
}

/** The class id a member's box is drawn from: the CP's effective answer when it sent one,
 *  else the stored value. "" falls through to the deployment default inside ladderFor. */
export const memberClassID = (m: Pick<Member, "slot_class" | "slot_class_effective">): string =>
  m.slot_class_effective || m.slot_class || "";

/** The workspace sizes offered as named choices. The three axes are stored as
 *  independent numbers (ADR 0044 decision 1); these presets exist only so an admin picks
 *  from combinations Fargate actually accepts instead of discovering the matrix by
 *  trial and error. cpu is in Fargate units (1024 = 1 vCPU), mem in MiB, disk in GiB.
 *  Every pair here is a measured-valid Fargate size (docs/log/63 §63.2). */
export const WS_SIZE_PRESETS = [
  { id: "s", label: "S", cpu: 1024, mem: 2048, disk: 0 },
  { id: "m", label: "M", cpu: 1024, mem: 4096, disk: 0 },
  { id: "l", label: "L", cpu: 2048, mem: 8192, disk: 40 },
  { id: "xl", label: "XL", cpu: 4096, mem: 16384, disk: 80 },
  { id: "2xl", label: "2XL", cpu: 8192, mem: 32768, disk: 160 },
] as const;

// GiB with adaptive precision (shared fmtGiB) plus the "G" suffix of the admin pages.
export const fmtG = (b: number) => fmtGiB(b) + "G";
export const fmtPct = (n: number | null | undefined) => (n == null ? "–" : Math.round(n) + "%");
// MB → a "N GiB" hint for the memory input (whole number when clean, else 1 decimal).
export const fmtGbHint = (mb: number) => {
  const gb = mb / 1024;
  return (Number.isInteger(gb) ? String(gb) : gb.toFixed(1)) + " GiB";
};
