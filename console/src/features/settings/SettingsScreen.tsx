// SettingsScreen — the full-screen settings (ADR 0162). Its scopes stand in a bar at the top
// (General, Agents, Connections, Tenant, Deployment, Reports); each has a rail of pages beside the page
// shown. The personal pages are here, the tenant's in tenant/useTenantPages.tsx and the deployment's in
// admin/useAdminPages.tsx.
//
// It is a ui/Modal the size of the window: the work screen stays mounted behind it, so terminals,
// streams and unsent input go on, and Back, Esc and the way the focus returns are the ones every
// dialog has.
//
// A section key is a deep link (openSettings(section)) and is stored in browsers, so it stays when a
// page moves to another scope or group. The scope is never stored or asked for: it follows from the
// section, and every link lands in the right one. The pages of a tenant and of the deployment have
// keys of their own, some of them the same words, so the store says whose pages are shown (settingsArea).
//
// Phone (≤760px): the scopes and the rail are shown first, then tapping a page shows it. The back
// control and device/browser back return to the list; one more back closes the screen. Wider, both
// panes show at once (`entered` is irrelevant there).
import { useCallback, useEffect, useRef, useState } from "react";
import { t, useT, type MsgKey } from "../../lib/i18n/index.ts";
import {
  guardSettingsLeave,
  lastScopeSection,
  leaveSettingsPage,
  rememberScopeSection,
  rememberSettingsSection,
  useSettingsUI,
  type SettingsPlace,
} from "./store.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { mobileMatches } from "../../lib/device.ts";
import { useBackClose } from "../../lib/backClose.ts";
import { Button } from "../../ui/Button.tsx";
import { askConfirm } from "../../ui/confirmBridge.ts";
import { Modal } from "../../ui/Modal.tsx";
import { PrefsSyncBanner } from "./PrefsSyncBanner.tsx";
import { DirtyScope } from "./parts/dirtyScope.tsx";
import { SectionBoundary } from "./parts/SectionBoundary.tsx";
import { useSettingsItemLink } from "./parts/useSettingsItemLink.ts";
import { SettingsLinkMiss } from "./parts/SettingsLinkMiss.tsx";
import { useRevealActiveRailItem } from "./parts/useRevealActiveRailItem.ts";
import { SettingsSearch } from "./search/SettingsSearch.tsx";
import { openSettingsItem } from "./items/link.ts";
import { useAdminPages } from "./admin/useAdminPages.tsx";
import { useTenantPages } from "./tenant/useTenantPages.tsx";
import { DisplayTab } from "./personal/DisplayTab.tsx";
import { AccountTab } from "./personal/AccountTab.tsx";
import { KeysTab } from "./personal/KeysTab.tsx";
import { EnvTab } from "./workspace/EnvTab.tsx";
// Databases (ADR 0086). Its own section rather than a card under the toolchains: these
// hold a member's data and are created and destroyed, which a version picker is not.
import { DatabaseTab } from "./workspace/DatabaseTab.tsx";
// What the workspace runs on (docs/log/63 §63.9 measured half + the runtime's declared box).
import { MachineTab } from "./workspace/MachineTab.tsx";
// Preview subdomains (docs/log/81). Its own section rather than part of the toolchain one:
// a setting that decides who can reach the app is undiscoverable under a language version
// picker. Only shown in the rail on deployments that issue them (usePreviewAvailable).
import { PreviewTab, usePreviewAvailable } from "./workspace/PreviewTab.tsx";
import { AgentPage } from "./agents/AgentPage.tsx";
import { AgentsOverview } from "./agents/AgentsOverview.tsx";
import { isIdle, isNamed, pageOffer, pageState, useAgentAccess, type AgentAccess } from "./agents/agentAccess.ts";
import { isAgentPage, isCatalogPage, isProviderPage } from "./agents/agentPages.ts";
import { AgentStateLabel } from "./agents/AgentStateLabel.tsx";
import { AGENT_SECTIONS } from "./items/agents.ts";
import { CONNECT_SECTIONS, PROVIDER_SECTIONS } from "./items/connections.ts";
import { itemText } from "./items/title.ts";
import type { ItemText } from "./items/types.ts";
import { ProviderPage } from "./credentials/ProviderPage.tsx";
import { useEnginesStore } from "../engines/store.ts";
import { SessionsTab } from "./sessions/SessionsTab.tsx";
import { ImagegenTab } from "./imagegen/ImagegenTab.tsx";
import { AssistantTab } from "./personal/AssistantTab.tsx";
import { AiAssistTab } from "./personal/AiAssistTab.tsx";
import { InstructionsTab } from "./personal/InstructionsTab.tsx";
import { SkillsTab } from "./personal/SkillsTab.tsx";
import { TtsTab } from "./personal/TtsTab.tsx";
import { ConnectPage } from "./connect/ConnectPage.tsx";
import { AddConnectionPage } from "./connect/AddConnectionPage.tsx";
import { ConnectFilter, type ConnectShow } from "./connect/ConnectFilter.tsx";
import { ConnectStateLabel } from "./connect/ConnectStateLabel.tsx";
import { useConnectAccess, type ConnectAccess } from "./connect/connectAccess.ts";
import { connectState, isListed, needsAttention, type ConnectState } from "./connect/connectState.ts";
import { ADD_CONNECTION, CONNECT_GROUPS, connectPageFor, isConnectPage, type ConnectGroup } from "./connect/connectPages.ts";
import { SsmTab } from "./workspace/SsmTab.tsx";
import { GcpTab } from "./workspace/GcpTab.tsx";
import { OpsTab } from "./connect/OpsTab.tsx";
import { McpTabForMember } from "./mcp/McpTab.tsx";
import { TokensTab } from "./connect/TokensTab.tsx";
// Workspace SSH (ADR 0152) is inbound like the tokens but is not MCP, so it is its own tab. The rail
// shows it only where the deployment serves SSH (useSshServed).
import { SshDevices } from "./connect/SshDevices.tsx";
import { useSshServed } from "./connect/sshServed.ts";
import { DangerTab } from "./workspace/DangerTab.tsx";
import { InternalReposTab } from "./workspace/InternalReposTab.tsx";
import { BackupTab } from "./workspace/BackupTab.tsx";
import { NotificationsTab } from "./personal/NotificationsTab.tsx";
import { AboutTab } from "./personal/AboutTab.tsx";
import { LimitBoardView } from "../limits/LimitBoardView.tsx";
import { LimitHistoryView } from "../limits/LimitHistoryView.tsx";
import { MemoryTab } from "./memory/MemoryTab.tsx";
import { MemorySnapshotsTab } from "./memory/MemorySnapshotsTab.tsx";
// The usage tab is a thin wrapper around the features/usage view, kept independent of the modal
// so the same view can be promoted to a pane unchanged (docs/log/46 §5).
import { UsageView } from "../usage/UsageView.tsx";
// Cloud cost only exists where there is an AWS bill (docs/log/67 §67.8). It sits next to token
// usage but never in the same panel: putting hours and dollars side by side hides that one is
// measured and the other is billed (ADR 0048 decision 5).
import { MyCloudCostView, useCostProfile } from "../cost/CloudCostView.tsx";
import { MyUptimeView } from "../usage/UptimeHeatmap.tsx";
import { MyMcpCallsView } from "../usage/McpCallsView.tsx";

/** What a scope is about. "me" is shown as General: the key is stored in browsers. */
type Scope = "me" | "agents" | "connections" | "tenant" | "deployment" | "reports";

const SCOPES: [Scope, MsgKey][] = [
  ["me", "set.scope_me"],
  ["agents", "set.scope_agents"],
  ["connections", "set.scope_connections"],
  ["tenant", "set.scope_tenant"],
  ["deployment", "set.scope_deployment"],
  ["reports", "set.scope_reports"],
];

const connectItems = (group: ConnectGroup): [string, ItemText][] =>
  CONNECT_SECTIONS.filter((s) => (CONNECT_GROUPS[group] as readonly string[]).includes(s.key)).map((s) => [s.key, s.label]);

// Rail groups. Each item = [section key, label]. Order here IS the rail order.
// Exported for settingsRail.dom.test.tsx: which group a section sits in is a decision, not an
// implementation detail, and the deep links (openSettings("ssm") and friends) depend on the
// keys surviving a reorganisation of the rail.
export const GROUPS: { key: string; scope: Scope; label: string; items: [string, ItemText][] }[] = [
  {
    key: "personal",
    scope: "me",
    label: "set.group_personal",
    items: [
      ["display", "set.tab_display"],
      ["account", "set.tab_account"],
      ["keys", "set.tab_keys"],
      ["tts", "set.tab_tts"],
      ["notifications", "set.tab_notifications"],
      // The limit board (ADR 0111 decision 6): what the member publishes is a personal choice,
      // made per tenant, so it sits with the personal settings rather than under the workspace.
      ["limits", "limits.tab"],
      // What applies to every session whatever its agent (ADR 0138 D16). Its own page so the
      // Agents page holds harnesses only.
      ["sessions", "set.tab_sessions"],
      ["assistant", "set.tab_assistant"],
      // AI assist (docs/log/84). Next to the assistant because both are "settings that call an
      // LLM", but a different thing: one-shot generation in the session, mirror and File panes
      // rather than a chat.
      ["aiassist", "set.tab_aiassist"],
      // Image generation (ADR 0138 D16): a feature that uses credentials, neither a credential
      // nor a harness, beside the other features that call a model.
      ["imagegen", "set.tab_imagegen"],
      ["instructions", "set.tab_instructions"],
      // Personal skills (#2792): the other half of "what the member set up for every session",
      // next to the instructions.
      ["skills", "set.tab_skills"],
      // Agent memory sits next to the instructions rather than under workspace infra:
      // both answer "what does the agent carry into a session", one written by the member
      // and one accumulated by the agent. That its bytes live in the workspace does not
      // place it — the instructions are stored Agent-side too.
      ["memory", "set.tab_memory"],
      // Two objects, two entries (#2324): "memory" is Agent Fleet's own shared memory (ADR 0108),
      // this one is the version control of each kind's native memory (ADR 0022).
      ["memorysnapshots", "set.tab_memory_snapshots"],
      // What this Console is and where the licences of what it ships are. Last: it is read once,
      // not set.
      ["about", "set.tab_about"],
    ],
  },
  {
    // Where the scope opens (ADR 0162 decision 6). It stands above the groups, without a heading.
    key: "agents",
    scope: "agents",
    label: "",
    items: [["agents", "set.tab_agents"]],
  },
  {
    // A page per agent (ADR 0162 decision 4). The rail shows those in use first (railGroups).
    key: "agentpages",
    scope: "agents",
    label: "set.group_agents_used",
    items: AGENT_SECTIONS.map((s) => [s.key, s.label]),
  },
  {
    // A page per provider that several agents can use (ADR 0162 decision 5).
    key: "shared",
    scope: "agents",
    label: "set.group_shared",
    items: PROVIDER_SECTIONS.map((s) => [s.key, s.label]),
  },
  {
    // Where the scope opens: what is not connected is behind it (ADR 0162 decision 8). It stands above the
    // groups, without a heading.
    key: "connectadd",
    scope: "connections",
    label: "",
    items: [[ADD_CONNECTION, "connpage.add"]],
  },
  // A page per service. The rail shows those connected, or not known to be not (connectGroups).
  { key: "connectgit", scope: "connections", label: "connpage.group_git", items: connectItems("connectgit") },
  { key: "connecttalk", scope: "connections", label: "connpage.group_talk", items: connectItems("connecttalk") },
  {
    key: "connectops",
    scope: "connections",
    label: "connpage.group_ops",
    items: [["ops", "set.tab_ops"]],
  },
  {
    key: "connectcloud",
    scope: "connections",
    label: "connpage.group_cloud",
    items: [
      // AWS SSM registers an SSO profile and the hosts to log into — an external
      // connection like the ones above it, not a property of the workspace.
      ["ssm", "set.tab_ssm"],
      // Google Cloud profiles (ADR 0107) sit beside the AWS ones: the same kind of connection.
      ["gcp", "set.tab_gcp"],
    ],
  },
  {
    key: "connecttools",
    scope: "connections",
    label: "connpage.group_tools",
    items: [["mcp", "set.tab_mcp"]],
  },
  {
    // Inbound: what drives this Workspace from outside (PATs and OAuth-connected apps via /mcp,
    // and the computers that connect over SSH). Apart from the groups above, whose every page
    // is outbound. The section key stays "tokens" so openSettings("tokens") and the remembered
    // tab keep working.
    key: "outside",
    scope: "connections",
    label: "set.group_outside",
    items: [
      ["tokens", "set.tab_tokens"],
      // SSH is not MCP: its devices and install command used to sit at the bottom of the tokens tab.
      ["ssh", "set.tab_ssh"],
    ],
  },
  {
    key: "workspace",
    scope: "me",
    label: "set.group_workspace",
    items: [
      // What the workspace runs on, above the toolchains it runs: the architecture here
      // is what decides which of those are even installable.
      ["machine", "set.tab_machine"],
      ["env", "set.tab_env"],
      ["database", "set.tab_database"],
      ["preview", "set.tab_preview"],
      ["internalrepos", "set.tab_internalrepos"],
      ["backup", "set.tab_backup"],
      ["danger", "set.tab_danger"],
    ],
  },
  {
    key: "reports",
    scope: "reports",
    label: "set.scope_reports",
    items: [
      ["usage", "set.tab_usage"],
      // The subscription window history answers "how much of the plan is left", a different
      // question from the token tables beside it; its own tab keeps the agent switch (which
      // reloads the charts) from living at the bottom of a long page.
      ["subscription", "set.tab_subscription"],
      ["cost", "set.tab_cost"],
      // Uptime (docs/log/83). Usage = tokens, cloud cost = money, this = occupancy; all three
      // are offered because which one a person wants to see differs.
      ["uptime", "set.tab_uptime"],
      // MCP tool calls (ADR 0149 decision 5): the tenant-distributed servers' counts the CP
      // collected. Counts, beside the three views above, never money.
      ["mcpcalls", "set.tab_mcp_calls"],
    ],
  },
];
const ALL_SECTIONS = GROUPS.flatMap((g) => g.items.map(([k]) => k));
/** The first page of a scope, which every deployment has. */
const firstPage = (scope: Scope): string => GROUPS.find((g) => g.scope === scope)!.items[0][0];
const scopeOf = (section: string): Scope => GROUPS.find((g) => g.items.some(([k]) => k === section))?.scope ?? "me";
type RailGroup = (typeof GROUPS)[number];
/** The agents known to have a page, those in use or in need of something before the others, and the shared
 *  providers known to have one. */
const railGroups = (groups: RailGroup[], access: AgentAccess): RailGroup[] =>
  groups.flatMap((g) => {
    if (g.key !== "agentpages" && g.key !== "shared") return [g];
    const has = ([key]: RailGroup["items"][number]) => isCatalogPage(key) && isNamed(key, access.catalog);
    const idle = ([key]: RailGroup["items"][number]) => isAgentPage(key) && isIdle(key, access);
    const items = g.items.filter(has);
    if (g.key === "shared") return items.length > 0 ? [{ ...g, items }] : [];
    return [
      { ...g, items: items.filter((i) => !idle(i)) },
      { ...g, key: "agentpages-other", label: "set.group_agents_other", items: items.filter(idle) },
    ].filter((x) => x.items.length > 0);
  });
/** The services that are connected, or not known to be not; narrowed, those that need the member, alone. */
const connectGroups = (groups: RailGroup[], access: ConnectAccess, show: ConnectShow): RailGroup[] =>
  groups
    .map((g) => ({
      ...g,
      items: g.items.filter(([key]) => {
        if (!isConnectPage(key)) return show === "all";
        const state = connectState(key, access);
        return show === "all" ? isListed(state) : needsAttention(state);
      }),
    }))
    .filter((g) => g.items.length > 0);
/** A section key from before its page was split, as browsers still hold it, in today's terms. */
const todaysPage = (section: string): string => connectPageFor(section, undefined)?.section ?? section;
/** Why it is not known whether a service needs the member, or null. The default identity never does. */
const unreadState = (key: string, access: ConnectAccess) => {
  const state = isConnectPage(key) && key !== "gitidentity" ? connectState(key, access) : null;
  return state?.is === "unknown" ? state.why : null;
};
/** Whether a link may look for its setting on the page. Until the state is known the page draws nothing of the
 *  service, or keeps what it drew hidden, so the link waits. Of a read that failed the page says so itself, with a
 *  retry. */
const connectOffer = (state: ConnectState): boolean | null => (state.is === "absent" ? false : state.is === "unknown" && state.why !== "stopped" ? null : true);
/** Whether going from `here` to `to` leaves what the member typed where it is. */
const stays = (here: SettingsPlace, to: SettingsPlace): boolean => {
  if (here.area !== to.area || here.section !== to.section) return false;
  if (here.area === "personal" || to.area === "personal") return true;
  // Naming no tenant means the one shown, which a page of the deployment itself has not.
  const sameTenant = to.slug === undefined ? here.slug !== null : to.slug === here.slug;
  return sameTenant && to.userKey === here.userKey;
};

export function SettingsScreen() {
  const tr = useT();
  const costProfile = useCostProfile();
  // Hidden while null (still deciding), so no rail item appears and then disappears.
  const previewAvail = usePreviewAvailable();
  // The same for Workspace SSH: null while the probe is out, false where the deployment serves none.
  const sshServed = useSshServed();
  // The Danger zone holds Recreate and Clean home only, and both need a runtime that can reach
  // the home (whoami.home_wipe). Hidden until whoami says so, since both destroy data.
  const homeWipe = useTenantStore((s) => s.whoami?.home_wipe === true);
  const whoamiKnown = useTenantStore((s) => !!s.whoami);
  const closeSettings = useSettingsUI((s) => s.closeSettings);
  const settingsSection = useSettingsUI((s) => s.settingsSection);
  const area = useSettingsUI((s) => s.settingsArea);
  // Initial section comes from the store (a requested deep-link, else the restored
  // last-opened one, else Display). Guard against a stale stored key from an older build.
  const [asked, setAsked] = useState(() => {
    const first = todaysPage(settingsSection);
    return ALL_SECTIONS.includes(first) ? first : "display";
  });
  // A page this deployment is known not to have has no rail item to stand on and could be an empty
  // pane: the first page of its scope is shown for it. Only what is shown changes. `asked` is what is
  // remembered, so a page missing now, or whose answer could not be read, is back once it is offered.
  // While the answer is out the page counts as there. A link to one of its settings stays on it, to
  // say why.
  const settingsItem = useSettingsUI((s) => s.settingsItem);
  // Asked only while the scope is shown: it is a reason to wake no other page.
  const access = useAgentAccess(area === "personal" && scopeOf(asked) === "agents");
  const engines = useEnginesStore((s) => s.rows);
  const connect = useConnectAccess(area === "personal" && scopeOf(asked) === "connections", asked);
  const [show, setShow] = useState<ConnectShow>("all");
  const missing =
    isCatalogPage(asked)
      ? pageOffer(asked, access.catalog) === "absent"
      : isConnectPage(asked)
      ? connectState(asked, connect).is === "absent"
      : asked === "cost"
      ? !!costProfile && !costProfile.available
      : asked === "preview"
        ? previewAvail === false
        : asked === "ssh"
          ? sshServed === false
          : asked === "danger" && whoamiKnown && !homeWipe;
  const section = missing && !settingsItem ? firstPage(scopeOf(asked)) : asked;
  const scope: Scope = area === "personal" ? scopeOf(section) : area;
  // Whether a form on the page holds input that is not saved.
  const dirty = useRef(false);
  const onDirty = useCallback((d: boolean) => {
    dirty.current = d;
  }, []);
  const here = useRef<SettingsPlace>({ area: "personal", section });
  useEffect(
    () =>
      guardSettingsLeave((to) =>
        dirty.current && !(to && stays(here.current, to))
          ? askConfirm({ title: t("set.leave_title"), body: t("set.leave_body"), confirmLabel: t("set.leave_discard"), safeFocus: true })
          : null,
      ),
    [],
  );
  // The browser has already gone back when it tells: while the question is open, or once the answer
  // is to stay, the layer has to put its history entry back.
  const back = () => {
    closeSettings();
    return useSettingsUI.getState().settingsOpen ? ("hold" as const) : undefined;
  };
  // Mobile drill-down: `entered` = viewing a section's content. Settings always opens to the rail on a
  // phone; the selected/remembered section only marks the active item. Ignored by the desktop two-pane
  // layout (CSS). A request that names more than a page opens straight into it: the target lives inside
  // the detail view, and scrolling to an element under display:none does nothing.
  const [entered, setEntered] = useState(() => {
    const st = useSettingsUI.getState();
    return [st.settingsTarget, st.settingsView, st.settingsItem, st.orgItem, st.tenantMemberTarget, st.tenantSlugTarget].some((v) => v !== null);
  });
  // Any request while the screen is open (a pointer from another page, a notice, a link) shows its page,
  // also when it is the page asked for last while another is showing. Taken while rendering, not in an
  // effect: on a phone the page is display:none until `entered`, and useSettingsItemLink scrolls in an
  // effect of the same commit, so entering from an effect would leave the scroll on a page not yet shown.
  const ask = useSettingsUI((s) => s.settingsAsk);
  const [takenAsk, setTakenAsk] = useState(ask);
  if (ask !== takenAsk) {
    setTakenAsk(ask);
    setEntered(true);
    if (area === "personal" && ALL_SECTIONS.includes(settingsSection)) setAsked(settingsSection);
  }
  const contentRef = useRef<HTMLDivElement>(null);
  // The results of a search stand where the pages do; another scope or tenant starts with its pages.
  const [searchRun, setSearchRun] = useState(0);
  const enter = () => setEntered(true);
  const tenant = useTenantPages(area === "tenant", costProfile, contentRef, enter);
  const admin = useAdminPages(area === "deployment", costProfile, contentRef, {
    enter,
    toPages: () => {
      setSearchRun((n) => n + 1);
      setEntered(false);
    },
  });
  const org = area === "tenant" ? tenant : area === "deployment" ? admin : null;
  here.current = org ? org.place : { area: "personal", section };
  const toRail = () => {
    org?.dropLink();
    setEntered(false);
  };
  // The device's or browser's back goes up one level at a time: member, page (on a phone), tenant, out.
  // Layers go in the order they came, so for a link that opens several levels at once this is the order
  // they are declared in.
  useBackClose(() => (admin.leaveTenant() ? undefined : "hold"), admin.inTenant);
  // A detail view gets its own history layer above Modal's close layer. Therefore the
  // first device/browser back returns to this list and the second closes the modal.
  const phone = mobileMatches();
  useBackClose(toRail, phone && entered);
  // The page of one member lies on the roster, so its layer comes after the rail's and goes first. Not
  // on the list of a phone, where the press would close a page nobody sees.
  useBackClose(() => (org?.closeMember() === false ? "hold" : undefined), !!org?.onMember && (entered || !phone));

  // Preview and ssh draw their tab when the answer could not be read, and it says so itself.
  const offered =
    section === "cost"
      ? costProfile?.unread
        ? "unread"
        : (costProfile?.available ?? null)
      : section === "preview"
        ? previewAvail !== false
        : section === "ssh"
          ? sshServed
          : section === "danger"
            ? whoamiKnown
              ? homeWipe
              : null
            : isConnectPage(section)
              ? connectOffer(connectState(section, connect))
              : true;
  const linkMiss = useSettingsItemLink(contentRef, section, offered);

  // Remember the last-opened section (localStorage) so reopening lands here; the store's
  // openSettings() restores it on the next open (first-ever open defaults to Display).
  useEffect(() => {
    rememberSettingsSection(asked);
    rememberScopeSection(scopeOf(asked), asked);
  }, [asked]);

  const railRef = useRevealActiveRailItem();

  // Pages only some deployments have. The search asks the same, so it finds no page the rail lacks.
  const inRail = (key: string) =>
    key === "cost"
      ? !!costProfile?.available
      : key === "preview"
        ? previewAvail === true
        : key === "ssh"
          ? sshServed === true
          : key === "danger"
            ? homeWipe
            : true;
  const go = (key: string, enter: boolean) =>
    leaveSettingsPage({ area: "personal", section: key }, () => {
      // The store's section is the one shown: a view asked for (settingsView) is meant for it.
      useSettingsUI.setState({ settingsArea: "personal", settingsSection: key, settingsItem: null, orgItem: null });
      setAsked(key);
      setEntered(enter);
    });
  const pick = (key: string) => go(key, true);

  const superAdmin = useTenantStore((s) => s.superAdmin);
  // The same rule as the account menu's. Hiding a scope protects nothing: the Control Plane does.
  const tenantAdmin = useTenantStore((s) => s.superAdmin || !!s.tenants?.some((x) => x.role === "tenant_admin"));
  const scopes = SCOPES.filter(([k]) => (k === "tenant" ? tenantAdmin : k === "deployment" ? superAdmin : true));
  const pickScope = (k: Scope) => {
    setSearchRun((n) => n + 1);
    if (k === scope) return;
    if (k === "tenant" || k === "deployment") {
      // At the tenant and page last open.
      leaveSettingsPage((k === "tenant" ? tenant : admin).place, () => {
        useSettingsUI.setState({ settingsArea: k, settingsItem: null, orgItem: null });
        setEntered(false);
      });
      return;
    }
    const last = todaysPage(lastScopeSection(k));
    // A phone stays on the list, which now has this scope's pages.
    go(ALL_SECTIONS.includes(last) && scopeOf(last) === k ? last : firstPage(k), false);
  };
  const scopeGroups = GROUPS.filter((g) => g.scope === scope);
  const inConnections = !org && scope === "connections";
  const groups = org ? org.groups : inConnections ? connectGroups(scopeGroups, connect, show) : railGroups(scopeGroups, access);
  // A service that is not in the list stands behind the entry that adds it.
  const unlisted = inConnections && isConnectPage(section) && !isListed(connectState(section, connect));
  const current = org ? org.shown : unlisted ? ADD_CONNECTION : section;
  // A phone's bar does not hold every scope: bring the one shown into it. Only the bar is scrolled,
  // which scrollIntoView does not promise.
  const scopesRef = useRef<HTMLElement>(null);
  useEffect(() => {
    const bar = scopesRef.current;
    const on = bar?.querySelector<HTMLElement>(".settings-scope--active");
    if (bar && on) bar.scrollLeft += on.getBoundingClientRect().left - bar.getBoundingClientRect().left - (bar.clientWidth - on.offsetWidth) / 2;
  }, [scope, entered]);

  // The current section's rail label — shown as a heading in the mobile drill-down,
  // where the rail (and its .active highlight) is hidden, so the user can still tell
  // which tab they're viewing. Falls back to the modal title if a stale key slips in.
  const currentLabel = org
    ? org.label
    : isCatalogPage(section) && !isNamed(section, access.catalog)
      ? tr("set.scope_agents")
      : itemText(tr, GROUPS.flatMap((g) => g.items).find(([k]) => k === section)?.[1] ?? "set.title");

  return (
    <Modal
      label={tr("set.title")}
      head={
        <header className={"ui-modal-head settings-head" + (entered ? " settings-head--entered" : "")}>
          <Button icon="arrow-left" className="settings-leave" onClick={closeSettings}>
            {tr("set.back_to_work")}
          </Button>
          <nav ref={scopesRef} className="settings-scopes" aria-label={tr("set.scopes")}>
            {scopes.map(([k, label]) => (
              <button
                key={k}
                type="button"
                className={"settings-scope" + (scope === k ? " settings-scope--active" : "")}
                data-scope={k}
                aria-current={scope === k ? "true" : undefined}
                onClick={() => pickScope(k)}
              >
                {tr(label)}
              </button>
            ))}
          </nav>
          {org?.name}
        </header>
      }
      onClose={closeSettings}
      onBack={back}
      className={"settings-modal settings-screen ui-bare-btns ui-bare-btns--settings" + (org ? " settings-screen--org" : "")}
    >
      <div className="ui-modal-body settings-modal-body">
        <div className={"settings-layout" + (entered ? " entered" : "")}>
          <nav className="settings-rail" ref={railRef} aria-label={tr("set.title")}>
            <SettingsSearch
              key={searchRun}
              hasPage={inRail}
              cost={costProfile?.unread ? undefined : costProfile?.available}
              onPage={pick}
              onLink={openSettingsItem}
            >
              {org?.railHead}
              {inConnections && (
                <ConnectFilter
                  show={show}
                  onShow={setShow}
                  phase={scopeGroups.flatMap((g) => g.items).map(([key]) => unreadState(key, connect)).find(Boolean) ?? "ok"}
                  found={groups.length}
                  unread={scopeGroups
                    .flatMap((g) => g.items)
                    .filter(([key]) => (isConnectPage(key) ? unreadState(key, connect) : key !== ADD_CONNECTION && inRail(key)))
                    .map(([, label]) => itemText(tr, label))}
                />
              )}
              {groups.map((g) => (
                <div key={g.key} className="settings-rail-group">
                  {/* A group alone in its scope is named by the scope. One that the filter left alone is not. */}
                  {(groups.length > 1 || inConnections) && g.label && <div className="settings-rail-head">{tr(g.label as MsgKey)}</div>}
                  {g.items
                    .filter(([key]) => !!org || inRail(key))
                    .map(([key, label]) => (
                      <button
                        key={key}
                        type="button"
                        className={"settings-rail-item" + (current === key ? " settings-rail-item--active" : "") + (!org && (isCatalogPage(key) || isConnectPage(key)) ? " settings-rail-item--state" : "")}
                        data-section={org ? `${org.pagesOf}.${key}` : key}
                        aria-current={current === key && !unlisted ? "page" : undefined}
                        onClick={() => (org ? org.pick(key) : pick(key))}
                      >
                        {itemText(tr, label as ItemText)}
                        {!org && isCatalogPage(key) && <AgentStateLabel state={pageState(key, access, engines)} />}
                        {!org && isConnectPage(key) && <ConnectStateLabel state={connectState(key, connect)} />}
                      </button>
                    ))}
                </div>
              ))}
            </SettingsSearch>
          </nav>
          <div className="settings-content" ref={contentRef}>
            <div className="settings-crumb">
              <button type="button" className="settings-back" onClick={toRail}>
                ‹ {tr(org ? (org.pagesOf === "tenant" ? "tenant.back" : "admin.back") : "set.back")}
              </button>
              <span className="settings-current" aria-current="page">
                {currentLabel}
              </span>
            </div>
            <PrefsSyncBanner />
            {org?.notice}
            <SettingsLinkMiss miss={org ? org.miss : linkMiss} />
            <DirtyScope onChange={onDirty}>
              <SectionBoundary resetKey={org ? `${area}/${org.bodyKey}` : section}>
                {org ? (
                  org.body
                ) : (
                  <>
                    {section === "agents" && <AgentsOverview access={access} />}
                    {isAgentPage(section) && <AgentPage key={section} kind={section} access={access} />}
                    {isProviderPage(section) && <ProviderPage key={`provider:${section}`} id={section} access={access} />}
                    {section === "addconnection" && (
                      <AddConnectionPage
                        access={connect}
                        groups={scopeGroups.filter((g) => g.label).map((g) => ({ ...g, items: g.items.filter(([key]) => inRail(key)) }))}
                      />
                    )}
                    {isConnectPage(section) && <ConnectPage key={`connect:${section}`} id={section} access={connect} />}
                    {section === "sessions" && <SessionsTab />}
                    {section === "imagegen" && <ImagegenTab />}
                    {section === "assistant" && <AssistantTab />}
                    {section === "aiassist" && <AiAssistTab />}
                    {section === "instructions" && <InstructionsTab />}
                    {section === "skills" && <SkillsTab />}
                    {section === "tts" && <TtsTab />}
                    {section === "notifications" && <NotificationsTab />}
                    {section === "limits" && <LimitBoardView />}
                    {section === "usage" && <UsageView />}
                    {section === "subscription" && <LimitHistoryView />}
                    {section === "cost" && costProfile?.available && <MyCloudCostView />}
                    {/* Unlike cost, this needs no capability check: occupancy is recorded on every
                        runtime, so even a deployment with no AWS bill knows when it was running. */}
                    {section === "uptime" && <MyUptimeView />}
                    {section === "mcpcalls" && <MyMcpCallsView />}
                    {section === "memory" && <MemoryTab />}
                    {section === "memorysnapshots" && <MemorySnapshotsTab />}
                    {section === "machine" && <MachineTab />}
                    {section === "env" && <EnvTab />}
                    {section === "database" && <DatabaseTab />}
                    {/* Hidden from the rail, the section can still survive in the remembered last-opened
                        tab. PreviewTab itself checks previewDomain and says the deployment has none, so
                        the capability check is not repeated here — unlike cost, it never goes blank. */}
                    {section === "preview" && <PreviewTab />}
                    {section === "ssm" && <SsmTab />}
                    {section === "gcp" && <GcpTab />}
                    {section === "ops" && <OpsTab />}
                    {section === "mcp" && <McpTabForMember />}
                    {section === "tokens" && <TokensTab />}
                    {section === "ssh" && <SshDevices />}
                    {section === "internalrepos" && <InternalReposTab />}
                    {section === "backup" && <BackupTab />}
                    {section === "danger" && <DangerTab />}
                    {section === "display" && <DisplayTab />}
                    {section === "keys" && <KeysTab />}
                    {section === "account" && <AccountTab />}
                    {section === "about" && <AboutTab />}
                  </>
                )}
              </SectionBoundary>
            </DirtyScope>
          </div>
        </div>
      </div>
    </Modal>
  );
}
