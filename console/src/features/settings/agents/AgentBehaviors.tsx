import type { ReactNode } from "react";
import { useT } from "../../../lib/i18n/index.ts";
import { useSettings, setSetting, setSettings, useUIPrefsLoading } from "../../../lib/settings.ts";
import { Choice, OnOff } from "../parts/controls.tsx";
import { SettingRow, CardSettings, ThinkingRow, StreamRepliesRow, LaunchDefaults, RtkRow } from "./AgentCardParts.tsx";
import type {
  AgentRtkPatch,
  AgentRtkSettings,
  ClaudeSettings,
  ClaudeSettingsPatch,
  CodexSettings,
  CodexSettingsPatch,
} from "../api.ts";

// The behaviour settings on each agent's page (AgentPage). Launch defaults are client-side, so they do
// not wait for a sign-in or an installed CLI; the container-backed toggles wait for their settings
// endpoint to answer, and are files of the Workspace, so they can be set before a sign-in too.

export interface BehaviorProps {
  /** The default route, which every agent's behaviour opens with. */
  head?: ReactNode;
  claude: Partial<ClaudeSettings> | null;
  updateClaude: (patch: ClaudeSettingsPatch) => void;
  codex: Partial<CodexSettings> | null;
  updateCodex: (patch: CodexSettingsPatch) => void;
  agents: Partial<AgentRtkSettings> | false | null;
  updateAgents: (patch: AgentRtkPatch) => void;
}

export function ClaudeBehavior({ head, claude, updateClaude }: Pick<BehaviorProps, "head" | "claude" | "updateClaude">) {
  const tr = useT();
  const s = useSettings();
  return (
    <CardSettings head={head}>
      <LaunchDefaults kind="claude" />
      <ThinkingRow kind="claude" />
      <StreamRepliesRow kind="claude" />
      <SettingRow data-settings-item="agents.claude.resume-cut-off" label={tr("agents.claude_abort_resume")}>
        <OnOff
          value={s.claudeAbortAutoResume}
          onChange={(v) => setSetting("claudeAbortAutoResume", v)}
        />
      </SettingRow>
      <p className="ps-note">{tr("agents.note_claude_abort_resume")}</p>
      <SettingRow data-settings-item="agents.claude.resume-after-limit" label={tr("agents.rate_limit_resume")}>
        <Choice<"af" | "native" | "off">
          value={s.claudeLimitResumeMode === "inherit" ? (s.rateLimitAutoResume ? "af" : "off") : s.claudeLimitResumeMode}
          options={[
            ["af", tr("agents.claude_limit_resume_af")],
            ["native", tr("agents.claude_limit_resume_native")],
            ["off", tr("agents.claude_limit_resume_off")],
          ]}
          onChange={(v) => setSetting("claudeLimitResumeMode", v)}
        />
      </SettingRow>
      <p className="ps-note">{tr("agents.claude_limit_resume_mode_note")}</p>
      {/* Remote Control / notifications / idle compaction / RTK are workspace-level files (independent of Claude
          auth) — pre-settable, but need the api/claude/settings endpoint loaded. */}
      {claude && (
        <>
          <SettingRow data-settings-item="agents.claude.remote-control" label={tr("agents.remote_control")}>
            <OnOff
              value={claude.remoteControlAtStartup}
              onChange={(v) => updateClaude({ remoteControlAtStartup: v })}
            />
          </SettingRow>
          <p className="ps-note">{tr("agents.note_claude_remote_control")}</p>
          {/* The deployment kept the telemetry gate variables: the toggle is accepted but
              Remote Control cannot start, so say so instead of failing silently. */}
          {claude.telemetryGatesKept === true && (
            <p className="ps-note ps-note-warn" role="note">
              {tr("agents.note_claude_remote_control_blocked")}
            </p>
          )}
          <SettingRow data-settings-item="agents.claude.notifications" label={tr("agents.notifications")}>
            <OnOff
              value={claude.agentPushNotifEnabled}
              onChange={(v) => updateClaude({ agentPushNotifEnabled: v })}
            />
          </SettingRow>
          {/* An Agent that predates the field omits it; showing OnOff with undefined would
              read as "off" while the CLI is in fact compacting. */}
          {typeof claude.idleCompaction === "boolean" && (
            <>
              <SettingRow data-settings-item="agents.claude.idle-compaction" label={tr("agents.idle_compaction")}>
                <OnOff
                  value={claude.idleCompaction}
                  onChange={(v) => updateClaude({ idleCompaction: v })}
                />
              </SettingRow>
              <p className="ps-note">{tr("agents.note_claude_idle_compaction")}</p>
            </>
          )}
          {typeof claude.autoCompactAuto === "boolean" && (
            <>
              <SettingRow data-settings-item="agents.claude.compact-window" label={tr("agents.auto_compact_window")}>
                <OnOff
                  value={claude.autoCompactAuto}
                  onChange={(v) => updateClaude({ autoCompactAuto: v })}
                />
              </SettingRow>
              <p className="ps-note">{tr("agents.note_claude_auto_compact_window")}</p>
            </>
          )}
          <RtkRow
            kind="claude"
            available={claude.rtk_available}
            value={claude.rtk_enabled}
            onChange={(v) => updateClaude({ rtk: v })}
          />
        </>
      )}
    </CardSettings>
  );
}

export function CodexBehavior({ head, codex, updateCodex, agents, updateAgents }: Pick<BehaviorProps, "head" | "codex" | "updateCodex" | "agents" | "updateAgents">) {
  const tr = useT();
  const s = useSettings();
  const prefsLoading = useUIPrefsLoading();
  return (
    <CardSettings head={head}>
      <LaunchDefaults kind="codex" />
      <ThinkingRow kind="codex" />
      <SettingRow data-settings-item="agents.codex.remember-defaults" label={tr("agents.codex_remember_defaults")}>
        {prefsLoading ? "…" : <OnOff value={s.codexRememberDefaults} onChange={(v) => setSetting("codexRememberDefaults", v)} />}
      </SettingRow>
      <p className="ps-note">{tr("agents.note_codex_remember_defaults")}</p>
      <SettingRow data-settings-item="agents.codex.resume-after-limit" label={tr("agents.rate_limit_resume")}>
        {prefsLoading ? "…" : <OnOff value={s.rateLimitAutoResume} onChange={(v) => {
          setSettings({
            rateLimitAutoResume: v,
            ...(s.claudeLimitResumeMode === "inherit" ? { claudeLimitResumeMode: s.rateLimitAutoResume ? "af" : "off" } : {}),
          });
        }} />}
      </SettingRow>
      <p className="ps-note">{tr("agents.note_codex_rate_limit_resume")}</p>
      {codex && (
        <>
          <SettingRow data-settings-item="agents.codex.model-nudge" label={tr("agents.codex_nudge")}>
            <OnOff
              value={codex.rate_limit_model_nudge}
              onChange={(v) => updateCodex({ rate_limit_model_nudge: v })}
            />
          </SettingRow>
          <p className={`ps-note${codex.rate_limit_model_nudge ? " ps-note-warn" : ""}`}>
            {codex.rate_limit_model_nudge ? tr("agents.codex_nudge_on") : tr("agents.codex_nudge_off")}
          </p>
        </>
      )}
      {agents && (
        <>
          <RtkRow
            kind="codex"
            available={agents.rtk_available}
            value={agents.codex_rtk}
            onChange={(v) => updateAgents({ codex_rtk: v })}
          />
          <p className="ps-note">{tr("agents.codex_rtk_note")}</p>
        </>
      )}
    </CardSettings>
  );
}

export function GrokBehavior({ head, agents, updateAgents }: Pick<BehaviorProps, "head" | "agents" | "updateAgents">) {
  const tr = useT();
  return (
    <CardSettings head={head}>
      <LaunchDefaults kind="grok" />
      {agents && typeof agents.grok_rtk === "boolean" && (
        <>
          <RtkRow kind="grok" available={agents.rtk_available} value={agents.grok_rtk} onChange={(v) => updateAgents({ grok_rtk: v })} />
          <p className="ps-note">{tr("agents.grok_rtk_note")}</p>
        </>
      )}
    </CardSettings>
  );
}

export function CursorBehavior({ head }: Pick<BehaviorProps, "head">) {
  return (
    <CardSettings head={head}>
      <LaunchDefaults kind="cursor" />
    </CardSettings>
  );
}

export function CopilotBehavior({ head, agents, updateAgents }: Pick<BehaviorProps, "head" | "agents" | "updateAgents">) {
  const tr = useT();
  return (
    <CardSettings head={head}>
      <LaunchDefaults kind="copilot" />
      {agents && (
        <>
          <RtkRow
            kind="copilot"
            available={agents.rtk_available}
            value={agents.copilot_rtk}
            onChange={(v) => updateAgents({ copilot_rtk: v })}
          />
          <p className="ps-note">{tr("agents.copilot_rtk_note")}</p>
        </>
      )}
    </CardSettings>
  );
}

export function KiroBehavior({ head }: Pick<BehaviorProps, "head">) {
  return (
    <CardSettings head={head}>
      <LaunchDefaults kind="kiro" />
    </CardSettings>
  );
}

export function AgyBehavior({ head, agents, updateAgents }: Pick<BehaviorProps, "head" | "agents" | "updateAgents">) {
  const tr = useT();
  return (
    <CardSettings head={head}>
      <LaunchDefaults kind="agy" />
      {agents && (
        <>
          <RtkRow
            kind="agy"
            available={agents.rtk_available}
            value={agents.agy_rtk}
            onChange={(v) => updateAgents({ agy_rtk: v })}
          />
          <p className="ps-note">{tr("agents.agy_rtk_note")}</p>
        </>
      )}
    </CardSettings>
  );
}

export function OpencodeBehavior({ head, agents, updateAgents }: Pick<BehaviorProps, "head" | "agents" | "updateAgents">) {
  return (
    <CardSettings head={head}>
      <LaunchDefaults kind="opencode" />
      <ThinkingRow kind="opencode" />
      {agents && (
        <RtkRow
          kind="opencode"
          available={agents.rtk_available}
          value={agents.opencode_rtk}
          onChange={(v) => updateAgents({ opencode_rtk: v })}
        />
      )}
    </CardSettings>
  );
}

export function LcppBehavior({ head }: Pick<BehaviorProps, "head">) {
  return (
    <CardSettings head={head}>
      <LaunchDefaults kind="lcpp" />
    </CardSettings>
  );
}

export function PiBehavior({ head }: Pick<BehaviorProps, "head">) {
  return <CardSettings head={head} />;
}

export function MuseBehavior({ head }: Pick<BehaviorProps, "head">) {
  return (
    <CardSettings head={head}>
      <LaunchDefaults kind="muse" />
    </CardSettings>
  );
}
