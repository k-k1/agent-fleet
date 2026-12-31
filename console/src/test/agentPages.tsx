// Every page of Settings > Agents in one tree, for the tests of what the cards do: the screen itself
// shows one page at a time.
import { AgentPage } from "../features/settings/agents/AgentPage.tsx";
import { AgentsOverview } from "../features/settings/agents/AgentsOverview.tsx";
import { useAgentAccess } from "../features/settings/agents/agentAccess.ts";
import { CARD_KINDS } from "../features/settings/agents/agentPages.ts";
import { CredentialsTab } from "../features/settings/credentials/CredentialsTab.tsx";

export function AllAgentPages() {
  const access = useAgentAccess(true);
  return (
    <>
      <div data-page="agents">
        <AgentsOverview access={access} />
      </div>
      {CARD_KINDS.map((kind) => (
        <div key={kind} data-page={kind}>
          <AgentPage kind={kind} access={access} />
        </div>
      ))}
      <div data-page="credentials">
        <CredentialsTab access={access} />
      </div>
    </>
  );
}
