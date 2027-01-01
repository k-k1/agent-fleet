import type { ReactNode } from "react";
import { ConnectBox, ConnectSection } from "../connect/ConnectFrame.tsx";
import { SettingRow } from "../parts/cardSettings.tsx";

// The toggleable notification event groups (mirror the backend's bridge.EventKeys).
export const CHAT_EVENTS: [string, string][] = [
  ["answer-ready", "ops.ev_answer_ready"],
  ["question", "ops.ev_question"],
  ["permission-request", "ops.ev_permission"],
  ["exit", "ops.ev_exit"],
  ["session-report", "ops.ev_report"],
];
export const ALL_EVENTS = CHAT_EVENTS.map(([k]) => k);

/** The notification settings of a connected service. */
export function SettingsPanel({ children }: { children?: ReactNode }) {
  return (
    <ConnectSection title="connpage.settings">
      <ConnectBox>
        <div className="p-settings conn-rows">{children}</div>
      </ConnectBox>
    </ConnectSection>
  );
}

export { SettingRow as PsRow };
