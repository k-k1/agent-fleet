// profiles.go — the two optional capabilities every adapter answers for itself:
// what the three size axes MEAN here, and whether there is an AWS bill to show at all.
//
// Both used to live next to the CP's handlers, with methods hung on the adapter types
// from the outside. That stopped being possible when the adapters moved into this
// package — Go will not let another package define methods on these types — so the
// declarations came with them. The CP keeps the HTTP handlers, and the cost half's optional
// interface and fallback (control-plane/cost_profile.go).
package runtime

import "strings"

// Values for WorkspaceSizing.MemMeaning / DiskMeaning. Kept as short strings rather
// than booleans because there are three disk answers, not two, and a boolean pair
// would have to be re-read every time a fourth runtime appears.
const (
	MemMeaningLimit = "limit" // a cap: docker --memory, Fargate task size
	MemMeaningSlot  = "slot"  // a requirement: pick the smallest box that holds it

	DiskMeaningWork  = "work"  // working disk, wiped when the workspace stops (Fargate)
	DiskMeaningHome  = "home"  // the persistent home volume itself (ecs-ec2)
	DiskMeaningQuota = "quota" // a reported number only; nothing enforces it (docker/native)
)

// WorkspaceSizing is the runtime's answer to "what do these three axes do here".
type WorkspaceSizing struct {
	Runtime string `json:"runtime"`
	// CPUEffective is false when the CPU axis is stored but never reaches the
	// backend. A field that does nothing is worse than a missing field, so the
	// Console hides it rather than showing it greyed out.
	CPUEffective bool   `json:"cpu_effective"`
	MemMeaning   string `json:"mem_meaning"`
	DiskMeaning  string `json:"disk_meaning"`
	// DiskDefaultGB is what 0 on the disk axis actually gives (0 = "the backend's own
	// default", which is all docker/native can say).
	DiskDefaultGB int `json:"disk_default_gb"`
	// DiskGrowOnly: raising the number grows the EXISTING disk, lowering it reaches
	// only the next one that gets created. True on ecs-ec2, where the axis is a
	// persistent EBS volume: EBS grows online and cannot shrink at all, so the two
	// directions of one input do genuinely different things and the screen has to say
	// which is which before the admin types.
	//
	// It replaced DiskCreateOnly (`disk_create_only`), which said the value was read
	// at creation and never again. That was true of the adapter, not of EBS, and it
	// left a member's "please make my home bigger" with no answer but destroy-and-
	// recreate. See ResizeHome and ADR 0045's addendum.
	DiskGrowOnly bool `json:"disk_grow_only"`
	// Slots is the ladder a memory request lands on, ascending. Only ecs-ec2 has one;
	// everywhere else it is absent and the Console shows no box.
	//
	// ⚠️ With more than one class (below) this is the DEFAULT class's ladder. It stays
	// because a Console built before classes existed reads it, and because the common
	// deployment has exactly one class — SlotClasses then holds the same rungs once.
	Slots []WorkspaceSlot `json:"slots,omitempty"`
	// SlotClasses are the machine classes this deployment offers (docs/log/70 §70.4).
	// Absent when the deployment declared a single unnamed ladder, which is what every
	// existing AF_ECS_EC2_SLOT_TYPES value parses to — so a one-class deployment shows
	// no picker rather than a picker with one entry.
	SlotClasses []WorkspaceSlotClass `json:"slot_classes,omitempty"`
	// DefaultSlotClass is the id a member with no per-user and no per-tenant value
	// lands on.
	DefaultSlotClass string `json:"default_slot_class,omitempty"`
}

// SizingProfiler is the optional RuntimeFactory capability. An adapter that has nothing special to
// say does not implement it.
type SizingProfiler interface {
	SizingProfile() WorkspaceSizing
}

// SizingOf is what the size axes mean on the runtime f builds: its own answer, or the docker
// description for an adapter that declares none.
func SizingOf(f RuntimeFactory) WorkspaceSizing {
	if p, ok := f.(SizingProfiler); ok {
		return p.SizingProfile()
	}
	return WorkspaceSizing{
		Runtime: "local", CPUEffective: true,
		MemMeaning: MemMeaningLimit, DiskMeaning: DiskMeaningQuota,
	}
}

// WorkspaceSlotClass is one declared machine class: a display name, a CPU
// architecture and its own ladder.
//
// Label is the operator's words, not a generated one. The Console shows THIS, and
// `m7g.xlarge` only as the "you land on" detail — a tenant admin is choosing
// a label like "low cost (Arm)", not an EC2 instance family (docs/log/70 §70.10).
type WorkspaceSlotClass struct {
	ID    string          `json:"id"`
	Label string          `json:"label"`
	Arch  string          `json:"arch"` // x86_64 | arm64
	Slots []WorkspaceSlot `json:"slots"`
}

// WorkspaceSlot is one rung of the ladder. VCPU is 0 when the operator did not
// declare it (AF_ECS_EC2_SLOT_TYPES accepts type:memMiB and type:memMiB:vcpu) — the
// Console then simply does not print a vCPU count rather than guessing one.
type WorkspaceSlot struct {
	InstanceType string `json:"instance_type"`
	MemMiB       int64  `json:"mem_mib"`
	VCPU         int    `json:"vcpu,omitempty"`
	// UsableMemMiB is what the WORKSPACE gets, as opposed to what the box has: the
	// rung less the reserve held back for the box's own daemons (ADR 0045 decision 28).
	//
	// It exists because the two stopped being the same number. While the container was
	// uncapped, "8 GiB" described both the machine and the workspace and one figure was
	// honest; now the workspace's limit is lower, and printing only the box would tell
	// a member they have memory the cgroup will not give them. Omitted (0) when the
	// deployment runs uncapped, which is the one case where the box IS the answer.
	UsableMemMiB int64 `json:"usable_mem_mib,omitempty"`
}

// SizingProfile — docker: --memory and --cpus are real caps; the disk number is the
// display-only quota it has always been (nothing enforces it on a shared host).
func (f *dockerFactory) SizingProfile() WorkspaceSizing {
	return WorkspaceSizing{
		Runtime: "local", CPUEffective: true,
		MemMeaning: MemMeaningLimit, DiskMeaning: DiskMeaningQuota,
	}
}

// SizingProfile — native: containerless, so nothing is enforced at all (there is no
// cgroup to put a limit in). Reported honestly rather than pretending docker.
func (f *nativeFactory) SizingProfile() WorkspaceSizing {
	return WorkspaceSizing{
		Runtime: "native", CPUEffective: false,
		MemMeaning: MemMeaningLimit, DiskMeaning: DiskMeaningQuota,
	}
}

// SizingProfile — Fargate: all three axes reach the task definition, and the disk is
// the ephemeral working disk (free up to 20 GiB, wiped on stop).
func (f *ecsFactory) SizingProfile() WorkspaceSizing {
	def := f.cfg.diskGiB
	if def == 0 {
		def = 20 // Fargate's free default when the field is left out
	}
	return WorkspaceSizing{
		Runtime: "ecs", CPUEffective: true,
		MemMeaning: MemMeaningLimit, DiskMeaning: DiskMeaningWork,
		DiskDefaultGB: def,
	}
}

// SizingProfile — the EC2 slot pool. Memory picks a box, CPU is not used, and the
// disk number is the persistent home's EBS size, honoured only at creation.
func (f *ecsEC2Factory) SizingProfile() WorkspaceSizing {
	rungs := func(slots []ec2Slot) []WorkspaceSlot {
		out := make([]WorkspaceSlot, 0, len(slots))
		for _, s := range slots {
			out = append(out, WorkspaceSlot{
				InstanceType: s.instanceType, MemMiB: s.memMiB, VCPU: s.vcpu,
				UsableMemMiB: f.pool.workspaceMemCapMiB(s.memMiB),
			})
		}
		return out
	}
	p := WorkspaceSizing{
		Runtime: "ecs-ec2", CPUEffective: false,
		MemMeaning: MemMeaningSlot, DiskMeaning: DiskMeaningHome,
		DiskDefaultGB: int(f.pool.homeGiB), DiskGrowOnly: true,
		DefaultSlotClass: f.pool.defaultClass,
		Slots:            rungs(f.pool.classFor(f.pool.defaultClass).slots),
	}
	// A single unnamed ladder is reported the way it always was — no class list, so
	// the Console shows the memory chips and no picker. Offering a picker with one
	// entry would be a new question with only one possible answer (docs/log/70 §70.10).
	if len(f.pool.classes) > 1 {
		for _, c := range f.pool.classes {
			p.SlotClasses = append(p.SlotClasses, WorkspaceSlotClass{
				ID: c.id, Label: c.label, Arch: c.arch, Slots: rungs(c.slots),
			})
		}
	}
	return p
}

// --- machine --------------------------------------------------------------------

// WorkspaceMachine is what a workspace WILL RUN ON according to this deployment's
// configuration: the box its stored memory request and class resolve to.
//
// It is deliberately the DECLARED half only. What the container is running on right now
// is measured from inside it (workspace/agent/internal/resources), and the two can
// legitimately disagree — a size or class change applies at the next start, so a
// workspace keeps its old box until then. The Console shows both when they differ, which
// is only possible while they stay separate answers.
//
// Only the EC2 slot pool implements it. Everywhere else there is no box to name: the
// memory number is a cap on a machine the member does not have to themselves, and a
// runtime with nothing to say should not be made to say something (the same rule
// SizingProfile follows).
type WorkspaceMachine struct {
	InstanceType string `json:"instance_type,omitempty"`
	Arch         string `json:"arch,omitempty"`
	// VCPU is the rung's DECLARED vCPU count (0 = the operator did not declare one, so
	// nothing is shown rather than a guess — see WorkspaceSlot.VCPU).
	VCPU int `json:"vcpu,omitempty"`
	// BurstBaselinePct is the rung's DECLARED burst baseline as a percent of the whole box's CPU
	// (0 = not declared). The usage history counts minutes above it only where it is declared.
	BurstBaselinePct int `json:"burst_baseline_pct,omitempty"`
	// SlotMemMiB is the box's memory, MemCapMiB the share the workspace container is
	// actually given (0 = uncapped, where the box IS the answer).
	SlotMemMiB int64 `json:"slot_mem_mib,omitempty"`
	MemCapMiB  int64 `json:"mem_cap_mib,omitempty"`
	HomeGiB    int32 `json:"home_gib,omitempty"`
	// ClassID / ClassLabel name the machine class. Both are empty on a deployment that
	// declared a single unnamed ladder — there is no class to speak of, and printing the
	// synthetic id would put a word on screen the operator never chose.
	ClassID    string `json:"class_id,omitempty"`
	ClassLabel string `json:"class_label,omitempty"`
	// Dedicated: this box belongs to one member (ADR 0045 decision 8). It is what
	// permits the Console to show the HOST's RAM and core count as "your machine" —
	// on a shared host those are other people's numbers, so the CP drops them.
	Dedicated bool `json:"dedicated"`
}

// MachineProfiler is the optional Runtime capability, probed the way BootPhase() is. Only
// the EC2 slot pool implements it; a runtime with no box to name declares nothing rather
// than describing itself as if it had one.
type MachineProfiler interface {
	MachineProfile() WorkspaceMachine
}

// MachineProfile — the EC2 slot pool: the rung this workspace's memory request lands on
// within its class.
func (e *ecsEC2Runtime) MachineProfile() WorkspaceMachine {
	m := WorkspaceMachine{
		InstanceType:     e.instanceType,
		Arch:             e.arch,
		VCPU:             e.slotVCPU,
		BurstBaselinePct: e.slotBaseline,
		SlotMemMiB:       e.slotMemMiB,
		MemCapMiB:        e.memCapMiB,
		HomeGiB:          e.homeGiB,
		Dedicated:        true,
	}
	// Named only where the operator declared more than one class, for the same reason
	// SizingProfile omits SlotClasses there: a single unnamed ladder has no class name.
	if len(e.pool.classes) > 1 {
		m.ClassID, m.ClassLabel = e.classID, e.classLabel
	}
	return m
}

// --- growing a home ---------------------------------------------------------------

// HomeResize is what happened when an admin's stored disk request was pushed at the
// home that already exists — the third optional capability, probed like the two above.
//
// It reports rather than fails, because every outcome below is a legitimate end state
// of a save that has ALREADY been written: the quota row is the admin's intent and is
// kept whatever the volume can do with it today. The Console turns Outcome into a
// sentence; the caller must never build one from the numbers, since "50 → 50" and
// "there is no volume yet" both show two equal numbers and mean different things.
type HomeResize struct {
	// Outcome is one of the HomeResize* constants. "" = the runtime has no home to
	// grow (every runtime but ecs-ec2), and the Console then says nothing at all.
	Outcome string `json:"outcome,omitempty"`
	FromGiB int32  `json:"from_gib,omitempty"`
	ToGiB   int32  `json:"to_gib,omitempty"`
	// Detail carries the AWS refusal verbatim on HomeResizeFailed. Not translated and
	// not parsed: the two failures that actually happen (the 6-hour cooldown between
	// modifications of one volume, and a service quota) are only distinguishable by
	// their message, so swallowing it would leave an admin with "it did not work".
	Detail string `json:"detail,omitempty"`
}

const (
	// HomeResizeGrowing — ModifyVolume was accepted. The VOLUME is bigger from that
	// moment; the filesystem follows a few seconds later (xfs_growfs on the slot, or
	// the next af-mount when the home is not attached to one).
	HomeResizeGrowing = "growing"
	// HomeResizeSame — the volume is already that size. The ordinary result of saving
	// this form for any other reason, so it must not read as an error.
	HomeResizeSame = "same"
	// HomeResizeShrink — the request is SMALLER than the volume. EBS cannot shrink,
	// full stop; the number is still stored and reaches the next home created for this
	// member (after a destroy), which is the only place it can mean anything.
	HomeResizeShrink = "shrink"
	// HomeResizeNoHome — the member has no home volume yet, so the stored number will
	// simply be the size it is created at. Not a failure and not a no-op.
	HomeResizeNoHome = "no_home"
	// HomeResizeFailed — AWS refused. The quota row is written and the admin can
	// press save again later; Detail says why.
	HomeResizeFailed = "failed"
)

// ReportOnSave reports whether a quota save should surface this result. A shrink is
// news only when this save changed the stored disk number: the volume stays larger than
// the setting for as long as the member keeps it, so repeating the warning on every
// unrelated save (slot class, memory, a disk of 0 meaning "default") tells an admin they
// asked for a smaller disk when they did not. Every other outcome is reported as before.
func (h HomeResize) ReportOnSave(diskChanged bool) bool {
	if h.Outcome == "" {
		return false
	}
	return h.Outcome != HomeResizeShrink || diskChanged
}

// --- cost -----------------------------------------------------------------------

// CostProfile is the runtime's answer to "is there money to show here, and what does it
// cover". Everything in it is a claim the Console is allowed to print.
type CostProfile struct {
	Runtime string `json:"runtime"`
	// Available is the whole gate: false = no cost surface anywhere in the UI.
	Available bool `json:"available"`
	// Attributable lists what actually carries `af-membership`, so the Console can name
	// what a member's number covers instead of implying it covers everything. Measured
	// on the reference deployment: what CAN be attributed is about a fifth of the bill
	// (docs/log/67 §67.3), and the rest is shared — never divided (ADR 0048 decision 4).
	Attributable []string `json:"attributable,omitempty"`
	// Shared lists the big cost centres that belong to nobody. Shown only to a
	// super_admin, but declared here so the member-facing hint can say what is EXCLUDED
	// without the Console hard-coding a list of AWS service names.
	Shared []string `json:"shared,omitempty"`
	// Verified is false where the tagging exists in code but has never been observed on
	// a real deployment (Fargate). A number nobody has ever seen arrive should not be
	// presented with the same confidence as one that has.
	Verified bool `json:"verified"`
}

// cost centre labels. Kept as stable identifiers rather than prose so the Console can
// translate them; the Console owns the wording in both languages.
const (
	costCentreSlotHours   = "slot_hours"   // EC2 instance-hours while a home is attached
	costCentreHomeVolume  = "home_volume"  // the member's persistent EBS home
	costCentreSnapshots   = "snapshots"    // hibernation + backup snapshots of that home
	costCentreTaskCompute = "task_compute" // Fargate task vCPU/GB-hours
	costCentreScratch     = "scratch"      // ECS-managed EBS working disk

	costCentreNAT      = "nat"       // the single biggest shared line, and untaggable
	costCentreDNS      = "dns"       // Route53 hosted zone + queries
	costCentreLB       = "lb"        // ALB
	costCentreDB       = "db"        // RDS
	costCentreEFS      = "efs"       // billed per filesystem, so it cannot be split
	costCentreIdlePool = "idle_pool" // warm slots nobody is holding
	costCentreCP       = "cp"        // the control plane's own task
	costCentreTax      = "tax"
	// No engine / tts centre here on purpose. CostProfile is static per runtime, but
	// whether a deployment HAS an inference or speech engine is a stack it may or may not
	// have adopted (acrt runs 50-tts and not 60-engines). The shared card names those from
	// the data instead — a role with no spend simply has no row (ADR 0048 decision 15).
)

// CostRoleGroup buckets an `af-role` tag value into the four things the shared bill is
// actually made of (ADR 0048 decision 15). The Cost Explorer poller groups the shared
// bucket by this key; this is what turns a list of tag values into an answer.
//
// It lives here, next to the role constants themselves, so that adding a role and
// forgetting to place it is a one-file mistake rather than a two-package one. The engine
// and TTS values are the exception — they are written by CloudFormation
// (`60-engines.yaml`, `50-tts.yaml`), not by this package — so they are matched as
// literals and the prefix rule covers a third engine role arriving without a code change.
//
// An unrecognised role deliberately becomes CostRoleGroupOther rather than being folded
// into the platform residual: a new tag value showing up as "other" is a question, while
// the same money quietly joining NAT and RDS is not.
func CostRoleGroup(role string) string {
	switch role {
	case "":
		// No af-role at all: NAT, ALB, RDS, Route53, tax. Not a gap — these cannot carry
		// one (a NAT gateway's bytes do not know who asked for them).
		return CostRoleGroupPlatform
	case ttsEngineRole:
		return CostRoleGroupTTS
	case egressGatewayRole, egressArchiveRole:
		// Base infrastructure with a tag of its own: shown as its own row, grouped with the
		// NAT / ALB / RDS residual rather than as "other" (a value this build does not know).
		return CostRoleGroupPlatform
	case ec2RoleHome, ec2RoleSlot, ec2RoleBackup, ec2RoleQuarantined,
		EC2RoleGolden, EC2RoleGoldenCandidate, EC2RoleGoldenRejected:
		// Workspace infrastructure that no member is holding right now: unclaimed warm
		// slots, the golden snapshot, orphaned homes and backups. Everything claimed
		// carries af-membership and is answered by the per-member view instead.
		return CostRoleGroupPool
	}
	if strings.HasPrefix(role, engineRolePrefix) {
		return CostRoleGroupEngine
	}
	return CostRoleGroupOther
}

// The groups CostRoleGroup returns. Identifiers, not prose: the Console translates them.
const (
	CostRoleGroupEngine   = "engine"   // engine-llm / engine-image / engine-models / engine-logs
	CostRoleGroupTTS      = "tts"      // tts-engine
	CostRoleGroupPool     = "pool"     // workspace resources nobody is holding
	CostRoleGroupPlatform = "platform" // no af-role (NAT, ALB, RDS, DNS, tax), or egress-gateway / egress-archive
	CostRoleGroupOther    = "other"    // a tag value this build does not know
)

const (
	// engineRolePrefix is what 60-engines.yaml stamps on every billed resource of the
	// inference stack: the capacity providers, the services, the model bucket and the
	// log group.
	engineRolePrefix = "engine-"
	// ttsEngineRole is 50-tts.yaml's, and it is NOT `engine-tts` — renaming it now would
	// split its history in the bill, where the old value keeps the spend it already has.
	ttsEngineRole = "tts-engine"
	// The egress gateway's instance, volume, interface and address (00-network.yaml), and the
	// egress archive bucket (10-data.yaml). Written by CloudFormation, like the engine roles.
	egressGatewayRole = "egress-gateway"
	egressArchiveRole = "egress-archive"
)

// CostProfile — docker: the operator's own hardware. There is no invoice to read.
func (f *dockerFactory) CostProfile() CostProfile { return CostProfile{Runtime: "local"} }

// CostProfile — native: same, containerless.
func (f *nativeFactory) CostProfile() CostProfile { return CostProfile{Runtime: "native"} }

// CostProfile — Fargate. The task is the billed unit and it now inherits af-membership
// from its service, but this has never run against real Fargate: the deployment this
// was developed on is ecs-ec2 (ADR 0048 decision 9). Reported as unverified rather than
// quietly claimed.
func (f *ecsFactory) CostProfile() CostProfile {
	return CostProfile{
		Runtime: "ecs", Available: true, Verified: false,
		Attributable: []string{costCentreTaskCompute, costCentreScratch},
		Shared: []string{costCentreNAT, costCentreDNS, costCentreLB, costCentreDB,
			costCentreEFS, costCentreCP, costCentreTax},
	}
}

// CostProfile — the EC2 slot pool, the one that has been measured end to end. A slot is
// used by exactly one person while their home is attached (ADR 0045 decision 8), which is
// what makes instance-hours attributable at all; an unclaimed warm slot is shared, and
// showing that is the point rather than a caveat (it is the price of the pool size).
func (f *ecsEC2Factory) CostProfile() CostProfile {
	return CostProfile{
		Runtime: "ecs-ec2", Available: true, Verified: true,
		Attributable: []string{costCentreSlotHours, costCentreHomeVolume, costCentreSnapshots},
		Shared: []string{costCentreNAT, costCentreDNS, costCentreLB, costCentreDB,
			costCentreEFS, costCentreIdlePool, costCentreCP, costCentreTax},
	}
}
