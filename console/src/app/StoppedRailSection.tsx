// What a view of the left pane shows in place of its content while the workspace is stopped.
import type { ReactNode } from "react";
import { Section } from "../ui/Section.tsx";
import { useT } from "../lib/i18n/index.ts";
import { AssistantRow } from "../features/assistant/AssistantRow.tsx";

export function StoppedRailSection({
  id,
  title,
  icon,
  defaultOpen = true,
  children,
}: {
  id: string;
  title: string;
  icon: string;
  defaultOpen?: boolean;
  children?: ReactNode;
}) {
  const tr = useT();
  return (
    <Section id={id} title={title} icon={icon} defaultOpen={defaultOpen}>
      {children}
      <div className="section-empty">{tr("ui.starts_when_workspace_running")}</div>
    </Section>
  );
}

/** The conversations need the workspace; the Assistant's own does not. */
export function StoppedAssistantSection() {
  const tr = useT();
  return (
    <StoppedRailSection id="assistant" title={tr("ui.assistant")} icon="comment-discussion">
      <AssistantRow />
    </StoppedRailSection>
  );
}
