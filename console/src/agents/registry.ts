// Agent registry — the single source of truth for per-"agent kind" behavior.
//
// Historically the differences between claude / codex / opencode / shell / ssm
// were spread across ~15 `kind === "claude"` ternaries and switch chains
// (presentation, availability, launch params, capabilities). Adding a sixth kind
// meant editing every one. This registry collapses them into one descriptor per
// kind: presentation fields, an availability predicate, and a capability set the
// UI reads to decide which affordances to show. Adding an agent = adding one
// descriptor here — the rest of the app is capability-driven.
import type {
  ConnectionsStatus,
  SessionKind,
  SsmHost,
} from "../types/session.ts";
import { SESSION_KINDS } from "../types/session.ts";
import type { MsgKey } from "../lib/i18n/index.ts";
import { catalogHasKind, kindCatalogVersion, kindFacts } from "./kindCatalog.ts";

// Capability flags. The UI shows an affordance iff the attached session's agent
// has the matching cap, so a new agent lights up the right controls by data alone.
export interface AgentCaps {
  chat: boolean; // shows the chat mirror (GET /messages, POST /input)
  headlessChat: boolean; // can back an assistant-chat conversation via a headless CLI (docs/log/19)
  transcript: boolean; // stopped session opens a read-only chat history
  canRemoveStoppedQueue: boolean; // stopped session keeps its durable queue editable
  model: boolean; // offers a model selector at launch
  effort: boolean; // offers a reasoning-effort selector when the chosen driver supports it
  tuiEffort: boolean; // the TUI launch command can pin effort (managed uses Driver capabilities)
  tuiStartMode: boolean; // the TUI launch command can start deterministically in plan/normal
  // shows the context-window token gauge. Declaration-only: nothing branches on it, because
  // ContextBar renders from the session's own context payload whatever the kind is. Keep it
  // anyway — guideTable.test.ts checks the guide's row against it, which is what caught the
  // lcpp column still saying "no gauge" after #829 built one (ADR 0093, corrected 2026-09-22).
  contextBar: boolean;
  imagePaste: boolean; // chat composer accepts pasted images (claude Read-tool flow)
  // composer offers the skill/command picker (GET /sessions/{name}/skills — docs/log/50).
  // Native listings: claude/codex/opencode scan filesystem conventions; cursor serves
  // the CLI-advertised ACP list. Every chat kind additionally gets "foreign" entries
  // (other conventions' SKILL.md, fired via prompt injection — docs/log/50 §8), which is
  // why kiro/copilot/agy are on too (foreign-only; no verified native mechanism).
  slashSkills: boolean;
  // …and NATIVE entries also show for MANAGED (paneless) sessions. Off for opencode:
  // its /commands are a TUI feature and firing them over the server API is unverified
  // (docs/log/50 §7) — foreign (injection) entries are exempt from this gate, being plain
  // prompts. cursor is verified (measured: ACP session/prompt "/cmd" fires);
  // codex "$skill" is a plain text mention, channel-agnostic by construction.
  slashSkillsManaged: boolean;
  planMode: boolean; // chat offers a plan-mode toggle (drives the TUI's mode-cycle key)
  // Launch offers the choice of skipping permission prompts (docs/log/76). What qualifies is not
  // that the flag can be dropped but that a pending approval can be answered from the Console;
  // turning prompts on for a kind that cannot answer them looks to the user like a silent hang.
  // Paired with Caps.PermissionChoice on the Go side, where the server refuses create by the
  // same rule (permission_choice_unsupported).
  permissionChoice: boolean;
  // the mirror offers a fork-from-here action on a past user turn — a new session carrying the
  // history up to just before it (docs/log/55). Needs the kind to send transcript anchors
  // (Turn.anchorId); the mirror also checks the turn itself (canBranchFrom).
  forkAt: boolean;
  // …and whether that needs a MANAGED session. True for the kinds whose only fork-point
  // API is the runtime's (opencode's serve fork, codex's thread/fork) — their CLI launch
  // command has no argument for it. False for claude, which has no managed driver at all
  // and cuts its own transcript instead: gating it on managed would hide the affordance
  // forever. The server enforces the same per-kind rule (agents.ErrForkAtRoute).
  forkAtManagedOnly: boolean;
  // offered as the agent of a SCHEDULED (unattended) run. The axis is not "can the scheduler
  // create a session of this kind" — it can, for every agent kind — but "has a scheduled run of
  // this kind been seen working end to end", which is the same claim the guide's "Scheduled
  // (unattended) runs" row makes (guide/ref/agents.md). lcpp and muse are the two agent kinds
  // that are off, and their rows in that table are `—` for exactly that reason.
  //
  // It is a cap rather than a list beside the picker because the list it replaced was hand-kept
  // and had already drifted: agy shipped scheduled runs and stayed out of the Console's picker
  // (ADR 0095 P2-13's closing note).
  scheduledRuns: boolean;
  ephemeral: boolean; // archiving deletes it (no keep) — shell / ssm
  // A Terminal slot's turn can outlive its pane (opencode's shared serve), so a stopped pane does
  // not prove the work ended and the Agent's bulk archive leaves it to the member (#5354).
  runsWithoutPane: boolean;
  runsInDir: boolean; // launches in a working dir (clone / dir source) — the agents
  launchableFromRepo: boolean; // offered in a repo row's launch menu (ssm is not)
  fixedAliveChip: boolean; // liveness shown as a fixed "running" chip (no state model) — shell
  namedByLabel: boolean; // display name comes from the session label (else repo@time) — non-shell
  // The launch model picker lists models the Agent serves live (GET /agents/{kind}/models)
  // rather than claude's fixed alias list.
  liveModels: boolean;
  // That live list has no "let the CLI pick" entry, so a launch must name a model (lcpp —
  // requiresConcreteModel in lib/agentModels.ts says why).
  concreteModel: boolean;
  // Has a tab in Settings > Skills. Only gates which remembered tab is restored before the
  // Agent's catalog loads; the tabs themselves are the kinds the Agent reports.
  skillsCatalog: boolean;
  // A member connects it with an account of their own, so a tenant may name it as the default
  // agent (ADR 0114 decision 8) and connecting it completes the first-run card. shell and ssm
  // need no connection and lcpp is governed by engine access.
  // control-plane/tenant_member_defaults.go accepts exactly these (memberDefaultAgents;
  // derivedKindLists.test.ts reads it).
  memberDefault: boolean;
  // A Terminal question is answered only by its id (/respond); one without an id is shown
  // read-only with the terminal hint, never driven by keys. opencode: its cards on the shared
  // serve carry a form id, and its TUI form is tabbed (not the one-page menu the Console's keys
  // drive) with no measured key sequence (questionKeys.ts).
  questionByIdOnly: boolean;
  // The CLI removes invisible characters (zero-width, bidi, BOM, controls but tab and LF, ...) from
  // a prompt before logging it, so the mirror's Pending echo has to match a copy without them
  // (samePromptIgnoringInvisible). Only claude does; for the others two prompts that differ only
  // there are two prompts.
  cleansInvisibleInput: boolean;
}

// A status chip for a session: codicon + label + color class (+ optional spinner).
export interface StateInfo {
  cls: string;
  icon: string;
  text: string;
  spin?: boolean;
  /** A shorter label for the narrow rail row, where the full text is the tooltip. Only the
   *  states whose text names both the run state and what is waiting ("waiting for input ·
   *  handoff pending") set it; everywhere else the row shows `text` as-is. */
  short?: string;
}

// Context passed to a kind's availability predicate.
export interface AvailCtx {
  conns?: ConnectionsStatus | null;
  ssmHostCount?: number;
}

export interface AgentDescriptor {
  id: SessionKind;
  // presentation
  // codicon name, or "brand:<key>" for the agent's own logo (lib/brandicons). The seven
  // CLIs all have one; shell / ssm are not products and keep a codicon.
  icon: string;
  label: string; // display word — the compact one, used by every chip/header (kindLabel)
  // Full product name for the roomy launch pickers ("start work" / "start") only.
  // Optional: falls back to `label` (kindDisplayName), so only kinds whose full name
  // differs from the compact label set it — claude "Claude Code", copilot "GitHub
  // Copilot". The tight chips (kt-full) always show `label`.
  displayName?: string;
  // Model routes (ADR 0128) whose models are this kind's ids under one prefix: on that route the
  // launch dialog offers only those ids, and without it it hides them. opencode: its
  // amazon-bedrock provider on the bedrock route.
  routeModelPrefix?: Record<string, string>;
  // The selected route has its own catalog and may return a credential binding.
  routeScopedModels?: boolean;
  // The connection whose `username` names the account this kind is signed in to, for a kind with no
  // login of its own. Unset: the kind's own connection names it, by `email`.
  accountFrom?: "github";
  // The route a create with no route selection runs on, for a kind whose CLI picks it the same
  // way every time (ADR 0138 D11b). Its available() checks that route's login alone, so the
  // launch menus judge such a kind on the catalogue's usable routes instead, and a launch with no
  // route is offered only while this one is allowed and held.
  noSelectionRoute?: string;
  assistantName: string; // how the agent signs its chat turns ("Claude" / "Codex" / …)
  short: string; // 2-char abbrev for tight headers (cc/cx/oc/sh/aw)
  cssClass: string; // .kind-<slug> color class slug
  // New Session dialog
  launchHintKey: MsgKey; // the seg-button sub-label (i18n key; resolved at render via t())
  // repo-launch session-name suffix (so a repo's shell/oc/cx sessions stay distinct)
  launchSuffix: string;
  // An empty launch effort follows Settings and is remembered as that choice.
  launchEffortUsesSettings?: boolean;
  // A launch left on Default inherits a model and reasoning level the CLI saved in its own user
  // config, which the Agent reports at GET /api/codex/launch-defaults. The launch dialog
  // names them before the launch.
  savedLaunchDefaults?: boolean;
  // the TUI key that cycles permission/collaboration mode (Shift+Tab for claude/codex,
  // Tab for opencode's agent cycle), sent by the chat's plan-mode toggle. "" when none.
  planCycleKey: string;
  // a slash command that deterministically ENTERS plan mode (claude "/plan"), sent as a
  // prompt when turning plan on — more reliable than cycling a 3-mode TUI. "" = use the
  // cycle key. Exiting plan still uses planCycleKey.
  planEnterCmd: string;
  // the agent's non-plan mode name, shown optimistically in the mode chip when leaving
  // plan (the real label follows from the next poll) and as the "normal" option in the
  // launch dialogs. claude "Bypass", codex "Default", opencode "Build". "" for agents
  // without a mode chip. For claude this names the state of a session launched with permission
  // prompts skipped, so never show it directly: pass it through nonPlanModeLabel() (docs/log/76).
  defaultModeLabel: string;
  // the head-of-input character that opens the skill picker while typing ("/" for
  // slash-command kinds, "$" for codex skill mentions). "" = the picker opens from
  // its button only (kinds whose entries are all injection prompts — no slash form).
  skillTrigger: string;
  // managed driver (docs/log/27 P2/P3): whether this kind defaults to a paneless session driven
  // by the shared runtime. Kinds with it true show the driver choice in the launch UI and
  // default to managed (§9.2 — Terminal (CLI) is the user's explicit memory trade-off).
  // Read from the kind catalog (managedDefault), not declared here; see kindCatalog.ts.
  readonly managedDriver: boolean;
  // Whether this kind can ever run in a Terminal (CLI) pane: false for a managed-only kind
  // (lcpp, muse; ADR 0093 decision 2 — no CLI program to put in a pane, BuildLaunch always errors).
  // Read by the driver toggle in LaunchModal and the driver-switch item in SessionMenu, so a
  // managed-only kind never offers a choice that can only fail. From the catalog (managedOnly).
  readonly terminalDriver?: boolean;
  // Approximate extra RSS of one Terminal (CLI) session over a managed one. The launch and
  // switch UI carry no per-kind branch and just show this measured value (docs/log/27 §12.2-9,
  // appendix B).
  tuiMemoryCost: string;
  // Default priority among the assistant-chat backends (caps.headlessChat), 1 first: the seed of
  // assistantAgentOrder / aiAssistOrder, which the Agent's chatx.DefaultHeadlessOrder also
  // follows. Every other kind list is in SESSION_KINDS order.
  assistantRank?: number;
  caps: AgentCaps;
  // whether this kind is currently launchable given connections / SSM hosts
  available(ctx: AvailCtx): boolean;
}

// Build a caps object with sane defaults so each descriptor only lists what's true.
function caps(overrides: Partial<AgentCaps>): AgentCaps {
  return {
    chat: false,
    headlessChat: false,
    transcript: false,
    canRemoveStoppedQueue: false,
    model: false,
    effort: false,
    tuiEffort: false,
    tuiStartMode: false,
    contextBar: false,
    imagePaste: false,
    slashSkills: false,
    slashSkillsManaged: false,
    planMode: false,
    permissionChoice: false,
    forkAt: false,
    forkAtManagedOnly: true,
    scheduledRuns: false,
    ephemeral: false,
    runsWithoutPane: false,
    runsInDir: false,
    launchableFromRepo: false,
    fixedAliveChip: false,
    namedByLabel: true,
    liveModels: false,
    concreteModel: false,
    skillsCatalog: false,
    memberDefault: false,
    questionByIdOnly: false,
    cleansInvisibleInput: false,
    ...overrides,
  };
}

const PRESENTATION: Record<SessionKind, Presentation> = {
  claude: {
    id: "claude",
    icon: "brand:claude",
    label: "Claude",
    displayName: "Claude Code",
    noSelectionRoute: "anthropic-subscription",
    assistantName: "Claude",
    short: "cc",
    cssClass: "claude",
    launchHintKey: "agent.launch_hint.claude",
    launchSuffix: "",
    planCycleKey: "BTab", // Shift+Tab cycles normal / auto-accept / plan (used to exit)
    planEnterCmd: "/plan", // claude has a direct command to enter plan mode
    defaultModeLabel: "Bypass",
    skillTrigger: "/",
    tuiMemoryCost: "",
    assistantRank: 1,
    caps: caps({
      skillsCatalog: true,
      memberDefault: true,
      scheduledRuns: true,
      cleansInvisibleInput: true,
      permissionChoice: true, // approvals are answerable: status-hook permission state + the mirror's permission card
      chat: true,
      headlessChat: true, // Phase A: claude -p backs assistant chat (docs/log/19)
      transcript: true,
      model: true,
      effort: true,
      tuiEffort: true, // claude --effort
      tuiStartMode: true, // --permission-mode plan / bypassPermissions
      contextBar: true,
      imagePaste: true,
      slashSkills: true,
      slashSkillsManaged: true,
      planMode: true,
      // Fork from a past turn (docs/log/55): claude alone has no usable official fork-point API
      // (`--resume-session-at` is print-mode only), so the Agent builds the fork by truncating
      // the transcript jsonl. The kind has no managed driver, hence managedOnly is false.
      forkAt: true,
      forkAtManagedOnly: false,
      runsInDir: true,
      launchableFromRepo: true,
    }),
    // Expired still counts as available: the launch menus gate on this, and /login in the pane
    // is a valid recovery. The setup card asks loginExpired() separately.
    available: (c) => !!c.conns?.claude?.connected,
  },
  codex: {
    id: "codex",
    icon: "brand:codex",
    label: "Codex",
    assistantName: "Codex",
    short: "cx",
    cssClass: "codex",
    launchHintKey: "agent.launch_hint.codex",
    launchSuffix: "-cx",
    launchEffortUsesSettings: true,
    savedLaunchDefaults: true,
    planCycleKey: "BTab", // Shift+Tab cycles the collaboration mode (used to exit plan)
    planEnterCmd: "/plan", // codex also has /plan ("switch to Plan mode")
    defaultModeLabel: "Default",
    skillTrigger: "$",
    // Chat mirror lit up (stage 1): turns come from codex's rollout JSONL, normalized by the
    // Agent's transcript() and windowed by the generic /messages handler. The context
    // gauge works — codex logs token counts too. Plan mode + inline request_user_input
    // questions are supported. headlessChat via `codex exec --json` (assistant chat /
    // title suggestion backend); fork via `codex fork <id>` (server ForkSource).
    // forkAt: forking from a past turn (docs/log/55) is the app-server's `thread/fork` with
    // lastTurnId (inclusive). Offered only for managed, since the CLI route has no way to pass
    // a fork point.
    // model: launch-time only, live catalog (api/agents/codex/models = `codex debug
    // models` under codex's own subscription auth) → `codex -m`.
    // imagePaste: upload + path-in-prompt (claude's flow); codex's view_image fires on
    // a plain path mention — live-verified for both the TUI and `codex exec`.
    tuiMemoryCost: "230MiB",
    assistantRank: 2,
    caps: caps({
      liveModels: true,
      skillsCatalog: true,
      memberDefault: true,
      scheduledRuns: true,
      chat: true,
      headlessChat: true,
      transcript: true,
      model: true,
      effort: true,
      tuiEffort: true, // -c model_reasoning_effort=…
      contextBar: true,
      imagePaste: true,
      slashSkills: true, // $CODEX_HOME/skills + .codex/skills — "$name" mention (docs/log/50 §7)
      slashSkillsManaged: true, // a text mention works on any channel
      planMode: true,
      forkAt: true,
      runsInDir: true,
      launchableFromRepo: true,
    }),
    available: (c) => !!c.conns?.codex?.connected,
  },
  cursor: {
    id: "cursor",
    icon: "brand:cursor",
    label: "Cursor",
    assistantName: "Cursor",
    short: "cu",
    cssClass: "cursor",
    launchHintKey: "agent.launch_hint.cursor",
    launchSuffix: "-cu",
    planCycleKey: "", // the TUI's Shift+Tab cycles 3 modes (agent/plan/ask) — no key-driven toggle
    planEnterCmd: "",
    defaultModeLabel: "Agent",
    skillTrigger: "/",
    // Cursor CLI (docs/log/40, ADR 0023). Managed is the default: the driver runs a per-session
    // child of `cursor-agent acp` (ACP JSON-RPC over stdio, Track A2). The TUI writes the same
    // Claude Code-compatible JSONL transcript, so mirror and state work on both drivers.
    // model: launch-time only (`cursor-agent models` is an account-linked live catalog ->
    // `--model`). Effort is folded into the model id itself, so no separate effort cap; ACP has
    // no per-session model argument and no change while running, so DynamicModel is false.
    // No fork (cursor's /fork is TUI-only). No contextBar (v1 does not put per-turn tokens in
    // the mirror — docs/log/40 Track D). imagePaste is off: ACP advertises image:true but v1
    // does not wire it, and an unverified cap is not declared (same rule as copilot).
    // Auth is a dedicated login flow (~/.config/cursor/auth.json; API-key registration is Track D).
    // A per-session child either way, so choosing Terminal (CLI) does not change the number of
    // resident processes (one cursor process per session) — no extra cost shown, as for copilot.
    tuiMemoryCost: "",
    assistantRank: 4,
    caps: caps({
      liveModels: true,
      memberDefault: true,
      scheduledRuns: true,
      permissionChoice: true, // approvals are answerable: ACP session/request_permission -> Interaction
      chat: true,
      headlessChat: true, // `cursor-agent -p --mode ask` backs assistant chat, read-only (docs/log/40 Track D)
      transcript: true,
      model: true,
      tuiStartMode: true, // --plan (start in plan mode)
      slashSkills: true, // the ACP-advertised list (builtin skill + global + project) is authoritative — docs/log/50 §7
      slashSkillsManaged: true, // measured: ACP session/prompt "/cmd" fires
      runsInDir: true,
      launchableFromRepo: true,
    }),
    // Hidden when the image lacks the CLI (supported === false) or cursor is not
    // signed in; an unfetched conns bag stays visible (same policy as agy/copilot).
    available: (c) => c.conns?.cursor?.supported !== false && !!c.conns?.cursor?.connected,
  },
  grok: {
    id: "grok",
    icon: "brand:grok",
    label: "Grok",
    displayName: "Grok Build",
    assistantName: "Grok",
    short: "gk",
    cssClass: "grok",
    launchHintKey: "agent.launch_hint.grok",
    launchSuffix: "-gk",
    planCycleKey: "",
    planEnterCmd: "",
    defaultModeLabel: "Default",
    skillTrigger: "/",
    tuiMemoryCost: "",
    caps: caps({
      liveModels: true,
      skillsCatalog: true,
      memberDefault: true,
      chat: true,
      transcript: true,
      model: true,
      tuiStartMode: true,
      slashSkills: true,
      runsInDir: true,
      launchableFromRepo: true,
    }),
    available: (c) => c.conns?.grok?.supported !== false && !!c.conns?.grok?.connected,
  },
  agy: {
    id: "agy",
    icon: "brand:antigravity",
    label: "Antigravity",
    assistantName: "Antigravity",
    short: "ag",
    cssClass: "agy",
    launchHintKey: "agent.launch_hint.agy",
    launchSuffix: "-ag",
    planCycleKey: "",
    planEnterCmd: "",
    defaultModeLabel: "",
    skillTrigger: "",
    // Antigravity CLI (docs/log/32, ADR 0008). v1.1.4 has no structured output, so
    // Terminal (CLI) is the only driver — no managed mode until agy grows an
    // event stream. The chat mirror works: the agent reads the per-conversation
    // brain/…/transcript_full.jsonl (written live) and normalizes it into
    // transcript() turns; input is pasted into the TUI like claude's mirror.
    // model: launch-time only, live catalog (api/agents/agy/models = `agy
    // models` display names) → `agy --model`; effort variants are baked into
    // the model names, so no separate effort cap. No fork, no plan hooks, no
    // context gauge (the transcript records no token counts).
    // imagePaste: upload + path-in-prompt (claude's and codex's way). agy reads an image from a
    // plain path mention alone — live-verified, OCR included for Japanese. Starter Quota =
    // experimental pool: the launch hint carries the experimental-quota tag, the WS bar
    // shows the quota gauge.
    // headlessChat: `agy -p` backs assistant-chat conversations (resume via
    // --conversation; plain-text output — no working steps, no context gauge).
    tuiMemoryCost: "",
    assistantRank: 5,
    caps: caps({
      liveModels: true,
      // the one kind whose scheduled runs shipped while the Console's hand-kept picker never
      // learned about them (ADR 0095 P2-13's closing note); see AgentCaps.scheduledRuns.
      scheduledRuns: true,
      permissionChoice: true, // approvals are answerable through pending.go's permission state
      chat: true,
      headlessChat: true,
      transcript: true,
      model: true,
      imagePaste: true,
      slashSkills: true, // foreign (injection) entries only — docs/log/50 §8
      slashSkillsManaged: true, // injection is a plain prompt (agy has no managed mode; stated anyway)
      runsInDir: true,
      launchableFromRepo: true,
      memberDefault: true,
    }),
    // Hidden on hosts that cannot run agy (supported === false — the RDRAND guard,
    // docs/log/32 Track B); an unfetched conns bag falls back to visible
    // (the rail treats null conns as show-all before the predicate runs).
    available: (c) => c.conns?.agy?.supported !== false && !!c.conns?.agy?.connected,
  },
  copilot: {
    id: "copilot",
    icon: "brand:copilot",
    label: "Copilot",
    displayName: "GitHub Copilot",
    assistantName: "Copilot",
    short: "cp",
    cssClass: "copilot",
    accountFrom: "github",
    launchHintKey: "agent.launch_hint.copilot",
    launchSuffix: "-cp",
    planCycleKey: "", // the TUI's Shift+Tab cycles 3 modes (including autopilot) — no key-driven toggle
    planEnterCmd: "",
    defaultModeLabel: "Default",
    skillTrigger: "",
    // GitHub Copilot CLI (docs/log/36). Managed is the default: the driver runs a per-session
    // child of `copilot --acp` (ACP JSON-RPC over stdio). The TUI writes the same events.jsonl,
    // so mirror and state share one implementation across both drivers.
    // model/effort: launch-time only (a plan-aware live catalog scraped from the TUI's /model
    // over the PTY -> `--model` / `--effort`; Free has Auto only, so only the default appears).
    // ACP has no dynamic change — while running, only the mode in the managed settings modal.
    // No fork (the CLI has no fork entry point). No contextBar (events.jsonl carries outTok only
    // and no context size). imagePaste is off in v1 because it is unmeasured: an unverified cap
    // is not declared. Auth rides on the GitHub connection and assumes a Copilot subscription.
    // A per-session child either way, so choosing Terminal (CLI) does not change the number of
    // resident processes (one copilot process per session) — no extra cost shown.
    tuiMemoryCost: "",
    caps: caps({
      liveModels: true,
      memberDefault: true,
      scheduledRuns: true,
      permissionChoice: true, // approvals are answerable: ACP session/request_permission -> Interaction
      chat: true,
      transcript: true,
      model: true,
      effort: true,
      tuiEffort: true, // --effort
      tuiStartMode: true, // --mode plan
      slashSkills: true, // foreign (injection) entries only — docs/log/50 §8
      slashSkillsManaged: true,
      // Fork from a past turn (docs/log/55): copilot has no official fork entry point either, so
      // the session-state directory is copied and events.jsonl truncated (measured: events.jsonl
      // is what restore reads). The Agent prepares this on both the TUI and the managed route,
      // so managedOnly is false.
      forkAt: true,
      forkAtManagedOnly: false,
      runsInDir: true,
      launchableFromRepo: true,
    }),
    // Hidden when the image lacks the CLI (supported === false) or GitHub is not
    // connected; an unfetched conns bag stays visible (same policy as agy).
    available: (c) => c.conns?.copilot?.supported !== false && !!c.conns?.copilot?.connected,
  },
  kiro: {
    id: "kiro",
    icon: "brand:kiro",
    label: "Kiro",
    assistantName: "Kiro",
    short: "ki",
    cssClass: "kiro",
    launchHintKey: "agent.launch_hint.kiro",
    launchSuffix: "-ki",
    planCycleKey: "", // the TUI cycles 3 modes (kiro_default/planner/guide) — no key-driven toggle, as for cursor
    planEnterCmd: "",
    defaultModeLabel: "Agent",
    skillTrigger: "",
    // Kiro CLI (kiro-cli, formerly the Amazon Q Developer CLI; docs/log/43, ADR 0026 planned).
    // Both Terminal (CLI) and Managed are supported (Track A2): managed is a per-session ACP
    // child (`kiro-cli acp`, like cursor and copilot), with cross-process resume through
    // session/load and context retention measured; the launch UI offers the driver choice.
    // chat/transcript: the authoritative read source is the v2 JSONL
    // (~/.kiro/sessions/cli/<sid>.jsonl), written append-only by the new TUI and by ACP, and
    // carrying toolUse inputs and toolResult outputs — so tool output, impossible for cursor,
    // renders here. State detection uses the TUI's explicit text contract (state.go: "Kiro is
    // working" / "requires approval" / "ask a question or describe a task"), because 2.14.1 has
    // no Stop hook (measured).
    // model: launch-time only (`kiro-cli chat --list-models -f json` is an account-linked live
    // catalog -> `--model`; a named model is selectable on Free too, default auto). ACP has
    // set_model, but Track A2 ruled out changing it while running, so DynamicModel stays false.
    // effort: kiro does have a separate `--effort` flag and program.go passes it, but the model
    // catalog carries no effort metadata and per-model support is unverified, so v1 shows no
    // picker — an unverified cap is not declared, as for copilot and cursor.
    // contextBar: on (Track D). The v2 JSONL transcript has no token counts, so the live
    // contextUsagePercentage carried in managed ACP's _kiro.dev/metadata is converted to
    // approximate tokens against the real window and wired to the mirror's ContextBar through
    // ContextReporter(ContextFill) — the same session-level fallback path as agy. Shown only
    // while managed and running; hidden for the TUI and when stopped.
    // planMode: off (a 3-mode cycle is not a clean binary — same as cursor). imagePaste is off:
    // ACP advertises image:true but v1 does not wire it. headlessChat: off (decision §4-3, kiro
    // is not added to ASSISTANT_AGENT_KINDS — title suggestion works through the generic read
    // layer). Auth is a device-flow login (Builder ID / free; API keys are Track D).
    // A per-session child either way, so choosing Terminal (CLI) does not change the number of
    // resident processes (one kiro process per session) — no extra cost shown, as for
    // cursor and copilot.
    tuiMemoryCost: "",
    caps: caps({
      liveModels: true,
      memberDefault: true,
      scheduledRuns: true,
      permissionChoice: true, // approvals are answerable: ACP request_permission / the TUI's requires-approval
      chat: true,
      transcript: true,
      model: true,
      contextBar: true, // Track D: live context% from managed ACP's _kiro.dev/metadata, via ContextFill
      tuiStartMode: true, // program.go drops --trust-all-tools when mode=plan (state.go picks up the pending approval as "question")
      slashSkills: true, // foreign (injection) entries only — docs/log/50 §8
      slashSkillsManaged: true,
      runsInDir: true,
      launchableFromRepo: true,
    }),
    // Hidden when the CLI is not installed yet (supported === false, before on-demand install) or
    // kiro is not signed in; an unfetched conns bag stays visible (same policy as cursor/copilot).
    available: (c) => c.conns?.kiro?.supported !== false && !!c.conns?.kiro?.connected,
  },
  opencode: {
    id: "opencode",
    icon: "brand:opencode",
    routeModelPrefix: { bedrock: "amazon-bedrock/" },
    label: "OpenCode",
    assistantName: "OpenCode",
    short: "oc",
    cssClass: "opencode",
    launchHintKey: "agent.launch_hint.opencode",
    launchSuffix: "-oc",
    planCycleKey: "Tab", // Tab cycles the agent (build / plan)
    planEnterCmd: "",
    defaultModeLabel: "Build",
    skillTrigger: "/",
    // Chat mirror lit up (stage 2): turns come from opencode's SQLite store (message+part),
    // normalized by the Agent's transcript() and windowed by the generic /messages
    // handler. Context gauge works (per-message tokens); plan mode + inline question tool.
    // headlessChat via `opencode run --format json` (assistant chat / title backend);
    // fork via `opencode --session <id> --fork` (server ForkSource).
    // model: launch-time only, live catalog (api/agents/opencode/models — reflects the
    // user's connected providers) → `opencode --model provider/model`.
    // imagePaste: upload + path-in-prompt. Vision is model-dependent: a vision model
    // reads it directly; big-pickle (free tier) either inspects it agentically (TUI,
    // live-verified) or declines honestly — never a silent failure.
    tuiMemoryCost: "300MiB",
    assistantRank: 3,
    caps: caps({
      runsWithoutPane: true,
      questionByIdOnly: true,
      liveModels: true,
      skillsCatalog: true,
      memberDefault: true,
      scheduledRuns: true,
      chat: true,
      headlessChat: true,
      transcript: true,
      model: true,
      effort: true,
      tuiStartMode: true, // --agent plan|build
      contextBar: true,
      imagePaste: true,
      slashSkills: true, // .opencode/command(s) + ~/.config/opencode/command — docs/log/50 §7
      // slashSkillsManaged stays false: /command is a TUI feature and firing it over the server
      // API is unverified, and an unverified cap is not declared.
      planMode: true,
      // Fork from a past turn (docs/log/55): serve's `POST /session/{id}/fork` takes a messageID
      // and cuts the copied history just before that message (measured on 1.18.14).
      forkAt: true,
      runsInDir: true,
      launchableFromRepo: true,
    }),
    // opencode is ready with any of the three billing routes: a stored provider key,
    // an account connection, or the free tier — the zero-auth free tier really does answer
    // without credentials (measured), so a workspace that chose it must be able to
    // launch. supported === false (binary missing / old image) still hides the kind,
    // the same guard cursor and agy use. usage === "off" is checked FIRST and vetoes
    // the rest unconditionally — it is the explicit, tamper-resistant disable (Agent's
    // opencode.Connected(), auth.go): even a stored key or a live OAuth login must not
    // re-admit opencode while off is selected, the same override the Agent applies to
    // headlessAgentAvailable for assistant chat.
    available: (c) =>
      c.conns?.opencode?.supported !== false &&
      c.conns?.opencode?.usage !== "off" &&
      ((c.conns?.opencode?.envs?.length ?? 0) > 0 ||
        !!c.conns?.opencode?.connected ||
        c.conns?.opencode?.usage === "free"),
  },
  pi: {
    id: "pi",
    icon: "brand:pi",
    label: "Pi",
    assistantName: "Pi",
    short: "pi",
    cssClass: "pi",
    launchHintKey: "agent.launch_hint.pi",
    launchSuffix: "-pi",
    routeModelPrefix: { "gemini-api": "google/", "openai-api": "openai/", "chatgpt-subscription": "openai/" },
    routeScopedModels: true,
    planCycleKey: "",
    planEnterCmd: "",
    defaultModeLabel: "",
    skillTrigger: "/skill:",
    tuiMemoryCost: "",
    caps: caps({
      liveModels: true,
      concreteModel: true,
      chat: true,
      model: true,
      transcript: true,
      contextBar: true,
      // Upload + attachment paths: the driver names them in the prompt and Pi's read tool opens
      // each one after the member allows it. An image read that way reaches the model on all
      // three routes (pi/attachments_contract_test.go).
      imagePaste: true,
      slashSkills: true,
      slashSkillsManaged: true,
      canRemoveStoppedQueue: true,
      runsInDir: true,
      launchableFromRepo: true,
    }),
    available: (c) => c.conns?.pi?.supported !== false && !!c.conns?.pi?.connected,
  },
  lcpp: {
    id: "lcpp",
    // No brand icon: the harness driving llama-server is ours, not a vendor CLI (ADR 0093
    // 決定 1), so it gets a plain codicon like shell/ssm. "chip" over "server-process": the
    // latter is already the driver-choice icon for "managed" in LaunchModal/SessionMenu, and
    // reusing it here would put the same glyph on both the kind badge and the driver toggle in
    // the same modal — confirmed by rendering both candidates headless (docs/log/99 §2).
    icon: "chip",
    label: "llama.cpp",
    assistantName: "llama.cpp",
    short: "lc",
    cssClass: "lcpp",
    launchHintKey: "agent.launch_hint.lcpp",
    launchSuffix: "-lc",
    planCycleKey: "",
    planEnterCmd: "",
    defaultModeLabel: "",
    skillTrigger: "",
    // Both the managed driver (driver.go, in-process — decision 4) and the transcript store
    // (store.go) landed (ADR 0093 stage 2), so the kind is now launchable. The driver facts
    // (managed-only: no Terminal (CLI) route, ever — decision 2) come from the kind catalog.
    tuiMemoryCost: "",
    caps: caps({
      liveModels: true,
      concreteModel: true,
      // Caps().PermissionChoice on the Go side is true (driver.go's approve() really blocks
      // the tool loop on a Console-answerable question, docs/log/76's condition).
      permissionChoice: true,
      chat: true, // the ONLY way to open a session with no pane at all (open.ts's caps.chat gate)
      transcript: true, // store.go IS the persisted conversation (agent.go's Transcript())
      model: true, // driver.go's Capabilities.DynamicModel is true (UpdateSettings changes it)
      contextBar: true, // ADR 0093 decision 8 — agent.go's WireLive now reports it, WindowSource=recorded
      slashSkills: true, // foreign (injection) entries only, like kiro/copilot/agy — docs/log/50 §8
      slashSkillsManaged: true, // no native entries to gate; declared for parity with kiro
      forkAt: true, // driver.go's Capabilities.Fork is true, agent.go's ForkSource/ResolveForkAt back it
      runsInDir: true,
      launchableFromRepo: true,
    }),
    // No sign-in exists for this kind (決定 10: no login route, no connection card auth), so
    // unlike opencode/kiro/cursor there is no credential to check — but unlike shell/ssm,
    // lcpp DOES have an on/off switch: the user's own display setting (docs/log/105 §106.2,
    // ui-prefs lcppEnabled), mirrored into GET /connections as conns.lcpp.enabled. This is only
    // the signpost that hides the launch menus; HandleCreateSession (session_handlers.go) is
    // the actual gate, so a stale/cached conns snapshot can under-refuse here but never
    // over-admit past the server. Missing ⇒ true, matching the server's opt-out default.
    available: (c) => c.conns?.lcpp?.enabled !== false,
  },
  muse: {
    id: "muse",
    // Meta's own mark, reused from the PROVIDER set rather than vendored again under agents/:
    // brand keys are one flat namespace (lib/brandicons), Muse Code is Meta's product, and the
    // provider asset is already there for the model picker. A second copy of the same glyph under
    // a different key is a thing to keep in step for no gain.
    icon: "brand:meta",
    label: "Muse",
    displayName: "Muse Code",
    assistantName: "Muse",
    short: "ms",
    cssClass: "muse",
    launchHintKey: "agent.launch_hint.muse",
    launchSuffix: "-ms",
    // No plan mode at all: MSP has no method that sets it, and session/setApprovalMode is a
    // different axis (ADR 0095 — Capabilities.DynamicMode is permanently false).
    planCycleKey: "",
    planEnterCmd: "",
    defaultModeLabel: "",
    skillTrigger: "",
    // Managed-only, the same shape as lcpp (the catalog says so): BuildLaunch refuses
    // unconditionally (decision 2).
    tuiMemoryCost: "",
    assistantRank: 6,
    caps: caps({
      liveModels: true,
      skillsCatalog: true,
      memberDefault: true,
      // Live-verified 2026-09-22 (ADR 0095 P2-17), one subscription turn: the driver reads the
      // attached file and sends an MSP `image` part, the host echoed the attachment back on the
      // userMessage item (type=image, mediaType=image/png), and the model reported a token that
      // exists only in that PNG's pixels — never in the prompt.
      imagePaste: true,
      // Measured end to end on 2026-09-21 (ADR 0095 P2-14): a `once` schedule fired into a
      // running muse session, the prompt arrived carrying the schedule source, and the session
      // answered it. lcpp's row is still off because nobody has watched one.
      scheduledRuns: true,
      // Native entries now, not foreign-only: the session's own host answers MSP's `skill/list`
      // and the driver turns the picker's "/selector" into a `skill` input part, which is the
      // only spelling the host expands (ADR 0095 P2-23). The repository's other conventions
      // still arrive by injection on top, as they do for every chat kind.
      slashSkills: true,
      // …and those native entries have to show in a PANELESS session, which every muse session
      // is. Live-verified 2026-09-22, one subscription turn: a project skill under
      // `.agents/skills/` fired through the wire and the model answered from its body.
      slashSkillsManaged: true,
      chat: true, // the only way to open a session with no pane at all (open.ts's caps.chat gate)
      transcript: true, // Caps.CanTranscript: AF's own item store, read live or stopped
      // 🔴 permissionChoice is FALSE, and not for want of a card. Measured (ADR 0095 P2-6), a muse
      // session in a Workspace raises no approval at all — the sandbox waiver leaves the host's
      // filesystem unrestricted, so every tool call is policy-allowed before the approval layer —
      // so both settings of the choice produce the same ungated session. Paired with
      // agents.Caps.PermissionChoice on the Go side, which is false for the same reason.
      //
      // model: GET /agents/muse/models is `model/list` over the protocol, and the driver's
      // Capabilities.DynamicModel is true (session/setModel). Empty until the binary is
      // installed and a credential stored — the catalog is the account's.
      model: true,
      // effort: session/setReasoningEffort, plus turn/start.reasoningEffort for the launch
      // value. The picker's list IS the generated wire enum (msp.ReasoningEffortValues), so
      // there is no second copy to drift.
      effort: true,
      // forkAt: session/fork with a cutPoint, plus AF's own transcript copy (the store is what
      // the mirror reads). forkAtManagedOnly is false for lcpp's reason inverted — muse has no
      // route that could fail the check, since every session is managed.
      forkAt: true,
      forkAtManagedOnly: false,
      // contextBar: session/contextUsage is wired (ADR 0095 P2-16). Live-verified: usedTokens=21747
      // windowTokens=1007997 (recorded on the wire) after a real turn on 2026-09-22.
      contextBar: true,
      // headlessChat: `muse exec --json`, one process per turn (ADR 0095 P2-20). Live-verified
      // 2026-09-22 (P2-21), two subscription turns: a real reply came back, and asked in a
      // second turn which word it had been told to say, the session resumed through
      // --session-id answered from the first turn's context.
      headlessChat: true,
      runsInDir: true,
      launchableFromRepo: true,
    }),
    // Two preconditions, and they are different things: the proprietary binary has to be
    // installed (supported), and the member has to be signed in (connected). Either missing means
    // a launch could only fail — an unauthenticated host accepts session/start and then ends every
    // turn authRequired. HandleCreateSession and the driver's Resume are the real gates; this is
    // the signpost that keeps the menu honest.
    available: (c) => c.conns?.muse?.supported !== false && !!c.conns?.muse?.connected,
  },
  shell: {
    id: "shell",
    icon: "terminal",
    label: "Shell",
    assistantName: "Shell",
    short: "sh",
    cssClass: "shell",
    launchHintKey: "agent.launch_hint.shell",
    launchSuffix: "-sh",
    planCycleKey: "",
    planEnterCmd: "",
    defaultModeLabel: "",
    skillTrigger: "",
    tuiMemoryCost: "",
    caps: caps({
      ephemeral: true,
      launchableFromRepo: true,
      fixedAliveChip: true,
      namedByLabel: false,
    }),
    available: () => true,
  },
  ssm: {
    id: "ssm",
    icon: "cloud",
    label: "SSM",
    assistantName: "SSM",
    short: "aw",
    cssClass: "ssm",
    launchHintKey: "agent.launch_hint.ssm",
    launchSuffix: "",
    planCycleKey: "",
    planEnterCmd: "",
    defaultModeLabel: "",
    skillTrigger: "",
    // Like shell: a plain login shell with no working/idle model, so its liveness is a
    // fixed "running" chip (never "waiting for input") and it raises no answer/question
    // notifications.
    tuiMemoryCost: "",
    caps: caps({ ephemeral: true, fixedAliveChip: true }),
    available: (c) => (c.ssmHostCount ?? 0) > 0,
  },
};

// Everything in a descriptor except the driver facts is presentation and stays static here.
// The two driver facts are live getters over the kind catalog (kindCatalog.ts), so the
// descriptor object stays the same and call sites keep reading plain properties.
type Presentation = Omit<AgentDescriptor, "managedDriver" | "terminalDriver">;

function withCatalogFacts(p: Presentation): AgentDescriptor {
  return Object.defineProperties(
    { ...p },
    {
      managedDriver: { enumerable: true, get: () => !!kindFacts(p.id)?.managedDefault },
      terminalDriver: { enumerable: true, get: () => !kindFacts(p.id)?.managedOnly },
    },
  ) as AgentDescriptor;
}

export const AGENTS = Object.fromEntries(
  Object.entries(PRESENTATION).map(([k, p]) => [k, withCatalogFacts(p)]),
) as Record<SessionKind, AgentDescriptor>;

// The Settings install flow is available for these CLIs. The update label uses the same kind
// when the Agent also reports a version mismatch.
export const ON_DEMAND_CLI = {
  grok: { update: "grok" },
  kiro: { update: "kiro" },
  muse: { update: "muse" },
} as const satisfies Partial<{ [K in SessionKind]: { update: K | null } }>;

export type CliInstallKind = keyof typeof ON_DEMAND_CLI;

export function canInstallCli(kind: SessionKind): kind is CliInstallKind {
  return Object.hasOwn(ON_DEMAND_CLI, kind);
}

// A kind the Agent's catalog names but this Console has no presentation for (an Agent newer
// than the Console): a neutral descriptor so the session list, chips and headers render it by
// its id. No capability is claimed and it is never launchable from here.
const genericCache = new Map<string, AgentDescriptor>();
let genericVersion = -1;

function genericAgent(kind: string): AgentDescriptor {
  const v = kindCatalogVersion();
  if (v !== genericVersion) {
    genericCache.clear();
    genericVersion = v;
  }
  let d = genericCache.get(kind);
  if (!d) {
    d = withCatalogFacts({
      id: kind as SessionKind,
      icon: "symbol-misc",
      label: kind,
      assistantName: kind,
      short: kind.slice(0, 2),
      cssClass: "generic",
      launchHintKey: "agent.launch_hint.shell",
      launchSuffix: "",
      planCycleKey: "",
      planEnterCmd: "",
      defaultModeLabel: "",
      skillTrigger: "",
      tuiMemoryCost: "",
      caps: caps({}),
      available: () => false,
    });
    genericCache.set(kind, d);
  }
  return d;
}

// agentOf resolves a kind to its descriptor. A kind only the catalog knows gets a generic
// descriptor; anything else (alternate spellings, junk) still defaults to claude, as the old
// ternary chains did.
export function agentOf(kind: string | null | undefined): AgentDescriptor {
  if (!kind) return AGENTS.claude;
  return AGENTS[kind as SessionKind] || (catalogHasKind(kind) ? genericAgent(kind) : AGENTS.claude);
}

// loginExpired: the kind is connected but its stored login can no longer run a turn. Only
// claude reports this (conns.claude.expired); every other kind answers false.
export function loginExpired(kind: string, conns: ConnectionsStatus | null | undefined): boolean {
  return kind === "claude" && !!conns?.claude?.expired;
}

// nonPlanModeLabel is the mode label for the non-plan side (docs/log/76).
//
// Claude's default label "Bypass" names the state of a session launched with permission prompts
// skipped. A session launched with approvals on starts in claude's own default mode, manual
// (measured on 2.1.241: the status line reads "⏸ manual mode on"), so showing the label
// unconditionally puts "permission prompts: ask every time" next to "start mode: Bypass" in the
// launch dialog. The mirror's chip reads the terminal and prints "Manual", so use that word.
//
// Other kinds' default labels (cursor/kiro "Agent", copilot/codex "Default", opencode "Build")
// say nothing about permissions and are left alone. The test is the value "Bypass" because that
// is the only kind whose label names a permission state; splitting it out into a cap would add
// one flag and the correspondence would come back to this same line.
export function nonPlanModeLabel(kind: string | null | undefined, skipPermissions: boolean): string {
  const a = agentOf(kind);
  if (a.caps.permissionChoice && !skipPermissions && a.defaultModeLabel === "Bypass") return "Manual";
  return a.defaultModeLabel;
}

// availableKinds returns the set of kinds launchable in the given context. shell
// is always present; the rest gate on their availability predicate.
export function availableKinds(ctx: AvailCtx): Record<SessionKind, boolean> {
  const out = {} as Record<SessionKind, boolean>;
  for (const k of SESSION_KINDS) out[k] = AGENTS[k].available(ctx);
  return out;
}

// The kinds a member connects with an account of their own (caps.memberDefault), in
// SESSION_KINDS order.
export const MEMBER_DEFAULT_AGENTS: SessionKind[] = SESSION_KINDS.filter((k) => AGENTS[k].caps.memberDefault);

// Kinds a schedule may be pointed at, DERIVED from the cap rather than listed: the hand-kept
// copy of this list in the schedule editor had already lost agy, and a derived one cannot drift.
// The order is the registry's own.
export const scheduledKinds: SessionKind[] = SESSION_KINDS.filter((k) => AGENTS[k].caps.scheduledRuns);

// Kinds offered in a repo row's launch menu, in SESSION_KINDS order.
export const repoLaunchKinds: SessionKind[] = SESSION_KINDS.filter((k) => AGENTS[k].caps.launchableFromRepo);

// Kinds with a Settings > Skills tab, in SESSION_KINDS order.
export const skillsCatalogKinds: SessionKind[] = SESSION_KINDS.filter((k) => AGENTS[k].caps.skillsCatalog);

export type { SsmHost };
