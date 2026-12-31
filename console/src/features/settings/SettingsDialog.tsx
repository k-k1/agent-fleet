// SettingsDialog — per-user settings, organised into a grouped LEFT RAIL
// (personal / connections / workspace) beside a scrolling content pane. The old flat
// single-row segmented tab bar didn't scale past ~6 tabs; grouping makes the three
// audiences (personal prefs / external connections / workspace infra) legible and
// keeps the rail from overflowing. Super_admin (tenant/member/quota) management lives
// in a SEPARATE modal — see AdminDialog — so admin actions stay distinct from personal
// settings.
//
// Section keys are unchanged (display/keys/env/agents/assistant/tts/git/ssm/ops/tokens/memory
// — account was added later, docs/log/61 §61.16; backup later still, docs/log/79)
// so every openSettings(section) deep-link still lands on the right item.
//
// Mobile (≤760px): the two panes become a drill-down — the rail is shown first, then
// tapping an item shows its content. The back control and device/browser back return to
// the rail; one more back closes the modal. Desktop/tablet show both panes at once
// (`entered` is irrelevant there).
import { useEffect, useRef, useState } from "react";
import { useT } from "../../lib/i18n/index.ts";
import { useSettingsUI, rememberSettingsSection } from "./store.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { mobileMatches } from "../../lib/device.ts";
import { useBackClose } from "../../lib/backClose.ts";
import { Modal } from "../../ui/Modal.tsx";
import { PrefsSyncBanner } from "./PrefsSyncBanner.tsx";
import { SectionBoundary } from "./parts/SectionBoundary.tsx";
import { useSettingsItemLink } from "./parts/useSettingsItemLink.ts";
import { SettingsLinkMiss } from "./parts/SettingsLinkMiss.tsx";
import { useRevealActiveRailItem } from "./parts/useRevealActiveRailItem.ts";
import { SettingsSearch } from "./search/SettingsSearch.tsx";
import { openSettingsItem } from "./items/link.ts";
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
import { AgentsTab } from "./agents/AgentsTab.tsx";
import { CredentialsTab } from "./credentials/CredentialsTab.tsx";
import { SessionsTab } from "./sessions/SessionsTab.tsx";
import { ImagegenTab } from "./imagegen/ImagegenTab.tsx";
import { AssistantTab } from "./personal/AssistantTab.tsx";
import { AiAssistTab } from "./personal/AiAssistTab.tsx";
import { InstructionsTab } from "./personal/InstructionsTab.tsx";
import { SkillsTab } from "./personal/SkillsTab.tsx";
import { TtsTab } from "./personal/TtsTab.tsx";
import { GitTab } from "./connect/GitTab.tsx";
import { SsmTab } from "./workspace/SsmTab.tsx";
import { GcpTab } from "./workspace/GcpTab.tsx";
import { OpsTab } from "./connect/OpsTab.tsx";
import { TrackerTab } from "./connect/TrackerTab.tsx";
import { ChatTab } from "./chat/ChatTab.tsx";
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

// Rail groups. Each item = [section key, i18n label key]. Order here IS the rail order.
// Exported for settingsRail.dom.test.tsx: which group a section sits in is a decision, not an
// implementation detail, and the deep links (openSettings("ssm") and friends) depend on the
// keys surviving a reorganisation of the rail.
export const GROUPS: { key: string; label: string; items: [string, string][] }[] = [
  {
    key: "personal",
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
    key: "connections",
    label: "set.group_connections",
    items: [
      // Model credentials before the harnesses that use them (ADR 0138 D16): every sign-in, key and
      // endpoint a model runs on, grouped by who is paid.
      ["credentials", "set.tab_credentials"],
      ["agents", "set.tab_agents"],
      ["git", "set.tab_git"],
      ["ops", "set.tab_ops"],
      ["tracker", "set.tab_tracker"],
      ["chat", "set.tab_chat"],
      ["mcp", "set.tab_mcp"],
      // AWS SSM registers an SSO profile and the hosts to log into — an external
      // connection like the ones above it, not a property of the workspace.
      ["ssm", "set.tab_ssm"],
      // Google Cloud profiles (ADR 0107) sit beside the AWS ones: the same kind of connection.
      ["gcp", "set.tab_gcp"],
    ],
  },
  {
    // Inbound: what drives this Workspace from outside (PATs and OAuth-connected apps via /mcp,
    // and the computers that connect over SSH). Kept out of "connections", whose every other tab
    // is outbound. The section key stays "tokens" so openSettings("tokens") and the remembered
    // tab keep working.
    key: "outside",
    label: "set.group_outside",
    items: [
      ["tokens", "set.tab_tokens"],
      // SSH is not MCP: its devices and install command used to sit at the bottom of the tokens tab.
      ["ssh", "set.tab_ssh"],
    ],
  },
  {
    key: "workspace",
    label: "set.group_workspace",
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
];
const ALL_SECTIONS = GROUPS.flatMap((g) => g.items.map(([k]) => k));

export function SettingsDialog() {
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
  // Initial section comes from the store (a requested deep-link, else the restored
  // last-opened one, else Display). Guard against a stale stored key from an older build.
  const [section, setSection] = useState(
    ALL_SECTIONS.includes(settingsSection) ? settingsSection : "display",
  );
  // Mobile drill-down: `entered` = viewing a section's content. Settings always opens
  // to the rail on a phone; the selected/remembered section only marks the active item.
  // Ignored by the desktop two-pane layout (CSS).
  // A request with a scroll target opens straight into its section: the target lives inside
  // the detail view, and scrolling to an element under display:none does nothing.
  const [entered, setEntered] = useState(() => {
    const st = useSettingsUI.getState();
    return st.settingsTarget !== null || st.settingsView !== null || st.settingsItem !== null;
  });
  // A detail view gets its own history layer above Modal's close layer. Therefore the
  // first device/browser back returns to this list and the second closes the modal.
  useBackClose(() => setEntered(false), mobileMatches() && entered);

  // Follow programmatic section requests (openSettings(section) called while the modal
  // is already open) — e.g. a cross-tab pointer like Copilot → Git hosting or
  // CloudWatch → AWS SSM jumps the rail to the target and drills in on mobile. Skip
  // the mount pass so a newly opened phone modal still begins at the list.
  // A remembered or requested "ssh" on a deployment that serves none has no rail item to stand on
  // and would leave an empty pane: land on Display instead. A link to it stays, to say why.
  const settingsItem = useSettingsUI((s) => s.settingsItem);
  useEffect(() => {
    if (sshServed === false && section === "ssh" && !settingsItem) setSection("display");
  }, [sshServed, section, settingsItem]);

  const mountedSettingsSection = useRef(false);
  useEffect(() => {
    if (!mountedSettingsSection.current) {
      mountedSettingsSection.current = true;
      return;
    }
    if (ALL_SECTIONS.includes(settingsSection)) {
      setSection(settingsSection);
      setEntered(true);
    }
  }, [settingsSection]);

  // A request naming a view of a section ("memory:settings") opens that section's detail on a
  // phone even when the section is already the current one, where the effect above sees no change.
  const settingsView = useSettingsUI((s) => s.settingsView);
  const mountedSettingsView = useRef(false);
  useEffect(() => {
    if (!mountedSettingsView.current) {
      mountedSettingsView.current = true;
      return;
    }
    if (settingsView) setEntered(true);
  }, [settingsView]);

  // The same for a link to an item. The page is set here too: it can be the one asked for last while
  // another is showing (the fallback from "ssh" above). Taken while rendering, not in an effect: on a
  // phone the page is display:none until `entered`, and useSettingsItemLink scrolls in an effect of
  // the same commit, so entering from an effect would leave the scroll on a page not yet shown.
  const [takenItem, setTakenItem] = useState(settingsItem);
  if (settingsItem !== takenItem) {
    setTakenItem(settingsItem);
    if (settingsItem) {
      const asked = useSettingsUI.getState().settingsSection;
      if (ALL_SECTIONS.includes(asked)) setSection(asked);
      setEntered(true);
    }
  }
  const contentRef = useRef<HTMLDivElement>(null);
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
            : true;
  const linkMiss = useSettingsItemLink(contentRef, section, offered);

  // Remember the last-opened section (localStorage) so reopening lands here; the store's
  // openSettings() restores it on the next open (first-ever open defaults to Display).
  useEffect(() => {
    rememberSettingsSection(section);
  }, [section]);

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

  const pick = (key: string) => {
    // Mirror the rail choice into the store: the follow-effect above only fires when the
    // requested section changes, so a stale store value would swallow a later
    // openSettings() back to the section the rail just left (cross-tab links).
    useSettingsUI.setState({ settingsSection: key, settingsItem: null });
    setSection(key);
    setEntered(true);
  };

  // The current section's rail label — shown as a heading in the mobile drill-down,
  // where the rail (and its .active highlight) is hidden, so the user can still tell
  // which tab they're viewing. Falls back to the modal title if a stale key slips in.
  const currentLabel = tr(
    (GROUPS.flatMap((g) => g.items).find(([k]) => k === section)?.[1] ?? "set.title") as Parameters<typeof tr>[0],
  );

  return (
    <Modal title={tr("set.title")} onClose={closeSettings} className="settings-modal ui-bare-btns ui-bare-btns--settings">
      <div className="ui-modal-body settings-modal-body">
        <div className={"settings-layout" + (entered ? " entered" : "")}>
          <nav className="settings-rail" ref={railRef} aria-label={tr("set.title")}>
            <SettingsSearch
              hasPage={inRail}
              cost={costProfile?.unread ? undefined : costProfile?.available}
              onPage={pick}
              onLink={openSettingsItem}
            >
              {GROUPS.map((g) => (
                <div key={g.key} className="settings-rail-group">
                  <div className="settings-rail-head">{tr(g.label as Parameters<typeof tr>[0])}</div>
                  {g.items
                    .filter(([key]) => inRail(key))
                    .map(([key, label]) => (
                      <button
                        key={key}
                        type="button"
                        className={"settings-rail-item" + (section === key ? " settings-rail-item--active" : "")}
                        data-section={key}
                        aria-current={section === key ? "page" : undefined}
                        onClick={() => pick(key)}
                      >
                        {tr(label as Parameters<typeof tr>[0])}
                      </button>
                    ))}
                </div>
              ))}
            </SettingsSearch>
          </nav>
          <div className="settings-content" ref={contentRef}>
            <div className="settings-crumb">
              <button type="button" className="settings-back" onClick={() => setEntered(false)}>
                ‹ {tr("set.back")}
              </button>
              <span className="settings-current" aria-current="page">
                {currentLabel}
              </span>
            </div>
            <PrefsSyncBanner />
            <SettingsLinkMiss miss={linkMiss} />
            <SectionBoundary resetKey={section}>
              {section === "credentials" && <CredentialsTab />}
              {section === "agents" && <AgentsTab />}
              {section === "sessions" && <SessionsTab />}
              {section === "imagegen" && <ImagegenTab />}
              {section === "assistant" && <AssistantTab />}
              {section === "aiassist" && <AiAssistTab />}
              {section === "instructions" && <InstructionsTab />}
              {section === "skills" && <SkillsTab />}
              {section === "tts" && <TtsTab />}
              {section === "notifications" && <NotificationsTab />}
              {section === "limits" && <LimitBoardView />}
              {section === "git" && <GitTab />}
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
              {section === "tracker" && <TrackerTab />}
              {section === "chat" && <ChatTab />}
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
            </SectionBoundary>
          </div>
        </div>
      </div>
    </Modal>
  );
}
